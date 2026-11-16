package cfapi

import (
	"testing"
	"time"

	"github.com/greenlogles/fileyard/clients/vfs"
)

type fakeDisk map[string]observation

func (d fakeDisk) stat(rel string) (observation, bool) {
	o, ok := d[rel]
	return o, ok
}

func readyPaths(s []settled) []string {
	var out []string
	for _, r := range s {
		out = append(out, r.rel)
	}
	return out
}

func TestSettlerWaitsForAFileToStopChanging(t *testing.T) {
	t0 := time.Unix(1_800_000_000, 0)
	disk := fakeDisk{"movie.mkv": {size: 100, modTime: t0}}
	s := newSettler()
	s.observe("movie.mkv")

	// Still growing: never ready, however many ticks pass.
	for i := 0; i < 5; i++ {
		disk["movie.mkv"] = observation{size: int64(200 + i*100), modTime: t0.Add(time.Duration(i) * time.Second)}
		if got := s.tick(disk.stat); len(got) != 0 {
			t.Fatalf("tick %d while growing reported %v", i, readyPaths(got))
		}
	}

	// Stopped. The last tick above already saw the final size once, so it is
	// ready on the settleObservations-th identical observation.
	for i := 2; i < settleObservations; i++ {
		if got := s.tick(disk.stat); len(got) != 0 {
			t.Fatalf("reported after %d identical observations, want %d", i, settleObservations)
		}
	}
	got := s.tick(disk.stat)
	if len(got) != 1 || got[0].rel != "movie.mkv" || got[0].obs.size != 600 {
		t.Fatalf("got %+v, want movie.mkv at its final size", got)
	}
	if n := s.pendingCount(); n != 0 {
		t.Fatalf("%d paths still pending after reporting", n)
	}
}

func TestSettlerRestartsTheCountOnANewEvent(t *testing.T) {
	disk := fakeDisk{"a.txt": {size: 1}}
	s := newSettler()
	s.observe("a.txt")
	for i := 1; i < settleObservations; i++ {
		s.tick(disk.stat)
	}
	// A write that left size and time alone (NTFS updates the directory
	// entry lazily) still restarts the wait.
	s.observe("a.txt")
	if got := s.tick(disk.stat); len(got) != 0 {
		t.Fatalf("reported %v straight after a new event", readyPaths(got))
	}
}

func TestSettlerReportsFoldersAtOnceAndDropsVanishedPaths(t *testing.T) {
	disk := fakeDisk{"New folder": {isDir: true}}
	s := newSettler()
	s.observe("New folder")
	s.observe("gone.txt")
	got := s.tick(disk.stat)
	if len(got) != 1 || got[0].rel != "New folder" {
		t.Fatalf("got %v, want only the folder", readyPaths(got))
	}
	if n := s.pendingCount(); n != 0 {
		t.Fatalf("%d paths still pending; a vanished file should be dropped", n)
	}
}

func TestSettlerIgnoresExcludedNames(t *testing.T) {
	s := newSettler()
	for _, rel := range []string{"report.pdf.crdownload", "report.pdf.part", "~$budget.xlsx", "sub/Thumbs.db"} {
		s.observe(rel)
	}
	if n := s.pendingCount(); n != 0 {
		t.Fatalf("%d excluded paths became pending", n)
	}
}

func TestSettlerReportsTheSameStateOnce(t *testing.T) {
	s := newSettler()
	o := observation{size: 5, modTime: time.Unix(1_800_000_000, 0)}
	if !s.firstReport("a.txt", o) {
		t.Fatal("first report refused")
	}
	if s.firstReport("a.txt", o) {
		t.Fatal("an unchanged file was reported twice before its upload was recorded")
	}
	o.size = 6
	if !s.firstReport("a.txt", o) {
		t.Fatal("a further edit was not reported")
	}
	s.settledInItems("a.txt")
	if !s.firstReport("a.txt", o) {
		t.Fatal("not reported again after the recorded state caught up")
	}
}

func TestLocalChangeFor(t *testing.T) {
	t0 := time.Unix(1_800_000_000, 0)
	tracked := vfs.Item{Path: "a.txt", ID: "f1", ETag: "e1", Size: 10, ModTime: t0}
	tests := []struct {
		name     string
		obs      observation
		prev     vfs.Item
		tracked  bool
		wantOK   bool
		wantKind vfs.LocalChangeKind
		wantDir  bool
	}{
		{"new file", observation{size: 3}, vfs.Item{}, false, true, vfs.LocalCreate, false},
		{"new folder", observation{isDir: true}, vfs.Item{}, false, true, vfs.LocalCreate, true},
		{"known folder", observation{isDir: true}, vfs.Item{IsDir: true}, true, false, 0, false},
		{"unchanged file", observation{size: 10, modTime: t0.Add(time.Second)}, tracked, true, false, 0, false},
		{"edited file", observation{size: 11, modTime: t0}, tracked, true, true, vfs.LocalModify, false},
		{"touched file", observation{size: 10, modTime: t0.Add(time.Minute)}, tracked, true, true, vfs.LocalModify, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, ok := localChangeFor("a.txt", tt.obs, tt.prev, tt.tracked)
			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tt.wantOK)
			}
			if !ok {
				return
			}
			if c.Kind != tt.wantKind || c.IsDir != tt.wantDir {
				t.Fatalf("got %+v", c)
			}
			if c.Kind == vfs.LocalModify && (c.ID != "f1" || c.ETag != "e1") {
				t.Fatalf("a modify must carry the recorded ID and ETag for If-Match, got %+v", c)
			}
		})
	}
}
