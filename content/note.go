package content

import (
	"cmp"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/garyburd/vaultsite/diag"
	"github.com/garyburd/vaultsite/urlpath"
)

// DefaultTemplate is used when a note has no template property.
const DefaultTemplate = "_default.html"

// IndexName is the file name of an index note, published at its directory's
// URL.
const IndexName = "index.md"

// Note contains scanned paths and front matter. Body reads its Markdown on demand.
type Note struct {
	// Path is the content path.
	Path string
	// URL is the canonical URL the note is published at.
	URL string
	// Protection lists the protected prefixes of URL.
	Protection Protection

	// Title is required; it is empty only after an error was reported.
	Title       string
	Description string
	// Tags contains lowercase tags and their ancestors, e.g. photos and photos/alaska.
	Tags []string
	// TagsWritten preserves valid spellings without the leading # for display names.
	TagsWritten []string
	// Date and Updated are zero when absent; filesystem times are never substituted.
	Date, Updated time.Time
	Unlisted      bool
	// DownloadAll adds a button that saves the note's figure images.
	DownloadAll bool
	// Draft can be true only when scanning with Options.Drafts.
	Draft bool
	// Meta is the whole front matter, untouched, without the secret.
	Meta map[string]any
	// Template is the template file name, DefaultTemplate when unset.
	Template string

	// Source is the file on disk.
	Source string
	// BodyLine is the body's 1-based starting line in the source file.
	BodyLine   int
	bodyOffset int
}

// Body reads the note's body: the file after its front matter.
func (n *Note) Body() ([]byte, error) {
	data, offset, err := n.Read()
	if err != nil {
		return nil, err
	}
	return data[offset:], nil
}

// Read returns the note's file contents and the byte offset of its body.
func (n *Note) Read() (data []byte, bodyOffset int, err error) {
	data, err = os.ReadFile(n.Source)
	if err != nil {
		return nil, 0, err
	}
	if n.bodyOffset > len(data) {
		return nil, 0, fmt.Errorf("%s changed since it was scanned", n.Path)
	}
	return data, n.bodyOffset, nil
}

// noteURL returns a note's URL without tokens. index.md takes its directory
// URL; other notes drop .md and add a trailing slash.
func noteURL(contentPath string) string {
	p := strings.TrimSuffix(contentPath, ".md")
	if p == "index" {
		return "/"
	}
	if strings.HasSuffix(p, "/index") {
		p = strings.TrimSuffix(p, "index")
		return urlpath.Encode("/" + p)
	}
	return urlpath.Encode("/" + p + "/")
}

type problems struct {
	errs  []lineError
	warns []lineError
}

func (ps *problems) errorf(line int, format string, args ...any) {
	ps.errs = append(ps.errs, lineError{line, fmt.Sprintf(format, args...)})
}

func (ps *problems) warnf(line int, format string, args ...any) {
	ps.warns = append(ps.warns, lineError{line, fmt.Sprintf(format, args...)})
}

// report writes the problems to rep, in the file diagnostics call name.
func (ps *problems) report(name string, rep *diag.Reporter) {
	for _, e := range ps.errs {
		rep.Errorf(diag.Pos{Path: name, Line: e.line}, "%s", e.msg)
	}
	for _, w := range ps.warns {
		rep.Warnf(diag.Pos{Path: name, Line: w.line}, "%s", w.msg)
	}
}

// Unpublished drafts bypass most other property checks.

func isDraft(p *properties, ps *problems) bool { return boolean(p.options, ps, "draft") }

// Accept strings without coercion; null means absent.
func str(p *properties, ps *problems, key string) (string, bool) {
	v, ok := p.meta[key]
	if !ok || v == nil {
		return "", false
	}
	s, ok := v.(string)
	if !ok {
		ps.errorf(p.line(key), "%s must be a string", p.name(key))
		return "", false
	}
	return s, true
}

func boolean(p *properties, ps *problems, key string) bool {
	v, ok := p.meta[key]
	if !ok || v == nil {
		return false
	}
	b, ok := v.(bool)
	if !ok {
		ps.errorf(p.line(key), "%s must be true or false", p.name(key))
	}
	return b
}

// ParseDate parses a date, YYYY-MM-DD, as midnight UTC, or an RFC 3339 time,
// keeping its written offset.
func ParseDate(s string) (time.Time, error) {
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t, nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("%q is not a date: want YYYY-MM-DD or an RFC 3339 time", s)
	}
	return t, nil
}

func date(p *properties, ps *problems, key string) time.Time {
	switch v := p.meta[key].(type) {
	case nil:
	case time.Time:
		return v
	case string:
		t, err := ParseDate(v)
		if err != nil {
			ps.errorf(p.line(key), "%s: %v", p.name(key), err)
		}
		return t
	default:
		ps.errorf(p.line(key), "%s must be a date", p.name(key))
	}
	return time.Time{}
}

// checkTag validates a tag without its leading #; an empty result means valid.
func checkTag(s string) string {
	if s == "" {
		return "is empty"
	}
	nonDigit := false
	for _, r := range s {
		switch {
		case unicode.IsDigit(r):
		case unicode.IsLetter(r) || r == '_' || r == '-' || r == '/':
			nonDigit = true
		default:
			return fmt.Sprintf("contains %q; a tag may have only letters, digits, _, -, and /", r)
		}
	}
	if !nonDigit {
		return "has only digits"
	}
	if slices.Contains(strings.Split(s, "/"), "") {
		return "has an empty level"
	}
	return ""
}

// tags reads the tags property: a list of strings, or one string.
func tags(p *properties, ps *problems) (lower, written []string) {
	var raw []string
	var lines []int
	switch v := p.meta["tags"].(type) {
	case nil:
		return nil, nil
	case string:
		raw, lines = []string{v}, []int{p.line("tags")}
	case []any:
		for i, e := range v {
			s, ok := e.(string)
			if !ok {
				ps.errorf(p.elementLine("tags", i), "tags must be a list of strings")
				continue
			}
			raw = append(raw, s)
			lines = append(lines, p.elementLine("tags", i))
		}
	default:
		ps.errorf(p.line("tags"), "tags must be a list of strings")
		return nil, nil
	}

	seen := make(map[string]bool)
	for i, s := range raw {
		s = strings.TrimPrefix(s, "#")
		if why := checkTag(s); why != "" {
			ps.warnf(lines[i], "tag %q ignored: it %s", raw[i], why)
			continue
		}
		written = append(written, s)
		t := strings.ToLower(s)
		for j := 0; j <= len(t); j++ {
			if j == len(t) || t[j] == '/' {
				if !seen[t[:j]] {
					seen[t[:j]] = true
					lower = append(lower, t[:j])
				}
			}
		}
	}
	return lower, written
}

// optionsKey is the property that holds the publishing options, nested so
// that they cannot clash with the author's own properties.
const optionsKey = "vaultsite"

var options = []string{"draft", "unlisted", "template", "download-all", "secret"}

// removed maps properties that earlier versions read to how to replace
// them. They are errors, so that a note that sets one does not silently
// move or change.
var removed = map[string]string{
	"vaultsite-permalink": "a note's URL comes from its path: move the file instead",
	"cssclasses":          "write a list of images for a gallery",
}

// checkOptions rejects unknown options, options outside the vaultsite
// property, and removed properties.
func checkOptions(p *properties, ps *problems) {
	checkNames(p, ps)
	for _, name := range options {
		// Earlier versions read the prefixed names.
		for _, k := range []string{name, "vaultsite-" + name} {
			if _, ok := p.meta[k]; ok {
				ps.errorf(p.line(k), "%s is not supported: set %s under %s", k, name, optionsKey)
			}
		}
	}
	for _, k := range slices.Sorted(maps.Keys(removed)) {
		if _, ok := p.meta[k]; ok {
			ps.errorf(p.line(k), "%s is not supported: %s", k, removed[k])
		}
	}
}

// checkNames rejects the vaultsite property in another letter case, and
// unknown options in it. Ignoring a misspelling could publish a note that was
// meant to be a draft, or to have a secret.
func checkNames(p *properties, ps *problems) {
	for _, k := range slices.Sorted(maps.Keys(p.meta)) {
		if k != optionsKey && strings.EqualFold(k, optionsKey) {
			ps.errorf(p.line(k), "unknown property %s: write %s", k, optionsKey)
		}
	}
	o := p.options
	unknown := slices.DeleteFunc(slices.Collect(maps.Keys(o.meta)), func(k string) bool {
		return slices.Contains(options, k)
	})
	slices.SortFunc(unknown, func(a, b string) int {
		return cmp.Or(o.line(a)-o.line(b), strings.Compare(a, b))
	})
	for _, k := range unknown {
		ps.errorf(o.line(k), "unknown property %s", o.name(k))
	}
}

// Defaults for invalid properties prevent spurious unresolved-link warnings.

func newNote(contentPath, source string, fm frontMatter, p *properties, ps *problems) *Note {
	n := &Note{
		Path:       contentPath,
		Meta:       p.meta,
		Template:   DefaultTemplate,
		Source:     source,
		BodyLine:   fm.bodyLine,
		bodyOffset: fm.bodyOffset,
	}
	// File names are URL segments, so they cannot supply titles.
	if s, ok := str(p, ps, "title"); ok && strings.TrimSpace(s) != "" {
		n.Title = s
	} else if v := p.meta["title"]; v == nil || ok {
		ps.errorf(max(p.line("title"), 1), "title is required")
	}
	n.Description, _ = str(p, ps, "description")
	n.Tags, n.TagsWritten = tags(p, ps)
	checkOptions(p, ps)
	n.Unlisted = boolean(p.options, ps, "unlisted")
	n.DownloadAll = boolean(p.options, ps, "download-all")
	if s, ok := str(p.options, ps, "template"); ok {
		n.Template = s
	}
	n.Date = date(p, ps, "date")
	n.Updated = date(p, ps, "updated")
	// Templates could print the secret, which is not for publication.
	if _, ok := p.options.meta[secretKey]; ok {
		o := maps.Clone(p.options.meta)
		delete(o, secretKey)
		n.Meta[optionsKey] = o
	}
	return n
}
