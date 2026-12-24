package httpapi

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/greenlogles/fileyard/internal/audit"
	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/config"
	"github.com/greenlogles/fileyard/internal/dav"
	"github.com/greenlogles/fileyard/internal/notify"
	"github.com/greenlogles/fileyard/internal/space"
	"github.com/greenlogles/fileyard/internal/twofa"
)

type userDTO struct {
	ID          string `json:"id"`
	Email       string `json:"email"`
	DisplayName string `json:"displayName"`
	IsAdmin     bool   `json:"isAdmin"`
	Disabled    bool   `json:"disabled,omitempty"`
	// MustChangePassword tells the UI to show the replace-your-password screen;
	// requireSession enforces it regardless of what the UI does.
	MustChangePassword bool `json:"mustChangePassword,omitempty"`
	// EmailUnverified marks an account still waiting on its confirmation link,
	// so the admin list can say why it cannot sign in.
	EmailUnverified bool `json:"emailUnverified,omitempty"`
}

func toUserDTO(u *auth.User) userDTO {
	return userDTO{
		ID: u.ID, Email: u.Email, DisplayName: u.DisplayName,
		IsAdmin: u.IsAdmin, Disabled: u.Disabled,
		MustChangePassword: u.MustChangePassword,
		EmailUnverified:    u.EmailVerifyPending,
	}
}

type sessionDTO struct {
	User      userDTO `json:"user"`
	CSRFToken string  `json:"csrfToken"`
	// OfferPasskey asks the UI to suggest a passkey. Only a sign-in sets it.
	OfferPasskey *passkeySupport `json:"offerPasskey,omitempty"`
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}

	user, err := s.auth.AuthenticateFrom(r.Context(), req.Email, req.Password, s.clientIP(r), deviceToken(r))
	if err != nil {
		action := audit.ActionLoginFailed
		if errors.Is(err, auth.ErrRateLimited) {
			action = audit.ActionLoginBlocked
		}
		s.audit.Record(r.Context(), audit.Entry{
			Action: action, IP: s.clientIP(r), Detail: req.Email,
		})

		switch {
		case errors.Is(err, auth.ErrEmailUnverified):
			s.resendVerification(w, r, req.Email)
		case errors.Is(err, auth.ErrAccountLocked):
			// Point at the way out. A browser this account has signed in from
			// before is not held by this lock, and a completed reset lifts it.
			msg := "This account is temporarily locked after too many failed sign-ins. " +
				"Try again later, or sign in from a device you have used before."
			if s.mailLinksUsable() {
				msg += " Resetting your password unlocks it now."
			}
			writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": msg, "accountLocked": true})
		case errors.Is(err, auth.ErrRateLimited):
			writeErr(w, http.StatusTooManyRequests, err.Error())
		case errors.Is(err, auth.ErrAccountDisabled):
			writeErr(w, http.StatusForbidden, "this account is disabled")
		case errors.Is(err, auth.ErrBadCredentials):
			// One message for both unknown-email and wrong-password, so the
			// response does not confirm which accounts exist.
			writeErr(w, http.StatusUnauthorized, "incorrect email or password")
		default:
			s.writeServiceErr(w, r, err)
		}
		return
	}

	// The password was right. If a second factor is enrolled, stop here and
	// hand back a challenge rather than a session -- no cookie is set, so a
	// half-finished login grants nothing.
	method, required, err := s.twofa.Required(r.Context(), user.ID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	if required {
		ch, err := s.twofa.StartChallenge(r.Context(), user.ID, user.Email, method)
		if err != nil {
			if errors.Is(err, twofa.ErrTooManyAttempts) {
				writeErr(w, http.StatusTooManyRequests, err.Error())
				return
			}
			s.writeServiceErr(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"twoFactorRequired": true,
			"challenge":         ch.Token,
			"method":            ch.Method,
			"sentTo":            ch.SentTo,
		})
		return
	}

	token, sess, err := s.auth.CreateSession(r.Context(), user.ID, r.UserAgent(), s.clientIP(r))
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	s.setSessionCookie(w, r, token, sess.ExpiresAt)
	s.trustDevice(w, r, user.ID)
	s.audit.Record(r.Context(), audit.Entry{
		UserID: user.ID, Action: audit.ActionLoginSuccess, IP: s.clientIP(r),
	})
	s.writeSignedIn(w, r, http.StatusOK, user, sess)
}

// deviceCookie marks a browser that has completed a sign-in, giving it a
// failed-password budget of its own (see auth.AuthenticateFrom). It is not a
// credential: on its own it authenticates nothing.
const deviceCookie = "fileyard_device"

func deviceToken(r *http.Request) string {
	if c, err := r.Cookie(deviceCookie); err == nil {
		return c.Value
	}
	return ""
}

// trustDevice records this browser after a complete sign-in. Best effort: a
// failure costs the person only the separate budget, never the sign-in.
func (s *Server) trustDevice(w http.ResponseWriter, r *http.Request, userID string) {
	token, expires, err := s.auth.TrustDevice(r.Context(), userID, deviceToken(r))
	if err != nil {
		s.log.Warn("could not record trusted device", "user", userID, "error", err)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:  deviceCookie,
		Value: token,
		// Only the sign-in endpoints read it, so no other request carries it.
		Path:     "/api/auth/",
		Expires:  expires,
		MaxAge:   int(time.Until(expires).Seconds()),
		HttpOnly: true,
		Secure:   s.secureCookie(r),
		SameSite: http.SameSiteStrictMode,
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil && c.Value != "" {
		if u, sess, err := s.auth.ValidateSession(r.Context(), c.Value); err == nil {
			// A live session is ended only with its CSRF token, or any site
			// can sign the visitor out. A dead one is merely cleared below.
			if r.Header.Get(csrfHeader) != sess.CSRFToken {
				writeErr(w, http.StatusForbidden, "invalid CSRF token")
				return
			}
			s.audit.Record(r.Context(), audit.Entry{UserID: u.ID, Action: audit.ActionLogout, IP: s.clientIP(r)})
		}
		s.auth.DeleteSession(r.Context(), c.Value)
	}
	s.clearSessionCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	// A token-authenticated caller has no session and no CSRF secret; it does
	// not need one, because it is exempt from the check that consumes it.
	dto := sessionDTO{User: toUserDTO(u)}
	if sess := sessionFrom(r.Context()); sess != nil {
		dto.CSRFToken = sess.CSRFToken
	}
	writeJSON(w, http.StatusOK, dto)
}

// handleMeQuota reports the signed-in user's own cap and current usage, so the
// settings page (and any client that wants to) can show "X of Y used" without
// needing admin rights to ask about someone else's account.
func (s *Server) handleMeQuota(w http.ResponseWriter, r *http.Request) {
	if s.quota == nil {
		writeErr(w, http.StatusNotFound, "quotas are not available")
		return
	}
	u := userFrom(r.Context())
	usage, err := s.quota.Breakdown(r.Context(), u.ID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	var free, total int64
	if s.selfcheck != nil {
		// Capacity is supplementary. Quota information remains useful on a
		// platform or backend where filesystem capacity cannot be measured.
		free, total, _ = s.selfcheck.Capacity()
	}
	writeJSON(w, http.StatusOK, map[string]int64{
		"quotaBytes":   u.QuotaBytes,
		"usageBytes":   usage.Total(),
		"liveBytes":    usage.LiveBytes,
		"trashBytes":   usage.TrashBytes,
		"versionBytes": usage.VersionBytes,
		"freeBytes":    free,
		"totalBytes":   total,
	})
}

func (s *Server) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	var req struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}

	// Re-verify the current password: a session hijacked through a borrowed
	// laptop must not be enough to lock the owner out of their own account.
	if _, err := s.auth.Authenticate(r.Context(), u.Email, req.Current, s.clientIP(r)); err != nil {
		writeErr(w, http.StatusForbidden, "current password is incorrect")
		return
	}
	if err := s.auth.ChangePassword(r.Context(), u.ID, req.New); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}

	// Every other session for this user dies, which is the point of changing a
	// password after a suspected compromise. App tokens and passkeys go with
	// them: a compromise that justifies a new password justifies retiring
	// every device credential too.
	s.auth.DeleteUserSessions(r.Context(), u.ID)
	if err := s.auth.RevokeCredentials(r.Context(), u.ID); err != nil {
		s.log.Warn("could not revoke app tokens and passkeys after password change", "user", u.ID, "error", err)
	}
	if s.mcpAuth != nil {
		if err := s.mcpAuth.RevokeAllForUser(r.Context(), u.ID); err != nil {
			s.log.Warn("could not revoke MCP connections after password change", "user", u.ID, "error", err)
		}
	}
	s.audit.Record(r.Context(), audit.Entry{
		UserID: u.ID, Action: audit.ActionPasswordChange, IP: s.clientIP(r),
	})
	s.clearSessionCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleSetupStatus reports whether the install still needs its first admin, so
// the UI can show a setup screen instead of a login form.
func (s *Server) handleSetupStatus(w http.ResponseWriter, r *http.Request) {
	n, err := s.auth.CountUsers(r.Context())
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	sso := map[string]any{"enabled": false}
	if p := s.oidc.Provider(); p.Enabled() {
		sso = map[string]any{"enabled": true, "name": p.Name()}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"needsSetup":       n == 0,
		"setupEnabled":     s.cfg.SetupToken != "",
		"appName":          config.AppName,
		"originHint":       s.originHint(r),
		"configuredOrigin": s.cfg.BaseURL,
		"sso":              sso,
		"passkeys":         s.passkeySupport(r),
		// Tells the Android app that MobileRedirect is accepted here, so
		// against an older server it can offer the password form instead of
		// opening a browser on an error.
		"mobileBrowserSignIn": true,
		"mailEnabled":         s.notify.MailEnabled(),
	})
}

// handleSetup creates the first admin. It is only available while the user
// table is empty; afterwards it is closed permanently, so it cannot be used to
// mint a second admin on a running install.
func (s *Server) handleSetup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email       string `json:"email"`
		Password    string `json:"password"`
		DisplayName string `json:"displayName"`
		SetupToken  string `json:"setupToken"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if s.cfg.SetupToken == "" {
		writeErr(w, http.StatusForbidden, "browser setup is disabled; configure bootstrap admin credentials or FILEYARD_SETUP_TOKEN")
		return
	}
	want := sha256.Sum256([]byte(s.cfg.SetupToken))
	got := sha256.Sum256([]byte(req.SetupToken))
	if subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
		writeErr(w, http.StatusForbidden, "invalid setup token")
		return
	}

	// Serialize the check and create. FileYard is a single server process; this
	// closes the only race in which two simultaneous first-run requests both
	// observed an empty user table.
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	n, err := s.auth.CountUsers(r.Context())
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	if n > 0 {
		writeErr(w, http.StatusForbidden, "setup has already been completed")
		return
	}

	user, err := s.auth.CreateUser(r.Context(), req.Email, req.Password, req.DisplayName, true)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	if err := s.createPersonalSpace(r.Context(), user); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}

	token, sess, err := s.auth.CreateSession(r.Context(), user.ID, r.UserAgent(), s.clientIP(r))
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	s.setSessionCookie(w, r, token, sess.ExpiresAt)
	s.writeSignedIn(w, r, http.StatusCreated, user, sess)
}

func (s *Server) handleLookupInvite(w http.ResponseWriter, r *http.Request) {
	inv, err := s.auth.LookupInvite(r.Context(), r.PathValue("token"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "this invite is invalid, expired, or already used")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"email":     inv.Email,
		"isAdmin":   inv.IsAdmin,
		"expiresAt": inv.ExpiresAt,
	})
}

func (s *Server) handleAcceptInvite(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email       string `json:"email"`
		Password    string `json:"password"`
		DisplayName string `json:"displayName"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}

	// Read the invite before consuming it so the sender is known afterwards.
	inv, invErr := s.auth.LookupInvite(r.Context(), r.PathValue("token"))

	// With working email, an open invite's account starts pending until the
	// typed address is proved. Without email there is no way to prove it, and
	// the pending-share restriction in TakePendingShares is the safeguard.
	var (
		user        *auth.User
		verifyToken string
		err         error
	)
	if s.mailLinksUsable() {
		user, verifyToken, err = s.auth.AcceptInviteUnverified(r.Context(), r.PathValue("token"),
			req.Email, req.Password, req.DisplayName)
	} else {
		user, err = s.auth.AcceptInvite(r.Context(), r.PathValue("token"),
			req.Email, req.Password, req.DisplayName)
	}
	if err != nil {
		if errors.Is(err, auth.ErrInviteInvalid) {
			writeErr(w, http.StatusNotFound, "this invite is invalid, expired, or already used")
			return
		}
		s.writeServiceErr(w, r, err)
		return
	}
	s.audit.Record(r.Context(), audit.Entry{
		UserID: user.ID, Action: audit.ActionInviteAccepted, Detail: user.Email, IP: s.clientIP(r),
	})

	if verifyToken != "" {
		emailed := s.sendVerification(r, user.Email, verifyToken)
		// 202: the account exists but is not usable yet. No session, no
		// personal space, no shares -- all of that waits for the link.
		writeJSON(w, http.StatusAccepted, map[string]any{
			"verificationRequired": true,
			"email":                user.Email,
			"emailed":              emailed,
		})
		return
	}

	// A personal space, unless the operator turned them off.
	if err := s.createPersonalSpace(r.Context(), user); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}

	if invErr == nil {
		s.applyPendingShares(r.Context(), inv.ID, user, false)
		if sender, err := s.auth.GetUser(r.Context(), inv.CreatedBy); err == nil {
			s.notify.Notify(r.Context(), notify.Event{
				UserID: sender.ID, Kind: notify.KindInviteAccepted,
				ActorID: user.ID, ActorName: displayNameOnly(user),
				Detail: user.Email, Email: sender.Email,
			})
		}
	}

	token, sess, err := s.auth.CreateSession(r.Context(), user.ID, r.UserAgent(), s.clientIP(r))
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	s.setSessionCookie(w, r, token, sess.ExpiresAt)
	s.writeSignedIn(w, r, http.StatusCreated, user, sess)
}

// mailLinksUsable reports whether the server can email a link that is safe to
// follow: mail configured, and an origin that does not come from the request.
func (s *Server) mailLinksUsable() bool {
	return s.notify.MailEnabled() && s.cfg.BaseURL != ""
}

// sendVerification mails a confirmation link and reports whether it went out.
func (s *Server) sendVerification(r *http.Request, to, token string) bool {
	url := s.siteURL(r, "/verify-email/"+token)
	if err := s.notify.SendEmailVerification(r.Context(), to, url, time.Now().Add(auth.VerifyTTL)); err != nil {
		s.log.Warn("could not send verification email", "to", to, "error", err)
		return false
	}
	return true
}

// resendVerification answers a correct password on an unconfirmed account. The
// person proved the password, so telling them the account is waiting on their
// address reveals nothing they did not already know.
func (s *Server) resendVerification(w http.ResponseWriter, r *http.Request, email string) {
	msg := "Confirm your email address first, using the link we sent you."
	if s.mailLinksUsable() {
		u, token, err := s.auth.ResendVerification(r.Context(), email)
		switch {
		case err == nil:
			if s.sendVerification(r, u.Email, token) {
				msg = "Confirm your email address first. We sent a new link to " + u.Email + "."
			}
		case errors.Is(err, auth.ErrVerifyThrottled):
		default:
			s.log.Warn("could not reissue email verification", "error", err)
		}
	}
	writeJSON(w, http.StatusForbidden, map[string]any{"error": msg, "verificationRequired": true})
}

// handleVerifyEmail follows an emailed confirmation link: activate the
// account, give it what an invite acceptance normally gives, and sign it in.
func (s *Server) handleVerifyEmail(w http.ResponseWriter, r *http.Request) {
	// This signs the caller in, so the route is wrapped in sameOriginJSON
	// against login CSRF with an attacker's token.
	var req struct{}
	if err := decodeOptionalJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	user, inviteID, err := s.auth.VerifyEmail(r.Context(), r.PathValue("token"))
	if errors.Is(err, auth.ErrVerifyInvalid) {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	if err := s.createPersonalSpace(r.Context(), user); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	// Proven now, so shares waiting for this address on other invites apply
	// as they would for an invite addressed to it.
	s.applyPendingShares(r.Context(), inviteID, user, true)

	token, sess, err := s.auth.CreateSession(r.Context(), user.ID, r.UserAgent(), s.clientIP(r))
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	s.setSessionCookie(w, r, token, sess.ExpiresAt)
	s.writeSignedIn(w, r, http.StatusOK, user, sess)
}

func displayNameOnly(u *auth.User) string {
	if u.DisplayName != "" {
		return u.DisplayName
	}
	return u.Email
}

// personName is how to refer to a user in a sentence. displayNameFor is for
// naming their space and is not interchangeable with it.
func personName(u *auth.User) string {
	if u.DisplayName != "" {
		return u.DisplayName
	}
	return u.Email
}

func displayNameFor(u *auth.User) string {
	if u.DisplayName != "" {
		return u.DisplayName + "'s Files"
	}
	return "My Files"
}

// createPersonalSpace gives an account its home space. The label stays
// "<Name>'s Files", but the directory is just the name: "alexander", not
// "alexander-s-files". It is a preference, not a demand, so a second Alexander
// gets a suffix instead of a failed signup.
//
// With --personal-spaces=false it creates nothing: the account starts with
// whatever spaces it is given, which the UI handles as "create a space".
func (s *Server) createPersonalSpace(ctx context.Context, u *auth.User) error {
	if !s.cfg.PersonalSpaces {
		return nil
	}
	_, err := s.spaces.CreateWith(ctx, displayNameFor(u), u.ID, true, space.CreateOptions{Slug: u.DisplayName})
	return err
}

// ---------------------------------------------------------------- app tokens

// handleListSessions answers with the caller's own address alongside each
// session, so a user can compare "where I am now" with where a session was last
// used. Tokens get a 401-equivalent empty current: they have no session.
func (s *Server) handleListSessions(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	cur := ""
	if sess := sessionFrom(r.Context()); sess != nil {
		cur = sess.ID
	}
	list, err := s.auth.ListSessions(r.Context(), u.ID, cur)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"current_ip": s.clientIP(r), "sessions": list})
}

func (s *Server) handleRevokeSession(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	id := r.PathValue("sessionId")
	if err := s.auth.RevokeSession(r.Context(), u.ID, id); err != nil {
		if errors.Is(err, auth.ErrSessionInvalid) {
			writeErr(w, http.StatusNotFound, "not found")
			return
		}
		s.writeServiceErr(w, r, err)
		return
	}
	s.audit.Record(r.Context(), audit.Entry{
		UserID: u.ID, Action: audit.ActionSessionRevoked, Detail: id, IP: s.clientIP(r),
	})
	w.WriteHeader(http.StatusNoContent)
}

// handleRevokeOtherSessions signs out every browser but the caller's. Only a
// session can ask: tokens never reach /api/me/*, and "other than this one"
// means nothing without a current session.
func (s *Server) handleRevokeOtherSessions(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	sess := sessionFrom(r.Context())
	if sess == nil {
		writeErr(w, http.StatusBadRequest, "no current session")
		return
	}
	n, err := s.auth.RevokeOtherSessions(r.Context(), u.ID, sess.ID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	s.audit.Record(r.Context(), audit.Entry{
		UserID: u.ID, Action: audit.ActionSessionRevoked, Detail: "all other sessions", IP: s.clientIP(r),
	})
	writeJSON(w, http.StatusOK, map[string]int64{"revoked": n})
}

func (s *Server) handleListAppTokens(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	tokens, err := s.auth.ListAppTokens(r.Context(), u.ID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": tokens})
}

func (s *Server) handleCreateAppToken(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	var req struct {
		Name   string   `json:"name"`
		Days   int      `json:"days"` // 0 means it does not expire
		Scopes []string `json:"scopes"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}

	var ttl time.Duration
	if req.Days > 0 {
		ttl = time.Duration(req.Days) * 24 * time.Hour
	}

	scopes := req.Scopes
	if len(scopes) == 0 {
		scopes = auth.ClientTokenScopes
	}
	t, err := s.auth.CreateAppTokenScoped(r.Context(), u.ID, req.Name, ttl, scopes)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	s.audit.Record(r.Context(), audit.Entry{
		UserID: u.ID, Action: audit.ActionTokenCreated,
		Detail: t.Name + " (" + strings.Join(t.Scopes, " ") + ")", IP: s.clientIP(r),
	})

	// Returned once, in plaintext, here and nowhere else.
	writeJSON(w, http.StatusCreated, map[string]any{
		"token":    t,
		"username": u.Email,
		"davURL":   s.davURL(r),
		"note":     "Copy this token now. It is stored hashed and cannot be shown again.",
	})
}

func (s *Server) handleRevokeAppToken(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	if err := s.auth.RevokeAppToken(r.Context(), u.ID, r.PathValue("tokenId")); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	s.audit.Record(r.Context(), audit.Entry{
		UserID: u.ID, Action: audit.ActionTokenRevoked, Detail: r.PathValue("tokenId"), IP: s.clientIP(r),
	})
	w.WriteHeader(http.StatusNoContent)
}

// davURL is what the user types into Finder or rclone.
func (s *Server) davURL(r *http.Request) string {
	base := s.cfg.BaseURL
	if base == "" {
		scheme := "http"
		if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
			scheme = "https"
		}
		base = scheme + "://" + r.Host
	}
	return base + dav.Prefix + "/"
}

// originHint reports whether this request arrived on an origin other than the
// configured base URL, and is empty when everything lines up.
//
// The mismatch matters beyond cosmetics. Invite and share links are built from
// the base URL, so an admin working at http://192.168.1.10:8080 while the
// server is configured as https://files.example.com hands out links pointing at
// the other origin -- and if BaseURL is unset, links are built from whatever
// Host this request carried, which is how an invite ends up containing a LAN IP
// that nobody outside the house can open.
func (s *Server) originHint(r *http.Request) string {
	scheme := "http"
	if requestIsHTTPS(r) {
		scheme = "https"
	}
	here := scheme + "://" + r.Host

	if s.cfg.BaseURL == "" {
		// Nothing configured. Only worth mentioning when the address looks like
		// one that will not work from elsewhere; on a hostname it is a
		// reasonable single-origin install and a warning would be noise.
		if isLocalOrigin(r.Host) {
			return "This server has no configured address, so invite and share links are " +
				"built from whatever address you used (" + here + "). Set FILEYARD_BASE_URL " +
				"if those links need to work from another machine."
		}
		return ""
	}

	if strings.EqualFold(strings.TrimRight(s.cfg.BaseURL, "/"), here) {
		return ""
	}
	return "You are using " + here + ", but this server is configured as " +
		strings.TrimRight(s.cfg.BaseURL, "/") + ". Invite and share links will point there, " +
		"not here."
}

// isLocalOrigin reports whether a host is an address that only works from
// certain networks: a bare IP, or localhost.
func isLocalOrigin(host string) bool {
	h := host
	if i := strings.LastIndex(h, ":"); i > -1 && !strings.Contains(h[i:], "]") {
		h = h[:i]
	}
	h = strings.Trim(h, "[]")
	if h == "localhost" || strings.HasSuffix(h, ".local") {
		return true
	}
	return net.ParseIP(h) != nil
}
