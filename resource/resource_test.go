package resource

import (
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func readAll(t *testing.T, c Content) string {
	t.Helper()
	rc, err := c.Open()
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestBytesOpen(t *testing.T) {
	if got := readAll(t, Bytes("hello")); got != "hello" {
		t.Errorf("Bytes = %q", got)
	}
}

func TestFileOpen(t *testing.T) {
	p := filepath.Join(t.TempDir(), "photo.jpg")
	if err := os.WriteFile(p, []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, File{Path: p}); got != "original" {
		t.Errorf("File = %q", got)
	}

	// Files are read as they are, not as they were at build time.
	if err := os.WriteFile(p, []byte("replaced"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, File{Path: p}); got != "replaced" {
		t.Errorf("File after change = %q", got)
	}

	if _, err := (File{Path: filepath.Join(t.TempDir(), "missing")}).Open(); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing file: err = %v", err)
	}
}

func count(m *Map) int {
	n := 0
	for range m.All() {
		n++
	}
	return n
}

// add reserves r.Path for r.Source and fills it from r.
func add(m *Map, r *Resource) error {
	res, err := m.Reserve(r.Path, r.Source)
	if err != nil {
		return err
	}
	return res.Fill(r.ContentType, r.Content)
}

func page(url, source string) *Resource {
	return &Resource{Path: url, Source: source, ContentType: "text/html; charset=utf-8", Content: Bytes(source)}
}

func TestMapReserveAndFill(t *testing.T) {
	m := NewMap()
	const url, key = "/articles/Hello%20World/", "articles/Hello World/index.html"
	r, err := m.Reserve(url, "articles/Hello World.md")
	if err != nil {
		t.Fatal(err)
	}
	if want := (Resource{Path: url, Key: key, Source: "articles/Hello World.md"}); !reflect.DeepEqual(*r, want) {
		t.Errorf("Reserve = %+v, want %+v", *r, want)
	}
	if err := r.Fill("text/html; charset=utf-8", Bytes("body")); err != nil {
		t.Fatal(err)
	}
	want := Resource{Path: url, Key: key, Source: "articles/Hello World.md", ContentType: "text/html; charset=utf-8", Content: Bytes("body")}
	if got := m.ByKey(key); got != r || !reflect.DeepEqual(*got, want) {
		t.Errorf("ByKey = %+v, want %+v", got, want)
	}
	if count(m) != 1 {
		t.Errorf("count = %d", count(m))
	}
}

func TestMapRejects(t *testing.T) {
	tests := []struct {
		name string
		r    *Resource
		want string
	}{
		{"malformed", page("/a%zz/", "a.md"), "invalid URL escape"},
		{"empty segment", page("/a//b/", "a.md"), "empty path segment"},
		{"dot segment", page("/a/../b/", "a.md"), `".." path segment`},
		{"encoded slash", page("/a%2Fb/", "a.md"), `encoded "/"`},
		{"relative", page("a/", "a.md"), `does not start with "/"`},
		{"no content", &Resource{Path: "/a/", Source: "a.md"}, "needs Bytes or File content, not <nil>"},
		{"other spelling", page("/%5Fassets/page/", "a.md"), "reserved for content-addressed files"},
		{"page under assets", page("/_assets/page/", "a.md"), "reserved for content-addressed files"},
		{"page under media", page("/_media/page/", "a.md"), "reserved for content-addressed files"},
		{"file under assets", &Resource{Path: "/_assets/x.css", Source: "static/_assets/x.css", Content: File{Path: "x"}}, "reserved for content-addressed files"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := NewMap()
			err := add(m, tt.r)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want one containing %q", err, tt.want)
			}
			if count(m) != 0 {
				t.Error("a rejected resource was added")
			}
		})
	}
}

func TestMapCollisions(t *testing.T) {
	tests := []struct {
		name          string
		existing, add *Resource
		want          string // the error; "" means none
	}{
		{"same URL", page("/foo/", "foo.md"), page("/foo/", "foo/index.md"), "foo.md and foo/index.md both produce /foo/"},
		{"same key", page("/foo/", "foo.md"), page("/foo/index.html", "other.md"),
			`foo.md (/foo/) and other.md (/foo/index.html) both produce the output "foo/index.html"`},
		{"same key, other spelling", page("/caf%C3%A9/", "a.md"), page("/caf%c3%a9/", "b.md"),
			`a.md (/caf%C3%A9/) and b.md (/caf%c3%a9/) both produce the output "café/index.html"`},
		// Keys are compared exactly, as S3 compares them.
		{"other case", page("/foo/", "foo.md"), page("/Foo/", "Foo.md"), ""},
		// A file and a directory of the same name are different objects.
		{"file beside directory", page("/foo/", "foo.md"), page("/foo", "permalink.md"), ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := NewMap()
			if err := add(m, tt.existing); err != nil {
				t.Fatal(err)
			}
			first := slices.Collect(m.All())[0]
			got, wantCount := "", 2
			if err := add(m, tt.add); err != nil {
				got = err.Error()
			}
			if tt.want != "" {
				wantCount = 1
			}
			if got != tt.want {
				t.Errorf("error = %q, want %q", got, tt.want)
			}
			if count(m) != wantCount || m.ByKey(first.Key) != first || first.Source != tt.existing.Source {
				t.Errorf("%d resources, want %d with the first unchanged", count(m), wantCount)
			}
		})
	}
}

func TestMapReserve(t *testing.T) {
	m := NewMap()
	first, err := m.Reserve("/a/", "a.md")
	if err != nil {
		t.Fatal(err)
	}
	if m.ByKey("a/index.html") != nil || count(m) != 0 {
		t.Error("an unfilled reservation is visible")
	}
	for range m.All() {
		t.Error("All yielded an unfilled reservation")
	}

	if _, err := m.Reserve("/a/", "a/index.md"); err == nil {
		t.Error("another source reserved an unfilled URL")
	}

	// A rejected Fill leaves the reservation owned and invisible.
	if err := first.Fill("text/html", nil); err == nil {
		t.Error("Fill accepted no content")
	}
	if m.ByKey("a/index.html") != nil {
		t.Error("a rejected Fill published the resource")
	}
	if _, err := m.Reserve("/a/", "b.md"); err == nil {
		t.Error("a rejected Fill released the reservation")
	}

	// The owner may reserve its unfilled key again.
	again, err := m.Reserve("/a/", "a.md")
	if err != nil || again != first {
		t.Fatalf("Reserve by the owner = %p, %v; want %p", again, err, first)
	}
	if err := again.Fill("text/html", Bytes("a")); err != nil {
		t.Fatalf("filling the reservation: %v", err)
	}
	if m.ByKey("a/index.html") != first {
		t.Error("the filled reservation is not visible")
	}
	if err := first.Fill("text/html", Bytes("b")); err == nil || !strings.Contains(err.Error(), "already filled") {
		t.Errorf("second Fill: err = %v", err)
	}
	if _, err := m.Reserve("/a/", "a.md"); err == nil {
		t.Error("Reserve of a filled key succeeded")
	}
}

func TestMapAllOrder(t *testing.T) {
	m := NewMap()
	for _, u := range []string{"/b/", "/", "/a/z/", "/a/", "/feed.xml"} {
		if err := add(m, page(u, u)); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	for r := range m.All() {
		got = append(got, r.Path)
	}
	want := "/a/ /a/z/ /b/ /feed.xml /"
	if s := strings.Join(got, " "); s != want {
		t.Errorf("All order = %s, want %s", s, want)
	}
	n := 0
	for range m.All() {
		n++
		break
	}
	if n != 1 {
		t.Error("All did not stop when the loop broke")
	}
}

func TestContentType(t *testing.T) {
	tests := []struct {
		name string
		head string
		want string
	}{
		{"index.html", "", "text/html; charset=utf-8"},
		{"css/site.css", "", "text/css; charset=utf-8"},
		{"gallery.JS", "", "text/javascript; charset=utf-8"},
		{"photo.JPG", "", "image/jpeg"},
		{"a.webp", "", "image/webp"},
		{"a.avif", "", "image/avif"},
		{"site.woff2", "", "font/woff2"},
		{"files/Route Map.pdf", "", "application/pdf"},
		{"clip.mov", "", "video/quicktime"},
		{"feed.xml", "", "application/xml"},
		{"robots.txt", "", "text/plain; charset=utf-8"},
		{"favicon.ico", "", "image/x-icon"},
		{"LICENSE", "plain words\n", "text/plain; charset=utf-8"},
		{"blob.zzunknownzz", "\x89PNG\r\n\x1a\n", "image/png"},
		{"blob.zzunknownzz", "", "text/plain; charset=utf-8"},
	}
	for _, tt := range tests {
		if got := ContentType(Ext(tt.name), []byte(tt.head)); got != tt.want {
			t.Errorf("ContentType(Ext(%q), %q) = %q, want %q", tt.name, tt.head, got, tt.want)
		}
	}
}

func TestContentURLs(t *testing.T) {
	tests := []struct {
		content, suffix, want string
	}{
		{"", ".css", "/_assets/4o/ymiquy7qobjgx36tejs35z.css"},
		{"hello", ".jpg", "/_assets/ft/ze3os7wcrq4jxihmvmlopc.jpg"},
		{"hello", "-593e2q87.jpg", "/_assets/ft/ze3os7wcrq4jxihmvmlopc-593e2q87.jpg"},
		{"hello", ".a b", "/_assets/ft/ze3os7wcrq4jxihmvmlopc.a%20b"},
	}
	m := NewMap()
	for _, tt := range tests {
		if got := m.AddAsset("first", "text/css", tt.suffix, []byte(tt.content)); got != tt.want {
			t.Errorf("AddAsset(%q, %q) = %q, want %q", tt.content, tt.suffix, got, tt.want)
		}
	}
	for _, tt := range tests[:3] {
		want := strings.Replace(tt.want, AssetPrefix, MediaPrefix, 1)
		if got := MediaURL(sha256.Sum256([]byte(tt.content)), tt.suffix); got != want {
			t.Errorf("MediaURL(sha256(%q), %q) = %q, want %q", tt.content, tt.suffix, got, want)
		}
	}

	// The first source of the same data keeps it.
	if got := m.AddAsset("second", "text/css", ".css", nil); got != tests[0].want {
		t.Errorf("AddAsset again = %q, want %q", got, tests[0].want)
	}
	want := Resource{Path: tests[0].want, Key: tests[0].want[1:], Source: "first", ContentType: "text/css", Content: Bytes("")}
	if got := m.ByKey(want.Key); got == nil || !reflect.DeepEqual(*got, want) || count(m) != len(tests) {
		t.Errorf("resource = %+v, want %+v; %d resources", got, want, count(m))
	}
}
