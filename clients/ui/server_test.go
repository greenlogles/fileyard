package ui

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// A server on 127.0.0.1 is reachable from every page the user visits, because
// the browser is inside the machine. Sync clients have shipped real
// vulnerabilities here, so these cover the defences rather than the features.

type fakeState struct {
	signedIn bool
	mounts   []MountView
	signInOK bool
	lastCall string
	folders  []FolderView
	pickPath string
	pickErr  error
}

func (f *fakeState) Status(context.Context) (StatusReport, error) {
	return StatusReport{SignedIn: f.signedIn, Account: "a@example.com", Mounts: f.mounts}, nil
}
func (f *fakeState) SignIn(_ context.Context, url, token string) error {
	f.lastCall = "signin:" + url
	if !f.signInOK {
		return errUnverified
	}
	f.signedIn = true
	return nil
}
func (f *fakeState) SignInWithBrowser(_ context.Context, url string) (string, error) {
	f.lastCall = "signin-browser:" + url
	if !f.signInOK {
		return "", errUnverified
	}
	return url + "/oauth/desktop/authorize?x=1", nil
}
func (f *fakeState) ResyncMount(_ context.Context, id string) error {
	f.lastCall = "resync:" + id
	return nil
}
func (f *fakeState) DismissIssues(_ context.Context, id string) error {
	f.lastCall = "dismiss:" + id
	return nil
}
func (f *fakeState) CancelSignIn(context.Context) error {
	f.lastCall = "signin-cancel"
	return nil
}
func (f *fakeState) ListFolders(_ context.Context, spaceID, path string) ([]FolderView, error) {
	f.lastCall = "folders:" + spaceID + ":" + path
	return f.folders, nil
}
func (f *fakeState) PickLocalFolder(context.Context) (string, error) { return f.pickPath, f.pickErr }
func (f *fakeState) SignOut(context.Context) error                   { f.signedIn = false; return nil }
func (f *fakeState) Spaces(context.Context) ([]SpaceView, error) {
	return []SpaceView{{ID: "sp1", Name: "My Files", Role: "manager"}}, nil
}
func (f *fakeState) Mounts(context.Context) ([]MountView, error) {
	return f.mounts, nil
}
func (f *fakeState) AddMount(_ context.Context, m MountRequest) error {
	f.lastCall = "add:" + m.LocalPath
	f.mounts = append(f.mounts, MountView{ID: "m1", LocalPath: m.LocalPath, Mode: m.Mode})
	return nil
}
func (f *fakeState) RemoveMount(_ context.Context, id string) error {
	f.lastCall = "remove:" + id
	return nil
}
func (f *fakeState) FreeUpSpace(_ context.Context, id string) error {
	f.lastCall = "free-up-space:" + id
	return nil
}
func (f *fakeState) SyncNow(context.Context) error {
	f.lastCall = "sync-now"
	return nil
}
func (f *fakeState) SetPaused(_ context.Context, paused bool) error {
	f.lastCall = "paused:" + strconv.FormatBool(paused)
	return nil
}
func (f *fakeState) Logs(_ context.Context, lines int) (LogView, error) {
	f.lastCall = "logs:" + strconv.Itoa(lines)
	return LogView{Path: "/tmp/fileyard-sync.log", Lines: []string{"started"}}, nil
}

func (f *fakeState) SetDebugLogging(_ context.Context, enabled bool) error {
	f.lastCall = "debug:" + strconv.FormatBool(enabled)
	return nil
}

var errUnverified = &stateError{"could not reach that server with that token"}

type stateError struct{ msg string }

func (e *stateError) Error() string { return e.msg }

func newTestServer(t *testing.T) (*Server, *fakeState, http.Handler) {
	t.Helper()
	st := &fakeState{signInOK: true}
	s, err := New(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return s, st, s.handler()
}

func req(t *testing.T, h http.Handler, method, path, token, host, body string) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	} else {
		r = httptest.NewRequest(method, path, nil)
	}
	if token != "" {
		r.Header.Set("X-FileYard-Local-Token", token)
	}
	if host != "" {
		r.Host = host
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// Without the token, nothing. Any process or page on this machine can reach the
// port; the token is what separates the user's own UI from everything else.
func TestTheAPIRequiresTheLocalToken(t *testing.T) {
	_, _, h := newTestServer(t)

	for _, c := range []struct{ method, path string }{
		{"GET", "/api/status"},
		{"GET", "/api/mounts"},
		{"POST", "/api/mounts"},
		{"POST", "/api/signin"},
		{"POST", "/api/signin/browser"},
		{"POST", "/api/signin/cancel"},
		{"POST", "/api/signout"},
		{"DELETE", "/api/mounts/m1"},
		{"GET", "/api/logs"},
		{"PUT", "/api/debug-logging"},
		{"PUT", "/api/paused"},
	} {
		w := req(t, h, c.method, c.path, "", "127.0.0.1:1234", "{}")
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%s %s with no token = %d, want 401", c.method, c.path, w.Code)
		}
	}
}

func TestDebugLoggingCanBeChanged(t *testing.T) {
	s, st, h := newTestServer(t)
	w := req(t, h, "PUT", "/api/debug-logging", s.Token(), "127.0.0.1:1234", `{"enabled":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("debug logging = %d: %s", w.Code, w.Body.String())
	}
	if st.lastCall != "debug:true" {
		t.Errorf("call = %q, want debug:true", st.lastCall)
	}
}

func TestSyncCanBePaused(t *testing.T) {
	s, st, h := newTestServer(t)
	w := req(t, h, "PUT", "/api/paused", s.Token(), "127.0.0.1:1234", `{"paused":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("pause = %d: %s", w.Code, w.Body.String())
	}
	if st.lastCall != "paused:true" {
		t.Errorf("call = %q, want paused:true", st.lastCall)
	}
}

func TestAWrongTokenIsRejected(t *testing.T) {
	s, _, h := newTestServer(t)

	w := req(t, h, "GET", "/api/status", s.Token()+"x", "127.0.0.1:1234", "")
	if w.Code != http.StatusUnauthorized {
		t.Errorf("a near-miss token = %d, want 401", w.Code)
	}
	w = req(t, h, "GET", "/api/status", s.Token(), "127.0.0.1:1234", "")
	if w.Code != http.StatusOK {
		t.Errorf("the real token = %d, want 200", w.Code)
	}
}

// DNS rebinding: an attacker points a name they control at 127.0.0.1, so the
// browser treats their page as same-origin with this server and will send the
// requests it makes. Rejecting an unexpected Host is what closes that, and it
// is the defence most easily left out.
func TestAnUnexpectedHostIsRejected(t *testing.T) {
	s, _, h := newTestServer(t)

	for _, host := range []string{
		"evil.example.com",
		"evil.example.com:1234",
		"attacker.test",
		// A loopback-looking name that is not one.
		"127.0.0.1.evil.example.com",
	} {
		w := req(t, h, "GET", "/api/status", s.Token(), host, "")
		if w.Code != http.StatusForbidden {
			t.Errorf("Host %q was accepted with %d; a rebinding attack would "+
				"reach the API with a valid token from a hostile page", host, w.Code)
		}
	}

	for _, host := range []string{"127.0.0.1:1234", "localhost:1234", "[::1]:1234"} {
		w := req(t, h, "GET", "/api/status", s.Token(), host, "")
		if w.Code != http.StatusOK {
			t.Errorf("legitimate Host %q was rejected with %d", host, w.Code)
		}
	}
}

// The page must not be framable or loadable from anywhere, and must never be
// cached: it is the thing that holds the credential.
func TestThePageCarriesItsProtections(t *testing.T) {
	_, _, h := newTestServer(t)

	w := req(t, h, "GET", "/", "", "127.0.0.1:1234", "")
	if w.Code != http.StatusOK {
		t.Fatalf("the control page = %d", w.Code)
	}
	for header, want := range map[string]string{
		"X-Frame-Options": "DENY",
		"Cache-Control":   "no-store",
		"Referrer-Policy": "no-referrer",
	} {
		if got := w.Header().Get(header); got != want {
			t.Errorf("%s = %q, want %q", header, got, want)
		}
	}
	csp := w.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "default-src 'none'") {
		t.Errorf("CSP does not lock down the default source: %q", csp)
	}
	if !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Errorf("CSP allows framing: %q", csp)
	}
}

// A cross-origin page must not be able to read a response even if it somehow
// sends a request. Sending an Access-Control-Allow-Origin header would hand it
// exactly that.
func TestNoCORSHeadersAreEverSent(t *testing.T) {
	s, _, h := newTestServer(t)

	w := req(t, h, "GET", "/api/status", s.Token(), "127.0.0.1:1234", "")
	for _, header := range []string{
		"Access-Control-Allow-Origin",
		"Access-Control-Allow-Credentials",
		"Access-Control-Allow-Headers",
	} {
		if got := w.Header().Get(header); got != "" {
			t.Errorf("%s = %q; a cross-origin page could read this response", header, got)
		}
	}
}

// --- behaviour --------------------------------------------------------------

// A credential must be verified before it is stored. Saving an unchecked one
// leaves a client that looks configured, never syncs, and gives the user no
// clue which of the two fields was wrong.
func TestSignInReportsAFailureRatherThanStoringIt(t *testing.T) {
	s, st, h := newTestServer(t)
	st.signInOK = false

	w := req(t, h, "POST", "/api/signin", s.Token(), "127.0.0.1:1234",
		`{"serverUrl":"https://example.com","token":"fyd_x"}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("a rejected credential = %d, want 400", w.Code)
	}
	if st.signedIn {
		t.Error("an unverified credential was stored anyway")
	}
	var body map[string]string
	json.Unmarshal(w.Body.Bytes(), &body)
	if body["error"] == "" {
		t.Error("the failure carried no explanation for the user")
	}
}

func TestSignInRequiresBothFields(t *testing.T) {
	s, _, h := newTestServer(t)

	for _, body := range []string{
		`{"serverUrl":"","token":"fyd_x"}`,
		`{"serverUrl":"https://example.com","token":""}`,
		`{}`,
	} {
		w := req(t, h, "POST", "/api/signin", s.Token(), "127.0.0.1:1234", body)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", body, w.Code)
		}
	}
}

func TestBrowserSignInReturnsThePageItOpened(t *testing.T) {
	s, st, h := newTestServer(t)
	st.signInOK = true

	w := req(t, h, "POST", "/api/signin/browser", s.Token(), "127.0.0.1:1234",
		`{"serverUrl":" https://files.example.com "}`)
	if w.Code != http.StatusOK {
		t.Fatalf("= %d, body %s", w.Code, w.Body.String())
	}
	var body map[string]string
	json.Unmarshal(w.Body.Bytes(), &body)
	if body["authUrl"] != "https://files.example.com/oauth/desktop/authorize?x=1" {
		t.Errorf("authUrl %q", body["authUrl"])
	}
	if st.lastCall != "signin-browser:https://files.example.com" {
		t.Errorf("state called with %q", st.lastCall)
	}

	if w := req(t, h, "POST", "/api/signin/browser", s.Token(), "127.0.0.1:1234", `{"serverUrl":""}`); w.Code != http.StatusBadRequest {
		t.Errorf("an empty server address = %d, want 400", w.Code)
	}
}

func TestResyncAndDismissRouteToTheMount(t *testing.T) {
	s, st, h := newTestServer(t)
	if w := req(t, h, "POST", "/api/mounts/m%201/resync", s.Token(), "127.0.0.1:1234", ""); w.Code != http.StatusOK {
		t.Fatalf("resync = %d, body %s", w.Code, w.Body.String())
	}
	if st.lastCall != "resync:m 1" {
		t.Errorf("state called with %q", st.lastCall)
	}
	if w := req(t, h, "DELETE", "/api/mounts/m1/issues", s.Token(), "127.0.0.1:1234", ""); w.Code != http.StatusOK {
		t.Fatalf("dismiss = %d", w.Code)
	}
	if st.lastCall != "dismiss:m1" {
		t.Errorf("state called with %q", st.lastCall)
	}
	if w := req(t, h, "POST", "/api/mounts/m1/resync", "", "127.0.0.1:1234", ""); w.Code != http.StatusUnauthorized {
		t.Errorf("resync without the local token = %d, want 401", w.Code)
	}
}

func TestMountLifecycle(t *testing.T) {
	s, st, h := newTestServer(t)
	st.signedIn = true

	w := req(t, h, "POST", "/api/mounts", s.Token(), "127.0.0.1:1234",
		`{"spaceId":"sp1","localPath":"/home/u/FileYard","mode":"virtual"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("add = %d, body %s", w.Code, w.Body.String())
	}

	w = req(t, h, "GET", "/api/mounts", s.Token(), "127.0.0.1:1234", "")
	var mounts []MountView
	json.Unmarshal(w.Body.Bytes(), &mounts)
	if len(mounts) != 1 || mounts[0].LocalPath != "/home/u/FileYard" {
		t.Fatalf("mounts = %+v", mounts)
	}

	w = req(t, h, "DELETE", "/api/mounts/m1", s.Token(), "127.0.0.1:1234", "")
	if w.Code != http.StatusOK {
		t.Errorf("remove = %d", w.Code)
	}
	if st.lastCall != "remove:m1" {
		t.Errorf("remove reached the daemon as %q", st.lastCall)
	}
}

// An empty mounts list must serialize as [] and not null, or the page's
// .length check throws and the UI shows nothing at all.
func TestEmptyMountsSerializeAsAnArray(t *testing.T) {
	s, _, h := newTestServer(t)

	w := req(t, h, "GET", "/api/mounts", s.Token(), "127.0.0.1:1234", "")
	if got := strings.TrimSpace(w.Body.String()); got != "[]" {
		t.Errorf("empty mounts = %q, want []", got)
	}
}

func TestSpacesAreOfferedToTheSettingsPage(t *testing.T) {
	s, _, h := newTestServer(t)

	w := req(t, h, "GET", "/api/spaces", s.Token(), "127.0.0.1:1234", "")
	if w.Code != http.StatusOK {
		t.Fatalf("spaces = %d, body %s", w.Code, w.Body.String())
	}
	var spaces []SpaceView
	if err := json.Unmarshal(w.Body.Bytes(), &spaces); err != nil {
		t.Fatal(err)
	}
	if len(spaces) != 1 || spaces[0].Name != "My Files" {
		t.Errorf("spaces = %+v; the page would have nothing to choose from", spaces)
	}

	// And it needs the token like everything else.
	if w := req(t, h, "GET", "/api/spaces", "", "127.0.0.1:1234", ""); w.Code != http.StatusUnauthorized {
		t.Errorf("unauthenticated spaces = %d, want 401", w.Code)
	}
}

// --- the endpoint file ------------------------------------------------------

// Anything that can read this file can control the daemon: point a mount
// anywhere, or learn which server the user syncs with. On a shared machine
// that matters.
func TestTheEndpointFileIsOwnerOnly(t *testing.T) {
	s, _, _ := newTestServer(t)
	dir := t.TempDir()

	if err := s.WriteEndpoint(dir); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "endpoint.json"))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("endpoint.json is %o, want 600; another user could control this daemon", perm)
	}

	got, err := ReadEndpoint(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.Token != s.Token() {
		t.Error("the round trip lost the token")
	}

	if err := RemoveEndpoint(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadEndpoint(dir); err == nil {
		t.Error("the endpoint file survived removal; the tray would offer a dead UI")
	}
	// Removing it twice is not an error: shutdown paths run more than once.
	if err := RemoveEndpoint(dir); err != nil {
		t.Errorf("removing an absent endpoint failed: %v", err)
	}
}

func TestTokensDifferPerServer(t *testing.T) {
	a, _, _ := newTestServer(t)
	b, _, _ := newTestServer(t)
	if a.Token() == b.Token() {
		t.Error("two servers generated the same local token")
	}
	if len(a.Token()) < 32 {
		t.Errorf("the local token is only %d characters", len(a.Token()))
	}
}

// A caller asking for a million lines gets the cap, not the whole file read into
// memory to answer one poll from a page that shows a few hundred.
func TestTheLogTailIsBounded(t *testing.T) {
	s, st, h := newTestServer(t)

	w := req(t, h, "GET", "/api/logs?lines=100000", s.Token(), "127.0.0.1:1234", "")
	if w.Code != http.StatusOK {
		t.Fatalf("logs = %d: %s", w.Code, w.Body.String())
	}
	if want := "logs:" + strconv.Itoa(maxLogLines); st.lastCall != want {
		t.Errorf("asked the daemon for %q, want %q", st.lastCall, want)
	}

	var view LogView
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.Path == "" || len(view.Lines) == 0 {
		t.Errorf("the page got nothing useful back: %+v", view)
	}
}

func TestListFoldersRoutesSpaceAndPath(t *testing.T) {
	s, st, h := newTestServer(t)
	st.folders = []FolderView{{Name: "Photos", Path: "Photos"}, {Name: "2026", Path: "Photos/2026"}}

	w := req(t, h, "GET", "/api/spaces/sp1/folders?path=Photos", s.Token(), "127.0.0.1:1234", "")
	if w.Code != http.StatusOK {
		t.Fatalf("list folders = %d: %s", w.Code, w.Body.String())
	}
	if want := "folders:sp1:Photos"; st.lastCall != want {
		t.Errorf("daemon asked for %q, want %q", st.lastCall, want)
	}

	var got []FolderView
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Name != "Photos" || got[1].Path != "Photos/2026" {
		t.Errorf("unexpected folders in response: %+v", got)
	}
}

// A nil slice from the daemon (an empty folder) must still be a JSON array,
// not null -- the settings page renders it with .map, which throws on null.
func TestListFoldersNeverReturnsNull(t *testing.T) {
	s, _, h := newTestServer(t)

	w := req(t, h, "GET", "/api/spaces/sp1/folders?path=", s.Token(), "127.0.0.1:1234", "")
	if w.Code != http.StatusOK {
		t.Fatalf("list folders = %d: %s", w.Code, w.Body.String())
	}
	if got := strings.TrimSpace(w.Body.String()); got != "[]" {
		t.Errorf("body = %q, want []", got)
	}
}

func TestPickLocalFolderReturnsThePath(t *testing.T) {
	s, st, h := newTestServer(t)
	st.pickPath = "/home/alice/Photos"

	w := req(t, h, "POST", "/api/browse/local", s.Token(), "127.0.0.1:1234", "{}")
	if w.Code != http.StatusOK {
		t.Fatalf("pick local folder = %d: %s", w.Code, w.Body.String())
	}
	var got struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Path != "/home/alice/Photos" {
		t.Errorf("path = %q, want /home/alice/Photos", got.Path)
	}
}

// Cancelling the dialog is an ordinary outcome, not an error: an empty path
// with a 200 must not be confused with "no picker is available at all".
func TestPickLocalFolderReportsUnavailableSeparatelyFromCancel(t *testing.T) {
	s, st, h := newTestServer(t)
	st.pickErr = errors.New("no folder picker is available on this system")

	w := req(t, h, "POST", "/api/browse/local", s.Token(), "127.0.0.1:1234", "{}")
	if w.Code != http.StatusNotImplemented {
		t.Fatalf("pick local folder with no picker = %d, want 501: %s", w.Code, w.Body.String())
	}
}
