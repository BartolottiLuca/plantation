-- What drafting costs and whose allowance it uses (SPEC §16). A row is written
-- before the model is called, with the most the draft can cost, and settled when
-- it ends.

CREATE TABLE species_drafts (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  household_id  uuid NOT NULL REFERENCES households(id),
  started_at    timestamptz NOT NULL,
  counted       boolean NOT NULL,
  outcome       text CHECK (outcome IN ('drafted','failed')),
  model         text NOT NULL,
  input_tokens  bigint NOT NULL DEFAULT 0,
  output_tokens bigint NOT NULL DEFAULT 0,
  cost_micros   bigint NOT NULL
);
CREATE INDEX ON species_drafts (household_id, started_at);
CREATE INDEX ON species_drafts (started_at);
ALTER TABLE species_drafts ENABLE ROW LEVEL SECURITY, FORCE ROW LEVEL SECURITY;
CREATE POLICY household ON species_drafts USING (all_households() OR household_id = current_household());
