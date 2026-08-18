//go:build windows

// cfapi-diag is a throwaway diagnostic. CreatePlaceholder has been failing
// with ERROR_CLOUD_FILE_INVALID_REQUEST (HRESULT 0x8007017C) on every path
// tried so far, including code that is byte-for-byte what an earlier probe
// run on this same machine used successfully -- ruling out a path bug, an
// unregistered-vs-registered-root bug, and (via a reboot, and confirming no
// orphaned registration survives folder deletion) accumulated driver state.
// The user confirmed a Windows Update was applied between the working run
// and now, which is a real candidate: CfGetPlatformInfo's own documentation
// says its numbers "change when the platform is serviced by Windows
// Update."
//
// This tool: prints the platform version, then tries CreatePlaceholder
// several different ways on isolated sibling paths, to narrow down what (if
// anything) makes it succeed again.
//
// Run on the same Windows machine:
//
//	cd clients
//	go run ./cmd/cfapi-diag
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/greenlogles/dormer/clients/vfs/cfapi"
)

const fileAttributeNormal = 0x80

func main() {
	build, revision, integration, err := cfapi.PlatformInfo()
	if err != nil {
		fmt.Println("CfGetPlatformInfo FAILED:", err)
	} else {
		fmt.Printf("platform: build=%d revision=%d integration=%d (0x%X)\n",
			build, revision, integration, integration)
	}

	base, err := os.MkdirTemp("", "dormer-cfapi-diag-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, "MkdirTemp:", err)
		os.Exit(1)
	}
	base, _ = filepath.Abs(base)
	defer os.RemoveAll(base)
	fmt.Println("base:", base)

	if err := cfapi.RegisterSyncRoot(base, "Dormer (diag)", "0.0.0-diag"); err != nil {
		fmt.Println("RegisterSyncRoot FAILED:", err)
		return
	}
	fmt.Println("RegisterSyncRoot SUCCEEDED")

	conn := &cfapi.Connection{}
	if err := cfapi.ConnectSyncRoot(base, conn); err != nil {
		fmt.Println("ConnectSyncRoot FAILED:", err)
		return
	}
	fmt.Println("ConnectSyncRoot SUCCEEDED")
	defer cfapi.DisconnectSyncRoot(conn)
	defer cfapi.UnregisterSyncRoot(base)

	try := func(label, name string, opts cfapi.PlaceholderOptions) {
		if opts.Size == 0 {
			opts.Size = 5
		}
		fmt.Printf("--- %s ---\n", label)
		if err := cfapi.CreatePlaceholder(base, name, opts); err != nil {
			fmt.Println("  FAILED:", err)
			return
		}
		fmt.Println("  SUCCEEDED")
	}

	try("plain, immediately after connect (the baseline that has been failing)",
		"a-plain.txt", cfapi.PlaceholderOptions{})

	try("FileAttributes = FILE_ATTRIBUTE_NORMAL instead of 0",
		"b-attrs-normal.txt", cfapi.PlaceholderOptions{FileAttributes: fileAttributeNormal})

	fmt.Println("--- waiting 1s after connect before the next attempt ---")
	time.Sleep(1 * time.Second)
	try("plain, after a 1s delay post-connect",
		"c-delayed.txt", cfapi.PlaceholderOptions{})

	try("a directory instead of a file",
		"d-dir", cfapi.PlaceholderOptions{IsDir: true})

	fmt.Println("done")
}
