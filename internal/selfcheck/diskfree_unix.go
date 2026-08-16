//go:build linux || darwin

package selfcheck

import "syscall"

// diskFree reports the bytes available to this user and the filesystem's total.
//
// Bavail rather than Bfree: the difference is the reserved blocks only root may
// use, and reporting those as free tells an unprivileged server it has room it
// cannot actually write into.
//
// The field widths differ between platforms -- Bsize is int64 on Linux and
// uint32 on macOS -- so both are converted rather than assumed.
func diskFree(path string) (free, total int64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	return int64(st.Bavail) * int64(st.Bsize), int64(st.Blocks) * int64(st.Bsize), nil
}
