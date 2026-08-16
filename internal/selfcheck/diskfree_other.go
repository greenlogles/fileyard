//go:build !linux && !darwin

package selfcheck

import "errors"

// diskFree has no portable implementation here.
//
// Windows would need GetDiskFreeSpaceEx through golang.org/x/sys/windows, which
// is a dependency for one advisory check on a platform this server is not
// deployed to -- it ships as a Linux container and a Linux binary. The caller
// downgrades an error to a warning, so a build for another platform still runs
// and simply does not report free space.
func diskFree(string) (free, total int64, err error) {
	return 0, 0, errors.New("not supported on this platform")
}
