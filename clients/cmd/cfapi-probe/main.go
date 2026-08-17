//go:build windows

// cfapi-probe is a throwaway experiment, not a shipped tool: it exists only
// to answer the one question clients/vfs/cfapi/doc.go flags as unresolved
// from documentation alone -- whether a plain, unpackaged .exe can call
// CfRegisterSyncRoot successfully -- by actually calling it and reporting
// what Windows says. Run it as a normal double-clicked or `go run` binary,
// not through an installer or MSIX package, since that absence is exactly
// what is being tested.
//
// Build and run on a real Windows 10 (1709+) or Windows 11 machine:
//
//	cd clients
//	go run ./cmd/cfapi-probe
//
// It registers a temp folder as a sync root, reports the result, then
// unregisters it and removes the folder. A clean "registration succeeded"
// followed by "unregistration succeeded" answers the packaging question with
// yes; any HRESULT error -- especially one naming an access, identity, or
// packaging requirement -- is the answer we need.
package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/greenlogles/dormer/clients/vfs/cfapi"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "FAILED:", err)
		os.Exit(1)
	}
}

func run() error {
	dir, err := os.MkdirTemp("", "dormer-cfapi-probe-*")
	if err != nil {
		return fmt.Errorf("create temp dir: %w", err)
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return fmt.Errorf("resolve temp dir: %w", err)
	}
	fmt.Println("sync root path:", dir)

	fmt.Println("calling CfRegisterSyncRoot...")
	if err := cfapi.RegisterSyncRoot(dir, "Dormer (probe)", "0.0.0-probe"); err != nil {
		fmt.Println("registration FAILED:", err)
		os.RemoveAll(dir)
		return err
	}
	fmt.Println("registration SUCCEEDED")

	fmt.Println("calling CfUnregisterSyncRoot...")
	if err := cfapi.UnregisterSyncRoot(dir); err != nil {
		fmt.Println("unregistration FAILED:", err)
		return err
	}
	fmt.Println("unregistration SUCCEEDED")

	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("remove temp dir: %w", err)
	}
	fmt.Println("done -- an unpackaged exe CAN register a sync root")
	return nil
}
