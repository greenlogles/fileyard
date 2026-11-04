// Command fileyard-cli runs the bidirectional sync client without a tray or web UI.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/greenlogles/fileyard/clients/core"
	"github.com/greenlogles/fileyard/clients/vfs/diskfs"
)

var (
	version = "dev"
	commit  = "unknown"
)

type config struct {
	ServerURL    string        `json:"serverUrl"`
	Token        string        `json:"token"`
	SpaceID      string        `json:"spaceId"`
	RemotePath   string        `json:"remotePath,omitempty"`
	LocalPath    string        `json:"localPath"`
	StateDir     string        `json:"stateDir,omitempty"`
	PollInterval time.Duration `json:"-"`
	Poll         string        `json:"pollInterval,omitempty"`
}

func main() {
	if err := run(os.Args[1:], os.LookupEnv, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "fileyard-cli: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string, getenv func(string) (string, bool), stdout, stderr io.Writer) error {
	command := "sync"
	if len(args) > 0 && args[0] == "spaces" {
		command, args = "spaces", args[1:]
	}
	fs := flag.NewFlagSet("fileyard-cli", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var cfg config
	configPath := fs.String("config", env(getenv, "FILEYARD_CONFIG"), "optional JSON configuration file")
	fs.StringVar(&cfg.ServerURL, "server", env(getenv, "FILEYARD_SERVER"), "server URL (FILEYARD_SERVER)")
	fs.StringVar(&cfg.Token, "token", env(getenv, "FILEYARD_TOKEN"), "app token (FILEYARD_TOKEN)")
	fs.StringVar(&cfg.SpaceID, "space", env(getenv, "FILEYARD_SPACE"), "space ID (FILEYARD_SPACE)")
	fs.StringVar(&cfg.RemotePath, "remote-path", env(getenv, "FILEYARD_REMOTE_PATH"), "folder within the space (FILEYARD_REMOTE_PATH)")
	fs.StringVar(&cfg.LocalPath, "local-path", env(getenv, "FILEYARD_LOCAL_PATH"), "local folder (FILEYARD_LOCAL_PATH)")
	fs.StringVar(&cfg.StateDir, "state-dir", env(getenv, "FILEYARD_STATE_DIR"), "cursor and tracking directory (FILEYARD_STATE_DIR)")
	pollText := fs.String("poll-interval", env(getenv, "FILEYARD_POLL_INTERVAL"), "idle polling interval, such as 30s")
	once := fs.Bool("once", false, "stop after the first successful sync cycle")
	jsonOutput := fs.Bool("json", false, "with spaces, write JSON instead of a table")
	showVersion := fs.Bool("version", false, "print the version and exit")
	if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
		return nil
	} else if err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	if *showVersion {
		fmt.Fprintf(stdout, "fileyard-cli %s (%s)\n", version, commit)
		return nil
	}

	// A config file supplies only values not explicitly supplied by an
	// environment variable or flag. That makes deployment overrides predictable.
	if *configPath != "" {
		fileCfg, err := loadConfig(*configPath)
		if err != nil {
			return err
		}
		mergeMissing(&cfg, fileCfg)
	}
	if err := cfg.prepareAuth(); err != nil {
		return err
	}
	client, err := core.New(cfg.ServerURL, cfg.Token, core.WithDevice(hostname()))
	if err != nil {
		return err
	}
	if command == "spaces" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		spaces, err := client.Spaces(ctx)
		if err != nil {
			return fmt.Errorf("list spaces: %w", err)
		}
		return writeSpaces(stdout, spaces, *jsonOutput)
	}
	if *pollText == "" {
		*pollText = cfg.Poll
	}
	if *pollText == "" {
		*pollText = "30s"
	}
	poll, err := time.ParseDuration(*pollText)
	if err != nil || poll <= 0 {
		return fmt.Errorf("poll interval %q must be a positive duration", *pollText)
	}
	cfg.PollInterval = poll
	if err := cfg.prepare(); err != nil {
		return err
	}

	log := slog.New(slog.NewTextHandler(stderr, nil))
	mount := core.Mount{ID: "console", SpaceID: cfg.SpaceID, Prefix: cfg.RemotePath, LocalPath: cfg.LocalPath, Mode: core.ModeSync}
	store := &stateStore{path: filepath.Join(cfg.StateDir, "mount.json"), mount: &mount}
	if err := store.Load(); err != nil {
		return err
	}
	volume, err := diskfs.New(cfg.LocalPath, filepath.Join(cfg.StateDir, "files.json"), core.NewFetcher(client, mount), log)
	if err != nil {
		return err
	}
	engine, err := core.NewEngine(client, mount, volume, store, log)
	if err != nil {
		return err
	}
	engine.PollInterval = poll

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *once {
		engine.OnCycle = func(err error) {
			if err == nil {
				stop()
			}
		}
	}
	if err := volume.Start(ctx); err != nil {
		return err
	}
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := volume.Stop(stopCtx); err != nil {
			log.Error("could not save file tracking state", "error", err)
		}
	}()
	log.Info("syncing", "server", cfg.ServerURL, "space", cfg.SpaceID, "remote", cfg.RemotePath, "local", cfg.LocalPath)
	err = engine.Run(ctx)
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

func env(getenv func(string) (string, bool), key string) string {
	v, _ := getenv(key)
	return v
}

func loadConfig(path string) (config, error) {
	var cfg config
	payload, err := os.ReadFile(path)
	if err != nil {
		return cfg, fmt.Errorf("read config: %w", err)
	}
	dec := json.NewDecoder(strings.NewReader(string(payload)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return cfg, fmt.Errorf("decode config: %w", err)
	}
	return cfg, nil
}

func mergeMissing(dst *config, src config) {
	if dst.ServerURL == "" {
		dst.ServerURL = src.ServerURL
	}
	if dst.Token == "" {
		dst.Token = src.Token
	}
	if dst.SpaceID == "" {
		dst.SpaceID = src.SpaceID
	}
	if dst.RemotePath == "" {
		dst.RemotePath = src.RemotePath
	}
	if dst.LocalPath == "" {
		dst.LocalPath = src.LocalPath
	}
	if dst.StateDir == "" {
		dst.StateDir = src.StateDir
	}
	if dst.Poll == "" {
		dst.Poll = src.Poll
	}
}

func (c *config) prepareAuth() error {
	c.ServerURL = strings.TrimSpace(c.ServerURL)
	c.Token = strings.TrimSpace(c.Token)
	if c.ServerURL == "" || c.Token == "" {
		return errors.New("server and token are required (use flags, environment variables, or --config)")
	}
	return nil
}

func (c *config) prepare() error {
	if err := c.prepareAuth(); err != nil {
		return err
	}
	c.SpaceID = strings.TrimSpace(c.SpaceID)
	c.RemotePath = strings.Trim(strings.ReplaceAll(strings.TrimSpace(c.RemotePath), "\\", "/"), "/")
	if c.SpaceID == "" || strings.TrimSpace(c.LocalPath) == "" {
		return errors.New("space and local-path are required (use flags, environment variables, or --config)")
	}
	abs, err := filepath.Abs(c.LocalPath)
	if err != nil {
		return fmt.Errorf("local path: %w", err)
	}
	c.LocalPath = filepath.Clean(abs)
	if err := os.MkdirAll(c.LocalPath, 0o700); err != nil {
		return fmt.Errorf("create local folder: %w", err)
	}
	if c.StateDir == "" {
		base, err := os.UserConfigDir()
		if err != nil {
			return fmt.Errorf("find config directory: %w", err)
		}
		c.StateDir = filepath.Join(base, "FileYard", "cli", safeName(c.SpaceID+"-"+c.RemotePath+"-"+c.LocalPath))
	} else if !filepath.IsAbs(c.StateDir) {
		return errors.New("state-dir must be an absolute path")
	}
	c.StateDir = filepath.Clean(c.StateDir)
	rel, err := filepath.Rel(c.LocalPath, c.StateDir)
	if err == nil && (rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))) {
		return errors.New("state-dir must be outside local-path; sync metadata must never be uploaded")
	}
	if err := os.MkdirAll(c.StateDir, 0o700); err != nil {
		return fmt.Errorf("create state directory: %w", err)
	}
	return nil
}

func writeSpaces(w io.Writer, spaces []core.Space, asJSON bool) error {
	if asJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(spaces)
	}
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	if _, err := fmt.Fprintln(tw, "ID\tNAME\tROLE"); err != nil {
		return err
	}
	for _, space := range spaces {
		if _, err := fmt.Fprintf(tw, "%s\t%s\t%s\n", space.ID, space.Name, space.Role); err != nil {
			return err
		}
	}
	return tw.Flush()
}

func safeName(s string) string {
	// Stable and collision-resistant enough for local state, without exposing a
	// full local pathname in a directory name.
	var h uint64 = 14695981039346656037
	for i := 0; i < len(s); i++ {
		h = (h ^ uint64(s[i])) * 1099511628211
	}
	return fmt.Sprintf("%x", h)
}

func hostname() string {
	h, err := os.Hostname()
	if err != nil {
		return "console"
	}
	return h
}

type stateStore struct {
	path  string
	mount *core.Mount
}

func (s *stateStore) Load() error {
	payload, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read sync state: %w", err)
	}
	var saved struct {
		Cursor int64 `json:"cursor"`
		Synced bool  `json:"synced"`
	}
	if err := json.Unmarshal(payload, &saved); err != nil {
		return fmt.Errorf("decode sync state: %w", err)
	}
	s.mount.Cursor, s.mount.Synced = saved.Cursor, saved.Synced
	return nil
}

func (s *stateStore) Save(_ context.Context, mount core.Mount) error {
	payload, err := json.Marshal(struct {
		Cursor int64 `json:"cursor"`
		Synced bool  `json:"synced"`
	}{mount.Cursor, mount.Synced})
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, payload, 0o600); err != nil {
		return fmt.Errorf("write sync state: %w", err)
	}
	if err := os.Rename(tmp, s.path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("publish sync state: %w", err)
	}
	return nil
}
