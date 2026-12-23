package backup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenlogles/fileyard/internal/space"
	"github.com/greenlogles/fileyard/internal/vfs"
)

// tree reads a space's files as someone browsing the disk would, sidecar left
// out, plus whatever is left in its staging folder.
func (f *fixture) tree(sp *space.Space) (files map[string]string, staged []string) {
	f.t.Helper()
	files = map[string]string{}
	root := f.root(sp)
	filepath.WalkDir(root, func(p string, e os.DirEntry, err error) error {
		if err != nil {
			f.t.Fatal(err)
		}
		rel, _ := filepath.Rel(root, p)
		if strings.HasPrefix(rel, ".yf/tmp/") {
			staged = append(staged, rel)
		}
		if e.Type().IsRegular() && !vfs.IsHidden(rel) {
			b, _ := os.ReadFile(p)
			files[rel] = string(b)
		}
		return nil
	})
	return files, staged
}

type restoreRig struct {
	*fixture
	a, b  *space.Space
	p     *Profile
	snapA SpaceSnapshot
	told  []string
	quota error
}

func newRestoreRig(t *testing.T) *restoreRig {
	f := newFixture(t)
	r := &restoreRig{fixture: f}
	f.svc.WithRestore(RestoreHooks{
		Quota: func(context.Context, string, int64) error { return r.quota },
		Scan:  func(ctx context.Context, id string) error { _, err := f.idx.ScanSpace(ctx, id); return err },
		Done:  func(_ context.Context, _ string, _ space.Space, d string) { r.told = append(r.told, d) },
	})
	r.a, r.b = f.space("Alpha"), f.space("Beta")
	f.write(r.a, "docs/a.txt", "old a")
	f.write(r.a, "docs/sub [x]/b*.txt", "old b")
	f.write(r.a, "docs/sub x/decoy.txt", "matches the pattern if unescaped")
	f.write(r.a, "root.txt", "old root")
	f.write(r.b, "secret.txt", "beta's own")
	f.scan()
	r.p, _ = f.create(settings("Offsite"), restServer(t))
	f.assign(r.p, r.a, r.b)
	if got := f.run(r.p); got.LastStatus != StatusOK {
		t.Fatal(got.LastError)
	}
	snaps, unreachable, err := f.svc.SpaceSnapshots(f.ctx, r.a.ID)
	if err != nil || len(snaps) != 1 || len(unreachable) != 0 {
		t.Fatalf("snapshots of alpha: %v, unreachable %v (%v)", snaps, unreachable, err)
	}
	r.snapA = snaps[0]
	return r
}

func (r *restoreRig) restoreAll(paths ...string) *Run {
	r.t.Helper()
	if err := r.svc.StartRestore(r.ctx, r.owner, r.a.ID, r.p.ID, r.snapA.ID, paths); err != nil {
		r.t.Fatal(err)
	}
	r.svc.Wait(time.Minute)
	_, last, err := r.svc.RestoreStatus(r.ctx, r.a.ID)
	if err != nil || last == nil {
		r.t.Fatalf("no result: %v", err)
	}
	return last
}

func TestRestoreIntoANewFolder(t *testing.T) {
	r := newRestoreRig(t)
	r.write(r.a, "docs/a.txt", "new a")
	os.Remove(filepath.Join(r.root(r.a), "root.txt"))

	last := r.restoreAll()
	if last.Status != StatusOK || last.Files != 4 || last.Detail == "" {
		t.Fatalf("result = %+v", last)
	}
	files, staged := r.tree(r.a)
	in := last.Detail + "/"
	for p, want := range map[string]string{
		"docs/a.txt": "new a", in + "docs/a.txt": "old a", in + "docs/sub [x]/b*.txt": "old b", in + "root.txt": "old root",
	} {
		if files[p] != want {
			t.Errorf("%s = %q, want %q", p, files[p], want)
		}
	}
	if _, back := files["root.txt"]; back {
		t.Error("a deleted file came back at its old place")
	}
	if len(staged) != 0 {
		t.Errorf("left in staging: %v", staged)
	}
	if e, err := r.idx.Get(r.ctx, r.a.ID, in+"docs/a.txt"); err != nil || e.Size != 5 {
		t.Errorf("a restored file is not in the index: %v", err)
	}
	if len(r.told) != 1 || !strings.Contains(r.told[0], last.Detail) {
		t.Errorf("told %v", r.told)
	}

	// The same again gets a name of its own.
	if again := r.restoreAll(); again.Detail != last.Detail+" (2)" {
		t.Errorf("second folder = %q", again.Detail)
	}
}

func TestRestoreSelection(t *testing.T) {
	r := newRestoreRig(t)
	last := r.restoreAll("docs/sub [x]", "root.txt")
	files, _ := r.tree(r.a)
	got := []string{}
	for p := range files {
		if rel, ok := strings.CutPrefix(p, last.Detail+"/"); ok {
			got = append(got, rel)
		}
	}
	if len(got) != 2 {
		t.Errorf("restored %v, want the folder with brackets and root.txt only", got)
	}
}

func TestBrowse(t *testing.T) {
	r := newRestoreRig(t)
	names := func(dir string) string {
		t.Helper()
		es, err := r.svc.Browse(r.ctx, r.a.ID, r.p.ID, r.snapA.ID, dir)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, e := range es {
			out = append(out, fmt.Sprintf("%s:%v", e.Path, e.IsDir))
		}
		return strings.Join(out, " ")
	}
	if got := names(""); got != "docs:true root.txt:false" {
		t.Errorf("top = %q", got)
	}
	if got := names("docs/sub [x]"); got != "docs/sub [x]/b*.txt:false" {
		t.Errorf("subfolder = %q", got)
	}
}

// A manager may reach the backups of their own space and no other's, however
// the IDs are combined.
func TestSnapshotsBelongToTheirSpace(t *testing.T) {
	r := newRestoreRig(t)
	if _, err := r.svc.Browse(r.ctx, r.b.ID, r.p.ID, r.snapA.ID, ""); !errors.Is(err, ErrNoSnapshot) {
		t.Errorf("beta browsed alpha's snapshot: %v", err)
	}
	if err := r.svc.StartRestore(r.ctx, r.owner, r.b.ID, r.p.ID, r.snapA.ID, nil); !errors.Is(err, ErrNoSnapshot) {
		t.Errorf("beta restored alpha's snapshot: %v", err)
	}
	for _, id := range []string{"latest", r.snapA.ID[:8], "", "--help"} {
		if _, err := r.svc.Browse(r.ctx, r.a.ID, r.p.ID, id, ""); !errors.Is(err, ErrNoSnapshot) {
			t.Errorf("snapshot %q was accepted: %v", id, err)
		}
	}
	for _, p := range []string{"../x", ".yf/trash"} {
		if _, err := r.svc.Browse(r.ctx, r.a.ID, r.p.ID, r.snapA.ID, p); err == nil {
			t.Errorf("path %q was accepted", p)
		}
	}
}

func TestRestoreRefusals(t *testing.T) {
	r := newRestoreRig(t)
	full := errors.New("over quota")
	r.quota = full
	if err := r.svc.StartRestore(r.ctx, r.owner, r.a.ID, r.p.ID, r.snapA.ID, nil); !errors.Is(err, full) {
		t.Errorf("over quota: %v", err)
	}
	r.quota = nil
	if err := r.svc.StartRestore(r.ctx, r.owner, r.a.ID, r.p.ID, r.snapA.ID, []string{"nope.txt"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a path that is not there: %v", err)
	}
	// Neither may leave the next one blocked or anything behind.
	if _, staged := r.tree(r.a); len(staged) != 0 {
		t.Errorf("left behind: %v", staged)
	}
	r.restoreAll("root.txt")
}

func TestDeletedSpaceComesBackAsANewOne(t *testing.T) {
	r := newRestoreRig(t)
	if err := r.spaces.Delete(r.ctx, r.a.ID); err != nil {
		t.Fatal(err)
	}
	r.quota = errors.New("over quota")
	if _, err := r.svc.StartRestoreAsSpace(r.ctx, r.owner, r.p.ID, r.snapA.ID, "Alpha again", r.owner); err == nil {
		t.Fatal("quota was not checked")
	}
	r.quota = nil
	if all, _ := r.spaces.ListAll(r.ctx); len(all) != 1 {
		t.Errorf("%d spaces after a refused restore, want only beta", len(all))
	}
	sp, err := r.svc.StartRestoreAsSpace(r.ctx, r.owner, r.p.ID, r.snapA.ID, "Alpha again", r.owner)
	if err != nil {
		t.Fatal(err)
	}
	r.svc.Wait(time.Minute)
	files, staged := r.tree(sp)
	if len(files) != 4 || files["docs/a.txt"] != "old a" || len(staged) != 0 {
		t.Errorf("files %v, staged %v", files, staged)
	}
}

func TestInterruptedRestoreIsSwept(t *testing.T) {
	r := newRestoreRig(t)
	left := filepath.Join(r.root(r.a), ".yf", "tmp", restorePrefix+"x")
	keep := filepath.Join(r.root(r.a), ".yf", "tmp", "upload-1")
	os.MkdirAll(filepath.Join(left, "docs"), 0o750)
	os.WriteFile(keep, nil, 0o600)
	r.svc.sweepRestores(r.ctx)
	if _, err := os.Stat(left); !os.IsNotExist(err) {
		t.Error("the leftovers of a restore are still there")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Error("an upload in progress was removed too")
	}
}
