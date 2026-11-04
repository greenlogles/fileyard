package main

import (
	"log/slog"
	"os"
	"strings"
	"testing"
)

func TestNewLoggerAlwaysWritesDebugActivitiesToFile(t *testing.T) {
	dir := t.TempDir()
	log, level := newLogger(dir, "info")
	if level.Level() != slog.LevelInfo {
		t.Fatalf("console level = %v, want info", level.Level())
	}

	log.Debug("hydration activity", "path", "photos/a.jpg")
	data, err := os.ReadFile(logPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	if !strings.Contains(got, "hydration activity") || !strings.Contains(got, "photos/a.jpg") {
		t.Fatalf("debug activity missing from log: %q", got)
	}
}
