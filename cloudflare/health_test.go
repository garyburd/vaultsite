package cloudflare

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/garyburd/vaultsite/site"
)

// fakeWeb serves a published site, its media domain, and R2's S3 endpoint as
// visitors see them.
type fakeWeb struct {
	server        string // the Server header of the site
	missingStatus int    // status of a missing page
	assetCache    string // Cache-Control of assets
	images        bool   // a page shows an image
	cors          string // "always", "origin" (only with an Origin header), or "never"
	mediaListing  bool   // the media domain lists the bucket
	s3Listing     bool   // R2's S3 endpoint lists the bucket to anyone
	mediaBase     string
	requests      []string
}

func (f *fakeWeb) site(w http.ResponseWriter, r *http.Request) {
	f.requests = append(f.requests, r.URL.Path)
	w.Header().Set("Server", f.server)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	switch r.URL.Path {
	case "/":
		fmt.Fprint(w, `<link rel="stylesheet" href="/_assets/aa/site.css"><a href="https://elsewhere.example/">x</a><a href="about/">About</a><a href="/photos/#top">Photos</a>`)
	case "/about/":
		fmt.Fprint(w, `<a href="/">Home</a><a href="/about/">About</a>`)
	case "/photos/":
		if f.images {
			fmt.Fprintf(w, `<img src="%saa/a.jpg" srcset="%saa/a-640.jpg 640w">`, f.mediaBase, f.mediaBase)
		}
	case "/_assets/aa/site.css":
		w.Header().Set("Content-Type", "text/css")
		w.Header().Set("Cache-Control", f.assetCache)
		fmt.Fprint(w, "css")
	default:
		w.WriteHeader(f.missingStatus)
		fmt.Fprint(w, "<title>Oops</title>")
	}
}

func (f *fakeWeb) media(w http.ResponseWriter, r *http.Request) {
	if f.cors == "always" || f.cors == "origin" && r.Header.Get("Origin") != "" {
		w.Header().Set("Access-Control-Allow-Origin", "*")
	}
	switch {
	case r.URL.Path == "/example.com/aa/a.jpg":
		fmt.Fprint(w, "jpeg")
	case r.URL.Path == "/" && f.mediaListing:
		fmt.Fprint(w, "<?xml?><ListBucketResult><Contents><Key>example.com/aa/a.jpg</Key></Contents></ListBucketResult>")
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *fakeWeb) s3(w http.ResponseWriter, r *http.Request) {
	if !f.s3Listing {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, "<Error><Code>InvalidArgument</Code></Error>")
		return
	}
	fmt.Fprint(w, "<ListBucketResult></ListBucketResult>")
}

// probe runs the checks on web and returns the number of problems and the log.
func (web *fakeWeb) probe(t *testing.T, withAccount bool) (int, string) {
	siteSrv := httptest.NewServer(http.HandlerFunc(web.site))
	defer siteSrv.Close()
	mediaSrv := httptest.NewServer(http.HandlerFunc(web.media))
	defer mediaSrv.Close()
	s3Srv := httptest.NewServer(http.HandlerFunc(web.s3))
	defer s3Srv.Close()
	cfg := &site.Config{
		BaseURL:    siteSrv.URL,
		Cloudflare: &site.Cloudflare{Media: site.Media{Bucket: "media", URL: mediaSrv.URL, Prefix: "example.com"}},
	}
	cfg.Serve.NotFound = "/error.html"
	web.mediaBase = cfg.Cloudflare.Media.BaseURL()
	var log bytes.Buffer
	h := &health{client: http.DefaultClient, log: &log, cfg: cfg}
	if withAccount {
		h.r2URL = s3Srv.URL
	}
	return h.run(context.Background()), log.String()
}

func newWeb() *fakeWeb {
	return &fakeWeb{server: "cloudflare", missingStatus: 404, assetCache: "public, max-age=31536000, immutable", images: true, cors: "always"}
}

func TestHealth(t *testing.T) {
	tests := []struct {
		name  string
		setup func(web *fakeWeb)
		want  string // the failure, or "" for none
	}{
		{"healthy", func(*fakeWeb) {}, ""},
		{"elsewhere", func(web *fakeWeb) { web.server = "AmazonS3" }, `is served by Cloudflare: the Server header is "AmazonS3"`},
		{"missing page", func(web *fakeWeb) { web.missingStatus = 200 }, "a missing page has status 404: "},
		{"asset caching", func(web *fakeWeb) { web.assetCache = "max-age=0" }, `has Cache-Control "max-age=0"`},
		{"no CORS", func(web *fakeWeb) { web.cors = "never" }, `lets pages download images: `},
		{"CORS policy only", func(web *fakeWeb) { web.cors = "origin" }, `/example.com/aa/a.jpg has Access-Control-Allow-Origin "", want "*"; add a response header transform rule`},
		{"media listing", func(web *fakeWeb) { web.mediaListing = true }, "nobody can list the bucket: "},
		{"S3 listing", func(web *fakeWeb) { web.s3Listing = true }, "/media?list-type=2 lists the bucket's objects"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			web := newWeb()
			tt.setup(web)
			n, log := web.probe(t, true)
			if tt.want == "" {
				if n != 0 || strings.Count(log, "ok    ") != 7 {
					t.Errorf("%d problems; log:\n%s", n, log)
				}
				// The probe follows links within the site, once each.
				if got := strings.Join(web.requests, " "); got != "/ /vaultsite-health-check-missing-page /_assets/aa/site.css /about/ /photos/" {
					t.Errorf("requests: %s", got)
				}
				return
			}
			if n != 1 || !strings.Contains(log, "FAIL  ") || !strings.Contains(log, tt.want) {
				t.Errorf("%d problems, want 1 with %q; log:\n%s", n, tt.want, log)
			}
		})
	}
}

func TestHealthSkips(t *testing.T) {
	web := newWeb()
	web.images, web.s3Listing = false, true
	n, log := web.probe(t, false)
	if n != 0 || !strings.Contains(log, "skip  127.0.0.1 lets pages download images: found no image within 50 pages of the home page\n") {
		t.Errorf("%d problems; log:\n%s", n, log)
	}
}

func TestHealthMalformedAccount(t *testing.T) {
	t.Setenv(accountVar, "not-hex")
	web := newWeb()
	siteSrv := httptest.NewServer(http.HandlerFunc(web.site))
	defer siteSrv.Close()
	mediaSrv := httptest.NewServer(http.HandlerFunc(web.media))
	defer mediaSrv.Close()
	cfg := &site.Config{
		BaseURL:    siteSrv.URL,
		Cloudflare: &site.Cloudflare{Media: site.Media{Bucket: "media", URL: mediaSrv.URL, Prefix: "example.com"}},
	}
	web.mediaBase = cfg.Cloudflare.Media.BaseURL()
	var log bytes.Buffer
	n := Health(context.Background(), cfg, &log)
	want := "FAIL  nobody can list the bucket: cannot check R2's S3 endpoint: CLOUDFLARE_ACCOUNT_ID must be 32 lowercase hex digits\n"
	if n != 1 || !strings.Contains(log.String(), want) {
		t.Errorf("%d problems, want 1 with %q; log:\n%s", n, want, log.String())
	}
}
