// Package deploy synchronizes resources to a storage bucket. Retired assets
// remain available for a grace period to protect cached pages. Other packages
// supply Bucket for each hosting service.
//
// In this package, assets are all content-addressed files, including media.
package deploy

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/garyburd/vaultsite/images"
	"github.com/garyburd/vaultsite/resource"
	"github.com/garyburd/vaultsite/site"
)

const (
	// mutableMaxAge is how long caches may keep pages and other mutable files.
	mutableMaxAge = time.Hour

	// GracePeriod is the default minimum retention after an asset retires: the
	// page cache lifetime plus one hour for open pages still loading images.
	GracePeriod = mutableMaxAge + time.Hour
)

// Object describes a listed bucket object.
type Object struct {
	Key  string
	Size int64
	// ETag may include quotes. Single-part uploads without KMS encryption
	// normally have an MD5 ETag.
	ETag string
	// ModTime is the object write time, not the source file time.
	ModTime time.Time
}

// Meta is the metadata supplied when writing an object.
type Meta struct {
	ContentType  string
	CacheControl string
}

// Bucket is the storage a site is deployed to.
type Bucket interface {
	// List returns every object of the bucket.
	List(ctx context.Context) ([]Object, error)
	// Put writes an object in one request, preserving MD5 ETags where supported.
	Put(ctx context.Context, key string, body io.ReadSeeker, meta Meta) error
	// Delete returns confirmed deletions, including partial success on error.
	Delete(ctx context.Context, keys []string) (deleted []string, err error)
}

// Options controls a deployment.
type Options struct {
	// DryRun logs planned actions without changing remote objects or local state.
	DryRun bool
	// Force re-uploads all resources and regenerates variants. It does not
	// shorten deletion deadlines.
	Force bool
	// GracePeriod is the minimum retention after an asset retires. Zero means
	// the GracePeriod constant.
	GracePeriod time.Duration
	// Publish, if not nil, publishes pages that are not in the bucket. Run
	// calls it once the assets they need are uploaded, and retires and deletes
	// assets only if it succeeds. Dry runs call it too, so it must honor DryRun.
	Publish func(ctx context.Context) error
	// DeadlinePath stores this bucket's deletion deadlines. Its parent
	// directory is created when needed.
	DeadlinePath string
	// Now supplies the current time. Nil means time.Now.
	Now func() time.Time
	// Log receives a line for each action.
	Log io.Writer
}

type upload struct {
	res *resource.Resource
	// reason is N (new), U (changed), or F (forced).
	reason byte
}

type runner struct {
	ctx       context.Context
	b         Bucket
	opts      Options
	listing   map[string]Object
	deadlines map[string]time.Time
}

func (r *runner) logf(format string, args ...any) {
	if r.opts.Log != nil {
		fmt.Fprintf(r.opts.Log, format+"\n", args...)
	}
}

func isAsset(key string) bool {
	return resource.ReservedPrefix("/"+key) != ""
}

// Run makes b hold the media and resources of a build, plus retired assets in
// their grace period. It generates missing variants. It reports whether it
// uploaded or deleted mutable objects, or would have in a dry run; the report
// is valid only if err is nil. The caller must validate the build first; never
// deploy partial builds. Calls sharing a bucket and deadline file must not
// overlap. Errors stop the run without rolling back completed remote changes.
func Run(ctx context.Context, media images.Map, resources *resource.Map, b Bucket, opts Options) (mutable bool, err error) {
	if opts.GracePeriod == 0 {
		opts.GracePeriod = GracePeriod
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	r := &runner{ctx: ctx, b: b, opts: opts}
	if opts.DryRun {
		r.logf("Dry run: nothing will be changed.")
	}

	current := make(map[string]bool)
	for m := range media.All() {
		current[m.Key()] = true
	}
	for res := range resources.All() {
		current[res.Key] = true
	}

	// Use one snapshot time to test existing deletion deadlines.
	planned := opts.Now()
	objects, err := b.List(ctx)
	if err != nil {
		return false, fmt.Errorf("listing the bucket: %w", err)
	}
	r.listing = make(map[string]Object, len(objects))
	for _, o := range objects {
		r.listing[o.Key] = o
	}
	if err := r.readDeadlines(); err != nil {
		return false, err
	}

	// Clear revived assets' deadlines before uploads so a failed run cannot
	// shorten their next grace period. Prune stale deadlines left by interrupted runs.
	before := len(r.deadlines)
	maps.DeleteFunc(r.deadlines, func(key string, _ time.Time) bool {
		_, inBucket := r.listing[key]
		return current[key] || !inBucket || !isAsset(key)
	})
	if len(r.deadlines) != before {
		if err := r.saveDeadlines(); err != nil {
			return false, err
		}
	}

	uploads := r.plan(resources)
	var stale, retired []string
	for _, o := range objects {
		if current[o.Key] {
			continue
		}
		if isAsset(o.Key) {
			retired = append(retired, o.Key)
		} else {
			stale = append(stale, o.Key)
		}
	}
	slices.Sort(stale)
	slices.Sort(retired)

	mutable = len(stale) > 0 || slices.ContainsFunc(uploads, func(u upload) bool {
		return !isAsset(u.res.Key)
	})

	// Upload media and assets before pages that reference them; delete only after
	// uploads succeed.
	if err := r.uploadMedia(media); err != nil {
		return false, err
	}
	if err := r.upload(uploads); err != nil {
		return false, err
	}
	if opts.Publish != nil {
		if err := opts.Publish(ctx); err != nil {
			return false, err
		}
	}
	if _, err := r.delete(stale); err != nil {
		// Failed mutable deletions may leave pages that still reference assets.
		return false, fmt.Errorf("deleting objects: %w", err)
	}

	// Start new grace periods after mutable updates to protect cached old pages.
	now := opts.Now()
	var expired []string
	changed := false
	for _, key := range retired {
		d, ok := r.deadlines[key]
		switch {
		case !ok:
			d = now.Add(opts.GracePeriod).UTC().Truncate(time.Second)
			r.deadlines[key] = d
			changed = true
			r.logf("R /%s until %s", key, d.Format(time.RFC3339))
		case !d.After(planned):
			expired = append(expired, key)
		}
	}
	deleted, delErr := r.delete(expired)
	for _, key := range deleted {
		delete(r.deadlines, key)
		changed = true
	}
	if changed {
		// Save partial progress so failed deletions can retry with their deadlines.
		// Losing a new deadline restarts its grace period, delaying deletion.
		if err := r.saveDeadlines(); err != nil {
			return false, err
		}
	}
	if delErr != nil {
		return false, fmt.Errorf("deleting retired assets: %w", delErr)
	}
	return mutable, nil
}

// etagMD5 returns an MD5 ETag, or "" for multipart and other non-MD5 ETags,
// which plan treats as changed.
func etagMD5(etag string) string {
	e := strings.ToLower(strings.Trim(etag, `"`))
	if len(e) != 32 {
		return ""
	}
	if _, err := hex.DecodeString(e); err != nil {
		return ""
	}
	return e
}

// assetReason returns why to upload the asset at key, or 0 to skip it. The key
// identifies the content, so an existing object is current.
func (r *runner) assetReason(key string) byte {
	if _, exists := r.listing[key]; !exists {
		return 'N'
	}
	if r.opts.Force {
		return 'F'
	}
	return 0
}

// mutableReason returns why to upload res, or 0 to skip it. It compares the
// listing with build metadata, without reading files.
func (r *runner) mutableReason(res *resource.Resource) byte {
	obj, exists := r.listing[res.Key]
	if !exists {
		return 'N'
	}
	if r.opts.Force {
		return 'F'
	}
	switch c := res.Content.(type) {
	case resource.Bytes:
		sum := md5.Sum(c)
		if etagMD5(obj.ETag) != hex.EncodeToString(sum[:]) {
			return 'U'
		}
	case resource.File:
		// Equal-size files restored with an older mtime require Force.
		if obj.Size != c.Size || obj.ModTime.Before(c.ModTime) {
			return 'U'
		}
	}
	return 0
}

// plan decides which resources to upload, with assets first.
func (r *runner) plan(resources *resource.Map) []upload {
	var assets, mutable []upload
	for res := range resources.All() {
		if isAsset(res.Key) {
			if reason := r.assetReason(res.Key); reason != 0 {
				assets = append(assets, upload{res, reason})
			}
		} else if reason := r.mutableReason(res); reason != 0 {
			mutable = append(mutable, upload{res, reason})
		}
	}
	return append(assets, mutable...)
}

// put uploads the content that open returns as the object at key.
func (r *runner) put(reason byte, path, key, contentType string, open func() (io.ReadSeekCloser, error)) error {
	if err := r.ctx.Err(); err != nil {
		return err
	}
	if !r.opts.DryRun {
		body, err := open()
		if err != nil {
			return err
		}
		defer body.Close()
		meta := Meta{ContentType: contentType, CacheControl: fmt.Sprintf("public, max-age=%d", int(mutableMaxAge.Seconds()))}
		if isAsset(key) {
			meta.CacheControl = resource.ImmutableCacheControl
		}
		if err := r.b.Put(r.ctx, key, body, meta); err != nil {
			return fmt.Errorf("uploading %s: %w", path, err)
		}
	}
	r.logf("%c %s", reason, path)
	return nil
}

// upload sends resources one at a time.
func (r *runner) upload(uploads []upload) error {
	for _, u := range uploads {
		if err := r.put(u.reason, u.res.Path, u.res.Key, u.res.ContentType, u.res.Open); err != nil {
			return err
		}
	}
	return nil
}

// uploadMedia sends media one at a time: batch generation serializes its emit
// calls. It discards each variant once sent to bound memory use.
func (r *runner) uploadMedia(media images.Map) error {
	var variants []*images.Media
	for m := range media.All() {
		reason := r.assetReason(m.Key())
		if reason == 0 {
			continue
		}
		if m.Width > 0 && !r.opts.DryRun {
			variants = append(variants, m)
			continue
		}
		open := func() (io.ReadSeekCloser, error) {
			data, err := m.ReadOriginal()
			if err != nil {
				return nil, err
			}
			return resource.Bytes(data).Open()
		}
		if err := r.put(reason, m.Path, m.Key(), m.ContentType, open); err != nil {
			return err
		}
	}
	return images.GenerateBatch(r.ctx, variants, func(m *images.Media, data []byte) error {
		r.logf("RESIZE %s -> %d", m.Source, m.Width)
		return r.put(r.assetReason(m.Key()), m.Path, m.Key(), m.ContentType, resource.Bytes(data).Open)
	})
}

// delete logs and returns confirmed deletions, including partial success.
func (r *runner) delete(keys []string) ([]string, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	if r.opts.DryRun {
		for _, k := range keys {
			r.logf("D /%s", k)
		}
		return nil, nil
	}
	deleted, err := r.b.Delete(r.ctx, keys)
	for _, k := range deleted {
		r.logf("D /%s", k)
	}
	return deleted, err
}

// Missing or malformed deadlines restart grace periods, delaying cleanup safely.
func (r *runner) readDeadlines() error {
	r.deadlines = make(map[string]time.Time)
	data, err := os.ReadFile(r.opts.DeadlinePath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading the deletion deadlines: %w", err)
	}
	var d map[string]time.Time
	err = json.Unmarshal(data, &d)
	// A null deadline decodes as the zero time, which would be overdue.
	if err != nil || slices.ContainsFunc(slices.Collect(maps.Values(d)), time.Time.IsZero) {
		r.logf("warning: %s is malformed and is ignored; retired assets get new deadlines", r.opts.DeadlinePath)
		return nil
	}
	maps.Copy(r.deadlines, d)
	return nil
}

func (r *runner) saveDeadlines() error {
	if r.opts.DryRun {
		return nil
	}
	// Deadlines are whole seconds in UTC, so they marshal as RFC 3339 times
	// such as 2026-12-10T18:00:00Z.
	data, err := json.MarshalIndent(r.deadlines, "", "  ")
	if err == nil {
		err = site.WriteStateFile(r.opts.DeadlinePath, append(data, '\n'))
	}
	if err != nil {
		return fmt.Errorf("saving the deletion deadlines: %w", err)
	}
	return nil
}
