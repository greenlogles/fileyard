// Package thumb generates and caches image thumbnails.
//
// Every decision here follows from the measurements in SCOPE.md 3a:
//
//   - Decode dominates (~195 ms for 12 MP); scaling is ~2 ms. Do not
//     micro-optimize the scaler.
//   - Downscale in two steps -- ApproxBiLinear to ~2x target, then CatmullRom --
//     which is 20x faster than single-step CatmullRom at high reduction ratios
//     with near-identical output.
//   - Encode to JPEG. golang.org/x/image/webp is decode-only and there is no
//     pure-Go WebP encoder; cgo libwebp would break the static binary.
//   - Bound the worker pool. Peak allocation is 48-78 MB per PNG decode, so an
//     unbounded pool OOMs a small box.
package thumb

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"

	// Decoders registered for image.Decode. Pure Go, no cgo, so the binary stays
	// static. HEIC and camera RAW are absent deliberately.
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"

	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"

	xdraw "golang.org/x/image/draw"
)

var (
	ErrUnsupported = errors.New("thumbnails are not supported for this format")
	ErrTooLarge    = errors.New("image is too large to decode safely")
)

// Size is a thumbnail edge length. Two sizes cover the UI: a grid tile and a
// larger preview shown while the full image loads.
type Size int

const (
	SizeSmall Size = 320
	SizeLarge Size = 960
)

func (s Size) Valid() bool { return s == SizeSmall || s == SizeLarge }

// quality 82 balances artifacts against size; measured output is 25-40 KB at
// 320 px.
const jpegQuality = 82

type Generator struct {
	// sem bounds concurrent decodes. This is the memory guard, not a throughput
	// tuning knob.
	sem chan struct{}
	// maxPixels rejects an image before decoding it. A 30000x30000 PNG is a
	// ~3.6 GB allocation and a trivial memory-exhaustion DoS from any user who
	// can upload.
	maxPixels int
	log       *slog.Logger

	// inflight collapses concurrent requests for the same thumbnail, so ten
	// browser tiles requesting one image decode it once.
	inflight sync.Map
}

func NewGenerator(workers, maxPixels int, log *slog.Logger) *Generator {
	if workers < 1 {
		workers = 1
	}
	return &Generator{
		sem:       make(chan struct{}, workers),
		maxPixels: maxPixels,
		log:       log,
	}
}

// CachePath is where a thumbnail for a given etag and size lives inside the
// space sidecar. Keyed by etag so a modified file gets a new thumbnail without
// any explicit invalidation.
func CachePath(scratchDir, etag string, size Size) string {
	// Two-level fanout: a flat directory with 100k thumbnails is slow to list
	// and unpleasant on some filesystems.
	prefix := etag
	if len(prefix) > 2 {
		prefix = prefix[:2]
	}
	return filepath.Join(scratchDir, "thumbs", prefix,
		fmt.Sprintf("%s-%d.jpg", etag, int(size)))
}

// Get returns a cached thumbnail if present, generating it otherwise.
//
// The caller supplies a Source rather than a path so this package stays
// independent of the storage layer and is straightforward to test. fileSize is
// the source's length in bytes, or 0 when it is not known; only the RAW path
// uses it, to bound its structure walking.
func (g *Generator) Get(ctx context.Context, cachePath string, size Size,
	fileSize int64, openSource Source) (io.ReadCloser, error) {

	if !size.Valid() {
		return nil, fmt.Errorf("unsupported thumbnail size %d", int(size))
	}

	if f, err := os.Open(cachePath); err == nil {
		return f, nil
	}

	// Collapse duplicate concurrent work for the same thumbnail.
	type result struct {
		err error
	}
	ch := make(chan result, 1)
	actual, loaded := g.inflight.LoadOrStore(cachePath, ch)
	waitCh := actual.(chan result)

	if loaded {
		select {
		case r := <-waitCh:
			// Put it back for any other waiter, then read the finished file.
			waitCh <- r
			if r.err != nil {
				return nil, r.err
			}
			return os.Open(cachePath)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	err := g.generate(ctx, cachePath, size, fileSize, openSource)
	g.inflight.Delete(cachePath)
	waitCh <- result{err: err}
	if err != nil {
		return nil, err
	}
	return os.Open(cachePath)
}

func (g *Generator) generate(ctx context.Context, cachePath string, size Size,
	fileSize int64, openSource Source) error {

	select {
	case g.sem <- struct{}{}:
		defer func() { <-g.sem }()
	case <-ctx.Done():
		return ctx.Err()
	}

	img, err := g.decodeSource(size, fileSize, openSource)
	if err != nil {
		return err
	}

	thumbnail := Resize(img, int(size))

	if err := os.MkdirAll(filepath.Dir(cachePath), 0o750); err != nil {
		return fmt.Errorf("create thumbnail cache dir: %w", err)
	}
	// Write to a temp file and rename, so a concurrent reader never sees a
	// half-written JPEG.
	tmp, err := os.CreateTemp(filepath.Dir(cachePath), ".tmp-*")
	if err != nil {
		return fmt.Errorf("stage thumbnail: %w", err)
	}
	defer os.Remove(tmp.Name())

	if err := jpeg.Encode(tmp, thumbnail, &jpeg.Options{Quality: jpegQuality}); err != nil {
		tmp.Close()
		return fmt.Errorf("encode thumbnail: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close staged thumbnail: %w", err)
	}
	if err := os.Rename(tmp.Name(), cachePath); err != nil {
		return fmt.Errorf("publish thumbnail: %w", err)
	}
	return nil
}

// decodeSource produces the image to scale, taking the cheapest route the file
// allows.
//
// The embedded-preview route is tried first for every container that might have
// one, before any decoder is asked to read the file. That ordering is what
// makes RAW work at all -- there is no RAW decoder here -- and it is also the
// faster answer for a large TIFF that happens to carry a preview. When no
// preview can be proved, this falls through to the ordinary decode, so a plain
// TIFF is unaffected.
func (g *Generator) decodeSource(size Size, fileSize int64,
	openSource Source) (image.Image, error) {

	if data, err := rawPreview(openSource, fileSize, int(size), g.maxPixels); err == nil {
		img, decodeErr := jpeg.Decode(bytes.NewReader(data))
		if decodeErr == nil {
			return img, nil
		}
		// The header decoded and the body did not: a truncated or corrupt
		// preview. Fall through rather than fail -- the file may still be
		// something the ordinary decoders can read.
		g.log.Debug("embedded preview failed to decode; falling back",
			"error", decodeErr)
	} else if !errors.Is(err, errNoPreview) {
		// A read error against storage, not "this file has no preview".
		return nil, err
	}

	src, err := openSource(0, -1)
	if err != nil {
		return nil, fmt.Errorf("open source image: %w", err)
	}
	defer src.Close()
	return g.decode(src)
}

// decode reads the header first to reject an oversized image before allocating
// pixels for it.
func (g *Generator) decode(r io.Reader) (image.Image, error) {
	// DecodeConfig consumes only the header, so the reader must be rewound or
	// re-read for the full decode. Buffering the whole file is simpler than
	// requiring a seekable source and is bounded by the pixel check below only
	// after the fact -- so cap the buffer by reading the config from a tee.
	buf := &limitedBuffer{max: 512 << 20} // 512 MB hard ceiling on source bytes
	tee := io.TeeReader(r, buf)

	cfg, format, err := image.DecodeConfig(tee)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnsupported, err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return nil, fmt.Errorf("%w: image reports zero dimensions", ErrUnsupported)
	}
	if cfg.Width*cfg.Height > g.maxPixels {
		return nil, fmt.Errorf("%w: %dx%d exceeds %d pixels",
			ErrTooLarge, cfg.Width, cfg.Height, g.maxPixels)
	}

	// Read the rest into the buffer, then decode from the start.
	if _, err := io.Copy(io.Discard, tee); err != nil {
		return nil, fmt.Errorf("read image: %w", err)
	}
	img, _, err := image.Decode(buf.Reader())
	if err != nil {
		return nil, fmt.Errorf("%w: decoding %s: %v", ErrUnsupported, format, err)
	}
	return img, nil
}

// Resize scales an image to fit within max on its longest edge, preserving
// aspect ratio.
//
// Two-step downscale: ApproxBiLinear to roughly 2x the target, then CatmullRom
// for the final step. Measured at 11.5 ms versus 235 ms for single-step
// CatmullRom on a 12 MP source, with output quality that single-step
// ApproxBiLinear does not match at high reduction ratios (SCOPE.md 3a).
func Resize(src image.Image, max int) image.Image {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw <= 0 || sh <= 0 {
		return src
	}

	w, h := sw, sh
	if sw > sh {
		if sw > max {
			w, h = max, maxInt(1, sh*max/sw)
		}
	} else {
		if sh > max {
			w, h = maxInt(1, sw*max/sh), max
		}
	}
	// Never upscale: enlarging a small image wastes bytes and looks worse.
	if w >= sw && h >= sh {
		w, h = sw, sh
	}

	// Only worth two steps when the reduction is large; below ~3x, CatmullRom
	// alone is already fast.
	if sw/maxInt(w, 1) >= 3 || sh/maxInt(h, 1) >= 3 {
		midW, midH := w*2, h*2
		if midW < sw && midH < sh {
			mid := image.NewRGBA(image.Rect(0, 0, midW, midH))
			xdraw.ApproxBiLinear.Scale(mid, mid.Bounds(), src, b, xdraw.Src, nil)
			src, b = mid, mid.Bounds()
		}
	}

	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, b, xdraw.Src, nil)
	return dst
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
