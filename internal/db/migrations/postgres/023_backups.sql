-- Backups to a restic repository. A profile is one repository with one key; a
-- space may be in several profiles, and a space marked never-back-up is in
-- none and is skipped by "all spaces" and by the default for new spaces.
CREATE TABLE backup_profiles (
    id            TEXT PRIMARY KEY,
    name          TEXT NOT NULL,
    -- 's3' or 'rest'. There is no local-path kind on purpose: a form taking a
    -- host path would let an admin write wherever the container can.
    kind          TEXT NOT NULL,
    endpoint      TEXT NOT NULL,
    region        TEXT NOT NULL DEFAULT '',
    bucket        TEXT NOT NULL DEFAULT '',
    prefix        TEXT NOT NULL DEFAULT '',
    path_style    INTEGER NOT NULL DEFAULT 0,
    username      TEXT NOT NULL DEFAULT '',
    -- Both encrypted with the box that protects TOTP secrets.
    secret_enc    TEXT NOT NULL DEFAULT '',
    key_enc       TEXT NOT NULL,
    -- 0 until the admin has proved they saved the key. Nothing runs before.
    confirmed     INTEGER NOT NULL DEFAULT 0,
    enabled       INTEGER NOT NULL DEFAULT 1,
    include_new   INTEGER NOT NULL DEFAULT 0,
    include_server INTEGER NOT NULL DEFAULT 1,
    every_hours   INTEGER NOT NULL DEFAULT 24,
    at_minute     INTEGER NOT NULL DEFAULT 120,
    purge         INTEGER NOT NULL DEFAULT 1,
    keep_daily    INTEGER NOT NULL DEFAULT 7,
    keep_weekly   INTEGER NOT NULL DEFAULT 4,
    keep_monthly  INTEGER NOT NULL DEFAULT 12,
    check_percent INTEGER NOT NULL DEFAULT 2,
    limit_kib     INTEGER NOT NULL DEFAULT 0,
    created_at    BIGINT NOT NULL,
    last_start_at BIGINT,
    last_ok_at    BIGINT,
    last_status   TEXT NOT NULL DEFAULT '',
    last_error    TEXT NOT NULL DEFAULT '',
    last_purge_at BIGINT,
    last_check_at BIGINT,
    last_alert_at BIGINT,
    -- What the repository held after the last run.
    remote_bytes  BIGINT NOT NULL DEFAULT 0,
    raw_bytes     BIGINT NOT NULL DEFAULT 0,
    snapshots     BIGINT NOT NULL DEFAULT 0
);

CREATE TABLE space_backups (
    space_id    TEXT NOT NULL REFERENCES spaces (id) ON DELETE CASCADE,
    profile_id  TEXT NOT NULL REFERENCES backup_profiles (id) ON DELETE CASCADE,
    created_at  BIGINT NOT NULL,
    last_ok_at  BIGINT,
    last_status TEXT NOT NULL DEFAULT '',
    last_error  TEXT NOT NULL DEFAULT '',
    -- File count of the last complete snapshot, to notice a space shrinking.
    last_files  BIGINT NOT NULL DEFAULT 0,
    -- Why old snapshots of this space are not being purged, or ''.
    hold        TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (space_id, profile_id)
);
CREATE INDEX idx_space_backups_profile ON space_backups (profile_id);

CREATE TABLE backup_excluded (
    space_id   TEXT PRIMARY KEY REFERENCES spaces (id) ON DELETE CASCADE,
    created_at BIGINT NOT NULL
);

CREATE TABLE backup_runs (
    id          TEXT PRIMARY KEY,
    profile_id  TEXT NOT NULL REFERENCES backup_profiles (id) ON DELETE CASCADE,
    -- backup, purge or check.
    kind        TEXT NOT NULL,
    -- Not a foreign key: history outlives a deleted space.
    space_id    TEXT NOT NULL DEFAULT '',
    space_name  TEXT NOT NULL DEFAULT '',
    -- running, ok, partial, failed or skipped.
    status      TEXT NOT NULL,
    started_at  BIGINT NOT NULL,
    finished_at BIGINT,
    files       BIGINT NOT NULL DEFAULT 0,
    changed     BIGINT NOT NULL DEFAULT 0,
    added_bytes BIGINT NOT NULL DEFAULT 0,
    problems    BIGINT NOT NULL DEFAULT 0,
    snapshot_id TEXT NOT NULL DEFAULT '',
    error       TEXT NOT NULL DEFAULT ''
);
CREATE INDEX idx_backup_runs_profile ON backup_runs (profile_id, started_at);
