# C35 — Species are identified by id, and may be private

**Depends on:** —. **Blocks:** C36, C39.

**Owns:** `internal/domain/**`, `internal/store/**`, and the mechanical edits that keep
`internal/scheduler` and `cmd/plantation` compiling.

## Goal

Let a household add a species the shared catalog lacks, without anyone else seeing it and without
letting it change what others use. The contract is [SPEC.md](../SPEC.md) §17, "Species are shared or
private", with the types in §3 and the tables in §5.

## What to build

1. **The nouns.** `Species.ID` and `Species.HouseholdID`; `Plant.SpeciesID` replaces
   `Plant.SpeciesSlug`.

2. **Migration `0010_species_scope.sql`.** Every species gets an id and stays shared. `plants` and
   `species_tasks` move from the slug to the id, and lose the slug column. `care_events` and
   `care_tasks` are not named in the file: they carry task slugs, which do not change.

3. **`SpeciesRepo`.** Every method takes the household except the two that are the operator's.
   - `List(ctx, hh)` and `Get(ctx, hh, id)` return shared species and the household's own.
   - `FindBySlug(ctx, hh, slug)` returns the one the household can see, its own first.
   - `Create(ctx, hh, s)` stores a private species and returns it with its id. It is `ErrConflict`
     when the household can already see that slug.
   - `Update(ctx, hh, s)` changes a private species and is `ErrNotFound` for a shared one.
   - `CreateShared(ctx, s)` and `UpdateShared(ctx, s)` do the same for the shared catalog.

4. **`PlantRepo.Create` and `Update`** write nothing unless the species is shared or the
   household's own, in the same statement as the write, and answer `ErrNotFound`.

## Definition of done

- `go test ./internal/domain/... ./internal/store/... ./internal/scheduler/... -race` passes with
  `PLANTATION_TEST_DSN` set.
- A database seeded at `0009` with two species, tasks, plants and care events keeps all of them, with
  every plant on the species it had. `care_events` and `care_tasks` are identical.
- The shared catalog and two households each hold `monstera-deliciosa` with different numbers, and
  each household's plant is scheduled from the one it references.
- Household A cannot get, update or plant B's private species, and A's `List` does not hold it.
