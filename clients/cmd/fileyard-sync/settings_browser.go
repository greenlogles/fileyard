//go:build !cgo || !(linux || windows)

package main

import (
	"context"
	"errors"
)

// openSettings opens the browser page where the settings window is not
// built: macOS, and any build made without cgo (Fyne needs it), such as the
// linux/arm64 release. The daemon and its control server are the same either
// way.
func openSettings(ctx context.Context, _ string, url, token string) error {
	return openBrowser(ctx, url, token)
}

func runDesktopUI(_ string) error {
	return errors.New("this build has no settings window; it opens in the browser instead")
}
