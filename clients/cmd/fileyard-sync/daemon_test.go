package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/greenlogles/fileyard/clients/core"
	"github.com/greenlogles/fileyard/clients/ui"
	"github.com/greenlogles/fileyard/clients/vfs"
)

// testVirtualVolume is enough of a virtual backend to verify the daemon's
// lifecycle policy without a Windows Cloud Filter installation.
type testVirtualVolume struct {
	uninstallCalls int
	uninstallErr   error
}

func (v *testVirtualVolume) Start(context.Context) error                       { return nil }
func (v *testVirtualVolume) Stop(context.Context) error                        { return nil }
func (v *testVirtualVolume) CreatePlaceholder(context.Context, vfs.Item) error { return nil }
func (v *testVirtualVolume) UpdatePlaceholder(context.Context, vfs.Item) error { return nil }
func (v *testVirtualVolume) RenamePlaceholder(context.Context, string, string, string) error {
	return nil
}
func (v *testVirtualVolume) RemovePlaceholder(context.Context, string) error    { return nil }
func (v *testVirtualVolume) SetPin(context.Context, string, vfs.PinState) error { return nil }
func (v *testVirtualVolume) Dehydrate(context.Context, string) error            { return nil }
func (v *testVirtualVolume) LocalChanges(context.Context) (<-chan vfs.LocalChange, error) {
	return nil, nil
}
func (v *testVirtualVolume) Uninstall(context.Context) error {
	v.uninstallCalls++
	return v.uninstallErr
}

func stoppedRunner(id string, volume vfs.Volume) *runner {
	done := make(chan struct{})
	close(done)
	return &runner{mountID: id, cancel: func() {}, done: done, volume: volume}
}

func testDaemon(t *testing.T) *daemon {
	t.Helper()
	d, err := newDaemon(t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// Adding a folder must create it. It used to only record the path, which left a
// mount pointing at nothing: the tray's Open folder handed that path to
// Explorer, and Explorer given a path that does not exist opens Documents
// without saying why -- so the client looked like it had synced somewhere else.
func TestAddMountCreatesTheFolder(t *testing.T) {
	d := testDaemon(t)
	dir := filepath.Join(t.TempDir(), "Photos")

	err := d.AddMount(context.Background(), ui.MountRequest{
		SpaceID: "sp1", LocalPath: dir, Mode: "sync",
	})
	if err != nil {
		t.Fatalf("AddMount: %v", err)
	}

	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("the folder was not created: %v", err)
	}
	if !info.IsDir() {
		t.Fatal("the mount path is not a directory")
	}
	if len(d.cfg.Mounts) != 1 || d.cfg.Mounts[0].LocalPath != dir {
		t.Errorf("stored mounts = %+v", d.cfg.Mounts)
	}
}

func TestRemovingAVirtualMountReleasesItsRegistration(t *testing.T) {
	d := testDaemon(t)
	const id = "virtual-mount"
	d.cfg.Mounts = []core.Mount{{ID: id, LocalPath: `C:\\Users\\alex\\Library`, Mode: core.ModeVirtual}}
	volume := &testVirtualVolume{}
	d.runners[id] = stoppedRunner(id, volume)

	if err := d.RemoveMount(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if volume.uninstallCalls != 1 {
		t.Fatalf("Uninstall calls = %d, want 1", volume.uninstallCalls)
	}
}

func TestSignOutReleasesVirtualMountRegistrations(t *testing.T) {
	d := testDaemon(t)
	const id = "virtual-mount"
	d.cfg = config{
		ServerURL: "https://files.example.test", Token: "fyd_test",
		Mounts: []core.Mount{{ID: id, LocalPath: `C:\\Users\\alex\\Library`, Mode: core.ModeVirtual}},
	}
	volume := &testVirtualVolume{}
	d.runners[id] = stoppedRunner(id, volume)

	if err := d.SignOut(context.Background()); err != nil {
		t.Fatal(err)
	}
	if volume.uninstallCalls != 1 {
		t.Fatalf("Uninstall calls = %d, want 1", volume.uninstallCalls)
	}
	if len(d.cfg.Mounts) != 1 {
		t.Fatalf("SignOut removed mount configuration: %+v", d.cfg.Mounts)
	}
}

func TestRemovingAVirtualMountReportsRegistrationCleanupFailure(t *testing.T) {
	d := testDaemon(t)
	const id = "virtual-mount"
	want := errors.New("Cloud Filter refused unregistration")
	d.cfg.Mounts = []core.Mount{{ID: id, LocalPath: `C:\\Users\\alex\\Library`, Mode: core.ModeVirtual}}
	d.runners[id] = stoppedRunner(id, &testVirtualVolume{uninstallErr: want})

	err := d.RemoveMount(context.Background(), id)
	if !errors.Is(err, want) {
		t.Fatalf("RemoveMount error = %v, want %v", err, want)
	}
}

// Nested parents too: a user typing a path two levels below their home should
// not have to create the middle one by hand first.
func TestAddMountCreatesParents(t *testing.T) {
	d := testDaemon(t)
	dir := filepath.Join(t.TempDir(), "FileYard", "Work", "Photos")

	if err := d.AddMount(context.Background(), ui.MountRequest{
		SpaceID: "sp1", LocalPath: dir, Mode: "sync",
	}); err != nil {
		t.Fatalf("AddMount: %v", err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("the folder tree was not created: %v", err)
	}
}

// An existing folder is adopted, not refused. Pointing a mount at a directory
// that already holds files is the normal way to start syncing what you have.
func TestAddMountAcceptsAnExistingFolder(t *testing.T) {
	d := testDaemon(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "already-here.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := d.AddMount(context.Background(), ui.MountRequest{
		SpaceID: "sp1", LocalPath: dir, Mode: "sync",
	}); err != nil {
		t.Fatalf("AddMount on an existing folder: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "already-here.txt")); err != nil {
		t.Errorf("adding a mount disturbed what was already there: %v", err)
	}
}

func TestAddMountRefusesAFile(t *testing.T) {
	d := testDaemon(t)
	file := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	err := d.AddMount(context.Background(), ui.MountRequest{
		SpaceID: "sp1", LocalPath: file, Mode: "sync",
	})
	if err == nil {
		t.Fatal("a plain file was accepted as a mount folder")
	}
	if len(d.cfg.Mounts) != 0 {
		t.Error("the mount was stored despite the failure")
	}
}

// A relative path is refused rather than resolved. Launched from Explorer or a
// login item, the working directory is somewhere the user has never heard of,
// and the folder would silently appear there.
func TestAddMountRefusesARelativePath(t *testing.T) {
	d := testDaemon(t)

	err := d.AddMount(context.Background(), ui.MountRequest{
		SpaceID: "sp1", LocalPath: "Photos", Mode: "sync",
	})
	if err == nil {
		t.Fatal("a relative path was accepted")
	}
	if !strings.Contains(err.Error(), "full path") {
		t.Errorf("the message does not tell the user what to do instead: %v", err)
	}
	if _, statErr := os.Stat("Photos"); statErr == nil {
		os.Remove("Photos")
		t.Error("a folder was created next to the binary")
	}
}

func TestResolveLocalPathExpandsHome(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~ is not a Windows convention")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home directory here")
	}

	got, err := resolveLocalPath("~/FileYard/Photos")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home, "FileYard", "Photos"); got != want {
		t.Errorf("resolveLocalPath(~/FileYard/Photos) = %q, want %q", got, want)
	}
}

// The same folder twice would mean two mounts writing one directory, each
// undoing the other, and the result looks like corruption rather than like a
// misconfiguration.
func TestAddMountRefusesADuplicateFolder(t *testing.T) {
	d := testDaemon(t)
	dir := t.TempDir()
	req := ui.MountRequest{SpaceID: "sp1", LocalPath: dir, Mode: "sync"}

	if err := d.AddMount(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if err := d.AddMount(context.Background(), req); err == nil {
		t.Fatal("the same folder was mounted twice")
	}
}

func TestTailLines(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "log")

	if _, err := tailLines(path, 10); !os.IsNotExist(err) {
		t.Errorf("a missing log gave %v, want a not-exist error", err)
	}

	var b strings.Builder
	for i := 0; i < 50; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := tailLines(path, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 5 {
		t.Fatalf("got %d lines, want 5", len(got))
	}
	if got[0] != "line 45" || got[4] != "line 49" {
		t.Errorf("wrong tail: %q", got)
	}

	// Asking for more than there is returns what there is, not an error.
	got, err = tailLines(path, 500)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 50 {
		t.Errorf("got %d lines, want all 50", len(got))
	}
}

// A log larger than the read window must not be loaded whole, and the partial
// first line inside the window must be dropped rather than shown as a fragment.
func TestTailLinesReadsOnlyTheEndOfALargeFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")

	var b strings.Builder
	line := strings.Repeat("x", 200)
	for i := 0; b.Len() < tailWindow*2; i++ {
		fmt.Fprintf(&b, "%06d %s\n", i, line)
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := tailLines(path, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("got %d lines, want 3", len(got))
	}
	all := strings.Split(strings.TrimRight(b.String(), "\n"), "\n")
	if got[2] != all[len(all)-1] {
		t.Errorf("last line = %q, want %q", got[2], all[len(all)-1])
	}
	for _, l := range got {
		if len(l) != len(all[0]) {
			t.Errorf("a truncated line came back: %q", l)
		}
	}
}

func TestLogsReportsAMissingFileWithoutFailing(t *testing.T) {
	d := testDaemon(t)

	view, err := d.Logs(context.Background(), 10)
	if err != nil {
		t.Fatalf("Logs on a client with no log file: %v", err)
	}
	if view.Path == "" {
		t.Error("the view carries no path, so a user cannot find the file themselves")
	}
	if len(view.Lines) == 0 {
		t.Error("the page would show an empty box with no explanation")
	}
}

// A pause survives a restart, and folders that would otherwise read as idle
// or busy say they are paused; an error is still shown as one.
func TestPauseIsRememberedAndShown(t *testing.T) {
	dir := t.TempDir()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	d, err := newDaemon(dir, log)
	if err != nil {
		t.Fatal(err)
	}
	d.cfg.Mounts = []core.Mount{{ID: "a", Synced: true}, {ID: "b", Synced: true}}
	busy := stoppedRunner("a", nil)
	busy.state = "syncing"
	broken := stoppedRunner("b", nil)
	broken.state = "error"
	d.runners["a"], d.runners["b"] = busy, broken

	if err := d.SetPaused(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	st, _ := d.Status(context.Background())
	if !st.Paused {
		t.Error("Status.Paused = false after pausing")
	}
	if got := st.Mounts[0].State; got != "paused" {
		t.Errorf("syncing folder state = %q, want paused", got)
	}
	if got := st.Mounts[1].State; got != "error" {
		t.Errorf("failed folder state = %q, want error", got)
	}

	again, err := newDaemon(dir, log)
	if err != nil {
		t.Fatal(err)
	}
	if !again.cfg.Paused || !again.paused.Load() {
		t.Error("the pause was not remembered across a restart")
	}
}
