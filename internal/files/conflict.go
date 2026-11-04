package files

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"time"

	"github.com/greenlogles/fileyard/internal/storage"
	"github.com/greenlogles/fileyard/internal/vfs"
)

// The conflict protocol.
//
// Researched before choosing (SCOPE.md). Syncthing renames the loser to
// `.sync-conflict-<date>-<device>` automatically and propagates it, telling
// nobody; Nextcloud keeps the conflicted copy local and never uploads it;
// Dropbox uploads a conflicted copy so everyone sees it. The failure mode the
// automatic approaches share is silence -- conflicts accumulate unnoticed, and
// Syncthing can produce conflicts on conflicts.
//
// This server is authoritative and explicit instead. A client writes with the
// etag its edit was based on, and a write that would clobber someone else's
// change is refused. Resolution is then a deliberate second call, never
// something the server guesses on the client's behalf.
//
// Two things make that workable rather than merely strict:
//
//   - The refusal carries the server's current state -- etag, size, mtime, and
//     the content hash when it is known. A client can decide what to do without
//     a second round trip, and can discover that the "conflict" is two copies of
//     identical content, which is the common case after a restore or a copy
//     between machines and needs no resolution at all.
//   - `Fork` writes the client's version beside the server's under a
//     conflicted-copy name, chosen and reserved by the server. A client picking
//     its own name races every other client doing the same, and would have to
//     guess what is free.
//
// What the server never does is merge, pick a winner, or resolve silently.

// Conflict reports a write refused because the file changed since the client
// read it. It carries the server's current state so the client can decide in
// one round trip.
type Conflict struct {
	Path string
	// Current is the server's version, or nil when the file has since been
	// deleted -- which is itself a conflict worth reporting rather than
	// treating as a free create.
	Current *Entry
	// Hash is the server version's content hash when one is cached. Empty means
	// unknown, never "no hash": a client must not read it as proof of
	// difference.
	Hash string
}

func (c *Conflict) Error() string {
	return fmt.Sprintf("%s: %q", ErrConflict.Error(), c.Path)
}

// Unwrap lets callers keep matching on ErrConflict.
func (c *Conflict) Unwrap() error { return ErrConflict }

// newConflict builds the refusal, including the server's state.
func (s *Service) newConflict(ctx context.Context, spaceID, clean string, fi storage.FileInfo, exists bool) *Conflict {
	c := &Conflict{Path: clean}
	if !exists {
		return c
	}
	e := toEntry(fi)
	c.Current = &e
	// Cached only. Computing here would mean an expensive read on the failure
	// path of every conflicting write, which is the wrong place to spend it.
	if sum, err := s.idx.CachedHash(ctx, spaceID, clean); err == nil {
		c.Hash = sum
	}
	return c
}

// ConflictSuffix builds the name a conflicted copy is stored under.
//
// Readable rather than encoded, because a user finds these in a normal folder
// listing and has to work out what happened without documentation. The device
// name is the client's, since "which of my machines wrote this?" is the first
// question; it is sanitised because it arrives from a client and lands in a
// filename.
func ConflictSuffix(device string, when time.Time) string {
	device = sanitizeDevice(device)
	stamp := when.Format("2006-01-02")
	if device == "" {
		return fmt.Sprintf("(conflicted copy %s)", stamp)
	}
	return fmt.Sprintf("(conflicted copy from %s %s)", device, stamp)
}

// sanitizeDevice strips what must not reach a filename. vfs.CleanPath would
// reject these later anyway; catching them here means a client with an awkward
// hostname gets a usable filename instead of an error.
func sanitizeDevice(device string) string {
	device = strings.TrimSpace(device)
	if len(device) > 32 {
		device = device[:32]
	}
	var b strings.Builder
	prevDot := false
	for _, r := range device {
		switch {
		case r < 0x20, r == 0x7f: // control characters
		case strings.ContainsRune(`/\:*?"<>|`, r):
			b.WriteRune('-')
			prevDot = false
		case r == '.':
			// A run of dots collapses to one. Replacing separators above
			// already makes traversal impossible, but a filename containing
			// ".." reads like an escape attempt to anyone who finds it, and a
			// legitimate name like "laptop.local" keeps its single dots.
			if !prevDot {
				b.WriteRune(r)
			}
			prevDot = true
		default:
			b.WriteRune(r)
			prevDot = false
		}
	}
	return strings.Trim(strings.TrimSpace(b.String()), ".")
}

// Fork writes a client's version beside the server's, under a conflicted-copy
// name, and never touches the file already there.
//
// This is the deliberate resolution step: the client, having been refused and
// having seen what the server holds, says "keep both". The server chooses the
// name because it is the only party that can reserve it -- two clients forking
// the same file at the same moment would otherwise choose identically.
func (s *Service) Fork(ctx context.Context, spaceID, filePath string, r io.Reader, device string) (*Entry, error) {
	clean, err := vfs.CleanPath(filePath)
	if err != nil {
		return nil, err
	}
	if clean == "" {
		return nil, fmt.Errorf("%w: cannot write to the space root", ErrIsDir)
	}

	backend, err := s.spaces.Backend(ctx, spaceID)
	if err != nil {
		return nil, err
	}

	// Held across choosing the name and writing it, so a concurrent fork of the
	// same path cannot pick the name this one is about to take.
	defer s.lock(spaceID, clean)()

	target, err := s.freeConflictPath(ctx, backend, clean, device)
	if err != nil {
		return nil, err
	}
	// Write through the normal path so versioning, limits, hashing and indexing
	// all apply. The destination is new, so there is nothing to conflict with
	// and no etag to pass.
	return s.Write(ctx, spaceID, target, r, "")
}

// freeConflictPath finds an unused conflicted-copy name next to the original.
func (s *Service) freeConflictPath(ctx context.Context, backend storage.Backend, clean, device string) (string, error) {
	ext := path.Ext(clean)
	base := strings.TrimSuffix(clean, ext)
	suffix := ConflictSuffix(device, time.Now())

	candidate := fmt.Sprintf("%s %s%s", base, suffix, ext)
	if free, err := s.pathIsFree(ctx, backend, candidate); err != nil {
		return "", err
	} else if free {
		return candidate, nil
	}

	// Same file, same device, same day, more than once. Number them rather than
	// overwriting the earlier copy, which would destroy exactly the data this
	// whole mechanism exists to preserve.
	for i := 2; i < 1000; i++ {
		candidate = fmt.Sprintf("%s %s (%d)%s", base, suffix, i, ext)
		free, err := s.pathIsFree(ctx, backend, candidate)
		if err != nil {
			return "", err
		}
		if free {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("could not find a free conflicted-copy name for %q", clean)
}

func (s *Service) pathIsFree(ctx context.Context, backend storage.Backend, p string) (bool, error) {
	if _, err := vfs.CleanPath(p); err != nil {
		return false, err
	}
	_, err := backend.Stat(ctx, p)
	if errors.Is(err, storage.ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return false, mapStorageErr(err)
	}
	return false, nil
}
