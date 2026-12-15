# C23 — The scheduler serves every household

**Depends on:** C20, C21, C22. **Blocks:** C25.

**Owns:** `internal/scheduler/**`.

## Goal

One tick does the shared work once and the scoped work once for every household, and one
household's failure stays its own. The contract is [SPEC.md](../SPEC.md) §9 and §17.

## What to build

1. **A household source.** `Loop` gains `Households`, an interface with
   `List(ctx) ([]domain.Household, error)`; `*store.HouseholdRepo` satisfies it. The
   tick reads the list once. If the read fails, the tick logs it, runs the shared
   activities and leaves the scoped ones for the next tick.

2. **The tick, split as SPEC §9 splits it.** Weather refresh, the outbox sweep and the
   purge run once. Tado sampling, Tado token refresh, and digest + alerts run once for
   each household, each run under its own `activityTimeout`. A failed run is logged
   with `household_id` and the loop moves to the next household.

3. **Scope through every seam.** The consumer interfaces in `loop.go` follow the
   signatures C20, C21 and C22 merged. Every notification — digest, frost, heatwave,
   rain skip, ops — is sent for the household whose plants produced it.

4. **`PlantEnv(ctx, hh, plant, species)`.** The household is its second parameter; the
   room climate it reads is that household's. C24 declares the matching `web.EnvFunc`.

5. **The lost-token flag is per household**, so one household's lost Tado token raises
   an ops alert for that household only.

Timezone, digest hour and weather location stay the deployment's (SPEC §12): every
household gets its digest at the same local hour. ROADMAP phase 2 changes that.

## Definition of done

- `go test ./internal/scheduler/... -race` passes.
- `TestThirtyDaysOneDigestPerActionableDayAndOneFrost` runs with two households and
  asserts, for each of them separately: exactly one digest per actionable day, none on
  empty days, one frost alert per forecast frost event regardless of poll count.
- A test where household A's plant read fails on every tick shows B still receiving its
  digest that day, and A's failure logged with A's `household_id`.
- A test where household A's Tado token is lost shows an ops alert claimed for A and
  none for B.
- Weather refresh, sweep and purge each run once per tick with two households present.
- `TestDigestHonoursTaskControls` and `TestHeatwaveAlertOncePerForecastDay` still pass.
- Report the final signature of `PlantEnv` and of `Loop.Households` in your summary.
  C25 wires both.
