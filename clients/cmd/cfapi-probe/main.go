//go:build windows

// cfapi-probe is a throwaway experiment, not a shipped tool. Its first
// version answered whether an unpackaged .exe can call CfRegisterSyncRoot at
// all (yes, confirmed on real Windows -- see clients/vfs/cfapi/doc.go). This
// version answers doc.go's next unresolved question: whether a Go function
// wrapped by syscall.NewCallback can actually be invoked by the OS as a
// CF_CALLBACK, on a real connected sync root, with a real placeholder to
// fetch.
//
// Run on a real Windows 10 (1709+) or Windows 11 machine:
//
//	cd clients
//	go run ./cmd/cfapi-probe
//
// It registers a temp folder as a sync root, connects with FETCH_DATA and
// FETCH_PLACEHOLDERS callbacks registered, creates one dehydrated placeholder
// file, and opens+reads it -- which should cause Windows to invoke the
// FETCH_DATA callback to satisfy the read. The probe does not implement
// CfExecute to actually supply file data (that is the next increment), so
// the read itself is expected to eventually fail or time out; what matters
// is whether "callback invoked" prints before that happens.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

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
		os.RemoveAll(dir)
		return fmt.Errorf("registration FAILED: %w", err)
	}
	fmt.Println("registration SUCCEEDED")
	defer func() {
		fmt.Println("calling CfUnregisterSyncRoot...")
		if err := cfapi.UnregisterSyncRoot(dir); err != nil {
			fmt.Println("unregistration FAILED:", err)
			return
		}
		fmt.Println("unregistration SUCCEEDED")
		os.RemoveAll(dir)
	}()

	fetchDataCalled := make(chan struct{}, 1)
	fetchPlaceholdersCalled := make(chan struct{}, 1)
	conn := &cfapi.Connection{
		FetchData: func(info, params uintptr) {
			fmt.Printf("FETCH_DATA callback invoked (info=%#x params=%#x)\n", info, params)
			select {
			case fetchDataCalled <- struct{}{}:
			default:
			}
		},
		FetchPlaceholders: func(info, params uintptr) {
			fmt.Printf("FETCH_PLACEHOLDERS callback invoked (info=%#x params=%#x)\n", info, params)
			select {
			case fetchPlaceholdersCalled <- struct{}{}:
			default:
			}
		},
	}

	fmt.Println("calling CfConnectSyncRoot...")
	if err := cfapi.ConnectSyncRoot(dir, conn); err != nil {
		return fmt.Errorf("connect FAILED: %w", err)
	}
	fmt.Println("connect SUCCEEDED")
	defer func() {
		fmt.Println("calling CfDisconnectSyncRoot...")
		if err := cfapi.DisconnectSyncRoot(conn); err != nil {
			fmt.Println("disconnect FAILED:", err)
			return
		}
		fmt.Println("disconnect SUCCEEDED")
	}()

	const placeholderName = "probe.txt"
	const placeholderSize = 5 // len("hello"), never actually delivered by this probe

	fmt.Println("calling CfCreatePlaceholders...")
	if err := cfapi.CreatePlaceholder(dir, placeholderName, placeholderSize, []byte("dormer-probe-identity")); err != nil {
		return fmt.Errorf("create placeholder FAILED: %w", err)
	}
	fmt.Println("create placeholder SUCCEEDED")

	placeholderPath := filepath.Join(dir, placeholderName)
	fmt.Println("opening and reading", placeholderPath, "to trigger FETCH_DATA...")
	go func() {
		f, err := os.Open(placeholderPath)
		if err != nil {
			fmt.Println("open (in background, after probe may have already exited) FAILED:", err)
			return
		}
		defer f.Close()
		buf := make([]byte, placeholderSize)
		if _, err := f.Read(buf); err != nil {
			fmt.Println("read (in background) FAILED (expected -- CfExecute is not implemented yet):", err)
			return
		}
		fmt.Println("read SUCCEEDED (unexpected without CfExecute):", string(buf))
	}()

	select {
	case <-fetchDataCalled:
		fmt.Println("RESULT: FETCH_DATA callback fired -- syscall.NewCallback works for this")
	case <-time.After(15 * time.Second):
		fmt.Println("RESULT: FETCH_DATA callback did NOT fire within 15s")
	}

	select {
	case <-fetchPlaceholdersCalled:
		fmt.Println("note: FETCH_PLACEHOLDERS also fired (unexpected -- probe never listed the directory)")
	default:
	}

	fmt.Println("done")
	return nil
}
