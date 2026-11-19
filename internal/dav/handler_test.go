package dav

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/dbtest"
	"github.com/greenlogles/fileyard/internal/space"
)

func TestWebDAVAcceptsAppTokenButRejectsAccountPassword(t *testing.T) {
	ctx := context.Background()
	database := dbtest.Open(t)
	authSvc := auth.NewService(database)
	user, err := authSvc.CreateUser(ctx, "dav@example.com", "password123", "DAV", false)
	if err != nil {
		t.Fatal(err)
	}
	h := NewHandler(authSvc, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	passwordReq := httptest.NewRequest(http.MethodGet, Prefix+"/", nil)
	passwordReq.SetBasicAuth(user.Email, "password123")
	if _, ok := h.authenticate(passwordReq); ok {
		t.Fatal("WebDAV accepted an account password and bypassed the second factor")
	}

	token, err := authSvc.CreateAppTokenScoped(ctx, user.ID, "webdav", 0, auth.ClientTokenScopes)
	if err != nil {
		t.Fatal(err)
	}
	tokenReq := httptest.NewRequest(http.MethodGet, Prefix+"/", nil)
	tokenReq.SetBasicAuth(user.Email, token.Token)
	if got, ok := h.authenticate(tokenReq); !ok || got != user.ID {
		t.Fatalf("WebDAV app token = (%q, %v), want (%q, true)", got, ok, user.ID)
	}
}

// Uploaded HTML, SVG and JavaScript must never be served with a type the
// browser executes: /dav shares the app's origin, and an uploaded script
// satisfies the CSP's script-src 'self'.
func TestWebDAVGetNeverServesExecutableContentTypes(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Open(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	as := auth.NewService(d)
	u, err := as.CreateUser(ctx, "x@example.com", "password123", "X", false)
	if err != nil {
		t.Fatal(err)
	}
	spaces := space.NewService(d, filepath.Join(t.TempDir(), "spaces"))
	sp, err := spaces.Create(ctx, "S", u.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	fs := NewFileSystem(spaces, u.ID, log, nil, nil)
	tok, err := as.CreateAppTokenScoped(ctx, u.ID, "dav", 0, auth.ClientTokenScopes)
	if err != nil {
		t.Fatal(err)
	}
	h := NewHandler(as, spaces, log)

	tests := []struct{ name, body string }{
		{"page.html", `<script src="x.js"></script>`},
		{"image.svg", `<svg xmlns="http://www.w3.org/2000/svg"><script>1</script></svg>`},
		{"x.js", `alert(1)`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := writeThroughDAV(t, fs, sp.Slug+"/"+tt.name, tt.body); err != nil {
				t.Fatal(err)
			}
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				req := httptest.NewRequest(method, Prefix+"/"+sp.Slug+"/"+tt.name, nil)
				req.SetBasicAuth(u.Email, tok.Token)
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					t.Fatalf("%s status = %d, want 200", method, rec.Code)
				}
				if ct := rec.Header().Get("Content-Type"); ct != "application/octet-stream" {
					t.Errorf("%s Content-Type = %q, want application/octet-stream", method, ct)
				}
				if cd := rec.Header().Get("Content-Disposition"); cd != "attachment" {
					t.Errorf("%s Content-Disposition = %q, want attachment", method, cd)
				}
				if method == http.MethodGet && rec.Body.String() != tt.body {
					t.Errorf("GET body = %q, want %q", rec.Body.String(), tt.body)
				}
			}
		})
	}
}
