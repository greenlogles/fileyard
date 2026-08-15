package index

// WatchSupport is the verdict on whether a filesystem watcher can be trusted
// for a given directory.
//
// The question matters because the failure mode is silent and asymmetric. On an
// NFS mount, inotify reports changes this kernel makes through the mount but
// says nothing about changes made by another client or on the server -- which
// is precisely the case a homelab watcher exists for. An install would appear
// to work while never noticing a file dropped in over rsync from another box.
//
// This is also why the support check is a static filesystem-type test rather
// than a runtime probe. Writing a temp file and waiting for the event would
// report success on NFS, because the process's own write does generate a local
// event. The probe would confirm exactly the case that is not in question.
type WatchSupport struct {
	// Reliable reports whether out-of-band changes will actually be seen.
	Reliable bool
	// Filesystem is a short name for logs and the admin panel.
	Filesystem string
	// Reason explains a negative verdict in terms an operator can act on.
	Reason string
	// Warning is advice worth surfacing even when the watcher is fine. It is
	// separate from Reason so that "your data is in the wrong place" is never
	// conflated with "the watcher cannot work here".
	Warning string
}

// DetectWatchSupport inspects the filesystem holding path.
//
// A negative verdict never disables indexing, only the watcher: the periodic
// scan remains the correctness guarantee, and on unwatchable storage it becomes
// the only mechanism, which is why its interval is configurable.
func DetectWatchSupport(path string) WatchSupport { return detectWatchSupport(path) }
