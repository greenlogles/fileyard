package cfapi

// Path-safety and path-translation logic, deliberately kept free of any
// Windows-only import so it can be unit-tested on any GOOS -- a NormalizedPath
// or an engine-supplied item path is just a string, and the bugs that matter
// here (an escaped mount folder, a mis-mapped rename) are string bugs, not
// syscall bugs. cfapi.go (windows-only) calls these as thin wrappers.

import (
	"errors"
	"fmt"
	"path"
	"strings"
	"sync"
	"time"
)

// cleanRelPath turns a mount-relative path from the engine into a safe
// relative path -- the same defense diskfs.clean applies and for the same
// reason: the engine's paths ultimately come from the server, and a check
// made only by the sender is not a check.
//
// isAbs is injected rather than calling filepath.IsAbs directly so this
// function's behavior does not depend on the host running the test: a
// Windows absolute path can start with a drive letter, which filepath.IsAbs
// only recognizes as absolute when GOOS is windows. Passing a
// windows-semantics checker here (see isWindowsAbs) makes the test suite
// exercise the real defense regardless of what OS runs it.
func cleanRelPath(p string, isAbs func(string) bool) (string, error) {
	p = strings.TrimPrefix(strings.ReplaceAll(p, "\\", "/"), "/")
	if p == "" {
		return "", nil
	}
	if strings.ContainsRune(p, 0) {
		return "", fmt.Errorf("cfapi: path %q contains a NUL", p)
	}
	cleaned := path.Clean(p)
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") || isAbs(cleaned) {
		return "", fmt.Errorf("cfapi: path %q escapes the mount folder", p)
	}
	if cleaned == "." {
		return "", nil
	}
	return cleaned, nil
}

// isWindowsAbs reports whether p is absolute under Windows path rules: a
// drive letter ("C:/...") or a UNC-style leading slash. Unlike
// filepath.IsAbs, this is not conditional on the host GOOS, because
// cleanRelPath's job is to defend a Windows filesystem no matter what
// platform built the binary that happens to be running this check.
func isWindowsAbs(p string) bool {
	if strings.HasPrefix(p, "/") {
		return true
	}
	if len(p) >= 2 && p[1] == ':' {
		c := p[0]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			return true
		}
	}
	return false
}

// relFromNormalizedPath converts CF_CALLBACK_INFO.NormalizedPath into a
// mount-relative slash path. Despite its name, NormalizedPath is not relative
// to the volume: Windows documents it as a full path with the volume's
// non-persistent device name (for example,
// \Device\HarddiskVolume3\Users\alex\FileYard\report.pdf). rootNormalized
// must be the mount root in that same namespace, obtained from
// GetFinalPathNameByHandle with VOLUME_NAME_NT.
func relFromNormalizedPath(normalized, rootNormalized string) (string, error) {
	if normalized == "" {
		return "", errors.New("empty NormalizedPath")
	}
	p := strings.ReplaceAll(normalized, "\\", "/")
	root := strings.ReplaceAll(rootNormalized, "\\", "/")
	if strings.EqualFold(p, root) {
		return "", nil // the mount root itself
	}
	// A plain TrimPrefix would let a sibling directory that merely shares
	// this one as a string prefix (fileyard-abc123-old vs fileyard-abc123)
	// through as though it were inside the mount -- the same class of bug
	// descend's own "/" boundary check exists to prevent.
	prefix := root + "/"
	if len(p) < len(prefix) || !strings.EqualFold(p[:len(prefix)], prefix) {
		return "", fmt.Errorf("path %q is not under mount root %q", normalized, rootNormalized)
	}
	return p[len(prefix):], nil
}

// relFromVolumePath converts RENAME_COMPLETION.SourcePath (which Windows
// documents as a full path relative to the volume) into a mount-relative
// slash path. Unlike CF_CALLBACK_INFO.NormalizedPath, it does not include the
// volume device name.
func relFromVolumePath(sourcePath, rootVol string) (string, error) {
	if sourcePath == "" {
		return "", errors.New("empty volume-relative path")
	}
	p := strings.ReplaceAll(sourcePath, "\\", "/")
	root := strings.ReplaceAll(rootVol, "\\", "/")
	if strings.EqualFold(p, root) {
		return "", nil
	}
	prefix := root + "/"
	if len(p) < len(prefix) || !strings.EqualFold(p[:len(prefix)], prefix) {
		return "", fmt.Errorf("path %q is not under mount root %q", sourcePath, rootVol)
	}
	return p[len(prefix):], nil
}

// placeholderMaxFileIdentityLength is CF_PLACEHOLDER_MAX_FILE_IDENTITY_LENGTH
// (4KB), the documented cap on CF_PLACEHOLDER_CREATE_INFO.FileIdentity.
const placeholderMaxFileIdentityLength = 4096

// fileIdentity builds the blob passed as CF_PLACEHOLDER_CREATE_INFO.FileIdentity.
// Microsoft's documentation calls this required for files (not directories),
// but Nextcloud's shipping cfapiwrapper.cpp sets it for both, using its
// local database row id -- this package has no such id at creation time, so
// id (the server's vfs.Item.ID when known) is preferred and rel (the
// mount-relative path) is the fallback, which is enough to make the field
// non-empty and stable across the ensureParents synthetic-directory path,
// where no server item exists yet. Never returns a blob over the documented
// 4KB cap -- rel is already bounded by ordinary path length limits in
// practice, but the truncation is here so a pathological path fails loudly
// as a short identity rather than as an out-of-spec CfCreatePlaceholders
// call.
func fileIdentity(id, rel string) []byte {
	s := id
	if s == "" {
		s = rel
	}
	b := []byte(s)
	if len(b) > placeholderMaxFileIdentityLength {
		b = b[:placeholderMaxFileIdentityLength]
	}
	return b
}

// selfOpWindow bounds how long a mark left by selfOps.mark suppresses the
// matching notify callback. Bounded rather than permanent so a notification
// that never arrives -- the op failed after marking, or arrived under a path
// this package did not predict -- does not silently suppress a later,
// genuine user edit at the same path forever.
const selfOpWindow = 30 * time.Second

// selfOps tracks paths this backend is itself renaming, removing, or
// otherwise touching through an opened handle (RenamePlaceholder,
// RemovePlaceholder, updateAndDehydrate, Dehydrate, SetPin), so the
// corresponding NOTIFY_*_COMPLETION callback -- which cannot tell "this
// package did it" from "the user did it," since both go through the same
// os.Rename/os.RemoveAll/CreateFile machinery the OS observes identically --
// is not fed back to the engine as a local edit and pushed to the server a
// second time.
//
// GOOS-independent by construction, like the rest of this file, so it has
// its own test suite that does not need a Windows machine.
type selfOps struct {
	mu     sync.Mutex
	marked map[string]time.Time
}

func newSelfOps() *selfOps {
	return &selfOps{marked: map[string]time.Time{}}
}

// mark records that rel is about to change through this package's own code,
// not the user's.
func (s *selfOps) mark(rel string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.marked[rel] = time.Now()
}

// consume reports whether rel was marked recently, and clears the mark
// either way: a hit is consumed once, so it does not suppress a second,
// unrelated change at the same path later.
func (s *selfOps) consume(rel string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.marked[rel]
	delete(s.marked, rel)
	return ok && time.Since(t) < selfOpWindow
}

// renameMatchTolerance is how close two modTimes must be to count as the
// same file for pairLocalRenames. A plain NTFS rename does not touch
// modtime at all, so this exists only to absorb the same round-trip slop
// Reconcile's own unchanged-file check tolerates (prev.ModTime comes from
// the server, info.ModTime from NTFS), not to catch anything looser.
const renameMatchTolerance = 2 * time.Second

// renameCandidate is one half of a potential local rename that Reconcile's
// walk saw appear or disappear between two passes, with just enough to match
// it against its counterpart on the other side.
type renameCandidate struct {
	rel     string
	size    int64
	modTime time.Time
}

func (c renameCandidate) matches(o renameCandidate) bool {
	if c.size != o.size || c.size == 0 {
		return false
	}
	diff := c.modTime.Sub(o.modTime)
	if diff < 0 {
		diff = -diff
	}
	return diff < renameMatchTolerance
}

// pairLocalRenames matches paths a walk found gone against paths it found
// newly present, by size and modtime -- the same restraint internal/index's
// own pairRenames applies server-side, and for the same reason (see
// CLAUDE.md: "the guess is deliberately timid"). It exists specifically for
// Reconcile (cfapi.go), whose plain before/after walk otherwise reports a
// local rename as a delete of the old path plus a create of the new one.
// That split is merely wasteful for diskfs's ordinary files, but for a
// placeholder it can be worse than wasteful: the create half must read the
// file's bytes to upload it, and a placeholder the user never fully
// downloaded has no local bytes to read -- its only content lives on the
// server, under the very path the delete half just removed. Left unpaired,
// the delete destroys the one copy that exists and the create can never
// succeed. Pairing them into a single rename instead means push.go routes it
// through a metadata-only server Move, which needs no local read at all.
//
// A match counts only when it is unique on both sides: exactly one deleted
// candidate fits a given created one, and exactly one created candidate fits
// that deleted one back. An ambiguous size+mtime is left as a plain
// delete-and-create rather than guessed at, because guessing wrong here does
// not cost a re-download the way it would for diskfs -- it silently attaches
// one file's identity to another's content.
//
// GOOS-independent by construction, like the rest of this file, so it has its
// own test suite that does not need a Windows machine.
func pairLocalRenames(deleted, created []renameCandidate) map[string]string {
	renamed := make(map[string]string, len(created)) // created rel -> deleted rel
	for _, c := range created {
		var match *renameCandidate
		for i := range deleted {
			d := deleted[i]
			if !c.matches(d) {
				continue
			}
			if match != nil {
				match = nil // ambiguous on the deleted side
				break
			}
			match = &deleted[i]
		}
		if match == nil {
			continue
		}
		unique := true
		for _, other := range created {
			if other.rel == c.rel {
				continue
			}
			if other.matches(*match) {
				unique = false
				break
			}
		}
		if unique {
			renamed[c.rel] = match.rel
		}
	}
	return renamed
}

// descend maps a path under from to the same position under to, and reports
// false for a path not under from at all -- the separator check is what
// stops a rename of "Docs" from swallowing "Docs2".
func descend(p, from, to string) (string, bool) {
	if p == from {
		return to, true
	}
	if rest, ok := strings.CutPrefix(p, from+"/"); ok {
		return to + "/" + rest, true
	}
	return "", false
}
