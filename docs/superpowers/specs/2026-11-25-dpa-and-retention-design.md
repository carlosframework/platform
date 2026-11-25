# Data processing agreements and customer-set retention

Status: rev 5, 2026-11-25. Spec review closed by Paul after round 4. Branch `dpa-and-retention`.
Asked for by Paul, 2026-11-25 (prompts on the branch ledger).

Review history:

- Round 1 (Astra, `CODEX-FINDINGS-dpa-and-retention.md`, 89a4b186):
  NOT READY, 4 P1, 10 P2, all accepted, marked **(R1-n)**.
- Round 2 (Astra, `CODEX-FINDINGS-dpa-and-retention-R2.md`, f8c67930):
  NOT READY, 3 P1, 5 P2, marked **(R2-n)**. Two P1s repeated round 1's
  fault families (R1-2 deletion revocation, R1-4 notice before change),
  so stopping rule 2 applied and Paul chose, 2026-11-25:
  - deletion: **one gate and a guard test** (§6.2);
  - notice: **the console sets the date** from actual deliveries (§4.3);
  - the new P1 on app deletion: **auto-purge after the trash period**
    through the Trash page's own purge (§6.5);
  - console backups: **say 15 days** in the policy (§6.4).
- Paul, 2026-11-25: the record is a **PDF on headed paper** (§3.8).
- Round 3 (Astra, `CODEX-FINDINGS-dpa-and-retention-R3.md`, 9c0f92fc):
  NOT READY, 3 P1, 5 P2, marked **(R3-n)**. All three P1s were in
  earlier families; Paul chose, 2026-11-25:
  - deleted apps' database backups: **split out** to their own design
    (#199's "full fix"); until it lands the DPA promises them deleted on
    request within 30 days, through an operator action (§6.6);
  - re-sign-in after deletion: **a 1-hour cooldown** in the one gate,
    no attempt timestamps (§6.2);
  - the live policy: **record a baseline first** (§3.1);
  - a **short targeted round 4** on the sections rev 4 changes.
- Round 4 (Astra, `CODEX-FINDINGS-dpa-and-retention-R4.md`, 12a744b6):
  NOT READY, 2 P1, 2 P2, marked **(R4-n)**. Paul, 2026-11-25: apply the
  fixes and **stop reviewing the spec**; go to the plan. The tasks on
  sign-in, deletion and storage get their own Astra review when built
  (stopping rule 3), and the branch gets one before merge.

## 1. Why

A customer who runs an app on the flagship processes personal data
through it, so under GDPR Article 28 they need a data processing
agreement (DPA) with the operator. Today the flagship's privacy policy
says "we will sign a data processing agreement with you on request at
privacy@carloku.com", which means a contract by email for every
customer. The focus-group panels (docs/drafts/focus-group-20261030)
named a DPA and a subprocessor list as blocking questions for a
business buyer.

Paul's rulings for this work:

- The DPA is built into the console, not handled outside it. A
  customer accepts the operator's standard DPA in account settings.
  There is **no approval step**: the operator publishes one standard
  text and every acceptance binds both sides to it (Paul's "go ahead"
  to that proposal, 2026-11-25).
- Every promise the privacy policy and the DPA make gets built, not
  kept by hand.
- Customers set their own retention. The default is **keep
  indefinitely**, changeable in account settings for every app, or
  per app.

The platform is general-purpose: everything here is an operator
feature. The flagship configures its own DPA text and URL; a
self-hoster who runs no service for others never turns it on.

## 2. What the promises are, and what is built

The flagship privacy policy (carloku `/privacy/`, live 2026-11-11) and
the DPA this work adds promise:

| Promise | State on main edaed836 | This work |
|---|---|---|
| Visitor statistics kept 400 days | prune built (a3c407d4), operator-wide `CARLOS_ANALYTICS_RETENTION_DAYS`, version-aware, not switched on for the flagship | replaced by the customer's setting, default indefinite (§5); policy text changes |
| Request records up to 7 days | **not true today**: the box prunes them with a plain delete in a versioned bucket, so every pruned chunk survives as a noncurrent version forever, and a retired box's chunks are never pruned at all (R1-3, R1-11) | the retention sweep (§5.4) deletes every version, for every box, live or gone |
| Logs and errors (not in the policy today; in the DPA) | same gap as request records | same sweep |
| Mail events 30 days | **only pruned when another mail event arrives** (`mailevents.go:75`); an idle account keeps them forever (R1-10) | prune on the hourly worker (§5.6) |
| Demo IP gone 7 days after the demo | built (`demo_store.go`) | unchanged |
| Delete everything about a person, incl. the sign-in record, within 30 days of a request | **by hand only; no deletion path exists** | self-serve and operator deletion (§6) |
| Console backups gone within 8 days | **not true**: console.db snapshots are kept 7 days (`lease.go:95`, `ops/litestream.go:448`), then live 7 more as noncurrent versions (R2-4) | the policy says 15 days (§6.4, Paul) |
| Email account owners 30 days before a policy change that matters | **not built** | notices (§4) |
| DPA on request | **by email** | built in (§3) |
| DPA: 30 days' notice of a subprocessor change, right to object | n/a | notices (§4), per-account applicability (§3.5) |
| DPA: breach notice within 48 hours | n/a | incident notices (§4.4) (R1-13) |
| DPA: delete app data, backups included, within 30 days of deleting the app or account | **not for every app**: the trash sweep refuses an app with email estate or a provisioned store (`lifetimes_purge.go:236`, `release/trash.go:345`); only the Trash page's manual purge tears those down (`ownership.go:625`) (R2-3) | auto-purge through the same purge (§6.5); database backups on request until #199 (§6.6) |
| DPA: help with data-subject requests | n/a | the app's data is the customer's; logs and statistics are covered by §5, people by §6 |

## 3. Accepting the DPA

### 3.1 Documents

A **legal document** is a row the operator publishes from the operator
area (`/fleet/legal`, `operatorOnly`):

```
legal_documents(
  id INTEGER PRIMARY KEY,
  kind TEXT NOT NULL,          -- 'dpa' | 'terms' | 'privacy'
  version TEXT NOT NULL,       -- operator's label, e.g. '2026-11-25'
  url TEXT NOT NULL,           -- the human-readable page at a stable, versioned URL
  body_url TEXT,               -- 'dpa' only: the agreement as a bare HTML fragment (§3.8)
  body TEXT,                   -- 'dpa' only: that fragment, sanitized, as fetched
  sha256 TEXT NOT NULL,        -- digest of the fetched bytes (body_url for 'dpa', else url) (§3.4)
  summary TEXT NOT NULL,       -- what changed, plain text, goes in the notice
  published_at INTEGER NOT NULL,
  effective_at INTEGER,        -- NULL until known: set by the console for 'terms'/'privacy' (§4.3)
  needs_notice INTEGER NOT NULL,  -- 0 only for a change the operator marks as not needing notice
  published_by TEXT NOT NULL,
  UNIQUE(kind, version)
)
```

Rows are append-only, apart from `effective_at` being set once (§4.3).
With no `dpa` row the DPA pane does not render.

**The first row of a kind is a baseline (Paul, R3-2).** For `terms` and
`privacy`, the publish form offers only "Record the version already in
force" until a row exists: `needs_notice = 0`, `effective_at` the date
that version took effect (entered, not now), and no notice. It records
what customers already have; it cannot change anything. Every later row
goes out with notice, unless the operator marks it as not needing
notice (a typo fix). For `dpa` the first row is the first agreement
anyone can accept, so it too has no notice to give: nobody has
accepted an earlier one. A later `dpa` row with `needs_notice = 1` names an
`effective_at` at least 35 days after `published_at` (30 days of notice
plus 5 for delivery); it is the earliest date, and §3.5 moves it later
per account.

### 3.2 The account settings pane

`/a/{sqid}/settings` gains a **Data processing** pane when a `dpa`
document exists:

- **No DPA in force:** one line saying what a DPA is for, a link to the
  current text, and a form for the details the agreement names:
  customer legal name, registered address, country, and the signer's
  name and role. An **Accept** button submits it.
- **In force:** "DPA {version} in force since {date}, accepted by
  {signer} for {legal name}", a link to the record (§3.3), and, when a
  newer version is pending for this account, "Version {v} applies from
  {date}: {summary}".

Accepting is **owner-only**. Gate order is the house order: session →
CSRF → owner (byte-identical 404) → write rate limit →
`requireFreshAuth` last.

### 3.3 The record

```
dpa_acceptances(
  id INTEGER PRIMARY KEY,
  account_id INTEGER NOT NULL,
  document_id INTEGER NOT NULL REFERENCES legal_documents(id),
  letterhead_id INTEGER NOT NULL REFERENCES letterhead(id),
  legal_name TEXT NOT NULL,
  address TEXT NOT NULL,
  country TEXT NOT NULL,        -- ISO 3166-1 alpha-2
  signer_name TEXT NOT NULL,
  signer_role TEXT NOT NULL,
  accepted_by TEXT NOT NULL,
  accepted_ip TEXT NOT NULL,    -- s.clientIP(r)
  accepted_at INTEGER NOT NULL,
  ended_at INTEGER              -- set when the account is deleted
)
```

One live row per account (`ended_at IS NULL`, a partial unique index).
The form offers the **newest published** `dpa` document, including one
published but not yet effective: an owner accepting during a notice
period sees that version's summary and accepts it directly, so they are
owed no notice for it.

**The acceptance names what was shown (R2-7, R3-7).** The pane shows
the agreement itself, rendered from the stored `body` (§3.8), with the
parties filled in from the current letterhead and the details typed
into the form, so the owner reads the same text the PDF will carry. The
form carries the document's `id` and `sha256` and the `letterhead.id`
as hidden fields. The POST, and the
step-up replay of it (`stepup.go:325` parks and replays the form),
accepts only if that id is still the newest `dpa` document, the digest
matches, and the letterhead id is still current. Otherwise nothing is recorded and the pane re-renders
with the newer text and "A new version was published while you were
reading. Review it and accept again." (A letterhead change gets the
same treatment.) The record stores the ids it was given, never
"whatever is current now".

The acceptance writes an audit row (`dpa.accept`, empty app) and emails
the accepting owner a confirmation with the record's fields, the
document's URL and digest, and a link to download the PDF (§3.8). The
console's mail is plain text without attachments, so the PDF is a link,
not an attachment.

`GET /a/{sqid}/settings/dpa` (member-readable) shows the record: the
operator, the customer details, version, URL, digest, who accepted and
when, a **Download PDF** button (§3.8), and a print stylesheet as the
fallback when no PDF engine is configured.

### 3.4 Pinning the text (R1-5)

Publishing fetches the document once (`body_url` for a `dpa`, `url`
otherwise) and stores the SHA-256 of the bytes. The
fetch uses the same guarded client as alert webhooks
(`alertdial.go`): HTTPS only, the destination checked at dial time
against private, loopback, link-local and metadata ranges, no
redirects, a 10-second overall deadline, and a 2 MiB body limit. Any
failure refuses the publish with the reason. The operator keeps every
version at a stable URL (the flagship: `/dpa/{version}/`).

### 3.5 Which version applies to an account (R1-4)

A version takes effect for an account, not globally. For an account
with a live acceptance of version A, the version in force is the
newest `dpa` document V, at or after A, such that either V is A, or
all of:

- `V.effective_at <= now`, and
- `V.needs_notice = 0`, or this account's notice for V (§4) was
  delivered to at least one owner at least 30 days ago.

So a notice delivered late moves that account's date later; it never
shortens the notice. The pane, the record page and `/fleet/legal` all
read this one function (`dpaInForce(account, now)`), with a table test
covering accepted-during-notice, late delivery, failed delivery,
skipped versions, and an account created during the notice period
(which accepts the newest version directly, §3.3).

An objection under the DPA is handled by email; the console records
nothing for it in this work.

### 3.6 The letterhead

The operator sets the letterhead once, from `/fleet/legal`
(`operatorOnly` + `requireFreshAuth`):

```
letterhead(
  id INTEGER PRIMARY KEY,          -- append-only; the newest row is current
  logo BLOB,                       -- optional; PNG or SVG, at most 200 KB; SVG sanitized (no script, no external refs).
                                   -- With no logo the entity name is set as a wordmark.
  logo_type TEXT,
  entity TEXT NOT NULL,            -- e.g. 'Team Tito Limited'
  registered_office TEXT NOT NULL,
  company_number TEXT NOT NULL,
  vat_number TEXT,
  signatory TEXT NOT NULL,         -- e.g. 'For and on behalf of Team Tito Limited'
  privacy_address TEXT NOT NULL,   -- e.g. privacy@carloku.com
  footer TEXT,                     -- e.g. 'Carloku is run by Team Tito Limited.'
  created_at INTEGER NOT NULL,
  created_by TEXT NOT NULL
)
```

No letterhead: no pane renders, and `/fleet/legal` says why. Each
acceptance records the `letterhead.id` current when it was made, so its
PDF always carries the letterhead it was accepted under. (This replaces
rev 2's two environment variables.)

### 3.7 The operator list

`/fleet/legal` lists the published documents with each one's notice
progress (§4.3), a form to publish, the accounts with a DPA in force
(account, legal name, country, version accepted, version in force,
accepted by, when), the letterhead form (§3.6) with a sample PDF, and
the incident form (§4.4). Nothing to approve. A rail entry in `opRail`.

### 3.8 The PDF on headed paper

`GET /a/{sqid}/settings/dpa.pdf` (member-readable, the same gates as
the record page, plus the write rate limit as a cost bound) returns the
executed agreement as a PDF:

1. **Page header** on every page: the letterhead logo and entity name;
   **page footer**: registered office, company number, the footer line,
   "Version {v}" and "Page n of m".
2. **The agreement**, from the stored `body` of the accepted document,
   with the parties filled in: the operator from the letterhead, the
   customer from the record.
3. **Execution page**: for the customer, legal name, address, country,
   signer's name and role, "Accepted electronically in the {operator}
   console by {accepted_by} on {date, UTC}"; for the operator, the
   letterhead's signatory line and "Formed on acceptance"; then the
   document URL, its SHA-256, and the record's id.

The console builds one self-contained HTML document from a template in
`internal/console/templates` (no external resources: the logo is a
`data:` URI, fonts are the PDF engine's own) and posts it to the PDF
engine it already proxies for tenants (`Config.PDFEngine`,
`forms/chromium/convert/html`), as an operator call: not metered against
the account, a 30-second deadline, a 10 MiB response limit. It renders
on each request; nothing is cached or stored, since the inputs are all
immutable rows. With no engine configured, the button is hidden and the
record page's print stylesheet is the fallback.

**The stored body.** The flagship publishes each version twice: the
site page at `/dpa/{version}/` and the agreement alone, a bare HTML
fragment, at `/dpa/{version}/agreement.html`. Publishing fetches the
fragment through the guarded client (§3.4) and runs an allow-list
sanitize over it (headings, paragraphs, lists, links, emphasis). **If
the sanitize changes a single byte, the publish is refused** with what
it removed (R3-7): the fragment must already be canonical. So the
stored `body` is exactly the fetched bytes, and `sha256` is the digest
of the text the pane shows, the PDF prints and the customer accepted. The PDF and the digest
therefore describe exactly the text the customer accepted, whatever
happens to the website later.

## 4. Notices (R1-4, R1-6, R1-13)

One delivery mechanism carries three kinds of operator notice.

### 4.1 Recipients, per person

```
notices(
  id INTEGER PRIMARY KEY,
  kind TEXT NOT NULL,             -- 'document' | 'incident'
  document_id INTEGER,            -- for 'document'
  subject TEXT NOT NULL,
  body TEXT NOT NULL,
  audience TEXT NOT NULL,         -- 'all-owners' | 'dpa-owners' | 'accounts'
  created_at INTEGER NOT NULL,
  created_by TEXT NOT NULL,
  aware_at INTEGER,               -- for 'incident': when the operator became aware
  open_until INTEGER              -- later owners are added until this time; NULL = while the
                                  -- document's effective_at is unknown or in the future
)
notice_deliveries(
  notice_id INTEGER NOT NULL,
  account_id INTEGER NOT NULL,
  address TEXT NOT NULL,
  attempts INTEGER NOT NULL DEFAULT 0,
  next_attempt_at INTEGER NOT NULL,
  delivered_at INTEGER,
  last_error TEXT,
  cohort TEXT NOT NULL,           -- 'initial' (snapshotted at creation) | 'later'
  created_at INTEGER NOT NULL,
  PRIMARY KEY(notice_id, account_id, address)
)
notice_accounts(notice_id INTEGER, account_id INTEGER, PRIMARY KEY(notice_id, account_id))  -- for 'accounts'
```

**The initial cohort is snapshotted in the same transaction that
creates the notice** (R3-5): every owner of every account in the
audience at that moment, `cohort = 'initial'`. Only that cohort decides
a date (§4.3). After that, the hourly pass, for each notice still
open, inserts a `cohort = 'later'` row for every owner it does not
already have (`INSERT OR IGNORE`), so an owner added during the notice
period is told too, without moving any date. A restart changes
nothing: both cohorts are rows. A document notice stays open until its `effective_at`.
An owner who loses the role keeps their row; a delivery already sent
is not undone.

### 4.2 Sending

The same pass then sends up to N deliveries (N = 200 per hour)
ordered by `next_attempt_at`, through `s.deliver` with a per-delivery
timeout. Success sets `delivered_at`. Failure increments `attempts`,
records `last_error` and sets `next_attempt_at` to now + min(2^attempts
hours, 24 h). Because failures move to the back, a failing address
never starves untried ones. Delivery is at least once: a restart
between sending and marking can send twice, and that is accepted
(the transports have no deduplication). An account deleted before
delivery has its rows removed. With N = 200 per hour, 5 days of slack
(§3.1) covers 24,000 owners; `/fleet/legal` warns when the undelivered
count would not fit before `effective_at - 30 days`.

"Delivered" means the transport accepted the message (`s.deliver`
returned nil). A later bounce does not undo it: the notice went to the
address on file.

Incident notices (§4.4) do not wait for the hourly pass or share its
cap (R2-8): see §4.4.

### 4.3 Document notices

Publishing a document with `needs_notice = 1` creates its notice:
`dpa` to `dpa-owners` (owners of accounts with a live acceptance of an
earlier version), `terms` and `privacy` to `all-owners`. The body is
the summary, the date, the URL, and for `dpa` that the customer may
object by writing to the privacy address before that date.

**For `terms` and `privacy` the console sets the date (Paul, R2-2).**
The operator does not choose `effective_at`. The audience is fixed at
publication: the owners of every account at that moment. The console
sets `effective_at` once, to **max(published_at + 35 days, the last
initial-cohort delivery + 30 days)** (R3-6), so it is never earlier
than the date the email gave, and from then on shows it on
`/fleet/legal`. Until then `/fleet/legal` reads "Upcoming: date set
once every owner has been emailed", with the count still outstanding.
The notice email cannot know the final date, so it says "applies no
earlier than {published_at + 35 days}; the date will be on {url}", and
the operator puts the console's date on the site page. An owner who joins after publication gets the notice too,
but is not in the fixed audience and does not move the date. An
account deleted before its delivery leaves the audience.

The console cannot hold back carloku.com: changing the policy page on
or after the console's date is a rule for us, written into the carloku
repo's AGENTS.md beside the website deploy instructions. The website
deploy is manual already, so this is one more check in it, not a gate
in code. That boundary is stated here so nobody mistakes the console's
date for enforcement of the site.

For `dpa`, §3.5's per-account rule makes late delivery safe by
construction.

### 4.4 Incident notices

The DPA promises notice of a personal-data breach within 48 hours of
the operator becoming aware. `/fleet/legal` has an incident form
(`operatorOnly` + `requireFreshAuth`): when the operator became aware,
the affected accounts (a list, or all), subject and body. It creates a
`kind = 'incident'`, `audience = 'accounts'` notice that stays open for
48 hours. Before saving, the form shows the number of recipients and
the hours left before `aware_at + 48 h`. Saving starts a dedicated
sender for that notice at once (R2-8): no per-hour cap, limited only by
the transport's own send rate (SES allows at least 14 a second, so
10,000 owners take about 12 minutes), with the same retry schedule,
capped at 1 hour between attempts while the deadline is ahead. The
hourly pass picks up anything left after a console restart, incident
notices first. `/fleet/legal` shows its delivery progress
against `aware_at + 48 h`, in red when any delivery is still
outstanding past it. The audit row records the operator and
`aware_at`. Deciding that something is a breach, and what to say,
stays the operator's judgement.

## 5. Retention set by the customer

### 5.1 What it covers (R1-11)

Data the operator keeps about an app's visitors and users on the
customer's behalf, in the deployment bucket under each app's prefix:

- **Visitor statistics**: `apps/<sqid>/<app>/analytics/...`
- **Logs, errors and request records**: the `logs` and `errors` chunk
  families. Request records are written into the same sink as logs
  (`reqrec_loop.go`), so they share the log setting. The policy's
  "up to 7 days" for them holds because the log setting can only be
  shortened below the operator's limit, which the flagship sets to 7.

An app's own databases, files and object store are the customer's to
manage and are not touched.

### 5.2 The settings (R1-1)

Account settings gains a **Data retention** pane (owner-only writes,
member-readable), and app settings a **Data retention** section. Each
of the two controls holds one of three states:

| State | Statistics | Logs |
|---|---|---|
| `inherit` (app level only; the app default) | the account's setting | the account's setting |
| `keep` (the account default) | keep indefinitely | keep to the operator's limit |
| `days` + N | N days, 1 to 3660 | N days, 1 to the operator's limit |

```
retention_settings(
  account_id INTEGER NOT NULL,
  app TEXT NOT NULL DEFAULT '',   -- '' = the account row
  stats_mode TEXT NOT NULL,       -- 'inherit' | 'keep' | 'days'; 'inherit' refused on the account row
  stats_days INTEGER,             -- set iff stats_mode = 'days'
  log_mode TEXT NOT NULL,
  log_days INTEGER,
  updated_by TEXT NOT NULL,
  updated_at INTEGER NOT NULL,
  PRIMARY KEY(account_id, app),
  CHECK ((stats_mode = 'days') = (stats_days IS NOT NULL)),
  CHECK ((log_mode = 'days') = (log_days IS NOT NULL))
)
```

A missing row is `inherit` at the app level and `keep` at the account
level. Each field resolves independently: app row, then account row,
then `keep`. So an app can choose `keep` under an account that set 30
days. Every change writes an audit row (`retention.set`) with old and
new values. Shortening says what it does before it saves: "Statistics
older than N days will be deleted, usually within a day." (R1-14,
R2-5: no unconditional maximum is promised anywhere.)

The settings live in console.db only: the sweep (§5.4) runs in the
console, so nothing new is written to the bucket and no box reads
anything new (R1-7).

### 5.3 Operator limits

- `CARLOS_ANALYTICS_RETENTION_DAYS` (console) stays, as a **ceiling**
  on statistics: unset means no ceiling.
- `CARLOS_LOG_RETENTION_DAYS` is read by the console too, as the
  ceiling for the log families, defaulting to 7 like the box. An
  operator who raises it on boxes raises it on the console.

The effective age of a family for an app is the shorter of the ceiling
and the customer's setting; `keep` with no ceiling means no limit.

### 5.4 One sweep for every family (R1-3, R1-14)

`analyticsPrunePass` becomes the **retention sweep**. It keeps the
daily admission, the saved cursor, the delete and key limits and the
dry run, and it already lists and deletes every object version
(`ListVersionsPage`, `DeleteVersions`). It changes in three ways:

1. **Per app.** `analytics.PruneOptions.RetentionDays` becomes
   `RetentionFor(acct, app string, fam applog.Family) int` (0 = keep).
   The walker already learns account and app from the directory
   hierarchy (`analytics/prune.go:121`). Discovery listings (accounts,
   apps) still happen; for a family whose effective age is 0 the
   walker lists nothing under it.
2. **Three families.** For each app it walks `analytics`, `logs` and
   `errors`, per box subtree, including boxes that no longer exist,
   and deletes every version of every object in an expired day or
   hour. This is what removes noncurrent versions the box's own prune
   leaves behind, and chunks from retired boxes that nobody prunes.
3. **Nothing to do, no bucket work.** When no ceiling is set and no
   app's settings resolve to a finite age, the pass returns before
   listing anything. On the flagship the log ceiling is always set
   (7), so the pass always runs there.

The box's own prune is unchanged: it keeps bounding local cost and
bucket size between sweeps, and the sweep cleans up after it.

Timing (R2-5): admission changes from "once a day" to "once a day, or
once an hour while the last pass left a backlog" (a non-empty saved
cursor), so a large backlog after someone shortens retention drains at
up to 24 bounded passes a day instead of one. The cursor records the
family as well as the box, and a test covers resuming mid-family. The
promise everywhere is "usually within a day"; nothing promises a hard
maximum. A sweep with a backlog older than 3 days raises an operator
alert, and `/fleet/legal` shows the last complete pass's date.

Cost: one daily listing per app per family per box subtree, plus the
deletes. That is the same shape the analytics prune already pays, now
for three families; no per-box polling is added.

IAM: the console's version delete under `apps/*/*/analytics/` is
`enable_analytics_version_prune` (region-host). It widens to the
`logs/` and `errors/` families, under a renamed variable
`enable_retention_version_prune` (old name kept as an alias for one
release).

### 5.5 What changes on boxes, and the census (R2-6)

No box behaviour changes. The census still applies: `internal/analytics`
is linked into the root binary (`apimode.go:37`), and the IAM widening
is a file under `infra/`. Slice 3 carries a census card for both, and
its independent review covers the widened version-delete authority on
production storage.

### 5.6 Mail events (R1-10)

`pruneMailEvents` also runs from the hourly worker, not only when a
new event arrives, so an idle sender's events still go after 30 days.

## 6. Deleting a person (R1-2, R1-8)

### 6.1 What a person is, in console.db

The plan's first task is the inventory: every table and column that
holds a person's address or a sign-in subject, each with one of three
dispositions, checked by a test that fails when a new column holding
an address appears without one (the record-write census pattern). The
dispositions known now:

| Data | Disposition |
|---|---|
| `users` row, sign-in methods, linked sign-in subjects (Keymail, social) | delete |
| email sign-in codes, step-up and pending-action records (`stepup.go`), pending approvals (`pending.go`) | delete |
| sessions | delete |
| `cli_auth_requests` for the address, pending or approved | delete |
| personal CLI tokens (minted by the person for themselves) | delete |
| account-owned tokens that record the minting person (link and platform tokens, `authstore.go:883`) | keep the token; replace the address with `deleted-person` |
| memberships; invitations sent to or by them | delete |
| stars, onboarding marks, alert connectors they own | delete |
| creator fields on apps and other account objects | replace with `deleted-person` |
| audit rows | keep, as the policy says |
| DPA acceptances naming them | keep: the customer's contract record, and the DPA says so |

### 6.2 Closing the doors

- The deletion runs in **one transaction** with the sole-owner check
  (the shape `planmembers.go:53` already uses for membership changes).
- **One identity gate (Paul's rulings on R1-2, R2-1, R3-1).** A user
  can be created, or a credential minted, in exactly one place:
  `identityGate(tx, address, now)`, inside the same transaction as the
  insert it guards. It refuses while a deletion of that address is less
  than **1 hour** old. Every path calls it: `ResolveSignIn`'s create
  (`signinmethods_store.go:93`, reached from `completeSigninSession`,
  `emailsignin.go:311`, after the code is consumed at `:427`), session
  creation, `pollCLIAuth`'s token insert (`authstore.go:720`), the
  Keymail and social callbacks (`server.go:3905`), invitation
  acceptance, and agent-login links.
- **Why a cooldown.** Every sign-in attempt lives at most 15 minutes
  (email code 15 min; `authFlowTTL` 10 min, `server.go:531`;
  `CLIAuthTTL` 10 min, `authstore.go:44`), and the Keymail attempt
  exists only as a browser cookie, so there is no trusted start time to
  compare. One hour outlives every attempt, needs no start time at all,
  and the cost is that a person who deletes their login waits an hour
  to sign up again. A test reads every attempt-lifetime constant and
  fails if any reaches the cooldown.
- **Keymail and social state lives on the server (R4-1).** Today the
  OAuth state and verifier sit only in a cookie whose 10-minute life is
  its `MaxAge` (`server.go:3009`, `:3860`), and the callback never checks
  the attempt's age (`server.go:3905`). A client that keeps the cookie
  can finish an old sign-in at any time. The sign-in start writes a
  single-use `auth_attempts(state_hmac, created_at, consumed_at)` row;
  the callback consumes it in a transaction and refuses one that is
  missing, consumed, or older than `authFlowTTL`. The cookie keeps the
  verifier and the state; the row is what makes the lifetime real. A
  test keeps the cookie past the cooldown, completes with a valid
  provider response, and requires refusal. This also closes stale
  sign-ins for everyone, deleted or not.
- **The marker.** Deletion writes `identity_deletions(subject_hmac,
  deleted_at)`: the address, and each linked sign-in subject (Keymail,
  social), under an HMAC keyed by the console's persistent signing key
  (`st.SigningKey()`), not the per-process email-code key
  (`store.go:87`), so a restart does not forget it. The hourly worker
  removes markers older than the cooldown.
- **The guard test.** A source test lists every `INSERT INTO users`,
  `sessions`, `cli_tokens` and sign-in-method statement in
  `internal/console` and fails unless it sits in a function that calls
  `identityGate` in the same transaction. A new minting path cannot
  land without it. Plus an interleaving test per path: start the
  attempt, delete the person, complete the attempt, expect refusal.
- Token validation (`CLITokenAddressContext`, `authstore.go:810`) needs
  no join: deleting the tokens is enough once nothing can mint new
  ones.

### 6.3 Self-serve and operator

`/settings` (the person's own page) gains **Delete my sign-in**. It
refuses, naming the accounts, while the person is the only owner of an
account. After `requireFreshAuth` and typing their address, it runs
§6.2 and emails a confirmation. `/fleet/people/{address}` gains the
same action for requests that arrive by email (`operatorOnly` +
`requireFreshAuth`), audited against the ops account.

### 6.4 Console backups

Deleted rows leave the console's backups within 15 days (Paul, R2-4):
console.db snapshots are taken every 24 hours and kept 7 days
(`lease.go:95`, applied box-wide including console.db,
`ops/litestream.go:448`), and once a snapshot is removed the bucket
keeps it 7 more days as a noncurrent version. One day of margin covers
lifecycle timing.

That holds only while the console's replicator runs (R3-4). A console
replica prefix that is no longer written (left behind by a console move
or a stopped replicator) never has its snapshots pruned. The sweep
(§5.4) therefore also lists the console's replica prefixes and reports
any whose newest object is older than 2 days and which is not the live
replica: an operator alert, and a row on `/fleet/legal` with a
**Delete** action (`operatorOnly` + `requireFreshAuth`, refusing the
live prefix, deleting every version). It reports rather than deletes on
its own, because deleting a console backup is not something to automate
on a guess.

The 15 days therefore rests on two operator responses, which this spec
states rather than hides (R4-3): the alert fires at day 2, leaving 13
days to delete a retired prefix; and a **stalled live replicator**
(the live prefix's newest object older than 2 days) raises its own
alert, since its snapshots stop being pruned too. Recovering the
replicator resumes pruning. Both cases are in the slice 5
measurement. Slice 4
measures it on dev before the policy changes. The policy says 15 days;
nothing in the platform changes.

### 6.5 App data after deleting an app or account (R1-9)

The DPA promises 30 days.

**Auto-purge through the one purge (Paul's ruling on R2-3).** Today the
trash sweep refuses apps with email estate or a provisioned store and
waits for a person on the Trash page. The Trash page's purge
(`ownership.go`, from the mail-estate check through `purgeAppStores`
and the mail teardown to the prefix sweep) moves into one function,
`purgeApp(ctx, acct, app, actor)`, with every guard it has today. The
page calls it with the person as actor; the trash sweep calls it, once
the trash period ends, with the system as actor, instead of refusing.
"One purge rule, never a second deleter with weaker guards" (the
sweep's own comment) still holds: there is still exactly one deleter.
A purge that fails part-way keeps the records and retries on the next
sweep, as re-entering the page does today. The control-plane and fleet
seed refusals stay. An app still in the trash 7 days after its period
ended raises an operator alert with the last error.

This is termination behaviour on production storage, so the task gets
its own review (stopping rule 3).

### 6.6 Deleted apps' databases (Paul's ruling on R3-3)

The purge above does not delete an app's database backups. A
hibernating record's replica at `instances/<host>` and a move's staging
at `moves/<host>/` are left behind by design when the record goes
(`createleftovers.go:1-22`), and the data bucket never expires current
objects. Deleting them automatically, across regions, fleets and moves,
is #199's "full fix" and gets its own design. This work does not build
it.

Until it lands:

- The DPA promises an app's **database backups** are deleted **on
  request, within 30 days**, and everything else on its own.
- **An inventory, written before ownership is lost (R4-2).** When the
  purge (§6.5) retires an app's records, in the same step and before
  any record is removed, it writes one `backup_inventory` row per
  record: account, app, the record's incarnation id, host, the bucket
  and the exact `instances/<host>` and `moves/<host>/` prefixes, the
  newest LTX object's key and version id at that moment, and
  `state = 'pending'`. Hostnames alone are never deletion authority: the
  create doors already refuse a new record on a host whose prefix holds
  an LTX file (`createleftovers.go`), and the action re-checks that the
  newest object is still the inventoried one, so a successor's data is
  never touched.
- `/fleet/legal` has an operator action over those rows
  (`operatorOnly` + `requireFreshAuth`, audited): delete every version
  under the inventoried prefixes, verify the prefixes are empty
  (current and noncurrent), and mark the row `done` with the time. A
  `done` row is never acted on again. It refuses a row whose host a
  live record holds now, or whose newest object no longer matches.
  Prefixes in another region's bucket, on a customer fleet or in a pool
  are listed as "not reachable from this console" and handled by hand.
  Apps deleted before the inventory existed have no row: those
  requests are handled by hand, and the action says so.
- When #199 lands, the DPA's deletion clause changes with notice.

**Measurement (R4-4).** Two measurements on dev, separately. The
automatic one, for an app with an object store and an email service:
the trash period, the purge, every deleted object becoming
noncurrent, and the 7-day noncurrent expiry, with the database
backups expected to remain. The on-request one: from the request, the
operator action over the inventory row, its verification that every
version is gone, and a retry after an injected failure part-way. If
either worst case exceeds 30 days, the DPA's number changes before
publishing, not the other way round.

## 7. The DPA text (flagship)

A standard processor agreement at carloku.com/dpa/, drafted as
boilerplate and to be read by a lawyer before it is relied on. It is
in copy review in the carloku repo (branch `dpa-page`). The facts it
must match:

- Parties: Team Tito Limited (processor), the customer named in the
  acceptance (controller). Formed by acceptance in the console.
- Data covered: app data; visitor statistics; logs, errors and request
  records; mail delivery records.
- **Where (R1-12):** an app's databases, files and storage stay in the
  region the customer runs it in. Visitor statistics, logs, errors,
  request records and mail records are kept in the EU (Ireland),
  whatever region the app runs in. Transfers out of the EU and UK use
  the Commission's standard contractual clauses (module 2) and the UK
  addendum.
- Retention: as §5. Deletion: as §6.5, except database backups, which
  are deleted on request within 30 days (§6.6). The approved copy says
  "including backup copies, within 30 days" and is re-reviewed for this.
- Breach: within 48 hours of becoming aware (§4.4).
- Changes: 30 days' notice, applying per account (§3.5).
- Subprocessors for app data: Amazon Web Services only. Stripe sees
  account holders' billing data, not app data. Let's Encrypt sees
  hostnames only.

## 8. Copy changes outside the console

- carloku `/dpa/`, `/dpa/{version}/` and `/dpa/{version}/agreement.html`:
  new (§7, §3.8).
- carloku `/privacy/`: the DPA line points at account settings; the
  400-day line becomes "for as long as the app's owner chooses; until
  they choose, we keep them"; logs and errors get a line; the deletion
  line gains "or delete your sign-in yourself in the console"; backups "within 8
  days" becomes "within 15 days" (§6.4); where visitor and log data is
  kept (§7) is stated.
- Published as a new `privacy` document with notice (§4.3).
- carloku `AGENTS.md`: change a policy page only on or after the
  console's date (§4.3).
- `docs/site`: the console guide gains the panes.

## 9. Slices

Each slice lands as its own merge; the first is something Paul can see.
Every slice with UI or email starts with the house sequence (R3-8): a
UX pass in the console mockup kit at mobile and desktop widths, in
light and dark, then copy review of every string, then build.

1. **DPA acceptance.** `legal_documents` with the guarded fetch and
   stored body, `letterhead`, `/fleet/legal` (documents, letterhead,
   list), the settings pane with the id-and-digest binding,
   `dpa_acceptances`, the record page, the confirmation email,
   `dpaInForce` with its table test (notices treated as absent until
   slice 3). Witness on dev: set a letterhead, publish, accept from a
   test account, see it on `/fleet/legal`, open the record.
2. **The PDF on headed paper** (§3.8). Witness: download it on dev and
   check every page header, footer and the execution page.
3. **Notices.** `notices`, `notice_deliveries`, the hourly pass,
   document notices (the 35-day DPA rule, the console-set date for
   terms and privacy), incident notices with their own sender,
   `dpaInForce` reading deliveries. Witness: publish a second DPA
   version on dev and see the notice arrive and the in-force date
   follow it.
4. **Retention.** `retention_settings`, the panes, the sweep over three
   families with hourly re-admission on backlog, the IAM widening, the
   census card, the mail-events prune. Witness: a dev app set to 1 day
   loses older statistics and logs, including noncurrent versions, on
   the next pass (dry run first).
5. **Deleting.** The inventory test, `identityGate` and its guard and
   interleaving tests, the transaction, self-serve and operator; the
   one `purgeApp` and auto-purge from the trash sweep (own review);
   the operator database-backup action (§6.6); the inactive console
   replica report (§6.4); the measurements in §6.4 and §6.5.
6. **Flagship switch-on (Paul's go).** Letterhead, IAM apply, publish
   the DPA and the changed privacy policy with notice.

## 10. Not in this work

- An approval queue, negotiated DPAs, per-customer terms.
- Recording objections in the console.
- Attaching the PDF to email (the console's mail has no attachments).
- Acceptance of terms at sign-up.
- Lengthening log retention past the operator's limit (#1024 archive
  tier).
- Regional placement of statistics and logs.
- Automatic deletion of deleted apps' database backups (#199, §6.6).
- Holding back the carloku.com website in code (§4.3).
