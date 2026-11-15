//go:build linux || darwin

package space

import (
	"errors"
	"path/filepath"
	"syscall"

	"github.com/greenlogles/fileyard/internal/vfs"
)

// mountReadOnly reports whether path is on a read-only mount. ST_RDONLY on
// Linux and MNT_RDONLY on macOS are both bit 0; the field's width differs, so
// it is widened rather than assumed.
func mountReadOnly(path string) bool {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return false
	}
	return uint64(st.Flags)&1 != 0
}

// treeWritable reports whether this process can create the sidecar in path:
// the folder itself and any part of .yf that already exists, since a .yf left
// behind by a root-run server blocks writes as surely as a root-owned folder.
// access(2) checks the real uid, which is the effective one here -- the
// entrypoint drops privileges with su-exec, which sets both.
func treeWritable(path string) bool {
	const wx = 0x2 | 0x1 // W_OK | X_OK
	if syscall.Access(path, wx) != nil {
		return false
	}
	side := filepath.Join(path, vfs.SidecarDir)
	for _, p := range []string{side, filepath.Join(side, "tmp"), filepath.Join(side, "trash"), filepath.Join(side, "thumbs")} {
		err := syscall.Access(p, wx)
		if err != nil && !errors.Is(err, syscall.ENOENT) {
			return false
		}
	}
	return true
}
