package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func (f *apiFixture) createSpace(t *testing.T, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/api/spaces", strings.NewReader(body))
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: f.session})
	r.Header.Set(csrfHeader, f.csrf)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	return w
}

func TestCreateSpaceSlug(t *testing.T) {
	f := newAPIFixture(t)

	tests := []struct {
		name     string
		body     string
		wantCode int
		wantSlug string
	}{
		{"derived from the name when absent", `{"name":"Family Photos"}`, http.StatusCreated, "family-photos"},
		{"chosen slug is used", `{"name":"Wife's Files","slug":"wife"}`, http.StatusCreated, "wife"},
		{"taken slug is a conflict, not a suffix", `{"name":"Other","slug":"wife"}`, http.StatusConflict, ""},
		{"invalid slug is a bad request", `{"name":"X","slug":"Not Valid"}`, http.StatusBadRequest, ""},
	}
	for _, tt := range tests {
		w := f.createSpace(t, tt.body)
		if w.Code != tt.wantCode {
			t.Errorf("%s: status = %d, want %d, body %s", tt.name, w.Code, tt.wantCode, w.Body.String())
			continue
		}
		if tt.wantSlug == "" {
			continue
		}
		var sp struct {
			Slug string `json:"slug"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &sp); err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		if sp.Slug != tt.wantSlug {
			t.Errorf("%s: slug = %q, want %q", tt.name, sp.Slug, tt.wantSlug)
		}
	}
}
