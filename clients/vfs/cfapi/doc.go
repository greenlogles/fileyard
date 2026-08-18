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
// it depends on (cleanRelPath, relFromVolumePath, descend, all in path.go)
// is GOOS-independent by construction and has its own test suite that
// already caught two real bugs before Windows was ever involved -- see
// path_test.go -- but the syscall-facing half (Start/Connect wiring,
// CreatePlaceholder's flag choices, the FETCH_DATA handler's use of
// FailTransfer) is unverified in exactly the way everything above this
// section was, before its own probe ran.
//
// Three things are deliberately not implemented, and Capabilities() reports
// them as such rather than silently no-op-ing:
//
//   - UpdatePlaceholder never discards already-hydrated content when the
//     etag changes, because doing that safely needs CfUpdatePlaceholder
//     against an exclusively-held file handle -- a real risk surface
//     (oplocks, handle lifetime) this pass does not take on.
//   - Dehydrate is unimplemented for the same reason.
//   - SetPin is unimplemented; the Cloud Filter pin attributes have not
//     been explored.
//   - LocalChanges is unimplemented: detecting an edit made directly
//     through Explorer needs NOTIFY_FILE_CLOSE_COMPLETION or a USN journal
//     scan, and this package currently reads placeholders but cannot carry
//     local writes back to the server.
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
// FETCH_PLACEHOLDERS is also not handled, but this is not the same kind of
// gap: every directory placeholder this package creates carries
// CF_PLACEHOLDER_CREATE_FLAG_DISABLE_ON_DEMAND_POPULATION, which tells the
// platform never to ask for one, on the assumption (documented where the
// flag is set, in types.go) that the engine always creates children
// proactively rather than this backend answering a lazy listing. If that
// assumption is ever wrong, the failure mode is a 60-second hang rather
// than a clean error, which is the one place in this package where an
// untested assumption was accepted instead of built around.
package cfapi
