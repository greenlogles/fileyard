-- MCP OAuth state is durable authority. Extracted content below it is only a
-- rebuildable index and is deliberately excluded from portable exports.

CREATE TABLE mcp_clients (
    client_id                  TEXT PRIMARY KEY,
    client_name                TEXT NOT NULL,
    redirect_uris              TEXT NOT NULL,
    token_endpoint_auth_method TEXT NOT NULL DEFAULT 'none',
    metadata_url               TEXT NOT NULL DEFAULT '',
    created_at                 INTEGER NOT NULL
);

CREATE TABLE mcp_connections (
    id           TEXT PRIMARY KEY,
    user_id      TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    client_id    TEXT NOT NULL REFERENCES mcp_clients (client_id) ON DELETE CASCADE,
    name         TEXT NOT NULL,
    oauth_scope  TEXT NOT NULL,
    created_at   INTEGER NOT NULL,
    last_used_at INTEGER,
    revoked_at   INTEGER
);
CREATE INDEX idx_mcp_connections_user ON mcp_connections (user_id, created_at);

CREATE TABLE mcp_connection_grants (
    connection_id TEXT NOT NULL REFERENCES mcp_connections (id) ON DELETE CASCADE,
    space_id      TEXT NOT NULL REFERENCES spaces (id) ON DELETE CASCADE,
    path          TEXT NOT NULL DEFAULT '',
    access        TEXT NOT NULL,
    PRIMARY KEY (connection_id, space_id, path)
);
CREATE INDEX idx_mcp_grants_space ON mcp_connection_grants (space_id);

CREATE TABLE mcp_auth_codes (
    code_hash      TEXT PRIMARY KEY,
    connection_id  TEXT NOT NULL REFERENCES mcp_connections (id) ON DELETE CASCADE,
    redirect_uri   TEXT NOT NULL,
    code_challenge TEXT NOT NULL,
    scope          TEXT NOT NULL,
    resource       TEXT NOT NULL,
    created_at     INTEGER NOT NULL,
    expires_at     INTEGER NOT NULL
);
CREATE INDEX idx_mcp_codes_expires ON mcp_auth_codes (expires_at);

CREATE TABLE mcp_tokens (
    id            TEXT PRIMARY KEY,
    token_hash    TEXT NOT NULL UNIQUE,
    connection_id TEXT NOT NULL REFERENCES mcp_connections (id) ON DELETE CASCADE,
    kind          TEXT NOT NULL,
    family_id     TEXT NOT NULL,
    scope         TEXT NOT NULL,
    resource      TEXT NOT NULL,
    created_at    INTEGER NOT NULL,
    expires_at    INTEGER NOT NULL,
    last_used_at  INTEGER,
    revoked_at    INTEGER,
    replaced_by   TEXT
);
CREATE INDEX idx_mcp_tokens_connection ON mcp_tokens (connection_id);
CREATE INDEX idx_mcp_tokens_family ON mcp_tokens (family_id);
CREATE INDEX idx_mcp_tokens_expires ON mcp_tokens (expires_at);

ALTER TABLE files ADD COLUMN first_indexed_at INTEGER NOT NULL DEFAULT 0;
UPDATE files SET first_indexed_at = indexed_at WHERE first_indexed_at = 0;

CREATE TABLE file_analysis (
    file_id             TEXT PRIMARY KEY REFERENCES files (id) ON DELETE CASCADE,
    etag                TEXT NOT NULL,
    analysis_key        TEXT NOT NULL,
    mime_type           TEXT NOT NULL DEFAULT '',
    width               INTEGER,
    height              INTEGER,
    duration_ms         INTEGER,
    video_codec         TEXT NOT NULL DEFAULT '',
    audio_codec         TEXT NOT NULL DEFAULT '',
    captured_at         INTEGER,
    document_created_at INTEGER,
    text                TEXT NOT NULL DEFAULT '',
    text_truncated      INTEGER NOT NULL DEFAULT 0,
    analyzed_at         INTEGER NOT NULL,
    error               TEXT NOT NULL DEFAULT ''
);
CREATE INDEX idx_file_analysis_etag ON file_analysis (file_id, etag);

CREATE TABLE file_archive_entries (
    file_id      TEXT NOT NULL REFERENCES files (id) ON DELETE CASCADE,
    etag         TEXT NOT NULL,
    entry_path   TEXT NOT NULL,
    size         INTEGER NOT NULL DEFAULT 0,
    is_dir       INTEGER NOT NULL DEFAULT 0,
    modified_at  INTEGER,
    PRIMARY KEY (file_id, etag, entry_path)
);

CREATE VIRTUAL TABLE file_content_fts USING fts5 (
    file_id UNINDEXED,
    text,
    tokenize = "unicode61 remove_diacritics 2"
);
CREATE TRIGGER file_content_fts_insert AFTER INSERT ON file_analysis BEGIN
    INSERT INTO file_content_fts (rowid, file_id, text) VALUES (new.rowid, new.file_id, new.text);
END;
CREATE TRIGGER file_content_fts_delete AFTER DELETE ON file_analysis BEGIN
    DELETE FROM file_content_fts WHERE rowid = old.rowid;
END;
CREATE TRIGGER file_content_fts_update AFTER UPDATE ON file_analysis BEGIN
    DELETE FROM file_content_fts WHERE rowid = old.rowid;
    INSERT INTO file_content_fts (rowid, file_id, text) VALUES (new.rowid, new.file_id, new.text);
END;
