// Package build renders a site into an in-memory resource map.
// Validation, preview, and deployment consume that map directly.
package build

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/garyburd/vaultsite/assets"
	"github.com/garyburd/vaultsite/content"
	"github.com/garyburd/vaultsite/diag"
	"github.com/garyburd/vaultsite/images"
	"github.com/garyburd/vaultsite/markdown"
	"github.com/garyburd/vaultsite/resource"
	"github.com/garyburd/vaultsite/site"
	"github.com/garyburd/vaultsite/tmpl"
	"github.com/garyburd/vaultsite/urlpath"
)

const (
	cacheFile = site.StateDir + "/cache.json"
	htmlType  = "text/html; charset=utf-8"
)

// Options controls a build.
type Options struct {
	// Config is the site's configuration.
	Config *site.Config
	// Drafts includes draft notes.
	Drafts bool
	// MediaBase is the URL, ending in "/", that images are served under, such
	// as "https://media.example.com/site/". It replaces resource.MediaPrefix
	// in pages; Result.Images keeps the paths under MediaPrefix. Empty serves
	// images from the site itself.
	MediaBase string
	// Verbose writes a line for each resource to Output.
	Verbose bool
	// Output receives diagnostics and verbose resource lines. Nil discards them.
	Output io.Writer
	// Now is the time exposed to templates; zero uses the build's start time.
	Now time.Time
}

// Result is the output of a build.
type Result struct {
	// Resources contains partial output on failure, suitable only for preview.
	Resources *resource.Map
	// Images holds the images that notes use. It too is partial on failure.
	Images images.Map

	rep *diag.Reporter
}

// Failed reports whether there are errors, or any diagnostics when strict is true.
func (r *Result) Failed(strict bool) bool {
	return r.rep.Failed(strict)
}

type builder struct {
	ctx    context.Context
	cfg    *site.Config
	rep    *diag.Reporter
	m      *resource.Map
	media  images.Map
	index  *content.Index
	images *images.Publisher
	sets   *tmpl.Sets
	parser *markdown.Parser

	// published prevents registering a referenced content file more than once.
	published map[string]bool
	// ids retains each note's HTML IDs, the targets of fragment links,
	// after its body is discarded.
	ids       map[string][]string
	fragLinks []fragLink
	siteLinks []siteLink
	redirects []redirect
}

// Run builds the site and writes diagnostics to opts.Output. It continues
// after independent errors and always returns a Result. Failed builds include
// partial output for preview. Cancellation fails the build.
func Run(ctx context.Context, opts Options) *Result {
	if opts.Now.IsZero() {
		opts.Now = time.Now()
	}
	if opts.MediaBase == "" {
		opts.MediaBase = resource.MediaPrefix
	}
	rep := diag.New(opts.Output)
	res := &Result{Resources: resource.NewMap(), Images: images.Map{}, rep: rep}
	run(ctx, opts, rep, res)
	if ctx.Err() != nil {
		rep.Errorf(diag.Pos{}, "build canceled")
	}
	if opts.Verbose && opts.Output != nil {
		for r := range res.Resources.All() {
			fmt.Fprintf(opts.Output, "File %s -> %s\n", r.Source, r.Path)
		}
		for m := range res.Images.All() {
			fmt.Fprintf(opts.Output, "File %s -> %s\n", m.Source, m.Path)
		}
	}
	return res
}

// run builds the site into res. Metadata is final before rendering, so
// queries do not depend on render order; rendering must not change it. Note
// URLs are reserved first for consistent collision detection. Only IDs are
// kept after rendering each body, and links are checked once all targets are
// known.
func run(ctx context.Context, opts Options, rep *diag.Reporter, res *Result) {
	cfg := opts.Config
	copts := content.SiteOptions(cfg)
	copts.Drafts = opts.Drafts
	index, err := content.Scan(copts, rep)
	if err != nil {
		rep.Error(diag.Pos{Path: site.ContentDir}, err)
		return
	}
	if len(index.Notes()) == 0 {
		// Deploying an empty site would delete the published one.
		rep.Errorf(diag.Pos{Path: site.ContentDir}, "no notes to publish")
	}
	b := &builder{
		ctx:       ctx,
		cfg:       cfg,
		rep:       rep,
		m:         res.Resources,
		media:     res.Images,
		index:     index,
		published: make(map[string]bool),
		ids:       make(map[string][]string),
		parser:    markdown.New(markdown.Options{Figures: cfg.Figures}),
	}

	reserved := make(map[*content.Note]*resource.Resource)
	for _, n := range index.Notes() {
		r, err := b.m.Reserve(n.URL, content.Name(n.Path))
		if err != nil {
			rep.Error(diag.Pos{Path: content.Name(n.Path)}, err)
			continue
		}
		reserved[n] = r
	}
	b.static()

	b.images = images.NewPublisher(filepath.Join(cfg.Dir, filepath.FromSlash(cacheFile)), cfg.Quality, opts.MediaBase, b.media, rep)
	// Unrelated build errors must not discard reusable image metadata.
	defer func() {
		err := b.images.SaveCache(func(contentPath string) bool {
			_, status := index.Lookup(contentPath)
			// Keep the metadata of an archive on an unplugged drive.
			return status == content.Found || status == content.MountMissing
		})
		if err != nil {
			rep.Error(diag.Pos{Path: cacheFile}, err)
		}
	}()

	env := &tmpl.Env{
		Site:   &tmpl.Site{BaseURL: cfg.BaseURL, Params: cfg.Params},
		Index:  index,
		Assets: assets.NewPublisher(filepath.Join(cfg.Dir, site.AssetsDir), b.m, rep),
		Now:    opts.Now,
	}
	b.sets, err = tmpl.Load(filepath.Join(cfg.Dir, site.TemplatesDir), env, rep)
	if err != nil {
		rep.Error(diag.Pos{Path: site.TemplatesDir}, err)
		return
	}
	b.sets.RunBuild(b, rep)

	for _, n := range index.Notes() {
		if ctx.Err() != nil {
			return
		}
		if r := reserved[n]; r != nil {
			b.renderNote(n, r)
		}
	}

	b.checkFragments()
	b.checkSiteLinks()
}

// static includes dot-prefixed paths such as .well-known/.
func (b *builder) static() {
	root := filepath.Join(b.cfg.Dir, site.StaticDir)
	if _, err := os.Lstat(root); errors.Is(err, fs.ErrNotExist) {
		return
	}
	// WalkDir does not follow a symbolic link at its root. A link to a missing
	// directory is an error, since deploying would delete the static files.
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		b.rep.Error(diag.Pos{Path: site.StaticDir}, err)
		return
	}
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		name := site.StaticDir + "/" + rel
		// Follow file symlinks; WalkDir does not enter directory symlinks.
		info, err := os.Stat(p)
		if err != nil {
			b.rep.Error(diag.Pos{Path: name}, err)
			return nil
		}
		if !info.Mode().IsRegular() {
			if info.IsDir() {
				b.rep.Warnf(diag.Pos{Path: name}, "symbolic link to a directory skipped")
			}
			return nil
		}
		u := "/" + rel
		if path.Base(rel) == "index.html" {
			u = strings.TrimSuffix(u, "index.html")
		}
		b.addFile(name, urlpath.Encode(u), p, info.Size(), info.ModTime())
		return nil
	})
	if err != nil {
		b.rep.Error(diag.Pos{Path: site.StaticDir}, err)
	}
}

// addFile reads bytes only when the extension cannot determine the content type.
func (b *builder) addFile(name, url, source string, size int64, modTime time.Time) {
	ct := resource.TypeByExtension(resource.Ext(name))
	if ct == "" {
		head := make([]byte, 512)
		if f, err := os.Open(source); err == nil {
			n, _ := io.ReadFull(f, head)
			f.Close()
			head = head[:n]
		} else {
			head = nil
		}
		ct = http.DetectContentType(head)
	}
	r, err := b.m.Reserve(url, name)
	if err == nil {
		err = r.Fill(ct, resource.File{Path: source, Size: size, ModTime: modTime})
	}
	if err != nil {
		b.rep.Error(diag.Pos{Path: name}, err)
	}
}

func (b *builder) renderNote(n *content.Note, r *resource.Resource) {
	name := content.Name(n.Path)
	pos := diag.Pos{Path: name}
	set, ok := b.sets.Lookup(n.Template)
	switch {
	case !ok:
		b.rep.Errorf(pos, "template %q is not a file in %s/", n.Template, site.TemplatesDir)
		return
	case !set.HTML():
		b.rep.Errorf(pos, "template %q is not an HTML template; a note is rendered with one", n.Template)
		return
	}
	body, err := n.Body()
	if err != nil {
		b.rep.Error(pos, err)
		return
	}
	doc := b.parser.Convert(body, markdown.Note{Path: name, BodyLine: n.BodyLine}, &resolver{b: b, note: n, name: name}, b.rep)
	// Keep IDs on template failure to avoid spurious broken-link warnings.
	b.ids[n.Path] = doc.IDs

	var buf bytes.Buffer
	if err := set.Execute(&buf, b.sets.NoteContext(n, doc.Outline, doc.HTML)); err != nil {
		b.templateError(err, "rendering "+name)
		return
	}
	err = b.checkTokens(n.URL, buf.Bytes())
	if err == nil {
		err = r.Fill(htmlType, resource.Bytes(buf.Bytes()))
	}
	if err != nil {
		b.rep.Error(pos, err)
	}
}

// templateError reports err with the output being rendered. ErrReported is ignored.
func (b *builder) templateError(err error, doing string) {
	if errors.Is(err, tmpl.ErrReported) {
		return
	}
	if te, ok := errors.AsType[*tmpl.Error](err); ok {
		b.rep.Errorf(te.Pos, "%s (%s)", te.Message, doing)
		return
	}
	b.rep.Errorf(diag.Pos{}, "%v (%s)", err, doing)
}
