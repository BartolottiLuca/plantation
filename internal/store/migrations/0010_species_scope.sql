-- A species is identified by an id, and may belong to one household (SPEC §17).
-- Every species that exists stays in the shared catalog: household_id NULL.
-- Slugs stay, unique within a scope, so two households can each add the same plant.

ALTER TABLE species
  ADD COLUMN id uuid NOT NULL DEFAULT gen_random_uuid(),
  ADD COLUMN household_id uuid REFERENCES households(id);

ALTER TABLE plants ADD COLUMN species_id uuid;
UPDATE plants p SET species_id = s.id FROM species s WHERE s.slug = p.species_slug;
ALTER TABLE species_tasks ADD COLUMN species_id uuid;
UPDATE species_tasks t SET species_id = s.id FROM species s WHERE s.slug = t.species_slug;

-- Dropping a column drops the keys that name it.
ALTER TABLE plants DROP COLUMN species_slug;
ALTER TABLE species_tasks DROP COLUMN species_slug;
ALTER TABLE species
  DROP CONSTRAINT species_pkey,
  ADD CONSTRAINT species_pkey PRIMARY KEY (id),
  ADD CONSTRAINT species_household_id_slug_key UNIQUE NULLS NOT DISTINCT (household_id, slug);

ALTER TABLE plants
  ALTER COLUMN species_id SET NOT NULL,
  ADD CONSTRAINT plants_species_id_fkey FOREIGN KEY (species_id) REFERENCES species(id);
ALTER TABLE species_tasks
  ALTER COLUMN species_id SET NOT NULL,
  ADD CONSTRAINT species_tasks_pkey PRIMARY KEY (species_id, slug),
  ADD CONSTRAINT species_tasks_species_id_fkey FOREIGN KEY (species_id) REFERENCES species(id) ON DELETE CASCADE;
