package main

import (
	"context"
	"fmt"
	"os/exec"
	"runtime"
)

// openBrowser opens the control page, with the local token in the fragment.
//
// The fragment and not the query string, deliberately: a fragment is never sent
// to a server, so the token cannot land in an access log, a Referer header, or
// a proxy's history. It also does not survive a copied link in a useful way,
// which is the right outcome.
func openBrowser(ctx context.Context, url, token string) error {
	target := url + "/#" + token

	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		// Through cmd's start, which is what resolves the default handler.
		// The empty first argument is the window title, and omitting it makes
		// start treat a quoted URL as one.
		cmd = exec.CommandContext(ctx, "cmd", "/c", "start", "", target)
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
