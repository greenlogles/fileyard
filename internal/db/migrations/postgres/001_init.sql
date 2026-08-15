-- Postgres schema. Mirrors the SQLite schema in shape and column names so the
-- Go code is identical for both; only the dialect differs.
--
-- Two deliberate choices that keep the divergence small:
--   * Timestamps are BIGINT milliseconds, not TIMESTAMPTZ. Ordering, range
--     scans, and Go scanning then behave the same on both backends.
--   * Booleans are SMALLINT 0/1, not BOOLEAN, so the same `scan(&intVar)` works
--     everywhere and no query needs a dialect branch.

CREATE TABLE users (
    id            TEXT PRIMARY KEY,
    email         TEXT NOT NULL,
    email_lower   TEXT NOT NULL,
    display_name  TEXT NOT NULL DEFAULT '',
    password_hash TEXT NOT NULL,
    is_admin      SMALLINT NOT NULL DEFAULT 0,
    disabled      SMALLINT NOT NULL DEFAULT 0,
    created_at    BIGINT NOT NULL,
    updated_at    BIGINT NOT NULL
);
CREATE UNIQUE INDEX idx_users_email_lower ON users (email_lower);

CREATE TABLE sessions (
    id           TEXT PRIMARY KEY,
    user_id      TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    csrf_token   TEXT NOT NULL,
    user_agent   TEXT NOT NULL DEFAULT '',
    ip           TEXT NOT NULL DEFAULT '',
    created_at   BIGINT NOT NULL,
    expires_at   BIGINT NOT NULL,
    last_seen_at BIGINT NOT NULL
);
CREATE INDEX idx_sessions_user ON sessions (user_id);
CREATE INDEX idx_sessions_expires ON sessions (expires_at);

CREATE TABLE invites (
    id          TEXT PRIMARY KEY,
    token_hash  TEXT NOT NULL UNIQUE,
    email       TEXT NOT NULL DEFAULT '',
    is_admin    SMALLINT NOT NULL DEFAULT 0,
    created_by  TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    created_at  BIGINT NOT NULL,
    expires_at  BIGINT NOT NULL,
    accepted_at BIGINT,
    accepted_by TEXT REFERENCES users (id) ON DELETE SET NULL
);
CREATE INDEX idx_invites_expires ON invites (expires_at);

CREATE TABLE spaces (
    id          TEXT PRIMARY KEY,
    slug        TEXT NOT NULL UNIQUE,
    name        TEXT NOT NULL,
    owner_id    TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    is_personal SMALLINT NOT NULL DEFAULT 0,
    created_at  BIGINT NOT NULL,
    updated_at  BIGINT NOT NULL,
    scanned_at  BIGINT
);
CREATE INDEX idx_spaces_owner ON spaces (owner_id);

CREATE TABLE space_members (
    space_id   TEXT NOT NULL REFERENCES spaces (id) ON DELETE CASCADE,
    user_id    TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    role       TEXT NOT NULL,
    created_at BIGINT NOT NULL,
    PRIMARY KEY (space_id, user_id)
);
CREATE INDEX idx_space_members_user ON space_members (user_id);

CREATE TABLE grants (
    id         TEXT PRIMARY KEY,
    space_id   TEXT NOT NULL REFERENCES spaces (id) ON DELETE CASCADE,
    path       TEXT NOT NULL,
    user_id    TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    role       TEXT NOT NULL,
    created_by TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    created_at BIGINT NOT NULL,
    UNIQUE (space_id, path, user_id)
);
CREATE INDEX idx_grants_user ON grants (user_id);
CREATE INDEX idx_grants_space_path ON grants (space_id, path);

CREATE TABLE public_links (
    id             TEXT PRIMARY KEY,
    token_hash     TEXT NOT NULL UNIQUE,
    space_id       TEXT NOT NULL REFERENCES spaces (id) ON DELETE CASCADE,
    path           TEXT NOT NULL,
    mode           TEXT NOT NULL DEFAULT 'read',
    password_hash  TEXT NOT NULL DEFAULT '',
    expires_at     BIGINT,
    max_downloads  BIGINT,
    download_count BIGINT NOT NULL DEFAULT 0,
    created_by     TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    created_at     BIGINT NOT NULL,
    revoked_at     BIGINT
);
CREATE INDEX idx_public_links_space_path ON public_links (space_id, path);
CREATE INDEX idx_public_links_creator ON public_links (created_by);

CREATE TABLE files (
    id         TEXT PRIMARY KEY,
    space_id   TEXT NOT NULL REFERENCES spaces (id) ON DELETE CASCADE,
    path       TEXT NOT NULL,
    parent     TEXT NOT NULL,
    name       TEXT NOT NULL,
    name_lower TEXT NOT NULL,
    ext        TEXT NOT NULL DEFAULT '',
    size       BIGINT NOT NULL DEFAULT 0,
    mtime      BIGINT NOT NULL,
    is_dir     SMALLINT NOT NULL DEFAULT 0,
    etag       TEXT NOT NULL DEFAULT '',
    indexed_at BIGINT NOT NULL,
    -- Accent-folded, lowercased "name path", written by the application rather
    -- than a trigger. Folding in Go means no unaccent extension is required,
    -- which matters because CREATE EXTENSION needs privileges a managed or
    -- locked-down Postgres may not grant.
    search_text TEXT NOT NULL DEFAULT '',
    UNIQUE (space_id, path)
);
CREATE INDEX idx_files_space_parent ON files (space_id, parent);
CREATE INDEX idx_files_space_name_lower ON files (space_id, name_lower);

-- pg_trgm ships with the standard contrib set and is present in the official
-- images. A GIN trigram index is what makes an unanchored ILIKE fast enough to
-- stand in for FTS5 on the filename search this app actually does.
CREATE EXTENSION IF NOT EXISTS pg_trgm;
CREATE INDEX idx_files_search_trgm ON files USING gin (search_text gin_trgm_ops);

CREATE TABLE trash (
    id          TEXT PRIMARY KEY,
    space_id    TEXT NOT NULL REFERENCES spaces (id) ON DELETE CASCADE,
    orig_path   TEXT NOT NULL,
    name        TEXT NOT NULL,
    size        BIGINT NOT NULL DEFAULT 0,
    is_dir      SMALLINT NOT NULL DEFAULT 0,
    deleted_by  TEXT REFERENCES users (id) ON DELETE SET NULL,
    deleted_at  BIGINT NOT NULL,
    purge_after BIGINT NOT NULL
);
CREATE INDEX idx_trash_space ON trash (space_id, deleted_at);
CREATE INDEX idx_trash_purge ON trash (purge_after);

CREATE TABLE uploads (
    id         TEXT PRIMARY KEY,
    space_id   TEXT NOT NULL REFERENCES spaces (id) ON DELETE CASCADE,
    path       TEXT NOT NULL,
    size       BIGINT NOT NULL DEFAULT 0,
    received   BIGINT NOT NULL DEFAULT 0,
    temp_name  TEXT NOT NULL,
    created_by TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    created_at BIGINT NOT NULL,
    updated_at BIGINT NOT NULL,
    expires_at BIGINT NOT NULL
);
CREATE INDEX idx_uploads_expires ON uploads (expires_at);
CREATE INDEX idx_uploads_creator ON uploads (created_by);

CREATE TABLE login_attempts (
    key          TEXT PRIMARY KEY,
    failures     BIGINT NOT NULL DEFAULT 0,
    first_failed BIGINT NOT NULL,
    last_failed  BIGINT NOT NULL,
    locked_until BIGINT
);

CREATE TABLE audit_log (
    id       BIGSERIAL PRIMARY KEY,
    at       BIGINT NOT NULL,
    user_id  TEXT,
    action   TEXT NOT NULL,
    space_id TEXT,
    path     TEXT NOT NULL DEFAULT '',
    detail   TEXT NOT NULL DEFAULT '',
    ip       TEXT NOT NULL DEFAULT ''
);
CREATE INDEX idx_audit_at ON audit_log (at);
CREATE INDEX idx_audit_user ON audit_log (user_id, at);
