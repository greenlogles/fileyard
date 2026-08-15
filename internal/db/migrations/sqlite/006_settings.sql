-- Runtime settings, editable from the admin panel.
--
-- Only settings an operator did NOT pin via flag or environment variable are
-- read from here. An explicit --rescan-interval or DORMER_RESCAN_INTERVAL still
-- wins, so a value set in a compose file or systemd unit cannot be silently
-- overridden from the web UI and then reappear on the next restart.
CREATE TABLE settings (
    key        TEXT PRIMARY KEY,
    value      TEXT NOT NULL,
    updated_at BIGINT NOT NULL,
    updated_by TEXT REFERENCES users (id) ON DELETE SET NULL
);
