package dav

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/dbtest"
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
