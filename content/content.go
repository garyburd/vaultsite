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
	"crypto/sha256"
	"errors"
	"io/fs"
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
	// Root is the content directory. It may be a symbolic link.
	Root string
	// Exclude lists doublestar patterns of content paths to skip.
	Exclude []string
	// Drafts includes draft notes.
	Drafts bool
	// SecretKey is the site's secret key. It is required if a note has a
	// secret.
	SecretKey string
}

// SiteOptions returns the options for the content of the site that cfg
// describes, without drafts.
func SiteOptions(cfg *site.Config) Options {
	return Options{Root: cfg.ContentRoot(), Exclude: cfg.Exclude, SecretKey: cfg.SecretKey}
}

// Status describes a path's presence in an Index.
type Status int

const (
	// Missing means no file is published at the path, such as for an
	// omitted draft.
	Missing Status = iota
	// Found means the file is in the index or in a mount.
	Found
	// Excluded identifies paths matching an exclude pattern.
	Excluded
	// MissingFromMount means the path is in a mount, but the file is not
	// there.
	MissingFromMount
	// MountMissing means the path is in a mount whose target is missing, such
	// as an archive on an unplugged drive.
	MountMissing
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
	// mountNames caches the names in the directories of mounts, by content
	// path.
	mountNames map[string]map[string]bool
}

// Notes returns published notes in directory traversal order, with siblings
// sorted by name. The returned slice must not be modified.
func (x *Index) Notes() []*Note {
	return x.notes
}

// Lookup finds the file at a content path, which must match exactly. A path
// into a mount is checked on disk. A file in a mount never has a Note.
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
		if _, err := os.Stat(filepath.Join(x.opts.Root, mount)); err != nil {
			return nil, MountMissing
		}
		return nil, MissingFromMount
	}
	return nil, Missing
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
	if x.inMount(contentPath, rest) {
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

// inMount reports whether every name in rest is valid and spelled as it is on
// disk. A case-insensitive file system would open other spellings too. The
// caller must hold x.mu.
func (x *Index) inMount(contentPath, rest string) bool {
	dir := strings.TrimSuffix(contentPath, "/"+rest)
	for name := range strings.SplitSeq(rest, "/") {
		if !validName(name) || !x.namesIn(dir)[name] {
			return false
		}
		dir += "/" + name
	}
	return true
}

// namesIn returns the names in dir, a directory of a mount, or none if it
// cannot be read. The caller must hold x.mu.
func (x *Index) namesIn(dir string) map[string]bool {
	if names, ok := x.mountNames[dir]; ok {
		return names
	}
	names := make(map[string]bool)
	entries, _ := os.ReadDir(filepath.Join(x.opts.Root, filepath.FromSlash(dir)))
	for _, e := range entries {
		names[e.Name()] = true
	}
	if x.mountNames == nil {
		x.mountNames = make(map[string]map[string]bool)
	}
	x.mountNames[dir] = names
	return names
}

// excluded reports whether an exclude pattern matches contentPath or one of
// its directories: excluding a directory skips its entire subtree.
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
	// WalkDir does not follow a symbolic link at its root.
	root, err := filepath.EvalSymlinks(opts.Root)
	if err != nil {
		return nil, err
	}
	opts.Root = root
	x := &Index{
		opts:    opts,
		files:   make(map[string]*File),
		mounts:  make(map[string]bool),
		dirs:    make(map[string]bool),
		secrets: make(map[string]*Secret),
	}

	err = filepath.WalkDir(opts.Root, func(p string, d fs.DirEntry, err error) error {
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
				// An unreadable index may hold the directory's secret.
				if info, err := os.Stat(p); err != nil {
					rep.Error(pos, err)
				} else if info.Mode().IsRegular() {
					x.scanUnpublishedIndex(rel, p, rep)
				}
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
			if top && d.Type()&fs.ModeSymlink != 0 && errors.Is(err, fs.ErrNotExist) && path.Ext(rel) != ".md" {
				// A mount whose target is missing, such as an archive on an
				// unplugged drive. Links into it fail. A missing note is an
				// error, since deploying would delete its page.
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
				x.checkMountIndex(rel, p, rep)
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
			f.Note = x.scanNote(f, rep)
			if f.Note == nil {
				return nil
			}
			x.notes = append(x.notes, f.Note)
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
func (x *Index) scanNote(f *File, rep *diag.Reporter) *Note {
	ps := &problems{rep: rep, name: Name(f.Path)}

	fm, props := readProperties(f.Source, ps)
	if props == nil {
		return nil
	}
	draft := boolean(props.options, ps, "draft")
	if draft && !x.opts.Drafts {
		// Omitted drafts need only valid delimiters, a YAML mapping, a boolean
		// draft property, a valid secret, and known option names. Other metadata
		// need not be ready to publish.
		x.checkUnpublished(f.Path, props, ps)
		return nil
	}
	x.addSecret(f.Path, props, ps)
	n := newNote(f, fm, props, ps)
	n.Draft = draft
	return n
}

// readProperties reads the front matter of the file source. It returns nil
// properties after a problem that leaves none to use.
func readProperties(source string, ps *problems) (frontMatter, *properties) {
	data, err := os.ReadFile(source)
	if err != nil {
		ps.errorf(0, "%v", diag.StripPath(err))
		return frontMatter{}, nil
	}
	fm, err := splitFrontMatter(data)
	if err != nil {
		ps.errorf(1, "%v", err)
		return frontMatter{}, nil
	}
	fm.sum = sha256.Sum256(data)
	return fm, decodeProperties(fm.yaml, ps)
}
