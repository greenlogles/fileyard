package httpapi

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/config"
	"github.com/greenlogles/fileyard/internal/dbtest"
	"github.com/greenlogles/fileyard/internal/files"
	"github.com/greenlogles/fileyard/internal/index"
	"github.com/greenlogles/fileyard/internal/snapshot"
	"github.com/greenlogles/fileyard/internal/space"
	"github.com/greenlogles/fileyard/internal/storage"
	"github.com/greenlogles/fileyard/internal/version"
)

type snapFixture struct {
	h        http.Handler
	spaceID  string
	dataset  string // the space root, which is also the fake dataset's mountpoint
	owner    session
	guest    session
	versions *version.Service
}

type session struct{ token, csrf string }

// newSnapFixture discovers <tmp>/shares/alex with snapshots=1 and fakes it as
// a ZFS dataset holding two snapshots:
//
//	old  (Nov 1):  docs/a.txt = "v1"
//	new  (Dec 1):  docs/a.txt = "v2", shared/s.txt = "s1"
//
// The live file docs/a.txt is "live".
func newSnapFixture(t *testing.T, attach string, source ...string) *snapFixture {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	shares := filepath.Join(root, "shares")
	alex := filepath.Join(shares, "alex")
	t.Cleanup(snapshot.FakeMountpoint(alex))

	writeAt := func(p, body string, mt time.Time) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
	nov := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	dec := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	snaps := filepath.Join(alex, ".zfs", "snapshot")
	writeAt(filepath.Join(snaps, "old", "docs", "a.txt"), "v1", nov.Add(-time.Hour))
	writeAt(filepath.Join(snaps, "old", ".yf", "trash", "t.txt"), "trash", nov)
	writeAt(filepath.Join(snaps, "new", "docs", "a.txt"), "v2", dec.Add(-time.Hour))
	writeAt(filepath.Join(snaps, "new", "shared", "s.txt"), "s1", dec.Add(-time.Hour))
	os.Chtimes(filepath.Join(snaps, "old"), nov, nov)
	os.Chtimes(filepath.Join(snaps, "new"), dec, dec)
	writeAt(filepath.Join(alex, "docs", "a.txt"), "live", time.Now().Add(-time.Minute))
	writeAt(filepath.Join(alex, "shared", "s.txt"), "s-live", time.Now().Add(-time.Minute))

	d := dbtest.Open(t)
	as := auth.NewService(d)
	owner, err := as.CreateUser(ctx, "owner@example.com", "password123", "Owner", false)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := space.ParseAttach(shares + "/*" + attach)
	if err != nil {
		t.Fatal(err)
	}
	if err := space.CheckAttach(entries, filepath.Join(root, "data")); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	spaces := space.NewService(d, filepath.Join(root, "data", "spaces")).
		WithDiscovery(entries, filepath.Join(root, "data", "cache"), log)
	if len(source) > 0 {
		spaces.WithSnapshots(source[0])
	}
	if _, err := spaces.Discover(ctx); err != nil {
		t.Fatal(err)
	}
	all, err := spaces.ListAll(ctx)
	if err != nil || len(all) != 1 {
		t.Fatalf("discovered %d spaces (%v), want 1", len(all), err)
	}
	sp := all[0]

	guest, err := as.CreateUser(ctx, "guest@example.com", "password123", "Guest", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := spaces.AddGrant(ctx, sp.ID, "shared", guest.ID, space.RoleViewer, owner.ID); err != nil {
		t.Fatal(err)
	}
	sess := func(uid string) session {
		tok, s, err := as.CreateSession(ctx, uid, "test", "127.0.0.1")
		if err != nil {
			t.Fatal(err)
		}
		return session{tok, s.CSRFToken}
	}

	idx := index.NewScanner(d, spaces, log)
	versions := version.NewService(d, version.Policy{})
	fs := files.NewService(spaces, idx, 0)
	h := New(Deps{
		Config: config.Config{}, Log: log, Auth: as, Spaces: spaces,
		Files: fs, Index: idx, Versions: versions, UI: http.NotFoundHandler(),
	}).Handler()
	return &snapFixture{h: h, spaceID: sp.ID, dataset: alex, owner: sess(owner.ID), guest: sess(guest.ID), versions: versions}
}

func (f *snapFixture) do(t *testing.T, who session, method, path string, body io.Reader) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, body)
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: who.token})
	r.Header.Set(csrfHeader, who.csrf)
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	return w
}

func (f *snapFixture) base() string { return "/api/spaces/" + f.spaceID }

func TestSnapshotBrowsing(t *testing.T) {
	f := newSnapFixture(t, "?snapshots=1")

	w := f.do(t, f.owner, http.MethodGet, f.base()+"/snapshots", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("list snapshots = %d %s", w.Code, w.Body)
	}
	var list struct {
		Snapshots []snapshot.Snapshot `json:"snapshots"`
	}
	json.Unmarshal(w.Body.Bytes(), &list)
	if len(list.Snapshots) != 2 || list.Snapshots[0].Name != "new" || list.Snapshots[1].Name != "old" {
		t.Fatalf("snapshots = %+v, want new, old", list.Snapshots)
	}

	// A folder as it was, with the sidecar hidden exactly as it is live.
	w = f.do(t, f.owner, http.MethodGet, f.base()+"/snapshots/old/files?path=", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("list old root = %d %s", w.Code, w.Body)
	}
	if body := w.Body.String(); !strings.Contains(body, `"docs"`) || strings.Contains(body, ".yf") {
		t.Errorf("old root listing = %s; want docs and no .yf", body)
	}

	w = f.do(t, f.owner, http.MethodGet, f.base()+"/snapshots/old/file?path=docs/a.txt", nil)
	if w.Code != http.StatusOK || w.Body.String() != "v1" {
		t.Errorf("old docs/a.txt = %d %q, want v1", w.Code, w.Body)
	}

	// The live listing never shows .zfs.
	w = f.do(t, f.owner, http.MethodGet, f.base()+"/files?path=", nil)
	if strings.Contains(w.Body.String(), ".zfs") {
		t.Errorf("live listing exposes .zfs: %s", w.Body)
	}
	w = f.do(t, f.owner, http.MethodGet, f.base()+"/file?path=.zfs/snapshot/old/docs/a.txt", nil)
	if w.Code != http.StatusBadRequest {
		t.Errorf("reading through .zfs on the live space = %d, want 400", w.Code)
	}

	// Snapshot names are looked up, never joined onto a path. A literal ".."
	// never reaches the handler: the router redirects to the cleaned URL.
	for _, name := range []string{"..", "missing", url.PathEscape("../alex"), url.PathEscape("old/../new")} {
		w = f.do(t, f.owner, http.MethodGet, f.base()+"/snapshots/"+name+"/files?path=", nil)
		if w.Code == http.StatusOK {
			t.Errorf("snapshot %q = 200, want a refusal", name)
		}
		if name != ".." && w.Code != http.StatusNotFound {
			t.Errorf("snapshot %q = %d, want 404", name, w.Code)
		}
	}

	// Several files as one archive, from the snapshot, named after it.
	w = f.do(t, f.owner, http.MethodPost, f.base()+"/snapshots/old/zip", strings.NewReader(`{"paths":["docs"]}`))
	if w.Code != http.StatusOK {
		t.Fatalf("zip = %d %s", w.Code, w.Body)
	}
	if cd := w.Header().Get("Content-Disposition"); !strings.Contains(cd, "old") {
		t.Errorf("zip name %q does not name the snapshot", cd)
	}
	zr, err := zip.NewReader(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	if len(zr.File) != 1 || zr.File[0].Name != "docs/a.txt" {
		t.Fatalf("zip entries = %v, want docs/a.txt", zr.File)
	}
	rc, _ := zr.File[0].Open()
	got, _ := io.ReadAll(rc)
	if string(got) != "v1" {
		t.Errorf("zipped docs/a.txt = %q, want v1", got)
	}
}

func TestSnapshotHistoryDownloadRestoreDelete(t *testing.T) {
	f := newSnapFixture(t, "?snapshots=1")

	w := f.do(t, f.owner, http.MethodGet, f.base()+"/versions?path=docs/a.txt", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("versions = %d %s", w.Code, w.Body)
	}
	var res struct {
		Versions []struct {
			ID       string `json:"id"`
			Source   string `json:"source"`
			Snapshot string `json:"snapshot"`
			Size     int64  `json:"size"`
		} `json:"versions"`
		Snapshots struct {
			Enabled bool   `json:"enabled"`
			Partial bool   `json:"partial"`
			Problem string `json:"problem"`
		} `json:"snapshots"`
	}
	json.Unmarshal(w.Body.Bytes(), &res)
	if !res.Snapshots.Enabled || res.Snapshots.Problem != "" || res.Snapshots.Partial {
		t.Fatalf("snapshot status = %+v", res.Snapshots)
	}
	if len(res.Versions) != 2 || res.Versions[0].Snapshot != "new" || res.Versions[1].Snapshot != "old" ||
		res.Versions[0].Source != "zfs" {
		t.Fatalf("versions = %+v, want new then old from zfs", res.Versions)
	}
	oldID := res.Versions[1].ID

	w = f.do(t, f.owner, http.MethodGet, f.base()+"/versions/"+oldID, nil)
	if w.Code != http.StatusOK || w.Body.String() != "v1" {
		t.Errorf("download snapshot version = %d %q, want v1", w.Code, w.Body)
	}

	// Never deleted from here: the snapshot belongs to whoever took it.
	w = f.do(t, f.owner, http.MethodDelete, f.base()+"/versions/"+oldID, nil)
	if w.Code != http.StatusConflict {
		t.Errorf("delete snapshot version = %d, want 409", w.Code)
	}
	if _, err := os.Stat(filepath.Join(f.dataset, ".zfs", "snapshot", "old", "docs", "a.txt")); err != nil {
		t.Errorf("snapshot file gone after a refused delete: %v", err)
	}

	w = f.do(t, f.owner, http.MethodPost, f.base()+"/versions/"+oldID+"/restore", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("restore = %d %s", w.Code, w.Body)
	}
	if b, _ := os.ReadFile(filepath.Join(f.dataset, "docs", "a.txt")); string(b) != "v1" {
		t.Errorf("live after restore = %q, want v1", b)
	}

	// A forged id is a missing version, not a path into the snapshot.
	for _, id := range []string{"zfs:", "zfs:!!", snapshotVersionID("old", "../../etc/passwd"),
		snapshotVersionID("../old", "docs/a.txt")} {
		w = f.do(t, f.owner, http.MethodGet, f.base()+"/versions/"+id, nil)
		if w.Code != http.StatusNotFound {
			t.Errorf("forged id %q = %d, want 404", id, w.Code)
		}
	}
}

// A folder grant is a path, and a snapshot is the same tree at another time:
// the grant reaches the same folder in a snapshot and nothing else.
func TestSnapshotsHonourFolderGrants(t *testing.T) {
	f := newSnapFixture(t, "?snapshots=1")

	w := f.do(t, f.guest, http.MethodGet, f.base()+"/snapshots/new/file?path=shared/s.txt", nil)
	if w.Code != http.StatusOK || w.Body.String() != "s1" {
		t.Errorf("guest reading its granted folder in a snapshot = %d %q", w.Code, w.Body)
	}
	if w := f.do(t, f.guest, http.MethodGet, f.base()+"/snapshots/old/file?path=docs/a.txt", nil); w.Code == http.StatusOK {
		t.Errorf("guest read docs/a.txt from a snapshot outside its grant")
	}
	if w := f.do(t, f.guest, http.MethodGet, f.base()+"/snapshots/old/files?path=", nil); w.Code == http.StatusOK {
		t.Errorf("guest listed the snapshot root outside its grant")
	}
	w = f.do(t, f.guest, http.MethodPost, f.base()+"/snapshots/old/zip", strings.NewReader(`{"paths":["docs"]}`))
	if w.Code == http.StatusOK {
		t.Errorf("guest zipped docs from a snapshot outside its grant")
	}
	id := snapshotVersionID("old", "docs/a.txt")
	if w := f.do(t, f.guest, http.MethodGet, f.base()+"/versions/"+id, nil); w.Code != http.StatusNotFound {
		t.Errorf("guest downloaded an out-of-grant snapshot version: %d", w.Code)
	}
	if w := f.do(t, f.guest, http.MethodPost, f.base()+"/versions/"+snapshotVersionID("new", "shared/s.txt")+"/restore", nil); w.Code != http.StatusNotFound {
		t.Errorf("viewer restored a snapshot version: %d", w.Code)
	}
}

// FILEYARD_SNAPSHOTS=zfs covers attached spaces too, without the option.
func TestServerSnapshotsCoverAttachedSpaces(t *testing.T) {
	f := newSnapFixture(t, "", "zfs")
	w := f.do(t, f.owner, http.MethodGet, f.base()+"/snapshots", nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"new"`) {
		t.Errorf("snapshots with FILEYARD_SNAPSHOTS=zfs = %d %s", w.Code, w.Body)
	}
}

func TestSnapshotsAreOptIn(t *testing.T) {
	f := newSnapFixture(t, "")
	if w := f.do(t, f.owner, http.MethodGet, f.base()+"/snapshots", nil); w.Code != http.StatusNotFound {
		t.Errorf("snapshots without the attach option = %d, want 404", w.Code)
	}
	w := f.do(t, f.owner, http.MethodGet, f.base()+"/versions?path=docs/a.txt", nil)
	if strings.Contains(w.Body.String(), `"zfs"`) || strings.Contains(w.Body.String(), `"snapshots"`) {
		t.Errorf("versions without the attach option mention snapshots: %s", w.Body)
	}
}

// TestCreatedSpaceSnapshots covers FILEYARD_SNAPSHOTS=zfs: a space created
// under <data>/spaces, where the data directory is the dataset, has its
// snapshots beside its built-in versions, and nothing else in the data
// directory is reachable through them.
func TestCreatedSpaceSnapshots(t *testing.T) {
	for _, tc := range []struct {
		source string
		on     bool
	}{{"zfs", true}, {"", false}, {"off", false}} {
		t.Run("source="+tc.source, func(t *testing.T) {
			ctx := context.Background()
			data := filepath.Join(t.TempDir(), "data")
			t.Cleanup(snapshot.FakeMountpoint(data))

			d := dbtest.Open(t)
			as := auth.NewService(d)
			owner, err := as.CreateUser(ctx, "owner@example.com", "password123", "Owner", false)
			if err != nil {
				t.Fatal(err)
			}
			spaces := space.NewService(d, filepath.Join(data, "spaces")).WithSnapshots(tc.source)
			sp, err := spaces.Create(ctx, "Alex AI", owner.ID, false)
			if err != nil {
				t.Fatal(err)
			}
			live := filepath.Join(data, "spaces", sp.Slug)
			write := func(p, body string, mt time.Time) {
				t.Helper()
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
				os.Chtimes(p, mt, mt)
			}
			nov := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
			snap := filepath.Join(data, ".zfs", "snapshot", "old")
			write(filepath.Join(snap, "spaces", sp.Slug, "docs", "a.txt"), "v1", nov.Add(-time.Hour))
			write(filepath.Join(snap, "spaces", sp.Slug, ".yf", "versions", "x"), "sidecar", nov)
			write(filepath.Join(snap, "fileyard.db"), "database", nov)
			os.Chtimes(snap, nov, nov)

			// A built-in version from .yf, then the live file.
			write(filepath.Join(live, "docs", "a.txt"), "built-in", time.Now().Add(-time.Hour))
			versions := version.NewService(d, version.Policy{})
			backend, err := spaces.Backend(ctx, sp.ID)
			if err != nil {
				t.Fatal(err)
			}
			root, err := backend.(storage.RootedLocalTree).OpenRoot()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := versions.Capture(ctx, sp.ID, root, "docs/a.txt", owner.ID); err != nil {
				t.Fatal(err)
			}
			root.Close()
			write(filepath.Join(live, "docs", "a.txt"), "live", time.Now().Add(-time.Minute))

			log := slog.New(slog.NewTextHandler(io.Discard, nil))
			idx := index.NewScanner(d, spaces, log)
			h := New(Deps{
				Config: config.Config{}, Log: log, Auth: as, Spaces: spaces,
				Files: files.NewService(spaces, idx, 0), Index: idx, Versions: versions, UI: http.NotFoundHandler(),
			}).Handler()
			tok, s, err := as.CreateSession(ctx, owner.ID, "test", "127.0.0.1")
			if err != nil {
				t.Fatal(err)
			}
			f := &snapFixture{h: h, spaceID: sp.ID, owner: session{tok, s.CSRFToken}}

			w := f.do(t, f.owner, http.MethodGet, "/api/spaces", nil)
			if got := strings.Contains(w.Body.String(), `"snapshots":true`); got != tc.on {
				t.Errorf("space list offers snapshots = %v, want %v: %s", got, tc.on, w.Body)
			}
			w = f.do(t, f.owner, http.MethodGet, f.base()+"/snapshots", nil)
			if !tc.on {
				if w.Code != http.StatusNotFound {
					t.Errorf("snapshots while off = %d, want 404", w.Code)
				}
				return
			}
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"old"`) {
				t.Fatalf("snapshots = %d %s", w.Code, w.Body)
			}

			// The snapshot is rooted at the space, not the data directory.
			w = f.do(t, f.owner, http.MethodGet, f.base()+"/snapshots/old/files?path=", nil)
			if body := w.Body.String(); w.Code != http.StatusOK || !strings.Contains(body, `"docs"`) ||
				strings.Contains(body, ".yf") || strings.Contains(body, "fileyard.db") {
				t.Errorf("snapshot root = %d %s; want docs only", w.Code, body)
			}
			for _, p := range []string{"../fileyard.db", ".yf/versions/x"} {
				w = f.do(t, f.owner, http.MethodGet, f.base()+"/snapshots/old/file?path="+url.QueryEscape(p), nil)
				if w.Code == http.StatusOK {
					t.Errorf("snapshot file %q = 200 %q, want a refusal", p, w.Body)
				}
			}

			// History holds both: the .yf version and the snapshot copy.
			w = f.do(t, f.owner, http.MethodGet, f.base()+"/versions?path=docs/a.txt", nil)
			body := w.Body.String()
			if w.Code != http.StatusOK || !strings.Contains(body, `"source":"fileyard"`) || !strings.Contains(body, `"source":"zfs"`) {
				t.Errorf("history = %d %s; want a fileyard and a zfs version", w.Code, body)
			}
		})
	}
}
