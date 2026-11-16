package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenlogles/fileyard/clients/core"
	"github.com/greenlogles/fileyard/clients/ui"
)

// A server that answers enough for a client to sign in and sync an empty space.
func fakeServer(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/api/me"):
			json.NewEncoder(w).Encode(map[string]any{
				"user": map[string]any{"id": "u1", "email": "a@example.com"},
			})
		case strings.HasSuffix(r.URL.Path, "/changes"):
			json.NewEncoder(w).Encode(map[string]any{"cursor": 1, "changes": []any{}})
		case strings.HasSuffix(r.URL.Path, "/files"):
			json.NewEncoder(w).Encode(map[string]any{"entries": []any{}})
		default:
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(map[string]string{"error": "no route"})
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func signedInDaemon(t *testing.T) (*daemon, context.CancelFunc) {
	t.Helper()
	d, err := newDaemon(t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); d.Stop() })

	if err := d.SignIn(ctx, fakeServer(t), "fyd_test"); err != nil {
		t.Fatal(err)
	}
	d.Start(ctx)
	return d, cancel
}

// waitForState polls the status the UI reads, because the engine's first cycle
// is a goroutine and the test must not depend on how fast it gets there.
func waitForState(t *testing.T, d *daemon, mountID, want string) ui.MountView {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var last ui.MountView
	for time.Now().Before(deadline) {
		st, err := d.Status(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range st.Mounts {
			if m.ID != mountID {
				continue
			}
			last = m
			if m.State == want {
				return m
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("mount state = %q (%s), want %q", last.State, last.Detail, want)
	return last
}

func TestRunnerProgressIsVisibleAndFinishesIdle(t *testing.T) {
	r := &runner{state: "starting"}
	r.progress(core.Progress{Phase: "syncing", ItemsDone: 3, Total: 8, Current: "Photos/a.jpg"})
	s := r.status()
	if s.state != "syncing" || s.completed != 3 || s.total != 8 || s.current != "Photos/a.jpg" {
		t.Fatalf("progress status = %+v", s)
	}
	r.finish()
	s = r.status()
	if s.state != "idle" || s.detail != "3 items processed" {
		t.Fatalf("finished status = %+v", s)
	}
}

func TestVirtualMountRewalksMetadataAfterEveryRestart(t *testing.T) {
	virtual := mountForEngine(core.Mount{Mode: core.ModeVirtual, Synced: true, Cursor: 99})
	if virtual.Synced {
		t.Error("virtual mount kept stale in-memory tracking across a restart")
	}
	if virtual.Cursor != 99 {
		t.Error("forcing a metadata walk discarded the journal cursor")
	}
	syncMount := mountForEngine(core.Mount{Mode: core.ModeSync, Synced: true})
	if !syncMount.Synced {
		t.Error("ordinary sync mount was forced to redownload its tree")
	}
}

// Adding a folder must start syncing it there and then. Waiting for a restart
// is what the client did before there was a supervisor, and it looks exactly
// like a client that does not work.
func TestAddingAFolderStartsSyncingIt(t *testing.T) {
	d, _ := signedInDaemon(t)
	dir := filepath.Join(t.TempDir(), "Photos")

	if err := d.AddMount(context.Background(), ui.MountRequest{
		SpaceID: "sp1", LocalPath: dir, Mode: "sync",
	}); err != nil {
		t.Fatal(err)
	}
	st, _ := d.Status(context.Background())
	if len(st.Mounts) != 1 {
		t.Fatalf("mounts = %+v", st.Mounts)
	}
	waitForState(t, d, st.Mounts[0].ID, "idle")
}

// Online-only is Windows-only so far. A new one is refused when added, with
// the reason, rather than accepted and left looking configured.
func TestAVirtualMountIsRefusedWhereUnsupported(t *testing.T) {
	if virtualSupported() {
		t.Skip("online-only is supported on this platform")
	}
	d, _ := signedInDaemon(t)
	err := d.AddMount(context.Background(), ui.MountRequest{
		SpaceID: "sp1", LocalPath: filepath.Join(t.TempDir(), "Library"), Mode: "virtual",
	})
	if err == nil || !strings.Contains(err.Error(), "Windows") {
		t.Fatalf("err = %v, want a refusal that says why", err)
	}
	if st, _ := d.Status(context.Background()); len(st.Mounts) != 0 {
		t.Fatalf("a refused folder was stored: %+v", st.Mounts)
	}
}

// One already in the configuration -- carried over from a Windows machine --
// still says it is unavailable. Quietly doing nothing is what a user
// reports as "it does not sync".
func TestAVirtualMountSaysItIsUnavailable(t *testing.T) {
	if virtualSupported() {
		t.Skip("online-only is supported on this platform")
	}
	d, _ := signedInDaemon(t)
	m := core.Mount{ID: "m-virtual", SpaceID: "sp1", LocalPath: filepath.Join(t.TempDir(), "Library"), Mode: core.ModeVirtual}
	d.mu.Lock()
	d.cfg.Mounts = append(d.cfg.Mounts, m)
	d.mu.Unlock()
	d.reconcile(d.lifetime())

	view := waitForState(t, d, m.ID, "unavailable")
	if view.Detail == "" {
		t.Error("nothing told the user why the folder is not syncing")
	}
}

func TestRemovingAFolderStopsItsEngine(t *testing.T) {
	d, _ := signedInDaemon(t)
	if err := d.AddMount(context.Background(), ui.MountRequest{
		SpaceID: "sp1", LocalPath: filepath.Join(t.TempDir(), "Photos"), Mode: "sync",
	}); err != nil {
		t.Fatal(err)
	}
	st, _ := d.Status(context.Background())
	id := st.Mounts[0].ID
	waitForState(t, d, id, "idle")

	if err := d.RemoveMount(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if state, _ := d.runnerStatus(id); state != "stopped" {
		t.Errorf("the engine is still %q after the folder was removed", state)
	}
}

// Signing out stops everything. A client that kept syncing with a credential
// the user has just withdrawn is the worst kind of surprise.
func TestSigningOutStopsEveryEngine(t *testing.T) {
	d, _ := signedInDaemon(t)
	if err := d.AddMount(context.Background(), ui.MountRequest{
		SpaceID: "sp1", LocalPath: filepath.Join(t.TempDir(), "Photos"), Mode: "sync",
	}); err != nil {
		t.Fatal(err)
	}
	st, _ := d.Status(context.Background())
	id := st.Mounts[0].ID
	waitForState(t, d, id, "idle")

	if err := d.SignOut(context.Background()); err != nil {
		t.Fatal(err)
	}
	if state, _ := d.runnerStatus(id); state != "stopped" {
		t.Errorf("an engine is still %q after signing out", state)
	}
	// The folder itself is kept: signing out is usually about rotating a token.
	after, _ := d.Status(context.Background())
	if len(after.Mounts) != 1 {
		t.Errorf("signing out discarded the user's folders: %+v", after.Mounts)
	}
}

// Resync is the way out after a change was skipped: the folder forgets its
// journal position and walks the server again, and its problem list starts
// empty.
func TestResyncRestartsTheFolderWithAFreshWalk(t *testing.T) {
	d, _ := signedInDaemon(t)
	if err := d.AddMount(context.Background(), ui.MountRequest{
		SpaceID: "sp1", LocalPath: filepath.Join(t.TempDir(), "Photos"), Mode: "sync",
	}); err != nil {
		t.Fatal(err)
	}
	st, _ := d.Status(context.Background())
	id := st.Mounts[0].ID
	waitForState(t, d, id, "idle")

	d.runMu.Lock()
	old := d.runners[id]
	d.runMu.Unlock()
	old.addIssue(core.Issue{Kind: "skipped", Path: "x.txt", Message: "could not apply"})
	if st, _ := d.Status(context.Background()); len(st.Mounts[0].Issues) != 1 {
		t.Fatalf("issues = %+v, want the one recorded", st.Mounts[0].Issues)
	}

	if err := d.ResyncMount(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	d.runMu.Lock()
	fresh := d.runners[id]
	d.runMu.Unlock()
	if fresh == nil || fresh == old {
		t.Fatal("the folder's engine was not restarted")
	}
	view := waitForState(t, d, id, "idle")
	if len(view.Issues) != 0 {
		t.Errorf("issues survived the resync: %+v", view.Issues)
	}
	if !view.Synced {
		t.Error("the folder did not finish its fresh walk")
	}
	if err := d.ResyncMount(context.Background(), "no-such-folder"); err == nil {
		t.Error("resyncing an unknown folder succeeded")
	}
}
