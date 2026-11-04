// Package fileprovider will implement the Volume interface on macOS, using the
// File Provider framework -- the mechanism behind iCloud Drive and the modern
// Dropbox client.
//
// Not implemented yet. This file records the design and, more usefully, the
// constraint that makes macOS unlike the other two platforms.
//
// # The constraint that shapes everything
//
// A File Provider is an app extension: a bundle inside a .app, written against
// an Objective-C framework, launched and killed by the operating system on its
// own schedule. It is not a daemon the client starts and owns.
//
// A Go binary cannot be that extension. So macOS is the one platform where the
// engine and the materialization layer are separate processes, and the split
// runs straight through this package:
//
//	fileyard-sync (Go)          the engine: journal, transfers, conflicts
//	     |  local IPC
//	FileYardFileProvider.appex  a thin Swift extension the OS launches
//
// The extension must stay thin. Every decision -- what changed, what to fetch,
// how to resolve a conflict -- belongs in the Go engine, because that is the
// code shared with Windows and Linux and the code covered by tests. The
// extension's job is to translate framework calls into IPC and back. Any logic
// that leaks into it is logic that exists only on macOS and is tested nowhere.
//
// # Consequences worth accepting up front
//
//   - macOS needs a Swift component and an Xcode build. There is no way around
//     it, and pretending otherwise would waste weeks. The right response is to
//     keep that component small enough to read in one sitting.
//   - The extension may be terminated at any moment. It must hold no state the
//     engine cannot rebuild, which is the same discipline the server already
//     applies to its index.
//
// # A paid Apple Developer account is not optional
//
// This is the finding that should be surfaced to users before they wait for a
// macOS build, because it is a recurring cost and it is unavoidable.
//
// The extension needs the App Groups entitlement -- it is what scopes the IPC
// channel below -- and the free Apple ID tier does not grant App Groups.
// Distribution outside the App Store additionally needs notarization, which
// itself requires membership. So the macOS client cannot be built and shipped
// on a free account, and a user cannot install an unsigned build without
// disabling protections nobody should be asked to disable.
//
// Whether a free account can build and load an extension for *local* testing on
// one machine is a different question and is unresolved. Worth answering early:
// it decides whether macOS work can start before the account exists.
//
// # IPC: XPC over a Mach service scoped to the App Group
//
// Verified against Nextcloud's shipping client, which is the closest real
// analogue -- a sandboxed Swift extension talking to a separate long-running
// process. The mechanism is XPC over a Mach service whose name sits under the
// App Group prefix. The reason that specific shape matters: the App Sandbox
// grants mach-register and mach-lookup for any global name under a claimed app
// group prefix, so no temporary-exception entitlement is needed and the result
// stays App Store compatible.
//
// Go cannot be an XPC endpoint. There is no binding, and hand-rolling Mach
// messaging is not a reasonable thing to maintain. So the Swift side owns the
// XPC surface and forwards to the engine.
//
// **The open risk, and the thing to prototype before anything else:** whether
// the sandboxed extension may open a unix socket inside the shared App Group
// container. If it may, the Swift shim is a thin socket bridge and stays
// genuinely small. If it may not, the whole engine protocol has to be expressed
// as an @objc XPC protocol, which is a much larger and less pleasant surface.
// This single question decides how much Swift exists in this project.
//
// # There is no Go precedent for this
//
// Worth stating plainly so nobody goes looking. Nextcloud's implementation is
// Swift throughout. rclone does not use File Provider at all on macOS -- it
// mounts via FUSE through macFUSE or FUSE-T, which gives a generic POSIX mount
// without Finder's on-demand download UI, and is a different product decision
// rather than a shortcut to the same result. FSKit, the newer lower-level
// alternative, was reported broken for third-party extensions on macOS 26.
//
// So this will be built from Nextcloud's Swift-to-Swift XPC pattern with a Go
// process substituted for their Qt one.
//
// # Version floor
//
// NSFileProviderReplicatedExtension dates to macOS 11, but Nextcloud's shipping
// client requires macOS 13 -- a practical floor discovered by someone running a
// real sync client in production, and worth treating as the more honest
// number.
//
// # Enumeration maps onto the change journal
//
// The framework asks a provider to enumerate a "working set" from an anchor,
// and to signal when that anchor has moved. That is the change journal with
// different names: the anchor is the cursor, signalling is the poll finding new
// entries, and the framework's demand for a stable enumeration under a moving
// tree is why every journal entry carries a file id.
//
// This is the reassuring part of the design. The server-side work already done
// -- stable identity, rename as a first-class change, resync when the cursor
// falls off the end -- is exactly what this framework expects. It was built for
// a sync client, and so was the journal.
package fileprovider
