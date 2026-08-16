-- Where a space's bytes actually live.
--
-- Per space rather than per server on purpose: the mirrored-tree guarantee --
-- /data stays readable with ls, rsync and restic -- does not survive an object
-- store, so making it a global switch would cost every space that guarantee to
-- give it up for one. A local space keeps it whatever else the install does.
--
-- backend is 'local' or 's3'. Existing rows are local, which is why the default
-- matters: this migration must not change where any current space reads from.
ALTER TABLE spaces ADD COLUMN backend TEXT NOT NULL DEFAULT 'local';

-- All NULL for a local space. Endpoint is empty for real AWS, where the region
-- determines the host.
ALTER TABLE spaces ADD COLUMN s3_endpoint TEXT;
ALTER TABLE spaces ADD COLUMN s3_region TEXT;
ALTER TABLE spaces ADD COLUMN s3_bucket TEXT;
ALTER TABLE spaces ADD COLUMN s3_prefix TEXT;
ALTER TABLE spaces ADD COLUMN s3_access_key TEXT;

-- Encrypted at rest with the same box that protects TOTP secrets, never stored
-- in plain text. It is a credential to someone else's storage, and a database
-- backup is a much easier thing to mislay than the server itself.
ALTER TABLE spaces ADD COLUMN s3_secret_key TEXT;

-- MinIO, Garage and Ceph need path-style addressing unless the operator has
-- wildcard DNS, which a homelab almost never does.
ALTER TABLE spaces ADD COLUMN s3_path_style INTEGER NOT NULL DEFAULT 1;
