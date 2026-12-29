// Package httpapi wires services to HTTP. Handlers stay thin: parse, call a
// service, encode. Business logic belongs in internal/ (CLAUDE.md).
package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/greenlogles/fileyard/internal/apidocs"
	"github.com/greenlogles/fileyard/internal/audit"
	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/backup"
	"github.com/greenlogles/fileyard/internal/config"
	"github.com/greenlogles/fileyard/internal/content"
	"github.com/greenlogles/fileyard/internal/dav"
	"github.com/greenlogles/fileyard/internal/disk"
	"github.com/greenlogles/fileyard/internal/files"
	"github.com/greenlogles/fileyard/internal/index"
	"github.com/greenlogles/fileyard/internal/mcpauth"
	"github.com/greenlogles/fileyard/internal/notify"
	"github.com/greenlogles/fileyard/internal/oidc"
	"github.com/greenlogles/fileyard/internal/quota"
	"github.com/greenlogles/fileyard/internal/receiver"
	"github.com/greenlogles/fileyard/internal/selfcheck"
	"github.com/greenlogles/fileyard/internal/settings"
	"github.com/greenlogles/fileyard/internal/share"
	"github.com/greenlogles/fileyard/internal/snapshot"
	"github.com/greenlogles/fileyard/internal/space"
	"github.com/greenlogles/fileyard/internal/storage"
	"github.com/greenlogles/fileyard/internal/thumb"
	"github.com/greenlogles/fileyard/internal/twofa"
	"github.com/greenlogles/fileyard/internal/update"
	"github.com/greenlogles/fileyard/internal/version"
	"github.com/greenlogles/fileyard/internal/vfs"
	"github.com/greenlogles/fileyard/internal/webauthn"
)

const (
	sessionCookie = "fileyard_session"
	csrfHeader    = "X-CSRF-Token"
)

type Server struct {
	cfg        config.Config
	log        *slog.Logger
	auth       *auth.Service
	spaces     *space.Service
	files      *files.Service
	trash      *files.TrashService
	uploads    *files.UploadService
	idx        *index.Scanner
	links      *share.Service
	thumbs     *thumb.Generator
	notify     *notify.Service
	twofa      *twofa.Service
	audit      *audit.Logger
	watcher    *index.Watcher
	settings   *settings.Store
	versions   *version.Service
	selfcheck  *selfcheck.Runner
	quota      *quota.Service
	oidc       *oidc.Manager
	oidcLink   *oidc.Linker
	mcpAuth    *mcpauth.Service
	mcp        http.Handler
	content    *content.Service
	backup     *backup.Service
	updates    *update.Checker
	receiver   *receiver.Service
	dav        http.Handler
	ui         http.Handler
	desktop    *auth.DesktopAuth
	challenges *webauthn.Challenges
	// setupMu makes the empty-table check and first-user creation one operation
	// within the single server process, so two valid setup requests cannot both
	// mint an administrator.
	setupMu       sync.Mutex
	shareGrantKey [32]byte
	passes        downloadPasses
	// proxyWarned keeps the untrusted-proxy warning to one line per process.
	proxyWarned atomic.Bool
}

type Deps struct {
	Config    config.Config
	Log       *slog.Logger
	Auth      *auth.Service
	Spaces    *space.Service
	Files     *files.Service
	Trash     *files.TrashService
	Uploads   *files.UploadService
	Index     *index.Scanner
	Links     *share.Service
	Thumbs    *thumb.Generator
	Notify    *notify.Service
	TwoFA     *twofa.Service
	Audit     *audit.Logger
	Watcher   *index.Watcher
	Settings  *settings.Store
	Versions  *version.Service
	SelfCheck *selfcheck.Runner
	Quota     *quota.Service
	OIDC      *oidc.Manager
	OIDCLink  *oidc.Linker
	MCPAuth   *mcpauth.Service
	MCP       http.Handler
	Content   *content.Service
	Backup    *backup.Service
	Updates   *update.Checker
	Receiver  *receiver.Service
	DAV       http.Handler
	UI        http.Handler
}

func New(d Deps) *Server {
	s := &Server{
		cfg: d.Config, log: d.Log, auth: d.Auth, spaces: d.Spaces,
		files: d.Files, trash: d.Trash, uploads: d.Uploads,
		idx: d.Index, links: d.Links, thumbs: d.Thumbs,
		notify: d.Notify, twofa: d.TwoFA, audit: d.Audit, watcher: d.Watcher, settings: d.Settings,
		oidc: d.OIDC, oidcLink: d.OIDCLink, versions: d.Versions, selfcheck: d.SelfCheck,
		quota:   d.Quota,
		mcpAuth: d.MCPAuth, mcp: d.MCP, content: d.Content, backup: d.Backup, updates: d.Updates, receiver: d.Receiver,
		dav: d.DAV, ui: d.UI,
		desktop:    auth.NewDesktopAuth(d.Auth),
		challenges: webauthn.NewChallenges(),
	}
	if _, err := rand.Read(s.shareGrantKey[:]); err != nil {
		panic("generate public-share grant key: " + err.Error())
	}
	return s
}

// Handler builds the router.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("ok"))
	})

	// --- public: no session required -------------------------------------
	mux.HandleFunc("POST /api/auth/login", sameOriginJSON(s.handleLogin))
	mux.HandleFunc("POST /api/auth/login/2fa", sameOriginJSON(s.handleLoginTwoFactor))
	mux.HandleFunc("POST /api/auth/passkey/begin", sameOriginJSON(s.handlePasskeyLoginBegin))
	mux.HandleFunc("POST /api/auth/passkey", sameOriginJSON(s.handlePasskeyLogin))
	mux.HandleFunc("POST /api/auth/logout", s.handleLogout)
	mux.HandleFunc("POST /api/auth/forgot-password", sameOriginJSON(s.handleForgotPassword))
	mux.HandleFunc("POST /api/auth/reset/{token}", sameOriginJSON(s.handleResetPassword))
	mux.HandleFunc("GET /api/auth/oidc/start", s.handleOIDCStart)
	mux.HandleFunc("GET /api/auth/oidc/callback", s.handleOIDCCallback)
	mux.HandleFunc("GET /api/auth/invite/{token}", s.handleLookupInvite)
	mux.HandleFunc("POST /api/auth/invite/{token}", sameOriginJSON(s.handleAcceptInvite))
	mux.HandleFunc("POST /api/auth/verify-email/{token}", sameOriginJSON(s.handleVerifyEmail))
	mux.HandleFunc("GET /api/auth/setup", s.handleSetupStatus)
	mux.HandleFunc("POST /api/auth/setup", sameOriginJSON(s.handleSetup))
	// Desktop client sign-in through the system browser. Independent of MCP:
	// it issues ordinary app tokens, not MCP connections.
	mux.HandleFunc("GET /oauth/desktop/authorize", s.handleDesktopAuthorize)
	mux.HandleFunc("POST /oauth/desktop/authorize", s.handleDesktopAuthorize)
	mux.HandleFunc("POST /oauth/desktop/token", s.handleDesktopToken)
	if s.mcpAuth != nil && s.mcp != nil {
		mux.HandleFunc("GET /.well-known/oauth-protected-resource", s.handleMCPProtectedResourceMetadata)
		mux.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", s.handleMCPProtectedResourceMetadata)
		mux.HandleFunc("GET /.well-known/oauth-authorization-server", s.handleMCPAuthorizationServerMetadata)
		mux.HandleFunc("POST /oauth/register", s.handleMCPRegister)
		mux.HandleFunc("GET /oauth/authorize", s.handleMCPAuthorize)
		mux.HandleFunc("POST /oauth/authorize", s.handleMCPAuthorize)
		mux.HandleFunc("POST /oauth/token", s.handleMCPToken)
		mux.HandleFunc("POST /oauth/revoke", s.handleMCPRevokeToken)
		mux.Handle("/mcp", s.mcp)
		mux.Handle("/mcp/files", s.mcp)
	} else {
		// These paths are reserved even while MCP is disabled. Without explicit
		// handlers the UI catch-all below would return index.html with status 200,
		// making clients report a protocol error instead of "not configured".
		for _, pattern := range []string{
			"/.well-known/oauth-protected-resource",
			"/.well-known/oauth-protected-resource/mcp",
			"/.well-known/oauth-authorization-server",
			"/oauth/register",
			"/oauth/authorize",
			"/oauth/token",
			"/oauth/revoke",
			"/mcp",
			"/mcp/files",
		} {
			mux.HandleFunc(pattern, http.NotFound)
		}
	}

	// Public share links. Authenticated by token, never by session.
	mux.HandleFunc("POST /api/public/{token}", s.handlePublicInfo)
	mux.HandleFunc("POST /api/public/{token}/list", s.handlePublicList)
	mux.HandleFunc("GET /api/public/{token}/download", s.handlePublicDownload)
	mux.HandleFunc("GET /api/public/{token}/zip", s.handlePublicZip)
	mux.HandleFunc("POST /api/public/{token}/upload", s.handlePublicUpload)

	// --- authenticated ----------------------------------------------------
	authed := http.NewServeMux()
	// GET /api/me stays open to file-read tokens so a client can resolve its
	// account. Account-management routes have no issuable token scope.
	authed.HandleFunc("GET /api/me", s.handleMe)
	// Read-only and no more sensitive than the account's own storage numbers,
	// so a sync client authenticated by token can ask too -- unlike everything
	// else under /api/me, this requires only file-read authority.
	authed.HandleFunc("GET /api/me/quota", s.handleMeQuota)
	authed.HandleFunc("POST /api/me/password", s.handleChangePassword)
	authed.HandleFunc("GET /api/me/2fa", s.handleTwoFAStatus)
	authed.HandleFunc("POST /api/me/2fa/begin", s.handleTwoFABegin)
	authed.HandleFunc("POST /api/me/2fa/confirm", s.handleTwoFAConfirm)
	authed.HandleFunc("POST /api/me/2fa/confirmation", s.handleTwoFAConfirmation)
	authed.HandleFunc("POST /api/me/2fa/disable", s.handleTwoFADisable)
	authed.HandleFunc("POST /api/me/2fa/recovery", s.handleTwoFARegenerateRecovery)

	authed.HandleFunc("GET /api/me/passkeys", s.handleListPasskeys)
	authed.HandleFunc("POST /api/me/passkeys/begin", s.requireRecent(s.handlePasskeyAddBegin))
	authed.HandleFunc("POST /api/me/passkeys", s.requireRecent(s.handlePasskeyAdd))
	authed.HandleFunc("POST /api/me/passkeys/decline", s.handlePasskeyDecline)
	authed.HandleFunc("DELETE /api/me/passkeys/{passkeyId}", s.requireRecent(s.handlePasskeyRemove))

	authed.HandleFunc("POST /api/me/reauth", s.handleReauth)
	authed.HandleFunc("POST /api/me/reauth/passkey/begin", s.handlePasskeyReauthBegin)
	authed.HandleFunc("POST /api/me/reauth/passkey", s.handlePasskeyReauth)
	authed.HandleFunc("GET /api/me/sessions", s.handleListSessions)
	authed.HandleFunc("DELETE /api/me/sessions", s.handleRevokeOtherSessions)
	authed.HandleFunc("DELETE /api/me/sessions/{sessionId}", s.handleRevokeSession)
	authed.HandleFunc("GET /api/me/tokens", s.handleListAppTokens)
	authed.HandleFunc("POST /api/me/tokens", s.handleCreateAppToken)
	authed.HandleFunc("DELETE /api/me/tokens/{tokenId}", s.handleRevokeAppToken)
	// Keep previously issued connections visible and revocable even while the
	// public MCP endpoint is disabled. Their tokens are inert in that state, but
	// an operator may later re-enable it.
	if s.mcpAuth != nil {
		authed.HandleFunc("GET /api/me/mcp-connections", s.handleListMCPConnections)
		authed.HandleFunc("DELETE /api/me/mcp-connections/{connectionId}", s.handleRevokeMCPConnection)
	}

	authed.HandleFunc("GET /api/spaces", s.handleListSpaces)
	authed.HandleFunc("POST /api/spaces", s.handleCreateSpace)
	authed.HandleFunc("PATCH /api/spaces/{id}", s.handleRenameSpace)
	authed.HandleFunc("DELETE /api/spaces/{id}", s.handleDeleteSpace)
	authed.HandleFunc("PUT /api/spaces/{id}/owner", s.handleTransferSpace)
	authed.HandleFunc("GET /api/spaces/{id}/changes", s.handleChanges)
	authed.HandleFunc("GET /api/spaces/{id}/storage", s.handleSpaceStorage)
	authed.HandleFunc("POST /api/admin/storage/test", s.requireAdmin(s.handleTestStorage))
	authed.HandleFunc("POST /api/spaces/{id}/scan", s.handleScanSpace)
	authed.HandleFunc("GET /api/spaces/{id}/members", s.handleListMembers)
	authed.HandleFunc("GET /api/spaces/{id}/members/candidates", s.handleMemberCandidates)
	authed.HandleFunc("POST /api/spaces/{id}/members", s.handleAddMember)
	authed.HandleFunc("DELETE /api/spaces/{id}/members/{userId}", s.handleRemoveMember)

	authed.HandleFunc("GET /api/spaces/{id}/files", s.handleList)
	authed.HandleFunc("GET /api/spaces/{id}/file", s.handleDownload)
	authed.HandleFunc("PUT /api/spaces/{id}/file", s.handleUpload)
	authed.HandleFunc("POST /api/spaces/{id}/folder", s.handleMkdir)
	authed.HandleFunc("POST /api/spaces/{id}/move", s.handleMove)
	authed.HandleFunc("POST /api/spaces/{id}/copy", s.handleCopy)
	authed.HandleFunc("DELETE /api/spaces/{id}/file", s.handleDelete)
	authed.HandleFunc("POST /api/spaces/{id}/zip", s.handleZip)
	authed.HandleFunc("GET /api/spaces/{id}/thumb", s.handleThumb)
	// The API reference. Behind the session middleware in every mode, and
	// narrowed further by --api-docs; see requireAPIDocs.
	authed.HandleFunc("GET /api/openapi.json", s.requireAPIDocs(apidocs.ServeSpec))
	authed.HandleFunc("GET /api/spaces/{id}/hash", s.handleHash)
	authed.HandleFunc("POST /api/spaces/{id}/hashes", s.handleHashes)

	authed.HandleFunc("GET /api/spaces/{id}/versions", s.handleListVersions)
	authed.HandleFunc("GET /api/spaces/{id}/versions/{versionId}", s.handleDownloadVersion)
	authed.HandleFunc("POST /api/spaces/{id}/versions/{versionId}/restore", s.handleRestoreVersion)
	authed.HandleFunc("DELETE /api/spaces/{id}/versions/{versionId}", s.handleDeleteVersion)
	authed.HandleFunc("GET /api/spaces/{id}/snapshots", s.handleListSnapshots)
	authed.HandleFunc("GET /api/spaces/{id}/snapshots/{snapshot}/files", s.handleSnapshotFiles)
	authed.HandleFunc("GET /api/spaces/{id}/snapshots/{snapshot}/file", s.handleSnapshotFile)
	authed.HandleFunc("POST /api/spaces/{id}/snapshots/{snapshot}/zip", s.handleSnapshotZip)
	authed.HandleFunc("GET /api/spaces/{id}/versioning", s.handleGetSpaceVersioning)
	authed.HandleFunc("PUT /api/spaces/{id}/versioning", s.handleSetSpaceVersioning)

	authed.HandleFunc("POST /api/spaces/{id}/uploads", s.handleCreateUpload)
	authed.HandleFunc("GET /api/uploads/{uploadId}", s.handleGetUpload)
	authed.HandleFunc("PATCH /api/uploads/{uploadId}", s.handleUploadChunk)
	authed.HandleFunc("POST /api/uploads/{uploadId}/complete", s.handleCompleteUpload)
	authed.HandleFunc("DELETE /api/uploads/{uploadId}", s.handleAbortUpload)

	authed.HandleFunc("GET /api/spaces/{id}/trash", s.handleListTrash)
	authed.HandleFunc("POST /api/spaces/{id}/trash/{itemId}/restore", s.handleRestore)
	authed.HandleFunc("DELETE /api/spaces/{id}/trash/{itemId}", s.handlePurgeTrashItem)
	authed.HandleFunc("DELETE /api/spaces/{id}/trash", s.handleEmptyTrash)

	authed.HandleFunc("GET /api/notifications", s.handleListNotifications)
	authed.HandleFunc("GET /api/notifications/count", s.handleUnreadCount)
	authed.HandleFunc("POST /api/notifications/read", s.handleMarkRead)

	authed.HandleFunc("GET /api/search", s.handleSearch)
	authed.HandleFunc("GET /api/shared", s.handleSharedWithMe)

	authed.HandleFunc("GET /api/spaces/{id}/grants", s.handleListGrants)
	authed.HandleFunc("POST /api/spaces/{id}/grants", s.handleAddGrant)
	authed.HandleFunc("DELETE /api/grants/{grantId}", s.handleRemoveGrant)

	// Account-level view of everything this user has shared outward, across all
	// spaces. Distinct from the per-space listings above.
	authed.HandleFunc("GET /api/shares/grants", s.handleMySharedGrants)
	authed.HandleFunc("GET /api/shares/links", s.handleMySharedLinks)

	authed.HandleFunc("GET /api/spaces/{id}/links", s.handleListLinks)
	authed.HandleFunc("POST /api/spaces/{id}/links", s.handleCreateLink)
	authed.HandleFunc("DELETE /api/links/{linkId}", s.handleDeleteLink)

	authed.HandleFunc("GET /api/admin/updates", s.requireAdmin(s.handleAdminUpdates))
	authed.HandleFunc("GET /api/admin/users", s.requireAdmin(s.handleAdminListUsers))
	authed.HandleFunc("POST /api/admin/users/{userId}/disabled", s.requireAdmin(s.handleAdminSetDisabled))
	authed.HandleFunc("POST /api/admin/users/{userId}/admin", s.requireAdmin(s.handleAdminSetAdmin))
	authed.HandleFunc("PUT /api/admin/users/{userId}/quota", s.requireAdmin(s.handleAdminSetQuota))
	authed.HandleFunc("GET /api/admin/users/{userId}/spaces", s.requireAdmin(s.handleAdminUserSpaces))
	authed.HandleFunc("DELETE /api/admin/users/{userId}", s.requireAdmin(s.handleAdminDeleteUser))
	authed.HandleFunc("DELETE /api/admin/users/{userId}/2fa", s.requireAdmin(s.handleAdminResetTwoFactor))
	authed.HandleFunc("GET /api/admin/invites", s.requireAdmin(s.handleAdminListInvites))
	authed.HandleFunc("POST /api/admin/invites", s.requireAdmin(s.handleAdminCreateInvite))
	authed.HandleFunc("POST /api/admin/mail/test", s.requireAdmin(s.handleAdminTestEmail))
	authed.HandleFunc("DELETE /api/admin/invites/{inviteId}", s.requireAdmin(s.handleAdminRevokeInvite))
	authed.HandleFunc("GET /api/admin/stats", s.requireAdmin(s.handleAdminStats))
	authed.HandleFunc("GET /api/admin/disk-usage", s.requireAdmin(s.handleAdminDiskUsage))
	authed.HandleFunc("POST /api/admin/scan", s.requireAdmin(s.handleAdminScanAll))
	authed.HandleFunc("GET /api/admin/scan/status", s.requireAdmin(s.handleAdminScanStatus))
	authed.HandleFunc("GET /api/admin/content-index", s.requireAdmin(s.handleAdminContentIndex))
	authed.HandleFunc("DELETE /api/admin/content-index", s.requireAdmin(s.handleAdminClearContentIndex))
	authed.HandleFunc("GET /api/admin/discovery", s.requireAdmin(s.handleAdminDiscovery))
	authed.HandleFunc("POST /api/admin/discovery/assign", s.requireAdmin(s.handleAdminAssignDiscovered))
	authed.HandleFunc("POST /api/admin/selfcheck", s.requireAdmin(s.handleAdminSelfCheck))
	authed.HandleFunc("GET /api/admin/settings", s.requireAdmin(s.handleAdminGetSettings))
	authed.HandleFunc("PUT /api/admin/settings/{key}", s.requireAdmin(s.handleAdminUpdateSetting))
	authed.HandleFunc("GET /api/admin/sso", s.requireAdmin(s.handleAdminGetSSO))
	authed.HandleFunc("PUT /api/admin/sso", s.requireAdmin(s.handleAdminSetSSO))
	authed.HandleFunc("DELETE /api/admin/sso", s.requireAdmin(s.handleAdminDisableSSO))
	authed.HandleFunc("GET /api/admin/blocked-ips", s.requireAdmin(s.handleAdminBlockedIPs))
	authed.HandleFunc("DELETE /api/admin/blocked-ips/{ip}", s.requireAdmin(s.handleAdminUnblockIP))
	authed.HandleFunc("GET /api/admin/login-allowlist", s.requireAdmin(s.handleAdminListAllowlist))
	authed.HandleFunc("POST /api/admin/login-allowlist", s.requireAdmin(s.handleAdminAddAllowlist))
	authed.HandleFunc("DELETE /api/admin/login-allowlist", s.requireAdmin(s.handleAdminRemoveAllowlist))
	authed.HandleFunc("GET /api/admin/audit", s.requireAdmin(s.handleAdminAuditLog))
	authed.HandleFunc("GET /api/admin/audit/archives", s.requireAdmin(s.handleAdminAuditArchives))
	authed.HandleFunc("GET /api/admin/audit/archives/{name}", s.requireAdmin(s.handleAdminAuditArchiveDownload))
	authed.HandleFunc("POST /api/admin/users", s.requireAdmin(s.handleAdminCreateUser))
	authed.HandleFunc("POST /api/admin/users/{userId}/password", s.requireAdmin(s.handleAdminSetPassword))

	if s.backup != nil {
		s.backupRoutes(authed)
	}

	if s.receiver != nil {
		s.receiverRoutes(authed)
		// Authenticates by itself, with credentials that open one slot and
		// nothing else on this server.
		mux.Handle(receiver.Prefix+"/", s.receiver)
	}

	mux.Handle("/api/", s.requireSession(authed))

	// WebDAV authenticates with HTTP Basic on its own: clients do not carry
	// session cookies, and CSRF has no meaning without them.
	if s.dav != nil {
		mux.Handle(dav.Prefix+"/", s.dav)
		mux.Handle(dav.Prefix, s.dav)
	}

	// Everything else is the single-page app.
	mux.Handle("/", s.ui)

	return s.recoverPanic(s.logRequests(s.securityHeaders(mux)))
}

// ---------------------------------------------------------------- middleware

type ctxKey int

const (
	ctxUser ctxKey = iota
	ctxSession
)

func userFrom(ctx context.Context) *auth.User {
	u, _ := ctx.Value(ctxUser).(*auth.User)
	return u
}

// sessionFrom returns nil for a token-authenticated request: a token is not a
// session and has no CSRF secret. Callers must handle that.
func sessionFrom(ctx context.Context) *auth.Session {
	s, _ := ctx.Value(ctxSession).(*auth.Session)
	return s
}

// requireSession authenticates a request and enforces CSRF where it applies.
//
// Two credentials are accepted. A session cookie is what the web UI uses. An
// `Authorization: Bearer fyd_...` app token is what a sync client or a script
// uses, because neither can drive a browser login flow and the WebDAV endpoint
// carries no change journal.
func (s *Server) requireSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if tok, ok := bearerToken(r); ok {
			user, scopes, err := s.auth.VerifyAppTokenScoped(r.Context(), tok)
			if err != nil {
				writeErr(w, http.StatusUnauthorized, "invalid or expired token")
				return
			}
			// No CSRF check, and this is the one exemption that is safe: CSRF
			// exists because a cookie is ambient authority the browser attaches
			// to a cross-site request on its own. An Authorization header is
			// never attached automatically, so a hostile page cannot forge one.
			// The exemption is tied to the header, not to the user -- a request
			// bearing only a cookie still takes the branch below.
			if user.MustChangePassword && !mustChangePasswordAllowed(r) {
				writeErr(w, http.StatusForbidden, "password change required")
				return
			}
			ctx := context.WithValue(r.Context(), ctxUser, user)
			required, ok := tokenScopeFor(r)
			// A pre-scope token keeps broad file/share access, but it must still
			// stay inside the routes that are valid for *any* app token. Letting
			// legacy:full override ok here used to reopen admin, membership and
			// account-management endpoints -- exactly the authority boundary the
			// scope map exists to enforce.
			if !ok || (!scopes[auth.ScopeLegacyFull] && !scopes[required]) {
				writeErr(w, http.StatusForbidden, "this app token does not have the required scope")
				return
			}
			ctx = version.WithActor(ctx, user.ID)
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}

		cookie, err := r.Cookie(sessionCookie)
		if err != nil || cookie.Value == "" {
			writeErr(w, http.StatusUnauthorized, "not signed in")
			return
		}

		user, sess, err := s.auth.ValidateSessionFrom(r.Context(), cookie.Value, s.clientIP(r))
		if err != nil {
			// Clear the cookie so the browser stops sending a dead session.
			s.clearSessionCookie(w, r)
			writeErr(w, http.StatusUnauthorized, "session expired")
			return
		}

		if user.MustChangePassword && !mustChangePasswordAllowed(r) {
			writeErr(w, http.StatusForbidden, "password change required")
			return
		}

		// CSRF: a cookie alone must not authorize a state change, or any site
		// can submit a form to this server on the user's behalf. Safe methods
		// are exempt because they must not change state.
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
		default:
			if r.Header.Get(csrfHeader) != sess.CSRFToken {
				writeErr(w, http.StatusForbidden, "invalid CSRF token")
				return
			}
		}

		ctx := context.WithValue(r.Context(), ctxUser, user)
		ctx = context.WithValue(ctx, ctxSession, sess)
		// Carried separately so the file and version services can label a write
		// without either of them learning what an http.Request is.
		ctx = version.WithActor(ctx, user.ID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// bearerToken extracts an app token from the Authorization header. The prefix
// check keeps an Authorization header meant for something else -- Basic, or a
// bearer credential this server did not issue -- from being reported as an
// invalid token when it was never a token at all.
func bearerToken(r *http.Request) (string, bool) {
	h := r.Header.Get("Authorization")
	if len(h) < 7 || !strings.EqualFold(h[:7], "bearer ") {
		return "", false
	}
	tok := strings.TrimSpace(h[7:])
	if !auth.LooksLikeAppToken(tok) {
		return "", false
	}
	return tok, true
}

// tokenScopeFor is the single authorization map for bearer credentials.
// Browser sessions bypass it and continue through the ordinary role checks.
func tokenScopeFor(r *http.Request) (string, bool) {
	p := r.URL.Path
	if p == "/api/me" || p == "/api/me/quota" {
		return auth.ScopeFilesRead, r.Method == http.MethodGet
	}
	if strings.HasPrefix(p, "/api/me/") || strings.HasPrefix(p, "/api/admin/") {
		return "", false
	}
	if strings.Contains(p, "/links") || strings.HasPrefix(p, "/api/links/") {
		if r.Method == http.MethodGet {
			return auth.ScopeFilesRead, true
		}
		return auth.ScopeSharesWrite, true
	}
	if strings.Contains(p, "/members") || strings.Contains(p, "/grants") ||
		strings.Contains(p, "/versioning") || strings.HasSuffix(p, "/scan") ||
		strings.HasSuffix(p, "/owner") || isSpaceBackup(p) {
		return "", false
	}
	// Asking how far an upload got is part of uploading: a resuming client
	// reads the offset before it sends, so a GET here needs the write scope.
	if strings.HasPrefix(p, "/api/uploads/") {
		return auth.ScopeFilesWrite, true
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return auth.ScopeFilesRead, strings.HasPrefix(p, "/api/spaces") || p == "/api/search" || p == "/api/shared" || p == "/api/openapi.json"
	}
	return auth.ScopeFilesWrite, strings.HasPrefix(p, "/api/spaces") || strings.HasPrefix(p, "/api/uploads/")
}

// isSpaceBackup matches /api/spaces/{id}/backup and everything below it.
func isSpaceBackup(p string) bool {
	parts := strings.Split(p, "/")
	return len(parts) > 4 && parts[2] == "spaces" && parts[4] == "backup"
}

// requireAPIDocs gates the API reference on the configured mode.
//
// 404 rather than 403 when it is off or the caller is not an admin: an operator
// who turned the documentation off should not have its absence advertised, and
// a non-admin has no business learning that an admin-only endpoint is there.
func (s *Server) requireAPIDocs(next http.HandlerFunc) http.HandlerFunc {
	mode, ok := apidocs.ParseMode(s.cfg.APIDocs)
	if !ok {
		mode = apidocs.ModeAuth
	}
	return func(w http.ResponseWriter, r *http.Request) {
		switch mode {
		case apidocs.ModeOff:
			writeErr(w, http.StatusNotFound, "not found")
			return
		case apidocs.ModeAdmin:
			if u := userFrom(r.Context()); u == nil || !u.IsAdmin {
				writeErr(w, http.StatusNotFound, "not found")
				return
			}
		}
		next(w, r)
	}
}

// sameOriginJSON guards the unauthenticated POSTs that sign someone in or
// change an account. requireSession's CSRF check cannot cover them, because
// the caller has no session yet, and without a guard a hostile page can submit
// a text/plain form that signs the visitor into the attacker's account (login
// CSRF): everything they upload afterwards lands where the attacker reads it.
//
// A JSON content type is the defence: a form cannot send one, and a
// cross-origin fetch with one needs a preflight this server never grants.
// Sec-Fetch-Site is checked as well where the browser sends it.
func sameOriginJSON(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Sec-Fetch-Site") {
		case "", "same-origin", "none":
		default:
			writeErr(w, http.StatusForbidden, "cross-site request refused")
			return
		}
		if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
			writeErr(w, http.StatusUnsupportedMediaType, "send this request as JSON")
			return
		}
		next(w, r)
	}
}

func (s *Server) requireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u := userFrom(r.Context())
		if u == nil || !u.IsAdmin {
			// 404 rather than 403: a non-admin has no business learning which
			// admin endpoints exist.
			writeErr(w, http.StatusNotFound, "not found")
			return
		}
		// Admin rights ride on a cookie that lives for weeks. Ask for the
		// credentials again once the last proof is older than the window, so
		// a cookie lifted from a browser does not carry them that long.
		s.requireRecent(next)(w, r)
	}
}

func contentSecurityPolicy(frameAncestors string) string {
	return "default-src 'self'; img-src 'self' data: blob:; media-src 'self' blob:; " +
		"style-src 'self' 'unsafe-inline'; script-src 'self'; " +
		"frame-ancestors " + frameAncestors + "; object-src 'none'; base-uri 'none'"
}

func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		// User-uploaded HTML and SVG are served from this origin. Without a
		// restrictive CSP, an uploaded page could script against the session of
		// anyone who opens it.
		h.Set("Content-Security-Policy", contentSecurityPolicy("'none'"))

		// API and WebDAV responses can contain private bytes or metadata. Make
		// shared reverse proxies opt out by default; file and thumbnail handlers
		// may replace this with an explicit private revalidation policy.
		if strings.HasPrefix(r.URL.Path, "/api/") ||
			r.URL.Path == dav.Prefix || strings.HasPrefix(r.URL.Path, dav.Prefix+"/") ||
			strings.HasPrefix(r.URL.Path, receiver.Prefix+"/") ||
			r.URL.Path == "/mcp" || r.URL.Path == "/mcp/files" || strings.HasPrefix(r.URL.Path, "/oauth/") {
			h.Set("Cache-Control", "private, no-store")
			h.Add("Vary", "Cookie")
			h.Add("Vary", "Authorization")
		}

		// HSTS only over TLS. Sending it on plain HTTP is meaningless, and
		// sending it from a LAN-only install would pin a hostname to HTTPS in
		// every visitor's browser -- including one that has no certificate.
		if requestIsHTTPS(r) {
			h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}

		// An unlisted share link is only unlisted if crawlers stay away. The
		// header covers the API responses; the SPA sets a meta tag for the page.
		if strings.HasPrefix(r.URL.Path, "/api/public/") || strings.HasPrefix(r.URL.Path, "/s/") {
			h.Set("X-Robots-Tag", "noindex, nofollow, noarchive")
			h.Set("Referrer-Policy", "no-referrer")
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)

		// Health checks every 30s would drown anything useful.
		if r.URL.Path == "/healthz" {
			return
		}
		level := slog.LevelInfo
		// One backup is thousands of small requests. Failures stay visible.
		if strings.HasPrefix(r.URL.Path, receiver.Prefix+"/") && rec.status < 400 {
			level = slog.LevelDebug
		}
		s.log.Log(r.Context(), level, "request",
			"method", r.Method, "path", r.URL.Path, "status", rec.status,
			"bytes", rec.written, "took", time.Since(start).Round(time.Millisecond),
			"ip", s.clientIP(r))
	})
}

func (s *Server) recoverPanic(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if p := recover(); p != nil {
				s.log.Error("panic serving request",
					"method", r.Method, "path", r.URL.Path, "panic", p)
				// The response may be partly written already; attempting a
				// status here is harmless if it is.
				writeErr(w, http.StatusInternalServerError, "internal error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status  int
	written int64
}

// Unwrap lets http.ResponseController reach optional transport capabilities on
// the real writer. Streamable HTTP uses Flush for SSE responses; hiding it in
// logging middleware makes an otherwise valid MCP request hang until close.
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	n, err := r.ResponseWriter.Write(b)
	r.written += int64(n)
	return n, err
}

// Flush lets streamed responses (zip downloads) reach the client promptly.
func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// clientIP resolves the caller's address for throttling and audit logs.
//
// X-Forwarded-For is only trusted when explicitly configured: otherwise any
// client can spoof its own address and bypass the login throttle entirely.
func (s *Server) clientIP(r *http.Request) string {
	if s.cfg.TrustProxy {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			// Use the rightmost entry: it is the address observed by the trusted
			// proxy. The left side can contain a chain supplied by the client, and
			// choosing its first value lets a caller mint a fresh throttle key for
			// every password guess. This remains conservative behind a longer proxy
			// chain -- requests may share the last upstream proxy's budget, but they
			// cannot bypass it with a header they supplied themselves.
			if i := strings.LastIndexByte(xff, ','); i >= 0 {
				xff = xff[i+1:]
			}
			if ip := net.ParseIP(strings.TrimSpace(xff)); ip != nil {
				return ip.String()
			}
		}
		if xr := r.Header.Get("X-Real-IP"); xr != "" {
			if ip := net.ParseIP(strings.TrimSpace(xr)); ip != nil {
				return ip.String()
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	if ip := net.ParseIP(host); ip != nil {
		if !s.cfg.TrustProxy {
			s.warnUntrustedProxy(r, ip)
		}
		return ip.String()
	}
	return host
}

// warnUntrustedProxy logs once when requests look proxied but the proxy is not
// trusted. Every client then shares the proxy's private address, which the
// default login allowlist exempts from the per-IP throttle -- so internet-wide
// password spraying meets only the per-account limit, and audit logs record the
// proxy instead of the caller. Nothing can fix this automatically: trusting the
// header unasked would let any direct client spoof its address.
func (s *Server) warnUntrustedProxy(r *http.Request, remote net.IP) {
	if r.Header.Get("X-Forwarded-For") == "" && r.Header.Get("X-Real-IP") == "" {
		return
	}
	if !remote.IsLoopback() && !remote.IsPrivate() {
		return
	}
	if !s.proxyWarned.CompareAndSwap(false, true) {
		return
	}
	msg := "requests arrive through a reverse proxy but FILEYARD_TRUST_PROXY is off: " +
		"every client is seen as the proxy's address"
	if s.cfg.LoginAllowPrivate {
		msg += ", and that private address is exempt from the per-IP login throttle " +
			"(FILEYARD_LOGIN_ALLOW_PRIVATE=true)"
	}
	s.log.Warn(msg+". Set FILEYARD_TRUST_PROXY=true if the server is reachable only through the proxy, "+
		"otherwise set FILEYARD_LOGIN_ALLOW_PRIVATE=false",
		"proxy", remote.String())
}

// ---------------------------------------------------------------- helpers

// requestIsHTTPS reports whether the client reached us over TLS.
//
// X-Forwarded-Proto is honoured without requiring TrustProxy, unlike the
// client-address handling: spoofing it can only *add* Secure and HSTS to the
// spoofer's own response, which harms nobody else. Ignoring it would instead
// silently drop the Secure attribute for everyone behind a TLS-terminating
// proxy, which is the common deployment.
func requestIsHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	return strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// secureCookie decides the Secure attribute for this response. See the comment
// on config.Config.SecureCookies for why the default is per-request rather than
// unconditionally on.
func (s *Server) secureCookie(r *http.Request) bool {
	switch s.cfg.SecureCookies {
	case config.CookieSecureOn:
		return true
	case config.CookieSecureOff:
		return false
	}
	if requestIsHTTPS(r) {
		return true
	}
	// An operator who configured an https base URL has told us the real origin
	// is TLS, even if this particular hop did not say so.
	return strings.HasPrefix(strings.ToLower(s.cfg.BaseURL), "https://")
}

func (s *Server) setSessionCookie(w http.ResponseWriter, r *http.Request, token string, expires time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    token,
		Path:     "/",
		Expires:  expires,
		HttpOnly: true, // unreadable from JavaScript, so XSS cannot exfiltrate it
		Secure:   s.secureCookie(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   s.secureCookie(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if v != nil {
		if err := json.NewEncoder(w).Encode(v); err != nil {
			// The status is already sent; nothing useful remains to be done.
			return
		}
	}
}

type errorBody struct {
	Error string `json:"error"`
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, errorBody{Error: msg})
}

// writeServiceErr maps domain errors to status codes in one place, so a new
// handler cannot accidentally return 500 for a permission failure or leak an
// internal message to the client.
func (s *Server) writeServiceErr(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	// Before ErrForbidden, which it is joined with: "read-only" tells the user
	// what to do differently, "no permission" sends them to ask for a role
	// that would not help.
	case errors.Is(err, space.ErrReadOnly), errors.Is(err, storage.ErrReadOnly):
		writeErr(w, http.StatusForbidden, "this space is read-only")
	case errors.Is(err, space.ErrForbidden):
		writeErr(w, http.StatusForbidden, "you do not have permission to do that")
	case errors.Is(err, files.ErrNotFound), errors.Is(err, space.ErrNotFound),
		errors.Is(err, index.ErrNotFound), errors.Is(err, files.ErrTrashNotFound),
		errors.Is(err, files.ErrUploadNotFound), errors.Is(err, share.ErrNotFound),
		errors.Is(err, storage.ErrEscape), errors.Is(err, storage.ErrSymlink):
		writeErr(w, http.StatusNotFound, "not found")
	// Snapshot errors may wrap an *fs.PathError naming a host path, so each
	// answers with its sentinel's text, never err.Error().
	case errors.Is(err, space.ErrSnapshotsOff):
		writeErr(w, http.StatusNotFound, space.ErrSnapshotsOff.Error())
	case errors.Is(err, snapshot.ErrNone):
		writeErr(w, http.StatusNotFound, snapshot.ErrNone.Error())
	case errors.Is(err, snapshot.ErrNoSuchSnapshot):
		writeErr(w, http.StatusNotFound, snapshot.ErrNoSuchSnapshot.Error())
	case errors.Is(err, snapshot.ErrNotInSnapshot):
		writeErr(w, http.StatusNotFound, snapshot.ErrNotInSnapshot.Error())
	case errors.Is(err, snapshot.ErrUnreachable):
		writeErr(w, http.StatusServiceUnavailable, snapshot.ErrUnreachable.Error())
	case errors.Is(err, files.ErrExists):
		writeErr(w, http.StatusConflict, "something already exists at that path")
	case errors.Is(err, files.ErrConflict):
		// A conflict carries the server's current state, so a client can decide
		// what to do without a second round trip -- including discovering that
		// the two versions are byte-identical and there is nothing to resolve.
		var c *files.Conflict
		if errors.As(err, &c) {
			body := map[string]any{
				"error": "the file changed since you loaded it",
				"path":  c.Path,
			}
			if c.Current != nil {
				body["current"] = c.Current
				if c.Hash != "" {
					body["currentHash"] = c.Hash
					body["hashAlgorithm"] = index.HashAlgorithm
				}
			} else {
				// Deleted rather than modified. A client must not read this as
				// permission to recreate the file.
				body["deleted"] = true
			}
			writeJSON(w, http.StatusPreconditionFailed, body)
			return
		}
		writeErr(w, http.StatusPreconditionFailed, "the file changed since you loaded it")
	case errors.Is(err, files.ErrOffsetMismatch):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, files.ErrTooLarge), errors.Is(err, thumb.ErrTooLarge):
		writeErr(w, http.StatusRequestEntityTooLarge, "file is too large")
	case errors.Is(err, files.ErrIsDir):
		writeErr(w, http.StatusBadRequest, "that path is a directory")
	case errors.Is(err, vfs.ErrTraversal), errors.Is(err, vfs.ErrControlChar),
		errors.Is(err, vfs.ErrReservedName), errors.Is(err, vfs.ErrTrailingSpace),
		errors.Is(err, vfs.ErrNameTooLong), errors.Is(err, vfs.ErrPathTooLong):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, auth.ErrWeakPassword), errors.Is(err, auth.ErrInvalidEmail),
		errors.Is(err, space.ErrInvalidName), errors.Is(err, space.ErrInvalidSlug), errors.Is(err, auth.ErrInvalidCIDR):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, space.ErrSlugTaken), errors.Is(err, space.ErrStorageOverlap):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, auth.ErrEmailTaken):
		writeErr(w, http.StatusConflict, "that email is already registered")
	case errors.Is(err, auth.ErrLastAdmin), errors.Is(err, space.ErrOwnerRemoval),
		errors.Is(err, space.ErrOwnerRoleChange), errors.Is(err, space.ErrPersonalTransfer),
		errors.Is(err, space.ErrTransferTarget):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, thumb.ErrUnsupported):
		writeErr(w, http.StatusUnsupportedMediaType, "no preview available for this format")
	case errors.Is(err, quota.ErrExceeded):
		// 507, not 413: the file itself is not too large, the account is out
		// of room for it. RFC 4918 defines the code for exactly this and
		// WebDAV clients already understand it; the JSON API reuses it rather
		// than inventing a second vocabulary for the same condition.
		writeErr(w, http.StatusInsufficientStorage, err.Error())
	case disk.IsFull(err):
		s.log.Error("the disk is full", "method", r.Method, "path", r.URL.Path, "error", err)
		writeErr(w, http.StatusInsufficientStorage, disk.ErrFull.Error())
	default:
		// Log the detail, tell the client nothing: internal errors often carry
		// filesystem paths and SQL fragments.
		s.log.Error("request failed",
			"method", r.Method, "path", r.URL.Path, "error", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
	}
}

func decodeJSON(r *http.Request, dst any) error {
	// Bounded so a malicious client cannot force unbounded allocation on a
	// small JSON endpoint.
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	// A second JSON value is ambiguous and has caused request-smuggling bugs in
	// parsers where different layers disagree about which value is authoritative.
	// Only trailing whitespace is accepted.
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("request body must contain one JSON value")
		}
		return err
	}
	return nil
}

func decodeOptionalJSON(r *http.Request, dst any) error {
	err := decodeJSON(r, dst)
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}
