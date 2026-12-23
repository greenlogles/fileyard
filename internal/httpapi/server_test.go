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

	"github.com/greenlogles/fileyard/internal/config"
	"github.com/greenlogles/fileyard/internal/files"
	"github.com/greenlogles/fileyard/internal/mcpauth"
)

func TestDisabledMCPRoutesDoNotFallThroughToTheSPA(t *testing.T) {
	s := &Server{
		log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		ui: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}),
	}
	h := s.Handler()
	for _, target := range []string{"/mcp", "/mcp/files", "/oauth/token", "/.well-known/oauth-protected-resource/mcp"} {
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
		"/mcp", "/mcp/files", "/oauth/authorize",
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

func TestOnlyInlinePDFMayBeFramedBySameOrigin(t *testing.T) {
	s := &Server{}
	for _, tc := range []struct {
		name, ext    string
		inline       bool
		wantAncestor string
		wantXFO      string
	}{
		{"inline pdf", "pdf", true, "frame-ancestors 'self'", "SAMEORIGIN"},
		{"downloaded pdf", "pdf", false, "frame-ancestors 'none'", "DENY"},
		{"inline text", "txt", true, "frame-ancestors 'none'", "DENY"},
		{"inline html", "html", true, "frame-ancestors 'none'", "DENY"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entry := &files.Entry{Name: "f." + tc.ext, Ext: tc.ext, ETag: "e", Size: 1}
			h := s.securityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				s.serveContent(w, r, entry, strings.NewReader("x"), tc.inline)
			}))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/spaces/id/file", nil))
			csp := rec.Header().Get("Content-Security-Policy")
			if !strings.Contains(csp, tc.wantAncestor) || !strings.Contains(csp, "script-src 'self'") {
				t.Errorf("CSP = %q, want %s and the rest of the policy intact", csp, tc.wantAncestor)
			}
			if got := rec.Header().Get("X-Frame-Options"); got != tc.wantXFO {
				t.Errorf("X-Frame-Options = %q, want %q", got, tc.wantXFO)
			}
		})
	}
}

// An inline SVG keeps image/svg+xml so <img> can draw it. Opened directly it
// would be a script-capable document in this origin, so it must arrive
// sandboxed: an opaque origin, scripts off, nothing loaded.
func TestInlineSVGIsAnImageButSandboxed(t *testing.T) {
	s := &Server{}
	entry := &files.Entry{Name: "f.svg", Ext: "svg", ETag: "e", Size: 1}
	for _, inline := range []bool{true, false} {
		h := s.securityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s.serveContent(w, r, entry, strings.NewReader("x"), inline)
		}))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/spaces/id/file", nil))
		ct, csp := rec.Header().Get("Content-Type"), rec.Header().Get("Content-Security-Policy")
		if !inline {
			if ct != "application/octet-stream" || !strings.HasPrefix(rec.Header().Get("Content-Disposition"), "attachment") {
				t.Errorf("downloaded svg: Content-Type %q, disposition %q", ct, rec.Header().Get("Content-Disposition"))
			}
			continue
		}
		if ct != "image/svg+xml" {
			t.Errorf("inline svg Content-Type = %q, want image/svg+xml", ct)
		}
		for _, want := range []string{"sandbox", "script-src 'none'", "default-src 'none'", "frame-ancestors 'none'"} {
			if !strings.Contains(csp, want) {
				t.Errorf("inline svg CSP = %q, missing %s", csp, want)
			}
		}
		if strings.Contains(csp, "allow-scripts") || strings.Contains(csp, "'self'") {
			t.Errorf("inline svg CSP = %q, grants scripts or this origin", csp)
		}
		if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Error("inline svg lost nosniff")
		}
	}
}

func TestDecodeJSONRejectsTrailingValues(t *testing.T) {
	for _, body := range []string{
		`{"value":"first"}{"value":"second"}`,
		`{"value":"first"} null`,
	} {
		request := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		var dst struct {
			Value string `json:"value"`
		}
		if err := decodeJSON(request, &dst); err == nil {
			t.Errorf("decodeJSON accepted %q", body)
		}
	}
}

func TestDecodeOptionalJSONAllowsOnlyAnEmptyBody(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/", nil)
	var dst struct {
		Value string `json:"value"`
	}
	if err := decodeOptionalJSON(request, &dst); err != nil {
		t.Fatalf("empty optional body: %v", err)
	}

	request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"value":"ok"}  `))
	if err := decodeOptionalJSON(request, &dst); err != nil {
		t.Fatalf("one optional JSON value: %v", err)
	}
}

func TestClientIPUsesTheProxyObservedAddress(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "192.0.2.10:4321"
	r.Header.Set("X-Forwarded-For", "198.51.100.99, 203.0.113.8")
	r.Header.Set("X-Real-IP", "203.0.113.9")

	if got := (&Server{}).clientIP(r); got != "192.0.2.10" {
		t.Fatalf("untrusted forwarded address = %q, want socket peer", got)
	}
	if got := (&Server{cfg: config.Config{TrustProxy: true}}).clientIP(r); got != "203.0.113.8" {
		t.Fatalf("trusted forwarded address = %q, want rightmost proxy-observed address", got)
	}

	// A malformed forwarding value is not admitted into the throttle key. It
	// falls back to the independently supplied real-IP header, then the socket.
	r.Header.Set("X-Forwarded-For", "198.51.100.99, attacker-chosen")
	if got := (&Server{cfg: config.Config{TrustProxy: true}}).clientIP(r); got != "203.0.113.9" {
		t.Fatalf("malformed forwarded address = %q, want validated real IP", got)
	}
}

func TestClientIPWarnsOnceAboutAnUntrustedProxy(t *testing.T) {
	var buf strings.Builder
	s := &Server{
		cfg: config.Config{LoginAllowPrivate: true},
		log: slog.New(slog.NewTextHandler(&buf, nil)),
	}

	direct := httptest.NewRequest(http.MethodGet, "/", nil)
	direct.RemoteAddr = "172.18.0.2:4321"
	s.clientIP(direct)
	if buf.Len() != 0 {
		t.Fatalf("warned without forwarding headers: %s", buf.String())
	}

	public := httptest.NewRequest(http.MethodGet, "/", nil)
	public.RemoteAddr = "203.0.113.5:4321"
	public.Header.Set("X-Forwarded-For", "198.51.100.1")
	s.clientIP(public)
	if buf.Len() != 0 {
		t.Fatalf("warned for a public peer that sent the header itself: %s", buf.String())
	}

	proxied := httptest.NewRequest(http.MethodGet, "/", nil)
	proxied.RemoteAddr = "172.18.0.2:4321"
	proxied.Header.Set("X-Forwarded-For", "198.51.100.1")
	for range 3 {
		s.clientIP(proxied)
	}
	out := buf.String()
	if strings.Count(out, "level=WARN") != 1 || !strings.Contains(out, "login throttle") {
		t.Fatalf("want exactly one warning naming the throttle, got:\n%s", out)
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

func TestMCPProtectedResourceAdvertisesBinaryTransfers(t *testing.T) {
	s := &Server{mcpAuth: mcpauth.New(nil, nil, nil, "https://files.example.test")}
	w := httptest.NewRecorder()
	s.handleMCPProtectedResourceMetadata(w, httptest.NewRequest(http.MethodGet, "/.well-known/oauth-protected-resource/mcp", nil))
	var document struct {
		Resource string `json:"resource"`
		Transfer struct {
			Version  int    `json:"version"`
			Download string `json:"download_endpoint"`
			Upload   string `json:"upload_endpoint"`
		} `json:"fileyard_binary_transfer"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &document); err != nil {
		t.Fatal(err)
	}
	if document.Resource != "https://files.example.test/mcp" || document.Transfer.Version != 1 ||
		document.Transfer.Download != "https://files.example.test/mcp/files" ||
		document.Transfer.Upload != document.Transfer.Download {
		t.Fatalf("unexpected binary transfer capability: %+v", document)
	}
}
