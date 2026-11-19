package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/greenlogles/fileyard/internal/audit"
	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/config"
	"github.com/greenlogles/fileyard/internal/db"
	"github.com/greenlogles/fileyard/internal/dbtest"
	"github.com/greenlogles/fileyard/internal/secret"
	"github.com/greenlogles/fileyard/internal/twofa"
)

// stepUpFixture is an admin with an authenticator app enrolled, signed in.
type stepUpFixture struct {
	h        http.Handler
	db       *db.DB
	auth     *auth.Service
	user     *auth.User
	session  string
	csrf     string
	secret   string
	recovery []string
	// counter is the last TOTP step used, so each code is fresh.
	counter uint64
}

func newStepUpFixture(t *testing.T, enroll bool) *stepUpFixture {
	t.Helper()
	ctx := context.Background()
	d := dbtest.Open(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	as := auth.NewService(d)
	u, err := as.CreateUser(ctx, "admin@example.com", "password123", "Admin", true)
	if err != nil {
		t.Fatal(err)
	}
	box, err := secret.Load(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	tf := twofa.NewService(d, box, nil, "FileYard")
	f := &stepUpFixture{db: d, auth: as, user: u, counter: uint64(time.Now().Unix() / 30)}
	if enroll {
		enr, err := tf.BeginEnrollment(ctx, u.ID, u.Email, twofa.MethodTOTP)
		if err != nil {
			t.Fatal(err)
		}
		f.secret = enr.Secret
		code, _ := twofa.Code(f.secret, f.counter)
		if f.recovery, err = tf.ConfirmEnrollment(ctx, u.ID, code); err != nil {
			t.Fatal(err)
		}
	}
	tok, sess, err := as.CreateSession(ctx, u.ID, "test", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	f.session, f.csrf = tok, sess.CSRFToken
	f.h = New(Deps{Config: config.Config{}, Log: log, Auth: as, TwoFA: tf,
		Audit: audit.New(d, log), UI: http.NotFoundHandler()}).Handler()
	return f
}

func (f *stepUpFixture) do(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: f.session})
	r.Header.Set(csrfHeader, f.csrf)
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	return w
}

// challenge starts a confirmation and returns its token.
func (f *stepUpFixture) challenge(t *testing.T) string {
	t.Helper()
	w := f.do(t, http.MethodPost, "/api/me/2fa/confirmation", "")
	var resp struct {
		Challenge string `json:"challenge"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || w.Code != http.StatusOK || resp.Challenge == "" {
		t.Fatalf("confirmation = %d %s", w.Code, w.Body.String())
	}
	return resp.Challenge
}

// nextCode is a valid TOTP code not used before.
func (f *stepUpFixture) nextCode(t *testing.T) string {
	t.Helper()
	f.counter++
	code, err := twofa.Code(f.secret, f.counter)
	if err != nil {
		t.Fatal(err)
	}
	return code
}

func stepUpBody(password, challenge, code string) string {
	b, _ := json.Marshal(stepUpRequest{Password: password, Challenge: challenge, Code: code})
	return string(b)
}

// The password may be exactly what was stolen. Removing the second factor, or
// minting fresh recovery codes, must take the second factor too.
func TestTurningOffTwoFactorNeedsTheSecondFactor(t *testing.T) {
	f := newStepUpFixture(t, true)

	w := f.do(t, http.MethodPost, "/api/me/2fa/disable", stepUpBody("password123", "", ""))
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"twoFactorRequired":true`) {
		t.Fatalf("disable with the password alone = %d %s", w.Code, w.Body.String())
	}
	w = f.do(t, http.MethodPost, "/api/me/2fa/recovery", stepUpBody("password123", "", ""))
	if w.Code != http.StatusForbidden {
		t.Fatalf("new recovery codes with the password alone = %d %s", w.Code, w.Body.String())
	}
	w = f.do(t, http.MethodPost, "/api/me/2fa/disable", stepUpBody("password123", f.challenge(t), "000000"))
	if w.Code != http.StatusForbidden {
		t.Fatalf("disable with a wrong code = %d %s", w.Code, w.Body.String())
	}
	w = f.do(t, http.MethodPost, "/api/me/2fa/disable", stepUpBody("wrong-password", f.challenge(t), "123456"))
	if w.Code != http.StatusForbidden {
		t.Fatalf("disable with a wrong password = %d %s", w.Code, w.Body.String())
	}

	w = f.do(t, http.MethodPost, "/api/me/2fa/recovery", stepUpBody("password123", f.challenge(t), f.nextCode(t)))
	if w.Code != http.StatusOK {
		t.Fatalf("new recovery codes with password and code = %d %s", w.Code, w.Body.String())
	}
	var regen struct {
		RecoveryCodes []string `json:"recoveryCodes"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &regen); err != nil || len(regen.RecoveryCodes) == 0 {
		t.Fatalf("recovery codes missing: %s", w.Body.String())
	}

	// A lost phone is what recovery codes are for, including this.
	w = f.do(t, http.MethodPost, "/api/me/2fa/disable", stepUpBody("password123", f.challenge(t), regen.RecoveryCodes[0]))
	if w.Code != http.StatusOK {
		t.Fatalf("disable with a recovery code = %d %s", w.Code, w.Body.String())
	}
}

// ageSession makes the signed-in session's last proof of credentials older
// than the admin window.
func (f *stepUpFixture) ageSession(t *testing.T) {
	t.Helper()
	old := time.Now().Add(-auth.AdminReauthWindow - time.Minute).UnixMilli()
	if _, err := f.db.ExecContext(context.Background(),
		`UPDATE sessions SET reauth_at = ? WHERE id = ?`, old, auth.HashToken(f.session)); err != nil {
		t.Fatal(err)
	}
}

// A session cookie lives for weeks. Admin rights it carries must be renewed
// with the credentials, password and second factor, once the last proof is
// older than the window.
func TestAdminSectionAsksForCredentialsAgain(t *testing.T) {
	f := newStepUpFixture(t, true)

	if w := f.do(t, http.MethodGet, "/api/admin/users", ""); w.Code != http.StatusOK {
		t.Fatalf("admin right after sign-in = %d %s", w.Code, w.Body.String())
	}

	f.ageSession(t)
	w := f.do(t, http.MethodGet, "/api/admin/users", "")
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"reauthRequired":true`) {
		t.Fatalf("admin with an old session = %d %s, want 403 reauthRequired", w.Code, w.Body.String())
	}
	w = f.do(t, http.MethodPost, "/api/admin/invites", `{"email":"x@example.com"}`)
	if w.Code != http.StatusForbidden {
		t.Fatalf("admin write with an old session = %d, want 403", w.Code)
	}

	if w := f.do(t, http.MethodPost, "/api/me/reauth", stepUpBody("password123", "", "")); w.Code != http.StatusForbidden {
		t.Fatalf("reauth with the password alone = %d, want 403", w.Code)
	}
	if w := f.do(t, http.MethodGet, "/api/admin/users", ""); w.Code != http.StatusForbidden {
		t.Fatalf("a refused reauth still renewed the session: %d", w.Code)
	}
	if w := f.do(t, http.MethodPost, "/api/me/reauth", stepUpBody("password123", f.challenge(t), f.nextCode(t))); w.Code != http.StatusOK {
		t.Fatalf("reauth with password and code = %d %s", w.Code, w.Body.String())
	}
	if w := f.do(t, http.MethodGet, "/api/admin/users", ""); w.Code != http.StatusOK {
		t.Fatalf("admin after reauth = %d %s", w.Code, w.Body.String())
	}
}

func TestAdminReauthWithoutTwoFactorTakesThePassword(t *testing.T) {
	f := newStepUpFixture(t, false)
	f.ageSession(t)
	if w := f.do(t, http.MethodPost, "/api/me/reauth", stepUpBody("wrong", "", "")); w.Code != http.StatusForbidden {
		t.Fatalf("reauth with a wrong password = %d", w.Code)
	}
	if w := f.do(t, http.MethodPost, "/api/me/reauth", stepUpBody("password123", "", "")); w.Code != http.StatusOK {
		t.Fatalf("reauth with the password = %d %s", w.Code, w.Body.String())
	}
	if w := f.do(t, http.MethodGet, "/api/admin/users", ""); w.Code != http.StatusOK {
		t.Fatalf("admin after reauth = %d", w.Code)
	}
}
