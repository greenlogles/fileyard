//go:build cgo && (linux || windows)

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"time"
)

// nativeStartGrace is how long a freshly started settings window has to
// fail before the browser page is opened instead. Fyne exits at once when
// it cannot open a window -- no display, no OpenGL driver, a server over
// SSH -- and a click that silently does nothing is worse than a browser tab.
const nativeStartGrace = 3 * time.Second

// openSettings starts the settings window as its own process (see
// settings_fyne.go for why) and falls back to the browser page when that
// process dies straight away. It returns at once: the daemon calls it before
// it starts syncing, and must not wait out the grace period.
func openSettings(ctx context.Context, dir, url, token string) error {
	exe, err := os.Executable()
	if err != nil {
		exe = os.Args[0]
	}
	cmd := exec.Command(exe, "--desktop-ui", "--config", dir)
	if err := cmd.Start(); err != nil {
		return openBrowserInstead(ctx, url, token, fmt.Errorf("start the settings window: %w", err))
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	go func() {
		select {
		case err := <-exited:
			if err != nil {
				// Nothing to report to: the caller has moved on, and the
				// browser opening is the visible outcome.
				_ = openBrowserInstead(context.Background(), url, token, err)
			}
		case <-time.After(nativeStartGrace):
			// Still running; the Wait goroutine reaps it when it closes.
		}
	}()
	return nil
}

func openBrowserInstead(ctx context.Context, url, token string, cause error) error {
	if err := openBrowser(ctx, url, token); err != nil {
		return fmt.Errorf("%v; and the browser: %w", cause, err)
	}
	return nil
}
