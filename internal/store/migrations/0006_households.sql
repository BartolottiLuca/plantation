-- Every row that belongs to someone now names its household (SPEC §17).
-- Tables reached through a plant get no column: they belong to whichever
-- household owns the plant, so the irreplaceable care history is not rewritten.

CREATE TABLE households (
  id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  name       text NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now()
);

-- domain.DefaultHouseholdID.
INSERT INTO households (id, name) VALUES ('00000000-0000-0000-0000-000000000001', 'Home');

ALTER TABLE plants ADD COLUMN household_id uuid;
UPDATE plants SET household_id = '00000000-0000-0000-0000-000000000001';
ALTER TABLE plants
  ALTER COLUMN household_id SET NOT NULL,
  ADD CONSTRAINT plants_household_id_fkey FOREIGN KEY (household_id) REFERENCES households(id);
CREATE INDEX ON plants (household_id);

ALTER TABLE notifications ADD COLUMN household_id uuid;
UPDATE notifications SET household_id = '00000000-0000-0000-0000-000000000001';
ALTER TABLE notifications
  ALTER COLUMN household_id SET NOT NULL,
  ADD CONSTRAINT notifications_household_id_fkey FOREIGN KEY (household_id) REFERENCES households(id),
  DROP CONSTRAINT notifications_dedupe_key_key,
  ADD CONSTRAINT notifications_household_id_dedupe_key_key UNIQUE (household_id, dedupe_key);

ALTER TABLE room_climate_samples ADD COLUMN household_id uuid;
UPDATE room_climate_samples SET household_id = '00000000-0000-0000-0000-000000000001';
ALTER TABLE room_climate_samples
  ALTER COLUMN household_id SET NOT NULL,
  ADD CONSTRAINT room_climate_samples_household_id_fkey FOREIGN KEY (household_id) REFERENCES households(id),
  DROP CONSTRAINT room_climate_samples_pkey,
  ADD CONSTRAINT room_climate_samples_pkey PRIMARY KEY (household_id, tado_room_id, observed_at);

-- The id = 1 singleton, seeded by 0001 and linked on a live database, becomes
-- the default household's row with every token column as it was.
ALTER TABLE tado_token ADD COLUMN household_id uuid;
UPDATE tado_token SET household_id = '00000000-0000-0000-0000-000000000001' WHERE id = 1;
ALTER TABLE tado_token
  DROP CONSTRAINT tado_token_pkey,
  DROP CONSTRAINT tado_token_id_check,
  DROP COLUMN id,
  ADD CONSTRAINT tado_token_pkey PRIMARY KEY (household_id),
  ADD CONSTRAINT tado_token_household_id_fkey FOREIGN KEY (household_id) REFERENCES households(id);
