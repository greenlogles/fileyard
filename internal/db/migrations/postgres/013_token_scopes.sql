ALTER TABLE app_tokens ADD COLUMN scopes TEXT NOT NULL DEFAULT 'legacy:full';
