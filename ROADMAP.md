# Sillgrove — roadmap

Where the product goes after P5, and the index of cards from C20 on.
[SPEC.md](SPEC.md) is still the contract, [AGENTS.md](AGENTS.md) still governs how a card
is done, and [PLAN.md](PLAN.md) records how C01–C19 were assembled.

## Decisions

Made on 2026-12-15 unless dated. Each one is settled until someone amends this section.

- **Hosted service first.** Many households on one deployment. Self-hosting stays
  possible as the same code with one household and sign-up closed.
- **Go server, TypeScript clients.** This server becomes a JSON API. One React Native
  (Expo) codebase is built for web and Android; the HTML templates are deleted when the
  web build reaches parity with them.
- **Sign-in is Google or an email magic link.** No passwords.
- **The name is Sillgrove** (SPEC §1). On 2026-12-15 no app, company or trade mark of
  that name was found in the App Store, Google Play, the USPTO register, TMview or
  Companies House. That is a search, not legal clearance, and no domain is registered.
- **Indoor climate has one way in, not a connector per system** (2026-12-21). A room's
  temperature and humidity come from a manual preset by default (phase 5), or from
  readings the household posts to an ingest endpoint (phase 4). That endpoint is how
  Home Assistant is supported, and through it every thermostat and sensor it can read.
  Tado stays the only direct connector, offered to every household as experimental: it
  reads Tado X alone, through an undocumented endpoint (SPEC §10.2), and each sample
  counts against that household's own daily request quota at Tado. HomeKit and Matter
  are not integrated, because they are local to a home and a hosted server cannot reach
  them. Another vendor is added on demand, and only where it has an official cloud API.
- **The licence is FSL-1.1-ALv2 and the repository stays public** (2026-12-22). Anyone may
  read, change and self-host the code, but not offer it as a competing commercial service.
  Each version becomes Apache-2.0 two years after it is published. An outside contribution
  needs a contributor agreement first, so that the code can still be offered on other terms.
- **Production stays on the homelab cluster until a public launch** (2026-12-22). It moves
  to hosted infrastructure with managed Postgres in phase 8.
- **Drafting is capped, with no paid tier at launch** (2026-12-22). Each household gets 10
  drafts in its first 30 days, then 3 a month, and the whole service stops drafting at $25
  a month and falls back to the manual form. Phase 5 builds both limits.

## Phases

| # | Phase | What changes | Done when |
|---|---|---|---|
| 1 | Households | Data is scoped to a household; the scheduler serves every household | The live data sits in the default household and the app behaves as before |
| 2 | Settings in the database | Timezone, digest hour, location and notification target move from §12's variables to per-household rows | Two households in different timezones each get a correct digest in their own channel |
| 3 | Sign-in | Google and magic-link sign-in, sessions, sign-up, inviting a partner; household-private species, with writes to the shared catalog restricted to the operator; row-level security behind the store's scoping | A stranger signs up, sees only their own data, and adds a plant whose species the shared catalog lacks |
| 4 | API v1 | Schedule, plants, species, care events, task controls and settings as JSON under an OpenAPI spec; care events take a client-generated id so retries are safe; a household gets its own rooms, each with a climate source, and an ingest endpoint takes posted readings under a household token | The current UI could be rebuilt from the API alone, and a script posting readings sets a room's climate |
| 5 | Usable without Tado | Manual room presets as the default indoor climate; a curated seed catalog; a drafting quota per household | A new household adds its first plant in two minutes with no Tado and no drafting |
| 6 | Web client | The Expo app built for web, to parity with the templates, which are then deleted; the repository is restructured and code identifiers take the new name | The web build is the one in daily use |
| 7 | Android | Push notifications with a "Watered" action, an offline queue for care events, a due-today widget | A closed test is running on Google Play |
| 8 | Launch | Production hosting, off-site backups with point-in-time recovery, privacy policy and terms, account deletion and export, sign-up rate limits | Public sign-up is open |

Phases 1 to 4 are server-only, and each ships to the cluster on its own. A phase gets its
cards and its SPEC amendment when it is next, so that both are written against the code
as it then stands.

Household-private species are in phase 3, ahead of the API, for two reasons. Once writes
to the shared catalog are the operator's, a household whose species is missing could not
otherwise add that plant. And private species change what identifies a species, which
today is a global slug that `plants.species_slug` references; phase 4 publishes that
identifier, so it has to be settled first.

Rooms are in phase 4, ahead of the presets, for the same reason. A plant names its room
by a Tado room id today (`plants.tado_room_id`), and phase 4 publishes how a plant names
its room. So phase 4 gives a household its own rooms, each fed by Tado or by posted
readings, and phase 5 adds the preset as a third source and makes it the default.

## Phase 1 — households

The contract is SPEC §17, with the edits it caused in §3, §4, §5, §8, §9, §10.2, §11,
§15 and §16.

| Card | Scope | Deps |
|---|---|---|
| [C20](tasks/C20-households-store.md) | household nouns, migration `0006`, every repository scoped | — |
| [C21](tasks/C21-households-tado.md) | Tado link, sampling and in-memory state per household | C20 |
| [C22](tasks/C22-households-notify.md) | outbox and notifier per household | C20 |
| [C23](tasks/C23-households-scheduler.md) | the tick serves every household, with failure isolation | C20, C21, C22 |
| [C24](tasks/C24-households-web.md) | every request resolves a household; cross-household ids are 404 | C20, C21, C22 |
| [C25](tasks/C25-households-wiring.md) | `cmd` wiring, subcommands, rehearsal against live data | C23, C24 |
| [C26](tasks/C26-name.md) | the name a person reads becomes Sillgrove | C22, C24 |

### Waves

Run cards in parallel within a wave; merge the wave before starting the next.

1. **C20 alone.** It changes every store signature and breaks every consumer at once, as
   C15 did for the care vocabulary.
2. **C21 and C22.** One owns `internal/climate`, the other `internal/notify`.
3. **C23 and C24.** One owns `internal/scheduler`, the other the Go files in
   `internal/web`. Both read the signatures C21 and C22 merged.
4. **C25 and C26.** C25 turns the tree green; C26 touches only strings and documents.

**All four waves land on a `households` branch.** The tree is red from the end of wave 1
until C25, and every push to `main` is a release (SPEC §14). Merge the branch to `main`
once, after C25's definition of done holds.

### Where the risk is

- **C20** migrates the tables that say who owns what. It leaves `care_events` alone by
  design (SPEC §17), which is what keeps the irreplaceable table out of the blast radius.
  Its seeded-database test proves the shape; C25's rehearsal against a copy of the live
  database proves the data.
- **C21** is where a mistake costs a manual re-link. The rotating-token rules in SPEC
  §10.2 now hold per household, and the concurrency test must show two households
  refreshing at once without either spending the other's token.
- **C23** decides whether one household's failure stays its own. A missed
  `continue` there turns one broken Tado link into nobody getting a digest.

## Phase 2 — household settings

The contract is SPEC §18, with the edits it caused in §1, §3 to §13, §15 and §17.

| Card | Scope | Deps |
|---|---|---|
| [C27](tasks/C27-settings-store.md) | settings and target nouns, migration `0008`, their repositories, climate days in a zone | — |
| [C28](tasks/C28-settings-care-zone.md) | the engine dates events in the household's timezone | — |
| [C29](tasks/C29-settings-weather.md) | weather by location instead of one configured place | C27 |
| [C30](tasks/C30-settings-notify.md) | each household's messages go to its own webhook | C27 |
| [C31](tasks/C31-settings-scheduler.md) | the tick runs each household on its own clock and location | C27, C28, C29, C30 |
| [C32](tasks/C32-settings-web.md) | the settings page; every date on a page in the household's timezone | C27, C28, C29, C30 |
| [C33](tasks/C33-settings-wiring.md) | seeds, `cmd`, chart, and the proof with two households | C31, C32 |

### Waves

1. **C27 and C28.** One owns `internal/domain` and `internal/store`, the other
   `internal/care`.
2. **C29 and C30.** One owns `internal/weather`, the other `internal/notify`.
3. **C31 and C32.** One owns `internal/scheduler`, the other `internal/web`.
4. **C33 alone.** It turns the tree green and holds the phase's proof.

As in phase 1, all of it lands on one branch. The tree is red from wave 1 until C33, and the
branch merges to `main` once, after C33's definition of done holds.

### Where the risk is

- **C28** fixes a fault that is already there. The engine reads an event's date in the
  process's zone, UTC in the image, instead of the household's (SPEC §6). Near Greenwich
  that is wrong for an hour around midnight in summer; in Los Angeles it is wrong for every
  evening watering, and in Auckland for every morning one. Until it is fixed, a second
  timezone cannot get a correct digest however well the scheduler does its part.
- **C30** makes the server call a URL that a person typed. SPEC §10.3's check is what stops
  that from being a way into the cluster's network.
- **C33** moves live settings from the environment to the database. Get the import wrong
  and the morning digest is late, silent or in the wrong channel. The upgrade adds two
  tables and changes no existing row, so the previous image still runs against the
  migrated database, as long as the seeds are still in the deployment.

### Design calls

Made while writing the cards on 2026-12-22, and open to being overruled before the card
named is started.

| # | Call | Instead of | Card |
|---|---|---|---|
| 1 | The five old variables seed the default household once, then are ignored | dropping them and entering the settings by hand after the upgrade, or letting them override the database | C27, C33 |
| 2 | The webhook is stored as plain text in Postgres, as Tado tokens are | encrypting it with a key the operator supplies. Worth deciding for both together, before sign-up | C27 |
| 3 | A notification target is a Discord webhook and nothing else | a general "channel" model now; phase 7 adds push and will know what it needs | C27, C30 |
| 4 | Weather days follow the location's timezone, not the household's | keying the cache by timezone as well, which orphans the existing weather history | C29 |
| 5 | A location is typed as latitude and longitude, and stored to about 110 m | a city search, which suits the new client better (phase 6) | C32 |
| 6 | A household with no webhook records nothing | recording a skipped digest, which would stop a webhook added at noon from getting that day's digest | C30 |
| 7 | The digest hour stays a whole hour | hour and minute | C27 |
| 8 | The failed-digest banner stays unwired (`investigation.md`) | wiring it here. It matters more once strangers paste their own webhooks, so it should be done before sign-up | — |

## Phase 3 — accounts

The contract is SPEC §19, with the edits it caused in §1 to §3, §5 and §11 to §17.

| Card | Scope | Deps |
|---|---|---|
| [C34](tasks/C34-accounts-store.md) | users, memberships, invitations, sessions and links: migration `0009` and their repositories | — |
| [C35](tasks/C35-species-scope.md) | a species is identified by id and may be private to a household: migration `0010` | — |
| [C36](tasks/C36-row-security.md) | row-level security behind every scoped method: migration `0011`, and tests that connect as an ordinary role | C34, C35 |
| [C37](tasks/C37-identity.md) | `internal/identity`: emailed links, Google, sessions, who may sign in | C34 |
| [C38](tasks/C38-accounts-web.md) | sessions on every request, the sign-in pages, people, account, welcome | C37 |
| [C39](tasks/C39-species-web.md) | the species pages follow the operator rule and private species | C35, C38 |
| [C40](tasks/C40-accounts-wiring.md) | configuration, `cmd`, chart, the way back in, and the proof | C36, C38, C39 |

### Waves

1. **C34 and C35.** Both own `internal/store`, so they run one after the other, in either
   order. C35 changes signatures that `web` and `cmd` use.
2. **C36 and C37.** One owns `internal/store`, the other `internal/identity`.
3. **C38, then C39.** Both own `internal/web`.
4. **C40 alone.** It turns the tree green and holds the phase's proof.

As before, all of it lands on one branch, which merges to `main` once, after C40's
definition of done holds.

### Where the risk is

- **C35** rewrites how every plant names its species, on live rows. The previous image cannot
  run against the migrated database, so going back means restoring the dump taken before the
  release. `care_events` is not touched.
- **C36** can break the backup without breaking the app. The owner is bound by the policies
  too, so a `pg_dump` that worked the day before fails, or, with one flag of the two it
  needs, succeeds and is empty.
- **C38 and C40** decide who gets in. The switch is off by default, so the release itself
  changes nothing about how the owner reaches the app. Turning it on is a separate step with
  its own way back.

### Design calls

Made while writing the cards on 2026-12-22, and open to being overruled.

| # | Call | Instead of | Card |
|---|---|---|---|
| 1 | Sign-in has its own on/off switch, off by default | turning on as soon as credentials exist, where losing a Secret would open the app and adding one could lock its owner out | C40 |
| 2 | An account is a proved email address, and Google is one way to prove it | keying Google accounts on `sub`, which needs rules for linking two accounts with one address | C34, C37 |
| 3 | A Google account on an address Google does not run is refused, and sent to the email link | trusting a check Google made once, possibly for a previous holder of the address | C37 |
| 4 | An invitation names an address and holds no secret | an invitation link that works for whoever has it | C34, C38 |
| 5 | A person can belong to several households and works in one at a time | one household per person, which leaves someone who already has plants no way to join their partner | C34, C38 |
| 6 | Members of a household are equals | an owner role. It is one column later, if it is ever wanted | C34 |
| 7 | The operator is an address in the configuration | a role in the database | C40 |
| 8 | What the operator adds goes into the shared catalog | asking each time, or a way to publish a private species. Either can come later | C39 |
| 9 | A household cannot add a species it can already see. It tunes the plant instead | private variants of shared species, which would fill the picker with near-duplicates | C35, C39 |
| 10 | The policies bind the owner role the app already uses | a second database role, which CloudNativePG would have to be told to create before the release could start | C36 |
| 11 | Sessions last 30 idle days and at most a year | shorter ones, for an app opened by tapping a reminder | C37 |

### Before sign-up opens

Sign-up stays closed after this phase. These were put off to it, or found on the way, and
are still open:

- The banner for a failed digest is still not wired (phase 2, call 8).
- Discord webhooks and Tado tokens are stored as plain text (phase 2, call 2).
- Drafting is limited per hour, not by the quota of phase 5. (C49 adds it.)
- The weather plan, below.
- Limits on signing up itself, account deletion and export, a privacy policy and terms
  (phase 8).

## Phase 4 — API v1

The contract is SPEC §20 and §21, with the edits they caused in §1 to §3, §5, §7.3, §9, §11,
§12, §13, §15 and §17.

| Card | Scope | Deps |
|---|---|---|
| [C41](tasks/C41-rooms-store.md) | a household's own rooms, and samples kept per room: migration `0012`, the sampler and the scheduler | — |
| [C42](tasks/C42-tokens-events-store.md) | household tokens and client-chosen event ids: migrations `0013` and `0014` | — |
| [C43](tasks/C43-rooms-web.md) | the rooms page, tokens, and the plant form's room | C41, C42 |
| [C44](tasks/C44-api-plants.md) | the API's frame and its document; schedule, plants, care, task controls, species, rooms | C43 |
| [C45](tasks/C45-api-settings.md) | the rest of the pages as JSON: drafts, settings, Tado, diagnostics, people, account | C44 |
| [C46](tasks/C46-readings-wiring.md) | posted readings, wiring, the operator's notes, and the proof | C44, C45 |

### Waves

They run one after the other: C41 and C42 share `internal/store`, and the rest share
`internal/web`. All of it lands on one branch, which merges to `main` once, after C46's
definition of done holds.

### Where the risk is

- **C41** rewrites how a plant names its room and drops the column it used. The previous
  image cannot run against the migrated database, so going back means restoring a dump.
- **C42** adds a column to `care_events`, the one table that cannot be rebuilt. No existing
  value changes, and the migration test compares every row.
- **C46** opens the first route that a request with no person behind it can write to.

### Design calls

Made while writing the cards on 2026-12-26, and open to being overruled.

| # | Call | Instead of | Card |
|---|---|---|---|
| 1 | A person adds rooms, and Tado's are offered | adding every Tado room by itself, which would bring back the ones somebody deleted | C41, C43 |
| 2 | A household token can only post readings | a token for the whole API, which would sit in plain text on a Raspberry Pi | C42 |
| 3 | Signing in stays on the pages; the API takes their cookie | designing the phone's sign-in now, before there is a phone app to try it with (phase 7) | C44 |
| 4 | The OpenAPI document is generated from the handlers' types, and a copy is committed | writing it by hand, which drifts, or generating code from it, which needs a dependency | C44 |
| 5 | The API lives in `internal/web`, next to the pages | a package of its own, which would have to share or copy the rules the pages apply. Phase 6 deletes the templates and leaves the API there | C44 |
| 6 | Posted readings are kept one per 5 minutes | keeping all of them, which lets a script in a loop fill the disk | C46 |
| 7 | A care event's id is unique within its plant | unique across the deployment, which would tell one household about another's | C42 |

## Phase 5 — usable without Tado

The contract is SPEC §5's curated catalog, §16's cost control and §20's presets, with the
edits they caused in §1, §3, §6, §7.3, §12, §15 and §17.

| Card | Scope | Deps |
|---|---|---|
| [C47](tasks/C47-seed-catalog.md) | the curated catalog: migration `0015` and the `seed` origin | — |
| [C48](tasks/C48-room-presets.md) | a room with a stated climate, as the default: migration `0016`, the engine, the pages and the API | — |
| [C49](tasks/C49-draft-limits.md) | an allowance per household and a monthly budget for drafting: migration `0017` | — |
| [C50](tasks/C50-first-plant.md) | the first plant without Tado or a key, the operator's notes, and the proof | C47, C48, C49 |

They run one after the other on one branch, which merges to `main` once, after C50's
definition of done holds.

### Where the risk is

- **C47** gives every household numbers that nobody in it chose. The validator catches an
  impossible one, not a merely wrong one, so a person reads the list before it ships. A slug
  is permanent, which makes a renamed plant the mistake that cannot be undone.
- **C49** guards money. Its tests start drafts at once, because a limit that is only right
  one request at a time is no limit. A draft that fails uses up no allowance but does cost
  money, so a household whose drafts keep failing can use up everybody's month, slowed only
  by the hourly limit. Look at that again before sign-up opens (phase 8).

### Design calls

Made while writing the cards on 2026-12-28, and open to being overruled.

| # | Call | Instead of | Card |
|---|---|---|---|
| 1 | The live database gets the curated catalog too, beside the species it has | only fresh ones, which would leave the two catalogs to drift | C47 |
| 2 | The snake plant stays *Sansevieria trifasciata* and the bedding geranium *Pelargonium × hortorum*, as labels have them; every other name is the one Kew accepts | *Dracaena trifasciata* and *Pelargonium × hybridum*, which would sit beside the species somebody drafts from a label | C47 |
| 3 | A curated species that harms cats or dogs says so in its care advice, by the ASPCA's lists, and by the Pet Poison Helpline and NC State Extension for three plants those lack. One with no warning is not thereby safe: five are on no list | a field of its own, which every drafted and hand-written species would need too | C47 |
| 4 | A preset stores two numbers | storing the answer, which could not be corrected against a thermometer | C48 |
| 5 | A new household gets no room, and a plant with none is still scheduled as in a typical one | making a room for everybody, which most would have to rename or delete | C48 |
| 6 | The operator has no allowance, only the budget | counting the drafts that fill the shared catalog against one household | C49 |
| 7 | A draft that finds its species already there counts | giving it back, though it cost as much as any other | C49 |
| 8 | The model stays as it is | moving to a cheaper one before it is compared on known species, which costs a few dollars and needs the owner's word | C49 |

## Open decisions

- **Which weather plan.** Open-Meteo's free API is for non-commercial use and allows 10,000
  calls a day. A 23-day request counts as about 1.6 calls, so hourly refreshes reach that
  at roughly 250 distinct locations. Whether a hosted service may use it at all has to be
  settled by phase 8.
