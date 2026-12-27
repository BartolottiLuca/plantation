# C44 — The API, and plants through it

**Depends on:** C43. **Blocks:** C45, C46.

**Owns:** `internal/web/**`.

## Goal

A client with no HTML can run a household's plants. The contract is [SPEC.md](../SPEC.md) §21.

## What to build

1. **The frame.** One table of routes, each a function from a Go type to a Go type. It decides who is
   asking, reads and checks the body, and turns every error into §21's shape, those raised before a
   handler runs included.
2. **The document**, built from that table, served, and committed as `internal/web/openapi.json`. A test
   fails when the two differ and says how to update it.
3. **Routes** for who is asking, the schedule, plants, care events, task controls, species, rooms and
   tokens.
4. **One set of rules.** Where a page parses and checks a value in one step, split it, so that the API
   calls the check and copies nothing.

## Definition of done

- `go test ./internal/web/... -race` passes, the page tests unchanged by step 4.
- §15's API row holds for these routes.
