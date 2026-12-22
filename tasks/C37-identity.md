# C37 — Signing in

**Depends on:** C34. **Blocks:** C38.

**Owns:** `internal/identity/**`, `internal/limit/**`.

## Goal

Prove who somebody is and remember it, with no page or cookie in sight. The contract is
[SPEC.md](../SPEC.md) §19.

## What to build

1. **`internal/limit`**: a token bucket per key, moved out of `internal/web/drafts.go`, which then
   uses it.

2. **`Service`**, built by `cmd` from the two repositories, a `Clock`, and whichever of a `Mailer`
   and a `Google` are configured. A nil one means that way of signing in is off.
   - `SendLink(address, next)` checks the shape of the address, and does the rest after returning:
     whether the address may sign in, then the limits, then the email. `Wait` returns once that is
     done, for shutdown and for tests. `MailInvitation` sends the other kind of email. `LinkEmail` says whose a link is and spends nothing. `RedeemLink` spends it.
   - `StartGoogle(next)` returns where to send the browser, and the state it must bring back.
     `FinishGoogle` takes that state and the callback's query.
   - `Authenticate(ctx, token)`, `SignOut`, `SignOutEverywhere`.
   - `MintLink(ctx, address)` makes a link without sending it, for the command in C40.
   - `ParseEmail`: one bare address, trimmed and lower-cased, and the only way in for an address
     anyone types.
   - `SafeNext`: a path on this site, or `/`.

3. **`Google`**, over `net/http` alone, with its two endpoints replaceable for tests.

4. **`SMTPMailer`**, over `net/smtp`: plain text, a timeout on the whole exchange, and never an
   unencrypted connection except to localhost. Its errors carry the stage and the server's code but
   not its text, which often quotes the address.

## Definition of done

- `go test ./internal/identity/... ./internal/limit/... -race` passes with no database and no
  network.
- Every row of SPEC §15's sign-in line that does not need a page is a test here.
- `SendLink` returns before the mailer does, and returns the same for an address that may not sign
  in, for which the mailer is never called.
- `SafeNext` refuses `//host`, `/\host`, `https://host`, a path with a control character, and
  anything under `/sign-in`.
- An address with a line break in it never reaches the mail server.
