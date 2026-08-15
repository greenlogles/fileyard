-- Initial schema.
--
-- Migrations are append-only and never edited once committed (CLAUDE.md).
--
-- The files table is an INDEX over the filesystem, not the record of truth.
-- It can be dropped and rebuilt from /data by the scanner. Everything that
-- cannot be derived from disk -- users, grants, share links, trash metadata --
-- lives in tables the scanner never touches.

CREATE TABLE users (
    id            TEXT PRIMARY KEY,
    email         TEXT NOT NULL,
    -- Lowercased email for lookup. Stored rather than computed so the UNIQUE
    -- index is usable by the query planner and collation stays explicit.
    email_lower   TEXT NOT NULL,
    display_name  TEXT NOT NULL DEFAULT '',
    password_hash TEXT NOT NULL,
    is_admin      INTEGER NOT NULL DEFAULT 0,
    disabled      INTEGER NOT NULL DEFAULT 0,
    created_at    INTEGER NOT NULL,
    updated_at    INTEGER NOT NULL
);
CREATE UNIQUE INDEX idx_users_email_lower ON users (email_lower);

-- Sessions are server-side so an admin disabling an account takes effect on the
-- next request. A stateless JWT could not be revoked.
CREATE TABLE sessions (
    id          TEXT PRIMARY KEY,   -- hash of the cookie value, never the value
    user_id     TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    csrf_token  TEXT NOT NULL,
    user_agent  TEXT NOT NULL DEFAULT '',
    ip          TEXT NOT NULL DEFAULT '',
    created_at  INTEGER NOT NULL,
    expires_at  INTEGER NOT NULL,
    last_seen_at INTEGER NOT NULL
);
CREATE INDEX idx_sessions_user ON sessions (user_id);
CREATE INDEX idx_sessions_expires ON sessions (expires_at);

CREATE TABLE invites (
    id          TEXT PRIMARY KEY,
    token_hash  TEXT NOT NULL UNIQUE,  -- never the token itself
    email       TEXT NOT NULL DEFAULT '',
    is_admin    INTEGER NOT NULL DEFAULT 0,
    created_by  TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    created_at  INTEGER NOT NULL,
    expires_at  INTEGER NOT NULL,
    accepted_at INTEGER,
    accepted_by TEXT REFERENCES users (id) ON DELETE SET NULL
);
CREATE INDEX idx_invites_expires ON invites (expires_at);

-- A space is a storage root. Personal spaces and shared folders are the same
-- thing with different membership, so there is one code path (SCOPE.md 2).
CREATE TABLE spaces (
    id          TEXT PRIMARY KEY,
    -- slug is the on-disk directory name under <data>/spaces/. Readable on
    -- purpose: the browsable-disk promise is worthless if the directories are
    -- opaque UUIDs.
    slug        TEXT NOT NULL UNIQUE,
    name        TEXT NOT NULL,
    owner_id    TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    is_personal INTEGER NOT NULL DEFAULT 0,
    created_at  INTEGER NOT NULL,
    updated_at  INTEGER NOT NULL,
    -- Set when a scan is running or last finished, for the admin panel.
    scanned_at  INTEGER
);
CREATE INDEX idx_spaces_owner ON spaces (owner_id);

-- Whole-space membership. role is one of viewer, editor, manager.
CREATE TABLE space_members (
    space_id   TEXT NOT NULL REFERENCES spaces (id) ON DELETE CASCADE,
    user_id    TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    role       TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (space_id, user_id)
);
CREATE INDEX idx_space_members_user ON space_members (user_id);

-- Sub-folder shares: a grant on a path inside a space, to one user. Stored as a
-- DB row rather than a filesystem symlink so /data stays a clean mirror.
CREATE TABLE grants (
    id         TEXT PRIMARY KEY,
    space_id   TEXT NOT NULL REFERENCES spaces (id) ON DELETE CASCADE,
    path       TEXT NOT NULL,          -- '' means the whole space
    user_id    TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    role       TEXT NOT NULL,
    created_by TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    created_at INTEGER NOT NULL,
    UNIQUE (space_id, path, user_id)
);
CREATE INDEX idx_grants_user ON grants (user_id);
CREATE INDEX idx_grants_space_path ON grants (space_id, path);

-- Public links. Identified by (space_id, path), which is the deliberate
-- tradeoff of the mirrored layout: a file moved outside the app breaks its
-- links, surfaced as a broken-link state rather than a 500 (CLAUDE.md).
CREATE TABLE public_links (
    id             TEXT PRIMARY KEY,
    token_hash     TEXT NOT NULL UNIQUE,
    space_id       TEXT NOT NULL REFERENCES spaces (id) ON DELETE CASCADE,
    path           TEXT NOT NULL,
    -- 'read' serves the file or folder; 'drop' accepts uploads and grants no
    -- listing at all.
    mode           TEXT NOT NULL DEFAULT 'read',
    password_hash  TEXT NOT NULL DEFAULT '',
    expires_at     INTEGER,
    max_downloads  INTEGER,
    download_count INTEGER NOT NULL DEFAULT 0,
    created_by     TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    created_at     INTEGER NOT NULL,
    revoked_at     INTEGER
);
CREATE INDEX idx_public_links_space_path ON public_links (space_id, path);
CREATE INDEX idx_public_links_creator ON public_links (created_by);

-- The filesystem index. Rebuildable; never the source of truth.
CREATE TABLE files (
    id         TEXT PRIMARY KEY,
    space_id   TEXT NOT NULL REFERENCES spaces (id) ON DELETE CASCADE,
    path       TEXT NOT NULL,
    parent     TEXT NOT NULL,        -- '' for entries at the space root
    name       TEXT NOT NULL,
    name_lower TEXT NOT NULL,
    ext        TEXT NOT NULL DEFAULT '',
    size       INTEGER NOT NULL DEFAULT 0,
    mtime      INTEGER NOT NULL,
    is_dir     INTEGER NOT NULL DEFAULT 0,
    -- etag is derived from size+mtime, not content: hashing every file on every
    -- scan would make a large tree unscannable. Good enough for cache
    -- validation and for a future sync client's change detection.
    etag       TEXT NOT NULL DEFAULT '',
    indexed_at INTEGER NOT NULL,
    UNIQUE (space_id, path)
);
CREATE INDEX idx_files_space_parent ON files (space_id, parent);
CREATE INDEX idx_files_space_name_lower ON files (space_id, name_lower);

-- Filename and path search (SCOPE.md: filenames only, not document contents).
-- unicode61 with remove_diacritics 2 makes "cafe" match "café", which is what
-- users expect when they cannot type the accent.
CREATE VIRTUAL TABLE files_fts USING fts5 (
    name,
    path,
    content = 'files',
    content_rowid = 'rowid',
    tokenize = "unicode61 remove_diacritics 2"
);

-- Keep the FTS index in step with the files table. External-content FTS5 tables
-- do not update themselves.
CREATE TRIGGER files_fts_insert AFTER INSERT ON files BEGIN
    INSERT INTO files_fts (rowid, name, path) VALUES (new.rowid, new.name, new.path);
END;
CREATE TRIGGER files_fts_delete AFTER DELETE ON files BEGIN
    INSERT INTO files_fts (files_fts, rowid, name, path) VALUES ('delete', old.rowid, old.name, old.path);
END;
CREATE TRIGGER files_fts_update AFTER UPDATE ON files BEGIN
    INSERT INTO files_fts (files_fts, rowid, name, path) VALUES ('delete', old.rowid, old.name, old.path);
    INSERT INTO files_fts (rowid, name, path) VALUES (new.rowid, new.name, new.path);
END;

-- Trash. The bytes move to <space>/.yf/trash/<id>/; this row remembers where
-- they came from so a restore can put them back.
CREATE TABLE trash (
    id           TEXT PRIMARY KEY,
    space_id     TEXT NOT NULL REFERENCES spaces (id) ON DELETE CASCADE,
    orig_path    TEXT NOT NULL,
    name         TEXT NOT NULL,
    size         INTEGER NOT NULL DEFAULT 0,
    is_dir       INTEGER NOT NULL DEFAULT 0,
    deleted_by   TEXT REFERENCES users (id) ON DELETE SET NULL,
    deleted_at   INTEGER NOT NULL,
    -- When the retention window expires. Precomputed so the purge job is a
    -- single indexed range scan rather than a per-row date calculation.
    purge_after  INTEGER NOT NULL
);
CREATE INDEX idx_trash_space ON trash (space_id, deleted_at);
CREATE INDEX idx_trash_purge ON trash (purge_after);

-- Resumable uploads. An upload survives a client reconnect and a server
-- restart; the staged bytes live in <space>/.yf/tmp/.
CREATE TABLE uploads (
    id          TEXT PRIMARY KEY,
    space_id    TEXT NOT NULL REFERENCES spaces (id) ON DELETE CASCADE,
    path        TEXT NOT NULL,
    size        INTEGER NOT NULL DEFAULT 0,
    received    INTEGER NOT NULL DEFAULT 0,
    temp_name   TEXT NOT NULL,
    created_by  TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    created_at  INTEGER NOT NULL,
    updated_at  INTEGER NOT NULL,
    expires_at  INTEGER NOT NULL
);
CREATE INDEX idx_uploads_expires ON uploads (expires_at);
CREATE INDEX idx_uploads_creator ON uploads (created_by);

-- Login throttling. Keyed by IP and by account so neither a password-spray
-- across accounts nor a focused attack on one account gets unlimited attempts.
CREATE TABLE login_attempts (
    key          TEXT PRIMARY KEY,
    failures     INTEGER NOT NULL DEFAULT 0,
    first_failed INTEGER NOT NULL,
    last_failed  INTEGER NOT NULL,
    locked_until INTEGER
);

CREATE TABLE audit_log (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    at         INTEGER NOT NULL,
    user_id    TEXT,
    action     TEXT NOT NULL,
    space_id   TEXT,
    path       TEXT NOT NULL DEFAULT '',
    detail     TEXT NOT NULL DEFAULT '',
    ip         TEXT NOT NULL DEFAULT ''
);
CREATE INDEX idx_audit_at ON audit_log (at);
CREATE INDEX idx_audit_user ON audit_log (user_id, at);
