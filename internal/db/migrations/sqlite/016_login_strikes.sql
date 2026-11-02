-- How many times a key has exhausted its budget and been locked. An IP that
-- keeps coming back is locked for longer each time; a lock expiring no longer
-- erases that history. Only ip: keys escalate -- an account key stays at a flat
-- lockout, or anyone could keep its owner out for a day by failing to sign in.
ALTER TABLE login_attempts ADD COLUMN strikes INTEGER NOT NULL DEFAULT 0;
