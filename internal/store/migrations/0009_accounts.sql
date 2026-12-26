-- Who people are, which households they belong to, and which browsers are signed
-- in (SPEC §19). Everything starts empty: accounts are made by signing in.

CREATE TABLE users (
  id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  email        text NOT NULL UNIQUE CHECK (email = lower(email)),
  household_id uuid,
  created_at   timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE memberships (
  user_id      uuid NOT NULL REFERENCES users(id),
  household_id uuid NOT NULL REFERENCES households(id),
  created_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, household_id)
);
CREATE INDEX ON memberships (household_id);

-- The household in use is always one the user is a member of: losing the
-- membership clears it.
ALTER TABLE users ADD CONSTRAINT users_household_in_use_fkey
  FOREIGN KEY (id, household_id) REFERENCES memberships (user_id, household_id)
  ON DELETE SET NULL (household_id);

CREATE TABLE invitations (
  id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  household_id uuid NOT NULL REFERENCES households(id),
  email        text NOT NULL CHECK (email = lower(email)),
  invited_by   uuid NOT NULL REFERENCES users(id),
  created_at   timestamptz NOT NULL DEFAULT now(),
  expires_at   timestamptz NOT NULL,
  UNIQUE (household_id, email)
);
CREATE INDEX ON invitations (email);

-- Tokens are stored as SHA-256 only, so a stolen backup signs nobody in.
CREATE TABLE sessions (
  token_hash   bytea PRIMARY KEY,
  user_id      uuid NOT NULL REFERENCES users(id),
  created_at   timestamptz NOT NULL,
  last_seen_at timestamptz NOT NULL,
  expires_at   timestamptz NOT NULL
);
CREATE INDEX ON sessions (user_id);

CREATE TABLE sign_in_links (
  token_hash bytea PRIMARY KEY,
  email      text NOT NULL,
  expires_at timestamptz NOT NULL
);
