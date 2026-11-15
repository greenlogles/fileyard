//go:build linux || darwin

package space

import "syscall"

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
