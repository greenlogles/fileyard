//go:build windows

package main

import (
	"context"
	"log/slog"

	"github.com/greenlogles/fileyard/clients/core"
	"github.com/greenlogles/fileyard/clients/vfs"
	"github.com/greenlogles/fileyard/clients/vfs/cfapi"
)

// clientVersion is the provider version string CfRegisterSyncRoot records for
// telemetry -- cfapi.New's doc comment: "it has no behavioral effect" -- so
// this does not need to track the actual build version yet.
const clientVersion = "0.1.0"

// newVirtualVolume builds the Windows Cloud Filter API backend for a
// ModeVirtual mount. See virtual_other.go for every other platform.
func newVirtualVolume(m core.Mount, statePath string, fetch vfs.Fetcher, log *slog.Logger) (vfs.Volume, error) {
	return cfapi.New(m.LocalPath, statePath, clientVersion, fetch, log)
}

// releaseDetachedVirtualMount cleans up a persisted Cloud Filter root for a
// mount that is not currently running (for example, one left by an earlier
// client version before the user signed out). CfUnregisterSyncRoot is
// idempotent in this package, so an already-cleaned folder is harmless.
func releaseDetachedVirtualMount(path string) error {
	// Best effort: a leftover Explorer entry is cosmetic, while a leftover
	// Cloud Filter registration is what keeps placeholders unopenable.
	_ = cfapi.UnregisterFromShell(context.Background(), path)
	return cfapi.UnregisterSyncRoot(path)
}

// virtualSupported says whether "online only" can be offered when choosing
// how to sync a space.
func virtualSupported() bool { return true }
