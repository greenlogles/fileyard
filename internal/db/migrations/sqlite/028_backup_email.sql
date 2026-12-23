-- Whether administrators also get an email when a scheduled backup fails. On for
-- existing profiles, whose failures were already emailed.
ALTER TABLE backup_profiles ADD COLUMN email_alerts INTEGER NOT NULL DEFAULT 1;
