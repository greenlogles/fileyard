-- Spaces found on disk from FILEYARD_ATTACH rather than created by FileYard
-- (SCOPE.md 11).
--
-- origin is 'created' or 'discovered'. Existing rows were all created, which is
-- why the default matters. A created space lives at <data>/spaces/<slug>; a
-- discovered one lives at disk_path, and its slug is only its name in URLs and
-- WebDAV.
ALTER TABLE spaces ADD COLUMN origin TEXT NOT NULL DEFAULT 'created';
ALTER TABLE spaces ADD COLUMN disk_path TEXT;
-- The configuration entry the folder was found under, as written by the
-- operator, so a space whose entry was removed from the configuration can be
-- told apart from one whose folder vanished.
ALTER TABLE spaces ADD COLUMN attach_entry TEXT;
-- When the folder was first seen missing. NULL while it is present. The row is
-- deleted only after a grace period, because a reboot or a late mount would
-- otherwise cost every member, share and client mount the space had.
ALTER TABLE spaces ADD COLUMN missing_since BIGINT;

CREATE UNIQUE INDEX idx_spaces_disk_path ON spaces (disk_path) WHERE disk_path IS NOT NULL;

-- Folders found but not yet given an owner. Kept out of spaces so owner_id
-- stays NOT NULL and no access check ever meets a space nobody owns. Rebuilt by
-- every discovery pass; losing it loses nothing.
CREATE TABLE pending_spaces (
    disk_path    TEXT PRIMARY KEY,
    attach_entry TEXT NOT NULL,
    name         TEXT NOT NULL,
    first_seen   BIGINT NOT NULL
);
