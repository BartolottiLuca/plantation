# C33 — Seeds, wiring, and the proof with two households

**Depends on:** C31, C32. **Blocks:** merging phase 2 to `main`.

**Owns:** `internal/config/**`, `cmd/plantation/**`, `deploy/**` except `image.tag`, `README.md`.

## Goal

Put the pieces back together, carry an existing deployment's settings into the database
without anyone noticing, and prove the phase: two households in different timezones each get
a correct digest in their own channel. This card is the gate for the phase
([ROADMAP.md](../ROADMAP.md), phase 2). The contract is [SPEC.md](../SPEC.md) §12 and §18.

## What to build

1. **Config.** The five seeds are grouped apart from the rest and validated when set.
   `PLANTATION_TZ` is no longer required by `Load`. One coordinate without the other is an error,
   whatever `PLANTATION_WEATHER_ENABLED` says, and `true` without coordinates no longer is. Add
   `PLANTATION_DISCORD_ENABLED`. The webhook seed goes through `notify.ParseWebhook` in `cmd`,
   because `config` imports no other package here.

2. **One way to prepare the database.** `serve`, `backfill-weather` and `send-test-digest` all
   migrate and then import the seeds through one function. If the import is needed and
   `PLANTATION_TZ` is unset, it fails and says so. If the settings exist and seeds are set, log the
   names of the ignored variables, never the values.

3. **Wire `serve`.** The resolver loads the default household. The weather service, the outbox and
   its sweeper are built whenever their switch is on, whatever any household has set. The startup
   log line drops `tz`, `digest_hour` and `discord_configured`.

4. **Subcommands.** `backfill-weather [days]` covers every distinct household location.
   `send-test-digest [household-id]` uses that household's webhook and exits 1 with a message when
   it has none.

5. **The chart.** It renders with no coordinates, and passes a coordinate of `0` through. It gains
   `config.discordEnabled`. Comments in `values.yaml` and the table in `deploy/README.md` say which
   values are seeds and that they can go after the first boot.

6. **The rehearsal in `deploy/README.md`.** From this phase the database itself holds a live webhook
   and coordinates, so unsetting a variable no longer makes a copy harmless. The scrub that hashes
   the Tado tokens also empties `notification_targets`, in the same transaction and only if the
   table exists, and the copy boots with `PLANTATION_DISCORD_ENABLED=false`. "Restoring" gains the
   same warning for a backup restored anywhere but its own deployment.

7. **The proof**, a test in `cmd/plantation` with real Postgres and fakes only at the network's
   edge: the clock, an `httptest` Open-Meteo and one `httptest` webhook per household. Household A
   is in `Pacific/Auckland`, B in `America/Los_Angeles`, each with its own location, digest hour,
   weather and plants, two of them with the same name. The fake webhooks are not Discord URLs, so
   the test stores them through the repository, past `ParseWebhook`.

   `go test ./...` runs packages in parallel and the store tests truncate every table, so this test
   creates a database of its own from `PLANTATION_TEST_DSN`, with a name ending in `_test`, and
   drops it afterwards.

8. **`README.md`** explains the seeds in the local setup and points to the settings page.

## Definition of done

- `go build ./...`, `go vet ./...` and `golangci-lint run` are clean, `go test ./... -race` passes
  with `PLANTATION_TEST_DSN` set, and `helm lint deploy/chart` passes.
- **The proof passes.** Over at least three local days for each household:
  - each webhook gets one digest per local day with something due, on the first tick at or after
    that household's hour, stored under that local date, and none on a day with nothing due;
  - each digest lists exactly the plants the test worked out by hand, including one due only because
    its watering was dated in the household's timezone: an evening one in Los Angeles, a morning one
    in Auckland;
  - rain at A's location defers A's outdoor plant and leaves B's due;
  - neither webhook ever receives the other household's plant.
- The proof has been seen to fail when both households are given the same timezone, and when C28's
  conversion is put back to UTC. Say how in your summary.
- A database at `0007` with the seeds set boots to the same timezone, hour, location and webhook it
  had. A second boot with the seeds changed, and a third with them unset, change nothing.
- A fresh database with the README's three variables boots, and the settings page shows them.
- The chart renders with coordinates, without them, and with a latitude of `0`.
- The rehearsal has been run against a copy of the live database. Ask the owner before the first
  command that touches the cluster, quoting the commands, as C25 did. Report to the owner in the
  project, and put nothing about the live deployment in the repository, the pull request or a commit:
  the repository is public.
  - Every row count from the existing rehearsal is unchanged, and the default household has one
    settings row and no target, because the scrub and the unset seed leave none.
  - Every plant's due dates match the live instance's on the same day, except where an event, an
    `acquired_at` or a climate sample falls on a different date in UTC than in the household's
    timezone. Each difference is traced to one of those, or the branch stays unmerged.
- `deploy/README.md` lists what to check after the real rollout: the settings page shows the values
  the deployment had, a test notification arrives, and the next digest arrives once at its hour. It
  also says to keep the seeds until then, because the previous image needs them to be rolled back to.
