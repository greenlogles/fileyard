// Package cfapi will implement the Volume interface on Windows, using the
// Cloud Filter API -- the same documented mechanism behind OneDrive's Files
// On-Demand.
//
// The Volume interface is implemented (see cfapi.go) but not yet run on real
// Windows -- see "The Volume implementation exists" below. This file records
// the design so the shape was decided before the platform detail arrived,
// and so the reasons behind it are not rediscovered later.
//
// # What exists so far
//
// types.go / types_test.go carry the CF_SYNC_REGISTRATION / CF_SYNC_POLICIES
// struct layouts, verified against the Microsoft Learn reference pages by an
// unsafe.Sizeof/Offsetof test that runs on any GOOS -- struct layout is an
// amd64 ABI fact, not a Windows fact, so that much did not need a Windows
// machine. syscall_windows.go binds CfRegisterSyncRoot and
// CfUnregisterSyncRoot on top of those structs, entirely through
// golang.org/x/sys/windows (no cgo).
//
// cmd/cfapi-probe is the answer to "the one unresolved question" below: a
// throwaway binary that registers a temp folder as a sync root and reports
// what happens, run manually on a real Windows machine as a plain
// `go run`, deliberately not through an installer or MSIX package. Until it
// has actually run there, everything in this package is unverified --
// correct-looking Go calling into an ABI reconstructed from documentation is
// exactly the kind of code where "looks right" and "works" diverge.
//
// # Why this and not a drive letter
//
// A mapped network drive or a WebDAV mount is far less work, and wrong for the
// same reason in both cases: files stop existing when the network does, and
// every application that walks a tree pays a round trip per entry. A cloud
// placeholder is a real entry in a real NTFS directory, so Explorer, indexing,
// and every application that opens files see something ordinary. It also keeps
// working when the server is unreachable, for anything already hydrated.
//
// # No cgo, if it can be avoided
//
// The Cloud Filter API is a plain C DLL, which means it may be reachable
// through golang.org/x/sys/windows with LazyDLL and syscall rather than cgo.
// If that holds, the Windows client stays a cross-compilable pure-Go binary
// and the whole platform keeps the property the server has. This is worth real
// effort before conceding to cgo, because conceding costs a Windows build
// machine in CI forever after.
//
// The callback registration is where that will be decided: the API hands out
// C function pointers to be invoked by the OS, and a Go function pointer
// through syscall.NewCallback has limits -- a bounded number of them per
// process, and no calling back into arbitrary Go while the runtime is in a
// bad state. Assume this is the hard part and verify it early rather than
// building everything else first.
//
// # Structure
//
//	types.go            struct layouts, GOOS-independent, its own tests
//	syscall_windows.go  the DLL bindings, isolated so they can be reviewed alone
//	path.go             path safety and NormalizedPath translation, GOOS-independent
//	cfapi.go            Volume: Start/Stop, CreatePlaceholder/Rename/Remove, FETCH_DATA
//
// No placeholder.go, callback.go, or pin.go as originally sketched: the
// Volume surface turned out small enough to fit in cfapi.go directly once
// written, and pin state is not implemented yet (see cfapi.go's SetPin).
//
// The signal that this is achievable: two Rust wrappers exist
// (ho-229/cloud-filter-rs, ok-nick/wincs) and both use plain FFI rather than
// any special runtime support, which is consistent with cfapi being an ordinary
// flat C ABI exported from CldApi.dll. There are no Go bindings, so this would
// be written from scratch.
//
// # What the documentation establishes
//
//   - Minimum Windows 10 version 1709, desktop apps only. Server 2016.
//   - The functions: CfRegisterSyncRoot, CfConnectSyncRoot, CfCreatePlaceholders,
//     CfUpdatePlaceholder, CfConvertToPlaceholder, CfHydratePlaceholder,
//     CfDehydratePlaceholder, CfSetInSyncState, and CfExecute -- which is the
//     single entry point for responding to any callback.
//   - For a provider that is not ALWAYS_FULL (which is us, since the whole
//     point is not storing everything), two callbacks are required:
//     CF_CALLBACK_TYPE_FETCH_DATA and CF_CALLBACK_TYPE_FETCH_PLACEHOLDERS.
//     Everything else -- cancellation, delete and rename notifications -- is
//     optional, though the notifications are how local edits will be observed.
//   - No administrator rights are documented, and no identifier need be
//     registered with Microsoft. Registration needs only WRITE_DATA or
//     WRITE_DAC on the sync root path.
//
// # Two constraints that shape the implementation
//
// **Every callback has a fixed 60 second timeout, and callbacks arrive on
// arbitrary thread-pool threads.** Both matter more than they look. The
// timeout means a fetch of a large file cannot simply block until the download
// finishes -- data has to be delivered incrementally through CfExecute, so
// vfs.Fetcher's range-based signature is not merely an optimization here but a
// requirement. The threading means this package must be safe under concurrent
// callbacks from the start rather than as a later fix.
//
// # The packaging question is resolved
//
// An unpackaged .exe CAN register a sync root: cmd/cfapi-probe ran on a real
// Windows 10/11 machine and both CfRegisterSyncRoot and CfUnregisterSyncRoot
// succeeded, run as a plain `go run`, no installer or MSIX in the picture.
// The Desktop Bridge language in the conceptual overview turned out to
// describe Microsoft's own sample, not a platform requirement. This client
// can ship as a plain installer.
//
// # The callback path is resolved too
//
// A Go closure wrapped by syscall.NewCallback, registered via
// CF_CALLBACK_REGISTRATION and invoked by the OS as a real CF_CALLBACK,
// works: cmd/cfapi-probe registered FETCH_DATA and FETCH_PLACEHOLDERS,
// created a placeholder, and opened it -- the FETCH_DATA callback fired and
// ran the Go code inside it. The read itself then failed with "The cloud
// file provider is not running", which is CfExecute's absence, not a
// callback problem: exactly the expected failure shape, confirming the
// callback path is sound up to where CfExecute picks up.
//
// # CfExecute works too -- the round trip is proven end to end
//
// cmd/cfapi-probe now calls CfExecute with CF_OPERATION_TYPE_TRANSFER_DATA
// from inside its FETCH_DATA callback, and on real Windows the ordinary
// os.Open + Read that triggered the callback received the placeholder's
// actual bytes back. Every mechanism this package depends on --
// registration, connection, callback invocation via syscall.NewCallback,
// and completing a request via CfExecute from inside a callback -- is now
// confirmed working, with no cgo, from a plain unpackaged binary.
//
// # The Volume implementation exists, with real gaps left open on purpose
//
// cfapi.go implements vfs.Volume: Start/Stop, CreatePlaceholder/
// UpdatePlaceholder (the same code path -- see its own comment for why),
// RenamePlaceholder/RemovePlaceholder (plain os.Rename/os.RemoveAll -- a
// placeholder is a real NTFS entry, there is no CfRenamePlaceholder), and a
// FETCH_DATA handler that routes the platform's real requested byte range
// (not the whole file) to vfs.Fetcher and answers with CfExecute.
//
// It has never run -- unlike everything described above, none of cfapi.go
// has been exercised on a real Windows machine yet. The path-handling logic
// it depends on (cleanRelPath, relFromNormalizedPath, descend, all in path.go)
// is GOOS-independent by construction and has its own test suite that
// already caught two real bugs before Windows was ever involved -- see
// path_test.go -- but the syscall-facing half (Start/Connect wiring,
// CreatePlaceholder's flag choices, the FETCH_DATA handler's use of
// FailTransfer) is unverified in exactly the way everything above this
// section was, before its own probe ran.
//
// Update, Dehydrate, SetPin, and LocalChanges are now implemented --
// CfUpdatePlaceholder, CfSetPinState, and the three NOTIFY_*_COMPLETION
// callbacks -- but every one of them is unverified: none has ever run on
// real Windows. See "Update, Dehydrate, SetPin, and LocalChanges: real but
// unverified" below for what changed, what the risk surface actually is, and
// what a probe run should check first.
//
// # CreatePlaceholders' ERROR_CLOUD_FILE_INVALID_REQUEST, and what changed
//
// The Volume implementation above ran into CfCreatePlaceholders failing with
// ERROR_CLOUD_FILE_INVALID_REQUEST (HRESULT 0x8007017C) on every path tried
// -- file or directory, with or without CF_PLACEHOLDER_CREATE_FLAG_SUPERSEDE,
// varying file attributes and timing, and across a reboot. That ruled out a
// path bug and accumulated registration state, and pointed at something set
// once at CfRegisterSyncRoot rather than per placeholder.
//
// Cross-checking against Nextcloud's shipping
// src/libsync/vfs/cfapi/cfapiwrapper.cpp turned up two registration-time
// fields this package left unset that Nextcloud's working code sets
// explicitly: CF_SYNC_POLICIES.InSync (left at CF_INSYNC_POLICY_NONE here;
// Nextcloud uses CF_INSYNC_POLICY_PRESERVE_INSYNC_FOR_SYNC_ENGINE, 0x80000000)
// and CF_REGISTER_FLAG_UPDATE on the CfRegisterSyncRoot call itself (this
// package passed CF_REGISTER_FLAG_NONE). Also: CF_PLACEHOLDER_CREATE_INFO.FileIdentity
// was never populated for anything, though Microsoft's documentation calls
// it required for files; Nextcloud sets it for both files and directories,
// using its local database row id. RegisterSyncRoot now matches Nextcloud's
// combination (Hydration FULL, Population PARTIAL -- also a divergence, see
// populationPartial's comment in types.go -- InSync
// PRESERVE_INSYNC_FOR_SYNC_ENGINE, registerFlagUpdate), and every
// CreatePlaceholder call in cfapi.go now sets Identity via fileIdentity in
// path.go (the server's vfs.Item.ID when known, the mount-relative path as a
// fallback for the ensureParents synthetic-directory case where no server
// item exists yet).
//
// This combination has not run on real Windows yet -- cmd/cfapi-diag's
// tryNextcloudCombo exercises it in isolation from the matched-pair
// hydration/population sweep that was the previous leading theory, so a
// success or failure there is attributable to this specific change.
//
// FETCH_PLACEHOLDERS is answered defensively rather than left silently
// unhandled. Every directory placeholder this package creates carries
// CF_PLACEHOLDER_CREATE_FLAG_DISABLE_ON_DEMAND_POPULATION, which tells the
// platform never to ask for one, on the assumption (documented where the
// flag is set, in types.go) that the engine always creates children
// proactively rather than this backend answering a lazy listing -- so this
// callback should never fire. It used to be registered with a nil handler,
// which meant the previous failure mode if the assumption were ever wrong
// was a silent 60-second hang: nothing would call CfExecute, and the
// platform would keep waiting for a reply. handleFetchPlaceholders now
// answers immediately with zero entries via Connection.CompletePlaceholders
// (CF_OPERATION_TYPE_TRANSFER_PLACEHOLDERS,
// DISABLE_ON_DEMAND_POPULATION), turning that hang into an immediate,
// logged response instead -- the assumption is still untested, but its
// failure mode no longer is a hang.
//
// # Update, Dehydrate, SetPin, and LocalChanges: real but unverified
//
// core/engine.go gained drainLocalChanges, the counterpart to pushOnce's
// ScanLocal loop for a placeholder backend (see vfs.LocalEditApplier), and
// this package now has something on the other end of it. Four things
// changed together, and none of the four has ever run on real Windows:
//
//   - updateAndDehydrate is the new code upsert takes when a file's etag
//     changes while it is already tracked here: CfUpdatePlaceholder with
//     CF_UPDATE_FLAG_DEHYDRATE, against a share-nothing handle opened by
//     openPlaceholderHandle in syscall_windows.go. Its own documentation
//     requires an exclusive handle "or data corruption can occur," and
//     recommends CfOpenFileWithOplock over a plain CreateFile -- this
//     package uses the plain form, on the documented basis that the
//     platform does not itself validate exclusivity, at the cost of a
//     sharing violation (reported as an ordinary, non-fatal error; see
//     upsert's own comment) instead of CfOpenFileWithOplock's more graceful
//     coexistence with an application that has the file open. Worth
//     revisiting if sharing violations turn out to be common in practice.
//
//   - Dehydrate and SetPin call the same UpdatePlaceholder/SetPinState pair
//     directly. Both are genuinely simple per their own documentation --
//     SetPinState in particular needs only an attribute-level handle, no
//     exclusivity -- so the risk here is much smaller than the dehydrate
//     path above.
//
//   - LocalChanges is real: CloseCompletion, DeleteCompletion, and
//     RenameCompletion are registered unconditionally in ConnectSyncRoot
//     (all three are documented as optional and reply-free, unlike their
//     NOTIFY_DELETE/NOTIFY_RENAME counterparts, which are not registered --
//     see callbackTypeNotifyDeleteCompletion's own comment in types.go for
//     why those would hang instead of failing cleanly). Two things about
//     this are heuristic rather than certain, and worth checking first
//     against a real probe run:
//
//     1. NOTIFY_FILE_CLOSE_COMPLETION's own CF_CALLBACK_PARAMETERS arm
//     carries only a Flags field -- nothing about what changed. Detecting an
//     edit is a stat comparison against what this package last recorded
//     (handleCloseCompletion), which cannot distinguish "a byte changed"
//     from "an application opened and closed the file without writing," and
//     depends on prev.ModTime (from the server's API response) and NTFS's
//     own mtime agreeing to within the 2-second slop the comparison allows.
//     Whether that slop is the right size, or whether false positives or
//     false negatives show up in practice, is unknown until this runs.
//
//     2. selfOps (path.go) exists because this package's own writes
//     (RenamePlaceholder's os.Rename, RemovePlaceholder's os.RemoveAll,
//     updateAndDehydrate/Dehydrate/SetPin's CreateFile) are indistinguishable
//     at the NTFS level from the same action taken by a user, so without it
//     every server-driven change would echo back through LocalChanges and be
//     pushed to the server a second time. It is a best-effort, time-windowed
//     mark-and-consume with no way to verify the timing actually holds under
//     real callback latency -- a mark that expires before its matching
//     notification arrives (selfOpWindow, 30s) would leak exactly the
//     feedback loop it exists to prevent.
//
// cmd/cfapi-volume-probe is the natural place to extend for exercising
// these: rename and remove a placeholder through Volume as it already does,
// then read from LocalChanges and confirm nothing arrived (proving
// suppression), then touch the same file through an ordinary os.WriteFile
// and confirm something does (proving detection).
//
// # Reconcile and FreeUpSpace: closing the two gaps the above still left
//
// Two things LocalChanges' design left open on its own are now covered:
//
//   - LocalChanges can only report what its notify callbacks actually
//     receive. A missed one -- a callback the OS never delivers, or one that
//     arrives while the process is not running -- was previously a local
//     edit lost for good, with nothing behind it the way LocalTree's
//     ScanLocal backstops diskfs. Volume.Reconcile (vfs.LocalReconciler) is
//     that backstop: core.Engine.reconcileLocalIfDue walks the local tree
//     periodically (default 10 minutes, Engine.ReconcileInterval) and
//     compares it against v.items the same way handleCloseCompletion does
//     for a single file, reporting drift by value rather than over
//     LocalChanges' channel -- see reconcileLocalIfDue's own comment on why
//     emitting there would deadlock against the engine's own drain step.
//   - Dehydrate and SetPin only ever acted on one path at a time, with
//     nothing in the client actually calling them -- a user with a library
//     larger than the disk had no way to reclaim space. FreeUpSpace asks the
//     platform to do it for the whole mount in one CfSetPinState call with
//     CF_SET_PIN_FLAG_RECURSE, and cmd/fileyard-sync's settings page now has a
//     button for it (ui/index.html, gated on ui.MountView.CanFreeUpSpace).
//     Per-folder pinning remains unbuilt -- SetPin exists and works
//     per-path, but nothing in the UI walks a mount's tree to expose it, the
//     way OneDrive's or Nextcloud's Explorer integration does natively
//     through a registered shell extension rather than a web page. That
//     shell integration is a separate, larger piece of work this pass does
//     not attempt.
//
// Neither Reconcile nor FreeUpSpace has run on real Windows.
//
// # Directory placeholders need FILE_ATTRIBUTE_DIRECTORY explicitly
//
// buildFsMetadata (syscall_windows.go) did not set FILE_ATTRIBUTE_DIRECTORY
// on a directory placeholder's FsMetadata -- only CF_PLACEHOLDER_CREATE_FLAG_DISABLE_ON_DEMAND_POPULATION
// and a zero FileSize, neither of which tells NTFS what CreateFile-family
// APIs decide from FILE_ATTRIBUTE_DIRECTORY. A top-level placeholder never
// exposed this: its BaseDirectoryPath is the mount root itself, a real OS
// directory from os.MkdirAll in Start, so CfCreatePlaceholders never had to
// treat a *placeholder* as a directory. A second-level one does --
// ensureParents creates "Camera" as a placeholder, and creating
// "Camera/2026" then passes that placeholder as BaseDirectoryPath -- and
// that failed on real Windows with ERROR_DIRECTORY (HRESULT 0x8007010B,
// "The directory name is invalid"), reported against a real photo-backup
// path (clients/android backing up to Camera/<year>). Fixed by OR-ing
// FILE_ATTRIBUTE_DIRECTORY into attrs whenever isDir is true, matching
// Nextcloud's cfapiwrapper.cpp, which sets this flag explicitly for the
// same reason. Confirms the general shape of bug this package keeps
// finding: something that works at the mount root and fails one level
// deeper, because the root is real and everything under it is not.
package cfapi
