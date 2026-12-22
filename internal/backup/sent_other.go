//go:build !linux

package backup

import "errors"

func sentBytes(int) (map[uint32]uint64, error) {
	return nil, errors.New("upload speed is measured on Linux only")
}
