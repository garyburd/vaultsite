// Command vaultsite publishes a directory of Markdown notes to the web.
//
// Usage:
//
//	vaultsite [-v] <command> [flags] [dir]
//
// Commands: check validates, serve previews, cf-deploy publishes to
// Cloudflare, cf-health probes the published site, s3-deploy synchronizes
// to S3, s3-invalidate clears the CloudFront cache, url prints a note's URL,
// and builtin lists or prints built-in assets. See USER-GUIDE.md for usage.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"

	"github.com/garyburd/vaultsite/assets"
	"github.com/garyburd/vaultsite/aws"
	"github.com/garyburd/vaultsite/build"
	"github.com/garyburd/vaultsite/cloudflare"
	"github.com/garyburd/vaultsite/content"
	"github.com/garyburd/vaultsite/deploy"
	"github.com/garyburd/vaultsite/diag"
	"github.com/garyburd/vaultsite/resource"
	"github.com/garyburd/vaultsite/serve"
	"github.com/garyburd/vaultsite/site"
)

// The program must build with CGO_ENABLED=0. Keep main at the repository root
// and other packages in immediate subdirectories, without internal or nesting.
// Packages may import only those earlier in this order:
// diag, urlpath, site, resource, content, markdown, images, assets,
// tmpl, build, serve, deploy, s3api, aws, cloudflare, main.

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	// After the first interrupt, restore the default so a second one exits
	// without waiting for cleanup.
	context.AfterFunc(ctx, stop)
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

const usage = `usage: vaultsite [-v] <command> [flags] [dir]

commands:
  check          build and validate the site
  serve          build and preview the site
  cf-deploy      build the site and publish it to Cloudflare
  cf-health      probe the site that Cloudflare serves
  s3-deploy      build the site and sync it to S3
  s3-invalidate  invalidate the site's CloudFront cache
  url            print the public URL of the note at a content path
  builtin        list built-in assets, or print the one named

The site is the nearest directory from dir upward with site.yaml in it.
dir defaults to the current directory. For url, give the content path before
dir.
`

// run returns an exit status. It writes listings and file contents meant for
// redirection to stdout, and all other output to stderr.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	global := flag.NewFlagSet("vaultsite", flag.ContinueOnError)
	global.SetOutput(stderr)
	global.Usage = func() { fmt.Fprint(stderr, usage) }
	verbose := global.Bool("v", false, "print a line for each resource")
	if err := global.Parse(args); err != nil {
		return 2
	}
	if global.NArg() == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	name, rest := global.Arg(0), global.Args()[1:]

	fs := flag.NewFlagSet("vaultsite "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	dirArg := func() (string, bool) {
		if err := fs.Parse(rest); err != nil {
			return "", false
		}
		switch fs.NArg() {
		case 0:
			return ".", true
		case 1:
			return fs.Arg(0), true
		}
		fmt.Fprintf(stderr, "vaultsite %s: more than one directory given\n", name)
		return "", false
	}

	switch name {
	case "check":
		strict := fs.Bool("strict", false, "treat warnings as errors")
		dir, ok := dirArg()
		if !ok {
			return 2
		}
		return check(ctx, dir, *strict, *verbose, stderr)
	case "serve":
		addr := fs.String("addr", "127.0.0.1:8080", "listen address")
		drafts := fs.Bool("drafts", false, "include draft notes")
		dir, ok := dirArg()
		if !ok {
			return 2
		}
		return serveSite(ctx, serveOptions{dir: dir, addr: *addr, drafts: *drafts, verbose: *verbose}, stderr)
	case "cf-deploy":
		dryRun := fs.Bool("n", false, "report planned changes without applying them")
		force := fs.Bool("f", false, "upload all images again")
		dir, ok := dirArg()
		if !ok {
			return 2
		}
		return deployCloudflare(ctx, deployOptions{dir: dir, dryRun: *dryRun, force: *force, verbose: *verbose}, stderr)
	case "cf-health":
		dir, ok := dirArg()
		if !ok {
			return 2
		}
		return checkCloudflare(ctx, dir, stdout, stderr)
	case "s3-deploy":
		dryRun := fs.Bool("n", false, "report planned changes without applying them")
		force := fs.Bool("f", false, "upload all resources again, including image variants")
		invalidate := fs.Bool("i", true, "invalidate CloudFront /* when pages or other mutable files change")
		dir, ok := dirArg()
		if !ok {
			return 2
		}
		return deployS3(ctx, deployOptions{dir: dir, dryRun: *dryRun, force: *force, verbose: *verbose}, *invalidate, stderr)
	case "s3-invalidate":
		dir, ok := dirArg()
		if !ok {
			return 2
		}
		return invalidateSite(ctx, dir, stderr)
	case "url":
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		dir := "."
		switch fs.NArg() {
		case 1:
		case 2:
			dir = fs.Arg(1)
		default:
			fmt.Fprintln(stderr, "vaultsite url: want a note's content path and an optional directory")
			return 2
		}
		return printURL(dir, fs.Arg(0), stdout, stderr)
	case "builtin":
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		if fs.NArg() > 1 {
			fmt.Fprintln(stderr, "vaultsite builtin: more than one asset named")
			return 2
		}
		return printBuiltin(fs.Arg(0), stdout, stderr)
	}
	fmt.Fprintf(stderr, "vaultsite: unknown command %q\n\n%s", name, usage)
	return 2
}

func check(ctx context.Context, dir string, strict, verbose bool, stderr io.Writer) int {
	cfg := site.Load(dir, diag.New(stderr))
	if cfg == nil {
		return 1
	}
	if build.Run(ctx, build.Options{Config: cfg, Verbose: verbose, Output: stderr}).Failed(strict) {
		return 1
	}
	return 0
}

// printURL prints the public URL of the note at contentPath, without building
// the site. It fails if the site's content has errors, since the URL may then
// be wrong.
func printURL(dir, contentPath string, stdout, stderr io.Writer) int {
	rep := diag.New(stderr)
	cfg := site.Load(dir, rep)
	if cfg == nil {
		return 1
	}
	index, err := content.Scan(content.SiteOptions(cfg), rep)
	if err != nil {
		fmt.Fprintf(stderr, "vaultsite url: %v\n", err)
		return 1
	}
	if rep.Failed(false) {
		return 1
	}
	f, status := index.Lookup(contentPath)
	if status != content.Found || f.Note == nil {
		fmt.Fprintf(stderr, "vaultsite url: %q is not the content path of a published note\n", contentPath)
		return 1
	}
	fmt.Fprintln(stdout, cfg.BaseURL+f.URL)
	return 0
}

// printBuiltin prints the source of the named built-in asset, or lists the
// built-ins when name is empty. The "$" prefix is optional so that names
// need no shell quoting.
func printBuiltin(name string, stdout, stderr io.Writer) int {
	if name == "" {
		for _, n := range assets.Builtins() {
			fmt.Fprintln(stdout, n)
		}
		return 0
	}
	if !strings.HasPrefix(name, "$") {
		name = "$" + name
	}
	data, err := assets.Builtin(name)
	if err != nil {
		fmt.Fprintf(stderr, "vaultsite builtin: %v\n", err)
		return 1
	}
	if _, err := stdout.Write(data); err != nil {
		fmt.Fprintf(stderr, "vaultsite builtin: %v\n", err)
		return 1
	}
	return 0
}

type serveOptions struct {
	dir     string
	addr    string
	drafts  bool
	verbose bool
}

// Allow command tests to substitute site builds.
var buildRun = build.Run

func serveSite(ctx context.Context, o serveOptions, stderr io.Writer) int {
	// Report an occupied port before spending time on the build.
	ln, err := net.Listen("tcp", o.addr)
	if err != nil {
		fmt.Fprintf(stderr, "vaultsite serve: %v\n", err)
		return 1
	}
	defer ln.Close()

	var (
		mu      sync.Mutex
		closing bool
		builds  sync.WaitGroup
	)
	rebuild := func(ctx context.Context, page io.Writer) *serve.Site {
		mu.Lock()
		if closing {
			mu.Unlock()
			return &serve.Site{Resources: resource.NewMap(), Failed: true}
		}
		builds.Add(1)
		mu.Unlock()
		defer builds.Done()
		out := stderr
		if page != nil {
			out = io.MultiWriter(stderr, page)
		}
		cfg := site.Load(o.dir, diag.New(out))
		if cfg == nil {
			return &serve.Site{Resources: resource.NewMap(), Failed: true}
		}
		res := buildRun(ctx, build.Options{Config: cfg, Drafts: o.drafts, Verbose: o.verbose, Output: out})
		return &serve.Site{Resources: res.Resources, Images: res.Images, NotFound: cfg.Serve.NotFound, Failed: res.Failed(false)}
	}
	srv := serve.New(ctx, rebuild)
	if srv.Failed() {
		fmt.Fprintln(stderr, "The build failed. Serving what was built; fix the errors and press Reload in the browser.")
	}
	fmt.Fprintf(stderr, "Serving %s at http://%s/\n", o.dir, ln.Addr())

	hs := &http.Server{
		Handler:     srv,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			// Close active connections; BaseContext cancels in-flight reloads.
			hs.Close()
		case <-done:
		}
	}()
	err = hs.Serve(ln)
	// Prevent late handlers from starting new builds, then wait for any
	// canceled rebuild to finish writing state files before exiting.
	mu.Lock()
	closing = true
	mu.Unlock()
	builds.Wait()
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintf(stderr, "vaultsite serve: %v\n", err)
		return 1
	}
	return 0
}

// invalidateSite submits an invalidation without building the site.
func invalidateSite(ctx context.Context, dir string, stderr io.Writer) int {
	cfg := site.Load(dir, diag.New(stderr))
	if cfg == nil {
		return 1
	}
	if err := s3Invalidate(ctx, cfg, stderr); err != nil {
		fmt.Fprintf(stderr, "vaultsite s3-invalidate: %v\n", err)
		return 1
	}
	return 0
}

type deployOptions struct {
	dir     string
	dryRun  bool
	force   bool
	verbose bool
}

// buildToDeploy builds the site for the named command. It returns nil if the
// build failed.
func buildToDeploy(ctx context.Context, command string, opts build.Options) *build.Result {
	res := build.Run(ctx, opts)
	if res.Failed(false) {
		fmt.Fprintf(opts.Output, "vaultsite %s: the build failed; nothing was deployed\n", command)
		return nil
	}
	return res
}

// Allow command tests to substitute AWS access.
var (
	s3Deploy     = aws.Deploy
	s3Invalidate = aws.Invalidate
)

func deployS3(ctx context.Context, o deployOptions, invalidate bool, stderr io.Writer) int {
	cfg := site.Load(o.dir, diag.New(stderr))
	if cfg == nil {
		return 1
	}
	res := buildToDeploy(ctx, "s3-deploy", build.Options{Config: cfg, Verbose: o.verbose, Output: stderr})
	if res == nil {
		return 1
	}
	err := s3Deploy(ctx, cfg, res.Images, res.Resources, aws.Options{
		Options:    deploy.Options{DryRun: o.dryRun, Force: o.force, Log: stderr},
		Invalidate: invalidate,
	})
	if err != nil {
		fmt.Fprintf(stderr, "vaultsite s3-deploy: %v\n", err)
		return 1
	}
	fmt.Fprintln(stderr, cfg.BaseURL)
	return 0
}

// Allow command tests to substitute Cloudflare access.
var cloudflareDeploy = cloudflare.Deploy

// Allow command tests to substitute probes of the live site.
var cloudflareHealth = cloudflare.Health

// checkCloudflare probes the site that Cloudflare serves.
func checkCloudflare(ctx context.Context, dir string, stdout, stderr io.Writer) int {
	cfg := site.Load(dir, diag.New(stderr))
	if cfg == nil {
		return 1
	}
	if cfg.Cloudflare == nil {
		fmt.Fprintf(stderr, "vaultsite cf-health: %s has no cloudflare settings\n", site.File)
		return 1
	}
	if n := cloudflareHealth(ctx, cfg, stdout); n > 0 {
		fmt.Fprintf(stderr, "vaultsite cf-health: %d problems\n", n)
		return 1
	}
	return 0
}

func deployCloudflare(ctx context.Context, o deployOptions, stderr io.Writer) int {
	cfg := site.Load(o.dir, diag.New(stderr))
	if cfg == nil {
		return 1
	}
	if cfg.Cloudflare == nil {
		fmt.Fprintf(stderr, "vaultsite cf-deploy: %s has no cloudflare settings; to deploy to S3, use vaultsite s3-deploy\n", site.File)
		return 1
	}
	res := buildToDeploy(ctx, "cf-deploy", build.Options{Config: cfg, MediaBase: cfg.Cloudflare.Media.BaseURL(), Verbose: o.verbose, Output: stderr})
	if res == nil {
		return 1
	}
	u, err := cloudflareDeploy(ctx, cfg, res.Images, res.Resources, deploy.Options{DryRun: o.dryRun, Force: o.force, Log: stderr})
	if err != nil {
		fmt.Fprintf(stderr, "vaultsite cf-deploy: %v\n", err)
		return 1
	}
	if u != "" {
		fmt.Fprintln(stderr, u)
	}
	return 0
}
