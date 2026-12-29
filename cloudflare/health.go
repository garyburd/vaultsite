package cloudflare

import (
	"bytes"
	"context"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/garyburd/vaultsite/resource"
	"github.com/garyburd/vaultsite/site"
)

// Health probes the published site that cfg describes, as a visitor would,
// without credentials. It checks that Cloudflare serves the home page, that a
// missing page has status 404, that files under /_assets/ are cached for
// good, that an image allows downloads from pages, and that nobody can list
// the bucket. It logs a line for each check and returns the number of
// problems.
func Health(ctx context.Context, cfg *site.Config, log io.Writer) int {
	h := &health{client: http.DefaultClient, log: log, cfg: cfg}
	account, err := accountID(cfg)
	if err != nil {
		h.accountErr = err
	} else if account != "" {
		h.r2URL = r2URL(account)
	}
	return h.run(ctx)
}

// health holds the state of Health.
type health struct {
	client     *http.Client
	log        io.Writer
	cfg        *site.Config
	r2URL      string // R2's S3 endpoint, or "" if the account is unknown
	accountErr error  // why the account ID is unusable, or nil
	problems   int
}

func (h *health) run(ctx context.Context) int {
	home := h.checkPages(ctx)
	h.checkAssets(ctx, home)
	h.checkDownloads(ctx, h.findImage(ctx, home))
	h.checkListing(ctx)
	return h.problems
}

func (h *health) report(check string, err error) {
	if err != nil {
		h.problems++
		fmt.Fprintf(h.log, "FAIL  %s: %v\n", check, err)
		return
	}
	fmt.Fprintf(h.log, "ok    %s\n", check)
}

func (h *health) skip(check, reason string) {
	fmt.Fprintf(h.log, "skip  %s: %s\n", check, reason)
}

// checkPages probes the home page and a missing page, and returns the body of
// the home page.
func (h *health) checkPages(ctx context.Context) []byte {
	home := h.cfg.BaseURL + "/"
	resp, body, err := h.fetch(ctx, home, nil)
	if err == nil {
		err = wantStatus(resp, http.StatusOK)
	}
	h.report(home+" responds", err)
	if err == nil {
		// Cloudflare names itself in the Server header of what it serves.
		if server := resp.Header.Get("Server"); !strings.EqualFold(server, "cloudflare") {
			err = fmt.Errorf("the Server header is %q; point the domain at the Worker", server)
		}
		h.report(home+" is served by Cloudflare", err)
	}

	missing := h.cfg.BaseURL + "/vaultsite-health-check-missing-page"
	resp, _, err = h.fetch(ctx, missing, nil)
	if err == nil {
		err = wantStatus(resp, http.StatusNotFound)
	}
	if err == nil && h.cfg.Serve.NotFound != "" && !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		err = fmt.Errorf("%s is not the page of serve.not_found", missing)
	}
	h.report("a missing page has status 404", err)
	return body
}

// checkAssets probes the first file under /_assets/ that the home page refers
// to. Its URL changes with its content, so browsers may keep it for good.
func (h *health) checkAssets(ctx context.Context, home []byte) {
	check := "files under " + resource.AssetPrefix + " are cached for good"
	m := regexp.MustCompile(`(?:` + regexp.QuoteMeta(h.cfg.BaseURL) + `)?` + regexp.QuoteMeta(resource.AssetPrefix) + `[^"'\s<>)]+`).Find(home)
	if m == nil {
		h.skip(check, "the home page refers to none")
		return
	}
	u := html.UnescapeString(string(m))
	if strings.HasPrefix(u, "/") {
		u = h.cfg.BaseURL + u
	}
	resp, _, err := h.fetch(ctx, u, nil)
	if err == nil {
		err = wantStatus(resp, http.StatusOK)
	}
	if err == nil {
		if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "immutable") {
			err = fmt.Errorf("%s has Cache-Control %q, want %q", u, cc, resource.ImmutableCacheControl)
		}
	}
	h.report(check, err)
}

// maxCrawl limits the pages that findImage reads.
const maxCrawl = 50

var hrefRE = regexp.MustCompile(`href="([^"#?]+)`)

// findImage returns the URL of an image that the site shows, or "" if it
// finds none. It reads the home page and then the pages it links to, in order,
// up to maxCrawl pages.
func (h *health) findImage(ctx context.Context, home []byte) string {
	imageRE := regexp.MustCompile(regexp.QuoteMeta(h.cfg.Cloudflare.Media.BaseURL()) + `[^"'\s<>)]+`)
	base, _ := url.Parse(h.cfg.BaseURL + "/") // The configuration validated it.
	queue, seen := []*url.URL{base}, map[string]bool{base.String(): true}
	for i := 0; i < len(queue) && i < maxCrawl; i++ {
		page := queue[i]
		body := home
		if i > 0 {
			resp, b, err := h.fetch(ctx, page.String(), nil)
			if err != nil || resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
				continue
			}
			body = b
		}
		if m := imageRE.Find(body); m != nil {
			return html.UnescapeString(string(m))
		}
		for _, m := range hrefRE.FindAllSubmatch(body, -1) {
			u, err := page.Parse(html.UnescapeString(string(m[1])))
			if err != nil || u.Host != base.Host || strings.HasPrefix(u.Path, resource.AssetPrefix) || seen[u.String()] {
				continue
			}
			seen[u.String()] = true
			queue = append(queue, u)
		}
	}
	return ""
}

// checkDownloads checks that the media domain serves image, with the header
// that downloads in $gallery.js need. The response must have it whether or
// not the request has an Origin header: a browser may reuse a cached response
// to either.
func (h *health) checkDownloads(ctx context.Context, image string) {
	media, _ := url.Parse(h.cfg.Cloudflare.Media.URL) // The configuration validated it.
	mediaHost := media.Hostname()
	if image == "" {
		h.skip(mediaHost+" lets pages download images", fmt.Sprintf("found no image within %d pages of the home page", maxCrawl))
		return
	}
	var err error
	for _, origin := range []string{"", h.cfg.BaseURL} {
		header := http.Header{}
		if origin != "" {
			header.Set("Origin", origin)
		}
		var resp *http.Response
		resp, _, err = h.fetch(ctx, image, header)
		if err == nil {
			err = wantStatus(resp, http.StatusOK)
		}
		if err != nil {
			h.report(mediaHost+" serves images", err)
			return
		}
		if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "*" {
			err = fmt.Errorf("%s has Access-Control-Allow-Origin %q, want \"*\"; add a response header transform rule for %s", image, got, mediaHost)
			break
		}
	}
	h.report(mediaHost+" serves images", nil)
	h.report(mediaHost+" lets pages download images", err)
}

// checkListing checks that neither the media domain nor R2's S3 endpoint
// lists objects to anonymous requests. A listing would reveal every image,
// including those of secret pages.
func (h *health) checkListing(ctx context.Context) {
	urls := []string{h.cfg.Cloudflare.Media.URL + "/", h.cfg.Cloudflare.Media.URL + "/?list-type=2", h.cfg.Cloudflare.Media.BaseURL()}
	if h.r2URL != "" {
		urls = append(urls, h.r2URL+"/"+url.PathEscape(h.cfg.Cloudflare.Media.Bucket)+"?list-type=2")
	}
	var err error
	for _, u := range urls {
		resp, body, e := h.fetch(ctx, u, nil)
		if e != nil {
			err = e
			break
		}
		if resp.StatusCode/100 == 2 && bytes.Contains(body, []byte("<ListBucketResult")) {
			err = fmt.Errorf("%s lists the bucket's objects", u)
			break
		}
	}
	if err == nil && h.accountErr != nil {
		err = fmt.Errorf("cannot check R2's S3 endpoint: %w", h.accountErr)
	}
	h.report("nobody can list the bucket", err)
}

func wantStatus(resp *http.Response, status int) error {
	if resp.StatusCode != status {
		return fmt.Errorf("%s has HTTP status %d, want %d", resp.Request.URL, resp.StatusCode, status)
	}
	return nil
}

// maxHealthBody limits how much of a response body a check reads.
const maxHealthBody = 4 << 20

// fetch gets u without credentials and returns the response and the start of
// its body.
func (h *health) fetch(ctx context.Context, u string, header http.Header) (*http.Response, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, nil, err
	}
	for k, v := range header {
		req.Header[k] = v
	}
	resp, err := h.client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxHealthBody))
	if err != nil {
		return nil, nil, fmt.Errorf("reading %s: %w", u, err)
	}
	return resp, body, nil
}
