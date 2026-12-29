package resource

import (
	"crypto/sha256"
	"encoding/base32"
	"fmt"
	"iter"
	"maps"
	"slices"
	"strings"

	"github.com/garyburd/vaultsite/urlpath"
)

// URL prefixes reserved for content-addressed resources. Assets may refer to
// other site files, so they must share the pages' origin. Media refers to
// nothing and can be served from any origin.
const (
	// AssetPrefix is for files that templates load, such as CSS.
	AssetPrefix = "/_assets/"
	// MediaPrefix is for images in content and their resized variants.
	MediaPrefix = "/_media/"
)

// ImmutableCacheControl is the Cache-Control header of a resource at a
// content-addressed URL.
const ImmutableCacheControl = "public, max-age=31536000, immutable"

// hashNameLen is the length of a hash name: 24 base32 characters hold a
// 120-bit digest prefix, which makes URL collisions negligible.
const hashNameLen = 24

// hashEncoding is lowercase base32, which is compact and safe on
// case-insensitive file systems.
var hashEncoding = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

// HashName returns the 120-bit prefix of a SHA-256 digest as 24 characters,
// lowercase letters and the digits 2 to 7.
func HashName(sum [sha256.Size]byte) string {
	// Truncate the encoded text, not the digest, so that every character
	// carries a full five bits.
	return hashEncoding.EncodeToString(sum[:])[:hashNameLen]
}

// MediaURL returns a URL under MediaPrefix for the SHA-256 digest sum.
// suffix completes the filename, for example ".jpg" or "-593e2q87.jpg".
func MediaURL(sum [sha256.Size]byte, suffix string) string {
	return hashURL(MediaPrefix, sum, suffix)
}

func hashURL(prefix string, sum [sha256.Size]byte, suffix string) string {
	name := HashName(sum)
	return prefix + name[:2] + "/" + name[2:] + suffix
}

// ReservedPrefix returns the prefix reserved for content-addressed resources
// that the URL path p is under, or "" if there is none.
func ReservedPrefix(p string) string {
	for _, prefix := range []string{AssetPrefix, MediaPrefix} {
		if strings.HasPrefix(p, prefix) {
			return prefix
		}
	}
	return ""
}

// Map owns the site's resources, except for media, and indexes them by output key. URLs that
// differ only in percent encoding, or that name a directory and its
// index.html, share a key. Reserve validates URLs and detects collisions.
// Concurrent reads are safe after all Reserve and Fill calls have finished.
type Map struct {
	// byKey includes unfilled reservations, which have nil Content.
	byKey map[string]*Resource
}

// NewMap returns an empty Map.
func NewMap() *Map {
	return &Map{byKey: make(map[string]*Resource)}
}

// Reserve claims url's output key for source and returns the map's resource
// for it, with Path, Key, and Source set. The caller publishes the resource
// with Fill; until then it is invisible to ByKey and All. A source may
// reserve its own unfilled key again. Invalid URLs, URLs under a reserved
// prefix, and keys that are filled or owned by another source return errors.
func (m *Map) Reserve(url, source string) (*Resource, error) {
	k, err := urlpath.Key(url)
	if err != nil {
		return nil, fmt.Errorf("URL %q: %v", url, err)
	}
	if prefix := ReservedPrefix("/" + k); prefix != "" {
		return nil, fmt.Errorf("%s: %s is reserved for content-addressed files; %s cannot be published there", url, prefix, source)
	}
	r := m.byKey[k]
	switch {
	case r == nil:
		r = &Resource{Path: url, Key: k, Source: source}
		m.byKey[k] = r
	case r.Content != nil || r.Source != source:
		if r.Path == url {
			return nil, fmt.Errorf("%s and %s both produce %s", r.Source, source, url)
		}
		return nil, fmt.Errorf("%s (%s) and %s (%s) both produce the output %q", r.Source, r.Path, source, url, k)
	}
	return r, nil
}

// Fill publishes a reserved resource with Bytes or File content. It rejects
// other content and repeated calls. A failed first Fill leaves the resource
// reserved and unpublished.
func (r *Resource) Fill(contentType string, content Content) error {
	if r.Content != nil {
		return fmt.Errorf("%s: resource from %s is already filled", r.Path, r.Source)
	}
	switch content.(type) {
	case Bytes, File:
	default:
		return fmt.Errorf("%s: resource from %s needs Bytes or File content, not %T", r.Path, r.Source, content)
	}
	r.ContentType, r.Content = contentType, content
	return nil
}

// AddAsset publishes data at a URL under AssetPrefix that identifies it, and
// returns the URL. suffix completes the filename, for example ".css". If the
// same data is already published, the first source keeps it.
func (m *Map) AddAsset(source, contentType, suffix string, data []byte) string {
	k := hashURL(AssetPrefix, sha256.Sum256(data), suffix)[1:]
	r := m.byKey[k]
	if r == nil {
		r = &Resource{Path: urlpath.Encode("/" + k), Key: k, Source: source, ContentType: contentType, Content: Bytes(data)}
		m.byKey[k] = r
	}
	return r.Path
}

// ByKey returns the resource with output key key, or nil.
// For example, "foo/index.html" finds a resource registered at /foo/.
func (m *Map) ByKey(key string) *Resource {
	if r := m.byKey[key]; r != nil && r.Content != nil {
		return r
	}
	return nil
}

// All returns the resources in output-key order.
func (m *Map) All() iter.Seq[*Resource] {
	return func(yield func(*Resource) bool) {
		for _, k := range slices.Sorted(maps.Keys(m.byKey)) {
			if r := m.byKey[k]; r.Content != nil && !yield(r) {
				return
			}
		}
	}
}
