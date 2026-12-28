package httpapi

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/config"
	"github.com/greenlogles/fileyard/internal/dbtest"
	"github.com/greenlogles/fileyard/internal/mail"
	"github.com/greenlogles/fileyard/internal/notify"
)

type fakeMailer struct {
	enabled bool
	sent    []string
}

func (f *fakeMailer) Enabled() bool { return f.enabled }
func (f *fakeMailer) Send(_ context.Context, to, subject string, _ mail.Content) error {
	f.sent = append(f.sent, to+"|"+subject)
	return nil
}

func newMailFixture(t *testing.T, enabled bool) (http.Handler, string, string, *fakeMailer) {
	t.Helper()
	ctx := context.Background()
	d := dbtest.Open(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	as := auth.NewService(d)
	admin, err := as.CreateUser(ctx, "admin@example.com", "password123", "Admin", true)
	if err != nil {
		t.Fatal(err)
	}
	mailer := &fakeMailer{enabled: enabled}
	srv := New(Deps{
		Config: config.Config{},
		Log:    log,
		Auth:   as,
		Notify: notify.NewService(d, mailer, "", log),
		UI:     http.NotFoundHandler(),
	})

	adminSession, sess, err := as.CreateSession(ctx, admin.ID, "test", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	return srv.Handler(), adminSession, sess.CSRFToken, mailer
}

func doMail(t *testing.T, h http.Handler, method, path, session, csrf, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: session})
	r.Header.Set(csrfHeader, csrf)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestAdminTestEmailSendsWhenConfigured(t *testing.T) {
	h, session, csrf, mailer := newMailFixture(t, true)

	w := doMail(t, h, http.MethodPost, "/api/admin/mail/test", session, csrf, `{"to":"someone@example.com"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("test email = %d, body %s", w.Code, w.Body.String())
	}
	if len(mailer.sent) != 1 {
		t.Fatalf("mailer received %d messages, want 1", len(mailer.sent))
	}
}

func TestAdminTestEmailRefusedWhenSMTPUnconfigured(t *testing.T) {
	h, session, csrf, _ := newMailFixture(t, false)

	w := doMail(t, h, http.MethodPost, "/api/admin/mail/test", session, csrf, `{"to":"someone@example.com"}`)
	if w.Code != http.StatusConflict {
		t.Fatalf("test email with SMTP off = %d, want 409, body %s", w.Code, w.Body.String())
	}
}

func TestAdminTestEmailRequiresAnAddress(t *testing.T) {
	h, session, csrf, _ := newMailFixture(t, true)

	w := doMail(t, h, http.MethodPost, "/api/admin/mail/test", session, csrf, `{"to":""}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("test email with no address = %d, want 400", w.Code)
	}
}
