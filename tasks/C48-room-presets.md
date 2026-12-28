# C48 — A room nobody measures

**Depends on:** —. **Blocks:** C50.

**Owns:** `internal/domain/**`, `internal/care/**`, `internal/store/**`, `internal/scheduler/**`,
`internal/web/**`.

## Goal

A household with no thermostat and no sensor says what a room is like, and its plants are watered by
it. The contract is [SPEC.md](../SPEC.md) §20 and §7.3.

## What to build

1. **`RoomPreset`** and migration `0016_room_presets.sql`.
2. **The engine** takes a preset for every indoor day without a reading.
3. **`PlantEnv`** hands it over, and reads no samples for such a room.
4. **`/settings/rooms`** offers a preset first, and lets its numbers be changed.
5. **The API**: `preset`, an object of `temp_c` and `humidity_pct`, when adding, changing or reading a room.

## Definition of done

- §15's presets row holds.
- §7.4's scenarios and every existing schedule are unchanged.
