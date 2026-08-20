//go:build windows

package main

import (
	"fmt"

	"golang.org/x/sys/windows"
)

// showDesktopUIError is deliberately native: the desktop helper runs from a
// windowsgui executable, where stderr has no visible console. In particular,
// this makes a missing or broken WebView2 runtime actionable instead of
// looking like a settings window that simply never opened.
func showDesktopUIError(err error) {
	text, textErr := windows.UTF16PtrFromString(fmt.Sprintf("Dormer Sync could not open Settings.\n\n%v", err))
	caption, captionErr := windows.UTF16PtrFromString("Dormer Sync")
	if textErr != nil || captionErr != nil {
		return
	}
	const messageBoxIconError = 0x10
	_, _ = windows.MessageBox(0, text, caption, messageBoxIconError)
}
