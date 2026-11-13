-- Browsers that have completed a sign-in for an account. A failed password
-- from one of them counts against that device alone, not the account, so
-- someone who knows only an email address can lock out new browsers but not
-- the person's own. Only the hash is stored; the token is not a credential and
-- grants nothing but a separate attempt budget.
CREATE TABLE trusted_devices (
    id           TEXT PRIMARY KEY,
    user_id      TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    token_hash   TEXT NOT NULL UNIQUE,
    created_at   BIGINT NOT NULL,
    last_used_at BIGINT NOT NULL,
    expires_at   BIGINT NOT NULL
);
CREATE INDEX idx_trusted_devices_user ON trusted_devices (user_id);

-- Rate budgets for requests that are not login attempts (password-reset email
-- per account and per address). Separate from login_attempts because its
-- janitor forgets rows after an hour, and a daily cap must outlive that.
CREATE TABLE request_budgets (
    key          TEXT PRIMARY KEY,
    count        INTEGER NOT NULL,
    window_start BIGINT NOT NULL,
    last_at      BIGINT NOT NULL
);
