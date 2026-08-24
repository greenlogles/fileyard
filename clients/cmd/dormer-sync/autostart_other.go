//go:build !windows

package main

import "fmt"

// Autostart is wired up for Windows only so far (registry Run key, see
// autostart_windows.go). macOS would need a LaunchAgent plist and Linux an
// XDG .desktop file under ~/.config/autostart -- neither built yet.
func autostartSupported() bool        { return false }
func autostartEnabled() (bool, error) { return false, nil }
func setAutostart(enabled bool) error {
	return fmt.Errorf("launching at login is not set up on this platform yet")
}
