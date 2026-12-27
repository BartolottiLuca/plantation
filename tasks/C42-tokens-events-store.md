# C42 — Household tokens, and care events with a client's id

**Depends on:** —. **Blocks:** C43, C44, C46.

**Owns:** `internal/store/**`, `internal/domain/**`.

## Goal

Give a script a way to say which household it is, and give a client a way to send a care event twice
without logging it twice. The contract is [SPEC.md](../SPEC.md) §20 and §21, with the tables in §5.

## What to build

1. **Migration `0013_household_tokens.sql`** and **`HouseholdTokenRepo`**: `List`, `Create` (an 11th is
   `ErrTooMany`) and `Delete` are scoped. `Household` finds the household of a token's hash and is on
   §17's shared list. It writes `last_used_at` at most once an hour.

2. **Migration `0014_care_event_uid.sql`.** Every event gets an id, unique within its plant.

3. **`CareEventRepo.AddOnce`** stores an event under the id it carries, or returns the one already
   there and says so. The same id for another task is `ErrConflict`.

4. **`CareEventRepo.VoidUID`** undoes an event by plant and id. Undoing one again succeeds.

5. **`CareEventRepo.History`** lists a plant's events that are not undone, newest first, in one query.

## Definition of done

- `go test ./internal/store/... -race` passes with `PLANTATION_TEST_DSN` set.
- `0014` over a seeded database changes no value of any existing event.
- Ten concurrent `AddOnce` calls with one id leave one event, and all ten return it.
