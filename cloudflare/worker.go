package cloudflare

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"slices"
	"strings"

	"github.com/garyburd/vaultsite/resource"
)

// compatibilityDate selects the behavior of Cloudflare's static file server.
const compatibilityDate = "2026-12-01"

// headers is a _headers file. Cloudflare has browsers check for a new copy of
// every file by default, which suits pages but not content-addressed files.
const headers = resource.AssetPrefix + "*\n  Cache-Control: " + resource.ImmutableCacheControl + "\n"

// worker is the Worker that serves a site. It is created in the Cloudflare
// dashboard, so that the API token needs permission for it alone.
type worker struct {
	api  *api
	name string

	// load sets the fields below.
	tags    []string
	domains []string
	// dev reports whether the Worker has a workers.dev address.
	dev bool
}

// load reads the Worker's settings. It fails if the Worker is missing.
func (w *worker) load(ctx context.Context) error {
	var settings struct {
		Tags      []string `json:"tags"`
		Subdomain struct {
			Enabled bool `json:"enabled"`
		} `json:"subdomain"`
		References struct {
			Domains []struct {
				Hostname string `json:"hostname"`
			} `json:"domains"`
		} `json:"references"`
	}
	err := w.api.sendJSON(ctx, "GET", "/accounts/{account}/workers/workers/"+w.name, nil, &settings)
	if hasStatus(err, http.StatusNotFound) {
		return fmt.Errorf("found no Worker %s; create it in the Cloudflare dashboard, give the API token Editor permission for it, or set cloudflare.worker to its name", w.name)
	}
	if err != nil {
		return fmt.Errorf("reading the Worker %s: %w", w.name, w.needs(err))
	}
	w.tags, w.dev = settings.Tags, settings.Subdomain.Enabled
	for _, d := range settings.References.Domains {
		w.domains = append(w.domains, d.Hostname)
	}
	return nil
}

// needs adds the permission that the Worker's requests need to err.
func (w *worker) needs(err error) error {
	return needs(err, "Editor permission for the Worker "+w.name)
}

func (w *worker) hasDomain(host string) bool {
	return slices.ContainsFunc(w.domains, func(d string) bool { return strings.EqualFold(d, host) })
}

// address returns the Worker's workers.dev URL, or "" if it has none.
func (w *worker) address(ctx context.Context) (string, error) {
	if !w.dev {
		return "", nil
	}
	var account struct {
		Subdomain string `json:"subdomain"`
	}
	if err := w.api.sendJSON(ctx, "GET", "/accounts/{account}/workers/subdomain", nil, &account); err != nil {
		return "", err
	}
	if account.Subdomain == "" {
		return "", nil
	}
	return "https://" + w.name + "." + account.Subdomain + ".workers.dev", nil
}

// publish makes files the only files that the Worker serves. The change takes
// effect at once, when every file is uploaded.
func (w *worker) publish(ctx context.Context, files []file, hasNotFound bool, log io.Writer) error {
	token, err := w.upload(ctx, files, log)
	if err != nil {
		return fmt.Errorf("uploading files to the Worker %s: %w", w.name, w.needs(err))
	}

	notFoundHandling := "none"
	if hasNotFound {
		notFoundHandling = "404-page"
	}
	// Replacing the Worker's script would otherwise clear its tags.
	tags := w.tags
	if tags == nil {
		tags = []string{}
	}
	metadata, err := json.Marshal(map[string]any{
		"compatibility_date": compatibilityDate,
		"tags":               tags,
		"assets": map[string]any{
			"jwt": token,
			"config": map[string]any{
				// Serves articles/index.html at /articles/, as links expect.
				"html_handling":      "auto-trailing-slash",
				"not_found_handling": notFoundHandling,
				"_headers":           headers,
			},
		},
	})
	if err != nil {
		return err
	}
	form := newForm()
	form.add("metadata", "", "application/json", metadata)
	req, err := form.request("PUT", "/accounts/{account}/workers/scripts/"+w.name)
	if err != nil {
		return err
	}
	if err := w.api.do(ctx, req, nil); err != nil {
		return fmt.Errorf("publishing the Worker %s: %w", w.name, w.needs(err))
	}
	fmt.Fprintf(log, "Published %d files to the Worker %s.\n", len(files), w.name)
	return nil
}

// upload sends the files that Cloudflare does not have and returns the token
// that attaches all of files to the Worker.
func (w *worker) upload(ctx context.Context, files []file, log io.Writer) (string, error) {
	type entry struct {
		Hash string `json:"hash"`
		Size int64  `json:"size"`
	}
	manifest := make(map[string]entry)
	byHash := make(map[string][]file)
	for _, f := range files {
		manifest[f.path] = entry{f.hash, f.size}
		byHash[f.hash] = append(byHash[f.hash], f)
	}
	var session struct {
		JWT string `json:"jwt"`
		// Buckets lists the hashes to send, grouped by request.
		Buckets [][]string `json:"buckets"`
	}
	err := w.api.sendJSON(ctx, "POST", "/accounts/{account}/workers/scripts/"+w.name+"/assets-upload-session",
		map[string]any{"manifest": manifest}, &session)
	if err != nil {
		return "", err
	}
	// With nothing to send, the session's token already attaches the files.
	// Otherwise, the response to the last group has that token.
	done := ""
	if len(session.Buckets) == 0 {
		done = session.JWT
	}
	for _, hashes := range session.Buckets {
		form := newForm()
		for _, h := range hashes {
			same := byHash[h]
			if len(same) == 0 {
				return "", fmt.Errorf("Cloudflare asked for a file with the unknown hash %s", h)
			}
			f := same[0]
			data, err := f.read()
			if err != nil {
				return "", err
			}
			if hash(f.res.ContentType, data) != h {
				return "", fmt.Errorf("%s changed during the deployment; deploy again", f.res.Source)
			}
			form.add(h, h, f.res.ContentType, []byte(base64.StdEncoding.EncodeToString(data)))
		}
		req, err := form.request("POST", "/accounts/{account}/workers/assets/upload?base64=true")
		if err != nil {
			return "", err
		}
		req.token = session.JWT
		var result struct {
			JWT string `json:"jwt"`
		}
		if err := w.api.do(ctx, req, &result); err != nil {
			return "", err
		}
		if result.JWT != "" {
			done = result.JWT
		}
		for _, h := range hashes {
			for _, f := range byHash[h] {
				fmt.Fprintf(log, "N %s\n", f.url)
			}
		}
	}
	if done == "" {
		return "", errors.New("Cloudflare did not confirm the upload")
	}
	return done, nil
}

// form builds a multipart request body. Its writes cannot fail.
type form struct {
	body bytes.Buffer
	w    *multipart.Writer
}

func newForm() *form {
	f := &form{}
	f.w = multipart.NewWriter(&f.body)
	return f
}

func (f *form) add(name, filename, contentType string, data []byte) {
	h := textproto.MIMEHeader{}
	if filename == "" {
		h.Set("Content-Disposition", fmt.Sprintf("form-data; name=%q", name))
	} else {
		h.Set("Content-Disposition", multipart.FileContentDisposition(name, filename))
	}
	h.Set("Content-Type", contentType)
	p, _ := f.w.CreatePart(h)
	p.Write(data)
}

func (f *form) request(method, path string) (request, error) {
	if err := f.w.Close(); err != nil {
		return request{}, err
	}
	return request{method: method, path: path, contentType: f.w.FormDataContentType(), body: f.body.Bytes()}, nil
}
