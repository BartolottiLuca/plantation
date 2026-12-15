# C25 — Wiring, and the rehearsal against live data

**Depends on:** C23, C24. **Blocks:** merging the `households` branch to `main`.

**Owns:** `cmd/plantation/main.go`, `deploy/README.md`.

## Goal

Put the pieces back together so the tree is green, then prove the migration on a copy of
the real database before it is allowed near the real one. This card is the gate for the
whole phase ([ROADMAP.md](../ROADMAP.md), phase 1).

## What to build

1. **Wire `serve`.** Construct `store.HouseholdRepo` and hand it to the scheduler as
   `Loop.Households`. Give `web.Server` a `Household` resolver that returns
   `domain.DefaultHouseholdID` for every request (SPEC §17). Update the nil-guarding
   adapters and `Env: loop.PlantEnv` to the signatures C23 and C24 reported.

2. **`send-test-digest [household-id]`.** An optional positional household id, in the
   way `backfill-weather` takes its optional day count. It defaults to
   `domain.DefaultHouseholdID`, and an id that is not a UUID or names no household is a
   usage error with exit code 2.

3. **The rehearsal, written down.** Add to `deploy/README.md`, beside "Restoring", the
   steps to dump the live database, restore it into a scratch Postgres, boot this
   branch's binary against it, and compare. Then run it. While in that file, retitle it
   for Sillgrove (SPEC §1, "Name"); its commands and values keep their identifiers.

## Definition of done

- `go build ./...`, `go vet ./...` and `golangci-lint run` are clean, and
  `go test ./... -race` passes with `PLANTATION_TEST_DSN` set.
- Booted with the README's three-variable local configuration against a fresh
  database, the dashboard renders, and a plant can be added, watered and the watering
  voided.
- The rehearsal has been run against a copy of the live database, and your summary
  reports, before and after migration `0006`:
  - the row counts of `plants`, `care_events`, `care_tasks`, `notifications` and
    `room_climate_samples`, which must be equal;
  - the `state` of the Tado link, which must be unchanged, with the next scheduled
    token refresh succeeding;
  - the dashboard's due date for every plant, which must match the live instance's on
    the same day.
- `households` holds exactly one row after the rehearsal, with the default id.
- Any difference found in the rehearsal is reported, and the branch stays unmerged
  until it is explained.
