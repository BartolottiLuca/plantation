-- What a household decides for itself (SPEC §18). Both tables start empty: the
-- values are in the environment, which SQL cannot see, so
-- HouseholdRepo.ImportSettings fills them at boot.

CREATE TABLE household_settings (
  household_id uuid PRIMARY KEY REFERENCES households(id),
  timezone     text NOT NULL,
  digest_hour  int NOT NULL DEFAULT 9 CHECK (digest_hour BETWEEN 0 AND 23),
  latitude     double precision CHECK (latitude BETWEEN -90 AND 90),
  longitude    double precision CHECK (longitude BETWEEN -180 AND 180),
  updated_at   timestamptz NOT NULL DEFAULT now(),
  CHECK ((latitude IS NULL) = (longitude IS NULL))
);

CREATE TABLE notification_targets (
  household_id        uuid PRIMARY KEY REFERENCES households(id),
  discord_webhook_url text NOT NULL,
  updated_at          timestamptz NOT NULL DEFAULT now()
);
