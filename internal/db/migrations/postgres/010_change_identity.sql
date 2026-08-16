-- File identity in the journal. See the SQLite copy for the reasoning.
ALTER TABLE changes ADD COLUMN file_id TEXT NOT NULL DEFAULT '';
ALTER TABLE changes ADD COLUMN old_path TEXT NOT NULL DEFAULT '';

-- Pre-upgrade rows carry no file_id and none can be recovered. Truncating
-- turns that into a resync, which is already a supported path.
DELETE FROM changes;
