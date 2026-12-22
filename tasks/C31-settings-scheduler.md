# C31 — Each household on its own clock

**Depends on:** C27, C28, C29, C30. **Blocks:** C33.

**Owns:** `internal/scheduler/**`, `investigation.md`.

## Goal

A tick serves each household by its own date, digest hour and location. The contract is
[SPEC.md](../SPEC.md) §9 and §18.

## What to build

1. **`Loop` loses `Location`, `DigestHour` and `LocationKey`**, with no replacement and no
   default. `today()` and `pastDigestHour()` take the household. `runScoped` and everything
   under it take a `domain.Household`; calls into the store still pass its `ID`.

2. **The tick, in SPEC §9's order.** Read the households once. Refresh the weather once per
   distinct `Coordinates.Key()`, skipping households with no location, each location under its
   own `activityTimeout`. Then the scoped runs, then the sweep and the purge.
   `Households.List` can return households and an error together: log the error and serve what
   came back.

3. **The sweep runs at minute 0 UTC.** There is no deployment timezone to ask any more, and in
   a half-hour zone the local minute differs. The purge's cutoff is a UTC date for the same reason.

4. **`PlantEnv(ctx, hh domain.Household, plant, species)`** uses that household's date and
   location, and passes its zone to `DailyMeans`. With no location it returns no outdoor days,
   as weather disabled does now. `outdoorSeries` follows. C32 declares the matching
   `web.EnvFunc`.

5. **`ops:weather_stale`** goes to the households at the stale location. For a location never
   fetched, the 24 hours count from `Settings.UpdatedAt`; today a missing fetch alerts at once,
   so a household would be warned a minute after entering its location.

6. **Take the settled item out of `investigation.md`:** "Deployment-wide alerts are sent once
   per household". Leave the other two; they are still open.

## Definition of done

- `go test ./internal/scheduler/... -race` passes.
- A test runs `America/Los_Angeles` with digest hour 20 and `Pacific/Auckland` with digest hour
  7, ticking every 30 minutes from 10 March to 10 April 2027, which holds the DST change of
  both. For each household: one digest or skip per local date, keyed by that date, sent on the
  first tick at or after its hour, and one frost alert per frost event. Compute the expected
  instants in the test from the zone, not from the code under test.
- `TestThirtyDaysOneDigestPerActionableDayAndOneFrost` still passes for two households in one
  zone.
- Changing a household's digest hour or timezone between ticks takes effect on the next tick,
  and no date gets two digests.
- Two households at one location cost one refresh, a third elsewhere costs its own, and when the
  first location's fetch fails the second still happens.
- A household with no location gets its digest and no weather alert of any kind.
- With `List` returning one household and an error, that household is served.
- `grep -rn 'time.UTC' internal/scheduler --include='*.go'` finds only the sweep and the purge
  outside the tests.
- Report the final signature of `PlantEnv` and the fields `Loop` lost. C33 wires both.
