# C29 — Weather by location

**Depends on:** C27. **Blocks:** C31, C32.

**Owns:** `internal/weather/**`.

## Goal

One weather service answers for any household's location, where today it is built around the
single configured one. The contract is [SPEC.md](../SPEC.md) §10.1 and §18.

## What to build

1. **`WeatherProvider` and `NoopWeather`** as SPEC §4 declares them.

2. **`Client`** loses `Timezone` and always sends `timezone=auto`. `NewClient` takes no
   argument.

3. **`Service`** loses `Lat` and `Lon`.
   - `Refresh(ctx, at domain.Coordinates) error`
   - `Series(ctx, at domain.Coordinates, today, from, to domain.Date) (care.EnvSeries, error)`.
     `today` is the household's. It anchors the trailing mean, which uses the UTC date now.
   - `RunBackfill` takes `at domain.Coordinates` in place of its two floats.

   The cache key is `at.Key()`; `locationKey` goes.

4. **No coordinates in logs or errors.** Two places leak them today. `Refresh`, `Series` and
   `RunBackfill` write the key into errors and log lines, and `fetchOnce` wraps the
   `*url.Error` from `http.Client.Do`, whose text is the whole request URL. A 4xx also
   quotes Open-Meteo's response body. Return errors built here, as
   `sanitizeTransportError` in `internal/notify/discord.go` does. Keep what helps an
   operator: timeout or network failure, and the status code.

## Definition of done

- `go test ./internal/weather/... -race` passes.
- The request carries `timezone=auto`, `past_days` and the coordinates it was given.
- Two locations refreshed through one `Service` are stored under their own keys, and
  `Series` for one never returns a day of the other.
- With a stale cache, the trailing mean covers the 14 days before the `today` passed in, for
  a `today` that differs from the UTC date.
- For a transport error, a timeout, a 400 with a body, a 500 and a store failure, neither the
  returned error nor the log contains the latitude, the longitude or the key.
- Report every changed exported signature in your summary. C31 to C33 are written against
  that list.
