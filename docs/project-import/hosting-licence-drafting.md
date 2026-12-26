# Sillgrove: hosting, licence and drafting budget

Dec 22, 2026 · @Luca Bartolotti

All three decisions were settled on 22 December 2026: hosting stays on serverone until a public launch, the licence is FSL, and each household gets 10 drafts in its first 30 days, then 3 a month, under a $25 monthly cap.

| Decision | Recommendation | Main trade-off |
| --- | --- | --- |
| Hosting | Decided: serverone for now. At public launch, one Fly machine plus Neon Launch Postgres, both in London, is the suggested move | Two vendors and no uptime guarantee at this price, in return for not running Postgres yourself |
| Licence | Decided: FSL-1.1, with Apache-2.0 suggested as the later licence, and a contributor agreement before the first outside contribution | Not open source for each version’s first two years, in return for blocking commercial rivals |
| Drafting | 10 drafts in the first 30 days, then 3 a month, on GPT-6.2 Sol, with a $25 monthly cap for the whole service | Sol is unproven on this prompt, so it needs a comparison with Astra first |

## Hosting at public launch: Fly and Neon

The database decides this. Care history cannot be recreated, and phase 8 requires point-in-time recovery, so paying for managed Postgres is worth more than the cheapest server.

| Option | Monthly, before VAT | Point-in-time recovery | What you run |
| --- | --- | --- | --- |
| Hetzner CX33 server with backups | about €11 ([server](https://www.hetzner.com/cloud/cost-optimized), [backups at 20%](https://docs.hetzner.com/cloud/billing/faq/)) | You build it | Server, Postgres and recovery |
| **Fly app + Neon Launch** | **about $24** ([Fly](https://fly.io/pricing.md), [Neon](https://neon.com/pricing.md)) | Up to 7 days | App only |
| Fly app + Fly Managed Postgres Basic | about $45 ([Fly](https://fly.io/pricing.md)) | Included; window not published on the pages checked | App only |

- The scheduler holds a database connection all the time, so Neon never sleeps. The $24 already assumes it is always on.
- That lock also needs Neon’s direct connection string, not the pooled one.
- Fly’s $4 Postgres plan has no point-in-time recovery, so it does not meet phase 8.
- Hetzner’s page showed its low-cost servers as unavailable on 22 December.
- Keep a nightly database dump with a third provider. Neon’s recovery does not help if the Neon account itself is lost.

## Licence: FSL

FSL keeps the source visible and allows self-hosting, but [blocks competing commercial use](https://spdx.org/licenses/FSL-1.1-ALv2.html). Each version [becomes Apache-2.0 or MIT after two years](https://fsl.software/). Until a licence file is added, others generally have [no permission to use, change or share the code](https://choosealicense.com/no-permission/).

| Licence | Self-hosting | Rival hosted service |
| --- | --- | --- |
| MIT or Apache-2.0 | Yes | Allowed, and can stay closed |
| AGPL-3.0 | Yes | Allowed, but modified source must be shared |
| **[FSL](https://fsl.software/) (chosen)** | Yes | [Commercial rivals blocked](https://spdx.org/licenses/FSL-1.1-ALv2.html) for two years per version, then allowed; not open source until then |

Apache-2.0 is the suggested later licence because it includes a patent grant, which MIT does not spell out. You are the only human author in the history, so you can still offer the code on other terms later. A contributor agreement preserves that once others contribute. Before publishing the licence, confirm that no employer has a claim on the code.

## Drafting: about 3 to 17 cents a draft

| Model | [Price per million tokens](https://developers.openai.com/api/docs/pricing?from=HN), in / out | Typical draft | Worst case | A household’s first 30 days (10 drafts) |
| --- | --- | --- | --- | --- |
| GPT-6 Astra, the current default | [$10 / $50](https://developers.openai.com/api/docs/models/gpt-6-astra.md) | $0.17 | $1.81 | $1.71 |
| GPT-6.3 Astra | $8 / $40 | $0.14 | $1.44 | $1.37 |
| **GPT-6.2 Sol** | [$2 / $10](https://developers.openai.com/api/docs/models/gpt-6.2-sol.md) | $0.03 | $0.36 | $0.34 |

After the first 30 days, a household using all 3 drafts costs about $0.10 a month on Sol.

- **Today’s limit is not a budget.** Ten drafts an hour lets one household spend about $1,200 a month on the current default.
- **The quota has to be stored in the database.** The current limit resets whenever the app restarts. A failed call should not use up a draft.
- **The $25 cap covers about 730 typical Sol drafts.** When it is reached, people fall back to the manual form. It also limits abuse through repeated sign-ups.
- **Compare before switching.** Draft about 20 known species on Sol and GPT-6.3 Astra, for about $3.50. If Sol’s watering constants are worse, use GPT-6.3 Astra with the same quota; $25 then covers about 180 drafts.
- **No paid tier for drafting at launch.** It costs too little to justify billing.

## Assumptions and one related cost

- **Draft size is an estimate, not a measurement:** 2,100 tokens in and 3,000 out, including reasoning. The input is estimated from the length of the prompt and schema in the code. The “species drafted” lines in your cluster logs hold the real counts.
- **Worst case** is a full-length answer followed by a full-length correction, at the code’s limit of 16,000 output tokens each.
- **Hosting** assumes one 512 MB Fly machine, Neon’s smallest size (0.25 units, 1 GB of memory) running all month, and about 1 GB of data. The Fly Postgres row assumes 10 GB of storage.
- **Prices** are list prices from pages retrieved 18–22 December 2026, before VAT.
- **Weather data:** Open-Meteo’s free service [excludes apps with subscriptions or advertising](https://open-meteo.com/en/terms). Charging users would mean a paid plan. The only price found was [$29 a month, from 2023](https://openmeteo.substack.com/p/api-subscriptions-for-commercial), so check it before adding a paid tier.
- The licence section is general information, not legal advice.
