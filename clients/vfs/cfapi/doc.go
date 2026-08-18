// Package cfapi will implement the Volume interface on Windows, using the
// Cloud Filter API -- the same documented mechanism behind OneDrive's Files
// On-Demand.
//
// The Volume interface is not implemented yet. This file records the design
// so the shape is decided before the platform detail arrives, and so the
// reasons behind it are not rediscovered later.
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
// # Structure once implemented
//
//	cfapi.go        Backend: Start registers and connects the sync root
//	syscall.go      the DLL bindings, isolated so they can be reviewed alone
//	placeholder.go  CreatePlaceholder / Update / Rename / Remove
//	callback.go     the OS asking for data, routed to vfs.Fetcher
//	pin.go          pin state, mapped to the OS's own pin attributes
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
// # What is not yet built
//
// This is still only the four primitives (Register/Connect/CreatePlaceholder
// /TransferData) exercised by a throwaway probe, not the Volume interface
// (see vfs.go in the parent package). What remains is ordinary engineering,
// not unresolved risk: routing FETCH_DATA to vfs.Fetcher with real byte
// ranges (CF_CALLBACK_PARAMETERS.FetchData carries the requested
// offset/length, not read in full yet -- this probe always transfers the
// whole file starting at 0), implementing FETCH_PLACEHOLDERS for directory
// listing, Update/Rename/Remove, and pin-state mapping, per the file layout
// sketched at the top of this file.
package cfapi
