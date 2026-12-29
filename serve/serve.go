// Package serve previews a built site over HTTP with a Reload button.
// Successful reloads replace the site; failed reloads keep the previous build.
package serve

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/garyburd/vaultsite/images"
	"github.com/garyburd/vaultsite/resource"
	"github.com/garyburd/vaultsite/urlpath"
)

// noCache is the Cache-Control header of every response but a content-addressed
// file's, so that pages show the latest build.
const noCache = "no-cache, no-store, must-revalidate"

// Site is a build of a site.
type Site struct {
	// Resources is what to serve. It must not be nil.
	Resources *resource.Map
	// Images is the media to serve.
	Images images.Map
	// NotFound is the site URL of the page to show for missing URLs, or empty
	// for the built-in page.
	NotFound string
	// Failed says that the build failed and Resources may be incomplete.
	Failed bool
}

// Server is an HTTP handler for site previews.
type Server struct {
	rebuild func(context.Context, io.Writer) *Site

	// Each request sees one complete build.
	cur    atomic.Pointer[Site]
	failed atomic.Bool

	// reloadPath is random to avoid content collisions and fixed so old
	// Reload buttons still work.
	reloadPath string
	// Serialize builds to prevent concurrent cache-file writes.
	building chan struct{}
}

// New builds a preview by calling rebuild with ctx and a nil writer.
// It serves partial output even if the initial build fails or is canceled.
// HTML pages get a Reload button. Reloads call rebuild with the request
// context and an output writer; only successful reloads replace the site.
//
// Missing URLs get the page at Site.NotFound with status 404, or a built-in
// page if that is unset or unusable.
func New(ctx context.Context, rebuild func(context.Context, io.Writer) *Site) *Server {
	var id [8]byte
	if _, err := rand.Read(id[:]); err != nil {
		// crypto/rand does not fail on the systems Go supports.
		panic(err)
	}
	s := &Server{
		rebuild:    rebuild,
		reloadPath: "/" + hex.EncodeToString(id[:]),
		building:   make(chan struct{}, 1),
	}
	site := rebuild(ctx, nil)
	s.cur.Store(site)
	s.failed.Store(site.Failed)
	return s
}

// Failed reports whether the most recent build failed.
func (s *Server) Failed() bool {
	return s.failed.Load()
}

// ServeHTTP handles GET and HEAD requests for the current build and reload pages.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Cache-Control", noCache)
	switch r.URL.Path {
	case s.reloadPath:
		s.reloadPage(w, r)
		return
	case s.reloadPath + "/events":
		s.events(w, r)
		return
	}

	// Match S3 output keys, including equivalent directory and index.html paths.
	p := r.URL.EscapedPath()
	if p == "" {
		p = "/"
	}
	// Keep this build's image recipes even if a reload finishes during the request.
	cur := s.cur.Load()
	key, err := urlpath.Key(p)
	if err != nil {
		s.notFound(w, r, cur)
		return
	}
	var contentType string
	var content io.ReadSeekCloser
	immutable := resource.ReservedPrefix("/"+key) != ""
	if res := cur.Resources.ByKey(key); res != nil {
		contentType = res.ContentType
		content, err = res.Open()
	} else if m := cur.Images["/"+key]; m != nil {
		contentType = m.ContentType
		content, immutable, err = m.Open()
	} else {
		s.notFound(w, r, cur)
		return
	}
	w.Header().Set("Content-Type", contentType)
	if err != nil {
		s.failure(w, err)
		return
	}
	defer content.Close()
	// Mark only successful, current responses, so a browser retries a failed or
	// mismatched image.
	if immutable {
		w.Header().Set("Cache-Control", resource.ImmutableCacheControl)
	}
	if r.Method != http.MethodHead && strings.HasPrefix(contentType, "text/html") {
		page, err := io.ReadAll(content)
		if err != nil {
			s.failure(w, err)
			return
		}
		s.writeWithButton(w, http.StatusOK, page)
		return
	}
	// A zero modification time disables date-based cache validation.
	http.ServeContent(w, r, "", time.Time{}, content)
}

// button returns the Reload button's HTML, which is appended to pages to
// avoid parsing or rewriting them.
func (s *Server) button() string {
	return `
<a id="vaultsite-reload" href="` + s.reloadPath + `" style="position:fixed;right:12px;bottom:12px;z-index:2147483647;padding:6px 12px;border-radius:6px;background:#1f2937;color:#fff;font:14px/1.2 system-ui,sans-serif;text-decoration:none;opacity:.85">Reload</a>
<script>document.getElementById("vaultsite-reload").addEventListener("click",function(e){e.preventDefault();location.href="` + s.reloadPath + `?return="+encodeURIComponent(location.pathname+location.search+location.hash)})</script>
`
}

func (s *Server) writeWithButton(w http.ResponseWriter, status int, page []byte) {
	b := s.button()
	w.Header().Set("Content-Length", strconv.Itoa(len(page)+len(b)))
	w.WriteHeader(status)
	w.Write(page)
	io.WriteString(w, b)
}

func (s *Server) notFound(w http.ResponseWriter, r *http.Request, cur *Site) {
	contentType := "text/html; charset=utf-8"
	page := []byte("<!doctype html>\n<title>Not found</title>\n<p>404: nothing is published at " + html.EscapeString(r.URL.Path) + "</p>\n")
	// Loading the configuration validated the URL.
	key, _ := urlpath.Key(cur.NotFound)
	if res := cur.Resources.ByKey(key); cur.NotFound != "" && res != nil {
		content, err := res.Open()
		if err == nil {
			page, err = io.ReadAll(content)
			content.Close()
		}
		if err == nil {
			contentType = res.ContentType
		} else {
			// The built-in page says why the configured one was not shown.
			page = append(page, "<p>The configured not-found page could not be served: "+html.EscapeString(err.Error())+"</p>\n"...)
		}
	}
	w.Header().Set("Content-Type", contentType)
	if r.Method != http.MethodHead && strings.HasPrefix(contentType, "text/html") {
		// A failed first build may leave no other page with a Reload button.
		s.writeWithButton(w, http.StatusNotFound, page)
		return
	}
	w.WriteHeader(http.StatusNotFound)
	if r.Method != http.MethodHead {
		w.Write(page)
	}
}

func (s *Server) failure(w http.ResponseWriter, err error) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	http.Error(w, err.Error(), http.StatusInternalServerError)
}

// returnURL preserves the path, query, and fragment on the preview origin.
// Missing, invalid, or off-origin values return "/".
func returnURL(raw string) string {
	if !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") || strings.HasPrefix(raw, `/\`) {
		return "/"
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "" || u.Host != "" {
		return "/"
	}
	return u.String()
}

func (s *Server) reloadPage(w http.ResponseWriter, r *http.Request) {
	back := html.EscapeString(returnURL(r.URL.Query().Get("return")))
	events, _ := json.Marshal(s.reloadPath + "/events")
	page := `<!doctype html>
<html>
<head>
<meta charset="utf-8">
<title>Rebuilding</title>
<style>
body { font: 15px/1.4 system-ui, sans-serif; margin: 2em; }
#status { font-weight: 600; }
#out { white-space: pre-wrap; font: 13px/1.4 ui-monospace, monospace; background: #f3f4f6; padding: 1em; border-radius: 6px; min-height: 3em; }
a.button { display: inline-block; padding: 6px 12px; border-radius: 6px; background: #1f2937; color: #fff; text-decoration: none; }
</style>
</head>
<body>
<p><a class="button" href="` + back + `">Return to page</a></p>
<p id="status">Building…</p>
<pre id="out"></pre>
<script>
// Use "state" for the variable to avoid window.status.
var out = document.getElementById("out"), state = document.getElementById("status"), finished = false;
var es = new EventSource(` + string(events) + `);
es.addEventListener("output", function (e) { out.textContent += JSON.parse(e.data); });
es.addEventListener("done", function (e) {
  finished = true;
  es.close();
  state.textContent = e.data === "success" ? "Build succeeded." : "Build failed. The previous version is still being served.";
});
// Close on error to prevent EventSource reconnects from starting another build.
es.onerror = function () {
  es.close();
  if (!finished) { state.textContent = "Interrupted."; }
};
</script>
</body>
</html>
`
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if r.Method != http.MethodHead {
		io.WriteString(w, page)
	}
}

// eventWriter frames build output as flushed server-sent events.
type eventWriter struct {
	w      http.ResponseWriter
	rc     *http.ResponseController
	cancel context.CancelFunc
}

func (e *eventWriter) event(name, data string) error {
	_, err := fmt.Fprintf(e.w, "event: %s\ndata: %s\n\n", name, data)
	if err == nil {
		err = e.rc.Flush()
	}
	if err != nil {
		e.cancel()
	}
	return err
}

func (e *eventWriter) Write(p []byte) (int, error) {
	// JSON keeps newlines and any other byte inside one data line.
	data, _ := json.Marshal(string(p))
	if err := e.event("output", string(data)); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// Disconnecting cancels the rebuild so abandoned pages do not keep working.
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	select {
	case s.building <- struct{}{}:
		defer func() { <-s.building }()
	case <-ctx.Done():
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	ew := &eventWriter{w: w, rc: http.NewResponseController(w), cancel: cancel}
	if err := ew.rc.Flush(); err != nil {
		return
	}

	site := s.rebuild(ctx, ew)
	if ctx.Err() != nil {
		return
	}
	s.failed.Store(site.Failed)
	if site.Failed {
		ew.event("done", "failure")
		return
	}
	// Publish before signaling success so returning loads the new build.
	s.cur.Store(site)
	ew.event("done", "success")
}
