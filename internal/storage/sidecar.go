package storage

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/greenlogles/fileyard/internal/s3"
	"github.com/greenlogles/fileyard/internal/vfs"
)

// SidecarStore moves user data between the visible tree and the per-space
// sidecar (.yf), which is what the trash is.
//
// These are separate from the Backend methods because their paths are the
// application's own rather than a client's, and vfs.CleanPath deliberately
// refuses anything under .yf when it comes from a request. Routing trash
// through the normal path validation would mean weakening that check, so the
// operations that legitimately need the sidecar get their own door instead.
//
// sidecarRel is always relative to the sidecar root and slash-separated, e.g.
// "trash/<id>/report.pdf".
//
// This is not where thumbnails or upload staging live. Those are rebuildable
// caches and belong on local disk for every backend -- see LocalScratch --
// whereas trash is the user's data and must stay in the store that holds it,
// or deleting a large file would drag it across the network.
type SidecarStore interface {
	// SidecarMoveIn moves a visible path into the sidecar. This is a delete
	// from the user's point of view.
	SidecarMoveIn(ctx context.Context, userPath, sidecarRel string) error

	// SidecarMoveOut moves it back, restoring from the trash.
	SidecarMoveOut(ctx context.Context, sidecarRel, userPath string) error

	// SidecarList reports the immediate children of a sidecar directory.
	SidecarList(ctx context.Context, sidecarRel string) ([]FileInfo, error)

	// SidecarRemoveAll deletes a sidecar subtree permanently.
	SidecarRemoveAll(ctx context.Context, sidecarRel string) error
}

var (
	_ SidecarStore = (*Local)(nil)
	_ SidecarStore = (*S3)(nil)
)

// cleanSidecarRel validates an application-supplied sidecar path. It is far
// stricter than it needs to be for trusted input, on the theory that a trash id
// derived from user input one day should not become a traversal.
func cleanSidecarRel(rel string) (string, error) {
	rel = strings.Trim(strings.ReplaceAll(rel, "\\", "/"), "/")
	if rel == "" {
		return "", errors.New("sidecar path is empty")
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("unusable sidecar path %q", rel)
		}
	}
	return rel, nil
}

// ---- local ----------------------------------------------------------------

// LocalScratch is the local directory this backend may use for buffering and
// caches. For the local backend that is its own sidecar, so thumbnails and
// upload staging keep the exact paths they already had.
func (l *Local) LocalScratch() string {
	if l.scratch != "" {
		return l.scratch
	}
	return filepath.Join(l.root, vfs.SidecarDir)
}

func (l *Local) sidecarPath(rel string) (string, error) {
	clean, err := cleanSidecarRel(rel)
	if err != nil {
		return "", err
	}
	return filepath.Join(vfs.SidecarDir, filepath.FromSlash(clean)), nil
}

func (l *Local) SidecarMoveIn(ctx context.Context, userPath, sidecarRel string) error {
	if l.readOnly {
		return ErrReadOnly
	}
	clean, src, err := cleanRootPath(userPath)
	if err != nil {
		return err
	}
	if clean == "" {
		return fmt.Errorf("%w: cannot trash the space root", ErrIsDir)
	}
	dst, err := l.sidecarPath(sidecarRel)
	if err != nil {
		return err
	}
	root, err := l.OpenRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return fmt.Errorf("prepare sidecar for %q: %w", clean, mapRootError(err, clean))
	}
	if err := root.Rename(src, dst); err != nil {
		err = mapRootError(err, clean)
		if os.IsNotExist(err) {
			return fmt.Errorf("%w: %q", ErrNotFound, clean)
		}
		return fmt.Errorf("move %q into the sidecar: %w", clean, err)
	}
	return nil
}

func (l *Local) SidecarMoveOut(ctx context.Context, sidecarRel, userPath string) error {
	if l.readOnly {
		return ErrReadOnly
	}
	src, err := l.sidecarPath(sidecarRel)
	if err != nil {
		return err
	}
	clean, dst, err := cleanRootPath(userPath)
	if err != nil {
		return err
	}
	if clean == "" {
		return fmt.Errorf("%w: cannot restore over the space root", ErrIsDir)
	}
	root, err := l.OpenRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	if _, err := root.Lstat(dst); err == nil {
		return fmt.Errorf("%w: %q", ErrExists, clean)
	} else if !os.IsNotExist(err) {
		return mapRootError(err, clean)
	}
	if err := root.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return fmt.Errorf("create parent of %q: %w", clean, mapRootError(err, clean))
	}
	if err := root.Rename(src, dst); err != nil {
		err = mapRootError(err, clean)
		if os.IsNotExist(err) {
			return fmt.Errorf("%w: %q", ErrNotFound, sidecarRel)
		}
		return fmt.Errorf("restore %q: %w", clean, err)
	}
	return nil
}

func (l *Local) SidecarList(ctx context.Context, sidecarRel string) ([]FileInfo, error) {
	if l.readOnly {
		return nil, nil // nothing can ever have been put there
	}
	dir, err := l.sidecarPath(sidecarRel)
	if err != nil {
		return nil, err
	}
	root, err := l.OpenRoot()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.Open(dir)
	if err != nil {
		err = mapRootError(err, sidecarRel)
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%w: %q", ErrNotFound, sidecarRel)
		}
		return nil, fmt.Errorf("read sidecar %q: %w", sidecarRel, err)
	}
	entries, err := f.ReadDir(-1)
	f.Close()
	if err != nil {
		return nil, fmt.Errorf("read sidecar %q: %w", sidecarRel, err)
	}
	out := make([]FileInfo, 0, len(entries))
	for _, e := range entries {
		fi, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, FileInfo{
			Path: sidecarRel + "/" + e.Name(), Name: e.Name(),
			Size: fi.Size(), ModTime: fi.ModTime(), IsDir: fi.IsDir(), Mode: fi.Mode(),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (l *Local) SidecarRemoveAll(ctx context.Context, sidecarRel string) error {
	if l.readOnly {
		return ErrReadOnly
	}
	dir, err := l.sidecarPath(sidecarRel)
	if err != nil {
		return err
	}
	root, err := l.OpenRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.RemoveAll(dir); err != nil {
		return fmt.Errorf("remove sidecar %q: %w", sidecarRel, mapRootError(err, sidecarRel))
	}
	return nil
}

// ---- s3 -------------------------------------------------------------------

// LocalScratch for an object store is a directory on local disk: staging a
// write and caching a thumbnail both need a real file, and putting either in
// the bucket would mean paying network cost for data that is rebuildable.
func (s *S3) LocalScratch() string { return s.stage }

// sidecarKey maps a sidecar-relative path to an object key. The sidecar lives
// inside the space's prefix so one bucket can hold several spaces.
func (s *S3) sidecarKey(rel string) (string, error) {
	clean, err := cleanSidecarRel(rel)
	if err != nil {
		return "", err
	}
	return s.prefix + vfs.SidecarDir + "/" + clean, nil
}

// moveObjects copies every object under srcPrefix to dstPrefix and deletes the
// originals. Server-side, so no bytes travel through this process, but not
// atomic -- an interruption leaves objects in both places.
func (s *S3) moveObjects(ctx context.Context, srcPrefix, dstPrefix string, single bool) (int, error) {
	var keys []string
	if single {
		keys = []string{srcPrefix}
	} else {
		if err := s.client.List(ctx, srcPrefix, "", func(p s3.Page) error {
			for _, o := range p.Objects {
				keys = append(keys, o.Key)
			}
			return nil
		}); err != nil {
			return 0, err
		}
	}
	for _, k := range keys {
		dst := dstPrefix
		if !single {
			dst = dstPrefix + strings.TrimPrefix(k, srcPrefix)
		}
		if err := s.client.Copy(ctx, k, dst); err != nil {
			return 0, err
		}
	}
	for _, k := range keys {
		if err := s.client.Delete(ctx, k); err != nil {
			return 0, err
		}
	}
	return len(keys), nil
}

func (s *S3) SidecarMoveIn(ctx context.Context, userPath, sidecarRel string) error {
	srcKey, clean, err := s.key(userPath)
	if err != nil {
		return err
	}
	if clean == "" {
		return fmt.Errorf("%w: cannot trash the space root", ErrIsDir)
	}
	dstKey, err := s.sidecarKey(sidecarRel)
	if err != nil {
		return err
	}

	info, err := s.Stat(ctx, clean)
	if err != nil {
		return err
	}
	if info.IsDir {
		n, err := s.moveObjects(ctx, s.dirKey(clean), dstKey+"/", false)
		if err != nil {
			return fmt.Errorf("move %q into the sidecar: %w", clean, err)
		}
		if n == 0 {
			// An empty directory has only its marker, which Stat resolved via
			// the marker object; recreate it so a restore finds something.
			if err := s.client.Put(ctx, dstKey+"/", strings.NewReader(""), 0, ""); err != nil {
				return fmt.Errorf("move %q into the sidecar: %w", clean, err)
			}
		}
		return nil
	}
	if _, err := s.moveObjects(ctx, srcKey, dstKey, true); err != nil {
		if s3.IsNotFound(err) {
			return fmt.Errorf("%w: %q", ErrNotFound, clean)
		}
		return fmt.Errorf("move %q into the sidecar: %w", clean, err)
	}
	return nil
}

func (s *S3) SidecarMoveOut(ctx context.Context, sidecarRel, userPath string) error {
	srcKey, err := s.sidecarKey(sidecarRel)
	if err != nil {
		return err
	}
	dstKey, clean, err := s.key(userPath)
	if err != nil {
		return err
	}
	if clean == "" {
		return fmt.Errorf("%w: cannot restore over the space root", ErrIsDir)
	}
	if _, err := s.Stat(ctx, clean); err == nil {
		return fmt.Errorf("%w: %q", ErrExists, clean)
	}

	// A trashed file is one object; a trashed folder is many under a prefix.
	if _, err := s.client.Head(ctx, srcKey); err == nil {
		if _, err := s.moveObjects(ctx, srcKey, dstKey, true); err != nil {
			return fmt.Errorf("restore %q: %w", clean, err)
		}
		return nil
	}
	n, err := s.moveObjects(ctx, srcKey+"/", s.dirKey(clean), false)
	if err != nil {
		return fmt.Errorf("restore %q: %w", clean, err)
	}
	if n == 0 {
		return fmt.Errorf("%w: %q", ErrNotFound, sidecarRel)
	}
	return nil
}

func (s *S3) SidecarList(ctx context.Context, sidecarRel string) ([]FileInfo, error) {
	key, err := s.sidecarKey(sidecarRel)
	if err != nil {
		return nil, err
	}
	dir := key + "/"

	var out []FileInfo
	seen := map[string]bool{}
	err = s.client.List(ctx, dir, "/", func(page s3.Page) error {
		for _, o := range page.Objects {
			if o.Key == dir {
				continue
			}
			name := strings.TrimPrefix(o.Key, dir)
			if name == "" || strings.Contains(name, "/") || seen[name] {
				continue
			}
			seen[name] = true
			out = append(out, FileInfo{
				Path: sidecarRel + "/" + name, Name: name, Size: o.Size,
				ModTime: o.LastModified, Mode: 0o644,
			})
		}
		for _, pfx := range page.Prefixes {
			name := strings.TrimSuffix(strings.TrimPrefix(pfx, dir), "/")
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			out = append(out, FileInfo{
				Path: sidecarRel + "/" + name, Name: name,
				IsDir: true, Mode: fs.ModeDir | 0o755,
			})
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read sidecar %q: %w", sidecarRel, err)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (s *S3) SidecarRemoveAll(ctx context.Context, sidecarRel string) error {
	key, err := s.sidecarKey(sidecarRel)
	if err != nil {
		return err
	}
	var keys []string
	if err := s.client.List(ctx, key+"/", "", func(p s3.Page) error {
		for _, o := range p.Objects {
			keys = append(keys, o.Key)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("remove sidecar %q: %w", sidecarRel, err)
	}
	keys = append(keys, key) // the entry itself, when it is a single object
	for _, k := range keys {
		if err := s.client.Delete(ctx, k); err != nil {
			return fmt.Errorf("remove sidecar %q: %w", sidecarRel, err)
		}
	}
	return nil
}
