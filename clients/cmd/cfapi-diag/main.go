//go:build windows

// cfapi-diag is a throwaway diagnostic. CreatePlaceholder fails with
// ERROR_CLOUD_FILE_INVALID_REQUEST (HRESULT 0x8007017C) on every path,
// every combination of file attributes, timing, and file-vs-directory tried
// so far -- including code that is byte-for-byte what an earlier probe run
// on this same machine used successfully. That rules out a path bug,
// registration-state accumulation (a reboot didn't help, and unregistering
// old paths returned ERROR_FILE_NOT_FOUND -- nothing was actually
// orphaned), and anything specific to a single CreatePlaceholder call's own
// parameters, since varying those didn't change the outcome. What's left is
// something set once at registration.
//
// Microsoft's own reference pages document CF_HYDRATION_POLICY_FULL as 2
// (PARTIAL=0, PROGRESSIVE=1, FULL=2, ALWAYS_FULL=3), which this package
// registers with. A third-party cfapi.h mirror -- cross-checked earlier and
// otherwise accurate on struct shapes -- disagrees and uses 3 for what it
// calls FULL. That is exactly the ALWAYS_FULL value in Microsoft's
// numbering, and ALWAYS_FULL is the one documented cause of
// ERROR_CLOUD_FILE_INVALID_REQUEST specifically for CfCreatePlaceholders.
// The matched-pair sweep below tries every candidate value on separate sync
// roots to settle it empirically rather than trusting either source
// further.
//
// That sweep never varies CF_SYNC_POLICIES.InSync or FileIdentity, both left
// at their previous unset/empty values (see cfapi/types.go and cfapi/path.go)
// until Nextcloud's shipping cfapiwrapper.cpp was cross-checked directly.
// Nextcloud sets InSync = CF_INSYNC_POLICY_PRESERVE_INSYNC_FOR_SYNC_ENGINE at
// registration and FileIdentity on every placeholder, file or directory. The
// nextcloudCombo case below reproduces that combination exactly, registered
// with CF_REGISTER_FLAG_UPDATE the way Nextcloud always does, so it can be
// compared directly against the matched-pair sweep's outcome.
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

	"github.com/greenlogles/fileyard/clients/vfs/cfapi"
)

func main() {
	build, revision, integration, err := cfapi.PlatformInfo()
	if err != nil {
		fmt.Println("CfGetPlatformInfo FAILED:", err)
	} else {
		fmt.Printf("platform: build=%d revision=%d integration=%d (0x%X)\n",
			build, revision, integration, integration)
	}

	values := []struct {
		name  string
		value uint16
	}{
		{"PARTIAL/0", 0},
		{"PROGRESSIVE/1", 1},
		{"FULL/2 (Microsoft Learn's documented value -- what this package normally uses)", 2},
		{"3 (the third-party mirror's claimed FULL, == Microsoft's ALWAYS_FULL)", 3},
	}

	for _, v := range values {
		fmt.Printf("=== matched-pair sweep: hydration=%s population=%s ===\n", v.name, v.name)
		if err := tryOne(v.value, v.value); err != nil {
			fmt.Println("  overall:", err)
		}
	}

	fmt.Println("=== nextcloudCombo: hydration=FULL/2 population=PARTIAL/0 InSync=PRESERVE_INSYNC_FOR_SYNC_ENGINE registerFlag=UPDATE ===")
	if err := tryNextcloudCombo(); err != nil {
		fmt.Println("  overall:", err)
	}
}

func tryOne(hydration, population uint16) error {
	dir, err := os.MkdirTemp("", "fileyard-cfapi-diag-*")
	if err != nil {
		return fmt.Errorf("MkdirTemp: %w", err)
	}
	dir, _ = filepath.Abs(dir)
	defer os.RemoveAll(dir)

	if err := cfapi.RegisterSyncRootWithPolicy(dir, "FileYard (diag)", "0.0.0-diag", hydration, population); err != nil {
		return fmt.Errorf("RegisterSyncRoot: %w", err)
	}
	fmt.Println("  RegisterSyncRoot SUCCEEDED")
	defer cfapi.UnregisterSyncRoot(dir)

	conn := &cfapi.Connection{}
	if err := cfapi.ConnectSyncRoot(dir, conn); err != nil {
		return fmt.Errorf("ConnectSyncRoot: %w", err)
	}
	fmt.Println("  ConnectSyncRoot SUCCEEDED")
	defer cfapi.DisconnectSyncRoot(conn)

	if err := cfapi.CreatePlaceholder(dir, "test.txt", cfapi.PlaceholderOptions{Size: 5}); err != nil {
		return fmt.Errorf("CreatePlaceholder: %w", err)
	}
	fmt.Println("  CreatePlaceholder SUCCEEDED  <-- this is the one that matters")
	return nil
}

// tryNextcloudCombo registers and creates a placeholder using exactly the
// field values cross-checked against Nextcloud's shipping
// src/libsync/vfs/cfapi/cfapiwrapper.cpp -- the combination
// cfapi.RegisterSyncRoot now uses by default (see its own doc comment), run
// here in isolation so a failure or success is attributable to this
// combination alone rather than mixed in with whatever else changed.
func tryNextcloudCombo() error {
	dir, err := os.MkdirTemp("", "fileyard-cfapi-diag-nc-*")
	if err != nil {
		return fmt.Errorf("MkdirTemp: %w", err)
	}
	dir, _ = filepath.Abs(dir)
	defer os.RemoveAll(dir)

	if err := cfapi.RegisterSyncRoot(dir, "FileYard (diag)", "0.0.0-diag"); err != nil {
		return fmt.Errorf("RegisterSyncRoot: %w", err)
	}
	fmt.Println("  RegisterSyncRoot SUCCEEDED")
	defer cfapi.UnregisterSyncRoot(dir)

	conn := &cfapi.Connection{}
	if err := cfapi.ConnectSyncRoot(dir, conn); err != nil {
		return fmt.Errorf("ConnectSyncRoot: %w", err)
	}
	fmt.Println("  ConnectSyncRoot SUCCEEDED")
	defer cfapi.DisconnectSyncRoot(conn)

	if err := cfapi.CreatePlaceholder(dir, "test.txt", cfapi.PlaceholderOptions{
		Size:     5,
		Identity: []byte("diag-test-identity"),
	}); err != nil {
		return fmt.Errorf("CreatePlaceholder(file): %w", err)
	}
	fmt.Println("  CreatePlaceholder(file) SUCCEEDED  <-- this is the one that matters")

	if err := cfapi.CreatePlaceholder(dir, "testdir", cfapi.PlaceholderOptions{
		IsDir:    true,
		Identity: []byte("diag-testdir-identity"),
	}); err != nil {
		return fmt.Errorf("CreatePlaceholder(dir): %w", err)
	}
	fmt.Println("  CreatePlaceholder(dir) SUCCEEDED")
	return nil
}
