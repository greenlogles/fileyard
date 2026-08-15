-- Mirrors the Postgres schema so one INSERT statement serves both backends.
--
-- SQLite keeps using FTS5 for search; this column is written but not read here.
-- Carrying it costs a little disk and removes the need for a dialect branch in
-- every insert, which is the more valuable trade.
ALTER TABLE files ADD COLUMN search_text TEXT NOT NULL DEFAULT '';
