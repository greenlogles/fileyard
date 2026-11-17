//go:build linux && cgo

package main

import (
	"bytes"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDesktopExecQuote(t *testing.T) {
	for _, tt := range []struct{ in, want string }{
		{"/home/a/Downloads/fileyard-sync", `"/home/a/Downloads/fileyard-sync"`},
		{"/opt/My Apps/fy", `"/opt/My Apps/fy"`},
		{`/x/100%/$HOME/"q"/b\c`, `"/x/100%%/\\$HOME/\\"q\\"/b\\\\c"`},
	} {
		if got := desktopExecQuote(tt.in); got != tt.want {
			t.Errorf("desktopExecQuote(%q) = %s, want %s", tt.in, got, tt.want)
		}
	}
}

func TestInstallDesktopIntegrationWritesEntryAndIcon(t *testing.T) {
	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)
	t.Setenv("DISPLAY", ":99")
	installDesktopIntegration(slog.New(slog.NewTextHandler(io.Discard, nil)))

	entry, err := os.ReadFile(filepath.Join(data, "applications", desktopAppID+".desktop"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Icon=" + desktopAppID, "StartupWMClass=FileYard Sync", "Exec=\""} {
		if !strings.Contains(string(entry), want) {
			t.Errorf("desktop entry lacks %q:\n%s", want, entry)
		}
	}
	icon, err := os.ReadFile(filepath.Join(data, "icons", "hicolor", "256x256", "apps", desktopAppID+".png"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(icon, appIconPNG) {
		t.Error("installed icon differs from the embedded one")
	}
}
