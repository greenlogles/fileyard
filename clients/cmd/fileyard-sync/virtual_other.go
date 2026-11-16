//go:build !windows

package main

import (
	"fmt"
	"log/slog"

	"github.com/greenlogles/fileyard/clients/core"
	"github.com/greenlogles/fileyard/clients/vfs"
)

// newVirtualVolume is the non-Windows stand-in: the Cloud Filter API backend
// is Windows-only (clients/vfs/cfapi), and neither the macOS File Provider
// backend (clients/vfs/fileprovider) nor the Linux FUSE one
// (clients/vfs/fusefs) is implemented yet -- see their own doc.go. Wrapping
// vfs.ErrUnsupported, rather than a plain error, is what lets startRunner
// tell "this platform cannot do this yet" apart from "something went wrong."
func newVirtualVolume(m core.Mount, statePath string, fetch vfs.Fetcher, log *slog.Logger) (vfs.Volume, error) {
	return nil, fmt.Errorf("the virtual drive is built only for Windows so far: %w", vfs.ErrUnsupported)
}

// No other platform can have a Cloud Filter registration to release.
func releaseDetachedVirtualMount(path string) error { return nil }

// virtualSupported says whether "online only" can be offered when choosing
// how to sync a space.
func virtualSupported() bool { return false }
