// Package site finds a site's root and loads its site.yaml.
//
// The root is the directory holding site.yaml. Load searches for it from
// its starting directory upward. The root also holds the content,
// templates, assets, static, and state directories.
package site

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/bmatcuk/doublestar/v4"
	"go.yaml.in/yaml/v4"

	"github.com/garyburd/vaultsite/diag"
	"github.com/garyburd/vaultsite/urlpath"
)

// File is the name of the configuration file at the site root.
const File = "site.yaml"

// ContentDir holds the notes and the files they link to, at the site root.
// Paths relative to it are content paths.
const ContentDir = "content"

// TemplatesDir holds the page templates, at the site root.
const TemplatesDir = "templates"

// AssetsDir holds the files that templates publish at content-addressed
// URLs, at the site root.
const AssetsDir = "assets"

// StaticDir holds files published unchanged at their own paths, at the
// site root.
const StaticDir = "static"

// StateDir holds caches and deployment records at the site root. It is
// created when needed and is not published.
const StateDir = "state"

// minSecretKey is the fewest characters allowed in secret_key, enough for a
// random UUID.
const minSecretKey = 32

// defaultQuality is the JPEG quality when images.quality is unset.
const defaultQuality = 87

// Config is a site's configuration with every default applied.
type Config struct {
	// Dir is the site root's absolute path with symlinks resolved.
	// Diagnostics name files by their paths relative to it.
	Dir string

	// BaseURL is the site origin without a trailing slash, such as
	// "https://example.com".
	BaseURL string

	// SecretKey is the key for the tokens in protected URLs, or empty. It is
	// not for publication.
	SecretKey string

	// Params holds the free-form values exposed to templates.
	Params map[string]any
	// Exclude lists doublestar patterns of content paths to skip.
	Exclude []string
	// Figures enables figures and galleries for top-level images.
	Figures bool
	// Quality is the JPEG quality of responsive variants, 1 to 100.
	Quality int

	Serve Serve
	S3    S3
	// Cloudflare is nil if the site has no cloudflare settings.
	Cloudflare *Cloudflare
}

// Serve is the preview server's configuration.
type Serve struct {
	// NotFound is the site URL of the page shown for missing URLs, or empty
	// for the built-in page. It need not be published.
	NotFound string
}

// S3 is the configuration for deploying to Amazon S3.
type S3 struct {
	// Bucket is the bucket name; it defaults to the host of the base URL.
	Bucket string
	// Region is the bucket's region; empty requests discovery.
	Region string
	// DistributionID is the CloudFront distribution; empty discovers it by BaseURL host.
	DistributionID string
}

// Cloudflare is the configuration for deploying to Cloudflare. A Worker
// serves the site, except for media, which an R2 bucket serves.
type Cloudflare struct {
	// AccountID is the account's ID, or empty to find it elsewhere.
	AccountID string
	// Worker is the Worker's name; it defaults to the host of the base URL
	// with "-" for each ".".
	Worker string
	Media  Media
}

// Media is the R2 bucket that holds the media of one or more sites.
type Media struct {
	// Bucket is the bucket's name.
	Bucket string
	// URL is the bucket's public origin without a trailing slash, such as
	// "https://media.example.com".
	URL string
	// Prefix is the directory of the bucket that holds this site's media. It
	// defaults to the host of the base URL. It has no slash, so no site's
	// directory is inside another's.
	Prefix string
}

// BaseURL returns the URL, ending in "/", that the site's media is under.
func (m *Media) BaseURL() string {
	return m.URL + "/" + m.Prefix + "/"
}

// Host returns the host name of BaseURL, without a port.
func (c *Config) Host() string {
	u, _ := url.Parse(c.BaseURL) // Load validated it.
	return u.Hostname()
}

// ContentRoot returns the absolute path of the content directory.
func (c *Config) ContentRoot() string {
	return filepath.Join(c.Dir, ContentDir)
}

// Load reads the configuration of the site containing directory start.
// It reports problems to rep and returns nil on any configuration error.
func Load(start string, rep *diag.Reporter) *Config {
	root, err := find(start)
	if err != nil {
		rep.Errorf(diag.Pos{}, "%v", err)
		return nil
	}
	l := &loader{rep: rep, cfg: &Config{Dir: root, Figures: true, Quality: defaultQuality}}

	data, err := os.ReadFile(filepath.Join(l.cfg.Dir, File))
	if err != nil {
		l.fail(0, "%v", diag.StripPath(err))
		return nil
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		l.yamlError(err)
		return nil
	}
	l.document(&doc)
	if l.failures > 0 {
		return nil
	}
	return l.cfg
}

// find returns the root of the site containing directory start.
func find(start string) (string, error) {
	abs, err := filepath.Abs(start)
	if err != nil {
		return "", err
	}
	if fi, err := os.Stat(abs); err != nil || !fi.IsDir() {
		return "", fmt.Errorf("%s is not a directory", start)
	}
	for d := abs; ; d = filepath.Dir(d) {
		if fi, err := os.Stat(filepath.Join(d, File)); err == nil && fi.Mode().IsRegular() {
			return filepath.EvalSymlinks(d)
		}
		if filepath.Dir(d) == d {
			return "", fmt.Errorf("no site found: neither %s nor a directory above it contains %s", abs, File)
		}
	}
}

type loader struct {
	rep      *diag.Reporter
	cfg      *Config
	failures int
}

// fail reports an error in site.yaml. A line of 0 means the whole file.
func (l *loader) fail(line int, format string, args ...any) {
	l.failures++
	l.rep.Errorf(diag.Pos{Path: File, Line: line}, format, args...)
}

func (l *loader) yamlError(err error) {
	for _, e := range YAMLErrors(err) {
		l.fail(e.Line, "%s", e.Message)
	}
}

// YAMLError is one problem in a YAML document.
type YAMLError struct {
	// Line is the 1-based line in the document, or 0 if it is unknown.
	Line    int
	Message string
}

// YAMLErrors returns the problems in an error from the yaml package.
func YAMLErrors(err error) []YAMLError {
	// Recheck error types and messages when upgrading from the YAML v4 release
	// candidate pinned in go.mod.
	if many, ok := errors.AsType[*yaml.LoadErrors](err); ok {
		var out []YAMLError
		for _, e := range many.Errors {
			out = append(out, YAMLError{e.Mark.Line, e.Message})
		}
		return out
	}
	if one, ok := errors.AsType[*yaml.LoadError](err); ok {
		return []YAMLError{{one.Mark.Line, one.Message}}
	}
	return []YAMLError{{0, err.Error()}}
}

func resolve(n *yaml.Node) *yaml.Node {
	for n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	return n
}

func isNull(n *yaml.Node) bool {
	return n.Kind == yaml.ScalarNode && n.Tag == "!!null"
}

func isString(n *yaml.Node) bool {
	return n.Kind == yaml.ScalarNode && n.Tag == "!!str"
}

// handler reads the value v of the key k. name is the key's full name, such as
// "s3.bucket".
type handler func(name string, k, v *yaml.Node)

// mapping validates keys and calls their handlers, skipping null values.
// where is the full name of the mapping's own key, or empty for the root.
func (l *loader) mapping(n *yaml.Node, where string, fields map[string]handler) {
	n = resolve(n)
	if n.Kind != yaml.MappingNode {
		if where == "" {
			l.fail(n.Line, "%s must be a mapping of keys to values", File)
		} else {
			l.fail(n.Line, "%s must be a mapping", where)
		}
		return
	}
	seen := make(map[string]bool)
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], resolve(n.Content[i+1])
		name := k.Value
		if where != "" {
			name = where + "." + name
		}
		f, ok := fields[k.Value]
		switch {
		case k.Kind != yaml.ScalarNode || !ok:
			l.fail(k.Line, "unknown key %q", name)
		case seen[k.Value]:
			l.fail(k.Line, "duplicate key %q", name)
		case isNull(v):
		default:
			f(name, k, v)
		}
		seen[k.Value] = true
	}
}

func (l *loader) str(name string, v *yaml.Node) (string, bool) {
	if !isString(v) {
		l.fail(v.Line, "%s must be a string", name)
		return "", false
	}
	return v.Value, true
}

func (l *loader) strList(name string, v *yaml.Node) ([]*yaml.Node, bool) {
	if v.Kind != yaml.SequenceNode {
		l.fail(v.Line, "%s must be a list of strings", name)
		return nil, false
	}
	ok := true
	var items []*yaml.Node
	for _, e := range v.Content {
		e = resolve(e)
		if !isString(e) {
			l.fail(e.Line, "%s must be a list of strings", name)
			ok = false
			continue
		}
		items = append(items, e)
	}
	return items, ok
}

func (l *loader) document(doc *yaml.Node) {
	if len(doc.Content) == 0 {
		l.fail(0, "base_url is required")
		return
	}
	root := doc.Content[0]
	haveBase := false

	l.mapping(root, "", map[string]handler{
		"base_url": func(name string, k, v *yaml.Node) {
			haveBase = true
			if s, ok := l.str(name, v); ok && l.origin(name, s, v.Line) {
				l.cfg.BaseURL = s
			}
		},
		"secret_key": func(name string, k, v *yaml.Node) {
			s, ok := l.str(name, v)
			switch {
			case !ok:
			case utf8.RuneCountInString(s) < minSecretKey:
				l.fail(v.Line, "%s must have at least %d characters, such as the output of uuidgen", name, minSecretKey)
			default:
				l.cfg.SecretKey = s
			}
		},
		"params": func(name string, k, v *yaml.Node) {
			if v.Kind != yaml.MappingNode {
				l.fail(v.Line, "%s must be a mapping", name)
				return
			}
			var m map[string]any
			if err := v.Decode(&m); err != nil {
				l.yamlError(err)
				return
			}
			l.cfg.Params = m
		},
		"exclude": func(name string, k, v *yaml.Node) {
			items, _ := l.strList(name, v)
			for _, e := range items {
				if !doublestar.ValidatePattern(e.Value) {
					l.fail(e.Line, "%s pattern %q is malformed", name, e.Value)
					continue
				}
				l.cfg.Exclude = append(l.cfg.Exclude, e.Value)
			}
		},
		"markdown": func(name string, k, v *yaml.Node) {
			l.mapping(v, name, map[string]handler{
				"figures": func(name string, k, v *yaml.Node) {
					var b bool
					if v.Kind != yaml.ScalarNode || v.Tag != "!!bool" || v.Decode(&b) != nil {
						l.fail(v.Line, "%s must be true or false", name)
						return
					}
					l.cfg.Figures = b
				},
			})
		},
		"images": func(name string, k, v *yaml.Node) {
			l.mapping(v, name, map[string]handler{
				"quality": func(name string, k, v *yaml.Node) {
					var q int
					if v.Kind != yaml.ScalarNode || v.Tag != "!!int" || v.Decode(&q) != nil || q < 1 || q > 100 {
						l.fail(v.Line, "%s must be a whole number from 1 to 100", name)
						return
					}
					l.cfg.Quality = q
				},
			})
		},
		"serve": func(name string, k, v *yaml.Node) {
			l.mapping(v, name, map[string]handler{
				"not_found": func(name string, k, v *yaml.Node) {
					s, ok := l.str(name, v)
					if !ok {
						return
					}
					if _, err := urlpath.Key(s); err != nil {
						l.fail(v.Line, "%s %q is not a site URL: %v", name, s, err)
						return
					}
					l.cfg.Serve.NotFound = s
				},
			})
		},
		"s3": func(name string, k, v *yaml.Node) {
			l.mapping(v, name, map[string]handler{
				"bucket": func(name string, k, v *yaml.Node) {
					l.cfg.S3.Bucket, _ = l.str(name, v)
				},
				"region": func(name string, k, v *yaml.Node) {
					l.cfg.S3.Region, _ = l.str(name, v)
				},
				"cloudfront_distribution_id": func(name string, k, v *yaml.Node) {
					l.cfg.S3.DistributionID, _ = l.str(name, v)
				},
			})
		},
		"cloudflare": l.cloudflare,
	})

	l.cloudflareDefaults()

	if !haveBase && resolve(root).Kind == yaml.MappingNode {
		l.fail(0, "base_url is required")
	}
	if l.cfg.S3.Bucket == "" && l.cfg.BaseURL != "" {
		l.cfg.S3.Bucket = l.cfg.Host()
	}
}

// origin reports whether s, the value of key, is an HTTP origin. The site and
// its media are served from the roots of their hosts, so paths are errors.
func (l *loader) origin(key, s string, line int) bool {
	u, err := url.Parse(s)
	switch {
	case err != nil:
		l.fail(line, "%s %q is not a URL", key, s)
	case u.Scheme != "http" && u.Scheme != "https":
		l.fail(line, "%s must start with http:// or https://", key)
	case u.Host == "" || u.User != nil || u.Opaque != "":
		l.fail(line, "%s must be a scheme and a host, such as https://example.com", key)
	case u.Path == "/":
		l.fail(line, "%s must not end with a slash", key)
	case u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.HasSuffix(s, "#"):
		l.fail(line, "%s must not have a path, query, or fragment: it must be the root of a host", key)
	default:
		return true
	}
	return false
}

var (
	accountIDRE = regexp.MustCompile(`^[0-9a-f]{32}$`)
	workerRE    = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	prefixRE    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
)

func (l *loader) cloudflare(name string, k, v *yaml.Node) {
	cf := &Cloudflare{}
	before := l.failures
	// match sets dst to a string that matches re.
	match := func(dst *string, re *regexp.Regexp, want string) handler {
		return func(name string, k, v *yaml.Node) {
			s, ok := l.str(name, v)
			switch {
			case !ok:
			case !re.MatchString(s):
				l.fail(v.Line, "%s must be %s", name, want)
			default:
				*dst = s
			}
		}
	}
	l.mapping(v, name, map[string]handler{
		"account_id": match(&cf.AccountID, accountIDRE, "32 lowercase hex digits"),
		"worker":     match(&cf.Worker, workerRE, "1 to 63 lowercase letters, digits, and hyphens, without a hyphen at either end"),
		"media": func(name string, k, v *yaml.Node) {
			l.mapping(v, name, map[string]handler{
				"bucket": func(name string, k, v *yaml.Node) {
					cf.Media.Bucket, _ = l.str(name, v)
				},
				"url": func(name string, k, v *yaml.Node) {
					if s, ok := l.str(name, v); ok && l.origin(name, s, v.Line) {
						cf.Media.URL = s
					}
				},
				"prefix": match(&cf.Media.Prefix, prefixRE, "one directory name of letters, digits, dots, hyphens, and underscores"),
			})
		},
	})
	if l.failures == before {
		if cf.Media.Bucket == "" {
			l.fail(k.Line, "%s.media.bucket is required", name)
		}
		if cf.Media.URL == "" {
			l.fail(k.Line, "%s.media.url is required", name)
		}
	}
	if l.failures == before {
		l.cfg.Cloudflare = cf
	}
}

// cloudflareDefaults applies the defaults that depend on the base URL.
func (l *loader) cloudflareDefaults() {
	cf := l.cfg.Cloudflare
	if cf == nil || l.cfg.BaseURL == "" {
		return
	}
	base, _ := url.Parse(l.cfg.BaseURL) // origin validated both URLs.
	media, _ := url.Parse(cf.Media.URL)
	if strings.EqualFold(base.Host, media.Host) {
		l.fail(0, "cloudflare.media.url and base_url must have different hosts: the Worker does not serve media")
	}
	host := strings.ToLower(l.cfg.Host())
	if cf.Media.Prefix == "" {
		cf.Media.Prefix = host
		if !prefixRE.MatchString(cf.Media.Prefix) {
			l.fail(0, "cloudflare.media.prefix is required: %q is not a valid directory name", cf.Media.Prefix)
		}
	}
	if cf.Worker == "" {
		cf.Worker = strings.ReplaceAll(host, ".", "-")
		if !workerRE.MatchString(cf.Worker) {
			l.fail(0, "cloudflare.worker is required: %q is not a valid name for a Worker", cf.Worker)
		}
	}
}

// WriteStateFile writes data to the file at path, such as a cache in
// StateDir, creating its directory if needed. A failure or interruption
// leaves the old file whole.
func WriteStateFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	// Renaming a complete file replaces the old one in one step.
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	_, err = tmp.Write(data)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
	return err
}
