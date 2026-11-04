//go:build windows

// cfapi-volume-probe is a throwaway experiment, not a shipped tool. Earlier
// probes (cmd/cfapi-probe) exercised the raw CldApi.dll calls directly and
// proved the mechanism works end to end. This probe exercises the actual
// vfs.Volume implementation in clients/vfs/cfapi/cfapi.go, which has never
// run on real Windows -- see that package's doc.go.
//
// Run on a real Windows 10 (1709+) or Windows 11 machine:
//
//	cd clients
//	go run ./cmd/cfapi-volume-probe
//
// It builds a Volume backed by an in-memory stub Fetcher, starts it, and
// exercises: creating a file placeholder, renaming it *before* it is ever
// read (so the read that follows must resolve the new path -- proving
// NormalizedPath-based resolution survives a rename with no identity blob
// to keep in sync), creating a directory placeholder with a nested file
// inside it, reading both files back through the OS to confirm the actual
// bytes a real read() gets match what the stub Fetcher supplied,
// re-creating a placeholder to confirm UpdatePlaceholder's idempotency
// contract, and removing a directory to confirm the whole subtree goes with
// it. A single FAILED line anywhere means stop and look at that step before
// trusting anything built on top of it.
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/greenlogles/fileyard/clients/vfs"
	"github.com/greenlogles/fileyard/clients/vfs/cfapi"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "FAILED:", err)
		os.Exit(1)
	}
	fmt.Println("ALL PASSED")
}

func run() error {
	dir, err := os.MkdirTemp("", "fileyard-cfapi-volume-probe-*")
	if err != nil {
		return fmt.Errorf("create temp dir: %w", err)
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return fmt.Errorf("resolve temp dir: %w", err)
	}
	defer os.RemoveAll(dir)
	fmt.Println("mount root:", dir)

	// Keyed by the path the read is expected to resolve to *at read time*,
	// not by the path a file was originally created under -- see the
	// rename-before-read step below.
	content := map[string][]byte{
		"renamed.txt":    []byte("hello from fileyard, after a rename\n"),
		"sub/nested.txt": []byte("nested file content\n"),
	}
	fetcher := vfs.FetcherFunc(func(ctx context.Context, path string, offset, length int64, w io.Writer) error {
		fmt.Printf("  fetcher called: path=%q offset=%d length=%d\n", path, offset, length)
		data, ok := content[path]
		if !ok {
			return fmt.Errorf("%w: %s", vfs.ErrNotFound, path)
		}
		if offset < 0 || offset > int64(len(data)) {
			return fmt.Errorf("offset %d out of range for %s (%d bytes)", offset, path, len(data))
		}
		end := int64(len(data))
		if length >= 0 && offset+length < end {
			end = offset + length
		}
		_, err := w.Write(data[offset:end])
		return err
	})

	log := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelDebug}))

	// Cross-check: register and create a placeholder through the raw
	// primitives cmd/cfapi-probe already proved work, on a sibling
	// directory, before touching Volume at all. If this ALSO fails, the
	// problem is not specific to the Volume implementation.
	rawDir := dir + "-raw-crosscheck"
	if err := os.MkdirAll(rawDir, 0o700); err != nil {
		return fmt.Errorf("create raw cross-check dir: %w", err)
	}
	defer os.RemoveAll(rawDir)
	fmt.Println("cross-check: calling raw cfapi.RegisterSyncRoot on", rawDir, "...")
	if err := cfapi.RegisterSyncRoot(rawDir, "FileYard (probe)", "0.0.0-probe"); err != nil {
		fmt.Println("cross-check: raw RegisterSyncRoot FAILED:", err)
	} else {
		fmt.Println("cross-check: raw RegisterSyncRoot SUCCEEDED")
		// The first probe (cmd/cfapi-probe) always connected before
		// creating a placeholder; this cross-check skipped that step on its
		// first run and failed. Matching that order exactly this time.
		rawConn := &cfapi.Connection{}
		fmt.Println("cross-check: calling raw cfapi.ConnectSyncRoot...")
		if err := cfapi.ConnectSyncRoot(rawDir, rawConn); err != nil {
			fmt.Println("cross-check: raw ConnectSyncRoot FAILED:", err)
		} else {
			fmt.Println("cross-check: raw ConnectSyncRoot SUCCEEDED")
			fmt.Println("cross-check: calling raw cfapi.CreatePlaceholder on", rawDir, "...")
			if err := cfapi.CreatePlaceholder(rawDir, "crosscheck.txt", cfapi.PlaceholderOptions{Size: 5}); err != nil {
				fmt.Println("cross-check: raw CreatePlaceholder FAILED:", err)
			} else {
				fmt.Println("cross-check: raw CreatePlaceholder SUCCEEDED")
			}
			if err := cfapi.DisconnectSyncRoot(rawConn); err != nil {
				fmt.Println("cross-check: raw DisconnectSyncRoot FAILED:", err)
			}
		}
		if err := cfapi.UnregisterSyncRoot(rawDir); err != nil {
			fmt.Println("cross-check: raw UnregisterSyncRoot FAILED:", err)
		}
	}

	vol, err := cfapi.New(dir, "", "0.0.0-probe", fetcher, log)
	if err != nil {
		return fmt.Errorf("cfapi.New: %w", err)
	}

	ctx := context.Background()
	fmt.Println("calling Start...")
	if err := vol.Start(ctx); err != nil {
		return fmt.Errorf("Start: %w", err)
	}
	fmt.Println("Start SUCCEEDED")
	defer func() {
		fmt.Println("calling Stop...")
		if err := vol.Stop(ctx); err != nil {
			fmt.Println("Stop FAILED:", err)
			return
		}
		fmt.Println("Stop SUCCEEDED")
	}()

	// --- file, renamed before it is ever read ---------------------------

	helloSize := int64(len("hello from fileyard, before a rename\n"))
	fmt.Println("calling CreatePlaceholder(hello.txt)...")
	if err := vol.CreatePlaceholder(ctx, vfs.Item{
		Path: "hello.txt", Size: helloSize, ModTime: time.Now(),
	}); err != nil {
		return fmt.Errorf("CreatePlaceholder(hello.txt): %w", err)
	}
	fmt.Println("CreatePlaceholder(hello.txt) SUCCEEDED")

	fmt.Println("calling RenamePlaceholder(hello.txt -> renamed.txt)...")
	if err := vol.RenamePlaceholder(ctx, "", "hello.txt", "renamed.txt"); err != nil {
		return fmt.Errorf("RenamePlaceholder: %w", err)
	}
	fmt.Println("RenamePlaceholder SUCCEEDED")

	if err := readAndVerify(filepath.Join(dir, "renamed.txt"), content["renamed.txt"]); err != nil {
		return fmt.Errorf("read renamed.txt: %w", err)
	}
	fmt.Println("read renamed.txt SUCCEEDED -- content matched after a pre-read rename")

	// --- directory with a nested file ------------------------------------

	fmt.Println("calling CreatePlaceholder(sub/, a directory)...")
	if err := vol.CreatePlaceholder(ctx, vfs.Item{
		Path: "sub", IsDir: true, ModTime: time.Now(),
	}); err != nil {
		return fmt.Errorf("CreatePlaceholder(sub): %w", err)
	}
	fmt.Println("calling CreatePlaceholder(sub/nested.txt)...")
	if err := vol.CreatePlaceholder(ctx, vfs.Item{
		Path: "sub/nested.txt", Size: int64(len(content["sub/nested.txt"])), ModTime: time.Now(),
	}); err != nil {
		return fmt.Errorf("CreatePlaceholder(sub/nested.txt): %w", err)
	}
	fmt.Println("CreatePlaceholder(sub/nested.txt) SUCCEEDED")

	if err := readAndVerify(filepath.Join(dir, "sub", "nested.txt"), content["sub/nested.txt"]); err != nil {
		return fmt.Errorf("read sub/nested.txt: %w", err)
	}
	fmt.Println("read sub/nested.txt SUCCEEDED -- content matched for a nested placeholder")

	// --- UpdatePlaceholder idempotency -----------------------------------

	fmt.Println("calling UpdatePlaceholder(renamed.txt) a second time...")
	if err := vol.UpdatePlaceholder(ctx, vfs.Item{
		Path: "renamed.txt", Size: helloSize, ModTime: time.Now(),
	}); err != nil {
		return fmt.Errorf("UpdatePlaceholder on an existing placeholder: %w", err)
	}
	fmt.Println("UpdatePlaceholder SUCCEEDED -- creating over an existing placeholder did not fail")

	// --- removing a directory takes the whole subtree ---------------------

	fmt.Println("calling RemovePlaceholder(sub)...")
	if err := vol.RemovePlaceholder(ctx, "sub"); err != nil {
		return fmt.Errorf("RemovePlaceholder(sub): %w", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "sub")); !os.IsNotExist(err) {
		return fmt.Errorf("sub still exists after RemovePlaceholder (stat err: %v)", err)
	}
	fmt.Println("RemovePlaceholder(sub) SUCCEEDED -- the directory and its contents are gone")

	return nil
}

func readAndVerify(path string, want []byte) error {
	fmt.Println("opening and reading", path, "...")
	got, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if string(got) != string(want) {
		return fmt.Errorf("content mismatch: got %q, want %q", got, want)
	}
	return nil
}
