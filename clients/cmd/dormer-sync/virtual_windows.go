//go:build windows

package main

import (
	"log/slog"

	"github.com/greenlogles/dormer/clients/core"
	"github.com/greenlogles/dormer/clients/vfs"
	"github.com/greenlogles/dormer/clients/vfs/cfapi"
)

// clientVersion is the provider version string CfRegisterSyncRoot records for
// telemetry -- cfapi.New's doc comment: "it has no behavioral effect" -- so
// this does not need to track the actual build version yet.
const clientVersion = "0.1.0"

// newVirtualVolume builds the Windows Cloud Filter API backend for a
// ModeVirtual mount. See virtual_other.go for every other platform.
func newVirtualVolume(m core.Mount, fetch vfs.Fetcher, log *slog.Logger) (vfs.Volume, error) {
	return cfapi.New(m.LocalPath, clientVersion, fetch, log)
}
