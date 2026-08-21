//go:build !windows

package main

import (
	"context"
	"errors"
)

// openSettings keeps the browser-based control surface on platforms where the
// native desktop shell has not been built yet. Its Windows implementation
// launches a native Win32 window instead; keeping the boundary here means the
// daemon and local authenticated control server do not care who renders it.
func openSettings(ctx context.Context, _ string, url, token string) error {
	return openBrowser(ctx, url, token)
}

func runDesktopUI(_ string) error {
	return errors.New("the native settings window is available on Windows only")
}
