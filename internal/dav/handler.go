package dav

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/greenlogles/dormer/internal/auth"
	"github.com/greenlogles/dormer/internal/index"
	"github.com/greenlogles/dormer/internal/space"
	"golang.org/x/net/webdav"
)

// Prefix is the URL path WebDAV is served under.
const Prefix = "/dav"

// credTTL bounds how long a verified account password is trusted without
// re-running the KDF. It applies only to the password path: an app token needs
// no cache, because verifying one is a single indexed hash lookup.
//
// A disabled account keeps password-based WebDAV access for at most this long,
// which is the price of not spending argon2 on every PROPFIND -- and the reason
// app tokens are the recommended credential.
const credTTL = 5 * time.Minute

type cachedCred struct {
	userID  string
	expires time.Time
}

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

	mu    sync.Mutex
	creds map[string]cachedCred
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
		creds:  map[string]cachedCred{},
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
		w.Header().Set("WWW-Authenticate", `Basic realm="Dormer", charset="UTF-8"`)
		http.Error(w, "authentication required", http.StatusUnauthorized)
		return
	}

	dav := &webdav.Handler{
		Prefix:     Prefix,
		FileSystem: NewFileSystem(h.spaces, userID, h.log, h.quota, h.idx),
		LockSystem: h.locks,
		Logger: func(req *http.Request, err error) {
			if err != nil {
				h.log.Debug("webdav", "method", req.Method, "path", req.URL.Path, "error", err)
			}
		},
	}
	dav.ServeHTTP(w, r)
}

// authenticate verifies HTTP Basic credentials.
//
// WebDAV clients issue many small requests and do not carry cookies, so Basic
// is the only workable scheme. Two credentials are accepted in the password
// field:
//
//   - An app token (prefixed, so it is recognisable without trying both). This
//     is the recommended one: the account password never reaches the client,
//     and each device can be revoked on its own. Verification is one indexed
//     lookup, so no cache is needed and a disabled account loses access at once.
//   - The account password, for the simple case. That path pays argon2, so a
//     verified result is cached briefly to keep a directory listing usable.
func (h *Handler) authenticate(r *http.Request) (string, bool) {
	email, password, ok := r.BasicAuth()
	if !ok || email == "" || password == "" {
		return "", false
	}

	if auth.LooksLikeAppToken(password) {
		user, scopes, err := h.auth.VerifyAppTokenScoped(r.Context(), password)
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

	key := credKey(email, password)
	now := time.Now()

	h.mu.Lock()
	if c, found := h.creds[key]; found && c.expires.After(now) {
		h.mu.Unlock()
		return c.userID, true
	}
	h.mu.Unlock()

	// Cache misses pay the full KDF cost and are rate limited by IP like any
	// other login, so this endpoint is not a way around the throttle.
	user, err := h.auth.Authenticate(r.Context(), email, password, clientIP(r))
	if err != nil {
		return "", false
	}

	h.mu.Lock()
	h.creds[key] = cachedCred{userID: user.ID, expires: now.Add(credTTL)}
	// Opportunistic sweep: the map is small and this avoids a background
	// goroutine purely for expiry.
	for k, c := range h.creds {
		if c.expires.Before(now) {
			delete(h.creds, k)
		}
	}
	h.mu.Unlock()

	return user.ID, true
}

// credKey hashes the credentials so the cache never holds a plaintext password
// in memory longer than the request that supplied it.
func credKey(email, password string) string {
	sum := sha256.Sum256([]byte(email + "\x00" + password))
	return hex.EncodeToString(sum[:])
}

// InvalidateUser drops any cached credentials for a user, so disabling an
// account or changing a password takes effect on WebDAV immediately rather than
// at the end of the TTL.
func (h *Handler) InvalidateUser(userID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for k, c := range h.creds {
		if subtle.ConstantTimeCompare([]byte(c.userID), []byte(userID)) == 1 {
			delete(h.creds, k)
		}
	}
}

func clientIP(r *http.Request) string {
	// Deliberately the raw address: WebDAV is not proxied through the same
	// trust configuration as the API, and a spoofable header here would let a
	// client dodge login throttling.
	host := r.RemoteAddr
	if i := lastIndexByte(host, ':'); i > 0 {
		host = host[:i]
	}
	return host
}

func lastIndexByte(s string, b byte) int {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == b {
			return i
		}
	}
	return -1
}
