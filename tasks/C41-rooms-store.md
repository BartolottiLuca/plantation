# C41 — A household has its own rooms

**Depends on:** —. **Blocks:** C43, C44.

**Owns:** `internal/domain/**`, `internal/store/**`, `internal/climate/tado/**`,
`internal/scheduler/**`, and the mechanical edits that keep `internal/web` and `cmd/plantation`
compiling.

## Goal

Stop naming a plant's room by Tado's id for it, so that a room can get its climate from somewhere
else and the API can publish an id that is ours. The contract is [SPEC.md](../SPEC.md) §20, with the
types in §3 and the tables in §5.

## What to build

1. **The nouns.** `Room`, `RoomSource`; `Plant.RoomID` replaces `Plant.TadoRoomID`.

2. **Migration `0012_rooms.sql`.** Every Tado room id on a plant or a sample gets a room, plants and
   samples move to its id, and both lose the old column. `care_events` and `care_tasks` are not named.

3. **`RoomRepo`**, scoped: `List`, `Get`, `Create`, `Rename`, `Delete`, and `TadoInUse`, the Tado rooms
   with an active plant. A name or Tado room already taken is `ErrConflict`, a 51st room `ErrTooMany`.

4. **`ClimateRepo`** is keyed by room id, and gains `LatestSamples`, the newest of every room at once.
   A sample for a room that is not the household's is dropped.

5. **`PlantRepo.Create` and `Update`** answer `ErrNotFound` for a room that is not the household's.

6. **The sampler and the scheduler** ask `TadoInUse` which rooms to sample, not the plant list.

## Definition of done

- `go test ./internal/domain/... ./internal/store/... ./internal/climate/... ./internal/scheduler/... -race`
  passes with `PLANTATION_TEST_DSN` set.
- A database seeded at `0011` with plants in two Tado rooms, one with none, and samples keeps every
  plant's room and every sample. `care_events` and `care_tasks` are identical.
- Two households with the same Tado room id each see their own samples.
