// Package images publishes images at content-addressed URLs with lazy
// JPEG variants. A metadata cache avoids reading unchanged images during builds.
package images

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path"
	"strings"

	"github.com/garyburd/vaultsite/diag"
	"github.com/garyburd/vaultsite/resource"
	"github.com/garyburd/vaultsite/site"
)

// EncoderVersion identifies the image-generation recipe in variant URLs.
const EncoderVersion = 2

// File describes an image source and its cache identity.
type File struct {
	// Key is the cache key, such as a content path.
	Key string
	// Name is the path used in diagnostics and resources; empty uses Key.
	Name string
	// Source is the file on disk.
	Source  string
	Size    int64
	ModTime int64 // Unix nanoseconds, from os.Stat
}

// Image is a published image.
type Image struct {
	// URL is the content-addressed URL of the original.
	URL string
	// Width and Height are display dimensions, or zero when unknown.
	Width, Height int
	// Variants lists responsive widths, widest first; only sized JPEGs have variants.
	Variants []Variant
}

// Variant is one responsive variant of an image.
type Variant struct {
	URL   string
	Width int
}

// Srcset returns the original and variant URLs with width descriptors,
// or "" if there are no variants.
func (im *Image) Srcset() string {
	if len(im.Variants) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s %dw", im.URL, im.Width)
	for _, v := range im.Variants {
		fmt.Fprintf(&b, ", %s %dw", v.URL, v.Width)
	}
	return b.String()
}

// entry caches image metadata, never bytes.
type entry struct {
	Size  int64 `json:"size"`
	Mtime int64 `json:"mtime"`
	// Hash is the SHA-256 of the file in hex.
	Hash   string `json:"hash"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	// Profile caches the ICC description so color warnings repeat on warm builds.
	Profile string `json:"profile,omitempty"`
}

func measure(data []byte, size, mtime int64, svg bool) *entry {
	sum := sha256.Sum256(data)
	e := &entry{Size: size, Mtime: mtime, Hash: hex.EncodeToString(sum[:])}
	if svg {
		e.Width, e.Height = svgSize(data)
	} else {
		e.Width, e.Height = rasterSize(data)
		e.Profile = iccDescription(iccProfile(data))
	}
	return e
}

// wellFormed reports whether cached metadata is safe for URLs and resize recipes.
func (e *entry) wellFormed() bool {
	if len(e.Hash) != sha256.Size*2 {
		return false
	}
	for _, c := range []byte(e.Hash) {
		// Hashes are compared as lowercase text when opening the source.
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f') {
			return false
		}
	}
	return e.Width >= 0 && e.Height >= 0 && (e.Width == 0) == (e.Height == 0)
}

// Bump cacheVersion when entry semantics change to invalidate old metadata.
const cacheVersion = 3

type cacheFile struct {
	Version int               `json:"version"`
	Images  map[string]*entry `json:"images"`
}

// Publisher registers image resources and generates variants. Call Image and
// SaveCache sequentially. Once registration is complete, Describe and
// GenerateBatch may run concurrently.
type Publisher struct {
	cachePath string
	quality   int
	m         *resource.Map
	rep       *diag.Reporter

	cache map[string]*entry
	dirty bool
	// images avoids processing repeated references within a build.
	images map[string]*Image
	// variants maps a variant's URL to its recipe.
	variants map[string]*recipe
}

// NewPublisher returns a publisher for m, using cachePath for metadata.
// It reports problems to rep. quality must be 1 to 100. The cache directory
// need not exist. Missing, unreadable, or outdated caches are ignored.
func NewPublisher(cachePath string, quality int, m *resource.Map, rep *diag.Reporter) *Publisher {
	p := &Publisher{
		cachePath: cachePath,
		quality:   quality,
		m:         m,
		rep:       rep,
		cache:     map[string]*entry{},
		images:    map[string]*Image{},
		variants:  map[string]*recipe{},
	}
	if data, err := os.ReadFile(cachePath); err == nil {
		var cf cacheFile
		if json.Unmarshal(data, &cf) == nil && cf.Version == cacheVersion && cf.Images != nil {
			p.cache = cf.Images
		}
	}
	return p
}

// JPEG variants would lose other formats' transparency or animation.
// TODO: decide how to handle animation before supporting more formats.

func hasVariants(extension string) bool {
	switch extension {
	case ".jpg", ".jpeg":
		return true
	}
	return false
}

func ext(p string) string {
	return strings.ToLower(path.Ext(p))
}

// Image registers f's original and lazy variants. A valid cache entry with
// matching size and mtime avoids reading f.Source. Read failures return an
// error; decode warnings and registration errors go to the publisher's reporter.
func (p *Publisher) Image(f File) (*Image, error) {
	if im, ok := p.images[f.Key]; ok {
		return im, nil
	}
	name := f.Name
	if name == "" {
		name = f.Key
	}
	pos := diag.Pos{Path: name}
	e := p.cache[f.Key]
	extension := ext(f.Key)
	svg := extension == ".svg"

	if e == nil || e.Size != f.Size || e.Mtime != f.ModTime || !e.wellFormed() {
		data, err := os.ReadFile(f.Source)
		if err != nil {
			return nil, err
		}
		e = measure(data, f.Size, f.ModTime, svg)
		p.cache[f.Key] = e
		p.dirty = true
	}

	source, size := f.Source, f.Size

	// Diagnose cached metadata too, so cold and warm builds report the same warnings.
	if !svg && e.Width == 0 {
		p.rep.Warnf(pos, "image cannot be decoded; it is published as it is, without sizes or variants")
	}
	if e.Profile != "" && !strings.Contains(e.Profile, "sRGB") {
		// Variants omit profiles and are interpreted as sRGB; no color conversion is done.
		p.rep.Warnf(pos, "color profile %q is not sRGB", e.Profile)
	}

	im := &Image{URL: assetURL(e.Hash, extension), Width: e.Width, Height: e.Height}
	err := p.m.Share(im.URL, name, resource.ContentType(extension, nil), resource.File{Path: source, Size: size})
	if err != nil {
		p.rep.Errorf(pos, "%v", err)
	}

	if e.Width > 0 && hasVariants(extension) {
		for _, w := range variantWidths(e.Width) {
			u := variantURL(e.Hash, w, p.quality)
			r := &recipe{
				url:     u,
				name:    name,
				source:  source,
				width:   w,
				height:  scaledHeight(e.Width, e.Height, w),
				quality: p.quality,
			}
			p.variants[u] = r
			err := p.m.Share(u, name, "image/jpeg", resource.Lazy{Generate: r.generate})
			if err != nil {
				p.rep.Errorf(pos, "%v", err)
			}
			im.Variants = append(im.Variants, Variant{URL: u, Width: w})
		}
	}
	p.images[f.Key] = im
	return im, nil
}

// SaveCache saves changed metadata atomically. It drops unused entries only
// when present returns false. Call it once after image registration, even
// if the build failed.
func (p *Publisher) SaveCache(present func(key string) bool) error {
	before := len(p.cache)
	maps.DeleteFunc(p.cache, func(key string, _ *entry) bool {
		_, used := p.images[key]
		return !used && !present(key)
	})
	if len(p.cache) != before {
		p.dirty = true
	}
	if !p.dirty {
		return nil
	}
	data, err := json.MarshalIndent(cacheFile{Version: cacheVersion, Images: p.cache}, "", "\t")
	if err != nil {
		return err
	}
	if err := site.WriteStateFile(p.cachePath, append(data, '\n')); err != nil {
		return err
	}
	p.dirty = false
	return nil
}
