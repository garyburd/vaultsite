// Package resource defines site content and maps it to canonical URLs and output keys.
// Publish content with [Map.Reserve] followed by [Resource.Fill], or with
// [Map.AddAsset] at a content-addressed URL. Package images holds media.
package resource

import (
	"bytes"
	"io"
	"os"
	"time"
)

// Resource is a site's URL and content. Create it with [Map.Reserve] or
// [Map.AddAsset]. Treat its fields as read-only.
type Resource struct {
	// Path is the URL path; directory indexes end in "/".
	Path string
	// Key is the decoded output key.
	Key string
	// Source identifies the input file or template in diagnostics.
	Source string

	ContentType string
	// Content is nil until the resource is published.
	Content Content
}

// Open opens the content. The caller must close it.
func (r *Resource) Open() (io.ReadSeekCloser, error) {
	return r.Content.Open()
}

// Content is where a resource's bytes come from. It is [Bytes] or [File].
type Content interface {
	// Open returns content for reading. The caller must close the reader.
	// Seeking lets HTTP serving and request signing reread it.
	Open() (io.ReadSeekCloser, error)
}

type bytesReader struct{ *bytes.Reader }

func (bytesReader) Close() error { return nil }

// Bytes is content generated during the build.
type Bytes []byte

// Open returns a reader over the bytes.
func (b Bytes) Open() (io.ReadSeekCloser, error) {
	return bytesReader{bytes.NewReader(b)}, nil
}

// File reads content from disk on demand.
type File struct {
	Path    string
	Size    int64
	ModTime time.Time
}

// Open opens the file. The caller must close it.
func (f File) Open() (io.ReadSeekCloser, error) {
	return os.Open(f.Path)
}
