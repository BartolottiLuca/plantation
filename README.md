# Sillgrove

Sillgrove is a household plant care tracker. It says what needs watering, pruning,
fertilizing or repotting today, and sends a morning digest to Discord — but only when
there is actually something to do.

Outdoor plants are scheduled from real weather: the app tracks a soil-moisture deficit
from evapotranspiration minus rainfall, and defers watering when enough rain is forecast
in the next two days. Indoor plants are scheduled from the actual temperature and
humidity of the room they sit in, read from a Tado X thermostat or posted by a script of yours.

Single Go binary, Postgres, one pod. Out of the box it is one household with nobody to sign
in; switch accounts on and people sign in with Google or an emailed link, share a household
and see nothing of anyone else's. Where it is going — a hosted service for many households,
with an Android app — is in [ROADMAP.md](ROADMAP.md). Code identifiers keep the old name, `plantation`, which is why
the commands, variables and paths below still say it; [SPEC.md](SPEC.md) §1 lists which.

## Status

In service. All five phases of [PLAN.md](PLAN.md) are built and deployed; that document
is now a record of how it was assembled rather than a plan. The behavioural contract is
[SPEC.md](SPEC.md), which stays authoritative — when the code and the spec disagree, the
spec wins and the code is wrong. Open findings live in
[investigation.md](investigation.md).

## How it decides

A reservoir measured in millimetres, because evapotranspiration and rainfall are both
depths. Capacity comes from pot diameter (or a 300 mm root zone in the ground) and
substrate; each day the plant loses `Kc × ET0` and gains whatever rain actually reaches
it; when the deficit passes the species' allowed depletion, it is due. Indoors the same
model runs on an ET0 derived from vapour pressure deficit instead of the weather forecast.

Every due date is computed on read from the care-event log and the weather series —
nothing is cached, so the number on the dashboard and the number in the digest can never
disagree, and the UI can always explain itself: *"deficit 14.2 mm of 13.0 mm allowed —
due today; 8 mm rain forecast Thursday at 80 %, so deferred to Friday."*

Species live in the database, and a fresh one starts with about thirty common houseplants
and herbs. You add others in the app
(**Add → Add a species**), either by hand or by describing the plant
and letting an OpenAI model draft it, which saves it straight away unless the model is
unsure which plant it is (check or edit it afterwards) — see
[SPEC.md](SPEC.md) §16. Drafting is optional and off unless an API key is configured, and
bounded for each household and for the month's bill.

No thermostat is needed either. Say what a room is like, cool or dry or humid, and its
plants are watered by that; a Tado thermostat or a script with a sensor makes it exact.

## Running locally

```sh
docker compose up -d          # Postgres
export PLANTATION_DATABASE_URL=postgres://plantation:plantation@localhost:5432/plantation
export PLANTATION_TZ=Europe/London   # only read on the first boot, see below
export PLANTATION_BASE_URL=http://localhost:8080
go run ./cmd/plantation serve
```

`PLANTATION_TZ` seeds a new database: the first boot copies it, and the digest hour,
coordinates and Discord webhook if you set them, into the household's settings. After that
**Settings → Household** is where they change, and the variables do nothing.

To try species drafting locally, add `export PLANTATION_OPENAI_API_KEY=...`. Without it
the app runs as usual and the species screens show the manual form.

Without a location there is no weather and without a link there is no Tado; every plant then
schedules on its species' base interval, which is a working app rather than a stub. Set the
webhook of a throwaway channel in Settings → Household and run
`go run ./cmd/plantation send-test-digest` to see a digest without waiting for morning.

To try signing in, switch it on for an address of yours and give it a mail server. On
localhost any stand-in that prints what it receives will do:

```sh
export PLANTATION_SIGN_IN_ENABLED=true PLANTATION_OPERATOR_EMAIL=you@example.com
export PLANTATION_SMTP_HOST=localhost PLANTATION_SMTP_PORT=2525 PLANTATION_SMTP_FROM=sillgrove@example.com
go run ./cmd/plantation serve
go run ./cmd/plantation sign-in-link   # in another terminal: a link that signs you in, no email needed
```

Full config table: [SPEC.md](SPEC.md) §12.

### The API

Everything the pages do is also JSON under `/api/v1`, described by the OpenAPI document at
`/api/v1/openapi.json`, of which [a copy](internal/web/openapi.json) is kept here. It takes the
same session as the pages. [SPEC.md](SPEC.md) §21 is the contract.

A script with a sensor needs no session. Under **Settings → Rooms**, add a room whose readings
are posted and make a token, then:

```sh
curl https://plants.example.com/api/v1/rooms/$ROOM_ID/readings \
  -H "Authorization: Bearer $TOKEN" --json '{"readings": [{"temp_c": 21.4, "humidity_pct": 48}]}'
```

Every 5 to 60 minutes is plenty: one reading is kept per 5 minutes, and a room silent for 3 hours
counts as unknown. The token can post readings and nothing else. If Cloudflare Access is in
front, [deploy/README.md](deploy/README.md), "Letting a script post readings", is how to get past it.

### Tests

The store tests need Postgres and empty every table they use, so they get their own
database. They refuse any database whose name does not end in `_test`, and skip when
`PLANTATION_TEST_DSN` is unset.

```sh
docker compose exec postgres createdb -U plantation plantation_test   # once
export PLANTATION_TEST_DSN=postgres://plantation:plantation@localhost:5432/plantation_test
go test ./... -race
```

## Deploying

GitHub Actions builds a multi-arch image and pushes it to Docker Hub. A push to
`main` is a release: it picks the next semver from commits since the last git tag
(`feat:` → minor, `BREAKING CHANGE:` / `type!:` → major, otherwise patch; first
tag is `0.1.0`), publishes that image, writes `deploy/chart/values.yaml`, and
pushes `vX.Y.Z`. ArgoCD watches the chart and syncs.
Postgres is a CloudNativePG `Cluster` in the same namespace.

Cluster prerequisites:

- The CloudNativePG operator.
- PostgreSQL 15 or newer.
- **Cloudflare Access in front of the tunnel, unless sign-in is on.** Sign-in is off by
  default, and the app then takes whoever reaches it for its owner. [deploy/README.md](deploy/README.md),
  "Turning sign-in on", is the order to do it in without locking yourself out.

Hostname, the OpenAI API key, the sign-in credentials, and the coordinates and Discord webhook URL that seed the first
boot are supplied on the cluster and are never committed. The API key is normally a SealedSecret in the cluster
overlay, referenced by `openai.existingSecretName`; see [deploy/README.md](deploy/README.md).

The species catalog is only in the database, so the database backup is its recovery path:
`backup.enabled` is off by default in the chart, so turn it on in the overlay.

## Licence

Sillgrove is source-available under the [Functional Source License, Version 1.1, ALv2
Future License](LICENSE.md) (`FSL-1.1-ALv2`). You may use, change, share and self-host it
for any purpose except offering it to others as a competing commercial product or
service. Each version becomes available under the Apache License 2.0 two years after it is
published. This is a summary; the licence text is what applies.
