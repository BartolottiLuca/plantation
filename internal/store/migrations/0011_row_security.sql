-- The second line behind the store's household argument (SPEC §17): a statement
-- that forgets its household_id condition returns too little, not somebody
-- else's rows. FORCE because the app connects as the tables' owner, who is
-- otherwise exempt. A superuser is always exempt.

CREATE FUNCTION current_household() RETURNS uuid LANGUAGE sql STABLE AS
  $$ SELECT NULLIF(current_setting('plantation.household_id', true), '')::uuid $$;

CREATE FUNCTION all_households() RETURNS boolean LANGUAGE sql STABLE AS
  $$ SELECT COALESCE(current_setting('plantation.all_households', true), '') = 'on' $$;

DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['household_settings', 'notification_targets', 'plants', 'tado_token',
    'room_climate_samples', 'notifications', 'memberships', 'invitations', 'species']
  LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY, FORCE ROW LEVEL SECURITY', t);
    EXECUTE format('CREATE POLICY household ON %I USING (all_households() OR household_id = current_household())', t);
  END LOOP;

  FOREACH t IN ARRAY ARRAY['care_tasks', 'care_events']
  LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY, FORCE ROW LEVEL SECURITY', t);
    EXECUTE format('CREATE POLICY household ON %I USING (all_households() OR EXISTS (
      SELECT 1 FROM plants p WHERE p.id = plant_id AND p.household_id = current_household()))', t);
  END LOOP;
END $$;

ALTER TABLE species_tasks ENABLE ROW LEVEL SECURITY, FORCE ROW LEVEL SECURITY;
CREATE POLICY household ON species_tasks USING (all_households() OR EXISTS (
  SELECT 1 FROM species s WHERE s.id = species_id AND s.household_id = current_household()));

-- The shared catalog can be read by any household, and changed by none.
CREATE POLICY shared_catalog ON species FOR SELECT
  USING (household_id IS NULL AND current_household() IS NOT NULL);
CREATE POLICY shared_catalog ON species_tasks FOR SELECT USING (EXISTS (
  SELECT 1 FROM species s WHERE s.id = species_id AND s.household_id IS NULL));
