package tmpl

import (
	"errors"
	"fmt"
	"html/template"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/bmatcuk/doublestar/v4"

	"github.com/garyburd/vaultsite/content"
	"github.com/garyburd/vaultsite/markdown"
	"github.com/garyburd/vaultsite/urlpath"
)

// Context supplies note or generated-output data to a presentation template.
type Context struct {
	Site *Site
	// URL is the URL of the output being rendered.
	URL string
	// Content is rendered note HTML, or empty for generated outputs.
	Content template.HTML
	// TOC contains the note's headings; nil for generated outputs.
	TOC []*markdown.Heading
	// Page is the note being rendered, or nil for a generated output.
	Page *Page
	// Data is the value given to publish.Render, or nil for a note.
	Data any
}

// Site is the site-wide data templates can read.
type Site struct {
	BaseURL string
	Params  map[string]any
}

// Page exposes note metadata and paths.
// Methods use field syntax in templates, such as {{.Page.Title}}.
// Returned metadata and slices must not be modified.
type Page struct {
	// Wrapping Note prevents new content fields from becoming template API.
	note *content.Note
}

// Path returns the note's content path.
func (p *Page) Path() string { return p.note.Path }

// URL returns the URL the note is published at.
func (p *Page) URL() string { return p.note.URL }

// Title returns the note's title.
func (p *Page) Title() string { return p.note.Title }

// Description returns the note's description, or "".
func (p *Page) Description() string { return p.note.Description }

// Tags returns lowercase tags and their ancestors.
func (p *Page) Tags() []string { return p.note.Tags }

// Unlisted reports whether default listings omit the note.
func (p *Page) Unlisted() bool { return p.note.Unlisted }

// Secret reports whether the note's URL is protected, by its own secret or a
// directory's.
func (p *Page) Secret() bool { return len(p.note.Protection) > 0 }

// Draft reports whether the note is a draft included for preview.
func (p *Page) Draft() bool { return p.note.Draft }

// Date returns the publication time, or zero if absent.
func (p *Page) Date() time.Time { return p.note.Date }

// Updated returns the modification time, or zero if absent.
func (p *Page) Updated() time.Time { return p.note.Updated }

// Meta returns the note's whole front matter, without its secret.
func (p *Page) Meta() map[string]any { return p.note.Meta }

// String returns the content path.
func (p *Page) String() string { return p.note.Path }

// Field returns raw front matter for plain names and computed values for
// pages namespace names. Missing fields and absent dates return ok false.
func (p *Page) Field(name string) (any, bool) {
	b, ok := strings.CutPrefix(name, builtinPrefix)
	if !ok {
		v, ok := p.note.Meta[name]
		return v, ok
	}
	n := p.note
	switch b {
	case "path":
		return n.Path, true
	case "url":
		return n.URL, true
	case "title":
		return n.Title, true
	case "description":
		return n.Description, true
	case "date":
		return n.Date, !n.Date.IsZero()
	case "updated":
		return n.Updated, !n.Updated.IsZero()
	case "tags":
		return n.Tags, true
	case "unlisted":
		return n.Unlisted, true
	}
	return nil, false
}

// TagGroup is a tag with the pages that carry it.
type TagGroup struct {
	// Tag is the tag, lowercased.
	Tag   string
	Pages []*Page
	// Children contains immediate descendants, populated only by pages.TagTree.
	Children []*TagGroup
}

type pages struct {
	index  *content.Index
	byNote map[*content.Note]*Page
	// all, public, and listed use content-path order. public omits protected
	// pages, and listed also omits unlisted ones.
	all, public, listed []*Page
	byURL               map[string]*Page
	// tagNames maps a tag to its spelling as first written on a public page.
	tagNames map[string]string
}

func newPages(index *content.Index) *pages {
	ps := &pages{
		index:    index,
		byNote:   make(map[*content.Note]*Page),
		byURL:    make(map[string]*Page),
		tagNames: make(map[string]string),
	}
	for _, n := range index.Notes() {
		p := &Page{note: n}
		ps.byNote[n] = p
		ps.byURL[n.URL] = p
		ps.all = append(ps.all, p)
	}
	slices.SortFunc(ps.all, func(a, b *Page) int { return strings.Compare(a.note.Path, b.note.Path) })
	for _, p := range ps.all {
		if p.Secret() {
			continue
		}
		ps.public = append(ps.public, p)
		if !p.note.Unlisted {
			ps.listed = append(ps.listed, p)
		}
		for _, w := range p.note.TagsWritten {
			for i := 0; i <= len(w); i++ {
				if i == len(w) || w[i] == '/' {
					if k := strings.ToLower(w[:i]); ps.tagNames[k] == "" {
						ps.tagNames[k] = w[:i]
					}
				}
			}
		}
	}
	return ps
}

// All returns a new slice of listed pages in content-path order, without
// protected ones.
func (ps *pages) All() []*Page {
	return slices.Clone(ps.listed)
}

// IncludeUnlisted returns a new slice of published pages in content-path
// order, without protected ones.
func (ps *pages) IncludeUnlisted() []*Page {
	return slices.Clone(ps.public)
}

// VisibleFrom returns the pages of All and the listed protected pages
// visible from url, in content-path order.
func (ps *pages) VisibleFrom(url string) ([]*Page, error) {
	err := urlpath.CheckURL(url)
	if err == nil {
		url, err = urlpath.Canonical(url)
	}
	if err != nil {
		return nil, fmt.Errorf("pages.VisibleFrom: invalid URL %q: %v", url, err)
	}
	out := []*Page{}
	for _, p := range ps.all {
		if !p.note.Unlisted && p.note.Protection.VisibleFrom(url) {
			out = append(out, p)
		}
	}
	return out, nil
}

// Get returns the published note with the given content path or, when the
// argument starts with "/", the given URL. It returns nil if there is none.
func (ps *pages) Get(pathOrURL string) *Page {
	if strings.HasPrefix(pathOrURL, "/") {
		u, err := urlpath.Canonical(pathOrURL)
		if err != nil {
			return nil
		}
		return ps.byURL[u]
	}
	f, status := ps.index.Lookup(pathOrURL)
	if status != content.Found || f.Note == nil {
		return nil
	}
	return ps.byNote[f.Note]
}

// Glob returns the pages whose content paths match a doublestar pattern.
func (ps *pages) Glob(pattern string, list []*Page) ([]*Page, error) {
	if !doublestar.ValidatePattern(pattern) {
		return nil, fmt.Errorf("pages.Glob: pattern %q is malformed", pattern)
	}
	out := []*Page{}
	for _, p := range list {
		if ok, _ := doublestar.Match(pattern, p.note.Path); ok {
			out = append(out, p)
		}
	}
	return out, nil
}

// Below returns the pages of list in the directory of index, an index note,
// and in its subdirectories, without index itself. Any other page is an
// error.
func (ps *pages) Below(index *Page, list []*Page) ([]*Page, error) {
	switch {
	case index == nil:
		return nil, errors.New("pages.Below: the page is nil")
	case path.Base(index.note.Path) != content.IndexName:
		return nil, fmt.Errorf("pages.Below: %s is not an index note, named %s", index.note.Path, content.IndexName)
	}
	dir := strings.TrimSuffix(index.note.Path, content.IndexName)
	out := []*Page{}
	for _, p := range list {
		if p != index && strings.HasPrefix(p.note.Path, dir) {
			out = append(out, p)
		}
	}
	return out, nil
}

func hasTag(p *Page, tag string) bool {
	return slices.Contains(p.note.Tags, tag)
}

// WithTag selects pages with tag or its descendants, ignoring case.
func (ps *pages) WithTag(tag string, list []*Page) []*Page {
	tag = strings.ToLower(tag)
	out := []*Page{}
	for _, p := range list {
		if hasTag(p, tag) {
			out = append(out, p)
		}
	}
	return out
}

// TagGroups returns groups sorted by tag. Each group retains input page order
// and includes pages tagged with descendants.
func (ps *pages) TagGroups(list []*Page) []*TagGroup {
	byTag := make(map[string]*TagGroup)
	var groups []*TagGroup
	for _, p := range list {
		for _, t := range p.note.Tags {
			g := byTag[t]
			if g == nil {
				g = &TagGroup{Tag: t}
				byTag[t] = g
				groups = append(groups, g)
			}
			g.Pages = append(g.Pages, p)
		}
	}
	slices.SortFunc(groups, func(a, b *TagGroup) int { return strings.Compare(a.Tag, b.Tag) })
	return groups
}

// TagTree returns top-level tag groups with descendants in Children.
func (ps *pages) TagTree(list []*Page) []*TagGroup {
	groups := ps.TagGroups(list)
	byTag := make(map[string]*TagGroup, len(groups))
	for _, g := range groups {
		byTag[g.Tag] = g
	}
	var top []*TagGroup
	// The groups are sorted, so each parent's children arrive in order.
	for _, g := range groups {
		i := strings.LastIndexByte(g.Tag, '/')
		if i < 0 {
			top = append(top, g)
			continue
		}
		parent := byTag[g.Tag[:i]]
		parent.Children = append(parent.Children, g)
	}
	return top
}

// TagName returns the first published spelling in content-path order, including
// unlisted pages but not protected ones. Unknown tags return their lowercase spelling.
func (ps *pages) TagName(tag string) string {
	tag = strings.ToLower(tag)
	if n, ok := ps.tagNames[tag]; ok {
		return n
	}
	return tag
}

// Computed field names for collection queries, such as collections.Sort pages.Date.

func (*pages) Path() string        { return builtinPrefix + "path" }
func (*pages) URL() string         { return builtinPrefix + "url" }
func (*pages) Title() string       { return builtinPrefix + "title" }
func (*pages) Description() string { return builtinPrefix + "description" }
func (*pages) Date() string        { return builtinPrefix + "date" }
func (*pages) Updated() string     { return builtinPrefix + "updated" }
func (*pages) Tags() string        { return builtinPrefix + "tags" }
func (*pages) Unlisted() string    { return builtinPrefix + "unlisted" }
