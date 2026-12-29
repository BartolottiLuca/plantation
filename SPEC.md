# Sillgrove — specification

The behavioural contract for the app. Every task card in [tasks/](tasks/) assumes this
document and nothing else. If something here is ambiguous, fix this file first, then the
code.

Companion documents: [ROADMAP.md](ROADMAP.md) (where the product is going, and the cards
from C20 on), [PLAN.md](PLAN.md) (how C01–C19 were assembled), [AGENTS.md](AGENTS.md)
(working conventions), [README.md](README.md) (how to run it).

## 1. Purpose

Sillgrove tracks a household's plants, indoor and outdoor, and says what needs watering,
pruning, fertilizing or repotting today. Reminders go to Discord. Outdoor watering is
driven by real weather, so the app can say "wait, it rains Thursday". Indoor watering is
driven by room temperature and humidity, from a Tado X thermostat or from readings a script
posts.

It is becoming a hosted service: many households on one deployment, each seeing only its
own plants, with a web client and an Android app over a JSON API. ROADMAP.md orders that
work into phases. **A phase is contract only once this document describes it.** Today
that is phase 1, households (§17), phase 2, household settings (§18), phase 3, accounts
(§19), and phase 4, rooms (§20) and the API (§21): data is scoped to a household, each
household has its own settings and rooms, a person signs in to reach the households they
belong to, and everything the pages do can be done over JSON. Sign-in is a switch the operator turns on.
While it is off, every request acts as the default household, and something else has to
stand in front of the app (§14).

### Name

The product is **Sillgrove**: the name in every page title, heading and notification,
and in the documents that describe it as it is — this one, ROADMAP.md, README.md and
`deploy/README.md`. Code identifiers keep the old name until the repository is
restructured for the client split (ROADMAP phase 6): the Go module path,
`cmd/plantation`, the `PLANTATION_` environment prefix, the image, the chart and the
namespace. Documents that record past work keep the name they were written under.

### Non-goals

- More than one replica.
- Plant photos.
- AI anywhere but species drafting (§16). No care advice on demand, no diagnosis, no
  model in the digest.
- Interactive Discord buttons (plain incoming webhooks cannot carry components; acting on
  a reminder means following a link back to the UI).

### Not yet

Planned in ROADMAP.md and absent from this contract until their phase is carded. A card
builds one of these only when the card names it.

- Sign-up open to anyone (phase 8). The switch exists (§12) and is off by default.
- Deleting an account or a household, and exporting its data (phase 8).
- Roles within a household: its members are equals (§19).
- The clients built on the API (phases 6 and 7). Until then the web UI in §11 is the only
  client and must work at phone width.
- Signing in without a browser (phase 7). The API takes the session cookie that §19's pages
  set, and has no endpoint that starts a session.

## 2. Module, layout, package ownership

Module path: `github.com/OWNER/plantation`. `OWNER` is substituted once, in C01, with
`go mod edit -module`; every card after that uses whatever is in `go.mod`.

```
cmd/plantation/main.go        wiring, subcommands, graceful shutdown
internal/config               env → typed Config, validated at boot
internal/domain               Household, User, Room, Plant, Species, CareEvent, TaskKind, Location, Date
internal/care                 the scheduling engine — pure, stdlib only
internal/catalog              what a valid species is: ranges, task vocabulary, physics check
internal/store                pgxpool, embedded migrations, repositories
internal/weather              WeatherProvider + openmeteo client + cache repo
internal/climate              IndoorClimateProvider + tado auth and rooms
internal/notify               Notifier + discord client + outbox
internal/species              Drafter + OpenAI client: drafts a species record (§16)
internal/identity             sign-in: Google, emailed links, sessions, who may sign in (§19)
internal/limit                an in-memory rate limit per key
internal/web                  pages and the JSON API (§21), templates, embedded static assets
internal/scheduler            the single ticker loop
deploy/chart                  Helm chart
deploy/argocd                 ArgoCD Application
```

Ownership rule: a type is declared in exactly one package and imported everywhere else.
`internal/domain` owns the shared nouns. `internal/care` owns everything about deciding
when a task is due.

### Import rules (enforced by review, and by a test in C03)

- **`internal/care` may import only the Go standard library and `internal/domain`.**
  No `store`, no `web`, no `pgx`, no HTTP, no `time.Now`, no globals. Everything it
  needs arrives as arguments. Domain is the exception because the shared nouns live
  there; importing it does not give the engine a clock or a database.
- `internal/domain` may import only the standard library and `github.com/google/uuid`.
- `internal/store` must not import `web`, `scheduler`, or any provider package.
- `internal/catalog` may import only `internal/care`, `internal/domain` and the standard
  library. `internal/species` may import those plus `internal/catalog`; it must not import
  `store` or `web`.
- Providers (`weather`, `climate`, `notify`) must not import each other.
- `internal/identity` must not import `web` or any provider, and knows nothing of cookies or
  pages. `internal/limit` imports only the standard library.
- Only `cmd/plantation` may construct concrete implementations. Everything else takes
  interfaces.

## 3. Domain types

Declared in `internal/domain`. Field sets are the contract; add fields only by amending
this section.

```go
type Location string        // "indoor" | "outdoor"
type SubstrateKind string   // "peat" | "cactus" | "coir"

// TaskKind is the curated care vocabulary. Closed on purpose: the digest groups
// by it and the history is queried by it, so a typo must not become a new kind
// of care. Widening it is an amendment to this section.
//
//   water · prune · pinch · deadhead · fertilize · top_dress
//   repot · divide · harvest · mulch · stake · inspect
//
// `inspect` is log-only: it can be recorded and appears in the care history, but
// no species task drives it. There is no defensible interval for "have a look".
type TaskKind string

// WaterSlug ("water") is reserved and never appears in Species.Tasks.
const WaterSlug = "water"

// Date is a civil date with no location. All scheduling comparisons use it.
type Date struct {
    Year  int
    Month time.Month
    Day   int
}

func TodayIn(now time.Time, loc *time.Location) Date
func (d Date) AddDays(n int) Date
func (d Date) Sub(o Date) int      // whole days, d - o
func (d Date) Before(o Date) bool
func (d Date) String() string      // "2026-09-11"

// HouseholdID is its own type so a plant id cannot be passed where a household
// is meant: scope (§17) is checked by the compiler at every call site.
type HouseholdID uuid.UUID

func (h HouseholdID) String() string

// DefaultHouseholdID is the household migration 0006 creates and gives every
// existing row to. While sign-in is off, every request acts as it (§17).
var DefaultHouseholdID = HouseholdID(uuid.MustParse("00000000-0000-0000-0000-000000000001"))

type Household struct {
    ID        HouseholdID
    Name      string
    CreatedAt time.Time
    Settings  HouseholdSettings
}

// HouseholdSettings is what a household decides for itself (§18). The Discord
// webhook is not here: it is a secret, and this struct travels everywhere.
type HouseholdSettings struct {
    Zone        *time.Location   // never nil; Zone.String() is the stored IANA name
    DigestHour  int              // 0–23, in Zone
    Coordinates *Coordinates     // nil: no location, so no weather
    UpdatedAt   time.Time
}

// Coordinates are where a household's outdoor plants stand, to 3 decimals
// (about 110 m). Never logged (§13).
type Coordinates struct {
    Lat, Lon float64
}

func (c Coordinates) Key() string  // "%.3f,%.3f", the key of weather_daily (§5)

// UserID is its own type for the same reason HouseholdID is.
type UserID uuid.UUID

func (u UserID) String() string

// User is an email address somebody has proved is theirs (§19). The address is
// personal data and is never logged (§13).
type User struct {
    ID        UserID
    Email     string        // lower case
    CreatedAt time.Time
}

type Species struct {
    ID               uuid.UUID       // identity: what a plant references, and what a URL names
    HouseholdID      *HouseholdID    // nil: in the shared catalog; else private to that household
    Slug             string          // e.g. "monstera-deliciosa"; unique within its scope (§17)
    CommonName       string
    ScientificName   string
    Description      string          // a paragraph on the plant
    Kc               float64         // crop coefficient
    Substrate        SubstrateKind   // determines ThetaAW
    MAD              float64         // management allowed depletion, 0..1
    BaseIntervalDays int             // fallback when there is no environment data
    MinIntervalDays  int
    MaxIntervalDays  int
    DormantMonths    []time.Month    // the rest period as it shows indoors; §7.2
    DormancyFactor   float64         // applied during DormantMonths, default 1.0
    MinTempC         float64         // below this it needs protection
    FrostTender      bool
    Tasks            []SpeciesTask   // every fixed-interval task, in display order
    CareAdvice       string
    Retired          bool
    Origin           SpeciesOrigin   // "ai" | "manual": who wrote these numbers
    AIModel          string          // set only when Origin is "ai"
    AIDraftedAt      *time.Time      // set only when Origin is "ai"
}

// SpeciesTask is one declared unit of care. A species may hold several of the
// same Kind — lavender wants a hard prune in spring and a light trim after
// flowering — which is why tasks are keyed by Slug rather than by Kind.
//
// Slug is a permanent identity within the species: renaming it orphans every care
// event referencing it. Unique per species,
// not globally, so two species may both have `feed`.
//
// A species describes the species, never one plant: where a plant lives is
// Plant.Location, and one species serves a plant indoors and another outdoors.
// Everything that depends on placement — dormancy (§7.2), which tasks apply
// (§7.7), frost alerts (§9) — is resolved against the plant's location.
type SpeciesTask struct {
    Slug         string
    Kind         TaskKind
    Label        string              // what the UI and the digest call it
    IntervalDays int
    ActiveMonths []time.Month        // empty means all year
    OnlyIn       Location            // "" = wherever the plant is; else indoor or outdoor only
}

// RoomSource says where a room's readings come from (§20).
type RoomSource string      // "preset" | "tado" | "posted"

// Preset is what a person says a room is like, when nothing measures it.
type Preset struct{ TempC, HumidityPct float64 }

// Room is a place in a household whose temperature and humidity are known.
type Room struct {
    ID         uuid.UUID
    Name       string            // unique within the household
    Source     RoomSource
    TadoRoomID string            // Tado's own id for it; set only when Source is "tado"
    Preset     *Preset           // set only when Source is "preset"
    CreatedAt  time.Time
}

type Plant struct {
    ID              uuid.UUID
    Name            string
    SpeciesID       uuid.UUID
    Location        Location
    Place           string           // "living room windowsill", "front bed"
    RoomID          *uuid.UUID       // one of the household's rooms (§20); nil: climate unknown
    InGround        bool             // outdoor only; pot_diameter_cm is NULL
    PotDiameterCM   int              // centimeters, as measured; 0 when InGround
    FExposure       float64          // 1.0 sheltered, 1.3 full sun / windy
    FRain           float64          // 0.0 indoor or under eaves, 0.6 partly, 0.9 open
    AcquiredAt      *time.Time       // when it was added; the anchor for care never logged
    Active          bool
    Notes           string
    Overrides       Overrides        // all nullable; COALESCE over the species value
}

type CareEvent struct {
    ID       int64
    UID      uuid.UUID               // what the API calls it; chosen by the client that logged it (§21)
    PlantID  uuid.UUID
    Kind     TaskKind
    TaskSlug *string                 // nil on rows logged before tasks had identity
    DoneAt   time.Time
    Note     string
    Source   string                  // "web" | "cli" | "api"
    VoidedAt *time.Time              // append-only log; undo voids, never deletes
}
```

`Overrides` holds `*float64` / `*int` mirrors of the species tunables (`Kc`, `MAD`,
`BaseIntervalDays`, `Min/MaxIntervalDays`, `Substrate`):

```go
type Overrides struct {
    Kc               *float64
    MAD              *float64
    Substrate        *SubstrateKind
    BaseIntervalDays *int
    MinIntervalDays  *int
    MaxIntervalDays  *int
}
```

The effective value is always `COALESCE(plant override, species value)` — resolved in
one helper, `care.Effective(p domain.Plant, s domain.Species) Params`, so an edit to a
species can never silently clobber hand-tuning. It lives in `care` (not `domain`) because it
returns `care.Params`; putting it in `domain` would cycle the two packages.

## 4. Interfaces

```go
// internal/weather
type WeatherProvider interface {
    // Daily returns ascending days covering past `pastDays` and the forecast horizon.
    // A day is a civil day where the coordinates are (§10.1).
    Daily(ctx context.Context, at domain.Coordinates, pastDays int) ([]DailyWeather, error)
}

// internal/climate
type IndoorClimateProvider interface {
    // Rooms returns one current reading per room of the household's linked home,
    // or an empty slice when unavailable.
    Rooms(ctx context.Context, hh domain.HouseholdID) ([]RoomClimate, error)
    // Status reports the household's link state for the diagnostics page; never
    // returns an error.
    Status(ctx context.Context, hh domain.HouseholdID) LinkStatus
}

// internal/notify
type Notifier interface {
    // SendOnce is idempotent on (hh, dedupeKey): a key that household already
    // claimed is a no-op. So is a household with no notification target, and
    // that records nothing (§8).
    SendOnce(ctx context.Context, hh domain.HouseholdID, dedupeKey, kind string, msg Message) error
}

// internal/care (and used by scheduler)
type Clock interface {
    Now() time.Time
}
```

Value types returned by those interfaces:

```go
// internal/weather
type DailyWeather struct {
    Date       domain.Date
    Kind       string // "observed" | "forecast"
    ET0MM      *float64
    PrecipMM   *float64
    PrecipProb *float64
    TMinC      *float64
    TMaxC      *float64
    FetchedAt  time.Time
}

// internal/climate
type RoomClimate struct {
    RoomID      string    // the provider's id, not a domain.Room's
    Name        string
    TempC       float64
    HumidityPct float64
    ObservedAt  time.Time
}

type LinkStatus struct {
    State             string // "unlinked" | "linked" | "needs_reauth"
    HomeID            string
    AccessExpiresAt   time.Time
    RefreshObtainedAt time.Time
}

// internal/notify
type Message struct {
    Title       string
    Description string
    URL         string
}
```

Measurement fields on `DailyWeather` are pointers because Open-Meteo returns null at
the horizon edges; a missing value must never become a zero the model would treat as
real data.

Every interface ships a `Noop` implementation in the same package, used by tests and by
`cmd` when a feature is disabled by config. `var _ WeatherProvider = (*NoopWeather)(nil)`
assertions live next to each.

## 5. Database

PostgreSQL 15 or newer, provisioned by CloudNativePG. Migrations are embedded SQL under
`internal/store/migrations/`, applied at startup inside `pg_advisory_lock`. Boot tolerates
an absent database: retry connecting with backoff rather than exiting, because ArgoCD
brings the Deployment up independently of the CNPG cluster being ready.

```sql
CREATE TABLE households (
  id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  name       text NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE household_settings (
  household_id uuid PRIMARY KEY REFERENCES households(id),
  timezone     text NOT NULL,          -- IANA name
  digest_hour  int NOT NULL DEFAULT 9 CHECK (digest_hour BETWEEN 0 AND 23),
  latitude     double precision CHECK (latitude BETWEEN -90 AND 90),
  longitude    double precision CHECK (longitude BETWEEN -180 AND 180),
  updated_at   timestamptz NOT NULL DEFAULT now(),
  CHECK ((latitude IS NULL) = (longitude IS NULL))
);

CREATE TABLE notification_targets (
  household_id        uuid PRIMARY KEY REFERENCES households(id),
  discord_webhook_url text NOT NULL,   -- a secret, like a Tado token
  updated_at          timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE species (
  id                  uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  household_id        uuid REFERENCES households(id),   -- NULL: the shared catalog
  slug                text NOT NULL,
  common_name         text NOT NULL,
  scientific_name     text NOT NULL DEFAULT '',
  description         text NOT NULL DEFAULT '',
  kc                  double precision NOT NULL,
  substrate           text NOT NULL CHECK (substrate IN ('peat','cactus','coir')),
  mad                 double precision NOT NULL,
  base_interval_days  int NOT NULL,
  min_interval_days   int NOT NULL,
  max_interval_days   int NOT NULL,
  dormant_months      int[] NOT NULL DEFAULT '{}',
  dormancy_factor     double precision NOT NULL DEFAULT 1.0,
  min_temp_c          double precision NOT NULL,
  frost_tender        boolean NOT NULL DEFAULT false,
  care_advice         text NOT NULL DEFAULT '',
  retired             boolean NOT NULL DEFAULT false,
  origin              text NOT NULL DEFAULT 'manual' CHECK (origin IN ('ai','manual','seed')),
  ai_model            text,
  ai_drafted_at       timestamptz,
  updated_at          timestamptz NOT NULL DEFAULT now(),
  UNIQUE NULLS NOT DISTINCT (household_id, slug)
);

CREATE TABLE species_tasks (
  species_id    uuid NOT NULL REFERENCES species(id) ON DELETE CASCADE,
  slug          text NOT NULL,
  kind          text NOT NULL,
  label         text NOT NULL,
  interval_days int  NOT NULL,
  active_months int[] NOT NULL DEFAULT '{}',
  sort_order    int  NOT NULL DEFAULT 0,
  only_in       text CHECK (only_in IN ('indoor','outdoor')),  -- NULL: applies anywhere
  PRIMARY KEY (species_id, slug)
);

CREATE TABLE species_drafts (           -- one row per call for a draft (§16)
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  household_id  uuid NOT NULL REFERENCES households(id),
  started_at    timestamptz NOT NULL,
  counted       boolean NOT NULL,        -- against the household's allowance; the operator's are not
  outcome       text CHECK (outcome IN ('drafted','failed')),   -- NULL while it runs
  model         text NOT NULL,
  input_tokens  bigint NOT NULL DEFAULT 0,
  output_tokens bigint NOT NULL DEFAULT 0,
  cost_micros   bigint NOT NULL          -- millionths of a dollar; the most it can be until it ends
);

CREATE TABLE rooms (
  id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  household_id uuid NOT NULL REFERENCES households(id),
  name         text NOT NULL,
  source       text NOT NULL CHECK (source IN ('preset','tado','posted')),
  tado_room_id text,                   -- unique within one Tado home, not across homes
  preset_temp_c       double precision CHECK (preset_temp_c BETWEEN 0 AND 45),
  preset_humidity_pct double precision CHECK (preset_humidity_pct BETWEEN 10 AND 95),
  created_at   timestamptz NOT NULL DEFAULT now(),
  CHECK ((source = 'tado') = (tado_room_id IS NOT NULL)),
  CHECK ((source = 'preset') = (preset_temp_c IS NOT NULL)),
  CHECK ((source = 'preset') = (preset_humidity_pct IS NOT NULL)),
  UNIQUE (household_id, id),
  UNIQUE (household_id, name),
  UNIQUE (household_id, tado_room_id)
);

CREATE TABLE plants (
  id               uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  household_id     uuid NOT NULL REFERENCES households(id),
  name             text NOT NULL,
  species_id       uuid NOT NULL REFERENCES species(id),
  location         text NOT NULL CHECK (location IN ('indoor','outdoor')),
  place            text NOT NULL DEFAULT '',
  room_id          uuid,
  pot_diameter_cm  int CHECK (
                     (pot_diameter_cm IS NULL AND location = 'outdoor')
                     OR (pot_diameter_cm IS NOT NULL AND pot_diameter_cm BETWEEN 4 AND 200)
                   ),
  f_exposure       double precision NOT NULL DEFAULT 1.0,
  f_rain           double precision NOT NULL DEFAULT 0.0,
  acquired_at      timestamptz,                -- set when the plant is added
  active           boolean NOT NULL DEFAULT true,
  notes            text NOT NULL DEFAULT '',
  kc_override      double precision,
  mad_override     double precision,
  substrate_override text,
  base_interval_days_override int,
  min_interval_days_override  int,
  max_interval_days_override  int,
  created_at       timestamptz NOT NULL DEFAULT now(),
  updated_at       timestamptz NOT NULL DEFAULT now(),
  FOREIGN KEY (household_id, room_id) REFERENCES rooms (household_id, id)
    ON DELETE SET NULL (room_id)
);
CREATE INDEX ON plants (household_id);

CREATE TABLE care_tasks (
  id                    bigserial PRIMARY KEY,
  plant_id              uuid NOT NULL REFERENCES plants(id) ON DELETE CASCADE,
  task_slug             text NOT NULL,
  enabled               boolean NOT NULL DEFAULT true,
  interval_days_override int,
  snoozed_until         date,
  UNIQUE (plant_id, task_slug)
);

CREATE TABLE care_events (
  id        bigserial PRIMARY KEY,
  plant_id  uuid NOT NULL REFERENCES plants(id) ON DELETE CASCADE,
  kind      text NOT NULL,
  task_slug text,                      -- NULL on rows logged before tasks had identity
  done_at   timestamptz NOT NULL,
  note      text NOT NULL DEFAULT '',
  source    text NOT NULL DEFAULT 'web',
  voided_at timestamptz,
  uid       uuid NOT NULL DEFAULT gen_random_uuid(),
  UNIQUE (plant_id, uid)
);
CREATE INDEX ON care_events (plant_id, kind, task_slug, done_at DESC);

CREATE TABLE weather_daily (
  location_key text NOT NULL,          -- "lat,lon" rounded to 3 decimals
  date         date NOT NULL,
  kind         text NOT NULL CHECK (kind IN ('observed','forecast')),
  et0_mm       double precision,
  precip_mm    double precision,
  precip_prob  double precision,
  tmin_c       double precision,
  tmax_c       double precision,
  fetched_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (location_key, date, kind)
);

CREATE TABLE room_climate_samples (
  household_id uuid NOT NULL REFERENCES households(id),
  room_id      uuid NOT NULL,
  observed_at  timestamptz NOT NULL,
  temp_c       double precision NOT NULL,
  humidity_pct double precision NOT NULL,
  PRIMARY KEY (room_id, observed_at),
  FOREIGN KEY (household_id, room_id) REFERENCES rooms (household_id, id) ON DELETE CASCADE
);

CREATE TABLE household_tokens (
  id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  household_id uuid NOT NULL REFERENCES households(id),
  name         text NOT NULL,
  token_hash   bytea NOT NULL UNIQUE,  -- SHA-256; the token itself is shown once
  created_at   timestamptz NOT NULL DEFAULT now(),
  last_used_at timestamptz
);
CREATE INDEX ON household_tokens (household_id);

CREATE TABLE tado_token (
  household_id           uuid PRIMARY KEY REFERENCES households(id),
  access_token           text,
  access_expires_at      timestamptz,
  refresh_token          text,
  previous_refresh_token text,
  refresh_obtained_at    timestamptz,
  home_id                text,
  state                  text NOT NULL DEFAULT 'unlinked'
                          CHECK (state IN ('unlinked','linked','needs_reauth')),
  updated_at             timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE notifications (
  id           bigserial PRIMARY KEY,
  household_id uuid NOT NULL REFERENCES households(id),
  dedupe_key   text NOT NULL,
  kind         text NOT NULL,
  status       text NOT NULL CHECK (status IN ('claimed','sent','skipped','failed')),
  claimed_at   timestamptz NOT NULL DEFAULT now(),
  sent_at      timestamptz,
  attempts     int NOT NULL DEFAULT 0,
  body         text NOT NULL DEFAULT '',
  last_error   text NOT NULL DEFAULT '',
  UNIQUE (household_id, dedupe_key)
);

CREATE TABLE users (
  id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  email        text NOT NULL UNIQUE CHECK (email = lower(email)),
  household_id uuid,                   -- the one in use; NULL: none, or the oldest membership
  created_at   timestamptz NOT NULL DEFAULT now(),
  FOREIGN KEY (id, household_id) REFERENCES memberships (user_id, household_id)
    ON DELETE SET NULL (household_id)
);

CREATE TABLE memberships (
  user_id      uuid NOT NULL REFERENCES users(id),
  household_id uuid NOT NULL REFERENCES households(id),
  created_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, household_id)
);
CREATE INDEX ON memberships (household_id);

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

CREATE TABLE sessions (
  token_hash   bytea PRIMARY KEY,      -- SHA-256; the token itself is only in the cookie
  user_id      uuid NOT NULL REFERENCES users(id),
  created_at   timestamptz NOT NULL,
  last_seen_at timestamptz NOT NULL,
  expires_at   timestamptz NOT NULL
);
CREATE INDEX ON sessions (user_id);

CREATE TABLE sign_in_links (
  token_hash   bytea PRIMARY KEY,      -- SHA-256; the token itself is only in the email
  email        text NOT NULL,
  expires_at   timestamptz NOT NULL
);
```

Every scoped table (§17) also has row-level security, enabled and forced, under one policy
each; §17 has the rule and what it means for a dump.

Rules that the schema alone does not express:

- Which tables are scoped to a household and which are shared, and how every query is
  held to that, is §17. `care_tasks` and `care_events` have no `household_id` on purpose:
  they belong to whichever household owns their plant.
- Nothing deletes a household yet, so no foreign key to `households` cascades.
- Every household has a `household_settings` row: creating a household writes both in one
  transaction, and the default household gets its row at boot (§18). A household with no
  `notification_targets` row gets no notifications.
- `weather_daily` is keyed by place, not by household: two households at the same
  `location_key` share its rows, and a household reaches only the rows of its own
  coordinates.
- `tado_token` holds at most one row per household. A household with no row is
  `unlinked`; the row is created the first time that household's link is written.
- `species` is **the only copy of every species**: the shared catalog, and each household's
  private ones (§17). Migration `0015` puts a **curated catalog** of common houseplants and
  herbs in the shared one, once per database, with `origin = 'seed'`. A slug the shared
  catalog already holds is left as it is, its tasks included, whether or not somebody
  edited it. From then on a curated species is a row like any other: the operator edits or
  retires it, nothing is loaded at boot, and nothing rewrites a row behind a person's back.
  A later correction is a new migration that has to skip the rows people have changed.
  `origin`, `ai_model` and `ai_drafted_at` record who wrote a row's numbers and are never
  changed by an edit; rows that predate them are `manual`. A
  species with plants referencing it is never deleted — set `retired = true`. Because git
  no longer holds the catalog, the database backup is its only recovery path.
- Nothing references `species_tasks` by key: care events and per-plant controls carry the
  task slug as plain text. Replacing a species' task rows on edit therefore cannot orphan
  or cascade anything; a task's slug is still permanent, and dropping or renaming one
  leaves its old events matching nothing.
- `care_tasks` is the per-plant control over one declared task, keyed on **task slug**
  (`domain.WaterSlug` for water, or a `species_tasks.slug` for everything else) — not on
  kind, because a species may declare two tasks of one kind (lavender's spring tidy and
  its post-flowering cut are both `kind = prune`) and each needs its own control. A slug
  with no row behaves exactly like an enabled one, so the table only ever holds
  deviations. `snoozed_until` is **the day the task comes back**, not the day it goes
  quiet: the task is suppressed while today is before that date and runs again from it.
  `interval_days_override` applies to the fixed tasks only — watering is scheduled from
  the reservoir model, and its per-plant knob is `plants.base_interval_days_override`.
  These controls are applied in exactly one place, `care.ScheduleAll`, which the
  dashboard and the digest both call; that shared call is what makes §6's promise that
  the two can never disagree structurally true rather than a convention.
- A foreign key cannot say that a plant's species is one its household can see, so the
  statements that write `plants.species_id` do: they write nothing unless the species is
  shared or the household's own.
- A plant's room is one of its own household's: the foreign key names both columns, so
  Postgres refuses any other, and the statements that write `plants.room_id` answer
  `ErrNotFound` before it has to.
- `care_events` is append-only. Undo sets `voided_at`; nothing ever issues `DELETE`.
  Last-water dates can be older than a month (succulents); dropping them would
  reschedule from `acquired_at`.
- `plants.acquired_at` is the moment the plant was added, from the server clock on
  create; no form edits it. It is where every task with no logged event starts counting
  (§7.2, §7.7). Migration 0007 filled it from `created_at` on rows that predate it, so a
  plant added long ago with nothing logged came due, and usually overdue, the day that
  migration ran. A "Last watered" date given when adding a plant is a `water` event, not
  an earlier `acquired_at`: it says nothing about feeding or repotting, which still count
  from the day the plant was added.
- In `weather_daily`, a fresh forecast must never overwrite a stored `observed` row for a
  past date. Reads prefer `observed` when both exist.
- `weather_daily`, `room_climate_samples`, `species_drafts` and `notifications` older than **six
  months** are deleted by the scheduler. Thirty days would cover the 14-day ET0
  lookback, but the diagnostics page and Discord ops history are more useful with a
  season of cache; unbounded growth is the failure mode. Care events stay forever.
  Notification dedupe keys are dated and never recur.

## 6. Derived state is computed, never stored

There is no `next_due` column and there must never be one. Due dates are produced on
every read by a pure function:

```go
// internal/care
func Effective(p domain.Plant, s domain.Species) Params
func ScheduleWater(p Params, events []domain.CareEvent, env EnvSeries, zone *time.Location, today domain.Date) (Due, Explanation)
func ScheduleFixed(task domain.SpeciesTask, acquiredAt *time.Time, events []domain.CareEvent, zone *time.Location, today domain.Date) (Due, Explanation)

type Params struct {
    Location         domain.Location
    Kc               float64
    Substrate        domain.SubstrateKind
    MAD              float64
    BaseIntervalDays int
    MinIntervalDays  int
    MaxIntervalDays  int
    DormantMonths    []time.Month
    DormancyFactor   float64
    FExposure        float64
    FRain            float64
    InGround         bool
    PotDiameterMM    int
    AcquiredAt       *time.Time
}

type DayEnv struct {
    Date       domain.Date
    ET0MM      float64
    PrecipMM   float64
    PrecipProb float64
    TMinC      float64
    TMaxC      float64
    Observed   bool
    Estimated  bool
}

type IndoorDay struct {
    Date        domain.Date
    TempC       float64
    HumidityPct float64
}

type EnvSeries struct {
    Days            []DayEnv
    Indoor          []IndoorDay
    OutdoorStale    bool
    IndoorDataStale bool
    IndoorPreset    *domain.Preset // what a person says the room is like; stands for every day without a reading
}

type Status string // "overdue" | "due_today" | "upcoming"

type Due struct {
    Kind   domain.TaskKind
    On     domain.Date
    Status Status
}
```

The watering model is path-dependent — it integrates ET0 minus rain since the last
watering — so a stored due date is a cache over an input series that keeps changing:
yesterday's forecast becomes today's observed, Open-Meteo backfills three days, the user
retroactively logs a watering. A stale cached date is indistinguishable from a correct
one. Recomputing every plant costs well under a millisecond.

`Explanation` is part of the return type, not a log line. The UI renders it as "why is
this due" and the digest quotes its one-line form:

```go
type Explanation struct {
    Mode            string   // "water_balance" | "base_interval" | "fixed"
    CapacityMM      float64
    DeficitMM       float64
    ThresholdMM     float64
    DepletionPct    float64
    MeanETcMMPerDay float64
    EffectiveRainMM float64
    Deferred        bool
    DeferredReason  string
    ClampedBy       string   // "" | "min_interval" | "max_interval" | "projection_cap"
    OutdoorStale    bool
    IndoorDataStale bool
    Summary         string   // one line, safe to put in a Discord embed
}
```

Time discipline: every timestamp column is `timestamptz`; every scheduling comparison
happens on `domain.Date` in the household's timezone, obtained through the single
converter `domain.TodayIn(instant, household.Settings.Zone)`. That holds for every
instant, not only for now. A watering's `done_at` and a plant's `acquired_at` become dates
the same way, inside the engine, which is why it takes `zone`. Reading the date off the
`time.Time` as it arrives gives the date in the process's own zone, UTC in the image: an
18:30 watering in Los Angeles would count from the next day, an 08:30 one in Auckland from
the day before.

## 7. The care algorithm

One reservoir model serves indoor and outdoor. ET0 and rainfall are both depths in
millimetres, so the pot's capacity is expressed as a depth too and the whole model is one
subtraction per day. Indoor and outdoor differ only in which ET0 feeds the recurrence and
in `FRain`. `Location` is an enum and the engine branches on it exactly once, at the top:
an indoor plant must never see outdoor ET0, an outdoor plant must never see `f_dry`.

### 7.1 Capacity

```
C     = θ_aw × D × f_root                 [mm]
```

A person enters pot diameter in centimeters — `domain.Plant.PotDiameterCM`, what a
tape measure reads — and `care.Effective` is the single place that converts it to
millimeters, because the reservoir model works in the same depth unit as ET0 and
rainfall. Everything from here down, including `Params.PotDiameterMM`, is millimeters.

A pot:

```
D      = 0.8 × pot_diameter_mm            (pot depth, in mm; Params has already
                                            converted from the centimeters a person entered)
f_root = 0.6                              (effective root zone; water perches below it)
```

In the ground (outdoor only; `pot_diameter_cm` is NULL, no pot depth):

```
D      = 300 mm                           (managed root zone)
f_root = 1.0                              (no perched water table)
```

In-ground plants do not get the repot task. Together with `only_in` (§7.7) this is
decided in one function, `care.TaskApplies`, which the schedule and the per-plant task
controls both call.

| `θ_aw` by substrate | value |
|---|---|
| `peat` (standard potting mix) | 0.30 |
| `cactus` (gritty/succulent mix) | 0.15 |
| `coir` (moisture-retentive) | 0.35 |

### 7.2 Daily depletion

```
ETc_d = Kc × f_exposure × f_dormancy × ET0_d
D_d   = clamp( D_{d-1} + ETc_d − f_rain × P_d , 0 , C )
```

`D` starts at 0 on the day of the last non-voided `water` event, and the plant is **due**
when `D_d ≥ MAD × C`. A plant with no such event starts at 0 on the day it was added
(`acquired_at`, §5): it is taken to have been watered then. Starting it on today instead
restarts the reservoir on every read, and a plant nobody has logged never comes due.

| Constant | Scope | Values |
|---|---|---|
| `Kc` | species | succulent/cactus 0.25 · typical foliage houseplant 0.7 · thirsty (basil, tomato, hydrangea, calathea) 1.1 |
| `f_exposure` | plant | 1.0 sheltered · 1.3 full sun or windy balcony |
| `f_rain` | plant | 0.0 indoor or under eaves · 0.6 partly sheltered · 0.9 fully open |
| `f_dormancy` | species rest period, **indoor plants only**, in `dormant_months` | 1.0 default · ~0.5 houseplants |
| `MAD` | species | 0.5 default · 0.8 succulents · 0.3 ferns and moisture-lovers |

`f_exposure` exists because an isolated pot transpires more per unit area than the field
crop that ET0 is defined against. `f_dormancy` exists because outdoor dormancy arrives
free through ET0 but indoor dormancy does not — the flat is 21 °C in January, and
dormant-season overwatering is the main way houseplants die. It follows that the species'
rest period applies only to a plant whose `location` is indoor: applying it outdoors as well
would count winter twice and under-water the plant. `care.Effective` is the one place this
is decided. A species therefore declares its rest period even if it is usually grown
outdoors, because any one plant of it may be kept inside.

Beyond the forecast horizon, extrapolate with the trailing 14-day mean observed ET0 and
zero rain. Cap projection at 60 days and report "due in more than 60 days" rather than
inventing a date for a dormant cactus; set `ClampedBy = "projection_cap"`.

Due-ness is a property of **today's** reservoir, not of the first crossing ever recorded.
`D` can fall as well as rise: rain that lands after a plant became due refills the
reservoir, and a plant whose deficit is back below `MAD × C` is no longer due, however
long ago it first crossed. The engine therefore tracks the *current* run of consecutive
at-or-above-threshold days and anchors the due date to the start of that run — which
gives correct overdue-ness for a plant that has genuinely been dry for a week, while a
plant that was rained on stops being due the moment the reservoir refills. Anchoring to
the first crossing instead reports a freshly rained-on plant as overdue at 7 % depletion,
and the explanation contradicts itself: *"deficit 2.0 of 28.8 mm — overdue"*.

### 7.3 Indoor ET0 from room climate

```
es(T) = 0.6108 × exp( 17.27·T / (T + 237.3) )      [kPa]   (Tetens)
VPD   = es(T) × (1 − RH/100)                        [kPa]
f_dry = clamp( (VPD / 1.20)^0.7 , 0.5 , 2.0 )       VPD_ref = 1.20 kPa ≈ 21 °C / 50 % RH
ET0_indoor = 2.0 mm/day × f_dry
```

The `^0.7` exponent is load-bearing: transpiration rises with VPD, but stomata close as
VPD climbs, so the response is sub-linear. A linear model produces nonsense next to a
radiator in winter.

- Reject `T ∉ [0, 45] °C` or `RH ∉ [10, 95] %` as sensor faults and treat the sample as
  missing.
- Average samples per civil day in the household's timezone and integrate day by day.
  Never schedule off a single spot reading taken while a window was open.
- If the newest sample for the plant's room is older than 3 hours, or the plant has no
  room, use `f_dry = 1.0` and set `Explanation.IndoorDataStale`.
- A preset room (§20) has no samples. Its stated temperature and humidity stand for every
  day, past and to come, and are never stale. Changing them changes the days already
  counted since the last watering too, because nothing derived is stored (§6).
- The engine does not know where a sample came from: §20 has the sources.

### 7.4 Calibration scenarios — required tests

These land on horticultural common sense, which is this model's strongest defence. C03
encodes all five as table-driven tests asserting the interval falls within ±10 % of the
stated value. They catch every future sign error and unit mix-up.

| Scenario | Inputs | C (mm) | ETc (mm/d) | Interval |
|---|---|---|---|---|
| Monstera, 18 cm, indoor summer | θ .30, Kc .7, ET0_in 2.0, MAD .5 | 25.9 | 1.40 | **9.3 d** |
| Outdoor shrub, 20 cm balcony | θ .30, Kc .8, exp 1.3, ET0 4.0, MAD .5 | 28.8 | 4.16 | **3.5 d** |
| Tomato, 25 cm full sun, heat | θ .30, Kc 1.15, exp 1.3, ET0 5.0, MAD .5 | 36.0 | 7.48 | **2.4 d** |
| Echeveria, 12 cm indoor | θ .15, Kc .25, ET0_in 2.0, MAD .8 | 8.6 | 0.50 | **13.8 d** |
| Fern, 16 cm indoor | θ .35, Kc 1.0, ET0_in 2.0, MAD .3 | 26.9 | 2.00 | **4.0 d** |

`f_root = 0.6` is what makes these land; without it every interval roughly doubles.

### 7.5 Wait-for-rain

Evaluated on the **crossing day** — the first day of the current at-or-above-threshold run
defined in §7.2 — and only while the plant is still due as of today. `D_now` and the
two-day lookahead are both read from that crossing day, not from today.

Anchoring matters because the engine is stateless and recomputes from scratch every read.
Evaluating against today instead would make a deferral last exactly one day: a plant that
said *"deferred to Thursday"* on Wednesday would find its crossing in the past on Thursday,
skip the deferral entirely, and report overdue on the very morning it was waiting for. The
anchor is fixed to the crossing event, so it cannot walk forward with today — once
`crossing + deferral` is past, the plant is plainly overdue and the window cannot re-open.

With a two-day lookahead:

```
R_eff = Σ_{i=1..2}  f_rain × P_i × (p_i / 100)     [mm]
```

Defer only when **all three** hold:

1. `R_eff ≥ 0.7 × D_now` — the rain covers most of the deficit;
2. `max(p_1, p_2) ≥ 60 %` — a real bet, not a 15 % drizzle smeared across two days;
3. `D_now + Σ ETc_i < 0.9 × C` — waiting will not reach the stress zone.

Hard limits: never defer more than **2 days total** for one due event (so repeated
deferral cannot chain into a week of drought), never for species with `MAD ≤ 0.35`, and
never when `f_rain = 0` (automatic, since `R_eff` is then zero). Deferral raises one
aggregated `rain_skip:<date>` alert covering every affected plant, not one per plant.

### 7.6 Guardrails and fallback

The final interval is always clamped to the effective `min_interval_days` /
`max_interval_days`, and `ClampedBy` records which bound bit. With no usable environment
data, fall back to `base_interval_days`, clamped identically, with
`Mode = "base_interval"` — the app degrades to a dumb timer, never to silence.

`base_interval_days` duplicates what the physics computes. The catalog validator (C04)
turns that redundancy into a consistency check: it fails when a declared base interval is
more than 40 % away from the value the model produces at ET0 = 3 mm/day in an 18 cm pot.

### 7.7 Non-watering tasks stay dumb

Prune, fertilize and repot are **not** environment-adjusted: a fixed `interval_days` plus
an optional `active_months` list (fertilize March–October, say). The interval counts from
the task's last non-voided event, or, when it has none, from the day the plant was added
(`acquired_at`), as watering does (§7.2). When the computed due date falls outside
`active_months`, move it to the first day of the next active month.
There is no defensible physics here and adding some would double the scheduler's surface.

A task with `only_in` set applies only to plants kept there — mulching a bed is outdoor
care. A task without it applies wherever the plant is, which is almost every task. Moving a
plant indoors or outdoors changes which of its species' tasks it owes, and nothing else.

## 8. Notifications

One Discord incoming webhook per household, its **notification target** (§18). Every send
goes through the outbox, on behalf of one household (§17).

A household with no target is a no-op before step 1 and records nothing, not even a skip,
so a target added at noon still gets that day's digest on the next tick. If the target
cannot be read, the send fails before anything is claimed and the next tick tries again.

1. Compute that household's actionable set for today's civil date.
2. Empty → `INSERT (status='skipped') ON CONFLICT DO NOTHING`, and stop. Recording the
   skip keeps the model from being re-evaluated sixty times an hour and leaves an audit
   trail proving "nothing was due" rather than "the digest broke".
3. Non-empty → `INSERT (status='claimed') ON CONFLICT DO NOTHING RETURNING id`. No row
   returned means today is already handled; stop.
4. POST to that household's webhook, then `UPDATE … SET status='sent', sent_at=now()`.

This is at-most-once. A crash between claim and POST loses one digest, which is strictly
better than double-notifying. Recover cheaply: at startup and hourly, sweep `claimed` rows
older than 10 minutes and retry them while `attempts < 3`. Each row is retried against the
target of the household that owns it, and a row whose household no longer has one is
marked `failed`.

Dedupe keys encode the **event**, not the send, so re-polling the forecast twelve times
cannot re-alert. A key is unique within its household, so every household has its own
`digest:2026-09-11`:

| Kind | Key |
|---|---|
| daily digest | `digest:2026-09-11` |
| frost | `frost:<plant-id>:2026-09-13` (date is the earliest qualifying forecast night) |
| heatwave | `heatwave:2026-07-02` |
| rain deferral | `rain_skip:2026-09-12` |
| ops (Tado re-auth, stale weather, send failure) | `ops:<reason>:2026-09-11` |

One frost embed lists every currently forecast night where
`tmin ≤ species.min_temp_c`. Re-polls keep the earliest qualifying night as the key and
therefore do not resend. After that anchor night passes, a later qualifying night may
become a new event and produce one follow-up.

Potted plants are brought indoors. In-ground plants may stay outside under horticultural
fleece only when `min_temp_c ≤ 2 °C` and every listed night is at least
`min_temp_c − 4 °C`; otherwise the advice is to pot the plant up and bring it indoors.
Fleece is frost cloth, not a greenhouse, so it is not suitable protection for tender
species above the 2 °C threshold.

Discord failure handling: `429` honour `retry_after` (float seconds, in the JSON body);
`5xx` retry; `404` is permanent — stop and mark `failed`. At most 3 attempts, then record
`last_error` and surface a banner in the web UI. A `retry_after` that outlasts the
activity's timeout (§9) counts as a failed attempt instead of a wait: one household's
rate-limited channel must not hold up the tick for the rest. Redirects are not followed.
The UI is the source of truth; Discord is a convenience channel. A failed digest must
never block tomorrow's, which the per-day key already guarantees.

Digest format: one embed, grouped by `overdue` then `due today`, one line per task as
`<plant name> — <task> — <explanation summary>`, each linking to
`<base_url>/plants/<id>`. Actionable lines carry a deep link because plain webhooks cannot
carry buttons.

## 9. Scheduler

One goroutine, one 60-second ticker, guarded by `pg_try_advisory_lock`. The lock is
defensive: it means a future `replicas: 2` — a Helm typo, someone's HPA — degrades to "one
scheduler, two web servers" instead of double notifications and racing token refreshes.

Each tick evaluates independent "is it time, and is it not already done" conditions, all
of them re-derivable from the database, so a pod restart loses nothing:

| Activity | Condition |
|---|---|
| refresh weather | for each distinct location: last successful fetch older than 1 h |
| sample Tado rooms | a Tado room has an active plant, and the newest sample of any such room is older than 30 min |
| refresh Tado token | the household's link is `linked`, **and** its access token is within 5 min of expiry **or** `refresh_obtained_at` is older than 7 days |
| digest + alerts | the household's wall clock at or past its digest hour today **and** no `digest:<today>` row, today being the date in its timezone |
| outbox sweep | hourly, at minute 0 UTC |
| purge telemetry | `weather_daily` / `room_climate_samples` / `notifications` older than 6 months |

A tick reads the households, with their settings, once at the start and uses that reading
throughout. A changed setting therefore takes effect on the next tick, with no restart.

The outbox sweep and the purge are shared (§17) and run once per tick. Weather refresh
runs once per distinct location among the households, however many share it, before any
household's turn; one location's failed fetch does not stop the next. If the households
cannot be read, only the sweep and the purge run. Tado sampling, Tado token refresh, and
digest + alerts are scoped: each tick runs them once for every household, oldest household
first, each run under its own timeout. A household whose run fails is logged with its
`household_id` and the tick moves to the next household — one broken Tado link must never
cost another household its digest.

Expressing the digest that way — rather than a timer aimed at 09:00 — is DST-proof (no
offset arithmetic), restart-proof (a pod booting at 09:07 sends immediately), and has no
missed-wakeup semantics. It also settles what a changed setting does. Moving the digest
hour never sends a second digest for a date, because the key is the date. Moving the
timezone can bring two digests closer together or further apart than a day, but never
sends two for one date.

Urgent rules: frost when a forecast `tmin ≤ species.min_temp_c` for an outdoor
frost-tender plant, aggregated per plant under the earliest qualifying night as described
in §8; heatwave at `tmax ≥ 32 °C`; plus the aggregated rain-skip and the ops alerts.

**`main.go` must `import _ "time/tzdata"`.** A distroless or scratch image carries no
zoneinfo database, so `time.LoadLocation` fails and the app silently falls back to UTC —
discovered a day late, in the wrong timezone. Every household's timezone is loaded from
that database.

## 10. Integrations

### 10.1 Open-Meteo

`GET https://api.open-meteo.com/v1/forecast` — no API key for non-commercial use, up to 16
forecast days.

```
latitude, longitude, timezone=auto, past_days=7, forecast_days=16,
daily=et0_fao_evapotranspiration,precipitation_sum,precipitation_probability_max,
      temperature_2m_min,temperature_2m_max
```

`et0_fao_evapotranspiration` is grass-reference ET0 — exactly the quantity `Kc` is defined
against. Do not substitute anything else.

`past_days=7` on every call is deliberate: a week-long outage self-heals with real
observed values the moment service returns, and no separate backfill path is ever needed.
Days strictly before today are stored as `kind='observed'`, today and later as
`kind='forecast'`.

`timezone=auto` makes Open-Meteo cut its days at midnight where the coordinates are. The
cache is shared by location (§5), so its days cannot depend on the timezone of whichever
household asked first. For a household whose timezone matches its location, which is nearly
all of them, these are the household's own civil days.

Coordinates reach a log in two ways that are easy to miss: the `location_key` is the
coordinates to 110 m, and Go's `*url.Error` quotes the whole request URL. Neither may appear
in a log line or in an error this package returns.

Degradation ladder, never blocking the digest: last-known forecast → if older than 48 h,
trailing 14-day mean ET0 with zero rain, annotated `Estimated` → alert `ops:weather_stale`
only after 24 h of staleness, to the households at that location. A location never fetched
counts as stale from the household's `Settings.UpdatedAt`, so a newly entered one is not
reported before it has had its day. Staleness is typed data on the result, not an error. 3
retries, exponential backoff with jitter, 10 s timeout.

### 10.2 Tado X

The single biggest operational risk in the project. Rotating refresh tokens, plus a
30-day inactivity expiry, plus one stored copy, means a bad interleaving permanently loses
auth and needs a human at a browser.

```
POST https://login.tado.com/oauth2/device_authorize   client_id, scope=offline_access
POST https://login.tado.com/oauth2/token              grant_type=urn:ietf:params:oauth:grant-type:device_code
POST https://login.tado.com/oauth2/token              grant_type=refresh_token
client_id = 1bb50063-6b0c-4d11-bd99-387f4a91cc46
user visits https://login.tado.com/oauth2/device
GET  https://my.tado.com/api/v2/me                    → home id
GET  https://hops.tado.com/homes/{homeId}/rooms       → per-room temperature + humidity
```

Device code lives 300 s; poll every 5 s and honour `slow_down`. Access tokens last 10
minutes. Tado X uses **rooms**, not the legacy v2 **zones**; `hops.tado.com` is
undocumented and unversioned, so budget for it breaking. It answers with a bare array of
rooms, each with its reading in `sensorDataPoints.insideTemperature.value` and
`sensorDataPoints.humidity.percentage`.

Rules:

- Tokens live in Postgres (`tado_token`), one row per household, never a file or a
  Secret. Every rule below applies to each household's link independently.
- Serialize every refresh with `SELECT … FOR UPDATE` on that household's row inside a
  transaction. A Go mutex is not enough: the scheduler and an HTTP handler are both
  live, and spending the same rotating refresh token twice breaks the chain.
- Whatever the integration keeps in memory is keyed by household: the device-flow state
  behind `/settings/tado`, and the ring of recent raw responses kept for debugging. A raw
  Tado response describes somebody's home.
- Call the token endpoint, **commit the new refresh token, then use the access token**.
  Keep `previous_refresh_token` for one generation of recovery. If the call succeeds and
  the commit fails, log at error and raise an ops alert — a human is now required.
- Refresh at 5 minutes remaining **and unconditionally at least weekly**, even when
  nobody asked for indoor data. The 30-day inactivity window is what kills this
  integration over a holiday. Warn at 21 days since `refresh_obtained_at`.
- On `invalid_grant`: set `state='needs_reauth'`, alert Discord with a link to
  `/settings/tado`, and degrade indoor plants to `f_dry = 1.0`.

Tado is an input to a heuristic, never a dependency. The app must not fail to start,
fail to render, or fail to send a digest because Tado is unhappy.

### 10.3 Discord

`POST <webhook url>` with an embed payload. The URL is a secret: anyone holding it can post
to the channel. It is stored per household in `notification_targets` (§5) and is never
logged, never rendered — not even back to the household that entered it — and never
committed.

A person types this URL and the server then calls it, so it is checked before it is
stored, by one function, `notify.ParseWebhook`: `https`, no port or userinfo, a host of
`discord.com`, `discordapp.com`, or their `ptb.` and `canary.` subdomains, and a path of
`/api/webhooks/<id>/<token>`, with or without a `/v<n>` after `/api`. The only query
parameter accepted is a numeric `thread_id`. Anything else is refused. Without this check
the form would let its user aim the server at any address the cluster can reach.

## 11. Web UI

Server-rendered `html/template`, HTMX for interaction, everything embedded with
`go:embed`. No build step, no npm, no JavaScript beyond a vendored `htmx.min.js`. It must
be usable at phone width.

| Route | Method | Purpose |
|---|---|---|
| `/` | GET | dashboard: overdue, due today, upcoming |
| `/plants` | GET | all plants with status |
| `/plants/new` | GET, POST | add a plant (species picker, pot or in-ground, exposure; one of the household's rooms, chosen already when it has exactly one; "Last watered", today by default, optional, never in the future nor more than 365 days back — a date before today is logged as a `water` event at noon that day) |
| `/plants/{id}` | GET | detail, explanation panel, care history |
| `/plants/{id}/edit` | GET, POST | edit, including overrides |
| `/plants/{id}/delete` | POST | soft delete (`active=false`) |
| `/plants/{id}/care/{slug}` | POST | log a care event by task slug (`water`, or a `species_tasks.slug`); `?action=water` deep link preselects |
| `/plants/{id}/tasks/{slug}` | POST | task control: enable/disable, snooze until a date, override the interval — keyed on the same slug as above |
| `/events/{id}/void` | POST | undo a logged event |
| `/species` | GET | every species the household can use, with where its numbers came from and which are its own |
| `/species/new` | GET, POST | GET: describe a plant to draft (or the blank form when drafting is off, or `?manual=1`); POST: create a species from the form — re-validated, never trusted from a draft. The operator's goes into the shared catalog, anyone else's is private to their household (§17) |
| `/species/draft` | POST | start a draft in the background and redirect to `/drafts/{id}`, within §16's limits. A name that matches the catalog is answered with those species first, and drafts only with `anyway=1`. A clean draft of high or medium confidence is saved by the job itself |
| `/drafts/{id}` | GET | the draft while it runs (polled by htmx); then a redirect to `/plants/new?species={id}&drafted=1` once saved, the form when problems survived or confidence was low, a note when the species already exists, or the reason it failed |
| `/species/{id}/edit` | GET, POST | edit a species; its slug cannot change. For a shared species and anyone but the operator, GET shows the numbers read-only and POST answers 403 |
| `/settings/household` | GET, POST | timezone, digest hour, and latitude and longitude (both or neither); says whether a Discord webhook is set |
| `/settings/household/webhook` | POST | set or replace the Discord webhook |
| `/settings/household/webhook/delete` | POST | remove the Discord webhook |
| `/settings/tado` | GET, POST | start and complete the device flow |
| `/settings/tado/status` | GET | the link status fragment of that page, polled by htmx while a flow is pending |
| `/settings/rooms` | GET, POST | the household's rooms with their latest reading and, when it differs, the name Tado has for them, the Tado rooms not yet added, and its tokens; POST adds a room |
| `/settings/rooms/{id}` | POST | rename a room, and change what a preset one is like |
| `/settings/rooms/{id}/delete` | POST | delete a room and its readings; its plants keep going without one |
| `/settings/rooms/tokens` | POST | make a household token, and show it this once |
| `/settings/rooms/tokens/{id}/delete` | POST | delete a token, which stops working at once |
| `/settings/diagnostics` | GET | weather staleness, last digest, token countdown, catalog version |
| `/settings/test-notification` | POST | send a test Discord message |
| `/settings/people` | GET | the household's members and its open invitations |
| `/settings/people/invite` | POST | invite an email address |
| `/settings/people/invitations/{id}/delete` | POST | withdraw an invitation |
| `/settings/people/{id}/remove` | POST | remove a member, or leave |
| `/settings/account` | GET | the signed-in address, the person's households, invitations they have received |
| `/settings/account/household` | POST | use another of the person's households |
| `/settings/account/sign-out-everywhere` | POST | end every session of this person |
| `/invitations/{id}/accept`, `/invitations/{id}/decline` | POST | answer an invitation received |
| `/welcome` | GET | for a signed-in person with no household: their invitations and, when sign-up is open, a form to start one |
| `/welcome/household` | POST | start a household |
| `/sign-in` | GET | the ways to sign in |
| `/sign-in/email` | POST | send a link |
| `/sign-in/link` | GET, POST | GET asks for confirmation and spends nothing; POST spends the link |
| `/sign-in/google` | POST | go to Google |
| `/sign-in/google/callback` | GET | come back from Google |
| `/sign-out` | POST | end this session |
| `/api/v1/…` | | the JSON API (§21) |
| `/healthz` | GET | liveness — process only, **must not touch the database** |
| `/readyz` | GET | readiness — DB ping |

Every mutation on a page is POST-only and returns an HTMX fragment. Responses carry
`X-Robots-Tag: noindex`. If `PLANTATION_WRITE_TOKEN` is set, every route that changes
something requires it as a bearer token, except the one that takes a household token (§20);
it cannot be combined with sign-in (§12).

Every route in the table acts for one household (§17), except the two health checks and
those under `/invitations`, `/welcome`, `/sign-in` and `/sign-out`, which are how a person
gets one (§19). A plant, species, event, draft or
invitation id belonging to another household gets the same 404 as an id that does not
exist. Every date and time on a page is in that household's timezone.

While sign-in is off, `/settings/people`, `/settings/account`, `/invitations`, `/welcome`,
`/sign-in` and everything under them, and `/sign-out`, answer 404 and nothing links to them.

A POST from another site is refused with 403, whether sign-in is on or not
(`http.CrossOriginProtection`, with the base URL trusted). No page may be framed.

## 12. Configuration

What the operator decides for the whole deployment is an environment variable, parsed into
a typed struct and validated at boot; an invalid value is a fatal startup error, never a
silent default. What a household decides for itself is in the database (§18).

Five variables are **seeds**: they give the default household its settings the first time
the app boots against a database where it has none, and are not used again (§18).

| Variable | Required | Default | Notes |
|---|---|---|---|
| `PLANTATION_DATABASE_URL` | yes | — | from the CNPG `*-app` Secret key `uri` |
| `PLANTATION_HTTP_ADDR` | no | `:8080` | |
| `PLANTATION_TZ` | first boot | — | seed. IANA name, e.g. `Europe/London` |
| `PLANTATION_DIGEST_HOUR` | no | `9` | seed. 0–23, local |
| `PLANTATION_BASE_URL` | yes | — | for deep links in Discord |
| `PLANTATION_LATITUDE` | no | — | seed. Set with the longitude or not at all; never logged |
| `PLANTATION_LONGITUDE` | no | — | seed. Never logged |
| `PLANTATION_WEATHER_ENABLED` | no | `true` | false wires `NoopWeather` for every household. When true, a household with no location simply has no weather |
| `PLANTATION_TADO_ENABLED` | no | `true` | false wires `NoopClimate` |
| `PLANTATION_DISCORD_ENABLED` | no | `true` | false wires `NoopNotifier` for every household, so a copy of a live database can be booted without posting to anyone's channel |
| `PLANTATION_DISCORD_WEBHOOK_URL` | no | — | seed. Checked as §10.3 says; never logged |
| `PLANTATION_WRITE_TOKEN` | no | — | optional bearer on every route that changes something |
| `PLANTATION_OPENAI_API_KEY` | no | — | enables species drafting (§16); absent wires `NoopDrafter` and the species screens show the manual form. Never logged. |
| `PLANTATION_DRAFT_BUDGET_USD` | no | `25` | what drafting may cost in a month across every household (§16). Less than one draft can cost, such as `0`, turns drafting off |
| `PLANTATION_OPENAI_MODEL` | no | `gpt-6-astra` | model id for drafting; a malformed value is a fatal startup error |
| `PLANTATION_LOG_LEVEL` | no | `info` | `debug\|info\|warn\|error` |
| `PLANTATION_SIGN_IN_ENABLED` | no | `false` | true makes every page need a session (§19). It then requires the operator's address, at least one way to sign in, a base URL on https (or on localhost), and no write token |
| `PLANTATION_OPERATOR_EMAIL` | with sign-in | — | who runs this deployment: a member of the default household, and the only one who may change the shared catalog |
| `PLANTATION_SIGN_UP_OPEN` | no | `false` | true lets an address nobody has invited create an account and start a household |
| `PLANTATION_GOOGLE_CLIENT_ID`, `PLANTATION_GOOGLE_CLIENT_SECRET` | no | — | both or neither. Offers sign-in with Google. The secret is never logged |
| `PLANTATION_SMTP_HOST` | no | — | offers sign-in by emailed link, and emails invitations |
| `PLANTATION_SMTP_PORT` | no | `587` | 465 speaks TLS from the start; any other port must offer STARTTLS, except on localhost |
| `PLANTATION_SMTP_USERNAME`, `PLANTATION_SMTP_PASSWORD` | no | — | both or neither. The password is never logged |
| `PLANTATION_SMTP_FROM` | with the host | — | the sender's address |

Sign-in is a switch of its own rather than a consequence of the credentials, so that losing
a Secret cannot quietly open the app to whoever reaches it, and adding one cannot lock its
owner out before they are ready. With the switch off the other sign-in variables are
checked only for values that could never be right.

The seed webhook URL, the OpenAI API key, the Google client secret and the SMTP password are supplied on the cluster, Tado tokens and
household webhooks live in the database, and none of them may be committed to git. The API
key reaches the pod as a Secret (in practice unsealed from a SealedSecret in the cluster
overlay). Coordinates may live in the cluster Helm overlay.

## 13. Conventions

- Structured logging with `log/slog`, JSON handler, level from config. Log keys are
  `snake_case`. **Never log** the Discord webhook URL, Tado tokens, the OpenAI API key, the
  Google client secret, the SMTP password, a session or household token, a sign-in link, an
  email address, or coordinates, in any precision (§10.1). `user_id` and `household_id` are random and may
  be logged.
- Errors wrap with `fmt.Errorf("doing x: %w", err)`. Sentinel errors are exported only
  where callers branch on them. Providers return typed staleness/status data rather than
  errors for expected degraded states.
- `context.Context` is the first parameter of anything doing I/O; every outbound HTTP call
  has an explicit timeout.
- Comments explain why, not what. If deleting a comment loses no information that the code
  does not already carry, delete it.
- Tests are table-driven. Anything touching a clock takes a `Clock`. Anything touching
  HTTP is tested against `httptest` with recorded fixtures under `testdata/`.

## 14. Deployment contract

- Single replica, `strategy: Recreate`. With RollingUpdate two pods briefly overlap, and
  two schedulers is exactly what the advisory lock is there to survive but not what
  anybody wants. `values.yaml` carries a comment saying replicas must stay 1.
- Image: multi-stage, `CGO_ENABLED=0`, `scratch`, non-root by numeric uid, read-only
  root filesystem, built for `linux/amd64` and `linux/arm64`. The final stage carries
  exactly two files: the binary and `/etc/ssl/certs/ca-certificates.crt`.
- **The CA bundle must be copied into the final image explicitly.** `scratch` ships no
  trust store, and without one every outbound HTTPS call — Open-Meteo, Tado, Discord —
  fails with `x509: certificate signed by unknown authority`. The failure is quiet by
  design elsewhere in this spec: weather staleness is typed data rather than an error
  (§10.1), so the app still starts, `/healthz` and `/readyz` still return 200, the
  dashboard still renders, and watering silently degrades to `base_interval` while the
  digest and Tado fail in the background. Nothing surfaces for 24 h, when
  `ops:weather_stale` fires. CI asserts the bundle is present in the built image
  (§15); that assertion is the guard, not review.
- Timezone data comes from `import _ "time/tzdata"` (§9), so `scratch` needs no
  zoneinfo. `/etc/passwd` is likewise unnecessary: the image declares a numeric
  `USER 65532:65532` and the chart pins the same uid in `securityContext.runAsUser`,
  so Kubernetes can verify `runAsNonRoot` without resolving a name.
- `/healthz` must not touch the database. If liveness checks the DB, a CNPG failover
  restarts the app for no reason and a longer outage means CrashLoopBackOff. `/readyz`
  does the DB ping.
- `pgxpool` sets `HealthCheckPeriod`, `ConnectTimeout` and `MaxConnLifetime` so
  connections invalidated by a failover get cycled. Retry transient SQLSTATEs `08xxx`,
  `57P01`, `40001`. Every write is either an append-only event or an idempotent upsert, so
  retries are already safe.
- Images are tagged with an immutable semver (`X.Y.Z`) for what Argo deploys, plus
  `sha-<short>` for the exact commit. **Never deploy `latest`** — ArgoCD cannot detect
  a change to a mutable tag. Every push to `main` (except the chart write-back) is a
  release: the workflow reads the latest `vX.Y.Z` tag (first release is `0.1.0`) and
  bumps **major** on `type!:` / `BREAKING CHANGE:`, **minor** on `feat:` / `feat(scope):`,
  **patch** otherwise. Renovate squash-merges as `fix(deps): …` (never `feat:`), so a
  dependency bump — even a minor or major of the library — is always a plantation patch.
  It publishes the image, writes `image.tag` on `main` (what the Argo Application syncs),
  and pushes git tag `vX.Y.Z`. Do not retag an existing `X.Y.Z`. `workflow_dispatch` is
  only an override.
- **Security prerequisite:** with sign-in off, the app has no authentication and every
  request that reaches it acts as the default household and as the operator. Cloudflare
  Access in front of the tunnel is then required, not optional. With sign-in on (§19) the
  app guards itself, and Access is a second lock the operator may keep or remove.
- **A backup needs two settings to see past row-level security** (§17), because the database
  owner is subject to it. `pg_dump` as the owner fails without `--enable-row-security`, and
  with that flag alone it succeeds and writes empty tables. The chart's backup job sets both.
  A dump taken as a superuser needs neither.

## 15. Testing requirements

| Area | What must be proven |
|---|---|
| care engine | the five calibration scenarios within ±10 %; a property test showing the interval always lands within `[min,max]_interval_days` for randomised inputs including NaN, negative and absurd weather; a plant with no logged events comes due one interval after `acquired_at` and is overdue after that, for water and for a fixed task, however many days pass; an event and an `acquired_at` count from their date in the zone given, with zones on both sides of UTC, whatever location the `time.Time` carries; `internal/care` imports nothing outside stdlib |
| store | migrations run twice against a fresh database with identical end state; migration 0007 fills a NULL `acquired_at` from `created_at`, keeps one already set, and changes no other column |
| weather | a fresh forecast cannot overwrite a stored observed row; missing or null fields never panic; no log line or returned error contains a coordinate, a failed request's included |
| tado auth | successful rotation, `invalid_grant`, `slow_down`, and two concurrent goroutines refreshing where exactly one token spend occurs |
| notifier | a simulated crash between claim and send yields at most one duplicate; empty days record `skipped`; two households' messages reach their own webhooks; a household with no target records nothing; `ParseWebhook` refuses every URL that is not a Discord webhook |
| scheduler | a fake `Clock` over 30 days including a DST transition yields exactly one digest per actionable day, zero on empty days, and one alert per forecast frost event regardless of poll count; the same holds for two households in different timezones across both their DST transitions, each digest under its own local date and at its own hour; households sharing a location cost one fetch |
| web | a plant created through `/plants/new` has `acquired_at` from the server clock; "Last watered" rejects a future date, a date more than 365 days back and a malformed one, logs nothing when blank or today, and logs one `water` event for an earlier date; a low-confidence draft is not stored until its form is submitted; a name already in the catalog reaches the drafter only with `anyway=1` |
| image | `/healthz` returns 200 with no database present while `/readyz` returns 503; the built image contains a non-empty `/etc/ssl/certs/ca-certificates.crt` |
| species drafting | against `httptest`: a clean draft; a draft corrected on its one retry; a draft that fails twice, returned with its problems and never retried a third time; a 429; a refusal; a truncated response. The request carries no `tools`/`tool_choice`, and the output schema uses no keyword structured outputs reject. The API key never reaches a log line. Computing the interval fields from kc/mad/substrate yields a species `catalog.Validate` accepts across the whole parameter grid, except a modelled base interval of 1 day, which must surface as a `min_interval_days` error |
| catalog | a freshly migrated database holds the curated catalog, and every species in it passes `catalog.Validate` and has the slug a draft of it would get; migration 0015 over a database with species changes none of them, their tasks or a plant; migration 0005 over a database that already holds species keeps every species, task, plant and care event, and drops only `species.placement` |
| households | with two households holding the same plant name, Tado room id, species slug and dedupe key, every scoped store method returns and changes only its own household's rows; the scope guard fails when a store method is neither scoped nor on §17's shared list; migration 0006 over a seeded database keeps every plant, care event, care task, notification, climate sample and the Tado link, all under the default household; one household's failing scheduler run leaves the other's digest intact; a route given another household's id answers 404 |
| household settings | the seeds are imported once: a second boot with different values changes nothing, and a removed webhook stays removed; migration 0008 changes no existing row; a timezone that Go or Postgres does not know is refused; no page contains a webhook URL; **phase 2's proof**, against Postgres: two households in Auckland and Los Angeles, each with its own location, hour and webhook, each receive their own correct digest once per local day |
| row-level security | the store and `cmd` tests connect as an ordinary role that owns its tables, never as a superuser, which no policy binds; as that role a query with no `WHERE` returns only the household's rows, and none when no household was named; every table with a `household_id` or a `plant_id` has a forced policy; a dump made as the backup job makes it holds every row |
| species scope | migration 0010 over a seeded database keeps every species, task, plant and care event, and every plant's species; two households and the shared catalog can each hold one slug; a plant cannot be given another household's species, by create or by update; only the operator changes a shared species |
| sign-in | a link works once, not after 15 minutes, and not by being fetched; an address that may not sign in gets the same answer as one that may, and no email; a Google token is refused for a wrong audience, issuer, nonce or expiry and for an address Google does not vouch for; a callback without the browser's own state is refused; a session ends at sign-out and after 30 idle days; somebody removed from a household sees none of it from their next request, though they stay signed in; no log line holds an address or a token |
| phase 3 | **the proof**, against Postgres as an ordinary role: with sign-up open, a stranger signs up by email, sees none of the default household's data by any route, and adds a plant whose species the shared catalog lacks, which the default household does not see; an invited partner joins by signing in; with nothing configured, the app serves the default household with no cookie |
| rooms | migration 0012 over a seeded database gives every Tado room id one room, and keeps every plant on it and every sample in it; a plant cannot be given another household's room; deleting a room leaves its plants; only a Tado room with an active plant is sampled |
| readings | a household token reaches the readings of its own household's rooms and nothing else; a deleted one is refused; the same reading twice is stored once; a sensor fault is counted and not stored; a reading for a Tado room is refused; the token never reaches a log line or a second page |
| API | the served document names every route and no other, and a change to it shows as a change to `openapi.json`; a repeated care event with one id is stored once and answered the same; every id of another household answers 404; every error has the documented shape, the ones raised before a handler included |
| phase 4 | **the proof**, against Postgres as an ordinary role and over HTTP alone: species, plant, care, task control, settings and room are each made, read, changed and undone through the API; a plant in a room with no readings is scheduled on stale indoor data, and after a script posts readings with a household token it is not |
| presets | a plant in a preset room is scheduled by the preset, on data that is not stale, sooner in a dry room than in a humid one; the numbers of a preset room can be changed and those of another cannot; a reading posted to one is refused |
| drafting limits | the 11th draft of a household's first 30 days and the 4th of a later month are refused before the model is called, and a failed one is not counted; months turn over in the household's timezone; the operator is not counted; no number of drafts started at once passes the budget; a draft that never ended keeps its worst case against the budget |
| phase 5 | **the proof**, against Postgres as an ordinary role: with no Tado and no key, somebody who has just signed up picks a species from the list, says what their room is like, adds the plant, and it is scheduled by that room |
| CI | a push to `main` publishes the next `X.Y.Z` (from the tagging strategy) and `sha-<short>`, writes `image.tag` once, pushes git tag `vX.Y.Z`, and that write-back does not retrigger the workflow |

`go test ./... -race` is the gate. Integration tests that need Postgres read
`PLANTATION_TEST_DSN` and skip when it is unset. They truncate every table, so the
database it names must end in `_test`; given any other name they fail before connecting.

## 16. Species drafting

A person adding a plant whose species is not in the catalog can describe it and have an
OpenAI model draft the record, through the Responses API. This is the only use of a model
in the app. The provider sits behind the `species.Drafter` interface; the prompt, schema,
validation and storage flow below do not depend on it.

Where a species is stored, by the job or by the form, depends on who asked: the operator's
goes into the shared catalog, and anyone else's is private to their household (§17). "The
catalog" below means what that household can see: the shared species and its own.

**What the model is asked for, and what it is not.** The form collects identity: a name, optional label text and
optional notes. It does not ask where the plant will live — that is set on each plant, and
one species record serves plants in both places, so the model is told to describe the
species for both (its indoor rest period, and `only_in` on any task that is place-specific).
The model returns the horticultural constants (`kc`, `mad`, `substrate`, dormancy, minimum
temperature), the text fields, the care tasks, and a self-assessment: `confidence`,
`identified_as`, `alternatives`, `reasoning`. It is **not** asked for `base_interval_days`,
`min_interval_days`, `max_interval_days` or the slug. The intervals are computed by running
the real `care.ScheduleWater` at the reference point (`catalog.ModelledIntervalDays`) with
generous bounds around it (`species.IntervalBounds`), so the §7.6 consistency check passes
by construction instead of by the model guessing a compatible number. The slug is the
scientific name in kebab-case, derived in code. A slug has at most 200
characters and `max_interval_days` is at most 3650, whoever wrote the species.

**One gate.** A draft is converted to a `domain.Species` and run through `catalog.Validate`,
the same function a hand-typed species passes. If it fails, the model is shown the errors
and gets one correction. A second failure is not retried: the draft is returned with its
problems and shown on the species form beside the fields they belong to. Declarable task
kinds exclude `water` (scheduled from the reservoir model) and `inspect` (log-only).

**A species already in the catalog is offered before a draft is paid for.** The typed
name is compared with every species, ignoring case and punctuation: a match on the slug,
the scientific name, the common name or the genus alone shows those species instead of
calling the model. A name can still mean a different plant, so the same page offers to
draft anyway. A match spends none of the hourly allowance.

**A clean draft is saved without confirmation, unless confidence is low.** This is a
deliberate trade: the person gives up the review step for speed, so a confidently wrong
identification or a plausible-but-wrong constant is stored as drafted. It stops at `low`,
where the model itself says it may have the wrong plant. The background job stores a
high- or medium-confidence draft the moment it passes `catalog.Validate`, with
`origin = 'ai'`, `ai_model` and `ai_drafted_at`. The person lands on the add-plant form
with the species selected and a note that it was saved without review, linking to its edit
page — the only prompt left to check the numbers. Three cases stop short of saving:

- problems that survived the correction round: the draft cannot be stored, so it is shown
  on the species form beside its errors, and `POST /species/new` stores the fixed version,
  re-validating what was submitted. It is stored as `ai` only if the submission carries a
  complete claim (`ai_model` and a parseable timestamp); anything else is `manual`;
- low confidence: the draft is shown on the same form with the model's alternatives, and
  saved the same way. If its slug already exists the form says so;
- any other draft whose slug already exists: nothing is overwritten, and the page offers
  the existing species instead.

**Interval recompute.** The intervals derive from kc, mad and substrate. If a person changes
those and leaves the intervals as they were rendered, the server recomputes them and shows
the form again instead of saving, so new numbers are never stored unseen. Intervals the
person changed themselves are kept. A hand-entered species with all three blank has them
filled in.

**Asynchronous.** Drafting can outlast the ~100 s a Cloudflare tunnel waits on a silent
request, so `POST /species/draft` returns at once and `/drafts/{id}` is polled. Jobs live in
memory (§14: one replica) and are dropped after 30 minutes; a restart loses only in-flight
drafts. A job belongs to the household that started it (§17).

**Cost control.** Three limits, each checked before the model is called:

- **An allowance per household:** 10 drafts in its first 30 days, then 3 in a calendar month
  of its own timezone. In the month its first 30 days end, only drafts after them count
  against the 3. The operator has no allowance, because what they draft is for every
  household and they pay for it.
- **A budget for the deployment:** `PLANTATION_DRAFT_BUDGET_USD` in a calendar month, UTC. A
  draft starts only if the month's spending, plus the most one draft can cost, stays within
  it. The operator's drafts count here.
- **A burst limit:** an in-process token bucket allows each household 10 drafts an hour, the
  operator's included, so a page refreshed in a loop costs little.

`species_drafts` has a row per draft, written before the model is called with the most the
draft can cost, and settled when it ends with what the tokens cost at the model's list
price. A draft that ended in an error, or could not be saved, uses up no allowance, but what
it cost counts against the budget. When a call ends without saying what it used, as a
timeout does, the most it can cost stands. So does it for a draft that a restart cut off,
which stops counting against the allowance after 10 minutes. Prices are in
`internal/species`, by model; a model that is not there is counted at the dearest price
known, and startup logs that. When a limit is reached the page says so, and when drafting
comes back, and offers the manual form.

An exhausted account (OpenAI's `insufficient_quota`, which arrives as a 429) is reported
as such rather than as a rate limit, because waiting does not fix it.

**Request shape.** One call to the Responses API with the frozen prompt as `instructions`,
the form's fields as the user input, and a strict `json_schema` text format. `store` is
false: the record is validated and stored here, and the provider has no reason to keep the
conversation. The correction round replays the first answer verbatim as an assistant turn
rather than relying on server-side conversation state.

**Failure is never a 500.** No key, an expired key, a rate limit, a refusal, a truncated
response or an unreachable API all end at a message and the manual form. Users are shown a
fixed message per failure class, never the underlying error.

**Known gap.** A modelled base interval of 1 day (gritty cactus mix with kc ≥ 0.9 and
mad ≤ 0.3 — a moisture-lover in succulent mix) cannot satisfy `1 ≤ min < base`. It is
reported as a `min_interval_days` error rather than stored.

## 17. Households

A **household** is the unit of isolation: the people who share one set of plants. Every
plant belongs to exactly one, and everything a person sees or changes is reached through
it. This section is where the rule lives; other sections point here.

Everything the app holds is either **scoped** — it belongs to one household and is only
read or written on that household's behalf — or **shared** — one copy serves the whole
deployment.

| | Scoped | Shared |
|---|---|---|
| Tables | `household_settings`; `notification_targets`; `rooms`; `household_tokens`; `species_drafts`; `plants`, and through `plant_id` `care_tasks` and `care_events`; `tado_token`; `room_climate_samples`; `notifications`; `memberships`; `invitations`; `species` with a `household_id`, and through `species_id` their `species_tasks` | `households`; `species` with none, and their `species_tasks`; `weather_daily`; `users`, `sessions` and `sign_in_links`, which belong to a person |
| In-memory state | species draft jobs and the draft rate limit (§16); Tado device-flow state and the raw-response ring (§10.2); the scheduler's lost-token flag | the scheduler lock and last-tick time |
| Configuration | timezone, digest hour, location and notification target (§18) | every variable in §12 |

**Scope is an argument.** Every `internal/store` repository method takes a
`domain.HouseholdID` as its second parameter, directly after the context, and every
statement it runs is held to that household. The shared methods are a closed list, kept by
the **scope guard**, a test in `internal/store` that fails when a method is neither
scoped nor listed:

- `HouseholdRepo.Create`, `HouseholdRepo.Get` and `HouseholdRepo.List`;
- every method of `WeatherRepo`;
- `SpeciesRepo.CreateShared` and `SpeciesRepo.UpdateShared`, which are the operator's;
- every method of `UserRepo` and `SessionRepo`, which answer for a person and are how a
  request's household is found (§19);
- `HouseholdTokenRepo.Household`, which is how a script's household is found (§20);
- `DraftRepo.Start` and `DraftRepo.Spent`, which hold every household's drafts to one budget
  (§16);
- `NotificationRepo.StaleClaims` and `RetentionRepo.PurgeOlderThan`, which are
  deployment-wide maintenance.

Adding to that list is an amendment to this section. The same argument runs through §4's
interfaces and every consumer-defined interface in `web`, `scheduler`, `notify` and
`climate/tado`. The household is never carried in a `context.Context` value: a missing
argument fails the build, while a missing context value fails a request in production.

**Ownership runs through the plant.** `care_tasks` and `care_events` carry no household
column. They belong to whichever household owns their plant, and every statement touching
them joins `plants` on `household_id`. That leaves one column to get right, and
`care_events` — the only irreplaceable table (§5) — is never rewritten for tenancy.

**Absent, not forbidden.** To a caller, a row in another household does not exist: the
store returns `ErrNotFound` and the UI answers 404. A 403 would confirm the id is real.
Batch reads drop ids from other households without an error.

**Species are shared or private.** A species with no household is in the shared catalog:
every household can use it and only the operator can change it, because an edit moves
everybody's schedules. A species with a household is private: its members can use and
change it, and to anyone else it does not exist. So a household whose species the catalog
lacks adds its own. `SpeciesRepo.List` and `Get` answer with both kinds, and `Create` and
`Update` touch only the household's own.

A species is identified by its `id`. Its slug is unique within its scope, so two households
can each have a private `monstera-deliciosa`. A household cannot add a species whose slug it
can already see. The operator can later add a shared one that some household also has
privately; that household then sees both, and its plants stay on the one they reference.

**Row-level security stands behind the argument.** Every scoped table has a policy, forced
so that it binds the owner the app connects as. A row is visible only when its household is
the one named in the setting `plantation.household_id`, or when `plantation.all_households`
is `on`. With neither, nothing is visible. The policy on `species` also shows, but does not
let anyone change, the shared rows.

Every repository method runs its statements in a transaction that begins by naming its
household; the shared methods that read scoped tables, and migrations, ask for all of them
instead. Statements keep their own `household_id` conditions: the policy is what makes a
forgotten one return too little rather than somebody else's plants. A superuser, or a role
with `BYPASSRLS`, is bound by no policy, so the app logs at startup whether the backstop is
in force.

**Where a request's household comes from.** `web.Server` holds one resolver,
`Actor func(*http.Request) (Actor, error)`, called once per request before any handler
logic. An `Actor` is the household with its settings, the signed-in user, and whether they
are the operator, so one resolution serves the whole request. With sign-in off it is
always the default household and the operator. With sign-in on it comes from the session
(§19).

**The default household.** Migration `0006` creates it with the id
`domain.DefaultHouseholdID` and the name `Home`, and gives it every existing plant,
notification and climate sample, and the Tado link. A fresh database gets it too, so a
self-hosted deployment is the hosted service with one household.

**The scheduler serves every household** on each tick (§9).

**Logging.** `household_id` is a random identifier, not personal data. It may be logged,
and every log line about scoped work carries it.

## 18. Household settings

What a household decides for itself is a row it owns, not a variable the operator sets:

| Setting | Stored in | Without it |
|---|---|---|
| timezone | `household_settings.timezone` | always present |
| digest hour | `household_settings.digest_hour` | always present, 9 by default |
| location | `household_settings.latitude`, `.longitude` | no weather: outdoor plants fall back as §7.6 says, and there are no frost, heatwave or rain alerts |
| notification target | `notification_targets` | no notifications (§8) |

Everything else in §12 stays the operator's, the base URL and the on/off switches included.

**Settings travel with the household.** `HouseholdRepo.Get` and `List` return
`domain.Household` with its settings filled in. Code that needs a timezone, an hour or a
location takes the `domain.Household`; code that only needs scope keeps taking the
`HouseholdID`. Neither `scheduler.Loop`, `web.Server` nor `weather.Service` holds a
timezone or a location of its own. A leftover deployment-wide default is how one household
would quietly get another's.

**The webhook does not.** It is read only by `internal/notify`, at the moment of sending,
through `NotificationTargetRepo`. The web UI can set it, remove it and ask whether there is
one, and its interface has no method that returns it.

**A timezone has two readers.** Go computes dates with it and Postgres groups climate
samples by it (§7.3), so a name is stored only if both know it. `""` and `Local`, which
`time.LoadLocation` accepts, are refused. If a stored name later stops loading, that
household is reported and skipped, and the others are served: `HouseholdRepo.List` returns
every household it could read, along with an error naming the ones it could not.

**Coordinates are rounded to 3 decimals before they are stored**, the precision of
`location_key`. Nothing uses more, and a stranger's exact address is not worth holding. The
rounding must leave `Key()` unchanged, or the household's weather history is orphaned.

**The seeds.** Migration `0008` creates both tables empty, because SQL cannot see the
environment. After migrating, `cmd` calls `HouseholdRepo.ImportSettings` for the default
household with §12's seeds. In one transaction it inserts the settings row if there is none
and, only if it did, the notification target. So:

- an existing deployment keeps its timezone, hour, location and channel across the upgrade
  with nobody doing anything;
- after that the settings page is the only authority. Editing a seed does nothing, and a
  webhook removed on the page does not come back at the next restart;
- the seeds can be deleted from the deployment once the first boot has succeeded. If the
  import is needed and `PLANTATION_TZ` is unset, startup fails as a failed migration does;
- when the row already exists and a seed is still set, startup logs the names, never the
  values, of the variables it is ignoring.

**Changing a setting** never rewrites history. Events are instants, so after a timezone
change some of them count from the neighbouring day. A new location starts
with the seven past days a refresh brings (§10.1), and older days use the trailing mean
until `backfill-weather` is run.

## 19. Accounts and sign-in

**Off until switched on.** `PLANTATION_SIGN_IN_ENABLED` is false by default. While it is, the
app behaves as it did before accounts existed: every request is the default household's and
the operator's, there is no cookie, and Cloudflare Access is what keeps strangers out (§14).

**An account is an email address somebody has proved is theirs.** There are two proofs and
both end in the same account:

- **an emailed link**, which proves the address by reaching it;
- **Google**, when Google itself vouches for the address: `email_verified`, and the address
  is Gmail's or the token carries `hd`, the mark of a Workspace domain. A Google account can
  also be opened with an address from elsewhere. Google checked that one once and does not
  know who holds it today, so it is refused, and the person is told to use a link.

There are no passwords. Google's `sub` is not stored: it would only matter if the address
were not the identity. Someone who changes address gets a new account and is invited again.

**Who may sign in.** The operator, anyone with an account, anyone with an open invitation
and, when `PLANTATION_SIGN_UP_OPEN` is true, anyone at all. The account is created at the
first successful sign-in.

**Asking for a link gives nothing away.** The answer is the same sentence whether or not the
address may sign in, and it does not wait for the mail server, whose delay would tell. An
address that may not sign in is sent nothing.

**Links.** 32 random bytes, stored as their SHA-256, good for 15 minutes and for one
sign-in. Opening one shows whose account it signs in to and a button: mail scanners fetch
links, and a fetch must not spend it.

**Limits on email.** At most 5 emails an hour go to one address and 100 an hour in all,
invitations included. Only emails that would really be sent count, so asking for links to
strangers' addresses uses up nobody's share. Being over the limit does not show: the answer
is the usual sentence.

**Google.** The authorization code flow with PKCE. The state, the nonce, the verifier and
the page to return to are held in a cookie for 10 minutes, and a callback whose state does
not match it is refused. The ID token comes straight from Google's token endpoint over TLS,
in answer to our client secret, so its signature is not checked, which Google's
documentation allows for exactly this case. Its issuer, audience, expiry and nonce are.

**Sessions.** The token is 32 random bytes. The cookie holds it and the database holds its
SHA-256, so a stolen backup signs nobody in. The cookie is `HttpOnly`, `SameSite=Lax` and,
on https, `Secure` with the `__Host-` prefix. A session ends 30 days after it was last used
and a year after it began. The time of last use is written at most once a day.

**After signing in** a person goes to the page they first asked for, which is what makes the
links in a digest work. That destination is only ever a path on this site.

**Households and people.** A person can belong to several households, and works in one at a
time: `users.household_id`, or the one they joined first when it is empty. A household's
members are equals: each can change everything in it, invite others and remove others. Its
last member cannot leave, because nothing would own the plants.

Switching household in one tab must not send another tab's half-filled form to the wrong
one, so a form that creates something or changes settings names the household it was
rendered for, and is refused with 409 if that is no longer the one in use.

**Invitations.** A member invites an address. Whoever proves that address can accept, so
there is no secret in the invitation and nothing to forward. It lasts 14 days, and inviting
an address again renews it. A household has at most 10 open. If the deployment can send
email, the invitation is emailed; either way the page says to sign in with that address.
Accepting is always a click, never a side effect of signing in: otherwise anyone could move
a stranger into their household.

**The operator** is whoever signs in with `PLANTATION_OPERATOR_EMAIL`. It is configuration,
not a row, so nobody can be promoted from inside the app. At every start with sign-in on,
that address is given an account and made a member of the default household, so correcting a
mistyped address is enough to get in.

**The way back in.** `plantation sign-in-link [email]` prints a link, for the operator
unless another address is given, without sending anything. Whoever can run a command in the
pod already holds the database. It is there for the day Google or the mail server does not
work, and before relying on either.

## 20. Rooms

A **room** is a place in a household whose temperature and humidity are known. A plant
names its room by the room's id, and the care engine reads the room's samples (§7.3). Where
the samples come from is the room's **source**:

| Source | Its samples |
|---|---|
| `tado` | read by the scheduler (§9) from the room of the linked Tado home whose id is `tado_room_id` |
| `preset` | none: a person says what the room is usually like, and that stands for every day |
| `posted` | sent by a script to `POST /api/v1/rooms/{id}/readings` |

**A preset is the default.** It needs no thermostat, sensor or script, so it is what the
rooms page offers first. The page asks what the room is like and turns the answer into
numbers a person can change:

| Answer | Temperature | Humidity |
|---|---|---|
| Like most rooms | 21 °C | 50 % |
| Cool | 17 °C | 55 % |
| Warm and dry, near a radiator | 23 °C | 35 % |
| Humid, like a bathroom | 22 °C | 65 % |

The answer itself is not stored, only its numbers, and the API takes nothing else. They are
held to §7.3's limits for a believable reading. A room keeps its source for good.

**A person adds rooms.** Linking Tado adds none: the rooms page offers the ones Tado
reports and the household lacks, each with Tado's name for it, and one click adds one.
Adding them unasked would bring a deleted room back at the next sample. Only a Tado room
with an active plant in it is sampled.

A household has at most 50 rooms. Changing what a room is called changes nothing else.
Deleting one deletes its samples and leaves its plants, which are then scheduled as plants
whose climate is unknown.

**Migration `0012`** gave every Tado room id in use, on a plant or on a sample, a room of
its own named `Tado room <id>`, because the name Tado shows was never stored. The rooms page
shows Tado's name beside it whenever Tado answers, so that a person can tell which is which.

**Posted readings.** The request names one room and carries up to 500 readings, each a
temperature, a humidity and optionally the time it was taken, now by default. A time more
than 5 minutes ahead or more than 14 days back is refused, and refuses the request. A
reading §7.3 would call a sensor fault is counted and dropped, as one from Tado is.
Times are cut to 5 minutes, and a room keeps the first reading of each 5: so a repeated
request changes nothing, and a script in a loop cannot fill the table.

**A household token** is what a script sends, as a bearer token. It is `sgh_` and 32 random
bytes; the database holds its SHA-256, and the token is shown once, when it is made. It can
post readings to its household's `posted` rooms and do nothing else, so one left in a
script on a Raspberry Pi gives away nobody's plants. A household has at most 10, each with a
name, and any member can delete any. `last_used_at` is written at most once an hour.

## 21. API

Everything a person can do on §11's pages, except signing in, they can do as JSON under
`/api/v1`. The pages and the API are two faces of one set of rules: a value one refuses the
other refuses, for the same reason, because both call the same function.

**The document.** `GET /api/v1/openapi.json` is an OpenAPI 3.1 description of every route. It is
built from the route table and the Go types the handlers take and return, so it cannot
describe something else, and a copy is kept in the repository so that a change to the API
shows in a diff. It is served to anybody, session or not: it describes the software, which
is public, and holds nothing of a deployment's.

**Who is asking** is answered as on the pages: the default household while sign-in is off,
the session cookie while it is on (§19). `readings` alone takes a household token instead
(§20). Signing out needs no session, so it also works with one that has ended. A request from another site is refused, and every body must be `application/json`,
which no form on another site can send.

**Which household.** A client that may have been left open says which household it means,
in a `Sillgrove-Household` header. A write that names one the session is no longer using is
refused with 409, as a form is (§19).

**Errors** are one shape, whatever raised them:

```json
{"error": {"code": "invalid", "message": "Some values were not accepted.",
           "fields": {"pot_diameter_cm": "Pot diameter must be 4–200 cm"}}}
```

| Status | `code` | When |
|---|---|---|
| 400 | `malformed` | the body is not the JSON the route takes; an unknown property counts |
| 401 | `signed_out` | no session, or no such token |
| 403 | `forbidden`, `cross_site`, `no_household` | not allowed; from another site; signed in and in no household |
| 404 | `not_found` | no such thing, or somebody else's (§17) |
| 409 | `conflict`, `household_changed` | it already exists, or the thing is not in a state that allows it |
| 415 | `not_json` | the body is not declared as JSON |
| 422 | `invalid` | read and refused; `fields` says which and why. A property the route needs and the body lacks is `Required` |
| 429 | `rate_limited` | no draft can start for now: one of §16's limits is reached, and `message` says which and until when |
| 503 | `unavailable` | this deployment has the feature switched off, or Tado did not start a link when asked |
| 500 | `internal` | ours; the cause is in the log and not in the answer |

**Values.** Property names are `snake_case`. An instant is RFC 3339 in UTC, a day is
`YYYY-MM-DD` in the household's timezone, and something absent is `null` rather than
missing. Text cannot contain a NUL, which Postgres does not store. `PUT` replaces the whole of what it names. A list is `{"items": […]}`, so that it
can gain a property beside them.

**Care events are safe to send twice.** The client chooses the event's id, a UUID, before
its first attempt. Sent again with the same id for the same plant and task, the event is not
logged again, and the answer is the stored event with 200 instead of 201. The same id with
another task is a 409. An event can be up to 365 days old and at most 5 minutes in the future, for a phone that was
offline and a clock that is fast; one in the future is logged as now. Undoing one twice is as good as undoing it once,
and a retry that arrives after the undo leaves it undone.
