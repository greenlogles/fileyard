// Package storage abstracts the bytes behind a space. Only the local filesystem
// is implemented today; the interface exists so an S3 backend can be added
// without touching callers.
//
// Known future cost, recorded in CLAUDE.md (Two storage backends): on S3 a directory Rename is a copy
// of every object beneath it, and Create atomicity has to be emulated with
// multipart uploads. A mirrored key layout is fine for reads and single-file
// writes; folder moves on large trees will be slow.
//
// Not every backend can do everything, and the difference is declared through
// Caps rather than discovered when a feature silently does nothing. File
// history is the first such case: an S3 backend will report no CapVersioning
// and point the operator at bucket versioning, which does the same job in the
// place that can actually do it well.
package storage

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"time"
)

var (
	ErrNotFound = errors.New("not found")
	ErrExists   = errors.New("already exists")
	ErrNotDir   = errors.New("not a directory")
	ErrIsDir    = errors.New("is a directory")
	ErrNotEmpty = errors.New("directory not empty")
	ErrEscape   = errors.New("path resolves outside the space root")
	// Symlinks are intentionally not part of the virtual filesystem. Even one
	// that stays inside the space can jump from a granted/public subtree into a
	// private sibling or alias the hidden .yf sidecar.
	ErrSymlink  = errors.New("symbolic links are not exposed")
	ErrTooLarge = errors.New("exceeds the configured size limit")
	// ErrReadOnly is a write to a space the operator made read-only, or one
	// whose folder is on a read-only mount.
	ErrReadOnly = errors.New("this space is read-only")
)

// Caps is the set of optional behaviours a backend supports.
//
// A missing capability is not a slow path to be attempted and recovered from --
// it does not work at all. Callers check first, and the UI renders the
// corresponding setting read-only rather than accepting a choice it will then
// quietly ignore.
type Caps uint32

const (
	// CapVersioning means the backend can expose a file's previous contents in
	// the moment before they are replaced -- the PrePublisher hook below.
	//
	// This is a property of the storage, not a policy. The local backend
	// publishes with rename(2), which leaves the old inode intact and linkable
	// for exactly that moment. An object store publishes by overwriting a key,
	// so the moment does not exist and there is nothing to hook.
	CapVersioning Caps = 1 << iota
)

// Has reports whether every capability in want is present.
func (c Caps) Has(want Caps) bool { return c&want == want }

// ObjectStoreVersioningNote is what an object-store backend reports from
// Unsupported(CapVersioning).
//
// It lives here, beside the capability, because the advice does not vary by
// vendor: the store already keeps old versions of an overwritten key, and does
// it better than this application could from the outside. The right answer is
// to turn that on, not to emulate it -- so the text names the setting rather
// than only stating the refusal.
const ObjectStoreVersioningNote = "File history is not kept by FileYard for object storage, " +
	"because there is no moment between writing a new object and replacing the old one to " +
	"capture it in. The store does this natively and better: enable versioning on the bucket " +
	"(S3: Properties → Bucket Versioning → Enable; MinIO: mc version enable " +
	"<alias>/<bucket>), and add a lifecycle rule expiring noncurrent versions so they do not " +
	"grow without bound."

// FileInfo describes one entry. Path is the virtual, slash-separated path
// relative to the space root.
type FileInfo struct {
	Path    string
	Name    string
	Size    int64
	ModTime time.Time
	IsDir   bool
	// Mode is retained for the local backend so the scanner can distinguish
	// regular files from sockets, FIFOs, and devices, which must never be
	// served or zipped.
	Mode fs.FileMode
}

// IsRegular reports whether the entry is a plain file safe to read, serve, and
// archive. Sockets, FIFOs, and devices are skipped by the scanner: opening a
// FIFO blocks forever, which would wedge a request goroutine.
func (f FileInfo) IsRegular() bool { return f.Mode.IsRegular() }

// Backend is the storage contract. Implementations must treat every path as
// already validated by vfs.CleanPath, and must still refuse to escape their root.
// PrePublisher is implemented by writers that can run a hook in the moment
// between the replacement being fully written and the old file being replaced.
type PrePublisher interface {
	PrePublish(fn func() error)
}

// LocalTree is implemented by a backend whose contents are a real directory
// tree, and reports its root.
//
// A few subsystems cannot be written against the Backend interface because they
// do not go through it at all: the filesystem watcher needs inotify on real
// paths, and WebDAV hands a *os.File-shaped view to a library that seeks and
// rewrites arbitrary ranges. Rather than pretend an object store can satisfy
// them, each asks for this and steps aside when the answer is no -- which is
// why WebDAV is documented as unavailable on S3 spaces.
//
// Reach for this only when a real path is genuinely required. Anything
// expressible through Backend or SidecarStore belongs there instead, or it will
// silently work on one backend and not the other.
type LocalTree interface {
	Root() string
}

// RootedLocalTree is the security-sensitive form of LocalTree. OpenRoot
// returns a capability whose operations cannot follow a symlink outside the
// space, including when an attacker changes a path between validation and use.
// Code that touches user-controlled paths must use this interface rather than
// joining them to LocalTree.Root.
type RootedLocalTree interface {
	LocalTree
	OpenRoot() (*os.Root, error)
}

type Backend interface {
	Stat(ctx context.Context, path string) (FileInfo, error)
	List(ctx context.Context, path string) ([]FileInfo, error)

	// Open returns a reader for a byte range. length < 0 reads to end of file.
	Open(ctx context.Context, path string, offset, length int64) (io.ReadCloser, error)

	// Create returns a writer that becomes visible at path atomically on Close.
	// A failed or abandoned write must leave any existing file untouched.
	Create(ctx context.Context, path string) (AtomicWriter, error)

	Mkdir(ctx context.Context, path string) error
	Rename(ctx context.Context, oldPath, newPath string) error
	Remove(ctx context.Context, path string) error
	RemoveAll(ctx context.Context, path string) error

	// Walk visits every entry beneath root in lexical order, skipping the
	// sidecar directory.
	Walk(ctx context.Context, root string, fn func(FileInfo) error) error

	// LocalScratch is a directory on local disk the backend may use for
	// buffering writes and for caches that can be rebuilt -- upload staging and
	// thumbnails. Every backend has one, including remote ones: an object store
	// cannot hold a partially written file, and caching a thumbnail in a bucket
	// would charge network cost for data that is cheap to regenerate.
	LocalScratch() string

	// Capabilities reports the optional behaviours this backend supports.
	Capabilities() Caps

	// Unsupported explains, for a capability this backend lacks, why it is
	// missing and what the operator can do instead. The text is shown to an
	// admin, so it names the alternative rather than only stating the refusal.
	// It returns "" for a capability the backend has.
	Unsupported(c Caps) string
}

// AtomicWriter stages a write and publishes it only on Close. Callers that abort
// must call Abort to release the staged bytes; Close after Abort is a no-op.
type AtomicWriter interface {
	io.Writer
	// Close fsyncs the staged data and renames it into place.
	Close() error
	// Abort discards the staged data without touching the destination.
	Abort() error
}
