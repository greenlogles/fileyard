package main

import (
	"context"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/greenlogles/fileyard/internal/config"
	"github.com/greenlogles/fileyard/internal/db"
	"github.com/greenlogles/fileyard/internal/maint"
	"github.com/greenlogles/fileyard/internal/secret"
)

// runCommand dispatches the maintenance subcommands. Anything unrecognised
// falls through to the server, so `fileyard --addr :9000` keeps working and no
// existing invocation changes meaning.
func runCommand(name string, args []string) (handled bool, err error) {
	switch name {
	case "backup":
		return true, cmdBackup(args)
	case "checkpoint":
		return true, cmdCheckpoint(args)
	case "export":
		return true, cmdExport(args)
	case "import":
		return true, cmdImport(args)
	case "backup-help":
		return true, cmdBackupHelp(args)
	case "version":
		fmt.Printf("%s %s (%s)\n", config.AppName, version, commit)
		return true, nil
	case "help", "-h", "--help":
		usage()
		return true, nil
	case "serve":
		return false, nil
	default:
		return false, nil
	}
}

func usage() {
	fmt.Printf(`%s %s

Usage:
  fileyard [flags]                 run the server (default)
  fileyard serve [flags]           run the server explicitly

  fileyard backup [--out FILE]     write a consistent database snapshot
  fileyard checkpoint              fold the write-ahead log into the database file
  fileyard backup-help             print backup commands for this install

  fileyard export [--out FILE]     dump accounts, spaces, and sharing to JSON
  fileyard import --in FILE        load such a dump into an empty database

  fileyard version
  fileyard help

Every command accepts --data and the database flags, or their FILEYARD_
environment equivalents. Run "fileyard serve --help" for the full flag list.
`, config.AppName, version)
}

// openForCommand loads config and opens the database, without starting anything.
//
// register adds the subcommand's own flags to the shared FlagSet, so --data and
// the database flags work identically for every command.
func openForCommand(args []string, register func(*flag.FlagSet)) (*db.DB, config.Config, error) {
	cfg, err := config.LoadWith(args, register)
	if err != nil {
		return nil, config.Config{}, err
	}
	d, err := db.Open(context.Background(), cfg.DBDriver, cfg.DBDSN)
	if err != nil {
		return nil, cfg, fmt.Errorf("open database: %w", err)
	}
	return d, cfg, nil
}

func cmdBackup(args []string) error {
	var out *string
	d, cfg, err := openForCommand(args, func(fs *flag.FlagSet) {
		out = fs.String("out", "", "destination file (default <data>/backup/fileyard-<timestamp>.db)")
	})
	if err != nil {
		return err
	}
	defer d.Close()

	if d.Driver() != db.SQLite {
		fmt.Fprintln(os.Stderr, "This install uses Postgres, which pg_dump already backs up consistently.")
		fmt.Fprintln(os.Stderr)
		fmt.Fprint(os.Stderr, maint.BackupAdvice(d, cfg.Data, cfg.DBDSN))
		return fmt.Errorf("nothing to do for a postgres install")
	}

	dest := *out
	if dest == "" {
		dest = filepath.Join(cfg.Data, "backup",
			fmt.Sprintf("fileyard-%s.db", time.Now().Format("20060102-150405")))
	}

	res, err := maint.SnapshotSQLite(context.Background(), d, dest)
	if err != nil {
		return err
	}
	fmt.Printf("wrote %s (%.1f MiB) in %s\n",
		res.Path, float64(res.Bytes)/(1<<20), res.Took.Round(time.Millisecond))
	fmt.Println()
	fmt.Println("This file is self-contained and safe to copy. Back it up alongside")
	fmt.Printf("the file tree at %s.\n", cfg.SpacesDir())
	return nil
}

func cmdCheckpoint(args []string) error {
	d, cfg, err := openForCommand(args, nil)
	if err != nil {
		return err
	}
	defer d.Close()

	if d.Driver() != db.SQLite {
		return fmt.Errorf("checkpoint applies to sqlite only; this install uses %s", d.Driver())
	}
	if err := maint.CheckpointSQLite(context.Background(), d); err != nil {
		return err
	}
	fmt.Printf("write-ahead log folded into %s\n", cfg.DBDSN)
	fmt.Println("The data directory is now self-consistent for an rsync or filesystem snapshot.")
	fmt.Println("Note: commits made after this point land in a new WAL, so take the copy now.")
	return nil
}

func cmdBackupHelp(args []string) error {
	d, cfg, err := openForCommand(args, nil)
	if err != nil {
		return err
	}
	defer d.Close()
	fmt.Print(maint.BackupAdvice(d, cfg.Data, cfg.DBDSN))
	return nil
}

func cmdExport(args []string) error {
	var out *string
	d, _, err := openForCommand(args, func(fs *flag.FlagSet) {
		out = fs.String("out", "", "destination file (default stdout)")
	})
	if err != nil {
		return err
	}
	defer d.Close()

	w := os.Stdout
	if *out != "" {
		// 0600: a dump contains password and token hashes.
		f, err := os.OpenFile(*out, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return fmt.Errorf("create %q: %w", *out, err)
		}
		defer f.Close()
		w = f
	}

	dump, err := maint.Export(context.Background(), d, w)
	if err != nil {
		return err
	}
	if *out != "" {
		fmt.Fprintf(os.Stderr, "exported %d users, %d spaces, %d grants, %d links to %s\n",
			len(dump.Users), len(dump.Spaces), len(dump.Grants), len(dump.PublicLinks), *out)
		fmt.Fprintln(os.Stderr, "This file contains password and token hashes; keep it as private as the database.")
	}
	return nil
}

func cmdImport(args []string) error {
	var in *string
	d, cfg, err := openForCommand(args, func(fs *flag.FlagSet) {
		in = fs.String("in", "", "dump file to load (required)")
	})
	if err != nil {
		return err
	}
	defer d.Close()

	if *in == "" {
		return fmt.Errorf("--in is required")
	}
	f, err := os.Open(*in)
	if err != nil {
		return fmt.Errorf("open %q: %w", *in, err)
	}
	defer f.Close()

	res, err := maint.Import(context.Background(), d, f)
	if err != nil {
		return err
	}
	fmt.Printf("imported into %s:\n", cfg.DBDriver)
	for _, table := range slices.Sorted(maps.Keys(res.Counts)) {
		fmt.Printf("  %-22s %d\n", table, res.Counts[table])
	}
	fmt.Println()
	if res.Incomplete {
		fmt.Println("WARNING: this dump was written by an older version, which left some things out:")
		fmt.Println("  - two-factor authentication: those accounts now need only a password")
		fmt.Println("  - single sign-on links and settings from the admin panel")
		fmt.Println("  - S3 details and attached folders: those spaces are now empty local ones")
		fmt.Println("If the old server still runs, update it, export again, and import that into an")
		fmt.Println("empty database instead.")
		fmt.Println()
	}
	fmt.Printf("Two-factor and S3 secrets are encrypted: keep the old %s, or the same\n", secret.KeyFile)
	fmt.Println("FILEYARD_SECRET_KEY, or they cannot be read.")
	fmt.Println("The file index was not imported; it is rebuilt from disk.")
	fmt.Println("Start the server, or run a rescan from the admin page, to index the files.")
	return nil
}
