package mcpserver

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/greenlogles/fileyard/internal/disk"
	"github.com/greenlogles/fileyard/internal/files"
	"github.com/greenlogles/fileyard/internal/mcpauth"
	"github.com/greenlogles/fileyard/internal/quota"
	"github.com/greenlogles/fileyard/internal/space"
	"github.com/greenlogles/fileyard/internal/storage"
	"github.com/greenlogles/fileyard/internal/vfs"
)

// BinaryUploadLimit bounds a single upload independently of the ordinary
// server upload limit (which may be unlimited). Existing quota and upload
// limits still apply. Downloads stream without buffering whole files.
const BinaryUploadLimit int64 = 64 << 20

var errBinaryBody = errors.New("binary upload body differs from Content-Length")

// handleBinaryFile is reachable only through the same authenticate middleware
// used for MCP JSON-RPC. The token's resource is still /mcp, not a REST API
// token, and each transfer rechecks the connection's live path grant.
func (s *Service) handleBinaryFile(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	switch r.Method {
	case http.MethodGet, http.MethodPut:
	default:
		w.Header().Set("Allow", "GET, PUT")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(query) != 2 || len(query["spaceId"]) != 1 || len(query["path"]) != 1 ||
		query.Get("spaceId") == "" || len(query.Get("spaceId")) > 128 || !utf8.ValidString(query.Get("path")) {
		http.Error(w, "expected one spaceId and path query parameter", http.StatusBadRequest)
		return
	}
	spaceID := query.Get("spaceId")
	clean, err := vfs.CleanPath(query.Get("path"))
	if err != nil || clean == "" {
		http.Error(w, "invalid file path", http.StatusBadRequest)
		return
	}
	principal, err := principalFrom(r.Context())
	if err != nil {
		s.unauthorized(w, "invalid_token")
		return
	}
	if err := s.auth.AuthorizePath(r.Context(), principal, spaceID, clean, r.Method == http.MethodPut); err != nil {
		if errors.Is(err, mcpauth.ErrInsufficient) {
			http.Error(w, "MCP connection does not grant this access", http.StatusForbidden)
		} else {
			http.Error(w, "unable to authorize transfer", http.StatusInternalServerError)
		}
		return
	}

	if r.Method == http.MethodGet {
		s.binaryDownload(w, r, spaceID, clean)
	} else {
		s.binaryUpload(w, r, spaceID, clean)
	}
}

// binaryETag accepts the raw opaque ETag returned by MCP stat_file or the
// quoted HTTP ETag header. It rejects weak validators, wildcards and lists:
// a client must identify exactly one previously observed version.
func binaryETag(v string) (string, bool) {
	v = strings.TrimSpace(v)
	if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
		v = v[1 : len(v)-1]
	}
	if v == "" || strings.HasPrefix(v, "W/") || strings.ContainsAny(v, "\",*\\") {
		return "", false
	}
	for _, c := range v {
		if c < 0x21 || c > 0x7e {
			return "", false
		}
	}
	return v, true
}

func (s *Service) binaryDownload(w http.ResponseWriter, r *http.Request, spaceID, clean string) {
	var expected string
	if values := r.Header.Values("If-Match"); len(values) > 0 {
		var ok bool
		if len(values) == 1 {
			expected, ok = binaryETag(values[0])
		}
		if !ok {
			http.Error(w, "If-Match must identify one exact ETag", http.StatusBadRequest)
			return
		}
	}
	reader, entry, err := s.files.Open(r.Context(), spaceID, clean, 0, -1)
	if err != nil {
		binaryError(w, err)
		return
	}
	defer reader.Close()
	if expected != "" && expected != entry.ETag {
		http.Error(w, "file version changed", http.StatusPreconditionFailed)
		return
	}
	// Open stats before opening the backend. Recheck before sending headers
	// to catch replacement between that stat and open. Clients handling
	// publishing manifests should independently verify the content hash.
	current, err := s.files.Stat(r.Context(), spaceID, clean)
	if err != nil {
		binaryError(w, err)
		return
	}
	if current.ETag != entry.ETag || current.IsDir {
		http.Error(w, "file version changed", http.StatusPreconditionFailed)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", "attachment")
	w.Header().Set("ETag", strconv.Quote(entry.ETag))
	w.Header().Set("Content-Length", strconv.FormatInt(entry.Size, 10))
	w.WriteHeader(http.StatusOK)
	// Never send beyond the declared length; if an underlying stream is
	// interrupted the client sees a short body, not a successful larger file.
	_, _ = io.CopyN(w, reader, entry.Size)
}

func (s *Service) binaryUpload(w http.ResponseWriter, r *http.Request, spaceID, clean string) {
	match, none := r.Header.Values("If-Match"), r.Header.Values("If-None-Match")
	if len(match) == 0 && len(none) == 0 {
		http.Error(w, "upload requires If-None-Match: * or an exact If-Match", http.StatusPreconditionRequired)
		return
	}
	var expected string
	var create, ok bool
	if len(match) == 1 && len(none) == 0 {
		expected, ok = binaryETag(match[0])
	} else if len(match) == 0 && len(none) == 1 && strings.TrimSpace(none[0]) == "*" {
		create, ok = true, true
	}
	if !ok {
		http.Error(w, "invalid upload precondition", http.StatusBadRequest)
		return
	}
	if r.ContentLength < 0 {
		http.Error(w, "Content-Length is required", http.StatusLengthRequired)
		return
	}
	if r.ContentLength > BinaryUploadLimit {
		http.Error(w, "binary upload exceeds 64 MiB", http.StatusRequestEntityTooLarge)
		return
	}
	// FileYard stores exactly the bytes provided; no multipart parsing or
	// implicit decompression. Refuse a content-encoding to avoid ambiguity.
	if encoding := r.Header.Get("Content-Encoding"); encoding != "" && !strings.EqualFold(encoding, "identity") {
		http.Error(w, "unsupported content encoding", http.StatusUnsupportedMediaType)
		return
	}
	body := http.MaxBytesReader(w, r.Body, BinaryUploadLimit)
	defer body.Close()
	entry, err := s.files.WriteInExistingParent(r.Context(), spaceID, clean,
		&exactBinaryBody{r: body, remaining: r.ContentLength}, expected, create)
	if err != nil {
		binaryError(w, err)
		return
	}
	status := http.StatusOK
	if create {
		status = http.StatusCreated
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("ETag", strconv.Quote(entry.ETag))
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(entry)
}

// exactBinaryBody refuses both short and long bodies before the atomic writer
// publishes the file. Usually net/http enforces Content-Length itself.
type exactBinaryBody struct {
	r         io.Reader
	remaining int64
}

func (b *exactBinaryBody) Read(p []byte) (int, error) {
	if b.remaining == 0 {
		var extra [1]byte
		n, err := b.r.Read(extra[:])
		if n > 0 {
			return 0, errBinaryBody
		}
		return 0, err
	}
	if int64(len(p)) > b.remaining {
		p = p[:b.remaining]
	}
	n, err := b.r.Read(p)
	b.remaining -= int64(n)
	if err == io.EOF && b.remaining != 0 {
		return n, errBinaryBody
	}
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return n, errBinaryBody
	}
	// Do not pass EOF along with the final bytes: another read must check
	// that the stream really ended at the declared boundary.
	if err == io.EOF && n > 0 {
		err = nil
	}
	return n, err
}

func binaryError(w http.ResponseWriter, err error) {
	var limit *http.MaxBytesError
	switch {
	case errors.Is(err, files.ErrConflict), errors.Is(err, files.ErrExists):
		http.Error(w, "file version changed or destination already exists", http.StatusPreconditionFailed)
	case errors.Is(err, files.ErrNotFound), errors.Is(err, space.ErrNotFound), errors.Is(err, storage.ErrNotFound), errors.Is(err, fs.ErrNotExist):
		http.Error(w, "file or parent not found", http.StatusNotFound)
	case errors.Is(err, files.ErrIsDir), errors.Is(err, storage.ErrNotDir), errors.Is(err, errBinaryBody):
		http.Error(w, "invalid file path or body", http.StatusBadRequest)
	case errors.Is(err, space.ErrForbidden), errors.Is(err, storage.ErrReadOnly):
		http.Error(w, "access forbidden", http.StatusForbidden)
	case errors.Is(err, files.ErrTooLarge), errors.As(err, &limit):
		http.Error(w, "file is too large", http.StatusRequestEntityTooLarge)
	case errors.Is(err, quota.ErrExceeded):
		http.Error(w, "storage quota exceeded", http.StatusInsufficientStorage)
	case disk.IsFull(err):
		http.Error(w, disk.ErrFull.Error(), http.StatusInsufficientStorage)
	default:
		http.Error(w, "transfer failed", http.StatusInternalServerError)
	}
}
