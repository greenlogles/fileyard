package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/greenlogles/dormer/internal/vfs"
)

// Local is a Backend over a directory tree. The on-disk layout mirrors the
// virtual layout exactly, which is the whole point: /data stays browsable with
// ls, rsync, and restic, and the index is rebuildable from it.
type Local struct {
	root string // absolute, symlink-resolved
}

var _ Backend = (*Local)(nil)

// NewLocal prepares root, creating it and its sidecar if absent. root is
// resolved through symlinks once, at construction, so the containment check in
// resolve compares against a stable real path.
func NewLocal(root string) (*Local, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve root %q: %w", root, err)
	}
	if err := os.MkdirAll(abs, 0o750); err != nil {
		return nil, fmt.Errorf("create root %q: %w", abs, err)
	}
	// EvalSymlinks after MkdirAll: the root itself is commonly a symlink into a
	// mounted array, which is legitimate and must not be treated as an escape.
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, fmt.Errorf("resolve symlinks for %q: %w", abs, err)
	}
	for _, sub := range []string{"tmp", "trash", "thumbs"} {
		if err := os.MkdirAll(filepath.Join(real, vfs.SidecarDir, sub), 0o750); err != nil {
			return nil, fmt.Errorf("create sidecar %s: %w", sub, err)
		}
	}
	return &Local{root: real}, nil
}

func (l *Local) Root() string { return l.root }

// Capabilities: the local backend publishes with rename(2), so the old file is
// still intact and linkable at the instant the replacement is ready. That is
// the whole requirement for keeping history, and it costs no data copy.
func (l *Local) Capabilities() Caps { return CapVersioning }

// Unsupported has nothing to report: this backend supports every capability
// defined so far.
func (l *Local) Unsupported(Caps) string { return "" }

// resolve maps a virtual path to a real one, refusing anything that escapes the
// root. CleanPath already makes lexical escape impossible, but a symlink placed
// inside the tree — by rsync, by SMB, or by a user with shell access — can still
// point outside it, and following that would serve /etc/shadow to whoever asks.
func (l *Local) resolve(p string) (string, error) {
	clean, err := vfs.CleanPath(p)
	if err != nil {
		return "", err
	}
	full := l.root
	if clean != "" {
		full = filepath.Join(l.root, filepath.FromSlash(clean))
	}

	// EvalSymlinks fails on a path that does not exist yet, which is the normal
	// case for Create and Mkdir. Fall back to checking the nearest existing
	// ancestor, so a new file under a symlinked directory is still validated.
	real, err := filepath.EvalSymlinks(full)
	if err != nil {
		if !os.IsNotExist(err) {
			return "", fmt.Errorf("resolve %q: %w", clean, err)
		}
		parent := filepath.Dir(full)
		realParent, perr := filepath.EvalSymlinks(parent)
		if perr != nil {
			// Parent is missing too. Lexical containment is all that can be
			// checked; CleanPath has already guaranteed it.
			if os.IsNotExist(perr) {
				return full, nil
			}
			return "", fmt.Errorf("resolve parent of %q: %w", clean, perr)
		}
		if !contains(l.root, realParent) {
			return "", fmt.Errorf("%w: %q", ErrEscape, clean)
		}
		return filepath.Join(realParent, filepath.Base(full)), nil
	}

	if !contains(l.root, real) {
		return "", fmt.Errorf("%w: %q", ErrEscape, clean)
	}
	return real, nil
}

// contains reports whether child is root or lies beneath it. The separator check
// prevents "/data/spaces/alice-evil" from matching root "/data/spaces/alice".
func contains(root, child string) bool {
	if child == root {
		return true
	}
	return strings.HasPrefix(child, root+string(os.PathSeparator))
}

func (l *Local) Stat(ctx context.Context, p string) (FileInfo, error) {
	real, err := l.resolve(p)
	if err != nil {
		return FileInfo{}, err
	}
	clean, _ := vfs.CleanPath(p)
	fi, err := os.Lstat(real)
	if err != nil {
		if os.IsNotExist(err) {
			return FileInfo{}, fmt.Errorf("%w: %q", ErrNotFound, clean)
		}
		return FileInfo{}, fmt.Errorf("stat %q: %w", clean, err)
	}
	return toFileInfo(clean, fi), nil
}

func (l *Local) List(ctx context.Context, p string) ([]FileInfo, error) {
	real, err := l.resolve(p)
	if err != nil {
		return nil, err
	}
	clean, _ := vfs.CleanPath(p)

	entries, err := os.ReadDir(real)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%w: %q", ErrNotFound, clean)
		}
		var pe *os.PathError
		if errors.As(err, &pe) && errors.Is(pe.Err, os.ErrInvalid) {
			return nil, fmt.Errorf("%w: %q", ErrNotDir, clean)
		}
		return nil, fmt.Errorf("read dir %q: %w", clean, err)
	}

	out := make([]FileInfo, 0, len(entries))
	for _, e := range entries {
		childPath := e.Name()
		if clean != "" {
			childPath = clean + "/" + e.Name()
		}
		// Filtered here, at the lowest level, so no handler can leak it.
		if vfs.IsHidden(childPath) {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue // raced with a delete; the scanner will reconcile
		}
		out = append(out, toFileInfo(childPath, fi))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir // directories first
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

func (l *Local) Open(ctx context.Context, p string, offset, length int64) (io.ReadCloser, error) {
	real, err := l.resolve(p)
	if err != nil {
		return nil, err
	}
	clean, _ := vfs.CleanPath(p)

	f, err := os.Open(real)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%w: %q", ErrNotFound, clean)
		}
		return nil, fmt.Errorf("open %q: %w", clean, err)
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("stat %q: %w", clean, err)
	}
	if fi.IsDir() {
		f.Close()
		return nil, fmt.Errorf("%w: %q", ErrIsDir, clean)
	}
	// A FIFO or device would block or stream forever and wedge the goroutine.
	if !fi.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("%w: %q is not a regular file", ErrNotFound, clean)
	}
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			f.Close()
			return nil, fmt.Errorf("seek %q to %d: %w", clean, offset, err)
		}
	}
	if length < 0 {
		return f, nil
	}
	return &limitedFile{Reader: io.LimitReader(f, length), closer: f}, nil
}

type limitedFile struct {
	io.Reader
	closer io.Closer
}

func (l *limitedFile) Close() error { return l.closer.Close() }

func (l *Local) Create(ctx context.Context, p string) (AtomicWriter, error) {
	real, err := l.resolve(p)
	if err != nil {
		return nil, err
	}
	clean, _ := vfs.CleanPath(p)
	if clean == "" {
		return nil, fmt.Errorf("%w: cannot write to the space root", ErrIsDir)
	}

	if err := os.MkdirAll(filepath.Dir(real), 0o750); err != nil {
		return nil, fmt.Errorf("create parent of %q: %w", clean, err)
	}
	// Stage inside the sidecar, on the same filesystem, so the publish is a
	// rename(2) and never a cross-device copy.
	tmpDir := filepath.Join(l.root, vfs.SidecarDir, "tmp")
	if err := os.MkdirAll(tmpDir, 0o750); err != nil {
		return nil, fmt.Errorf("create staging dir: %w", err)
	}
	tmp, err := os.CreateTemp(tmpDir, "upload-*")
	if err != nil {
		return nil, fmt.Errorf("stage %q: %w", clean, err)
	}
	return &atomicFile{tmp: tmp, dest: real, path: clean}, nil
}

type atomicFile struct {
	tmp     *os.File
	dest    string
	path    string
	aborted bool
	closed  bool
	// prePublish runs immediately before the rename, with the old file still
	// intact at dest and the replacement fully written. Versioning uses that
	// window; nothing else should need it.
	prePublish func(dest string) error
}

// PrePublish registers a hook to run just before the destination is replaced.
// A hook that returns an error does not fail the write -- the caller decides
// what a failure means -- so it must report its own problems.
func (a *atomicFile) PrePublish(fn func(dest string) error) { a.prePublish = fn }

func (a *atomicFile) Write(p []byte) (int, error) {
	if a.aborted || a.closed {
		return 0, os.ErrClosed
	}
	return a.tmp.Write(p)
}

func (a *atomicFile) Close() error {
	if a.aborted || a.closed {
		return nil
	}
	a.closed = true
	// fsync before rename. Without it a crash can publish a correctly-named file
	// with unwritten contents, which is worse than no file at all.
	if err := a.tmp.Sync(); err != nil {
		a.tmp.Close()
		os.Remove(a.tmp.Name())
		return fmt.Errorf("sync %q: %w", a.path, err)
	}
	if err := a.tmp.Close(); err != nil {
		os.Remove(a.tmp.Name())
		return fmt.Errorf("close staged %q: %w", a.path, err)
	}
	if err := os.Chmod(a.tmp.Name(), 0o640); err != nil {
		os.Remove(a.tmp.Name())
		return fmt.Errorf("chmod staged %q: %w", a.path, err)
	}
	if a.prePublish != nil {
		// Deliberately ignoring the error: the user's write must land whether
		// or not a version could be kept beside it.
		_ = a.prePublish(a.dest)
	}
	if err := os.Rename(a.tmp.Name(), a.dest); err != nil {
		os.Remove(a.tmp.Name())
		return fmt.Errorf("publish %q: %w", a.path, err)
	}
	return nil
}

func (a *atomicFile) Abort() error {
	if a.closed || a.aborted {
		return nil
	}
	a.aborted = true
	a.tmp.Close()
	return os.Remove(a.tmp.Name())
}

func (l *Local) Mkdir(ctx context.Context, p string) error {
	real, err := l.resolve(p)
	if err != nil {
		return err
	}
	clean, _ := vfs.CleanPath(p)
	if clean == "" {
		return nil // root always exists
	}
	if _, err := os.Lstat(real); err == nil {
		return fmt.Errorf("%w: %q", ErrExists, clean)
	}
	if err := os.MkdirAll(real, 0o750); err != nil {
		return fmt.Errorf("mkdir %q: %w", clean, err)
	}
	return nil
}

func (l *Local) Rename(ctx context.Context, oldPath, newPath string) error {
	oldReal, err := l.resolve(oldPath)
	if err != nil {
		return err
	}
	newReal, err := l.resolve(newPath)
	if err != nil {
		return err
	}
	oldClean, _ := vfs.CleanPath(oldPath)
	newClean, _ := vfs.CleanPath(newPath)
	if newClean == "" {
		return fmt.Errorf("%w: cannot replace the space root", ErrIsDir)
	}

	// Refuse to move a directory into itself: rename(2) returns EINVAL, but the
	// error is opaque, and the UI needs to explain what went wrong.
	if contains(oldReal, newReal) {
		return fmt.Errorf("cannot move %q into its own subtree", oldClean)
	}
	if _, err := os.Lstat(newReal); err == nil {
		return fmt.Errorf("%w: %q", ErrExists, newClean)
	}
	if err := os.MkdirAll(filepath.Dir(newReal), 0o750); err != nil {
		return fmt.Errorf("create parent of %q: %w", newClean, err)
	}
	if err := os.Rename(oldReal, newReal); err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("%w: %q", ErrNotFound, oldClean)
		}
		return fmt.Errorf("rename %q to %q: %w", oldClean, newClean, err)
	}
	return nil
}

func (l *Local) Remove(ctx context.Context, p string) error {
	real, err := l.resolve(p)
	if err != nil {
		return err
	}
	clean, _ := vfs.CleanPath(p)
	if clean == "" {
		return fmt.Errorf("%w: cannot remove the space root", ErrIsDir)
	}
	if err := os.Remove(real); err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("%w: %q", ErrNotFound, clean)
		}
		if isNotEmpty(err) {
			return fmt.Errorf("%w: %q", ErrNotEmpty, clean)
		}
		return fmt.Errorf("remove %q: %w", clean, err)
	}
	return nil
}

func (l *Local) RemoveAll(ctx context.Context, p string) error {
	real, err := l.resolve(p)
	if err != nil {
		return err
	}
	clean, _ := vfs.CleanPath(p)
	if clean == "" {
		return fmt.Errorf("%w: refusing to delete the space root", ErrIsDir)
	}
	if err := os.RemoveAll(real); err != nil {
		return fmt.Errorf("remove tree %q: %w", clean, err)
	}
	return nil
}

func (l *Local) Walk(ctx context.Context, root string, fn func(FileInfo) error) error {
	realRoot, err := l.resolve(root)
	if err != nil {
		return err
	}
	cleanRoot, _ := vfs.CleanPath(root)

	return filepath.WalkDir(realRoot, func(real string, d os.DirEntry, err error) error {
		if err != nil {
			// An unreadable subdirectory should not abort the whole scan; a
			// single bad permission bit would otherwise make the index
			// permanently incomplete.
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}

		rel, rerr := filepath.Rel(realRoot, real)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		virt := rel
		if cleanRoot != "" {
			virt = cleanRoot + "/" + rel
		}
		if vfs.IsHidden(virt) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}

		fi, ierr := d.Info()
		if ierr != nil {
			return nil // raced with a delete
		}
		// Never descend through a symlinked directory: it can point outside the
		// space, and a symlink loop would make the walk non-terminating.
		if fi.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		return fn(toFileInfo(virt, fi))
	})
}

func toFileInfo(virtPath string, fi os.FileInfo) FileInfo {
	return FileInfo{
		Path:    virtPath,
		Name:    filepath.Base(virtPath),
		Size:    fi.Size(),
		ModTime: fi.ModTime(),
		IsDir:   fi.IsDir(),
		Mode:    fi.Mode(),
	}
}
