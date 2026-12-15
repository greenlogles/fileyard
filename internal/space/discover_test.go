package space

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/db"
	"github.com/greenlogles/fileyard/internal/dbtest"
	"github.com/greenlogles/fileyard/internal/storage"
)

func TestParseAttach(t *testing.T) {
	tests := []struct {
		in      string
		want    []AttachEntry
		wantErr bool
	}{
		{in: "", want: nil},
		{in: "/srv/media", want: []AttachEntry{{Raw: "/srv/media", Dir: "/srv/media"}}},
		{in: "/pool/devices/*?readonly=1:/pool/apps/*?thumbs=0", want: []AttachEntry{
			{Raw: "/pool/devices/*?readonly=1", Dir: "/pool/devices", Split: true, ReadOnly: true},
			{Raw: "/pool/apps/*?thumbs=0", Dir: "/pool/apps", Split: true, NoThumbs: true},
		}},
		{in: "/shares/*?snapshots=1", want: []AttachEntry{
			{Raw: "/shares/*?snapshots=1", Dir: "/shares", Split: true, Snapshots: true},
		}},
		{in: "/a?snapshot=1", wantErr: true},
		{in: " /a/ : /b ", want: []AttachEntry{{Raw: "/a/", Dir: "/a"}, {Raw: "/b", Dir: "/b"}}},
		{in: "relative/dir", wantErr: true},
		{in: "/", wantErr: true},
		{in: "/a/*/b", wantErr: true},
		{in: "/a?readonyl=1", wantErr: true}, // a typo must not leave a backup writable
		{in: "/a?readonly=maybe", wantErr: true},
	}
	for _, tt := range tests {
		got, err := ParseAttach(tt.in)
		if (err != nil) != tt.wantErr {
			t.Errorf("ParseAttach(%q) error = %v, wantErr %v", tt.in, err, tt.wantErr)
			continue
		}
		if tt.wantErr {
			continue
		}
		if len(got) != len(tt.want) {
			t.Errorf("ParseAttach(%q) = %+v, want %+v", tt.in, got, tt.want)
			continue
		}
		for i := range got {
			if got[i] != tt.want[i] {
				t.Errorf("ParseAttach(%q)[%d] = %+v, want %+v", tt.in, i, got[i], tt.want[i])
			}
		}
	}
}

func TestCheckAttachRefusesOverlap(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "data")
	pool := filepath.Join(root, "pool")
	for _, d := range []string{data, filepath.Join(pool, "devices"), filepath.Join(pool, "apps")} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(root, "alias")
	if err := os.Symlink(filepath.Join(pool, "devices"), link); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		attach  string
		wantErr bool
	}{
		{"siblings", pool + "/devices/*:" + pool + "/apps/*", false},
		{"nested", pool + "/*:" + pool + "/apps/*", true},
		{"same folder twice", pool + "/apps:" + pool + "/apps/*", true},
		{"through a symlink", pool + "/devices/*:" + link, true},
		{"contains data", root + "/*", true},
		{"inside data", data + "/spaces/*", true},
		{"not mounted yet", root + "/later/*", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			entries, err := ParseAttach(tt.attach)
			if err != nil {
				t.Fatal(err)
			}
			err = CheckAttach(entries, data)
			if (err != nil) != tt.wantErr {
				t.Fatalf("CheckAttach(%q) error = %v, wantErr %v", tt.attach, err, tt.wantErr)
			}
		})
	}
}

func TestDisplayNames(t *testing.T) {
	got := displayNames([]string{
		"/pool/devices/laptop", "/pool/backups/laptop", "/pool/devices/phone",
		"/a/x/same", "/b/x/same",
	})
	want := map[string]string{
		"/pool/devices/laptop": "laptop · devices",
		"/pool/backups/laptop": "laptop · backups",
		"/pool/devices/phone":  "phone",
		"/a/x/same":            "same · x · a",
		"/b/x/same":            "same · x · b",
	}
	for p, w := range want {
		if got[p] != w {
			t.Errorf("displayNames[%s] = %q, want %q", p, got[p], w)
		}
	}
}

// discFixture is a pool with two device folders, served by split entries.
type discFixture struct {
	svc     *Service
	auth    *auth.Service
	db      *db.DB
	admin   *auth.User
	devices string
	apps    string
	cache   string
}

func newDiscFixture(t *testing.T, attach func(devices, apps string) string) *discFixture {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	f := &discFixture{
		devices: filepath.Join(root, "pool", "devices"),
		apps:    filepath.Join(root, "pool", "apps"),
		cache:   filepath.Join(root, "data", "cache"),
	}
	for _, d := range []string{"laptop", "phone"} {
		mustMkdir(t, filepath.Join(f.devices, d))
	}
	mustMkdir(t, filepath.Join(f.apps, "immich"))
	mustMkdir(t, filepath.Join(f.devices, ".hidden"))
	mustMkdir(t, filepath.Join(f.devices, "lost+found"))
	if err := os.WriteFile(filepath.Join(f.devices, "not-a-folder"), []byte("x"), 0o640); err != nil {
		t.Fatal(err)
	}

	f.db = dbtest.Open(t)
	f.auth = auth.NewService(f.db)
	admin, err := f.auth.CreateUser(ctx, "admin@example.com", "password123", "Admin", true)
	if err != nil {
		t.Fatal(err)
	}
	f.admin = admin

	entries, err := ParseAttach(attach(f.devices, f.apps))
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckAttach(entries, filepath.Join(root, "data")); err != nil {
		t.Fatal(err)
	}
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	f.svc = NewService(f.db, filepath.Join(root, "data", "spaces")).WithDiscovery(entries, f.cache, quiet)
	return f
}

func mustMkdir(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0o750); err != nil {
		t.Fatal(err)
	}
}

func (f *discFixture) discover(t *testing.T) []EntryStatus {
	t.Helper()
	st, err := f.svc.Discover(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func (f *discFixture) spaceAt(t *testing.T, p string) *Space {
	t.Helper()
	spaces, err := f.svc.ListAll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for i := range spaces {
		var dp string
		_ = f.db.QueryRowContext(context.Background(),
			`SELECT COALESCE(disk_path, '') FROM spaces WHERE id = ?`, spaces[i].ID).Scan(&dp)
		if dp == p {
			return &spaces[i]
		}
	}
	return nil
}

func TestDiscoverAssignsEverythingToTheOnlyUser(t *testing.T) {
	f := newDiscFixture(t, func(dev, apps string) string { return dev + "/*?readonly=1:" + apps + "/*?thumbs=0&snapshots=1" })
	st := f.discover(t)
	if st[0].Folders != 2 || st[1].Folders != 1 {
		t.Fatalf("folders = %d, %d; want 2, 1 (hidden, lost+found and files skipped)", st[0].Folders, st[1].Folders)
	}

	laptop := f.spaceAt(t, filepath.Join(f.devices, "laptop"))
	if laptop == nil {
		t.Fatal("laptop was not given to the only user")
	}
	if laptop.OwnerID != f.admin.ID || laptop.Origin != OriginDiscovered || laptop.Name != "laptop" {
		t.Errorf("laptop = %+v", laptop)
	}
	if laptop.ReadOnly != ReadOnlyServer {
		t.Errorf("laptop.ReadOnly = %q, want %q", laptop.ReadOnly, ReadOnlyServer)
	}
	immich := f.spaceAt(t, filepath.Join(f.apps, "immich"))
	if immich == nil || immich.ReadOnly != "" || !immich.NoThumbs || !immich.Snapshots {
		t.Fatalf("immich = %+v, want writable with thumbnails off and snapshots on", immich)
	}
	if laptop.Snapshots {
		t.Error("laptop.Snapshots = true; its entry did not ask for them")
	}
	if f.svc.Thumbnails(immich.ID) {
		t.Error("Thumbnails(immich) = true, want false")
	}

	// A second pass changes nothing.
	f.discover(t)
	spaces, _ := f.svc.ListAll(context.Background())
	if len(spaces) != 3 {
		t.Errorf("after a second pass: %d spaces, want 3", len(spaces))
	}
}

func TestDiscoverWaitsForAnOwnerWhenThereAreSeveralUsers(t *testing.T) {
	f := newDiscFixture(t, func(dev, apps string) string { return dev + "/*" })
	ctx := context.Background()
	bob, err := f.auth.CreateUser(ctx, "bob@example.com", "password123", "Bob", false)
	if err != nil {
		t.Fatal(err)
	}
	// A third user, so deleting Bob below still leaves a choice to make.
	if _, err := f.auth.CreateUser(ctx, "carol@example.com", "password123", "Carol", false); err != nil {
		t.Fatal(err)
	}
	f.discover(t)

	st, err := f.svc.Discovery(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Pending) != 2 {
		t.Fatalf("pending = %+v, want laptop and phone", st.Pending)
	}
	if spaces, _ := f.svc.ListForUser(ctx, f.admin.ID); len(spaces) != 0 {
		t.Fatalf("an admin can see %d unassigned spaces; discovery must grant nobody access", len(spaces))
	}

	laptop := filepath.Join(f.devices, "laptop")
	created, err := f.svc.Assign(ctx, []string{laptop}, bob.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(created) != 1 {
		t.Fatalf("created = %+v", created)
	}
	role, err := f.svc.Resolve(ctx, bob.ID, created[0].ID, "")
	if err != nil || role != RoleManager {
		t.Fatalf("bob's role = %q, %v; want manager", role, err)
	}
	if _, err := f.svc.Resolve(ctx, f.admin.ID, created[0].ID, ""); !errors.Is(err, ErrForbidden) {
		t.Fatalf("admin's access = %v, want forbidden", err)
	}
	if _, err := f.svc.Backend(ctx, created[0].ID); err != nil {
		t.Fatalf("the new space cannot be opened straight away: %v", err)
	}
	if _, err := f.svc.Assign(ctx, []string{laptop}, bob.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("assigning twice = %v, want not found", err)
	}

	// Deleting the owner cascades the space away; the folder comes back as
	// pending rather than being lost.
	if err := f.auth.DeleteUser(ctx, bob.ID); err != nil {
		t.Fatal(err)
	}
	f.discover(t)
	st, _ = f.svc.Discovery(ctx)
	if len(st.Pending) != 2 {
		t.Fatalf("after the owner was deleted: pending = %+v, want both again", st.Pending)
	}
}

func TestReadOnlySpaceRefusesWritesButNotManagement(t *testing.T) {
	f := newDiscFixture(t, func(dev, apps string) string { return dev + "/*?readonly=1" })
	ctx := context.Background()
	f.discover(t)
	laptop := f.spaceAt(t, filepath.Join(f.devices, "laptop"))

	if _, err := f.svc.Require(ctx, f.admin.ID, laptop.ID, "", RoleViewer); err != nil {
		t.Fatalf("read: %v", err)
	}
	_, err := f.svc.Require(ctx, f.admin.ID, laptop.ID, "x.txt", RoleEditor)
	if !errors.Is(err, ErrReadOnly) || !errors.Is(err, ErrForbidden) {
		t.Fatalf("write: %v, want read-only (and forbidden)", err)
	}
	if _, err := f.svc.Require(ctx, f.admin.ID, laptop.ID, "", RoleManager); err != nil {
		t.Fatalf("manage members of a read-only space: %v", err)
	}

	b, err := f.svc.Backend(ctx, laptop.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Create(ctx, "x.txt"); !errors.Is(err, storage.ErrReadOnly) {
		t.Fatalf("backend write: %v, want ErrReadOnly", err)
	}
	if b.Capabilities().Has(storage.CapVersioning) {
		t.Error("a read-only space claims versioning")
	}
	// Nothing written into the tree; thumbnails go to the cache.
	if _, err := os.Stat(filepath.Join(f.devices, "laptop", ".yf")); !os.IsNotExist(err) {
		t.Errorf(".yf in a read-only tree: %v", err)
	}
	if got, want := b.LocalScratch(), filepath.Join(f.cache, laptop.ID); got != want {
		t.Errorf("scratch = %s, want %s", got, want)
	}
}

// A folder created by root on the host is readable but not writable by the
// server's user. Opening it writable fails at the sidecar mkdir, which used to
// surface as a 500 on every listing; it must be served read-only instead, and
// become writable again once the ownership is fixed.
func TestUnwritableDiscoveredFolderIsReadOnly(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permissions")
	}
	tests := []struct {
		name  string
		setup func(t *testing.T, dir string) (lock, unlock string)
	}{
		{"folder", func(t *testing.T, dir string) (string, string) { return dir, dir }},
		{"leftover sidecar", func(t *testing.T, dir string) (string, string) {
			side := filepath.Join(dir, ".yf")
			mustMkdir(t, side)
			return side, side
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newDiscFixture(t, func(dev, apps string) string { return apps + "/*" })
			ctx := context.Background()
			dir := filepath.Join(f.apps, "immich")
			lock, unlock := tt.setup(t, dir)
			if err := os.Chmod(lock, 0o555); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(unlock, 0o755) })

			f.discover(t)
			sp := f.spaceAt(t, dir)
			if sp == nil || sp.ReadOnly != ReadOnlyPermission {
				t.Fatalf("space = %+v, want read-only %q", sp, ReadOnlyPermission)
			}
			b, err := f.svc.Backend(ctx, sp.ID)
			if err != nil {
				t.Fatalf("backend of an unwritable folder: %v", err)
			}
			if _, err := b.Create(ctx, "x.txt"); !errors.Is(err, storage.ErrReadOnly) {
				t.Fatalf("backend write: %v, want ErrReadOnly", err)
			}

			if err := os.Chmod(unlock, 0o755); err != nil {
				t.Fatal(err)
			}
			f.discover(t)
			if sp = f.spaceAt(t, dir); sp == nil || sp.ReadOnly != "" {
				t.Fatalf("after chmod: space = %+v, want writable", sp)
			}
			if _, err := f.svc.Backend(ctx, sp.ID); err != nil {
				t.Fatalf("backend after chmod: %v", err)
			}
		})
	}
}

func TestWritableDiscoveredSpaceKeepsItsSidecarInTree(t *testing.T) {
	f := newDiscFixture(t, func(dev, apps string) string { return apps + "/*" })
	ctx := context.Background()
	f.discover(t)
	immich := f.spaceAt(t, filepath.Join(f.apps, "immich"))
	b, err := f.svc.Backend(ctx, immich.ID)
	if err != nil {
		t.Fatal(err)
	}
	w, err := b.Create(ctx, "photo.jpg")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("jpeg")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(f.apps, "immich", "photo.jpg")); err != nil {
		t.Fatalf("the write did not land in the real folder: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.apps, "immich", ".yf", "tmp")); err != nil {
		t.Fatalf("no in-tree sidecar: %v", err)
	}
}

func TestMissingFolderIsHiddenThenRemovedAfterGrace(t *testing.T) {
	f := newDiscFixture(t, func(dev, apps string) string { return dev + "/*" })
	ctx := context.Background()
	f.discover(t)
	phonePath := filepath.Join(f.devices, "phone")
	phone := f.spaceAt(t, phonePath)
	if phone == nil {
		t.Fatal("phone not discovered")
	}

	// Hidden at once, kept while the grace period runs.
	if err := os.Rename(phonePath, phonePath+"-away"); err != nil {
		t.Fatal(err)
	}
	f.discover(t)
	if f.spaceAt(t, phonePath) != nil {
		t.Fatal("a missing space is still listed")
	}
	if _, err := f.svc.Get(ctx, phone.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get(missing) = %v, want not found", err)
	}
	if _, err := f.svc.Backend(ctx, phone.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Backend(missing) = %v, want not found", err)
	}

	// Back within the grace period: the same space, unchanged.
	if err := os.Rename(phonePath+"-away", phonePath); err != nil {
		t.Fatal(err)
	}
	f.discover(t)
	if back := f.spaceAt(t, phonePath); back == nil || back.ID != phone.ID {
		t.Fatalf("returned space = %+v, want id %s", back, phone.ID)
	}

	// Gone past the grace period: the row is deleted.
	f.svc.SetMissingGrace(0)
	if err := os.Rename(phonePath, phonePath+"-away"); err != nil {
		t.Fatal(err)
	}
	f.discover(t) // marks it missing
	f.discover(t) // grace (zero) has passed
	var n int
	_ = f.db.QueryRowContext(ctx, `SELECT count(*) FROM spaces WHERE id = ?`, phone.ID).Scan(&n)
	if n != 0 {
		t.Fatal("the space outlived its grace period")
	}
	if f.spaceAt(t, filepath.Join(f.devices, "laptop")) == nil {
		t.Fatal("the folder that never went away lost its space")
	}
}

func TestEverythingMissingAtOnceIsAMountProblem(t *testing.T) {
	f := newDiscFixture(t, func(dev, apps string) string { return dev + "/*" })
	ctx := context.Background()
	f.discover(t)
	f.svc.SetMissingGrace(0)

	// The entry's whole folder vanishes: an unmounted pool, not N deletions.
	if err := os.Rename(f.devices, f.devices+"-away"); err != nil {
		t.Fatal(err)
	}
	st := f.discover(t)
	f.discover(t)
	if !st[0].Guarded || st[0].Error == "" {
		t.Fatalf("status = %+v, want guarded with an error", st[0])
	}
	var n int
	_ = f.db.QueryRowContext(ctx, `SELECT count(*) FROM spaces WHERE missing_since IS NOT NULL`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d spaces started a grace timer during a mount problem", n)
	}
	if spaces, _ := f.svc.ListAll(ctx); len(spaces) != 0 {
		t.Fatalf("%d spaces listed while their folders are gone", len(spaces))
	}

	if err := os.Rename(f.devices+"-away", f.devices); err != nil {
		t.Fatal(err)
	}
	f.discover(t)
	if spaces, _ := f.svc.ListAll(ctx); len(spaces) != 2 {
		t.Fatalf("after the mount returned: %d spaces, want 2", len(spaces))
	}
}

func TestEmptyMountpointIsNotTheFolder(t *testing.T) {
	f := newDiscFixture(t, func(dev, apps string) string { return dev + "/*?readonly=1" })
	ctx := context.Background()
	laptopPath := filepath.Join(f.devices, "laptop")
	if err := os.WriteFile(filepath.Join(laptopPath, "doc.txt"), []byte("x"), 0o640); err != nil {
		t.Fatal(err)
	}
	f.discover(t)
	laptop := f.spaceAt(t, laptopPath)
	// Stand in for the scanner having indexed the file.
	if _, err := f.db.ExecContext(ctx, `
		INSERT INTO files (id, space_id, path, parent, name, name_lower, size, mtime, is_dir, etag, ext, indexed_at)
		VALUES (?, ?, 'doc.txt', '', 'doc.txt', 'doc.txt', 1, 0, 0, 'e', 'txt', 0)`, auth.NewID(), laptop.ID); err != nil {
		t.Fatal(err)
	}

	// The dataset unmounts and leaves its empty mountpoint behind.
	if err := os.Remove(filepath.Join(laptopPath, "doc.txt")); err != nil {
		t.Fatal(err)
	}
	f.discover(t)
	if f.spaceAt(t, laptopPath) != nil {
		t.Fatal("an empty mountpoint was served as the folder; a scan would delete every file")
	}
	if f.spaceAt(t, filepath.Join(f.devices, "phone")) == nil {
		t.Fatal("phone (empty, never indexed) should still be served")
	}
}

func TestDiscoveredSpacesHiddenBeforeFirstPass(t *testing.T) {
	f := newDiscFixture(t, func(dev, apps string) string { return dev + "/*?readonly=1" })
	ctx := context.Background()
	f.discover(t)
	laptop := f.spaceAt(t, filepath.Join(f.devices, "laptop"))

	// A restarted server, before discovery has run: fail closed rather than
	// serve a read-only space as writable.
	fresh := NewService(f.db, t.TempDir())
	if _, err := fresh.Get(ctx, laptop.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get before discovery = %v, want not found", err)
	}
	if _, err := fresh.Backend(ctx, laptop.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Backend before discovery = %v, want not found", err)
	}
}
