package shellsock

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/greenlogles/fileyard/clients/vfs"
)

// fakeVolume embeds the interface so only the methods under test exist.
type fakeVolume struct {
	vfs.Volume
	status map[string]vfs.PathStatus
	pins   map[string]vfs.PinState
}

func (f *fakeVolume) PathStatus(_ context.Context, p string) (vfs.PathStatus, error) {
	st, ok := f.status[p]
	if !ok {
		return "", vfs.ErrNotFound
	}
	return st, nil
}

func (f *fakeVolume) SetPin(_ context.Context, p string, pin vfs.PinState) error {
	f.pins[p] = pin
	return nil
}

type fakeBackend struct {
	root   string
	vol    *fakeVolume
	canPin bool
	kicks  int
}

func (b *fakeBackend) Resolve(abs string) (Target, bool) {
	rel, ok := RelPath(b.root, abs)
	if !ok {
		return Target{}, false
	}
	return Target{Volume: b.vol, Rel: rel, CanPin: b.canPin}, true
}

func (b *fakeBackend) SyncNow(context.Context) error { b.kicks++; return nil }

func start(t *testing.T, b Backend) net.Conn {
	t.Helper()
	// Short base: a Unix socket path is capped near 104 bytes on macOS, and
	// t.TempDir() names can exceed that.
	dir, err := os.MkdirTemp("", "fy")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	ctx, cancel := context.WithCancel(context.Background())
	s := New(b, filepath.Join(dir, "s", "socket"), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); s.Stop() })

	fi, err := os.Stat(s.Path())
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("socket mode = %v, want 0600", fi.Mode().Perm())
	}
	conn, err := net.Dial("unix", s.Path())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func TestProtocol(t *testing.T) {
	root := "/home/u/FileYard"
	vol := &fakeVolume{
		status: map[string]vfs.PathStatus{"a.txt": vfs.StatusSynced, "b.txt": vfs.StatusPending},
		pins:   map[string]vfs.PinState{},
	}
	pinnable := &fakeBackend{root: root, vol: vol, canPin: true}
	conn := start(t, pinnable)
	r := bufio.NewReader(conn)

	tests := []struct {
		name string
		req  string
		want response
	}{
		{"version", `{"cmd":"version"}`, response{OK: true, Version: Version}},
		{"synced", `{"cmd":"status","path":"/home/u/FileYard/a.txt"}`, response{OK: true, Status: "synced", CanPin: true}},
		{"pending", `{"cmd":"status","path":"/home/u/FileYard/b.txt"}`, response{OK: true, Status: "pending", CanPin: true}},
		{"vanished file", `{"cmd":"status","path":"/home/u/FileYard/gone"}`, response{OK: true, Status: "none", CanPin: true}},
		{"outside mount", `{"cmd":"status","path":"/home/u/FileYardX/a.txt"}`, response{OK: true, Status: "none"}},
		{"dotdot escape", `{"cmd":"status","path":"/home/u/FileYard/../secret"}`, response{OK: true, Status: "none"}},
		{"relative path", `{"cmd":"status","path":"a.txt"}`, response{Error: "path must be absolute"}},
		{"pin", `{"cmd":"pin","path":"/home/u/FileYard/a.txt","pin":"offline"}`, response{OK: true}},
		{"bad pin", `{"cmd":"pin","path":"/home/u/FileYard/a.txt","pin":"maybe"}`, response{Error: `unknown pin state "maybe"`}},
		{"sync now", `{"cmd":"sync-now"}`, response{OK: true}},
		{"unknown", `{"cmd":"rm-rf"}`, response{Error: `unknown command "rm-rf"`}},
		{"garbage", `not json`, response{Error: "malformed request"}},
		// The connection must still answer after every failure above.
		{"still alive", `{"cmd":"version"}`, response{OK: true, Version: Version}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := io.WriteString(conn, tt.req+"\n"); err != nil {
				t.Fatal(err)
			}
			line, err := r.ReadBytes('\n')
			if err != nil {
				t.Fatal(err)
			}
			var got response
			if err := json.Unmarshal(line, &got); err != nil {
				t.Fatalf("response %q: %v", line, err)
			}
			if got != tt.want {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
	if vol.pins["a.txt"] != vfs.PinOffline {
		t.Errorf("pin not applied: %v", vol.pins)
	}
	if pinnable.kicks != 1 {
		t.Errorf("sync-now kicked %d times, want 1", pinnable.kicks)
	}
}

// diskfs accepts SetPin and does nothing, so a pin request against a mount
// that cannot pin must be refused, not reported as done.
func TestPinRefusedWhereItWouldDoNothing(t *testing.T) {
	vol := &fakeVolume{status: map[string]vfs.PathStatus{}, pins: map[string]vfs.PinState{}}
	conn := start(t, &fakeBackend{root: "/m", vol: vol, canPin: false})
	io.WriteString(conn, `{"cmd":"pin","path":"/m/a.txt","pin":"online"}`+"\n")
	var got response
	if err := json.NewDecoder(conn).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got.OK || len(vol.pins) != 0 {
		t.Errorf("pin on a non-pinning mount: got %+v, pins %v", got, vol.pins)
	}
}

func TestRelPath(t *testing.T) {
	tests := []struct {
		root, abs, want string
		ok              bool
	}{
		{"/m", "/m", "", true},
		{"/m", "/m/a/b.txt", "a/b.txt", true},
		{"/m/", "/m/a", "a", true},
		{"/m", "/mx/a", "", false},
		{"/m", "/m/../etc", "", false},
		{"/m", "/", "", false},
	}
	for _, tt := range tests {
		got, ok := RelPath(tt.root, tt.abs)
		if got != tt.want || ok != tt.ok {
			t.Errorf("RelPath(%q, %q) = %q, %v; want %q, %v", tt.root, tt.abs, got, ok, tt.want, tt.ok)
		}
	}
}
