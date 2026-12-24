-- Passkeys: public keys that sign someone in without a password. Nothing here
-- is secret; the private half never leaves the person's device.
CREATE TABLE passkeys (
    id            TEXT PRIMARY KEY,
    user_id       TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    -- base64url, as chosen by the device.
    credential_id TEXT NOT NULL UNIQUE,
    -- base64 of a DER SubjectPublicKeyInfo.
    public_key    TEXT NOT NULL,
    -- The host name it was made for. Browsers will not use it on another, so
    -- one made before the server moved can be shown as unusable.
    rp_id         TEXT NOT NULL,
    name          TEXT NOT NULL,
    sign_count    BIGINT NOT NULL DEFAULT 0,
    created_at    BIGINT NOT NULL,
    last_used_at  BIGINT NOT NULL DEFAULT 0
);
CREATE INDEX idx_passkeys_user ON passkeys (user_id);

-- Set when someone answers "not now" to the offer made after signing in, so it
-- is made once and not at every sign-in.
ALTER TABLE users ADD COLUMN passkey_offer_declined INTEGER NOT NULL DEFAULT 0;
