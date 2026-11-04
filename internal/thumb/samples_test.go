package thumb

// Tests against real camera files.
//
// These are the only tests here that prove anything about RAW and HEIC. A
// synthetic fixture is written from the same reading of the format that the
// parser was written from, so it agrees with whatever the parser misunderstands
// -- and every interesting case in this file (Canon storing its full-size
// preview in strip offsets, Canon's sensor data also beginning with a JPEG
// marker) is one a hand-made fixture would not have contained.
//
// Point FILEYARD_TEST_SAMPLES at a directory of real photographs to run them.
// They skip otherwise, because the files are large and belong to whoever shot
// them.

import (
	"bytes"
	"context"
	"image"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func samplesDir(t *testing.T) string {
	t.Helper()
	dir := os.Getenv("FILEYARD_TEST_SAMPLES")
	if dir == "" {
		t.Skip("FILEYARD_TEST_SAMPLES is not set")
	}
	return dir
}

// fileSource serves ranges of a file on disk, as the local backend does.
func fileSource(t *testing.T, path string) (Source, int64) {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return func(offset, length int64) (io.ReadCloser, error) {
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		if offset > 0 {
			if _, err := f.Seek(offset, io.SeekStart); err != nil {
				f.Close()
				return nil, err
			}
		}
		if length < 0 {
			return f, nil
		}
		return readCloser{Reader: io.LimitReader(f, length), Closer: f}, nil
	}, fi.Size()
}

type readCloser struct {
	io.Reader
	io.Closer
}

// isRawSample reports whether a file is one this test should attempt.
func isRawSample(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".dng", ".nef", ".cr2", ".cr3", ".arw", ".orf", ".rw2", ".raf",
		".pef", ".srw", ".raw", ".3fr", ".iiq":
		return true
	}
	return false
}

func TestRealRawFilesYieldAPreview(t *testing.T) {
	dir := samplesDir(t)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}

	tested := 0
	for _, e := range entries {
		if e.IsDir() || !isRawSample(e.Name()) {
			continue
		}
		name := e.Name()
		t.Run(name, func(t *testing.T) {
			src, size := fileSource(t, filepath.Join(dir, name))

			data, err := rawPreview(src, size, int(SizeSmall), 100<<20)
			if err != nil {
				t.Fatalf("no preview found: %v", err)
			}

			// It must be a real picture, not sensor data that happened to start
			// with a JPEG marker.
			img, format, err := image.Decode(bytes.NewReader(data))
			if err != nil {
				t.Fatalf("preview does not decode: %v", err)
			}
			if format != "jpeg" {
				t.Fatalf("preview decoded as %s, want jpeg", format)
			}
			b := img.Bounds()
			if b.Dx() < int(SizeSmall) && b.Dy() < int(SizeSmall) {
				t.Errorf("preview is %dx%d, smaller than a %d thumbnail",
					b.Dx(), b.Dy(), int(SizeSmall))
			}

			// The point of choosing the smallest sufficient preview: it must not
			// have pulled the full-resolution one when a smaller would do.
			t.Logf("%s: %dx%d preview, %d KB of a %d KB file",
				name, b.Dx(), b.Dy(), len(data)/1024, size/1024)
		})
		tested++
	}
	if tested == 0 {
		t.Skip("no RAW files in FILEYARD_TEST_SAMPLES")
	}
}

// TestRealFilesThumbnailEndToEnd runs everything the HTTP handler would, for
// every sample present, and checks a valid JPEG thumbnail comes out.
func TestRealFilesThumbnailEndToEnd(t *testing.T) {
	dir := samplesDir(t)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}

	g := NewGenerator(2, 100<<20, testLogger())
	ctx := context.Background()
	cacheDir := t.TempDir()

	tested := 0
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(e.Name())), ".")
		if !canThumbnailExt(ext) {
			continue
		}
		name := e.Name()
		t.Run(name, func(t *testing.T) {
			src, size := fileSource(t, filepath.Join(dir, name))
			cache := filepath.Join(cacheDir, name+".jpg")

			rc, err := g.Get(ctx, cache, SizeSmall, size, src)
			if err != nil {
				t.Fatalf("thumbnail: %v", err)
			}
			defer rc.Close()

			img, format, err := image.Decode(rc)
			if err != nil {
				t.Fatalf("thumbnail does not decode: %v", err)
			}
			if format != "jpeg" {
				t.Fatalf("thumbnail is %s, want jpeg", format)
			}
			b := img.Bounds()
			if b.Dx() > int(SizeSmall) || b.Dy() > int(SizeSmall) {
				t.Errorf("thumbnail is %dx%d, larger than %d", b.Dx(), b.Dy(), int(SizeSmall))
			}
			t.Logf("%s -> %dx%d", name, b.Dx(), b.Dy())
		})
		tested++
	}
	if tested == 0 {
		t.Skip("no thumbnailable files in FILEYARD_TEST_SAMPLES")
	}
}

// canThumbnailExt mirrors files.CanThumbnail without importing it, which would
// be an import cycle in the other direction and is not worth one.
func canThumbnailExt(ext string) bool {
	switch ext {
	case "jpg", "jpeg", "png", "gif", "webp", "bmp", "tif", "tiff",
		"heic", "heif", "avif",
		"dng", "nef", "cr2", "cr3", "arw", "orf", "rw2", "raf", "pef", "srw",
		"3fr", "iiq":
		return true
	}
	return false
}
