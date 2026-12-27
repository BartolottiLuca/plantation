-- An id the client chooses, so that an event sent twice is logged once (SPEC §21).
-- Unique within its plant: a wider key would tell one household about another's.
-- Events that exist get a random one, and no other value of theirs changes.

ALTER TABLE care_events ADD COLUMN uid uuid NOT NULL DEFAULT gen_random_uuid();
ALTER TABLE care_events ADD CONSTRAINT care_events_plant_id_uid_key UNIQUE (plant_id, uid);
