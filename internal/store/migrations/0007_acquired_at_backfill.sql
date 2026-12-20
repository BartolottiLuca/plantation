-- A plant with no logged care is scheduled from acquired_at (SPEC §7.2, §7.7),
-- which nothing set before this. created_at is the day it was added.
UPDATE plants SET acquired_at = created_at WHERE acquired_at IS NULL;
