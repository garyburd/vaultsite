package aws

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/garyburd/vaultsite/deploy"
	"github.com/garyburd/vaultsite/images"
	"github.com/garyburd/vaultsite/resource"
	"github.com/garyburd/vaultsite/site"
)

// invalidator is the cache in front of a site's bucket.
type invalidator interface {
	// InvalidateAll submits an invalidation for all paths and returns its
	// request ID. It does not wait for caches to clear.
	InvalidateAll(ctx context.Context) (requestID string, err error)
}

// Options controls a deployment.
type Options struct {
	// Options supplies DryRun, Force, and Log, which must be non-nil. Deploy
	// sets the rest.
	deploy.Options
	// Invalidate submits an invalidation for all paths after mutable objects
	// change or to complete a pending invalidation. Asset changes alone need none.
	Invalidate bool
}

// pendingPath returns the file that records a pending invalidation for the
// site's bucket.
func pendingPath(cfg *site.Config) string {
	return filepath.Join(cfg.Dir, site.StateDir, "invalidate-"+cfg.S3.Bucket)
}

// Deploy synchronizes a build to the S3 bucket of the site that cfg describes,
// as [deploy.Run] does, then clears the CloudFront distribution in front of it
// if needed; see Options.Invalidate. Credentials come from the standard
// chain. If Deploy fails, an invalidation stays pending for a later call.
func Deploy(ctx context.Context, cfg *site.Config, media images.Map, resources *resource.Map, opts Options) error {
	b, cdn, err := connect(ctx, cfg, opts.Invalidate)
	if err != nil {
		return err
	}
	opts.DeadlinePath = filepath.Join(cfg.Dir, site.StateDir, "delete-"+cfg.S3.Bucket+".json")
	pendingPath := pendingPath(cfg)
	_, err = os.Stat(pendingPath)
	pending := err == nil
	if opts.Invalidate && !opts.DryRun && !pending {
		// Record the invalidation before Run changes anything: after an
		// interrupted run, the bucket does not show that one is needed.
		if err := site.WriteStateFile(pendingPath, nil); err != nil {
			return fmt.Errorf("recording the pending invalidation: %w", err)
		}
	}
	mutable, err := deploy.Run(ctx, media, resources, b, opts.Options)
	if err != nil {
		return err
	}
	if !opts.Invalidate {
		return nil
	}
	if !mutable && !pending {
		return clearPending(pendingPath)
	}
	switch {
	case opts.DryRun:
		fmt.Fprintln(opts.Log, "I /*")
		return nil
	case cdn == nil:
		fmt.Fprintln(opts.Log, "No CloudFront distribution serves this site; nothing was invalidated.")
		return clearPending(pendingPath)
	}
	return invalidate(ctx, cdn, pendingPath, opts.Log)
}

// Invalidate submits an invalidation for all paths to the CloudFront
// distribution of the site that cfg describes, logs it to log, and settles a
// pending invalidation. It does not wait for caches to clear.
func Invalidate(ctx context.Context, cfg *site.Config, log io.Writer) error {
	_, cdn, err := connect(ctx, cfg, true)
	if err != nil {
		return err
	}
	if cdn == nil {
		return errors.New("no CloudFront distribution serves this site")
	}
	return invalidate(ctx, cdn, pendingPath(cfg), log)
}

func invalidate(ctx context.Context, cdn invalidator, pendingPath string, log io.Writer) error {
	id, err := cdn.InvalidateAll(ctx)
	if err != nil {
		return fmt.Errorf("submitting the invalidation: %w", err)
	}
	fmt.Fprintf(log, "I /* (request %s)\n", id)
	return clearPending(pendingPath)
}

func clearPending(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("clearing the pending invalidation: %w", err)
	}
	return nil
}
