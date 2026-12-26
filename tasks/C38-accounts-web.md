# C38 — The pages for signing in, people and accounts

**Depends on:** C37. **Blocks:** C39, C40.

**Owns:** `internal/web/**`, templates and static assets included.

## Goal

With sign-in on, no page works without a session, and a person can do everything about their account
and their household's members in the app. With it off, nothing changes. The contract is
[SPEC.md](../SPEC.md) §11 and §19.

## What to build

1. **`Server.Actor`** replaces `Server.Household`, with two implementations: everyone is the
   operator in one household, and the session's. A request with no session goes to `/sign-in` and
   comes back to where it was going; an htmx request is told to with `HX-Redirect`. A person with no
   household goes to `/welcome`.

2. **Cookies.** The session's and Google's state, as SPEC §19 has them.

3. **The guard every page passes through** refuses cross-site POSTs, forbids framing, and sends no
   referrer to another site, because a sign-in link carries its token in its URL.

4. **The pages** in SPEC §11's table. `/sign-in/link` asks before it spends the link.

5. **Forms name their household.** Each form that creates something or changes a setting carries the
   household it was rendered for, and `write` answers 409 when it is no longer the one in use.

6. **Navigation.** "People" and "Account" join the settings links, only while sign-in is on.

## Definition of done

- `go test ./internal/web/... -race` passes.
- With sign-in on and no cookie, every route in `Register` redirects to `/sign-in` or answers 401,
  except the ones that are for signing in. The test walks the registered routes, so a new one is
  covered without anyone remembering.
- With sign-in off, no response sets a cookie, and the new routes are 404.
- A POST with `Sec-Fetch-Site: cross-site` is 403 on every POST route.
- A settings form rendered for one household and submitted after switching to another is 409 and
  changes neither.
- The pages are usable at phone width. Attach screenshots to your summary.
