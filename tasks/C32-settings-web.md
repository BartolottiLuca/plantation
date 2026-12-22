# C32 — The settings page

**Depends on:** C27, C28, C29, C30. **Blocks:** C33.

**Owns:** `internal/web/**`, templates and static assets included.

## Goal

A household sees and changes its own settings, and every date it reads is in its own
timezone. The contract is [SPEC.md](../SPEC.md) §11, §17 and §18.

## What to build

1. **The request's household carries its settings.** `Server.Household` returns a
   `domain.Household`, and handlers receive that in place of the id. `Server` loses `Location`
   and `LocationKey`, with no default. `loc()` and `today()` take the household. `EnvFunc` takes
   a `domain.Household`. `WeatherSeries` follows C29. Calls into the store still pass the `ID`.

2. **`/settings/household`**, first among the settings links and the page the header's
   "Settings" opens. The form holds timezone, digest hour, latitude and longitude.
   - The timezone is a text field with an example. `ErrInvalidTimezone` becomes a message
     beside it.
   - Latitude and longitude are both given or both blank. Blank means no weather, and the page
     says what that costs: no rain, frost or heat in the schedule.
   - A rejected form saves nothing and keeps what was typed, as the plant form does.

3. **The webhook** has its own form on that page and its own two routes. The page says whether
   one is set and never shows it, not even part of it or the value just submitted.
   `notify.ParseWebhook` decides what is accepted. An empty submission is an error, not a
   removal; removing is a separate button. The interface this package declares over
   `NotificationTargetRepo` has `HasWebhook`, `SetWebhook` and `ClearWebhook`, and leaves out
   the method that reads the URL.

4. **The test notification** checks for a webhook first and otherwise says there is none.
   `SendOnce` succeeds silently in that case, so without the check the page would claim a
   message was sent. `Notifier == nil` still means notifications are off for the deployment, and
   the page says which of the two it is.

5. **Diagnostics** shows the household's own location's weather, and its times in the household's
   timezone. The four settings are shown on the settings page only.

Setting the display name, a city search and the failed-digest banner are not in this card.

## Definition of done

- `go test ./internal/web/... -race` passes.
- With the clock at one instant and two households in Auckland and Los Angeles, the dashboard,
  the plant page's history, the add form's default date and its "never in the future" check each
  use the household's own date.
- Saving each setting is visible on the next request. Saving for A leaves B's settings and webhook
  alone.
- An unknown timezone, `Local`, a digest hour of 24, a latitude with no longitude, a latitude of 91
  and a webhook on another host each answer 400 beside the right field and save nothing.
- After setting a webhook, no route's response contains its token, the rejected-form case
  included.
- The dashboard is still two queries however many plants there are; the household's own read is
  the only addition per request.
- The new routes are POST-only for mutations and honour `PLANTATION_WRITE_TOKEN`.
- The page is usable at phone width in light and dark. Attach a screenshot of each to your summary.
- Report the final declarations of `Server.Household`, `EnvFunc` and the target interface. C33 wires
  them.
