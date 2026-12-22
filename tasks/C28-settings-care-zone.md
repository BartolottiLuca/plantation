# C28 — The engine dates events in the household's timezone

**Depends on:** —. **Blocks:** C31, C32.

**Owns:** `internal/care/**`, and the one call in `internal/catalog/physics.go`.

## Goal

Make a watering count from the day it happened where the household lives. The rule is
[SPEC.md](../SPEC.md) §6, "Time discipline".

Today `civilDate` in `internal/care/math.go` reads the date straight off the `time.Time`.
`pgx` returns timestamps in the process's local zone, which is UTC in the image. So an
event stored as `2026-07-11T01:30Z`, which is 18:30 on 10 July in Los Angeles, starts the
reservoir on 11 July. `today` is already in the household's zone, so the two sides of the
subtraction disagree.

## What to build

1. **The zone is an argument.** `ScheduleWater`, `ScheduleFixed` and `ScheduleAll` take
   `zone *time.Location` directly before `today`. It is not a field of `Params`: a caller that
   forgets an argument fails to build, and one that forgets a field does not.

2. **One converter.** `done_at` and `acquired_at` become dates through `domain.TodayIn`
   with that zone. `civilDate` goes.

3. **`catalog`** passes `time.UTC`. It schedules a reference plant with no events, so no
   instant is converted.

`scheduler` and `web` stop compiling. C31 and C32 repair them.

## Definition of done

- `go test ./internal/care/... ./internal/catalog/... -race` passes, the five calibration
  scenarios and the property tests included, with no expected value changed.
- A table test covers water and a fixed task, started by an event and by `acquired_at`: 18:30
  in `America/Los_Angeles`, 08:30 in `Pacific/Auckland`, and 00:30 in `Europe/London` in July.
  Each counts from its local date. Each case runs with the `time.Time` carried in UTC and in
  the household's zone, with the same answer.
- That test has been seen to fail against the old conversion.
- `grep -rn '\.Date()' internal/care --include='*.go'` finds no conversion of an instant.
- `internal/care` still imports only the standard library and `internal/domain`.
