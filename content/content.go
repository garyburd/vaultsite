// Package content indexes a site's content directory: its files, their
// URLs, and note front matter, without parsing note bodies.
//
// A content path is a slash-separated path relative to the content
// directory, such as articles/azt.md. Every name in it uses only ASCII
// letters, digits, "-", "_", and ".", so that links and URLs need no
// percent-encoding.
//
// A mount is a symbolic link to a directory at the top of the content
// directory, such as photos -> /Volumes/G/web-photos. Scan does not walk a
// mount, but Lookup finds the files in it.
package content

import (
	"io/fs"
	"iter"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bmatcuk/doublestar/v4"

	"github.com/garyburd/vaultsite/diag"
	"github.com/garyburd/vaultsite/site"
	"github.com/garyburd/vaultsite/urlpath"
)

// Name returns the path that diagnostics give for the file at content path
// p: its path relative to the site root.
func Name(p string) string {
	return site.ContentDir + "/" + p
}

// Options controls a scan.
type Options struct {
	// Root is the content directory, with symlinks resolved.
	Root string
	// Exclude lists doublestar patterns of content paths to skip.
	Exclude []string
	// Drafts includes draft notes.
	Drafts bool
	// SecretKey is the site's secret key. It is required if a note has a
	// secret.
	SecretKey string
}

// Status describes a path's presence in an Index.
type Status int

const (
	// Missing includes drafts when Options.Drafts is false.
	Missing Status = iota
	// Found means the file is in the index or in a mount.
	Found
	// Excluded identifies paths matching an exclude pattern.
	Excluded
	// MissingFromMount means the path is in a mount, but the file is not
	// there, or the mount's target is missing.
	MissingFromMount
)

// File is one file of the content directory or of a mount.
type File struct {
	// Path is the content path.
	Path string
	// URL is the canonical URL the file is, or would be, published at.
	URL string
	// Protection lists the protected prefixes of URL.
	Protection Protection
	// Source is the file on disk.
	Source  string
	Size    int64
	ModTime time.Time
	// Note is nil unless the file is a published note.
	Note *Note
}

// Index is the result of a scan.
type Index struct {
	opts  Options
	files map[string]*File
	notes []*Note
	// mounts holds the names of the mounts.
	mounts map[string]bool
	// dirs holds the content paths of the directories scanned.
	dirs map[string]bool
	// secrets holds secrets by the content path of the note that sets them.
	secrets map[string]*Secret

	mu sync.Mutex
	// mounted caches the files found in mounts, by content path, and nil
	// for those found missing.
	mounted map[string]*File
}

// Notes returns published notes in directory traversal order, with siblings
// sorted by name. The returned slice must not be modified.
func (x *Index) Notes() []*Note {
	return x.notes
}

// Files returns every file Scan indexed, including notes, in content-path
// order. Files in mounts are not included.
func (x *Index) Files() iter.Seq[*File] {
	return func(yield func(*File) bool) {
		for _, p := range slices.Sorted(maps.Keys(x.files)) {
			if !yield(x.files[p]) {
				return
			}
		}
	}
}

// Lookup matches a content path exactly, without case folding, basename
// search, or extension guessing. A path into a mount is checked on disk.
func (x *Index) Lookup(contentPath string) (*File, Status) {
	if f, ok := x.files[contentPath]; ok {
		return f, Found
	}
	if x.excluded(contentPath) {
		return nil, Excluded
	}
	if mount, rest, ok := strings.Cut(contentPath, "/"); ok && x.mounts[mount] {
		if f := x.mountFile(contentPath, rest); f != nil {
			return f, Found
		}
		return nil, MissingFromMount
	}
	return nil, Missing
}

// IsMount reports whether name is a mount at the top of the content
// directory.
func (x *Index) IsMount(name string) bool {
	return x.mounts[name]
}

// mountFile returns the regular file at contentPath in a mount, or nil.
// rest is contentPath after the mount's name.
func (x *Index) mountFile(contentPath, rest string) *File {
	x.mu.Lock()
	defer x.mu.Unlock()
	if f, ok := x.mounted[contentPath]; ok {
		return f
	}
	var f *File
	segs := strings.Split(rest, "/")
	if !slices.ContainsFunc(segs, func(s string) bool { return !validName(s) }) {
		source := filepath.Join(x.opts.Root, filepath.FromSlash(contentPath))
		if info, err := os.Stat(source); err == nil && info.Mode().IsRegular() {
			f = &File{
				Path:    contentPath,
				URL:     urlpath.Encode("/" + contentPath),
				Source:  source,
				Size:    info.Size(),
				ModTime: info.ModTime(),
			}
		}
	}
	if x.mounted == nil {
		x.mounted = make(map[string]*File)
	}
	x.mounted[contentPath] = f
	return f
}

// Excluding a directory skips its entire subtree.

func (x *Index) excluded(contentPath string) bool {
	for i := 0; i <= len(contentPath); i++ {
		if i < len(contentPath) && contentPath[i] != '/' {
			continue
		}
		prefix := contentPath[:i]
		matches := func(pattern string) bool {
			ok, _ := doublestar.Match(pattern, prefix)
			return ok
		}
		if slices.ContainsFunc(x.opts.Exclude, matches) {
			return true
		}
	}
	return false
}

// validName reports whether name may appear in a content path.
func validName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

// Scan indexes files and note metadata, reporting individual failures to rep.
// It returns an error only if the content directory cannot be walked.
func Scan(opts Options, rep *diag.Reporter) (*Index, error) {
	x := &Index{
		opts:    opts,
		files:   make(map[string]*File),
		mounts:  make(map[string]bool),
		dirs:    make(map[string]bool),
		secrets: make(map[string]*Secret),
	}
	if _, err := os.Stat(opts.Root); err != nil {
		return nil, err
	}

	err := filepath.WalkDir(opts.Root, func(p string, d fs.DirEntry, err error) error {
		if p == opts.Root {
			return err
		}
		rel, relErr := filepath.Rel(opts.Root, p)
		if relErr != nil {
			return relErr
		}
		rel = filepath.ToSlash(rel)
		pos := diag.Pos{Path: Name(rel)}

		if err != nil {
			rep.Error(pos, err)
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if x.excluded(rel) {
			if d.IsDir() {
				return fs.SkipDir
			}
			if d.Name() == IndexName {
				data, err := os.ReadFile(p)
				if err != nil {
					rep.Error(pos, err)
					return nil
				}
				x.scanUnpublishedIndex(rel, data, rep)
			}
			return nil
		}
		if !validName(d.Name()) {
			rep.Errorf(pos, "name %q has characters other than ASCII letters, digits, \"-\", \"_\", and \".\"", d.Name())
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			x.dirs[rel] = true
			return nil
		}

		top := !strings.Contains(rel, "/")
		info, err := os.Stat(p)
		if err != nil {
			if top && d.Type()&fs.ModeSymlink != 0 {
				// A mount whose target is missing, such as an archive on an
				// unplugged drive. Links into it fail.
				x.mounts[rel] = true
				return nil
			}
			rep.Error(pos, err)
			return nil
		}
		if info.IsDir() {
			// Follow file symlinks only; directory links can introduce cycles.
			if top {
				x.mounts[rel] = true
			} else {
				rep.Warnf(pos, "symbolic link to a directory skipped; only a link at the top of %s/ is a mount", site.ContentDir)
			}
			return nil
		}
		if !info.Mode().IsRegular() {
			return nil
		}

		// protect sets the URL, which can depend on files not yet scanned.
		f := &File{
			Path:    rel,
			Source:  p,
			Size:    info.Size(),
			ModTime: info.ModTime(),
		}
		if path.Ext(rel) == ".md" {
			n := x.scanNote(rel, p, pos, rep)
			if n == nil {
				return nil
			}
			f.Note = n
			x.notes = append(x.notes, n)
		}
		x.files[rel] = f
		return nil
	})
	if err != nil {
		return nil, err
	}
	x.protect(rep)
	return x, nil
}

// scanNote returns nil for unpublished or unreadable notes.
func (x *Index) scanNote(contentPath, source string, pos diag.Pos, rep *diag.Reporter) *Note {
	at := func(line int) diag.Pos { return diag.Pos{Path: pos.Path, Line: line} }

	data, err := os.ReadFile(source)
	if err != nil {
		rep.Error(pos, err)
		return nil
	}
	fm, err := splitFrontMatter(data)
	if err != nil {
		rep.Errorf(at(1), "%v", err)
		return nil
	}
	props, errs := decodeProperties(fm.yaml)
	if props == nil {
		for _, e := range errs {
			rep.Errorf(at(e.line), "%s", e.msg)
		}
		return nil
	}

	var ps problems
	draft := isDraft(props, &ps)
	if draft && !x.opts.Drafts {
		// Omitted drafts need only valid delimiters, a YAML mapping, a boolean
		// draft property, a valid secret, and known option names. Other metadata
		// need not be ready to publish.
		x.checkUnpublished(contentPath, props, &ps)
		ps.report(pos.Path, rep)
		return nil
	}
	ps.errs = append(ps.errs, errs...)
	x.addSecret(contentPath, props, &ps)
	n := newNote(contentPath, source, fm, props, &ps)
	n.Draft = draft
	ps.report(pos.Path, rep)
	return n
}
