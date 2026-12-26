package dav

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/index"
	"github.com/greenlogles/fileyard/internal/space"
	"golang.org/x/net/webdav"
)

// Prefix is the URL path WebDAV is served under.
const Prefix = "/dav"

// Handler serves WebDAV for authenticated users.
type Handler struct {
	auth   *auth.Service
	spaces *space.Service
	log    *slog.Logger
	quota  QuotaChecker
	idx    *index.Scanner

	// locks is shared across requests: a lock taken by one request must be
	// visible to the next, which is the entire point of LOCK.
	locks webdav.LockSystem
}

// QuotaChecker reports whether a space owner has room for more bytes.
// Defined here, at the consumer, so this package does not need to import
// internal/quota just to know one method's shape.
type QuotaChecker interface {
	CheckAdd(ctx context.Context, ownerID string, addBytes int64) error
}

func NewHandler(authSvc *auth.Service, spaces *space.Service, log *slog.Logger) *Handler {
	return &Handler{
		auth:   authSvc,
		spaces: spaces,
		log:    log,
		locks:  webdav.NewMemLS(),
	}
}

// WithQuota enables quota enforcement on writes. idx is required alongside it
// -- WebDAV writes bypass files.Service and are otherwise never reindexed
// synchronously, so a quota check would read stale usage until the next scan
// or watcher event. Not called, quota checking stays off.
func (h *Handler) WithQuota(idx *index.Scanner, q QuotaChecker) *Handler {
	h.idx = idx
	h.quota = q
	return h
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	userID, ok := h.authenticate(r)
	if !ok {
		// WebDAV clients need a challenge to know to send credentials at all.
		w.Header().Set("WWW-Authenticate", `Basic realm="FileYard", charset="UTF-8"`)
		http.Error(w, "authentication required", http.StatusUnauthorized)
		return
	}

	fsys := NewFileSystem(h.spaces, userID, h.log, h.quota, h.idx)
	if r.Method == http.MethodPut {
		fsys.body = &uploadBody{ReadCloser: r.Body}
		r.Body = fsys.body
	}
	dav := &webdav.Handler{
		Prefix:     Prefix,
		FileSystem: fsys,
		LockSystem: h.locks,
		Logger: func(req *http.Request, err error) {
			if err != nil {
				h.log.Debug("webdav", "method", req.Method, "path", req.URL.Path, "error", err)
			}
		},
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		// webdav leaves the type to http.ServeContent, which picks it from the
		// extension: an uploaded .html or .svg would render in this origin,
		// and an uploaded .js would satisfy the CSP's script-src 'self'.
		// ServeContent keeps a type that is already set. WebDAV clients do
		// not need the real one.
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", "attachment")
	}
	dav.ServeHTTP(w, r)
}

// authenticate verifies an app token carried as the HTTP Basic password.
// Account passwords are deliberately not accepted: Basic cannot perform the
// second factor, so accepting one would turn WebDAV into a 2FA bypass. The
// username is required for client compatibility but is not trusted as an
// identity; the token itself resolves the user.
func (h *Handler) authenticate(r *http.Request) (string, bool) {
	username, token, ok := r.BasicAuth()
	if !ok || username == "" || !auth.LooksLikeAppToken(token) {
		return "", false
	}

	user, scopes, err := h.auth.VerifyAppTokenScoped(r.Context(), token)
	if err != nil {
		return "", false
	}
	required := auth.ScopeFilesRead
	if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != "PROPFIND" {
		required = auth.ScopeFilesWrite
	}
	if !scopes[required] {
		return "", false
	}
	return user.ID, true
}
