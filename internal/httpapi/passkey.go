package httpapi

import (
	"encoding/base64"
	"errors"
	"net/http"
	"time"

	"github.com/greenlogles/fileyard/internal/audit"
	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/webauthn"
)

// What a passkey challenge was issued for. A response made for one purpose is
// refused for the others.
const (
	passkeyLogin  = "login"
	passkeyAdd    = "add"
	passkeyReauth = "reauth"
)

// relyingParty is the address passkeys belong to: the configured one, or
// failing that the one this request used. Taking it from the request is safe
// because the browser signs the address it was really on, and a passkey is
// only looked up under the name it was made for.
func (s *Server) relyingParty(r *http.Request) (webauthn.RelyingParty, error) {
	origin := s.cfg.BaseURL
	if origin == "" {
		scheme := "http"
		if requestIsHTTPS(r) {
			scheme = "https"
		}
		origin = scheme + "://" + r.Host
	}
	return webauthn.NewRelyingParty(origin)
}

type passkeySupport struct {
	Available bool `json:"available"`
	// Origin is the only address the browser may use passkeys on, so a page
	// opened on another one can say so instead of failing.
	Origin string `json:"origin,omitempty"`
	RPID   string `json:"rpId,omitempty"`
	Reason string `json:"reason,omitempty"`
}

func (s *Server) passkeySupport(r *http.Request) passkeySupport {
	rp, err := s.relyingParty(r)
	if err != nil {
		reason := webauthn.ErrNeedsDomain
		if errors.Is(err, webauthn.ErrNeedsHTTPS) {
			reason = webauthn.ErrNeedsHTTPS
		}
		return passkeySupport{Reason: reason.Error()}
	}
	return passkeySupport{Available: true, Origin: rp.Origin, RPID: rp.ID}
}

// writeSignedIn answers a completed sign-in, saying whether to offer the
// person a passkey next.
func (s *Server) writeSignedIn(w http.ResponseWriter, r *http.Request, status int, u *auth.User, sess *auth.Session) {
	dto := sessionDTO{User: toUserDTO(u), CSRFToken: sess.CSRFToken}
	if support := s.passkeySupport(r); support.Available && !u.MustChangePassword {
		offer, err := s.auth.ShouldOfferPasskey(r.Context(), u.ID)
		if err != nil {
			// Signing in must not depend on whether to show an offer.
			s.log.Warn("could not decide whether to offer a passkey", "user", u.ID, "error", err)
		}
		if offer {
			dto.OfferPasskey = &support
		}
	}
	writeJSON(w, status, dto)
}

// passkeyResponse is an AuthenticatorAssertionResponse, binary fields in
// base64url.
type passkeyResponse struct {
	CredentialID      string `json:"credentialId"`
	ClientDataJSON    string `json:"clientDataJSON"`
	AuthenticatorData string `json:"authenticatorData"`
	Signature         string `json:"signature"`
}

func decodeB64(fields ...string) ([][]byte, error) {
	out := make([][]byte, len(fields))
	for i, f := range fields {
		b, err := base64.RawURLEncoding.DecodeString(f)
		if err != nil {
			return nil, webauthn.ErrVerification
		}
		out[i] = b
	}
	return out, nil
}

// verifyPasskey checks a signed response end to end and records the use.
// userID is empty for a sign-in; otherwise the passkey must belong to it.
func (s *Server) verifyPasskey(r *http.Request, req passkeyResponse, purpose, userID string) (*auth.Passkey, error) {
	rp, err := s.relyingParty(r)
	if err != nil {
		return nil, err
	}
	raw, err := decodeB64(req.ClientDataJSON, req.AuthenticatorData, req.Signature)
	if err != nil {
		return nil, err
	}
	challenge := webauthn.Challenge(raw[0])
	if !s.challenges.Valid(challenge, purpose, userID) {
		return nil, errPasskeyExpired
	}
	pk, err := s.auth.PasskeyByCredential(r.Context(), req.CredentialID, rp.ID)
	if err != nil {
		return nil, err
	}
	if userID != "" && pk.UserID != userID {
		return nil, auth.ErrPasskeyUnknown
	}
	count, err := rp.Assert(challenge, raw[0], raw[1], raw[2], pk.PublicKey)
	if err != nil {
		return nil, err
	}
	if !s.challenges.Use(challenge) {
		return nil, errPasskeyExpired
	}
	if err := s.auth.UsePasskey(r.Context(), pk.ID, count); err != nil {
		return nil, err
	}
	return pk, nil
}

var errPasskeyExpired = errors.New("that took too long; try again")

func (s *Server) writePasskeyErr(w http.ResponseWriter, r *http.Request, err error, status int) {
	switch {
	case errors.Is(err, auth.ErrPasskeyUnknown):
		// The page uses this to have the browser forget the passkey.
		writeJSON(w, status, map[string]any{
			"error":          "This passkey is not registered here. It may have been removed, or replaced when a password changed.",
			"unknownPasskey": true,
		})
	case errors.Is(err, errPasskeyExpired), errors.Is(err, auth.ErrPasskeyCloned):
		writeErr(w, status, err.Error())
	case errors.Is(err, webauthn.ErrVerification):
		// The reason is for the operator; a genuine browser gets here only
		// when the server's configured address is wrong.
		s.log.Warn("passkey refused", "error", err, "ip", s.clientIP(r))
		writeErr(w, status, "The passkey could not be verified. If this keeps happening, ask your administrator to check the server's address setting.")
	case errors.Is(err, webauthn.ErrNeedsHTTPS), errors.Is(err, webauthn.ErrNeedsDomain):
		writeErr(w, http.StatusPreconditionFailed, err.Error())
	case errors.Is(err, auth.ErrPasskeyExists), errors.Is(err, auth.ErrTooManyPasskeys):
		writeErr(w, http.StatusConflict, err.Error())
	default:
		s.writeServiceErr(w, r, err)
	}
}

func (s *Server) handlePasskeyLoginBegin(w http.ResponseWriter, r *http.Request) {
	rp, err := s.relyingParty(r)
	if err != nil {
		s.writePasskeyErr(w, r, err, http.StatusUnauthorized)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"challenge": s.challenges.Issue(passkeyLogin, ""), "rpId": rp.ID,
	})
}

// handlePasskeyLogin signs in with a passkey alone. There is no second-factor
// step: the device already asked for a PIN or a biometric, which Assert
// insists on. There is no attempt budget either, because there is nothing to
// guess.
func (s *Server) handlePasskeyLogin(w http.ResponseWriter, r *http.Request) {
	var req passkeyResponse
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	pk, err := s.verifyPasskey(r, req, passkeyLogin, "")
	if err != nil {
		s.audit.Record(r.Context(), audit.Entry{
			Action: audit.ActionLoginFailed, IP: s.clientIP(r), Detail: "passkey: " + err.Error(),
		})
		s.writePasskeyErr(w, r, err, http.StatusUnauthorized)
		return
	}
	user, err := s.auth.GetUser(r.Context(), pk.UserID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	if user.Disabled || user.EmailVerifyPending {
		writeErr(w, http.StatusForbidden, "this account is disabled")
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
		UserID: user.ID, Action: audit.ActionLoginSuccess, IP: s.clientIP(r), Detail: "passkey: " + pk.Name,
	})
	s.writeSignedIn(w, r, http.StatusOK, user, sess)
}

func (s *Server) handleListPasskeys(w http.ResponseWriter, r *http.Request) {
	list, err := s.auth.ListPasskeys(r.Context(), userFrom(r.Context()).ID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"support": s.passkeySupport(r), "passkeys": list})
}

// passkeyIDs lists the credential IDs a user has at this address.
func (s *Server) passkeyIDs(r *http.Request, userID, rpID string) ([]string, error) {
	list, err := s.auth.ListPasskeys(r.Context(), userID)
	if err != nil {
		return nil, err
	}
	ids := []string{}
	for _, p := range list {
		if p.RPID == rpID {
			ids = append(ids, p.CredentialID)
		}
	}
	return ids, nil
}

func (s *Server) handlePasskeyAddBegin(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	rp, err := s.relyingParty(r)
	if err != nil {
		s.writePasskeyErr(w, r, err, http.StatusBadRequest)
		return
	}
	existing, err := s.passkeyIDs(r, u.ID, rp.ID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"challenge":  s.challenges.Issue(passkeyAdd, u.ID),
		"rpId":       rp.ID,
		"userHandle": base64.RawURLEncoding.EncodeToString([]byte(u.ID)),
		"algorithms": webauthn.Algorithms,
		// So a device that already holds one says so instead of making another.
		"exclude": existing,
	})
}

func (s *Server) handlePasskeyAdd(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	var req struct {
		Name              string `json:"name"`
		ClientDataJSON    string `json:"clientDataJSON"`
		AuthenticatorData string `json:"authenticatorData"`
		PublicKey         string `json:"publicKey"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	pk, err := func() (*auth.Passkey, error) {
		rp, err := s.relyingParty(r)
		if err != nil {
			return nil, err
		}
		raw, err := decodeB64(req.ClientDataJSON, req.AuthenticatorData, req.PublicKey)
		if err != nil {
			return nil, err
		}
		challenge := webauthn.Challenge(raw[0])
		if !s.challenges.Valid(challenge, passkeyAdd, u.ID) {
			return nil, errPasskeyExpired
		}
		cred, err := rp.Register(challenge, raw[0], raw[1], raw[2])
		if err != nil {
			return nil, err
		}
		if !s.challenges.Use(challenge) {
			return nil, errPasskeyExpired
		}
		return s.auth.AddPasskey(r.Context(), auth.Passkey{
			UserID: u.ID, Name: req.Name, RPID: rp.ID, PublicKey: cred.PublicKey,
			CredentialID: base64.RawURLEncoding.EncodeToString(cred.ID),
		}, cred.SignCount)
	}()
	if err != nil {
		s.writePasskeyErr(w, r, err, http.StatusBadRequest)
		return
	}
	s.audit.Record(r.Context(), audit.Entry{
		UserID: u.ID, Action: audit.ActionPasskeyAdded, IP: s.clientIP(r), Detail: pk.Name,
	})
	writeJSON(w, http.StatusCreated, pk)
}

func (s *Server) handlePasskeyRemove(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	id := r.PathValue("passkeyId")
	if err := s.auth.RemovePasskey(r.Context(), u.ID, id); err != nil {
		if errors.Is(err, auth.ErrPasskeyUnknown) {
			writeErr(w, http.StatusNotFound, "not found")
			return
		}
		s.writeServiceErr(w, r, err)
		return
	}
	s.audit.Record(r.Context(), audit.Entry{
		UserID: u.ID, Action: audit.ActionPasskeyRemoved, IP: s.clientIP(r), Detail: id,
	})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handlePasskeyDecline(w http.ResponseWriter, r *http.Request) {
	if err := s.auth.DeclinePasskeyOffer(r.Context(), userFrom(r.Context()).ID); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handlePasskeyReauthBegin(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	rp, err := s.relyingParty(r)
	if err != nil {
		s.writePasskeyErr(w, r, err, http.StatusForbidden)
		return
	}
	ids, err := s.passkeyIDs(r, u.ID, rp.ID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"challenge": s.challenges.Issue(passkeyReauth, u.ID), "rpId": rp.ID, "allow": ids,
	})
}

// handlePasskeyReauth is handleReauth with a passkey in place of the password
// and code.
func (s *Server) handlePasskeyReauth(w http.ResponseWriter, r *http.Request) {
	u, sess := userFrom(r.Context()), sessionFrom(r.Context())
	if sess == nil {
		writeErr(w, http.StatusBadRequest, "no current session")
		return
	}
	var req passkeyResponse
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	pk, err := s.verifyPasskey(r, req, passkeyReauth, u.ID)
	if err != nil {
		s.audit.Record(r.Context(), audit.Entry{
			UserID: u.ID, Action: audit.ActionTwoFactorFail, IP: s.clientIP(r), Detail: "confirmation: passkey: " + err.Error(),
		})
		s.writePasskeyErr(w, r, err, http.StatusForbidden)
		return
	}
	if err := s.auth.MarkReauthenticated(r.Context(), sess.ID); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	s.audit.Record(r.Context(), audit.Entry{
		UserID: u.ID, Action: audit.ActionReauthenticated, IP: s.clientIP(r), Detail: "passkey: " + pk.Name,
	})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// requireRecent refuses a change unless this session proved its credentials
// within AdminReauthWindow. For changes that outlive the session: a passkey
// added with a borrowed cookie would keep working after the cookie is gone.
func (s *Server) requireRecent(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if sess := sessionFrom(r.Context()); sess == nil || !sess.RecentlyAuthenticated(time.Now()) {
			writeJSON(w, http.StatusForbidden, map[string]any{
				"error": "confirm it is you to continue", "reauthRequired": true,
			})
			return
		}
		next(w, r)
	}
}
