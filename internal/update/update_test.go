package update

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type memStore map[string]string

func (m memStore) Get(_ context.Context, k string) (string, error) { return m[k], nil }
func (m memStore) Set(_ context.Context, k, v, _ string) error     { m[k] = v; return nil }

func TestNewer(t *testing.T) {
	tests := []struct {
		a, b string
		want bool
	}{
		{"0.10.0", "0.9.0", true}, // not a string comparison
		{"0.9.9", "0.10.0", false},
		{"0.10.0", "0.10.0", false},
		{"v1.0.0", "0.99.99", true},
		{"0.11.0-rc1", "0.10.0", false},
		{"0.11.0", "0.0.0-dev+abc123", false}, // a main build is not behind
		{"", "0.10.0", false},
	}
	for _, tt := range tests {
		if got := newer(tt.a, tt.b); got != tt.want {
			t.Errorf("newer(%q, %q) = %v, want %v", tt.a, tt.b, got, tt.want)
		}
	}
}

func TestCheck(t *testing.T) {
	ctx := context.Background()
	requests, tag, status := 0, "v0.11.0", http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		for name, values := range r.Header {
			if strings.Contains(strings.Join(values, " "), "0.10.0") {
				t.Errorf("header %s names the running version", name)
			}
		}
		w.WriteHeader(status)
		fmt.Fprintf(w, `{"tag_name":%q,"html_url":"https://evil.example/"}`, tag)
	}))
	defer srv.Close()

	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	enabled := false
	var told []string
	store := memStore{}
	start := func() *Checker {
		c := New(Config{
			Current: "0.10.0", Store: store, Key: "k", Log: slog.New(slog.DiscardHandler),
			Enabled: func(context.Context) bool { return enabled },
			Notify:  func(_ context.Context, text string) { told = append(told, text) },
		})
		c.url, c.now = srv.URL, func() time.Time { return now }
		c.load(ctx)
		return c
	}

	c := start()
	c.step(ctx)
	if requests != 0 {
		t.Fatal("a check ran while turned off")
	}

	enabled = true
	c.step(ctx)
	if st := c.Status(ctx); st.Available != "0.11.0" || st.URL != releaseURL+"0.11.0" || len(told) != 1 {
		t.Fatalf("status = %+v, told %q", st, told)
	}

	// A restart remembers: no request, no second notice.
	c = start()
	if wait := c.step(ctx); requests != 1 || wait != interval || len(told) != 1 {
		t.Errorf("after a restart: %d requests, wait %s, told %d", requests, wait, len(told))
	}
	now = now.Add(interval)
	c.step(ctx)
	if requests != 2 || len(told) != 1 {
		t.Errorf("next day, same version: %d requests, told %d", requests, len(told))
	}

	// A failure keeps what is known and is retried sooner.
	status, now = http.StatusForbidden, now.Add(interval)
	if wait := c.step(ctx); wait != retryAfter {
		t.Errorf("wait after a failure = %s", wait)
	}
	if st := c.Status(ctx); !st.Failed || st.Available != "0.11.0" {
		t.Errorf("status after a failure = %+v", st)
	}

	status, tag, now = http.StatusOK, "v0.12.0", now.Add(retryAfter)
	c.step(ctx)
	if len(told) != 2 {
		t.Errorf("a newer version was not told: %q", told)
	}

	enabled = false
	if st := c.Status(ctx); st.Available != "" {
		t.Errorf("turned off, but still offers %s", st.Available)
	}
}
