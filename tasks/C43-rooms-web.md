# C43 — Rooms and tokens on the pages

**Depends on:** C41, C42. **Blocks:** C44.

**Owns:** `internal/web/**`.

## Goal

A person can add, rename and delete rooms, make a token for a script, and say which room a plant is
in. The contract is [SPEC.md](../SPEC.md) §20 and the routes in §11.

## What to build

1. **`/settings/rooms`** as §11 lists it. A room fed by posted readings shows the request that feeds
   it. A new token is on the page that made it and on no other.
2. **The plant form** offers the household's rooms and asks Tado nothing. With exactly one room, a new
   plant starts in it. With none, the form links to the rooms page.
3. **`/settings/tado`** links to the rooms page once the home is linked.

## Definition of done

- `go test ./internal/web/... -race` passes.
- Two households' rooms and tokens never show on each other's pages, and each other's ids answer 404.
- A token's text is in one response body and in no log line.
