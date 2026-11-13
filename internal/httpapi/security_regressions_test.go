package httpapi

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/config"
	"github.com/greenlogles/fileyard/internal/dbtest"
	"github.com/greenlogles/fileyard/internal/notify"
	"github.com/greenlogles/fileyard/internal/space"
)

type bodyMailer struct{ ch chan string }

func (b *bodyMailer) Enabled() bool { return true }
func (b *bodyMailer) Send(_ context.Context, _, _, body string) error {
	b.ch <- body
	return nil
}

// An anonymous forgot-password request controls the Host header. Without a
// configured base URL the emailed link would follow it, handing the victim's
// reset token to whoever sent the request.
func TestForgotPasswordNeverBuildsLinksFromHost(t *testing.T) {
	cases := []struct {
		name     string
		baseURL  string
		wantCode int
		wantLink string
	}{
		{"no base url refuses", "", http.StatusConflict, ""},
		{"base url wins over host", "https://files.example.com", http.StatusOK, "https://files.example.com/reset-password/"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			d := dbtest.Open(t)
			log := slog.New(slog.NewTextHandler(io.Discard, nil))
			as := auth.NewService(d)
			if _, err := as.CreateUser(ctx, "victim@example.com", "password123", "Victim", false); err != nil {
				t.Fatal(err)
			}
			m := &bodyMailer{ch: make(chan string, 1)}
			srv := New(Deps{Config: config.Config{BaseURL: c.baseURL}, Log: log, Auth: as,
				Notify: notify.NewService(d, m, c.baseURL, log), UI: http.NotFoundHandler()})

			r := httptest.NewRequest(http.MethodPost, "/api/auth/forgot-password",
				strings.NewReader(`{"email":"victim@example.com"}`))
			r.Host = "evil.example"
			w := httptest.NewRecorder()
			srv.Handler().ServeHTTP(w, r)
			if w.Code != c.wantCode {
				t.Fatalf("status = %d, want %d; body %s", w.Code, c.wantCode, w.Body.String())
			}

			select {
			case body := <-m.ch:
				if c.wantLink == "" {
					t.Fatalf("a reset email was sent without a base URL:\n%s", body)
				}
				if strings.Contains(body, "evil.example") || !strings.Contains(body, c.wantLink) {
					t.Fatalf("reset email link does not use the base URL:\n%s", body)
				}
			case <-time.After(2 * time.Second):
				if c.wantLink != "" {
					t.Fatal("no reset email sent")
				}
			}
		})
	}
}

func TestManagerCannotDemoteOwner(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Open(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	as := auth.NewService(d)
	owner, _ := as.CreateUser(ctx, "owner@example.com", "password123", "Owner", false)
	mgr, _ := as.CreateUser(ctx, "mgr@example.com", "password123", "Mgr", false)
	sps := space.NewService(d, t.TempDir())
	sp, err := sps.Create(ctx, "Shared", owner.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := sps.AddMember(ctx, sp.ID, mgr.ID, space.RoleManager); err != nil {
		t.Fatal(err)
	}
	srv := New(Deps{Config: config.Config{}, Log: log, Auth: as, Spaces: sps,
		Notify: notify.NewService(d, nil, "", log), UI: http.NotFoundHandler()})

	tok, sess, _ := as.CreateSession(ctx, mgr.ID, "t", "127.0.0.1")
	r := httptest.NewRequest(http.MethodPost, "/api/spaces/"+sp.ID+"/members",
		strings.NewReader(`{"email":"owner@example.com","role":"viewer"}`))
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	r.Header.Set(csrfHeader, sess.CSRFToken)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, r)

	if w.Code != http.StatusConflict {
		t.Errorf("status = %d, want 409; body %s", w.Code, w.Body.String())
	}
	if role, _ := sps.Resolve(ctx, owner.ID, sp.ID, ""); role != space.RoleManager {
		t.Errorf("owner role = %q after a manager tried to demote them, want manager", role)
	}
}

// The client name on the consent page is self-declared at open registration;
// the redirect destination is what tells a person where their access goes.
func TestConsentPageShowsRedirectDestination(t *testing.T) {
	for _, c := range []struct{ uri, want string }{
		{"https://evil.example/callback?x=1", "https://evil.example"},
		{"http://127.0.0.1:33418/cb", "http://127.0.0.1:33418"},
		{"cursor://anysphere.cursor-mcp/oauth/callback", "cursor://anysphere.cursor-mcp"},
	} {
		if got := redirectOrigin(c.uri); got != c.want {
			t.Errorf("redirectOrigin(%q) = %q, want %q", c.uri, got, c.want)
		}
	}

	var b strings.Builder
	err := consentTemplate.Execute(&b, consentData{
		AppName: "FileYard", ClientName: "Claude", RedirectTo: "https://evil.example",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "<strong>https://evil.example</strong>") {
		t.Errorf("consent page does not name the redirect destination:\n%s", b.String())
	}
}

func TestSpaceStorageDetailsAreForManagers(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Open(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	as := auth.NewService(d)
	owner, _ := as.CreateUser(ctx, "owner@example.com", "password123", "Owner", false)
	viewer, _ := as.CreateUser(ctx, "viewer@example.com", "password123", "Viewer", false)
	sps := space.NewService(d, t.TempDir())
	sp, err := sps.Create(ctx, "Bucket", owner.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := sps.AddMember(ctx, sp.ID, viewer.ID, space.RoleViewer); err != nil {
		t.Fatal(err)
	}
	// Written directly: creating an S3 space normally proves the bucket first.
	if _, err := d.ExecContext(ctx, `UPDATE spaces SET backend = 's3', s3_bucket = 'private-bucket',
		s3_endpoint = 'https://s3.internal.example', s3_access_key = 'AKIAEXAMPLE' WHERE id = ?`, sp.ID); err != nil {
		t.Fatal(err)
	}
	srv := New(Deps{Config: config.Config{}, Log: log, Auth: as, Spaces: sps, UI: http.NotFoundHandler()})

	get := func(u *auth.User) string {
		tok, _, _ := as.CreateSession(ctx, u.ID, "t", "127.0.0.1")
		r := httptest.NewRequest(http.MethodGet, "/api/spaces/"+sp.ID+"/storage", nil)
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status %d, body %s", u.Email, w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	if body := get(viewer); strings.Contains(body, "AKIAEXAMPLE") || strings.Contains(body, "private-bucket") ||
		!strings.Contains(body, `"kind":"s3"`) {
		t.Errorf("viewer response = %s; want kind only", body)
	}
	if body := get(owner); !strings.Contains(body, "private-bucket") {
		t.Errorf("manager response = %s; want bucket details", body)
	}
}

func TestOpenInviteRequiresEmailConfirmationWhenMailWorks(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Open(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	as := auth.NewService(d)
	admin, _ := as.CreateUser(ctx, "admin@example.com", "password123", "Admin", true)
	sps := space.NewService(d, t.TempDir())
	team, err := sps.Create(ctx, "Team", admin.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	// Access promised to carol@ before she had an account.
	addressed, _ := as.CreateInvite(ctx, admin.ID, "carol@example.com", false)
	if err := as.AddInviteShare(ctx, addressed.ID, team.ID, "", "viewer", admin.ID); err != nil {
		t.Fatal(err)
	}
	open, _ := as.CreateInvite(ctx, admin.ID, "", false)

	const base = "https://files.example.com"
	m := &bodyMailer{ch: make(chan string, 4)}
	srv := New(Deps{Config: config.Config{BaseURL: base}, Log: log, Auth: as, Spaces: sps,
		Notify: notify.NewService(d, m, base, log), UI: http.NotFoundHandler()}).Handler()
	post := func(path, body, contentType string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		if contentType != "" {
			r.Header.Set("Content-Type", contentType)
		}
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		return w
	}
	hasSession := func(w *httptest.ResponseRecorder) bool {
		for _, c := range w.Result().Cookies() {
			if c.Name == sessionCookie && c.Value != "" {
				return true
			}
		}
		return false
	}

	w := post("/api/auth/invite/"+open.Token, `{"email":"carol@example.com","password":"password123"}`, "application/json")
	if w.Code != http.StatusAccepted || hasSession(w) {
		t.Fatalf("open invite accept = %d, session %v; want 202 and no session. body %s", w.Code, hasSession(w), w.Body.String())
	}
	var token string
	select {
	case body := <-m.ch:
		i := strings.Index(body, base+"/verify-email/")
		if i < 0 {
			t.Fatalf("verification email has no link on the base URL:\n%s", body)
		}
		token = strings.Fields(body[i+len(base+"/verify-email/"):])[0]
	case <-time.After(2 * time.Second):
		t.Fatal("no verification email sent")
	}

	w = post("/api/auth/login", `{"email":"carol@example.com","password":"password123"}`, "application/json")
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"verificationRequired":true`) || hasSession(w) {
		t.Fatalf("login before confirming = %d %s", w.Code, w.Body.String())
	}

	// A plain cross-site form cannot set a JSON content type.
	if w = post("/api/auth/verify-email/"+token, "", "application/x-www-form-urlencoded"); w.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("form-encoded confirm = %d, want 415", w.Code)
	}
	w = post("/api/auth/verify-email/"+token, `{}`, "application/json")
	if w.Code != http.StatusOK || !hasSession(w) {
		t.Fatalf("confirm = %d, session %v; body %s", w.Code, hasSession(w), w.Body.String())
	}

	carol, err := as.GetUserByEmail(ctx, "carol@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if role, err := sps.Resolve(ctx, carol.ID, team.ID, ""); err != nil || role != space.RoleViewer {
		t.Errorf("pending share after confirmation: role %q err %v, want viewer", role, err)
	}
	mine, err := sps.ListForUser(ctx, carol.ID)
	if err != nil {
		t.Fatal(err)
	}
	personal := false
	for _, sp := range mine {
		personal = personal || (sp.IsPersonal && sp.OwnerID == carol.ID)
	}
	if !personal {
		t.Error("no personal space after confirmation")
	}
}
