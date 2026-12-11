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

func TestMinimal(t *testing.T) {
	cfg, out := load(t, map[string]string{
		"site.yaml":  "base_url: https://example.com\n",
		"templates/": "",
	})
	if cfg == nil {
		t.Fatalf("Load failed:\n%s", out)
	}
	if out != "" {
		t.Errorf("unexpected diagnostics:\n%s", out)
	}
	if cfg.BaseURL != "https://example.com" {
		t.Errorf("BaseURL = %q", cfg.BaseURL)
	}
	if cfg.ContentRoot() != filepath.Join(cfg.Dir, "content") {
		t.Errorf("Dir = %q, ContentRoot = %q", cfg.Dir, cfg.ContentRoot())
	}
	if !cfg.Figures || cfg.Quality != 87 {
		t.Errorf("Figures = %v, Quality = %d; want true, 87", cfg.Figures, cfg.Quality)
	}
	want := S3{Bucket: "example.com"}
	if !reflect.DeepEqual(cfg.S3, want) {
		t.Errorf("S3 = %+v, want %+v", cfg.S3, want)
	}
}

func TestFull(t *testing.T) {
	cfg, out := load(t, map[string]string{
		"site.yaml": `base_url: https://example.com
params:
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
  unmanaged: [/downloads, /old%20files/, keep/this/]
`,
	})
	if cfg == nil {
		t.Fatalf("Load failed:\n%s", out)
	}
	if cfg.Params["author"] != "Gary" {
		t.Errorf("Params = %v", cfg.Params)
	}
	if _, ok := cfg.Params["links"].([]any); !ok {
		t.Errorf("Params[links] = %T, want []any", cfg.Params["links"])
	}
	if cfg.Figures || cfg.Quality != 60 {
		t.Errorf("Figures = %v, Quality = %d", cfg.Figures, cfg.Quality)
	}
	if want := []string{"Templates/**", "Daily/**"}; !reflect.DeepEqual(cfg.Exclude, want) {
		t.Errorf("Exclude = %q, want %q", cfg.Exclude, want)
	}
	if cfg.Serve.NotFound != "/error.html" {
		t.Errorf("Serve.NotFound = %q", cfg.Serve.NotFound)
	}
	want := S3{
		Bucket:         "other-bucket",
		Region:         "us-west-2",
		DistributionID: "E123ABC",
		Unmanaged:      []string{"downloads/", "old files/", "keep/this/"},
	}
	if !reflect.DeepEqual(cfg.S3, want) {
		t.Errorf("S3 = %+v, want %+v", cfg.S3, want)
	}
}

func TestFigures(t *testing.T) {
	tests := []struct {
		yaml string
		want bool
	}{
		{"true", true},
		{"TRUE", true},
		{"True", true},
		{"false", false},
		{"FALSE", false},
	}
	for _, tt := range tests {
		cfg, out := load(t, map[string]string{
			"site.yaml": "base_url: https://example.com\nmarkdown: {figures: " + tt.yaml + "}\n",
		})
		if cfg == nil {
			t.Errorf("figures: %s: Load failed:\n%s", tt.yaml, out)
			continue
		}
		if cfg.Figures != tt.want {
			t.Errorf("figures: %s: Figures = %v, want %v", tt.yaml, cfg.Figures, tt.want)
		}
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
		{"lr_publish key", "base_url: https://example.com\nlr_publish: {}\n", []string{`site.yaml:2: unknown key "lr_publish"`}},
		{"missing base_url", "params: {a: 1}\n", []string{"site.yaml: base_url is required"}},
		{"empty file", "", []string{"site.yaml: base_url is required"}},
		{"not a mapping", "- a\n- b\n", []string{"site.yaml:1: site.yaml must be a mapping of keys to values"}},
		{"syntax", "base_url: https://example.com\nexclude: [a, b\nparams: x\n", []string{"site.yaml:3: did not find expected ',' or ']'"}},
		{"base_url type", "base_url: 12\n", []string{"site.yaml:1: base_url must be a string"}},
		{"base_url scheme", "base_url: example.com\n", []string{"site.yaml:1: base_url must start with http:// or https://"}},
		{"base_url slash", "base_url: https://example.com/\n", []string{"site.yaml:1: base_url must not end with a slash"}},
		{"base_url path", "base_url: https://example.com/blog\n", []string{"site.yaml:1: base_url must not have a path, query, or fragment: the site is served from the root of its host"}},
		{"base_url query", "base_url: https://example.com?x=1\n", []string{"site.yaml:1: base_url must not have a path, query, or fragment: the site is served from the root of its host"}},
		{"quality low", "base_url: https://example.com\nimages:\n  quality: 0\n", []string{"site.yaml:3: images.quality must be a whole number from 1 to 100"}},
		{"quality high", "base_url: https://example.com\nimages: {quality: 101}\n", []string{"site.yaml:2: images.quality must be a whole number from 1 to 100"}},
		{"quality type", "base_url: https://example.com\nimages: {quality: \"87\"}\n", []string{"site.yaml:2: images.quality must be a whole number from 1 to 100"}},
		{"figures type", "base_url: https://example.com\nmarkdown: {figures: \"yes\"}\n", []string{"site.yaml:2: markdown.figures must be true or false"}},
		{"not_found type", "base_url: https://example.com\nserve: {not_found: 404}\n", []string{"site.yaml:2: serve.not_found must be a string"}},
		{"not_found relative", "base_url: https://example.com\nserve: {not_found: error.html}\n", []string{`site.yaml:2: serve.not_found "error.html" is not a site URL: URL does not start with "/"`}},
		{"exclude type", "base_url: https://example.com\nexclude: Templates\n", []string{"site.yaml:2: exclude must be a list of strings"}},
		{"exclude element", "base_url: https://example.com\nexclude:\n  - a\n  - 7\n", []string{"site.yaml:4: exclude must be a list of strings"}},
		{"exclude pattern", "base_url: https://example.com\nexclude: [\"a[\"]\n", []string{`site.yaml:2: exclude pattern "a[" is malformed`}},
		{"unmanaged root", "base_url: https://example.com\ns3: {unmanaged: [/]}\n", []string{`site.yaml:2: s3.unmanaged entry "/" names no directory`}},
		{"unmanaged escape", "base_url: https://example.com\ns3: {unmanaged: [/a%zz]}\n", []string{`site.yaml:2: s3.unmanaged entry "/a%zz" has a malformed escape`}},
		{"secret_key type", "base_url: https://example.com\nsecret_key: 12345678901234567890123456789012\n", []string{"site.yaml:2: secret_key must be a string"}},
		{"secret_key short", "base_url: https://example.com\nsecret_key: 4F0C2A9E-7B31-4D58-A6E2-93D1B85\n", []string{"site.yaml:2: secret_key must have at least 32 characters, such as the output of uuidgen"}},
		{"secret_key empty", "base_url: https://example.com\nsecret_key: \"\"\n", []string{"site.yaml:2: secret_key must have at least 32 characters, such as the output of uuidgen"}},
		{"params type", "base_url: https://example.com\nparams: [a]\n", []string{"site.yaml:2: params must be a mapping"}},
		{"several errors", "base_url: https://example.com/x\ntitle: y\n", []string{
			"site.yaml:1: base_url must not have a path, query, or fragment: the site is served from the root of its host",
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

func TestNullValueIsAbsent(t *testing.T) {
	cfg, out := load(t, map[string]string{
		"site.yaml": "base_url: https://example.com\nparams:\nexclude:\ns3:\n",
	})
	if cfg == nil || out != "" {
		t.Fatalf("Load = %v, diagnostics:\n%s", cfg, out)
	}
}

func TestFind(t *testing.T) {
	const y = "base_url: https://example.com\n"

	dir := writeSite(t, map[string]string{"site.yaml": y, "content/a/b/": ""})
	var out bytes.Buffer
	cfg := Load(filepath.Join(dir, "content", "a", "b"), diag.New(&out))
	want, _ := filepath.EvalSymlinks(dir)
	if cfg == nil || cfg.Dir != want {
		t.Errorf("from a subdirectory: cfg = %+v, diagnostics:\n%s", cfg, &out)
	}

	tests := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"no site", map[string]string{"content/": ""}, "no site found: neither "},
		{"directory named site.yaml", map[string]string{"site.yaml/": ""}, "no site found: neither "},
	}
	for _, tt := range tests {
		cfg, out := load(t, tt.files)
		if cfg != nil || !strings.Contains(out, tt.want) {
			t.Errorf("%s: cfg = %v, diagnostics:\n%s", tt.name, cfg, out)
		}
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
