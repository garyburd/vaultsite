package serve

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/garyburd/vaultsite/diag"
	"github.com/garyburd/vaultsite/images"
	"github.com/garyburd/vaultsite/resource"
)

func add(t *testing.T, m *resource.Map, r *resource.Resource) {
	t.Helper()
	if r.Source == "" {
		r.Source = "test"
	}
	res, err := m.Reserve(r.Path, r.Source)
	if err == nil {
		err = res.Fill(r.ContentType, r.Content)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func page(url, body string) *resource.Resource {
	return &resource.Resource{Path: url, ContentType: "text/html; charset=utf-8", Content: resource.Bytes(body)}
}

// result builds pages marked with version to distinguish rebuilds.
func result(t *testing.T, version string, failed bool) *Site {
	t.Helper()
	m := resource.NewMap()
	add(t, m, page("/", "<p>home "+version+"</p>"))
	add(t, m, page("/articles/Hello%20World/", "<p>hello "+version+"</p>"))
	add(t, m, page("/about", "<p>about</p>"))
	// A template that prints nothing leaves nil bytes.
	add(t, m, &resource.Resource{Path: "/empty/", ContentType: "text/html; charset=utf-8", Content: resource.Bytes(nil)})
	add(t, m, &resource.Resource{Path: "/feed.xml", ContentType: "application/rss+xml; charset=utf-8", Content: resource.Bytes("<rss/>")})
	return &Site{Resources: m, Failed: failed}
}

func static(res *Site) func(context.Context, io.Writer) *Site {
	return func(context.Context, io.Writer) *Site { return res }
}

func get(t *testing.T, h http.Handler, method, target string, header ...string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, nil)
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestRequests(t *testing.T) {
	s := New(context.Background(), static(result(t, "v1", false)))
	if s.Failed() {
		t.Error("Failed() = true after a good build")
	}
	tests := []struct {
		target string
		status int
		body   string
	}{
		{"/", 200, "<p>home v1</p>"},
		{"/index.html", 200, "<p>home v1</p>"},
		{"/articles/Hello%20World/", 200, "<p>hello v1</p>"},
		{"/articles/Hello World/", 200, "<p>hello v1</p>"},
		{"/articles/Hello%20World/index.html", 200, "<p>hello v1</p>"},
		{"/articles/Hello%20World/?utm=1", 200, "<p>hello v1</p>"},
		{"/about", 200, "<p>about</p>"},
		{"/empty/", 200, ""},
		{"/feed.xml", 200, "<rss/>"},
		// As on S3, a directory without its slash is a different key.
		{"/articles/Hello%20World", 404, ""},
		{"/about/", 404, ""},
		{"/articles/hello%20world/", 404, ""},
		{"/nope/", 404, ""},
		{"/a//b/", 404, ""},
		{"/a/../", 404, ""},
		{"/a%2Fb/", 404, ""},
	}
	for _, tt := range tests {
		rec := get(t, s, "GET", "http://preview"+strings.ReplaceAll(tt.target, " ", "%20"))
		if tt.target == "/articles/Hello World/" {
			// A decoded space, as a hand-typed URL has.
			req := httptest.NewRequest("GET", "http://preview/x", nil)
			req.URL.Path, req.URL.RawPath = tt.target, ""
			rec = httptest.NewRecorder()
			s.ServeHTTP(rec, req)
		}
		if rec.Code != tt.status {
			t.Errorf("GET %s: status %d, want %d", tt.target, rec.Code, tt.status)
			continue
		}
		// HTML pages end with the Reload button.
		if got := strings.TrimSuffix(rec.Body.String(), s.button()); tt.status == 200 && got != tt.body {
			t.Errorf("GET %s: body %q, want %q", tt.target, rec.Body, tt.body)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-cache, no-store, must-revalidate" {
			t.Errorf("GET %s: Cache-Control %q", tt.target, got)
		}
	}

	rec := get(t, s, "GET", "/feed.xml")
	if got := rec.Header().Get("Content-Type"); got != "application/rss+xml; charset=utf-8" {
		t.Errorf("content type = %q", got)
	}
	rec = get(t, s, "HEAD", "/")
	if rec.Code != 200 || rec.Body.Len() != 0 || rec.Header().Get("Content-Length") != "14" {
		t.Errorf("HEAD /: %d, %q, length %q", rec.Code, rec.Body, rec.Header().Get("Content-Length"))
	}
	if rec = get(t, s, "POST", "/"); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /: status %d", rec.Code)
	}
}

func TestReloadButton(t *testing.T) {
	s := New(context.Background(), static(result(t, "v1", false)))
	rec := get(t, s, "GET", "/articles/Hello%20World/")
	body := rec.Body.String()
	if !strings.HasPrefix(body, "<p>hello v1</p>") || !strings.Contains(body, `id="vaultsite-reload"`) || !strings.Contains(body, s.reloadPath+"?return=") {
		t.Errorf("HTML page:\n%s", body)
	}
	if got := rec.Header().Get("Content-Length"); got != fmt.Sprint(len(body)) {
		t.Errorf("Content-Length = %s, body is %d bytes", got, len(body))
	}
	// Inject only into HTML bodies, never HEAD responses.
	if rec := get(t, s, "GET", "/feed.xml"); rec.Body.String() != "<rss/>" {
		t.Errorf("feed = %q", rec.Body)
	}
	if rec := get(t, s, "HEAD", "/"); rec.Body.Len() != 0 {
		t.Errorf("HEAD body = %q", rec.Body)
	}
	if rec := get(t, s, "GET", "/empty/"); rec.Code != 200 || rec.Body.String() != s.button() {
		t.Errorf("empty page: %d\n%s", rec.Code, rec.Body)
	}
	rec = get(t, s, "GET", "/nope/")
	if rec.Code != 404 || !strings.Contains(rec.Body.String(), `id="vaultsite-reload"`) || !strings.Contains(rec.Body.String(), "nothing is published at /nope/") {
		t.Errorf("404: %d\n%s", rec.Code, rec.Body)
	}
	if rec := get(t, s, "GET", "/%3Cscript%3E/"); strings.Contains(rec.Body.String(), "<script>/") {
		t.Errorf("the 404 page echoes the path unescaped:\n%s", rec.Body)
	}
}

func TestFilesAndMedia(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	m := resource.NewMap()
	add(t, m, &resource.Resource{Path: "/clip.mp4", ContentType: "video/mp4", Content: resource.File{Path: write("clip.mp4", []byte("0123456789"))}})

	media := images.Map{}
	pub := images.NewPublisher(filepath.Join(dir, "cache.json"), 87, resource.MediaPrefix, media, diag.New(nil))
	publish := func(name string, width int) (im *images.Image, path string, data []byte) {
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, image.NewGray(image.Rect(0, 0, width, 300)), nil); err != nil {
			t.Fatal(err)
		}
		path = write(name, buf.Bytes())
		im, err := pub.Image(images.File{Key: name, Name: name, Source: path, Size: int64(buf.Len())})
		if err != nil || len(im.Variants) != 1 {
			t.Fatalf("Image = %+v, %v", im, err)
		}
		return im, path, buf.Bytes()
	}
	good, _, goodData := publish("photo.jpg", 600)
	bad, badPath, _ := publish("bad.jpg", 500)
	if err := os.WriteFile(badPath, []byte("not a JPEG"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := New(context.Background(), static(&Site{Resources: m, Images: media}))

	rec := get(t, s, "GET", "/clip.mp4", "Range", "bytes=2-5")
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "2345" || rec.Header().Get("Content-Type") != "video/mp4" {
		t.Errorf("range request: %d %q %q", rec.Code, rec.Body, rec.Header().Get("Content-Type"))
	}
	// Browsers may keep content-addressed files, but not failures or other files.
	if cc := rec.Header().Get("Cache-Control"); cc != noCache {
		t.Errorf("file Cache-Control = %q", cc)
	}

	rec = get(t, s, "GET", good.URL)
	if rec.Code != 200 || !bytes.Equal(rec.Body.Bytes(), goodData) || rec.Header().Get("Cache-Control") != resource.ImmutableCacheControl {
		t.Errorf("original: %d, %d bytes, %q", rec.Code, rec.Body.Len(), rec.Header().Get("Cache-Control"))
	}

	rc, current, err := media[good.Variants[0].URL].Open()
	if err != nil || !current {
		t.Fatalf("Open variant = current %v, err %v", current, err)
	}
	wantVariant, err := io.ReadAll(rc)
	rc.Close()
	if err != nil {
		t.Fatal(err)
	}
	// Original and variant of a changed file are served, but not marked immutable.
	white := image.NewGray(image.Rect(0, 0, 600, 300))
	for i := range white.Pix {
		white.Pix[i] = 0xff
	}
	var changed bytes.Buffer
	if err := jpeg.Encode(&changed, white, nil); err != nil {
		t.Fatal(err)
	}
	write("photo.jpg", changed.Bytes())
	if rec = get(t, s, "GET", good.URL); rec.Code != 200 || !bytes.Equal(rec.Body.Bytes(), changed.Bytes()) || rec.Header().Get("Cache-Control") != noCache {
		t.Errorf("original of a changed file: %d, %d bytes, %q", rec.Code, rec.Body.Len(), rec.Header().Get("Cache-Control"))
	}
	if rec = get(t, s, "GET", good.Variants[0].URL); rec.Code != 200 || rec.Header().Get("Cache-Control") != noCache {
		t.Errorf("variant of a changed file: %d %q", rec.Code, rec.Header().Get("Cache-Control"))
	}
	write("photo.jpg", goodData)

	if rec = get(t, s, "GET", good.URL); rec.Code != 200 || !bytes.Equal(rec.Body.Bytes(), goodData) || rec.Header().Get("Cache-Control") != resource.ImmutableCacheControl {
		t.Errorf("restored original: %d, %d bytes, %q", rec.Code, rec.Body.Len(), rec.Header().Get("Cache-Control"))
	}

	rec = get(t, s, "GET", good.Variants[0].URL)
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "image/jpeg" || rec.Header().Get("Cache-Control") != resource.ImmutableCacheControl {
		t.Errorf("variant: %d %q %q", rec.Code, rec.Header().Get("Content-Type"), rec.Header().Get("Cache-Control"))
	}
	if !bytes.Equal(rec.Body.Bytes(), wantVariant) {
		t.Error("the variant does not match the restored file")
	}
	if c, err := jpeg.DecodeConfig(rec.Body); err != nil || c.Width != good.Variants[0].Width {
		t.Errorf("variant is %d wide, %v; want %d", c.Width, err, good.Variants[0].Width)
	}
	// Encoded reserved prefixes still receive immutable cache headers.
	encodedVariant := strings.Replace(good.Variants[0].URL, "/_media/", "/%5Fmedia/", 1)
	if rec = get(t, s, "GET", encodedVariant); rec.Code != 200 || rec.Header().Get("Cache-Control") != resource.ImmutableCacheControl {
		t.Errorf("encoded variant: %d %q", rec.Code, rec.Header().Get("Cache-Control"))
	}

	rec = get(t, s, "GET", bad.Variants[0].URL)
	if rec.Code != 500 || !strings.Contains(rec.Body.String(), "bad.jpg: decoding: ") {
		t.Errorf("failed generation: %d %q", rec.Code, rec.Body)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != noCache {
		t.Errorf("failed generation: Cache-Control = %q", cc)
	}
}

func TestReturnURL(t *testing.T) {
	tests := []struct{ in, want string }{
		{"/articles/Hello%20World/?q=1#top", "/articles/Hello%20World/?q=1#top"},
		{"/", "/"},
		{"", "/"},
		{"articles/", "/"},
		{"//evil.example/x", "/"},
		{`/\evil.example/x`, "/"},
		{"https://evil.example/", "/"},
		{"javascript:alert(1)", "/"},
		{"/%zz", "/"},
	}
	for _, tt := range tests {
		if got := returnURL(tt.in); got != tt.want {
			t.Errorf("returnURL(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestReloadPage(t *testing.T) {
	s := New(context.Background(), static(result(t, "v1", false)))
	if len(s.reloadPath) != 17 || s.cur.Load().Resources.ByKey(strings.TrimPrefix(s.reloadPath, "/")) != nil {
		t.Errorf("reload path = %q", s.reloadPath)
	}
	if other := New(context.Background(), static(result(t, "v1", false))); other.reloadPath == s.reloadPath {
		t.Errorf("two servers share the reload path %q", s.reloadPath)
	}
	rec := get(t, s, "GET", s.reloadPath+"?return=%2Farticles%2FHello%2520World%2F%3Fq%3D1%23top")
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, `href="/articles/Hello%20World/?q=1#top">Return to page</a>`) {
		t.Errorf("reload page:\n%s", body)
	}
	if !strings.Contains(body, `new EventSource("`+s.reloadPath+`/events")`) {
		t.Error("the page does not open the event stream")
	}
	if strings.Contains(body, "vaultsite-reload") {
		t.Error("the reload page has a Reload button")
	}
	rec = get(t, s, "GET", s.reloadPath+"?return=https%3A%2F%2Fevil.example%2F")
	if !strings.Contains(rec.Body.String(), `href="/">Return to page</a>`) {
		t.Errorf("an off-site return URL was accepted:\n%s", rec.Body)
	}
	if rec := get(t, s, "GET", s.reloadPath+`?return=%2F"><script>`); strings.Contains(rec.Body.String(), `"><script>`) {
		t.Error("the return URL is not escaped")
	}
	if other := New(context.Background(), static(result(t, "v1", false))); other.reloadPath == s.reloadPath {
		t.Error("two servers have the same reload path")
	}
}

type event struct{ name, data string }

// readEvents reads server-sent events until the stream ends.
func readEvents(t *testing.T, r io.Reader) []event {
	t.Helper()
	var events []event
	var cur event
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			cur.name = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			cur.data = strings.TrimPrefix(line, "data: ")
		case line == "":
			events = append(events, cur)
			cur = event{}
		}
	}
	return events
}

func TestReload(t *testing.T) {
	var mu sync.Mutex
	next := result(t, "v2", false)
	calls := 0
	rebuild := func(ctx context.Context, w io.Writer) *Site {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if w == nil {
			return result(t, "v1", false)
		}
		fmt.Fprintln(w, `notes/a.md:1: warning: unresolved link "x"`)
		fmt.Fprint(w, "File notes/a.md -> /a/\nsecond line\n")
		return next
	}
	s := New(context.Background(), rebuild)
	ts := httptest.NewServer(s)
	defer ts.Close()

	fetch := func(path string) string {
		t.Helper()
		resp, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	stream := func() []event {
		t.Helper()
		resp, err := http.Get(ts.URL + s.reloadPath + "/events")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
			t.Errorf("content type = %q", ct)
		}
		if cc := resp.Header.Get("Cache-Control"); cc != noCache {
			t.Errorf("Cache-Control = %q", cc)
		}
		return readEvents(t, resp.Body)
	}

	if !strings.HasPrefix(fetch("/"), "<p>home v1</p>") {
		t.Fatal("the first build is not served")
	}

	got := stream()
	if len(got) != 3 || got[0].name != "output" || got[1].name != "output" || got[2] != (event{"done", "success"}) {
		t.Fatalf("events = %q", got)
	}
	// Each build write is a JSON string in one SSE data line.
	wantText := []string{"notes/a.md:1: warning: unresolved link \"x\"\n", "File notes/a.md -> /a/\nsecond line\n"}
	for i, want := range wantText {
		var text string
		if err := json.Unmarshal([]byte(got[i].data), &text); err != nil || text != want {
			t.Errorf("event %d: data %s decodes to %q (%v), want %q", i, got[i].data, text, err, want)
		}
	}
	if !strings.HasPrefix(fetch("/"), "<p>home v2</p>") || s.Failed() {
		t.Error("a successful rebuild did not replace the site")
	}

	mu.Lock()
	next = result(t, "v3", true)
	mu.Unlock()
	if got := stream(); len(got) != 3 || got[2] != (event{"done", "failure"}) {
		t.Errorf("events after a failed build = %q", got)
	}
	if !strings.HasPrefix(fetch("/"), "<p>home v2</p>") {
		t.Error("a failed rebuild replaced the site")
	}
	if !s.Failed() {
		t.Error("Failed() = false after a failed rebuild")
	}

	mu.Lock()
	next = result(t, "v4", false)
	mu.Unlock()
	stream()
	if !strings.HasPrefix(fetch("/"), "<p>home v4</p>") || s.Failed() {
		t.Error("a later successful rebuild was not served")
	}
	if calls != 4 {
		t.Errorf("rebuild was called %d times, want 4", calls)
	}
}

func TestCanceledReloadDoesNotReplace(t *testing.T) {
	started := make(chan struct{})
	finished := make(chan struct{})
	rebuild := func(ctx context.Context, w io.Writer) *Site {
		if w == nil {
			return result(t, "v1", false)
		}
		close(started)
		<-ctx.Done() // the build notices that the page went away
		defer close(finished)
		return result(t, "v2", false)
	}
	s := New(context.Background(), rebuild)
	ts := httptest.NewServer(s)
	defer ts.Close()

	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", ts.URL+s.reloadPath+"/events", nil)
	go func() {
		if resp, err := http.DefaultClient.Do(req); err == nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
	}()
	<-started
	cancel() // leaving the page
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("leaving the page did not cancel the build")
	}
	time.Sleep(20 * time.Millisecond)
	if rec := get(t, s, "GET", "/"); !strings.HasPrefix(rec.Body.String(), "<p>home v1</p>") {
		t.Errorf("a canceled build replaced the site: %q", rec.Body)
	}
}

func TestReloadsAreSerialized(t *testing.T) {
	var running, peak atomic.Int32
	rebuild := func(ctx context.Context, w io.Writer) *Site {
		if w != nil {
			n := running.Add(1)
			for {
				p := peak.Load()
				if n <= p || peak.CompareAndSwap(p, n) {
					break
				}
			}
			time.Sleep(30 * time.Millisecond)
			running.Add(-1)
		}
		return result(t, "v", false)
	}
	s := New(context.Background(), rebuild)
	ts := httptest.NewServer(s)
	defer ts.Close()
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			resp, err := http.Get(ts.URL + s.reloadPath + "/events")
			if err != nil {
				return
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		})
	}
	wg.Wait()
	if peak.Load() != 1 {
		t.Errorf("%d rebuilds ran at once", peak.Load())
	}
}

func TestFailedFirstBuild(t *testing.T) {
	s := New(context.Background(), static(result(t, "partial", true)))
	if !s.Failed() {
		t.Error("Failed() = false after a failed first build")
	}
	if rec := get(t, s, "GET", "/"); rec.Code != 200 || !bytes.HasPrefix(rec.Body.Bytes(), []byte("<p>home partial</p>")) {
		t.Errorf("GET /: %d %q", rec.Code, rec.Body)
	}
}

func TestNotFoundPage(t *testing.T) {
	const builtin = "404: nothing is published at /nope"
	tests := []struct {
		name     string
		notFound string // serve.not_found
		method   string
		wantType string
		wantBody string // substring of the body; empty means an empty body
		button   bool
	}{
		{"unset", "", http.MethodGet, "text/html; charset=utf-8", builtin, true},
		{"page", "/error.html", http.MethodGet, "text/html; charset=utf-8", "<p>custom</p>", true},
		{"page head", "/error.html", http.MethodHead, "text/html; charset=utf-8", "", false},
		{"directory URL", "/lost/", http.MethodGet, "text/html; charset=utf-8", "<p>lost</p>", true},
		{"not HTML", "/lost.txt", http.MethodGet, "text/plain; charset=utf-8", "lost", false},
		{"unpublished", "/gone.html", http.MethodGet, "text/html; charset=utf-8", builtin, true},
		{"unusable", "/broken.html", http.MethodGet, "text/html; charset=utf-8", "could not be served: open ", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := result(t, "v1", false)
			add(t, res.Resources, page("/error.html", "<p>custom</p>"))
			add(t, res.Resources, page("/lost/", "<p>lost</p>"))
			add(t, res.Resources, &resource.Resource{Path: "/lost.txt", ContentType: "text/plain; charset=utf-8", Content: resource.Bytes("lost")})
			add(t, res.Resources, &resource.Resource{Path: "/broken.html", ContentType: "text/html; charset=utf-8",
				Content: resource.File{Path: filepath.Join(t.TempDir(), "missing")}})
			res.NotFound = tt.notFound
			s := New(context.Background(), static(res))

			rec := get(t, s, tt.method, "/nope")
			if rec.Code != http.StatusNotFound {
				t.Errorf("status = %d, want 404", rec.Code)
			}
			if got := rec.Header().Get("Content-Type"); got != tt.wantType {
				t.Errorf("Content-Type = %q, want %q", got, tt.wantType)
			}
			body := rec.Body.String()
			if tt.wantBody == "" && body != "" || !strings.Contains(body, tt.wantBody) {
				t.Errorf("body = %q, want it to contain %q", body, tt.wantBody)
			}
			if tt.name == "unusable" && !strings.Contains(body, builtin) {
				t.Errorf("body = %q, want the built-in page too", body)
			}
			if got := strings.Contains(body, "vaultsite-reload"); got != tt.button {
				t.Errorf("Reload button = %v, want %v", got, tt.button)
			}
			// The page itself is still served normally.
			if tt.notFound == "/error.html" {
				if rec := get(t, s, http.MethodGet, "/error.html"); rec.Code != http.StatusOK {
					t.Errorf("GET /error.html = %d, want 200", rec.Code)
				}
			}
		})
	}
}
