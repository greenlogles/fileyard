package httpapi

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/greenlogles/fileyard/internal/files"
	"github.com/greenlogles/fileyard/internal/snapshot"
	"github.com/greenlogles/fileyard/internal/space"
	"github.com/greenlogles/fileyard/internal/storage"
	"github.com/greenlogles/fileyard/internal/version"
	"github.com/greenlogles/fileyard/internal/vfs"
)

// ZFS snapshots are offered two ways: as entries in one file's history, and
// as a whole space frozen at a moment, browsed and downloaded read-only.
// Both authorize against the live space at the same path, because folder
// grants are paths and a snapshot is the same tree at another time.

func (s *Server) handleListSnapshots(w http.ResponseWriter, r *http.Request) {
	spaceID, _, err := s.authorize(r, space.RoleViewer)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	set, err := s.spaces.Snapshots(r.Context(), spaceID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	snaps, err := set.List()
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"snapshots": snaps})
}

// snapshotView opens the named snapshot of the space after authorizing the
// caller at the path in ?path.
func (s *Server) snapshotView(r *http.Request) (spaceID, p string, sn snapshot.Snapshot, view storage.Backend, err error) {
	spaceID, p, err = s.authorize(r, space.RoleViewer)
	if err != nil {
		return "", "", sn, nil, err
	}
	sn, view, err = s.openSnapshot(r, spaceID)
	return spaceID, p, sn, view, err
}

// openSnapshot opens the snapshot named in the URL. It authorizes nothing.
func (s *Server) openSnapshot(r *http.Request, spaceID string) (snapshot.Snapshot, storage.Backend, error) {
	set, err := s.spaces.Snapshots(r.Context(), spaceID)
	if err != nil {
		return snapshot.Snapshot{}, nil, err
	}
	sn, err := set.Lookup(r.PathValue("snapshot"))
	if err != nil {
		return sn, nil, err
	}
	v, err := set.View(sn.Name)
	if err != nil {
		return sn, nil, err
	}
	return sn, v, nil
}

func (s *Server) handleSnapshotFiles(w http.ResponseWriter, r *http.Request) {
	_, dir, sn, view, err := s.snapshotView(r)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	entries, err := files.ListView(r.Context(), view, dir)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	clean, _ := vfs.CleanPath(dir)
	writeJSON(w, http.StatusOK, map[string]any{
		"snapshot": sn,
		"path":     clean,
		"entries":  entries,
	})
}

func (s *Server) handleSnapshotFile(w http.ResponseWriter, r *http.Request) {
	_, p, _, view, err := s.snapshotView(r)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	rc, entry, err := files.OpenView(r.Context(), view, p)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	defer rc.Close()
	s.serveContent(w, r, entry, rc, r.URL.Query().Get("inline") == "1")
}

func (s *Server) handleSnapshotZip(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Paths []string `json:"paths"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if len(req.Paths) == 0 {
		writeErr(w, http.StatusBadRequest, "no paths given")
		return
	}
	if len(req.Paths) > 10000 {
		writeErr(w, http.StatusBadRequest, "too many paths in one request")
		return
	}
	u := userFrom(r.Context())
	spaceID := r.PathValue("id")
	// Every path before the first byte, as with the live zip: once streaming
	// starts, a refusal can no longer be sent.
	for _, p := range req.Paths {
		if _, err := s.spaces.Require(r.Context(), u.ID, spaceID, p, space.RoleViewer); err != nil {
			s.writeServiceErr(w, r, err)
			return
		}
	}
	sn, view, err := s.openSnapshot(r, spaceID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	sp, err := s.spaces.Get(r.Context(), spaceID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition",
		contentDisposition(files.SnapshotZipFilename(sp.Name, sn.Name, req.Paths), false))
	w.WriteHeader(http.StatusOK)
	if err := s.files.StreamZipFrom(r.Context(), w, view, req.Paths); err != nil {
		s.log.Error("snapshot zip stream failed", "space", spaceID, "snapshot", sn.Name, "error", err)
	}
}

// A snapshot version's id carries the snapshot and the path, because nothing
// about it is stored. Base64 keeps the path's slashes out of the URL segment,
// so clients treat it as opaque exactly like a built-in version's id.
const snapshotVersionPrefix = "zfs:"

func snapshotVersionID(snap, p string) string {
	return snapshotVersionPrefix + base64.RawURLEncoding.EncodeToString([]byte(snap+"\x00"+p))
}

func parseSnapshotVersionID(id string) (snap, p string, ok bool) {
	rest, found := strings.CutPrefix(id, snapshotVersionPrefix)
	if !found {
		return "", "", false
	}
	raw, err := base64.RawURLEncoding.DecodeString(rest)
	if err != nil {
		return "", "", false
	}
	snap, p, found = strings.Cut(string(raw), "\x00")
	if !found {
		return "", "", false
	}
	if p, err = vfs.CleanPath(p); err != nil || p == "" {
		return "", "", false
	}
	return snap, p, true
}

// snapshotHistory returns one file's snapshot versions in the shape of the
// version list, and a status saying whether that list is complete. A nil
// status means the space has no snapshot history to speak of.
func (s *Server) snapshotHistory(ctx context.Context, spaceID, filePath string) ([]map[string]any, map[string]any) {
	set, err := s.spaces.Snapshots(ctx, spaceID)
	if errors.Is(err, space.ErrSnapshotsOff) {
		return nil, nil
	}
	status := map[string]any{"enabled": true}
	if err != nil {
		status["problem"] = snapshotProblem(err)
		return nil, status
	}
	clean, err := vfs.CleanPath(filePath)
	if err != nil {
		return nil, nil
	}
	var live snapshot.Live
	if e, err := s.files.Stat(ctx, spaceID, clean); err == nil && !e.IsDir {
		live = snapshot.Live{Exists: true, Size: e.Size, ModTime: e.ModTime}
	}
	h, err := set.History(ctx, clean, live)
	if err != nil {
		status["problem"] = snapshotProblem(err)
		return nil, status
	}
	status["partial"] = h.Partial
	status["unreadable"] = h.Unreadable
	out := make([]map[string]any, 0, len(h.Copies))
	for _, c := range h.Copies {
		out = append(out, map[string]any{
			"id": snapshotVersionID(c.Snapshot, clean), "path": clean, "size": c.Size,
			"source": "zfs", "snapshot": c.Snapshot, "snapshotCount": c.Count,
			"createdAt": c.SnapshotAt, "modifiedAt": c.ModTime,
		})
	}
	return out, status
}

// snapshotProblem is the sentence shown in place of snapshot history that
// could not be read. It is never empty history: the history exists.
func snapshotProblem(err error) string {
	switch {
	case errors.Is(err, snapshot.ErrUnreachable):
		return snapshot.ErrUnreachable.Error()
	case errors.Is(err, snapshot.ErrNone):
		return snapshot.ErrNone.Error()
	}
	return "ZFS snapshots could not be read."
}

// mergeVersions orders built-in and snapshot versions together, newest first.
func mergeVersions(a, b []map[string]any) []map[string]any {
	out := append(a, b...)
	sort.SliceStable(out, func(i, j int) bool {
		ti, _ := out[i]["createdAt"].(time.Time)
		tj, _ := out[j]["createdAt"].(time.Time)
		return ti.After(tj)
	})
	return out
}

// handleSnapshotVersion serves the download, restore and delete of a version
// that lives in a snapshot. It reports false when id is not one.
func (s *Server) handleSnapshotVersion(w http.ResponseWriter, r *http.Request, action string) bool {
	snap, p, ok := parseSnapshotVersionID(r.PathValue("versionId"))
	if !ok {
		if strings.HasPrefix(r.PathValue("versionId"), snapshotVersionPrefix) {
			writeErr(w, http.StatusNotFound, "no such version")
			return true
		}
		return false
	}
	spaceID := r.PathValue("id")
	need := space.RoleViewer
	if action != "download" {
		need = space.RoleEditor
	}
	if _, err := s.spaces.Require(r.Context(), userFrom(r.Context()).ID, spaceID, p, need); err != nil {
		// As for built-in versions: an inaccessible version and a missing
		// one look the same.
		writeErr(w, http.StatusNotFound, "no such version")
		return true
	}
	if action == "delete" {
		writeErr(w, http.StatusConflict,
			"this version is a ZFS snapshot; snapshots are managed outside FileYard and are never deleted by it")
		return true
	}
	set, err := s.spaces.Snapshots(r.Context(), spaceID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return true
	}
	view, err := set.View(snap)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return true
	}
	rc, entry, err := files.OpenView(r.Context(), view, p)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return true
	}
	defer rc.Close()

	if action == "download" {
		s.serveContent(w, r, entry, rc, false)
		return true
	}
	// Restore is an ordinary write of old bytes: it stages, keeps the current
	// content as a built-in version where versioning is on, and renames.
	u := userFrom(r.Context())
	restored, err := s.files.Write(version.WithActor(r.Context(), u.ID), spaceID, p, rc, "")
	if err != nil {
		s.writeServiceErr(w, r, err)
		return true
	}
	writeJSON(w, http.StatusOK, restored)
	return true
}
