//go:build linux

package snapshot

import (
	"path/filepath"
	"syscall"
)

const magicZFS = 0x2FC12FC1

// zfsMountpoint returns the mountpoint of the ZFS dataset holding path.
//
// Every dataset has its own device number, so the mountpoint is the highest
// ancestor that still shares path's device. Deciding by device rather than by
// looking for .zfs on the way up matters when a dataset is nested inside
// another: the parent's snapshots do not contain the child's files.
func zfsMountpoint(path string) (string, bool) {
	var fs syscall.Statfs_t
	if err := syscall.Statfs(path, &fs); err != nil || uint32(fs.Type) != magicZFS {
		return "", false
	}
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		return "", false
	}
	dir := path
	for {
		parent := filepath.Dir(dir)
		if parent == dir {
			return dir, true
		}
		var pst syscall.Stat_t
		if err := syscall.Stat(parent, &pst); err != nil || pst.Dev != st.Dev {
			return dir, true
		}
		dir = parent
	}
}
