package images

import (
	"crypto/sha256"
	"fmt"
	"io"
	"iter"
	"maps"
	"os"
	"slices"

	"github.com/garyburd/vaultsite/diag"
	"github.com/garyburd/vaultsite/resource"
	"github.com/garyburd/vaultsite/site"
)

// Media is a published file: an original image or a variant of one. Its URL
// identifies its content or the recipe that generates it.
type Media struct {
	// Path is the URL path, under resource.MediaPrefix.
	Path string
	// Source names the original in diagnostics.
	Source      string
	ContentType string
	// File is the original on disk.
	File string
	// Sum is the hash of the original when the build read it.
	Sum [sha256.Size]byte
	// Width is the width of a variant, or 0 for an original.
	Width int

	// height and quality complete a variant's recipe.
	height, quality int
}

// Key returns the output key.
func (m *Media) Key() string {
	return m.Path[1:] // Media URLs have no escapes.
}

// Open opens an original, or generates a variant, for preview. It reports
// whether the original matches Sum; if not, the result must not be cached
// under Path. The caller must close the returned reader.
func (m *Media) Open() (rc io.ReadSeekCloser, current bool, err error) {
	var data []byte
	if m.Width == 0 {
		data, err = os.ReadFile(m.File)
		if err != nil {
			return nil, false, fmt.Errorf("%s: %v", m.Source, diag.StripPath(err))
		}
		current = sha256.Sum256(data) == m.Sum
	} else {
		data, current, err = m.generate()
		if err != nil {
			return nil, false, err
		}
	}
	rc, err = resource.Bytes(data).Open()
	return rc, current, err
}

// ReadOriginal returns the bytes of the original, for publication. It returns
// an error if they do not match Sum, since the URL would name other content.
func (m *Media) ReadOriginal() ([]byte, error) {
	data, err := os.ReadFile(m.File)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", m.Source, diag.StripPath(err))
	}
	if sha256.Sum256(data) != m.Sum {
		// Cached metadata hides a change that keeps the size and mtime.
		return nil, fmt.Errorf("%s changed since the build read it; deploy again, after deleting %s/cache.json if this repeats", m.Source, site.StateDir)
	}
	return data, nil
}

// Map holds a site's media by URL path. Media is separate from other
// resources because variants are generated on demand, and because media can be
// served from another origin.
type Map map[string]*Media

// All returns the media in path order.
func (m Map) All() iter.Seq[*Media] {
	return func(yield func(*Media) bool) {
		for _, p := range slices.Sorted(maps.Keys(m)) {
			if !yield(m[p]) {
				return
			}
		}
	}
}

// add adds md unless its path is taken. Media at the same path is the same
// whatever its source, so the first source keeps it.
func (m Map) add(md *Media) {
	if m[md.Path] == nil {
		m[md.Path] = md
	}
}
