// Package snapshot reads a space's ZFS snapshots as history.
//
// ZFS exposes every snapshot of a dataset read-only under
// <mountpoint>/.zfs/snapshot/<name>, whether or not snapdir is visible. That
// is the whole interface used here: no zfs command, no library, and nothing
// stored. Snapshots belong to whatever takes them (sanoid, syncoid, an
// admin), so they are listed afresh on each request and never deleted.
//
// Listing the snapshot directory is cheap: a stat of each entry does not
// mount it, and its mtime is the snapshot's creation time. Opening anything
// inside a snapshot mounts it, which is what costs time and what fails inside
// a container whose bind mount does not use rslave propagation: the kernel
// mounts it in the host's namespace and the container sees a mount point that
// never arrives, reported as ELOOP.
package snapshot

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/greenlogles/fileyard/internal/storage"
	"github.com/greenlogles/fileyard/internal/vfs"
)

var (
	// ErrNone means the space is not on ZFS, or its dataset has no snapshots
	// directory.
	ErrNone = errors.New("no ZFS snapshots found for this space")
	// ErrUnreachable means snapshots are listed but cannot be opened. It is
	// never reported as an empty history: the history exists.
	ErrUnreachable = errors.New("ZFS snapshots exist but cannot be opened by the server; " +
		"if it runs in a container, bind-mount the dataset with rslave propagation (\":rslave\")")
	// ErrNoSuchSnapshot is a name that is not among the dataset's snapshots.
	ErrNoSuchSnapshot = errors.New("no such snapshot")
	// ErrNotInSnapshot means the space's folder did not exist yet when the
	// snapshot was taken.
	ErrNotInSnapshot = errors.New("this folder is not in that snapshot")
)

const (
	// MaxHistorySnapshots bounds how many snapshots one file's history
	// looks into. Each one is a mount the first time it is opened, so an
	// hourly retention policy would otherwise make a single request mount
	// hundreds of filesystems.
	MaxHistorySnapshots = 200
	// HistoryTimeout bounds the same request in time. A history cut short
	// is marked partial, never presented as complete.
	HistoryTimeout = 10 * time.Second
)

// mountpointOf is replaced in tests, which cannot create a ZFS dataset.
var mountpointOf = zfsMountpoint

// Snapshot is one snapshot of a space's dataset.
type Snapshot struct {
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"createdAt"`
}

// Set is the snapshots of the dataset holding one space.
type Set struct {
	dir    string // <mountpoint>/.zfs/snapshot
	prefix string // the space root relative to the mountpoint, OS separators
}

// Find locates the snapshots of the dataset holding spaceRoot.
func Find(spaceRoot string) (*Set, error) {
	mount, ok := mountpointOf(spaceRoot)
	if !ok {
		return nil, ErrNone
	}
	dir := filepath.Join(mount, vfs.SnapshotDir, "snapshot")
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return nil, ErrNone
	}
	prefix, err := filepath.Rel(mount, spaceRoot)
	if err != nil || prefix == ".." || strings.HasPrefix(prefix, ".."+string(filepath.Separator)) {
		return nil, ErrNone
	}
	if prefix == "." {
		prefix = ""
	}
	return &Set{dir: dir, prefix: prefix}, nil
}

// List returns the snapshots, newest first. It mounts nothing.
func (s *Set) List() ([]Snapshot, error) {
	ents, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, fmt.Errorf("list snapshots: %w", err)
	}
	out := make([]Snapshot, 0, len(ents))
	for _, e := range ents {
		fi, err := e.Info()
		if err != nil || !fi.IsDir() {
			continue
		}
		out = append(out, Snapshot{Name: e.Name(), CreatedAt: fi.ModTime()})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].Name > out[j].Name
	})
	return out, nil
}

// Lookup returns the named snapshot. Names come from the client, so one is
// accepted only if it is among those listed, never joined onto a path first.
func (s *Set) Lookup(name string) (Snapshot, error) {
	if name == "" || strings.ContainsAny(name, "/\\\x00") || name == "." || name == ".." {
		return Snapshot{}, ErrNoSuchSnapshot
	}
	snaps, err := s.List()
	if err != nil {
		return Snapshot{}, err
	}
	for _, sn := range snaps {
		if sn.Name == name {
			return sn, nil
		}
	}
	return Snapshot{}, ErrNoSuchSnapshot
}

// View opens the space as it was in the named snapshot, read-only. Its
// listings hide .yf and .zfs like a live space's.
func (s *Set) View(name string) (*storage.Local, error) {
	sn, err := s.Lookup(name)
	if err != nil {
		return nil, err
	}
	b, err := storage.NewSnapshotView(filepath.Join(s.dir, sn.Name, s.prefix))
	if err != nil {
		return nil, classify(err)
	}
	return b, nil
}

// Copy is one distinct content of a file found in snapshots. Consecutive
// snapshots holding the same size and modification time are one Copy, so a
// file untouched for 200 hourly snapshots is one entry, not 200.
type Copy struct {
	// Snapshot is the newest snapshot holding this content; it is the one to
	// read the content from.
	Snapshot   string    `json:"snapshot"`
	SnapshotAt time.Time `json:"snapshotAt"`
	// Count is how many consecutive snapshots hold it.
	Count   int       `json:"count"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"modTime"`
}

// History is what the snapshots hold of one file.
type History struct {
	Copies []Copy `json:"copies"`
	// Partial is set when MaxHistorySnapshots or HistoryTimeout cut the
	// search short: older snapshots were not looked at.
	Partial bool `json:"partial,omitempty"`
	// Unreadable counts snapshots in which the file exists but this process
	// may not read it.
	Unreadable int `json:"unreadable,omitempty"`
}

// Live is the current state of a file, so that the snapshot copy identical
// to it is left out of its history. Exists false keeps every copy: the file
// was deleted, and every snapshot copy is an older content.
type Live struct {
	Exists  bool
	Size    int64
	ModTime time.Time
}

// History looks up one file, given as a cleaned virtual path, in every
// snapshot, newest first.
func (s *Set) History(ctx context.Context, rel string, live Live) (*History, error) {
	snaps, err := s.List()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, HistoryTimeout)
	defer cancel()

	h := &History{Copies: []Copy{}}
	name := filepath.Join(s.prefix, filepath.FromSlash(rel))
	for i, sn := range snaps {
		if i >= MaxHistorySnapshots || ctx.Err() != nil {
			h.Partial = true
			break
		}
		fi, err := s.lstat(sn.Name, name)
		switch {
		case err == nil:
		case errors.Is(err, ErrUnreachable):
			return nil, err
		case errors.Is(err, ErrNotInSnapshot), errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
			continue
		default:
			h.Unreadable++
			continue
		}
		if !fi.Mode().IsRegular() {
			continue
		}
		if n := len(h.Copies); n > 0 && h.Copies[n-1].Size == fi.Size() && h.Copies[n-1].ModTime.Equal(fi.ModTime()) {
			h.Copies[n-1].Count++
			continue
		}
		h.Copies = append(h.Copies, Copy{
			Snapshot: sn.Name, SnapshotAt: sn.CreatedAt, Count: 1,
			Size: fi.Size(), ModTime: fi.ModTime(),
		})
	}
	if live.Exists {
		kept := h.Copies[:0]
		for _, c := range h.Copies {
			if c.Size == live.Size && c.ModTime.Equal(live.ModTime) {
				continue
			}
			kept = append(kept, c)
		}
		h.Copies = kept
	}
	return h, nil
}

// lstat reads one entry of one snapshot through os.Root, so that a symlink
// in the snapshot cannot point the lookup elsewhere.
func (s *Set) lstat(snap, name string) (fs.FileInfo, error) {
	root, err := os.OpenRoot(filepath.Join(s.dir, snap))
	if err != nil {
		return nil, classify(err)
	}
	defer root.Close()
	// Not classified: ELOOP here is a symlink loop in the user's own files,
	// not a snapshot the container cannot mount.
	return root.Lstat(name)
}

func classify(err error) error {
	switch {
	case errors.Is(err, syscall.ELOOP):
		return fmt.Errorf("%w: %v", ErrUnreachable, err)
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("%w: %v", ErrNotInSnapshot, err)
	}
	return err
}
