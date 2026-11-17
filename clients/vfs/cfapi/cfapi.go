//go:build windows

// See doc.go for the design and the history of what has been verified on
// real Windows so far. This file is the Volume implementation built on top
// of that: registration, connection, and the FETCH_DATA round trip are
// proven; everything here about *scope* -- what this file does and
// deliberately does not yet do -- is explained inline, closest to the
// relevant method.
package cfapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/windows"

	"github.com/greenlogles/fileyard/clients/vfs"
)

var (
	_ vfs.Volume           = (*Volume)(nil)
	_ vfs.LocalEditApplier = (*Volume)(nil)
	_ vfs.LocalReconciler  = (*Volume)(nil)
	_ vfs.Notifier         = (*Volume)(nil)
	_ vfs.Uninstaller      = (*Volume)(nil)
	_ vfs.SpaceReclaimer   = (*Volume)(nil)
)

const providerName = "FileYard"

// localChangesBuffer bounds how many locally-observed edits this backend
// holds before the engine's next drainLocalChanges call. Unlike diskfs's
// ScanLocal, there is no periodic rescan behind this to catch what an
// overflow would drop, so emit blocks rather than discarding once the buffer
// is full -- see emit's own comment. The buffer exists only to absorb a burst
// (a user unzipping an archive into the mount) without stalling the OS
// callback thread that produced it on every single event.
const localChangesBuffer = 4096

// Volume is one mount served through the Cloud Filter API: a real NTFS
// directory tree of placeholders, hydrated on demand.
type Volume struct {
	root string // absolute native path, e.g. C:\Users\alex\FileYard
	// rootVol is root relative to its volume. Windows supplies this form for
	// RENAME_COMPLETION's SourcePath.
	rootVol string
	// rootNormalized is root in the device-path form CF_CALLBACK_INFO's
	// NormalizedPath uses (for example, \Device\HarddiskVolume3\Users\...).
	// It cannot be derived from a drive-letter path: volume mount points and
	// the non-persistent device name are resolved by the platform.
	rootNormalized string
	version        string
	fetch          vfs.Fetcher
	log            *slog.Logger

	mountCtx    context.Context
	cancelMount context.CancelFunc
	conn        *Connection

	// localChanges is published to by the NOTIFY_*_COMPLETION handlers below
	// and drained by the engine via LocalChanges. Built once in New and never
	// replaced, so LocalChanges can hand out the same channel on every call.
	localChanges chan vfs.LocalChange
	// selfOps suppresses the notify callbacks this backend's own
	// RenamePlaceholder/RemovePlaceholder/updateAndDehydrate/Dehydrate/SetPin
	// calls trigger -- see selfOps' own doc comment in path.go.
	selfOps *selfOps
	// settle holds paths the folder watcher and close notifications report
	// until they stop changing -- see watch_windows.go and settle.go.
	settle *settler
	// notify passes notices to the engine; see vfs.Notifier.
	notify func(vfs.Notice)

	// state is where v.items is persisted between process restarts -- see
	// loadState/saveStateLocked. Empty disables persistence (cmd/cfapi-volume-probe
	// and other throwaway probes have no mount to key a state file off of).
	state string

	mu    sync.Mutex
	items map[string]vfs.Item // mount-relative slash path -> last known item
	// dirty is set when items holds additions the state file does not; see
	// saveSoonLocked.
	dirty   bool
	savedAt time.Time

	fetchMu       sync.Mutex
	activeFetches map[int64]context.CancelFunc
}

// New builds a volume rooted at dir. version is the sync provider version
// string CfRegisterSyncRoot records for telemetry; it has no behavioral
// effect. statePath is where v.items is persisted across restarts (see
// loadState) -- pass "" to disable persistence, for a throwaway caller with
// no mount to key a state file off of (cmd/cfapi-volume-probe and friends).
func New(dir, statePath, version string, fetch vfs.Fetcher, log *slog.Logger) (*Volume, error) {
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
		root:          root,
		rootVol:       filepath.ToSlash(strings.TrimPrefix(root, filepath.VolumeName(root))),
		version:       version,
		state:         statePath,
		fetch:         fetch,
		log:           log,
		items:         map[string]vfs.Item{},
		localChanges:  make(chan vfs.LocalChange, localChangesBuffer),
		selfOps:       newSelfOps(),
		settle:        newSettler(),
		activeFetches: make(map[int64]context.CancelFunc),
	}, nil
}

// Name identifies the mechanism in logs and in the UI.
func (v *Volume) Name() string { return "cfapi" }

// Capabilities: real placeholders with byte-range hydration (see
// handleFetchData), dehydration and OS-recorded pinning via CfUpdatePlaceholder
// and CfSetPinState (see Dehydrate and SetPin) -- neither exercised on real
// Windows yet, see doc.go.
func (v *Volume) Capabilities() vfs.Capabilities {
	return vfs.Capabilities{Placeholders: true, PartialHydration: true, Dehydration: true, Pinning: true}
}

// Root is the directory this volume is registered as a sync root under.
func (v *Volume) Root() string { return v.root }

func (v *Volume) Start(ctx context.Context) error {
	v.log.Info("starting CFAPI volume", "root", v.root, "providerVersion", v.version)
	if err := os.MkdirAll(v.root, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", v.root, err)
	}
	// Without this, v.items starts empty on every process restart even
	// though the placeholders it describes are still sitting on disk from
	// the last run (disk is the source of truth; nothing here deletes them
	// on Stop). The first Reconcile pass after Start then finds the entire
	// already-synced tree "untracked" and reports it as newly created --
	// push.go's identical-content check keeps that from re-uploading
	// anything, but every file gets hydrated and hashed for nothing, and
	// anything that has genuinely diverged forks instead of behaving like
	// the ordinary edit it is.
	if err := v.loadState(); err != nil {
		v.log.Warn("could not load the sync state; starting from the tree on disk",
			"path", v.state, "error", err)
	}
	v.mountCtx, v.cancelMount = context.WithCancel(context.Background())
	rootNormalized, err := NormalizedPathForRoot(v.root)
	if err != nil {
		v.cancelMount()
		return fmt.Errorf("resolve sync root path: %w", err)
	}
	v.rootNormalized = rootNormalized
	v.log.Debug("resolved CFAPI sync root", "root", v.root, "normalizedRoot", v.rootNormalized,
		"volumeRelativeRoot", v.rootVol)

	// The shell registration first, as OpenCloud and Nextcloud do; see
	// shellreg_windows.go. Not fatal: without it files still sync, Explorer
	// just shows them without cloud states.
	if out, err := RegisterWithShell(v.mountCtx, v.root, v.version); err != nil {
		v.log.Warn("could not register the folder with Explorer; files sync but show no cloud status",
			"root", v.root, "error", err)
	} else {
		v.log.Info("registered the folder with Explorer", "root", v.root, "result", out)
	}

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
		CancelFetchData: func(info, params uintptr) {
			v.handleCancelFetchData(info, params)
		},
		// FetchPlaceholders answers defensively rather than staying nil.
		// Every directory placeholder this package creates carries
		// CF_PLACEHOLDER_CREATE_FLAG_DISABLE_ON_DEMAND_POPULATION, which
		// tells the platform never to call FETCH_PLACEHOLDERS on it in the
		// first place -- sound only because the engine creates every child
		// through CreatePlaceholder itself, proactively, as the journal
		// delivers it, never because this backend answers a lazy
		// directory-listing request. handleFetchPlaceholders is what
		// happens if that assumption is ever wrong anyway: a nil callback
		// would leave the platform waiting the full 60 seconds for a
		// CfExecute reply that never comes (Connection's own wrapper simply
		// returns without one), where this responds immediately with zero
		// entries and re-asserts DISABLE_ON_DEMAND_POPULATION.
		FetchPlaceholders: func(info, params uintptr) {
			v.handleFetchPlaceholders(conn, info, params)
		},
		CloseCompletion: func(info, params uintptr) {
			v.handleCloseCompletion(info, params)
		},
		DeleteCompletion: func(info, params uintptr) {
			v.handleDeleteCompletion(info, params)
		},
		RenameCompletion: func(info, params uintptr) {
			v.handleRenameCompletion(info, params)
		},
	}
	if err := ConnectSyncRoot(v.root, conn); err != nil {
		v.cancelMount()
		return fmt.Errorf("connect sync root: %w", err)
	}
	v.conn = conn
	v.log.Info("connected CFAPI sync root", "root", v.root)
	v.startWatcher(v.mountCtx)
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
	v.log.Info("stopping CFAPI volume", "root", v.root)
	if v.cancelMount != nil {
		v.cancelMount()
	}
	// Flushes additions saveSoonLocked deferred, and retries any save that
	// failed earlier.
	v.mu.Lock()
	saveErr := v.saveStateLocked()
	v.mu.Unlock()
	if saveErr != nil {
		v.log.Warn("could not save the sync state", "path", v.state, "error", saveErr)
	}
	if v.conn == nil {
		return nil
	}
	if err := DisconnectSyncRoot(v.conn); err != nil {
		return fmt.Errorf("disconnect sync root: %w", err)
	}
	v.conn = nil
	v.log.Info("disconnected CFAPI sync root", "root", v.root)
	return nil
}

// loadState reads a previous run's v.items from disk, so a restart does not
// mistake the whole already-synced tree on disk for brand new local files
// (see Start's own comment on why that matters). Mirrors diskfs's
// loadState/saveStateLocked -- same failure handling: a missing or corrupt
// file is not fatal, since the identical-content check in push.go still
// keeps a completely empty v.items from re-uploading anything, just wastes
// the work loadState exists to avoid.
func (v *Volume) loadState() error {
	if v.state == "" {
		return nil
	}
	payload, err := os.ReadFile(v.state)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read sync state: %w", err)
	}
	var items map[string]vfs.Item
	if err := json.Unmarshal(payload, &items); err != nil {
		return fmt.Errorf("parse sync state: %w", err)
	}
	v.mu.Lock()
	if items != nil {
		v.items = items
	}
	v.mu.Unlock()
	return nil
}

// saveSoonLocked is for additions and updates; removals and renames call
// saveStateLocked at once. Same asymmetry as diskfs: an addition lost to a
// crash is a placeholder the state does not know, which Reconcile offers as
// new and the engine settles by hash, while a lost removal would be reported
// as the user deleting the file. Rewriting the whole file per placeholder
// made the initial walk of an online-only mount quadratic. Called with mu held.
func (v *Volume) saveSoonLocked() error {
	v.dirty = true
	if time.Since(v.savedAt) < stateSaveInterval {
		return nil
	}
	return v.saveStateLocked()
}

// stateSaveInterval bounds how often saveSoonLocked rewrites the state file.
const stateSaveInterval = 2 * time.Second

// saveStateLocked writes v.items atomically. Called with v.mu held. Removals
// and renames write it at once, additions at most every stateSaveInterval,
// and Reconcile and Stop flush what is left: this file is the only thing
// standing between a restart and every already-synced placeholder looking
// newly created.
func (v *Volume) saveStateLocked() error {
	if v.state == "" {
		return nil
	}
	payload, err := json.Marshal(v.items)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(v.state), 0o700); err != nil {
		return err
	}
	tmp := v.state + ".tmp"
	if err := os.WriteFile(tmp, payload, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, v.state); err != nil {
		return err
	}
	v.dirty = false
	v.savedAt = time.Now()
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
// (*daemon).RemoveMount in cmd/fileyard-sync).
func (v *Volume) Uninstall(ctx context.Context) error {
	if err := UnregisterFromShell(ctx, v.root); err != nil {
		v.log.Warn("could not remove the folder's Explorer registration", "root", v.root, "error", err)
	}
	return UnregisterSyncRoot(v.root)
}

// --- the pull direction ------------------------------------------------------

// CreatePlaceholder and UpdatePlaceholder share one path: both must be safe
// to call again for something that already exists (Volume's own contract),
// and CF_PLACEHOLDER_CREATE_FLAG_SUPERSEDE is exactly "overwrite metadata
// for an existing placeholder instead of failing", so there is mostly no
// reason for a second code path -- the one exception, upsert's call to
// updateAndDehydrate when a tracked file's etag has changed, is upsert's own
// concern; see its comment for why CreatePlaceholder+Supersede alone would
// leave a hydrated placeholder serving stale content forever.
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

	v.mu.Lock()
	prev, wasTracked := v.items[rel]
	v.mu.Unlock()
	_, statErr := os.Stat(v.native(rel))
	alreadyExists := statErr == nil

	// A directory that already exists needs no CreatePlaceholder call at
	// all, tracked by this process or not: a directory carries no content to
	// verify, so there is nothing Supersede could usefully refresh, and
	// re-superseding one that already has children on disk was observed on
	// real Windows to fail outright with ERROR_ALREADY_EXISTS (0x800700B7)
	// instead of the metadata-only refresh the platform documents.
	// Deliberately not gated on wasTracked: walk() has no "already done"
	// check of its own (see its comment in engine.go), so its very first
	// run against a state file that does not exist yet sees every directory
	// on disk as "untracked" even when it is real, already-synced content
	// from an earlier run -- exactly the case this must also cover.
	if item.IsDir && alreadyExists {
		if v.adoptLocal(rel, item) {
			return nil
		}
		v.mu.Lock()
		v.items[rel] = item
		saveErr := v.saveSoonLocked()
		v.mu.Unlock()
		if saveErr != nil {
			v.log.Warn("could not save the sync state", "path", v.state, "error", saveErr)
		}
		return nil
	}

	// The file equivalent, but gated on wasTracked: adopting an untracked
	// file just because its path already exists would skip ever comparing
	// its actual bytes, unlike push.go's identical-content check on the
	// upload side. A file this process already tracked with a matching etag
	// (size+mtime) has nothing to refresh either.
	if wasTracked && alreadyExists && prev.ETag == item.ETag {
		v.mu.Lock()
		v.items[rel] = item
		saveErr := v.saveSoonLocked()
		v.mu.Unlock()
		if saveErr != nil {
			v.log.Warn("could not save the sync state", "path", v.state, "error", saveErr)
		}
		return nil
	}

	// A file whose etag changed while it was already a placeholder here may
	// be holding locally hydrated bytes that no longer match the server.
	// refreshPlaceholder below only ever touches metadata (CfCreatePlaceholders'
	// own documentation), so left alone it would serve stale content under a
	// new size forever -- the gap this package's doc.go used to record as
	// deliberately unfixed. updateAndDehydrate is the only way to invalidate
	// it safely.
	if wasTracked && alreadyExists && !item.IsDir && prev.ETag != "" && item.ETag != "" && prev.ETag != item.ETag {
		if err := v.updateAndDehydrate(rel, item); err != nil {
			// Not escalated: the file may be open elsewhere (a sharing
			// violation) or not currently in-sync, both real and recoverable
			// conditions. Falling through to refreshPlaceholder is exactly
			// today's behavior before this fix existed -- stale content
			// keeps being served until a later attempt succeeds, not a
			// regression.
			v.log.Warn("could not invalidate stale local content; leaving it in place",
				"path", rel, "error", err)
		} else {
			v.mu.Lock()
			v.items[rel] = item
			if err := v.saveSoonLocked(); err != nil {
				v.log.Warn("could not save the sync state", "path", v.state, "error", err)
			}
			v.mu.Unlock()
			return nil
		}
	}

	v.log.Debug("CreatePlaceholder", "root", v.root, "rel", rel, "alreadyExists", alreadyExists)
	return v.refreshPlaceholder(rel, item)
}

// refreshPlaceholder creates or refreshes a placeholder's metadata and
// identity via CfCreatePlaceholders' CF_PLACEHOLDER_CREATE_FLAG_SUPERSEDE --
// content untouched either way. Shared by upsert's ordinary path and
// MarkSynced, which must never take upsert's dehydrate branch: the whole
// point of MarkSynced is that the local bytes already match the server
// exactly (this backend just uploaded them), so discarding them would throw
// away the only copy that exists.
func (v *Volume) refreshPlaceholder(rel string, item vfs.Item) error {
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
	attributes := uint32(windows.FILE_ATTRIBUTE_NORMAL)
	if item.IsDir {
		attributes = windows.FILE_ATTRIBUTE_DIRECTORY
	}
	if err := CreatePlaceholder(v.native(parent), path.Base(rel), PlaceholderOptions{
		Size:           item.Size,
		ModTime:        item.ModTime,
		IsDir:          item.IsDir,
		Supersede:      alreadyExists,
		Identity:       fileIdentity(item.ID, rel),
		FileAttributes: attributes,
	}); err != nil {
		return fmt.Errorf("create placeholder %s: %w", rel, err)
	}
	v.log.Debug("placeholder metadata applied", "path", rel, "size", item.Size,
		"directory", item.IsDir, "supersede", alreadyExists, "attributes", attributes)

	v.mu.Lock()
	v.items[rel] = item
	if err := v.saveSoonLocked(); err != nil {
		v.log.Warn("could not save the sync state", "path", v.state, "error", err)
	}
	v.mu.Unlock()
	return nil
}

// updateAndDehydrate refreshes a file placeholder's metadata and identity and
// discards any locally hydrated content, via CfUpdatePlaceholder -- the only
// way to safely invalidate bytes a user already downloaded once the server's
// copy has moved on. Never called for directories: CF_UPDATE_FLAG_DEHYDRATE
// is documented as files only.
//
// Marks rel as a self-op first: opening and closing this handle triggers the
// same NOTIFY_FILE_CLOSE_COMPLETION callback a user's own open would, and
// without suppression handleCloseCompletion could race v.items being updated
// by the caller and read this update as a local edit.
//
// The pin state is read first and written back afterwards, for two reasons.
// CF_PIN_STATE_PINNED is documented to make the platform "fail any
// dehydration request", so a file the user chose to keep on the device would
// otherwise refuse the update, and upsert would fall back to a metadata-only
// refresh that serves the old bytes under the new size. And OpenCloud's
// client (cfapiwrapper.cpp, updatePlaceholderState) restores the pin after
// every CfUpdatePlaceholder because it observed the update dropping it.
//
// Restoring PINNED leaves a dehydrated, pinned file: correct content on next
// open, but nothing in this client hydrates pinned files proactively yet.
//
// Unverified: CfUpdatePlaceholder, CfGetPlaceholderInfo and CfSetPinState
// have never run on real Windows through this package. See doc.go.
func (v *Volume) updateAndDehydrate(rel string, item vfs.Item) error {
	v.selfOps.mark(rel)
	h, err := openPlaceholderHandle(v.native(rel), windows.GENERIC_READ|windows.GENERIC_WRITE, true)
	if err != nil {
		return fmt.Errorf("open for exclusive access: %w", err)
	}
	defer windows.CloseHandle(h)

	pin, pinErr := PlaceholderPinState(h)
	if pinErr != nil {
		v.log.Warn("could not read pin state before update; it may not survive", "path", rel, "error", pinErr)
	}
	if pinErr == nil && pin == pinStatePinned {
		if err := SetPinState(h, pinStateUnspecified, setPinFlagNone); err != nil {
			return fmt.Errorf("lift pin before dehydrating: %w", err)
		}
	}

	meta := &PlaceholderMetadata{Size: item.Size, ModTime: item.ModTime}
	updateErr := UpdatePlaceholder(h, meta, fileIdentity(item.ID, rel), updateFlagDehydrate|updateFlagMarkInSync)

	if pinErr == nil {
		if err := SetPinState(h, pin, setPinFlagNone); err != nil {
			v.log.Warn("could not restore pin state after update", "path", rel, "pin", pin, "error", err)
		}
	}
	return updateErr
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
			IsDir:          true,
			Supersede:      true,
			Identity:       fileIdentity("", d),
			FileAttributes: windows.FILE_ATTRIBUTE_DIRECTORY,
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
	fromInfo, fromErr := os.Lstat(v.native(fromRel))
	toInfo, toErr := os.Lstat(v.native(toRel))
	switch {
	case fromErr != nil && toErr == nil:
		// Already where the server says it is: most often this client's own
		// rename, coming back through the journal. Applying a change twice
		// must be harmless, so only the tracking follows.
		v.log.Debug("rename already applied locally", "from", fromRel, "to", toRel)
		v.moveTracking(id, fromRel, toRel)
		return nil
	case fromErr != nil:
		// Nothing local under either name. The engine creates it fresh.
		return fmt.Errorf("%w: %s", vfs.ErrNotFound, fromRel)
	case toErr == nil && !os.SameFile(fromInfo, toInfo):
		// Something else already has the new name here. Neither copy is ours
		// to discard: the local one moves aside under a conflicted-copy name,
		// is uploaded from there like any new file, and the user decides.
		if err := v.moveAside(toRel); err != nil {
			return err
		}
	}
	if err := v.ensureParents(path.Dir(toRel)); err != nil {
		return err
	}
	// Marked before the rename: os.Rename is indistinguishable, at the NTFS
	// level, from a user renaming the same path in Explorer, so
	// NOTIFY_RENAME_COMPLETION fires either way. Without this,
	// handleRenameCompletion would report every server-driven rename right
	// back to the engine as though the user had just made it.
	v.selfOps.mark(fromRel)
	if err := os.Rename(v.native(fromRel), v.native(toRel)); err != nil {
		return fmt.Errorf("move %s to %s: %w", fromRel, toRel, err)
	}
	v.moveTracking(id, fromRel, toRel)
	return nil
}

// moveTracking re-keys v.items for a rename, descendants included.
func (v *Volume) moveTracking(id, fromRel, toRel string) {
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
	if err := v.saveStateLocked(); err != nil {
		v.log.Warn("could not save the sync state", "path", v.state, "error", err)
	}
}

// moveAside renames a local item out of the way of an incoming server rename.
// Only an item this backend does not track: a tracked one would need its
// server copy moved too, and guessing at that is how files are lost, so the
// change is refused instead and the engine reports it.
func (v *Volume) moveAside(rel string) error {
	v.mu.Lock()
	_, tracked := v.items[rel]
	v.mu.Unlock()
	if tracked {
		return fmt.Errorf("%s already exists on this computer and is synced; rename or move it, then sync again", rel)
	}
	aside := vfs.LocalConflictName(rel, time.Now(), func(p string) bool {
		_, err := os.Lstat(v.native(p))
		return err == nil
	})
	if err := os.Rename(v.native(rel), v.native(aside)); err != nil {
		return fmt.Errorf("move %s aside: %w", rel, err)
	}
	v.log.Warn("a local file had the name the server gave another file; kept both",
		"path", rel, "local copy now at", aside)
	v.notifyUser(vfs.Notice{Kind: "conflict", Path: aside,
		Message: fmt.Sprintf("%s on this computer was renamed to %s, because the server gave its name to another file. Both are kept; compare them and delete the one you do not need.", rel, aside)})
	// Untracked, so the watcher reports it under its new name and it is
	// uploaded like any new file.
	v.settle.observe(aside)
	return nil
}

// SetNotify implements vfs.Notifier.
func (v *Volume) SetNotify(f func(vfs.Notice)) {
	v.mu.Lock()
	v.notify = f
	v.mu.Unlock()
}

func (v *Volume) notifyUser(n vfs.Notice) {
	v.mu.Lock()
	f := v.notify
	v.mu.Unlock()
	if f != nil {
		f(n)
	}
}

func (v *Volume) RemovePlaceholder(ctx context.Context, p string) error {
	rel, err := v.clean(p)
	if err != nil {
		return err
	}
	if rel == "" {
		return errors.New("cfapi: refusing to delete the mount root")
	}

	// Marked before the delete, for the same reason RenamePlaceholder marks
	// fromRel: os.RemoveAll triggers NOTIFY_DELETE_COMPLETION regardless of
	// who deleted the path, per item -- every descendant this backend is
	// tracking is marked too, since a recursive directory delete is expected
	// to notify once per item, not once for the top.
	v.mu.Lock()
	v.selfOps.mark(rel)
	for tracked := range v.items {
		if _, under := descend(tracked, rel, rel); under {
			v.selfOps.mark(tracked)
		}
	}
	v.mu.Unlock()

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
	if err := v.saveStateLocked(); err != nil {
		v.log.Warn("could not save the sync state", "path", v.state, "error", err)
	}
	return nil
}

// SetPin calls CfSetPinState. vfs.PinUnspecified/PinOnline/PinOffline map to
// CF_PIN_STATE_INHERIT/UNPINNED/PINNED -- see the pinState* constants' own
// comments in types.go for why those three, not the more literal-looking
// UNSPECIFIED, are the right targets.
//
// Unverified: CfSetPinState has never run on real Windows through this
// package. See doc.go.
func (v *Volume) SetPin(ctx context.Context, p string, pin vfs.PinState) error {
	rel, err := v.clean(p)
	if err != nil {
		return err
	}
	native := v.root
	if rel != "" {
		native = v.native(rel)
	}
	state, err := cfPinState(pin)
	if err != nil {
		return err
	}

	h, err := openPlaceholderHandle(native, windows.GENERIC_READ, false)
	if err != nil {
		return fmt.Errorf("open %s: %w", rel, err)
	}
	defer windows.CloseHandle(h)
	return SetPinState(h, state, setPinFlagNone)
}

func cfPinState(pin vfs.PinState) (uint32, error) {
	switch pin {
	case vfs.PinUnspecified:
		return pinStateInherit, nil
	case vfs.PinOnline:
		return pinStateUnpinned, nil
	case vfs.PinOffline:
		return pinStatePinned, nil
	default:
		return 0, fmt.Errorf("cfapi: unknown pin state %d", pin)
	}
}

// FreeUpSpace dehydrates every locally hydrated file under this mount in one
// call, via CfSetPinState(CF_PIN_STATE_UNPINNED, CF_SET_PIN_FLAG_RECURSE) on
// the mount root -- CF_PIN_STATE_UNPINNED's own documentation: "the sync
// provider will be notified to dehydrate/invalidate the placeholder's
// content on-disk asynchronously." The platform does the walk and the
// dehydration itself; this package only asks for it, which is why this does
// not go through updateAndDehydrate the way Dehydrate does for a single
// file -- there is no one handle to hold exclusively for an operation the
// platform performs on its own schedule across the whole tree.
//
// Unverified: never run on real Windows. See doc.go.
func (v *Volume) FreeUpSpace(ctx context.Context) error {
	h, err := openPlaceholderHandle(v.root, windows.GENERIC_READ, false)
	if err != nil {
		return fmt.Errorf("open mount root: %w", err)
	}
	defer windows.CloseHandle(h)
	return SetPinState(h, pinStateUnpinned, setPinFlagRecurse)
}

// Dehydrate discards a file's locally hydrated content via CfUpdatePlaceholder,
// leaving the placeholder itself in place. Refuses a directory outright
// (CF_UPDATE_FLAG_DEHYDRATE is documented as files only) rather than passing
// it through and letting the platform reject it -- vfs.ErrUnsupported is
// what the engine's own contract says to return rather than treat as a
// failure.
//
// Unverified: CfUpdatePlaceholder has never run on real Windows through this
// package. See doc.go.
func (v *Volume) Dehydrate(ctx context.Context, p string) error {
	rel, err := v.clean(p)
	if err != nil {
		return err
	}
	if rel == "" {
		return errors.New("cfapi: refusing to dehydrate the mount root")
	}

	v.mu.Lock()
	item, tracked := v.items[rel]
	v.mu.Unlock()
	if tracked && item.IsDir {
		return vfs.ErrUnsupported
	}

	v.selfOps.mark(rel)
	h, err := openPlaceholderHandle(v.native(rel), windows.GENERIC_READ|windows.GENERIC_WRITE, true)
	if err != nil {
		return fmt.Errorf("open for exclusive access: %w", err)
	}
	defer windows.CloseHandle(h)
	// meta is nil: this is a user-requested "free up space," not a content
	// change, and CfUpdatePlaceholder's own documentation is explicit that a
	// zero FsMetadata is never a safe stand-in for "leave it alone" -- a
	// zero FileSize truncates the file. Passing nil is what leaves every
	// field untouched; see UpdatePlaceholder's own doc comment.
	return UpdatePlaceholder(h, nil, nil, updateFlagDehydrate|updateFlagMarkInSync)
}

// LocalChanges returns the channel handleCloseCompletion, handleDeleteCompletion
// and handleRenameCompletion publish to below. Always the same channel on
// every call: it is a subscription set up once in Start (the callback table
// ConnectSyncRoot registers there), not a poll, and the engine's own
// contract (core.Engine.drainLocalChanges) calls this once and holds the
// result rather than re-subscribing every cycle.
func (v *Volume) LocalChanges(context.Context) (<-chan vfs.LocalChange, error) {
	return v.localChanges, nil
}

// emit delivers a locally-observed change to whoever is draining
// LocalChanges. Blocks, bounded by mountCtx, rather than dropping when the
// buffer (localChangesBuffer) is full: unlike diskfs's ScanLocal, there is no
// periodic rescan behind this that would eventually notice a dropped edit --
// a full buffer here is not a hint to be discarded but a signal the engine is
// falling behind, and this is what applies backpressure for it (see
// vfs.Volume.LocalChanges' own doc comment on exactly this tradeoff).
func (v *Volume) emit(c vfs.LocalChange) {
	select {
	case v.localChanges <- c:
	case <-v.mountCtx.Done():
	}
}

// --- the LocalEditApplier half: acting on an edit LocalChanges reported -----

// OpenLocal reads the bytes of a local file for upload. Serves both an
// already-hydrated placeholder and an ordinary file the user saved directly
// into the mount without ever going through CreatePlaceholder -- ordinary
// os.Open, since both are plain NTFS files by the time an application can
// read or write them.
func (v *Volume) OpenLocal(ctx context.Context, p string) (io.ReadCloser, error) {
	rel, err := v.clean(p)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(v.native(rel))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, vfs.ErrNotFound
		}
		return nil, err
	}
	return f, nil
}

// MarkSynced records the server's view of a path this backend reported as a
// local edit. Goes through refreshPlaceholder, never upsert: the file this
// backend just uploaded already matches the server exactly, so upsert's
// etag-changed-since-last-seen dehydrate branch must never fire here -- it
// would discard the only copy of the bytes that exist.
func (v *Volume) MarkSynced(ctx context.Context, item vfs.Item) error {
	rel, err := v.clean(item.Path)
	if err != nil {
		return err
	}
	if rel == "" {
		return nil
	}
	if v.adoptLocal(rel, item) {
		return nil
	}
	// A folder the user made locally is already on disk, and superseding an
	// existing directory fails with ERROR_ALREADY_EXISTS (0x800700B7, seen on
	// real Windows), the same case upsert adopts without the call. Without
	// this the folder never enters v.items, so every Reconcile reports it as
	// new again and every cycle that runs one fails.
	if item.IsDir {
		if fi, err := os.Stat(v.native(rel)); err == nil && fi.IsDir() {
			v.mu.Lock()
			v.items[rel] = item
			saveErr := v.saveSoonLocked()
			v.mu.Unlock()
			if saveErr != nil {
				v.log.Warn("could not save the sync state", "path", v.state, "error", saveErr)
			}
			return nil
		}
	}
	return v.refreshPlaceholder(rel, item)
}

// adoptLocal converts an item the user created in the folder -- an ordinary
// file or directory, not a placeholder -- into a placeholder marked in sync,
// keeping its bytes, the way OpenCloud's and Nextcloud's clients do. Left as
// an ordinary item, Explorer shows it as not in sync for as long as it
// exists. Reports false, having changed nothing, when rel is already a
// placeholder or conversion fails; the caller then does what it did before.
//
// A file is recorded with its local size and time rather than the server's:
// the bytes are the same, and recording the server's upload time would read
// as a local edit at the next Reconcile.
//
// Unverified: never run on real Windows. See doc.go.
func (v *Volume) adoptLocal(rel string, item vfs.Item) bool {
	native := v.native(rel)
	fi, err := os.Stat(native)
	if err != nil || fi.IsDir() != item.IsDir || isPlaceholder(native) {
		return false
	}
	if err := ConvertToPlaceholder(native, fileIdentity(item.ID, rel)); err != nil {
		v.log.Warn("could not turn a local item into a placeholder; Explorer may show it as not in sync",
			"path", rel, "error", err)
		return false
	}
	recorded := item
	if !item.IsDir {
		recorded.Size, recorded.ModTime = fi.Size(), fi.ModTime()
	}
	v.mu.Lock()
	v.items[rel] = recorded
	saveErr := v.saveSoonLocked()
	v.mu.Unlock()
	if saveErr != nil {
		v.log.Warn("could not save the sync state", "path", v.state, "error", saveErr)
	}
	v.log.Debug("converted a local item into a placeholder", "path", rel, "directory", item.IsDir)
	return true
}

// Forget drops a path from what this backend is tracking, without touching
// disk -- the file is already gone by the time the engine calls this, having
// carried its deletion to the server.
func (v *Volume) Forget(ctx context.Context, p string) error {
	rel, err := v.clean(p)
	if err != nil {
		return err
	}
	v.mu.Lock()
	delete(v.items, rel)
	if err := v.saveStateLocked(); err != nil {
		v.log.Warn("could not save the sync state", "path", v.state, "error", err)
	}
	v.mu.Unlock()
	return nil
}

// Overwrite materializes the server's copy over a local file with changes of
// its own -- called only once those changes are already safe on the server
// under a conflicted-copy name (see push.go's fork). This backend has no
// download-to-disk step to reuse the way diskfs's does: a placeholder's
// content is never fetched eagerly, only on demand. So Overwrite dehydrates
// the existing placeholder via updateAndDehydrate so the next read re-fetches
// the server's bytes instead of continuing to serve the superseded ones; if
// that fails (not yet a placeholder at all, for instance -- an ordinary file
// the user created that was never run through CreatePlaceholder), it falls
// back to removing and recreating the placeholder outright, which is a
// delete-and-recreate of local bytes and exactly what Overwrite is
// documented to be allowed to do.
func (v *Volume) Overwrite(ctx context.Context, item vfs.Item) error {
	rel, err := v.clean(item.Path)
	if err != nil {
		return err
	}
	if rel == "" {
		return nil
	}

	if err := v.updateAndDehydrate(rel, item); err == nil {
		v.mu.Lock()
		v.items[rel] = item
		if err := v.saveSoonLocked(); err != nil {
			v.log.Warn("could not save the sync state", "path", v.state, "error", err)
		}
		v.mu.Unlock()
		return nil
	}
	if err := v.RemovePlaceholder(ctx, rel); err != nil {
		return fmt.Errorf("clear the local copy before overwriting: %w", err)
	}
	return v.refreshPlaceholder(rel, item)
}

// Reconcile walks the local tree and compares it against what this backend
// last recorded, as a fallback against a missed NOTIFY_*_COMPLETION
// notification -- see vfs.LocalReconciler's own doc comment for why the
// channel alone cannot guarantee nothing is ever dropped.
//
// Called by the engine strictly after the pull phase within one cycle
// (core.Engine.syncOnce), never concurrently with it: a rename or delete
// this backend just applied itself is not mistaken for local drift, because
// v.items and disk are already consistent with each other by the time this
// runs, whatever the matching notification's own timing turns out to be --
// no self-op suppression is needed here for that reason.
//
// Renames are not detected as renames from the walk's shape alone -- a
// before-snapshot and an after-snapshot carry no notion of identity between
// them, the same restraint diskfs's own scanner applies and for the same
// reason (CLAUDE.md: "the client's scanner will not guess at a move"). But
// unlike diskfs's ordinary files, a placeholder's content may exist only on
// the server: an item the user never fully downloaded (PinOnline, or simply
// never opened) is a stub on disk with no local bytes at all. Reporting its
// rename as a plain delete-plus-create would remove the server's only copy
// and then fail to re-upload it (push.go's create needs to read the file to
// send it, and there is nothing here to read), so pairLocalRenames matches a
// vanished path against a newly-appeared one by size and modtime -- exactly
// the same timid, unique-match-only heuristic internal/index's own
// pairRenames applies server-side -- and reports a single LocalRename
// instead, which push.go carries out as a metadata-only server Move.
//
// Unverified: never run on real Windows. See doc.go.
func (v *Volume) Reconcile(ctx context.Context) ([]vfs.LocalChange, error) {
	v.mu.Lock()
	if v.dirty {
		if err := v.saveStateLocked(); err != nil {
			v.log.Warn("could not save the sync state", "path", v.state, "error", err)
		}
	}
	known := make(map[string]vfs.Item, len(v.items))
	for p, it := range v.items {
		known[p] = it
	}
	v.mu.Unlock()

	seen := make(map[string]bool, len(known))
	var changes []vfs.LocalChange
	var createdCandidates, deletedCandidates []renameCandidate
	walkErr := filepath.WalkDir(v.root, func(native string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if native == v.root {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(v.root, native)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if vfs.IsExcludedName(rel) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		seen[rel] = true

		prev, tracked := known[rel]
		if d.IsDir() {
			if !tracked {
				changes = append(changes, vfs.LocalChange{Kind: vfs.LocalCreate, Path: rel, IsDir: true})
			}
			return nil
		}

		info, err := d.Info()
		if err != nil {
			// Gone by the time we asked to stat it; the "not seen" pass below
			// reports it as a delete if it stays gone.
			return nil
		}
		diff := prev.ModTime.Sub(info.ModTime())
		if diff < 0 {
			diff = -diff
		}
		if tracked && prev.Size == info.Size() && diff < 2*time.Second {
			return nil
		}
		if !tracked {
			// Held back for pairLocalRenames below rather than reported here
			// outright -- see this method's own doc comment for why an
			// unpaired create is unsafe for a placeholder specifically.
			createdCandidates = append(createdCandidates, renameCandidate{rel: rel, size: info.Size(), modTime: info.ModTime()})
			return nil
		}
		changes = append(changes, vfs.LocalChange{
			Kind: vfs.LocalModify, Path: rel, ID: prev.ID, ETag: prev.ETag, Size: info.Size(),
		})
		return nil
	})
	if walkErr != nil {
		return nil, fmt.Errorf("walk %s: %w", v.root, walkErr)
	}

	for rel, prev := range known {
		if seen[rel] || vfs.IsExcludedName(rel) {
			continue
		}
		if !prev.IsDir {
			deletedCandidates = append(deletedCandidates, renameCandidate{rel: rel, size: prev.Size, modTime: prev.ModTime})
		} else {
			changes = append(changes, vfs.LocalChange{Kind: vfs.LocalDelete, Path: rel, ID: prev.ID})
		}
	}

	renamed := pairLocalRenames(deletedCandidates, createdCandidates)
	for _, c := range createdCandidates {
		if oldRel, ok := renamed[c.rel]; ok {
			prev := known[oldRel]
			changes = append(changes, vfs.LocalChange{
				Kind: vfs.LocalRename, Path: c.rel, OldPath: oldRel, ID: prev.ID, ETag: prev.ETag, Size: c.size,
			})
			continue
		}
		changes = append(changes, vfs.LocalChange{Kind: vfs.LocalCreate, Path: c.rel, Size: c.size})
	}
	paired := make(map[string]bool, len(renamed))
	for _, oldRel := range renamed {
		paired[oldRel] = true
	}
	for _, d := range deletedCandidates {
		if paired[d.rel] {
			continue
		}
		changes = append(changes, vfs.LocalChange{Kind: vfs.LocalDelete, Path: d.rel, ID: known[d.rel].ID})
	}
	return changes, nil
}

// --- the OS reporting a local edit --------------------------------------------

// handleCloseCompletion answers NOTIFY_FILE_CLOSE_COMPLETION by comparing the
// file's current stat against what this backend last recorded for it. This
// callback's own params carry only a Flags field (callbackParametersCloseCompletion
// in types.go) -- nothing about what changed, or whether anything did -- so a
// stat comparison is the only signal available, and it is a heuristic: an
// application that opens a file for write and closes it without changing a
// byte produces the same notification as one that rewrote it, and Flags
// alone cannot distinguish them. selfOps suppresses this package's own opens
// (updateAndDehydrate, Dehydrate, SetPin); an ordinary read or hydration is
// filtered by the stat comparison finding nothing changed, with no
// suppression needed for that case.
//
// Unverified: this callback has never fired on real Windows through this
// package. See doc.go.
func (v *Volume) handleCloseCompletion(info, params uintptr) {
	v.log.Debug("NOTIFY_FILE_CLOSE_COMPLETION", "normalizedPath", NormalizedPath(info),
		"deleted", CloseCompletionDeleted(params))
	if CloseCompletionDeleted(params) {
		return // handleDeleteCompletion accounts for this instead.
	}
	rel, err := v.relFromNormalized(NormalizedPath(info))
	if err != nil {
		v.log.Warn("NOTIFY_FILE_CLOSE_COMPLETION for a path this volume cannot resolve", "error", err)
		return
	}
	if rel == "" {
		return
	}
	if v.selfOps.consume(rel) {
		v.log.Debug("NOTIFY_FILE_CLOSE_COMPLETION suppressed as a self-op", "path", rel)
		return
	}

	fi, err := os.Stat(v.native(rel))
	if err != nil {
		// Gone already. Ordinarily a subsequent NOTIFY_DELETE_COMPLETION
		// accounts for this and nothing needs doing here -- but a rename
		// whose NOTIFY_RENAME_COMPLETION could not resolve its source path
		// (observed on real Windows: the platform supplied an empty
		// SourcePath -- see handleRenameCompletion) falls back to reporting
		// only the new path, as a plain create. Nothing else would ever
		// report the old path's disappearance in that case, silently
		// orphaning it on the server as a duplicate instead of a rename. If
		// this path was tracked, reporting it as a delete here is what
		// closes that gap; if a genuine NOTIFY_DELETE_COMPLETION also fires
		// for the same path, push.go's remove() already treats deleting an
		// already-gone server path as a no-op (IsNotFound), so emitting
		// this twice is harmless.
		v.mu.Lock()
		prev, tracked := v.items[rel]
		if tracked {
			delete(v.items, rel)
		}
		saveErr := v.saveStateLocked()
		v.mu.Unlock()
		if saveErr != nil {
			v.log.Warn("could not save the sync state", "path", v.state, "error", saveErr)
		}
		v.log.Debug("NOTIFY_FILE_CLOSE_COMPLETION for a path that is already gone",
			"path", rel, "tracked", tracked, "error", err)
		if tracked {
			v.emit(vfs.LocalChange{Kind: vfs.LocalDelete, Path: rel, ID: prev.ID})
		}
		return
	}
	if fi.IsDir() {
		// This callback "doesn't apply to directories" per its own
		// documentation, so a directory match here would be surprising, not
		// routine.
		return
	}

	v.mu.Lock()
	prev, tracked := v.items[rel]
	v.mu.Unlock()

	diff := prev.ModTime.Sub(fi.ModTime())
	if diff < 0 {
		diff = -diff
	}
	if tracked && prev.Size == fi.Size() && diff < 2*time.Second {
		// Nothing this backend did not already know about. A 2-second slop
		// on the timestamp comparison rather than an exact match, because
		// prev.ModTime came from the server's API response and fi.ModTime
		// from NTFS by way of toFileTime's round trip -- both carry real
		// precision, but nothing here has confirmed they agree to the
		// nanosecond on real Windows.
		v.log.Debug("NOTIFY_FILE_CLOSE_COMPLETION found no drift", "path", rel)
		return
	}

	// Settled before it is reported, like a change the folder watcher sees:
	// an application that saves in several writes closes the file more than
	// once, and only the last state should be uploaded.
	v.log.Debug("NOTIFY_FILE_CLOSE_COMPLETION found drift; settling", "path", rel, "tracked", tracked)
	v.settle.observe(rel)
}

// handleDeleteCompletion answers NOTIFY_DELETE_COMPLETION: an
// after-the-fact, no-reply-expected notification, unlike NOTIFY_DELETE
// itself (never registered; see callbackTypeNotifyDeleteCompletion's own
// comment in types.go for why).
//
// Unverified: this callback has never fired on real Windows through this
// package. See doc.go.
func (v *Volume) handleDeleteCompletion(info, params uintptr) {
	v.log.Debug("NOTIFY_DELETE_COMPLETION", "normalizedPath", NormalizedPath(info))
	rel, err := v.relFromNormalized(NormalizedPath(info))
	if err != nil {
		v.log.Warn("NOTIFY_DELETE_COMPLETION for a path this volume cannot resolve", "error", err)
		return
	}
	if rel == "" {
		return
	}
	if v.selfOps.consume(rel) {
		v.log.Debug("NOTIFY_DELETE_COMPLETION suppressed as a self-op", "path", rel)
		return
	}
	v.mu.Lock()
	prev := v.items[rel]
	delete(v.items, rel)
	if err := v.saveStateLocked(); err != nil {
		v.log.Warn("could not save the sync state", "path", v.state, "error", err)
	}
	v.mu.Unlock()
	v.log.Info("local delete detected", "path", rel)
	v.emit(vfs.LocalChange{Kind: vfs.LocalDelete, Path: rel, ID: prev.ID})
}

// handleRenameCompletion answers NOTIFY_RENAME_COMPLETION. NormalizedPath(info)
// gives the item's current (post-rename) path; RenameCompletionSourcePath(params)
// gives the path it moved from -- together enough to build a vfs.LocalChange
// with both Path and OldPath, the same shape a scanning backend's rename
// detection produces.
//
// Confirmed on real Windows: this callback does fire for a plain Explorer
// rename, but RenameCompletionSourcePath(params) came back empty in that
// observation rather than the documented source path, which the fallback
// below cannot resolve into anything -- so this degrades to reporting the
// new path as a plain create with no OldPath, same as if the notification
// had never fired at all. handleCloseCompletion's own "path that is
// already gone" branch is what keeps that from also orphaning the old path
// on the server: it reports the disappearance as a delete when the old
// path was tracked, so an unresolvable rename still becomes a correct
// delete-then-create rather than a duplicate.
func (v *Volume) handleRenameCompletion(info, params uintptr) {
	v.log.Debug("NOTIFY_RENAME_COMPLETION", "normalizedPath", NormalizedPath(info),
		"sourcePath", RenameCompletionSourcePath(params))
	toRel, err := v.relFromNormalized(NormalizedPath(info))
	if err != nil {
		v.log.Warn("NOTIFY_RENAME_COMPLETION for a target this volume cannot resolve", "error", err)
		return
	}
	fromRel, err := relFromVolumePath(RenameCompletionSourcePath(params), v.rootVol)
	if err != nil {
		v.log.Warn("NOTIFY_RENAME_COMPLETION for a source this volume cannot resolve", "error", err)
		return
	}
	if v.selfOps.consume(fromRel) {
		v.log.Debug("NOTIFY_RENAME_COMPLETION suppressed as a self-op", "path", fromRel)
		return
	}

	v.mu.Lock()
	prev, tracked := v.items[fromRel]
	for p, it := range v.items {
		moved, ok := descend(p, fromRel, toRel)
		if !ok {
			continue
		}
		delete(v.items, p)
		v.items[moved] = it
	}
	if err := v.saveStateLocked(); err != nil {
		v.log.Warn("could not save the sync state", "path", v.state, "error", err)
	}
	v.mu.Unlock()

	v.log.Info("local rename detected", "from", fromRel, "to", toRel)
	v.emit(vfs.LocalChange{
		Kind: vfs.LocalRename, Path: toRel, OldPath: fromRel,
		ID: prev.ID, ETag: prev.ETag, IsDir: tracked && prev.IsDir,
	})
}

// --- the OS asking for data ---------------------------------------------------

// handleFetchPlaceholders answers a FETCH_PLACEHOLDERS callback with zero
// entries via Connection.CompletePlaceholders, unconditionally. See
// CompletePlaceholders' own comment for why this should never actually fire
// and what it means if it does; logged at Warn because a real occurrence
// means the DISABLE_ON_DEMAND_POPULATION assumption elsewhere in this
// package (every directory placeholder is created with it) did not hold for
// this directory, which is worth knowing about even though the response
// itself keeps the request from hanging.
func (v *Volume) handleFetchPlaceholders(conn *Connection, info, params uintptr) {
	rel, _ := v.relFromNormalized(NormalizedPath(info))
	v.log.Warn("FETCH_PLACEHOLDERS fired for a directory this backend should have marked fully populated",
		"path", rel)
	if err := conn.CompletePlaceholders(info); err != nil {
		v.log.Warn("CompletePlaceholders failed", "path", rel, "error", err)
	}
}

// handleFetchData answers a FETCH_DATA callback by fetching exactly the
// requested range from the engine's Fetcher and delivering it via
// Connection.TransferData. It never blocks indefinitely: every exit path
// either transfers data or calls FailTransfer, so a fetch failure surfaces
// to the application that triggered the read as an I/O error rather than a
// 60-second hang.
func (v *Volume) handleFetchData(conn *Connection, info, params uintptr) {
	offset, length := FetchDataRange(params)
	requiredLength := length
	// Always to the end of the file from the requested offset. This volume
	// registers CF_HYDRATION_POLICY_FULL, which already promises the whole
	// file on first access, and it is the path proven on real Windows: until
	// the callback layout was corrected (see callbackParametersFetchData) the
	// length read here was nearly always 0 and was folded into this. A
	// zero-length transfer against a non-empty file fails CfExecute with
	// ERROR_CLOUD_FILE_INVALID_REQUEST, so 0 must never be used literally.
	length = -1
	requestID := TransferID(info)
	logicalSize := CallbackFileSize(info)
	normalized := NormalizedPath(info)
	processID, processImage, applicationID := CallbackProcess(info)
	started := time.Now()
	v.log.Info("FETCH_DATA started", "request", requestID, "normalizedPath", normalized,
		"offset", offset, "requiredLength", requiredLength, "length", length, "fileSize", logicalSize,
		"processId", processID, "processImage", processImage, "applicationId", applicationID)

	rel, err := v.relFromNormalized(normalized)
	if err != nil {
		v.log.Warn("FETCH_DATA for a path this volume cannot resolve", "request", requestID,
			"normalizedPath", normalized, "error", err)
		v.failFetch(conn, info, offset, length, "resolve path")
		return
	}

	// length < 0 (CF_EOF, "to the end of the file") used to be resolved
	// against v.items[rel].Size before asking the Fetcher for anything --
	// which meant every whole-file open failed outright for a placeholder
	// this process did not itself create in memory this run, since v.items
	// is never persisted: any restart, or a placeholder from a previous
	// session, hit "untracked item" and FailTransfer unconditionally. Fixed
	// by passing length straight through unresolved: vfs.Fetcher's own doc
	// comment already documents offset 0, length -1 as the "ask for the
	// whole file" contract, and core.NewFetcher's Fetcher already honours it
	// (client.Open sends no Range header at all for offset 0, length < 0,
	// an open-ended "bytes=N-" one otherwise) -- so there was never a reason
	// to resolve the size here first. TransferData below uses the buffer's
	// actual length, not this length value, for the transfer.

	if v.fetch == nil {
		v.log.Warn("FETCH_DATA with no fetcher configured", "request", requestID, "path", rel)
		v.failFetch(conn, info, offset, length, "no fetcher")
		return
	}

	fetchCtx, cancel := context.WithCancel(v.mountCtx)
	v.fetchMu.Lock()
	v.activeFetches[requestID] = cancel
	v.fetchMu.Unlock()
	defer func() {
		cancel()
		v.fetchMu.Lock()
		delete(v.activeFetches, requestID)
		v.fetchMu.Unlock()
	}()

	expected := length
	if expected < 0 {
		expected = logicalSize - offset
	}
	w := &cfapiTransferWriter{conn: conn, info: info, offset: offset, total: logicalSize, expected: expected,
		log: v.log, path: rel, requestID: requestID}
	if err := v.fetch.Fetch(fetchCtx, rel, offset, length, w); err != nil {
		v.log.Warn("FETCH_DATA download failed", "request", requestID, "path", rel,
			"offset", offset, "length", length, "transferred", w.sent, "duration", time.Since(started), "error", err)
		v.failFetch(conn, info, offset+w.sent, remainingLength(length, w.sent), "download")
		return
	}
	if err := w.finish(); err != nil {
		v.log.Warn("FETCH_DATA transfer failed", "request", requestID, "path", rel,
			"transferred", w.sent, "duration", time.Since(started), "error", err)
		v.failFetch(conn, info, offset+w.sent, remainingLength(length, w.sent), "transfer")
		return
	}
	if expected >= 0 && w.sent != expected {
		v.log.Warn("FETCH_DATA returned an unexpected byte count", "request", requestID, "path", rel,
			"expected", expected, "actual", w.sent, "duration", time.Since(started))
		v.failFetch(conn, info, offset+w.sent, expected-w.sent, "short download")
		return
	}
	v.log.Info("FETCH_DATA completed", "request", requestID, "path", rel,
		"bytes", w.sent, "duration", time.Since(started))
}

func (v *Volume) handleCancelFetchData(info, params uintptr) {
	requestID := TransferID(info)
	processID, processImage, applicationID := CallbackProcess(info)
	v.log.Info("CANCEL_FETCH_DATA received", "request", requestID,
		"normalizedPath", NormalizedPath(info), "processId", processID,
		"processImage", processImage, "applicationId", applicationID)
	v.fetchMu.Lock()
	cancel := v.activeFetches[requestID]
	v.fetchMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (v *Volume) failFetch(conn *Connection, info uintptr, offset, length int64, stage string) {
	if length < 0 {
		length = CallbackFileSize(info) - offset
	}
	if length < 0 {
		length = 0
	}
	if err := conn.FailTransfer(info, offset, length); err != nil {
		v.log.Warn("CfExecute failed while reporting hydration failure", "request", TransferID(info),
			"stage", stage, "offset", offset, "length", length, "error", err)
	}
}

func remainingLength(requested, sent int64) int64 {
	if requested < 0 {
		return -1
	}
	if sent >= requested {
		return 0
	}
	return requested - sent
}

const cfapiTransferBlock = 1024 * 1024

// cfapiTransferWriter follows the same constraint Nextcloud's hydration path
// enforces: every intermediate CfExecute range is 4 KiB aligned, with only the
// final range allowed to end at the logical EOF. It also prevents a single
// large FETCH_DATA request from allocating the whole file before Windows sees
// its first byte.
type cfapiTransferWriter struct {
	conn      *Connection
	info      uintptr
	offset    int64
	total     int64
	expected  int64
	sent      int64
	buf       []byte
	log       *slog.Logger
	path      string
	requestID int64
}

func (w *cfapiTransferWriter) Write(p []byte) (int, error) {
	if w.expected >= 0 && w.sent+int64(len(w.buf))+int64(len(p)) > w.expected {
		return 0, fmt.Errorf("server returned more than requested: expected %d bytes", w.expected)
	}
	w.buf = append(w.buf, p...)
	for len(w.buf) >= cfapiTransferBlock {
		if err := w.transfer(w.buf[:cfapiTransferBlock]); err != nil {
			return 0, err
		}
		w.buf = w.buf[cfapiTransferBlock:]
	}
	return len(p), nil
}

func (w *cfapiTransferWriter) finish() error {
	if len(w.buf) == 0 {
		return nil
	}
	return w.transfer(w.buf)
}

func (w *cfapiTransferWriter) transfer(data []byte) error {
	transferOffset := w.offset + w.sent
	if err := w.conn.TransferData(w.info, data, transferOffset); err != nil {
		return err
	}
	w.sent += int64(len(data))
	w.log.Debug("CFAPI data block transferred", "request", w.requestID, "path", w.path,
		"offset", transferOffset, "bytes", len(data), "completed", w.offset+w.sent, "total", w.total)
	if w.total > 0 && w.offset+w.sent < w.total {
		if err := w.conn.ReportProgress(w.info, w.total, w.offset+w.sent); err != nil {
			w.log.Debug("CfReportProviderProgress failed", "request", w.requestID, "path", w.path, "error", err)
		}
	}
	return nil
}

// relFromNormalized converts a CF_CALLBACK_INFO NormalizedPath into a
// mount-relative slash path. Deliberately not identity-blob based; see
// NormalizedPath's own doc comment in syscall_windows.go for why. The
// conversion logic itself lives in path.go, free of any Windows-only
// import, so it is exercised by this package's ordinary test suite.
func (v *Volume) relFromNormalized(normalized string) (string, error) {
	rel, err := relFromNormalizedPath(normalized, v.rootNormalized)
	if err == nil {
		return rel, nil
	}

	// REQUIRE_FULL_FILE_PATH asks the platform for the device-qualified path
	// above. Some older Cloud Files platform builds have nevertheless returned
	// a volume-relative path here. It is equally unambiguous once it is checked
	// against rootVol, and accepting it keeps a read from becoming an
	// inaccessible placeholder solely because that optional callback detail was
	// omitted. Both conversions enforce the mount boundary.
	if fallback, fallbackErr := relFromVolumePath(normalized, v.rootVol); fallbackErr == nil {
		v.log.Debug("Cloud Filter callback omitted its device-qualified path; using volume-relative fallback",
			"normalizedPath", normalized)
		return fallback, nil
	}
	return "", err
}

// clean turns a mount-relative path from the engine into a safe relative
// path. See cleanRelPath in path.go.
func (v *Volume) clean(p string) (string, error) {
	return cleanRelPath(p, isWindowsAbs)
}

func (v *Volume) native(rel string) string {
	return filepath.Join(v.root, filepath.FromSlash(rel))
}
