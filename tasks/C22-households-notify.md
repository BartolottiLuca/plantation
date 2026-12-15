# C22 — Notifier per household

**Depends on:** C20. **Blocks:** C23, C24, C26.

**Owns:** `internal/notify/**`.

## Goal

Every notification is sent on behalf of one household, and a dedupe key is unique within
that household. The protocol is [SPEC.md](../SPEC.md) §8; the scoping rule is §17.

## What to build

1. **`Notifier` and `NoopNotifier`** as SPEC §4 declares them.

2. **`OutboxNotifier.SendOnce`** runs §8's four steps for the household it is given,
   through C20's `NotificationRepo`. `OutboxRepo` follows the signatures C20 merged.

3. **`SweepStale`** stays deployment-wide: it reads every household's stale claims in
   one call and settles each row with that row's `HouseholdID`.

4. **`RunSendTestDigest`** takes the household to send for, after the notifier.

Leave the product name inside message titles as it is. C26 owns those strings.

## Definition of done

- `go test ./internal/notify/... -race` passes.
- The same dedupe key sent for two households produces two posts; sent twice for one
  household it produces one.
- The simulated crash between claim and send still yields at most one duplicate
  (SPEC §15), and an empty message still records `skipped` — both for the household
  given and for no other.
- A sweep over stale claims from two households marks each row under its own household.
- The webhook URL appears in no log line and no error string.
- Report every changed exported signature in your summary. C23 and C24 are written
  against that list.
