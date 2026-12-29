package deploy

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"image"
	"image/jpeg"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/garyburd/vaultsite/diag"
	"github.com/garyburd/vaultsite/images"
	"github.com/garyburd/vaultsite/resource"
)

type stored struct {
	data    []byte
	meta    Meta
	modTime time.Time
	etag    string // overrides the MD5 when set
}

// memBucket records operations and injects failures.
type memBucket struct {
	objects map[string]*stored
	now     func() time.Time
	ops     []string

	failPut    string          // a key whose Put fails
	failDelete map[string]bool // keys whose deletion fails
	failList   bool
}

func newBucket(now func() time.Time) *memBucket {
	return &memBucket{objects: map[string]*stored{}, now: now, failDelete: map[string]bool{}}
}

func (b *memBucket) List(context.Context) ([]Object, error) {
	if b.failList {
		return nil, errors.New("access denied")
	}
	var out []Object
	for k, o := range b.objects {
		etag := o.etag
		if etag == "" {
			sum := md5.Sum(o.data)
			etag = `"` + hex.EncodeToString(sum[:]) + `"`
		}
		out = append(out, Object{Key: k, Size: int64(len(o.data)), ETag: etag, ModTime: o.modTime})
	}
	slices.SortFunc(out, func(a, b Object) int { return strings.Compare(a.Key, b.Key) })
	return out, nil
}

func (b *memBucket) Put(_ context.Context, key string, body io.ReadSeeker, meta Meta) error {
	if key == b.failPut {
		return errors.New("slow down")
	}
	data, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	b.objects[key] = &stored{data: data, meta: meta, modTime: b.now()}
	b.ops = append(b.ops, "put "+key)
	return nil
}

func (b *memBucket) Delete(_ context.Context, keys []string) ([]string, error) {
	var deleted []string
	var err error
	for _, k := range keys {
		if b.failDelete[k] {
			err = errors.New("could not delete " + k)
			continue
		}
		delete(b.objects, k)
		deleted = append(deleted, k)
		b.ops = append(b.ops, "delete "+k)
	}
	return deleted, err
}

func (b *memBucket) keys() []string {
	return slices.Sorted(maps.Keys(b.objects))
}

type world struct {
	t      *testing.T
	dir    string
	clock  time.Time
	bucket *memBucket
	opts   Options
}

var start = time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC)

func newWorld(t *testing.T) *world {
	w := &world{t: t, dir: t.TempDir(), clock: start}
	w.bucket = newBucket(func() time.Time { return w.clock })
	w.opts = Options{
		DeadlinePath: filepath.Join(w.dir, "state", "delete-example.com.json"),
		Now:          func() time.Time { return w.clock },
	}
	return w
}

// siteSpec maps URLs to content. /_media/ URLs are media; other content starting with "file:" represents a disk file.
type siteSpec map[string]string

// built is a build of a siteSpec.
type built struct {
	media     images.Map
	resources *resource.Map
}

func (w *world) build(s siteSpec) built {
	w.t.Helper()
	b := built{images.Map{}, resource.NewMap()}
	write := func(u, content string) string {
		p := filepath.Join(w.dir, "files", filepath.FromSlash(u))
		err := os.MkdirAll(filepath.Dir(p), 0o755)
		if err == nil {
			err = os.WriteFile(p, []byte(content), 0o644)
		}
		if err != nil {
			w.t.Fatal(err)
		}
		return p
	}
	for u, content := range s {
		if strings.HasPrefix(u, resource.MediaPrefix) {
			b.media[u] = &images.Media{Path: u, Source: "test" + u, ContentType: "image/jpeg", File: write(u, content), Sum: sha256.Sum256([]byte(content))}
			continue
		}
		contentType, c := "text/html; charset=utf-8", resource.Content(resource.Bytes(content))
		if strings.HasPrefix(content, "file:") {
			contentType, c = "application/pdf", resource.File{Path: write(u, content), Size: int64(len(content)), ModTime: w.clock}
		}
		res, err := b.resources.Reserve(u, "test"+u)
		if err == nil {
			err = res.Fill(contentType, c)
		}
		if err != nil {
			w.t.Fatal(err)
		}
	}
	return b
}

// deploy runs a deployment and returns its log lines and error.
func (w *world) deploy(s built) ([]string, error) {
	w.t.Helper()
	var log bytes.Buffer
	opts := w.opts
	opts.Log = &log
	w.bucket.ops = nil
	_, err := Run(context.Background(), s.media, s.resources, w.bucket, opts)
	var lines []string
	if s := strings.TrimSpace(log.String()); s != "" {
		lines = strings.Split(s, "\n")
	}
	return lines, err
}

func (w *world) mustDeploy(s siteSpec) []string {
	w.t.Helper()
	lines, err := w.deploy(w.build(s))
	if err != nil {
		w.t.Fatalf("deploy: %v\n%s", err, strings.Join(lines, "\n"))
	}
	return lines
}

// writeDeadlines stores the deadline file as an earlier deployment left it.
func (w *world) writeDeadlines(data []byte) error {
	if err := os.MkdirAll(filepath.Dir(w.opts.DeadlinePath), 0o755); err != nil {
		return err
	}
	return os.WriteFile(w.opts.DeadlinePath, data, 0o644)
}

func (w *world) deadlines() string {
	data, err := os.ReadFile(w.opts.DeadlinePath)
	if err != nil {
		return "(no file)"
	}
	return strings.Join(strings.Fields(string(data)), " ")
}

func equal(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s:\n  %s\nwant:\n  %s", what, strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

var base = siteSpec{
	"/":                        "home v1",
	"/articles/Hello%20World/": "hello",
	"/feed.xml":                "feed",
	"/files/map.pdf":           "file: the map",
	"/_media/ab/site.jpg":      "css v1",
}

func TestFirstAndSecondDeploy(t *testing.T) {
	w := newWorld(t)
	lines := w.mustDeploy(base)
	equal(t, "log", lines, []string{
		"N /_media/ab/site.jpg",
		"N /articles/Hello%20World/",
		"N /feed.xml",
		"N /files/map.pdf",
		"N /",
	})
	equal(t, "keys", w.bucket.keys(), []string{"_media/ab/site.jpg", "articles/Hello World/index.html", "feed.xml", "files/map.pdf", "index.html"})
	// Assets go up before anything that could refer to them.
	if w.bucket.ops[0] != "put _media/ab/site.jpg" {
		t.Errorf("first operation = %q", w.bucket.ops[0])
	}
	if got := w.bucket.objects["_media/ab/site.jpg"].meta; got != (Meta{"image/jpeg", "public, max-age=31536000, immutable"}) {
		t.Errorf("asset metadata = %+v", got)
	}
	if got := w.bucket.objects["index.html"].meta; got != (Meta{"text/html; charset=utf-8", "public, max-age=3600"}) {
		t.Errorf("page metadata = %+v", got)
	}
	if got := w.bucket.objects["files/map.pdf"]; got.meta.CacheControl != "public, max-age=3600" || string(got.data) != "file: the map" {
		t.Errorf("file = %+v", got)
	}
	if w.deadlines() != "(no file)" {
		t.Errorf("deadline file = %s", w.deadlines())
	}

	lines = w.mustDeploy(base)
	equal(t, "second log", lines, nil)
	if len(w.bucket.ops) != 0 {
		t.Errorf("operations = %q", w.bucket.ops)
	}
}

func TestChanges(t *testing.T) {
	w := newWorld(t)
	w.mustDeploy(base)
	w.bucket.objects["stray.html"] = &stored{data: []byte("stray")}

	w.clock = w.clock.Add(time.Hour)
	next := siteSpec{
		"/":                   "home v2",                // changed bytes
		"/feed.xml":           "feed",                   // unchanged
		"/files/map.pdf":      "file: the map, revised", // changed size
		"/new/":               "new page",
		"/_media/ab/site.jpg": "css v1 but different bytes", // same URL: never compared
		"/_media/cd/new.jpg":  "css v2",
	}
	lines := w.mustDeploy(next)
	equal(t, "log", lines, []string{
		"N /_media/cd/new.jpg",
		"U /files/map.pdf",
		"U /",
		"N /new/",
		"D /articles/Hello World/index.html",
		"D /stray.html",
	})
	if got := string(w.bucket.objects["_media/ab/site.jpg"].data); got != "css v1" {
		t.Errorf("an existing asset was uploaded again: %q", got)
	}
	if string(w.bucket.objects["index.html"].data) != "home v2" {
		t.Error("the bucket does not hold the new site")
	}
	// Uploads come before deletions.
	lastPut, firstDelete := -1, len(w.bucket.ops)
	for i, op := range w.bucket.ops {
		if strings.HasPrefix(op, "put ") {
			lastPut = i
		} else if i < firstDelete {
			firstDelete = i
		}
	}
	if lastPut > firstDelete {
		t.Errorf("a deletion came before an upload: %q", w.bucket.ops)
	}
}

func TestFileComparison(t *testing.T) {
	w := newWorld(t)
	s := siteSpec{"/files/a.pdf": "file: same size 1"}
	w.mustDeploy(s)

	// Equal-size files with older mtimes evade change detection.
	w.clock = w.clock.Add(-time.Hour)
	if lines := w.mustDeploy(siteSpec{"/files/a.pdf": "file: same size 2"}); len(lines) != 0 {
		t.Errorf("an older file of the same size was uploaded: %q", lines)
	}
	w.clock = start.Add(time.Hour)
	if lines := w.mustDeploy(siteSpec{"/files/a.pdf": "file: same size 3"}); lines[0] != "U /files/a.pdf" {
		t.Errorf("a newer file was not uploaded: %q", lines)
	}
	// Force upload repairs missed changes.
	w.clock = start.Add(-time.Hour)
	w.opts.Force = true
	if lines := w.mustDeploy(siteSpec{"/files/a.pdf": "file: same size 4"}); lines[0] != "F /files/a.pdf" {
		t.Errorf("-f did not upload: %q", lines)
	}
	if got := string(w.bucket.objects["files/a.pdf"].data); got != "file: same size 4" {
		t.Errorf("object = %q", got)
	}
}

func TestETags(t *testing.T) {
	w := newWorld(t)
	w.mustDeploy(siteSpec{"/": "home", "/a/": "a"})
	// Multipart and KMS ETags are not content MD5s; treat them as changed.
	w.bucket.objects["index.html"].etag = `"9b2cf535f27731c974343645a3985328-2"`
	w.bucket.objects["a/index.html"].etag = `"NOTHEXNOTHEXNOTHEXNOTHEXNOTHEXNO"`
	lines := w.mustDeploy(siteSpec{"/": "home", "/a/": "a"})
	equal(t, "log", lines, []string{"U /a/", "U /"})

	for etag, want := range map[string]string{
		`"D41D8CD98F00B204E9800998ECF8427E"`: "d41d8cd98f00b204e9800998ecf8427e",
		`d41d8cd98f00b204e9800998ecf8427e`:   "d41d8cd98f00b204e9800998ecf8427e",
		`"abc-2"`:                            "",
		``:                                   "",
	} {
		if got := etagMD5(etag); got != want {
			t.Errorf("etagMD5(%s) = %q, want %q", etag, got, want)
		}
	}
}

func TestForce(t *testing.T) {
	w := newWorld(t)
	w.mustDeploy(base)
	w.bucket.objects["_media/zz/old.jpg"] = &stored{data: []byte("old")}
	w.opts.Force = true
	s := siteSpec{}
	maps.Copy(s, base)
	s["/extra/"] = "extra"
	lines := w.mustDeploy(s)
	equal(t, "log", lines, []string{
		"F /_media/ab/site.jpg",
		"F /articles/Hello%20World/",
		"N /extra/",
		"F /feed.xml",
		"F /files/map.pdf",
		"F /",
		"R /_media/zz/old.jpg until 2026-10-06T14:00:00Z",
	})
	// Force does not bring a deletion forward.
	if _, ok := w.bucket.objects["_media/zz/old.jpg"]; !ok {
		t.Error("-f deleted a retired asset before its deadline")
	}
}

// Media follows the rules for assets: it is uploaded before pages, is
// immutable, and is retained for a grace period after it retires.
func TestMedia(t *testing.T) {
	w := newWorld(t)
	w.mustDeploy(siteSpec{"/": "page using a", "/_media/aa/a.jpg": "a"})
	if got := w.bucket.objects["_media/aa/a.jpg"].meta; got != (Meta{"image/jpeg", resource.ImmutableCacheControl}) {
		t.Errorf("meta = %+v", got)
	}

	v2 := siteSpec{"/": "page using b", "/_media/bb/b.jpg": "b"}
	lines := w.mustDeploy(v2)
	equal(t, "log", lines, []string{"N /_media/bb/b.jpg", "U /", "R /_media/aa/a.jpg until 2026-10-06T14:00:00Z"})

	w.clock = start.Add(GracePeriod)
	equal(t, "log at the deadline", w.mustDeploy(v2), []string{"D /_media/aa/a.jpg"})
}

// TestPublish checks that pages published elsewhere go live between the
// uploads that they need and the retirement of what they no longer need.
func TestPublish(t *testing.T) {
	w := newWorld(t)
	w.opts.GracePeriod = 24 * time.Hour
	v1, v2 := siteSpec{"/_media/aa/a.jpg": "a"}, siteSpec{"/_media/bb/b.jpg": "b"}
	var publishErr error
	var atPublish []string
	w.opts.Publish = func(context.Context) error {
		atPublish = w.bucket.keys()
		return publishErr
	}
	w.mustDeploy(v1)

	publishErr = errors.New("unavailable")
	if _, err := w.deploy(w.build(v2)); err != publishErr {
		t.Errorf("err = %v, want %v", err, publishErr)
	}
	equal(t, "keys at publication", atPublish, []string{"_media/aa/a.jpg", "_media/bb/b.jpg"})
	if d := w.deadlines(); strings.Contains(d, "a.jpg") {
		t.Errorf("a failed publication retired an asset: %s", d)
	}

	// The grace period starts at publication, not at the failed attempt.
	publishErr = nil
	w.clock = start.Add(time.Hour)
	equal(t, "log", w.mustDeploy(v2), []string{"R /_media/aa/a.jpg until 2026-10-07T13:00:00Z"})
}

func TestRetiredAssets(t *testing.T) {
	w := newWorld(t)
	v1 := siteSpec{"/": "page using a", "/_media/aa/a.jpg": "a"}
	v2 := siteSpec{"/": "page using b", "/_media/bb/b.jpg": "b"}
	w.mustDeploy(v1)

	// Retired assets survive one grace period after mutable updates finish.
	w.clock = start.Add(10 * time.Minute)
	lines := w.mustDeploy(v2)
	equal(t, "log", lines, []string{"N /_media/bb/b.jpg", "U /", "R /_media/aa/a.jpg until 2026-10-06T14:10:00Z"})
	if want := `{ "_media/aa/a.jpg": "2026-10-06T14:10:00Z" }`; w.deadlines() != want {
		t.Errorf("deadlines = %s, want %s", w.deadlines(), want)
	}

	w.clock = start.Add(2 * time.Hour)
	lines = w.mustDeploy(v2)
	equal(t, "log before the deadline", lines, nil)
	if _, ok := w.bucket.objects["_media/aa/a.jpg"]; !ok {
		t.Fatal("the asset was deleted before its deadline")
	}
	if !strings.Contains(w.deadlines(), "14:10:00Z") {
		t.Errorf("the deadline moved: %s", w.deadlines())
	}

	w.clock = start.Add(2*time.Hour + 10*time.Minute)
	lines = w.mustDeploy(v2)
	equal(t, "log at the deadline", lines, []string{"D /_media/aa/a.jpg"})
	if _, ok := w.bucket.objects["_media/aa/a.jpg"]; ok {
		t.Error("the asset was not deleted at its deadline")
	}
	if w.deadlines() != "{}" {
		t.Errorf("deadlines = %s", w.deadlines())
	}
}

func TestRepublishedAssetLosesItsDeadline(t *testing.T) {
	w := newWorld(t)
	v1 := siteSpec{"/": "page using a", "/_media/aa/a.jpg": "a"}
	v2 := siteSpec{"/": "page using b", "/_media/bb/b.jpg": "b"}
	w.mustDeploy(v1)
	w.mustDeploy(v2) // a is retired

	// Reusing a clears its expired deadline before uploads. Even if upload
	// fails, a later run must not delete an asset that current pages use.
	w.clock = start.Add(24 * time.Hour)
	w.bucket.failPut = "index.html"
	if _, err := w.deploy(w.build(v1)); err == nil {
		t.Fatal("the deployment did not fail")
	}
	if strings.Contains(w.deadlines(), "aa/a.css") {
		t.Errorf("the republished asset still has a deadline: %s", w.deadlines())
	}
	if _, ok := w.bucket.objects["_media/aa/a.jpg"]; !ok {
		t.Fatal("the republished asset was deleted")
	}

	w.bucket.failPut = ""
	lines := w.mustDeploy(v1)
	equal(t, "log", lines, []string{"U /", "R /_media/bb/b.jpg until 2026-10-07T14:00:00Z"})

	// Retired again later, it gets a fresh grace period.
	w.clock = start.Add(48 * time.Hour)
	w.mustDeploy(v2)
	if want := `"_media/aa/a.jpg": "2026-10-08T14:00:00Z"`; !strings.Contains(w.deadlines(), want) {
		t.Errorf("deadlines = %s, want %s", w.deadlines(), want)
	}
}

func TestDeadlinePruning(t *testing.T) {
	w := newWorld(t)
	w.bucket.objects["_media/old/kept.jpg"] = &stored{data: []byte("x")}
	err := w.writeDeadlines([]byte(`{
  "_media/gone/absent.jpg": "2026-01-01T00:00:00Z",
  "page/index.html": "2026-01-01T00:00:00Z",
  "_media/old/kept.jpg": "2027-01-01T00:00:00Z"
}`))
	if err != nil {
		t.Fatal(err)
	}
	lines := w.mustDeploy(siteSpec{"/": "home"})
	equal(t, "log", lines, []string{"N /"})
	// Retain deadlines only for unused assets still in the bucket.
	if want := `{ "_media/old/kept.jpg": "2027-01-01T00:00:00Z" }`; w.deadlines() != want {
		t.Errorf("deadlines = %s, want %s", w.deadlines(), want)
	}
}

func TestDryRun(t *testing.T) {
	w := newWorld(t)
	w.mustDeploy(siteSpec{"/": "home", "/old/": "old", "/_media/aa/a.jpg": "a", "/_media/ex/expired.jpg": "x"})
	w.mustDeploy(siteSpec{"/": "home", "/old/": "old", "/_media/aa/a.jpg": "a"}) // expired.css is retired
	before, beforeFile := w.bucket.keys(), w.deadlines()

	w.clock = start.Add(3 * time.Hour)
	w.opts.DryRun = true
	lines := w.mustDeploy(siteSpec{"/": "home v2", "/new/": "new", "/_media/bb/b.jpg": "b"})
	equal(t, "log", lines, []string{
		"Dry run: nothing will be changed.",
		"N /_media/bb/b.jpg",
		"U /",
		"N /new/",
		"D /old/index.html",
		"R /_media/aa/a.jpg until 2026-10-06T17:00:00Z",
		"D /_media/ex/expired.jpg",
	})
	if len(w.bucket.ops) != 0 || !reflect.DeepEqual(w.bucket.keys(), before) {
		t.Errorf("a dry run changed the bucket: %q", w.bucket.ops)
	}
	if w.deadlines() != beforeFile {
		t.Errorf("a dry run changed the deadline file: %s", w.deadlines())
	}
}

func TestFailures(t *testing.T) {
	old := siteSpec{"/": "home", "/gone/": "gone", "/_media/aa/a.jpg": "a", "/_media/ex/x.jpg": "x", "/_media/ey/y.jpg": "y"}
	mid := siteSpec{"/": "home", "/gone/": "gone", "/_media/aa/a.jpg": "a"}
	next := siteSpec{"/": "home v2", "/new/": "new"}
	setup := func(t *testing.T) *world {
		w := newWorld(t)
		w.mustDeploy(old)
		w.mustDeploy(mid) // x.css and y.css are retired
		w.clock = start.Add(3 * time.Hour)
		return w
	}

	t.Run("list", func(t *testing.T) {
		w := setup(t)
		w.bucket.failList = true
		if _, err := w.deploy(w.build(next)); err == nil || !strings.Contains(err.Error(), "listing the bucket: access denied") {
			t.Errorf("err = %v", err)
		}
	})

	t.Run("upload", func(t *testing.T) {
		w := setup(t)
		w.bucket.failPut = "new/index.html"
		lines, err := w.deploy(w.build(next))
		if err == nil || !strings.Contains(err.Error(), "uploading /new/: slow down") {
			t.Errorf("err = %v", err)
		}
		// Failed uploads prevent deletion.
		for _, k := range []string{"gone/index.html", "_media/ex/x.jpg"} {
			if _, ok := w.bucket.objects[k]; !ok {
				t.Errorf("%s was deleted after a failed upload", k)
			}
		}
		equal(t, "log", lines, []string{"U /"})
	})

	t.Run("delete a page", func(t *testing.T) {
		w := setup(t)
		w.bucket.failDelete["gone/index.html"] = true
		_, err := w.deploy(w.build(next))
		if err == nil || !strings.Contains(err.Error(), "deleting objects: could not delete gone/index.html") {
			t.Errorf("err = %v", err)
		}
		// Keep assets if mutable deletion fails: a remaining page may need them.
		if _, ok := w.bucket.objects["_media/ex/x.jpg"]; !ok {
			t.Error("an expired asset was deleted although a page deletion failed")
		}
		if strings.Contains(w.deadlines(), "aa/a.css") {
			t.Error("a deadline was given although a page deletion failed")
		}
	})

	t.Run("delete an asset", func(t *testing.T) {
		w := setup(t)
		w.bucket.failDelete["_media/ey/y.jpg"] = true
		lines, err := w.deploy(w.build(next))
		if err == nil || !strings.Contains(err.Error(), "deleting retired assets: could not delete _media/ey/y.jpg") {
			t.Errorf("err = %v", err)
		}
		equal(t, "log", lines, []string{"U /", "N /new/", "D /gone/index.html", "R /_media/aa/a.jpg until 2026-10-06T17:00:00Z", "D /_media/ex/x.jpg"})
		// Remove successful deletions; retain failed and newly assigned deadlines.
		d := w.deadlines()
		if strings.Contains(d, "ex/x.css") || !strings.Contains(d, `"_media/ey/y.jpg": "2026-10-06T14:00:00Z"`) || !strings.Contains(d, `"_media/aa/a.jpg": "2026-10-06T17:00:00Z"`) {
			t.Errorf("deadlines = %s", d)
		}

		w.bucket.failDelete = map[string]bool{}
		lines = w.mustDeploy(next)
		equal(t, "retry log", lines, []string{"D /_media/ey/y.jpg"})
	})
}

func TestReportsMutableChanges(t *testing.T) {
	v1 := siteSpec{"/": "home v1", "/_media/aa/a.jpg": "a"}
	tests := []struct {
		name string
		next siteSpec
		want bool
	}{
		{"unchanged", v1, false},
		{"page changed", siteSpec{"/": "home v2", "/_media/aa/a.jpg": "a"}, true},
		{"page added", siteSpec{"/": "home v1", "/new/": "new", "/_media/aa/a.jpg": "a"}, true},
		{"page deleted", siteSpec{"/_media/aa/a.jpg": "a"}, true},
		{"asset added", siteSpec{"/": "home v1", "/_media/aa/a.jpg": "a", "/_media/bb/b.jpg": "b"}, false},
		{"asset retired", siteSpec{"/": "home v1"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld(t)
			w.mustDeploy(v1)
			for _, dryRun := range []bool{true, false} {
				w.opts.DryRun = dryRun
				b := w.build(tt.next)
				got, err := Run(context.Background(), b.media, b.resources, w.bucket, w.opts)
				if err != nil || got != tt.want {
					t.Errorf("Run with DryRun %v = %v, %v; want %v", dryRun, got, err, tt.want)
				}
			}
		})
	}
}

func TestDeadlineFileProblems(t *testing.T) {
	w := newWorld(t)
	w.bucket.objects["_media/old/x.jpg"] = &stored{data: []byte("x")}
	for _, content := range []string{"{not json", `{"_media/old/x.jpg": "last tuesday"}`, `{"_media/old/x.jpg": null}`} {
		if err := w.writeDeadlines([]byte(content)); err != nil {
			t.Fatal(err)
		}
		lines := w.mustDeploy(siteSpec{"/": "home"})
		// Malformed deadlines restart the grace period, delaying deletion.
		if !strings.HasPrefix(lines[0], "warning: "+w.opts.DeadlinePath+" is malformed") {
			t.Errorf("log for %q: %q", content, lines)
		}
		if want := `{ "_media/old/x.jpg": "2026-10-06T14:00:00Z" }`; w.deadlines() != want {
			t.Errorf("deadlines after %q = %s", content, w.deadlines())
		}
	}

	// An unreadable deletion file fails before uploads.
	if err := os.Remove(w.opts.DeadlinePath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(w.opts.DeadlinePath, 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := w.deploy(w.build(siteSpec{"/": "home v2"}))
	if err == nil || !strings.Contains(err.Error(), "reading the deletion deadlines") {
		t.Errorf("err = %v", err)
	}
	if len(w.bucket.ops) != 0 {
		t.Errorf("operations after an unreadable deadline file: %q", w.bucket.ops)
	}
}

func TestChangedMedia(t *testing.T) {
	const u = "/_media/aa/a.jpg"
	w := newWorld(t)
	b := w.build(siteSpec{"/": "page", u: "before"})
	if err := os.WriteFile(b.media[u].File, []byte("after!"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := w.deploy(b)
	if err == nil || !strings.Contains(err.Error(), "test"+u+" changed since the build read it") {
		t.Errorf("err = %v", err)
	}
	if len(w.bucket.ops) != 0 {
		t.Errorf("operations = %q, want none", w.bucket.ops)
	}
}

func TestVariants(t *testing.T) {
	w := newWorld(t)
	b := w.build(siteSpec{"/": "page"})
	var diags bytes.Buffer
	pub := images.NewPublisher(filepath.Join(w.dir, "cache.json"), 87, resource.MediaPrefix, b.media, diag.New(&diags))

	img := image.NewNRGBA(image.Rect(0, 0, 900, 600))
	for i := range img.Pix {
		img.Pix[i] = uint8(i)
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(w.dir, "photo.jpg")
	if err := os.WriteFile(src, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(src)
	im, err := pub.Image(images.File{Key: "photos/photo.jpg", Name: "photos/photo.jpg", Source: src, Size: fi.Size(), ModTime: fi.ModTime()})
	if err != nil || len(im.Variants) != 2 || diags.Len() != 0 {
		t.Fatalf("image = %+v, %v, %s", im, err, &diags)
	}
	lines, err := w.deploy(b)
	if err != nil {
		t.Fatal(err)
	}
	// The original and both variants go up before the page.
	slices.Sort(lines[1:5])
	equal(t, "log", lines, []string{
		"N " + im.URL,
		"N " + im.Variants[1].URL,
		"N " + im.Variants[0].URL,
		"RESIZE photos/photo.jpg -> 395",
		"RESIZE photos/photo.jpg -> 593",
		"N /",
	})
	if w.bucket.ops[len(w.bucket.ops)-1] != "put index.html" {
		t.Errorf("the page was not uploaded last: %q", w.bucket.ops)
	}
	v := w.bucket.objects[strings.TrimPrefix(im.Variants[0].URL, "/")]
	if v == nil || v.meta != (Meta{"image/jpeg", "public, max-age=31536000, immutable"}) || !bytes.HasPrefix(v.data, []byte("\xff\xd8")) {
		t.Errorf("variant object = %+v", v)
	}

	// Only a variant the bucket lacks is generated.
	delete(w.bucket.objects, strings.TrimPrefix(im.Variants[1].URL, "/"))
	lines, err = w.deploy(b)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "log with one variant missing", lines, []string{"RESIZE photos/photo.jpg -> 395", "N " + im.Variants[1].URL})
}

// TestAssets checks that assets in the resource map follow the rules for media.
func TestAssets(t *testing.T) {
	w := newWorld(t)
	add := func(b built, css string) string {
		return b.resources.AddAsset("site.css", "text/css; charset=utf-8", ".css", []byte(css))
	}
	v1 := w.build(siteSpec{"/": "home", "/_media/aa/a.jpg": "a"})
	u1 := add(v1, "a{}")
	lines, err := w.deploy(v1)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "log", lines, []string{"N /_media/aa/a.jpg", "N " + u1, "N /"})
	if got := w.bucket.objects[u1[1:]]; string(got.data) != "a{}" || got.meta != (Meta{"text/css; charset=utf-8", resource.ImmutableCacheControl}) {
		t.Errorf("asset = %+v", got)
	}

	v2 := w.build(siteSpec{"/": "home", "/_media/aa/a.jpg": "a"})
	u2 := add(v2, "b{}")
	if lines, err = w.deploy(v2); err != nil {
		t.Fatal(err)
	}
	equal(t, "log", lines, []string{"N " + u2, "R " + u1 + " until 2026-10-06T14:00:00Z"})

	w.opts.Force = true
	if lines, err = w.deploy(v2); err != nil {
		t.Fatal(err)
	}
	equal(t, "forced log", lines, []string{"F /_media/aa/a.jpg", "F " + u2, "F /"})
}

func TestCanceled(t *testing.T) {
	w := newWorld(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	opts := w.opts
	b := w.build(siteSpec{"/": "home"})
	_, err := Run(ctx, b.media, b.resources, w.bucket, opts)
	if !errors.Is(err, context.Canceled) || len(w.bucket.ops) != 0 {
		t.Errorf("err = %v, operations = %q", err, w.bucket.ops)
	}
}
