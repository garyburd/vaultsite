// Package cloudflare deploys a site to Cloudflare. A Worker without code
// serves the site as static assets, except for media, which a public R2
// bucket serves.
package cloudflare

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/garyburd/vaultsite/deploy"
	"github.com/garyburd/vaultsite/images"
	"github.com/garyburd/vaultsite/resource"
	"github.com/garyburd/vaultsite/s3api"
	"github.com/garyburd/vaultsite/site"
	"github.com/garyburd/vaultsite/urlpath"
)

// GracePeriod is the minimum retention after media retires. Earlier versions
// of the Worker refer to that media, so it also limits how old a version
// can be restored with all of its images.
const GracePeriod = 30 * 24 * time.Hour

// Environment variables that supply the account. Cloudflare's own tools use
// the same names.
const (
	tokenVar   = "CLOUDFLARE_API_TOKEN"
	accountVar = "CLOUDFLARE_ACCOUNT_ID"
)

var accountIDRE = regexp.MustCompile(`^[0-9a-f]{32}$`)

// Deploy publishes media and resources, a complete build of the site that cfg
// describes with the media base URL in cfg, which must have Cloudflare
// settings. The API token comes from the environment. Deploy uploads media
// that is missing from the bucket, generating variants as needed, replaces
// everything the Worker serves in one step, and then deletes media that has
// been unused for GracePeriod. An error before the Worker is replaced leaves
// the published site as it was.
//
// opts supplies DryRun, Force, and Log, which must be non-nil. Deploy sets the
// rest.
//
// Deploy returns the URL of the published site: its base URL if that is a
// domain of the Worker, or else the Worker's own address, or "" if neither
// works.
func Deploy(ctx context.Context, cfg *site.Config, media images.Map, resources *resource.Map, opts deploy.Options) (string, error) {
	account, err := accountID(cfg)
	if err != nil {
		return "", err
	}
	if account == "" {
		return "", fmt.Errorf("no account: set cloudflare.account_id in %s or %s in the environment", site.File, accountVar)
	}
	token := strings.TrimSpace(os.Getenv(tokenVar))
	if token == "" {
		return "", fmt.Errorf("no API token: set %s in the environment", tokenVar)
	}
	if strings.ContainsFunc(token, func(r rune) bool { return r <= ' ' || r > '~' || r == '"' || r == '\'' }) {
		// Pasting into a terminal can add invisible characters.
		return "", fmt.Errorf("%s has a space, quote, or invisible character, which tokens do not; set it again", tokenVar)
	}
	api := newAPI(apiURL, account, token)
	bucket, err := mediaBucket(ctx, cfg, api, r2URL(account))
	if err != nil {
		return "", err
	}
	opts.DeadlinePath = deadlinePath(cfg, account)
	return deployTo(ctx, cfg, bucket, api, media, resources, opts)
}

// deadlinePath returns the file that stores the deletion deadlines of the
// site's retired media. Each prefix of a bucket has its own file, since media
// has the same keys under every prefix.
func deadlinePath(cfg *site.Config, account string) string {
	media := cfg.Cloudflare.Media
	// Prefixes can differ in letter case alone, which some file systems ignore
	// in names, so the name has a hash. No part contains a slash.
	sum := sha256.Sum256([]byte(account + "/" + media.Bucket + "/" + media.Prefix))
	name := fmt.Sprintf("delete-r2-%s-%x.json", media.Bucket, sum[:8])
	return filepath.Join(cfg.Dir, site.StateDir, name)
}

// accountID returns the account's ID from the configuration or else the
// environment, or "" if neither has it. A malformed ID is an error.
func accountID(cfg *site.Config) (string, error) {
	if account := cfg.Cloudflare.AccountID; account != "" {
		if !accountIDRE.MatchString(account) {
			return "", errors.New("cloudflare.account_id must be 32 lowercase hex digits")
		}
		return account, nil
	}
	account := strings.TrimSpace(os.Getenv(accountVar))
	if account != "" && !accountIDRE.MatchString(account) {
		return "", fmt.Errorf("%s must be 32 lowercase hex digits", accountVar)
	}
	return account, nil
}

// r2URL returns the endpoint of R2's S3 API for an account.
func r2URL(account string) string {
	return "https://" + account + ".r2.cloudflarestorage.com"
}

// mediaBucket returns the part of the R2 bucket that holds the site's media.
func mediaBucket(ctx context.Context, cfg *site.Config, api *api, r2URL string) (deploy.Bucket, error) {
	id, err := api.tokenID(ctx)
	if err != nil {
		return nil, fmt.Errorf("checking %s: %w", tokenVar, err)
	}
	// R2 derives S3 credentials from API tokens in this way.
	secret := sha256.Sum256([]byte(api.token))
	client := s3.New(s3.Options{
		Region:       "auto",
		BaseEndpoint: aws.String(r2URL),
		UsePathStyle: true,
		Credentials:  credentials.NewStaticCredentialsProvider(id, hex.EncodeToString(secret[:]), ""),
		// R2 does not support every checksum that the SDK adds by default.
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
	})
	media := cfg.Cloudflare.Media
	return s3api.NewPrefixed(client, media.Bucket, resource.MediaPrefix[1:], media.Prefix+"/")
}

// deployTo is Deploy with the site's media bucket and Cloudflare's API. opts
// also supplies DeadlinePath.
func deployTo(ctx context.Context, cfg *site.Config, bucket deploy.Bucket, api *api, media images.Map, resources *resource.Map, opts deploy.Options) (string, error) {
	w := &worker{api: api, name: cfg.Cloudflare.Worker}
	var pages []file
	for r := range resources.All() {
		f, err := newFile("/"+r.Key, r)
		if err != nil {
			return "", err
		}
		pages = append(pages, f)
	}
	pages, hasNotFound := addNotFound(pages, cfg.Serve.NotFound)

	// Find problems with the Worker before a long upload of media.
	if err := w.load(ctx); err != nil {
		return "", err
	}
	opts.GracePeriod = GracePeriod
	opts.Publish = func(ctx context.Context) error {
		if opts.DryRun {
			fmt.Fprintf(opts.Log, "A deployment would publish %d files to the Worker %s.\n", len(pages), w.name)
			return nil
		}
		return w.publish(ctx, pages, hasNotFound, opts.Log)
	}
	_, err := deploy.Run(ctx, media, resource.NewMap(), bucket, opts)
	if err != nil {
		return "", err
	}
	if opts.DryRun {
		return cfg.BaseURL, nil
	}

	if w.hasDomain(cfg.Host()) {
		return cfg.BaseURL, nil
	}
	fmt.Fprintf(opts.Log, "%s is not a custom domain of the Worker %s.\n", cfg.Host(), w.name)
	addr, err := w.address(ctx)
	if err != nil {
		// The site is published, so this is not a failure.
		fmt.Fprintf(opts.Log, "warning: finding the Worker's workers.dev address: %v\n", err)
	}
	return addr, nil
}

// notFoundPath is the file that Cloudflare serves for missing URLs.
const notFoundPath = "/404.html"

// addNotFound adds a copy of the page at the site URL notFound, which may be
// empty, at notFoundPath, unless the site publishes its own page there. It
// reports whether the result has the page.
func addNotFound(files []file, notFound string) ([]file, bool) {
	var page *file
	key, _ := urlpath.Key(notFound) // The configuration validated it.
	for i, f := range files {
		if f.path == notFoundPath {
			return files, true
		}
		if notFound != "" && f.res.Key == key {
			page = &files[i]
		}
	}
	if page == nil {
		return files, false
	}
	f := *page
	f.path, f.url = notFoundPath, notFoundPath
	return append(files, f), true
}

// file is a file that the Worker serves.
type file struct {
	path string
	// url is the URL path to log.
	url  string
	res  *resource.Resource
	size int64
	// hash identifies the content and its type.
	hash string
}

// maxFileSize is Cloudflare's limit for a file.
const maxFileSize = 25 << 20

// errTooLarge reports a file over maxFileSize.
var errTooLarge = errors.New("the file is over 25 MiB, the most that a Cloudflare Worker can serve")

func newFile(path string, r *resource.Resource) (file, error) {
	f := file{path: path, url: r.Path, res: r}
	if c, ok := r.Content.(resource.File); ok && c.Size > maxFileSize {
		return f, fmt.Errorf("%s: %w", r.Source, errTooLarge)
	}
	data, err := f.read()
	if err != nil {
		return f, err
	}
	if len(data) > maxFileSize {
		return f, fmt.Errorf("%s: %w", r.Source, errTooLarge)
	}
	f.size, f.hash = int64(len(data)), hash(r.ContentType, data)
	return f, nil
}

// read returns the file's content, which is not retained to bound memory use.
func (f *file) read() ([]byte, error) {
	rc, err := f.res.Open()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", f.res.Source, err)
	}
	defer rc.Close()
	data, err := io.ReadAll(rc)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", f.res.Source, err)
	}
	return data, nil
}

// hash returns the name that Cloudflare stores a file under: at most 32 hex
// digits. Cloudflare keeps the content type of the first upload with a hash,
// so the hash covers the type.
func hash(contentType string, data []byte) string {
	h := sha256.New()
	io.WriteString(h, contentType)
	h.Write([]byte{0})
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil)[:16])
}
