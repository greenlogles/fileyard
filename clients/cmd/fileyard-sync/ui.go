package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// openBrowser opens the control page, with the local token in the fragment.
//
// The fragment and not the query string, deliberately: a fragment is never sent
// to a server, so the token cannot land in an access log, a Referer header, or
// a proxy's history. It also does not survive a copied link in a useful way,
// which is the right outcome.
func openBrowser(ctx context.Context, url, token string) error {
	return openURL(ctx, url+"/#"+token)
}

// openURL hands a URL to the default browser.
func openURL(ctx context.Context, target string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		// rundll32 rather than cmd's start: cmd parses the command line, and
		// an & in a query string would end the URL there and run the rest.
		cmd = exec.CommandContext(ctx, "rundll32", "url.dll,FileProtocolHandler", target)
	case "darwin":
		cmd = exec.CommandContext(ctx, "open", target)
	default:
		cmd = exec.CommandContext(ctx, "xdg-open", target)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("open a browser: %w", err)
	}
	// Not waited on: the browser outlives this call, and on Linux xdg-open may
	// not exit until the browser does.
	go cmd.Wait()
	return nil
}

// pickLocalFolder shells out to the platform's own folder-choose dialog.
// Deliberately not a GUI toolkit dependency in the Go binary itself (see
// clients/ui's package doc) -- each of these is either bundled with the OS
// already or a common enough utility that missing it is a reasonable
// fallback to the manually typed field, not a reason to carry a windowing
// library in a binary whose whole point is staying dependency-free.
//
// A cancelled dialog and a genuinely unavailable one must not look the same
// to the caller: cancelling is an ordinary outcome (empty path, nil error),
// while nothing being available at all is what tells the settings page to
// stop offering the button.
func pickLocalFolder(ctx context.Context) (string, error) {
	// Five minutes: a person can leave a native dialog open while they think
	// about which folder to pick, and this must outlast that, not the usual
	// few-second budget for a local control call.
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	switch runtime.GOOS {
	case "windows":
		script := `Add-Type -AssemblyName System.Windows.Forms
$dlg = New-Object System.Windows.Forms.FolderBrowserDialog
$dlg.Description = "Choose a folder to sync"
if ($dlg.ShowDialog() -eq [System.Windows.Forms.DialogResult]::OK) { Write-Output $dlg.SelectedPath }`
		return runPicker(ctx, "powershell", "-NoProfile", "-NonInteractive", "-Command", script)
	case "darwin":
		return runPicker(ctx, "osascript", "-e",
			`POSIX path of (choose folder with prompt "Choose a folder to sync")`)
	default:
		// Neither is guaranteed installed on a homelab box -- try the GTK one,
		// then the KDE one, and give up to the manual field if neither exists.
		path, err := runPicker(ctx, "zenity", "--file-selection", "--directory",
			"--title=Choose a folder to sync")
		if err == nil {
			return path, nil
		}
		if !errors.Is(err, exec.ErrNotFound) {
			// Ran, but was cancelled or failed for its own reasons -- that is a
			// real answer, not a reason to fall through to a second tool.
			return path, err
		}
		// No shell runs this, so "$HOME" would reach kdialog as those five
		// characters.
		home, _ := os.UserHomeDir()
		return runPicker(ctx, "kdialog", "--getexistingdirectory", home)
	}
}

// runPicker runs one folder-dialog command and interprets its exit.
//
// A missing binary (exec.ErrNotFound) is reported as an error, since the
// caller needs to know no picker is available at all. Any other non-zero
// exit -- the dialog ran and the user dismissed or cancelled it -- is
// reported as success with an empty path: cancelling is not a failure.
func runPicker(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	noConsole(cmd)
	var out bytes.Buffer
	cmd.Stdout = &out
	err := cmd.Run()

	var exitErr *exec.ExitError
	switch {
	case err == nil:
		return strings.TrimSpace(out.String()), nil
	case errors.As(err, &exitErr):
		return "", nil
	default:
		return "", fmt.Errorf("open a folder picker: %w", err)
	}
}
