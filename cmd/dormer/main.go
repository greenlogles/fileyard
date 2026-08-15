// Command dormer is a self-hosted file server: a single binary with the web UI
// embedded, storing files as a plain mirrored tree on disk.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/greenlogles/dormer/internal/auth"
	"github.com/greenlogles/dormer/internal/config"
	"github.com/greenlogles/dormer/internal/db"
	"github.com/greenlogles/dormer/internal/files"
	"github.com/greenlogles/dormer/internal/httpapi"
	"github.com/greenlogles/dormer/internal/index"
	"github.com/greenlogles/dormer/internal/share"
	"github.com/greenlogles/dormer/internal/space"
	"github.com/greenlogles/dormer/internal/thumb"
	"github.com/greenlogles/dormer/internal/webui"
)

// Set by the linker; see the Makefile and Dockerfile.
var (
	version = "dev"
	commit  = "unknown"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "dormer: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load(os.Args[1:])
	if err != nil {
		return err
	}

	log := newLogger(cfg.LogLevel)
	log.Info("starting "+config.AppName,
		"version", version, "commit", commit, "data", cfg.Data, "addr", cfg.Addr)

	// Signals cancel this context, which unwinds every background worker.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := os.MkdirAll(cfg.SpacesDir(), 0o750); err != nil {
		return fmt.Errorf("create spaces directory: %w", err)
	}

	database, err := db.Open(ctx, cfg.DBDriver, cfg.DBDSN)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer database.Close()

	authSvc := auth.NewService(database)
	spaceSvc := space.NewService(database, cfg.SpacesDir())
	idx := index.NewScanner(database, spaceSvc, log)
	fileSvc := files.NewService(spaceSvc, idx, cfg.MaxUploadBytes)
	trashSvc := files.NewTrashService(fileSvc, database, cfg.TrashRetention)
	uploadSvc := files.NewUploadService(fileSvc, database)
	linkSvc := share.NewService(database)
	thumbGen := thumb.NewGenerator(cfg.ThumbWorkers, cfg.ThumbMaxPixels, log)

	if err := bootstrapAdmin(ctx, cfg, authSvc, spaceSvc, log); err != nil {
		return err
	}

	if cfg.ScanOnStart {
		// Run in the background: a large tree can take minutes, and the server
		// must accept requests meanwhile. Listings read from disk, so they are
		// correct before the index catches up.
		go func() {
			log.Info("starting initial scan")
			if _, err := idx.ScanAll(ctx); err != nil && !errors.Is(err, context.Canceled) {
				log.Error("initial scan failed", "error", err)
			}
		}()
	}

	go runJanitor(ctx, cfg, authSvc, trashSvc, uploadSvc, linkSvc, log)

	srv := httpapi.New(httpapi.Deps{
		Config: cfg, Log: log, Auth: authSvc, Spaces: spaceSvc,
		Files: fileSvc, Trash: trashSvc, Uploads: uploadSvc,
		Index: idx, Links: linkSvc, Thumbs: thumbGen, UI: webui.Handler(),
	})

	httpServer := &http.Server{
		Addr:    cfg.Addr,
		Handler: srv.Handler(),
		// No WriteTimeout: a large download or a streamed zip legitimately takes
		// longer than any value that would be safe for ordinary requests.
		// ReadHeaderTimeout still bounds a slowloris attack on the headers.
		ReadHeaderTimeout: 20 * time.Second,
		IdleTimeout:       120 * time.Second,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelError),
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", cfg.Addr)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		return fmt.Errorf("http server: %w", err)
	case <-ctx.Done():
		log.Info("shutting down")
	}

	// Give in-flight downloads a chance to finish before dropping them.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	log.Info("stopped")
	return nil
}

// bootstrapAdmin creates the first account from configuration, but only while
// the user table is empty. Applying it to a running install would let anyone who
// can set an environment variable mint an admin.
func bootstrapAdmin(ctx context.Context, cfg config.Config, authSvc *auth.Service,
	spaceSvc *space.Service, log *slog.Logger) error {

	if cfg.AdminEmail == "" || cfg.AdminPassword == "" {
		return nil
	}
	n, err := authSvc.CountUsers(ctx)
	if err != nil {
		return fmt.Errorf("count users: %w", err)
	}
	if n > 0 {
		log.Debug("skipping admin bootstrap: users already exist")
		return nil
	}

	user, err := authSvc.CreateUser(ctx, cfg.AdminEmail, cfg.AdminPassword, "", true)
	if err != nil {
		return fmt.Errorf("create bootstrap admin: %w", err)
	}
	if _, err := spaceSvc.Create(ctx, "My Files", user.ID, true); err != nil {
		return fmt.Errorf("create bootstrap admin space: %w", err)
	}
	log.Info("created initial admin account", "email", cfg.AdminEmail)
	return nil
}

// runJanitor reclaims expired sessions, invites, trash, uploads, and links.
//
// Without it, an abandoned 20 GB upload holds its staged bytes forever and the
// trash never empties.
func runJanitor(ctx context.Context, cfg config.Config, authSvc *auth.Service,
	trashSvc *files.TrashService, uploadSvc *files.UploadService,
	linkSvc *share.Service, log *slog.Logger) {

	// Once at startup, then hourly. A homelab server is often powered off
	// overnight, so waiting a full interval before the first sweep would mean it
	// rarely runs at all.
	sweep := func() {
		if err := authSvc.PurgeExpired(ctx); err != nil {
			log.Warn("purge expired sessions failed", "error", err)
		}
		if n, err := trashSvc.PurgeExpired(ctx); err != nil {
			log.Warn("purge expired trash failed", "error", err)
		} else if n > 0 {
			log.Info("purged expired trash", "items", n, "retention", cfg.TrashRetention)
		}
		if n, err := uploadSvc.PurgeExpired(ctx); err != nil {
			log.Warn("purge abandoned uploads failed", "error", err)
		} else if n > 0 {
			log.Info("reclaimed abandoned uploads", "sessions", n)
		}
		// Keep expired links around for a week so a recipient gets "expired"
		// rather than a bare 404, which reads like the file never existed.
		if n, err := linkSvc.PurgeExpired(ctx, 7*24*time.Hour); err != nil {
			log.Warn("purge expired links failed", "error", err)
		} else if n > 0 {
			log.Info("purged expired share links", "links", n)
		}
	}

	sweep()
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sweep()
		}
	}
}

func newLogger(level string) *slog.Logger {
	var lvl slog.Level
	switch level {
	case "debug":
		lvl = slog.LevelDebug
	case "warn":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		lvl = slog.LevelInfo
	}
	return slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: lvl}))
}
