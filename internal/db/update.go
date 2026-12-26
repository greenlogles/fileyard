package db

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// ErrNewerSchema is returned for a database a newer FileYard has changed.
// Running on it anyway works at first, and then writes rows the newer version
// does not expect.
var ErrNewerSchema = errors.New("the database was changed by a newer FileYard")

// keepCopies is how many copies from before an update are kept.
const keepCopies = 2

// Update describes the schema change Open made, if any.
type Update struct {
	From, To int
	// Copy is the database as it was before. Empty on Postgres.
	Copy string
}

// Updated reports the schema change made when the database was opened, or nil
// if it was new or already current.
func (d *DB) Updated() *Update { return d.updated }

func (d *DB) newerSchemaError(has, known int) error {
	msg := fmt.Errorf("%w: its schema is version %d and this FileYard knows up to %d. "+
		"Start the newer FileYard again", ErrNewerSchema, has, known)
	copies := schemaCopies(d.path)
	for i := len(copies) - 1; i >= 0; i-- {
		if copies[i].version <= known {
			return fmt.Errorf("%w, or go back to the copy from before the update, %s, "+
				"which loses what was changed since: "+
				"https://github.com/greenlogles/fileyard/blob/main/docs/install.md#updating", msg, copies[i].path)
		}
	}
	return msg
}

type schemaCopy struct {
	path    string
	version int
}

const copyInfix = ".schema-"

// schemaCopies lists the copies beside a database, oldest schema first.
func schemaCopies(databasePath string) []schemaCopy {
	if databasePath == "" {
		return nil
	}
	entries, err := os.ReadDir(filepath.Dir(databasePath))
	if err != nil {
		return nil
	}
	var out []schemaCopy
	for _, e := range entries {
		num, ok := strings.CutPrefix(e.Name(), filepath.Base(databasePath)+copyInfix)
		if !ok {
			continue
		}
		if v, err := strconv.Atoi(num); err == nil {
			out = append(out, schemaCopy{filepath.Join(filepath.Dir(databasePath), e.Name()), v})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	return out
}

// copyBeforeUpdate saves the database as it is at schema version from. An
// update that cannot be undone does not start: the previous version still runs
// on the untouched database.
func (d *DB) copyBeforeUpdate(ctx context.Context, from int) (string, error) {
	if d.path == "" {
		return "", nil
	}
	dst := fmt.Sprintf("%s%s%03d", d.path, copyInfix, from)
	tmp := dst + ".tmp"
	os.Remove(tmp)
	// Created first so that it never exists with wider permissions; VACUUM INTO
	// accepts an empty file.
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err == nil {
		err = f.Close()
	}
	if err == nil {
		_, err = d.DB.ExecContext(ctx, "VACUUM INTO ?", tmp)
	}
	if err == nil {
		err = os.Rename(tmp, dst)
	}
	if err != nil {
		os.Remove(tmp)
		reason := "could not copy the database before updating it"
		if fi, statErr := os.Stat(d.path); statErr == nil && IsFull(err) {
			reason = fmt.Sprintf("no room to copy the database before updating it: about %d MB are needed beside %s",
				fi.Size()>>20+1, d.path)
		}
		return "", fmt.Errorf("%s. Nothing was changed, and the previous FileYard version still works: %w", reason, err)
	}
	copies := schemaCopies(d.path)
	for _, c := range copies[:max(0, len(copies)-keepCopies)] {
		os.Remove(c.path)
	}
	return dst, nil
}
