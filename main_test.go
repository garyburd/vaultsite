package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/garyburd/vaultsite/aws"
	"github.com/garyburd/vaultsite/build"
	"github.com/garyburd/vaultsite/deploy"
	"github.com/garyburd/vaultsite/images"
	"github.com/garyburd/vaultsite/resource"
	"github.com/garyburd/vaultsite/site"
)

func newSite(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(sitePath(name)))
		if strings.HasSuffix(name, "/") {
			if err := os.MkdirAll(p, 0o755); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// sitePath maps a fixture name to a path relative to the site root:
// site.yaml and names in templates/, static/, and assets/ stay at the root,
// and other names are in content/.
func sitePath(name string) string {
	first, _, _ := strings.Cut(name, "/")
	switch first {
	case "site.yaml", "templates", "static", "assets":
		return name
	}
	return "content/" + name
}

func TestRun(t *testing.T) {
	good := map[string]string{
		"site.yaml":               "base_url: https://example.com\n",
		"index.md":                "---\ntitle: Home\n---\nHello.",
		"templates/_default.html": "{{.Content}}",
	}
	warns, bad, badConfig := maps.Clone(good), maps.Clone(good), maps.Clone(good)
	warns["index.md"] = "---\ntitle: Home\n---\n[x](missing.md)"
	bad["index.md"] = "---\ntitle: Home\ndate: nonsense\n---\n"
	badConfig["site.yaml"] = "nope: 1\n"

	secrets := map[string]string{
		"site.yaml":      "base_url: https://example.com\nsecret_key: 4F0C2A9E-7B31-4D58-A6E2-93D1B85C7F04\n",
		"index.md":       "---\ntitle: Home\n---\n",
		"trips/index.md": "---\ntitle: Trips\nvaultsite: {secret: \"1\"}\n---\n",
		"trips/day1.md":  "---\ntitle: Day one\n---\n",
		"trips/map.pdf":  "pdf",
		"wip.md":         "---\nvaultsite: {draft: true}\n---\n",
	}
	noKey := maps.Clone(secrets)
	noKey["site.yaml"] = "base_url: https://example.com\n"
	const (
		trips      = "https://example.com/trips~h7amyetqhidc2r7m3egqaajy/"
		unresolved = `content/index.md:4: warning: unresolved link "missing.md"`
		notNote    = " is not the content path of a published note\n"
	)

	tests := []struct {
		name  string
		files map[string]string // if not nil, a site whose directory is the last argument
		args  []string
		want  int
		// The output contains these; "" means no output.
		stdout, stderr string
	}{
		{"check", good, []string{"check"}, 0, "", ""},
		{"check strict", good, []string{"check", "-strict"}, 0, "", ""},
		{"check verbose", good, []string{"-v", "check"}, 0, "", "File content/index.md -> /\n"},
		{"check warning", warns, []string{"check"}, 0, "", unresolved},
		{"check warning strict", warns, []string{"check", "-strict"}, 1, "", unresolved},
		{"check error", bad, []string{"check"}, 1, "", `content/index.md:3: date: "nonsense" is not a date`},
		{"check configuration error", badConfig, []string{"check"}, 1, "", `site.yaml:1: unknown key "nope"`},
		{"check missing directory", nil, []string{"check", "nowhere"}, 1, "", "nowhere is not a directory"},
		{"check no site", map[string]string{"a.md": ""}, []string{"check"}, 1, "", "no site found"},

		{"no command", nil, nil, 2, "", "usage: vaultsite"},
		{"unknown command", nil, []string{"publish"}, 2, "", `unknown command "publish"`},
		{"two directories", nil, []string{"check", "a", "b"}, 2, "", "more than one directory given"},
		{"unknown command flag", nil, []string{"check", "-nope"}, 2, "", "flag provided but not defined"},
		{"unknown global flag", nil, []string{"-x", "check"}, 2, "", "flag provided but not defined"},

		{"url", secrets, []string{"url", "index.md"}, 0, "https://example.com/\n", ""},
		{"url secret index", secrets, []string{"url", "trips/index.md"}, 0, trips + "\n", ""},
		{"url under a secret", secrets, []string{"url", "trips/day1.md"}, 0, trips + "day1/\n", ""},
		{"url file", secrets, []string{"url", "trips/map.pdf"}, 1, "", `vaultsite url: "trips/map.pdf"` + notNote},
		{"url draft", secrets, []string{"url", "wip.md"}, 1, "", `vaultsite url: "wip.md"` + notNote},
		{"url missing", secrets, []string{"url", "nope.md"}, 1, "", `vaultsite url: "nope.md"` + notNote},
		{"url without a key", noKey, []string{"url", "trips/index.md"}, 1, "", "content/trips/index.md:3: vaultsite.secret needs secret_key in site.yaml\n"},
		{"url without a path", nil, []string{"url"}, 2, "", "want a note's content path"},
		{"url with three arguments", nil, []string{"url", "a.md", "b", "c"}, 2, "", "want a note's content path"},

		{"builtin list", nil, []string{"builtin"}, 0, "$gallery.css\n$gallery.js\n", ""},
		{"builtin", nil, []string{"builtin", "$gallery.css"}, 0, ".gallery", ""},
		{"builtin without $", nil, []string{"builtin", "gallery.js"}, 0, "lightbox", ""},
		{"builtin unknown", nil, []string{"builtin", "nope.css"}, 1, "", `no built-in asset "$nope.css"`},
		{"builtin path", nil, []string{"builtin", "../main.go"}, 1, "", "no built-in asset"},
		{"two builtins", nil, []string{"builtin", "a", "b"}, 2, "", "more than one asset named"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args := tt.args
			if tt.files != nil {
				args = append(slices.Clip(args), newSite(t, tt.files))
			}
			var stdout, stderr bytes.Buffer
			if got := run(context.Background(), args, &stdout, &stderr); got != tt.want {
				t.Errorf("exit status = %d, want %d", got, tt.want)
			}
			check := func(name, got, want string) {
				if want == "" && got != "" || !strings.Contains(got, want) {
					t.Errorf("%s = %q, want %q", name, got, want)
				}
			}
			check("stdout", stdout.String(), tt.stdout)
			check("stderr", stderr.String(), tt.stderr)
		})
	}
}

func TestCheckDefaultsToCurrentDirectory(t *testing.T) {
	dir := newSite(t, map[string]string{
		"site.yaml":               "base_url: https://example.com\n",
		"templates/_default.html": "x",
		"index.md":                "---\ntitle: Home\n---\n",
		"Daily/":                  "",
	})
	t.Chdir(filepath.Join(dir, "content", "Daily"))
	var stderr bytes.Buffer
	if got := run(context.Background(), []string{"check"}, io.Discard, &stderr); got != 0 {
		t.Errorf("exit status = %d\n%s", got, &stderr)
	}
}

// syncBuffer permits concurrent server writes and test reads.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

var servingAt = regexp.MustCompile(`Serving .* at (http://127\.0\.0\.1:\d+/)`)

func TestServe(t *testing.T) {
	dir := newSite(t, map[string]string{
		"site.yaml":               "base_url: https://example.com\n",
		"index.md":                "---\ntitle: Home\n---\nHello [x](missing.md).",
		"wip.md":                  "---\ntitle: WIP\nvaultsite: {draft: true}\n---\nDraft.",
		"templates/_default.html": "<main>{{.Content}}</main>",
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stderr syncBuffer
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, []string{"serve", "-addr", "127.0.0.1:0", "-drafts", dir}, io.Discard, &stderr)
	}()

	var base string
	for deadline := time.Now().Add(10 * time.Second); base == ""; {
		if m := servingAt.FindStringSubmatch(stderr.String()); m != nil {
			base = m[1]
		} else if time.Now().After(deadline) {
			t.Fatalf("the server did not start:\n%s", stderr.String())
		} else {
			time.Sleep(5 * time.Millisecond)
		}
	}
	fetch := func(path string) (int, string) {
		t.Helper()
		resp, err := http.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, body := fetch(""); code != 200 || !strings.Contains(body, "<main><p>Hello") || !strings.Contains(body, "vaultsite-reload") {
		t.Errorf("GET /: %d\n%s", code, body)
	}
	if code, body := fetch("wip/"); code != 200 || !strings.Contains(body, "Draft.") {
		t.Errorf("GET /wip/ with -drafts: %d\n%s", code, body)
	}
	if code, _ := fetch("nope/"); code != 404 {
		t.Errorf("GET /nope/: %d", code)
	}
	if !strings.Contains(stderr.String(), `content/index.md:4: warning: unresolved link "missing.md"`) {
		t.Errorf("stderr:\n%s", stderr.String())
	}

	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("exit status = %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the server did not stop")
	}
}

func TestServeFailedBuild(t *testing.T) {
	dir := newSite(t, map[string]string{"site.yaml": "nope: 1\n"})
	ctx, cancel := context.WithCancel(context.Background())
	var stderr syncBuffer
	done := make(chan int, 1)
	go func() { done <- run(ctx, []string{"serve", "-addr", "127.0.0.1:0", dir}, io.Discard, &stderr) }()
	for deadline := time.Now().Add(10 * time.Second); !servingAt.MatchString(stderr.String()); {
		if time.Now().After(deadline) {
			t.Fatalf("the server did not start:\n%s", stderr.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	if out := stderr.String(); !strings.Contains(out, "The build failed. Serving what was built; fix the errors and press Reload") || !strings.Contains(out, `site.yaml:1: unknown key "nope"`) {
		t.Errorf("stderr:\n%s", out)
	}
}

func TestServeShutdownWaitsForBuild(t *testing.T) {
	dir := newSite(t, map[string]string{
		"site.yaml":               "base_url: https://example.com\n",
		"index.md":                "---\ntitle: Home\n---\nHello.",
		"templates/_default.html": "<main>{{.Content}}</main>",
	})
	started := make(chan struct{})
	canceled := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	doRelease := func() { releaseOnce.Do(func() { close(release) }) }
	var calls int
	old := buildRun
	defer func() { buildRun = old }()
	buildRun = func(ctx context.Context, opts build.Options) *build.Result {
		calls++
		if calls == 1 {
			return build.Run(ctx, opts)
		}
		close(started)
		<-ctx.Done()
		close(canceled)
		<-release
		return build.Run(ctx, opts)
	}

	ctx, cancel := context.WithCancel(context.Background())
	var stderr syncBuffer
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, []string{"serve", "-addr", "127.0.0.1:0", dir}, io.Discard, &stderr)
	}()
	stopped := false
	defer func() {
		cancel()
		doRelease()
		if !stopped {
			<-done
		}
	}()

	var base string
	for deadline := time.Now().Add(10 * time.Second); base == ""; {
		if m := servingAt.FindStringSubmatch(stderr.String()); m != nil {
			base = m[1]
		} else if time.Now().After(deadline) {
			t.Fatalf("the server did not start:\n%s", stderr.String())
		} else {
			time.Sleep(5 * time.Millisecond)
		}
	}
	resp, err := http.Get(base)
	if err != nil {
		t.Fatal(err)
	}
	page, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	m := regexp.MustCompile(`id="vaultsite-reload" href="(/[^"]+)"`).FindSubmatch(page)
	if m == nil {
		t.Fatalf("no reload link in %q", page)
	}

	go func() {
		r, err := http.Get(strings.TrimSuffix(base, "/") + string(m[1]) + "/events")
		if err == nil {
			r.Body.Close()
		}
	}()

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("reload did not start")
	}
	cancel()
	select {
	case <-canceled:
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown did not cancel the reload build")
	}
	select {
	case code := <-done:
		stopped = true
		t.Fatalf("serve exited (%d) before the canceled build finished", code)
	case <-time.After(20 * time.Millisecond):
	}
	doRelease()
	select {
	case code := <-done:
		stopped = true
		if code != 0 {
			t.Errorf("exit status = %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the server did not stop after the build finished")
	}
}

func TestServeAddressInUse(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var stderr bytes.Buffer
	if got := run(context.Background(), []string{"serve", "-addr", ln.Addr().String(), t.TempDir()}, io.Discard, &stderr); got != 1 {
		t.Errorf("exit status = %d, want 1\n%s", got, &stderr)
	}
	if !strings.Contains(stderr.String(), "vaultsite serve: ") {
		t.Errorf("stderr = %q", &stderr)
	}
}

func TestDeployS3(t *testing.T) {
	files := map[string]string{
		"site.yaml":               "base_url: https://example.com\n",
		"index.md":                "---\ntitle: Home\n---\nHello.",
		"templates/_default.html": "<main>{{.Content}}</main>",
		"static/robots.txt":       "User-agent: *\n",
	}
	failed := map[string]string{
		"site.yaml":               "base_url: https://example.com\n",
		"index.md":                "---\ntitle: Home\ndate: nonsense\n---\n",
		"templates/_default.html": "x",
	}
	tests := []struct {
		name       string
		files      map[string]string
		flags      []string
		err        error // from the deployment
		want       int
		deployed   bool
		invalidate bool
		stderr     string // the end of the output
	}{
		{"deploy", files, nil, nil, 0, true, true, "https://example.com\n"},
		{"flags", files, []string{"-n", "-f", "-i=false"}, nil, 0, true, false, "https://example.com\n"},
		{"failure", files, nil, errors.New("no such bucket"), 1, true, true, "vaultsite s3-deploy: no such bucket\n"},
		{"failed build", failed, nil, nil, 1, false, false, "vaultsite s3-deploy: the build failed; nothing was deployed\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var m *resource.Map
			var opts aws.Options
			var bucket string
			old := s3Deploy
			defer func() { s3Deploy = old }()
			s3Deploy = func(_ context.Context, cfg *site.Config, _ images.Map, gotMap *resource.Map, gotOpts aws.Options) error {
				m, opts, bucket = gotMap, gotOpts, cfg.S3.Bucket
				return tt.err
			}

			args := append([]string{"s3-deploy"}, tt.flags...)
			var stderr bytes.Buffer
			if got := run(context.Background(), append(args, newSite(t, tt.files)), io.Discard, &stderr); got != tt.want || !strings.HasSuffix(stderr.String(), tt.stderr) {
				t.Errorf("exit status %d, want %d with %q:\n%s", got, tt.want, tt.stderr, &stderr)
			}
			if (m != nil) != tt.deployed {
				t.Fatalf("deployed = %v, want %v", m != nil, tt.deployed)
			}
			if !tt.deployed {
				return
			}
			if page := string(m.ByKey("index.html").Content.(resource.Bytes)); page != "<main><p>Hello.</p>\n</main>" {
				t.Errorf("page = %q", page)
			}
			if ct := m.ByKey("robots.txt").ContentType; ct != "text/plain; charset=utf-8" {
				t.Errorf("robots.txt has type %q", ct)
			}
			if set := tt.flags != nil; bucket != "example.com" || opts.DryRun != set || opts.Force != set || opts.Invalidate != tt.invalidate || opts.Log == nil {
				t.Errorf("bucket %q, options = %+v", bucket, opts)
			}
		})
	}
}

func TestInvalidate(t *testing.T) {
	files := map[string]string{"site.yaml": "base_url: https://example.com\n"}
	tests := []struct {
		name   string
		files  map[string]string
		err    error // from the invalidation
		status int
		want   string // in the output
	}{
		{"invalidated", files, nil, 0, "I /* (request INV)\n"},
		{"failure", files, errors.New("no CloudFront distribution serves this site"), 1, "vaultsite s3-invalidate: no CloudFront distribution serves this site\n"},
		{"bad configuration", map[string]string{"site.yaml": "nope: 1\n"}, nil, 1, `site.yaml:1: unknown key "nope"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			old := s3Invalidate
			defer func() { s3Invalidate = old }()
			s3Invalidate = func(_ context.Context, cfg *site.Config, log io.Writer) error {
				if tt.err == nil {
					fmt.Fprintln(log, "I /* (request INV)")
				}
				return tt.err
			}
			var stderr bytes.Buffer
			if got := run(context.Background(), []string{"s3-invalidate", newSite(t, tt.files)}, io.Discard, &stderr); got != tt.status || !strings.Contains(stderr.String(), tt.want) {
				t.Errorf("status = %d, want %d with %q:\n%s", got, tt.status, tt.want, &stderr)
			}
		})
	}
}

// cloudflareFiles is a site with Cloudflare settings. s3Files is one without.
var (
	cloudflareFiles = map[string]string{
		"site.yaml":               "base_url: https://example.com\ncloudflare:\n  media: {bucket: shared, url: https://media.example.com}\n",
		"index.md":                "---\ntitle: Home\n---\n![a](a.svg)",
		"a.svg":                   `<svg width="1" height="1"></svg>`,
		"templates/_default.html": "<main>{{.Content}}</main>",
	}
	s3Files = map[string]string{"site.yaml": "base_url: https://example.com\n"}
)

func TestDeployCloudflare(t *testing.T) {
	tests := []struct {
		name     string
		files    map[string]string
		flags    []string
		err      error // from the deployment
		want     int
		deployed bool
		stderr   string // the end of the output
	}{
		{"deploy", cloudflareFiles, nil, nil, 0, true, "https://example-com.acct.workers.dev\n"},
		{"flags", cloudflareFiles, []string{"-n", "-f"}, nil, 0, true, "https://example-com.acct.workers.dev\n"},
		{"failure", cloudflareFiles, nil, errors.New("no such bucket"), 1, true, "vaultsite cf-deploy: no such bucket\n"},
		// A site set up for S3 must not deploy to Cloudflare by accident.
		{"S3 site", s3Files, nil, nil, 1, false, "use vaultsite s3-deploy\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var m *resource.Map
			var opts deploy.Options
			old := cloudflareDeploy
			defer func() { cloudflareDeploy = old }()
			cloudflareDeploy = func(_ context.Context, _ *site.Config, _ images.Map, gotMap *resource.Map, gotOpts deploy.Options) (string, error) {
				m, opts = gotMap, gotOpts
				return "https://example-com.acct.workers.dev", tt.err
			}

			args := append([]string{"cf-deploy"}, tt.flags...)
			var stderr bytes.Buffer
			if got := run(context.Background(), append(args, newSite(t, tt.files)), io.Discard, &stderr); got != tt.want || !strings.HasSuffix(stderr.String(), tt.stderr) {
				t.Errorf("exit status %d, want %d with %q:\n%s", got, tt.want, tt.stderr, &stderr)
			}
			if (m != nil) != tt.deployed {
				t.Fatalf("deployed = %v, want %v", m != nil, tt.deployed)
			}
			if !tt.deployed {
				return
			}
			if page := string(m.ByKey("index.html").Content.(resource.Bytes)); !strings.Contains(page, `src="https://media.example.com/example.com/`) {
				t.Errorf("the page does not use the media URL:\n%s", page)
			}
			if set := tt.flags != nil; opts.DryRun != set || opts.Force != set || opts.Log == nil {
				t.Errorf("options = %+v", opts)
			}
		})
	}
}

func TestHealthCloudflare(t *testing.T) {
	const ok = "ok    https://media.example.com\n"
	tests := []struct {
		name           string
		files          map[string]string
		problems, want int
		stdout, stderr string
	}{
		{"healthy", cloudflareFiles, 0, 0, ok, ""},
		{"problems", cloudflareFiles, 2, 1, ok, "vaultsite cf-health: 2 problems\n"},
		{"S3 site", s3Files, 0, 1, "", "has no cloudflare settings"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			old := cloudflareHealth
			defer func() { cloudflareHealth = old }()
			cloudflareHealth = func(_ context.Context, cfg *site.Config, log io.Writer) int {
				fmt.Fprintln(log, "ok    "+cfg.Cloudflare.Media.URL)
				return tt.problems
			}
			var stdout, stderr bytes.Buffer
			if got := run(context.Background(), []string{"cf-health", newSite(t, tt.files)}, &stdout, &stderr); got != tt.want {
				t.Errorf("exit status = %d, want %d", got, tt.want)
			}
			if stdout.String() != tt.stdout {
				t.Errorf("stdout = %q, want %q", &stdout, tt.stdout)
			}
			if tt.stderr == "" && stderr.Len() != 0 || !strings.Contains(stderr.String(), tt.stderr) {
				t.Errorf("stderr = %q, want %q", &stderr, tt.stderr)
			}
		})
	}
}
