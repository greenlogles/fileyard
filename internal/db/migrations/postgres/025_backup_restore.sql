-- Where a restore put its files, for telling the person who asked.
ALTER TABLE backup_runs ADD COLUMN detail TEXT NOT NULL DEFAULT '';
