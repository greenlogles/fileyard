-- See the SQLite copy for why tokens are hashed and verified without a KDF.

CREATE TABLE app_tokens (
    id           TEXT PRIMARY KEY,
    user_id      TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    name         TEXT NOT NULL,
    token_hash   TEXT NOT NULL UNIQUE,
    created_at   BIGINT NOT NULL,
    last_used_at BIGINT,
    expires_at   BIGINT
);
CREATE INDEX idx_app_tokens_user ON app_tokens (user_id, created_at DESC);
