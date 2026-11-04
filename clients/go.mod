// A separate Go module inside the same repository.
//
// Same repo, because the client is defined entirely by the server's protocol
// and that protocol is still moving. A change to the change journal and both
// sides of its test belong in one commit; across two repos every such change
// becomes a version-compatibility negotiation.
//
// Separate module, because the virtual drive needs cgo on macOS and a FUSE
// library on Linux, and none of that may reach the server's dependency graph.
// `cmd/fileyard` is a pure-Go static binary and stays that way. Nothing here is
// importable from there, and the client imports nothing from there either --
// it speaks the documented HTTP API like any other client, which is the point.
module github.com/greenlogles/fileyard/clients

go 1.26.10

require (
	fyne.io/systray v1.12.2
	github.com/lxn/walk v0.0.0-20210112085537-c389da54e794
	golang.org/x/sys v0.15.0
)

require (
	github.com/godbus/dbus/v5 v5.1.0 // indirect
	github.com/lxn/win v0.0.0-20210218163916-a377121e959e // indirect
	gopkg.in/Knetic/govaluate.v3 v3.0.0 // indirect
)
