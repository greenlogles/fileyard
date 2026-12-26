// Package dav exposes spaces over WebDAV so Finder, Windows drive mapping, the
// iOS Files app, and rclone can mount FileYard without a native client.
//
// The virtual layout is one directory per space at the root:
//
//	/dav/                 -> the spaces this user is a member of
//	/dav/my-files/        -> that space's tree
//
// Folder grants are deliberately not surfaced here. A grant covers a subtree of
// someone else's space, and inventing a synthetic mount point for it would give
// WebDAV a path shape the rest of the app does not have. Members see spaces;
// grantees use the web UI.
package dav

import (
	"context"
	"errors"
	"fmt"

	"io"
	"io/fs"
	"log/slog"
	"os"

	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/greenlogles/fileyard/internal/disk"
	"github.com/greenlogles/fileyard/internal/index"
	"github.com/greenlogles/fileyard/internal/space"
	"github.com/greenlogles/fileyard/internal/storage"
	"github.com/greenlogles/fileyard/internal/vfs"
	"golang.org/x/net/webdav"
)

// FileSystem is a webdav.FileSystem scoped to one user, built per request.
type FileSystem struct {
	spaces *space.Service
	userID string
	log    *slog.Logger
	quota  QuotaChecker
	// idx is set only alongside quota. WebDAV writes bypass files.Service and
	// so are never reindexed synchronously the way an API write is -- normally
	// fine, since the watcher and the periodic rescan are the correctness
	// mechanism (CLAUDE.md). Quota usage is computed from the files table,
	// though, and a check that reads yesterday's usage isn't a check. Indexing
	// this one file inline is cheap and keeps that number honest without
	// touching how WebDAV behaves when quotas are off.
	idx *index.Scanner

	disk disk.Guard

	// body is the upload being received, for a PUT.
	body *uploadBody
}

// uploadBody remembers that reading the request failed. The webdav library
// closes the file whether or not the whole body arrived, and closing publishes
// it: without this, a dropped connection replaced a good file with half of
// its successor.
type uploadBody struct {
	io.ReadCloser
	failed error
}

func (b *uploadBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF {
		b.failed = err
	}
	return n, err
}

var _ webdav.FileSystem = (*FileSystem)(nil)

func NewFileSystem(spaces *space.Service, userID string, log *slog.Logger, quota QuotaChecker, idx *index.Scanner) *FileSystem {
	return &FileSystem{spaces: spaces, userID: userID, log: log, quota: quota, idx: idx}
}

// resolve splits a WebDAV path into the space it names and the path inside it,
// then authorizes the user for the requested role.
//
// An empty slug means the synthetic root. Every operation goes through here, so
// there is no path into the filesystem that skips the permission check.
func (f *FileSystem) resolve(ctx context.Context, name string, need space.Role) (sp *space.Space, rel string, err error) {
	trimmed := strings.Trim(strings.ReplaceAll(name, "\\", "/"), "/")
	if trimmed == "" {
		return nil, "", nil // the root
	}

	slug, rest, _ := strings.Cut(trimmed, "/")

	spaces, err := f.spaces.ListForUser(ctx, f.userID)
	if err != nil {
		return nil, "", err
	}
	var found *space.Space
	for i := range spaces {
		if spaces[i].Slug == slug {
			found = &spaces[i]
			break
		}
	}
	if found == nil {
		// Indistinguishable from a space that does not exist, so probing cannot
		// enumerate other people's spaces.
		return nil, "", os.ErrNotExist
	}

	clean, err := vfs.CleanPath(rest)
	if err != nil {
		return nil, "", os.ErrInvalid
	}
	if _, err := f.spaces.Require(ctx, f.userID, found.ID, clean, need); err != nil {
		return nil, "", os.ErrPermission
	}
	return found, clean, nil
}

// spaceTree returns the space's confined local tree, or refuses.
//
// WebDAV works on real paths throughout: golang.org/x/net/webdav hands clients
// a file handle they seek and rewrite in arbitrary order, which an object store
// cannot serve without buffering whole objects per open. A space on S3 is
// therefore not reachable over WebDAV, and says so instead of failing in some
// less legible way partway through a transfer.
func (f *FileSystem) spaceTree(ctx context.Context, sp *space.Space) (storage.RootedLocalTree, error) {
	backend, err := f.spaces.Backend(ctx, sp.ID)
	if err != nil {
		return nil, err
	}
	tree, ok := backend.(storage.RootedLocalTree)
	if !ok {
		return nil, os.ErrPermission
	}
	return tree, nil
}

func davPath(rel string) string {
	if rel == "" {
		return "."
	}
	return filepath.FromSlash(rel)
}

func rejectDAVSymlinks(root *os.Root, name string, allowMissing bool) error {
	err := storage.RejectSymlinkPath(root, name, allowMissing)
	if errors.Is(err, storage.ErrSymlink) {
		// A symlink is outside the virtual filesystem just like a hidden sidecar
		// path. Report absence rather than exposing that an alias exists.
		return os.ErrNotExist
	}
	return err
}

func (f *FileSystem) Stat(ctx context.Context, name string) (os.FileInfo, error) {
	sp, rel, err := f.resolve(ctx, name, space.RoleViewer)
	if err != nil {
		return nil, err
	}
	if sp == nil {
		return rootInfo{}, nil
	}
	tree, err := f.spaceTree(ctx, sp)
	if err != nil {
		return nil, err
	}
	root, err := tree.OpenRoot()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if err := rejectDAVSymlinks(root, davPath(rel), false); err != nil {
		return nil, err
	}
	fi, err := root.Stat(davPath(rel))
	if err != nil {
		return nil, err
	}
	// At a space root, report the slug as the name so a client sees the space
	// directory rather than the on-disk directory name.
	if rel == "" {
		return renamed{FileInfo: fi, name: sp.Slug}, nil
	}
	return fi, nil
}

func (f *FileSystem) Mkdir(ctx context.Context, name string, perm os.FileMode) error {
	sp, rel, err := f.resolve(ctx, name, space.RoleEditor)
	if err != nil {
		return err
	}
	if sp == nil || rel == "" {
		// Spaces are created in the app, not by mkdir at the WebDAV root.
		return os.ErrPermission
	}
	tree, err := f.spaceTree(ctx, sp)
	if err != nil {
		return err
	}
	root, err := tree.OpenRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	if err := rejectDAVSymlinks(root, davPath(rel), true); err != nil {
		return err
	}
	return root.Mkdir(davPath(rel), 0o750)
}

func (f *FileSystem) RemoveAll(ctx context.Context, name string) error {
	sp, rel, err := f.resolve(ctx, name, space.RoleEditor)
	if err != nil {
		return err
	}
	if sp == nil || rel == "" {
		// Deleting a whole space over WebDAV is too easy to do by accident.
		return os.ErrPermission
	}
	tree, err := f.spaceTree(ctx, sp)
	if err != nil {
		return err
	}
	root, err := tree.OpenRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	if err := rejectDAVSymlinks(root, davPath(rel), false); err != nil {
		return err
	}
	return root.RemoveAll(davPath(rel))
}

// checkRoom reports whether size more bytes fit on the disk of the space that
// name is in. Any other problem is left for the operation itself to report.
func (f *FileSystem) checkRoom(ctx context.Context, name string, size int64) error {
	sp, _, err := f.resolve(ctx, name, space.RoleEditor)
	if err != nil || sp == nil {
		return nil
	}
	tree, err := f.spaceTree(ctx, sp)
	if err != nil {
		return nil
	}
	return f.disk.Check(tree.Root(), size)
}

func (f *FileSystem) Rename(ctx context.Context, oldName, newName string) error {
	oldSp, oldRel, err := f.resolve(ctx, oldName, space.RoleEditor)
	if err != nil {
		return err
	}
	newSp, newRel, err := f.resolve(ctx, newName, space.RoleEditor)
	if err != nil {
		return err
	}
	if oldSp == nil || newSp == nil || oldRel == "" || newRel == "" {
		return os.ErrPermission
	}
	// Cross-space renames would be a copy across two roots that may be on
	// different filesystems; refuse rather than half-perform it.
	if oldSp.ID != newSp.ID {
		return os.ErrInvalid
	}
	tree, err := f.spaceTree(ctx, oldSp)
	if err != nil {
		return err
	}
	root, err := tree.OpenRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	oldPathName, newPathName := davPath(oldRel), davPath(newRel)
	if err := rejectDAVSymlinks(root, oldPathName, false); err != nil {
		return err
	}
	if err := rejectDAVSymlinks(root, newPathName, true); err != nil {
		return err
	}
	if err := root.MkdirAll(filepath.Dir(newPathName), 0o750); err != nil {
		return err
	}
	if err := rejectDAVSymlinks(root, newPathName, true); err != nil {
		return err
	}
	return root.Rename(oldPathName, newPathName)
}

func (f *FileSystem) OpenFile(ctx context.Context, name string, flag int, perm os.FileMode) (webdav.File, error) {
	writing := flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_TRUNC|os.O_APPEND) != 0

	need := space.RoleViewer
	if writing {
		need = space.RoleEditor
	}
	sp, rel, err := f.resolve(ctx, name, need)
	if err != nil {
		return nil, err
	}

	// The synthetic root: a directory whose children are the user's spaces.
	if sp == nil {
		if writing {
			return nil, os.ErrPermission
		}
		spaces, err := f.spaces.ListForUser(ctx, f.userID)
		if err != nil {
			return nil, err
		}
		infos := make([]fs.FileInfo, 0, len(spaces))
		for _, s := range spaces {
			infos = append(infos, spaceInfo{slug: s.Slug, mod: s.CreatedAt})
		}
		return &rootDir{infos: infos}, nil
	}

	tree, err := f.spaceTree(ctx, sp)
	if err != nil {
		return nil, err
	}
	root, err := tree.OpenRoot()
	if err != nil {
		return nil, err
	}
	entryName := davPath(rel)
	if err := rejectDAVSymlinks(root, entryName, writing); err != nil {
		root.Close()
		return nil, err
	}

	if !writing {
		fi, statErr := root.Stat(entryName)
		if statErr != nil {
			root.Close()
			return nil, statErr
		}
		if !fi.IsDir() && !fi.Mode().IsRegular() {
			root.Close()
			return nil, os.ErrPermission
		}
		file, err := root.Open(entryName)
		root.Close()
		if err != nil {
			return nil, err
		}
		return &readFile{File: file}, nil
	}

	file, err := newAtomicFile(ctx, root, entryName, sp.OwnerID, sp.ID, rel, f.quota, f.idx, flag)
	if err != nil {
		return nil, err
	}
	file.body = f.body
	file.out = f.disk.Writer(tree.Root(), file.tmp)
	return file, nil
}

// ---------------------------------------------------------------- file types

// readFile satisfies webdav.File for reads. Write returns an error rather than
// silently succeeding, so a client that opened read-only and then writes gets a
// failure instead of losing data.
type readFile struct{ *os.File }

func (r *readFile) Write([]byte) (int, error) {
	return 0, os.ErrPermission
}

// Readdir filters the sidecar out of every directory listing.
//
// os.File.Readdir would return .yf, and while a PROPFIND happens not to render
// it today (stat-ing it fails), that is incidental. The rule is that .yf never
// appears in a WebDAV response, so it is enforced here at the lowest level
// rather than left to depend on how the library walks a tree.
func (r *readFile) Readdir(count int) ([]fs.FileInfo, error) {
	// Read everything and filter, then honour count from what remains. Passing
	// count through would return short pages whenever a filtered entry lands in
	// the batch, which some clients read as end-of-directory.
	all, err := r.File.Readdir(-1)
	if err != nil {
		return nil, err
	}
	kept := all[:0]
	for _, fi := range all {
		if vfs.IsHidden(fi.Name()) {
			continue
		}
		// Sockets, FIFOs, and devices are not files a client can usefully read,
		// and opening a FIFO would block the connection forever.
		if !fi.IsDir() && !fi.Mode().IsRegular() {
			continue
		}
		kept = append(kept, fi)
	}
	if count <= 0 || count >= len(kept) {
		return kept, nil
	}
	return kept[:count], nil
}

// atomicFile stages writes in the space sidecar and publishes with rename(2) on
// Close, preserving the invariant that a user-visible path is never written in
// place (CLAUDE.md). A WebDAV client may seek and rewrite arbitrary ranges, so
// the staging file must be a real seekable file rather than a buffer.
type atomicFile struct {
	root    *os.Root
	tmp     *os.File
	tmpName string
	dest    string
	closed  bool
	ctx     context.Context
	ownerID string
	spaceID string
	relPath string
	quota   QuotaChecker
	idx     *index.Scanner
	// existingSize is the destination's size before this write, read up front
	// while it is still the old file -- the same reason files.Service.Write
	// stats before Create. Close computes the delta against it rather than
	// charging the whole new size, so overwriting a file with one the same
	// size never trips a quota that has no room to spare.
	existingSize int64
	// body and failed keep an incomplete file from being published.
	body   *uploadBody
	failed error
	// out is tmp behind the disk guard, for a body of unknown size.
	out io.Writer
}

func newAtomicFile(ctx context.Context, root *os.Root, dest, ownerID, spaceID, relPath string, quota QuotaChecker, idx *index.Scanner, flag int) (*atomicFile, error) {
	fail := func(tmp *os.File, tmpName string, err error) (*atomicFile, error) {
		if tmp != nil {
			tmp.Close()
		}
		if tmpName != "" {
			root.Remove(tmpName)
		}
		root.Close()
		return nil, err
	}
	if err := root.MkdirAll(filepath.Dir(dest), 0o750); err != nil {
		return fail(nil, "", err)
	}
	if err := rejectDAVSymlinks(root, dest, true); err != nil {
		return fail(nil, "", err)
	}
	tmp, tmpName, err := storage.CreateRootTemp(root, filepath.Join(vfs.SidecarDir, "tmp"), "dav-", 0o640)
	if err != nil {
		return fail(nil, "", err)
	}

	var existingSize int64
	if fi, err := root.Stat(dest); err == nil {
		existingSize = fi.Size()
	} else if !errors.Is(err, os.ErrNotExist) {
		return fail(tmp, tmpName, err)
	}

	// Unless the client asked to truncate, start from the current contents so a
	// partial-range write does not blank the rest of the file.
	if flag&os.O_TRUNC == 0 {
		if src, err := root.Open(dest); err == nil {
			_, copyErr := io.Copy(tmp, src)
			src.Close()
			if copyErr != nil {
				return fail(tmp, tmpName, copyErr)
			}
			if _, err := tmp.Seek(0, io.SeekStart); err != nil {
				return fail(tmp, tmpName, err)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return fail(tmp, tmpName, err)
		}
	}
	if flag&os.O_APPEND != 0 {
		if _, err := tmp.Seek(0, io.SeekEnd); err != nil {
			return fail(tmp, tmpName, err)
		}
	}
	return &atomicFile{
		root: root, tmp: tmp, tmpName: tmpName, dest: dest, ctx: ctx, ownerID: ownerID, quota: quota,
		spaceID: spaceID, relPath: relPath, idx: idx,
		existingSize: existingSize,
	}, nil
}

func (a *atomicFile) Write(p []byte) (int, error) {
	n, err := a.out.Write(p)
	if err != nil {
		a.failed = err
	}
	return n, err
}
func (a *atomicFile) Read(p []byte) (int, error) { return a.tmp.Read(p) }
func (a *atomicFile) Seek(off int64, whence int) (int64, error) {
	return a.tmp.Seek(off, whence)
}
func (a *atomicFile) Readdir(int) ([]fs.FileInfo, error) { return nil, os.ErrInvalid }
func (a *atomicFile) Stat() (fs.FileInfo, error)         { return a.tmp.Stat() }

func (a *atomicFile) Close() error {
	if a.closed {
		return nil
	}
	a.closed = true
	discard := func() {
		a.tmp.Close()
		a.root.Remove(a.tmpName)
		a.root.Close()
	}

	if a.body != nil && a.body.failed != nil {
		a.failed = a.body.failed
	}
	if a.failed != nil {
		discard()
		return fmt.Errorf("upload is incomplete: %w", a.failed)
	}

	if a.quota != nil {
		fi, err := a.tmp.Stat()
		if err != nil {
			discard()
			return err
		}
		if err := a.quota.CheckAdd(a.ctx, a.ownerID, fi.Size()-a.existingSize); err != nil {
			discard()
			return err
		}
	}

	if err := a.tmp.Sync(); err != nil {
		discard()
		return err
	}
	if err := a.tmp.Close(); err != nil {
		a.root.Remove(a.tmpName)
		a.root.Close()
		return err
	}
	if err := rejectDAVSymlinks(a.root, a.dest, true); err != nil {
		a.root.Remove(a.tmpName)
		a.root.Close()
		return err
	}
	_ = storage.StampAfterDest(a.root, a.tmpName, a.dest)
	if err := a.root.Rename(a.tmpName, a.dest); err != nil {
		a.root.Remove(a.tmpName)
		a.root.Close()
		return err
	}

	if a.idx != nil {
		// Best-effort: a failure here costs the next quota check one stale
		// read, corrected at the next scan or watcher event -- not the file
		// the user just uploaded, which is already safely on disk.
		if fi, err := a.root.Stat(a.dest); err == nil {
			parent := path.Dir(a.relPath)
			if parent == "." {
				parent = ""
			}
			ext := strings.ToLower(strings.TrimPrefix(path.Ext(a.relPath), "."))
			a.idx.Upsert(a.ctx, index.Entry{
				SpaceID: a.spaceID,
				Path:    a.relPath,
				Parent:  parent,
				Name:    path.Base(a.relPath),
				Ext:     ext,
				Size:    fi.Size(),
				ModTime: fi.ModTime(),
				ETag:    index.MakeETag(fi.Size(), fi.ModTime()),
			})
		}
	}
	return a.root.Close()
}

// rootDir is the synthetic directory listing the user's spaces.
type rootDir struct {
	infos []fs.FileInfo
	off   int
}

func (r *rootDir) Close() error                   { return nil }
func (r *rootDir) Read([]byte) (int, error)       { return 0, os.ErrInvalid }
func (r *rootDir) Write([]byte) (int, error)      { return 0, os.ErrPermission }
func (r *rootDir) Seek(int64, int) (int64, error) { return 0, os.ErrInvalid }
func (r *rootDir) Stat() (fs.FileInfo, error)     { return rootInfo{}, nil }

func (r *rootDir) Readdir(count int) ([]fs.FileInfo, error) {
	if count <= 0 {
		out := r.infos[r.off:]
		r.off = len(r.infos)
		return out, nil
	}
	if r.off >= len(r.infos) {
		return nil, io.EOF
	}
	end := min(r.off+count, len(r.infos))
	out := r.infos[r.off:end]
	r.off = end
	return out, nil
}

// ---------------------------------------------------------------- info types

type rootInfo struct{}

func (rootInfo) Name() string       { return "/" }
func (rootInfo) Size() int64        { return 0 }
func (rootInfo) Mode() fs.FileMode  { return fs.ModeDir | 0o555 }
func (rootInfo) ModTime() time.Time { return time.Time{} }
func (rootInfo) IsDir() bool        { return true }
func (rootInfo) Sys() any           { return nil }

type spaceInfo struct {
	slug string
	mod  time.Time
}

func (s spaceInfo) Name() string       { return s.slug }
func (s spaceInfo) Size() int64        { return 0 }
func (s spaceInfo) Mode() fs.FileMode  { return fs.ModeDir | 0o755 }
func (s spaceInfo) ModTime() time.Time { return s.mod }
func (s spaceInfo) IsDir() bool        { return true }
func (s spaceInfo) Sys() any           { return nil }

// renamed overrides the reported name, used so a space root reports its slug.
type renamed struct {
	fs.FileInfo
	name string
}

func (r renamed) Name() string { return r.name }
