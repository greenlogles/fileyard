//go:build cgo && (linux || windows)

package main

import (
	"context"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/test"

	"github.com/greenlogles/fileyard/clients/ui"
)

// windowState serves the settings window through the real control server, so
// the window is tested over the same HTTP calls it makes in use.
type windowState struct {
	ui.State // methods the window does not call in these tests panic
	status   ui.StatusReport
	spaces   []ui.SpaceView
}

func (f *windowState) Status(context.Context) (ui.StatusReport, error) { return f.status, nil }
func (f *windowState) Spaces(context.Context) ([]ui.SpaceView, error)  { return f.spaces, nil }
func (f *windowState) Logs(context.Context, int) (ui.LogView, error) {
	return ui.LogView{Path: "/tmp/fileyard-sync.log", Lines: []string{"time=... level=INFO msg=\"fileyard-sync started\""}}, nil
}

func startWindow(t *testing.T, st *windowState) *settingsApp {
	t.Helper()
	srv, err := ui.New(st, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Stop(context.Background()) })

	a := test.NewTempApp(t)
	s := newSettingsApp(ui.Dial(ui.Endpoint{URL: srv.URL(), Token: srv.Token()}))
	s.build(a)
	s.w.Resize(fyne.NewSize(900, 680))
	s.refresh()
	return s
}

// waitFor polls cond on the UI goroutine until it holds.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		ok := false
		fyne.DoAndWait(func() { ok = cond() })
		if ok {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// capture writes the window to FILEYARD_UI_CAPTURE/<name>.png when that is
// set, for looking at the layout without a display.
func capture(t *testing.T, s *settingsApp, name string) {
	dir := os.Getenv("FILEYARD_UI_CAPTURE")
	if dir == "" {
		return
	}
	var img = s.w.Canvas().Capture()
	f, err := os.Create(filepath.Join(dir, name+".png"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
}

func TestSettingsWindowSignedOutOffersBrowserSignIn(t *testing.T) {
	s := startWindow(t, &windowState{})
	waitFor(t, "the signed-out status", func() bool { return s.status.Text == "Not connected." })
	if !s.signInBox.Visible() || s.signedInBox.Visible() {
		t.Fatal("signed out, but the sign-in form is not the one shown")
	}
	capture(t, s, "account-signed-out")
}

func TestSettingsWindowOffersSetupWithEditableDestinations(t *testing.T) {
	st := &windowState{
		status: ui.StatusReport{SignedIn: true, Account: "dev@example.com", ServerURL: "https://files.example.com",
			DefaultFolder: filepath.Join(t.TempDir(), "FileYard")},
		spaces: []ui.SpaceView{{ID: "s1", Name: "Photos", Role: "owner"}, {ID: "s2", Name: "Shared - Alex AI", Role: "editor"}},
	}
	s := startWindow(t, st)
	waitFor(t, "the spaces", func() bool { return len(s.spaceViews) == 2 })
	waitFor(t, "the setup dialog", func() bool { return s.setupShown && len(s.w.Canvas().Overlays().List()) > 0 })
	capture(t, s, "setup")

	fyne.DoAndWait(func() {
		for _, o := range s.w.Canvas().Overlays().List() {
			o.Hide()
		}
		if !s.signedInBox.Visible() || s.signInBox.Visible() {
			t.Error("signed in, but the sign-in form is still shown")
		}
	})
	capture(t, s, "account-signed-in")
}

func TestSettingsWindowShowsFolderProgress(t *testing.T) {
	st := &windowState{
		status: ui.StatusReport{SignedIn: true, Account: "dev@example.com", ServerURL: "https://files.example.com",
			Mounts: []ui.MountView{
				{ID: "m1", SpaceName: "Shared - Alex AI", LocalPath: "/home/you/FileYard/Shared - Alex AI", Mode: "sync",
					State: "syncing", Detail: "downloading", Completed: 6, Total: 15, Current: "photos/IMG_0001.jpg"},
				{ID: "m2", SpaceName: "Photos", Prefix: "2026", LocalPath: "/home/you/FileYard/Photos", Mode: "sync", State: "idle",
					Issues: []ui.IssueView{{Kind: "conflict", Path: "a.txt", Message: "kept both"}}},
			}},
		spaces: []ui.SpaceView{{ID: "s1", Name: "Photos", Role: "owner"}},
	}
	s := startWindow(t, st)
	waitFor(t, "the folder list", func() bool { return len(s.mountViews) == 2 && s.selected == 0 })
	fyne.DoAndWait(func() {
		if s.progress.Value != 6 || s.progress.Max != 15 {
			t.Errorf("progress %v of %v, want 6 of 15", s.progress.Value, s.progress.Max)
		}
		s.w.Content().(*container.AppTabs).SelectIndex(1)
	})
	capture(t, s, "folders")
}
