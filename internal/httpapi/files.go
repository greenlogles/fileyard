package httpapi

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/greenlogles/fileyard/internal/files"
	"github.com/greenlogles/fileyard/internal/index"
	"github.com/greenlogles/fileyard/internal/space"
	"github.com/greenlogles/fileyard/internal/storage"
	"github.com/greenlogles/fileyard/internal/thumb"
	"github.com/greenlogles/fileyard/internal/vfs"
)

// authorize resolves the caller's role at a path and checks it against need.
// Every file handler starts here: authorization is re-derived per request, never
// carried over from a previous one.
func (s *Server) authorize(r *http.Request, need space.Role) (spaceID, filePath string, err error) {
	u := userFrom(r.Context())
	spaceID = r.PathValue("id")
	filePath = r.URL.Query().Get("path")

	if _, err = s.spaces.Require(r.Context(), u.ID, spaceID, filePath, need); err != nil {
		return "", "", err
	}
	return spaceID, filePath, nil
}

func (s *Server) handleList(w http.ResponseWriter, r *http.Request) {
	spaceID, dir, err := s.authorize(r, space.RoleViewer)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	page, err := s.files.ListPage(r.Context(), spaceID, dir, r.URL.Query().Get("cursor"), limit)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"path":       dir,
		"entries":    page.Entries,
		"total":      page.Total,
		"nextCursor": page.NextCursor,
	})
}

func (s *Server) handleDownload(w http.ResponseWriter, r *http.Request) {
	spaceID, filePath, err := s.authorize(r, space.RoleViewer)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}

	entry, err := s.files.Stat(r.Context(), spaceID, filePath)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	if entry.IsDir {
		writeErr(w, http.StatusBadRequest, "that path is a directory; use the zip endpoint")
		return
	}

	rc, _, err := s.files.Open(r.Context(), spaceID, filePath, 0, -1)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	defer rc.Close()

	inline := r.URL.Query().Get("inline") == "1"
	s.serveContent(w, r, entry, rc, inline)
}

// serveContent streams a file with range support, which is what makes the video
// player able to seek without downloading the whole file first.
func (s *Server) serveContent(w http.ResponseWriter, r *http.Request, entry *files.Entry,
	rc io.Reader, inline bool) {

	h := w.Header()
	h.Set("ETag", `"`+entry.ETag+`"`)
	h.Set("Accept-Ranges", "bytes")
	h.Set("Last-Modified", entry.ModTime.UTC().Format(http.TimeFormat))

	contentType := "application/octet-stream"
	if inline {
		if ct, ok := files.InlineContentType(entry.Ext); ok {
			contentType = ct
		} else {
			inline = false
		}
	}
	h.Set("Content-Type", contentType)
	h.Set("Content-Disposition", contentDisposition(entry.Name, inline))
	// The viewer shows a PDF in an iframe of the browser's own reader. A PDF
	// runs no script in this origin, so letting this origin -- and only this
	// origin -- frame it gives an attacker nothing the deny was guarding.
	if inline && entry.Ext == "pdf" {
		h.Set("Content-Security-Policy", contentSecurityPolicy("'self'"))
		h.Set("X-Frame-Options", "SAMEORIGIN")
	}
	if inline && files.NeedsSandbox(entry.Ext) {
		h.Set("Content-Security-Policy", files.SandboxPolicy)
	}

	// Private: a shared cache must not serve one user's file to another.
	h.Set("Cache-Control", "private, max-age=0, must-revalidate")

	if match := r.Header.Get("If-None-Match"); match != "" && strings.Contains(match, entry.ETag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	if rs, ok := rc.(io.ReadSeeker); ok {
		// ServeContent handles Range, If-Range, and 206 responses correctly;
		// reimplementing that is a reliable source of subtle bugs.
		http.ServeContent(w, r, entry.Name, entry.ModTime, rs)
		return
	}
	h.Set("Content-Length", strconv.FormatInt(entry.Size, 10))
	io.Copy(w, rc)
}

// contentDisposition encodes the filename twice: a sanitized ASCII form for old
// clients and an RFC 5987 UTF-8 form for everything else, so a file named
// "résumé.pdf" downloads under its own name.
func contentDisposition(name string, inline bool) string {
	kind := "attachment"
	if inline {
		kind = "inline"
	}
	ascii := strings.Map(func(r rune) rune {
		if r < 32 || r > 126 || r == '"' || r == '\\' {
			return '_'
		}
		return r
	}, name)
	return fmt.Sprintf(`%s; filename="%s"; filename*=UTF-8''%s`,
		kind, ascii, url.PathEscape(name))
}

func (s *Server) handleUpload(w http.ResponseWriter, r *http.Request) {
	spaceID, filePath, err := s.authorize(r, space.RoleEditor)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	defer r.Body.Close()

	// If-Match carries the etag the client last saw, turning a blind overwrite
	// into a detected conflict.
	expected := strings.Trim(r.Header.Get("If-Match"), `"`)

	// onConflict=fork is the deliberate resolution step: the client has already
	// been refused once, has seen what the server holds, and is saying "keep
	// both". It is never the default -- a client that has not been told there is
	// a conflict must not silently produce a second copy of the file.
	if r.URL.Query().Get("onConflict") == "fork" {
		entry, err := s.files.Fork(r.Context(), spaceID, filePath, r.Body,
			r.URL.Query().Get("device"))
		if err != nil {
			s.writeServiceErr(w, r, err)
			return
		}
		writeJSON(w, http.StatusCreated, entry)
		return
	}

	// If-None-Match: * is create-only. The note editor uploads an image under a
	// name it believes is free; without this, a file that appeared since it
	// listed the folder would be replaced rather than refused.
	var entry *files.Entry
	if strings.TrimSpace(r.Header.Get("If-None-Match")) == "*" {
		entry, err = s.files.WriteNew(r.Context(), spaceID, filePath, r.Body)
	} else {
		entry, err = s.files.Write(r.Context(), spaceID, filePath, r.Body, expected)
	}
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, entry)
}

// handleHashes returns the content hashes already known for a set of paths.
//
// Cache-only, and a POST because the path list can be long. A sync client leads
// with this to find what it can settle for free, then asks GET .../hash for the
// gaps among files it actually intends to transfer -- that one computes, and so
// is one file at a time by design.
func (s *Server) handleHashes(w http.ResponseWriter, r *http.Request) {
	spaceID := r.PathValue("id")
	if _, err := s.spaces.Require(r.Context(), userFrom(r.Context()).ID, spaceID, "", space.RoleViewer); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	var req struct {
		Paths []string `json:"paths"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	const maxPaths = 5000
	if len(req.Paths) > maxPaths {
		writeErr(w, http.StatusBadRequest, "too many paths in one request")
		return
	}

	hashes, err := s.files.Hashes(r.Context(), spaceID, req.Paths)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"algorithm": index.HashAlgorithm,
		"hashes":    hashes,
	})
}

// handleHash returns one file's content hash, computing it if it is not cached.
//
// Separate from the batch above because this one may read the whole file. A
// client asks for it when it is about to transfer that file and needs to know
// whether it really has to.
func (s *Server) handleHash(w http.ResponseWriter, r *http.Request) {
	spaceID, filePath, err := s.authorize(r, space.RoleViewer)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	sum, err := s.files.Hash(r.Context(), spaceID, filePath)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"path":      filePath,
		"algorithm": index.HashAlgorithm,
		"hash":      sum,
	})
}

func (s *Server) handleMkdir(w http.ResponseWriter, r *http.Request) {
	spaceID, dirPath, err := s.authorize(r, space.RoleEditor)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	entry, err := s.files.Mkdir(r.Context(), spaceID, dirPath)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, entry)
}

func (s *Server) handleMove(w http.ResponseWriter, r *http.Request) {
	var req struct {
		From string `json:"from"`
		To   string `json:"to"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	u := userFrom(r.Context())
	spaceID := r.PathValue("id")

	// Both ends need write permission: a folder grant on the destination alone
	// would otherwise let someone move files out of a folder they can only read.
	if _, err := s.spaces.Require(r.Context(), u.ID, spaceID, req.From, space.RoleEditor); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	if _, err := s.spaces.Require(r.Context(), u.ID, spaceID, req.To, space.RoleEditor); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}

	entry, err := s.files.Move(r.Context(), spaceID, req.From, req.To)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, entry)
}

func (s *Server) handleCopy(w http.ResponseWriter, r *http.Request) {
	var req struct {
		From string `json:"from"`
		To   string `json:"to"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	u := userFrom(r.Context())
	spaceID := r.PathValue("id")

	if _, err := s.spaces.Require(r.Context(), u.ID, spaceID, req.From, space.RoleViewer); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	if _, err := s.spaces.Require(r.Context(), u.ID, spaceID, req.To, space.RoleEditor); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}

	entry, err := s.files.Copy(r.Context(), spaceID, req.From, req.To)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, entry)
}

func (s *Server) handleDelete(w http.ResponseWriter, r *http.Request) {
	spaceID, filePath, err := s.authorize(r, space.RoleEditor)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	u := userFrom(r.Context())

	expected := strings.Trim(r.Header.Get("If-Match"), `"`)
	item, err := s.trash.DeleteIfMatch(r.Context(), spaceID, filePath, u.ID, expected)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) handleZip(w http.ResponseWriter, r *http.Request) {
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

	// Authorize every path before a single byte is written: once the archive
	// starts streaming, the status code is already sent and a refusal cannot be
	// communicated.
	for _, p := range req.Paths {
		if _, err := s.spaces.Require(r.Context(), u.ID, spaceID, p, space.RoleViewer); err != nil {
			s.writeServiceErr(w, r, err)
			return
		}
	}

	sp, err := s.spaces.Get(r.Context(), spaceID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}

	filename := files.ZipFilename(sp.Name, req.Paths)
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", contentDisposition(filename, false))
	// No Content-Length: the size is unknowable without building the archive
	// first, so the browser shows no progress bar.
	w.WriteHeader(http.StatusOK)

	if err := s.files.StreamZip(r.Context(), w, spaceID, req.Paths); err != nil {
		// Headers are long gone; the client sees a truncated archive, which
		// every zip tool reports as corrupt. Log it and move on.
		s.log.Error("zip stream failed", "space", spaceID, "error", err)
	}
}

func (s *Server) handleThumb(w http.ResponseWriter, r *http.Request) {
	spaceID, filePath, err := s.authorize(r, space.RoleViewer)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}

	size := thumb.SizeSmall
	if r.URL.Query().Get("size") == "large" {
		size = thumb.SizeLarge
	}

	entry, err := s.files.Stat(r.Context(), spaceID, filePath)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	// entry.Thumb, not CanThumbnail: it is also off for a space whose attach
	// entry turned thumbnails off.
	if entry.IsDir || !entry.Thumb {
		msg := "no thumbnail available for this format"
		if !s.spaces.Thumbnails(spaceID) {
			msg = "thumbnails are turned off for this space"
		}
		writeErr(w, http.StatusUnsupportedMediaType, msg)
		return
	}

	backend, err := s.spaces.Backend(r.Context(), spaceID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	openSource := func(offset, length int64) (io.ReadCloser, error) {
		src, _, err := s.files.Open(r.Context(), spaceID, filePath, offset, length)
		return src, err
	}
	var rc io.ReadCloser
	if tree, ok := backend.(storage.RootedLocalTree); ok && !storage.ExternalScratch(backend) {
		root, rootErr := tree.OpenRoot()
		if rootErr != nil {
			s.writeServiceErr(w, r, rootErr)
			return
		}
		defer root.Close()
		cachePath := thumb.CachePath(vfs.SidecarDir, entry.Path, entry.ETag, size)
		rc, err = s.thumbs.GetRooted(r.Context(), root, filepath.FromSlash(cachePath), size, entry.Size, openSource)
	} else {
		cachePath := thumb.CachePath(backend.LocalScratch(), entry.Path, entry.ETag, size)
		rc, err = s.thumbs.Get(r.Context(), cachePath, size, entry.Size, openSource)
	}
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	defer rc.Close()

	// The cache key includes the etag, so a thumbnail at this URL can never
	// become stale: a changed file yields a different etag and a different URL.
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	w.Header().Set("ETag", `"`+entry.ETag+`-`+strconv.Itoa(int(size))+`"`)
	io.Copy(w, rc)
}

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	query := r.URL.Query().Get("q")
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))

	// Build the searchable set from what this user can actually reach, so a
	// search can never surface a filename from someone else's space.
	spaces, err := s.spaces.ListForUser(r.Context(), u.ID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	ids := make([]string, 0, len(spaces))
	for _, sp := range spaces {
		ids = append(ids, sp.ID)
	}
	grants, err := s.spaces.ListGrantsForUser(r.Context(), u.ID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	granted := map[string][]string{}
	for _, g := range grants {
		if !contains(ids, g.SpaceID) {
			ids = append(ids, g.SpaceID)
		}
		granted[g.SpaceID] = append(granted[g.SpaceID], g.Path)
	}

	hits, err := s.idx.Search(r.Context(), ids, query, limit)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	if s.content != nil {
		inText, err := s.content.ContentHits(r.Context(), ids, query, limit)
		if err != nil {
			s.writeServiceErr(w, r, err)
			return
		}
		hits = mergeContentHits(hits, inText)
	}

	// A grant covers one subtree, not the whole space. Filter hits from
	// grant-only spaces down to the granted paths, or a search would leak the
	// names of everything else in that space.
	memberOf := map[string]bool{}
	for _, sp := range spaces {
		memberOf[sp.ID] = true
	}
	filtered := hits[:0]
	for _, h := range hits {
		if memberOf[h.SpaceID] {
			filtered = append(filtered, h)
			continue
		}
		for _, prefix := range granted[h.SpaceID] {
			if prefix == "" || h.Path == prefix || strings.HasPrefix(h.Path, prefix+"/") {
				filtered = append(filtered, h)
				break
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{"query": query, "hits": filtered,
		"contentSearched": s.content.IndexesContent()})
}

// mergeContentHits appends text matches after name matches, skipping files
// already found by name: a file called invoice.pdf that also mentions
// "invoice" is a name match, and listing it twice helps nobody.
func mergeContentHits(byName, byText []index.SearchHit) []index.SearchHit {
	if len(byText) == 0 {
		return byName
	}
	seen := make(map[string]bool, len(byName))
	for _, h := range byName {
		seen[h.ID] = true
	}
	for _, h := range byText {
		if !seen[h.ID] {
			byName = append(byName, h)
		}
	}
	return byName
}

func contains(haystack []string, needle string) bool {
	for _, h := range haystack {
		if h == needle {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------- uploads

func (s *Server) handleCreateUpload(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
		Size int64  `json:"size"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	u := userFrom(r.Context())
	spaceID := r.PathValue("id")

	if _, err := s.spaces.Require(r.Context(), u.ID, spaceID, req.Path, space.RoleEditor); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	up, err := s.uploads.Create(r.Context(), spaceID, req.Path, u.ID, req.Size)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, up)
}

func (s *Server) handleGetUpload(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	up, err := s.uploads.Get(r.Context(), r.PathValue("uploadId"), u.ID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, up)
}

func (s *Server) handleUploadChunk(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	offset, err := strconv.ParseInt(r.Header.Get("Upload-Offset"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "missing or invalid Upload-Offset header")
		return
	}
	defer r.Body.Close()

	up, err := s.uploads.WriteChunk(r.Context(), r.PathValue("uploadId"), u.ID, offset, r.Body)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	w.Header().Set("Upload-Offset", strconv.FormatInt(up.Received, 10))
	writeJSON(w, http.StatusOK, up)
}

func (s *Server) handleCompleteUpload(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	entry, err := s.uploads.Complete(r.Context(), r.PathValue("uploadId"), u.ID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, entry)
}

func (s *Server) handleAbortUpload(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	if err := s.uploads.Abort(r.Context(), r.PathValue("uploadId"), u.ID); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---------------------------------------------------------------- trash

func (s *Server) handleListTrash(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	spaceID := r.PathValue("id")
	if _, err := s.spaces.Require(r.Context(), u.ID, spaceID, "", space.RoleEditor); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	items, err := s.trash.List(r.Context(), spaceID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleRestore(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	spaceID := r.PathValue("id")
	if _, err := s.spaces.Require(r.Context(), u.ID, spaceID, "", space.RoleEditor); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	entry, err := s.trash.Restore(r.Context(), spaceID, r.PathValue("itemId"))
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, entry)
}

func (s *Server) handlePurgeTrashItem(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	spaceID := r.PathValue("id")
	if _, err := s.spaces.Require(r.Context(), u.ID, spaceID, "", space.RoleEditor); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	if err := s.trash.Purge(r.Context(), spaceID, r.PathValue("itemId")); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleEmptyTrash(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	spaceID := r.PathValue("id")
	if _, err := s.spaces.Require(r.Context(), u.ID, spaceID, "", space.RoleManager); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	if err := s.trash.Empty(r.Context(), spaceID); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func parentOf(p string) string {
	d := path.Dir(p)
	if d == "." {
		return ""
	}
	return d
}

// handleChanges serves the change journal for a space.
//
// This is the endpoint a sync client lives on: it walks the tree once for its
// initial state, then follows changes from the cursor it is given. `since=0`
// deliberately returns no history, only the current cursor, because replaying
// every change since the space was created tells a new client nothing its
// initial walk did not.
func (s *Server) handleChanges(w http.ResponseWriter, r *http.Request) {
	spaceID := r.PathValue("id")
	if _, err := s.spaces.Require(r.Context(), userFrom(r.Context()).ID, spaceID, "", space.RoleViewer); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}

	// An absent cursor means "from now"; a cursor of 0 means "everything you
	// still have". They are different questions, and collapsing them would
	// leave a client that starts against an empty space polling forever with
	// since=0 and never being told about anything.
	since := index.FromNow
	if raw := r.URL.Query().Get("since"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 0 {
			writeErr(w, http.StatusBadRequest, "since must be a non-negative sequence number")
			return
		}
		since = n
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))

	feed, err := s.idx.Changes(r.Context(), spaceID, since, limit)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, feed)
}
