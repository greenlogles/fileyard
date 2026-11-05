-- Set when an admin chose the password (or created the account), so the person
-- must replace it before the session can do anything else.
ALTER TABLE users ADD COLUMN must_change_password INTEGER NOT NULL DEFAULT 0;

-- Emailed password-reset links. Only the hash is stored, like an invite.
CREATE TABLE password_resets (
    id         TEXT PRIMARY KEY,
    user_id    TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    token_hash TEXT NOT NULL UNIQUE,
    created_at BIGINT NOT NULL,
    expires_at BIGINT NOT NULL,
    used_at    BIGINT
);
CREATE INDEX idx_password_resets_user ON password_resets (user_id);

-- Access to grant once an invited person creates their account. Added when a
-- space member or folder share names an address that has no account yet.
CREATE TABLE invite_shares (
    id         TEXT PRIMARY KEY,
    invite_id  TEXT NOT NULL REFERENCES invites (id) ON DELETE CASCADE,
    space_id   TEXT NOT NULL REFERENCES spaces (id) ON DELETE CASCADE,
    -- Empty for membership of the whole space; otherwise a folder grant.
    path       TEXT NOT NULL DEFAULT '',
    role       TEXT NOT NULL,
    created_by TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE
);
CREATE INDEX idx_invite_shares_invite ON invite_shares (invite_id);
