# Copy review brief: region labels, plan 1 (console) (delegated by Paul)

Paul delegated copy review for plan copy to you. You are the copy editor; your
edits will be applied verbatim as approved copy.

## What the change is

The console (the web app people use to manage their apps) now says where every
app and every instance runs, as a place and a code: "London (uk)". Paul ruled
that form on 2026-10-25. It shows on the account's app list, an app's overview,
the Running tab, each instance's page, the Releases page, Settings, and the
fleet pages. The spec is `docs/superpowers/specs/2026-10-25-region-labels-design.md`
(sections 3 and 6); the plan's copy rows are in
`docs/superpowers/plans/2026-10-25-region-labels-1-console.md`, "Copy rows".

Background a reader needs:

- A **region** is where an app's instances run. Each deployment has one home
  region. An app has a stored region (where its new instances go), and its
  instances can also run in other regions.
- A **fleet** is a group of machines a customer owns. An app placed on a fleet
  runs there instead of in a platform region. `<name>` is the fleet's name, for
  example `private`.
- A **pool** is a named group of instances an app shares; some instances (static
  sites, for example) are served from every region at once.
- A **move** takes an instance from one region to another. While it is under
  way the label gets a phrase beside it.

Example renderings: "London (uk)", "Dublin (ie)", "Sydney (au)", "the home
region" (a deployment that names no home), "fleet private", "pool shop",
"every region".

## House rules (Paul's, all binding)

- No em dashes, ever. Use a full stop and a new sentence, lower case where the
  string is lower case.
- Case as the string replaced or as drafted: labels and phrases are lower case
  because they sit inside sentences and table cells.
- Plain words. No jargon a reader would not know. Short.
- Neutral names only (shop, example.com, private). Never a tenant's name.
- Human text only. If a string is not human text (a code, a log line, a JSON
  key), flag it rather than edit it.
- Keep every placeholder exactly (`<label>`, `<name>`, `<n>`, `<code>`,
  `<place>`, `<app>`).
- Do not change meaning or the facts a string states. If a fact looks wrong or
  conflicts with another row, flag it.
- The label form `<place> (<code>)` is Paul's ruling. Do not change it.
- Rows marked "text unchanged" keep their approved text; only their argument
  changed. Flag them only if the new argument makes them read wrong.

## The rows

| id | where | current text |
|---|---|---|
| RC-1 | label, a fleet | `fleet <name>` |
| RC-1b | label, a pool served everywhere | `pool <name>` |
| RC-2 | label, no home named | `the home region` |
| RC-3 | label | `<place> (<code>)` (Paul's ruling, fixed) |
| RC-4 | move phrases, beside the label (Running: under it; instance page: after a comma) | `moving to <label>` / `arriving from <label>` / `returning from <label>` |
| RC-4b | label, served from every region | `every region` |
| RC-12 | Running, text unchanged | `New instances start in <label>, this app's region.` |
| RC-13 | Running, text unchanged | `New instances can't start in <label>, this app's region, right now. Pass a region to place one elsewhere.` |
| RC-14 | Settings, Placement section, the fleet form's button (was `Move`) | `Change fleet` |
| RC-15 | account app list and overview tile, under the region | `also in <label>: <n> instance` / `also in <label>: <n> instances` |
| RC-18a | Settings, General, Region section | `This app's region is <label>.` |
| RC-18c | Running, an app whose instances share a pool | `New pooled instances start in <label>.` |
| RC-18d | Settings, Region section, fleet app (existing sentence, reused) | `This app runs on your fleet <name>.` |
| RC-18e | Running, pooled app that cannot start in the home | `New pooled instances can't start in <label> right now. Pass a region to place one elsewhere.` |
| RC-19 | Settings, after RC-18a: where the stored region came from | `Chosen when the app was created.` / `From your timezone when the app was created.` / `From your network location when the app was created.` / `The platform default.` |
| RC-20 | Releases, Live now, under the instance count | `<n> in <label>`, joined with `, ` (e.g. `2 in Dublin (ie), 1 in London (uk)`) |
| C21 | Activity line, text unchanged | `created app <app> in <label>` |
| RL-H1 | column and section heading (existing approved word, reused) | `Region` |
| RL-S1 | Settings, Region section, a link to the Running tab | `See Running for where new instances start.` |
| RL-U | Settings, Region section, when the region cannot be read (existing sentence, reused) | `Could not read where this app runs.` |
| MV-O | the offline move doors' sentences, text unchanged, region arguments now labels | e.g. `Waiting for <box> in <label> ...`, `no eligible box in <label> publishes an edges file`, `<host> is already served from <label>. move it back with a new move` |

## Interpretations to confirm or flag

1. The `—` shown in an empty table cell (a region that could not be read) is
   the tables' existing empty-cell mark, not prose. Confirm it may stay.
2. "also in" skips instances served from every region, and other accounts'.
3. With no home named, the offline sentences that used to say "home" now say
   "the home region".

## Output

Markdown, in this shape:

1. A table of changes only: `ID | current | new | why` (a few words in why).
   Leave unchanged rows out.
2. A list of flagged rows: `id | problem`, and one line per interpretation
   (1 to 3): confirmed, or the problem.
3. One line of counts: how many rows you changed, flagged and left alone.

Do not edit files.
