//go:build linux || darwin

package disk

import (
	"os"
	"syscall"
)

// Free reports the bytes available to this user and the filesystem's total.
//
// Bavail rather than Bfree: the difference is the reserved blocks only root may
// use, and reporting those as free tells an unprivileged server it has room it
// cannot actually write into.
//
// The field widths differ between platforms -- Bsize is int64 on Linux and
// uint32 on macOS -- so both are converted rather than assumed.
func Free(path string) (free, total int64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	return int64(st.Bavail) * int64(st.Bsize), int64(st.Blocks) * int64(st.Bsize), nil
}

// Device identifies the filesystem holding path, so that two folders on one
// disk are not reported twice.
func Device(path string) (uint64, bool) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return uint64(st.Dev), true
}
