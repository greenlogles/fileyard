package httpapi

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/greenlogles/fileyard/internal/audit"
	"github.com/greenlogles/fileyard/internal/oidc"
)

// ssoIssuerSetting is the flag that pins the whole provider when it is set.
const ssoIssuerSetting = "oidc-issuer"

func (s *Server) handleAdminGetSSO(w http.ResponseWriter, r *http.Request) {
	s.writeSSO(w, r)
}

func (s *Server) writeSSO(w http.ResponseWriter, r *http.Request) {
	editable := s.cfg.Editable(ssoIssuerSetting)
	cur, err := s.oidc.Settings(r.Context(), !editable)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled": s.oidc.Provider().Enabled(), "editable": editable,
		"pinnedBy": s.cfg.PinnedBy(ssoIssuerSetting), "settings": cur,
		"callbackPath": oidc.CallbackPath, "callbackFixed": s.oidc.Callback() != "",
	})
}

// ssoEditable refuses an edit the next restart would revert.
func (s *Server) ssoEditable(w http.ResponseWriter) bool {
	if s.cfg.Editable(ssoIssuerSetting) {
		return true
	}
	writeErr(w, http.StatusConflict, "single sign-on is fixed by "+
		s.cfg.PinnedBy(ssoIssuerSetting)+" and must be changed there")
	return false
}

func (s *Server) handleAdminSetSSO(w http.ResponseWriter, r *http.Request) {
	if !s.ssoEditable(w) {
		return
	}
	var req struct {
		oidc.Settings
		ClientSecret string `json:"clientSecret"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	u := userFrom(r.Context())
	if err := s.oidc.Save(r.Context(), req.Settings, req.ClientSecret, u.ID); err != nil {
		if errors.Is(err, oidc.ErrInvalidSettings) {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		s.writeServiceErr(w, r, err)
		return
	}
	s.audit.Record(r.Context(), audit.Entry{
		UserID: u.ID, Action: audit.ActionSettingChanged, IP: s.clientIP(r),
		Detail: fmt.Sprintf("single sign-on = %s, client %s, create accounts: %t",
			req.Issuer, req.ClientID, req.AllowSignup),
	})
	s.writeSSO(w, r)
}

func (s *Server) handleAdminDisableSSO(w http.ResponseWriter, r *http.Request) {
	if !s.ssoEditable(w) {
		return
	}
	u := userFrom(r.Context())
	if err := s.oidc.Disable(r.Context(), u.ID); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	s.audit.Record(r.Context(), audit.Entry{
		UserID: u.ID, Action: audit.ActionSettingChanged, Detail: "single sign-on = off", IP: s.clientIP(r),
	})
	s.writeSSO(w, r)
}
