-- External identities from an OpenID Connect provider.
--
-- Keyed by (issuer, subject) rather than email: the subject is the provider's
-- stable identifier for a person, while an email address can be reassigned. A
-- row here is what makes a returning SSO user the same account as last time.
CREATE TABLE oidc_identities (
    issuer     TEXT NOT NULL,
    subject    TEXT NOT NULL,
    user_id    TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    email      TEXT NOT NULL DEFAULT '',
    created_at BIGINT NOT NULL,
    last_login BIGINT NOT NULL DEFAULT 0,
    PRIMARY KEY (issuer, subject)
);
CREATE INDEX idx_oidc_identities_user ON oidc_identities (user_id);
