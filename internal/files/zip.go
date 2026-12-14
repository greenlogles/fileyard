package files

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"path"
	"strings"
	"time"

	"github.com/greenlogles/fileyard/internal/storage"
)

// alreadyCompressed are formats where deflate costs CPU and saves nothing.
// Storing them uncompressed makes a photo or video archive dramatically faster
// to produce with no meaningful size difference.
var alreadyCompressed = map[string]bool{
	"jpg": true, "jpeg": true, "png": true, "gif": true, "webp": true,
	"avif": true, "heic": true, "heif": true,
	"mp4": true, "m4v": true, "mkv": true, "webm": true, "mov": true, "avi": true,
	"mp3": true, "m4a": true, "aac": true, "ogg": true, "opus": true, "flac": true,
	"zip": true, "gz": true, "bz2": true, "xz": true, "7z": true, "rar": true,
	"pdf": true, "docx": true, "xlsx": true, "pptx": true, "epub": true,
}

// StreamZip writes the given paths as a zip to w, generating it on the fly.
//
// Nothing is staged on disk, so downloading a 200 GB folder needs no free space
// and starts immediately. The cost, accepted: the size cannot be
// known in advance, so no Content-Length is sent and the browser shows no
// progress bar.
//
// A failure partway through cannot be reported -- headers and body bytes are
// already sent. The error is returned for logging, and the client sees a
// truncated archive, which every zip tool detects as corrupt.
func (s *Service) StreamZip(ctx context.Context, w io.Writer, spaceID string, paths []string) error {
	backend, err := s.spaces.Backend(ctx, spaceID)
	if err != nil {
		return err
	}
	return s.StreamZipFrom(ctx, w, backend, paths)
}

// StreamZipFrom is StreamZip over a given tree, such as a snapshot view.
// Paths must already be authorized against the live space.
func (s *Service) StreamZipFrom(ctx context.Context, w io.Writer, backend storage.Backend, paths []string) error {
	zw := zip.NewWriter(w)
	defer zw.Close()

	// When one folder is selected, its own name becomes the archive root so
	// unzipping does not scatter files into the current directory.
	var stripPrefix string
	if len(paths) == 1 {
		if fi, err := backend.Stat(ctx, paths[0]); err == nil && fi.IsDir {
			stripPrefix = path.Dir(paths[0])
			if stripPrefix == "." {
				stripPrefix = ""
			}
		}
	}

	seen := map[string]bool{}
	for _, p := range paths {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		fi, err := backend.Stat(ctx, p)
		if err != nil {
			// Skip what cannot be read rather than aborting: one unreadable
			// file should not cost the user the other 199 they asked for.
			continue
		}
		if fi.IsDir {
			err = backend.Walk(ctx, p, func(child storage.FileInfo) error {
				if child.IsDir || !child.IsRegular() {
					return nil
				}
				return s.addToZip(ctx, zw, backend, child, stripPrefix, seen)
			})
			if err != nil {
				return fmt.Errorf("walk %q: %w", p, err)
			}
			continue
		}
		if !fi.IsRegular() {
			continue
		}
		if err := s.addToZip(ctx, zw, backend, fi, path.Dir(p), seen); err != nil {
			return err
		}
	}
	return zw.Close()
}

func (s *Service) addToZip(ctx context.Context, zw *zip.Writer, backend storage.Backend,
	fi storage.FileInfo, stripPrefix string, seen map[string]bool) error {

	name := fi.Path
	if stripPrefix != "" && stripPrefix != "." {
		name = strings.TrimPrefix(name, stripPrefix+"/")
	}
	name = sanitizeZipName(name)

	// Two selections can resolve to the same archive path; a duplicate entry
	// makes some tools extract only one and others error.
	if seen[name] {
		ext := path.Ext(name)
		base := strings.TrimSuffix(name, ext)
		for i := 2; ; i++ {
			candidate := fmt.Sprintf("%s (%d)%s", base, i, ext)
			if !seen[candidate] {
				name = candidate
				break
			}
		}
	}
	seen[name] = true

	method := zip.Deflate
	ext := strings.ToLower(strings.TrimPrefix(path.Ext(fi.Name), "."))
	if alreadyCompressed[ext] {
		method = zip.Store
	}

	header := &zip.FileHeader{
		Name:     name,
		Method:   method,
		Modified: fi.ModTime,
	}
	header.SetMode(0o644)
	// Zip64 is required past 4 GB. archive/zip selects it automatically when the
	// size is unknown at header time, which is the case for a streamed write.

	entry, err := zw.CreateHeader(header)
	if err != nil {
		return fmt.Errorf("zip header for %q: %w", name, err)
	}

	rc, err := backend.Open(ctx, fi.Path, 0, -1)
	if err != nil {
		return nil // unreadable mid-stream; skip rather than corrupt the archive
	}
	defer rc.Close()

	if _, err := io.Copy(entry, rc); err != nil {
		return fmt.Errorf("stream %q into zip: %w", name, err)
	}
	return nil
}

// sanitizeZipName strips anything that would make an extractor write outside the
// destination directory. Zip-slip is an extractor bug, but emitting archives
// that trigger it is still wrong.
func sanitizeZipName(name string) string {
	name = strings.ReplaceAll(name, `\`, "/")
	parts := strings.Split(name, "/")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			continue
		}
		out = append(out, p)
	}
	if len(out) == 0 {
		return "file"
	}
	return strings.Join(out, "/")
}

// ZipFilename suggests a download name for a selection.
func ZipFilename(spaceName string, paths []string) string {
	return fmt.Sprintf("%s-%s.zip", zipBase(spaceName, paths), time.Now().Format("2006-01-02"))
}

// SnapshotZipFilename names an archive taken from a snapshot after the
// snapshot, so that it is not mistaken for today's files.
func SnapshotZipFilename(spaceName, snapshotName string, paths []string) string {
	return fmt.Sprintf("%s-%s.zip", zipBase(spaceName, paths), safeZipName(snapshotName))
}

func zipBase(spaceName string, paths []string) string {
	base := spaceName
	if len(paths) == 1 {
		if n := path.Base(paths[0]); n != "." && n != "/" && n != "" {
			base = strings.TrimSuffix(n, path.Ext(n))
		}
	}
	base = safeZipName(base)
	if base == "" {
		base = "download"
	}
	return base
}

func safeZipName(s string) string {
	return strings.Map(func(r rune) rune {
		if strings.ContainsRune(`/\:*?"<>|`, r) {
			return '-'
		}
		return r
	}, s)
}
