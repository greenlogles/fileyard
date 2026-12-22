-- Days without receiving anything before the admins are told, 0 for never. A
-- server that has died cannot report its own failing backup.
ALTER TABLE backup_slots ADD COLUMN warn_days INTEGER NOT NULL DEFAULT 7;
ALTER TABLE backup_slots ADD COLUMN warned_at BIGINT;
