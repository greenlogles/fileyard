-- In-app notifications.
--
-- The actor's name and the space's name are denormalized into the row on
-- purpose. A notification is a record of something that happened at a moment in
-- time: if the person who shared a folder is later deleted, or the space is
-- renamed, "Alice shared Taxes with you" must still read correctly rather than
-- turning into a dangling join or an empty string.

CREATE TABLE notifications (
    id         TEXT PRIMARY KEY,
    user_id    TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,

    -- One of: share_grant, share_space, drop_upload, invite_accepted.
    kind       TEXT NOT NULL,

    -- Who caused it. NULL once that account is deleted; actor_name survives.
    actor_id   TEXT REFERENCES users (id) ON DELETE SET NULL,
    actor_name TEXT NOT NULL DEFAULT '',

    space_id   TEXT REFERENCES spaces (id) ON DELETE CASCADE,
    space_name TEXT NOT NULL DEFAULT '',
    path       TEXT NOT NULL DEFAULT '',

    -- Free-text tail, e.g. the role granted or the uploaded filename.
    detail     TEXT NOT NULL DEFAULT '',

    read_at    INTEGER,
    created_at INTEGER NOT NULL
);

-- The list view: newest first for one user.
CREATE INDEX idx_notifications_user ON notifications (user_id, created_at DESC);
-- The unread badge, polled far more often than the list is opened.
CREATE INDEX idx_notifications_unread ON notifications (user_id, read_at);
