# C47 — A curated catalog

**Depends on:** —. **Blocks:** C50.

**Owns:** `internal/store/migrations/0015_seed_catalog.sql`, `internal/domain/**`, the species list in
`internal/web`, `AGENTS.md`.

## Goal

A new household finds its plant in the list instead of describing it. The contract is
[SPEC.md](../SPEC.md) §5.

## What to build

1. **Migration `0015`**: about thirty common houseplants and herbs with their tasks, `origin = 'seed'`.
   It inserts a species only if the shared catalog lacks its slug, and tasks only for a species it
   inserted. The care advice of a plant that harms cats or dogs says so.
2. **The `seed` origin**, shown as "Curated" in the species list and in the API.

## Definition of done

- A fresh database holds the catalog, and every species passes `catalog.Validate`.
- Over a database with an edited, a retired and a private species of the same slugs, nothing that was
  there changes.
- A person has read the list.
