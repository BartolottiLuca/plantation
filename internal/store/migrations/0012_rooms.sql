-- A household has its own rooms, and Tado is one place a room's climate can come
-- from (SPEC §20). Every Tado room id in use becomes a room. The name Tado shows
-- was never stored, so each is named after its id until somebody renames it.

CREATE TABLE rooms (
  id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  household_id uuid NOT NULL REFERENCES households(id),
  name         text NOT NULL,
  source       text NOT NULL CHECK (source IN ('tado','posted')),
  tado_room_id text,
  created_at   timestamptz NOT NULL DEFAULT now(),
  CHECK ((source = 'tado') = (tado_room_id IS NOT NULL)),
  UNIQUE (household_id, id),
  UNIQUE (household_id, name),
  UNIQUE (household_id, tado_room_id)
);
ALTER TABLE rooms ENABLE ROW LEVEL SECURITY, FORCE ROW LEVEL SECURITY;
CREATE POLICY household ON rooms USING (all_households() OR household_id = current_household());

INSERT INTO rooms (household_id, name, source, tado_room_id)
SELECT household_id, 'Tado room ' || tado_room_id, 'tado', tado_room_id
FROM (
  SELECT household_id, tado_room_id FROM plants WHERE tado_room_id <> ''
  UNION
  SELECT household_id, tado_room_id FROM room_climate_samples
) used;

ALTER TABLE plants ADD COLUMN room_id uuid;
UPDATE plants p SET room_id = r.id FROM rooms r
  WHERE r.household_id = p.household_id AND r.tado_room_id = p.tado_room_id;
-- ON DELETE names the column: household_id must stay when the room goes.
ALTER TABLE plants
  DROP COLUMN tado_room_id,
  ADD CONSTRAINT plants_room_fkey FOREIGN KEY (household_id, room_id)
    REFERENCES rooms (household_id, id) ON DELETE SET NULL (room_id);

ALTER TABLE room_climate_samples ADD COLUMN room_id uuid;
UPDATE room_climate_samples s SET room_id = r.id FROM rooms r
  WHERE r.household_id = s.household_id AND r.tado_room_id = s.tado_room_id;
-- Dropping a column drops the key that names it.
ALTER TABLE room_climate_samples DROP COLUMN tado_room_id;
ALTER TABLE room_climate_samples
  ADD PRIMARY KEY (room_id, observed_at),
  ADD CONSTRAINT room_climate_samples_room_fkey FOREIGN KEY (household_id, room_id)
    REFERENCES rooms (household_id, id) ON DELETE CASCADE;
