//go:build windows

// See doc.go for the design and the history of what has been verified on
// real Windows so far. This file is the Volume implementation built on top
// of that: registration, connection, and the FETCH_DATA round trip are
// proven; everything here about *scope* -- what this file does and
// deliberately does not yet do -- is explained inline, closest to the
// relevant method.
package cfapi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"github.com/greenlogles/dormer/clients/vfs"
)

var _ vfs.Volume = (*Volume)(nil)

const providerName = "Dormer"

// Volume is one mount served through the Cloud Filter API: a real NTFS
// directory tree of placeholders, hydrated on demand.
type Volume struct {
	root    string // absolute native path, e.g. C:\Users\alex\Dormer
	rootVol string // root's path relative to its own volume, forward-slashed
	version string
	fetch   vfs.Fetcher
	log     *slog.Logger

	mountCtx    context.Context
	cancelMount context.CancelFunc
	conn        *Connection

	mu    sync.Mutex
	items map[string]vfs.Item // mount-relative slash path -> last known item
}

// New builds a volume rooted at dir. version is the sync provider version
// string CfRegisterSyncRoot records for telemetry; it has no behavioral
// effect.
func New(dir, version string, fetch vfs.Fetcher, log *slog.Logger) (*Volume, error) {
	if dir == "" {
		return nil, errors.New("cfapi: no root directory")
	}
	if !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("cfapi: root %q is not an absolute path", dir)
	}
	if log == nil {
		log = slog.Default()
	}
	root := filepath.Clean(dir)
	return &Volume{
		root:    root,
		rootVol: filepath.ToSlash(strings.TrimPrefix(root, filepath.VolumeName(root))),
		version: version,
		fetch:   fetch,
		log:     log,
		items:   map[string]vfs.Item{},
	}, nil
}

// Name identifies the mechanism in logs and in the UI.
func (v *Volume) Name() string { return "cfapi" }

// Capabilities: real placeholders with byte-range hydration (see
// handleFetchData). Dehydration and OS-recorded pinning are both false --
// not because the platform lacks them, but because this package does not
// implement them yet; see the Dehydrate and SetPin doc comments.
func (v *Volume) Capabilities() vfs.Capabilities {
	return vfs.Capabilities{Placeholders: true, PartialHydration: true, Dehydration: false, Pinning: false}
}

// Root is the directory this volume is registered as a sync root under.
func (v *Volume) Root() string { return v.root }

func (v *Volume) Start(ctx context.Context) error {
	if err := os.MkdirAll(v.root, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", v.root, err)
	}
	v.mountCtx, v.cancelMount = context.WithCancel(context.Background())

	if err := RegisterSyncRoot(v.root, providerName, v.version); err != nil {
		// Sync root registration is state the OS remembers across process
		// restarts (CfRegisterSyncRoot's documentation: "the platform is
		// responsible for persistently remembering all sync roots
		// registered on a given volume"), so a second run against the same
		// folder hits this every time. Whether that second call needs
		// CF_REGISTER_FLAG_UPDATE to succeed, or fails outright without it,
		// is unverified -- cmd/cfapi-probe has only ever registered a fresh
		// temp directory. Logging and continuing to Connect is the safer
		// failure mode until that is confirmed on a real restart: an error
		// here must not stop an already-working, already-registered mount
		// from reconnecting.
		v.log.Warn("CfRegisterSyncRoot failed; continuing to connect in case it is already registered",
			"root", v.root, "error", err)
	}

	var conn *Connection
	conn = &Connection{
		FetchData: func(info, params uintptr) {
			v.handleFetchData(conn, info, params)
		},
		// FetchPlaceholders is deliberately left nil -- see its own note in
		// handleFetchPlaceholders below, which does not exist yet. Every
		// directory placeholder this package creates carries
		// CF_PLACEHOLDER_CREATE_FLAG_DISABLE_ON_DEMAND_POPULATION, which
		// tells the platform never to call FETCH_PLACEHOLDERS on it in the
		// first place. That flag is sound only because the engine creates
		// every child through CreatePlaceholder itself, proactively, as the
		// journal delivers it -- never because this backend answers a lazy
		// directory-listing request. A directory that somehow ends up
		// without that flag (a bug, or a placeholder from a future version
		// of this package that sets policy differently) would hang for 60
		// seconds instead of failing cleanly; that risk is accepted for
		// now and should be revisited before Dehydrate or partial
		// population are ever implemented.
	}
	if err := ConnectSyncRoot(v.root, conn); err != nil {
		v.cancelMount()
		return fmt.Errorf("connect sync root: %w", err)
	}
	v.conn = conn
	return nil
}

// Stop disconnects the callback channel but does not unregister the sync
// root or touch a single placeholder. CfUnregisterSyncRoot's documented
// behavior -- revert every hydrated placeholder to a normal file and
// permanently delete every placeholder that is not hydrated -- is
// destructive in exactly the way Volume's own contract forbids ("Stop
// detaches cleanly, leaving whatever is already hydrated in place"), so it
// is never called here. Uninstalling the client, as opposed to stopping it,
// is a separate and explicit operation this package does not perform on its
// own.
func (v *Volume) Stop(ctx context.Context) error {
	if v.cancelMount != nil {
		v.cancelMount()
	}
	if v.conn == nil {
		return nil
	}
	if err := DisconnectSyncRoot(v.conn); err != nil {
		return fmt.Errorf("disconnect sync root: %w", err)
	}
	v.conn = nil
	return nil
}

var _ vfs.Uninstaller = (*Volume)(nil)

// Uninstall releases the registered sync root, permanently: every hydrated
// placeholder under v.root reverts to a normal file and every placeholder
// that was never hydrated is deleted -- CfUnregisterSyncRoot's own documented
// behavior. That destructiveness is exactly why Stop never calls this (see
// Stop's own comment); Uninstall exists for the one caller that means it, the
// user removing the mount rather than merely stopping the client.
//
// Must be called after Stop -- the connection CfConnectSyncRoot opened has to
// be gone before the registration underneath it is torn down; the daemon's
// runner supervisor already guarantees this ordering (see
// (*daemon).RemoveMount in cmd/dormer-sync).
func (v *Volume) Uninstall(ctx context.Context) error {
	return UnregisterSyncRoot(v.root)
}

// --- the pull direction ------------------------------------------------------

// CreatePlaceholder and UpdatePlaceholder share one path: both must be safe
// to call again for something that already exists (Volume's own contract),
// and CF_PLACEHOLDER_CREATE_FLAG_SUPERSEDE is exactly "overwrite metadata
// for an existing placeholder instead of failing", so there is no reason for
// a second code path.
//
// UpdatePlaceholder's fuller contract -- discarding already-hydrated
// content when the etag changes, so a stale local copy is never served
// under a new size -- is not implemented. CfUpdatePlaceholder's dehydrate
// path needs an open, exclusively-held file handle (its own documentation:
// "the caller must acquire an exclusive handle... or data corruption can
// occur"), which is a real additional risk surface (oplocks, handle
// lifetime) this increment intentionally does not take on. Until it is: a
// placeholder that was hydrated before an upstream edit keeps serving its
// old bytes rather than the new ones. This is a real gap, not a cosmetic
// one, and should be listed alongside the project's other known gaps
// (CLAUDE.md) once this backend is wired into the engine.
func (v *Volume) CreatePlaceholder(ctx context.Context, item vfs.Item) error {
	return v.upsert(item)
}

func (v *Volume) UpdatePlaceholder(ctx context.Context, item vfs.Item) error {
	return v.upsert(item)
}

func (v *Volume) upsert(item vfs.Item) error {
	rel, err := v.clean(item.Path)
	if err != nil {
		return err
	}
	if rel == "" {
		return nil // the mount root itself; nothing to create
	}

	parent := path.Dir(rel)
	if err := v.ensureParents(parent); err != nil {
		return err
	}

	// CF_PLACEHOLDER_CREATE_FLAG_SUPERSEDE set unconditionally failed with
	// ERROR_CLOUD_FILE_INVALID_REQUEST on the very first create of a path
	// that had never existed -- confirmed on real Windows via
	// cmd/cfapi-volume-probe. Whatever the flag actually requires, it is not
	// "safe to pass even when there is nothing to supersede," so it is only
	// set when something is already there to overwrite.
	_, statErr := os.Stat(v.native(rel))
	alreadyExists := statErr == nil
	v.log.Debug("CreatePlaceholder", "baseDir", v.native(parent), "name", path.Base(rel),
		"root", v.root, "rel", rel, "alreadyExists", alreadyExists)
	if err := CreatePlaceholder(v.native(parent), path.Base(rel), PlaceholderOptions{
		Size:      item.Size,
		ModTime:   item.ModTime,
		IsDir:     item.IsDir,
		Supersede: alreadyExists,
		Identity:  fileIdentity(item.ID, rel),
	}); err != nil {
		return fmt.Errorf("create placeholder %s: %w", rel, err)
	}

	v.mu.Lock()
	v.items[rel] = item
	v.mu.Unlock()
	return nil
}

// ensureParents creates, as directory placeholders, whatever ancestors of
// dir do not already exist on disk. Ordinarily unnecessary -- the engine
// creates a folder before what is inside it -- but defensive against replay
// order the same way diskfs's own ensureParents is.
func (v *Volume) ensureParents(dir string) error {
	if dir == "." || dir == "/" || dir == "" {
		return nil
	}
	var missing []string
	for d := dir; d != "." && d != "/" && d != ""; d = path.Dir(d) {
		if _, err := os.Stat(v.native(d)); err == nil {
			break
		}
		missing = append(missing, d)
	}
	for i := len(missing) - 1; i >= 0; i-- {
		d := missing[i]
		parent := path.Dir(d)
		parentNative := v.root
		if parent != "." && parent != "/" && parent != "" {
			parentNative = v.native(parent)
		}
		if err := CreatePlaceholder(parentNative, path.Base(d), PlaceholderOptions{
			IsDir:     true,
			Supersede: true,
			Identity:  fileIdentity("", d),
		}); err != nil {
			return fmt.Errorf("create parent folder %s: %w", d, err)
		}
	}
	return nil
}

// RenamePlaceholder is a plain os.Rename. A placeholder is a real NTFS
// entry, so nothing Cf*-specific is needed to move one -- there is no
// CfRenamePlaceholder in this API; CF_CALLBACK_TYPE_NOTIFY_RENAME is a
// notification a provider *receives* when something else renames a
// placeholder, not a call it makes to perform one itself.
func (v *Volume) RenamePlaceholder(ctx context.Context, id, from, to string) error {
	fromRel, err := v.clean(from)
	if err != nil {
		return err
	}
	toRel, err := v.clean(to)
	if err != nil {
		return err
	}
	if fromRel == "" || toRel == "" || fromRel == toRel {
		return nil
	}
	if err := v.ensureParents(path.Dir(toRel)); err != nil {
		return err
	}
	if err := os.Rename(v.native(fromRel), v.native(toRel)); err != nil {
		return fmt.Errorf("move %s to %s: %w", fromRel, toRel, err)
	}

	v.mu.Lock()
	defer v.mu.Unlock()
	for p, it := range v.items {
		moved, ok := descend(p, fromRel, toRel)
		if !ok {
			continue
		}
		delete(v.items, p)
		if id != "" && p == fromRel {
			it.ID = id
		}
		v.items[moved] = it
	}
	return nil
}

func (v *Volume) RemovePlaceholder(ctx context.Context, p string) error {
	rel, err := v.clean(p)
	if err != nil {
		return err
	}
	if rel == "" {
		return errors.New("cfapi: refusing to delete the mount root")
	}
	if err := os.RemoveAll(v.native(rel)); err != nil {
		return fmt.Errorf("delete %s: %w", rel, err)
	}

	v.mu.Lock()
	defer v.mu.Unlock()
	for tracked := range v.items {
		if _, under := descend(tracked, rel, rel); under {
			delete(v.items, tracked)
		}
	}
	return nil
}

// SetPin is not implemented: the Cloud Filter pin attributes
// (FILE_ATTRIBUTE_PINNED / FILE_ATTRIBUTE_UNPINNED) and how they interact
// with CfSetPinState have not been explored yet. Capabilities reports
// Pinning: false, so the engine is expected to keep pin state itself and
// never call this.
func (v *Volume) SetPin(context.Context, string, vfs.PinState) error { return vfs.ErrUnsupported }

// Dehydrate is not implemented, for the same reason UpdatePlaceholder does
// not discard stale content: freeing local bytes safely needs
// CfUpdatePlaceholder against an exclusively-held handle, which this
// increment does not take on. See Capabilities.
func (v *Volume) Dehydrate(context.Context, string) error { return vfs.ErrUnsupported }

// LocalChanges is not implemented. Detecting an edit made directly through
// Explorer or another application needs either the NOTIFY_FILE_CLOSE_COMPLETION
// callback (registered but currently a no-op-by-omission -- Connection.FetchPlaceholders
// and the other notify callbacks are simply not wired up) or a USN journal
// scan, and neither is built yet. Until it is, this backend can serve reads
// but not carry local writes back to the server; that is a real limitation
// on par with the client's other known gaps, not a placeholder for later
// polish.
func (v *Volume) LocalChanges(context.Context) (<-chan vfs.LocalChange, error) {
	return nil, vfs.ErrUnsupported
}

// --- the OS asking for data ---------------------------------------------------

// handleFetchData answers a FETCH_DATA callback by fetching exactly the
// requested range from the engine's Fetcher and delivering it via
// Connection.TransferData. It never blocks indefinitely: every exit path
// either transfers data or calls FailTransfer, so a fetch failure surfaces
// to the application that triggered the read as an I/O error rather than a
// 60-second hang.
func (v *Volume) handleFetchData(conn *Connection, info, params uintptr) {
	offset, length := FetchDataRange(params)

	rel, err := v.relFromNormalized(NormalizedPath(info))
	if err != nil {
		v.log.Warn("FETCH_DATA for a path this volume cannot resolve", "error", err)
		conn.FailTransfer(info, offset, length)
		return
	}

	if length < 0 { // CF_EOF: "to the end of the file"
		v.mu.Lock()
		item, known := v.items[rel]
		v.mu.Unlock()
		if !known {
			v.log.Warn("FETCH_DATA for an untracked item", "path", rel)
			conn.FailTransfer(info, offset, length)
			return
		}
		length = item.Size - offset
	}

	if v.fetch == nil {
		v.log.Warn("FETCH_DATA with no fetcher configured", "path", rel)
		conn.FailTransfer(info, offset, length)
		return
	}

	// Buffered whole, not streamed in smaller TRANSFER_DATA calls, so a
	// single very large required range means a matching allocation here.
	// The driver's *required* range is normally what one read() call needs,
	// not a whole large file at once (that is what makes it "required"
	// rather than the much larger "optional" hint this handler ignores), so
	// this is a reasonable simplification for now and not the same risk as
	// buffering a whole file on every open.
	var buf bytes.Buffer
	if err := v.fetch.Fetch(v.mountCtx, rel, offset, length, &buf); err != nil {
		v.log.Warn("fetch failed", "path", rel, "offset", offset, "length", length, "error", err)
		conn.FailTransfer(info, offset, length)
		return
	}

	if err := conn.TransferData(info, buf.Bytes(), offset); err != nil {
		v.log.Warn("CfExecute TRANSFER_DATA failed", "path", rel, "error", err)
	}
}

// relFromNormalized converts a CF_CALLBACK_INFO NormalizedPath into a
// mount-relative slash path. Deliberately not identity-blob based; see
// NormalizedPath's own doc comment in syscall_windows.go for why. The
// conversion logic itself lives in path.go, free of any Windows-only
// import, so it is exercised by this package's ordinary test suite.
func (v *Volume) relFromNormalized(normalized string) (string, error) {
	return relFromVolumePath(normalized, v.rootVol)
}

// clean turns a mount-relative path from the engine into a safe relative
// path. See cleanRelPath in path.go.
func (v *Volume) clean(p string) (string, error) {
	return cleanRelPath(p, isWindowsAbs)
}

func (v *Volume) native(rel string) string {
	return filepath.Join(v.root, filepath.FromSlash(rel))
}
