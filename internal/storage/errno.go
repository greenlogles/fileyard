package storage

import (
	"errors"
	"syscall"
)

// isNotEmpty distinguishes "directory not empty" from other unlink failures so
// the API can return 409 rather than a generic 500. Linux reports ENOTEMPTY;
// some filesystems report EEXIST for the same condition.
func isNotEmpty(err error) bool {
	return errors.Is(err, syscall.ENOTEMPTY) || errors.Is(err, syscall.EEXIST)
}
