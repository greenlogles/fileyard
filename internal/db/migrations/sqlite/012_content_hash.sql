-- Content hashes, computed lazily and cached.
--
-- The etag is size+mtime. That is the right validator for an HTTP cache and for
-- "did this change?", and it is deliberately cheap -- hashing every file on
-- every scan would make a large tree unscannable, which is why the etag is what
-- it is (001_init.sql).
--
-- It is not enough for a sync client's *upload* decision. A client holding a
-- local file has to answer "are these the same bytes?", and size+mtime cannot:
-- the same content copied between machines has a different mtime, and a file
-- restored from a backup has a different mtime again. Answering that with the
-- etag means uploading files that are already there.
--
-- So: a real hash, but never on the scanning path. It is filled in when the
-- bytes are already passing through (an interactive write hashes for free with
-- a TeeReader) and otherwise on request, and cached here.
ALTER TABLE files ADD COLUMN content_hash TEXT NOT NULL DEFAULT '';

-- The etag the hash was computed against. A cached hash is only trustworthy
-- while the file it was taken from is unchanged; when this no longer matches
-- `etag`, the hash is stale and must be recomputed rather than served. Storing
-- the etag rather than a boolean means an out-of-band write invalidates the
-- hash automatically, with nothing to remember to clear.
ALTER TABLE files ADD COLUMN hash_etag TEXT NOT NULL DEFAULT '';
