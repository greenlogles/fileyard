// Command fileyard is a self-hosted file server: a single binary with the web UI
// embedded, storing files as a plain mirrored tree on disk.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/greenlogles/fileyard/internal/audit"
	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/backup"
	"github.com/greenlogles/fileyard/internal/config"
	"github.com/greenlogles/fileyard/internal/content"
	"github.com/greenlogles/fileyard/internal/dav"
	"github.com/greenlogles/fileyard/internal/db"
	"github.com/greenlogles/fileyard/internal/disk"
	"github.com/greenlogles/fileyard/internal/files"
	"github.com/greenlogles/fileyard/internal/httpapi"
	"github.com/greenlogles/fileyard/internal/index"
	"github.com/greenlogles/fileyard/internal/mail"
	"github.com/greenlogles/fileyard/internal/maint"
	"github.com/greenlogles/fileyard/internal/mcpauth"
	"github.com/greenlogles/fileyard/internal/mcpserver"
	"github.com/greenlogles/fileyard/internal/notify"
	"github.com/greenlogles/fileyard/internal/oidc"
	"github.com/greenlogles/fileyard/internal/quota"
	"github.com/greenlogles/fileyard/internal/receiver"
	"github.com/greenlogles/fileyard/internal/secret"
	"github.com/greenlogles/fileyard/internal/selfcheck"
	"github.com/greenlogles/fileyard/internal/settings"
	"github.com/greenlogles/fileyard/internal/share"
	"github.com/greenlogles/fileyard/internal/space"
	"github.com/greenlogles/fileyard/internal/storage"
	"github.com/greenlogles/fileyard/internal/thumb"
	"github.com/greenlogles/fileyard/internal/twofa"
	"github.com/greenlogles/fileyard/internal/update"
	// Aliased: main already has a linker-set `version` variable holding the
	// build version, which is a different thing entirely.
	fileversion "github.com/greenlogles/fileyard/internal/version"
	"github.com/greenlogles/fileyard/internal/webui"
)

// Set by the linker; see the Makefile and Dockerfile.
var (
	version = "dev"
	commit  = "unknown"
)

func main() {
	// A leading subcommand selects maintenance work; anything else, including
	// no arguments at all, runs the server. Existing invocations such as
	// `fileyard --data /srv` therefore keep their meaning.
	args := os.Args[1:]
	if len(args) > 0 {
		handled, err := runCommand(args[0], args[1:])
		if err != nil {
			fmt.Fprintf(os.Stderr, "fileyard %s: %v\n", args[0], err)
			os.Exit(1)
		}
		if handled {
			return
		}
		if args[0] == "serve" {
			args = args[1:]
		}
	}

	if err := run(args); err != nil {
		fmt.Fprintf(os.Stderr, "fileyard: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	cfg, err := config.Load(args)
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
	if up := database.Updated(); up != nil {
		log.Info("updated the database", "from", up.From, "to", up.To, "copy_before", up.Copy)
	}

	authSvc := auth.NewService(database).WithLogger(log)
	if err := authSvc.ConfigureLoginAllowlist(cfg.LoginAllowCIDRs, cfg.LoginAllowPrivate); err != nil {
		return err
	}
	spaceSvc := space.NewService(database, cfg.SpacesDir()).WithSnapshots(cfg.Snapshots)
	if cfg.Attach != "" {
		entries, err := space.ParseAttach(cfg.Attach)
		if err != nil {
			return err
		}
		if err := space.CheckAttach(entries, cfg.Data); err != nil {
			return err
		}
		spaceSvc.WithDiscovery(entries, cfg.CacheDir(), log)
		for _, e := range entries {
			log.Info("attach entry", "dir", e.Dir, "split", e.Split, "readonly", e.ReadOnly, "thumbs", !e.NoThumbs, "snapshots", e.Snapshots)
		}
	}
	idx := index.NewScanner(database, spaceSvc, log)
	versionSvc := fileversion.NewService(database, fileversion.Policy{
		Keep:   cfg.VersionKeep,
		MaxAge: cfg.VersionRetention,
	})
	quotaSvc := quota.New(database, authSvc)
	fileSvc := files.NewService(spaceSvc, idx, cfg.MaxUploadBytes).
		WithVersioning(versionSvc, func(ctx context.Context, spaceID string) bool {
			return spaceSvc.Versioning(ctx, spaceID, cfg.Versioning)
		}, log).
		WithQuota(quotaSvc)
	trashSvc := files.NewTrashService(fileSvc, database, cfg.TrashRetention)
	uploadSvc := files.NewUploadService(fileSvc, database)
	linkSvc := share.NewService(database, spaceSvc).WithLogger(log)
	thumbGen := thumb.NewGenerator(cfg.ThumbWorkers, cfg.ThumbMaxPixels, log)

	// A Sender with no host configured reports itself disabled, so notify needs
	// no nil checks and email silently stays off -- the common homelab case.
	var mailer notify.Mailer = mail.Disabled{}
	if cfg.MailEnabled() {
		mailer = mail.New(mail.Config{
			Host: cfg.SMTPHost, Port: cfg.SMTPPort,
			User: cfg.SMTPUser, Pass: cfg.SMTPPass, From: cfg.SMTPFrom,
			AppName: config.AppName, BaseURL: cfg.BaseURL,
		})
		log.Info("smtp configured", "host", cfg.SMTPHost, "port", cfg.SMTPPort, "from", cfg.SMTPFrom)
	} else {
		log.Info("smtp not configured; invites are copy-paste links and notifications stay in-app")
	}
	notifier := notify.NewService(database, mailer, cfg.BaseURL, log)

	// The key encrypts TOTP shared secrets and object-storage credentials: the
	// classes of value that must be stored recoverably rather than hashed.
	box, err := secret.Load(cfg.Data, cfg.SecretKey)
	if err != nil {
		return fmt.Errorf("load encryption key: %w", err)
	}
	// Object-storage spaces need the box to decrypt their credentials and a
	// local directory for staging and thumbnails, which a bucket cannot hold.
	spaceSvc.WithObjectStorage(box, filepath.Join(cfg.Data, "s3-cache"))

	notifyAdmins := func(kind notify.Kind) func(context.Context, string, bool) {
		return func(ctx context.Context, detail string, email bool) {
			users, err := authSvc.ListUsers(ctx)
			if err != nil {
				log.Error("could not notify admins", "kind", kind, "error", err)
				return
			}
			for _, u := range users {
				if u.IsAdmin && !u.Disabled {
					e := notify.Event{UserID: u.ID, Kind: kind, Detail: detail}
					if email {
						e.Email = u.Email
					}
					notifier.Notify(ctx, e)
				}
			}
		}
	}

	// Before the bootstrap admin and discovery, so spaces they create are
	// covered by profiles that include new spaces.
	backupSvc := backup.New(database, spaceSvc, box, backup.Config{Restic: cfg.Restic, CacheDir: cfg.CacheDir()}, log).
		WithServerSnapshot(func(ctx context.Context, dir string) error {
			return maint.StageServer(ctx, database, cfg.DBDSN, cfg.Data, dir)
		}).
		WithAlert(notifyAdmins(notify.KindBackupFailed)).
		WithRestore(backup.RestoreHooks{
			Quota: quotaSvc.CheckAdd,
			Scan: func(ctx context.Context, spaceID string) error {
				_, err := idx.ScanSpace(ctx, spaceID)
				return err
			},
			Done: func(ctx context.Context, userID string, sp space.Space, detail string) {
				notifier.Notify(ctx, notify.Event{UserID: userID, Kind: notify.KindRestoreDone,
					SpaceID: sp.ID, SpaceName: sp.Name, Detail: detail})
			},
		})

	selfCheck := selfcheck.New(cfg.Data, spaceSvc)
	receiverSvc := receiver.New(database, cfg.ReceivedDir(), func() (int64, error) {
		free, _, err := selfCheck.Capacity()
		return free, err
	}, log).WithWarning(func(ctx context.Context, detail string) {
		notifyAdmins(notify.KindBackupSilent)(ctx, detail, true)
	})

	twoFA := twofa.NewService(database, box, mailer, config.AppName)
	settingsStore := settings.New(database)
	auditLog := audit.New(database, log)
	if cfg.AuditArchive {
		// Rotated entries live beside the data, not inside a space, so they are
		// never visible to a user browsing files.
		auditLog.SetArchiveDir(filepath.Join(cfg.Data, audit.ArchiveDirName))
	}
	redirect := httpapi.OIDCRedirectURL(cfg.BaseURL, cfg.OIDCRedirectURL)
	oidcLinker := oidc.NewLinker(database, authSvc, func(ctx context.Context, userID string) (bool, error) {
		_, enrolled, err := twoFA.Required(ctx, userID)
		return enrolled, err
	})
	var oidcProvider *oidc.Provider
	if cfg.OIDCIssuer != "" {
		oidcProvider = oidc.New(oidc.Config{
			Issuer:       cfg.OIDCIssuer,
			ClientID:     cfg.OIDCClientID,
			ClientSecret: cfg.OIDCClientSecret,
			RedirectURL:  redirect,
			Scopes:       strings.Fields(cfg.OIDCScopes),
			Name:         cfg.OIDCName,
			AllowSignup:  cfg.OIDCAllowSignup,
			AdminGroups:  splitAndTrim(cfg.OIDCAdminGroups),
			GroupsClaim:  cfg.OIDCGroupsClaim,
		})
		log.Info("single sign-on enabled",
			"issuer", cfg.OIDCIssuer, "redirect", redirect,
			"allow_signup", cfg.OIDCAllowSignup)
	}
	oidcManager := oidc.NewManager(settingsStore, box, oidcProvider, redirect)
	if cfg.Editable("oidc-issuer") {
		// Not fatal: passwords still work, and an admin needs the server up to
		// repair this from the panel.
		if err := oidcManager.Load(ctx); err != nil {
			log.Error("single sign-on saved in the admin panel could not be loaded", "error", err)
		}
	}

	// Keep the authority service available even while the endpoint is disabled.
	// A password change must revoke credentials issued during an earlier period
	// when MCP was enabled, or those credentials would become live again the
	// next time the operator turns it on.
	mcpAuthSvc := mcpauth.New(database, authSvc, spaceSvc, cfg.BaseURL)
	// Built even with MCP off, so an admin can see and clear a content cache
	// left by an earlier period with indexing on. Run does nothing unless
	// content indexing is enabled.
	contentSvc := content.New(database, fileSvc, idx, content.Config{
		Workers: cfg.MCPWorkers, MaxFileBytes: cfg.MCPMaxAnalyzeBytes, MaxTextBytes: cfg.MCPMaxTextBytes,
		IndexContent: cfg.MCPIndexContent,
		HasRoom:      func() bool { return disk.Guard{}.Check(cfg.Data, 0) == nil },
	}, log)
	var mcpHandler http.Handler
	if cfg.MCP {
		mcpHandler = mcpserver.New(mcpAuthSvc, fileSvc, trashSvc, idx, contentSvc,
			cfg.BaseURL, cfg.MCPMaxTextBytes, version, log)
		go contentSvc.Run(ctx)
		log.Info("remote MCP enabled", "endpoint", cfg.BaseURL+"/mcp", "workers", cfg.MCPWorkers,
			"index_content", cfg.MCPIndexContent)
	}

	davHandler := dav.NewHandler(authSvc, spaceSvc, log).WithQuota(idx, quotaSvc)

	if err := bootstrapAdmin(ctx, cfg, authSvc, spaceSvc, log); err != nil {
		return err
	}

	// Before the first scan and before serving: a discovered space is hidden
	// until a pass has decided whether it may be written to.
	if _, err := spaceSvc.Discover(ctx); err != nil {
		return fmt.Errorf("discover spaces: %w", err)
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

	watcher := startWatcher(ctx, cfg, idx, spaceSvc, log)
	go runRescan(ctx, cfg, idx, spaceSvc, settingsStore, log)
	go runJanitor(ctx, cfg, authSvc, trashSvc, uploadSvc, linkSvc, notifier,
		twoFA, auditLog, versionSvc, spaceSvc, idx, mcpAuthSvc, receiverSvc, log)
	// Its own goroutine rather than a janitor step: a sweep of a large library
	// runs for hours, and the janitor's other work must not wait behind it.
	go runHashBackfill(ctx, cfg, idx, fileSvc, log)
	go runDiskWatch(ctx, selfCheck, settingsStore, notifyAdmins(notify.KindDiskLow), log)
	updates := update.New(update.Config{
		Current: version, Store: settingsStore, Key: settings.KeyUpdateState, Log: log,
		Enabled: func(ctx context.Context) bool {
			return settingsStore.UpdateCheck(ctx, cfg.UpdateCheck, cfg.Editable(settings.KeyUpdateCheck))
		},
		// In the app only: an email about every release is one too many.
		Notify: func(ctx context.Context, text string) { notifyAdmins(notify.KindUpdate)(ctx, text, false) },
	})
	go updates.Run(ctx)
	go backupSvc.Run(ctx)
	// Lets restic remove its lock before the database closes; the next start
	// would otherwise find the repository in use.
	defer backupSvc.Wait(15 * time.Second)

	srv := httpapi.New(httpapi.Deps{
		Config: cfg, Log: log, Auth: authSvc, Spaces: spaceSvc,
		Files: fileSvc, Trash: trashSvc, Uploads: uploadSvc,
		Index: idx, Links: linkSvc, Thumbs: thumbGen,
		Notify: notifier, TwoFA: twoFA, Audit: auditLog,
		Watcher:   watcher,
		Settings:  settingsStore,
		Versions:  versionSvc,
		SelfCheck: selfCheck,
		Quota:     quotaSvc,
		OIDC:      oidcManager,
		OIDCLink:  oidcLinker,
		MCPAuth:   mcpAuthSvc,
		MCP:       mcpHandler,
		Content:   contentSvc,
		Backup:    backupSvc,
		Updates:   updates,
		Receiver:  receiverSvc,
		DAV:       davHandler, UI: webui.Handler(),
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
	if cfg.PersonalSpaces {
		if _, err := spaceSvc.Create(ctx, "My Files", user.ID, true); err != nil {
			return fmt.Errorf("create bootstrap admin space: %w", err)
		}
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
	linkSvc *share.Service, notifier *notify.Service,
	twoFA *twofa.Service, auditLog *audit.Logger,
	versionSvc *fileversion.Service, spaceSvc *space.Service,
	idx *index.Scanner, mcpAuthSvc *mcpauth.Service, receiverSvc *receiver.Service, log *slog.Logger) {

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
		// Read notifications older than 90 days are of no further use and would
		// otherwise accumulate forever on a long-lived install.
		if n, err := notifier.PurgeOld(ctx, 90*24*time.Hour); err != nil {
			log.Warn("purge old notifications failed", "error", err)
		} else if n > 0 {
			log.Info("purged read notifications", "count", n)
		}
		if err := receiverSvc.Sweep(ctx); err != nil {
			log.Warn("free deleted data of received backups failed", "error", err)
		}
		if err := receiverSvc.WarnSilent(ctx); err != nil {
			log.Warn("check for received backups that stopped failed", "error", err)
		}
		if err := twoFA.PurgeExpired(ctx); err != nil {
			log.Warn("purge expired login challenges failed", "error", err)
		}
		if err := mcpAuthSvc.PurgeExpired(ctx); err != nil {
			log.Warn("purge expired MCP OAuth state failed", "error", err)
		}
		// The change journal is a catch-up aid, not a history. A client offline
		// longer than this resyncs, which the feed tells it to do; keeping every
		// change forever would grow without bound for no one's benefit.
		if n, err := idx.PruneChanges(ctx, 30*24*time.Hour); err != nil {
			log.Warn("prune change journal failed", "error", err)
		} else if n > 0 {
			log.Info("pruned change journal", "removed", n)
		}

		// Version history: both the per-file count and the age limit, resolved
		// against each space's real root so the files go with the rows.
		if n, err := versionSvc.Prune(ctx, func(spaceID string) (*os.Root, bool) {
			b, err := spaceSvc.Backend(ctx, spaceID)
			if err != nil {
				return nil, false
			}
			// Only a filesystem-backed space has versions to prune; an object
			// store never captured any.
			tree, ok := b.(storage.RootedLocalTree)
			if !ok {
				return nil, false
			}
			root, err := tree.OpenRoot()
			return root, err == nil
		}); err != nil {
			log.Warn("prune file versions failed", "error", err)
		} else if n > 0 {
			log.Info("pruned old file versions", "removed", n,
				"keep", cfg.VersionKeep, "retention", cfg.VersionRetention)
		}
		if archived, deleted, err := auditLog.Rotate(ctx, cfg.AuditRetention); err != nil {
			log.Warn("rotate audit log failed", "error", err)
		} else if deleted > 0 {
			log.Info("rotated audit entries out of the database",
				"archived", archived, "deleted", deleted, "retention", cfg.AuditRetention)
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

// runHashBackfill slowly hashes indexed files that have no content hash.
//
// A scan never hashes -- touching every byte on a schedule is what makes a large
// tree unscannable -- so everything that arrived over rsync, SMB, or a restore
// is indexed with no hash, and a sync client would have to force one read per
// file. This closes that gap in the background.
//
// Deliberately unhurried and entirely optional. Nothing depends on it having
// finished: a client that asks about an unhashed file gets it computed on
// demand, which is always correct. So a failure here is logged and retried, and
// never escalated.
func runHashBackfill(ctx context.Context, cfg config.Config, idx *index.Scanner,
	fileSvc *files.Service, log *slog.Logger) {

	if !cfg.HashBackfill {
		log.Debug("background hash backfill is disabled")
		return
	}

	opts := index.BackfillOptions{
		Pause:       cfg.HashBackfillPause,
		MaxFileSize: cfg.HashBackfillMaxSize,
	}
	open := func(ctx context.Context, spaceID, p string) (io.ReadCloser, error) {
		rc, _, err := fileSvc.Open(ctx, spaceID, p, 0, -1)
		return rc, err
	}

	// A short delay before the first pass, so a restart does not add disk load
	// at exactly the moment everything else is starting up.
	select {
	case <-ctx.Done():
		return
	case <-time.After(time.Minute):
	}

	for {
		pending, err := idx.PendingHashes(ctx)
		if err != nil {
			log.Warn("could not count files needing a hash", "error", err)
		} else if pending > 0 {
			log.Info("hashing indexed files that have no content hash", "pending", pending)
			res, err := idx.BackfillHashes(ctx, opts, open)
			switch {
			case ctx.Err() != nil:
				return
			case err != nil:
				log.Warn("hash backfill stopped early", "error", err,
					"hashed", res.Hashed, "skipped", res.Skipped)
			case res.Hashed > 0 || res.Skipped > 0:
				log.Info("hash backfill pass complete",
					"hashed", res.Hashed, "skipped", res.Skipped, "bytes", res.Bytes)
			}
		}

		// Idle between passes. New unhashed files appear only when a scan finds
		// out-of-band writes, so there is nothing to gain from looking often.
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Hour):
		}
	}
}

// runDiskWatch tells admins when a disk runs low and again when uploads stop,
// while there is still room to sign in and clean up.
func runDiskWatch(ctx context.Context, checks *selfcheck.Runner, store *settings.Store,
	alert func(context.Context, string, bool), log *slog.Logger) {

	told := map[string]disk.Level{}
	if raw, err := store.Get(ctx, settings.KeyDiskAlert); err != nil {
		log.Warn("could not read which full disks were reported", "error", err)
	} else if raw != "" {
		_ = json.Unmarshal([]byte(raw), &told)
	}
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		disks, err := checks.Disks(ctx)
		if err != nil && ctx.Err() == nil {
			log.Warn("could not check every disk for free space", "error", err)
		}
		// A partial answer would forget what was said about the missing disks.
		if err == nil {
			next, text := selfcheck.DiskAlerts(disks, told)
			if text != "" {
				log.Warn("running out of disk space", "detail", text)
				alert(ctx, text, true)
			}
			if !maps.Equal(next, told) {
				raw, _ := json.Marshal(next)
				if err := store.Set(ctx, settings.KeyDiskAlert, string(raw), ""); err != nil {
					log.Warn("could not record which full disks were reported", "error", err)
				}
			}
			told = next
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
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

// startWatcher brings up the filesystem watcher unless the storage cannot
// support one.
//
// It returns the watcher even when it is not running, so the admin panel can
// explain why rather than showing nothing. A watcher that cannot start is never
// a startup failure: the periodic scan covers correctness on its own.
func startWatcher(ctx context.Context, cfg config.Config, idx *index.Scanner, spaces *space.Service, log *slog.Logger) *index.Watcher {
	w := index.NewWatcher(idx, spaces, log)

	switch cfg.Watch {
	case config.WatchOff:
		log.Info("filesystem watcher disabled by configuration",
			"rescan_interval", cfg.RescanInterval)
		return w
	case config.WatchAuto:
		sup := index.DetectWatchSupport(cfg.Data)
		if sup.Warning != "" {
			// Surfaced even when the watcher is fine: on overlayfs this means
			// the data directory is the container's own writable layer, so the
			// files vanish with the container. That is worth an operator's
			// attention regardless of how changes are detected.
			log.Warn("check where your data is stored",
				"filesystem", sup.Filesystem, "data", cfg.Data, "warning", sup.Warning)
		}
		if !sup.Reliable {
			// Loud, because the consequence is a change taking up to a whole
			// rescan interval to appear, and the operator can act on it by
			// shortening that interval.
			log.Warn("filesystem watcher unavailable on this storage; relying on the periodic scan",
				"filesystem", sup.Filesystem,
				"reason", sup.Reason,
				"rescan_interval", cfg.RescanInterval,
				"override", "set FILEYARD_WATCH=true to force it on")
			w.Disable(sup.Reason)
			return w
		}
	}

	go func() {
		if err := w.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
			log.Error("filesystem watcher stopped", "error", err)
		}
	}()
	log.Info("filesystem watcher started", "rescan_interval", cfg.RescanInterval)
	return w
}

// runRescan reconciles the index with disk on a fixed interval.
//
// This runs whether or not the watcher is up. The watcher can miss events -- a
// dropped kernel queue, a filesystem that does not report remote changes, a
// watch limit reached mid-tree -- and this is what notices afterwards.
func runRescan(ctx context.Context, cfg config.Config, idx *index.Scanner,
	spaces *space.Service, store *settings.Store, log *slog.Logger) {

	editable := cfg.Editable(settings.KeyRescanInterval)
	current := store.RescanInterval(ctx, cfg.RescanInterval, editable)
	timer := time.NewTimer(current)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			// Re-read before rearming, so a change made in the admin panel takes
			// effect at the next cycle rather than at the next restart.
			if next := store.RescanInterval(ctx, cfg.RescanInterval, editable); next != current {
				log.Info("rescan interval changed", "from", current, "to", next)
				current = next
			}
			timer.Reset(current)

			// Discovery first, so the scan never walks a folder that has just
			// gone missing -- an empty walk would read as every file deleted.
			if _, err := spaces.Discover(ctx); err != nil && !errors.Is(err, context.Canceled) {
				log.Error("space discovery failed", "error", err)
			}

			results, err := idx.ScanAll(ctx)
			if err != nil {
				if !errors.Is(err, context.Canceled) {
					log.Error("periodic rescan failed", "error", err)
				}
				continue
			}
			var changed int
			for _, r := range results {
				changed += r.Added + r.Updated + r.Removed
			}
			if changed > 0 {
				log.Info("periodic rescan updated the index",
					"spaces", len(results), "changes", changed)
			}
		}
	}
}

// splitAndTrim parses a comma-separated option into a clean list.
func splitAndTrim(v string) []string {
	var out []string
	for _, part := range strings.Split(v, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}
