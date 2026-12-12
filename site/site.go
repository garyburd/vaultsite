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
}

// Serve is the preview server's configuration.
type Serve struct {
	// NotFound is the site URL of the page shown for missing URLs, or empty
	// for the built-in page. It need not be published.
	NotFound string
}

// S3 is the deployment configuration.
type S3 struct {
	// Bucket is the bucket name; it defaults to the host of the base URL.
	Bucket string
	// Region is the bucket's region; empty requests discovery.
	Region string
	// DistributionID is the CloudFront distribution; empty discovers it by BaseURL host.
	DistributionID string
	// Unmanaged contains protected S3 key prefixes ending in "/".
	// For example, "downloads/" does not protect "downloads-old/".
	Unmanaged []string
}

// ContentRoot returns the absolute path of the content directory.
func (c *Config) ContentRoot() string {
	return filepath.Join(c.Dir, ContentDir)
}

// Load reads the configuration of the site containing directory start.
// It reports problems to rep and returns nil on any configuration error.
func Load(start string, rep *diag.Reporter) *Config {
	l := &loader{rep: rep, cfg: &Config{Figures: true, Quality: defaultQuality}}
	if !l.find(start) {
		return nil
	}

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
	if l.failed {
		return nil
	}
	return l.cfg
}

type loader struct {
	rep    *diag.Reporter
	cfg    *Config
	failed bool
}

// fail reports an error in site.yaml. A line of 0 means the whole file.
func (l *loader) fail(line int, format string, args ...any) {
	l.failed = true
	l.rep.Errorf(diag.Pos{Path: File, Line: line}, format, args...)
}

func (l *loader) yamlError(err error) {
	if many, ok := errors.AsType[*yaml.LoadErrors](err); ok {
		for _, e := range many.Errors {
			l.fail(e.Mark.Line, "%s", e.Message)
		}
		return
	}
	if one, ok := errors.AsType[*yaml.LoadError](err); ok {
		l.fail(one.Mark.Line, "%s", one.Message)
		return
	}
	l.fail(0, "%v", err)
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

// mapping validates keys and calls their handlers, skipping null values.
// where prefixes nested keys in diagnostics.
func (l *loader) mapping(n *yaml.Node, where string, fields map[string]func(key, value *yaml.Node)) {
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
			f(k, v)
		}
		seen[k.Value] = true
	}
}

func (l *loader) str(name string, v *yaml.Node) (string, bool) {
	if v.Kind != yaml.ScalarNode || v.Tag != "!!str" {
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
		if e.Kind != yaml.ScalarNode || e.Tag != "!!str" {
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

	l.mapping(root, "", map[string]func(k, v *yaml.Node){
		"base_url": func(k, v *yaml.Node) {
			haveBase = true
			if s, ok := l.str("base_url", v); ok {
				l.baseURL(s, v.Line)
			}
		},
		"secret_key": func(k, v *yaml.Node) {
			s, ok := l.str("secret_key", v)
			switch {
			case !ok:
			case utf8.RuneCountInString(s) < minSecretKey:
				l.fail(v.Line, "secret_key must have at least %d characters, such as the output of uuidgen", minSecretKey)
			default:
				l.cfg.SecretKey = s
			}
		},
		"params": func(k, v *yaml.Node) {
			if v.Kind != yaml.MappingNode {
				l.fail(v.Line, "params must be a mapping")
				return
			}
			var m map[string]any
			if err := v.Decode(&m); err != nil {
				l.yamlError(err)
				return
			}
			l.cfg.Params = m
		},
		"exclude": func(k, v *yaml.Node) {
			items, _ := l.strList("exclude", v)
			for _, e := range items {
				if !doublestar.ValidatePattern(e.Value) {
					l.fail(e.Line, "exclude pattern %q is malformed", e.Value)
					continue
				}
				l.cfg.Exclude = append(l.cfg.Exclude, e.Value)
			}
		},
		"markdown": func(k, v *yaml.Node) {
			l.mapping(v, "markdown", map[string]func(k, v *yaml.Node){
				"figures": func(k, v *yaml.Node) {
					var b bool
					if v.Kind != yaml.ScalarNode || v.Tag != "!!bool" || v.Decode(&b) != nil {
						l.fail(v.Line, "markdown.figures must be true or false")
						return
					}
					l.cfg.Figures = b
				},
			})
		},
		"images": func(k, v *yaml.Node) {
			l.mapping(v, "images", map[string]func(k, v *yaml.Node){
				"quality": func(k, v *yaml.Node) {
					var q int
					if v.Kind != yaml.ScalarNode || v.Tag != "!!int" || v.Decode(&q) != nil || q < 1 || q > 100 {
						l.fail(v.Line, "images.quality must be a whole number from 1 to 100")
						return
					}
					l.cfg.Quality = q
				},
			})
		},
		"serve": func(k, v *yaml.Node) {
			l.mapping(v, "serve", map[string]func(k, v *yaml.Node){
				"not_found": func(k, v *yaml.Node) {
					s, ok := l.str("serve.not_found", v)
					if !ok {
						return
					}
					if _, err := urlpath.Key(s); err != nil {
						l.fail(v.Line, "serve.not_found %q is not a site URL: %v", s, err)
						return
					}
					l.cfg.Serve.NotFound = s
				},
			})
		},
		"s3": func(k, v *yaml.Node) {
			l.mapping(v, "s3", map[string]func(k, v *yaml.Node){
				"bucket": func(k, v *yaml.Node) {
					l.cfg.S3.Bucket, _ = l.str("s3.bucket", v)
				},
				"region": func(k, v *yaml.Node) {
					l.cfg.S3.Region, _ = l.str("s3.region", v)
				},
				"cloudfront_distribution_id": func(k, v *yaml.Node) {
					l.cfg.S3.DistributionID, _ = l.str("s3.cloudfront_distribution_id", v)
				},
				"unmanaged": func(k, v *yaml.Node) {
					items, _ := l.strList("s3.unmanaged", v)
					for _, e := range items {
						l.unmanaged(e)
					}
				},
			})
		},
	})

	if !haveBase && resolve(root).Kind == yaml.MappingNode {
		l.fail(0, "base_url is required")
	}
	if l.cfg.S3.Bucket == "" && l.cfg.BaseURL != "" {
		u, _ := url.Parse(l.cfg.BaseURL) // baseURL validated it.
		l.cfg.S3.Bucket = u.Hostname()
	}
}

// baseURL sets the base URL. Deployment supports only host roots, so paths
// are errors.
func (l *loader) baseURL(s string, line int) {
	u, err := url.Parse(s)
	switch {
	case err != nil:
		l.fail(line, "base_url %q is not a URL", s)
	case u.Scheme != "http" && u.Scheme != "https":
		l.fail(line, "base_url must start with http:// or https://")
	case u.Host == "" || u.User != nil || u.Opaque != "":
		l.fail(line, "base_url must be a scheme and a host, such as https://example.com")
	case u.Path == "/":
		l.fail(line, "base_url must not end with a slash")
	case u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.HasSuffix(s, "#"):
		l.fail(line, "base_url must not have a path, query, or fragment: the site is served from the root of its host")
	default:
		l.cfg.BaseURL = s
	}
}

// unmanaged adds a protected prefix. A trailing slash keeps /downloads from
// protecting /downloads-old.
func (l *loader) unmanaged(e *yaml.Node) {
	p, err := url.PathUnescape(e.Value)
	if err != nil {
		l.fail(e.Line, "s3.unmanaged entry %q has a malformed escape", e.Value)
		return
	}
	p = strings.Trim(p, "/")
	if p == "" {
		// An empty prefix would disable deletion for the entire bucket.
		l.fail(e.Line, "s3.unmanaged entry %q names no directory", e.Value)
		return
	}
	l.cfg.S3.Unmanaged = append(l.cfg.S3.Unmanaged, p+"/")
}

// WriteStateFile writes data to the file at path, such as a cache in
// StateDir, creating its directory if needed. It writes a temporary file
// and renames it, so a failure or interruption leaves the old file whole.
func WriteStateFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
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

// isDir reports whether name is a directory, following a symbolic link.
func isDir(name string) bool {
	fi, err := os.Stat(name)
	return err == nil && fi.IsDir()
}

// find locates the site root from start upward, reporting failures without
// a position.
func (l *loader) find(start string) bool {
	abs, err := filepath.Abs(start)
	if err == nil && !isDir(abs) {
		err = fmt.Errorf("%s is not a directory", start)
	}
	if err != nil {
		l.failed = true
		l.rep.Errorf(diag.Pos{}, "%v", err)
		return false
	}
	root := ""
	for d := abs; ; d = filepath.Dir(d) {
		if fi, err := os.Stat(filepath.Join(d, File)); err == nil && fi.Mode().IsRegular() {
			root = d
			break
		}
		if filepath.Dir(d) == d {
			break
		}
	}
	if root == "" {
		l.failed = true
		l.rep.Errorf(diag.Pos{}, "no site found: neither %s nor a directory above it contains %s", abs, File)
		return false
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		l.failed = true
		l.rep.Errorf(diag.Pos{}, "%v", err)
		return false
	}
	l.cfg.Dir = root
	return true
}
