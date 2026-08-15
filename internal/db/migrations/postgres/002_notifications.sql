-- See the SQLite copy for why actor_name and space_name are denormalized.

CREATE TABLE notifications (
    id         TEXT PRIMARY KEY,
    user_id    TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    kind       TEXT NOT NULL,
    actor_id   TEXT REFERENCES users (id) ON DELETE SET NULL,
    actor_name TEXT NOT NULL DEFAULT '',
    space_id   TEXT REFERENCES spaces (id) ON DELETE CASCADE,
    space_name TEXT NOT NULL DEFAULT '',
    path       TEXT NOT NULL DEFAULT '',
    detail     TEXT NOT NULL DEFAULT '',
    read_at    BIGINT,
    created_at BIGINT NOT NULL
);
CREATE INDEX idx_notifications_user ON notifications (user_id, created_at DESC);
CREATE INDEX idx_notifications_unread ON notifications (user_id, read_at);
