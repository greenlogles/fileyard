// Package tray is the notification-area icon and menu.
//
// It reads the daemon's state through the same local control API the settings
// UI uses. One interface to keep correct rather than two, and the tray cannot
// quietly acquire powers the settings app does not have.
//
// # What belongs here and what does not
//
// The tray answers one question at a glance -- is it working? -- and offers the
// three things a user reaches for without thinking: open the folder, open
// settings, quit. Everything else belongs in the settings page, where there is
// room to explain it. A tray menu that grows a submenu per mount becomes
// unreadable at exactly the moment it matters, which is when something is
// wrong.
package tray

import (
	"context"
	_ "embed"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"fyne.io/systray"

	"github.com/greenlogles/fileyard/clients/ui"
)

// Icons. Windows wants an ICO; the others take a PNG.
//
//go:embed icon.png
var iconPNG []byte

//go:embed icon.ico
var iconICO []byte

func icon() []byte {
	if runtime.GOOS == "windows" {
		return iconICO
	}
	return iconPNG
}

// Options configures the tray.
type Options struct {
	// Client reaches the daemon. Required.
	Client *ui.LocalClient
	// OnQuit is called when the user chooses Quit, so the daemon can shut down
	// cleanly rather than being killed with its state half-written.
	OnQuit func()
	// OpenSettings launches the platform's settings UI. On Windows that is the
	// native Windows companion window; the browser URL is only a fallback for
	// callers that do not supply this hook.
	OpenSettings func(context.Context) error
	Log          *slog.Logger
	// Refresh is how often the status line updates. A tray that lags behind
	// reality is worse than no tray, because a user trusts it.
	Refresh time.Duration
}

// Run shows the tray icon and blocks until the user quits.
//
// It must be called from the main goroutine. systray takes over the thread on
// macOS, where the OS requires UI work on the main thread, and calling this
// from anywhere else fails in ways that are hard to diagnose.
func Run(ctx context.Context, opts Options) {
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	if opts.Refresh <= 0 {
		opts.Refresh = 3 * time.Second
	}

	onReady := func() {
		systray.SetIcon(icon())
		systray.SetTitle("")
		systray.SetTooltip("FileYard Sync")

		status := systray.AddMenuItem("Connecting…", "")
		// A label, not a button. Disabling it is what stops it looking
		// clickable, since there is nothing to click.
		status.Disable()

		systray.AddSeparator()
		openFolder := systray.AddMenuItem("Open folder", "Open the synced folder")
		syncNow := systray.AddMenuItem("Sync now", "Check for changes immediately")
		pause := systray.AddMenuItem("Pause syncing", "Stop transferring until you resume")
		settings := systray.AddMenuItem("Settings…", "Open FileYard Sync settings")
		systray.AddSeparator()
		quit := systray.AddMenuItem("Quit", "Stop syncing and exit")

		go loop(ctx, opts, menu{
			status:     status,
			openFolder: openFolder,
			syncNow:    syncNow,
			pause:      pause,
			settings:   settings,
			quit:       quit,
		})
	}

	onExit := func() {
		if opts.OnQuit != nil {
			opts.OnQuit()
		}
	}

	systray.Run(onReady, onExit)
}

type menu struct {
	status     *systray.MenuItem
	openFolder *systray.MenuItem
	syncNow    *systray.MenuItem
	pause      *systray.MenuItem
	settings   *systray.MenuItem
	quit       *systray.MenuItem
}

func loop(ctx context.Context, opts Options, m menu) {
	// The path Open folder uses, kept from the last status read so a click does
	// not have to wait for a request.
	var folder string
	// paused is the daemon's state as of the last refresh; a click asks for
	// the opposite.
	var paused bool

	refresh := func() {
		reqCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()

		st, err := opts.Client.Status(reqCtx)
		if err != nil {
			// The daemon is not answering. Say so rather than leaving the last
			// good status on screen, which would read as "everything is fine"
			// while nothing is syncing at all.
			m.status.SetTitle("Not running")
			m.status.SetTooltip(err.Error())
			systray.SetTooltip("FileYard Sync — not running")
			m.openFolder.Disable()
			m.syncNow.Disable()
			m.pause.Disable()
			return
		}
		paused = st.Paused
		if paused {
			m.pause.SetTitle("Resume syncing")
			m.pause.SetTooltip("Start transferring again")
			m.syncNow.Disable()
		} else {
			m.pause.SetTitle("Pause syncing")
			m.pause.SetTooltip("Stop transferring until you resume")
			m.syncNow.Enable()
		}
		if st.SignedIn {
			m.pause.Enable()
		} else {
			m.pause.Disable()
		}

		title, tooltip := describe(st)
		m.status.SetTitle(title)
		m.status.SetTooltip(tooltip)
		systray.SetTooltip("FileYard Sync — " + title)

		folder = ""
		if len(st.Mounts) > 0 {
			folder = st.Mounts[0].LocalPath
		}
		// Checked rather than assumed. Explorer given a path that does not exist
		// opens Documents without complaining, which reads as the client having
		// put the files somewhere else entirely -- so a folder that is gone
		// greys the item out and says why.
		if folder != "" {
			if _, err := os.Stat(folder); err != nil {
				m.openFolder.SetTooltip(folder + " is not there any more")
				folder = ""
			} else {
				m.openFolder.SetTooltip(folder)
			}
		}
		if folder == "" {
			m.openFolder.Disable()
		} else {
			m.openFolder.Enable()
		}
	}

	refresh()
	ticker := time.NewTicker(opts.Refresh)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			systray.Quit()
			return
		case <-ticker.C:
			refresh()

		case <-m.openFolder.ClickedCh:
			if folder == "" {
				continue
			}
			if err := openPath(ctx, folder); err != nil {
				opts.Log.Warn("could not open the folder", "path", folder, "error", err)
			}

		case <-m.syncNow.ClickedCh:
			reqCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
			err := opts.Client.SyncNow(reqCtx)
			cancel()
			if err != nil {
				opts.Log.Warn("could not trigger a sync", "error", err)
				continue
			}
			// The daemon applies the kick asynchronously; a status refresh
			// immediately after would still show the old, pre-kick state.
			// PollInterval elsewhere is 30s, so instead of guessing when the
			// cycle has started, the next scheduled refresh (opts.Refresh,
			// default 3s) picks it up -- soon enough to feel immediate
			// without adding a second timer here.

		case <-m.pause.ClickedCh:
			reqCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
			err := opts.Client.SetPaused(reqCtx, !paused)
			cancel()
			if err != nil {
				opts.Log.Warn("could not change pause", "error", err)
				continue
			}
			refresh()

		case <-m.settings.ClickedCh:
			var err error
			if opts.OpenSettings != nil {
				err = opts.OpenSettings(ctx)
			} else {
				// The token goes in the fragment, which is never sent to a server
				// and so cannot appear in a log or a Referer header.
				url := opts.Client.URL() + "/#" + opts.Client.Token()
				err = openPath(ctx, url)
			}
			if err != nil {
				opts.Log.Warn("could not open settings", "error", err)
			}

		case <-m.quit.ClickedCh:
			systray.Quit()
			return
		}
	}
}

// describe turns a status report into the one line the menu shows.
//
// Written to be read at a glance and to never overstate. "Up to date" is a
// claim, and it is only made when every mount has finished its initial walk and
// none is reporting an error.
func describe(st ui.StatusReport) (title, tooltip string) {
	if !st.SignedIn {
		return "Not signed in", "Open Settings to connect to your server"
	}
	if st.LastError != "" {
		return "Error", st.LastError
	}
	if len(st.Mounts) == 0 {
		return "No folders", "Open Settings to add a folder to sync"
	}
	if st.Paused {
		return "Paused", "Nothing is transferred until you resume. Online-only files still open."
	}

	var syncing, errored, walking, pendingFiles int
	for _, m := range st.Mounts {
		switch {
		case m.State == "error":
			errored++
		case !m.Synced || m.State == "walking":
			walking++
		case m.State == "syncing" || m.Pending > 0:
			syncing++
		}
		pendingFiles += m.Pending
	}

	switch {
	case errored > 0:
		return fmt.Sprintf("%d folder%s need attention", errored, plural(errored)),
			"Open Settings to see what went wrong"
	case walking > 0:
		return "Preparing…", "Listing files for the first time"
	case syncing > 0:
		// pendingFiles can be zero here (a mount reporting "syncing" whose
		// engine has not yet emitted a Progress with a Total, e.g. mid-pull
		// before it knows what it needs to push) -- the folder count is
		// always known, so it is what carries the sentence when the file
		// count would otherwise read as "0 files left."
		if pendingFiles > 0 {
			return fmt.Sprintf("Syncing %d file%s…", pendingFiles, plural(pendingFiles)),
				fmt.Sprintf("%d folder%s transferring", syncing, plural(syncing))
		}
		return "Syncing…", fmt.Sprintf("%d folder%s transferring", syncing, plural(syncing))
	default:
		return "Up to date", fmt.Sprintf("%s — %d folder%s",
			st.Account, len(st.Mounts), plural(len(st.Mounts)))
	}
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// openPath opens a folder or a URL with the desktop's default handler.
func openPath(ctx context.Context, target string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		if strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://") {
			// Through cmd's start, which resolves the default browser. The
			// empty argument is the window title; without it, start treats a
			// quoted URL as the title and opens nothing.
			cmd = exec.CommandContext(ctx, "cmd", "/c", "start", "", target)
		} else {
			cmd = exec.CommandContext(ctx, "explorer", target)
		}
	case "darwin":
		cmd = exec.CommandContext(ctx, "open", target)
	default:
		cmd = exec.CommandContext(ctx, "xdg-open", target)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("open %q: %w", target, err)
	}
	// Not waited on in the foreground: xdg-open may not return until the
	// application it launched exits, which would block the menu loop.
	go cmd.Wait()
	return nil
}
