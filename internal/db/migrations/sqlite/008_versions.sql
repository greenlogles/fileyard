-- Previous copies of a file, kept when it is overwritten through the app.
--
-- The bytes live under <space>/.yf/versions/<path>/<timestamp>; this table is
-- the index over them, exactly as with files themselves. rel_path is stored
-- rather than derived so a version stays findable if the naming scheme changes.
CREATE TABLE file_versions (
    id         TEXT PRIMARY KEY,
    space_id   TEXT NOT NULL REFERENCES spaces (id) ON DELETE CASCADE,
    path       TEXT NOT NULL,
    rel_path   TEXT NOT NULL,
    size       BIGINT NOT NULL,
    hash       TEXT NOT NULL DEFAULT '',
    method     TEXT NOT NULL DEFAULT 'copy',
    created_at BIGINT NOT NULL,
    created_by TEXT REFERENCES users (id) ON DELETE SET NULL
);

-- Pruning walks (space, path, newest first), and the file history view reads
-- the same order, so one index serves both.
CREATE INDEX idx_file_versions_path ON file_versions (space_id, path, created_at DESC);

-- NULL means "inherit the server default", which is why this is not a plain
-- boolean with a default value: an admin changing the default must move every
-- space that never expressed a preference, and only NULL can record that.
ALTER TABLE spaces ADD COLUMN versioning INTEGER;
