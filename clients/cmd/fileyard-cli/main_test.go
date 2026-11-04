package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/greenlogles/fileyard/clients/core"
)

func TestMergeMissingKeepsHigherPrecedenceValues(t *testing.T) {
	dst := config{ServerURL: "flag-server", Token: "env-token"}
	mergeMissing(&dst, config{ServerURL: "file-server", Token: "file-token", SpaceID: "space"})
	if dst.ServerURL != "flag-server" || dst.Token != "env-token" || dst.SpaceID != "space" {
		t.Fatalf("merged config = %+v", dst)
	}
}

func TestWriteSpaces(t *testing.T) {
	var out bytes.Buffer
	err := writeSpaces(&out, []core.Space{
		{ID: "sp1", Name: "Personal files", Role: "manager"},
		{ID: "sp2", Name: "Family", Role: "editor"},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	want := "ID   NAME            ROLE\nsp1  Personal files  manager\nsp2  Family          editor\n"
	if out.String() != want {
		t.Fatalf("output = %q, want %q", out.String(), want)
	}
}

func TestPrepareAuthDoesNotRequireSyncSettings(t *testing.T) {
	cfg := config{ServerURL: "http://example", Token: "fyd_test"}
	if err := cfg.prepareAuth(); err != nil {
		t.Fatal(err)
	}
}

func TestStateStorePersistsOnlyProgress(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mount.json")
	mount := core.Mount{Cursor: 42, Synced: true}
	store := &stateStore{path: path, mount: &mount}
	if err := store.Save(context.Background(), mount); err != nil {
		t.Fatal(err)
	}
	payload, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(payload) != `{"cursor":42,"synced":true}` {
		t.Fatalf("state = %s", payload)
	}
	loaded := core.Mount{}
	if err := (&stateStore{path: path, mount: &loaded}).Load(); err != nil {
		t.Fatal(err)
	}
	if loaded.Cursor != 42 || !loaded.Synced {
		t.Fatalf("loaded state = %+v", loaded)
	}
}

func TestPrepareRejectsRelativeStateDirectory(t *testing.T) {
	cfg := config{ServerURL: "http://example", Token: "fyd_test", SpaceID: "s", LocalPath: t.TempDir(), StateDir: "state"}
	if err := cfg.prepare(); err == nil {
		t.Fatal("relative state directory was accepted")
	}
}

func TestPrepareRejectsStateInsideSyncedFolder(t *testing.T) {
	local := t.TempDir()
	cfg := config{
		ServerURL: "http://example", Token: "fyd_test", SpaceID: "s",
		LocalPath: local, StateDir: filepath.Join(local, ".state"),
	}
	if err := cfg.prepare(); err == nil {
		t.Fatal("state directory inside the synced folder was accepted")
	}
}
