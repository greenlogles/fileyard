package httpapi

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/config"
	"github.com/greenlogles/fileyard/internal/dbtest"
	"github.com/greenlogles/fileyard/internal/files"
	"github.com/greenlogles/fileyard/internal/index"
	"github.com/greenlogles/fileyard/internal/notify"
	"github.com/greenlogles/fileyard/internal/share"
	"github.com/greenlogles/fileyard/internal/space"
)

type publicEscapeFixture struct {
	h        http.Handler
	files    *files.Service
	spaces   *space.Service
	spaceID  string
	folder   string // token of a view link on "Shared"
	file     string // token of a view link on "Shared/a.txt"
	drop     string // token of a drop link on "Inbox"
	manager  string // token of a view link on "Shared" created by a manager
	managerU string
}

const secretBytes = "SECRET-OUTSIDE-THE-LINK"

func newPublicEscapeFixture(t *testing.T) *publicEscapeFixture {
	t.Helper()
	ctx := context.Background()
	database := dbtest.Open(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	authService := auth.NewService(database)
	owner, err := authService.CreateUser(ctx, "owner@example.test", "password123", "Owner", false)
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := authService.CreateUser(ctx, "mgr@example.test", "password123", "Mgr", false)
	if err != nil {
		t.Fatal(err)
	}
	spaces := space.NewService(database, filepath.Join(t.TempDir(), "spaces"))
	sp, err := spaces.Create(ctx, "S", owner.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := spaces.AddMember(ctx, sp.ID, mgr.ID, space.RoleManager); err != nil {
		t.Fatal(err)
	}
	scanner := index.NewScanner(database, spaces, logger)
	fs := files.NewService(spaces, scanner, 0)
	for p, body := range map[string]string{
		"Shared/a.txt":     "shared bytes",
		"Shared/page.html": "<script>alert(1)</script>",
		"Secret/s.txt":     secretBytes,
		"SharedX/s.txt":    secretBytes,
	} {
		if _, err := fs.Mkdir(ctx, sp.ID, filepath.Dir(p)); err != nil && !strings.Contains(err.Error(), "exist") {
			t.Fatal(err)
		}
		if _, err := fs.Write(ctx, sp.ID, p, strings.NewReader(body), ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := fs.Mkdir(ctx, sp.ID, "Inbox"); err != nil {
		t.Fatal(err)
	}
	if _, err := fs.Write(ctx, sp.ID, "Inbox/earlier.txt", strings.NewReader(secretBytes), ""); err != nil {
		t.Fatal(err)
	}
	links := share.NewService(database, spaces)
	mk := func(p, by string, mode share.Mode) string {
		l, err := links.Create(ctx, sp.ID, p, by, share.Options{Mode: mode})
		if err != nil {
			t.Fatal(err)
		}
		return l.Token
	}
	f := &publicEscapeFixture{
		files: fs, spaces: spaces, spaceID: sp.ID, managerU: mgr.ID,
		folder:  mk("Shared", owner.ID, ""),
		file:    mk("Shared/a.txt", owner.ID, ""),
		drop:    mk("Inbox", owner.ID, share.ModeDrop),
		manager: mk("Shared", mgr.ID, ""),
	}
	server := New(Deps{
		Config: config.Config{}, Log: logger, Auth: authService, Spaces: spaces,
		Files: fs, Index: scanner, Links: links,
		Notify: notify.NewService(database, nil, "", logger), UI: http.NotFoundHandler(),
	})
	f.h = server.Handler()
	return f
}

func (f *publicEscapeFixture) get(t *testing.T, token, endpoint, rel string) *httptest.ResponseRecorder {
	t.Helper()
	target := "/api/public/" + token + "/" + endpoint
	if rel != "\x01unset" {
		target += "?path=" + url.QueryEscape(rel)
	}
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	return rec
}

func (f *publicEscapeFixture) list(t *testing.T, token, rel string) *httptest.ResponseRecorder {
	t.Helper()
	body := `{"path":` + quoteJSON(rel) + `}`
	req := httptest.NewRequest(http.MethodPost, "/api/public/"+token+"/list", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	return rec
}

func quoteJSON(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r < 0x20:
			b.WriteString(`\u00`)
			b.WriteByte("0123456789abcdef"[r>>4])
			b.WriteByte("0123456789abcdef"[r&15])
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

var escapeAttempts = []string{
	"..", "../Secret/s.txt", "../Secret", "..%2fSecret%2fs.txt", "/../Secret/s.txt",
	"/Secret/s.txt", "./../Secret/s.txt", `..\Secret\s.txt`, "a.txt/../../Secret/s.txt",
	"../SharedX/s.txt", ".yf", ".yf/trash", "a.txt\x00", "../../../../etc/passwd",
}

// No relative path supplied to a folder link reaches anything outside it.
func TestPublicFolderLinkNeverEscapes(t *testing.T) {
	f := newPublicEscapeFixture(t)
	if rec := f.get(t, f.folder, "download", "a.txt"); rec.Body.String() != "shared bytes" {
		t.Fatalf("control: folder link download a.txt = %d %q", rec.Code, rec.Body.String())
	}
	for _, rel := range escapeAttempts {
		for _, ep := range []string{"download", "zip"} {
			rec := f.get(t, f.folder, ep, rel)
			if strings.Contains(rec.Body.String(), "SECRET") || (ep == "zip" && rec.Code == http.StatusOK && rec.Body.Len() > 22) {
				t.Errorf("%s path=%q: status %d leaked content outside the link", ep, rel, rec.Code)
			}
		}
		rec := f.list(t, f.folder, rel)
		if rec.Code == http.StatusOK && (strings.Contains(rec.Body.String(), "s.txt") || strings.Contains(rec.Body.String(), "Secret")) {
			t.Errorf("list path=%q: status %d listed outside the link: %s", rel, rec.Code, rec.Body.String())
		}
	}
}

// A file link serves that one file and nothing beside it.
func TestPublicFileLinkServesOnlyItsFile(t *testing.T) {
	f := newPublicEscapeFixture(t)
	for _, rel := range append([]string{"page.html", "../page.html", "x"}, escapeAttempts...) {
		rec := f.get(t, f.file, "download", rel)
		if rec.Code == http.StatusOK && rec.Body.String() != "shared bytes" {
			t.Errorf("file link path=%q served %q", rel, rec.Body.String())
		}
	}
}

// A drop link is write-only: it never lists, downloads or zips what is
// already in the drop folder, and an upload name never leaves it.
func TestPublicDropLinkIsWriteOnlyAndConfined(t *testing.T) {
	f := newPublicEscapeFixture(t)
	for _, ep := range []string{"download", "zip"} {
		for _, rel := range []string{"\x01unset", "", "earlier.txt"} {
			if rec := f.get(t, f.drop, ep, rel); rec.Code == http.StatusOK || strings.Contains(rec.Body.String(), "SECRET") {
				t.Errorf("drop link %s path=%q answered %d", ep, rel, rec.Code)
			}
		}
	}
	if rec := f.list(t, f.drop, ""); rec.Code == http.StatusOK || strings.Contains(rec.Body.String(), "earlier") {
		t.Errorf("drop link list answered %d: %s", rec.Code, rec.Body.String())
	}
	info := httptest.NewRecorder()
	f.h.ServeHTTP(info, httptest.NewRequest(http.MethodPost, "/api/public/"+f.drop, nil))
	if strings.Contains(info.Body.String(), "earlier") || strings.Contains(info.Body.String(), `"path"`) {
		t.Errorf("drop link info reveals contents or path: %s", info.Body.String())
	}

	for _, name := range []string{"../escaped.txt", "..", ".", "sub/x.txt", `..\escaped.txt`,
		".yf", "%2e%2e%2fescaped.txt", "/abs.txt", "nul\x00.txt"} {
		req := httptest.NewRequest(http.MethodPost,
			"/api/public/"+f.drop+"/upload?name="+url.QueryEscape(name), strings.NewReader("dropped"))
		rec := httptest.NewRecorder()
		f.h.ServeHTTP(rec, req)
		if rec.Code == http.StatusCreated {
			// Accepted names must have landed directly inside Inbox.
			var found bool
			entries, err := f.files.List(context.Background(), f.spaceID, "Inbox")
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				if e.Path == "Inbox/"+e.Name && !e.IsDir && e.Name != "earlier.txt" {
					found = true
				}
			}
			if !found {
				t.Errorf("upload name %q accepted but nothing new is directly in Inbox", name)
			}
		}
	}
	root, err := f.files.List(context.Background(), f.spaceID, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range root {
		if !map[string]bool{"Shared": true, "Secret": true, "SharedX": true, "Inbox": true}[e.Name] {
			t.Errorf("a drop upload created %q at the space root", e.Name)
		}
	}
}

// Public inline viewing follows the same allowlist as the private API.
func TestPublicInlineNeverServesHTML(t *testing.T) {
	f := newPublicEscapeFixture(t)
	req := httptest.NewRequest(http.MethodGet,
		"/api/public/"+f.folder+"/download?inline=1&path=page.html", nil)
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	if ct := rec.Header().Get("Content-Type"); strings.Contains(ct, "html") {
		t.Errorf("public inline page.html Content-Type = %q", ct)
	}
}

// A link is its creator's authority lent out; it dies when that authority does.
func TestPublicLinkDiesWithItsCreatorsAccess(t *testing.T) {
	f := newPublicEscapeFixture(t)
	if rec := f.get(t, f.manager, "download", "a.txt"); rec.Code != http.StatusOK {
		t.Fatalf("manager's link before removal = %d", rec.Code)
	}
	if err := f.spaces.RemoveMember(context.Background(), f.spaceID, f.managerU); err != nil {
		t.Fatal(err)
	}
	if rec := f.get(t, f.manager, "download", "a.txt"); rec.Code == http.StatusOK {
		t.Fatalf("manager's link still serves after the manager was removed")
	}
}
