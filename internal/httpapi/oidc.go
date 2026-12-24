package httpapi

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/greenlogles/fileyard/internal/audit"
	"github.com/greenlogles/fileyard/internal/oidc"
)

// The sign-in round trip leaves this server entirely, so the three values that
// tie the return leg to the outbound one live in short-lived cookies:
//
//	state     proves the callback belongs to a flow this browser started
//	nonce     proves the ID token was minted for that same flow
//	verifier  the PKCE secret, proving whoever redeems the code also started it
//
// SameSite=Lax rather than Strict on purpose: the callback is a cross-site
// navigation from the provider, and Strict would withhold the cookies exactly
// when they are needed, making every sign-in fail.
const (
	oidcStateCookie    = "fileyard_oidc_state"
	oidcNonceCookie    = "fileyard_oidc_nonce"
	oidcVerifierCookie = "fileyard_oidc_verifier"
	oidcReturnCookie   = "fileyard_oidc_return"
	// oidcLinkCookie marks a flow started from Settings to connect an
	// identity to the signed-in account. It holds that account's ID, and the
	// callback links only if the same account is still signed in.
	oidcLinkCookie = "fileyard_oidc_link"
	// oidcReauthCookie marks a flow started to renew the session's proof of
	// credentials for the admin section, for an account that signs in only
	// through the provider and so has no password to re-enter.
	oidcReauthCookie = "fileyard_oidc_reauth"
	// reauthToSettings follows the account ID in that cookie when the
	// confirmation was asked for by the settings page.
	reauthToSettings = ":settings"
	// oidcFlowTTL bounds an abandoned sign-in.
	oidcFlowTTL = 10 * time.Minute
)

func (s *Server) handleOIDCStart(w http.ResponseWriter, r *http.Request) {
	provider := s.oidc.Provider()
	if !provider.Enabled() {
		writeErr(w, http.StatusNotFound, "single sign-on is not configured")
		return
	}

	if target := canonicalOIDCStart(r, provider.RedirectURL()); target != "" {
		http.Redirect(w, r, target, http.StatusFound)
		return
	}

	state, err1 := oidc.RandomString()
	nonce, err2 := oidc.RandomString()
	verifier, err3 := oidc.RandomString()
	if err := errors.Join(err1, err2, err3); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}

	authURL, err := provider.AuthCodeURL(r.Context(), state, nonce, verifier)
	if err != nil {
		// Nearly always a misconfigured issuer or an unreachable provider, and
		// the operator is the one who can fix it, so it is logged in full.
		s.log.Error("could not start single sign-on", "error", err)
		s.oidcFail(w, r, "Single sign-on is not working. Check the server log.")
		return
	}

	s.setFlowCookie(w, r, oidcStateCookie, state)
	s.setFlowCookie(w, r, oidcNonceCookie, nonce)
	s.setFlowCookie(w, r, oidcVerifierCookie, verifier)
	// Preserve an MCP consent request across an optional SSO round trip. Only
	// this exact internal endpoint is accepted, so the cookie cannot become an
	// open redirect even if someone crafts the login-page query string.
	returnTo := r.URL.Query().Get("return")
	if isOAuthReturn(returnTo) {
		s.setFlowCookie(w, r, oidcReturnCookie, returnTo)
	} else {
		s.takeFlowCookie(w, r, oidcReturnCookie)
	}
	if r.URL.Query().Get("link") == "1" {
		user, _, err := s.browserSession(r)
		if err != nil {
			s.oidcFail(w, r, "Sign in before connecting single sign-on.")
			return
		}
		s.setFlowCookie(w, r, oidcLinkCookie, user.ID)
	} else {
		s.takeFlowCookie(w, r, oidcLinkCookie)
	}
	if r.URL.Query().Get("reauth") == "1" {
		user, _, err := s.browserSession(r)
		if err != nil {
			s.oidcFail(w, r, "Sign in first.")
			return
		}
		// Settings asks for this too, and the browser should come back there.
		value := user.ID
		if r.URL.Query().Get("to") == "settings" {
			value += reauthToSettings
		}
		s.setFlowCookie(w, r, oidcReauthCookie, value)
	} else {
		s.takeFlowCookie(w, r, oidcReauthCookie)
	}
	http.Redirect(w, r, authURL, http.StatusFound)
}

func (s *Server) handleOIDCCallback(w http.ResponseWriter, r *http.Request) {
	provider := s.oidc.Provider()
	if !provider.Enabled() {
		writeErr(w, http.StatusNotFound, "single sign-on is not configured")
		return
	}

	// Consume the flow cookies whatever happens next, so a failed attempt
	// cannot be retried with the same state.
	state := s.takeFlowCookie(w, r, oidcStateCookie)
	nonce := s.takeFlowCookie(w, r, oidcNonceCookie)
	verifier := s.takeFlowCookie(w, r, oidcVerifierCookie)
	returnTo := s.takeFlowCookie(w, r, oidcReturnCookie)
	linkUser := s.takeFlowCookie(w, r, oidcLinkCookie)
	reauthUser := s.takeFlowCookie(w, r, oidcReauthCookie)

	if e := r.URL.Query().Get("error"); e != "" {
		desc := r.URL.Query().Get("error_description")
		s.log.Warn("identity provider refused the sign-in", "error", e, "description", desc)
		s.oidcFail(w, r, "Your identity provider refused the sign-in.")
		return
	}

	// A callback without matching state is either a stale tab or a forged
	// request; neither should proceed.
	if state == "" || r.URL.Query().Get("state") != state {
		s.oidcFail(w, r, "That sign-in link has expired. Please try again.")
		return
	}
	code := r.URL.Query().Get("code")
	if code == "" {
		s.oidcFail(w, r, "The identity provider returned no authorization code.")
		return
	}

	identity, err := provider.Exchange(r.Context(), code, verifier, nonce)
	if err != nil {
		s.log.Warn("single sign-on exchange failed", "error", err)
		s.audit.Record(r.Context(), audit.Entry{
			Action: audit.ActionLoginFailed, IP: s.clientIP(r),
			Detail: "sso: " + err.Error(),
		})
		s.oidcFail(w, r, "Could not complete the sign-in.")
		return
	}

	if linkUser != "" {
		s.finishOIDCLink(w, r, identity, linkUser)
		return
	}
	if reauthUser != "" {
		s.finishOIDCReauth(w, r, identity, reauthUser)
		return
	}

	user, created, err := s.oidcLink.Resolve(r.Context(), identity, provider.AllowsSignup())
	if err != nil {
		s.audit.Record(r.Context(), audit.Entry{
			Action: audit.ActionLoginFailed, IP: s.clientIP(r),
			Detail: "sso: " + identity.Email + ": " + err.Error(),
		})
		switch {
		case errors.Is(err, oidc.ErrNoAccount),
			errors.Is(err, oidc.ErrEmailUnverified),
			errors.Is(err, oidc.ErrAccountDisabled),
			errors.Is(err, oidc.ErrLinkNeedsSignIn):
			s.oidcFail(w, r, err.Error())
		default:
			s.log.Error("could not resolve the single sign-on identity", "error", err)
			s.oidcFail(w, r, "Could not complete the sign-in.")
		}
		return
	}

	if created {
		// Every account needs somewhere to put files, as with an invite.
		if err := s.createPersonalSpace(r.Context(), user); err != nil {
			s.writeServiceErr(w, r, err)
			return
		}
		s.audit.Record(r.Context(), audit.Entry{
			UserID: user.ID, Action: audit.ActionUserCreated,
			Detail: "created by single sign-on: " + user.Email, IP: s.clientIP(r),
		})
	}
	// Only when the provider actually manages admin rights. Without this guard,
	// an install that configures no admin groups would demote its own local
	// admins the first time they signed in through SSO -- "in no admin group"
	// is not the same statement as "should not be an admin".
	if provider.ManagesAdmin() {
		if err := s.oidcLink.SyncAdmin(r.Context(), user, provider.IsAdmin(identity)); err != nil {
			s.log.Warn("could not apply admin rights from the identity provider",
				"user", user.ID, "error", err)
		}
	}

	// Deliberately no second factor here: the identity provider is responsible
	// for how strongly it authenticated this person, and asking again would
	// duplicate a policy that already lives there.
	token, sess, err := s.auth.CreateSession(r.Context(), user.ID, r.UserAgent(), s.clientIP(r))
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	s.setSessionCookie(w, r, token, sess.ExpiresAt)
	s.audit.Record(r.Context(), audit.Entry{
		UserID: user.ID, Action: audit.ActionLoginSuccess, IP: s.clientIP(r),
		Detail: "single sign-on",
	})
	if !isOAuthReturn(returnTo) {
		returnTo = "/"
	}
	http.Redirect(w, r, returnTo, http.StatusFound)
}

// finishOIDCLink completes a connect-from-Settings flow. It creates no
// session: the browser already has one, and it must be the account that
// started the flow, so a flow begun in one account cannot finish in another.
func (s *Server) finishOIDCLink(w http.ResponseWriter, r *http.Request, identity *oidc.Identity, linkUser string) {
	fail := func(msg string) {
		http.Redirect(w, r, "/settings?ssoError="+url.QueryEscape(msg), http.StatusFound)
	}
	user, _, err := s.browserSession(r)
	if err != nil || user.ID != linkUser {
		fail("Sign in again before connecting single sign-on.")
		return
	}
	if err := s.oidcLink.LinkTo(r.Context(), identity, user.ID); err != nil {
		if errors.Is(err, oidc.ErrIdentityTaken) {
			fail(err.Error())
			return
		}
		s.log.Error("could not link the single sign-on identity", "user", user.ID, "error", err)
		fail("Could not connect single sign-on.")
		return
	}
	s.audit.Record(r.Context(), audit.Entry{
		UserID: user.ID, Action: audit.ActionSSOLinked, IP: s.clientIP(r),
		Detail: identity.Email,
	})
	http.Redirect(w, r, "/settings?ssoLinked=1", http.StatusFound)
}

// finishOIDCReauth renews the browser's session after the provider confirms
// the identity already linked to it. Only an existing link counts: this flow
// must never link, or it would be a way to attach a new identity unasked.
func (s *Server) finishOIDCReauth(w http.ResponseWriter, r *http.Request, identity *oidc.Identity, reauthUser string) {
	back := "/admin"
	reauthUser, toSettings := strings.CutSuffix(reauthUser, reauthToSettings)
	if toSettings {
		back = "/settings"
	}
	fail := func(msg string) {
		http.Redirect(w, r, back+"?ssoError="+url.QueryEscape(msg), http.StatusFound)
	}
	user, sess, err := s.browserSession(r)
	if err != nil || user.ID != reauthUser {
		fail("Sign in again to continue.")
		return
	}
	linked, err := s.oidcLink.LinkedUser(r.Context(), identity)
	if err != nil {
		s.log.Error("could not check the single sign-on identity", "user", user.ID, "error", err)
		fail("Could not confirm it is you.")
		return
	}
	if linked != user.ID {
		s.audit.Record(r.Context(), audit.Entry{
			UserID: user.ID, Action: audit.ActionTwoFactorFail, IP: s.clientIP(r),
			Detail: "sso reauthentication with another identity: " + identity.Email,
		})
		fail("That single sign-on account is not the one connected to you.")
		return
	}
	if err := s.auth.MarkReauthenticated(r.Context(), sess.ID); err != nil {
		s.log.Error("could not renew the session", "user", user.ID, "error", err)
		fail("Could not confirm it is you.")
		return
	}
	s.audit.Record(r.Context(), audit.Entry{
		UserID: user.ID, Action: audit.ActionReauthenticated, IP: s.clientIP(r), Detail: "single sign-on",
	})
	http.Redirect(w, r, back, http.StatusFound)
}

// oidcFail returns the browser to the login page carrying a message, since the
// user is mid-navigation and a JSON error body would just be printed raw.
func (s *Server) oidcFail(w http.ResponseWriter, r *http.Request, msg string) {
	http.Redirect(w, r, "/?ssoError="+url.QueryEscape(msg), http.StatusFound)
}

func (s *Server) setFlowCookie(w http.ResponseWriter, r *http.Request, name, value string) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		Expires:  time.Now().Add(oidcFlowTTL),
		HttpOnly: true,
		Secure:   s.secureCookie(r),
		SameSite: http.SameSiteLaxMode,
	})
}

// takeFlowCookie reads a flow cookie and expires it in the same response.
func (s *Server) takeFlowCookie(w http.ResponseWriter, r *http.Request, name string) string {
	var value string
	if c, err := r.Cookie(name); err == nil {
		value = c.Value
	}
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: s.secureCookie(r), SameSite: http.SameSiteLaxMode,
	})
	return value
}

// OIDCRedirectURL is where the provider sends the browser back. Exported so the
// wiring in main can log the exact value an operator must register.
func OIDCRedirectURL(baseURL, configured string) string {
	if configured != "" {
		return configured
	}
	if baseURL == "" {
		return ""
	}
	return strings.TrimRight(baseURL, "/") + oidc.CallbackPath
}

// isOAuthReturn reports whether a post-login return path is one of the two
// authorize pages. Anything else is dropped: an arbitrary return path would
// make the login an open redirect.
func isOAuthReturn(p string) bool {
	return strings.HasPrefix(p, "/oauth/authorize?") || strings.HasPrefix(p, "/oauth/desktop/authorize?")
}

// canonicalOIDCStart returns where to restart a sign-in that began on another
// address than the callback's, or "" to carry on here.
//
// The provider always returns to the registered callback. Cookies set on
// http://192.168.1.10 are not sent to https://files.example.com, so a sign-in
// started on the LAN address would always come back as expired. The hop
// happens once: behind a proxy that rewrites Host the two never look equal.
// Connecting and re-confirming need the session on this address, so those are
// left alone.
func canonicalOIDCStart(r *http.Request, callback string) string {
	q := r.URL.Query()
	if q.Has("hop") || q.Has("link") || q.Has("reauth") {
		return ""
	}
	u, err := url.Parse(callback)
	if err != nil || u.Host == "" || strings.EqualFold(u.Host, r.Host) {
		return ""
	}
	prefix, ok := strings.CutSuffix(u.Path, "/callback")
	if !ok {
		return ""
	}
	u.Path = prefix + "/start"
	next := url.Values{"hop": {"1"}}
	if ret := q.Get("return"); isOAuthReturn(ret) {
		next.Set("return", ret)
	}
	u.RawQuery = next.Encode()
	return u.String()
}
