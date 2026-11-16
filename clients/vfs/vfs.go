// Package vfs is the boundary between the sync engine and the operating
// system's on-demand file mechanism.
//
// A virtual drive shows every file in the space while storing almost none of
// them. The user sees a normal folder; the bytes arrive when something opens a
// file. Three operating systems provide this and no two agree on how:
//
//   - Windows: the Cloud Filter API. Placeholders are real NTFS entries under a
//     registered sync root, and the OS calls back for data.
//   - macOS: the File Provider framework. The provider is an app extension the
//     OS launches, not a daemon it talks to.
//   - Linux: FUSE. The provider is a userspace filesystem and gets ordinary
//     read syscalls.
//
// What they share is exactly two directions of traffic, and that is what this
// package defines. Volume is the engine telling the OS what exists;
// Fetcher is the OS telling the engine that a user opened something. Keeping
// those separate matters because they have opposite lifetimes: Volume calls
// originate from the journal loop and may be batched and retried, while a
// Fetcher call has a user waiting behind it and a deadline the OS enforces.
//
// Nothing here knows about HTTP or about FileYard's API. A platform backend is
// given a Fetcher and asks it for bytes; where those bytes come from is the
// engine's problem. That is what makes each backend testable on a machine that
// has no server and no network.
package vfs

import (
	"context"
	"errors"
	"io"
	"time"
)

// Errors a backend may return, and which the engine must handle rather than
// treat as fatal. A virtual drive that dies because one file went missing is
// worse than one that reports the file as missing.
var (
	// ErrNotFound is a path the backend has no placeholder for.
	ErrNotFound = errors.New("no such item")
	// ErrUnsupported is an operation this platform cannot perform. Callers step
	// around it; they must not treat it as a failure. Dehydration is the
	// example -- a FUSE mount with no local cache has nothing to dehydrate.
	ErrUnsupported = errors.New("not supported by this platform")
	// ErrLocallyModified is a refusal to overwrite a local file the user has
	// changed since the client last wrote it.
	//
	// It is a refusal and not a failure: the caller resolves it -- by preserving
	// the local version on the server and then calling Overwrite -- and both
	// copies survive. Downloading over the file instead is the silent data loss
	// this whole design exists to avoid, and it is the easiest thing in the
	// world to do by accident, because the pull direction has no reason to
	// suspect the file it is replacing.
	ErrLocallyModified = errors.New("the local copy has changes of its own")
	// ErrNotHydrated means the bytes are not local and could not be fetched,
	// usually because the server is unreachable. The OS surfaces this to the
	// application that tried to open the file, which is the honest outcome:
	// better a clear error than a hang or a zero-length file.
	ErrNotHydrated = errors.New("file contents are not available offline")
)

// Item is one file or folder as the operating system should present it.
//
// Deliberately small. Everything here can be filled in from a listing or a
// journal entry without reading a single byte of the file, which is the whole
// premise of a virtual drive: the tree is cheap, the contents are not.
type Item struct {
	// ID is the server's file identity, stable across renames and moves. It is
	// the key every backend stores against, because all three platforms need to
	// recognise a moved file as the same object and a path cannot do that.
	ID string
	// Path is relative to the mount root, with forward slashes. Backends
	// translate to native separators; the engine never does.
	Path string
	// Size is the full size of the contents, whether or not they are local. The
	// OS reports this to applications, so a file that has never been downloaded
	// still shows its real size in a listing.
	Size    int64
	ModTime time.Time
	IsDir   bool
	// ETag is the server's validator (size and modification time). Used to
	// notice that a placeholder is stale, never to compare contents.
	ETag string
	// ContentHash is the SHA-256 of the contents when known, and empty when it
	// is not. Empty means unknown, never "no hash" -- a backend must not read
	// its absence as proof that two copies differ.
	ContentHash string
}

// PinState is what the user asked for, per item.
//
// The whole point of the mode being per item rather than per client: a user
// keeps this year's photos offline and leaves the previous ten years online.
type PinState int

const (
	// PinUnspecified inherits from the parent folder, and from the mount at the
	// root. Most items are this, and it is the zero value on purpose.
	PinUnspecified PinState = iota
	// PinOnline keeps only a placeholder. Contents are fetched on open and may
	// be evicted at any time.
	PinOnline
	// PinOffline keeps the contents local. The engine downloads the item and
	// does not evict it, so it works with no network.
	PinOffline
)

// Volume is the operating system's view of one mount, driven by the engine.
//
// Implemented by each platform backend. Every method must be safe to call
// again with the same arguments: the journal is replayed after a resync, and a
// backend that cannot tolerate a repeated CreatePlaceholder for something that
// already exists will fall over the first time a client reconnects.
type Volume interface {
	// Start attaches to the OS mechanism -- registering a sync root, mounting a
	// filesystem -- and begins serving. It returns once the mount is usable.
	Start(ctx context.Context) error
	// Stop detaches cleanly, leaving whatever is already hydrated in place. A
	// user who uninstalls the client must not lose files.
	Stop(ctx context.Context) error

	// CreatePlaceholder makes an item visible without its contents. Creating
	// one that already exists updates it rather than failing.
	CreatePlaceholder(ctx context.Context, item Item) error
	// UpdatePlaceholder revises metadata in place. If contents were hydrated
	// and the etag has changed, the backend discards them: serving stale bytes
	// under a new size is worse than fetching again.
	UpdatePlaceholder(ctx context.Context, item Item) error
	// RenamePlaceholder moves an item, keeping its identity and any hydrated
	// contents. This is why the journal reports renames rather than a delete
	// and a create -- so a 4 GB file that moved folders is not downloaded
	// again.
	RenamePlaceholder(ctx context.Context, id, fromPath, toPath string) error
	// RemovePlaceholder deletes an item and, for a folder, everything beneath.
	// Removing something absent is not an error.
	RemovePlaceholder(ctx context.Context, path string) error

	// SetPin records the user's intent for an item.
	SetPin(ctx context.Context, path string, pin PinState) error
	// Dehydrate frees the local contents while keeping the placeholder. May
	// return ErrUnsupported.
	Dehydrate(ctx context.Context, path string) error

	// LocalChanges reports edits the user made through the filesystem, for the
	// engine to upload. It blocks until there is something to report or ctx
	// ends.
	//
	// A channel rather than a callback because the engine must be able to apply
	// backpressure: a user unzipping an archive into the mount produces
	// thousands of events, and the engine uploads them at its own pace.
	LocalChanges(ctx context.Context) (<-chan LocalChange, error)
}

// Uninstaller is implemented by a Volume backend that reserves OS state
// beyond an ordinary directory -- a registered Cloud Filter sync root, for
// instance -- which Stop deliberately leaves in place (see Volume.Stop's own
// contract) so that pausing sync or signing out does not revert every
// hydrated placeholder to a plain file and delete every one that never was.
//
// Uninstall is the explicit, destructive counterpart: the caller uses it only
// when the user has said "stop managing this folder" for good, not merely
// "stop syncing it for now." A backend with nothing to release -- diskfs, or
// a future FUSE backend with no OS-level registration at all -- simply does
// not implement this interface, the same way a non-editable backend does not
// implement LocalTree.
type Uninstaller interface {
	// Uninstall releases whatever Start/CreatePlaceholder reserved with the
	// OS, permanently. Must be safe to call after Stop has already run.
	Uninstall(ctx context.Context) error
}

// SpaceReclaimer is implemented by a placeholder backend that can dehydrate
// every locally hydrated file under a mount in one call, rather than one
// Dehydrate per file -- the action behind a mount's "Free up space" control.
// Capabilities.Dehydration is what a caller checks before offering
// per-file dehydration; this is the coarser, mount-wide equivalent, and a
// backend may implement one without the other.
type SpaceReclaimer interface {
	// FreeUpSpace dehydrates the whole mount. Best-effort: a file open
	// elsewhere, or otherwise not currently dehydratable, is skipped rather
	// than failing the whole call, the same tolerance Dehydrate's own
	// non-escalation has for a single file.
	FreeUpSpace(ctx context.Context) error
}

// LocalTree is a Volume whose items are ordinary files the user can edit, and
// which reports those edits by comparing the tree against what it last wrote
// rather than by receiving events from the OS.
//
// Separate from Volume because the two ways of learning about a local edit are
// not interchangeable. A placeholder backend is *told* by the operating system,
// precisely and as it happens, and delivers that on the LocalChanges channel. A
// plain directory has to be looked at, and looking has to be driven by the
// engine rather than by a timer: a scan that ran concurrently with the engine
// applying a remote change would see the file the engine was in the middle of
// writing and report it as the user's own edit -- which is an upload of the
// bytes we just downloaded, and, if the server has moved on since, a clobber.
//
// So the engine calls ScanLocal between pulls, and nothing else runs while it
// does.
type LocalTree interface {
	// ScanLocal reports what changed on disk since the last time the engine
	// marked the tree. Creates come before the files inside them and deletes
	// come after, so a caller may apply the slice in order.
	//
	// It must refuse rather than report mass deletion it cannot account for --
	// an unplugged drive or an unmounted network share otherwise reads as "the
	// user deleted everything", and the engine would faithfully carry that up
	// to the server.
	ScanLocal(ctx context.Context) ([]LocalChange, error)
	LocalEditApplier
}

// LocalEditApplier is the half of LocalTree that acts on an edit once one is
// known about, independent of how it was discovered. A scanning backend
// discovers edits itself (ScanLocal) and so implements the whole of
// LocalTree; a placeholder backend is told about them by the OS instead (see
// Volume.LocalChanges) and implements only this -- the engine drives both the
// same way once it has a LocalChange in hand, via this interface.
type LocalEditApplier interface {
	// OpenLocal reads the bytes of a local file, for upload.
	OpenLocal(ctx context.Context, path string) (io.ReadCloser, error)
	// MarkSynced records that the local file now matches the server entry
	// described by item, so it is not reported as a local edit again. Called
	// after a successful upload, and after settling a file that turned out to
	// be identical on both sides.
	MarkSynced(ctx context.Context, item Item) error
	// Forget drops a path from what the backend is tracking, without touching
	// the disk. Called after the deletion of a local file has been carried to
	// the server.
	Forget(ctx context.Context, path string) error
	// Overwrite materializes the server's copy over a local file that has
	// changes of its own -- the one operation here that destroys local bytes.
	//
	// It exists so that destroying them is always a deliberate call and never a
	// side effect of an ordinary download: CreatePlaceholder and
	// UpdatePlaceholder refuse with ErrLocallyModified instead, and the engine
	// calls this only once the local version is safe on the server under a
	// conflicted-copy name.
	Overwrite(ctx context.Context, item Item) error
}

// LocalReconciler is implemented by a placeholder backend whose local-edit
// discovery (LocalChanges) is push-based -- the OS tells it, once, as an
// edit happens -- and therefore fallible if a single notification is ever
// missed: unlike LocalTree, there is no periodic scan behind it to catch
// what a dropped event would lose.
//
// Reconcile is that scan, re-derived on demand rather than run continuously.
// It reports drift by value, the same shape ScanLocal returns, rather than
// over LocalChanges' channel: the engine calls this and drains that channel
// in the same goroutine, one after the other, so a large drift published
// there with nothing draining it concurrently would deadlock the caller
// against its own next step.
type LocalReconciler interface {
	// Reconcile compares the local tree against what this backend last
	// recorded and returns what it finds. Must not be called concurrently
	// with anything that also touches this backend's own bookkeeping (a
	// pull applying a server change, for instance) for the same reason
	// ScanLocal must not: it would see state a concurrent write was in the
	// middle of changing and misreport it.
	Reconcile(ctx context.Context) ([]LocalChange, error)
}

// LocalChangeKind is what the user did.
type LocalChangeKind int

const (
	LocalCreate LocalChangeKind = iota
	LocalModify
	LocalDelete
	LocalRename
)

// LocalChange is one edit made through the filesystem rather than through the
// server, which the engine must push.
type LocalChange struct {
	Kind LocalChangeKind
	Path string
	// OldPath is set on a rename.
	OldPath string
	// ID is the item's server identity when the backend knows it. Empty for a
	// file the user has just created, which has no server identity yet.
	ID string
	// ETag is the server validator the backend last recorded for this path, and
	// empty when it has none -- a file the user created locally, for instance.
	// The engine sends it as If-Match, which is what turns a blind overwrite
	// into a conflict the server describes.
	ETag  string
	IsDir bool
	Size  int64
}

// Fetcher supplies file contents to a backend that the OS has asked to
// hydrate something.
//
// Implemented by the engine. The single most important property is that Fetch
// may block for a long time -- a user opened a 4 GB file over a slow link --
// and must honour ctx, because every platform cancels a hydration the user
// gave up on and will punish a provider that keeps writing afterwards.
//
// # Keyed by path, not by file id
//
// A file's identity is what the engine tracks a file *by*, but it is not how
// the server serves bytes: the download endpoint takes a path and there is no
// by-id equivalent. Fetching by id would therefore mean the engine holding a
// map it would have to keep correct across every rename, to answer a question
// the API can already answer directly.
//
// The consequence a backend has to live with is that a placeholder's stored
// identity blob must contain the current path, and must be rewritten when the
// item moves. RenamePlaceholder is where that happens.
type Fetcher interface {
	// Fetch writes the requested byte range of the item at path -- relative to
	// the mount root, forward slashes -- to w.
	//
	// A range rather than a whole file so that opening a large video streams
	// from the first frame instead of downloading to the end. Backends that
	// cannot express partial hydration ask for the whole file by passing
	// offset 0 and length -1.
	Fetch(ctx context.Context, path string, offset, length int64, w io.Writer) error
}

// FetcherFunc adapts a function to Fetcher.
type FetcherFunc func(ctx context.Context, path string, offset, length int64, w io.Writer) error

func (f FetcherFunc) Fetch(ctx context.Context, path string, offset, length int64, w io.Writer) error {
	return f(ctx, path, offset, length, w)
}

// PathStatus is what a file manager shows beside an item: whether the copy on
// this machine is the one the server has.
type PathStatus string

const (
	// StatusSynced means the local item matches what this client last wrote
	// or uploaded.
	StatusSynced PathStatus = "synced"
	// StatusPending means the item is new or changed locally and has not been
	// uploaded yet, including a new file still inside its settling period.
	StatusPending PathStatus = "pending"
	// StatusExcluded means the item is deliberately never synced (a partial
	// download, an editor lock file, a symlink).
	StatusExcluded PathStatus = "excluded"
)

// StatusReporter is implemented by a backend that can answer, from its own
// tracking state and one stat, whether a single path is in sync. Used by
// file-manager integrations, which ask once per visible item, so it must never
// walk a tree or touch the network.
//
// Optional because a placeholder backend whose OS already draws its own
// status (Windows cfapi) has no need to answer it.
type StatusReporter interface {
	PathStatus(ctx context.Context, path string) (PathStatus, error)
}

// Capabilities describes what a platform backend can actually do, so the engine
// and the UI can stop offering what will not work.
//
// Declared rather than discovered by trying: an unsupported operation that
// fails halfway has already half-applied, and on a filesystem that is the
// difference between a missing feature and a missing file.
type Capabilities struct {
	// Placeholders is false for a backend that can only do a full two-way sync.
	// Such a backend is still useful -- it is Mode B -- but must not be offered
	// as a virtual drive.
	Placeholders bool
	// PartialHydration means Fetch may be called for a byte range rather than
	// the whole file. False means a video streams only after downloading fully.
	PartialHydration bool
	// Dehydration means local contents can be freed while keeping the
	// placeholder. Without it, "free up space" cannot be offered.
	Dehydration bool
	// Pinning means the OS itself records per-item pin state. When false the
	// engine keeps that state and the backend just does as it is told.
	Pinning bool
}

// Backend is a platform implementation together with what it can do.
type Backend interface {
	Volume
	Capabilities() Capabilities
	// Name identifies the mechanism in logs and in the UI, so a bug report says
	// "cfapi" rather than "the Windows one".
	Name() string
}

// Notice is something a backend did on its own that the user should hear
// about -- above all a local file moved aside so the server's could take its
// name. The engine passes notices on to the settings window.
type Notice struct {
	Kind    string // "conflict"
	Path    string
	Message string
}

// Notifier is implemented by a backend that can produce notices. The engine
// sets the handler once, before syncing starts.
type Notifier interface {
	SetNotify(func(Notice))
}
