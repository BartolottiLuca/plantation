# C26 — The name a person reads

**Depends on:** C22, C24 (both touch files this card edits). **Blocks:** —.

**Owns:** `internal/web/templates/**`, `internal/notify/format.go`,
`internal/notify/testdigest.go`, the tests that assert on the strings changed here, and
`README.md`.

## Goal

The product is called Sillgrove everywhere a person reads its name, and still called
`plantation` everywhere a machine does. The line between the two is
[SPEC.md](../SPEC.md) §1, "Name".

## What to build

1. **Pages.** The brand in the header and the suffix of every page title.

2. **Notifications.** The titles of the test digest and of ops alerts.

3. **`README.md`.** Retitle it and describe the product under its new name, with one
   sentence saying that code identifiers keep the old name and pointing at SPEC §1 for
   which ones. Every command, variable and path in it stays exactly as it is, because
   those are the identifiers. Replace "No accounts, no app, no cloud service" with what
   is true after phase 1: one household per deployment today, and
   [ROADMAP.md](../ROADMAP.md) for where it is going.

## Definition of done

- `grep -rn 'Plantation' internal cmd README.md` prints nothing. The search is
  case-sensitive on purpose: the lowercase identifier stays.
- `grep -rn 'PLANTATION_' README.md` prints the same lines as before this card.
- `go test ./internal/web/... ./internal/notify/... -race` passes.
- Every page in SPEC §11's route table shows `Sillgrove` in its title when loaded
  locally.
