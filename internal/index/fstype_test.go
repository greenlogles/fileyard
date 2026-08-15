package index

import (
	"runtime"
	"testing"
)

// A temp dir on a developer's or CI machine is on local storage (tmpfs or a
// normal disk filesystem), so the detector must not talk anyone out of the
// watcher there.
func TestDetectWatchSupportLocalTempDir(t *testing.T) {
	got := DetectWatchSupport(t.TempDir())
	if !got.Reliable {
		t.Fatalf("t.TempDir() reported unwatchable: fs=%q reason=%q", got.Filesystem, got.Reason)
	}
}

// A path that does not exist must not be fatal, and must not silently claim the
// watcher is broken -- the scan covers correctness either way.
func TestDetectWatchSupportMissingPath(t *testing.T) {
	got := DetectWatchSupport(t.TempDir() + "/does-not-exist")
	if !got.Reliable {
		t.Errorf("missing path reported unwatchable, want a benign assumption: %+v", got)
	}
	if runtime.GOOS == "linux" && got.Reason == "" {
		t.Error("want a reason explaining why the check could not be made")
	}
}

// Every negative verdict has to carry an actionable reason, since it is shown
// to an operator in the admin panel.
func TestUnwatchableCarriesReason(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("magic-number verdicts are Linux-only")
	}
	got := unwatchable("nfs", "inotify does not report remote changes")
	if got.Reliable {
		t.Error("unwatchable() returned Reliable")
	}
	if got.Filesystem == "" || got.Reason == "" {
		t.Errorf("incomplete verdict: %+v", got)
	}
}
