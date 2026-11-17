//go:build linux && cgo

package main

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// GNOME, and most other Linux desktops, show a window's icon only through
// a desktop entry: on Wayland the icon a window sets on itself is ignored,
// and the dock showed a generic gear for the settings window. The entry is
// matched to the window by StartupWMClass, which is the window title
// because GLFW (under XWayland) uses the title as WM_CLASS when no class
// is set. It also gives a desktop with no tray -- stock GNOME has none --
// a launcher, and launching a second copy opens the settings window.

const desktopAppID = "app.fileyard.sync"

func dataHome() (string, error) {
	if d := os.Getenv("XDG_DATA_HOME"); d != "" && filepath.IsAbs(d) {
		return d, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "share"), nil
}

func hasDisplay() bool {
	return os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != ""
}

func iconPath() (string, error) {
	base, err := dataHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "icons", "hicolor", "256x256", "apps", desktopAppID+".png"), nil
}

// installDesktopIntegration writes the icon and the desktop entry, pointing
// at whichever binary is running. Rewritten only when the content differs,
// so a moved binary is picked up on its next start.
func installDesktopIntegration(log *slog.Logger) {
	if !hasDisplay() {
		return
	}
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err != nil {
		log.Warn("could not install the desktop entry", "error", err)
		return
	}
	icon, err := iconPath()
	if err != nil {
		log.Warn("could not install the desktop entry", "error", err)
		return
	}
	base, _ := dataHome()
	entry := filepath.Join(base, "applications", desktopAppID+".desktop")
	for _, f := range []struct {
		path string
		body []byte
	}{
		{icon, appIconPNG},
		{entry, []byte(desktopEntry(exe))},
	} {
		if err := writeIfChanged(f.path, f.body); err != nil {
			log.Warn("could not install the desktop entry", "path", f.path, "error", err)
			return
		}
	}
}

func desktopEntry(exe string) string {
	return "[Desktop Entry]\n" +
		"Type=Application\n" +
		"Name=FileYard Sync\n" +
		"Comment=Sync folders with your FileYard server\n" +
		"Exec=" + desktopExecQuote(exe) + "\n" +
		"Icon=" + desktopAppID + "\n" +
		"Terminal=false\n" +
		"Categories=Network;FileTransfer;\n" +
		"StartupWMClass=FileYard Sync\n"
}

// desktopExecQuote quotes a path for an Exec key: the Desktop Entry spec
// reserves backslash, double quote, backtick and dollar inside quotes, and
// a percent sign anywhere is a field code.
func desktopExecQuote(p string) string {
	r := strings.NewReplacer(`\`, `\\\\`, `"`, `\\"`, "`", "\\\\`", `$`, `\\$`, `%`, `%%`)
	return `"` + r.Replace(p) + `"`
}

func writeIfChanged(path string, body []byte) error {
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, body) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, body, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// markFolder gives a synced folder the app's icon in Nautilus and other
// GIO file managers, the Linux counterpart of the Explorer icon on Windows.
// Stored as GVfs metadata, which only gio can write; without it, or for a
// filesystem GVfs keeps no metadata for, the folder keeps its usual icon.
func markFolder(dir string, log *slog.Logger) {
	if !hasDisplay() {
		return
	}
	icon, err := iconPath()
	if err != nil {
		return
	}
	if _, err := os.Stat(icon); err != nil {
		return
	}
	uri := (&url.URL{Scheme: "file", Path: icon}).String()
	if err := runGio("set", "-t", "string", dir, "metadata::custom-icon", uri); err != nil {
		log.Debug("could not set the folder icon", "path", dir, "error", err)
	}
}

// unmarkFolder removes markFolder's icon when a folder stops being synced.
func unmarkFolder(dir string, log *slog.Logger) {
	if !hasDisplay() {
		return
	}
	if _, err := os.Stat(dir); err != nil {
		return
	}
	if err := runGio("set", "-t", "unset", dir, "metadata::custom-icon"); err != nil {
		log.Debug("could not clear the folder icon", "path", dir, "error", err)
	}
}

func runGio(args ...string) error {
	gio, err := exec.LookPath("gio")
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, gio, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
