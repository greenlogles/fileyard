//go:build windows

// cfapi-cleanup is a one-off, throwaway tool: Volume.Start registers a sync
// root but Volume.Stop deliberately never unregisters one (see cfapi.go --
// unregistering reverts or deletes every placeholder, which Stop's contract
// forbids). Every run of cmd/cfapi-volume-probe so far registered a fresh
// temp directory and then deleted that directory without ever calling
// CfUnregisterSyncRoot on it, because nothing in this codebase does that on
// its own. This tool unregisters the specific paths logged by those runs,
// to test whether an accumulation of such orphaned registrations is what
// is now making CfCreatePlaceholders fail with ERROR_CLOUD_FILE_INVALID_REQUEST
// even on brand new, unrelated directories.
//
// Run on the same Windows machine the probes ran on:
//
//	cd clients
//	go run ./cmd/cfapi-cleanup
package main

import (
	"fmt"

	"github.com/greenlogles/dormer/clients/vfs/cfapi"
)

// paths this conversation's probe runs logged as their sync root, none of
// which were ever unregistered because Volume.Stop does not do that.
var paths = []string{
	`C:\Users\GREENL~1\AppData\Local\Temp\dormer-cfapi-volume-probe-3525689718`,
	`C:\Users\GREENL~1\AppData\Local\Temp\dormer-cfapi-volume-probe-2129835043`,
	`C:\Users\GREENL~1\AppData\Local\Temp\dormer-cfapi-volume-probe-4273089042`,
	`C:\Users\GREENL~1\AppData\Local\Temp\dormer-cfapi-volume-probe-114921473`,
	`C:\Users\GREENL~1\AppData\Local\Temp\dormer-cfapi-volume-probe-4273720948`,
}

func main() {
	for _, p := range paths {
		fmt.Println("unregistering", p, "...")
		if err := cfapi.UnregisterSyncRoot(p); err != nil {
			fmt.Println("  FAILED:", err)
			continue
		}
		fmt.Println("  SUCCEEDED")
	}
}
