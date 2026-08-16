-- Content hashes, computed lazily and cached. See the SQLite copy for why the
-- etag is not enough and why this is never computed on the scanning path.
ALTER TABLE files ADD COLUMN content_hash TEXT NOT NULL DEFAULT '';
ALTER TABLE files ADD COLUMN hash_etag TEXT NOT NULL DEFAULT '';
