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

// relFromVolumePath converts a CF_CALLBACK_INFO NormalizedPath -- absolute
// from the volume root, backslash-separated, no drive letter -- into a
// mount-relative slash path, given rootVol (the mount root's own
// volume-relative path, forward-slashed).
func relFromVolumePath(normalized, rootVol string) (string, error) {
	if normalized == "" {
		return "", errors.New("empty NormalizedPath")
	}
	p := strings.ReplaceAll(normalized, "\\", "/")
	if p == rootVol {
		return "", nil // the mount root itself
	}
	// A plain TrimPrefix would let a sibling directory that merely shares
	// this one as a string prefix (dormer-abc123-old vs dormer-abc123)
	// through as though it were inside the mount -- the same class of bug
	// descend's own "/" boundary check exists to prevent.
	rest, ok := strings.CutPrefix(p, rootVol+"/")
	if !ok {
		return "", fmt.Errorf("path %q is not under mount root %q", normalized, rootVol)
	}
	return rest, nil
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
