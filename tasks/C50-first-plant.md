# C50 — The first plant

**Depends on:** C47, C48, C49. **Blocks:** —.

**Owns:** `cmd/plantation/**`, `README.md`, `deploy/**`, `AGENTS.md`.

## Goal

Somebody signs up and has a plant on a sound schedule within two minutes, with no Tado and no
drafting.

## What to build

1. **Wiring** of the budget, in `cmd` and the chart.
2. **`deploy/README.md`**: what the release adds, and going back past migration `0015`.
3. **The proof** in [SPEC.md](../SPEC.md) §15's phase 5 row.

## Definition of done

- `go test ./... -race` passes with `PLANTATION_TEST_DSN` set, and `golangci-lint run` is quiet.
- §15's phase 5 row holds.
