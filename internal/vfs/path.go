// Package vfs handles the translation between client-supplied virtual paths and
// real filesystem paths. Every path that arrives from an HTTP request, a WebDAV
// call, or a zip manifest must pass through CleanPath before it touches disk.
//
// See CLAUDE.md: path handling is security-critical and the mirrored on-disk
// layout means a traversal bug writes directly into another user's space.
package vfs

import (
	"errors"
	"fmt"

	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// SidecarDir is the per-space directory holding trash, thumbnails, and upload
// temp files. It is never visible to clients in any listing, search result, zip
// download, or WebDAV response.
const SidecarDir = ".yf"

// SnapshotDir is the directory ZFS adds at the root of every dataset to expose
// its snapshots. It is withheld like the sidecar, at any depth, because a
// dataset nested inside a space has its own: with snapdir=visible a scan would
// otherwise index every file once per snapshot.
const SnapshotDir = ".zfs"

// MaxPathBytes bounds a full virtual path. Most filesystems cap a single
// component at 255 bytes; this caps the whole path so a client cannot force
// unbounded allocation with a pathological nesting depth.
const MaxPathBytes = 4096

// MaxNameBytes bounds a single path component, matching the common ext4/APFS
// per-component limit.
const MaxNameBytes = 255

var (
	ErrEmptyPath     = errors.New("empty path")
	ErrPathTooLong   = errors.New("path too long")
	ErrNameTooLong   = errors.New("path component too long")
	ErrTraversal     = errors.New("path escapes the space root")
	ErrControlChar   = errors.New("path contains a control character")
	ErrReservedName  = errors.New("path refers to a reserved directory (.yf or .zfs)")
	ErrTrailingSpace = errors.New("path component has a trailing space or dot")
)

// CleanPath validates and canonicalizes a client-supplied virtual path.
//
// The returned path is slash-separated, relative, NFC-normalized, and free of
// "." and ".." segments. The empty string denotes the space root and is returned
// for inputs like "/" or ".".
//
// Unicode normalization matters more than it looks: macOS clients transmit
// decomposed forms (NFD), so "café" typed in Finder and "café" typed in Chrome
// are different byte sequences and would otherwise create two sibling files that
// render identically. Everything is stored NFC.
func CleanPath(p string) (string, error) {
	if len(p) > MaxPathBytes {
		return "", ErrPathTooLong
	}

	// Reject NUL and control characters before any other processing: they can
	// truncate a C string in a syscall and confuse anything downstream that
	// logs or renders the path.
	for _, r := range p {
		if r == 0 {
			return "", fmt.Errorf("%w: NUL", ErrControlChar)
		}
		if unicode.IsControl(r) {
			return "", fmt.Errorf("%w: %U", ErrControlChar, r)
		}
	}

	// Normalize separators before inspecting segments so a Windows-style
	// "..\..\etc" cannot slip past the traversal check.
	p = strings.ReplaceAll(p, "\\", "/")
	p = norm.NFC.String(p)

	if strings.HasPrefix(p, "/") {
		// Tolerate a leading slash from URL-shaped input: it means "space root",
		// not "filesystem root". Strip it rather than rejecting, but only one
		// level, so "//etc" still normalizes through path.Clean below.
		p = strings.TrimPrefix(p, "/")
	}

	// Resolve segments manually rather than with path.Clean. Clean("/"+"..")
	// yields "/", which would silently turn a traversal attempt into a request
	// for the space root instead of an error. Tracking depth lets an attempt to
	// ascend above the root be rejected outright, which is both safer and much
	// easier to reason about when auditing.
	var segs []string
	for _, seg := range strings.Split(p, "/") {
		switch seg {
		case "", ".":
			continue // collapse "a//b" and "a/./b"
		case "..":
			if len(segs) == 0 {
				return "", ErrTraversal
			}
			segs = segs[:len(segs)-1]
			continue
		}
		segs = append(segs, seg)
	}

	if len(segs) == 0 {
		return "", nil // space root
	}

	for _, seg := range segs {
		if len(seg) > MaxNameBytes {
			return "", fmt.Errorf("%w: %q", ErrNameTooLong, truncate(seg))
		}
		if seg == SidecarDir || seg == SnapshotDir {
			return "", ErrReservedName
		}
		// Trailing spaces and dots are legal on Linux but silently stripped by
		// Windows, which makes such files impossible to open from a mapped
		// drive. Reject on create so the tree stays portable.
		if strings.HasSuffix(seg, " ") || strings.HasSuffix(seg, ".") {
			return "", fmt.Errorf("%w: %q", ErrTrailingSpace, seg)
		}
	}

	return strings.Join(segs, "/"), nil
}

// IsHidden reports whether a path should be withheld from clients: the sidecar
// directory, a ZFS snapshot directory, and anything beneath either. Callers filter with
// this at the lowest level — the scanner and the directory lister — rather than
// in each HTTP handler, so a new endpoint cannot accidentally expose it.
func IsHidden(p string) bool {
	if p == SidecarDir || strings.HasPrefix(p, SidecarDir+"/") {
		return true
	}
	return p == SnapshotDir || strings.HasPrefix(p, SnapshotDir+"/") ||
		strings.HasSuffix(p, "/"+SnapshotDir) || strings.Contains(p, "/"+SnapshotDir+"/")
}

// windowsReserved are device names that Windows refuses to open regardless of
// extension. Files with these names are legal on Linux and may already exist in
// a tree the user rsynced in, so they are reported rather than rejected.
var windowsReserved = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true,
	"COM5": true, "COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true,
	"LPT5": true, "LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

// UnsyncableReason explains why a name that is valid on this server cannot be
// represented on a Windows or macOS client, or returns "" if it is portable.
// The UI surfaces this as a warning badge; it never blocks access.
func UnsyncableReason(name string) string {
	base := name
	if i := strings.IndexByte(base, '.'); i > 0 {
		base = base[:i]
	}
	if windowsReserved[strings.ToUpper(base)] {
		return "reserved device name on Windows"
	}
	if strings.HasSuffix(name, " ") || strings.HasSuffix(name, ".") {
		return "trailing space or dot is stripped by Windows"
	}
	if strings.ContainsAny(name, `:*?"<>|`) {
		return `contains a character Windows forbids (: * ? " < > |)`
	}
	return ""
}

// Join composes a validated parent path with a single child component. It exists
// so callers never reach for filepath.Join on user input, which would happily
// resolve a "../" child.
func Join(parent, child string) (string, error) {
	if strings.ContainsAny(child, `/\`) {
		return "", fmt.Errorf("%w: child component contains a separator", ErrTraversal)
	}
	// "." and ".." are not names. Without this, Join("Photos", "..") would
	// resolve to the space root and report success, which reads as a valid
	// result to every caller and quietly retargets the operation.
	if child == "." || child == ".." {
		return "", fmt.Errorf("%w: %q is not a name", ErrTraversal, child)
	}
	if child == "" {
		return "", ErrEmptyPath
	}
	if parent == "" {
		return CleanPath(child)
	}
	return CleanPath(parent + "/" + child)
}

func truncate(s string) string {
	if len(s) <= 32 {
		return s
	}
	return s[:32] + "..."
}
