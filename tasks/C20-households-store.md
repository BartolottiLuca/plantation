# C20 — Households in the domain and the store

**Depends on:** —. **Blocks:** C21, C22, C23, C24.

**Owns:** `internal/domain/domain.go`, `internal/store/**`.

## Goal

Give every plant an owner, and make the store unable to read or write a row without
being told whose it is. The rule is [SPEC.md](../SPEC.md) §17; read it before the rest
of this card.

This card changes every scoped repository signature, so `web`, `scheduler`, `notify`,
`climate` and `cmd` stop compiling when it lands. That is expected: C21 to C25 repair
them, and the work sits on the `households` branch until they have
([ROADMAP.md](../ROADMAP.md)).

## What to build

1. **The nouns.** `HouseholdID`, `Household` and `DefaultHouseholdID`, exactly as SPEC §3
   declares them.

2. **Migration `0006_households.sql`**, taking the schema from where `0005` leaves it to
   SPEC §5:
   - create `households` and insert the default household: id
     `domain.DefaultHouseholdID`, name `Home`;
   - give `plants`, `notifications` and `room_climate_samples` a `household_id` — add
     it nullable, set every existing row to the default household, then make it
     `NOT NULL` with its foreign key;
   - index `plants (household_id)`;
   - replace the unique key on `notifications.dedupe_key` with
     `(household_id, dedupe_key)`;
   - replace the primary key of `room_climate_samples` with
     `(household_id, tado_room_id, observed_at)`;
   - re-key `tado_token` from the `id = 1` singleton to `household_id`. The row that
     exists — `0001` seeds one, and the live database has a linked one — becomes the
     default household's, with every token column intact.

   The file names neither `care_events` nor `care_tasks` (SPEC §17, "Ownership runs
   through the plant").

3. **`HouseholdRepo`** in `household.go`: `Create(ctx, name)`, `Get(ctx, id)`, and
   `List(ctx)` ordered oldest first, which is the order SPEC §9 runs households in.

4. **Scope every repository.** Each method not on §17's shared list takes
   `hh domain.HouseholdID` as its second parameter. What §17 does not spell out:
   - Convert at the SQL boundary with `uuid.UUID(hh)`.
   - `PlantRepo.Create` stamps the household; `Get`, `Update`, `Delete` and `List` are
     held to it, and a plant in another household is `ErrNotFound`.
   - `CareEventRepo` and `CareTaskRepo` writes prove ownership inside the statement
     that writes — `INSERT … SELECT … FROM plants WHERE id = $plant AND
     household_id = $hh` — and return `ErrNotFound` when it inserts nothing. A separate
     check before the write would leave a window between the two.
   - `CareEventRepo.Void` reaches the event through its plant's household.
   - `LatestByKindForPlants` and `ListForPlants` stay one query each and drop ids
     from other households without an error.
   - `TadoTokenRepo.Load` returns `TadoToken{State: TadoUnlinked}` and a nil error
     when the household has no row. `WithLock` inserts the missing row inside its own
     transaction, then takes `FOR UPDATE` on it.
   - `NotificationRepo.Claim` and `RecordSkipped` conflict on
     `(household_id, dedupe_key)`. `store.Notification` gains `HouseholdID`, and
     `StaleClaims` fills it, so the sweep can settle each row for its owner.

5. **The scope guard** (SPEC §17). A test that finds every exported method on a
   `*…Repo` receiver by parsing the package source with `go/parser`, and fails unless
   the method's second parameter is `domain.HouseholdID` or the method is on §17's
   shared list. Parsing the source means a repository added later is covered without
   anyone remembering to register it. The list in the test is the list in §17, entry
   for entry.

6. **The isolation test.** Two households, each with a plant of the same name, a Tado
   room `"1"`, a linked token, a climate sample at the same instant and a notification
   under the same dedupe key. Every scoped method is called for household A with A's
   ids, then with B's ids, and the test asserts the first sees only A's rows and the
   second gets `ErrNotFound` or an empty result and leaves B's rows unchanged.

## Definition of done

- `go build` and `go vet` are clean for `./internal/domain/...` and
  `./internal/store/...`, and `go test ./internal/domain/... ./internal/store/... -race`
  passes with `PLANTATION_TEST_DSN` set.
- Migrations run twice against a fresh database with identical end state (SPEC §15), and
  a fresh database holds exactly one household, the default one.
- A test migrates a database **seeded at `0005`** — plants, care events, care tasks,
  notifications, climate samples and a linked Tado token — and asserts every row
  survives, every plant, notification and sample belongs to the default household, and
  the token row keeps its state and all its token columns. Model it on
  `TestSpeciesMigrationOverALiveCatalogKeepsEverything`.
- Every scoped method the scope guard finds has an assertion in the isolation test. List
  the pairs in your summary.
- The scope guard has been seen to fail: add an unscoped method, watch it go red,
  remove the method.
- `0006_households.sql` contains no reference to `care_events` or `care_tasks`.
- Report the name of every changed method signature in your summary. C21 to C24 are
  written against that list.
