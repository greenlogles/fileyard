package receiver

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/greenlogles/fileyard/internal/auth"
)

// Prefix is the URL path slots are served under.
const Prefix = "/restic"

const mimeV2 = "application/vnd.x.restic.rest.v2"

// maxBlob is far above what restic writes: packs are at most 128 MiB.
const maxBlob = 1 << 30

var nameRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

func validType(t string) bool {
	switch t {
	case "data", "keys", "locks", "snapshots", "index":
		return true
	}
	return false
}

// blobPath is restic's own layout, in which data is spread over 256 folders.
func blobPath(kind, name string) string {
	if kind == "data" {
		return repoDir + "/data/" + name[:2] + "/" + name
	}
	return repoDir + "/" + kind + "/" + name
}

// ServeHTTP implements https://restic.readthedocs.io, "REST Backend".
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	user, pass, ok := r.BasicAuth()
	rest, found := strings.CutPrefix(r.URL.Path, Prefix+"/")
	parts := strings.Split(rest, "/")
	var sl *Slot
	if ok && found && parts[0] == user {
		sl, ok = s.authenticate(r.Context(), user, pass)
	} else {
		ok = false
	}
	if !ok {
		w.Header().Set("WWW-Authenticate", `Basic realm="FileYard backup", charset="UTF-8"`)
		http.Error(w, "authentication required", http.StatusUnauthorized)
		return
	}
	root, err := s.open(sl.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer root.Close()

	switch parts = parts[1:]; {
	case len(parts) == 0 || (len(parts) == 1 && parts[0] == ""):
		s.serveRepo(w, r, root)
	case len(parts) == 1 && parts[0] == "config":
		s.serveBlob(w, r, sl, root, "config", "")
	case len(parts) == 2 && validType(parts[0]) && parts[1] == "":
		s.serveList(w, r, root, parts[0])
	case len(parts) == 2 && validType(parts[0]) && nameRE.MatchString(parts[1]):
		s.serveBlob(w, r, sl, root, parts[0], parts[1])
	default:
		http.Error(w, "not found", http.StatusNotFound)
	}
}

func (s *Service) fail(w http.ResponseWriter, err error) {
	if errors.Is(err, fs.ErrNotExist) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	s.log.Error("backup slot request failed", "error", err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}

func (s *Service) serveRepo(w http.ResponseWriter, r *http.Request, root *os.Root) {
	switch {
	case r.Method == http.MethodPost && r.URL.Query().Get("create") == "true":
		for _, d := range []string{"data", "keys", "locks", "snapshots", "index"} {
			if err := root.MkdirAll(repoDir+"/"+d, 0o700); err != nil {
				s.fail(w, err)
				return
			}
		}
	case r.Method == http.MethodDelete:
		http.Error(w, "the owner of this server removes a whole backup", http.StatusForbidden)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Service) serveList(w http.ResponseWriter, r *http.Request, root *os.Root, kind string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	type item struct {
		Name string `json:"name"`
		Size int64  `json:"size"`
	}
	items, names := []item{}, []string{}
	err := fs.WalkDir(root.FS(), repoDir+"/"+kind, func(_ string, e fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || !e.Type().IsRegular() || !nameRE.MatchString(e.Name()) {
			return err
		}
		fi, err := e.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		items, names = append(items, item{e.Name(), fi.Size()}), append(names, e.Name())
		return nil
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	var body any = names
	w.Header().Set("Content-Type", "application/vnd.x.restic.rest.v1")
	if r.Header.Get("Accept") == mimeV2 {
		body = items
		w.Header().Set("Content-Type", mimeV2)
	}
	if err := json.NewEncoder(w).Encode(body); err != nil {
		return
	}
}

func (s *Service) serveBlob(w http.ResponseWriter, r *http.Request, sl *Slot, root *os.Root, kind, name string) {
	p := repoDir + "/config"
	if kind != "config" {
		p = blobPath(kind, name)
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		f, err := root.Open(p)
		if err != nil {
			s.fail(w, err)
			return
		}
		defer f.Close()
		fi, err := f.Stat()
		if err != nil {
			s.fail(w, err)
			return
		}
		// Set first: ServeContent would otherwise guess from the bytes, and a
		// guess must never make something here render in a browser.
		w.Header().Set("Content-Type", "application/octet-stream")
		http.ServeContent(w, r, "", fi.ModTime(), f)
	case http.MethodPost:
		s.store(w, r, sl, root, kind, name, p)
	case http.MethodDelete:
		if kind == "config" {
			http.Error(w, "the configuration cannot be deleted", http.StatusForbidden)
			return
		}
		if err := s.hold(sl, root, kind, name); err != nil {
			s.fail(w, err)
		}
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// store receives one file. It is written aside, checked against its name and
// renamed into place, and never replaces anything.
func (s *Service) store(w http.ResponseWriter, r *http.Request, sl *Slot, root *os.Root, kind, name, p string) {
	size := r.ContentLength
	if size < 0 {
		http.Error(w, "a length is required", http.StatusLengthRequired)
		return
	}
	if size > maxBlob {
		http.Error(w, "file too large", http.StatusRequestEntityTooLarge)
		return
	}
	u := s.usageOf(sl.ID)
	u.mu.Lock()
	err := u.load(root)
	// Only bulk data is refused when full. A lock or an index is what restic
	// needs to purge, which is the way out of being full.
	full := err == nil && kind == "data" && u.stored+u.held+size > sl.LimitBytes
	if err == nil && !full {
		u.stored += size
	}
	u.mu.Unlock()
	if err != nil {
		s.fail(w, err)
		return
	}
	stored := false
	defer func() {
		if !full && !stored {
			u.mu.Lock()
			u.stored -= size
			u.mu.Unlock()
		}
	}()
	if !full && kind == "data" {
		if free, err := s.free(); err == nil && free-size < minFree {
			s.log.Warn("a received backup was refused: this server's disk is nearly full", "slot", sl.Name)
			http.Error(w, "the disk is nearly full", http.StatusForbidden)
			return
		}
	}
	if full {
		// 413 would say it better, but restic takes that for a passing fault
		// and retries for many minutes. It believes a 403.
		http.Error(w, "the space for this backup is used up", http.StatusForbidden)
		return
	}

	tmp := tmpDir + "/" + auth.NewID()
	defer root.Remove(tmp)
	sum, err := writeTemp(root, tmp, http.MaxBytesReader(w, r.Body, size), size, func(n int64) {
		// Any restic takes a lock, also one that only reads.
		if kind != "locks" {
			s.arrived(sl.ID, n)
		}
	})
	if errors.Is(err, errBody) {
		http.Error(w, "the upload was incomplete", http.StatusBadRequest)
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	// Names are the hash of the contents, so a damaged upload is caught here
	// and not at the next check, or at a restore.
	if kind != "config" && sum != name {
		http.Error(w, "the contents do not match the name", http.StatusBadRequest)
		return
	}
	if err := root.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		s.fail(w, err)
		return
	}
	// Checked and renamed under the lock, because rename would replace a file
	// that is already there. Only this process writes here.
	u.mu.Lock()
	_, err = root.Lstat(p)
	exists := err == nil
	if errors.Is(err, fs.ErrNotExist) {
		err = root.Rename(tmp, p)
		stored = err == nil
		if stored && kind != "locks" {
			u.last = s.now()
		}
	}
	u.mu.Unlock()
	switch {
	case err != nil:
		s.fail(w, err)
	case exists && kind == "config":
		http.Error(w, "a backup already exists here", http.StatusForbidden)
	}
	// Any other file that exists has the same bytes, sent again because the
	// first answer was lost. That is a success.
}

var errBody = errors.New("upload ended early")

func writeTemp(root *os.Root, tmp string, body io.Reader, size int64, progress func(n int64)) (string, error) {
	if err := root.MkdirAll(tmpDir, 0o700); err != nil {
		return "", err
	}
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	src := &bodyReader{r: body, progress: progress}
	n, err := io.Copy(io.MultiWriter(f, h), src)
	if src.failed || (err == nil && n != size) {
		return "", errBody
	}
	if err != nil {
		return "", fmt.Errorf("write upload: %w", err)
	}
	if err := f.Sync(); err != nil {
		return "", fmt.Errorf("sync upload: %w", err)
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("close upload: %w", err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// bodyReader tells a sender that went away from a disk that failed.
type bodyReader struct {
	r        io.Reader
	progress func(n int64)
	failed   bool
}

func (b *bodyReader) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if n > 0 {
		b.progress(int64(n))
	}
	if err != nil && err != io.EOF {
		b.failed = true
	}
	return n, err
}
