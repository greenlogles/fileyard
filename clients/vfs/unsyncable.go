package vfs

import (
	"runtime"
	"strings"
)

// windowsReserved are device names Windows refuses to open regardless of
// extension. A file with one of these names is legal on the server (which
// may run on Linux) and can arrive in a tree synced from elsewhere.
var windowsReserved = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true,
	"COM5": true, "COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true,
	"LPT5": true, "LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

// UnsyncableReason explains why name -- valid on the server -- cannot be
// created on this machine's filesystem, or returns "" if it is fine.
//
// Deliberately a port of internal/vfs.UnsyncableReason rather than a shared
// import: clients/ is its own Go module (CLAUDE.md), and the two copies stay
// in step because both cover the same two-OS union, not because one calls
// the other. The server's copy is decorative -- a warning badge next to a
// file the browser can still open regardless. This one is load-bearing: the
// engine skips a file this flags rather than trying to write it, because
// os.Rename onto a colon in a name returns "the parameter is incorrect" on
// Windows and every retry after that fails exactly the same way forever.
//
// Gated by runtime.GOOS at the call site, not in here: a Linux client has no
// reason to reject a colon in a name ext4 is perfectly happy with.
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

// LocalNamingRestricted reports whether this machine's OS is one
// UnsyncableReason's rules apply to. Linux is excluded on purpose: its
// filesystems accept every character UnsyncableReason flags.
//
// A var, not a func, so a test can swap it for a fixed answer -- the
// engine's own tests run on whatever OS CI happens to be, and the behaviour
// this gates must be exercised there too, not only on a real Windows box.
var LocalNamingRestricted = func() bool {
	return runtime.GOOS == "windows" || runtime.GOOS == "darwin"
}
