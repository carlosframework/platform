# Operator dashboard, release 1 (O1.1 to O1.10) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The operator dashboard says what is wrong in the alert's own
words and links to it, never says "Everything is running." when it could
not look, shows background jobs truthfully and briefly, and gains an
Accounts page, an Apps page, account links everywhere and a business row.
Economics stops pricing edge HTTP requests as S3 requests.

**Architecture:** Server-rendered changes in `internal/console`. The alert
engine's "firing now" view (`alertnow.go`) carries the incident, its level
and value, and the console rules too; a new `opattention.go` turns that
into self-explaining callout items. The job registry (`jobs.go`) learns a
"looked and did not run" record. Two new read-only operator pages,
`/fleet/accounts` and `/fleet/apps`, read SQLite only (accounts, apps,
memberships, audit) plus, for margins, the Billing inputs Billing already
reads (SQLite and the console's memory). No new data is collected, nothing
a customer is billed changes, and no operator page grants access to
anything.

**Tech Stack:** Go, `html/template`, SQLite (`modernc`), the operator shell
(`templates/opshell.html`, `ops.css`), the Economics page's inline JS.

**Spec:** `docs/superpowers/plans/2026-12-12-dashboard-ux-roadmap.md`,
table "O1, release 1" (O1.1 to O1.10). Evidence:
`docs/superpowers/reviews/ASTRA-FINDINGS-operator-dashboard-ux.md`
(O §2 to §8). Copy deck (draft):
`docs/superpowers/plans/2026-12-12-operator-dashboard-r1-copy.json`.

## Decisions

**O1.10: decided A (Paul, 2026-12-12). Build Task 6 as written; ignore option B and the deck's `entries_option_b`.** Economics prices the edge's
HTTP request count (`economicspass.go:540`, `row.Requests / 1000` into
`requests_1k`) at the S3 PUT-heavy rate (`scenario.go:145`, $0.005 per
1,000), and shows it as "S3 requests" (`templates/economics.html:177`).
Those are not S3 requests, and the console does not measure S3 requests
per account at all.

- **A (recommended, written into Task 6):** stop pricing it. The Model
  vs. bill row "S3 requests" reads "Not measured" and leaves the model
  total; a new row shows the HTTP request count, unpriced. `PriceAccount`
  and its JS twin drop the `requests_1k` term from cost and from the
  cost-plus model revenue, so per-account costs and Billing margins leave
  out a cost nobody measured, and say so in one note. The knob goes; the
  rate card field stays for saved scenarios.
- **B (alternative):** keep the number and relabel it honestly: the row
  becomes "HTTP requests (estimate)" and the knob "HTTP requests $/1k
  (estimate)", both still priced into costs and margins. Task 6 then
  shrinks to the two labels (deck `entries_option_b`) and the
  `costs.note.s3` note is dropped.

What the choice touches, checked for both: Billing's per-account costs are
`in.CostUSD[a.Account] = a.CostUSD` from the economics pass
(`opBillingAccountInputs`, `opbilling.go:556`), priced by
`economics.PriceAccount` (its only caller is `economicsview.go:565`) and
used by `amounts` / `accountFigures` (`opbilling_money.go:338-471`). They
live in memory only (`billingCosts`, `opbilling_sync.go`), recomputed on
each billing sync. Stored statements (`internal/usage/statement.go`) hold
meter quantities, never prices, and ARR snapshots hold revenue only. So no
stored value carries the old price: after the deploy, margins change on
the next billing sync (within 10 minutes of a Billing visit, else within
the hourly round), and no backfill is needed. Under A, margins rise by
each account's `requests_1k x $0.005`; nothing a customer pays changes.

## Global Constraints

- R1 collects no new data and changes nothing a customer is billed. The
  only schema change is one index on `audit` (Task 8).
- Operator pages are read-only. An account or app appearing on `/fleet`
  pages grants no access: links go to other operator pages or to the
  app's public address, never into `/a/<sqid>`.
- `/fleet/accounts` and `/fleet/apps` make no bucket request (no S3, no
  registry, no claims listing). Tests pin zero S3 requests.
- No string from the deck reaches Go or a template before Task 1 approves
  it. Every deck string quoted below is the **draft**; use the approved
  text wherever the plan quotes one. Strings live in Go constants (one per
  deck entry, its id in a comment, as `opbilling_copy.go` does) and tests
  reference the constant, so a copy edit does not change test code. A
  deck entry whose file is a template is a literal in that template, and
  its test quotes the approved text. Constant names in this plan follow
  the deck id in camel case (`dash.alert.more` is `dashAlertMore`), with
  three short prefixes: `accounts.*` is `acct*` (`acctNoMatch`),
  `jobs.word.*` and `jobs.note.*` sit beside the existing words as
  `jobWord*` and `jobNote*`, and `rail.*` is the rail item's `Label`.
- Phone rows (Paul, 2026-12-13): below 800px every operator list row is
  two columns, `minmax(0, 1fr) auto`. Left: the name and at most one muted
  `<small>` line. Right: one end-aligned value (tabular figures) and at
  most one muted `<small>` line. Every other cell is `rst-m-hide`; head
  cells never wrap; rows are one height. KPI tiles never split 2 + 1:
  below 44rem each stat is one row, label left, figure right. The exact
  shape of each list is in the mockup notes (Task 1b). Tasks 2, 4, 5, 6,
  7, 8 and 10 build to it, and Task 11 screenshots every page at 320 and
  390 to prove it.
- Copy: plain English, no em or en dashes, no tenant or customer names in
  code, tests, fixtures or copy. Tests use the operator world's accounts
  `shop` and `notes`, people `ann@example.com`, `cat@example.com`,
  `ben@example.com`, hosts under `example.com`.
- Tests go through real wiring: `newConsoleFixture`, `seedOperatorWorld`,
  `signInOperator`, `get`, `newEngineFixture`, `newPerfFixture` with
  `recordS3`. Unit tests only for pure helpers.
- Targeted runs only while iterating:
  `go test ./internal/console/ -run 'TestX' -count=1`. Leave `GOCACHE`,
  `GOMODCACHE` and `GOTMPDIR` unset. Full packages run once, in Task 11.
- Code health (`make code-health`): no function past 300 lines, no file
  past 3,000 lines grows. `server.go` (allowance 4023) must not grow:
  Task 7 moves the operator view fields out of `page` first.
- Operator copy records: a task that changes an approved OPS row's text
  removes the id from `operatorPagesCopyBuilt`
  (`approved_operator_pages_copy_test.go:83`) with a comment naming the r1
  deck id that replaced it. The record's row stays (its inventory is
  pinned). Rows retired here: OPS-28 (Task 2), OPS-153 (Task 4), OPS-69
  (Task 5).
- Every new `opSQL*` constant gets an `opQueryPlans` row and an
  `opSQLByName` entry (`opstore_test.go`); no plan may hold `CORRELATED` or
  `USE TEMP B-TREE FOR ORDER BY`.
- Every new route gets: a `routeDecls` entry, a `parity/parity.tsv` row
  (then `make parity-doc`), a line in `testdata/claim-routes.txt`, a
  `claimRead` entry (`claim_invariant_fixtures_test.go`) and a
  `claimPageRead` probe (`claim_invariant_probes_read_test.go`).
- Commit subjects under 80 characters, body after a blank line, ending
  with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.
- Reviews (AGENTS.md): Task 6 touches billing figures, so it gets its own
  Astra review before Task 7 starts. Everything else: one whole-branch
  review before the squash merge on amadan. A review round with no P1
  ends the reviews.

## Review Focus

1. **A restarted console, or a host-claim console.** Before the alert
   engine's first pass the dashboard must not say "Everything is
   running."; on a host-claim console, where the engine never runs, it
   must not say "The alert checks haven't run" forever (Task 3,
   `TestDashboardNeverAllClearBeforeTheFirstAlertPass` and
   `TestDashboardHostClaimHasNoAlertItem`).
2. **A rule this console has no words for** (a newer box's rule kind), or
   an incident with 40 members: the item still renders, with the raw rule
   as its title, three members and "and 37 more" (Task 2,
   `TestAlertAttentionItems` cases "unknown rule" and "many members").
3. **A link to a deleted account.** Activity rows of a deleted account
   link to `/fleet/accounts?q=<sqid>`, which must say the account was
   deleted and link back to its activity, not show "No accounts match."
   (Task 7, `TestOpAccountsDeletedAccountSearch`).
4. **Margins the console cannot stand behind** (billing sync stale, the
   month not covered, economics incomplete): the Accounts page's lowest
   margin sort falls back to newest and says why; the dashboard's list
   shows the refusal reason instead of numbers (Task 7,
   `TestOpAccountsMarginSortFallsBack`; Task 10,
   `TestDashboardBusinessRowRefusesStaleMargins`).
5. **A job that failed and is then switched off** must stay Failed, not
   turn into a calm Waiting that hides the failure (Task 4,
   `TestJobFailedThenWaitingStaysFailed`).

## Choices where the roadmap is silent

- **Console rules on the dashboard (O1.3):** `box_silent` and
  `service_down` stay out of the alert items, since the callout already
  names silent boxes and down services from the fleet summary. All other
  console rules come in, `demo_sandbox` included (it says a demo sandbox
  is broken, which an operator should see).
- **Live URL (O1.7, O1.8):** the app's permanent address
  `https://<app>.<sqid>.<apps domain>` (`apexHost`, `apex.go:31`), built
  from config. Name-based hosts need the claims listing (a bucket read),
  so they are left out.
- **App state on `/fleet/apps`:** lifecycle only, from the apps row and
  the audit: Restoring, Demo, Linked, Temporary, Deployed, Not deployed
  yet. Whether it is serving or asleep needs registry or bucket reads, so
  it is left out, and the column says what it is.
- **Account row link:** `/fleet/accounts?q=<sqid>#account-<sqid>`: the
  search narrows to the one row wherever it would page, and the anchor
  marks it.
- **Rail order:** Dashboard, Accounts, Apps, Billing, People and accounts,
  Activity, then as today. The People page keeps its accounts tab for now.
- **Business row (O1.9):** the existing Paying accounts tile moves from
  the stats band into the Business section, beside MRR, Payment failing
  and Cancels at renewal. The lowest-margin list is paying accounts only
  (a free account's margin is always its cost) for the last complete
  month, as Billing's accounts page shows it.

## File Structure

- Create `internal/console/opattention.go`: alert items for the callout
  (`attentionAlert`, `alertAttentionItems`) and the unchecked items.
- Create `internal/console/opaccounts.go`, `opapps.go`: the two pages'
  handlers, views, query parsing and copy constants.
- Create `internal/console/opdirectory.go`: the directory reads
  (`OperatorAccountDirectory`, `OperatorAppDirectory`) and their row
  types. SQL constants go in `opstore.go` (the plan test scans it).
- Create `internal/console/opdashboard_business.go`: the Business row.
- Create `internal/console/templates/ops_accounts.html`, `ops_apps.html`.
- Modify: `alertnow.go`, `alertengine_pass.go`, `opdashboard.go`,
  `jobs.go`, `lifetimes_cutover.go`, `lifetimes_recovery.go`,
  `lifetimes_migrate.go`, `egressfleet.go`, `opshell.go`, `server.go`
  (fields move out), `routedecls.go`, `opbilling_overview.go`,
  `opbilling.go`, `opactivity_group.go`, `oppeople.go`,
  `internal/economics/compute.go`, templates `ops_dashboard.html`,
  `opparts.html`, `ops_people.html`, `ops_person.html`,
  `ops_activity.html`, `economics_accounts.html`, `economics.html`,
  `ops_billing_accounts.html`.
- Create (repo root) `approved_operator_dashboard_r1_copy_test.go`.

---

### Task 1: UX pass, then copy review of the deck

No code. AGENTS.md: every UI change gets a UX pass before its copy
review, and operator pages are excluded from the console styleguide, so
the pass uses the real operator shell.

**Files:**
- Modify: `docs/superpowers/plans/2026-12-12-operator-dashboard-r1-copy.json`
- Scratch (never committed): `$TMPDIR/operator-dashboard-r1/`,
  `~/amadan.net/carlos/copy-operator-dashboard-r1/copy-review/`

- [ ] **Step 1: Mock the changed screens in the operator shell**

  Copy today's screenshots as the base: run
  `CONSOLE_OPS_SHOTS_DIR=$TMPDIR/operator-dashboard-r1/before go test ./internal/console/ -run 'TestOperatorScreenshots' -count=1`
  (chromium; 1280, 1024 and 390 px, light and dark). Then edit copies of
  the rendered HTML in `$TMPDIR/operator-dashboard-r1/` with the deck's
  draft text to show: (a) the callout with a firing disk alert (title,
  "started 5m ago", Affected box-1, What to do, See the incident), a
  restore-test alert with its Reason line and Backups link, and a third
  item "The alert checks haven't run since the console started."; (b) the
  callout heading "Nothing wrong found, but 1 check couldn't run";
  (c) the jobs line "1 Failed · 2 Waiting · 24 OK" with All jobs, and the
  Boxes jobs table with Waiting, Idle and the Last checked column;
  (d) the Boxes section headed Memory used with a Critical pill;
  (e) the Business section (MRR, Paying accounts, Payment failing,
  Cancels at renewal, Lowest margin list); (f) `/fleet/accounts` with
  search, Show, Sort and ten rows, one marked by its anchor;
  (g) `/fleet/apps` filtered to one account; (h) Economics Model vs. bill
  with "Not measured" and the HTTP row. Screenshot each at 390 px and
  1280 px, light and dark. Fix what wraps badly at 390 px (the Accounts
  table and the alert item's Affected list are the likely ones: the
  Accounts table keeps Account, Apps and Last deploy at 390 px and hides
  Owner, Plan and Joined, as Billing's accounts table does). Write any
  layout change into the task that builds that screen before building.

- [ ] **Step 2: Run the copy review**

  Invoke the `copy-review` skill. Build its `strings.json` from the
  deck's `entries` (and `entries_option_b`, marked as only used under
  O1.10 option B) in
  `~/amadan.net/carlos/copy-operator-dashboard-r1/copy-review/`, not the
  repo's tracked `copy-review/strings.json`. Use the Step 1 screenshots
  as previews. Ask Paul for the O1.10 decision in the same review.
  `copy-review submit` cannot reach the review app from inside the
  sandbox: say so, then run it unsandboxed. Give him the review URL as a
  Markdown link with the full URL as text and target.

- [x] **Step 3: Record Paul's text verbatim**

  Each `text` becomes Paul's text exactly. Fill `approved_by` (`"Paul"`),
  `approved_on` (the date) and `source` (`"copy review <id> (generation
  N)"`). Write the O1.10 choice into `source` as well. Under option A,
  delete `entries_option_b`; under B, move its two entries into
  `entries` and delete `econ.model.s3requests.value`,
  `econ.model.http.label`, `econ.model.http.value` and `costs.note.s3`.
  Delete `note` and every `comment` key only after the build tasks no
  longer need them (Task 11). If an approved text drops or reorders a
  `%s` or `%d`, note it under the task that fills it. Delete both scratch
  directories.

- [ ] **Step 4: Commit**

  ```bash
  git add docs/superpowers/plans/2026-12-12-operator-dashboard-r1-copy.json
  git commit -m "docs: approved copy for operator dashboard release 1"
  ```

### Task 1b: One header row (Fiesta 2.1.0 operator shell)

Paul, on his phone, 2026-12-13: the operator shell shows two header rows
(a bar with a "Menu" button, then a "Back" strip). Fiesta's One Header
Row Rule (Fiesta DESIGN.md, Navigation) is the fix: below 800px one 56px
row, back chevron at the start, title centred, the operator's avatar at
the end opening the account card. No Menu button, no back strip.

The approved mockups and their port notes are in the plan's SDD
workspace: `.superpowers/sdd/2026-12-12-operator-dashboard-r1/mockups/`
(`mockup-notes.md` sections "The shell" and "Phone rule for every list",
`ops-mockup.css`, the nine `.html` files, and `fiesta/`, the 2.1.0
release files they link).

**Files:**
- Create: `internal/console/static/fiesta/` (Fiesta 2.1.0 release files
  the shell needs, copied unmodified from tag v2.1.0 `releases/2.1.0`,
  with `VERSION` and `LICENSE` written as `static/rastrillo/` does)
- Modify: `internal/console/templates/opshell.html`,
  `internal/console/static/ops.css` (the `ops-mockup.css` rules the
  shell and list grids need), `internal/console/assets.go` (comment),
  the operator templates whose markup 2.1.0 no longer styles
- Test: `internal/console/opshell_test.go`, `assets_test.go`

**Interfaces:**
- Produces: the shell markup in mockup-notes "The shell", with the up
  link's `href` taken from `.Op.Up` (today's back-strip target) and the
  centred title the page name. Later tasks' list markup follows
  "Phone rule for every list".
- `static/rastrillo/` stays as long as anything outside `/fleet` links
  it; the operator shell stops linking it.

- [ ] **Step 1: Write the failing test.** `TestOpShellOneHeaderRow`: a
  signed-in operator GET of `/fleet` and of one deep page (`/fleet/boxes`)
  has exactly one `[rst-shell-bar]`, an `a[rst-shell-up]` with
  `aria-label="Back"` and the page's up `href`, a
  `details[rst-shell-account]`, and none of `rst-shell-menu`,
  `rst-shell-back`, or the text `Menu`.
- [ ] **Step 2: Run it; it fails.**
- [ ] **Step 3: Vendor Fiesta 2.1.0 and port the shell.** Replace the
  three Rastrillo links in `opshell.html` with the Fiesta files the
  mockups link. Fiesta 2.0 dropped the class spelling: port every
  `class="rst-..."` in operator templates (`rst-cell-mut`, `rst-nm`,
  `rst-sr-only`, `rst-spin`, `rst-grow`, `rst-btn`) to whatever 2.1.0
  styles, checked against its `css/`.
- [ ] **Step 4: Screenshot every `/fleet` page** at 390 and 1280 before
  and after (the existing operator screenshot helper, or
  `~/.claude/skills/copy-review/screenshot.sh` against a local console
  bound to 127.0.0.1). Nothing may lose styling; the header is one row
  at 390. Keep the PNGs in the SDD workspace and list them in the report.
- [ ] **Step 5: Run** `go test ./internal/console/ -run
  'TestOpShell|TestAsset|TestIcon|TestOperator' -count=1`, then
  `make console-mockup-kit` if the kit includes the operator shell.
- [ ] **Step 6: Commit** `console: operator shell on Fiesta 2.1.0, one
  header row`.

### Task 2: Alert items explain themselves (O1.1, O1.3)

Today a firing alert reads "Alert disk is firing on box-1." and links to
Metrics (`opdashboard.go:121-125`); console rules never reach the view
(`alertengine_pass.go:655`). After this task each open incident is one
item: the rule's own title, when it started, up to three affected
members, the rule's what-to-do text, and a link to the incident.

**Files:**
- Create: `internal/console/opattention.go`
- Modify: `internal/console/alertnow.go` (FiringAlert, storage)
- Modify: `internal/console/alertengine_pass.go:646-673` (feedAlertsNow)
- Modify: `internal/console/opdashboard.go:54-75,94-156,406-495`
- Modify: `internal/console/templates/ops_dashboard.html:9-21`
- Modify: `approved_operator_pages_copy_test.go` (retire OPS-28)
- Test: `internal/console/alertnow_test.go`, `alertengine_pass_test.go`,
  `copyhealth_pass_test.go:976-985`, `opdashboard_test.go`

**Interfaces:**
- Produces:
  ```go
  // alertnow.go. Box is the incident's member: a box for box rules and
  // box-scoped console rules, a hostname for cert_expiring, a copy key for
  // copy_unhealthy.
  type FiringAlert struct {
  	Box, Rule  string
  	Since      time.Time
  	IncidentID int64
  	Level      string
  	Value      float64
  	HasValue   bool
  }
  // opattention.go
  type attentionRef struct{ Label, Href string } // Href "" renders plain text
  type attentionAlert struct {
  	IncidentID   int64
  	Title        string // alertRuleTitle(rule)
  	Since        string // dash.alert.since, filled
  	Affected     []attentionRef // at most 3
  	More         string // dash.alert.more, filled; "" when none
  	Reason       string // dash.alert.reason, filled; verify_unverified only
  	WhatToDo     string // alertRuleCopy(rule, "what_to_do")
  	IncidentHref string // /fleet/alerts/history?incident=%d#incident-%d
  	BackupsHref  string // "/fleet/backups" for verify_failed, verify_unverified, verify_coverage
  }
  func (s *Server) alertAttentionItems(ctx context.Context, alerts []FiringAlert, now time.Time) []attentionItem
  ```
  `attentionItem` gains `Alert *attentionAlert`; `attentionInput.Alerts
  []FiringAlert` becomes `AlertItems []attentionItem` (built by the
  handler, appended where the alert loop is today).

- [ ] **Step 1: Write the failing tests**

  - `TestAlertsNowCarriesIncidentAndConsoleRules` (alertengine_pass_test.go,
    `newEngineFixture`): publish `boxAlert("box-1", "disk", {Firing: true,
    Value: 0.95, FiredAt: t})`, heartbeat box-2 an hour old (box_silent),
    and a certificate reading expiring in 3 days for `www.example.com`
    (`certReadings`); `ef.passAt(t, 0)`. Assert `alertsNow.Firing()`
    holds disk on box-1 with `IncidentID` and `Level` equal to the open
    incident's (read with `ef.st.RecentAlertIncidents(alertScopeFleet, 10)`),
    `HasValue` true and `Value` 0.95; holds `cert_expiring` with
    `Box == "www.example.com"`; and holds nothing for `box_silent`.
  - Update `TestEnginePassFeedsAlertsNow`'s comment and assertion: the
    box_silent heartbeat still yields nothing (it is excluded by name, no
    longer as "a console rule").
  - Update `copyhealth_pass_test.go:976` case to "dashboard includes copy
    incidents": want two entries, the copy one with
    `Rule == passCopyRule` and `Box == passMember("shop")`.
  - Update `TestAlertNowSetReplaces` to keyed literals (the struct grew).
  - `TestAlertAttentionItems` (opdashboard_test.go, table over
    `fx.srv.alertAttentionItems`, fixture `seedOperatorWorld`):
    | case | input | want |
    |---|---|---|
    | box rule | disk, box-1, incident 7 | Title `alertRuleTitle("disk")`; Affected `[{box-1 /fleet/boxes#box-box-1}]`; IncidentHref `/fleet/alerts/history?incident=7#incident-7`; WhatToDo `alertRuleCopy("disk","what_to_do")`; BackupsHref "" |
    | one incident, 5 boxes | disk on box-1..box-5, incident 7 | one item; 3 Affected; More `fmt.Sprintf(dashAlertMore, 2)` |
    | many members | 40 members | More says 37 |
    | two incidents | disk (7) and mem (8) | two items, sorted by incident ID |
    | unknown rule | `quantum_flux` on box-1 | Title `"quantum_flux"`; WhatToDo ""; item still renders |
    | restore test | `verify_unverified@shop.<shop sqid>.<apps domain>`, Value = the reason code for "moving" | Reason `fmt.Sprintf(dashAlertReason, label)` with `label, _ := alerting.VerifyReasonLabel(v)`; Affected holds `account shop` (Href "" until Task 9) and `app shop`; BackupsHref `/fleet/backups` |
    | copy rule | `copy_unhealthy@box-1`, member `passMember`-style key | Affected label from `copyMemberLabels` |
    | cert rule | `cert_expiring`, member `www.example.com` | Affected `[{www.example.com ""}]` |
  - `TestDashboardAlertItemExplainsItself` (engine fixture plus operator
    sign-in, real `/fleet` GET): after a pass with disk firing on box-1,
    `dashItems` has one item containing the disk rule's title, "box-1",
    its what-to-do text and a link whose href is the incident URL; the
    body no longer contains "is firing on".
  - `TestDashboardConsoleRuleReachesCallout`: a cert reading expiring in
    3 days on box-1; after a pass `/fleet`'s callout contains
    `alertRuleTitle("cert_expiring")`.
  - Update `TestAttentionItemsEachCondition` ("a firing alert" case: input
    `AlertItems: []attentionItem{{Alert: &attentionAlert{Title: "x"}}}`,
    one item) and `TestDashboardNeedsAttentionFromRealRows`.

- [ ] **Step 2: Run them to see them fail**

  Run: `go test ./internal/console/ -run 'TestAlertsNowCarriesIncidentAndConsoleRules|TestAlertAttentionItems|TestDashboardAlertItemExplainsItself|TestDashboardConsoleRuleReachesCallout|TestEnginePassFeedsAlertsNow|TestCopyUnhealthyByKind|TestAlertNowSetReplaces|TestAttentionItemsEachCondition|TestDashboardNeedsAttentionFromRealRows' -count=1`
  Expected: compile failure (no `alertAttentionItems`, unknown fields).

- [ ] **Step 3: Carry incidents and console rules in the view**

  `alertNow` stores the firing slice itself (sorted by box then rule,
  then incident ID) instead of the box-to-rule map; `Firing` returns a
  copy. `feedAlertsNow` skips only non-fleet scopes and the kinds
  `box_silent` and `service_down` (`alertDashboardSkip` map beside
  `alertConsoleRules`), and fills `IncidentID: in.ID`, `Level: in.Level`,
  and `Value, HasValue` from `sig.value(alertKey{in.Scope, in.Rule, member})`.
  The `since` bookkeeping is unchanged.

- [ ] **Step 4: Build the items**

  `alertAttentionItems` in `opattention.go`: group by `IncidentID`, keep
  first-seen order sorted by ID. For each group: `Title =
  alertRuleTitle(rule)`; `Since = fmt.Sprintf(dashAlertSince,
  humanAge(now.Sub(earliest Since))+" ago")`; members labelled by kind:
  copy_unhealthy via `copyMemberLabels(rule, members)`; members that are
  boxes (box rules, `alert_delivery_broken`, `mailer_unarmed`,
  `demo_sandbox`) link to `/fleet/boxes#box-<label>`; anything else is
  plain. For `verify_*` rules the subject host (the part after `@`)
  names the account and app: strip the apps domain, take the last label
  as the sqid, `OperatorAccountBySqid` gives the name; the first label is
  the app. A lookup that fails or finds nothing adds no account ref, and
  the item stays. `Reason` only for `verify_unverified` with a known
  label. The tone rule is unchanged (alert items count as warning).

  Template: an item with `.Alert` renders as
  `<li><strong>{{.Alert.Title}}</strong> <span co-note>{{.Alert.Since}}</span>`
  then `alertCopy["label.members"]` with the refs, `More`, `Reason`,
  `WhatToDo` as its own line, then `alertCopy["link.incident"]` linking
  `IncidentHref` and, when set, `fbCopy.Rail` linking `BackupsHref`.
  Expose the two reused words as `dashView` methods (templates cannot
  index Go maps by constant).

- [ ] **Step 5: Retire OPS-28**

  Remove "OPS-28" from `operatorPagesCopyBuilt` with the comment
  `// OPS-28 replaced by the r1 deck's dash.alert.* (2026-12-12 plan, Task 2).`

- [ ] **Step 6: Run the tests**

  Same command as Step 2, plus
  `go test . -run 'TestOperatorPagesCopy' -count=1`. Expected: PASS.

- [ ] **Step 7: Commit**

  ```bash
  git add internal/console/opattention.go internal/console/alertnow.go internal/console/alertengine_pass.go internal/console/opdashboard.go internal/console/templates/ops_dashboard.html internal/console/*_test.go approved_operator_pages_copy_test.go
  git commit -m "console: dashboard alert items use the rule's words and link"
  ```

### Task 3: The callout names what it could not check (O1.2)

Today "Everything is running." shows when the alert view is not known yet
(`opdashboard.go:121`) and when the storage queue read failed (only
logged, `opdashboard.go:483-485`).

**Files:**
- Modify: `internal/console/opattention.go`, `opdashboard.go:54-75,94-156,377-386,480-491`
- Test: `internal/console/opdashboard_test.go`

**Interfaces:**
- Consumes: `attentionItem` from Task 2.
- Produces: `attentionItem.Unchecked bool`; `attentionInput` gains
  `AlertsOff bool` (true on a host-claim console, `s.cfg.HostClaim`) and
  `StoreErr error`; `dashView.Title()` and `Icon()` handle the
  only-unchecked case.

- [ ] **Step 1: Write the failing tests**

  - Add rows to `TestAttentionItemsEachCondition`:
    | case | input | items | tone | title |
    |---|---|---|---|---|
    | alerts not known yet | `AlertsKnown: false` | `[dashUncheckedAlerts]` | warning | `dashUncheckedOne` |
    | alerts not known, host claim | `AlertsOff: true` | none | positive | `dashAllClear` |
    | storage queue unread | `StoreErr: errors.New("x")` | `[dashUncheckedStore]` | warning | `dashUncheckedOne` |
    | summary unread plus alerts unknown | `FleetErr` set, `AlertsKnown: false` | 2, both Unchecked | warning | `fmt.Sprintf(dashUncheckedMany, 2)` |
    | unchecked plus a real problem | alerts unknown and a failed job | 2 | warning | `fmt.Sprintf(dashThings, 2)` |
    The existing "alerts not known yet" row (wanting all clear) is the one
    this replaces. The fleet-summary and box-report items keep their text
    and gain `Unchecked: true`.
  - `TestDashboardNeverAllClearBeforeTheFirstAlertPass`: fresh fixture,
    operator signed in, no engine pass. `/fleet`'s callout does not
    contain `dashAllClear` and does contain `dashUncheckedAlerts`. Then
    run one engine pass (`fx.srv.alertEnginePass(ctx)` with a clean
    fleet) and the callout is `dashAllClear`.
  - `TestDashboardHostClaimHasNoAlertItem`: fixture with
    `cfg.HostClaim = true`, no pass: callout is `dashAllClear`.
  - `TestDashboardStorageQueueUnreadIsNamed`: `newPerfFixture`,
    `seedOperatorWorld`, one engine pass, then
    `recordS3(lat, func(q s3Req) bool { return q.Prefix == "store/entitlements/" || strings.HasPrefix(q.Key, "store/entitlements/") })`;
    `/fleet` lists `dashUncheckedStore` and not `dashAllClear`.
  - Update `TestDashboardAllClear` and `TestDashboardIgnoresAlertHistory`
    to run one engine pass before reading `/fleet` (they asserted all
    clear with the view unknown).

- [ ] **Step 2: Run them to see them fail**

  Run: `go test ./internal/console/ -run 'TestAttentionItemsEachCondition|TestDashboardNeverAllClearBeforeTheFirstAlertPass|TestDashboardHostClaimHasNoAlertItem|TestDashboardStorageQueueUnreadIsNamed|TestDashboardAllClear|TestDashboardIgnoresAlertHistory' -count=1`
  Expected: FAIL (all clear shown; constants undefined).

- [ ] **Step 3: Implement**

  In `attentionItems`: when `!in.AlertsKnown && !in.AlertsOff`, add
  `{Lead: dashUncheckedAlerts, Unchecked: true, Href: "/fleet/alerts",
  Link: opRailLabel("alerts")}`; when `in.StoreErr != nil`, add
  `{Lead: dashUncheckedStore, Unchecked: true, Href: "/fleet/store",
  Link: opRailLabel("store")}`. `Title()`: all items Unchecked gives
  `dashUncheckedOne` / `dashUncheckedMany`; otherwise as today, counting
  every item. Tone stays warning for unchecked items. The handler passes
  `AlertsOff: s.cfg.HostClaim` and `StoreErr: pendingErr`.

- [ ] **Step 4: Run the tests**

  Same command as Step 2. Expected: PASS.

- [ ] **Step 5: Commit**

  ```bash
  git add internal/console/opattention.go internal/console/opdashboard.go internal/console/opdashboard_test.go
  git commit -m "console: dashboard callout names the checks it could not run"
  ```

### Task 4: Job states Waiting and Idle, with Last checked (O1.4)

Lifetime recovery and incarnation migration show "Not run yet" forever
while lifetimes are off; the egress report shows the same when nothing is
allowed (`lifetimes_cutover.go:432-445`, `egressfleet.go:399-457`). The
registry records only runs (`jobs.go:52-71`).

**Files:**
- Modify: `internal/console/jobs.go:30-71,109-160,297-400`
- Modify: `internal/console/lifetimes_cutover.go:429-446`, `lifetimes_recovery.go:40-48`, `lifetimes_migrate.go:451-466`
- Modify: `internal/console/egressfleet.go:399-457`
- Modify: `internal/console/templates/opparts.html:97-103`
- Modify: `approved_operator_pages_copy_test.go` (retire OPS-153)
- Test: `internal/console/jobs_test.go`, `lifetimes_create_test.go`, `egressfleet_test.go`

**Interfaces:**
- Produces:
  ```go
  type JobSkip int
  const (
  	JobSkipNone JobSkip = iota
  	JobSkipWaiting // a switch the job needs is off
  	JobSkipIdle    // it looked and had nothing to do
  )
  // JobStatus gains:
  //   LastChecked time.Time // last Run start or Skipped call
  //   Skip        JobSkip   // cleared by Run
  //   SkipNote    string
  func (j *jobRegistry) Skipped(name string, why JobSkip, note string)
  func (s *Server) lifetimesIterationWhy(ctx context.Context, name string, mutating, onlyOn bool, run func(context.Context)) (ran, off bool)
  func (s *Server) egressReportDue(now time.Time) (due, idle bool)
  // opJobRow gains LastChecked time.Time
  ```
  `lifetimesIteration` stays, as `ran, _ := s.lifetimesIterationWhy(...)`;
  `off` is true only when admitted and the mode is not on. Admission
  refused (draining, starting) records nothing.

- [ ] **Step 1: Write the failing tests**

  - `TestJobRegistrySkipped` (jobs_test.go, `newJobRegistry` with a fixed
    clock): `Skipped("A", JobSkipWaiting, "n")` makes A configured, with
    `Skip == JobSkipWaiting`, `SkipNote == "n"`, `LastChecked == now`,
    `LastRan` zero, `State == JobNotRun`; `opJobRows` gives status label
    `jobWordWaiting`, tone `neutral`, Note "n". A later `Run` that
    succeeds clears Skip and sets `LastChecked` and `LastRan`; status
    `jobWordOK`. `Skipped("B", JobSkipIdle, "m")` after an OK run shows
    `jobWordIdle` with `LastRan` kept.
  - `TestJobFailedThenWaitingStaysFailed`: a run that fails, then
    `Skipped(..., JobSkipWaiting, ...)`: status `jobWordFailed`, Note the
    error, `LastChecked` the skip time.
  - `TestLifetimeRecoveryWaitingIsRecorded` (lifetimes_create_test.go,
    `newLifetimesFx`, no cutover marker): `lifetimeRecoveryIteration`
    returns false; `jobStatusOf(s, "StartLifetimeRecoveryPass")` has
    `Skip == JobSkipWaiting`, `SkipNote == jobNoteLifetimesOff`. The
    operator's `/fleet/boxes` jobs table row for `jobLabels[...]` shows
    `jobWordWaiting`. Same for `incarnationMigrationPass` with
    `cfg.LifetimesMigrate = true`.
  - `TestEgressReportIdleIsRecorded` (egressfleet_test.go, its report
    fixture with no allows): `egressReportDue(now)` returns `(false,
    true)`; one worker step records `Skip == JobSkipIdle`,
    `SkipNote == jobNoteEgressIdle`. With one live allow it returns
    `(true, false)` and the pass runs. Update the existing call at
    `egressfleet_test.go:527` to the two results.
  - Extend `TestEveryWorkerReportsItsRuns` so `.jobs.Skipped("<name>", ...)`
    names are held to the same set as `.jobs.Run` names.
  - Update the op_jobs header assertion (`jobs_test.go:382`) and
    `server_test.go:1869` for the new column (the approved
    `jobs.col.checked` text) after `Last ran`.

- [ ] **Step 2: Run them to see them fail**

  Run: `go test ./internal/console/ -run 'TestJobRegistrySkipped|TestJobFailedThenWaitingStaysFailed|TestLifetimeRecoveryWaitingIsRecorded|TestEgressReportIdleIsRecorded|TestEveryWorkerReportsItsRuns|TestJobRegistryRecordsRuns|TestEgressReport' -count=1`
  Expected: compile failure.

- [ ] **Step 3: Implement the registry**

  `Skipped` sets `configured = true`, `LastChecked = j.now()`, `Skip`,
  `SkipNote`; it never touches `State`, `Err`, `LastRan`. `Run` sets
  `LastChecked` at start and clears `Skip`/`SkipNote` at finish. A nil
  registry ignores `Skipped`. `opJobRows` status priority: `JobFailed`
  (Failed, its Err), then `Skip` Waiting / Idle (neutral, SkipNote), then
  `JobOK` (OK, Note), then Not run yet. New constants `jobWordWaiting`,
  `jobWordIdle`, `jobNoteLifetimesOff`, `jobNoteEgressIdle`, and
  `jobLabels["StartEgressReport"] = jobsLabelEgress`.

- [ ] **Step 4: Wire the three callers**

  `lifetimeRecoveryIteration` and `incarnationMigrationPass` call
  `lifetimesIterationWhy`; on `off`, `s.jobs.Skipped(<their job name>,
  JobSkipWaiting, jobNoteLifetimesOff)`. `incarnationMigrationPass` with
  `!cfg.LifetimesMigrate` stays undeclared (its worker never starts).
  `egressReportDue` returns `idle = true` exactly where it returns false
  today after reading the allows (schedule due, no allow, no unopened
  row, no findings, no error); `StartEgressReport` calls
  `s.jobs.Skipped("StartEgressReport", JobSkipIdle, jobNoteEgressIdle)`
  on idle.

- [ ] **Step 5: Template and copy record**

  `op_jobs` gains a header `<span>` with the approved `jobs.col.checked`
  text after Last ran (the other headers are literals there too), and its
  cell renders `LastChecked` as Last ran's does. Remove "OPS-153" from
  `operatorPagesCopyBuilt` with a comment naming `jobs.label.egress`.

- [ ] **Step 6: Run the tests**

  Same command as Step 2, plus `go test . -run 'TestOperatorPagesCopy' -count=1`.
  Expected: PASS.

- [ ] **Step 7: Commit**

  ```bash
  git add internal/console/jobs.go internal/console/lifetimes_cutover.go internal/console/lifetimes_recovery.go internal/console/lifetimes_migrate.go internal/console/egressfleet.go internal/console/templates/opparts.html internal/console/*_test.go approved_operator_pages_copy_test.go
  git commit -m "console: jobs show Waiting and Idle, with a Last checked time"
  ```

### Task 5: Dashboard job summary, Memory used, Critical (O1.5, O1.6)

**Files:**
- Modify: `internal/console/opdashboard.go:268-278,358-367,489`
- Modify: `internal/console/templates/ops_dashboard.html:66-67,78`
- Modify: `approved_operator_pages_copy_test.go` (retire OPS-69)
- Test: `internal/console/opdashboard_test.go:791`, `jobs_test.go:708`

**Interfaces:**
- Consumes: `opJobRow` statuses from Task 4.
- Produces: `dashView.Jobs` becomes `JobsLine string` (parts joined with
  `" · "`), `JobsTone string` (negative when any Failed, else neutral).
  `func dashJobsLine(rows []opJobRow) (line, tone string)`.

- [ ] **Step 1: Write the failing tests**

  - `TestDashJobsLine` (pure): rows Failed, Waiting, Waiting, OK x24 give
    `"1 Failed · 2 Waiting · 24 OK"` (each part `fmt.Sprintf(dashJobsPart,
    n, word)`, order Failed, Waiting, Idle, OK, Not run yet, zero counts
    left out) and tone `negative`; all OK gives `"24 OK"`, `neutral`; no
    rows gives `""`.
  - Update `TestSwallowedAlertFailureShowsAsFailed` (`jobs_test.go:708`):
    `/fleet` shows the jobs line containing `1 ` + `jobWordFailed` and a
    link `href="/fleet/boxes#jobs"` with text `dashJobsLink`; the full
    table is on `/fleet/boxes` only (the dashboard no longer has
    `id="jobs"`).
  - Update `TestDashboardBoxesKeepTheMockupColumns` (`opdashboard_test.go:791`):
    the Boxes header holds the approved `dash.boxes.col.memory` text,
    not `Load`.
  - `TestDashLoadPillCritical`: a box at critical memory gives pill
    `{dashWordCritical, "negative"}`; busy stays `{dashWordBusy, "warning"}`
    (read the thresholds from `dashLoadPill`).

- [ ] **Step 2: Run them to see them fail**

  Run: `go test ./internal/console/ -run 'TestDashJobsLine|TestSwallowedAlertFailureShowsAsFailed|TestDashboardBoxesKeepTheMockupColumns|TestDashLoadPillCritical' -count=1`
  Expected: FAIL.

- [ ] **Step 3: Implement**

  `dashJobsLine` counts by status label. The template's
  `{{template "op_jobs" .Dash.Jobs}}` becomes a box head "Background jobs"
  (OPS-32, reused) with an `rst-btn` link `dashJobsLink` to
  `/fleet/boxes#jobs` and one `<p>` with the line, toned through
  `op_status` when negative. `dashLoadPill` critical returns
  `dashWordCritical`. The Boxes header `<span>Load</span>` becomes the
  approved Memory used word. Remove "OPS-69" from
  `operatorPagesCopyBuilt` with a comment naming `dash.boxes.col.memory`.

- [ ] **Step 4: Run the tests**

  Same command plus `go test . -run 'TestOperatorPagesCopy' -count=1`.
  Expected: PASS.

- [ ] **Step 5: Commit**

  ```bash
  git add internal/console/opdashboard.go internal/console/templates/ops_dashboard.html internal/console/*_test.go approved_operator_pages_copy_test.go
  git commit -m "console: dashboard shows one jobs line and names memory, critical"
  ```

### Task 6: Economics stops pricing HTTP requests as S3 requests (O1.10, option A)

Written for option A. Under option B this task is only Step 5's two
labels plus their test. Touches billing figures: Astra review after this
task, before Task 7.

**Files:**
- Modify: `internal/economics/compute.go:93-128`
- Modify: `internal/console/templates/economics.html:160-178,386-398,455-460,670-702,826-832`
- Modify: `internal/console/templates/ops_billing_accounts.html` (the note)
- Test: `internal/economics/compute_test.go`, `internal/console/economicspage_test.go`, `internal/console/opbilling_test.go`

**Interfaces:**
- Produces: `PriceAccount` signature unchanged; `requests_1k` no longer in
  cost or cost-plus revenue. `RateCard.RequestsPer1kUSD` stays (JSON
  `requests_per_1k_usd`) so saved scenarios still decode. Constant
  `costsNoteS3` (deck `costs.note.s3`) in a new
  `internal/console/opcosts_copy.go`; Tasks 7 and 10 show it too.

- [ ] **Step 1: Write the failing tests**

  - `TestPriceAccountIgnoresRequests` (compute_test.go): with
    `DefaultScenario()`, base meters `{egress_gb: 40, mem_gb_hours: 800,
    app_months: 3}` and the same plus `requests_1k: 900`,
    `PriceAccount(sc, "a", ..., 12.5)` returns equal values, in both
    `sc.Mode = "cost-plus"` and `"rate-sheet"`.
  - `TestEconomicsModelS3RequestsNotMeasured` (economicspage_test.go,
    `seedEconomicsGolden`, operator GET `/fleet/economics`): the cell
    `id="model-s3-requests"` holds the approved
    `econ.model.s3requests.value` text; a new cell `id="model-http"` in
    the row labelled with `econ.model.http.label` holds
    `econ.model.http.value` with `printf "%.1f"` of the golden world's
    `requests_1k` sum (template literals: the test quotes them); the page has no
    `knob-requests-per-1k-usd`; the model total equals the sum of the
    other rows (recompute from the golden values).
  - Add to `TestEconomicsJSTwinsShape`'s must-not list:
    `"requests_per_1k_usd"` and `"s3requests"` (neither may appear in the
    page's JS).
  - `TestBillingAccountsSayStorageRequestsUnmeasured` (opbilling_test.go,
    `overviewFixture`): `/fleet/billing/accounts` contains `costsNoteS3`.

- [ ] **Step 2: Run them to see them fail**

  Run: `go test ./internal/economics/ -run 'TestPriceAccount' -count=1 && go test ./internal/console/ -run 'TestEconomicsModelS3RequestsNotMeasured|TestEconomicsJSTwinsShape|TestEconomicsPageContent|TestBillingAccountsSayStorageRequestsUnmeasured|TestBackhaulMetersNeverPriceAnAccount' -count=1`
  Expected: FAIL.

- [ ] **Step 3: Implement**

  Drop the `MeterRequests1k * RequestsPer1kUSD` term from `cost` and from
  the cost-plus `billableCost` in `PriceAccount`, and the same two lines
  from the JS `priceAccount` (keep the twin comment true). In the Model
  vs. bill table drop `$s3requests` from `$modelTotal`, render the S3
  requests cell as the approved text, and add the HTTP row after it. In
  the live JS drop `s3requests` from `modelTotal`, its `setText`, the
  knob and its `readScenarioFromDOM` line (the scenario is cloned from
  base, so the field keeps its saved value). Add the costs note under
  Billing accounts' month note.

- [ ] **Step 4: Run the tests**

  Same command as Step 2, plus `go test ./internal/console/ -run 'TestEconomics|TestBilling' -count=1`.
  Expected: PASS.

- [ ] **Step 5: Commit, then review**

  ```bash
  git add internal/economics/compute.go internal/economics/compute_test.go internal/console/templates/economics.html internal/console/templates/ops_billing_accounts.html internal/console/opcosts_copy.go internal/console/*_test.go
  git commit -m "economics: stop pricing edge HTTP requests as S3 requests"
  ```
  Then the Astra review of this commit (billing figures). Fix P1s before
  Task 7.

### Task 7: `/fleet/accounts` (O1.7, part 1)

**Files:**
- Modify: `internal/console/opshell.go` (rail, `opPageData`), `server.go:2595-2620` (fields move out; net negative lines)
- Modify: `internal/console/opstore.go` (SQL constants), `store.go` (one index)
- Create: `internal/console/opdirectory.go`, `opaccounts.go`, `templates/ops_accounts.html`
- Modify: `routedecls.go`, `parity/parity.tsv`, `testdata/claim-routes.txt`, `claim_invariant_fixtures_test.go`, `claim_invariant_probes_read_test.go`, `opshots_test.go`
- Test: `internal/console/opaccounts_test.go`, `opstore_test.go`

**Interfaces:**
- Consumes: `opBillingAccountInputs`, `accountMoneyRows`, `accountFigures`
  (`opbilling.go:556`, `opbilling_money.go:396,448`); "billing on" means
  `s.billing != nil`, as `billingPageGate` (`opbilling.go:456`) decides;
  `s.operatorOnly(w, r)` is the page gate; `costsNoteS3` (Task 6).
- Produces:
  ```go
  // opshell.go: embedded in page; templates keep reading .Dash etc.
  type opPageData struct {
  	Dash       *dashView
  	People     *peopleView
  	Legal      *legalView
  	Feed       *feedView
  	Person     *personView
  	OpAccounts *opAccountsView
  	OpApps     *opAppsView // Task 8
  }
  // opdirectory.go
  type OperatorAccountRow struct {
  	ID                  int64
  	Sqid, Name, Plan    string
  	Created             time.Time
  	Owners              []string // addresses, sorted
  	Apps, Deployed      int      // live apps; those with a promote or rollback
  	LastDeploy          time.Time
  	LastDeployApp       string
  }
  func (s *Store) OperatorAccountDirectory() ([]OperatorAccountRow, error)
  func opAccountHref(sqid string) string // "/fleet/accounts?q=" + url.QueryEscape(sqid) + "#account-" + sqid
  func (r OperatorAccountRow) Path() string { return opAccountHref(r.Sqid) }
  ```
  Query parameters: `q` (search), `show` (`all` default, `undeployed`, and
  with billing on `paying`, `free`, `sponsored`, `house`, `ours`,
  `failing`, `cancelling`), `sort` (`newest` default, `deploy`, and with
  billing on `margin`), `page` (50 per page).

- [ ] **Step 1: Move the operator fields**

  Move `Dash`, `People`, `Legal`, `Feed`, `Person` (with their comments)
  from `page` in `server.go` into `opPageData` in `opshell.go` and embed
  it in `page`. Run `go build ./internal/console/ && go test ./internal/console/ -run 'TestDashboard|TestPeople|TestOpActivity|TestOperatorPerson|TestLegal' -count=1`.
  Expected: PASS with no other change. Commit:
  ```bash
  git add internal/console/server.go internal/console/opshell.go
  git commit -m "console: operator page fields move into opPageData"
  ```

- [ ] **Step 2: Write the failing tests**

  - `opQueryPlans` rows (opstore_test.go):
    `opSQLDirAccounts` wants `SCAN accounts`,
    `SEARCH account_plans USING INTEGER PRIMARY KEY (rowid=?)`;
    `opSQLDirOwners` wants `SCAN memberships`;
    `opSQLDirApps` wants `SCAN apps`;
    `opSQLDirDeploys` wants `SEARCH audit USING COVERING INDEX audit_by_deploy (action=?)`
    and `SEARCH audit USING INTEGER PRIMARY KEY (rowid=?)`, notWant
    `SCAN audit`. Add all four to `opSQLByName`.
  - `TestOpAccountsLists` (opaccounts_test.go, `seedOperatorWorld`, GET
    `/fleet/accounts`): `<h1>` is `opRailLabel("accounts")`; rows for
    shop then notes in newest order; shop's row has
    `id="account-<shop sqid>"`, owner `ann@example.com`, Apps cell
    `fmt.Sprintf(acctAppsValue, 1, 1)`, a Last deploy age, and an
    `acctActivity` link to `/fleet/activity?account=<sqid>`.
  - `TestOpAccountsSearchAndFilter`: `?q=ann` gives shop only (owner
    match); `?q=<notes sqid>` gives notes only; `?q=zzz` gives
    `acctNoMatch`; `?show=undeployed` after adding an undeployed account
    gives that account only.
  - `TestOpAccountsLowestMarginFirst`: `overviewFixture` plus a second
    paying account, `fx.srv.billingSync` costs set with
    `completeCosts(at)` and `Econ.Accounts` costs making the second
    account's margin lower; `?sort=margin` lists it first and shows
    `fmt.Sprintf(acctMarginNote, <month>)` and (option A)
    `costsNoteS3`.
  - `TestOpAccountsMarginSortFallsBack`: same fixture with costs older
    than the sync limit: rows in newest order and
    `fmt.Sprintf(billCopySortFallback, <reason>)` shown.
  - `TestOpAccountsMarginNeedsBilling`: without billing, the Sort tabs
    have no `acctSortMargin`, and `?sort=margin` lists newest.
  - `TestOpAccountsDeletedAccountSearch`: delete notes
    (`fx.st.DeleteAccount(notesID, now)`, `ownership.go:1011`), then `?q=<notes sqid>`: body has
    `fmt.Sprintf(acctDeleted, "notes")` and a link `acctDeletedLink` to
    `/fleet/activity?account=<sqid>`; not `acctNoMatch`.
  - `TestOpAccountsMakesNoBucketRequests`: `newPerfFixture`,
    `seedOperatorWorld`, `rec := recordS3(lat, nil)`, GET
    `/fleet/accounts?sort=deploy` and `?q=ann`: `rec.all()` is empty.
  - `TestOpAccountsOperatorOnly`: a signed-in non-operator gets the same
    refusal as `/fleet/people` (copy that test's assertion).
  - Rail: `TestOpRail...` in opshell_test.go iterates rail pages; it
    picks up the new item. The claim census and probe:
    `claimRead("operator accounts list; SQLite and the billing sync's memory; writes nothing")`,
    `claimPageRead(nil, "/fleet/accounts", "<h1>Accounts</h1>")` (the
    approved word).

- [ ] **Step 3: Run them to see them fail**

  Run: `go test ./internal/console/ -run 'TestOpAccounts|TestOperatorQueryPlans|TestClaimInvariant|TestRouteParity|TestOpRail' -count=1`
  Expected: FAIL (route missing, constants undefined).

- [ ] **Step 4: Add the reads**

  SQL in `opstore.go` (no ORDER BY; Go sorts):
  ```sql
  -- opSQLDirAccounts
  SELECT accounts.id, accounts.sqid, accounts.name, accounts.created_at, COALESCE(account_plans.plan, '')
  FROM accounts LEFT JOIN account_plans ON account_plans.account_id = accounts.id
  WHERE accounts.deleted_at = 0
  -- opSQLDirOwners
  SELECT account_id, address FROM memberships WHERE role = 'owner'
  -- opSQLDirApps
  SELECT account_id, app, created_at, created_by, demo_id, linked_link_id, expires_at, restoring
  FROM apps WHERE deleted_at = 0
  -- opSQLDirDeploys: the newest promote or rollback per app
  WITH last AS MATERIALIZED (SELECT MAX(id) AS id FROM audit INDEXED BY audit_by_deploy
    WHERE action IN ('promote', 'rollback') GROUP BY account_id, app)
  SELECT audit.id, audit.account_id, audit.app, audit.address, audit.detail, audit.created_at
  FROM last CROSS JOIN audit ON audit.id = last.id
  ```
  New index in `store.go`'s migrations:
  `CREATE INDEX IF NOT EXISTS audit_by_deploy ON audit (action, account_id, app, id)`.
  It is covering for the CTE, so the read costs one index entry per
  deploy ever made (no table rows); a per-app "last deploy" column would
  make it constant, but is new stored data and is left for a later
  release. `OperatorAccountDirectory` runs the four in one read
  transaction and joins in Go; Task 8's `OperatorAppDirectory` shares
  the apps and deploys reads (`operatorDirectory()` returns both).

- [ ] **Step 5: Build the page**

  `handleOpAccounts` behind `s.operatorOnly`, as `/fleet/people`.
  Search: case-insensitive substring of name, sqid or any owner address
  (at most `searchMax` runes, as People). Billing on: one
  `opBillingAccountInputs(ctx, now, opMidnight(now))` read; rows from
  `accountMoneyRows`; per account `accountFigures(&figs, a, in.Covered,
  in.Gate, in.Rates, "accounts.")` gives the margin cell (its `Text`, or
  `billCopyNotAvailable` with `Reason` as the title); group filters use
  `a.Group`; failing and cancelling use `a.Fact.RenewalFailing` and
  `a.Fact.CancelAtPeriodEnd`. The margin sort is ascending, accounts
  without a shown margin last; when any row's margin is refused it sorts
  newest and shows `billCopySortFallback` with the reason, as
  `buildOpBillingAccounts` does (`opbilling.go:172-190`). A `q` that
  matches no live account but is a sqid `OperatorAccountBySqid` finds
  deleted shows the deleted note. Layout: `op_page_header`,
  `op_list_bar` (search, Show dropdown), `op_seg_tabs` (Sort),
  the table, `op_pagination`, `op_empty`. Rail item
  `{Key: "accounts", Href: "/fleet/accounts", Label: <approved>}` after
  Dashboard. Register the route and its census entries; add
  `{"fleet-accounts", "/fleet/accounts"}` to `opShotPages`; parity row
  `op-accounts	operator	operator		GET /fleet/accounts			Every account, its owner, apps and last deploy.`
  then `make parity-doc`.

- [ ] **Step 6: Run the tests**

  Same command as Step 3. Expected: PASS.

- [ ] **Step 7: Commit**

  ```bash
  git add internal/console/opdirectory.go internal/console/opaccounts.go internal/console/templates/ops_accounts.html internal/console/opstore.go internal/console/store.go internal/console/opshell.go internal/console/routedecls.go internal/console/testdata/claim-routes.txt internal/console/*_test.go parity/parity.tsv docs/
  git commit -m "console: operator Accounts page, SQLite only"
  ```
  (`docs/` for the regenerated parity doc only; check `git status` and
  stage that file by name.)

### Task 8: `/fleet/apps` (O1.7, part 2)

Every column comes from SQLite: app and account (apps, accounts), address
(config: `apexHost`), state (apps row and the last deploy), last release
and last deploy (audit). Serving or asleep is left out (registry and
bucket reads).

**Files:**
- Create: `internal/console/opapps.go`, `templates/ops_apps.html`
- Modify: `internal/console/opdirectory.go`, `opaccounts.go` (Apps cell link), `opshell.go`, route registration files, `opshots_test.go`
- Test: `internal/console/opapps_test.go`

**Interfaces:**
- Consumes: `operatorDirectory()` and `OperatorAccountRow` (Task 7).
- Produces:
  ```go
  type OperatorAppRow struct {
  	AccountID                 int64
  	Sqid, AccountName, App    string
  	Created                   time.Time
  	Demo, Linked, Restoring   bool
  	ExpiresAt                 time.Time // zero = permanent
  	LastDeploy                time.Time
  	LastDeployBy, LastDetail  string
  }
  func (s *Store) OperatorAppDirectory() ([]OperatorAppRow, error)
  func opAppHref(sqid, app string) string // "/fleet/apps?account=" + sqid + "&q=" + app + "#app-" + sqid + "-" + app
  func opAppState(r OperatorAppRow) string // first of Restoring, Demo, Linked, Temporary (ExpiresAt set), Deployed (LastDeploy set), Not deployed yet
  func (s *Server) opAppAddress(r OperatorAppRow) string // "https://" + s.apexHost(r.Sqid, r.App) when deployed and not demo or linked, else ""
  func opReleaseText(detail string) string // "promoted v7 to stable (cli)" -> fmt.Sprintf(appsRelease, "v7", "stable"); otherwise detail
  ```
  Query: `account` (sqid filter), `q`, `sort` (`newest`, `deploy`), `page`.

- [ ] **Step 1: Write the failing tests**

  - `TestOpReleaseText` (pure): `"promoted v7 to stable"`,
    `"promoted v7 to stable (cli)"` and
    `"promoted v7 to stable (proposed by ann@example.com)"` all give
    `fmt.Sprintf(appsRelease, "v7", "stable")`; `"Made v2 live"` stays
    as is. Parse with the same rules as `activityParsePromote`
    (`opactivity_group.go:78`, which takes a `FeedRow`): factor its
    string part into `parsePromoteDetail(detail string) (build, channel
    string, ok bool)` and call that from both.
  - `TestOpAppState` (pure): table over the six states, including
    restoring plus temporary (Restoring wins) and demo plus deployed
    (Demo wins).
  - `TestOpAppsLists` (`seedOperatorWorld`, GET `/fleet/apps`): rows for
    both apps; shop's row has `id="app-<sqid>-shop"`, account link
    `opAccountHref(<sqid>)`, address link
    `https://shop.<sqid>.<apps domain>` with `target="_blank"` and
    `rel="noopener"`, state `appsStateDeployed`, release `"Made v2 live"`
    (the fixture's detail), and `fmt.Sprintf(appsDeployBy, <actor>)`.
  - `TestOpAppsAccountFilter`: `?account=<shop sqid>` gives shop only and
    `fmt.Sprintf(appsFilter, "shop")` with an `appsFilterClear` link to
    `/fleet/apps`.
  - `TestOpAppsNoAddressUntilDeployed`: an app with no deploy has state
    `appsStateNotDeployed` and no `https://` link.
  - `TestOpAppsMakesNoBucketRequests`: as Task 7's, for
    `/fleet/apps`, `?sort=deploy` and `?account=<sqid>`.
  - `TestOpAccountsAppsCellLinks`: `/fleet/accounts` shop row's Apps
    cell links `/fleet/apps?account=<sqid>`.
  - Census: `claimRead("operator apps list; SQLite and config only; writes nothing")`,
    `claimPageRead(nil, "/fleet/apps", "<h1>Apps</h1>")`.

- [ ] **Step 2: Run them to see them fail**

  Run: `go test ./internal/console/ -run 'TestOpReleaseText|TestOpAppState|TestOpApps|TestOpAccountsAppsCellLinks|TestClaimInvariant|TestRouteParity|TestOpRail' -count=1`
  Expected: FAIL.

- [ ] **Step 3: Implement**

  Page structure as Task 7 (search, Sort tabs, table, pagination,
  empty). Rail item `apps` after `accounts`. Route, census, shots entry
  `{"fleet-apps", "/fleet/apps"}`, parity row
  `op-apps	operator	operator		GET /fleet/apps			Every app, its address, state and last deploy.`,
  `make parity-doc`.

- [ ] **Step 4: Run the tests**

  Same command as Step 2. Expected: PASS.

- [ ] **Step 5: Commit**

  ```bash
  git add internal/console/opapps.go internal/console/templates/ops_apps.html internal/console/opdirectory.go internal/console/opaccounts.go internal/console/opshell.go internal/console/routedecls.go internal/console/testdata/claim-routes.txt internal/console/*_test.go parity/parity.tsv
  git commit -m "console: operator Apps page with address, state and release"
  ```
  Stage the regenerated parity doc by name.

### Task 9: Account and app links everywhere (O1.8)

**Files:**
- Modify: `internal/console/opbilling_overview.go:223-227`, `opactivity_group.go:198-259`, `oppeople.go`, `opperson.go`, `opactivity.go`, `opeconomics.go`, `opattention.go`
- Modify: templates `ops_people.html:21`, `ops_person.html` (account and feed links), `ops_activity.html:22-32`, `economics_accounts.html:106`, `ops_dashboard.html:56-64`
- Test: `opbilling_test.go` (hrefs at 281, 630-631, 683, 980, 1218, 1439, 1449, 1629), `opactivity_group_test.go:257`, `oppeople_test.go`, `opperson_test.go`, `opdashboard_test.go`

**Interfaces:**
- Consumes: `opAccountHref`, `opAppHref`, `(*Server).opAppAddress` (Tasks 7, 8).
- Produces: `opBillingAccountHref(sqid)` returns `opAccountHref(sqid)`;
  `dashActor` gains `RecentSqid, RecentApp string; More int` in place of
  the preformatted `Apps` string, a method `AppHref() string`
  (`opAppHref(RecentSqid, RecentApp)`), and a field `Open string` the
  handler fills from `s.opAppAddress` (`""` when not deployed, and then
  no Open link). `opAppAddress` needs the app's lifecycle, so the handler
  reads the apps rows it needs with one `OperatorAppDirectory` call only
  when Latest activity has rows (SQLite only).

- [ ] **Step 1: Write the failing tests**

  Update every pinned `/fleet/activity?account=` href listed above that
  is an account link (not an activity filter link) to
  `opAccountHref(sqid)`. Add:
  - `TestPeopleAccountsLinkToAccountRow`: `/fleet/people?show=accounts`
    links shop to `opAccountHref`.
  - `TestPersonPageLinksAccountRows`: ann's page links shop, in its
    accounts list and its feed rows, to `opAccountHref`.
  - `TestActivityAccountLinksGoToAccountRow`: `/fleet/activity` rows'
    account names link to `opAccountHref`; the filter chip still uses
    `?account=`.
  - `TestEconomicsAccountsLinkNamedAccounts`: a named account's row on
    `/fleet/economics/accounts` links its name to `opAccountHref`; an
    unnamed one stays plain.
  - `TestDashboardActivityLinksAppAndAddress`: `/fleet` Latest activity
    row for ann links `shop` to `opAppHref`, shows `dashActivityOpen`
    linking `https://shop.<sqid>.<apps domain>` with aria-label
    `fmt.Sprintf(dashActivityOpenLabel, "shop")`, and the extra-app count
    as today.
  - `TestAlertAttentionItems` restore case: the account ref's Href is
    `opAccountHref(<shop sqid>)`, the app ref's `opAppHref(...)`.

- [ ] **Step 2: Run them to see them fail**

  Run: `go test ./internal/console/ -run 'TestBilling|TestOpBilling|TestPeople|TestPerson|TestActivity|TestEconomicsAccounts|TestDashboardActivity|TestAlertAttentionItems|TestDashActors' -count=1`
  Expected: FAIL on the new hrefs.

- [ ] **Step 3: Implement**

  Row types get `Path()` methods where the template needs a link
  (`PersonAccount.Path()`, `FeedRow.AccountPath()`,
  `econAccountRow.AccountPath()`), since template funcs live in
  `server.go`'s funcMap and it must not grow. `dashActors` keeps the
  newest app's sqid and name plus the count of others.

- [ ] **Step 4: Run the tests**

  Same command as Step 2. Expected: PASS.

- [ ] **Step 5: Commit**

  ```bash
  git add internal/console/*.go internal/console/templates/*.html
  git commit -m "console: operator account links go to the account row"
  ```
  (Stage by name; check `git status` first.)

### Task 10: Dashboard business row (O1.9)

**Files:**
- Create: `internal/console/opdashboard_business.go`
- Modify: `internal/console/opbilling_overview.go:516-616` (extract MRR)
- Modify: `internal/console/opdashboard.go:196-252,406-495`, `templates/ops_dashboard.html`
- Test: `internal/console/opdashboard_test.go` (`TestDashboardTileOnlyWithBilling`), `opbilling_test.go`

**Interfaces:**
- Consumes: `opBillingAccountInputs`, `accountMoneyRows`,
  `accountFigures`, `billingDashStat`, `opAccountHref`.
- Produces:
  ```go
  func opBillingMRR(figs *[]opMoneyFigure, in opBillingInput, arrUse moneyUse) opMoneyFigure // shared by opBillingTiles and the dashboard
  type dashMarginRow struct{ Name, Href, Margin, Earns string }
  type dashBusiness struct {
  	Stats        []opStat        // MRR, Paying accounts (billingDashStat), Payment failing, Cancels at renewal
  	MarginsHead  string          // dash.business.margins.heading, filled with the month
  	Margins      []dashMarginRow // up to 3, lowest first, paying accounts only
  	MarginsWhy   string          // a refusal reason in place of the list
  	MarginsEmpty string
  	MarginsHref  string          // "/fleet/accounts?show=paying&sort=margin"
  	Note         string          // costsNoteS3 under option A
  }
  func (s *Server) dashBusinessRow(ctx context.Context, now time.Time) (*dashBusiness, error)
  ```
  `dashView` gains `Business *dashBusiness` (nil without billing); the
  Paying accounts tile leaves `Stats`.

- [ ] **Step 1: Write the failing tests**

  - `TestOpBillingTilesMRRUnchanged`: the Billing overview's MRR tile
    text before and after the extraction is the same for
    `overviewFixture`: read the tile's text from `/fleet/billing` on
    today's code first and pin that literal (call it M below).
  - Rewrite `TestDashboardTileOnlyWithBilling`: with billing,
    `dashSection(body, dashBusinessHeading)` holds MRR M, Paying
    accounts 1, `billCopyStatusFailing` 0 and `billCopyStatusCancels` 0;
    the stats band no longer holds `billCopyDashTile`. Without billing,
    no Business section.
  - `TestDashboardBusinessRowLowestMargins`: four paying accounts with
    costs (`completeCosts`): the list shows the three lowest margins,
    lowest first, names linking `opAccountHref`, and `All by margin`
    links `/fleet/accounts?show=paying&sort=margin`.
  - `TestDashboardBusinessRowRefusesStaleMargins`: costs older than the
    limit: `MarginsWhy` is the figure's reason, no margin numbers.
  - `TestDashboardBusinessCounts`: one paying account with
    `RenewalFailing`, one with `CancelAtPeriodEnd`: each count 1.
  - `TestDashboardRemoteReadsAreTheDeclaredOnes` still passes unchanged
    (the row adds no bucket read).

- [ ] **Step 2: Run them to see them fail**

  Run: `go test ./internal/console/ -run 'TestOpBillingTilesMRRUnchanged|TestDashboardTileOnlyWithBilling|TestDashboardBusiness|TestDashboardRemoteReadsAreTheDeclaredOnes|TestBillingOverview' -count=1`
  Expected: FAIL.

- [ ] **Step 3: Implement**

  Extract the MRR figure from `opBillingTiles` into `opBillingMRR`
  without changing its output. `dashBusinessRow` makes one
  `opBillingAccountInputs(ctx, now, opMidnight(now))` read; counts go
  through `opMoney` with `moneyUse{Inputs: inFacts | inPayments}` as
  Billing's tab counts do; failing and cancelling count paying-group
  facts with `RenewalFailing` / `CancelAtPeriodEnd` (separately, unlike
  `arrOf`'s combined Attention). The handler runs it beside the other
  reads. A read error is logged and the section still renders, with each
  figure `billCopyNotAvailable` and no list; it is not a callout item
  (Billing is not a fleet check).

- [ ] **Step 4: Run the tests**

  Same command as Step 2. Expected: PASS.

- [ ] **Step 5: Commit**

  ```bash
  git add internal/console/opdashboard_business.go internal/console/opbilling_overview.go internal/console/opdashboard.go internal/console/templates/ops_dashboard.html internal/console/*_test.go
  git commit -m "console: dashboard business row from Billing's own figures"
  ```

### Task 10b: Phone balance sweep across every `/fleet` page

Paul, 2026-12-13: "Can we make sure all the rows are balanced on mobile?"
Tasks 2 to 10 balance the lists release 1 builds or changes. This task
does the rest of the operator pages, so no `/fleet` page is left with
uneven rows. CSS and markup only: no new words, no Go behaviour change.

Seen at 390 after Task 4 (`task-4-shots/boxes-390-light.png`): the
Boxes page's instance tiles stack unevenly with stray dividers, its Boxes
table is three columns, and its Hosts table runs off the side of the
screen.

**Files:**
- Modify: the operator templates under `internal/console/templates/`
  whose tables or tile bands break the phone rule, and
  `internal/console/static/ops.css`
- Test: `internal/console/opshots_test.go` (screenshots only)

- [ ] **Step 1: Shoot every page before.** `CONSOLE_OPS_SHOTS_DIR=<dir>
  go test ./internal/console/ -run TestOperatorScreenshots -count=1`
  (all pages), plus 320px if the helper can take a width; otherwise add
  320 to its widths. Keep the PNGs in the SDD workspace.
- [ ] **Step 2: List every offender.** For each page at 390 and 320: any
  table wider than the screen, any row with more than two visible
  columns, any wrapped column head, any tile band that leaves an orphan
  or stray divider. Write the list into the report before fixing.
- [ ] **Step 3: Fix each one** to the Global Constraints phone rule:
  Fiesta list grid or `rst-m-hide` on the extra cells, the dropped value
  folded into the name's `<small>` line where it matters, tile bands as
  label-left / figure-right rows below 44rem (the rule Task 10 uses).
  Desktop (1280) must not change.
- [ ] **Step 4: Shoot every page after** at 320, 390 and 1280 and compare
  with before. No page may lose information on desktop.
- [ ] **Step 5: Run** `go test ./internal/console/ -run
  'TestOperator|TestEveryOperatorPage|TestOpShell|TestIdentityFoldGuard'
  -count=1` and `go test . -run 'TestOperatorPagesCopy' -count=1`.
- [ ] **Step 6: Commit** `console: balanced phone rows on every operator page`.

### Task 11: Copy gate, screenshots, final checks

**Files:**
- Create: `approved_operator_dashboard_r1_copy_test.go` (repo root, `package main`)
- Modify: `docs/superpowers/plans/2026-12-12-operator-dashboard-r1-copy.json` (drop `note` and `comment` keys)

**Interfaces:**
- Consumes: `checkApprovedCopy(t, raw, root string, ids []string, fragments map[string]bool)` (`approved_copy_test.go:71`).

- [ ] **Step 1: Write the gate**

  ```go
  const operatorDashboardR1CopyRecordPath = "docs/superpowers/plans/2026-12-12-operator-dashboard-r1-copy.json"

  // operatorDashboardR1CopyIDs is the deck's inventory after Task 1, pinned.
  var operatorDashboardR1CopyIDs = []string{ /* every entries[].id, in deck order */ }

  func TestApprovedOperatorDashboardR1Copy(t *testing.T) {
  	raw, err := os.ReadFile(operatorDashboardR1CopyRecordPath)
  	if err != nil {
  		t.Fatal(err)
  	}
  	checkApprovedCopy(t, raw, ".", operatorDashboardR1CopyIDs, nil)
  }
  ```
  Short texts in Go files must be a whole string literal
  (`shortCopyBytes`), so each lives in its own constant. A Go text that
  is a piece of a longer literal goes in the fragments map with a
  comment.

- [ ] **Step 2: Run it**

  Run: `go test . -run 'TestApprovedOperatorDashboardR1Copy|TestOperatorPagesCopy|TestApprovedBilling' -count=1`
  Expected: PASS. A failure names the entry whose approved text is not
  in its file: fix the code to the deck, never the deck to the code.

- [ ] **Step 3: Screenshots**

  Run: `CONSOLE_OPS_SHOTS_DIR=$TMPDIR/operator-dashboard-r1/after go test ./internal/console/ -run 'TestOperatorScreenshots' -count=1`
  and compare dashboard, boxes, fleet-accounts, fleet-apps, economics
  and billing-accounts with the Task 1 mockups at 1280, 1024 and 390 px,
  light and dark. Fix differences, then delete the scratch directory.

- [ ] **Step 4: Final checks, once**

  Run, in order: `gofmt -l .` (no output), `go vet ./internal/console/ ./internal/economics/ .`,
  `go build ./...`, `make code-health`, `make parity-doc` (no diff),
  `go test ./internal/economics/ ./internal/parity/ -count=1`,
  `go test ./internal/console/ -count=1`,
  `go test . -run 'TestApproved|TestOperatorPagesCopy' -count=1`.
  Expected: all clean and PASS.

- [ ] **Step 5: Commit**

  ```bash
  git add approved_operator_dashboard_r1_copy_test.go docs/superpowers/plans/2026-12-12-operator-dashboard-r1-copy.json
  git commit -m "console: copy gate for operator dashboard release 1"
  ```
  Then the whole-branch Astra review, then the squash merge on amadan.
