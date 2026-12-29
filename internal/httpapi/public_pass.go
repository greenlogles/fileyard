package httpapi

import (
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/share"
)

// A link's download limit counts one download per visitor per file per hour.
// Counting requests instead would let one video exhaust a link: a player asks
// for a new byte range on every seek.
const (
	visitorCookie      = "fileyard_share_visitor"
	downloadPassTTL    = time.Hour
	downloadPassCopies = 5     // bytes a pass covers, in multiples of the file
	maxDownloadPasses  = 10000 // memory bound; beyond it every request counts
)

var errPassSpent = errors.New("download pass is used up")

type passKey struct{ visitor, token, path string }

type downloadPass struct {
	linkID  string
	etag    string
	left    int64
	expires time.Time
}

// downloadPasses is in memory, like the rest of the one-replica state: after a
// restart the next request simply counts again.
type downloadPasses struct {
	mu sync.Mutex
	m  map[passKey]*downloadPass
}

// live returns the pass for key if it can still serve something. The caller
// holds mu.
func (p *downloadPasses) live(key passKey) *downloadPass {
	pass := p.m[key]
	if pass == nil || pass.left <= 0 || !time.Now().Before(pass.expires) {
		return nil
	}
	return pass
}

// linkID names the link a visitor already holds a pass on, for one file.
func (p *downloadPasses) linkID(key passKey) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if pass := p.live(key); pass != nil {
		return pass.linkID, true
	}
	return "", false
}

// take returns the visitor's pass for a file, calling count only when there is
// none. Both happen under one lock so that parallel range requests arriving
// together are one download. A nil pass with a nil error means the table is
// full: the download was counted and is served without one.
func (p *downloadPasses) take(key passKey, linkID, etag string, size int64, count func() error) (*downloadPass, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if pass := p.live(key); pass != nil && pass.linkID == linkID && pass.etag == etag {
		return pass, nil
	}
	if err := count(); err != nil {
		return nil, err
	}
	if p.m == nil {
		p.m = map[passKey]*downloadPass{}
	}
	if len(p.m) >= maxDownloadPasses {
		for k := range p.m {
			if p.live(k) == nil {
				delete(p.m, k)
			}
		}
		if len(p.m) >= maxDownloadPasses {
			return nil, nil
		}
	}
	pass := &downloadPass{
		linkID:  linkID,
		etag:    etag,
		left:    max(1, downloadPassCopies*size),
		expires: time.Now().Add(downloadPassTTL),
	}
	p.m[key] = pass
	return pass, nil
}

// passWriter charges a pass for the bytes actually sent. The range asked for
// would be the wrong measure: a player asks for "everything from here" and
// hangs up after a few seconds of it.
type passWriter struct {
	http.ResponseWriter
	passes *downloadPasses
	pass   *downloadPass
}

func (w *passWriter) Write(b []byte) (int, error) {
	w.passes.mu.Lock()
	ok := w.pass.left >= int64(len(b))
	if ok {
		w.pass.left -= int64(len(b))
	} else {
		w.pass.left = 0
	}
	w.passes.mu.Unlock()
	if !ok {
		return 0, errPassSpent
	}
	return w.ResponseWriter.Write(b)
}

// visitorID returns the random name this browser goes by on one link, issuing
// one if it has none. It grants nothing by itself: passes are looked up in the
// server's own table.
func (s *Server) visitorID(w http.ResponseWriter, r *http.Request) string {
	id := ""
	if c, err := r.Cookie(visitorCookie); err == nil && len(c.Value) == 32 {
		id = c.Value
	}
	if id == "" {
		id = auth.NewID()
	}
	http.SetCookie(w, &http.Cookie{
		Name:     visitorCookie,
		Value:    id,
		Path:     "/api/public/" + r.PathValue("token"),
		MaxAge:   int(downloadPassTTL.Seconds()),
		HttpOnly: true,
		Secure:   s.secureCookie(r),
		SameSite: http.SameSiteLaxMode,
	})
	return id
}

// resolveDownload is resolveLink for a file download. A visitor holding a pass
// for this file has already been authorized and counted, so neither the
// password nor a limit reached since then stops them; revocation, expiry and
// the creator's access still do.
func (s *Server) resolveDownload(w http.ResponseWriter, r *http.Request) (*share.Link, bool) {
	if c, err := r.Cookie(visitorCookie); err == nil {
		token := r.PathValue("token")
		key := passKey{c.Value, token, r.URL.Query().Get("path")}
		if linkID, ok := s.passes.linkID(key); ok {
			if link, err := s.links.ResolvePassed(r.Context(), token, linkID); err == nil {
				return link, true
			}
		}
	}
	return s.resolveLink(w, r, r.Header.Get("X-Share-Password"))
}
