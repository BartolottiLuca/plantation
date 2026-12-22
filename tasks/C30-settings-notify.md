# C30 — Each household's own webhook

**Depends on:** C27. **Blocks:** C31, C32, C33.

**Owns:** `internal/notify/**`.

## Goal

A household's messages go to the webhook that household set, and one household's broken
channel costs nobody else anything. The contract is [SPEC.md](../SPEC.md) §8, §10.3 and §18.

## What to build

1. **`ParseWebhook(raw string) (string, error)`** accepts exactly what SPEC §10.3 allows and
   returns the URL to store, trimmed. Its error says what is wrong without quoting the
   input. It is the only gate between a form field and an outbound request, so match against
   what is allowed. Do not list what is not.

2. **The target is looked up at send time.** `NewOutboxNotifier(repo, targets, …)` takes a
   `Targets` interface with `Webhook(ctx, hh) (string, error)`, which
   `*store.NotificationTargetRepo` satisfies, in place of a URL. `SendOnce` reads the target
   first:
   - none: return nil and write nothing, not even a skip;
   - a failed read: return the error before claiming, so the next tick tries again;
   - otherwise SPEC §8's four steps, to that URL.

3. **`SweepStale`** sends each row to the target of the row's household, and marks the row
   `failed` when that household has none.

4. **`discordClient`** takes the URL per send. It does not follow redirects. Its wait on a 429
   ends when the context does: a `retry_after` longer than the time left is a failure
   straight away. Today it calls `time.Sleep`, which ignores the activity timeout, so one
   rate-limited channel would hold the whole tick.

`Notifier` keeps its signature. `RunSendTestDigest` does too, and because sending to a
household with no target succeeds silently, its callers check for a target first (C32, C33).
Say so in its comment.

## Definition of done

- `go test ./internal/notify/... -race` passes.
- Two households with two `httptest` servers: each server receives only its own household's
  message.
- With no target nothing is posted and no row is written. Setting one and sending the same
  key again posts once.
- A failing target read leaves no claimed row.
- `ParseWebhook` accepts each allowed host, a versioned path and a `thread_id`. It refuses
  `http`, a port, userinfo, an IP address, `discord.com.example.org`,
  `example.org/api/webhooks/1/x`, a path with `..` or an encoded slash, a missing token, an
  extra query parameter and an empty string.
- A 302 from the webhook is a permanent failure, and its `Location` is never requested.
- A 429 asking for an hour, under a context with one second left, returns within that second.
- No webhook URL appears in a log line, an error or a stored `last_error`.
- Report every changed exported signature in your summary.
