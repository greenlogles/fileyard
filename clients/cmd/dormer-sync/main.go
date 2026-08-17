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
	"log/slog"
	"os"
	"os/signal"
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
	openUI := fs.Bool("open", false, "open the settings page in a browser at startup")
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

	log := newLogger(*logLevel)

	dir := *configDir
	if dir == "" {
		var err error
		if dir, err = ui.ConfigDir(); err != nil {
			return err
		}
	}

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
			return openBrowser(context.Background(), existing.URL(), existing.Token())
		}
		// Not alive: a stale file from a crash. Clearing it keeps the next
		// start from taking this branch forever.
		ui.RemoveEndpoint(dir)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	d, err := newDaemon(dir, log)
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

	if *openUI {
		if err := openBrowser(ctx, control.URL(), control.Token()); err != nil {
			log.Warn("could not open a browser", "error", err)
		}
	}

	// TODO: start an engine per configured mount once a platform backend
	// exists. Until then the client serves its interface and syncs nothing,
	// which is the honest state of it.
	log.Info("dormer-sync started", "config", dir, "ui", control.URL())

	if *noTray {
		<-ctx.Done()
		return nil
	}

	// Blocks on the main goroutine until the user quits.
	tray.Run(ctx, tray.Options{
		Client: ui.Dial(ui.Endpoint{URL: control.URL(), Token: control.Token()}),
		Log:    log,
		OnQuit: stop,
	})
	return nil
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
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: lvl}))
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
