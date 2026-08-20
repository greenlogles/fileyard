// A separate Go module inside the same repository.
//
// Same repo, because the client is defined entirely by the server's protocol
// and that protocol is still moving. A change to the change journal and both
// sides of its test belong in one commit; across two repos every such change
// becomes a version-compatibility negotiation.
//
// Separate module, because the virtual drive needs cgo on macOS and a FUSE
// library on Linux, and none of that may reach the server's dependency graph.
// `cmd/dormer` is a pure-Go static binary and stays that way. Nothing here is
// importable from there, and the client imports nothing from there either --
// it speaks the documented HTTP API like any other client, which is the point.
module github.com/greenlogles/dormer/clients

go 1.25.0

require (
	fyne.io/systray v1.12.2
	github.com/moxcomic/go-webview v0.0.0-20260607144546-7391706e06ab
	golang.org/x/sys v0.15.0
)

require (
	github.com/ebitengine/purego v0.10.1 // indirect
	github.com/godbus/dbus/v5 v5.1.0 // indirect
)
