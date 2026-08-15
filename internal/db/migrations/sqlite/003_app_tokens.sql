-- App tokens: per-device credentials for WebDAV and other non-browser clients.
--
-- A WebDAV client stores whatever password it is given, often in a plaintext
-- config or a keychain the user does not control, and sends it on every request
-- -- over plain HTTP on a LAN more often than not. Handing it an app token
-- instead means the account password is never exposed, and a lost laptop is one
-- revocation rather than a password change that signs out every device.
--
-- The token is stored hashed, exactly like a session cookie. Verification is a
-- single indexed lookup with no KDF, which is what makes it affordable on the
-- many small requests a WebDAV client issues.

CREATE TABLE app_tokens (
    id           TEXT PRIMARY KEY,
    user_id      TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    -- What the user called it: "MacBook Finder", "phone".
    name         TEXT NOT NULL,
    token_hash   TEXT NOT NULL UNIQUE,
    created_at   INTEGER NOT NULL,
    -- Throttled to at most once a minute, so a busy client does not serialize
    -- the whole server behind SQLite's single writer.
    last_used_at INTEGER,
    -- NULL means it does not expire.
    expires_at   INTEGER
);

CREATE INDEX idx_app_tokens_user ON app_tokens (user_id, created_at DESC);
