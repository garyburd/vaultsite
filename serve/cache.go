package serve

import (
	"bytes"
	"errors"
	"io"
	"os"
	"sync"
)

// Variant URLs identify their recipe, so a cached variant never goes stale,
// even across builds. The cache keeps every variant in one temporary file;
// the system's file cache keeps the ones in use in memory. Shared requests
// avoid duplicate decoding.

type variantCache struct {
	// file returns the cache file, creating it on first use.
	file func() (*os.File, error)

	mu    sync.Mutex
	end   int64
	items map[string]span
	calls map[string]*call
}

// span locates a variant in the cache file.
type span struct{ off, n int64 }

type call struct {
	done chan struct{}
	data []byte
	err  error
}

func newVariantCache() *variantCache {
	return &variantCache{
		file: sync.OnceValues(func() (*os.File, error) {
			f, err := os.CreateTemp("", "vaultsite-variants-*")
			if err != nil {
				return nil, err
			}
			// The open file stays usable, and the system deletes it when the
			// process exits, however it exits. Where an open file cannot be
			// removed, it stays in the temporary directory.
			os.Remove(f.Name())
			return f, nil
		}),
		items: make(map[string]span),
		calls: make(map[string]*call),
	}
}

// get returns the variant for url, calling generate the first time and
// joining concurrent calls to it. Errors reach all waiters but are not
// cached. If the cache file cannot be created or written, get serves the
// generated variant without caching it.
func (c *variantCache) get(url string, generate func() ([]byte, error)) (io.ReadSeeker, error) {
	c.mu.Lock()
	if s, ok := c.items[url]; ok {
		c.mu.Unlock()
		// An item exists only after the file was created.
		f, _ := c.file()
		return io.NewSectionReader(f, s.off, s.n), nil
	}
	if cl, ok := c.calls[url]; ok {
		c.mu.Unlock()
		<-cl.done
		return bytes.NewReader(cl.data), cl.err
	}
	cl := &call{done: make(chan struct{})}
	c.calls[url] = cl
	c.mu.Unlock()

	// Release waiters even if generate panics; net/http recovers the panic
	// in this goroutine, and the others would otherwise block forever.
	var s span
	stored := false
	defer func() {
		c.mu.Lock()
		delete(c.calls, url)
		if stored {
			c.items[url] = s
		}
		c.mu.Unlock()
		close(cl.done)
	}()
	cl.err = errors.New("variant generation panicked")
	cl.data, cl.err = generate()
	if cl.err != nil {
		return nil, cl.err
	}
	s, stored = c.store(cl.data)
	return bytes.NewReader(cl.data), nil
}

// store appends data to the cache file and returns its span, or false if
// the file cannot be created or written.
func (c *variantCache) store(data []byte) (span, bool) {
	f, err := c.file()
	if err != nil {
		return span{}, false
	}
	// Reserve the span, then write outside the lock so hits do not wait. A
	// failed write leaves an unused hole.
	c.mu.Lock()
	s := span{c.end, int64(len(data))}
	c.end += s.n
	c.mu.Unlock()
	if _, err := f.WriteAt(data, s.off); err != nil {
		return span{}, false
	}
	return s, true
}
