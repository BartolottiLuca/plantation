# Seed catalog for a fresh Sillgrove database

Dec 22, 2026 · @Luca Bartolotti

Ship the curated species as a one-time database migration in phase 5 that only adds rows that are missing. Nothing is built yet: this is the proposal for the phase 5 card.

## Recommended approach

One SQL migration inserts the curated species and their tasks. It runs once per database, so a fresh one starts with a filled picker and no drafting key.

- **Existing rows win.** A species whose slug is already there is left alone, including one that was edited or retired.
- **Tasks go in only with a species the migration itself added.** Inserting them separately would put curated tasks back onto a species someone had already edited.
- **Curated rows are labelled.** A new origin, `seed`, sits beside `ai` and `manual`, so the species list can say where the numbers came from.
- **After that they are ordinary rows.** They can be edited or retired in the app, and nothing rewrites them at boot.

## Options compared

| Option | A new household’s first plant | Effect on edited species | Verdict |
| --- | --- | --- | --- |
| One-time migration | Picker is already filled | None | Recommended |
| Load from files at every boot | Picker is already filled | Needs rules to avoid overwriting edits, the problem that led to the YAML catalog being removed | No |
| “Import starter species” button | One extra step, and the catalog is shared, so one household would import for all | None | No |
| Leave it empty and rely on drafting | Needs an OpenAI key and spends money per species | None | Misses the phase 5 goal |

The cost of a migration is that later corrections need another migration, which must skip rows people have edited.

## Which species

Start from the eight species that were curated as YAML before the catalog moved into the database, then extend to about 30 common houseplants and herbs. Card C04 names the eight:

- Monstera deliciosa
- Ficus lyrata
- Sansevieria trifasciata
- Echeveria elegans
- Nephrolepis exaltata
- Ocimum basilicum
- Lavandula angustifolia
- Hydrangea macrophylla

Their old files should still be in git history. That has not been checked, and they predate the rule that lets a task apply only indoors or outdoors, so each needs a read-through.

A test would migrate an empty database and run every seeded species through `catalog.Validate`, the check that hand-typed and drafted species already pass. That catches impossible numbers, not merely wrong ones, so a person still reviews each species before release.

**Renamed plants are the main risk.** Sansevieria trifasciata is now widely listed as Dracaena trifasciata. Slugs come from the scientific name, so a draft under the newer name would create a second entry. Settle each name before release, because a slug is permanent.

## What phase 5 would change

- **SPEC §5, §15 and §16, and AGENTS.md:** replace “nothing is seeded” and the test requirement that a fresh database has an empty catalog.
- **Store:** the seed migration, the new `seed` origin in the table’s check, and the validation test.
- **Web:** a “Curated” label in the species list.
- **Phase 3 comes first.** It limits writes on the shared catalog to the operator. Seeded species belong in that shared catalog, and households then add private ones beside it.

On the live database, the migration would add any curated species it lacks to the picker. No plant or schedule would change.

## Open questions

- [ ] Is about 30 species the right size, or should the eight ship first?
- [ ] Which plants do you own that should be in the set?
- [ ] Should the live database receive the seed, or only fresh ones?
