package thumb

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func testLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func makeImage(t *testing.T, w, h int, format string) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{uint8(x % 256), uint8(y % 256), 128, 255})
		}
	}
	var buf bytes.Buffer
	var err error
	if format == "png" {
		err = png.Encode(&buf, img)
	} else {
		err = jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90})
	}
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// sourceFrom serves ranges out of a byte slice, the way a storage backend
// serves them out of a file.
func sourceFrom(b []byte) Source {
	return func(offset, length int64) (io.ReadCloser, error) {
		if offset < 0 || offset > int64(len(b)) {
			return nil, io.EOF
		}
		rest := b[offset:]
		if length >= 0 && length < int64(len(rest)) {
			rest = rest[:length]
		}
		return io.NopCloser(bytes.NewReader(rest)), nil
	}
}

func TestGenerateThumbnail(t *testing.T) {
	ctx := context.Background()
	g := NewGenerator(2, 100<<20, testLogger())
	cache := filepath.Join(t.TempDir(), "ab", "thumb.jpg")

	src := makeImage(t, 1200, 800, "jpeg")
	rc, err := g.Get(ctx, cache, SizeSmall, int64(len(src)), sourceFrom(src))
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	defer rc.Close()

	out, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) == 0 {
		t.Fatal("thumbnail is empty")
	}

	// The output must be a JPEG: there is no pure-Go WebP encoder, so JPEG is
	// the only format available without cgo.
	cfg, format, err := image.DecodeConfig(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("thumbnail is not a decodable image: %v", err)
	}
	if format != "jpeg" {
		t.Errorf("thumbnail format = %q, want jpeg", format)
	}
	if cfg.Width != int(SizeSmall) {
		t.Errorf("thumbnail width = %d, want %d on the long edge", cfg.Width, int(SizeSmall))
	}
	if cfg.Height != 213 { // 800 * 320 / 1200
		t.Errorf("thumbnail height = %d, aspect ratio not preserved", cfg.Height)
	}

	if _, err := os.Stat(cache); err != nil {
		t.Errorf("thumbnail was not cached: %v", err)
	}
}

func TestSecondCallHitsCache(t *testing.T) {
	ctx := context.Background()
	g := NewGenerator(2, 100<<20, testLogger())
	cache := filepath.Join(t.TempDir(), "t.jpg")
	src := makeImage(t, 400, 400, "png")

	rc, err := g.Get(ctx, cache, SizeSmall, int64(len(src)), sourceFrom(src))
	if err != nil {
		t.Fatal(err)
	}
	rc.Close()

	// If this touched the source it would panic; a cache hit must not.
	rc2, err := g.Get(ctx, cache, SizeSmall, 0, func(offset, length int64) (io.ReadCloser, error) {
		t.Error("source was opened again despite a cached thumbnail")
		return nil, errors.New("should not be called")
	})
	if err != nil {
		t.Fatal(err)
	}
	rc2.Close()
}

// A 30000x30000 PNG is a ~3.6 GB allocation. The header must be inspected and
// the image rejected before any pixels are decoded.
func TestOversizedImageIsRejectedBeforeDecoding(t *testing.T) {
	ctx := context.Background()
	g := NewGenerator(1, 1_000_000, testLogger()) // 1 megapixel ceiling
	cache := filepath.Join(t.TempDir(), "t.jpg")

	src := makeImage(t, 2000, 2000, "png") // 4 megapixels
	_, err := g.Get(ctx, cache, SizeSmall, int64(len(src)), sourceFrom(src))
	if !errors.Is(err, ErrTooLarge) {
		t.Errorf("oversized image gave %v, want ErrTooLarge", err)
	}
	if _, err := os.Stat(cache); err == nil {
		t.Error("a rejected image still produced a cache file")
	}
}

func TestUnsupportedFormatIsRejected(t *testing.T) {
	ctx := context.Background()
	g := NewGenerator(1, 100<<20, testLogger())
	cache := filepath.Join(t.TempDir(), "t.jpg")

	// Not an image at all, and a truncated JPEG header.
	for _, junk := range [][]byte{
		[]byte("this is not an image"),
		{0xFF, 0xD8, 0xFF, 0xE0, 0x00},
		{},
	} {
		if _, err := g.Get(ctx, cache, SizeSmall, int64(len(junk)), sourceFrom(junk)); err == nil {
			t.Errorf("junk input of %d bytes was accepted as an image", len(junk))
		}
	}
}

func TestResizeNeverUpscales(t *testing.T) {
	small := image.NewRGBA(image.Rect(0, 0, 100, 50))
	got := Resize(small, 320)
	if got.Bounds().Dx() != 100 || got.Bounds().Dy() != 50 {
		t.Errorf("Resize upscaled a small image to %v; enlarging wastes bytes and looks worse",
			got.Bounds())
	}
}

func TestResizePreservesAspectRatio(t *testing.T) {
	tests := []struct {
		w, h, max    int
		wantW, wantH int
	}{
		{1200, 800, 320, 320, 213},
		{800, 1200, 320, 213, 320},
		{1000, 1000, 320, 320, 320},
		{4000, 3000, 960, 960, 720},
	}
	for _, tt := range tests {
		src := image.NewRGBA(image.Rect(0, 0, tt.w, tt.h))
		got := Resize(src, tt.max)
		if got.Bounds().Dx() != tt.wantW || got.Bounds().Dy() != tt.wantH {
			t.Errorf("Resize(%dx%d, %d) = %dx%d, want %dx%d",
				tt.w, tt.h, tt.max, got.Bounds().Dx(), got.Bounds().Dy(), tt.wantW, tt.wantH)
		}
	}
}

// Ten grid tiles requesting one image must decode it once, not ten times.
func TestConcurrentRequestsCollapse(t *testing.T) {
	ctx := context.Background()
	g := NewGenerator(4, 100<<20, testLogger())
	cache := filepath.Join(t.TempDir(), "t.jpg")
	src := makeImage(t, 800, 600, "jpeg")

	var (
		mu    sync.Mutex
		opens int
		wg    sync.WaitGroup
	)
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rc, err := g.Get(ctx, cache, SizeSmall, int64(len(src)), func(offset, length int64) (io.ReadCloser, error) {
				mu.Lock()
				opens++
				mu.Unlock()
				return io.NopCloser(bytes.NewReader(src)), nil
			})
			if err != nil {
				t.Errorf("concurrent Get: %v", err)
				return
			}
			rc.Close()
		}()
	}
	wg.Wait()

	// Some racing is unavoidable before the cache file lands, but ten decodes
	// of one image would defeat the point of the pool bound.
	if opens > 3 {
		t.Errorf("source was decoded %d times for 10 concurrent requests", opens)
	}
	if opens == 0 {
		t.Error("source was never opened")
	}
}

func TestCachePathIsStableAndFannedOut(t *testing.T) {
	root := "/data/spaces/alice"
	a := CachePath(root, "photos/a.jpg", "abc123", SizeSmall)
	b := CachePath(root, "photos/a.jpg", "abc123", SizeSmall)
	if a != b {
		t.Error("CachePath is not deterministic")
	}
	if CachePath(root, "photos/a.jpg", "abc123", SizeLarge) == a {
		t.Error("different sizes share a cache path")
	}
	if CachePath(root, "photos/a.jpg", "def456", SizeSmall) == a {
		t.Error("different etags share a cache path")
	}
	// An etag is size+mtime, so two different files can carry the same one.
	if CachePath(root, "private/b.jpg", "abc123", SizeSmall) == a {
		t.Error("different files with the same etag share a cache path")
	}
	// Fanned out so one directory does not accumulate 100k entries.
	name := filepath.Base(a)
	if dir := filepath.Base(filepath.Dir(a)); dir != name[:2] {
		t.Errorf("cache path %q is not fanned out by key prefix", a)
	}
}

func TestInvalidSizeRejected(t *testing.T) {
	ctx := context.Background()
	g := NewGenerator(1, 100<<20, testLogger())
	src := makeImage(t, 100, 100, "jpeg")
	if _, err := g.Get(ctx, filepath.Join(t.TempDir(), "t.jpg"), Size(9999), int64(len(src)), sourceFrom(src)); err == nil {
		t.Error("an arbitrary size was accepted; only the two cached sizes are valid")
	}
}

func TestGetRootedDoesNotReadAThumbnailCacheSymlinkOutsideTheSpace(t *testing.T) {
	spaceRoot := t.TempDir()
	if err := os.Mkdir(filepath.Join(spaceRoot, ".yf"), 0o750); err != nil {
		t.Fatal(err)
	}
	cachePath := CachePath(".yf", "a.jpg", "abc123", SizeSmall)
	fanout, name := filepath.Base(filepath.Dir(cachePath)), filepath.Base(cachePath)
	outside := t.TempDir()
	if err := os.Mkdir(filepath.Join(outside, fanout), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, fanout, name), []byte("host secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(spaceRoot, ".yf", "thumbs")); err != nil {
		t.Skipf("symlinks unsupported here: %v", err)
	}

	root, err := os.OpenRoot(spaceRoot)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	openedSource := false
	g := NewGenerator(1, 100<<20, testLogger())
	rc, err := g.GetRooted(context.Background(), root,
		cachePath, SizeSmall, 0,
		func(int64, int64) (io.ReadCloser, error) {
			openedSource = true
			return nil, errors.New("source unavailable")
		})
	if rc != nil {
		rc.Close()
		t.Fatal("rooted thumbnail cache returned a file through an escaping symlink")
	}
	if err == nil || !openedSource {
		t.Fatalf("GetRooted error = %v, source opened = %v; cache symlink was trusted", err, openedSource)
	}
}
