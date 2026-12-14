package httpapi

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strconv"

	"github.com/greenlogles/fileyard/internal/space"
	"github.com/greenlogles/fileyard/internal/storage"
	"github.com/greenlogles/fileyard/internal/version"
)

// versionsEnabled resolves whether a space keeps history.
func (s *Server) versionsEnabled(r *http.Request, spaceID string) bool {
	if s.versions == nil {
		return false
	}
	return s.spaces.Versioning(r.Context(), spaceID, s.cfg.Versioning)
}

func (s *Server) handleListVersions(w http.ResponseWriter, r *http.Request) {
	spaceID, filePath, err := s.authorize(r, space.RoleViewer)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	snapVersions, snapStatus := s.snapshotHistory(r.Context(), spaceID, filePath)
	if s.versions == nil {
		body := map[string]any{"versions": mergeVersions(nil, snapVersions), "enabled": false}
		if snapStatus != nil {
			body["snapshots"] = snapStatus
		}
		writeJSON(w, http.StatusOK, body)
		return
	}

	versions, err := s.versions.List(r.Context(), spaceID, filePath)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}

	// Names rather than opaque ids: "replaced by 4f2a…" answers nothing.
	names := s.userNames(r, versionActors(versions))
	out := make([]map[string]any, 0, len(versions))
	for _, v := range versions {
		out = append(out, map[string]any{
			"id": v.ID, "path": v.Path, "size": v.Size,
			"method": v.Method, "createdAt": v.CreatedAt,
			"replacedBy": names[v.CreatedBy], "source": "fileyard",
		})
	}
	out = mergeVersions(out, snapVersions)

	// Said plainly rather than left for someone to discover: a file changed by
	// rsync or SMB has no version, because the old bytes were gone before this
	// server heard about it.
	note := "Versions are kept when a file is replaced through FileYard. " +
		"Changes made directly on disk cannot be versioned."
	if supported, reason := s.spaces.VersioningSupported(r.Context(), spaceID); !supported {
		note = reason
	}
	if snapStatus != nil {
		note = "Versions are kept when a file is replaced through FileYard. " +
			"Changes made directly on disk appear only in ZFS snapshots, as of each snapshot."
	}

	body := map[string]any{
		"versions": out,
		"enabled":  s.versionsEnabled(r, spaceID),
		"note":     note,
	}
	if snapStatus != nil {
		body["snapshots"] = snapStatus
	}
	writeJSON(w, http.StatusOK, body)
}

func (s *Server) handleDownloadVersion(w http.ResponseWriter, r *http.Request) {
	if s.handleSnapshotVersion(w, r, "download") {
		return
	}
	spaceID := r.PathValue("id")
	if s.versions == nil {
		writeErr(w, http.StatusNotFound, "versioning is not enabled")
		return
	}

	root, err := s.spaceTreeRoot(r.Context(), spaceID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	defer root.Close()
	f, v, err := s.versions.Open(r.Context(), spaceID, root, r.PathValue("versionId"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "no such version")
		return
	}
	defer f.Close()
	if _, err := s.spaces.Require(r.Context(), userFrom(r.Context()).ID, spaceID, v.Path, space.RoleViewer); err != nil {
		// Do not distinguish an inaccessible version from a nonexistent one.
		writeErr(w, http.StatusNotFound, "no such version")
		return
	}

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(v.Size, 10))
	w.Header().Set("Content-Disposition", contentDisposition(versionFileName(v), false))
	http.ServeContent(w, r, "", v.CreatedAt, f)
}

// handleRestoreVersion puts an old version back as the live file.
//
// The current content is captured as a version first, so restoring is itself
// undoable. Restoring is a write, so it needs editor rights, not just the
// viewer rights that reading history requires.
func (s *Server) handleRestoreVersion(w http.ResponseWriter, r *http.Request) {
	if s.handleSnapshotVersion(w, r, "restore") {
		return
	}
	spaceID := r.PathValue("id")
	if s.versions == nil {
		writeErr(w, http.StatusNotFound, "versioning is not enabled")
		return
	}

	root, err := s.spaceTreeRoot(r.Context(), spaceID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	defer root.Close()
	f, v, err := s.versions.Open(r.Context(), spaceID, root, r.PathValue("versionId"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "no such version")
		return
	}
	defer f.Close()
	if _, err := s.spaces.Require(r.Context(), userFrom(r.Context()).ID, spaceID, v.Path, space.RoleEditor); err != nil {
		writeErr(w, http.StatusNotFound, "no such version")
		return
	}

	u := userFrom(r.Context())
	ctx := version.WithActor(r.Context(), u.ID)
	// Written through the normal path, so it stages, captures the current
	// content as a version, and renames -- restoring is an ordinary overwrite
	// that happens to have old bytes.
	entry, err := s.files.Write(ctx, spaceID, v.Path, f, "")
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, entry)
}

func (s *Server) handleDeleteVersion(w http.ResponseWriter, r *http.Request) {
	if s.handleSnapshotVersion(w, r, "delete") {
		return
	}
	spaceID := r.PathValue("id")
	if s.versions == nil {
		writeErr(w, http.StatusNotFound, "versioning is not enabled")
		return
	}

	root, err := s.spaceTreeRoot(r.Context(), spaceID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	defer root.Close()
	probe, v, err := s.versions.Open(r.Context(), spaceID, root, r.PathValue("versionId"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "no such version")
		return
	}
	probe.Close()
	if _, err := s.spaces.Require(r.Context(), userFrom(r.Context()).ID, spaceID, v.Path, space.RoleEditor); err != nil {
		writeErr(w, http.StatusNotFound, "no such version")
		return
	}
	if err := s.versions.Delete(r.Context(), spaceID, root, r.PathValue("versionId")); err != nil {
		if errors.Is(err, version.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "no such version")
			return
		}
		s.writeServiceErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleSpaceVersioning reads and sets a space's override.
func (s *Server) handleGetSpaceVersioning(w http.ResponseWriter, r *http.Request) {
	spaceID := r.PathValue("id")
	if _, err := s.spaces.Require(r.Context(), userFrom(r.Context()).ID, spaceID, "", space.RoleViewer); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	pref, err := s.spaces.VersioningPref(r.Context(), spaceID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	supported, reason := s.spaces.VersioningSupported(r.Context(), spaceID)
	writeJSON(w, http.StatusOK, map[string]any{
		"override":      pref,
		"serverDefault": s.cfg.Versioning,
		"effective":     s.spaces.Versioning(r.Context(), spaceID, s.cfg.Versioning),
		"keep":          s.cfg.VersionKeep,
		"retention":     s.cfg.VersionRetention.String(),
		// Reported separately from "effective" so the UI can tell "switched
		// off" apart from "this storage cannot do it", which need different
		// wording and different controls.
		"supported":         supported,
		"unsupportedReason": reason,
	})
}

func (s *Server) handleSetSpaceVersioning(w http.ResponseWriter, r *http.Request) {
	spaceID := r.PathValue("id")
	// A manager, not merely an editor: turning history off for a shared space
	// affects everyone who uses it.
	if _, err := s.spaces.Require(r.Context(), userFrom(r.Context()).ID, spaceID, "", space.RoleManager); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	var req struct {
		Override *bool `json:"override"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	// The UI renders this control read-only when the storage cannot keep
	// history; the API agrees rather than storing a preference that would read
	// back as "on" while nothing is ever captured.
	if supported, reason := s.spaces.VersioningSupported(r.Context(), spaceID); !supported {
		writeErr(w, http.StatusBadRequest, reason)
		return
	}
	if err := s.spaces.SetVersioning(r.Context(), spaceID, req.Override); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"override":  req.Override,
		"effective": s.spaces.Versioning(r.Context(), spaceID, s.cfg.Versioning),
	})
}

func versionActors(versions []version.Version) []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range versions {
		if v.CreatedBy != "" && !seen[v.CreatedBy] {
			seen[v.CreatedBy] = true
			out = append(out, v.CreatedBy)
		}
	}
	return out
}

// userNames resolves ids to display names, tolerating a deleted account.
func (s *Server) userNames(r *http.Request, ids []string) map[string]string {
	out := make(map[string]string, len(ids))
	for _, id := range ids {
		if u, err := s.auth.GetUser(r.Context(), id); err == nil {
			out[id] = personName(u)
		}
	}
	return out
}

// versionFileName labels a downloaded version so several of them do not all
// land in ~/Downloads under the same name.
func versionFileName(v *version.Version) string {
	base := v.Path
	if i := lastSlash(base); i >= 0 {
		base = base[i+1:]
	}
	stamp := v.CreatedAt.UTC().Format("2006-01-02-150405")
	if dot := lastDot(base); dot > 0 {
		return base[:dot] + " (" + stamp + ")" + base[dot:]
	}
	return base + " (" + stamp + ")"
}

func lastSlash(s string) int {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == '/' {
			return i
		}
	}
	return -1
}

func lastDot(s string) int {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == '.' {
			return i
		}
	}
	return -1
}

// spaceTreeRoot returns a space's real directory, for the few operations that
// need one. Versions live as files under .yf/versions, so a space whose storage
// is not a filesystem has none -- which is the same fact Capabilities reports,
// surfaced here as a refusal rather than a nil dereference.
func (s *Server) spaceTreeRoot(ctx context.Context, spaceID string) (*os.Root, error) {
	backend, err := s.spaces.Backend(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	tree, ok := backend.(storage.RootedLocalTree)
	if !ok {
		return nil, version.ErrDisabled
	}
	return tree.OpenRoot()
}
