//go:build !linux

package index

// On macOS and Windows the watcher uses FSEvents and ReadDirectoryChangesW
// rather than inotify, and there is no cheap equivalent of the statfs magic
// check. Assume the watcher works: the periodic scan is what guarantees
// correctness, so the cost of being wrong here is latency, not lost files.
func detectWatchSupport(string) WatchSupport {
	return WatchSupport{
		Reliable:   true,
		Filesystem: "unknown",
		Reason:     "filesystem detection is implemented for Linux only; assuming the watcher works",
	}
}
