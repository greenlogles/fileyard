-- Set on an account created through an open (address-less) invite while email
-- is configured: the address was typed by whoever held the link and nothing
-- has proved they own it. Such an account cannot sign in, has no personal
-- space, and collects no pending shares until the emailed link is followed.
-- Unconfirmed accounts are purged once their link expires, and any trusted
-- creation path for the same address (admin, addressed invite, SSO) replaces
-- one immediately.
ALTER TABLE users ADD COLUMN email_verify_pending INTEGER NOT NULL DEFAULT 0;

-- Emailed confirmation links. Only the hash is stored, like a reset link.
-- invite_id carries the accepted invite forward so its shares can be applied
-- once the address is proved.
CREATE TABLE email_verifications (
    id         TEXT PRIMARY KEY,
    user_id    TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    invite_id  TEXT REFERENCES invites (id) ON DELETE SET NULL,
    token_hash TEXT NOT NULL UNIQUE,
    created_at BIGINT NOT NULL,
    expires_at BIGINT NOT NULL
);
CREATE INDEX idx_email_verifications_user ON email_verifications (user_id);
