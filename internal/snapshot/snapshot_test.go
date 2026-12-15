package snapshot

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// fakeDataset builds <tmp>/ds/.zfs/snapshot/<name>/... and makes Find treat
// <tmp>/ds as a ZFS mountpoint. Snapshots are given in creation order.
type fakeDataset struct {
	mount string
	base  time.Time
}

func newFakeDataset(t *testing.T) *fakeDataset {
	t.Helper()
	mount := filepath.Join(t.TempDir(), "ds")
	if err := os.MkdirAll(filepath.Join(mount, ".zfs", "snapshot"), 0o755); err != nil {
		t.Fatal(err)
	}
	prev := mountpointOf
	mountpointOf = func(p string) (string, bool) {
		if p == mount || filepath.Dir(p) == mount {
			return mount, true
		}
		return "", false
	}
	t.Cleanup(func() { mountpointOf = prev })
	return &fakeDataset{mount: mount, base: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)}
}

// snap creates a snapshot holding files (path -> content, mtime offset in hours).
func (d *fakeDataset) snap(t *testing.T, name string, age int, files map[string]fileSpec) {
	t.Helper()
	dir := filepath.Join(d.mount, ".zfs", "snapshot", name)
	for p, f := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(f.body), 0o644); err != nil {
			t.Fatal(err)
		}
		mt := d.base.Add(time.Duration(f.hour) * time.Hour)
		if err := os.Chtimes(full, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	created := d.base.Add(time.Duration(age) * 24 * time.Hour)
	if err := os.Chtimes(dir, created, created); err != nil {
		t.Fatal(err)
	}
}

type fileSpec struct {
	body string
	hour int
}

func TestFind(t *testing.T) {
	d := newFakeDataset(t)

	set, err := Find(d.mount)
	if err != nil || set.prefix != "" {
		t.Fatalf("Find(mountpoint) = %+v, %v; want empty prefix", set, err)
	}
	set, err = Find(filepath.Join(d.mount, "alex"))
	if err != nil || set.prefix != "alex" {
		t.Fatalf("Find(mountpoint/alex) = %+v, %v; want prefix alex", set, err)
	}
	if _, err := Find(t.TempDir()); !errors.Is(err, ErrNone) {
		t.Errorf("Find(not zfs) error = %v, want ErrNone", err)
	}

	// A dataset whose .zfs/snapshot is missing is not trusted to have any.
	os.RemoveAll(filepath.Join(d.mount, ".zfs"))
	if _, err := Find(d.mount); !errors.Is(err, ErrNone) {
		t.Errorf("Find(no .zfs) error = %v, want ErrNone", err)
	}
}

func TestListNewestFirstAndLookup(t *testing.T) {
	d := newFakeDataset(t)
	d.snap(t, "monthly-1", 0, nil)
	d.snap(t, "weekly-2", 29, nil)
	d.snap(t, "monthly-2", 30, nil)
	set, err := Find(d.mount)
	if err != nil {
		t.Fatal(err)
	}
	snaps, err := set.List()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range snaps {
		names = append(names, s.Name)
	}
	if got, want := names, []string{"monthly-2", "weekly-2", "monthly-1"}; len(got) != 3 ||
		got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Fatalf("List names = %v, want %v", got, want)
	}

	for _, bad := range []string{"", ".", "..", "../ds", "weekly-2/x", `a\b`, "missing", "a\x00b"} {
		if _, err := set.Lookup(bad); !errors.Is(err, ErrNoSuchSnapshot) {
			t.Errorf("Lookup(%q) error = %v, want ErrNoSuchSnapshot", bad, err)
		}
	}
	if sn, err := set.Lookup("weekly-2"); err != nil || sn.Name != "weekly-2" {
		t.Errorf("Lookup(weekly-2) = %+v, %v", sn, err)
	}
}

func TestHistory(t *testing.T) {
	d := newFakeDataset(t)
	// Space root is ds/alex. a.txt: v1 in the two oldest, v2 in the next,
	// absent from the newest (deleted, then recreated live as v3).
	d.snap(t, "s1", 1, map[string]fileSpec{"alex/a.txt": {"v1", 1}})
	d.snap(t, "s2", 2, map[string]fileSpec{"alex/a.txt": {"v1", 1}})
	d.snap(t, "s3", 3, map[string]fileSpec{"alex/a.txt": {"v2--", 50}})
	d.snap(t, "s4", 4, map[string]fileSpec{"alex/other.txt": {"x", 1}})

	set, err := Find(filepath.Join(d.mount, "alex"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	h, err := set.History(ctx, "a.txt", Live{Exists: true, Size: 9, ModTime: d.base.Add(99 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if len(h.Copies) != 2 || h.Partial || h.Unreadable != 0 {
		t.Fatalf("History = %+v, want 2 copies", h)
	}
	if c := h.Copies[0]; c.Snapshot != "s3" || c.Size != 4 || c.Count != 1 {
		t.Errorf("newest copy = %+v, want s3 size 4", c)
	}
	if c := h.Copies[1]; c.Snapshot != "s2" || c.Count != 2 || c.Size != 2 {
		t.Errorf("older copy = %+v, want s2 holding it in 2 snapshots", c)
	}

	// The copy identical to the live file is not history.
	h, err = set.History(ctx, "a.txt", Live{Exists: true, Size: 4, ModTime: d.base.Add(50 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if len(h.Copies) != 1 || h.Copies[0].Snapshot != "s2" {
		t.Errorf("History with live = v2: %+v, want only s2", h.Copies)
	}

	// A deleted file keeps every copy.
	h, _ = set.History(ctx, "a.txt", Live{})
	if len(h.Copies) != 2 {
		t.Errorf("History of a deleted file: %d copies, want 2", len(h.Copies))
	}

	// Never in any snapshot: empty, not an error.
	h, err = set.History(ctx, "nope/b.txt", Live{})
	if err != nil || len(h.Copies) != 0 {
		t.Errorf("History(never existed) = %+v, %v", h, err)
	}
}

func TestHistoryIsCutShortNotSilentlyComplete(t *testing.T) {
	d := newFakeDataset(t)
	d.snap(t, "s1", 1, map[string]fileSpec{"a.txt": {"v1", 1}})
	set, _ := Find(d.mount)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	h, err := set.History(ctx, "a.txt", Live{})
	if err != nil {
		t.Fatal(err)
	}
	if !h.Partial {
		t.Errorf("History with an expired deadline: Partial = false, want true")
	}
}

// A snapshot is attacker-shaped input like any other tree: a symlink in it
// must not be followed out of it.
func TestHistoryDoesNotFollowSymlinksOut(t *testing.T) {
	d := newFakeDataset(t)
	outside := filepath.Join(t.TempDir(), "secret.txt")
	os.WriteFile(outside, []byte("secret"), 0o644)
	d.snap(t, "s1", 1, nil)
	dir := filepath.Join(d.mount, ".zfs", "snapshot", "s1")
	if err := os.Symlink(outside, filepath.Join(dir, "link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(outside), filepath.Join(dir, "linkdir")); err != nil {
		t.Fatal(err)
	}
	set, _ := Find(d.mount)
	for _, p := range []string{"link.txt", "linkdir/secret.txt"} {
		h, err := set.History(context.Background(), p, Live{})
		if err != nil {
			t.Fatalf("History(%s): %v", p, err)
		}
		if len(h.Copies) != 0 {
			t.Errorf("History(%s) followed a symlink out of the snapshot: %+v", p, h.Copies)
		}
	}

	v, err := set.View("s1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Open(context.Background(), "linkdir/secret.txt", 0, -1); err == nil {
		t.Error("View opened a file through a symlink that leaves the snapshot")
	}
}

func TestView(t *testing.T) {
	d := newFakeDataset(t)
	d.snap(t, "s1", 1, map[string]fileSpec{
		"alex/docs/a.txt":        {"v1", 1},
		"alex/.yf/trash/x.txt":   {"x", 1},
		"alex/.zfs/nested/y.txt": {"y", 1},
	})
	d.snap(t, "s0", 0, map[string]fileSpec{"bob/b.txt": {"b", 1}})
	set, err := Find(filepath.Join(d.mount, "alex"))
	if err != nil {
		t.Fatal(err)
	}
	v, err := set.View("s1")
	if err != nil {
		t.Fatal(err)
	}
	ents, err := v.List(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 1 || ents[0].Name != "docs" {
		t.Errorf("View root lists %+v, want only docs (.yf and .zfs hidden)", ents)
	}
	if _, err := v.Create(context.Background(), "new.txt"); err == nil {
		t.Error("View accepted a write")
	}

	if _, err := set.View("s0"); !errors.Is(err, ErrNotInSnapshot) {
		t.Errorf("View of a snapshot older than the folder: %v, want ErrNotInSnapshot", err)
	}
	if _, err := set.View("../s1"); !errors.Is(err, ErrNoSuchSnapshot) {
		t.Errorf("View(../s1) = %v, want ErrNoSuchSnapshot", err)
	}
}

func TestClassifyELOOPAsUnreachable(t *testing.T) {
	err := classify(&fs.PathError{Op: "openat", Path: "x", Err: syscall.ELOOP})
	if !errors.Is(err, ErrUnreachable) {
		t.Errorf("classify(ELOOP) = %v, want ErrUnreachable", err)
	}
}
