package httpapi

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

func TestScanStatusReportsTheLastFullScan(t *testing.T) {
	f := newAPIFixtureWith(t, func(c *fixtureConfig) { c.admin = true })

	status := func() (running []json.RawMessage, last *time.Time) {
		t.Helper()
		w := f.sessionDo(t, http.MethodGet, "/api/admin/scan/status", "")
		if w.Code != http.StatusOK {
			t.Fatalf("scan status = %d: %s", w.Code, w.Body.String())
		}
		var out struct {
			Running        []json.RawMessage `json:"running"`
			LastFullScanAt *time.Time        `json:"lastFullScanAt"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out.Running == nil {
			t.Fatalf("running is null, want a list: %s", w.Body.String())
		}
		return out.Running, out.LastFullScanAt
	}

	if _, last := status(); last != nil {
		t.Errorf("before any full scan, lastFullScanAt = %v, want null", last)
	}
	if w := f.sessionDo(t, http.MethodPost, "/api/admin/scan", ""); w.Code != http.StatusOK {
		t.Fatalf("scan = %d: %s", w.Code, w.Body.String())
	}
	running, last := status()
	if last == nil {
		t.Error("after a full scan, lastFullScanAt is null")
	}
	if len(running) != 0 {
		t.Errorf("after the scan returned, running = %d entries, want 0", len(running))
	}
}

func TestScanStatusIsAdminOnly(t *testing.T) {
	f := newAPIFixture(t)
	if w := f.sessionDo(t, http.MethodGet, "/api/admin/scan/status", ""); w.Code != http.StatusNotFound {
		t.Errorf("scan status as a non-admin = %d, want 404", w.Code)
	}
}
