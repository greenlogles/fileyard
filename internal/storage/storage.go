// Package storage abstracts the bytes behind a space. Only the local filesystem
// is implemented today; the interface exists so an S3 backend can be added
// without touching callers.
//
// Known future cost, recorded in SCOPE.md 6: on S3 a directory Rename is a copy
// of every object beneath it, and Create atomicity has to be emulated with
// multipart uploads. A mirrored key layout is fine for reads and single-file
// writes; folder moves on large trees will be slow.
package storage

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"time"
)

var (
	ErrNotFound = errors.New("not found")
	ErrExists   = errors.New("already exists")
	ErrNotDir   = errors.New("not a directory")
	ErrIsDir    = errors.New("is a directory")
	ErrNotEmpty = errors.New("directory not empty")
	ErrEscape   = errors.New("path resolves outside the space root")
	ErrTooLarge = errors.New("exceeds the configured size limit")
)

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
	PrePublish(fn func(dest string) error)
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
