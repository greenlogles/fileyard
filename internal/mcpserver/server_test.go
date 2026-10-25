package mcpserver

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
)

// New performs SDK schema inference for every tool. Keeping this as a test
// catches an unsupported Go field shape at startup rather than after a client
// connects to a release binary.
func TestToolSchemasBuild(t *testing.T) {
	if got := New(nil, nil, nil, nil, nil, "https://files.example.test", 1<<20, "test", slog.Default()); got == nil {
		t.Fatal("New returned nil")
	}
}

func TestTextWritesRequireATextExtension(t *testing.T) {
	for _, path := range []string{"notes.txt", "site.HTML", "src/main.go", "data.jsonl"} {
		if err := validateTextPath(path); err != nil {
			t.Errorf("validateTextPath(%q): %v", path, err)
		}
	}
	for _, path := range []string{"photo.jpg", "report.pdf", "README", ""} {
		if err := validateTextPath(path); err == nil {
			t.Errorf("validateTextPath(%q) unexpectedly succeeded", path)
		}
	}
}

func TestConfiguredOriginHostIsEnforcedBeforeAuthentication(t *testing.T) {
	handler := New(nil, nil, nil, nil, nil, "https://files.example.test", 1<<20, "test", slog.Default())
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "https://other.example.test/mcp", nil))
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("wrong-host status = %d, want 403", recorder.Code)
	}
}
