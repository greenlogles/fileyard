// Command dormer-sync is the desktop sync client.
//
// It runs as one process holding three things: the sync engine, a local control
// server that serves the settings and login pages, and a notification-area icon.
//
// The tray is the reason the process is shaped this way. systray takes over the
// main thread -- macOS requires UI work there -- so the engine and the control
// server run in goroutines and the tray owns main. On a headless machine
// --no-tray skips it and the client is an ordinary daemon.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/greenlogles/dormer/clients/tray"
	"github.com/greenlogles/dormer/clients/ui"
)

// Set by the linker at release time; see the Makefile. Declared here because
// -X on a variable that does not exist is silently ignored, which would leave
// the build stamping nothing and nobody noticing.
var (
	version = "dev"
	commit  = "unknown"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "dormer-sync: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("dormer-sync", flag.ContinueOnError)
	noTray := fs.Bool("no-tray", false, "run without a notification-area icon")
	openUI := fs.Bool("open", false, "open the settings window at startup")
	desktopUI := fs.Bool("desktop-ui", false, "run the native settings window (internal)")
	logLevel := fs.String("log-level", "info", "debug, info, warn, or error")
	configDir := fs.String("config", "", "configuration directory (defaults to the platform's own)")
	showVersion := fs.Bool("version", false, "print the version and exit")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *showVersion {
		fmt.Printf("dormer-sync %s (%s)\n", version, commit)
		return nil
	}

	dir := *configDir
	if dir == "" {
		var err error
		if dir, err = ui.ConfigDir(); err != nil {
			return err
		}
	}
	if *desktopUI {
		err := runDesktopUI(dir)
		if err != nil {
			showDesktopUIError(err)
		}
		return err
	}
	log, dynamicLevel := newLogger(dir, *logLevel)

	// A daemon already running owns the config and the control port. Starting a
	// second one would have two processes writing one config file and syncing
	// the same folders against each other. So: hand the user the running one's
	// settings page instead, which is what they wanted by launching it again.
	if existing, err := ui.DialConfig(dir); err == nil {
		probe, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		alive := existing.Alive(probe)
		cancel()
		if alive {
			log.Info("a sync client is already running; opening its settings")
			return openSettings(context.Background(), dir, existing.URL(), existing.Token())
		}
		// Not alive: a stale file from a crash. Clearing it keeps the next
		// start from taking this branch forever.
		ui.RemoveEndpoint(dir)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	d, err := newDaemon(dir, log, dynamicLevel)
	if err != nil {
		return err
	}

	control, err := ui.New(d, log)
	if err != nil {
		return err
	}
	if err := control.Start(ctx); err != nil {
		return err
	}
	defer control.Stop(context.Background())

	// Published for the tray and for a second launch to find.
	if err := control.WriteEndpoint(dir); err != nil {
		return err
	}
	defer ui.RemoveEndpoint(dir)

	// Open the settings window when asked, and also when there is nothing
	// configured yet -- a first run has no other way in. The release build for
	// Windows has no console, so a printed address would reach nobody, and the
	// tray icon alone is not a discoverable enough starting point.
	signedIn, _ := d.Status(ctx)
	if *openUI || !signedIn.SignedIn {
		if err := openSettings(ctx, dir, control.URL(), control.Token()); err != nil {
			log.Warn("could not open settings", "error", err)
		}
	}

	// Everything configured starts syncing here, and stops when the context
	// ends. Stop is waited on rather than left to the process exiting: the
	// tracking state each mount keeps is what stops the next start from
	// treating the whole tree as new local files.
	d.Start(ctx)
	defer d.Stop()

	// The address is logged with the token, because without it the page is
	// unusable: every call is refused and there is nothing to click. The
	// native Windows window and the non-Windows browser fallback both use it. This is
	// a loopback-only credential, and anything that can read this log can
	// already read endpoint.json beside it.
	log.Info("dormer-sync started", "config", dir,
		"ui", control.URL()+"/#"+control.Token())

	if *noTray {
		<-ctx.Done()
		return nil
	}

	// Blocks on the main goroutine until the user quits.
	tray.Run(ctx, tray.Options{
		Client: ui.Dial(ui.Endpoint{URL: control.URL(), Token: control.Token()}),
		Log:    log,
		OnQuit: stop,
		OpenSettings: func(openCtx context.Context) error {
			return openSettings(openCtx, dir, control.URL(), control.Token())
		},
	})
	return nil
}

// logPath is where the client's log lives. One definition, because the settings
// page reads the same file the logger writes.
func logPath(dir string) string { return filepath.Join(dir, "dormer-sync.log") }

// newLogger writes to a file in the config directory, and to stderr as well
// when there is one.
//
// The file is not a nicety. The Windows build is linked -H windowsgui so that
// launching it does not leave a console window behind the tray icon, and that
// takes stderr with it -- without a file, a user whose client will not start
// has nothing at all to send. It is opened in append mode and never rotated
// here; the janitor equivalent for a desktop client is not worth its own
// machinery until the file is a problem someone reports.
func newLogger(dir, level string) (*slog.Logger, *slog.LevelVar) {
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

	var w io.Writer = os.Stderr
	if dir != "" {
		if err := os.MkdirAll(dir, 0o700); err == nil {
			// Owner-only: the log carries the local control URL, and that URL
			// carries the token which controls this daemon.
			f, err := os.OpenFile(logPath(dir),
				os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
			if err == nil {
				// Both, so a terminal run still shows output and a windowsgui
				// build still records it. Writing to a closed stderr on Windows
				// is harmless.
				w = io.MultiWriter(os.Stderr, f)
			}
		}
	}
	dynamic := &slog.LevelVar{}
	dynamic.Set(lvl)
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: dynamic})), dynamic
}

func hostname() string {
	h, err := os.Hostname()
	if err != nil {
		return "unknown-device"
	}
	return h
}

func newID() string {
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		// Only on a broken system, and a mount id is not security-sensitive.
		return fmt.Sprintf("m%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(raw)
}
