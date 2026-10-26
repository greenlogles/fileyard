package httpapi

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/greenlogles/dormer/internal/mcpauth"
)

func TestDisabledMCPRoutesDoNotFallThroughToTheSPA(t *testing.T) {
	s := &Server{
		log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		ui: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}),
	}
	h := s.Handler()
	for _, target := range []string{"/mcp", "/oauth/token", "/.well-known/oauth-protected-resource/mcp"} {
		recorder := httptest.NewRecorder()
		h.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, target, nil))
		if recorder.Code != http.StatusNotFound {
			t.Errorf("GET %s status = %d, want 404", target, recorder.Code)
		}
	}
}

func TestStatusRecorderPreservesFlush(t *testing.T) {
	recorder := httptest.NewRecorder()
	w := &statusRecorder{ResponseWriter: recorder, status: http.StatusOK}
	if err := http.NewResponseController(w).Flush(); err != nil {
		t.Fatalf("Flush through status recorder: %v", err)
	}
}

func TestPrivateResponsesTellSharedProxiesNotToCache(t *testing.T) {
	s := &Server{}
	h := s.securityHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	for _, target := range []string{
		"/api/spaces/id/file", "/api/public/token/download", "/dav/space/file.txt",
		"/mcp", "/oauth/authorize",
	} {
		t.Run(target, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			h.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, target, nil))
			if got := recorder.Header().Get("Cache-Control"); got != "private, no-store" {
				t.Fatalf("Cache-Control = %q, want private, no-store", got)
			}
			vary := strings.Join(recorder.Header().Values("Vary"), ",")
			if !strings.Contains(vary, "Cookie") || !strings.Contains(vary, "Authorization") {
				t.Fatalf("Vary = %q, want Cookie and Authorization", vary)
			}
		})
	}
}

func TestMCPAuthorizationResponsesIdentifyIssuer(t *testing.T) {
	s := &Server{mcpAuth: mcpauth.New(nil, nil, nil, "https://files.example.test")}

	metadata := httptest.NewRecorder()
	s.handleMCPAuthorizationServerMetadata(metadata, httptest.NewRequest(http.MethodGet, "/.well-known/oauth-authorization-server", nil))
	var document map[string]any
	if err := json.Unmarshal(metadata.Body.Bytes(), &document); err != nil {
		t.Fatalf("decode authorization metadata: %v", err)
	}
	if supported, _ := document["authorization_response_iss_parameter_supported"].(bool); !supported {
		t.Fatal("authorization metadata does not advertise issuer identification")
	}

	response := httptest.NewRecorder()
	s.redirectOAuth(response, httptest.NewRequest(http.MethodGet, "/oauth/authorize", nil),
		"https://client.example.test/callback", map[string]string{"error": "access_denied", "state": "state-1"})
	location, err := url.Parse(response.Header().Get("Location"))
	if err != nil {
		t.Fatalf("parse authorization redirect: %v", err)
	}
	if got := location.Query().Get("iss"); got != "https://files.example.test" {
		t.Fatalf("redirect iss = %q, want issuer", got)
	}
}
