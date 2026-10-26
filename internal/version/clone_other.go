//go:build !linux

package version

import (
	"errors"
	"os"
)

// Copy-on-write cloning is a Linux ioctl. Elsewhere the caller falls back to a
// plain copy, which is correct everywhere and only slower.
func cloneFile(in, out *os.File) error {
	return errors.ErrUnsupported
}
