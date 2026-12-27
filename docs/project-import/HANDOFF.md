# Handoff from the Sillgrove cloud project

Imported 2026-12-26 from the claude.ai Code project "Sillgrove", which ran 22–23 December,
and updated 2026-12-27.
Settled decisions are in [ROADMAP.md](../../ROADMAP.md); this file holds only what is not.

## State on 2026-12-27

| Phase | State |
|---|---|
| 1 Households | Merged (PR 64), released as 0.2.0 |
| 2 Household settings | Merged (PR 68), released as 0.3.0 |
| 3 Accounts and sign-in | Merged (PR 69), released as 0.4.0 and running on the cluster, with sign-in off |
| 4 Rooms and API v1 | Built and tested locally on branch `api-v1`, not committed or pushed. Cards C41 to C46 |
| 5 to 8 | Not started, no cards yet |

Also merged: PR 66 (species draft review, duplicate check) and PR 67 (FSL licence,
hosting and drafting decisions).

The digest has been sent once a day since 0.2.0 and 0.3.0 went live.

## After PR 69

No dump was taken before the merge, by the owner's choice, and 0.3.0 cannot run on the migrated
database. So going back to 0.3.0 means starting from an empty one.

- Google and SMTP sign-in were only tested against stand-ins.
- Turning sign-in on needs the operator's address plus a Google client, an SMTP account, or
  both: `deploy/README.md` on `main`, "Turning sign-in on".
- Two calls the owner has not confirmed: household members are equals (call 6), and species
  the operator adds are shared with every household (call 8). Both are in the roadmap on `main`.

## Before phase 4 is released

- Merging to `main` releases it. Take a dump just before: 0.4.0 cannot run on a database that has
  migration `0012`, so going back means restoring one.
- The Tado parts were only tested against fakes.

## Loose ends

- Tado needs linking again (Settings → Tado). The live link is `needs_reauth`, there are no
  stored room readings, and an ops alert goes out every day until it is done.
- Phase 5 questions, at the end of [the seed catalog proposal](seed-catalog-proposal.md): how
  many species, which owned plants to include, and whether the live database gets them.
- Before phase 5 switches the drafting model, compare it on about 20 known species:
  [hosting, licence and drafting](hosting-licence-drafting.md), which also has the launch
  hosting comparison and prices.
- PR 67 asked the owner to confirm the copyright line and that no employer has a claim on the
  code. The project has no answer to either, and the licence is merged and public.
- Saving a species draft without review stops at low confidence (SPEC §16). The cloud project
  picked that threshold, not the owner; medium still saves straight away.
- The old timezone, digest hour, location and webhook values in the cluster config have been
  ignored since the first boot of 0.3.0. Keep them: a rollback to 0.2.1 needs them, and so does
  the first boot after a database reset, which will not start without the timezone.
- Renovate PRs 59, 63 and 70 are open. 59 is a major version of the OpenAI SDK.
- The local dev Postgres container is still on 18 while `compose.yaml` says 19.

## Database commands from the release thread

Copied from the cloud thread; not in `deploy/README.md`. The SQL was only tried on a scratch
database, never on the cluster.

Reset to an empty database. **Deletes everything**: plants, species, care history, the Tado
link, and since 0.3.0 the household settings.

```sh
P=$(kubectl -n plantation get pod -l cnpg.io/cluster=plantation,cnpg.io/instanceRole=primary -o name)
kubectl -n plantation exec "$P" -c postgres -- psql -d plantation \
  -c 'DROP SCHEMA public CASCADE' \
  -c 'CREATE SCHEMA public AUTHORIZATION plantation'
kubectl -n plantation rollout restart deploy/plantation
```

If a digest fails for being too long (about 30 tasks), this restarts the clock on tasks that
were never logged and keeps the data. It uses `P` from above and applies from the next day.

```sh
kubectl -n plantation exec "$P" -c postgres -- psql -d plantation \
  -c 'UPDATE plants SET acquired_at = now()'
```
