package maint

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/greenlogles/fileyard/internal/db"
	"github.com/greenlogles/fileyard/internal/secret"
)

// StageServer writes into dir what a rebuilt server needs beyond the files:
// the database, and the key that decrypts the credentials stored in it.
//
// SQLite is copied through a connection of its own. The server's write handle
// has a single connection, and VACUUM INTO on it would hold up every write
// for as long as the copy takes. On Postgres the portable dump is used, since
// pg_dump is not part of this binary.
func StageServer(ctx context.Context, d *db.DB, dsn, dataDir, dir string) error {
	if d.IsPostgres() {
		f, err := os.OpenFile(filepath.Join(dir, "fileyard-dump.json"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return fmt.Errorf("create dump: %w", err)
		}
		_, err = Export(ctx, d, f)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return fmt.Errorf("export database: %w", err)
		}
	} else {
		own, err := db.Open(ctx, string(db.SQLite), dsn)
		if err != nil {
			return fmt.Errorf("open database: %w", err)
		}
		defer own.Close()
		if _, err := SnapshotSQLite(ctx, own, filepath.Join(dir, "fileyard.db")); err != nil {
			return err
		}
	}
	// Absent when the operator supplies the key through FILEYARD_SECRET_KEY,
	// in which case it is theirs to keep.
	key, err := os.ReadFile(filepath.Join(dataDir, secret.KeyFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read secret key: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, secret.KeyFile), key, 0o600); err != nil {
		return fmt.Errorf("copy secret key: %w", err)
	}
	return nil
}
