# C34 — Users, memberships, invitations and sessions in the store

**Depends on:** —. **Blocks:** C36, C37, C38.

**Owns:** `internal/domain/**`, `internal/store/**`.

## Goal

Store who people are, which households they belong to, whom a household has invited, and which
browsers are signed in. The contract is [SPEC.md](../SPEC.md) §19, with the types in §3 and the
tables in §5. Nothing reads any of it yet, so the app behaves as before.

## What to build

1. **The nouns.** `UserID` and `User`, as SPEC §3 declares them.

2. **Migration `0009_accounts.sql`** creates `users`, `memberships`, `invitations`, `sessions` and
   `sign_in_links` as SPEC §5 has them, and nothing else. `users` and `memberships` reference each
   other, so the second foreign key is added after both exist.

3. **`UserRepo`**, shared: it answers for a person, before any household is known.
   - `Ensure(ctx, email)` returns the account for an address, creating it the first time.
   - `MaySignIn(ctx, email, now)` is true for an address with an account or an open invitation.
   - `EnsureMember(ctx, email, hh)` is what makes the operator a member of the default household.
   - `Households(ctx, user)`, with the one in use marked; `UseHousehold(ctx, user, hh)`, which is
     `ErrNotFound` unless they are a member.
   - `StartHousehold(ctx, user, name, settings)` creates the household, its settings and the
     membership in one transaction, and only for someone who has none.
   - `Invitations(ctx, user, now)`, `AcceptInvitation`, `DeclineInvitation`. Each reaches only
     invitations to that user's own address. Accepting spends the invitation and makes the new
     household the one in use.

4. **`MemberRepo`**, scoped: `List`, `Remove`, `Invite`, `Invitations`, `Revoke`. `Remove` locks the
   household, so two members removing each other at once cannot leave it empty, and refuses the
   last one with `ErrLastMember`. `Invite` renews an existing invitation, refuses an address that is
   already a member with `ErrConflict`, and an eleventh open invitation with `ErrTooMany`.

5. **`SessionRepo`**, shared, over token hashes only. No method takes or returns a token.
   `RedeemLink` deletes the row it returns, in one statement.

6. **The scope guard** gains `UserRepo` and `SessionRepo`. The isolation test gains `MemberRepo`.

Methods that depend on the time take `now`.

## Definition of done

- `go test ./internal/domain/... ./internal/store/... -race` passes with `PLANTATION_TEST_DSN` set.
- Migrations run twice with identical end state, and a database seeded at `0008` keeps every row of
  every table unchanged through `0009`.
- Two goroutines redeeming one link: exactly one gets the address.
- Two members removing each other at once: exactly one succeeds.
- Removing a member whose current household it is leaves them with their next one, or with none.
- Accepting another address's invitation, an expired one or a withdrawn one is `ErrNotFound` and
  changes nothing.
