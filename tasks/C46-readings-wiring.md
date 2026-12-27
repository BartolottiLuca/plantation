# C46 — Posted readings, wiring, and the proof

**Depends on:** C44, C45. **Blocks:** —.

**Owns:** `internal/web/**`, `cmd/plantation/**`, `README.md`, `deploy/README.md`, `AGENTS.md`.

## Goal

A script posts a temperature and the plants in that room are scheduled by it, and the phase works
when the real thing is started. The contract is [SPEC.md](../SPEC.md) §20 and §21.

## What to build

1. **`POST /api/v1/rooms/{id}/readings`** under a household token.
2. **Wiring** in `cmd`.
3. **`deploy/README.md`**: letting a script past Cloudflare Access to that one path, and going back past
   migration `0012`.
4. **The proof** in §15's phase 4 row.

## Definition of done

- `go test ./... -race` passes with `PLANTATION_TEST_DSN` set, and `golangci-lint run` is quiet.
- §15's readings and phase 4 rows hold.
