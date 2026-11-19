package httpapi

import (
	"errors"
	"net/http"

	"github.com/greenlogles/fileyard/internal/audit"
	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/twofa"
)

// handleLoginTwoFactor completes a sign-in that stopped at the second factor.
//
// The challenge token is the only thing carried between the two steps, and it
// lives server-side: the client cannot claim to have passed the password.
func (s *Server) handleLoginTwoFactor(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Challenge string `json:"challenge"`
		Code      string `json:"code"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}

	userID, err := s.twofa.VerifyChallenge(r.Context(), req.Challenge, req.Code)
	if err != nil {
		s.audit.Record(r.Context(), audit.Entry{
			Action: audit.ActionTwoFactorFail, IP: s.clientIP(r),
			Detail: err.Error(),
		})
		switch {
		case errors.Is(err, twofa.ErrTooManyAttempts):
			writeErr(w, http.StatusTooManyRequests, err.Error())
		case errors.Is(err, twofa.ErrChallengeExpired):
			writeErr(w, http.StatusUnauthorized, err.Error())
		case errors.Is(err, twofa.ErrCodeReused):
			writeErr(w, http.StatusUnauthorized, err.Error())
		case errors.Is(err, twofa.ErrBadCode):
			writeErr(w, http.StatusUnauthorized, "that code is not correct")
		default:
			s.writeServiceErr(w, r, err)
		}
		return
	}

	user, err := s.auth.GetUser(r.Context(), userID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	// Re-check here rather than trusting the state at password time: an admin
	// may have disabled the account during the seconds between the two steps.
	if user.Disabled {
		writeErr(w, http.StatusForbidden, "this account is disabled")
		return
	}

	token, sess, err := s.auth.CreateSession(r.Context(), user.ID, r.UserAgent(), s.clientIP(r))
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	s.setSessionCookie(w, r, token, sess.ExpiresAt)
	// Recognised only once the whole sign-in succeeded, second factor included.
	s.trustDevice(w, r, user.ID)
	s.audit.Record(r.Context(), audit.Entry{
		UserID: user.ID, Action: audit.ActionTwoFactorPass, IP: s.clientIP(r),
	})
	writeJSON(w, http.StatusOK, sessionDTO{User: toUserDTO(user), CSRFToken: sess.CSRFToken})
}

func (s *Server) handleTwoFAStatus(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	st, err := s.twofa.Status(r.Context(), u.ID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleTwoFABegin(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	var req struct {
		Method   string `json:"method"`
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}

	// Re-authenticate before touching the second factor. A borrowed unlocked
	// laptop must not be enough to attach an attacker's authenticator app.
	if _, err := s.auth.Authenticate(r.Context(), u.Email, req.Password, s.clientIP(r)); err != nil {
		writeErr(w, http.StatusForbidden, "your password is incorrect")
		return
	}

	enr, err := s.twofa.BeginEnrollment(r.Context(), u.ID, u.Email, twofa.Method(req.Method))
	if err != nil {
		switch {
		case errors.Is(err, twofa.ErrEmailUnavailable):
			writeErr(w, http.StatusPreconditionFailed, err.Error())
		case errors.Is(err, twofa.ErrAlreadyEnrolled):
			writeErr(w, http.StatusConflict, err.Error())
		case errors.Is(err, twofa.ErrUnknownMethod):
			writeErr(w, http.StatusBadRequest, err.Error())
		default:
			s.writeServiceErr(w, r, err)
		}
		return
	}
	writeJSON(w, http.StatusOK, enr)
}

func (s *Server) handleTwoFAConfirm(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	var req struct {
		Code string `json:"code"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}

	codes, err := s.twofa.ConfirmEnrollment(r.Context(), u.ID, req.Code)
	if err != nil {
		switch {
		case errors.Is(err, twofa.ErrBadCode):
			writeErr(w, http.StatusBadRequest, "that code is not correct")
		case errors.Is(err, twofa.ErrNotEnrolled):
			writeErr(w, http.StatusBadRequest, "start setup first")
		default:
			s.writeServiceErr(w, r, err)
		}
		return
	}

	s.audit.Record(r.Context(), audit.Entry{
		UserID: u.ID, Action: audit.ActionTwoFactorOn, IP: s.clientIP(r),
	})
	// Recovery codes are returned exactly once, here, and stored hashed.
	writeJSON(w, http.StatusOK, map[string]any{
		"recoveryCodes": codes,
		"note":          "Save these now. Each works once, and they are the only way in if you lose your device.",
	})
}

// handleTwoFAConfirmation starts a second-factor check for a signed-in user,
// emailing a code when that is the enrolled method. The returned challenge
// goes back with the code to whatever needs confirming.
func (s *Server) handleTwoFAConfirmation(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	ch, err := s.twofa.StartConfirmation(r.Context(), u.ID, u.Email)
	switch {
	case errors.Is(err, twofa.ErrNotEnrolled):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, twofa.ErrTooManyAttempts):
		writeErr(w, http.StatusTooManyRequests, err.Error())
	case errors.Is(err, twofa.ErrEmailUnavailable):
		writeErr(w, http.StatusPreconditionFailed, err.Error())
	case err != nil:
		s.writeServiceErr(w, r, err)
	default:
		writeJSON(w, http.StatusOK, map[string]any{
			"challenge": ch.Token, "method": ch.Method, "sentTo": ch.SentTo,
		})
	}
}

// stepUp is the proof asked for before a change a hijacked session must not
// be able to make on its own: the password, and a current second-factor code
// (or a recovery code) when one is enrolled. It writes the refusal itself.
func (s *Server) stepUp(w http.ResponseWriter, r *http.Request, u *auth.User, password, challenge, code string) bool {
	if _, err := s.auth.Authenticate(r.Context(), u.Email, password, s.clientIP(r)); err != nil {
		writeErr(w, http.StatusForbidden, "your password is incorrect")
		return false
	}
	_, required, err := s.twofa.Required(r.Context(), u.ID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return false
	}
	if !required {
		return true
	}
	if challenge == "" || code == "" {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error": "enter a code from your second factor", "twoFactorRequired": true,
		})
		return false
	}
	userID, err := s.twofa.VerifyChallenge(r.Context(), challenge, code)
	if err == nil && userID != u.ID {
		// A challenge from another account's sign-in proves nothing here.
		err = twofa.ErrChallengeExpired
	}
	if err != nil {
		s.audit.Record(r.Context(), audit.Entry{
			UserID: u.ID, Action: audit.ActionTwoFactorFail, IP: s.clientIP(r), Detail: "confirmation: " + err.Error(),
		})
		switch {
		case errors.Is(err, twofa.ErrTooManyAttempts):
			writeErr(w, http.StatusTooManyRequests, err.Error())
		case errors.Is(err, twofa.ErrChallengeExpired), errors.Is(err, twofa.ErrCodeReused):
			writeJSON(w, http.StatusForbidden, map[string]any{"error": err.Error(), "twoFactorRequired": true})
		case errors.Is(err, twofa.ErrBadCode):
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "that code is not correct", "twoFactorRequired": true})
		default:
			s.writeServiceErr(w, r, err)
		}
		return false
	}
	return true
}

// handleReauth renews the session's proof of credentials for the admin
// section. Same proof as removing a second factor: the password, and a code
// when two-factor is on.
func (s *Server) handleReauth(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	sess := sessionFrom(r.Context())
	if sess == nil {
		writeErr(w, http.StatusBadRequest, "no current session")
		return
	}
	var req stepUpRequest
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if !s.stepUp(w, r, u, req.Password, req.Challenge, req.Code) {
		return
	}
	if err := s.auth.MarkReauthenticated(r.Context(), sess.ID); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	s.audit.Record(r.Context(), audit.Entry{UserID: u.ID, Action: audit.ActionReauthenticated, IP: s.clientIP(r)})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

type stepUpRequest struct {
	Password  string `json:"password"`
	Challenge string `json:"challenge,omitempty"`
	Code      string `json:"code,omitempty"`
}

func (s *Server) handleTwoFADisable(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	var req stepUpRequest
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}

	// Removing a factor is exactly what an attacker with a hijacked session
	// would try first, and the password alone may be what they stole.
	if !s.stepUp(w, r, u, req.Password, req.Challenge, req.Code) {
		return
	}
	if err := s.twofa.Disable(r.Context(), u.ID); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	s.audit.Record(r.Context(), audit.Entry{
		UserID: u.ID, Action: audit.ActionTwoFactorOff, IP: s.clientIP(r),
	})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleTwoFARegenerateRecovery(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	var req stepUpRequest
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	// New recovery codes are a second factor of their own.
	if !s.stepUp(w, r, u, req.Password, req.Challenge, req.Code) {
		return
	}

	codes, err := s.twofa.RegenerateRecoveryCodes(r.Context(), u.ID)
	if err != nil {
		if errors.Is(err, twofa.ErrNotEnrolled) {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"recoveryCodes": codes,
		"note":          "These replace your previous codes, which no longer work.",
	})
}
