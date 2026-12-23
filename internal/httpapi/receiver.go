package httpapi

import (
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/greenlogles/fileyard/internal/audit"
	"github.com/greenlogles/fileyard/internal/receiver"
)

func (s *Server) receiverRoutes(mux *http.ServeMux) {
	const slot = "/api/admin/backup/slots/{slotId}"
	mux.HandleFunc("GET /api/admin/backup/slots", s.requireAdmin(s.handleListSlots))
	mux.HandleFunc("POST /api/admin/backup/slots", s.requireAdmin(s.handleCreateSlot))
	mux.HandleFunc("PUT "+slot, s.requireAdmin(s.handleUpdateSlot))
	mux.HandleFunc("DELETE "+slot, s.requireAdmin(s.handleDeleteSlot))
	mux.HandleFunc("POST "+slot+"/code", s.requireAdmin(s.handleRenewSlot))
	mux.HandleFunc("POST "+slot+"/undelete", s.requireAdmin(s.handleUndeleteSlot))
}

func (s *Server) writeSlotErr(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, receiver.ErrNotFound):
		writeErr(w, http.StatusNotFound, err.Error())
	case errors.Is(err, receiver.ErrInvalid):
		writeErr(w, http.StatusBadRequest, err.Error())
	default:
		s.writeServiceErr(w, r, err)
	}
}

func (s *Server) handleListSlots(w http.ResponseWriter, r *http.Request) {
	slots, err := s.receiver.List(r.Context())
	if err != nil {
		s.writeSlotErr(w, r, err)
		return
	}
	// The address a friend uses is often not the one the admin is looking at:
	// a tailnet name instead of a LAN address. It is offered, not assumed.
	writeJSON(w, http.StatusOK, map[string]any{"slots": slots, "address": s.siteURL(r, "")})
}

// slotAddress checks the address that goes into a pairing code.
func slotAddress(raw string) (string, bool) {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	u, err := url.Parse(raw)
	ok := err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" &&
		u.User == nil && u.RawQuery == "" && u.Fragment == ""
	return raw, ok
}

const slotAddressHelp = "enter the address the other side reaches this server at, starting with http:// or https://"

// pairingDTO is shown once. The parts are for someone using plain restic.
func (s *Server) pairingDTO(address, id, secret string) map[string]string {
	p := s.receiver.Pairing(address, id, secret)
	return map[string]string{"code": p.Code(), "repository": "rest:" + p.RepoURL() + "/", "username": id, "password": secret}
}

func (s *Server) handleCreateSlot(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name       string `json:"name"`
		LimitBytes int64  `json:"limitBytes"`
		HoldDays   int    `json:"holdDays"`
		WarnDays   int    `json:"warnDays"`
		Address    string `json:"address"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	address, ok := slotAddress(req.Address)
	if !ok {
		writeErr(w, http.StatusBadRequest, slotAddressHelp)
		return
	}
	sl, secret, err := s.receiver.Create(r.Context(), req.Name, req.LimitBytes, req.HoldDays, req.WarnDays)
	if err != nil {
		s.writeSlotErr(w, r, err)
		return
	}
	s.auditBackup(r, audit.ActionBackupSlot, "created: "+sl.Name)
	writeJSON(w, http.StatusCreated, map[string]any{"slot": sl, "pairing": s.pairingDTO(address, sl.ID, secret)})
}

func (s *Server) handleUpdateSlot(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name       string `json:"name"`
		LimitBytes int64  `json:"limitBytes"`
		HoldDays   int    `json:"holdDays"`
		WarnDays   int    `json:"warnDays"`
		Enabled    bool   `json:"enabled"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if err := s.receiver.Update(r.Context(), r.PathValue("slotId"), req.Name, req.LimitBytes, req.HoldDays, req.WarnDays, req.Enabled); err != nil {
		s.writeSlotErr(w, r, err)
		return
	}
	s.auditBackup(r, audit.ActionBackupSlot, "changed: "+req.Name)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleRenewSlot(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Address string `json:"address"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	address, ok := slotAddress(req.Address)
	if !ok {
		writeErr(w, http.StatusBadRequest, slotAddressHelp)
		return
	}
	id := r.PathValue("slotId")
	secret, err := s.receiver.Renew(r.Context(), id)
	if err != nil {
		s.writeSlotErr(w, r, err)
		return
	}
	s.auditBackup(r, audit.ActionBackupSlot, "new pairing code: "+id)
	writeJSON(w, http.StatusOK, map[string]any{"pairing": s.pairingDTO(address, id, secret)})
}

func (s *Server) handleUndeleteSlot(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("slotId")
	n, err := s.receiver.Undelete(r.Context(), id)
	if err != nil {
		s.writeSlotErr(w, r, err)
		return
	}
	s.auditBackup(r, audit.ActionBackupSlot, "deleted data brought back: "+id)
	writeJSON(w, http.StatusOK, map[string]int{"restored": n})
}

func (s *Server) handleDeleteSlot(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("slotId")
	sl, err := s.receiver.Get(r.Context(), id)
	if err == nil {
		err = s.receiver.Delete(r.Context(), id)
	}
	if err != nil {
		s.writeSlotErr(w, r, err)
		return
	}
	s.auditBackup(r, audit.ActionBackupSlot, "deleted with its data: "+sl.Name)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
