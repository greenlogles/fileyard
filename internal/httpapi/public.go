package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strings"

	"github.com/greenlogles/dormer/internal/auth"
	"github.com/greenlogles/dormer/internal/files"
	"github.com/greenlogles/dormer/internal/notify"
	"github.com/greenlogles/dormer/internal/share"
	"github.com/greenlogles/dormer/internal/vfs"
)

// resolveLink authenticates a public request by token and password.
//
// Public endpoints are POST even when they only read, so the password travels
// in a body rather than a query string that would be written to every proxy and
// browser-history entry along the way.
func (s *Server) resolveLink(w http.ResponseWriter, r *http.Request, password string) (*share.Link, bool) {
	link, err := s.links.ResolveFrom(r.Context(), r.PathValue("token"), password, s.clientIP(r))
	if err != nil {
		switch {
		case errors.Is(err, share.ErrNeedPassword):
			writeJSON(w, http.StatusUnauthorized, map[string]any{
				"error":        "password required",
				"needPassword": true,
			})
		case errors.Is(err, share.ErrBadPassword):
			writeJSON(w, http.StatusUnauthorized, map[string]any{
				"error":        "incorrect password",
				"needPassword": true,
			})
		case errors.Is(err, share.ErrExpired):
			writeErr(w, http.StatusGone, "this link has expired")
		case errors.Is(err, share.ErrRevoked):
			writeErr(w, http.StatusGone, "this link has been revoked")
		case errors.Is(err, share.ErrExhausted):
			writeErr(w, http.StatusGone, "this link has reached its download limit")
		case errors.Is(err, share.ErrRateLimited):
			writeErr(w, http.StatusTooManyRequests, err.Error())
		default:
			// Any other failure is reported as not-found so probing cannot
			// distinguish a wrong token from a disabled one.
			writeErr(w, http.StatusNotFound, "this link is not available")
		}
		return nil, false
	}
	return link, true
}

// resolveTarget maps a client-supplied relative path onto the link's root,
// refusing anything that would escape it.
//
// This is the containment check for public access: without it, a link to
// "Photos/holiday" could be walked up into the rest of the space.
func resolveTarget(link *share.Link, rel string) (string, error) {
	if rel == "" {
		return link.Path, nil
	}
	cleanRel, err := vfs.CleanPath(rel)
	if err != nil {
		return "", err
	}
	if cleanRel == "" {
		return link.Path, nil
	}
	if link.Path == "" {
		return cleanRel, nil
	}
	joined, err := vfs.CleanPath(link.Path + "/" + cleanRel)
	if err != nil {
		return "", err
	}
	// Belt and braces: CleanPath already prevents ascent, but a public endpoint
	// is the wrong place to rely on a single check.
	if joined != link.Path && !strings.HasPrefix(joined, link.Path+"/") {
		return "", vfs.ErrTraversal
	}
	return joined, nil
}

type publicRequest struct {
	Password string `json:"password"`
	Path     string `json:"path"`
}

func (s *Server) handlePublicInfo(w http.ResponseWriter, r *http.Request) {
	var req publicRequest
	decodeJSON(r, &req) // an empty body is valid: no password, root path

	link, ok := s.resolveLink(w, r, req.Password)
	if !ok {
		return
	}

	sp, err := s.spaces.Get(r.Context(), link.SpaceID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}

	// A drop link must reveal nothing about what it points at.
	if link.Mode == share.ModeDrop {
		writeJSON(w, http.StatusOK, map[string]any{
			"mode":      link.Mode,
			"name":      path.Base(link.Path),
			"spaceName": sp.Name,
		})
		return
	}

	entry, err := s.files.Stat(r.Context(), link.SpaceID, link.Path)
	if err != nil {
		// The file was moved or deleted outside the app. This is the documented
		// consequence of identifying files by path, and it must read as a
		// broken link rather than a server error (CLAUDE.md).
		writeErr(w, http.StatusGone, "the shared item is no longer available")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"mode":      link.Mode,
		"entry":     entry,
		"spaceName": sp.Name,
		"expiresAt": link.ExpiresAt,
	})
}

func (s *Server) handlePublicList(w http.ResponseWriter, r *http.Request) {
	var req publicRequest
	decodeJSON(r, &req)

	link, ok := s.resolveLink(w, r, req.Password)
	if !ok {
		return
	}
	if link.Mode == share.ModeDrop {
		writeErr(w, http.StatusForbidden, "this link does not allow browsing")
		return
	}

	target, err := resolveTarget(link, req.Path)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid path")
		return
	}

	entries, err := s.files.List(r.Context(), link.SpaceID, target)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": req.Path, "entries": entries})
}

func (s *Server) handlePublicDownload(w http.ResponseWriter, r *http.Request) {
	// A download must be a GET so it works from a plain link, so the password
	// arrives as a query parameter here. Documented tradeoff: the URL may be
	// logged by intermediaries, which is why the token itself is single-purpose
	// and revocable.
	link, ok := s.resolveLink(w, r, r.URL.Query().Get("password"))
	if !ok {
		return
	}
	if link.Mode == share.ModeDrop {
		writeErr(w, http.StatusForbidden, "this link does not allow downloads")
		return
	}

	target, err := resolveTarget(link, r.URL.Query().Get("path"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid path")
		return
	}

	entry, err := s.files.Stat(r.Context(), link.SpaceID, target)
	if err != nil {
		writeErr(w, http.StatusGone, "the shared item is no longer available")
		return
	}
	if entry.IsDir {
		writeErr(w, http.StatusBadRequest, "that path is a folder; use the zip endpoint")
		return
	}

	// Count the download before serving. Counting afterwards would let an
	// aborted transfer be retried indefinitely against a limited link.
	if err := s.links.RecordDownload(r.Context(), link.ID); err != nil {
		writeErr(w, http.StatusGone, "this link has reached its download limit")
		return
	}

	rc, _, err := s.files.Open(r.Context(), link.SpaceID, target, 0, -1)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	defer rc.Close()

	s.serveContent(w, r, entry, rc, r.URL.Query().Get("inline") == "1")
}

func (s *Server) handlePublicZip(w http.ResponseWriter, r *http.Request) {
	link, ok := s.resolveLink(w, r, r.URL.Query().Get("password"))
	if !ok {
		return
	}
	if link.Mode == share.ModeDrop {
		writeErr(w, http.StatusForbidden, "this link does not allow downloads")
		return
	}

	target, err := resolveTarget(link, r.URL.Query().Get("path"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid path")
		return
	}
	if err := s.links.RecordDownload(r.Context(), link.ID); err != nil {
		writeErr(w, http.StatusGone, "this link has reached its download limit")
		return
	}

	filename := files.ZipFilename(path.Base(target), []string{target})
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", contentDisposition(filename, false))
	w.WriteHeader(http.StatusOK)

	if err := s.files.StreamZip(r.Context(), w, link.SpaceID, []string{target}); err != nil {
		s.log.Error("public zip stream failed", "link", link.ID, "error", err)
	}
}

// handlePublicUpload accepts a file through a drop link.
func (s *Server) handlePublicUpload(w http.ResponseWriter, r *http.Request) {
	link, ok := s.resolveLink(w, r, r.URL.Query().Get("password"))
	if !ok {
		return
	}
	if link.Mode != share.ModeDrop {
		writeErr(w, http.StatusForbidden, "this link does not accept uploads")
		return
	}

	name := r.URL.Query().Get("name")
	if name == "" {
		writeErr(w, http.StatusBadRequest, "a file name is required")
		return
	}
	// A single component only: a contributor must not be able to place files
	// anywhere but the drop folder itself.
	target, err := vfs.Join(link.Path, name)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid file name")
		return
	}

	// Never overwrite through a drop link. Two contributors uploading
	// "scan.pdf" must both keep their file.
	if existing, err := s.files.Stat(r.Context(), link.SpaceID, target); err == nil && !existing.IsDir {
		target = s.uniquePublicName(r.Context(), link.SpaceID, target)
	}

	defer r.Body.Close()
	entry, err := s.files.Write(r.Context(), link.SpaceID, target, r.Body, "")
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}

	// Tell the person who created the drop link that something arrived. The
	// contributor is anonymous by design, so there is no actor.
	if owner, err := s.auth.GetUser(r.Context(), link.CreatedBy); err == nil {
		s.notify.Notify(r.Context(), notify.Event{
			UserID: owner.ID, Kind: notify.KindDropUpload,
			SpaceID: link.SpaceID, Path: link.Path,
			Detail: entry.Name, Email: owner.Email,
		})
	}

	// Report only the name back. Echoing the full path would tell a contributor
	// where in the space they are writing.
	writeJSON(w, http.StatusCreated, map[string]any{
		"name": entry.Name,
		"size": entry.Size,
	})
}

// uniquePublicName finds a free name next to target, so two contributors
// uploading "scan.pdf" through one drop link both keep their file.
func (s *Server) uniquePublicName(ctx context.Context, spaceID, target string) string {
	ext := path.Ext(target)
	base := strings.TrimSuffix(target, ext)
	for i := 2; i < 1000; i++ {
		candidate := fmt.Sprintf("%s (%d)%s", base, i, ext)
		if _, err := s.files.Stat(ctx, spaceID, candidate); err != nil {
			return candidate
		}
	}
	return fmt.Sprintf("%s (%s)%s", base, auth.NewID()[:6], ext)
}
