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

func cloneFile(in, out *os.File) error {
	// FICLONE takes the source descriptor by value, not a pointer to it,
	// despite the _IOW encoding of the request number.
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, out.Fd(), uintptr(ficlone), in.Fd())
	if errno != 0 {
		return errno
	}
	return nil
}
