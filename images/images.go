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
	"strings"
	"time"

	"github.com/garyburd/vaultsite/diag"
	"github.com/garyburd/vaultsite/resource"
	"github.com/garyburd/vaultsite/site"
)

// encoderVersion identifies the image-generation recipe in variant URLs.
const encoderVersion = 3

// File describes an image source and its cache identity.
type File struct {
	// Key is the cache key, such as a content path.
	Key string
	// Name is the path used in diagnostics and resources.
	Name string
	// Source is the file on disk.
	Source  string
	Size    int64
	ModTime time.Time
}

// Image is a published image.
type Image struct {
	// URL is the public URL of the original, under the publisher's media base.
	URL string
	// Width and Height are display dimensions, or zero when unknown.
	Width, Height int
	// Variants lists responsive widths, widest first; only sized JPEGs have variants.
	Variants []Variant
}

// Variant is one responsive variant of an image.
type Variant struct {
	URL   string // under the publisher's media base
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
	Size int64 `json:"size"`
	// Mtime is in Unix nanoseconds.
	Mtime int64 `json:"mtime"`
	// Hash is the SHA-256 of the file in hex.
	Hash   string `json:"hash"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	// Profile caches the ICC description so color warnings repeat on warm builds.
	Profile string `json:"profile,omitempty"`
}

func measure(data []byte, f File, svg bool) *entry {
	sum := sha256.Sum256(data)
	e := &entry{Size: f.Size, Mtime: f.ModTime.UnixNano(), Hash: hex.EncodeToString(sum[:])}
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
const cacheVersion = 4

type cacheFile struct {
	Version int               `json:"version"`
	Images  map[string]*entry `json:"images"`
}

// Publisher adds images and their variants to a Map. Call Image and
// SaveCache sequentially.
type Publisher struct {
	cachePath string
	quality   int
	mediaBase string
	m         Map
	rep       *diag.Reporter

	cache map[string]*entry
	dirty bool
	// images avoids processing repeated references within a build.
	images map[string]*Image
}

// NewPublisher returns a publisher for m, using cachePath for metadata.
// It reports problems to rep. quality must be 1 to 100. mediaBase replaces
// resource.MediaPrefix in public URLs and must end in "/"; media keeps its
// path under MediaPrefix. The cache directory need not exist. Missing,
// unreadable, or outdated caches are ignored.
func NewPublisher(cachePath string, quality int, mediaBase string, m Map, rep *diag.Reporter) *Publisher {
	p := &Publisher{
		cachePath: cachePath,
		quality:   quality,
		mediaBase: mediaBase,
		m:         m,
		rep:       rep,
		cache:     map[string]*entry{},
		images:    map[string]*Image{},
	}
	if data, err := os.ReadFile(cachePath); err == nil {
		var cf cacheFile
		if json.Unmarshal(data, &cf) == nil && cf.Version == cacheVersion && cf.Images != nil {
			p.cache = cf.Images
		}
	}
	return p
}

// publicURL returns the public URL of the media at path.
func (p *Publisher) publicURL(path string) string {
	return p.mediaBase + strings.TrimPrefix(path, resource.MediaPrefix)
}

// Supported reports whether a file with extension, in lowercase with its
// leading dot, is an image that a Publisher can publish.
func Supported(extension string) bool {
	switch extension {
	case ".jpg", ".jpeg", ".png", ".gif", ".svg":
		return true
	}
	return false
}

// hasVariants reports whether images with extension get JPEG variants,
// which would lose other formats' transparency or animation.
func hasVariants(extension string) bool {
	switch extension {
	case ".jpg", ".jpeg":
		return true
	}
	return false
}

// Image registers f's original and variants, which it does not generate. A valid cache entry with
// matching size and mtime avoids reading f.Source. Read failures return an
// error; decode warnings go to the publisher's reporter.
func (p *Publisher) Image(f File) (*Image, error) {
	if im, ok := p.images[f.Key]; ok {
		return im, nil
	}
	name := f.Name
	pos := diag.Pos{Path: name}
	e := p.cache[f.Key]
	extension := resource.Ext(f.Key)
	svg := extension == ".svg"

	if e == nil || e.Size != f.Size || e.Mtime != f.ModTime.UnixNano() || !e.wellFormed() {
		data, err := os.ReadFile(f.Source)
		if err != nil {
			return nil, err
		}
		e = measure(data, f, svg)
		p.cache[f.Key] = e
		p.dirty = true
	}

	// Diagnose cached metadata too, so cold and warm builds report the same warnings.
	if !svg && e.Width == 0 {
		p.rep.Warnf(pos, "image cannot be decoded; it is published as it is, without sizes or variants")
	}
	if e.Profile != "" && !strings.Contains(e.Profile, "sRGB") {
		// Variants omit profiles and are interpreted as sRGB; no color conversion is done.
		p.rep.Warnf(pos, "color profile %q is not sRGB", e.Profile)
	}

	var sum [sha256.Size]byte
	hex.Decode(sum[:], []byte(e.Hash)) // wellFormed or measure ensures valid hex.
	u := mediaURL(e.Hash, extension)
	im := &Image{URL: p.publicURL(u), Width: e.Width, Height: e.Height}
	p.m.add(&Media{Path: u, Source: name, ContentType: resource.TypeByExtension(extension), File: f.Source, Sum: sum})

	if e.Width > 0 && hasVariants(extension) {
		for _, w := range variantWidths(e.Width) {
			u := variantURL(e.Hash, w, p.quality)
			p.m.add(&Media{
				Path:        u,
				Source:      name,
				ContentType: "image/jpeg",
				File:        f.Source,
				Sum:         sum,
				Width:       w,
				height:      scaledHeight(e.Width, e.Height, w),
				quality:     p.quality,
			})
			im.Variants = append(im.Variants, Variant{URL: p.publicURL(u), Width: w})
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
