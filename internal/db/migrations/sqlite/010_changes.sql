-- An ordered log of what changed, so a client can ask "what is new since I last
-- looked?" instead of walking the whole tree.
--
-- Written from the index layer rather than from each handler. Every route that
-- alters files -- web write, resumable upload, move, trash, restore, WebDAV,
-- and the scanner reconciling a change made over rsync or SMB -- ends at the
-- same two functions there, so hooking those catches all of them, including
-- the out-of-band ones no handler ever sees.
--
-- seq is global rather than per space: one monotonic counter is what SQLite and
-- Postgres both give cheaply, and a client filters by space anyway.
CREATE TABLE changes (
    seq      INTEGER PRIMARY KEY AUTOINCREMENT,
    space_id TEXT NOT NULL REFERENCES spaces (id) ON DELETE CASCADE,
    path     TEXT NOT NULL,
    -- create, update, or delete. A move is a delete plus a create until file
    -- identity survives renames; see SCOPE.md.
    kind     TEXT NOT NULL,
    is_dir   INTEGER NOT NULL DEFAULT 0,
    size     BIGINT NOT NULL DEFAULT 0,
    mtime    BIGINT NOT NULL DEFAULT 0,
    etag     TEXT NOT NULL DEFAULT '',
    at       BIGINT NOT NULL
);

-- Every read is "the next N changes for one space after seq".
CREATE INDEX idx_changes_space_seq ON changes (space_id, seq);
