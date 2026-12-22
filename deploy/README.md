# Deploying Sillgrove

This directory holds the Helm chart (`chart/`) and the ArgoCD `Application`
(`argocd/application.yaml`) that keeps it synced. See `SPEC.md` §14/§15 for the
deployment contract this chart implements, and `PLAN.md` ("Before the first
deploy") for where this list comes from. The chart, image, namespace and every
`PLANTATION_` variable keep the name `plantation` (SPEC §1, "Name").

## Values that must be supplied on the cluster

None of these are committed to git — real values live only in a cluster-specific
`values` override (`helm install -f cluster-values.yaml ...` or `--set`) or in
Secrets created out-of-band. `deploy/chart/values.yaml` only ever holds obvious
placeholders.

| Value | `values.yaml` key | Notes |
|---|---|---|
| Docker Hub username/repo | `image.repository` | e.g. `janedoe/plantation` |
| Image tag | `image.tag` | Written by Release on each push to `main` (`0.1.0`, …); never `latest`. |
| Ingress hostname | `ingress.host` (and `config.baseURL`) | Only needed if `ingress.enabled: true`; a Cloudflare Tunnel may target the Service directly instead |
| IANA timezone (seed) | `config.tz` | e.g. `Europe/London`. Required for the first boot; without it the pod never becomes ready |
| Digest hour (seed) | `config.digestHour` | 0-23, local; `9` when unset |
| Latitude / longitude (seed) | `config.latitude` / `config.longitude` | Both or neither. Without them the household starts with no weather |
| Discord webhook URL (seed) | `discord.existingSecretName` / `discord.existingSecretKey` | Name/key of a Secret you create yourself, e.g. `kubectl create secret generic plantation-discord --from-literal=webhookUrl=...`; empty name starts the household without one |
| Write token (optional) | `writeToken.existingSecretName` / `writeToken.existingSecretKey` | Same pattern; optional bearer token required on POST routes |
| OpenAI API key (optional) | `openai.existingSecretName` / `openai.existingSecretKey` | Enables drafting new species with an OpenAI model. Name/key of a Secret — in practice the one a SealedSecret in your cluster overlay unseals to (`kubeseal` a Secret holding `apiKey`); empty name disables drafting and the species screens fall back to the manual form. `openai.model` optionally overrides the model |
| ArgoCD git repo URL | `argocd/application.yaml` → `spec.source.repoURL` | Never committed; fill in on the cluster's copy of this manifest |
| Postgres image (optional) | `postgresql.image` | CNPG `imageName`, e.g. `ghcr.io/cloudnative-pg/postgresql:18.6-system-trixie@sha256:...`; empty uses the operator's default. Pin it in the cluster values so Renovate can bump it |
| External database DSN (only if `postgresql.enabled: false`) | `externalDatabase.existingSecretName` / `externalDatabase.existingSecretKey` | Secret must contain a full `PLANTATION_DATABASE_URL`-compatible DSN |

The four rows marked **seed** are read once: they give the household its settings the first
time the app boots against a database that has none (SPEC.md §18). From then on **Settings →
Household** decides and changing a seed does nothing. They can be removed after that boot;
"After the real rollout" below says when.

`config.weatherEnabled`, `config.tadoEnabled` and `config.discordEnabled` switch a feature
off for the whole deployment, whatever a household has set.

## Cluster prerequisites

1. **The CloudNativePG operator installed.** The chart's `postgresql.Cluster`
   resource (guarded by `postgresql.enabled: true`, the default) is a CNPG
   `Cluster` custom resource and does nothing without the operator's CRDs and
   controller present.
2. **Cloudflare Access in front of the tunnel.** The app has no authentication of
   its own — every mutation is POST-only and would otherwise be a misconfiguration
   away from being world-writable, with no audit trail (SPEC.md §14).

## Install

```sh
helm install plantation deploy/chart -n plantation --create-namespace \
  -f cluster-values.yaml   # your own file, never committed
```

Or let the ArgoCD `Application` in `argocd/application.yaml` do it, once its
`spec.source.repoURL` placeholder is filled in on the cluster side and any
cluster-specific value overrides are wired via `spec.source.helm.valueFiles`.

## Backups

`backup.enabled` defaults to **false**. Nothing is backed up until the cluster overlay
turns it on — check that first, because the rest of this section is moot without it.

When enabled, the CronJob runs `pg_dump` against the CNPG `<release>-rw` Service on
`backup.schedule` (03:00 daily by default) and keeps `backup.retentionDays` of dumps on a
PVC as `plantation-<timestamp>.dump`, in `pg_dump` custom format.

### Keep `backup.image` at or ahead of the server

`pg_dump` refuses to dump a server newer than itself:

```
pg_dump: error: aborting because of server version mismatch
pg_dump: detail: server version: 18.6; pg_dump version: 17.11
```

A newer `pg_dump` reads an older server without complaint, so `backup.image` must be
**greater than or equal to** the cluster's PostgreSQL major version. It defaults to
`postgres:18`, matching `compose.yaml` and CI.

This matters because the CNPG `Cluster` in this chart does not pin `imageName` — the
major version is whatever the operator defaults to, and that default moves with operator
upgrades. When you raise the database major version, raise `backup.image` **first**. The
failure is quiet: a CronJob that exits non-zero at 03:00 and a backup directory that
simply stops growing.

### What this protects against, and what it does not

A nightly dump on a PVC recovers a dropped table, a bad migration, or a plant deleted by
mistake — the failure modes that actually happen. It does **not** survive losing the
cluster or the storage backend, because the dump lives in the same failure domain as the
database it came from. For a single-user homelab that may be an acceptable trade; it
should be a decision rather than a surprise.

The upgrade, when the trade stops being acceptable, is CloudNativePG's own
`barmanObjectStore`: continuous WAL archiving to an S3-compatible bucket, with
point-in-time recovery rather than nightly granularity. The operator is already a
prerequisite, so it is configuration on the `Cluster` resource rather than new
machinery. This chart does not template it today.

### Restoring

The dumps are `pg_dump` custom-format files on the backup PVC, and nothing mounts that
PVC except the CronJob — so restoring means starting a throwaway pod that mounts it and
carries the client tools.

```sh
# 1. Stop the app so nothing writes mid-restore. The scheduler's advisory lock is
#    not a table lock and will not block the restore — but a digest sent from
#    half-restored data is worse than a late one.
kubectl -n plantation scale deploy/plantation --replicas=0

# 2. Start a shell that mounts the backup PVC. Same image as the CronJob, so its
#    pg_restore is new enough for the server.
kubectl -n plantation run backup-shell --rm -it --restart=Never --image=postgres:18 \
  --overrides='{"spec":{"containers":[{"name":"backup-shell","image":"postgres:18","command":["bash"],"stdin":true,"tty":true,"volumeMounts":[{"name":"b","mountPath":"/backup"}]}],"volumes":[{"name":"b","persistentVolumeClaim":{"claimName":"plantation-backup"}}]}}'

# 3. Inside that shell: pick a dump and restore it over the network to the primary.
#    --clean --if-exists makes it idempotent, so a half-finished attempt can be rerun.
ls -la /backup
export PGPASSWORD=$(kubectl -n plantation get secret plantation-app -o jsonpath='{.data.password}' | base64 -d)   # from outside
pg_restore --clean --if-exists -h plantation-rw -U plantation -d plantation \
  /backup/plantation-<timestamp>.dump

# 4. Bring the app back. Migrations are re-checked at boot and are no-ops when the
#    restored schema is already current.
kubectl -n plantation scale deploy/plantation --replicas=1
```

**A dump holds live secrets.** The Tado tokens, every household's Discord webhook and its
coordinates are rows in it. Restored over its own deployment that is what you want. Restored
anywhere else, the copy posts to the real channels and spends the real Tado token, so scrub
it first and boot it with `PLANTATION_DISCORD_ENABLED=false` and
`PLANTATION_TADO_ENABLED=false`, as "Rehearsing a migration on a copy" does.

Two things worth knowing before you need them. Care events and species are the data with
no other copy. `weather_daily`, `room_climate_samples` and `notifications` are caches the
app refills on its own, but `species` is no longer rebuilt from anywhere: every species
lives only in the database and its backups. Do not restore a subset of tables that leaves `species` behind.
And this procedure has not been exercised
on this cluster; the first run is the test, so do it deliberately rather than during an
incident.

### Rehearsing a migration on a copy

Before a migration that rewrites existing rows reaches the live database, run it on a
copy first: dump the live database, restore it into a throwaway Postgres, boot the new
binary against the copy, and compare. Migration `0006` (households) was the first to
need it. Taking the dump is a read of production; nothing on the cluster changes.

The copy holds the household's plants, its coordinates, its Tado link and its Discord
webhook, so it never
goes into the compose Postgres, which `compose.yaml` publishes on every interface with
the password README.md prints. It goes into a container of its own that listens on
127.0.0.1 only, keeps its data in memory, has a password made for the run, and is gone
once stopped. Its image matches the live server's major: the cluster's `backup.image`.

The three token columns are replaced by a hash of themselves in the transaction that
restores the dump, so no connection ever sees a live token. Tado's refresh tokens rotate
(SPEC §10.2), and a refresh from the copy would otherwise spend the token the live
deployment still holds and break its link. The same transaction empties
`notification_targets`, which holds the live webhooks, when the dump has that table. The
binary still boots with Tado and Discord disabled, because unsetting a variable is not
enough to keep a copy quiet: what it sends and where is in the database. Indoor due dates still compare, because they come from the stored samples.

From the repository root, with `kubectl` pointed at the cluster:

```sh
# 1. A private directory outside the repository, and a loopback-only Postgres whose data
#    lives in memory. pg_isready over TCP waits out the image's socket-only init server.
export R=$(mktemp -d) && chmod 700 "$R"
PGPW=$(openssl rand -hex 24)
IMAGE=postgres:19   # the live server's major, as the cluster's backup.image
docker run -d --rm --name sillgrove-rehearsal -p 127.0.0.1:55432:5432 \
  --tmpfs /var/lib/postgresql -e POSTGRES_USER=plantation -e POSTGRES_DB=rehearsal \
  -e POSTGRES_PASSWORD="$PGPW" "$IMAGE"
until docker exec sillgrove-rehearsal pg_isready -h 127.0.0.1 -U plantation -d rehearsal -q; do sleep 1; done
psq() { docker exec -i sillgrove-rehearsal psql -U plantation -d rehearsal -XAt -v ON_ERROR_STOP=1 "$@"; }

# 2. Dump the live database, as plain SQL so the scrub can join the restore's transaction.
P=$(kubectl -n plantation get pod -l cnpg.io/cluster=plantation,cnpg.io/instanceRole=primary -o name)
kubectl -n plantation exec "$P" -c postgres -- \
  pg_dump -d plantation --no-owner --no-privileges > "$R/live.sql"

# 3. Restore and scrub in one transaction. The dump empties search_path, hence public.
{ cat "$R/live.sql"; echo "UPDATE public.tado_token SET
    access_token = encode(sha256(convert_to(access_token, 'UTF8')), 'hex'),
    refresh_token = encode(sha256(convert_to(refresh_token, 'UTF8')), 'hex'),
    previous_refresh_token = encode(sha256(convert_to(previous_refresh_token, 'UTF8')), 'hex');
  DO \$\$ BEGIN
    IF to_regclass('public.notification_targets') IS NOT NULL THEN DELETE FROM public.notification_targets; END IF;
  END \$\$;"
} | psq -q --single-transaction > /dev/null
psq -c "SELECT count(*) FROM tado_token WHERE refresh_token !~ '^[0-9a-f]{64}$'"   # 0
```

In a second terminal, hold the copy's scheduler lock (`schedulerLockKey` in
`internal/scheduler/lock.go`) and leave the session open. The binary then serves HTTP
only, so no tick can purge old telemetry, refresh the weather or build a digest before
the comparisons are taken:

```sh
docker exec -it sillgrove-rehearsal psql -U plantation -d rehearsal \
  -c 'SELECT pg_advisory_lock(1347178067)' -c '\prompt "lock held, Enter releases it " x'
```

Back in the first terminal:

```sh
# 4. Before: row counts, and a fingerprint of the scrubbed Tado row.
COUNTS="SELECT 'plants', count(*) FROM plants
  UNION ALL SELECT 'care_events', count(*) FROM care_events
  UNION ALL SELECT 'care_tasks', count(*) FROM care_tasks
  UNION ALL SELECT 'notifications', count(*) FROM notifications
  UNION ALL SELECT 'room_climate_samples', count(*) FROM room_climate_samples"
TADO="SELECT count(*), md5(string_agg(row(access_token, access_expires_at, refresh_token,
  previous_refresh_token, refresh_obtained_at, home_id, state, updated_at)::text, ''))
  FROM tado_token"
psq -c "$COUNTS" > "$R/counts-before"
psq -c "$TADO" > "$R/tado-before"
psq -c 'SELECT max(version) FROM schema_migrations'

# 5. Boot this branch's binary on the copy. env -i leaves the Discord webhook and the
#    OpenAI key unset; Tado and Discord are off. The seeds matter only if the dump is from
#    before migration 0008: timezone and digest hour are then the cluster's config.tz and
#    config.digestHour. The coordinates come back from the copy's weather cache, so
#    outdoor plants see the live weather, and nothing prints them.
LOC=$(psq -c 'SELECT location_key FROM weather_daily GROUP BY 1 ORDER BY max(fetched_at) DESC LIMIT 1')
go build -o "$R/plantation" ./cmd/plantation
env -i PATH="$PATH" \
  PLANTATION_DATABASE_URL="postgres://plantation:$PGPW@127.0.0.1:55432/rehearsal" \
  PLANTATION_HTTP_ADDR=127.0.0.1:18081 PLANTATION_BASE_URL=http://localhost:18081 \
  PLANTATION_TZ=Europe/London PLANTATION_DIGEST_HOUR=9 \
  PLANTATION_LATITUDE="${LOC%,*}" PLANTATION_LONGITUDE="${LOC#*,}" \
  PLANTATION_TADO_ENABLED=false PLANTATION_DISCORD_ENABLED=false \
  "$R/plantation" serve > "$R/serve.log" 2>&1 &
SERVE=$!
# Wait for "database ready" and "scheduler lock not acquired" in $R/serve.log; its first
# line must say "tado_enabled":false and "discord_enabled":false.

# 6. After: counts equal, the Tado row unchanged, one household, owning the Tado row.
psq -c "$COUNTS" > "$R/counts-after" && diff "$R/counts-before" "$R/counts-after" && echo counts equal
psq -c "$TADO" > "$R/tado-after" && cmp -s "$R/tado-before" "$R/tado-after" && echo tado row unchanged
psq -c 'SELECT max(version) FROM schema_migrations'
psq -c 'SELECT id, name FROM households'
psq -c 'SELECT household_id, state FROM tado_token'
#    One settings row, with the timezone and hour the household has, and no target.
psq -c 'SELECT household_id, timezone, digest_hour, latitude IS NOT NULL FROM household_settings'
psq -c 'SELECT count(*) FROM notification_targets'   # 0

# 7. Every plant's due dates against the live instance, the same day. GETs only.
kubectl -n plantation port-forward svc/plantation 18080:80 > /dev/null &
PF=$!
due() { curl -fsS "http://localhost:$1/plants/$2" | grep -E 'class="(kind|summary|meta)"' | sed 's/<[^>]*>//g; s/^ *//'; }
for id in $(psq -c 'SELECT id FROM plants ORDER BY name, id'); do
  echo "== $id"; due 18080 "$id"
done > "$R/due-live"
for id in $(psq -c 'SELECT id FROM plants ORDER BY name, id'); do
  echo "== $id"; due 18081 "$id"
done > "$R/due-copy"
diff "$R/due-live" "$R/due-copy" && echo due dates match
```

Then release the lock (Enter in the second terminal), restart the binary the same way,
and let one tick run: Settings → Diagnostics on port 18081 shows a last tick, `$R/serve.log`
shows no `scheduler activity failed` and no `scheduler could not read every household`,
and the `notifications` count is unchanged, because the copy's notifier is a no-op.

Clean up, whatever the outcome:

```sh
kill "$SERVE" "$PF"
docker stop sillgrove-rehearsal   # --rm and --tmpfs: the copy goes with it
rm -rf "$R"
```

Any difference in counts, the Tado row or a due date is explained before the migration
ships. The live instance keeps sampling Tado and refreshing the weather after the dump,
which can move a borderline due date, so take the dump and step 7 close together.

Crossing migration `0008` moves some due dates on purpose. Before it, a care event, a plant's
start date and a climate sample were dated in UTC; after it, in the household's timezone. A
difference is expected exactly when one of those three falls on a different date in the two,
and each one found is traced to such a row. Anything else stops the rollout.

### After the real rollout

Check on the live instance, never selecting a token column:

```sh
P=$(kubectl -n plantation get pod -l cnpg.io/cluster=plantation,cnpg.io/instanceRole=primary -o name)
lq() { kubectl -n plantation exec "$P" -c postgres -- psql -d plantation -XAt -c "$1"; }
```

- **The first Tado token refresh succeeds.** Access tokens are short-lived, so it runs
  within minutes. `kubectl -n plantation logs deploy/plantation | grep '"activity":"tado_token"'`
  prints nothing, and `lq 'SELECT household_id, state, refresh_obtained_at FROM tado_token'`
  shows the default household, `linked`, and a `refresh_obtained_at` after the rollout. A
  `needs_reauth` here means the migration lost the link: re-link from Settings → Tado.
- **The next morning's digest arrives once.** One message in the channel after
  `config.digestHour`, and
  `lq "SELECT household_id, status, attempts FROM notifications WHERE dedupe_key = 'digest:$(date +%F)'"`
  shows one row under the default household, `sent` (or `skipped` on a day with nothing
  due, when no message is expected).

- **The household kept its settings** (the release that brings migration `0008`). Settings →
  Household shows the timezone, digest hour and location the seeds hold and says a webhook
  is set. Settings → Diagnostics sends a test notification, and it arrives. The next digest
  arrives once, at its hour.
- **Then the seeds can go.** Keep `config.tz`, `config.digestHour`, the coordinates and
  `discord.existingSecretName` until all of that has been seen, because the previous image
  needs them to be rolled back to. Once they are removed, the log stops naming them at boot.

## Notes

- `image.tag` is a plain scalar so Release can rewrite it with `yq` without a
  templating round-trip. A push to `main` bumps semver from commits since the last
  `vX.Y.Z` tag, writes `image.tag`, and pushes the new git tag. Argo syncs `main`;
  there is no per-bump edit of the Application manifest.
- Rendering with `postgresql.enabled: false` drops the CNPG `Cluster` entirely and
  points the Deployment at `externalDatabase.existingSecretName` instead.
- The app pod may reach `Ready` before CNPG does; `/readyz` (DB ping) fails until
  the database answers, `/healthz` never touches it, so Kubernetes does not
  restart the pod while it waits (SPEC.md §14).
