# C21 — Tado per household

**Depends on:** C20. **Blocks:** C23, C24.

**Owns:** `internal/climate/**`.

## Goal

Each household has its own Tado link: its own rotating token, its own home, its own room
readings. The rules are [SPEC.md](../SPEC.md) §10.2, which now hold for every household
independently, and §17.

**This is the card where a mistake costs a manual re-link.** The token chain breaks if
one household's refresh ever spends, overwrites or reads another's token.

## What to build

1. **`climate.IndoorClimateProvider` and `NoopClimate`** as SPEC §4 declares them.

2. **`tado.Client`.** `WaitForLink`, `Refresh` and `Status` take `hh` as their second
   parameter and work on that household's `tado_token` row through C20's
   `TadoTokenRepo`. `StartDeviceFlow` and `NeedsRefresh` keep their signatures: the
   first only talks to Tado, the second is a pure function of a token.

3. **`tado.Sampler`.** `Rooms`, `Sample` and `Status` take `hh` as their second
   parameter; `LastDebugBodies` takes `hh`. The home id, the rooms and the samples it
   stores are that household's. Its `TokenRepo`, `ClimateStore` and `PlantRooms`
   interfaces follow the signatures C20 merged.

4. **In-memory state keyed by household** (SPEC §10.2): the raw-response ring holds one
   ring per household, so `LastDebugBodies(hh)` returns only what that household's own
   requests received.

## Definition of done

- `go test ./internal/climate/... -race` passes.
- `TestRefresh_ConcurrentNoDoubleSpend` still holds for one household.
- A new test runs two households refreshing concurrently against one `httptest` server
  and asserts each household's refresh token is spent exactly once and each row ends
  holding its own new token.
- `invalid_grant` for household A sets A to `needs_reauth` and leaves B `linked` with
  its tokens unchanged.
- Samples for room `"1"` in household A and room `"1"` in household B are stored and
  read back separately.
- `LastDebugBodies(A)` contains no body from a request made for B.
- No token, for any household, appears in a log line.
- Report every changed exported signature in your summary. C23 and C24 are written
  against that list.
