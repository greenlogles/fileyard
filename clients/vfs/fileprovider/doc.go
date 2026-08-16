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
//	dormer-sync (Go)          the engine: journal, transfers, conflicts
//	     |  local IPC
//	DormerFileProvider.appex  a thin Swift extension the OS launches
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
//   - The extension is sandboxed, so the IPC channel is constrained. A unix
//     socket in an App Group container is the likely answer; XPC is the
//     framework-blessed one. To be settled before writing either side.
//   - Distribution needs an Apple Developer account and notarization. A user
//     cannot self-install an unsigned build without disabling protections they
//     should not be asked to disable.
//   - The extension may be terminated at any moment. It must hold no state the
//     engine cannot rebuild, which is the same discipline the server already
//     applies to its index.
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
