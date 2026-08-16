// Package apidocs serves the OpenAPI description of this server.
//
// The spec is hand-written (api/openapi.json) rather than generated from the
// handlers. The generators for stdlib net/http are weak, and more importantly
// half of what a client needs is not derivable from a signature: that a cursor
// of zero means something different from an absent one, that an absent hash is
// "unknown" rather than "no hash", that a 412 is answered with a second call
// and not a retry. A hand-written spec is where that lives.
//
// JSON rather than YAML on purpose. It is a valid OpenAPI wire format, the Go
// standard library can serve and validate it with no dependency, and the
// browser can parse it with JSON.parse -- so neither side needs a YAML parser
// added to a project that prefers stdlib.
package apidocs

import (
	_ "embed"
	"net/http"
	"strings"
)

// Spec is the OpenAPI document.
//
//go:embed openapi.json
var Spec []byte

// Mode controls who may read the documentation.
type Mode string

const (
	// ModeAuth lets any signed-in user read it. The default.
	ModeAuth Mode = "auth"
	// ModeAdmin restricts it to administrators.
	ModeAdmin Mode = "admin"
	// ModeOff serves nothing.
	ModeOff Mode = "off"
)

// ParseMode validates a configured value.
func ParseMode(s string) (Mode, bool) {
	switch Mode(strings.ToLower(strings.TrimSpace(s))) {
	case ModeAuth:
		return ModeAuth, true
	case ModeAdmin:
		return ModeAdmin, true
	case ModeOff:
		return ModeOff, true
	}
	return "", false
}

// ServeSpec writes the specification.
//
// It is never public, whatever the mode. An unauthenticated spec enumerates
// every endpoint and the shape of every request, which is free reconnaissance
// for anyone who finds a homelab server on the internet -- and the spec is the
// more useful half of the documentation to an attacker, not the rendered page.
// Callers mount this behind the session middleware; the mode narrows it
// further.
func ServeSpec(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	// Not cached by shared caches: it is authenticated content.
	w.Header().Set("Cache-Control", "private, max-age=300")
	w.Write(Spec)
}
