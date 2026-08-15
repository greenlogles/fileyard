//go:build linux

package index

import (
	"fmt"
	"syscall"
)

// Magic numbers from statfs(2). Only the ones we actually rule on are listed;
// anything unrecognised is treated as local, because the scan is the
// correctness guarantee either way and a false "unwatchable" only costs some
// unnecessary polling.
const (
	magicNFS     = 0x6969
	magicSMB     = 0x517B
	magicCIFS    = 0xFF534D42
	magicSMB2    = 0xFE534D42
	magicFUSE    = 0x65735546
	magic9P      = 0x01021997
	magicOverlay = 0x794C7630
	magicCeph    = 0x00C36400
	magicAFS     = 0x5346414F
	magicGFS2    = 0x01161970
	magicOCFS2   = 0x7461636F
)

func detectWatchSupport(path string) WatchSupport {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		// Not knowing is not a reason to disable the watcher: the periodic scan
		// still covers correctness, and the watcher costs little if it works.
		return WatchSupport{
			Reliable:   true,
			Filesystem: "unknown",
			Reason:     fmt.Sprintf("could not stat the filesystem (%v); assuming local", err),
		}
	}
	// Type is int64 on most arches and int32 on 32-bit ones.
	return classify(int64(st.Type))
}

// classify maps a statfs magic number to a verdict. Split out from the syscall
// so it can be tested against every filesystem we rule on, rather than against
// whichever one the test machine happens to provide.
func classify(fstype int64) WatchSupport {
	switch fstype {
	case magicNFS:
		return unwatchable("nfs", "inotify does not report changes made by other NFS clients or on the server")
	case magicSMB, magicCIFS, magicSMB2:
		return unwatchable("smb/cifs", "inotify does not report changes made by other SMB clients or on the server")
	case magicCeph:
		return unwatchable("ceph", "inotify does not report changes made by other cluster clients")
	case magicAFS:
		return unwatchable("afs", "inotify does not report changes made by other AFS clients")
	case magicGFS2:
		return unwatchable("gfs2", "inotify does not report changes made by other cluster nodes")
	case magicOCFS2:
		return unwatchable("ocfs2", "inotify does not report changes made by other cluster nodes")
	case magic9P:
		return unwatchable("9p", "inotify does not see changes made on the host side of a 9p share")
	case magicFUSE:
		// Covers sshfs, rclone mounts, MergerFS, and similar. Some FUSE
		// filesystems do forward events; most do not, and we cannot tell which
		// from here.
		return unwatchable("fuse", "most FUSE filesystems (sshfs, rclone, mergerfs) do not deliver inotify events for remote changes")
	case magicOverlay:
		// Watchable, unlike the network filesystems above. overlayfs delivers
		// events for changes made through the mount, and in a container nothing
		// else can reach that storage -- so the case the network filesystems
		// fail at does not arise here.
		//
		// It gets a warning instead, for a different problem: data written to
		// the container's own writable layer disappears when the container is
		// removed. That is worth saying loudly and has nothing to do with
		// watching.
		return WatchSupport{
			Reliable:   true,
			Filesystem: "overlayfs",
			Warning: "this looks like a container's own writable layer rather than a mounted volume; " +
				"anything stored here is lost when the container is removed",
		}
	}

	return WatchSupport{Reliable: true, Filesystem: "local"}
}

func unwatchable(fs, reason string) WatchSupport {
	return WatchSupport{Reliable: false, Filesystem: fs, Reason: reason}
}
