package storage

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/greenlogles/fileyard/internal/vfs"
)

// Local is a Backend over a directory tree. The on-disk layout mirrors the
// virtual layout exactly, which is the whole point: /data stays browsable with
// ls, rsync, and restic, and the index is rebuildable from it.
type Local struct {
	root string // absolute, symlink-resolved

	// scratch, when set, replaces the in-tree sidecar as LocalScratch: a
	// folder on a read-only mount cannot hold .yf, so its thumbnails go here.
	scratch string
	// readOnly refuses every write through this backend. It is the last of
	// the layers that keep a read-only space unchanged; see space.Require.
	readOnly bool
}

var (
	_ Backend         = (*Local)(nil)
	_ RootedLocalTree = (*Local)(nil)
)

// NewLocal prepares root, creating it and its sidecar if absent. The root
// itself may be a symlink into a mounted array, so it is resolved once here.
// Every operation below then uses os.Root: unlike a check followed by os.Open,
// it remains confined when an in-tree symlink is changed concurrently.
func NewLocal(root string) (*Local, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve root %q: %w", root, err)
	}
	if err := os.MkdirAll(abs, 0o750); err != nil {
		return nil, fmt.Errorf("create root %q: %w", abs, err)
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, fmt.Errorf("resolve symlinks for %q: %w", abs, err)
	}
	l := &Local{root: real}
	r, err := l.OpenRoot()
	if err != nil {
		return nil, fmt.Errorf("open storage root: %w", err)
	}
	defer r.Close()
	for _, sub := range []string{"tmp", "trash", "thumbs"} {
		if err := r.MkdirAll(filepath.Join(vfs.SidecarDir, sub), 0o750); err != nil {
			return nil, fmt.Errorf("create sidecar %s: %w", sub, mapRootError(err, sub))
		}
	}
	return l, nil
}

// LocalOptions opens a folder FileYard did not create.
type LocalOptions struct {
	// ReadOnly refuses writes and leaves no sidecar in the tree.
	ReadOnly bool
	// Scratch is where thumbnails go when the tree cannot hold them. Required
	// with ReadOnly, ignored otherwise.
	Scratch string
}

// NewLocalAt opens an existing folder as a space. Unlike NewLocal it never
// creates the root: a discovered folder that is missing is an unmounted
// dataset or a typo, and creating it would hide both. A writable folder gets
// its sidecar in the tree, exactly as a created space does, so publishing
// stays a same-filesystem rename(2).
func NewLocalAt(root string, opt LocalOptions) (*Local, error) {
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, fmt.Errorf("resolve root %q: %w", root, err)
	}
	fi, err := os.Stat(real)
	if err != nil {
		return nil, fmt.Errorf("open root %q: %w", root, err)
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("open root %q: %w", root, ErrNotDir)
	}
	l := &Local{root: real, readOnly: opt.ReadOnly}
	if opt.ReadOnly {
		if opt.Scratch == "" {
			return nil, fmt.Errorf("open root %q: a read-only space needs a scratch directory", root)
		}
		for _, sub := range []string{"tmp", "thumbs"} {
			if err := os.MkdirAll(filepath.Join(opt.Scratch, sub), 0o750); err != nil {
				return nil, fmt.Errorf("create scratch %s: %w", sub, err)
			}
		}
		l.scratch = opt.Scratch
		return l, nil
	}
	r, err := l.OpenRoot()
	if err != nil {
		return nil, fmt.Errorf("open storage root: %w", err)
	}
	defer r.Close()
	for _, sub := range []string{"tmp", "trash", "thumbs"} {
		if err := r.MkdirAll(filepath.Join(vfs.SidecarDir, sub), 0o750); err != nil {
			return nil, fmt.Errorf("create sidecar %s: %w", sub, mapRootError(err, sub))
		}
	}
	return l, nil
}

// NewSnapshotView opens a frozen copy of a tree, such as a ZFS snapshot, for
// reading only. Unlike NewLocalAt it needs no scratch directory: nothing is
// cached for a snapshot, so callers list, stat, open and walk it and nothing
// else. Every read still goes through os.Root, so a symlink inside the
// snapshot cannot lead out of it.
func NewSnapshotView(root string) (*Local, error) {
	fi, err := os.Stat(root)
	if err != nil {
		return nil, fmt.Errorf("open snapshot %q: %w", root, err)
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("open snapshot %q: %w", root, ErrNotDir)
	}
	return &Local{root: root, readOnly: true}, nil
}

func (l *Local) Root() string { return l.root }

// ReadOnly reports whether this backend refuses writes.
func (l *Local) ReadOnly() bool { return l.readOnly }

// ExternalScratch reports whether b keeps its caches outside its own tree, in
// which case nothing may be written through its os.Root -- thumbnails
// included.
func ExternalScratch(b Backend) bool {
	l, ok := b.(*Local)
	return ok && l.scratch != ""
}

// OpenRoot returns a fresh, independently closeable capability for the space.
func (l *Local) OpenRoot() (*os.Root, error) { return os.OpenRoot(l.root) }

func (l *Local) Capabilities() Caps {
	if l.readOnly {
		return 0
	}
	return CapVersioning
}

func (l *Local) Unsupported(c Caps) string {
	if l.readOnly && c.Has(CapVersioning) {
		return "This space is read-only, so nothing in it is ever overwritten."
	}
	return ""
}

func cleanRootPath(p string) (clean, name string, err error) {
	clean, err = vfs.CleanPath(p)
	if err != nil {
		return "", "", err
	}
	return clean, rootPath(clean), nil
}

func rootPath(clean string) string {
	if clean == "" {
		return "."
	}
	return filepath.FromSlash(clean)
}

// RejectSymlinkPath refuses a path when any existing component is a symbolic
// link. os.Root prevents links from escaping the space, but it deliberately
// follows links that remain inside it. That is too broad for FileYard's virtual
// authorization: a link below a public or folder-granted path could point at a
// private sibling or at .yf. Missing components are allowed only for a caller
// that is about to create them.
func RejectSymlinkPath(root *os.Root, name string, allowMissing bool) error {
	name = filepath.Clean(name)
	if name == "." {
		return nil
	}
	parts := strings.Split(name, string(filepath.Separator))
	current := ""
	for _, part := range parts {
		if part == "" || part == "." {
			continue
		}
		current = filepath.Join(current, part)
		fi, err := root.Lstat(current)
		if err != nil {
			if allowMissing && os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: %q", ErrSymlink, filepath.ToSlash(current))
		}
	}
	return nil
}

// os.Root deliberately keeps its escape sentinel private. Preserve the
// storage contract by translating that stable error text at this boundary.
func mapRootError(err error, clean string) error {
	if err == nil {
		return nil
	}
	for cur := err; cur != nil; {
		if cur.Error() == "path escapes from parent" {
			return fmt.Errorf("%w: %q", ErrEscape, clean)
		}
		var pe *os.PathError
		if errors.As(cur, &pe) && pe.Err != nil && pe.Err != cur {
			cur = pe.Err
			continue
		}
		break
	}
	return err
}

func (l *Local) Stat(ctx context.Context, p string) (FileInfo, error) {
	clean, name, err := cleanRootPath(p)
	if err != nil {
		return FileInfo{}, err
	}
	r, err := l.OpenRoot()
	if err != nil {
		return FileInfo{}, err
	}
	defer r.Close()
	if err := RejectSymlinkPath(r, name, false); err != nil {
		if os.IsNotExist(err) {
			return FileInfo{}, fmt.Errorf("%w: %q", ErrNotFound, clean)
		}
		return FileInfo{}, err
	}
	fi, err := r.Stat(name)
	if err != nil {
		err = mapRootError(err, clean)
		if os.IsNotExist(err) {
			return FileInfo{}, fmt.Errorf("%w: %q", ErrNotFound, clean)
		}
		return FileInfo{}, fmt.Errorf("stat %q: %w", clean, err)
	}
	return toFileInfo(clean, fi), nil
}

func (l *Local) List(ctx context.Context, p string) ([]FileInfo, error) {
	clean, name, err := cleanRootPath(p)
	if err != nil {
		return nil, err
	}
	r, err := l.OpenRoot()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	if err := RejectSymlinkPath(r, name, false); err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%w: %q", ErrNotFound, clean)
		}
		return nil, err
	}
	dir, err := r.Open(name)
	if err != nil {
		err = mapRootError(err, clean)
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%w: %q", ErrNotFound, clean)
		}
		return nil, fmt.Errorf("read dir %q: %w", clean, err)
	}
	entries, err := dir.ReadDir(-1)
	dir.Close()
	if err != nil {
		return nil, fmt.Errorf("read dir %q: %w", clean, err)
	}

	out := make([]FileInfo, 0, len(entries))
	for _, e := range entries {
		if e.Type()&os.ModeSymlink != 0 {
			continue
		}
		childPath := e.Name()
		if clean != "" {
			childPath = clean + "/" + e.Name()
		}
		if vfs.IsHidden(childPath) {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		// Some filesystems report DT_UNKNOWN from ReadDir, in which case Type()
		// above is zero even for a symlink. Info is the authoritative lstat view.
		if fi.Mode()&os.ModeSymlink != 0 {
			continue
		}
		out = append(out, toFileInfo(childPath, fi))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

func (l *Local) Open(ctx context.Context, p string, offset, length int64) (io.ReadCloser, error) {
	clean, name, err := cleanRootPath(p)
	if err != nil {
		return nil, err
	}
	r, err := l.OpenRoot()
	if err != nil {
		return nil, err
	}
	if err := RejectSymlinkPath(r, name, false); err != nil {
		r.Close()
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%w: %q", ErrNotFound, clean)
		}
		return nil, err
	}
	f, err := r.Open(name)
	r.Close()
	if err != nil {
		err = mapRootError(err, clean)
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

// CreateRootTemp creates an unpredictable file beneath dir without ever
// resolving a path outside root. It is shared with WebDAV, whose temporary
// files have the same atomic-publish requirement as API writes.
func CreateRootTemp(root *os.Root, dir, prefix string, perm os.FileMode) (*os.File, string, error) {
	if err := root.MkdirAll(dir, 0o750); err != nil {
		return nil, "", err
	}
	for range 100 {
		var b [16]byte
		if _, err := rand.Read(b[:]); err != nil {
			return nil, "", err
		}
		name := filepath.Join(dir, prefix+hex.EncodeToString(b[:]))
		f, err := root.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, perm)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		return f, name, err
	}
	return nil, "", errors.New("could not allocate a unique temporary file")
}

func (l *Local) Create(ctx context.Context, p string) (AtomicWriter, error) {
	return l.create(ctx, p, true)
}

func (l *Local) CreateInExistingParent(ctx context.Context, p string) (AtomicWriter, error) {
	return l.create(ctx, p, false)
}

func (l *Local) create(ctx context.Context, p string, makeParents bool) (AtomicWriter, error) {
	if l.readOnly {
		return nil, ErrReadOnly
	}
	clean, name, err := cleanRootPath(p)
	if err != nil {
		return nil, err
	}
	if clean == "" {
		return nil, fmt.Errorf("%w: cannot write to the space root", ErrIsDir)
	}
	r, err := l.OpenRoot()
	if err != nil {
		return nil, err
	}
	if err := RejectSymlinkPath(r, name, true); err != nil {
		r.Close()
		return nil, err
	}
	if makeParents {
		if err := r.MkdirAll(filepath.Dir(name), 0o750); err != nil {
			r.Close()
			return nil, fmt.Errorf("create parent of %q: %w", clean, mapRootError(err, clean))
		}
	} else {
		parent, err := r.Stat(filepath.Dir(name))
		if err != nil {
			r.Close()
			if os.IsNotExist(err) {
				return nil, ErrNotFound
			}
			return nil, mapRootError(err, clean)
		}
		if !parent.IsDir() {
			r.Close()
			return nil, ErrNotDir
		}
	}
	if err := RejectSymlinkPath(r, name, true); err != nil {
		r.Close()
		return nil, err
	}
	tmp, tmpName, err := CreateRootTemp(r, filepath.Join(vfs.SidecarDir, "tmp"), "upload-", 0o640)
	if err != nil {
		r.Close()
		return nil, fmt.Errorf("stage %q: %w", clean, mapRootError(err, clean))
	}
	return &atomicFile{root: r, tmp: tmp, tmpName: tmpName, destName: name, path: clean}, nil
}

type atomicFile struct {
	root       *os.Root
	tmp        *os.File
	tmpName    string
	destName   string
	path       string
	aborted    bool
	closed     bool
	prePublish func() error
}

func (a *atomicFile) PrePublish(fn func() error) { a.prePublish = fn }

// StampAfterDest gives a staged file a modification time later, at the
// millisecond, than the file it is about to replace.
//
// The etag is size plus millisecond mtime, and filesystems stamp mtime from a
// coarse clock (a kernel tick, several milliseconds). Two writes of the same
// size inside one tick otherwise publish the same etag, and a client holding
// the older one passes If-Match and overwrites the newer content. Keeping
// mtimes strictly increasing per path makes every published version's etag
// distinct without changing the etag format, which every client already holds.
//
// Call it after the last write to tmpName and before the rename. A missing
// destination means nothing is being replaced. Errors are returned for the
// caller to ignore: failing a user's write over a validator is the wrong trade.
func StampAfterDest(root *os.Root, tmpName, destName string) error {
	dst, err := root.Lstat(destName)
	if err != nil {
		return nil
	}
	tmp, err := root.Stat(tmpName)
	if err != nil {
		return err
	}
	floor := dst.ModTime().UnixMilli()
	if tmp.ModTime().UnixMilli() > floor {
		return nil
	}
	t := time.UnixMilli(floor + 1)
	return root.Chtimes(tmpName, t, t)
}

func (a *atomicFile) Write(p []byte) (int, error) {
	if a.aborted || a.closed {
		return 0, os.ErrClosed
	}
	return a.tmp.Write(p)
}

func (a *atomicFile) discard() {
	_ = a.tmp.Close()
	_ = a.root.Remove(a.tmpName)
	_ = a.root.Close()
}

func (a *atomicFile) Close() error {
	if a.aborted || a.closed {
		return nil
	}
	a.closed = true
	if err := a.tmp.Sync(); err != nil {
		a.discard()
		return fmt.Errorf("sync %q: %w", a.path, err)
	}
	if err := a.tmp.Close(); err != nil {
		_ = a.root.Remove(a.tmpName)
		_ = a.root.Close()
		return fmt.Errorf("close staged %q: %w", a.path, err)
	}
	if err := RejectSymlinkPath(a.root, a.destName, true); err != nil {
		_ = a.root.Remove(a.tmpName)
		_ = a.root.Close()
		return fmt.Errorf("publish %q: %w", a.path, err)
	}
	if a.prePublish != nil {
		_ = a.prePublish()
	}
	_ = StampAfterDest(a.root, a.tmpName, a.destName)
	if err := a.root.Rename(a.tmpName, a.destName); err != nil {
		_ = a.root.Remove(a.tmpName)
		_ = a.root.Close()
		return fmt.Errorf("publish %q: %w", a.path, mapRootError(err, a.path))
	}
	return a.root.Close()
}

func (a *atomicFile) Abort() error {
	if a.closed || a.aborted {
		return nil
	}
	a.aborted = true
	_ = a.tmp.Close()
	err := a.root.Remove(a.tmpName)
	closeErr := a.root.Close()
	if err != nil {
		return err
	}
	return closeErr
}

func (l *Local) Mkdir(ctx context.Context, p string) error {
	if l.readOnly {
		return ErrReadOnly
	}
	clean, name, err := cleanRootPath(p)
	if err != nil {
		return err
	}
	if clean == "" {
		return nil
	}
	r, err := l.OpenRoot()
	if err != nil {
		return err
	}
	defer r.Close()
	if err := RejectSymlinkPath(r, name, true); err != nil {
		return err
	}
	if _, err := r.Stat(name); err == nil {
		return fmt.Errorf("%w: %q", ErrExists, clean)
	} else if !os.IsNotExist(mapRootError(err, clean)) {
		return mapRootError(err, clean)
	}
	if err := r.MkdirAll(name, 0o750); err != nil {
		return fmt.Errorf("mkdir %q: %w", clean, mapRootError(err, clean))
	}
	return nil
}

func (l *Local) Rename(ctx context.Context, oldPath, newPath string) error {
	if l.readOnly {
		return ErrReadOnly
	}
	oldClean, oldName, err := cleanRootPath(oldPath)
	if err != nil {
		return err
	}
	newClean, newName, err := cleanRootPath(newPath)
	if err != nil {
		return err
	}
	if newClean == "" {
		return fmt.Errorf("%w: cannot replace the space root", ErrIsDir)
	}
	if oldClean == newClean || strings.HasPrefix(newClean, oldClean+"/") {
		return fmt.Errorf("cannot move %q into its own subtree", oldClean)
	}
	r, err := l.OpenRoot()
	if err != nil {
		return err
	}
	defer r.Close()
	if err := RejectSymlinkPath(r, oldName, false); err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("%w: %q", ErrNotFound, oldClean)
		}
		return err
	}
	if err := RejectSymlinkPath(r, newName, true); err != nil {
		return err
	}
	if _, err := r.Lstat(newName); err == nil {
		return fmt.Errorf("%w: %q", ErrExists, newClean)
	} else if !os.IsNotExist(err) {
		return mapRootError(err, newClean)
	}
	if err := r.MkdirAll(filepath.Dir(newName), 0o750); err != nil {
		return fmt.Errorf("create parent of %q: %w", newClean, mapRootError(err, newClean))
	}
	if err := RejectSymlinkPath(r, newName, true); err != nil {
		return err
	}
	if err := r.Rename(oldName, newName); err != nil {
		err = mapRootError(err, oldClean)
		if os.IsNotExist(err) {
			return fmt.Errorf("%w: %q", ErrNotFound, oldClean)
		}
		return fmt.Errorf("rename %q to %q: %w", oldClean, newClean, err)
	}
	return nil
}

func (l *Local) Remove(ctx context.Context, p string) error {
	if l.readOnly {
		return ErrReadOnly
	}
	clean, name, err := cleanRootPath(p)
	if err != nil {
		return err
	}
	if clean == "" {
		return fmt.Errorf("%w: cannot remove the space root", ErrIsDir)
	}
	r, err := l.OpenRoot()
	if err != nil {
		return err
	}
	defer r.Close()
	if err := RejectSymlinkPath(r, name, false); err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("%w: %q", ErrNotFound, clean)
		}
		return err
	}
	if err := r.Remove(name); err != nil {
		err = mapRootError(err, clean)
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
	if l.readOnly {
		return ErrReadOnly
	}
	clean, name, err := cleanRootPath(p)
	if err != nil {
		return err
	}
	if clean == "" {
		return fmt.Errorf("%w: refusing to delete the space root", ErrIsDir)
	}
	r, err := l.OpenRoot()
	if err != nil {
		return err
	}
	defer r.Close()
	if err := RejectSymlinkPath(r, name, false); err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("%w: %q", ErrNotFound, clean)
		}
		return err
	}
	if err := r.RemoveAll(name); err != nil {
		return fmt.Errorf("remove tree %q: %w", clean, mapRootError(err, clean))
	}
	return nil
}

func (l *Local) Walk(ctx context.Context, root string, fn func(FileInfo) error) error {
	cleanRoot, _, err := cleanRootPath(root)
	if err != nil {
		return err
	}
	r, err := l.OpenRoot()
	if err != nil {
		return err
	}
	defer r.Close()
	start := cleanRoot
	if start == "" {
		start = "."
	}
	if err := RejectSymlinkPath(r, start, false); err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("%w: %q", ErrNotFound, cleanRoot)
		}
		return err
	}
	return fs.WalkDir(r.FS(), start, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if p == start {
			return nil
		}
		virt := filepath.ToSlash(p)
		if vfs.IsHidden(virt) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		return fn(toFileInfo(virt, fi))
	})
}

func toFileInfo(virtPath string, fi os.FileInfo) FileInfo {
	return FileInfo{
		Path: virtPath, Name: filepath.Base(virtPath), Size: fi.Size(),
		ModTime: fi.ModTime(), IsDir: fi.IsDir(), Mode: fi.Mode(),
	}
}
