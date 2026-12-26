// Package disk keeps the server's disk from filling up completely.
//
// A full disk stops more than uploads: SQLite cannot record a session, so
// nobody can sign in, and it cannot record a trash item, so nobody can delete
// anything to make room. Writes therefore stop while some space is left.
package disk

import (
	"errors"
	"io"
	"syscall"

	"github.com/greenlogles/fileyard/internal/db"
)

// ErrFull is returned for a write that would use up the reserve. The text is
// shown to users.
var ErrFull = errors.New("the server's disk is full. Ask an administrator to free up space; deleting files from the trash helps")

const (
	maxReserve = 512 << 20
	maxWarn    = 10 << 30
	// checkEvery is how many streamed bytes pass between two looks at the disk.
	checkEvery = 16 << 20
)

// Reserve is the free space writes must leave. The share caps it on a small
// disk, where the fixed amount would be most of it.
func Reserve(total int64) int64 { return min(maxReserve, total/20) }

// WarnBelow is the free space under which admins are told.
func WarnBelow(total int64) int64 { return min(maxWarn, total/10) }

// Level grades the free space on a disk.
type Level int

const (
	LevelOK Level = iota
	LevelLow
	LevelFull
)

func LevelOf(free, total int64) Level {
	switch {
	case total <= 0:
		return LevelOK
	case free < Reserve(total):
		return LevelFull
	case free < WarnBelow(total):
		return LevelLow
	}
	return LevelOK
}

// Guard refuses writes that would use up the reserve. The zero value measures
// the real disk.
type Guard struct {
	// Measure replaces Free in tests.
	Measure func(path string) (free, total int64, err error)
}

// Check reports whether add more bytes fit on the disk holding dir. A disk
// that cannot be measured is never a reason to refuse a write.
func (g Guard) Check(dir string, add int64) error {
	measure := g.Measure
	if measure == nil {
		measure = Free
	}
	free, total, err := measure(dir)
	if err != nil || total <= 0 {
		return nil
	}
	if free-max(add, 0) < Reserve(total) {
		return ErrFull
	}
	return nil
}

// Reader checks the disk holding dir as bytes are read for writing there: the
// size of a streamed upload is not known when it starts.
func (g Guard) Reader(dir string, r io.Reader) io.Reader {
	return &guardedReader{Reader: r, guard: g, dir: dir}
}

type guardedReader struct {
	io.Reader
	guard Guard
	dir   string
	since int64
}

func (r *guardedReader) Read(p []byte) (int, error) {
	if r.since >= checkEvery {
		r.since = 0
		if err := r.guard.Check(r.dir, 0); err != nil {
			return 0, err
		}
	}
	n, err := r.Reader.Read(p)
	r.since += int64(n)
	return n, err
}

// Writer is Reader for the writing side.
func (g Guard) Writer(dir string, w io.Writer) io.Writer {
	return &guardedWriter{Writer: w, guard: g, dir: dir}
}

type guardedWriter struct {
	io.Writer
	guard Guard
	dir   string
	since int64
}

func (w *guardedWriter) Write(p []byte) (int, error) {
	if w.since >= checkEvery {
		w.since = 0
		if err := w.guard.Check(w.dir, 0); err != nil {
			return 0, err
		}
	}
	n, err := w.Writer.Write(p)
	w.since += int64(n)
	return n, err
}

// IsFull reports whether err means a disk ran out of space, whether refused
// here, by the kernel, or by the database.
func IsFull(err error) bool {
	return errors.Is(err, ErrFull) || errors.Is(err, syscall.ENOSPC) ||
		errors.Is(err, syscall.EDQUOT) || db.IsFull(err)
}
