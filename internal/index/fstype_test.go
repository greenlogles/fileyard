package index

import (
	"runtime"
	"testing"
)

// DetectWatchSupport must not crash or return an empty verdict for a real path.
//
// Deliberately not asserting *which* verdict: the answer depends on the machine
// running the test. CI runs in a container where t.TempDir() is on overlayfs,
// and an assertion that the temp dir is watchable was really an assertion about
// the test environment. The classification itself is covered below, where the
// filesystem type is an input rather than an accident.
func TestDetectWatchSupportReturnsAVerdict(t *testing.T) {
	for _, path := range []string{t.TempDir(), t.TempDir() + "/does-not-exist"} {
		got := DetectWatchSupport(path)
		if got.Filesystem == "" {
			t.Errorf("DetectWatchSupport(%q) returned no filesystem name: %+v", path, got)
		}
		if !got.Reliable && got.Reason == "" {
			t.Errorf("DetectWatchSupport(%q) says unwatchable without a reason", path)
		}
	}
}

// A missing path must not be treated as unwatchable: the periodic scan covers
// correctness either way, so the benign assumption is the right one.
func TestDetectWatchSupportMissingPath(t *testing.T) {
	got := DetectWatchSupport(t.TempDir() + "/nope")
	if !got.Reliable {
		t.Errorf("missing path reported unwatchable: %+v", got)
	}
}

func TestClassify(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("magic-number classification is Linux-only")
	}

	tests := []struct {
		name     string
		fstype   int64
		reliable bool
		wantFS   string
		warns    bool
	}{
		// Network and cluster filesystems: inotify reports this machine's own
		// writes but nothing another client does, which is the case the watcher
		// exists for.
		{"nfs", magicNFS, false, "nfs", false},
		{"smb", magicSMB, false, "smb/cifs", false},
		{"cifs", magicCIFS, false, "smb/cifs", false},
		{"smb2", magicSMB2, false, "smb/cifs", false},
		{"ceph", magicCeph, false, "ceph", false},
		{"afs", magicAFS, false, "afs", false},
		{"gfs2", magicGFS2, false, "gfs2", false},
		{"ocfs2", magicOCFS2, false, "ocfs2", false},
		{"9p", magic9P, false, "9p", false},
		{"fuse", magicFUSE, false, "fuse", false},

		// overlayfs delivers events for changes made through the mount, and in
		// a container nothing else can reach that storage. It is watchable, but
		// warns about a different problem: the data is not on a volume.
		{"overlayfs", magicOverlay, true, "overlayfs", true},

		// ext4, and anything else not named above.
		{"ext4", 0xEF53, true, "local", false},
		{"btrfs", 0x9123683E, true, "local", false},
		{"tmpfs", 0x01021994, true, "local", false},
		{"zfs", 0x2FC12FC1, true, "local", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := classify(tt.fstype)
			if got.Reliable != tt.reliable {
				t.Errorf("Reliable = %v, want %v", got.Reliable, tt.reliable)
			}
			if got.Filesystem != tt.wantFS {
				t.Errorf("Filesystem = %q, want %q", got.Filesystem, tt.wantFS)
			}
			if !got.Reliable && got.Reason == "" {
				t.Error("an unwatchable verdict must explain itself: it is shown to an operator")
			}
			if (got.Warning != "") != tt.warns {
				t.Errorf("Warning = %q, want warning: %v", got.Warning, tt.warns)
			}
		})
	}
}
