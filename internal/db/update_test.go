package db

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// poseAs makes Open behave like a FileYard that knows only the first n
// migrations, plus extra ones.
func poseAs(t *testing.T, n int, extra ...migration) {
	t.Helper()
	all, err := embeddedMigrations("sqlite")
	if err != nil {
		t.Fatal(err)
	}
	loadMigrations = func(string) ([]migration, error) { return append(all[:n:n], extra...), nil }
	t.Cleanup(func() { loadMigrations = embeddedMigrations })
}

func TestUpdateKeepsACopyAndRefusesToGoBack(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "fileyard.db")
	all, err := embeddedMigrations("sqlite")
	if err != nil {
		t.Fatal(err)
	}
	last := all[len(all)-1].version
	open := func() (*DB, error) { return Open(ctx, "sqlite", path) }
	settings := func(d *DB) (n int) {
		t.Helper()
		if err := d.QueryRowContext(ctx, `SELECT count(*) FROM settings`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	d, err := open()
	if err != nil {
		t.Fatal(err)
	}
	if d.Updated() != nil || len(schemaCopies(path)) != 0 {
		t.Error("a new database was copied")
	}
	if _, err := d.ExecContext(ctx, `INSERT INTO settings (key, value, updated_at) VALUES ('k', 'before', 1)`); err != nil {
		t.Fatal(err)
	}
	want := settings(d)
	d.Close()

	// The next version.
	poseAs(t, len(all), migration{last + 1, "next", "DELETE FROM settings;"})
	d, err = open()
	if err != nil {
		t.Fatal(err)
	}
	up := d.Updated()
	if up == nil || up.From != last || up.To != last+1 {
		t.Fatalf("Updated() = %+v", up)
	}
	if fi, err := os.Stat(up.Copy); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("copy = %v, %v; want mode 0600", fi, err)
	}
	d.Close()
	if d, err = open(); err != nil || d.Updated() != nil {
		t.Fatalf("an ordinary restart = %v, updated again: %v", err, d.Updated())
	}
	d.Close()

	// Back to this version.
	loadMigrations = embeddedMigrations
	if _, err = open(); !errors.Is(err, ErrNewerSchema) || !strings.Contains(err.Error(), up.Copy) {
		t.Fatalf("an older FileYard opened a newer database: %v", err)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		os.Remove(path + suffix)
	}
	if err := os.Rename(up.Copy, path); err != nil {
		t.Fatal(err)
	}
	if d, err = open(); err != nil {
		t.Fatalf("open the copy: %v", err)
	}
	defer d.Close()
	if got := settings(d); got != want {
		t.Errorf("the copy has %d settings, want %d", got, want)
	}
}

func TestOnlyTheNewestCopiesAreKept(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "fileyard.db")
	all, _ := embeddedMigrations("sqlite")
	for back := 4; back >= 0; back-- {
		poseAs(t, len(all)-back)
		d, err := Open(ctx, "sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		d.Close()
	}
	copies := schemaCopies(path)
	if len(copies) != keepCopies || copies[1].version != all[len(all)-2].version {
		t.Errorf("copies = %v", copies)
	}
}

func TestUpdateWithoutACopyDoesNotStart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "fileyard.db")
	d, err := Open(ctx, "sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
	all, _ := embeddedMigrations("sqlite")
	last := all[len(all)-1].version
	poseAs(t, len(all), migration{last + 1, "next", "DROP TABLE settings;"})
	// A folder in the way of the copy.
	if err := os.MkdirAll(filepath.Join(fmt.Sprintf("%s%s%03d", path, copyInfix, last), "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(ctx, "sqlite", path); err == nil {
		t.Fatal("the update ran without a copy")
	}
	loadMigrations = embeddedMigrations
	if d, err = Open(ctx, "sqlite", path); err != nil {
		t.Fatalf("the previous version no longer opens the database: %v", err)
	}
	d.Close()
}
