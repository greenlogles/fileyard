package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/config"
	"github.com/greenlogles/fileyard/internal/dbtest"
	"github.com/greenlogles/fileyard/internal/mail"
	"github.com/greenlogles/fileyard/internal/notify"
	"github.com/greenlogles/fileyard/internal/space"
)

type capturedMail struct{ to, subject, body string }

type captureMailer struct {
	enabled bool
	mu      sync.Mutex
	sent    []capturedMail
}

func (c *captureMailer) Enabled() bool { return c.enabled }
func (c *captureMailer) Send(_ context.Context, to, subject string, m mail.Content) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sent = append(c.sent, capturedMail{to, subject, m.Text()})
	return nil
}

// waitFor returns the mail sent to an address, allowing for the background send.
func (c *captureMailer) waitFor(t *testing.T, to string) (capturedMail, bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		for _, m := range c.sent {
			if m.to == to {
				c.mu.Unlock()
				return m, true
			}
		}
		c.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	return capturedMail{}, false
}

func (c *captureMailer) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.sent)
}

type recoveryFixture struct {
	h      http.Handler
	auth   *auth.Service
	spaces *space.Service
	mailer *captureMailer
	admin  *auth.User
	spaceA string
}

func newRecoveryFixture(t *testing.T, mailEnabled bool) *recoveryFixture {
	t.Helper()
	ctx := context.Background()
	d := dbtest.Open(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	as := auth.NewService(d)
	admin, err := as.CreateUser(ctx, "admin@example.com", "password123", "Admin", true)
	if err != nil {
		t.Fatal(err)
	}
	spaces := space.NewService(d, filepath.Join(t.TempDir(), "spaces"))
	sp, err := spaces.Create(ctx, "Photos", admin.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	mailer := &captureMailer{enabled: mailEnabled}
	srv := New(Deps{
		Config: config.Config{BaseURL: "https://files.example.com"},
		Log:    log,
		Auth:   as,
		Spaces: spaces,
		Notify: notify.NewService(d, mailer, "", log),
		UI:     http.NotFoundHandler(),
	})
	return &recoveryFixture{h: srv.Handler(), auth: as, spaces: spaces, mailer: mailer, admin: admin, spaceA: sp.ID}
}

func (f *recoveryFixture) post(t *testing.T, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	return w
}

func (f *recoveryFixture) as(t *testing.T, u *auth.User, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	tok, sess, err := f.auth.CreateSession(context.Background(), u.ID, "test", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	return f.withSession(t, tok, sess.CSRFToken, method, path, body)
}

func (f *recoveryFixture) withSession(t *testing.T, tok, csrf, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	r.Header.Set(csrfHeader, csrf)
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	return w
}

var linkToken = regexp.MustCompile(`/(?:reset-password|invite)/([A-Za-z0-9_-]+)`)

func TestForgotPasswordIsRefusedPlainlyWithoutSMTP(t *testing.T) {
	f := newRecoveryFixture(t, false)
	w := f.post(t, "/api/auth/forgot-password", `{"email":"admin@example.com"}`)
	if w.Code != http.StatusConflict {
		t.Fatalf("forgot without SMTP = %d, want 409, body %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "administrator") {
		t.Errorf("message should point at the administrator: %s", w.Body.String())
	}
}

func TestForgotPasswordEndToEnd(t *testing.T) {
	f := newRecoveryFixture(t, true)
	ctx := context.Background()
	oldTok, _, err := f.auth.CreateSession(ctx, f.admin.ID, "test", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}

	// An unknown address looks exactly like a known one and sends nothing.
	w := f.post(t, "/api/auth/forgot-password", `{"email":"nobody@example.com"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("unknown address = %d, want 200", w.Code)
	}

	w = f.post(t, "/api/auth/forgot-password", `{"email":"ADMIN@example.com"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("known address = %d, want 200", w.Code)
	}
	m, ok := f.mailer.waitFor(t, "admin@example.com")
	if !ok {
		t.Fatal("no reset email was sent")
	}
	if f.mailer.count() != 1 {
		t.Errorf("sent %d emails, want only the one to the real account", f.mailer.count())
	}
	match := linkToken.FindStringSubmatch(m.body)
	if match == nil || !strings.Contains(m.body, "https://files.example.com/reset-password/") {
		t.Fatalf("email has no reset link: %q", m.body)
	}
	token := match[1]

	// A second request right away is throttled, and still answers 200.
	if w = f.post(t, "/api/auth/forgot-password", `{"email":"admin@example.com"}`); w.Code != http.StatusOK {
		t.Fatalf("repeat request = %d, want 200", w.Code)
	}
	time.Sleep(50 * time.Millisecond)
	if f.mailer.count() != 1 {
		t.Errorf("repeat request sent another email (%d total)", f.mailer.count())
	}

	if w = f.post(t, "/api/auth/reset/"+token, `{"password":"short"}`); w.Code != http.StatusBadRequest {
		t.Errorf("weak password = %d, want 400", w.Code)
	}
	if w = f.post(t, "/api/auth/reset/"+token, `{"password":"a-brand-new-password"}`); w.Code != http.StatusOK {
		t.Fatalf("reset = %d, body %s", w.Code, w.Body.String())
	}
	if w = f.post(t, "/api/auth/reset/"+token, `{"password":"another-new-password"}`); w.Code != http.StatusNotFound {
		t.Errorf("reusing the link = %d, want 404", w.Code)
	}
	if w = f.post(t, "/api/auth/reset/not-a-real-token", `{"password":"another-new-password"}`); w.Code != http.StatusNotFound {
		t.Errorf("bogus link = %d, want 404", w.Code)
	}

	if _, err := f.auth.Authenticate(ctx, "admin@example.com", "a-brand-new-password", "1.1.1.1"); err != nil {
		t.Errorf("new password rejected: %v", err)
	}
	if _, err := f.auth.Authenticate(ctx, "admin@example.com", "password123", "1.1.1.1"); err == nil {
		t.Error("old password still accepted")
	}
	if _, _, err := f.auth.ValidateSession(ctx, oldTok); err == nil {
		t.Error("a session from before the reset survived it")
	}
}

func TestAdminTemporaryPasswordForcesAChange(t *testing.T) {
	f := newRecoveryFixture(t, false)
	ctx := context.Background()
	user, err := f.auth.CreateUser(ctx, "kid@example.com", "original-password", "Kid", false)
	if err != nil {
		t.Fatal(err)
	}
	oldTok, _, err := f.auth.CreateSession(ctx, user.ID, "test", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}

	// Non-admins cannot do this.
	if w := f.as(t, user, http.MethodPost, "/api/admin/users/"+f.admin.ID+"/password", `{}`); w.Code != http.StatusNotFound {
		t.Fatalf("non-admin set password = %d, want 404", w.Code)
	}

	w := f.as(t, f.admin, http.MethodPost, "/api/admin/users/"+user.ID+"/password", `{}`)
	if w.Code != http.StatusOK {
		t.Fatalf("admin set password = %d, body %s", w.Code, w.Body.String())
	}
	var resp struct {
		Password string `json:"password"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || len(resp.Password) < 8 {
		t.Fatalf("generated password missing: %s", w.Body.String())
	}
	if _, _, err := f.auth.ValidateSession(ctx, oldTok); err == nil {
		t.Error("the user's old session survived an admin password set")
	}

	// Chosen by the admin: a short one is refused.
	if w = f.as(t, f.admin, http.MethodPost, "/api/admin/users/"+user.ID+"/password", `{"password":"abc"}`); w.Code != http.StatusBadRequest {
		t.Errorf("short chosen password = %d, want 400", w.Code)
	}

	// Sign in with it: the session exists but only gets to change the password.
	u, err := f.auth.Authenticate(ctx, "kid@example.com", resp.Password, "1.1.1.1")
	if err != nil {
		t.Fatal(err)
	}
	if !u.MustChangePassword {
		t.Fatal("user is not flagged to change password")
	}
	tok, sess, err := f.auth.CreateSession(ctx, u.ID, "test", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if w = f.withSession(t, tok, sess.CSRFToken, http.MethodGet, "/api/spaces", ""); w.Code != http.StatusForbidden {
		t.Errorf("listing spaces before changing password = %d, want 403", w.Code)
	}
	if w = f.withSession(t, tok, sess.CSRFToken, http.MethodGet, "/api/me", ""); w.Code != http.StatusOK ||
		!strings.Contains(w.Body.String(), `"mustChangePassword":true`) {
		t.Errorf("GET /api/me = %d %s, want 200 with mustChangePassword", w.Code, w.Body.String())
	}
	body := `{"current":"` + resp.Password + `","new":"my-own-password"}`
	if w = f.withSession(t, tok, sess.CSRFToken, http.MethodPost, "/api/me/password", body); w.Code != http.StatusOK {
		t.Fatalf("change password = %d, body %s", w.Code, w.Body.String())
	}

	u, err = f.auth.Authenticate(ctx, "kid@example.com", "my-own-password", "1.1.1.1")
	if err != nil {
		t.Fatal(err)
	}
	if u.MustChangePassword {
		t.Error("flag survived the change")
	}
}

func TestSharingWithAnAddressWithoutAnAccountInvitesThem(t *testing.T) {
	f := newRecoveryFixture(t, true)
	ctx := context.Background()

	w := f.as(t, f.admin, http.MethodPost, "/api/spaces/"+f.spaceA+"/members",
		`{"email":"new@example.com","role":"editor"}`)
	if w.Code != http.StatusAccepted {
		t.Fatalf("add unknown member = %d, body %s", w.Code, w.Body.String())
	}
	m, ok := f.mailer.waitFor(t, "new@example.com")
	if !ok {
		t.Fatal("no invitation email was sent")
	}
	if !strings.Contains(m.subject, "Photos") {
		t.Errorf("subject does not say what was shared: %q", m.subject)
	}
	match := linkToken.FindStringSubmatch(m.body)
	if match == nil {
		t.Fatalf("no invite link in %q", m.body)
	}

	// A folder share to the same address before signup is kept too.
	w = f.as(t, f.admin, http.MethodPost, "/api/spaces/"+f.spaceA+"/grants",
		`{"path":"Trips","email":"new@example.com","role":"viewer"}`)
	if w.Code != http.StatusAccepted {
		t.Fatalf("grant to unknown address = %d, body %s", w.Code, w.Body.String())
	}

	w = f.post(t, "/api/auth/invite/"+match[1], `{"email":"new@example.com","password":"password123","displayName":"New"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("accept invite = %d, body %s", w.Code, w.Body.String())
	}
	u, err := f.auth.GetUserByEmail(ctx, "new@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.spaces.Require(ctx, u.ID, f.spaceA, "", space.RoleEditor); err != nil {
		t.Errorf("invited person was not added to the space: %v", err)
	}
	if _, err := f.spaces.Require(ctx, u.ID, f.spaceA, "", space.RoleManager); err == nil {
		t.Error("invited person got more than the role offered")
	}
}

func TestShareInviteWithoutSMTPReturnsTheLink(t *testing.T) {
	f := newRecoveryFixture(t, false)
	w := f.as(t, f.admin, http.MethodPost, "/api/spaces/"+f.spaceA+"/members",
		`{"email":"new@example.com","role":"viewer"}`)
	if w.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body %s", w.Code, w.Body.String())
	}
	var resp struct {
		URL     string `json:"url"`
		Emailed bool   `json:"emailed"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Emailed || !strings.Contains(resp.URL, "/invite/") {
		t.Errorf("want an unsent link, got %+v", resp)
	}
}
