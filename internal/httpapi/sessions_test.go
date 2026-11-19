package httpapi

import (
	"context"
	"net/http"
	"testing"
)

func TestSignOutOneBrowserOrAllOthers(t *testing.T) {
	f := newRecoveryFixture(t, false)
	ctx := context.Background()
	other, err := f.auth.CreateUser(ctx, "other@example.com", "password123", "Other", false)
	if err != nil {
		t.Fatal(err)
	}

	mine, mineSess, err := f.auth.CreateSession(ctx, f.admin.ID, "laptop", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	phone, phoneSess, err := f.auth.CreateSession(ctx, f.admin.ID, "phone", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	tablet, _, err := f.auth.CreateSession(ctx, f.admin.ID, "tablet", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	stranger, strangerSess, err := f.auth.CreateSession(ctx, other.ID, "x", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}

	// Someone else's session ID deletes nothing, and says so the same way an
	// unknown ID does.
	if w := f.withSession(t, stranger, strangerSess.CSRFToken, http.MethodDelete, "/api/me/sessions/"+phoneSess.ID, ""); w.Code != http.StatusNotFound {
		t.Fatalf("revoke another user's session = %d, want 404", w.Code)
	}
	if _, _, err := f.auth.ValidateSession(ctx, phone); err != nil {
		t.Fatal("another user's request ended this session")
	}

	if w := f.withSession(t, mine, mineSess.CSRFToken, http.MethodDelete, "/api/me/sessions/"+phoneSess.ID, ""); w.Code != http.StatusNoContent {
		t.Fatalf("revoke own session = %d %s", w.Code, w.Body.String())
	}
	if _, _, err := f.auth.ValidateSession(ctx, phone); err == nil {
		t.Error("the revoked session still works")
	}

	if w := f.withSession(t, mine, mineSess.CSRFToken, http.MethodDelete, "/api/me/sessions", ""); w.Code != http.StatusOK {
		t.Fatalf("revoke others = %d %s", w.Code, w.Body.String())
	}
	if _, _, err := f.auth.ValidateSession(ctx, tablet); err == nil {
		t.Error("another session survived sign-out-everywhere-else")
	}
	if _, _, err := f.auth.ValidateSession(ctx, mine); err != nil {
		t.Error("sign-out-everywhere-else ended the caller's own session")
	}
	if _, _, err := f.auth.ValidateSession(ctx, stranger); err != nil {
		t.Error("sign-out-everywhere-else ended another user's session")
	}
}
