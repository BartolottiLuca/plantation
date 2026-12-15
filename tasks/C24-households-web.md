# C24 — Every request acts for a household

**Depends on:** C20, C21, C22. **Blocks:** C25, C26.

**Owns:** the Go files in `internal/web/` (`*.go`, tests included). The templates and
static assets stay as they are; C26 owns the templates.

## Goal

Each request resolves one household before anything else happens, and that household is
the only one the request can see. The contract is [SPEC.md](../SPEC.md) §11 and §17.

Nothing a person sees changes in this card: with one household, every page renders as it
did.

## What to build

1. **The resolver.** `Server` gains
   `Household func(*http.Request) (domain.HouseholdID, error)`, required by `NewServer`
   in the way `Clock` is. Every route except the health checks and `/static/` calls it
   once, first. A resolver error is a logged 500; sign-in will give it a better answer
   in ROADMAP phase 3.

2. **Scope through every seam.** The repository interfaces in `server.go` and their
   compile-time assertions follow the signatures C20 merged; `TadoLinker`, `RoomLister`
   and the notifier follow C21 and C22. Three function-typed fields gain the household
   as their second parameter:
   - `EnvFunc func(ctx, hh, plant, species) care.EnvSeries`
   - `LastDigestFailed func(ctx, hh) bool`
   - `LastNotifications func(ctx, hh) (NotificationSnapshot, error)`

3. **Absent, not forbidden** (SPEC §17). The store already returns `ErrNotFound` for
   another household's row; every handler turns that into the same 404 it gives an id
   that does not exist.

4. **In-memory state keyed by household** (SPEC §17's table):
   - a draft job records the household that started it, and `GET /drafts/{id}` answers
     404 to any other;
   - the draft rate limit is one bucket per household, 10 an hour each (SPEC §16);
   - the Tado device-flow state is one flow per household, so two households can link
     at the same time.

5. **The test notification** on `/settings/test-notification` is sent for the request's
   household.

## Definition of done

- `go test ./internal/web/... -race` passes.
- The test fakes hold two households. For every route in SPEC §11 that takes an id —
  plant detail, edit (GET and POST), delete, care, tasks, event void, draft — a request
  from household A with household B's id answers 404 and leaves B's data unchanged.
- The dashboard and `/plants` for household A list A's plants and none of B's.
- `TestDashboardQueryCountIsFlatInPlantCount` still passes: the dashboard is two
  queries however many plants there are.
- Household A exhausting its ten drafts leaves household B able to draft.
- Two households each start a Tado device flow and each sees only its own code and
  status.
- `git diff --stat` shows no change under `internal/web/templates/` or
  `internal/web/static/`.
- Report the final declaration of `Server.Household`, `EnvFunc`, `LastDigestFailed` and
  `LastNotifications` in your summary. C25 wires all four.
