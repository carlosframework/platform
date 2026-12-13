# Dashboard UX roadmap (operator dashboard and customer console)

Source reviews (Astra 6.3, 2026-12-12, against origin/main 2552d7299):

- Operator: `docs/superpowers/reviews/ASTRA-FINDINGS-operator-dashboard-ux.md` (cited below as **O §n**)
- Customer console and Analytics: `docs/superpowers/reviews/ASTRA-FINDINGS-console-ux-analytics.md` (cited as **C §n**)

This file orders the findings into releases. Release 1 of each track has
its own detailed plan; later releases get a plan (and, where marked, a spec)
when release 1 has landed. Nothing in release 1 collects new data at the
edge or on boxes, and nothing changes what a customer is billed.

Already split off: account switcher and mobile Accounts page sorted by
name, with a find box on mobile (branch `account-list-sort-search`).

## Track O: operator dashboard (`/fleet`)

### O1, release 1 (plan: `2026-12-12-operator-dashboard-r1.md`)

| # | Change | Finding |
|---|---|---|
| O1.1 | Attention items for firing alerts use the rule's own title and what-to-do text (`internal/alerting/ruletext.go`), say which instance/app/account is affected where known, and link to the incident (alert history deep link); restore-test rules link to Backups | O §6 |
| O1.2 | The callout's empty state says "Everything is running" only when every source it reads was read; otherwise it names what could not be checked | O §6 |
| O1.3 | Console-side alert rules (certificate expiry, broken alert delivery, seal key, mailer, unhealthy copies) reach the attention box | O §6 |
| O1.4 | Job table: Waiting / Idle states for jobs gated off or with nothing to do, with "last checked" separate from "last ran"; "Outbound transfer report" renamed | O §7 |
| O1.5 | Dashboard shows a one-line job summary linking to the full table on Boxes instead of the full table | O §2 |
| O1.6 | Boxes table: "Load" column is memory used, so label it that; Critical shown in words, not colour alone | O §3 |
| O1.7 | Accounts and Apps in the operator rail: `/fleet/accounts` (search, filters, sorts incl. lowest margin first) and `/fleet/apps` (account, live URL link, state, release, last deploy) | O §5 |
| O1.8 | Account links everywhere (People, Person, Billing accounts, Activity, Economics accounts) go to the new account row/page rather than filtered activity; dashboard activity links the app and its live URL | O §5 |
| O1.9 | Dashboard business row: MRR, failing renewals and cancellations, lowest-margin accounts, all from existing Billing data | O §4, §8 |
| O1.10 | Economics stops pricing edge HTTP requests as S3 requests: the line is relabelled or S3 request cost shows as not measured (**decision for Paul**, see plan) | O §4 |

### O2, release 2 (plan later)

- Account detail page `/fleet/accounts/{sqid}`: header, business summary with current monthly estimate, apps, domains, payments, limits, incidents (O §5, §4).
- App detail page with releases, domains, instances, usage (O §5).
- Signup cohort table: deployed week 1, again week 2, paid within 30 days; time to first deploy; accounts serving traffic (O §3).
- "People you might want to contact" list (O §8B).
- Acknowledge / snooze on attention items, and `carlos system attention --json` with a read-only operator API (O §6). Then a scheduled read-only triage agent (O §6, P3).

### O3, later (needs a spec first)

- Daily per-account cost history and forecast, cost-growth alarms (O §4, §8D).
- Attributing email, PDF, media, payment fees and domain wholesale cost (O §4).
- Durable per-account S3 operation counts (O §4).
- Durable deploy outcomes and wake latency metrics (O §3).
- Abuse trend summaries; monitoring-the-monitoring panel (O §8E, §8F).

## Track C: customer console

### C1, release 1 (plan: `2026-12-12-console-analytics-r1.md`)

| # | Change | Finding |
|---|---|---|
| C1.1 | Analytics link on every deployed and starred app row (desktop and mobile) | C §2 |
| C1.2 | Analytics second in the app tabs and mobile index | C §1.5 |
| C1.3 | Traffic card directly under the status summary on Overview | C §1.4 |
| C1.4 | A failed analytics read shows the error alone, never zero totals beneath it (regression test) | C §1.7 |
| C1.5 | Visible chart heading ("Page views by day/hour"), a one-line hint that days open their hours, and a bot share line | C §3.7, §4.2 |
| C1.6 | Small accessibility fixes: page titles include the section, star buttons name their app, `show=pages` survives chart drill-down | C §4.5 |

### C2, release 2 (plan later)

- Previous-period comparisons with correct handling of the partial current day (C §3.3).
- "What changed" callouts from page and referrer deltas (C §3.4).
- Full referrer view, change columns, and the app's own hosts shown as "this site" rather than a referrer (C §3.5).
- Promote / rollback markers on the chart (C §3.10).
- App switcher that keeps the section and range (C §2).
- Sign-in returns to the requested page (C §2.4).
- Status on the app list explains its reason and agrees with Overview (C §1.3).

### C3, later

- Account-wide Analytics with coverage ("12 of 14 apps reporting") (C §3.15).
- Bandwidth against plan allowance (C §3.11).
- HTTP status counts beside traffic from request-recorder minute summaries (C §3.8).
- Needs a spec and new edge collection: response-time histograms, campaign parameters, named events, recent visitors (C §3.9, §3.12–3.14).
- Not planned: new vs returning visitors (breaks the daily-rotating visitor model), exit pages.

## Rules for every release

- All new or changed user-facing strings go through the copy-review skill before they are written into a file; copy decks live beside the plan as `*-copy.json`.
- No tenant or customer names in code, tests, fixtures or copy: use `shop`, `example.com`.
- Operator pages are read-only views; seeing an account or app on `/fleet` grants nothing on it.
- Each release is one branch, squash-merged on amadan after CI and an Astra review.
