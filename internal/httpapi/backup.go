package httpapi

import (
	"context"
	"errors"
	"net/http"

	"github.com/greenlogles/fileyard/internal/audit"
	"github.com/greenlogles/fileyard/internal/backup"
	"github.com/greenlogles/fileyard/internal/space"
)

func (s *Server) backupRoutes(mux *http.ServeMux) {
	const profile = "/api/admin/backup/profiles/{profileId}"
	mux.HandleFunc("GET /api/admin/backup", s.requireAdmin(s.handleBackupStatus))
	mux.HandleFunc("GET /api/admin/backup/activity", s.requireAdmin(s.handleBackupActivity))
	mux.HandleFunc("POST /api/admin/backup/test", s.requireAdmin(s.handleBackupTest))
	mux.HandleFunc("POST /api/admin/backup/stop", s.requireAdmin(s.handleBackupStop))
	mux.HandleFunc("PUT /api/admin/backup/excluded/{id}", s.requireAdmin(s.handleBackupExclude))
	mux.HandleFunc("POST /api/admin/backup/profiles", s.requireAdmin(s.handleBackupCreate))
	mux.HandleFunc("PUT "+profile, s.requireAdmin(s.handleBackupUpdate))
	mux.HandleFunc("DELETE "+profile, s.requireAdmin(s.handleBackupDelete))
	mux.HandleFunc("POST "+profile+"/confirm", s.requireAdmin(s.handleBackupConfirm))
	mux.HandleFunc("PUT "+profile+"/credentials", s.requireAdmin(s.handleBackupCredentials))
	mux.HandleFunc("PUT "+profile+"/spaces", s.requireAdmin(s.handleBackupSpaces))
	mux.HandleFunc("DELETE "+profile+"/holds/{id}", s.requireAdmin(s.handleBackupReleaseHold))
	mux.HandleFunc("POST "+profile+"/run", s.requireAdmin(s.backupJob(s.backup.StartBackup)))
	mux.HandleFunc("POST "+profile+"/check", s.requireAdmin(s.backupJob(s.backup.StartCheck)))
	mux.HandleFunc("POST "+profile+"/purge-preview", s.requireAdmin(s.handleBackupPurgePreview))
	mux.HandleFunc("GET "+profile+"/snapshots", s.requireAdmin(s.handleBackupSnapshots))
	mux.HandleFunc("GET "+profile+"/runs", s.requireAdmin(s.handleBackupRuns))
	mux.HandleFunc("POST "+profile+"/snapshots/{snapshotId}/restore", s.requireAdmin(s.handleRestoreAsSpace))
	// Restoring into a space belongs to its managers, not to admins, who are
	// not entitled to read other people's files.
	mux.HandleFunc("GET /api/spaces/{id}/backup", s.handleSpaceBackup)
	mux.HandleFunc("GET /api/spaces/{id}/backup/snapshots", s.handleSpaceSnapshots)
	mux.HandleFunc("GET /api/spaces/{id}/backup/files", s.handleBackupBrowse)
	mux.HandleFunc("POST /api/spaces/{id}/backup/restore", s.handleBackupRestore)
	mux.HandleFunc("DELETE /api/spaces/{id}/backup/restore", s.handleStopRestore)
}

// writeBackupErr answers an admin. Errors from restic are shown as they are:
// they describe the admin's own destination, secrets are already removed, and
// "something went wrong" would leave a wrong bucket name impossible to find.
func (s *Server) writeBackupErr(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, backup.ErrNotFound):
		writeErr(w, http.StatusNotFound, err.Error())
	case errors.Is(err, space.ErrNotFound):
		writeErr(w, http.StatusNotFound, "no such space")
	case errors.Is(err, backup.ErrBusy), errors.Is(err, backup.ErrUnconfirmed):
		writeErr(w, http.StatusConflict, err.Error())
	default:
		s.log.Warn("backup request failed", "path", r.URL.Path, "error", err)
		writeErr(w, http.StatusBadRequest, err.Error())
	}
}

func (s *Server) auditBackup(r *http.Request, a audit.Action, detail string) {
	s.audit.Record(r.Context(), audit.Entry{
		UserID: userFrom(r.Context()).ID, Action: a, Detail: detail, IP: s.clientIP(r),
	})
}

type backupSpaceDTO struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Slug     string `json:"slug"`
	Excluded bool   `json:"excluded"`
	// Unsupported says why the space cannot be backed up, or is empty.
	Unsupported string `json:"unsupported,omitempty"`
}

func (s *Server) handleBackupStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	version, verr := s.backup.Version(ctx)
	profiles, err := s.backup.Profiles(ctx)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	all, err := s.spaces.ListAll(ctx)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	excluded, err := s.backup.Excluded(ctx)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	spaces := make([]backupSpaceDTO, 0, len(all))
	for _, sp := range all {
		spaces = append(spaces, backupSpaceDTO{ID: sp.ID, Name: sp.Name, Slug: sp.Slug,
			Excluded: excluded[sp.ID], Unsupported: s.backup.Supported(ctx, sp.ID)})
	}
	restore, _, err := s.backup.RestoreStatus(ctx, "")
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	body := map[string]any{
		"restore": restore, "mailEnabled": s.notify.MailEnabled(),
		"version": version, "profiles": profiles, "spaces": spaces, "activity": s.backup.Activity(),
	}
	if verr != nil {
		body["unavailable"] = verr.Error()
	}
	writeJSON(w, http.StatusOK, body)
}

func (s *Server) handleBackupActivity(w http.ResponseWriter, r *http.Request) {
	restore, _, err := s.backup.RestoreStatus(r.Context(), "")
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"activity": s.backup.Activity(), "restore": restore})
}

func (s *Server) handleBackupTest(w http.ResponseWriter, r *http.Request) {
	var d backup.Destination
	if err := decodeJSON(r, &d); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	msg, err := s.backup.Test(r.Context(), d)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": msg})
}

func (s *Server) handleBackupCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Settings    backup.Settings    `json:"settings"`
		Destination backup.Destination `json:"destination"`
		ExistingKey string             `json:"existingKey"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	c, err := s.backup.Create(r.Context(), req.Settings, req.Destination, req.ExistingKey)
	if err != nil {
		s.writeBackupErr(w, r, err)
		return
	}
	s.auditBackup(r, audit.ActionBackupCreated, c.Profile.Name)
	writeJSON(w, http.StatusCreated, c)
}

func (s *Server) handleBackupConfirm(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Check string `json:"check"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	s.backupChange(w, r, "backup key confirmed", func(ctx context.Context, id string) error {
		return s.backup.Confirm(ctx, id, req.Check)
	})
}

// backupChange runs one change to a profile and records it.
func (s *Server) backupChange(w http.ResponseWriter, r *http.Request, what string, fn func(ctx context.Context, id string) error) {
	id := r.PathValue("profileId")
	p, err := s.backup.Profile(r.Context(), id)
	if err == nil {
		err = fn(r.Context(), id)
	}
	if err != nil {
		s.writeBackupErr(w, r, err)
		return
	}
	s.auditBackup(r, audit.ActionBackupChanged, p.Name+": "+what)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleBackupUpdate(w http.ResponseWriter, r *http.Request) {
	var set backup.Settings
	if err := decodeJSON(r, &set); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	s.backupChange(w, r, "settings", func(ctx context.Context, id string) error {
		return s.backup.Update(ctx, id, set)
	})
}

func (s *Server) handleBackupCredentials(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Secret   string `json:"secret"`
		Code     string `json:"code"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	s.backupChange(w, r, "credentials", func(ctx context.Context, id string) error {
		return s.backup.SetCredentials(ctx, id, req.Username, req.Secret, req.Code)
	})
}

func (s *Server) handleBackupSpaces(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SpaceIDs []string `json:"spaceIds"`
	}
	if err := decodeJSON(r, &req); err != nil || req.SpaceIDs == nil {
		writeErr(w, http.StatusBadRequest, "spaceIds is required")
		return
	}
	s.backupChange(w, r, "spaces", func(ctx context.Context, id string) error {
		return s.backup.SetSpaces(ctx, id, req.SpaceIDs)
	})
}

func (s *Server) handleBackupReleaseHold(w http.ResponseWriter, r *http.Request) {
	s.backupChange(w, r, "purging resumed for a space", func(ctx context.Context, id string) error {
		return s.backup.ReleaseHold(ctx, id, r.PathValue("id"))
	})
}

func (s *Server) handleBackupDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("profileId")
	p, err := s.backup.Profile(r.Context(), id)
	if err == nil {
		err = s.backup.Delete(r.Context(), id)
	}
	if err != nil {
		s.writeBackupErr(w, r, err)
		return
	}
	s.auditBackup(r, audit.ActionBackupDeleted, p.Name)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleBackupExclude(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Excluded bool `json:"excluded"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	id := r.PathValue("id")
	if err := s.backup.SetExcluded(r.Context(), id, req.Excluded); err != nil {
		s.writeBackupErr(w, r, err)
		return
	}
	what := "space marked never back up: "
	if !req.Excluded {
		what = "space may be backed up again: "
	}
	s.auditBackup(r, audit.ActionBackupChanged, what+id)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) backupJob(start func(context.Context, string) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := start(r.Context(), r.PathValue("profileId")); err != nil {
			s.writeBackupErr(w, r, err)
			return
		}
		// 202: started, not done.
		writeJSON(w, http.StatusAccepted, map[string]any{"activity": s.backup.Activity()})
	}
}

func (s *Server) handleBackupStop(w http.ResponseWriter, r *http.Request) {
	s.backup.Stop()
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleBackupPurgePreview(w http.ResponseWriter, r *http.Request) {
	var set backup.Settings
	if err := decodeJSON(r, &set); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	out, err := s.backup.PreviewPurge(r.Context(), r.PathValue("profileId"), set)
	if err != nil {
		s.writeBackupErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"spaces": out})
}

func (s *Server) handleBackupSnapshots(w http.ResponseWriter, r *http.Request) {
	out, err := s.backup.Snapshots(r.Context(), r.PathValue("profileId"))
	if err != nil {
		s.writeBackupErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"snapshots": out})
}

func (s *Server) handleBackupRuns(w http.ResponseWriter, r *http.Request) {
	out, err := s.backup.Runs(r.Context(), r.PathValue("profileId"), 100)
	if err != nil {
		s.writeBackupErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": out})
}

// spaceManager answers the request itself when the caller does not manage the
// space.
func (s *Server) spaceManager(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	role, err := s.spaces.Resolve(r.Context(), userFrom(r.Context()).ID, id, "")
	if err == nil && !role.Satisfies(space.RoleManager) {
		err = space.ErrForbidden
	}
	if err != nil {
		s.writeServiceErr(w, r, err)
		return "", false
	}
	return id, true
}

// handleSpaceBackup tells a space's managers whether it is backed up. It names
// the profile but not the destination, which is the admin's business.
func (s *Server) handleSpaceBackup(w http.ResponseWriter, r *http.Request) {
	id, ok := s.spaceManager(w, r)
	if !ok {
		return
	}
	out, err := s.backup.ForSpace(r.Context(), id)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	active, last, err := s.backup.RestoreStatus(r.Context(), id)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"backups": out, "restore": active, "lastRestore": last})
}

func (s *Server) handleSpaceSnapshots(w http.ResponseWriter, r *http.Request) {
	id, ok := s.spaceManager(w, r)
	if !ok {
		return
	}
	snaps, unreachable, err := s.backup.SpaceSnapshots(r.Context(), id)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"snapshots": snaps, "unreachable": unreachable})
}

// writeRestoreErr answers a manager, who is not told about the destination.
func (s *Server) writeRestoreErr(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, backup.ErrNotFound), errors.Is(err, backup.ErrNoSnapshot):
		writeErr(w, http.StatusNotFound, backup.ErrNoSnapshot.Error())
	case errors.Is(err, backup.ErrRestoreBusy):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, backup.ErrUnreachable):
		writeErr(w, http.StatusBadGateway, err.Error())
	case errors.Is(err, backup.ErrNoRoom):
		writeErr(w, http.StatusInsufficientStorage, err.Error())
	case errors.Is(err, backup.ErrInvalid):
		writeErr(w, http.StatusBadRequest, err.Error())
	default:
		s.writeServiceErr(w, r, err)
	}
}

func (s *Server) handleBackupBrowse(w http.ResponseWriter, r *http.Request) {
	id, ok := s.spaceManager(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	entries, err := s.backup.Browse(r.Context(), id, q.Get("profile"), q.Get("snapshot"), q.Get("path"))
	if err != nil {
		s.writeRestoreErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
}

func (s *Server) handleBackupRestore(w http.ResponseWriter, r *http.Request) {
	id, ok := s.spaceManager(w, r)
	if !ok {
		return
	}
	var req struct {
		ProfileID  string `json:"profileId"`
		SnapshotID string `json:"snapshotId"`
		// Paths is what to restore; empty means everything.
		Paths []string `json:"paths"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	u := userFrom(r.Context())
	if err := s.backup.StartRestore(r.Context(), u.ID, id, req.ProfileID, req.SnapshotID, req.Paths); err != nil {
		s.writeRestoreErr(w, r, err)
		return
	}
	s.audit.Record(r.Context(), audit.Entry{UserID: u.ID, Action: audit.ActionBackupRestored, SpaceID: id, IP: s.clientIP(r)})
	writeJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
}

func (s *Server) handleStopRestore(w http.ResponseWriter, r *http.Request) {
	id, ok := s.spaceManager(w, r)
	if !ok {
		return
	}
	s.backup.StopRestore(id)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleRestoreAsSpace brings a snapshot back as a new space with an owner of
// the admin's choosing, like assigning a discovered folder. It is audited for
// the same reason: it decides who may read the files.
func (s *Server) handleRestoreAsSpace(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name    string `json:"name"`
		OwnerID string `json:"ownerId"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	owner, err := s.auth.GetUser(r.Context(), req.OwnerID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "no such user")
		return
	}
	u := userFrom(r.Context())
	sp, err := s.backup.StartRestoreAsSpace(r.Context(), u.ID, r.PathValue("profileId"), r.PathValue("snapshotId"), req.Name, owner.ID)
	if err != nil {
		s.writeRestoreErr(w, r, err)
		return
	}
	s.audit.Record(r.Context(), audit.Entry{UserID: u.ID, Action: audit.ActionBackupRestored, SpaceID: sp.ID,
		Detail: "as a new space: " + sp.Name + " -> " + owner.Email, IP: s.clientIP(r)})
	writeJSON(w, http.StatusAccepted, map[string]any{"space": sp})
}
