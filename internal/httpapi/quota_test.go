package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenlogles/dormer/internal/auth"
	"github.com/greenlogles/dormer/internal/config"
	"github.com/greenlogles/dormer/internal/dbtest"
	"github.com/greenlogles/dormer/internal/files"
	"github.com/greenlogles/dormer/internal/index"
	"github.com/greenlogles/dormer/internal/quota"
	"github.com/greenlogles/dormer/internal/selfcheck"
	"github.com/greenlogles/dormer/internal/space"
)

type quotaFixture struct {
	h          http.Handler
	authSvc    *auth.Service
	adminToken string
	userToken  string
	userID     string
	spaceID    string
}

func newQuotaFixture(t *testing.T) *quotaFixture {
	t.Helper()
	ctx := context.Background()
	d := dbtest.Open(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	as := auth.NewService(d)
	admin, err := as.CreateUser(ctx, "admin@example.com", "password123", "Admin", true)
	if err != nil {
		t.Fatal(err)
	}
	u, err := as.CreateUser(ctx, "user@example.com", "password123", "User", false)
	if err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	spaces := space.NewService(d, filepath.Join(dataDir, "spaces"))
	sp, err := spaces.Create(ctx, "S", u.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	idx := index.NewScanner(d, spaces, log)
	q := quota.New(d, as)
	fileSvc := files.NewService(spaces, idx, 0).WithQuota(q)

	adminTok, err := as.CreateAppToken(ctx, admin.ID, "admin-device", 0)
	if err != nil {
		t.Fatal(err)
	}
	userTok, err := as.CreateAppToken(ctx, u.ID, "user-device", 0)
	if err != nil {
		t.Fatal(err)
	}

	srv := New(Deps{
		Config:    config.Config{},
		Log:       log,
		Auth:      as,
		Spaces:    spaces,
		Files:     fileSvc,
		Index:     idx,
		Quota:     q,
		SelfCheck: selfcheck.New(dataDir, spaces),
		UI:        http.NotFoundHandler(),
	})
	return &quotaFixture{
		h: srv.Handler(), authSvc: as, adminToken: adminTok.Token, userToken: userTok.Token,
		userID: u.ID, spaceID: sp.ID,
	}
}

func (f *quotaFixture) do(t *testing.T, method, path, token string, body io.Reader) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, body)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	return w
}

func TestAdminCanSetAUsersQuota(t *testing.T) {
	f := newQuotaFixture(t)

	w := f.do(t, http.MethodPut, "/api/admin/users/"+f.userID+"/quota", f.adminToken,
		strings.NewReader(`{"quotaBytes": 100}`))
	if w.Code != http.StatusOK {
		t.Fatalf("admin set quota = %d, body %s", w.Code, w.Body.String())
	}

	w = f.do(t, http.MethodGet, "/api/admin/users", f.adminToken, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("admin list users = %d, body %s", w.Code, w.Body.String())
	}
	var resp struct {
		Users []struct {
			ID         string `json:"id"`
			QuotaBytes int64  `json:"quotaBytes"`
			UsageBytes int64  `json:"usageBytes"`
		} `json:"users"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, u := range resp.Users {
		if u.ID == f.userID {
			found = true
			if u.QuotaBytes != 100 {
				t.Errorf("quotaBytes = %d, want 100", u.QuotaBytes)
			}
		}
	}
	if !found {
		t.Fatal("target user missing from admin listing")
	}
}

func TestNonAdminCannotSetQuota(t *testing.T) {
	f := newQuotaFixture(t)

	w := f.do(t, http.MethodPut, "/api/admin/users/"+f.userID+"/quota", f.userToken,
		strings.NewReader(`{"quotaBytes": 100}`))
	if w.Code != http.StatusNotFound {
		t.Fatalf("non-admin set quota = %d, want 404", w.Code)
	}
}

func TestMeQuotaReportsOwnUsage(t *testing.T) {
	f := newQuotaFixture(t)

	w := f.do(t, http.MethodPut, "/api/spaces/"+f.spaceID+"/file?path=a.txt", f.userToken,
		strings.NewReader("0123456789"))
	if w.Code != http.StatusCreated {
		t.Fatalf("write = %d, body %s", w.Code, w.Body.String())
	}

	w = f.do(t, http.MethodGet, "/api/me/quota", f.userToken, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/me/quota = %d, body %s", w.Code, w.Body.String())
	}
	var got struct {
		QuotaBytes   int64 `json:"quotaBytes"`
		UsageBytes   int64 `json:"usageBytes"`
		LiveBytes    int64 `json:"liveBytes"`
		TrashBytes   int64 `json:"trashBytes"`
		VersionBytes int64 `json:"versionBytes"`
		FreeBytes    int64 `json:"freeBytes"`
		TotalBytes   int64 `json:"totalBytes"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.UsageBytes != 10 {
		t.Errorf("usageBytes = %d, want 10", got.UsageBytes)
	}
	if got.LiveBytes != 10 || got.TrashBytes != 0 || got.VersionBytes != 0 {
		t.Errorf("breakdown = live %d, trash %d, versions %d; want 10, 0, 0",
			got.LiveBytes, got.TrashBytes, got.VersionBytes)
	}
	if got.FreeBytes <= 0 || got.TotalBytes <= 0 || got.FreeBytes > got.TotalBytes {
		t.Errorf("invalid filesystem capacity: free=%d total=%d", got.FreeBytes, got.TotalBytes)
	}
}

// Regression: VerifyAppToken and ValidateSession each hand-scan a User row
// separately from auth.GetUser, and both had their own SELECT that predated
// quota_bytes and never picked it up. A live server caught this -- every unit
// test above only ever read /api/me/quota for a user whose quota was still 0,
// which is indistinguishable from the bug.
func TestMeQuotaReflectsAQuotaSetAfterTheTokenExisted(t *testing.T) {
	f := newQuotaFixture(t)

	w := f.do(t, http.MethodPut, "/api/admin/users/"+f.userID+"/quota", f.adminToken,
		strings.NewReader(`{"quotaBytes": 12345}`))
	if w.Code != http.StatusOK {
		t.Fatalf("set quota = %d, body %s", w.Code, w.Body.String())
	}

	w = f.do(t, http.MethodGet, "/api/me/quota", f.userToken, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/me/quota = %d, body %s", w.Code, w.Body.String())
	}
	var got struct {
		QuotaBytes int64 `json:"quotaBytes"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.QuotaBytes != 12345 {
		t.Errorf("quotaBytes via token auth = %d, want 12345", got.QuotaBytes)
	}
}

// The same bug, the cookie-session path (VerifyAppToken's sibling,
// ValidateSession).
func TestMeQuotaViaCookieSessionReflectsQuota(t *testing.T) {
	f := newQuotaFixture(t)
	ctx := context.Background()

	if err := f.authSvc.SetQuota(ctx, f.userID, 999); err != nil {
		t.Fatal(err)
	}
	sessTok, _, err := f.authSvc.CreateSession(ctx, f.userID, "test", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}

	r := httptest.NewRequest(http.MethodGet, "/api/me/quota", nil)
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: sessTok})
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/me/quota via cookie = %d, body %s", w.Code, w.Body.String())
	}
	var got struct {
		QuotaBytes int64 `json:"quotaBytes"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.QuotaBytes != 999 {
		t.Errorf("quotaBytes via cookie session = %d, want 999", got.QuotaBytes)
	}
}

func TestWriteRefusedOverQuotaViaAPI(t *testing.T) {
	f := newQuotaFixture(t)

	if w := f.do(t, http.MethodPut, "/api/admin/users/"+f.userID+"/quota", f.adminToken,
		strings.NewReader(`{"quotaBytes": 5}`)); w.Code != http.StatusOK {
		t.Fatalf("set quota = %d", w.Code)
	}

	w := f.do(t, http.MethodPut, "/api/spaces/"+f.spaceID+"/file?path=too-big.txt", f.userToken,
		strings.NewReader("0123456789"))
	if w.Code != http.StatusInsufficientStorage {
		t.Fatalf("write over a 5-byte quota with 10 bytes = %d, want 507, body %s", w.Code, w.Body.String())
	}
}
