-- Room this server gives to someone else's backup. The bytes are a restic
-- repository under <data>/received/<id>; everything about its contents is read
-- from there, so nothing is mirrored here that could disagree with the disk.
CREATE TABLE backup_slots (
    id          TEXT PRIMARY KEY,
    name        TEXT NOT NULL,
    secret_hash TEXT NOT NULL,
    limit_bytes BIGINT NOT NULL,
    -- Days a deleted file is kept before its space is freed.
    hold_days   INTEGER NOT NULL DEFAULT 30,
    enabled     INTEGER NOT NULL DEFAULT 1,
    created_at  BIGINT NOT NULL
);
