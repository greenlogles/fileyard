//go:build windows

package main

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows/registry"
)

// autostartValueName is the entry this client owns under the Run key. Kept
// distinct from any product-name rename in internal/config (see the repo's
// CLAUDE.md on "Dormer" being a working name) -- renaming the brand later
// must not orphan an existing autostart entry under the old name, so this
// stays fixed independent of it.
const autostartValueName = "Dormer Sync"

// autostartKeyPath is HKEY_CURRENT_USER, not LOCAL_MACHINE: this process
// already runs as the signed-in user with no elevation, and HKCU's Run key
// needs none either. Per-user is also the right scope -- a synced folder is
// tied to one account's config directory.
const autostartKeyPath = `Software\Microsoft\Windows\CurrentVersion\Run`

func autostartSupported() bool { return true }

// autostartEnabled reports whether the Run key currently points at this
// client's own executable. A stale entry left by a build from a different
// location (a moved install, an old dev build) is treated as "not enabled"
// rather than true, since launching that path would not start this binary.
func autostartEnabled() (bool, error) {
	exe, err := os.Executable()
	if err != nil {
		return false, fmt.Errorf("locate this executable: %w", err)
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, autostartKeyPath, registry.QUERY_VALUE)
	if err != nil {
		if err == registry.ErrNotExist {
			return false, nil
		}
		return false, fmt.Errorf("open the autostart registry key: %w", err)
	}
	defer k.Close()
	v, _, err := k.GetStringValue(autostartValueName)
	if err != nil {
		if err == registry.ErrNotExist {
			return false, nil
		}
		return false, fmt.Errorf("read the autostart registry value: %w", err)
	}
	return v == autostartCommand(exe), nil
}

// autostartCommand is the Run value's data: the quoted executable path with
// no arguments, so it starts exactly as a normal launch does (tray shown,
// no console -- see the -H windowsgui note in the Makefile).
func autostartCommand(exe string) string {
	return `"` + exe + `"`
}

func setAutostart(enabled bool) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, autostartKeyPath, registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("open the autostart registry key: %w", err)
	}
	defer k.Close()

	if !enabled {
		if err := k.DeleteValue(autostartValueName); err != nil && err != registry.ErrNotExist {
			return fmt.Errorf("remove the autostart entry: %w", err)
		}
		return nil
	}

	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate this executable: %w", err)
	}
	if err := k.SetStringValue(autostartValueName, autostartCommand(exe)); err != nil {
		return fmt.Errorf("write the autostart entry: %w", err)
	}
	return nil
}
