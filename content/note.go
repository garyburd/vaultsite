package content

import (
	"cmp"
	"crypto/sha256"
	"errors"
	"fmt"
	"iter"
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
	// File is the note's file. Its Note is this note.
	*File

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
	// Draft can be true only when scanning with Options.Drafts.
	Draft bool
	// Meta is the whole front matter, untouched, without the secret.
	Meta map[string]any
	// Template is the template file name, DefaultTemplate when unset.
	Template string

	// BodyLine is the body's 1-based starting line in the source file.
	BodyLine   int
	bodyOffset int
	// sum is the hash of the scanned file.
	sum [sha256.Size]byte
}

// Body reads the note's body: the file after its front matter. It returns an
// error if the file changed since the scan.
func (n *Note) Body() ([]byte, error) {
	data, err := os.ReadFile(n.Source)
	if err != nil {
		return nil, err
	}
	if sha256.Sum256(data) != n.sum {
		// The scanned front matter may not apply: the note may now be a draft.
		return nil, errors.New("the note changed during the build; build again")
	}
	return data[n.bodyOffset:], nil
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

// problems reports the problems of one note.
type problems struct {
	rep *diag.Reporter
	// name is the note as diagnostics give it.
	name string
}

func (ps *problems) errorf(line int, format string, args ...any) {
	ps.rep.Errorf(diag.Pos{Path: ps.name, Line: line}, format, args...)
}

func (ps *problems) warnf(line int, format string, args ...any) {
	ps.rep.Warnf(diag.Pos{Path: ps.name, Line: line}, format, args...)
}

// str reads a string property, without coercion. Null means absent.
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

// TagAncestors returns the ancestors of tag from the top down, and then tag:
// for photos/alaska, photos and photos/alaska.
func TagAncestors(tag string) iter.Seq[string] {
	return func(yield func(string) bool) {
		for i := range len(tag) {
			if tag[i] == '/' && !yield(tag[:i]) {
				return
			}
		}
		yield(tag)
	}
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
		for t := range TagAncestors(strings.ToLower(s)) {
			if !seen[t] {
				seen[t] = true
				lower = append(lower, t)
			}
		}
	}
	return lower, written
}

// optionsKey is the property that holds the publishing options, nested so
// that they cannot clash with the author's own properties.
const optionsKey = "vaultsite"

var options = []string{"draft", "unlisted", "template", "secret"}

// checkOptions rejects unknown options and options set outside the
// vaultsite property, where they would be ignored.
func checkOptions(p *properties, ps *problems) {
	checkNames(p, ps)
	for _, name := range options {
		if _, ok := p.meta[name]; ok {
			ps.errorf(p.line(name), "%s is not supported: set %s under %s", name, name, optionsKey)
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

// newNote returns a note even when properties are invalid, with defaults in
// their place, so that links to it do not also warn as unresolved.
func newNote(f *File, fm frontMatter, p *properties, ps *problems) *Note {
	n := &Note{
		File:       f,
		Meta:       p.meta,
		Template:   DefaultTemplate,
		BodyLine:   fm.bodyLine,
		bodyOffset: fm.bodyOffset,
		sum:        fm.sum,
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
