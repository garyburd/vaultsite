package site

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/garyburd/vaultsite/diag"
)

// writeSite creates a site and returns its root. Names are relative to the
// root; a trailing "/" creates a directory.
func writeSite(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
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

func load(t *testing.T, files map[string]string) (*Config, string) {
	t.Helper()
	var out bytes.Buffer
	cfg := Load(writeSite(t, files), diag.New(&out))
	return cfg, out.String()
}

func TestConfig(t *testing.T) {
	const (
		base  = "base_url: https://example.com\n"
		media = "  media: {bucket: b, url: https://media.example.com}\n"
	)
	// with returns the default configuration, changed by f.
	with := func(f func(c *Config)) *Config {
		c := &Config{BaseURL: "https://example.com", Figures: true, Quality: 87, S3: S3{Bucket: "example.com"}}
		if f != nil {
			f(c)
		}
		return c
	}
	noFigures := with(func(c *Config) { c.Figures = false })
	tests := []struct {
		name, yaml string
		want       *Config
	}{
		{"minimal", base, with(nil)},
		{"null values", base + "params:\nexclude:\ns3:\n", with(nil)},
		{"full", base + `params:
  author: Gary
  links:
    - name: a
markdown:
  figures: false
exclude: ["Templates/**", "Daily/**"]
images:
  quality: 60
serve:
  not_found: /error.html
s3:
  bucket: other-bucket
  region: us-west-2
  cloudfront_distribution_id: E123ABC
`, &Config{
			BaseURL: "https://example.com",
			Params:  map[string]any{"author": "Gary", "links": []any{map[string]any{"name": "a"}}},
			Exclude: []string{"Templates/**", "Daily/**"},
			Quality: 60,
			Serve:   Serve{NotFound: "/error.html"},
			S3: S3{
				Bucket:         "other-bucket",
				Region:         "us-west-2",
				DistributionID: "E123ABC",
			},
		}},
		{"figures true", base + "markdown: {figures: true}\n", with(nil)},
		{"figures TRUE", base + "markdown: {figures: TRUE}\n", with(nil)},
		{"figures True", base + "markdown: {figures: True}\n", with(nil)},
		{"figures false", base + "markdown: {figures: false}\n", noFigures},
		{"figures FALSE", base + "markdown: {figures: FALSE}\n", noFigures},
		{"cloudflare defaults", "cloudflare:\n" + media + "base_url: https://WWW.Example.com:8443\n", with(func(c *Config) {
			c.BaseURL, c.S3.Bucket = "https://WWW.Example.com:8443", "WWW.Example.com"
			c.Cloudflare = &Cloudflare{Worker: "www-example-com", Media: Media{Bucket: "b", URL: "https://media.example.com", Prefix: "www.example.com"}}
		})},
		{"cloudflare", base + "cloudflare:\n  account_id: 0123456789abcdef0123456789abcdef\n  worker: my-site\n  media: {bucket: b, url: https://media.example.com, prefix: my_site}\n", with(func(c *Config) {
			c.Cloudflare = &Cloudflare{AccountID: "0123456789abcdef0123456789abcdef", Worker: "my-site", Media: Media{Bucket: "b", URL: "https://media.example.com", Prefix: "my_site"}}
		})},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, out := load(t, map[string]string{"site.yaml": tt.yaml})
			if cfg == nil || out != "" {
				t.Fatalf("Load = %+v, diagnostics:\n%s", cfg, out)
			}
			if want := filepath.Join(cfg.Dir, "content"); cfg.ContentRoot() != want {
				t.Errorf("ContentRoot = %q, want %q", cfg.ContentRoot(), want)
			}
			cfg.Dir = ""
			if !reflect.DeepEqual(cfg, tt.want) {
				t.Errorf("Config = %+v\nwant %+v", cfg, tt.want)
			}
		})
	}
}

func TestMediaBaseURL(t *testing.T) {
	m := &Media{URL: "https://media.example.com", Prefix: "example.com"}
	if got, want := m.BaseURL(), "https://media.example.com/example.com/"; got != want {
		t.Errorf("BaseURL = %s, want %s", got, want)
	}
}

func TestErrors(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		want []string // each must be a line of the output
	}{
		{"unknown key", "base_url: https://example.com\ntitle: x\n", []string{`site.yaml:2: unknown key "title"`}},
		{"unknown nested key", "base_url: https://example.com\ns3:\n  buckets: x\n", []string{`site.yaml:3: unknown key "s3.buckets"`}},
		{"duplicate key", "base_url: https://example.com\nexclude: []\nexclude: []\n", []string{`site.yaml:3: duplicate key "exclude"`}},
		{"missing base_url", "params: {a: 1}\n", []string{"site.yaml: base_url is required"}},
		{"empty file", "", []string{"site.yaml: base_url is required"}},
		{"not a mapping", "- a\n- b\n", []string{"site.yaml:1: site.yaml must be a mapping of keys to values"}},
		{"syntax", "base_url: https://example.com\nexclude: [a, b\nparams: x\n", []string{"site.yaml:3: did not find expected ',' or ']'"}},
		{"base_url type", "base_url: 12\n", []string{"site.yaml:1: base_url must be a string"}},
		{"base_url scheme", "base_url: example.com\n", []string{"site.yaml:1: base_url must start with http:// or https://"}},
		{"base_url slash", "base_url: https://example.com/\n", []string{"site.yaml:1: base_url must not end with a slash"}},
		{"base_url path", "base_url: https://example.com/blog\n", []string{"site.yaml:1: base_url must not have a path, query, or fragment: it must be the root of a host"}},
		{"base_url query", "base_url: https://example.com?x=1\n", []string{"site.yaml:1: base_url must not have a path, query, or fragment: it must be the root of a host"}},
		{"quality low", "base_url: https://example.com\nimages:\n  quality: 0\n", []string{"site.yaml:3: images.quality must be a whole number from 1 to 100"}},
		{"quality high", "base_url: https://example.com\nimages: {quality: 101}\n", []string{"site.yaml:2: images.quality must be a whole number from 1 to 100"}},
		{"quality type", "base_url: https://example.com\nimages: {quality: \"87\"}\n", []string{"site.yaml:2: images.quality must be a whole number from 1 to 100"}},
		{"figures type", "base_url: https://example.com\nmarkdown: {figures: \"yes\"}\n", []string{"site.yaml:2: markdown.figures must be true or false"}},
		{"not_found type", "base_url: https://example.com\nserve: {not_found: 404}\n", []string{"site.yaml:2: serve.not_found must be a string"}},
		{"not_found relative", "base_url: https://example.com\nserve: {not_found: error.html}\n", []string{`site.yaml:2: serve.not_found "error.html" is not a site URL: URL does not start with "/"`}},
		{"exclude type", "base_url: https://example.com\nexclude: Templates\n", []string{"site.yaml:2: exclude must be a list of strings"}},
		{"exclude element", "base_url: https://example.com\nexclude:\n  - a\n  - 7\n", []string{"site.yaml:4: exclude must be a list of strings"}},
		{"exclude pattern", "base_url: https://example.com\nexclude: [\"a[\"]\n", []string{`site.yaml:2: exclude pattern "a[" is malformed`}},
		{"cloudflare media", "base_url: https://example.com\ncloudflare: {worker: w}\n", []string{"site.yaml:2: cloudflare.media.bucket is required", "site.yaml:2: cloudflare.media.url is required"}},
		{"cloudflare media after another error", "title: x\nbase_url: https://example.com\ncloudflare: {worker: w}\n", []string{`site.yaml:1: unknown key "title"`, "site.yaml:3: cloudflare.media.bucket is required", "site.yaml:3: cloudflare.media.url is required"}},
		{"cloudflare media url", "base_url: https://example.com\ncloudflare:\n  media: {bucket: b, url: https://m.example.com/x}\n", []string{"site.yaml:3: cloudflare.media.url must not have a path, query, or fragment: it must be the root of a host"}},
		{"cloudflare media host", "base_url: https://example.com\ncloudflare:\n  media: {bucket: b, url: https://example.com}\n", []string{"site.yaml: cloudflare.media.url and base_url must have different hosts: the Worker does not serve media"}},
		{"cloudflare prefix", "base_url: https://example.com\ncloudflare:\n  media: {bucket: b, url: https://m.example.com, prefix: a/b}\n", []string{"site.yaml:3: cloudflare.media.prefix must be one directory name of letters, digits, dots, hyphens, and underscores"}},
		{"cloudflare prefix dots", "base_url: https://example.com\ncloudflare:\n  media: {bucket: b, url: https://m.example.com, prefix: ..}\n", []string{"site.yaml:3: cloudflare.media.prefix must be one directory name of letters, digits, dots, hyphens, and underscores"}},
		{"cloudflare default prefix", "base_url: http://[::1]\ncloudflare:\n  worker: w\n  media: {bucket: b, url: https://m.example.com}\n", []string{`site.yaml: cloudflare.media.prefix is required: "::1" is not a valid directory name`}},
		{"cloudflare worker", "base_url: https://example.com\ncloudflare:\n  worker: My.Site\n", []string{"site.yaml:3: cloudflare.worker must be 1 to 63 lowercase letters, digits, and hyphens, without a hyphen at either end"}},
		{"cloudflare account", "base_url: https://example.com\ncloudflare:\n  account_id: me\n", []string{"site.yaml:3: cloudflare.account_id must be 32 lowercase hex digits"}},
		{"secret_key type", "base_url: https://example.com\nsecret_key: 12345678901234567890123456789012\n", []string{"site.yaml:2: secret_key must be a string"}},
		{"secret_key short", "base_url: https://example.com\nsecret_key: 4F0C2A9E-7B31-4D58-A6E2-93D1B85\n", []string{"site.yaml:2: secret_key must have at least 32 characters, such as the output of uuidgen"}},
		{"secret_key empty", "base_url: https://example.com\nsecret_key: \"\"\n", []string{"site.yaml:2: secret_key must have at least 32 characters, such as the output of uuidgen"}},
		{"params type", "base_url: https://example.com\nparams: [a]\n", []string{"site.yaml:2: params must be a mapping"}},
		{"several errors", "base_url: https://example.com/x\ntitle: y\n", []string{
			"site.yaml:1: base_url must not have a path, query, or fragment: it must be the root of a host",
			`site.yaml:2: unknown key "title"`,
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, out := load(t, map[string]string{"site.yaml": tt.yaml})
			if cfg != nil {
				t.Errorf("Load returned a Config; want nil")
			}
			lines := strings.Split(strings.TrimSpace(out), "\n")
			for _, w := range tt.want {
				if !slices.Contains(lines, w) {
					t.Errorf("missing diagnostic %q in:\n%s", w, out)
				}
			}
			if len(lines) != len(tt.want) {
				t.Errorf("got %d diagnostics, want %d:\n%s", len(lines), len(tt.want), out)
			}
		})
	}
}

func TestFind(t *testing.T) {
	site := map[string]string{"site.yaml": "base_url: https://example.com\n", "content/a/b/": ""}
	tests := []struct {
		name  string
		files map[string]string
		start string // relative to the directory that has files
		want  string // the error; "" means that the directory is the root
	}{
		{"root", site, "", ""},
		{"subdirectory", site, "content/a/b", ""},
		{"missing directory", site, "nowhere", "nowhere is not a directory"},
		{"no site", map[string]string{"content/": ""}, "", "no site found: neither "},
		{"directory named site.yaml", map[string]string{"site.yaml/": ""}, "", "no site found: neither "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeSite(t, tt.files)
			var out bytes.Buffer
			cfg := Load(filepath.Join(dir, tt.start), diag.New(&out))
			if tt.want != "" {
				if cfg != nil || !strings.Contains(out.String(), tt.want) {
					t.Errorf("Load = %+v, want %q in the diagnostics:\n%s", cfg, tt.want, &out)
				}
				return
			}
			if want, _ := filepath.EvalSymlinks(dir); cfg == nil || cfg.Dir != want {
				t.Errorf("Load = %+v, want Dir %q; diagnostics:\n%s", cfg, want, &out)
			}
		})
	}
}

func TestSymlinkedRoot(t *testing.T) {
	real := writeSite(t, map[string]string{"site.yaml": "base_url: https://example.com\n"})
	link := filepath.Join(t.TempDir(), "linked")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("cannot make a symbolic link: %v", err)
	}
	var out bytes.Buffer
	cfg := Load(link, diag.New(&out))
	if cfg == nil {
		t.Fatalf("Load failed:\n%s", out.String())
	}
	want, err := filepath.EvalSymlinks(real)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Dir != want {
		t.Errorf("Dir = %q, want %q", cfg.Dir, want)
	}
}
