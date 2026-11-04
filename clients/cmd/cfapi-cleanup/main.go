//go:build windows

// cfapi-cleanup is a one-off, throwaway tool: Volume.Start registers a sync
// root but Volume.Stop deliberately never unregisters one (see cfapi.go --
// unregistering reverts or deletes every placeholder, which Stop's contract
// forbids). RemoveMount is the only path in the app itself that releases a
// registration (see (*daemon).RemoveMount and releaseVirtualMount in
// cmd/fileyard-sync), so any folder that was registered outside that path --
// a probe run, a test build, a config wiped or swapped out from under a
// running mount -- leaves its sync root registered with nothing left in any
// config to ever release it. That folder then behaves like an active mount
// (Explorer refuses to delete it, or the delete silently fails) even though
// nothing is managing it any more.
//
// Run on the same Windows machine, with fileyard-sync NOT running (quit the
// tray icon / stop the process first -- an active CF connection to the path
// will otherwise interfere):
//
//	cd clients
//	go run ./cmd/cfapi-cleanup <path> [<path> ...]
//
// This only unregisters the sync root; it does not delete the folder or its
// contents. A normal delete (Explorer, rmdir) should work once the
// registration is gone.
package main

import (
	"fmt"
	"os"

	"github.com/greenlogles/fileyard/clients/vfs/cfapi"
)

func main() {
	paths := os.Args[1:]
	if len(paths) == 0 {
		fmt.Fprintln(os.Stderr, "usage: cfapi-cleanup <path> [<path> ...]")
		os.Exit(2)
	}
	for _, p := range paths {
		fmt.Println("unregistering", p, "...")
		if err := cfapi.UnregisterSyncRoot(p); err != nil {
			fmt.Println("  FAILED:", err)
			continue
		}
		fmt.Println("  SUCCEEDED")
	}
}
