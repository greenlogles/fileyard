//go:build windows

// cfapi-probe is a throwaway experiment, not a shipped tool. Earlier
// versions answered whether an unpackaged .exe can call CfRegisterSyncRoot
// (yes) and whether a Go function wrapped by syscall.NewCallback can be
// invoked by the OS as a real CF_CALLBACK (also yes -- both confirmed on
// real Windows, see clients/vfs/cfapi/doc.go). This version closes the loop:
// it responds to the FETCH_DATA callback with a real CfExecute
// TRANSFER_DATA call and checks whether the read that triggered it actually
// receives the bytes.
//
// Run on a real Windows 10 (1709+) or Windows 11 machine:
//
//	cd clients
//	go run ./cmd/cfapi-probe
//
// It registers a temp folder as a sync root, connects with FETCH_DATA and
// FETCH_PLACEHOLDERS callbacks registered, creates one dehydrated placeholder
// file, opens+reads it in the background, and inside the resulting
// FETCH_DATA callback calls CfExecute to deliver the file's five bytes. A
// successful run prints "read SUCCEEDED" with the actual placeholder
// content; anything else means one of TransferKey/RequestKey extraction,
// the CF_OPERATION_INFO/CF_OPERATION_PARAMETERS layout, or calling CfExecute
// from inside a callback thread is wrong.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/greenlogles/fileyard/clients/vfs/cfapi"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "FAILED:", err)
		os.Exit(1)
	}
}

func run() error {
	dir, err := os.MkdirTemp("", "fileyard-cfapi-probe-*")
	if err != nil {
		return fmt.Errorf("create temp dir: %w", err)
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return fmt.Errorf("resolve temp dir: %w", err)
	}
	fmt.Println("sync root path:", dir)

	fmt.Println("calling CfRegisterSyncRoot...")
	if err := cfapi.RegisterSyncRoot(dir, "FileYard (probe)", "0.0.0-probe"); err != nil {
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

	const placeholderContent = "hello"

	fetchDataCalled := make(chan struct{}, 1)
	transferResult := make(chan error, 1)
	fetchPlaceholdersCalled := make(chan struct{}, 1)
	var conn *cfapi.Connection
	conn = &cfapi.Connection{
		FetchData: func(info, params uintptr) {
			fmt.Printf("FETCH_DATA callback invoked (info=%#x params=%#x)\n", info, params)
			select {
			case fetchDataCalled <- struct{}{}:
			default:
			}
			err := conn.TransferData(info, []byte(placeholderContent), 0)
			select {
			case transferResult <- err:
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
	placeholderSize := int64(len(placeholderContent))

	fmt.Println("calling CfCreatePlaceholders...")
	if err := cfapi.CreatePlaceholder(dir, placeholderName, cfapi.PlaceholderOptions{
		Size: placeholderSize,
	}); err != nil {
		return fmt.Errorf("create placeholder FAILED: %w", err)
	}
	fmt.Println("create placeholder SUCCEEDED")

	placeholderPath := filepath.Join(dir, placeholderName)
	fmt.Println("opening and reading", placeholderPath, "to trigger FETCH_DATA...")
	readResult := make(chan string, 1)
	go func() {
		f, err := os.Open(placeholderPath)
		if err != nil {
			readResult <- fmt.Sprintf("open FAILED: %v", err)
			return
		}
		defer f.Close()
		buf := make([]byte, placeholderSize)
		if _, err := f.Read(buf); err != nil {
			readResult <- fmt.Sprintf("read FAILED: %v", err)
			return
		}
		readResult <- fmt.Sprintf("read SUCCEEDED: %q", string(buf))
	}()

	select {
	case <-fetchDataCalled:
		fmt.Println("FETCH_DATA callback fired -- syscall.NewCallback works for this")
	case <-time.After(15 * time.Second):
		fmt.Println("RESULT: FETCH_DATA callback did NOT fire within 15s")
		fmt.Println("done")
		return nil
	}

	select {
	case err := <-transferResult:
		if err != nil {
			fmt.Println("RESULT: CfExecute (TRANSFER_DATA) FAILED:", err)
		} else {
			fmt.Println("CfExecute (TRANSFER_DATA) SUCCEEDED")
		}
	case <-time.After(5 * time.Second):
		fmt.Println("RESULT: CfExecute (TRANSFER_DATA) did not report a result within 5s")
	}

	select {
	case r := <-readResult:
		fmt.Println("RESULT: the actual read that FETCH_DATA was servicing:", r)
	case <-time.After(5 * time.Second):
		fmt.Println("RESULT: the read never completed within 5s of a successful transfer")
	}

	select {
	case <-fetchPlaceholdersCalled:
		fmt.Println("note: FETCH_PLACEHOLDERS also fired (unexpected -- probe never listed the directory)")
	default:
	}

	fmt.Println("done")
	return nil
}
