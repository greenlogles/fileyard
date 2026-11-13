package httpapi

import (
	"errors"
	"net/http"

	"github.com/greenlogles/fileyard/internal/audit"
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

func (s *Server) handleTwoFADisable(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	var req struct {
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}

	// Removing a factor is exactly what an attacker with a hijacked session
	// would try first.
	if _, err := s.auth.Authenticate(r.Context(), u.Email, req.Password, s.clientIP(r)); err != nil {
		writeErr(w, http.StatusForbidden, "your password is incorrect")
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
	var req struct {
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if _, err := s.auth.Authenticate(r.Context(), u.Email, req.Password, s.clientIP(r)); err != nil {
		writeErr(w, http.StatusForbidden, "your password is incorrect")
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
