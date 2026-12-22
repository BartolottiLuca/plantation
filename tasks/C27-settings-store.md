# C27 — Household settings in the domain and the store

**Depends on:** —. **Blocks:** C29, C30, C31, C32.

**Owns:** `internal/domain/**`, `internal/store/**`.

## Goal

Give every household its own timezone, digest hour, location and notification target, and
hand the first three out wherever a household is handed out. The contract is
[SPEC.md](../SPEC.md) §18, with the types in §3 and the tables in §5.

`ClimateRepo.DailyMeans` changes signature here, so `scheduler` stops compiling. That is
expected: C31 repairs it, and the work stays off `main` until then
([ROADMAP.md](../ROADMAP.md)).

## What to build

1. **The nouns.** `HouseholdSettings`, `Coordinates` and `Household.Settings`, exactly as
   SPEC §3 declares them. `Coordinates.Key()` formats as `weather.locationKey` does today;
   C29 deletes that copy and C33 the one in `cmd`.

2. **Migration `0008_household_settings.sql`** creates `household_settings` and
   `notification_targets` as SPEC §5 has them, and nothing else. It inserts no row and
   touches no existing table: SQL cannot see the values, so `ImportSettings` fills them.

3. **`HouseholdRepo`.**
   - `Create(ctx, name, settings)` writes the household and its settings in one
     transaction.
   - `Get` and `List` fill `Settings`, with `Zone` loaded. `List` returns every household it
     could read, oldest first, and an error naming the ones whose timezone does not load.
     Both a result and an error can come back; say so in its comment.
   - `UpdateSettings(ctx, hh, settings)` replaces all of them and sets `updated_at`.
   - `ImportSettings(ctx, hh, settings, webhook string) (imported bool, err error)`: one
     transaction, `INSERT … ON CONFLICT DO NOTHING` on the settings row, and the target
     only when that insert took effect and `webhook` is not empty.

   Every write rounds coordinates to 3 decimals by formatting with `%.3f` and parsing the
   result. Arithmetic rounding disagrees with `%.3f` on some halves, and then `Key()`
   changes and the household's weather history is orphaned.

   Every write also refuses a timezone Go or Postgres does not know, and `""` and `Local`,
   with the sentinel `ErrInvalidTimezone`. `*time.Location` proves only Go's half. Postgres
   answers `now() AT TIME ZONE $1` with SQLSTATE `22023` for a name it does not know.

4. **`NotificationTargetRepo`.** `Webhook(ctx, hh) (string, error)`, `""` when there is
   none; `HasWebhook(ctx, hh) (bool, error)`; `SetWebhook(ctx, hh, url)`;
   `ClearWebhook(ctx, hh)`, which succeeds when there is nothing to clear. No error it
   returns contains the URL. It does not check the URL; that is `notify.ParseWebhook` (C30).

5. **`ClimateRepo.DailyMeans(ctx, hh, roomID, zone, from, to)`** groups by civil day in
   `zone`, and its bounds are the instants local midnight falls on in `zone`, not UTC
   midnights.

6. **The scope guard** follows SPEC §17's shared list, which no longer covers all of
   `HouseholdRepo`. The isolation test gains the new scoped methods.

## Definition of done

- `go build` and `go vet` are clean for `./internal/domain/...` and `./internal/store/...`,
  and their tests pass with `-race` and `PLANTATION_TEST_DSN` set.
- Migrations run twice with identical end state. A database seeded at `0007` keeps every row
  of every table unchanged through `0008`.
- `ImportSettings` called twice with different values keeps the first. Called after
  `ClearWebhook`, it does not bring the webhook back.
- `Create` with a timezone Postgres refuses leaves no household behind.
- `Key()` is the same before and after a store round trip for a table of coordinates that
  includes negatives, `-0.0004` and values ending in 5 at the fourth decimal.
- A household whose stored timezone is edited to nonsense is named in `List`'s error, and the
  other household is still returned.
- `DailyMeans` puts a sample taken at 23:30 local on that local date, for a zone west of UTC,
  one east of it and one at a half-hour offset, and across a DST change.
- Two households: setting, reading and clearing A's settings and webhook leaves B's alone.
- Report every new and changed exported signature in your summary. C29 to C33 are written
  against that list.
