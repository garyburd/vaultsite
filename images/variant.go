package images

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"image"
	"image/jpeg"
	"os"
	"runtime"
	"sync"

	"golang.org/x/image/draw"

	"github.com/garyburd/vaultsite/diag"
	"github.com/garyburd/vaultsite/resource"
)

// mediaURL returns an original image's URL. hash must be valid SHA-256 hex.
func mediaURL(hash, suffix string) string {
	var sum [sha256.Size]byte
	hex.Decode(sum[:], []byte(hash))
	return resource.MediaURL(sum, suffix)
}

// variantURL includes the width and recipe version so recipe changes get new URLs.
func variantURL(hash string, width, quality int) string {
	return mediaURL(hash, fmt.Sprintf("-%de%dq%d.jpg", width, encoderVersion, quality))
}

// ladder lists the variant widths. The 2/3 width step limits excess pixels
// to 2.25 times the requested count. Above 3000 pixels, variants save
// little over the original.
var ladder = []int{3000, 2000, 1333, 889, 593, 395}

// variantWidths returns ladder widths at most 80% of width.
func variantWidths(width int) []int {
	// Variants closer to the original's size would save little.
	var out []int
	for _, w := range ladder {
		if 5*w <= 4*width {
			out = append(out, w)
		}
	}
	return out
}

func scaledHeight(width, height, variantWidth int) int {
	h := max((2*int64(height)*int64(variantWidth)+int64(width))/(2*int64(width)), 1)
	return int(h)
}

// limit bounds the images decoded at once. A 40-megapixel decoded image
// uses about 160 MB. Preview and batch generation share this process-wide
// limit.
var limit = make(chan struct{}, max(1, runtime.GOMAXPROCS(0)/2))

// decode decodes data, the original.
func (m *Media) decode(data []byte) (image.Image, error) {
	img, format, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%s: decoding: %v", m.Source, err)
	}
	if format == "jpeg" {
		// Bake orientation into pixels because variants have no metadata.
		img = orient(img, jpegOrientation(data))
	}
	return img, nil
}

// encode resizes from the original so variants are independent. Bump
// encoderVersion when changing codecs, options, resizing, or orientation.
// Floating-point results can vary by architecture; URLs identify recipes,
// not exact bytes.
func (m *Media) encode(src image.Image) ([]byte, error) {
	// JPEG sources are opaque, so variants need no alpha channel.
	dst := image.NewRGBA(image.Rect(0, 0, m.Width, m.height))
	draw.CatmullRom.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Src, nil)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: m.quality}); err != nil {
		return nil, fmt.Errorf("%s: encoding: %v", m.Source, err)
	}
	return buf.Bytes(), nil
}

// generate generates a variant from the file as it is now and reports whether
// the file matches Sum.
func (m *Media) generate() (data []byte, current bool, err error) {
	limit <- struct{}{}
	defer func() { <-limit }()
	original, err := os.ReadFile(m.File)
	if err != nil {
		return nil, false, fmt.Errorf("%s: %v", m.Source, diag.StripPath(err))
	}
	img, err := m.decode(original)
	if err != nil {
		return nil, false, err
	}
	data, err = m.encode(img)
	return data, sha256.Sum256(original) == m.Sum, err
}

// orient returns img with an EXIF orientation applied.
func orient(img image.Image, orientation int) image.Image {
	if orientation < 2 || orientation > 8 {
		return img
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	src := image.NewNRGBA(image.Rect(0, 0, w, h))
	draw.Draw(src, src.Bounds(), img, b.Min, draw.Src)

	dw, dh := w, h
	if orientation >= 5 {
		dw, dh = h, w
	}
	dst := image.NewNRGBA(image.Rect(0, 0, dw, dh))
	for y := range h {
		for x := range w {
			var dx, dy int
			switch orientation {
			case 2: // mirrored horizontally
				dx, dy = w-1-x, y
			case 3: // rotated 180°
				dx, dy = w-1-x, h-1-y
			case 4: // mirrored vertically
				dx, dy = x, h-1-y
			case 5: // transposed
				dx, dy = y, x
			case 6: // to be rotated 90° clockwise
				dx, dy = h-1-y, x
			case 7: // transversed
				dx, dy = h-1-y, w-1-x
			case 8: // to be rotated 90° counterclockwise
				dx, dy = y, w-1-x
			}
			copy(dst.Pix[dst.PixOffset(dx, dy):][:4], src.Pix[src.PixOffset(x, y):][:4])
		}
	}
	return dst
}

// GenerateBatch generates variants for publication and calls emit for each one
// as it is completed. Calls to emit are serialized; output order is
// unspecified. An original that does not match its Sum is an error.
// Cancellation or the first error stops the batch and is returned.
func GenerateBatch(ctx context.Context, variants []*Media, emit func(m *Media, data []byte) error) error {
	// Decode each original once and retain only one encoded variant at a time
	// to keep memory use independent of the number of widths.
	groups := map[string][]*Media{}
	var order []string
	for _, m := range variants {
		if _, seen := groups[m.File]; !seen {
			order = append(order, m.File)
		}
		groups[m.File] = append(groups[m.File], m)
	}

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var wg sync.WaitGroup
	var emitMu sync.Mutex
start:
	for _, file := range order {
		group := groups[file]
		// Acquire before spawning to bound goroutines as well as decoded images.
		select {
		case limit <- struct{}{}:
		case <-ctx.Done():
			break start
		}
		if ctx.Err() != nil {
			// Both cases were ready and select took the slot.
			<-limit
			break
		}
		wg.Go(func() {
			defer func() { <-limit }()
			if ctx.Err() != nil {
				return
			}
			original, err := group[0].ReadOriginal()
			if err != nil {
				cancel(err)
				return
			}
			img, err := group[0].decode(original)
			if err != nil {
				cancel(err)
				return
			}
			for _, m := range group {
				if ctx.Err() != nil {
					return
				}
				data, err := m.encode(img)
				if err == nil {
					emitMu.Lock()
					if ctx.Err() == nil {
						err = emit(m, data)
					}
					emitMu.Unlock()
				}
				if err != nil {
					cancel(err)
					return
				}
			}
		})
	}
	wg.Wait()
	return context.Cause(ctx)
}
