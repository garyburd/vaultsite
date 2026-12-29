package aws

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/garyburd/vaultsite/deploy"
	"github.com/garyburd/vaultsite/resource"
	"github.com/garyburd/vaultsite/site"
)

type fakeBucket struct {
	objects map[string][]byte
	failPut bool
}

func (b *fakeBucket) List(context.Context) ([]deploy.Object, error) {
	var out []deploy.Object
	for k, data := range b.objects {
		sum := md5.Sum(data)
		out = append(out, deploy.Object{Key: k, Size: int64(len(data)), ETag: hex.EncodeToString(sum[:])})
	}
	return out, nil
}

func (b *fakeBucket) Put(_ context.Context, key string, body io.ReadSeeker, _ deploy.Meta) error {
	if b.failPut {
		return errors.New("slow down")
	}
	data, err := io.ReadAll(body)
	b.objects[key] = data
	return err
}

func (b *fakeBucket) Delete(_ context.Context, keys []string) ([]string, error) {
	for _, k := range keys {
		delete(b.objects, k)
	}
	return keys, nil
}

type fakeCDN struct {
	calls int
	err   error
}

func (c *fakeCDN) InvalidateAll(context.Context) (string, error) {
	c.calls++
	return fmt.Sprintf("INV%d", c.calls), c.err
}

type world struct {
	t      *testing.T
	cfg    *site.Config
	bucket *fakeBucket
	cdn    *fakeCDN // nil if the site has none
	opts   Options
}

func newWorld(t *testing.T) *world {
	w := &world{t: t, cfg: &site.Config{Dir: t.TempDir()}, bucket: &fakeBucket{objects: map[string][]byte{}}, cdn: &fakeCDN{}, opts: Options{Invalidate: true}}
	w.cfg.S3.Bucket = "example.com"
	old := connect
	t.Cleanup(func() { connect = old })
	connect = func(_ context.Context, _ *site.Config, withCDN bool) (deploy.Bucket, invalidator, error) {
		if !withCDN || w.cdn == nil {
			return w.bucket, nil, nil
		}
		return w.bucket, w.cdn, nil
	}
	return w
}

// state returns the path of a file in the site's state directory.
func (w *world) state(name string) string {
	return filepath.Join(w.cfg.Dir, "state", name)
}

// deploy deploys a site with a home page and, if css is not empty, an asset.
// It returns the log.
func (w *world) deploy(home, css string) (string, error) {
	w.t.Helper()
	m := resource.NewMap()
	r, err := m.Reserve("/", "index.md")
	if err == nil {
		err = r.Fill("text/html; charset=utf-8", resource.Bytes(home))
	}
	if err != nil {
		w.t.Fatal(err)
	}
	if css != "" {
		m.AddAsset("site.css", "text/css; charset=utf-8", ".css", []byte(css))
	}
	var log bytes.Buffer
	opts := w.opts
	opts.Log = &log
	err = Deploy(context.Background(), w.cfg, nil, m, opts)
	return log.String(), err
}

func (w *world) mustDeploy(home, css string) string {
	w.t.Helper()
	log, err := w.deploy(home, css)
	if err != nil {
		w.t.Fatalf("Deploy: %v\n%s", err, log)
	}
	return log
}

func (w *world) pending() bool {
	_, err := os.Stat(w.state("invalidate-example.com"))
	return err == nil
}

func TestDeploy(t *testing.T) {
	tests := []struct {
		name      string
		change    func(w *world)
		home, css string
		want      string // the log
		wantCalls int    // after the first deployment's call
	}{
		{"unchanged", nil, "v1", "", "", 0},
		{"page changed", nil, "v2", "", "U /\nI /* (request INV2)\n", 1},
		{"asset added", nil, "v1", "a{}", "N " + resource.NewMap().AddAsset("", "", ".css", []byte("a{}")) + "\n", 0},
		{"off", func(w *world) { w.opts.Invalidate = false }, "v2", "", "U /\n", 0},
		{"dry run", func(w *world) { w.opts.DryRun = true }, "v2", "", "Dry run: nothing will be changed.\nU /\nI /*\n", 0},
		{"no distribution", func(w *world) { w.cdn = nil }, "v2", "",
			"U /\nNo CloudFront distribution serves this site; nothing was invalidated.\n", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld(t)
			w.mustDeploy("v1", "")
			cdn := w.cdn
			if tt.change != nil {
				tt.change(w)
			}
			if got := w.mustDeploy(tt.home, tt.css); got != tt.want {
				t.Errorf("log:\n%swant:\n%s", got, tt.want)
			}
			if got := cdn.calls - 1; got != tt.wantCalls {
				t.Errorf("%d invalidations, want %d", got, tt.wantCalls)
			}
			if w.pending() {
				t.Error("the invalidation is pending after a successful run")
			}
		})
	}
}

func TestPendingInvalidation(t *testing.T) {
	tests := []struct {
		name      string
		fail      func(w *world)
		want      string // the error
		wantCalls int    // in the failed run
	}{
		{"failed invalidation", func(w *world) { w.cdn.err = errors.New("throttled") }, "submitting the invalidation: throttled", 1},
		{"failed upload", func(w *world) { w.bucket.failPut = true }, "uploading /: slow down", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld(t)
			w.mustDeploy("v1", "")
			tt.fail(w)
			if _, err := w.deploy("v2", ""); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want %q", err, tt.want)
			}
			if got := w.cdn.calls - 1; got != tt.wantCalls {
				t.Errorf("the failed run submitted %d invalidations, want %d", got, tt.wantCalls)
			}
			w.cdn.err, w.bucket.failPut = nil, false
			// The bucket already holds v2, as if the upload had finished.
			w.bucket.objects["index.html"] = []byte("v2")
			calls := w.cdn.calls

			w.opts.Invalidate = false
			w.mustDeploy("v2", "")
			w.opts.Invalidate, w.opts.DryRun = true, true
			if log := w.mustDeploy("v2", ""); !strings.HasSuffix(log, "I /*\n") {
				t.Errorf("dry run log:\n%s", log)
			}
			if !w.pending() || w.cdn.calls != calls {
				t.Errorf("pending = %v after %d new invalidations, want true after none", w.pending(), w.cdn.calls-calls)
			}
			w.opts.DryRun = false
			if log := w.mustDeploy("v2", ""); !strings.HasPrefix(log, "I /* (request ") || w.pending() {
				t.Errorf("the owed invalidation was not submitted:\n%s", log)
			}
			if log := w.mustDeploy("v2", ""); log != "" {
				t.Errorf("a settled site was invalidated again:\n%s", log)
			}
		})
	}
}

func TestDeadlineFile(t *testing.T) {
	w := newWorld(t)
	w.mustDeploy("v1", "a{}")
	if log := w.mustDeploy("v1", ""); !strings.HasPrefix(log, "R /_assets/") {
		t.Errorf("log:\n%s", log)
	}
	if _, err := os.Stat(w.state("delete-example.com.json")); err != nil {
		t.Error(err)
	}
}

func TestInvalidate(t *testing.T) {
	for _, hasCDN := range []bool{true, false} {
		w := newWorld(t)
		if !hasCDN {
			w.cdn = nil
		}
		if err := os.MkdirAll(w.state(""), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(w.state("invalidate-example.com"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		var log bytes.Buffer
		err := Invalidate(context.Background(), w.cfg, &log)
		if !hasCDN {
			if err == nil || err.Error() != "no CloudFront distribution serves this site" || !w.pending() {
				t.Errorf("no distribution: err = %v, pending = %v", err, w.pending())
			}
			continue
		}
		// Success settles an invalidation owed by an interrupted deploy.
		if err != nil || log.String() != "I /* (request INV1)\n" || w.pending() {
			t.Errorf("err = %v, log = %q, pending = %v", err, &log, w.pending())
		}
	}
}
