-- When this session last proved its credentials: at sign-in, or by
-- re-entering them. The admin section asks again once this is old.
ALTER TABLE sessions ADD COLUMN reauth_at BIGINT NOT NULL DEFAULT 0;
UPDATE sessions SET reauth_at = created_at;
