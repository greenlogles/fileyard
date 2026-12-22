package receiver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenlogles/fileyard/internal/dbtest"
)

type rig struct {
	t    *testing.T
	s    *Service
	url  string
	slot *Slot
	pass string
	free int64
	now  time.Time
}

func newRig(t *testing.T, limit int64) *rig {
	t.Helper()
	r := &rig{t: t, free: 1 << 40, now: time.Now()}
	r.s = New(dbtest.Open(t), filepath.Join(t.TempDir(), "received"),
		func() (int64, error) { return r.free, nil }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	r.s.now = func() time.Time { return r.now }
	var err error
	if r.slot, r.pass, err = r.s.Create(context.Background(), "Buddy", limit, 30, 7); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(r.s)
	t.Cleanup(srv.Close)
	r.url = srv.URL + Prefix + "/" + r.slot.ID
	return r
}

func (r *rig) do(method, path string, body []byte, hdr ...string) (int, string, http.Header) {
	r.t.Helper()
	req, err := http.NewRequest(method, r.url+path, bytes.NewReader(body))
	if err != nil {
		r.t.Fatal(err)
	}
	req.SetBasicAuth(r.slot.ID, r.pass)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header
}

func (r *rig) want(code int, method, path string, body []byte) {
	r.t.Helper()
	if got, msg, _ := r.do(method, path, body); got != code {
		r.t.Errorf("%s %s = %d (%s), want %d", method, path, got, strings.TrimSpace(msg), code)
	}
}

func (r *rig) state() *Slot {
	r.t.Helper()
	sl, err := r.s.Get(context.Background(), r.slot.ID)
	if err != nil {
		r.t.Fatal(err)
	}
	return sl
}

func blob(s string) (string, []byte) {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:]), []byte(s)
}

func TestProtocol(t *testing.T) {
	r := newRig(t, 1<<20)
	name, body := blob("a pack of data")
	r.want(404, "HEAD", "/config", nil)
	r.want(200, "POST", "/?create=true", nil)
	r.want(200, "POST", "/config", []byte("cfg"))
	r.want(403, "POST", "/config", []byte("other"))
	r.want(403, "DELETE", "/config", nil)
	r.want(403, "DELETE", "/", nil)
	r.want(200, "POST", "/data/"+name, body)
	r.want(200, "POST", "/data/"+name, body) // sent again after a lost answer
	if got := r.state().StoredBytes; got != int64(len(body)+3) {
		t.Errorf("stored = %d, want %d: a repeated upload was counted twice", got, len(body)+3)
	}
	if code, got, h := r.do("GET", "/data/"+name, nil, "Range", "bytes=2-5"); code != 206 || got != "pack" {
		t.Errorf("range = %d %q", code, got)
	} else if h.Get("Content-Type") != "application/octet-stream" {
		t.Errorf("content type = %q", h.Get("Content-Type"))
	}
	if _, got, h := r.do("GET", "/data/", nil, "Accept", mimeV2); !strings.Contains(got, `"size":14`) || h.Get("Content-Type") != mimeV2 {
		t.Errorf("v2 list = %s (%s)", got, h.Get("Content-Type"))
	}
	var names []string
	if _, got, _ := r.do("GET", "/data/", nil); json.Unmarshal([]byte(got), &names) != nil || len(names) != 1 || names[0] != name {
		t.Errorf("v1 list = %s", got)
	}
	if _, got, _ := r.do("GET", "/index/", nil); strings.TrimSpace(got) != "[]" {
		t.Errorf("an empty list is %s, want []", got)
	}
}

func TestRefusals(t *testing.T) {
	r := newRig(t, 1<<20)
	name, body := blob("x")
	r.want(400, "POST", "/data/"+name, []byte("y")) // damaged on the way
	r.want(404, "GET", "/data/"+name, nil)
	if got := r.state().StoredBytes; got != 0 {
		t.Errorf("a refused upload counts %d bytes", got)
	}
	for _, p := range []string{"/data/..%2f..%2fsecret.key", "/held/", "/tmp/" + name, "/data/" + strings.ToUpper(name),
		"/other/" + name, "/data/" + name + "/x"} {
		r.want(404, "GET", p, nil)
		r.want(404, "POST", p, body)
	}

	// Another slot's credentials, a wrong password, none, and a paused slot.
	other, pass, err := r.s.Create(context.Background(), "Other", 1<<20, 30, 7)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range [][2]string{{other.ID, pass}, {r.slot.ID, pass}, {r.slot.ID, ""}, {"", ""}} {
		req, _ := http.NewRequest("GET", r.url+"/config", nil)
		req.SetBasicAuth(c[0], c[1])
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 401 {
			t.Errorf("credentials %q = %d, want 401", c, resp.StatusCode)
		}
	}
	if err := r.s.Update(context.Background(), r.slot.ID, "Buddy", 1<<20, 30, 7, false); err != nil {
		t.Fatal(err)
	}
	r.want(401, "GET", "/config", nil)
}

func TestLimitAndFullDisk(t *testing.T) {
	r := newRig(t, 100)
	n1, b1 := blob(strings.Repeat("a", 80))
	n2, b2 := blob(strings.Repeat("b", 80))
	r.want(200, "POST", "/data/"+n1, b1)
	r.want(403, "POST", "/data/"+n2, b2)
	// Purging has to stay possible in a full slot.
	r.want(200, "POST", "/locks/"+n2, b2)
	r.want(200, "POST", "/index/"+n2, b2)
	r.want(200, "DELETE", "/locks/"+n2, nil)
	r.want(200, "DELETE", "/index/"+n2, nil)
	r.want(200, "DELETE", "/data/"+n1, nil)
	// Held data still occupies the disk, so it still counts.
	r.want(403, "POST", "/data/"+n2, b2)

	r = newRig(t, 1<<40)
	r.free = minFree
	r.want(403, "POST", "/data/"+n1, b1)
	r.free = minFree + 80
	r.want(200, "POST", "/data/"+n1, b1)
}

func TestDeletedFilesAreHeldThenFreed(t *testing.T) {
	r := newRig(t, 1<<20)
	ctx := context.Background()
	n, b := blob("precious")
	lock, lb := blob("lock")
	r.want(200, "POST", "/data/"+n, b)
	r.want(200, "POST", "/locks/"+lock, lb)
	r.want(200, "DELETE", "/data/"+n, nil)
	r.want(200, "DELETE", "/locks/"+lock, nil)
	r.want(404, "GET", "/data/"+n, nil)
	if sl := r.state(); sl.StoredBytes != 0 || sl.HeldBytes != 8 {
		t.Errorf("stored %d, held %d; want 0 and 8 (locks are not held)", sl.StoredBytes, sl.HeldBytes)
	}

	r.now = r.now.Add(29 * 24 * time.Hour)
	if err := r.s.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := r.s.Undelete(ctx, r.slot.ID); err != nil || got != 1 {
		t.Fatalf("undelete = %d (%v), want 1", got, err)
	}
	if _, got, _ := r.do("GET", "/data/"+n, nil); got != "precious" {
		t.Errorf("after undelete: %q", got)
	}

	r.want(200, "DELETE", "/data/"+n, nil)
	r.now = r.now.Add(31 * 24 * time.Hour)
	if err := r.s.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.s.Undelete(ctx, r.slot.ID); got != 0 {
		t.Error("a file outlived its hold")
	}
	if sl := r.state(); sl.HeldBytes != 0 {
		t.Errorf("held = %d after the sweep, want 0", sl.HeldBytes)
	}

	// The running totals must agree with a fresh walk.
	r.want(200, "POST", "/data/"+n, b)
	before := r.state()
	r.s.usage = map[string]*usage{}
	if after := r.state(); after.StoredBytes != before.StoredBytes || after.HeldBytes != before.HeldBytes {
		t.Errorf("counted %d+%d, on disk %d+%d", before.StoredBytes, before.HeldBytes, after.StoredBytes, after.HeldBytes)
	}
}

func TestRenewAndDelete(t *testing.T) {
	r := newRig(t, 1<<20)
	ctx := context.Background()
	n, b := blob("x")
	r.want(200, "POST", "/data/"+n, b)
	pass, err := r.s.Renew(ctx, r.slot.ID)
	if err != nil {
		t.Fatal(err)
	}
	r.want(401, "GET", "/data/"+n, nil)
	r.pass = pass
	r.want(200, "GET", "/data/"+n, nil)
	if err := r.s.Delete(ctx, r.slot.ID); err != nil {
		t.Fatal(err)
	}
	r.want(401, "GET", "/data/"+n, nil)
	if _, err := os.Stat(filepath.Join(r.s.dir, r.slot.ID)); !os.IsNotExist(err) {
		t.Error("the data outlived its slot")
	}
}

// The real client is what decides whether the protocol is right. The end is
// the case the hold exists for: an intruder with the sender's credentials
// deletes every snapshot, and the owner of this server brings them back.
func TestResticSurvivesAMaliciousPurge(t *testing.T) {
	bin := os.Getenv("FILEYARD_TEST_RESTIC")
	if bin == "" {
		t.Skip("set FILEYARD_TEST_RESTIC to run restic integration tests")
	}
	r := newRig(t, 1<<30)
	src := t.TempDir()
	for i := range 20 {
		if err := os.WriteFile(filepath.Join(src, fmt.Sprintf("f%d", i)), bytes.Repeat([]byte{byte(i)}, 300_000+i), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cache := t.TempDir()
	restic := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Dir = src
		cmd.Env = append(os.Environ(), "RESTIC_REPOSITORY=rest:"+r.url+"/", "RESTIC_REST_USERNAME="+r.slot.ID,
			"RESTIC_REST_PASSWORD="+r.pass, "RESTIC_PASSWORD=k", "RESTIC_CACHE_DIR="+cache)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("restic %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	restic("init")
	restic("backup", ".")
	os.WriteFile(filepath.Join(src, "f0"), []byte("changed"), 0o644)
	restic("backup", ".")
	restic("check", "--read-data")
	if sl := r.state(); sl.Snapshots != 2 || sl.LastSnapshotAt == nil {
		t.Errorf("slot shows %d snapshots, want 2", sl.Snapshots)
	}

	restic("forget", "--unsafe-allow-remove-all", "--host", hostname(t), "--prune")
	if sl := r.state(); sl.Snapshots != 0 || sl.HeldBytes == 0 {
		t.Fatalf("after the purge: %d snapshots, %d bytes held", sl.Snapshots, sl.HeldBytes)
	}
	if _, err := r.s.Undelete(context.Background(), r.slot.ID); err != nil {
		t.Fatal(err)
	}
	restic("check", "--read-data")
	out := t.TempDir()
	restic("restore", "latest", "--target", out)
	if b, _ := os.ReadFile(filepath.Join(out, "f0")); string(b) != "changed" {
		t.Errorf("restored f0 = %q", b)
	}
	if n, _ := os.ReadDir(out); len(n) != 20 {
		t.Errorf("restored %d files, want 20", len(n))
	}
}

func hostname(t *testing.T) string {
	h, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestReceivingShowsWhileDataArrives(t *testing.T) {
	r := newRig(t, 1<<20)
	if r.state().Receiving != nil {
		t.Error("a new slot is receiving")
	}
	lock, body := blob("lock")
	r.want(200, "POST", "/locks/"+lock, body)
	if r.state().Receiving != nil {
		t.Error("a lock alone, as a check takes, counts as receiving")
	}
	name, data := blob(strings.Repeat("a", 5000))
	r.want(200, "POST", "/data/"+name, data)
	if got := r.state().Receiving; got == nil || got.Bytes != 5000 || got.Speed != 5000 {
		t.Fatalf("receiving = %+v, want 5000 bytes at 5000 B/s", got)
	}
	r.now = r.now.Add(time.Minute)
	if r.state().Receiving != nil {
		t.Error("still receiving a minute after the last byte")
	}
	// A pause for reading unchanged files belongs to the same upload.
	name, data = blob(strings.Repeat("b", 1000))
	r.want(200, "POST", "/data/"+name, data)
	if got := r.state().Receiving; got == nil || got.Bytes != 6000 {
		t.Errorf("after a short pause: %+v, want 6000 bytes in all", got)
	}
	r.now = r.now.Add(time.Hour)
	name, data = blob("c")
	r.want(200, "POST", "/data/"+name, data)
	if got := r.state().Receiving; got == nil || got.Bytes != 1 {
		t.Errorf("the next upload: %+v, want a count of its own", got)
	}
}

func TestSilenceIsReportedOnceAWeek(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, 1<<20)
	var told []string
	r.s.WithWarning(func(_ context.Context, d string) { told = append(told, d) })
	step := func(d time.Duration, silent bool, warnings int) {
		t.Helper()
		r.now = r.now.Add(d)
		if got := r.state().Silent; got != silent {
			t.Errorf("silent = %v, want %v", got, silent)
		}
		if err := r.s.WarnSilent(ctx); err != nil {
			t.Fatal(err)
		}
		if len(told) != warnings {
			t.Errorf("%d warnings, want %d: %q", len(told), warnings, told)
		}
	}
	const day = 24 * time.Hour
	step(6*day, false, 0)
	step(2*day+time.Hour, true, 1)
	if len(told) == 1 && !strings.Contains(told[0], `"Buddy" for 8 days`) {
		t.Errorf("warning = %q", told[0])
	}
	step(time.Hour, true, 1)
	step(7*day, true, 2)

	name, body := blob("x")
	r.want(200, "POST", "/data/"+name, body)
	step(time.Hour, false, 2)
	// Quiet again: this is news, whenever the last warning was.
	step(8*day, true, 3)

	// Paused, or told not to watch.
	if err := r.s.Update(ctx, r.slot.ID, "Buddy", 1<<20, 30, 7, false); err != nil {
		t.Fatal(err)
	}
	step(30*day, false, 3)
	if err := r.s.Update(ctx, r.slot.ID, "Buddy", 1<<20, 30, 0, true); err != nil {
		t.Fatal(err)
	}
	step(30*day, false, 3)

	// The date survives a restart, because it is read from the files.
	r.s.usage = map[string]*usage{}
	if got := r.state().LastReceivedAt; got == nil || time.Since(*got) > time.Hour {
		t.Errorf("after a restart the last file arrived at %v", got)
	}
}
