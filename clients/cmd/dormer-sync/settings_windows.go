//go:build windows

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"time"

	"github.com/greenlogles/dormer/clients/ui"
	webview "github.com/moxcomic/go-webview"
	"github.com/moxcomic/go-webview/embedded"
)

// openSettings launches a separate UI-only invocation of this executable.
// The daemon keeps owning the tray and background sync loop, while the child
// owns WebView2's main-thread event loop. Closing the window therefore never
// stops sync, and a second invocation simply opens another settings window.
func openSettings(_ context.Context, dir, _, _ string) error {
	cmd := exec.Command(os.Args[0], "--desktop-ui", "--config", dir)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start desktop settings: %w", err)
	}
	return cmd.Process.Release()
}

// runDesktopUI is the UI-only process. It connects to the existing local
// control server rather than constructing a second daemon, so it has exactly
// the same authenticated API and troubleshooting data as the former browser
// page without competing for the sync configuration or Cloud Filter root.
func runDesktopUI(dir string) error {
	if embedded.Err != nil {
		return fmt.Errorf("prepare desktop window: %w", embedded.Err)
	}

	endpoint, err := ui.DialConfig(dir)
	if err != nil {
		return fmt.Errorf("find running sync client: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	alive := endpoint.Alive(ctx)
	cancel()
	if !alive {
		return fmt.Errorf("the sync client is not running")
	}

	w, err := webview.New(false)
	if err != nil {
		return fmt.Errorf("create desktop settings window: %w", err)
	}
	defer w.Destroy()
	w.SetTitle("Dormer Sync")
	w.SetSize(960, 760, webview.HintNone)
	w.Navigate(endpoint.URL() + "/#" + endpoint.Token())
	w.Run()
	return nil
}
