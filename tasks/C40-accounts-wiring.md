# C40 — Configuration, wiring, and the proof with a stranger

**Depends on:** C36, C38, C39. **Blocks:** merging phase 3 to `main`.

**Owns:** `internal/config/**`, `cmd/plantation/**`, `deploy/**` except `image.tag`, `README.md`.

## Goal

Ship accounts without changing how the owner reaches the live app, and make turning them on a step
with a way back. This card is the gate for the phase ([ROADMAP.md](../ROADMAP.md), phase 3). The
contract is [SPEC.md](../SPEC.md) §12, §14 and §19.

## What to build

1. **Config.** The variables in SPEC §12. What sign-in requires is checked only when it is on.

2. **Wire `serve`.** With sign-in off, the resolver is the default household and the operator. With it
   on, the operator is made a member of the default household before the first request is served. The
   startup line says whether sign-in is on, which ways in are configured, whether sign-up is open and
   whether row-level security is in force.

3. **`sign-in-link [email]`** prints a link and nothing else on standard output. It refuses an address
   that could not use it, and says so.

4. **The chart.** A `signIn` block with every credential by Secret name. It refuses to render a
   combination the app would refuse to start with, so Argo CD keeps the running version.

5. **`deploy/README.md`**: what only the owner can create and where each value goes, the order to turn
   it on in, how to check it before Cloudflare Access is removed, how to get back in, and what a
   rollback needs.

6. **The proof**, a test in `cmd/plantation` with real Postgres as an ordinary role, through the real
   HTTP handlers, and fakes only at the network's edge.

## Definition of done

- `go build ./...`, `go vet ./...` and `golangci-lint run` are clean, `go test ./... -race` passes
  with `PLANTATION_TEST_DSN` set, and `helm lint deploy/chart` passes.
- **The proof passes**: every clause of SPEC §15's phase 3 line.
- A database at `0008` with today's configuration boots, serves the dashboard with no cookie and no
  redirect, and lets its one household edit the catalog.
- Each combination SPEC §12 forbids stops the app at startup with a message naming the variable and
  never its value, and stops the chart from rendering.
- The rehearsal in `deploy/README.md` still works, and covers migrations `0009` to `0011`.
- Reported to the owner in the project before merging: what changes for them, what only they can
  supply, and what a rollback needs. Nothing about the live deployment is written in the repository,
  the pull request or a commit.
