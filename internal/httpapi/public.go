package httpapi

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/files"
	"github.com/greenlogles/fileyard/internal/notify"
	"github.com/greenlogles/fileyard/internal/share"
	"github.com/greenlogles/fileyard/internal/vfs"
)

const (
	shareAccessCookie = "fileyard_share_access"
	shareAccessTTL    = time.Hour
)

// resolveLink authenticates a public request by token and password.
//
// Public endpoints are POST even when they only read, so the password travels
// in a body rather than a query string that would be written to every proxy and
// browser-history entry along the way.
func (s *Server) resolveLink(w http.ResponseWriter, r *http.Request, password string) (*share.Link, bool) {
	link, err := s.links.ResolveFrom(r.Context(), r.PathValue("token"), password, s.clientIP(r))
	if errors.Is(err, share.ErrNeedPassword) && password == "" {
		if linkID, ok := s.shareGrant(r); ok {
			link, err = s.links.ResolveGranted(r.Context(), r.PathValue("token"), linkID)
		}
	}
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
	if link.HasPassword && password != "" {
		s.setShareGrant(w, r, link)
	}
	return link, true
}

// A successful password check is exchanged for a short-lived, HttpOnly grant.
// Downloads must remain GETs for browser navigation, but putting the password
// in their query string would expose it to proxy logs and browser history.
func (s *Server) setShareGrant(w http.ResponseWriter, r *http.Request, link *share.Link) {
	expires := time.Now().Add(shareAccessTTL)
	if link.ExpiresAt != nil && link.ExpiresAt.Before(expires) {
		expires = *link.ExpiresAt
	}
	payload := link.ID + "." + strconv.FormatInt(expires.Unix(), 10)
	mac := hmac.New(sha256.New, s.shareGrantKey[:])
	mac.Write([]byte(payload))
	value := base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." +
		base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	http.SetCookie(w, &http.Cookie{
		Name:     shareAccessCookie,
		Value:    value,
		Path:     "/api/public/" + r.PathValue("token"),
		Expires:  expires,
		MaxAge:   max(1, int(time.Until(expires).Seconds())),
		HttpOnly: true,
		Secure:   s.secureCookie(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) shareGrant(r *http.Request) (string, bool) {
	cookie, err := r.Cookie(shareAccessCookie)
	if err != nil {
		return "", false
	}
	parts := strings.Split(cookie.Value, ".")
	if len(parts) != 2 {
		return "", false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return "", false
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", false
	}
	mac := hmac.New(sha256.New, s.shareGrantKey[:])
	mac.Write(payload)
	if !hmac.Equal(signature, mac.Sum(nil)) {
		return "", false
	}
	separator := strings.LastIndexByte(string(payload), '.')
	if separator < 1 {
		return "", false
	}
	expires, err := strconv.ParseInt(string(payload[separator+1:]), 10, 64)
	if err != nil || time.Now().Unix() >= expires {
		return "", false
	}
	return string(payload[:separator]), true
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

// publicPath rewrites a space path as one below the link's root. A visitor is
// given the shared item, not the names of the folders above it.
func publicPath(link *share.Link, p string) string {
	if link.Path == "" {
		return p
	}
	if p == link.Path {
		return ""
	}
	return strings.TrimPrefix(p, link.Path+"/")
}

type publicRequest struct {
	Password string `json:"password"`
	Path     string `json:"path"`
}

func (s *Server) handlePublicInfo(w http.ResponseWriter, r *http.Request) {
	var req publicRequest
	if err := decodeOptionalJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request")
		return
	}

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
	entry.Path = publicPath(link, entry.Path)

	writeJSON(w, http.StatusOK, map[string]any{
		"mode":      link.Mode,
		"entry":     entry,
		"spaceName": sp.Name,
		"expiresAt": link.ExpiresAt,
	})
}

func (s *Server) handlePublicList(w http.ResponseWriter, r *http.Request) {
	var req publicRequest
	if err := decodeOptionalJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request")
		return
	}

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
	for i := range entries {
		entries[i].Path = publicPath(link, entries[i].Path)
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": req.Path, "entries": entries})
}

func (s *Server) handlePublicDownload(w http.ResponseWriter, r *http.Request) {
	link, ok := s.resolveDownload(w, r)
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
	key := passKey{s.visitorID(w, r), r.PathValue("token"), r.URL.Query().Get("path")}
	pass, err := s.passes.take(key, link.ID, entry.ETag, entry.Size, func() error {
		return s.links.RecordDownload(r.Context(), link.ID)
	})
	if err != nil {
		writeErr(w, http.StatusGone, "this link has reached its download limit")
		return
	}

	rc, _, err := s.files.Open(r.Context(), link.SpaceID, target, 0, -1)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	defer rc.Close()

	out := w
	if pass != nil {
		out = &passWriter{ResponseWriter: w, passes: &s.passes, pass: pass}
	}
	s.serveContent(out, r, entry, rc, r.URL.Query().Get("inline") == "1")
}

func (s *Server) handlePublicZip(w http.ResponseWriter, r *http.Request) {
	link, ok := s.resolveLink(w, r, r.Header.Get("X-Share-Password"))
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
	link, ok := s.resolveLink(w, r, r.Header.Get("X-Share-Password"))
	if !ok {
		return
	}
	if link.Mode != share.ModeDrop {
		writeErr(w, http.StatusForbidden, "this link does not accept uploads")
		return
	}

	// A drop link writes without going through space.Require, so the
	// read-only check that covers every other write has to be made here.
	if s.spaces.ReadOnly(link.SpaceID) != "" {
		writeErr(w, http.StatusForbidden, "this space is read-only")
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

	if s.cfg.PublicUploadMaxBytes > 0 {
		r.Body = http.MaxBytesReader(w, r.Body, s.cfg.PublicUploadMaxBytes)
	}

	defer r.Body.Close()

	// WriteNew makes the absence check and publication one serialized
	// operation. A prior Stat followed by Write races two contributors with the
	// same name and lets the second silently replace the first.
	originalTarget := target
	var entry *files.Entry
	for attempt := 1; ; attempt++ {
		entry, err = s.files.WriteNew(r.Context(), link.SpaceID, target, r.Body)
		if !errors.Is(err, files.ErrExists) {
			break
		}
		target = nextPublicName(originalTarget, attempt+1)
	}
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeErr(w, http.StatusRequestEntityTooLarge, "file is too large")
		} else {
			s.writeServiceErr(w, r, err)
		}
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

// nextPublicName returns the nth readable alternative without probing first;
// WriteNew performs the actual atomic reservation.
func nextPublicName(target string, n int) string {
	ext := path.Ext(target)
	base := strings.TrimSuffix(target, ext)
	if n >= 1000 {
		return base + " (" + auth.NewID()[:12] + ")" + ext
	}
	return base + " (" + strconv.Itoa(n) + ")" + ext
}
