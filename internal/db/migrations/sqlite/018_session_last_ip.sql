-- The address a session was last used from, as opposed to the one it was
-- created at. Backfilled from ip so existing sessions show something.
ALTER TABLE sessions ADD COLUMN last_ip TEXT NOT NULL DEFAULT '';
UPDATE sessions SET last_ip = ip;
