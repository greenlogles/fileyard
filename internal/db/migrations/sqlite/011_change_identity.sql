-- File identity in the journal.
--
-- `files.id` was already stable for a file's lifetime, but nothing carried it
-- to a client: a change row named a path, and a rename therefore arrived as a
-- delete plus a create. A client answering that honestly re-downloads the whole
-- file, which on a large one over a phone connection is the difference between
-- a sync client that is usable and one that is not.
--
-- file_id lets a client recognise the two halves as one object. old_path
-- carries where a rename came from, so the client can move its local copy
-- rather than fetch the bytes again.
ALTER TABLE changes ADD COLUMN file_id TEXT NOT NULL DEFAULT '';

-- Empty for every kind except rename. Not null, so a client never has to
-- distinguish "absent" from "empty" -- both mean "this was not a rename".
ALTER TABLE changes ADD COLUMN old_path TEXT NOT NULL DEFAULT '';

-- Rows written before this migration have no file_id, and there is no way to
-- recover one: the delete rows among them name files whose `files` row is
-- already gone. A client holding a cursor from before the upgrade would read
-- them as changes to an object with an empty identity. Rather than invent IDs,
-- the journal is truncated -- a client whose cursor falls off the end is told
-- to resync, which is a path that already exists and is already tested.
DELETE FROM changes;
