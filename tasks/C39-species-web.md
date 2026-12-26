# C39 — The species pages follow the operator rule

**Depends on:** C35, C38. **Blocks:** C40.

**Owns:** `internal/web/**`.

## Goal

The operator keeps the shared catalog; everyone else adds to their own. The contract is
[SPEC.md](../SPEC.md) §11, §16 and §17.

## What to build

1. **URLs and forms name a species by id.** The plant form's field becomes `species_id`.

2. **Where a new species goes** is decided once, from the actor, for the form and for the drafting
   job alike.

3. **The list** marks the household's own species. For anyone but the operator a shared species opens
   read-only, saying that its numbers are the operator's and that a plant's own can be overridden.

4. **Matching** a typed name against the catalog covers what the household can see and nothing else:
   a match on another household's private species would say that it exists.

## Definition of done

- `go test ./internal/web/... -race` passes.
- A member who is not the operator adds a species by hand and by draft: both are private, and another
  household's list, picker, matcher, edit page and plant form do not have them.
- The same member's POST to a shared species' edit route is 403 and changes nothing.
- The operator's are shared, and with sign-in off everything behaves as it did.
