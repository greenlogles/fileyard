//go:build linux

package version

import (
	"os"
	"syscall"
)

// FICLONE asks the kernel for a copy-on-write clone: the new file shares the
// old one's blocks until either side is written, so it costs almost nothing and
// is still fully independent. btrfs, XFS with reflink, and OpenZFS 2.2+ support
// it; ext4 does not.
//
// The value is _IOW(0x94, 9, int), spelled out rather than pulled from
// golang.org/x/sys so this stays a stdlib-only tree.
const ficlone = 0x40049409

func cloneFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	fi, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fi.Mode().Perm())
	if err != nil {
		return err
	}
	defer out.Close()

	// FICLONE takes the source descriptor by value, not a pointer to it,
	// despite the _IOW encoding of the request number.
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, out.Fd(), uintptr(ficlone), in.Fd())
	if errno != 0 {
		out.Close()
		os.Remove(dst)
		return errno
	}
	return out.Close()
}
