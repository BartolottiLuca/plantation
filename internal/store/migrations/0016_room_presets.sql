-- A room nobody measures: a person says what it is like, and that stands for
-- every day (SPEC §20). Existing rooms are measured, and stay as they are.

ALTER TABLE rooms
  DROP CONSTRAINT rooms_source_check,
  ADD CONSTRAINT rooms_source_check CHECK (source IN ('preset','tado','posted')),
  ADD COLUMN preset_temp_c       double precision CHECK (preset_temp_c BETWEEN 0 AND 45),
  ADD COLUMN preset_humidity_pct double precision CHECK (preset_humidity_pct BETWEEN 10 AND 95),
  ADD CONSTRAINT rooms_preset_temp_check CHECK ((source = 'preset') = (preset_temp_c IS NOT NULL)),
  ADD CONSTRAINT rooms_preset_humidity_check CHECK ((source = 'preset') = (preset_humidity_pct IS NOT NULL));
