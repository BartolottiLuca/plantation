# C36 — Row-level security behind the store

**Depends on:** C34, C35. **Blocks:** C40.

**Owns:** `internal/store/**`, `cmd/plantation/runtime_test.go`, the backup job in `deploy/chart`.

## Goal

Make a forgotten `household_id` condition return too little instead of somebody else's plants. The
contract is [SPEC.md](../SPEC.md) §17, "Row-level security stands behind the argument".

## What to build

1. **Migration `0011_row_security.sql`.** Two functions, `current_household()` and
   `all_households()`, read the settings. Every scoped table gets row-level security, enabled and
   forced, and one policy. `species` and `species_tasks` get a second, for reading shared rows.

   It must be forced because the app connects as the role that owns the tables, and an owner is
   otherwise exempt.

2. **One way to run a statement.** Two helpers in `internal/store`: one begins a transaction by
   naming a household, the other by asking for all of them. The setting travels with `BEGIN`, so it
   costs no round trip, and it is local to the transaction, so a pooled connection never carries it
   to the next caller. Every repository method uses one of the two, and none touches the pool
   directly. A test reads the source and says so.

3. **Migrations** ask for all households for the whole pass, or a later data migration would
   silently change nothing.

4. **`RowSecurityInForce(ctx, pool)`** is false for a superuser or a role with `BYPASSRLS`. C40 logs
   it.

5. **Tests connect as an ordinary role.** The DSN's role in CI is a superuser, which no policy binds.
   The helpers create a database owned by a plain role and connect as that. `cmd`'s do the same.

6. **The backup job** passes `--enable-row-security` and sets `plantation.all_households`. Either
   without the other is a failed or an empty dump.

## Definition of done

- `go test ./internal/store/... ./cmd/... -race` passes with `PLANTATION_TEST_DSN` set, and the
  isolation test passes as an ordinary role.
- With A named, `SELECT * FROM t` returns only A's rows for every scoped table; with none named, no
  rows. An `INSERT` or `UPDATE` that would give a row to B fails.
- A test finds every table with a `household_id`, a `plant_id` or a `species_id` in the catalog and
  fails if one has no forced policy and is not on a short list with a reason.
- Taking the `household_id` condition out of `PlantRepo.List` still returns only A's plants. Say how
  you checked in your summary.
- A dump made with the job's own command, as the owner, restores with every row.
- The dashboard is still two queries for its events and controls, however many plants there are.
