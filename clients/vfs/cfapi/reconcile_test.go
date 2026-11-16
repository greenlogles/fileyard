//go:build windows

package cfapi

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/greenlogles/fileyard/clients/vfs"
)

// newTestVolume builds a Volume rooted at a temp directory, bypassing
// RegisterSyncRoot/ConnectSyncRoot entirely -- Reconcile touches only v.root,
// v.items and the filesystem, none of which need a real Cloud Filter
// registration, so this runs as an ordinary Go test rather than requiring
// the manual, real-hardware setup the rest of this package still does.
func newTestVolume(t *testing.T) *Volume {
	t.Helper()
	v, err := New(t.TempDir(), "", "test", nil, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return v
}

func writeFile(t *testing.T, v *Volume, rel string, content []byte) os.FileInfo {
	t.Helper()
	native := v.native(rel)
	if err := os.MkdirAll(filepath.Dir(native), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(native, content, 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	fi, err := os.Stat(native)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	return fi
}

// TestReconcileReportsAPlainRenameAsASingleLocalRename is the regression
// case from the user report this test accompanies: a placeholder renamed
// locally while this backend's own NOTIFY_RENAME_COMPLETION either never
// fired or (per cfapi.go's own doc comment on that handler) came back with
// an empty SourcePath, so the only thing that ever notices the move is this
// periodic walk. Before pairLocalRenames existed, Reconcile reported that as
// an unrelated LocalDelete of the old path plus a LocalCreate of the new
// one -- which is why the original bug report showed the old path vanishing
// from the server successfully while the new path's upload failed outright
// ("Access to the cloud file is denied", reading a placeholder never fully
// downloaded from the SERVER, because push.go's create needs bytes to
// upload and this file had none locally). A single LocalRename instead goes
// through push.go's rename(), a metadata-only server Move that needs no
// local read at all.
func TestReconcileReportsAPlainRenameAsASingleLocalRename(t *testing.T) {
	v := newTestVolume(t)
	fi := writeFile(t, v, "photo-pile.jpeg", []byte("some bytes, not actually downloaded in the real bug"))

	v.mu.Lock()
	v.items["photo-pile.jpeg"] = vfs.Item{
		ID: "file-1", Path: "photo-pile.jpeg", Size: fi.Size(), ModTime: fi.ModTime(), ETag: "etag-1",
	}
	v.mu.Unlock()

	if err := os.Rename(v.native("photo-pile.jpeg"), v.native("photo-pile_2.jpeg")); err != nil {
		t.Fatalf("os.Rename: %v", err)
	}

	changes, err := v.Reconcile(context.Background())
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if len(changes) != 1 {
		t.Fatalf("Reconcile returned %d changes, want 1 rename: %+v", len(changes), changes)
	}
	got := changes[0]
	if got.Kind != vfs.LocalRename || got.Path != "photo-pile_2.jpeg" || got.OldPath != "photo-pile.jpeg" {
		t.Errorf("Reconcile = %+v, want a LocalRename photo-pile.jpeg -> photo-pile_2.jpeg", got)
	}
	if got.ID != "file-1" || got.ETag != "etag-1" {
		t.Errorf("Reconcile rename lost the tracked item's identity: %+v", got)
	}
}

// A directory rename is not paired -- only the files underneath are, each on
// their own size+mtime match, since a directory carries no content whose
// absence could ever be a problem the way a file's can.
func TestReconcileReportsADirectoryRenameAsDeleteAndCreatePlusAFilePair(t *testing.T) {
	v := newTestVolume(t)
	fi := writeFile(t, v, "Old/report.pdf", []byte("report contents"))

	v.mu.Lock()
	v.items["Old"] = vfs.Item{Path: "Old", IsDir: true}
	v.items["Old/report.pdf"] = vfs.Item{ID: "file-9", Path: "Old/report.pdf", Size: fi.Size(), ModTime: fi.ModTime()}
	v.mu.Unlock()

	if err := os.Rename(v.native("Old"), v.native("New")); err != nil {
		t.Fatalf("os.Rename: %v", err)
	}

	changes, err := v.Reconcile(context.Background())
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	var sawDirDelete, sawDirCreate, sawFileRename bool
	for _, c := range changes {
		switch {
		case c.Kind == vfs.LocalDelete && c.Path == "Old":
			sawDirDelete = true
		case c.Kind == vfs.LocalCreate && c.Path == "New" && c.IsDir:
			sawDirCreate = true
		case c.Kind == vfs.LocalRename && c.Path == "New/report.pdf" && c.OldPath == "Old/report.pdf":
			sawFileRename = true
		}
	}
	if !sawDirDelete || !sawDirCreate || !sawFileRename {
		t.Errorf("Reconcile = %+v, want Old deleted, New created, and report.pdf paired as a rename", changes)
	}
}

// A file's deletion and an unrelated new file's creation, with sizes that
// cannot possibly match, are reported separately rather than paired -- the
// pairing must not fire just because both are the only candidate of their
// kind in the batch.
func TestReconcileLeavesUnrelatedDifferentSizedFilesUnpaired(t *testing.T) {
	v := newTestVolume(t)
	fiA := writeFile(t, v, "a.bin", []byte("ten bytes!"))

	v.mu.Lock()
	v.items["a.bin"] = vfs.Item{ID: "file-a", Path: "a.bin", Size: fiA.Size(), ModTime: fiA.ModTime()}
	v.mu.Unlock()

	if err := os.Remove(v.native("a.bin")); err != nil {
		t.Fatalf("os.Remove: %v", err)
	}
	writeFile(t, v, "b.bin", []byte("a rather longer, entirely unrelated new file"))

	changes, err := v.Reconcile(context.Background())
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if len(changes) != 2 {
		t.Fatalf("Reconcile returned %d changes, want a separate delete and create: %+v", len(changes), changes)
	}
	var sawDelete, sawCreate bool
	for _, c := range changes {
		switch {
		case c.Kind == vfs.LocalDelete && c.Path == "a.bin":
			sawDelete = true
		case c.Kind == vfs.LocalCreate && c.Path == "b.bin":
			sawCreate = true
		}
	}
	if !sawDelete || !sawCreate {
		t.Errorf("Reconcile = %+v, want a.bin deleted and b.bin created, not paired as a rename", changes)
	}
}

// TestMarkSyncedAdoptsALocallyCreatedFolder is the case seen on real
// Windows: a folder made in Explorer is uploaded, then MarkSynced superseded
// the existing directory and failed with 0x800700B7, leaving it untracked so
// every later Reconcile reported it as new and failed again.
func TestMarkSyncedAdoptsALocallyCreatedFolder(t *testing.T) {
	v := newTestVolume(t)
	if err := os.Mkdir(v.native("New folder"), 0o755); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}

	changes, err := v.Reconcile(context.Background())
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if len(changes) != 1 || changes[0].Kind != vfs.LocalCreate || !changes[0].IsDir {
		t.Fatalf("first Reconcile = %+v, want one directory create", changes)
	}

	if err := v.MarkSynced(context.Background(), vfs.Item{Path: "New folder", IsDir: true}); err != nil {
		t.Fatalf("MarkSynced: %v", err)
	}
	changes, err = v.Reconcile(context.Background())
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if len(changes) != 0 {
		t.Fatalf("second Reconcile = %+v, want nothing", changes)
	}
}

// Seen on real Windows: the journal echoes this client's own rename back, and
// applying it again failed with "cannot find the file", stopping the mount.
func TestRenamePlaceholderAlreadyAppliedSucceeds(t *testing.T) {
	v := newTestVolume(t)
	writeFile(t, v, "new.txt", []byte("x"))
	v.items["old.txt"] = vfs.Item{ID: "f1", Path: "old.txt", Size: 1}

	if err := v.RenamePlaceholder(context.Background(), "f1", "old.txt", "new.txt"); err != nil {
		t.Fatalf("an already-applied rename failed: %v", err)
	}
	if _, ok := v.items["new.txt"]; !ok {
		t.Error("the tracking did not follow the rename")
	}
	if _, ok := v.items["old.txt"]; ok {
		t.Error("the old path is still tracked")
	}
}

func TestRenamePlaceholderOntoAnUntrackedFileKeepsBoth(t *testing.T) {
	v := newTestVolume(t)
	writeFile(t, v, "old.txt", []byte("server"))
	writeFile(t, v, "new.txt", []byte("mine"))
	v.items["old.txt"] = vfs.Item{ID: "f1", Path: "old.txt", Size: 6}
	var notices []vfs.Notice
	v.SetNotify(func(n vfs.Notice) { notices = append(notices, n) })

	if err := v.RenamePlaceholder(context.Background(), "f1", "old.txt", "new.txt"); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(v.native("new.txt")); string(got) != "server" {
		t.Errorf("new.txt = %q, want the renamed file", got)
	}
	if len(notices) != 1 {
		t.Fatalf("notices = %+v, want one", notices)
	}
	if got, _ := os.ReadFile(v.native(notices[0].Path)); string(got) != "mine" {
		t.Errorf("the local file was not kept at %q", notices[0].Path)
	}
}
