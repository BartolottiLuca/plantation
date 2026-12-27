# C45 — The rest of the pages, through the API

**Depends on:** C44. **Blocks:** C46.

**Owns:** `internal/web/**`.

## Goal

What is left of §11 that is not signing in: species drafts, settings, the webhook, Tado's link,
diagnostics, people, the account and starting a household. The contract is [SPEC.md](../SPEC.md) §21.

## What to build

1. Those routes, over the functions the pages already use.
2. **While sign-in is off**, the people and account routes answer 404, as their pages do.
3. **Somebody with no household** can read who they are, answer invitations and start one. Everything
   else answers `no_household`.

## Definition of done

- `go test ./internal/web/... -race` passes.
- No response holds a webhook URL, and no log line holds an email address.
