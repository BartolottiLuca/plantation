# C49 — What drafting may cost

**Depends on:** —. **Blocks:** C50.

**Owns:** `internal/species/**`, `internal/store/**`, `internal/config/**`, `internal/web/**`,
`cmd/plantation/**`.

## Goal

No household, and no crowd of them, can run up the bill. The contract is [SPEC.md](../SPEC.md) §16.

## What to build

1. **Migration `0017_species_drafts.sql`** and `DraftRepo`: `Start` reserves the worst case under one
   lock, `Finish` settles it, `Count` and `Spent` answer the pages.
2. **The drafter** says what a draft used, whether or not it succeeded.
3. **Prices** by model, and the allowance's rule, in `internal/species`.
4. **The pages and the API** say what is left and when more comes.

## Definition of done

- §15's drafting limits row holds, with `-race`.
