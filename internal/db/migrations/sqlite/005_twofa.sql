-- Second authentication factor.

CREATE TABLE user_2fa (
    user_id      TEXT PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
    -- "totp" or "email".
    method       TEXT NOT NULL,
    -- AES-256-GCM ciphertext, never the raw shared secret. Verifying a TOTP
    -- code needs the original bytes, so this is the one secret that cannot be
    -- hashed; encrypting it means a leaked dump does not hand over second
    -- factors. Empty for the email method, which stores no secret.
    totp_secret  TEXT NOT NULL DEFAULT '',
    -- Highest TOTP counter already accepted. A code stays valid for its whole
    -- 30-second step, so without this the same code works twice: once for the
    -- user and once for whoever read it over their shoulder.
    last_counter BIGINT NOT NULL DEFAULT 0,
    confirmed_at BIGINT,
    created_at   BIGINT NOT NULL
);

-- Single-use codes for when the phone is lost. Hashed like any other token.
CREATE TABLE recovery_codes (
    id         TEXT PRIMARY KEY,
    user_id    TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    code_hash  TEXT NOT NULL,
    used_at    BIGINT,
    created_at BIGINT NOT NULL
);
CREATE INDEX idx_recovery_codes_user ON recovery_codes (user_id);

-- A login that has passed the password but not the second factor. Holding this
-- server-side means the half-authenticated state cannot be forged by a client,
-- and it expires on its own.
CREATE TABLE login_challenges (
    id              TEXT PRIMARY KEY,
    user_id         TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    method          TEXT NOT NULL,
    email_code_hash TEXT NOT NULL DEFAULT '',
    attempts        BIGINT NOT NULL DEFAULT 0,
    created_at      BIGINT NOT NULL,
    expires_at      BIGINT NOT NULL
);
CREATE INDEX idx_login_challenges_expires ON login_challenges (expires_at);
