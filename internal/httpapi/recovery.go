package httpapi

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/greenlogles/fileyard/internal/audit"
	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/notify"
	"github.com/greenlogles/fileyard/internal/space"
	"github.com/greenlogles/fileyard/internal/vfs"
)

// handleForgotPassword mails a reset link. The answer is the same whether or
// not the address has an account, so the form cannot be used to find out who
// does -- the one exception is "email is not configured", which says nothing
// about any account and is exactly what the person needs to be told.
func (s *Server) handleForgotPassword(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email string `json:"email"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	// No BaseURL means the link would be built from the request's Host header,
	// which the anonymous caller controls. config.validate refuses that
	// combination at startup; this keeps the handler safe on its own.
	if !s.notify.MailEnabled() || s.cfg.BaseURL == "" {
		writeErr(w, http.StatusConflict,
			"Password reset by email is not available because this server has no email configured. Ask an administrator to set a temporary password for you.")
		return
	}

	// Per address, before the account is looked up, so it answers the same for
	// every email and cannot be used to mail everyone on the server.
	if err := s.auth.ReserveResetRequest(r.Context(), s.clientIP(r)); err != nil {
		if errors.Is(err, auth.ErrResetIPThrottled) {
			writeErr(w, http.StatusTooManyRequests, err.Error())
			return
		}
		s.writeServiceErr(w, r, err)
		return
	}

	u, token, err := s.auth.RequestPasswordReset(r.Context(), req.Email)
	switch {
	case err == nil:
		url := s.siteURL(r, "/reset-password/"+token)
		expires := time.Now().Add(auth.ResetTTL)
		to := u.Email
		// Detached from the request: a slow SMTP server must not make this
		// response slower for an address that has an account than for one that
		// does not.
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if err := s.notify.SendPasswordReset(ctx, to, url, expires); err != nil {
				s.log.Warn("could not send password reset email", "to", to, "error", err)
			}
		}()
		s.audit.Record(r.Context(), audit.Entry{
			UserID: u.ID, Action: audit.ActionPasswordReset, IP: s.clientIP(r), Detail: "requested",
		})
	case errors.Is(err, auth.ErrNotFound), errors.Is(err, auth.ErrResetThrottled):
	default:
		s.log.Error("password reset request failed", "error", err)
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleResetPassword(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	u, err := s.auth.ResetPassword(r.Context(), r.PathValue("token"), req.Password)
	if errors.Is(err, auth.ErrResetInvalid) {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	if u != nil {
		s.revokeMCPAfterPasswordChange(r.Context(), u.ID)
	}
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	s.audit.Record(r.Context(), audit.Entry{
		UserID: u.ID, Action: audit.ActionPasswordReset, IP: s.clientIP(r), Detail: "completed",
	})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) revokeMCPAfterPasswordChange(ctx context.Context, userID string) {
	if s.mcpAuth == nil {
		return
	}
	if err := s.mcpAuth.RevokeAllForUser(ctx, userID); err != nil {
		s.log.Warn("could not revoke MCP connections after password change", "user", userID, "error", err)
	}
}

// handleAdminSetPassword gives a user a temporary password they must replace.
// With no password in the body one is generated and returned, once.
func (s *Server) handleAdminSetPassword(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	admin := userFrom(r.Context())
	target := r.PathValue("userId")

	generated := false
	if req.Password == "" {
		p, err := auth.GenerateTemporaryPassword()
		if err != nil {
			s.writeServiceErr(w, r, err)
			return
		}
		req.Password, generated = p, true
	}
	if err := s.auth.SetTemporaryPassword(r.Context(), target, req.Password); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	s.revokeMCPAfterPasswordChange(r.Context(), target)
	s.audit.Record(r.Context(), audit.Entry{
		UserID: admin.ID, Action: audit.ActionPasswordSetBy, IP: s.clientIP(r), Detail: target,
	})

	resp := map[string]any{"ok": true}
	if generated {
		resp["password"] = req.Password
	}
	writeJSON(w, http.StatusOK, resp)
}

// mustChangePasswordAllowed lists what a session may still do while its
// password is one somebody else chose: see who it is, replace the password.
func mustChangePasswordAllowed(r *http.Request) bool {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/me":
		return true
	case r.Method == http.MethodPost && r.URL.Path == "/api/me/password":
		return true
	}
	return false
}

// ---------------------------------------------------------------- share invites

// inviteForShare handles adding someone by an address with no account: it
// issues an invite carrying the access, emails it when SMTP is configured, and
// otherwise hands the link back so the sharer can pass it on.
func (s *Server) inviteForShare(w http.ResponseWriter, r *http.Request, sharer *auth.User,
	email, spaceID, path string, role space.Role) {

	if !role.Valid() {
		writeErr(w, http.StatusBadRequest, "invalid role")
		return
	}
	// A grant on the root is the same as membership, which an empty path means.
	path, err := vfs.CleanPath(path)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid path")
		return
	}
	sp, err := s.spaces.Get(r.Context(), spaceID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	inv, err := s.auth.CreateInvite(r.Context(), sharer.ID, email, false)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	if err := s.auth.AddInviteShare(r.Context(), inv.ID, spaceID, path, string(role), sharer.ID); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	s.audit.Record(r.Context(), audit.Entry{
		UserID: sharer.ID, Action: audit.ActionInviteCreated, IP: s.clientIP(r), Detail: inv.Email,
	})

	what := `the space "` + sp.Name + `"`
	if path != "" {
		what = `"` + path + `" in "` + sp.Name + `"`
	}
	url := s.inviteURL(r, inv.Token)
	emailed := false
	note := "They have no account yet. Send them this link; access is granted when they sign up."
	err = s.notify.SendShareInvite(r.Context(), inv.Email, personName(sharer), what, url, inv.ExpiresAt)
	switch {
	case err == nil:
		emailed = true
		note = "They have no account yet, so an invitation was sent to " + inv.Email +
			". Access is granted when they sign up."
	case errors.Is(err, notify.ErrMailNotConfigured):
		note = "They have no account yet and email is not configured, so send them this link yourself. Access is granted when they sign up."
	default:
		s.log.Warn("could not send share invite email", "to", inv.Email, "error", err)
		note = "They have no account yet and the invitation email could not be sent (" + err.Error() + "). Send them this link yourself."
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"invited": true, "emailed": emailed, "url": url, "note": note,
		"expiresAt": inv.ExpiresAt,
	})
}

// applyPendingShares grants what was promised to this address before it had an
// account. A failure is logged, never returned: the account exists and the
// sharer can simply share again.
func (s *Server) applyPendingShares(ctx context.Context, inviteID string, u *auth.User, proven bool) {
	pending, err := s.auth.TakePendingShares(ctx, inviteID, u.Email, proven)
	if err != nil {
		s.log.Warn("could not read pending shares", "user", u.ID, "error", err)
	}
	for _, p := range pending {
		role := space.Role(p.Role)
		sp, _ := s.spaces.Get(ctx, p.SpaceID)
		name := p.SpaceID
		if sp != nil {
			name = sp.Name
		}
		sharer, _ := s.auth.GetUser(ctx, p.CreatedBy)
		actor := ""
		if sharer != nil {
			actor = displayOf(sharer)
		}
		if p.Path == "" {
			err = s.spaces.AddMember(ctx, p.SpaceID, u.ID, role)
		} else {
			_, err = s.spaces.AddGrant(ctx, p.SpaceID, p.Path, u.ID, role, p.CreatedBy)
		}
		if err != nil {
			s.log.Warn("could not apply pending share", "user", u.ID, "space", p.SpaceID, "path", p.Path, "error", err)
			continue
		}
		kind := notify.KindShareSpace
		action := audit.ActionMemberAdded
		if p.Path != "" {
			kind = notify.KindShareGrant
			action = audit.ActionGrantAdded
		}
		// Recorded against the sharer, who made the decision when inviting;
		// the signup only carried it out.
		s.audit.Record(ctx, audit.Entry{
			UserID: p.CreatedBy, Action: action, SpaceID: p.SpaceID, Path: p.Path,
			Detail: u.Email + " as " + p.Role + " (on signup)",
		})
		s.notify.Notify(ctx, notify.Event{
			UserID: u.ID, Kind: kind, ActorID: p.CreatedBy, ActorName: actor,
			SpaceID: p.SpaceID, SpaceName: name, Path: p.Path, Detail: p.Role,
		})
	}
}
