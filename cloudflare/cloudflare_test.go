package cloudflare

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/garyburd/vaultsite/deploy"
	"github.com/garyburd/vaultsite/images"
	"github.com/garyburd/vaultsite/resource"
	"github.com/garyburd/vaultsite/site"
)

const testAccount = "0123456789abcdef0123456789abcdef"

type upload struct{ contentType, data string }

type manifest map[string]struct {
	Hash string
	Size int
}

// fakeCloudflare implements the API calls of a deployment, with the rules in
// Cloudflare's documentation for direct uploads.
type fakeCloudflare struct {
	t *testing.T

	noWorker  bool // the Worker does not exist
	tags      []string
	domains   []string
	dev       bool
	subdomain string

	stored map[string]upload // by hash
	// session is the manifest being uploaded.
	session manifest
	missing [][]string

	// served holds the Worker's files by path.
	served   map[string]upload
	metadata map[string]any

	accountToken bool           // the token belongs to the account
	fail         map[string]int // failures left, by "METHOD path"
	log          []string
}

func (f *fakeCloudflare) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.Replace(r.URL.Path, "/accounts/"+testAccount, "", 1)
	call := r.Method + " " + path
	f.log = append(f.log, call)
	reply := func(status int, result any) {
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(map[string]any{"success": true, "errors": nil, "result": result})
	}
	fail := func(status, code int, message string) {
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(map[string]any{"success": false, "errors": []any{map[string]any{"code": code, "message": message}}})
	}
	if f.fail[call] > 0 {
		f.fail[call]--
		w.WriteHeader(http.StatusBadGateway)
		io.WriteString(w, "<html>bad gateway</html>")
		return
	}
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if strings.ContainsAny(token, `" `) {
		w.WriteHeader(400)
		io.WriteString(w, `{"success":false,"errors":[{"code":6003,"message":"Invalid request headers","error_chain":[{"code":6111,"message":"Invalid format for Authorization header"}]}]}`)
		return
	}
	wantToken := "secret-token"
	if path == "/workers/assets/upload" {
		wantToken = "session-jwt"
	}
	if token != wantToken {
		fail(403, 10000, "Authentication error")
		return
	}

	switch call {
	case "GET /user/tokens/verify":
		if f.accountToken {
			fail(401, 1000, "Invalid API Token")
			return
		}
		reply(200, map[string]string{"id": "token-id", "status": "active"})
	case "GET /tokens/verify":
		reply(200, map[string]string{"id": "account-token-id", "status": "active"})
	case "GET /workers/workers/example-com":
		if f.noWorker {
			fail(404, 10007, "This Worker does not exist on your account.")
			return
		}
		domains := []map[string]string{}
		for _, d := range f.domains {
			domains = append(domains, map[string]string{"hostname": d})
		}
		reply(200, map[string]any{"tags": f.tags, "subdomain": map[string]bool{"enabled": f.dev}, "references": map[string]any{"domains": domains}})
	case "GET /workers/subdomain":
		reply(200, map[string]string{"subdomain": f.subdomain})
	case "POST /workers/scripts/example-com/assets-upload-session":
		var in struct{ Manifest manifest }
		f.decode(r.Body, &in)
		f.session, f.missing = in.Manifest, nil
		seen := map[string]bool{}
		for _, p := range slices.Sorted(maps.Keys(in.Manifest)) {
			h := in.Manifest[p].Hash
			if !strings.HasPrefix(p, "/") || !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(h) {
				fail(400, 10304, "Invalid manifest")
				return
			}
			if _, ok := f.stored[h]; ok || seen[h] {
				continue
			}
			seen[h] = true
			// Two files per request.
			if n := len(f.missing); n > 0 && len(f.missing[n-1]) < 2 {
				f.missing[n-1] = append(f.missing[n-1], h)
			} else {
				f.missing = append(f.missing, []string{h})
			}
		}
		jwt := "session-jwt"
		if len(f.missing) == 0 {
			jwt = "done-jwt"
		}
		reply(200, map[string]any{"jwt": jwt, "buckets": append([][]string{}, f.missing...)})
	case "POST /workers/assets/upload":
		if r.URL.RawQuery != "base64=true" {
			f.t.Errorf("upload query = %s", r.URL.RawQuery)
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			f.t.Error(err)
		}
		for name, files := range r.MultipartForm.File {
			fh, err := files[0].Open()
			if err != nil {
				f.t.Error(err)
			}
			data, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, fh))
			if err != nil {
				f.t.Error(err)
			}
			f.stored[name] = upload{files[0].Header.Get("Content-Type"), string(data)}
		}
		for _, e := range f.session {
			if _, ok := f.stored[e.Hash]; !ok {
				reply(202, map[string]any{})
				return
			}
		}
		reply(201, map[string]string{"jwt": "done-jwt"})
	case "PUT /workers/scripts/example-com":
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			f.t.Error(err)
		}
		f.metadata = nil
		f.decode(strings.NewReader(r.FormValue("metadata")), &f.metadata)
		if jwt := f.metadata["assets"].(map[string]any)["jwt"]; jwt != "done-jwt" {
			fail(400, 10021, "bad completion token")
			return
		}
		f.served = map[string]upload{}
		for p, e := range f.session {
			if f.stored[e.Hash].data == "" && e.Size > 0 || len(f.stored[e.Hash].data) != e.Size {
				f.t.Errorf("%s has size %d in the manifest but %d bytes", p, e.Size, len(f.stored[e.Hash].data))
			}
			f.served[p] = f.stored[e.Hash]
		}
		f.tags = nil
		tags, ok := f.metadata["tags"].([]any)
		if !ok {
			f.t.Errorf("metadata has no tags: %v", f.metadata)
		}
		for _, tag := range tags {
			f.tags = append(f.tags, tag.(string))
		}
		reply(200, nil)
	default:
		f.t.Errorf("unexpected call %s", call)
		fail(404, 7003, "no route")
	}
}

func (f *fakeCloudflare) decode(r io.Reader, v any) {
	if err := json.NewDecoder(r).Decode(v); err != nil {
		f.t.Error(err)
	}
}

// memBucket records the Worker's state when media changes.
type memBucket struct {
	objects map[string]string
	ops     []string
	served  func() int
	fail    bool
	denied  bool // listing fails
}

func (b *memBucket) List(context.Context) ([]deploy.Object, error) {
	if b.denied {
		return nil, errors.New("AccessDenied")
	}
	var out []deploy.Object
	for k, v := range b.objects {
		out = append(out, deploy.Object{Key: k, Size: int64(len(v))})
	}
	return out, nil
}

func (b *memBucket) Put(_ context.Context, key string, body io.ReadSeeker, meta deploy.Meta) error {
	if b.fail {
		return fmt.Errorf("no space")
	}
	data, err := io.ReadAll(body)
	b.objects[key] = string(data)
	b.ops = append(b.ops, fmt.Sprintf("put %s with %d files served", key, b.served()))
	return err
}

func (b *memBucket) Delete(_ context.Context, keys []string) ([]string, error) {
	for _, k := range keys {
		delete(b.objects, k)
		b.ops = append(b.ops, "delete "+k)
	}
	return keys, nil
}

type world struct {
	t      *testing.T
	cf     *fakeCloudflare
	bucket *memBucket
	cfg    *site.Config
	api    *api
	waits  int
	log    bytes.Buffer
	opts   deploy.Options
	clock  time.Time
}

func newWorld(t *testing.T) *world {
	w := &world{t: t, clock: time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC)}
	w.cf = &fakeCloudflare{t: t, stored: map[string]upload{}, fail: map[string]int{}, dev: true, subdomain: "acct"}
	w.bucket = &memBucket{objects: map[string]string{}, served: func() int { return len(w.cf.served) }}
	srv := httptest.NewServer(w.cf)
	t.Cleanup(srv.Close)
	w.api = newAPI(srv.URL, testAccount, "secret-token")
	w.api.wait = func(context.Context, time.Duration) error { w.waits++; return nil }
	w.cfg = &site.Config{BaseURL: "https://example.com", Serve: site.Serve{NotFound: "/error.html"}, Cloudflare: &site.Cloudflare{Worker: "example-com"}}
	w.opts = deploy.Options{DeadlinePath: filepath.Join(t.TempDir(), "state", "delete.json"), Now: func() time.Time { return w.clock }, Log: &w.log}
	return w
}

// cssURL is the URL of an asset with the content "css".
var cssURL = resource.NewMap().AddAsset("", "", ".css", []byte("css"))

// build returns a build with files. Media is under its prefix, and an asset is
// at the URL for its content; everything else is HTML unless it ends in .txt.
func build(t *testing.T, files map[string]string) (images.Map, *resource.Map) {
	t.Helper()
	media, m := images.Map{}, resource.NewMap()
	for u, content := range files {
		if strings.HasPrefix(u, resource.MediaPrefix) {
			p := filepath.Join(t.TempDir(), "media")
			if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			media[u] = &images.Media{Path: u, Source: "test" + u, ContentType: "image/jpeg", File: p, Sum: sha256.Sum256([]byte(content))}
			continue
		}
		if u == cssURL {
			m.AddAsset("test"+u, "text/css; charset=utf-8", ".css", []byte(content))
			continue
		}
		contentType := "text/html; charset=utf-8"
		if strings.HasSuffix(u, ".txt") {
			contentType = "text/plain; charset=utf-8"
		}
		r, err := m.Reserve(u, "test"+u)
		if err == nil {
			err = r.Fill(contentType, resource.Bytes(content))
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return media, m
}

// deploy deploys files and returns the URL and log.
func (w *world) deploy(files map[string]string) (string, string, error) {
	w.t.Helper()
	w.log.Reset()
	w.cf.log, w.bucket.ops = nil, nil
	media, m := build(w.t, files)
	u, err := deployTo(context.Background(), w.cfg, w.bucket, w.api, media, m, w.opts)
	return u, w.log.String(), err
}

func (w *world) mustDeploy(files map[string]string) (string, string) {
	w.t.Helper()
	u, log, err := w.deploy(files)
	if err != nil {
		w.t.Fatalf("Deploy: %v\n%s", err, log)
	}
	return u, log
}

func (w *world) paths() string {
	return strings.Join(slices.Sorted(maps.Keys(w.cf.served)), " ")
}

var v1 = map[string]string{
	"/":                        "home",
	"/articles/Hello%20World/": "hello",
	"/error.html":              "not found",
	"/robots.txt":              "same",
	"/same.html":               "same",
	cssURL:                     "css",
	"/_media/aa/a.jpg":         "a",
}

func TestFirstDeployment(t *testing.T) {
	w := newWorld(t)
	u, log := w.mustDeploy(v1)
	if u != "https://example-com.acct.workers.dev" {
		t.Errorf("URL = %s", u)
	}
	if want := "/404.html " + cssURL + " /articles/Hello World/index.html /error.html /index.html /robots.txt /same.html"; w.paths() != want {
		t.Errorf("served %s\nwant %s", w.paths(), want)
	}
	if got := w.cf.served["/404.html"]; got != (upload{"text/html; charset=utf-8", "not found"}) {
		t.Errorf("/404.html = %+v", got)
	}
	// Files with the same content but different types must not be confused.
	if got := w.cf.served["/robots.txt"]; got != (upload{"text/plain; charset=utf-8", "same"}) {
		t.Errorf("/robots.txt = %+v", got)
	}
	if got := w.cf.served["/same.html"]; got != (upload{"text/html; charset=utf-8", "same"}) {
		t.Errorf("/same.html = %+v", got)
	}
	// Media is in place before the pages that need it.
	if got := strings.Join(w.bucket.ops, "; "); got != "put _media/aa/a.jpg with 0 files served" {
		t.Errorf("bucket: %s", got)
	}
	config := w.cf.metadata["assets"].(map[string]any)["config"]
	want := map[string]any{"html_handling": "auto-trailing-slash", "not_found_handling": "404-page",
		"_headers": "/_assets/*\n  Cache-Control: public, max-age=31536000, immutable\n"}
	if !maps.Equal(config.(map[string]any), want) {
		t.Errorf("config = %v\nwant %v", config, want)
	}
	for _, line := range []string{"N /_media/aa/a.jpg\n", "N /articles/Hello%20World/\n", "N /404.html\n",
		"Published 7 files to the Worker example-com.\n", "example.com is not a custom domain of the Worker example-com.\n"} {
		if !strings.Contains(log, line) {
			t.Errorf("the log lacks %q:\n%s", line, log)
		}
	}
	if strings.Contains(log, "secret-token") || strings.Contains(log, "jwt") {
		t.Errorf("the log has a secret:\n%s", log)
	}
}

func TestLaterDeployment(t *testing.T) {
	w := newWorld(t)
	w.mustDeploy(v1)
	w.cf.domains = []string{"Example.com"}
	w.cf.tags = []string{"mine"}

	v2 := maps.Clone(v1)
	delete(v2, "/robots.txt")
	delete(v2, "/_media/aa/a.jpg")
	v2["/"], v2["/_media/bb/b.jpg"] = "home v2", "b"
	u, log := w.mustDeploy(v2)
	if u != "https://example.com" || strings.Contains(log, "custom domain") {
		t.Errorf("URL = %s, log:\n%s", u, log)
	}
	if w.cf.served["/index.html"].data != "home v2" || w.cf.served["/robots.txt"].data != "" || len(w.cf.served) != 6 {
		t.Errorf("served %s", w.paths())
	}
	// Only changed files are sent. Old media stays for earlier versions.
	if want := "N /_media/bb/b.jpg\nN /\nPublished 6 files to the Worker example-com.\nR /_media/aa/a.jpg until 2026-11-05T12:00:00Z\n"; log != want {
		t.Errorf("log:\n%swant:\n%s", log, want)
	}
	if !slices.Equal(w.cf.tags, []string{"mine"}) {
		t.Errorf("tags = %q", w.cf.tags)
	}

	// Nothing changed, so nothing is sent.
	if _, log := w.mustDeploy(v2); log != "Published 6 files to the Worker example-com.\n" {
		t.Errorf("log:\n%s", log)
	}

	w.clock = w.clock.Add(GracePeriod)
	if _, log := w.mustDeploy(v2); !strings.Contains(log, "D /_media/aa/a.jpg\n") || len(w.bucket.objects) != 1 {
		t.Errorf("objects = %v, log:\n%s", w.bucket.objects, log)
	}
}

func TestEmptySubdomain(t *testing.T) {
	w := newWorld(t)
	w.cf.subdomain = ""
	if u, _ := w.mustDeploy(v1); u != "" {
		t.Errorf("URL = %q, want empty when the account has no workers.dev subdomain", u)
	}
}

func TestDryRun(t *testing.T) {
	w := newWorld(t)
	w.opts.DryRun = true
	_, log := w.mustDeploy(v1)
	if want := "Dry run: nothing will be changed.\nN /_media/aa/a.jpg\nA deployment would publish 7 files to the Worker example-com.\n"; log != want {
		t.Errorf("log:\n%swant:\n%s", log, want)
	}
	for _, call := range w.cf.log {
		if !strings.HasPrefix(call, "GET ") {
			t.Errorf("a dry run called %s", call)
		}
	}
	if len(w.bucket.objects) != 0 {
		t.Errorf("a dry run uploaded %v", w.bucket.objects)
	}
}

// TestMissingWorker checks that a missing Worker stops a deployment before
// any change, because vaultsite does not create Workers.
func TestMissingWorker(t *testing.T) {
	for _, dryRun := range []bool{false, true} {
		w := newWorld(t)
		w.cf.noWorker = true
		w.opts.DryRun = dryRun
		_, _, err := w.deploy(v1)
		if err == nil || !strings.Contains(err.Error(), "found no Worker example-com; create it in the Cloudflare dashboard") {
			t.Errorf("err = %v", err)
		}
		if w.cf.served != nil || len(w.bucket.objects) != 0 {
			t.Error("the deployment changed something")
		}
	}
}

// TestRefused checks that a refusal names the permission that is missing.
func TestRefused(t *testing.T) {
	w := newWorld(t)
	w.api.token = "other-token"
	_, _, err := w.deploy(v1)
	if want := "Authentication error (code 10000) (HTTP status 403); check that the API token has Editor permission for the Worker example-com"; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("err = %v, want %q", err, want)
	}
}

// TestFailures checks that a failed deployment leaves the site and its media,
// and that the next one completes.
func TestFailures(t *testing.T) {
	v2 := map[string]string{"/": "home v2", "/_media/bb/b.jpg": "b"}
	const publish = "PUT /workers/scripts/example-com"
	tests := []struct {
		name    string
		breakIt func(w *world)
		want    string
	}{
		{"media", func(w *world) { w.bucket.fail = true }, "no space"},
		{"session", func(w *world) { w.cf.fail["POST /workers/scripts/example-com/assets-upload-session"] = maxAttempts }, "uploading files to the Worker"},
		{"upload", func(w *world) { w.cf.fail["POST /workers/assets/upload"] = maxAttempts }, "Cloudflare API: Bad Gateway (HTTP status 502)"},
		{"publish", func(w *world) { w.cf.fail[publish] = maxAttempts }, "publishing the Worker example-com"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld(t)
			w.mustDeploy(v1)
			tt.breakIt(w)
			_, log, err := w.deploy(v2)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
			if w.cf.served["/index.html"].data != "home" || w.bucket.objects["_media/aa/a.jpg"] != "a" || strings.Contains(log, "R /") {
				t.Errorf("the failure changed the site; log:\n%s", log)
			}
			w.bucket.fail = false
			w.mustDeploy(v2)
			if w.paths() != "/index.html" || w.cf.served["/index.html"].data != "home v2" {
				t.Errorf("served %s", w.paths())
			}
		})
	}

	t.Run("brief", func(t *testing.T) {
		w := newWorld(t)
		w.cf.fail[publish] = 2
		w.mustDeploy(v1)
		if w.waits != 2 {
			t.Errorf("%d waits, want 2", w.waits)
		}
	})

	t.Run("bad json does not retry", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, "not json")
		}))
		defer srv.Close()
		waits := 0
		a := newAPI(srv.URL, testAccount, "secret-token")
		a.wait = func(context.Context, time.Duration) error { waits++; return nil }
		if err := a.sendJSON(context.Background(), "GET", "/test", nil, nil); err == nil || waits != 0 {
			t.Errorf("err = %v, waits = %d; want non-nil err with 0 waits", err, waits)
		}
	})
}

func TestNotFound(t *testing.T) {
	w := newWorld(t)
	handling := func() any {
		return w.cf.metadata["assets"].(map[string]any)["config"].(map[string]any)["not_found_handling"]
	}
	w.mustDeploy(map[string]string{"/": "home"}) // /error.html is not published
	if handling() != "none" || w.paths() != "/index.html" {
		t.Errorf("without a page: handling = %v, served %s", handling(), w.paths())
	}
	w.mustDeploy(map[string]string{"/": "home", "/error.html": "error", "/404.html": "own"})
	if handling() != "404-page" || w.cf.served["/404.html"].data != "own" {
		t.Errorf("with its own page: handling = %v, served %v", handling(), w.cf.served)
	}
}

func TestLargeFile(t *testing.T) {
	w := newWorld(t)
	media, m := build(t, v1)
	r, err := m.Reserve("/big.pdf", "content/big.pdf")
	if err == nil {
		err = r.Fill("application/pdf", resource.File{Path: "/nonexistent", Size: maxFileSize + 1})
	}
	if err != nil {
		t.Fatal(err)
	}
	_, err = deployTo(context.Background(), w.cfg, w.bucket, w.api, media, m, w.opts)
	if err == nil || !strings.Contains(err.Error(), "content/big.pdf: the file is over 25 MiB") {
		t.Errorf("err = %v", err)
	}
	if len(w.cf.log) != 0 || len(w.bucket.objects) != 0 {
		t.Error("the deployment started")
	}
}

// TestMediaBucket checks the R2 endpoint, key prefix, and credentials.
func TestMediaBucket(t *testing.T) {
	for _, accountToken := range []bool{false, true} {
		cf := &fakeCloudflare{t: t, accountToken: accountToken}
		srv := httptest.NewServer(cf)
		defer srv.Close()
		var got *http.Request
		r2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = r }))
		defer r2.Close()

		cfg := &site.Config{BaseURL: "https://example.com", Cloudflare: &site.Cloudflare{
			Worker: "example-com", Media: site.Media{Bucket: "media", URL: "https://media.example.com", Prefix: "example.com"}}}
		bucket, err := mediaBucket(context.Background(), cfg, newAPI(srv.URL, testAccount, "secret-token"), r2.URL)
		if err != nil {
			t.Fatal(err)
		}
		if err := bucket.Put(context.Background(), "_media/aa/a.jpg", strings.NewReader("a"), deploy.Meta{}); err != nil {
			t.Fatal(err)
		}
		id := "token-id"
		if accountToken {
			id = "account-token-id"
		}
		if got.URL.Path != "/media/example.com/aa/a.jpg" || !strings.Contains(got.Header.Get("Authorization"), "Credential="+id+"/") || !strings.Contains(got.Header.Get("Authorization"), "/auto/s3/") {
			t.Errorf("request to %s with %s", got.URL.Path, got.Header.Get("Authorization"))
		}
	}
}

func TestTokenErrors(t *testing.T) {
	cfg := &site.Config{BaseURL: "https://example.com", Cloudflare: &site.Cloudflare{Worker: "w", Media: site.Media{Bucket: "b", URL: "https://m.example.com", Prefix: "p"}}}
	check := func(t *testing.T, err error, want, notWant string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want %q", err, want)
		} else if notWant != "" && strings.Contains(err.Error(), notWant) {
			t.Errorf("err = %v, which has %q", err, notWant)
		}
	}

	environment := []struct {
		name, account, token string
		want, notWant        string
	}{
		{"no account", "", "x", "no account", ""},
		{"invalid account", "not-hex", "x", "32 lowercase hex digits", ""},
		{"no token", testAccount, " ", "no API token", ""},
		{"bracketed paste", testAccount, "\x1b[200~secret-token\x1b[201~", "invisible character", "secret"},
		{"quotes", testAccount, `"secret-token"`, "invisible character", "secret"},
		{"space", testAccount, "secret token", "invisible character", "secret"},
	}
	for _, tt := range environment {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(accountVar, tt.account)
			t.Setenv(tokenVar, tt.token)
			_, err := Deploy(context.Background(), cfg, nil, resource.NewMap(), deploy.Options{})
			check(t, err, tt.want, tt.notWant)
		})
	}

	srv := httptest.NewServer(&fakeCloudflare{t: t})
	defer srv.Close()
	rejected := []struct {
		name, token   string
		want, notWant string
	}{
		{"wrong token", "wrong-token", "Authentication error (code 10000)", "wrong-token"},
		{"quoted token", `"secret-token"`, "Invalid request headers (code 6003): Invalid format for Authorization header (code 6111) (HTTP status 400); copy the whole token, without quotes or spaces", ""},
	}
	for _, tt := range rejected {
		t.Run(tt.name, func(t *testing.T) {
			_, err := mediaBucket(context.Background(), cfg, newAPI(srv.URL, testAccount, tt.token), "")
			check(t, err, tt.want, tt.notWant)
		})
	}
}

func TestDeadlinePath(t *testing.T) {
	path := func(account, bucket, prefix string) string {
		cfg := &site.Config{Dir: "/site", Cloudflare: &site.Cloudflare{Media: site.Media{Bucket: bucket, Prefix: prefix}}}
		return deadlinePath(cfg, account)
	}
	got := path("a", "shared", "example.com")
	if ok, _ := filepath.Match(filepath.Join("/site", "state", "delete-r2-shared-????????????????.json"), got); !ok {
		t.Errorf("deadlinePath = %q", got)
	}
	if again := path("a", "shared", "example.com"); again != got {
		t.Errorf("deadlinePath changed from %q to %q", got, again)
	}
	for _, other := range []string{path("b", "shared", "example.com"), path("a", "other", "example.com"), path("a", "shared", "Example.com")} {
		if strings.EqualFold(other, got) {
			t.Errorf("two destinations share %q", got)
		}
	}
}

// TestPrefixesKeepTheirOwnDeadlines deploys one site directory to two prefixes
// of a bucket, whose media has the same keys.
func TestPrefixesKeepTheirOwnDeadlines(t *testing.T) {
	dir := t.TempDir()
	destination := func(prefix string) *world {
		w := newWorld(t)
		w.cfg.Dir = dir
		w.cfg.Cloudflare.Media = site.Media{Bucket: "shared", Prefix: prefix}
		w.opts.DeadlinePath = deadlinePath(w.cfg, testAccount)
		w.mustDeploy(v1)
		return w
	}
	production, staging := destination("production"), destination("staging")
	v2 := map[string]string{"/": "home"}
	staging.mustDeploy(v2)

	production.clock = production.clock.Add(GracePeriod + 24*time.Hour)
	production.mustDeploy(v2)
	if _, ok := production.bucket.objects["_media/aa/a.jpg"]; !ok {
		t.Error("production's media was deleted at staging's deadline")
	}
}
