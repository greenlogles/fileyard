-- Storage usage sums the size of every file an owner has. Without the size in
-- an index that reads every row of the table, which on a large library on
-- spinning disks took 10 to 19 seconds per request.
CREATE INDEX idx_files_usage ON files (space_id, size) WHERE is_dir = 0;
CREATE INDEX idx_file_versions_usage ON file_versions (space_id, size);
