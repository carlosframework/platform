# Operator pages on the Rastrillo design system Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Move every `/fleet*` operator page into a Rastrillo v0.28.0 console shell (bar, rail, `rst-page`), add a dashboard at `/fleet` that says who is using the platform, what they are doing and whether everything is running, add People and accounts and Activity pages, move today's `/fleet` content to Boxes, and record what the dashboard needs and the console does not record yet (last seen, account-level activity, background job status).

**Architecture:** Rastrillo's stylesheets and two scripts are copied byte for byte into `internal/console/static/rastrillo/`, embedded, and served by the console at content-hashed URLs; a `VERSION` file records the tag, commit and every file's SHA-256, and a test holds the copies to it. A second layout, `op_top`/`op_bottom` in `templates/opshell.html`, is parsed into the same template set as the customer `top`/`bottom` and never shares a name with it; operator templates call it, customer templates are untouched. Operator markup is hand-written in Rastrillo's attribute vocabulary (as the approved mockup is) through small console partials (`op_*`) ported from v0.28.0's `ui/partials`. New SQLite reads live in `opstore.go`; a column (`users.last_seen`) and two audit indexes arrive in the store's existing additive-migration style. Every `Start*` worker reports each run to an in-process job registry. Remote reads on operator pages go through seam functions that Task 13 points at plan 2's view-cache loaders.

**Tech Stack:** Go 1.26, `html/template` (one set parsed from `templates/*.html`), `embed`, `net/http` mux patterns via `registerRoute`, SQLite (`modernc.org/sqlite`) through `console.Store`, Rastrillo v0.28.0 CSS/JS (copied, MPL-2.0), headless Chromium for screenshots.

**Spec:** `docs/superpowers/specs/2026-10-25-console-ux-perf-design.md`, Part 3 (§3.1 to §3.7) and the Constraints section. Read Part 2 too: this plan lives inside its 150 ms rule. The approved mockup is `/home/paulca/.cache/tmp/console-ux-perf/.superpowers/brainstorm/2160157-1792951277/content/fleet-dashboard.html`: it is the target markup. Where this plan and the spec disagree, the spec wins and the plan is the bug.

**Related plans, consumed by exact name (do not re-plan their work):**
- Plan 1, `2026-10-25-console-perf-1-measure.md` (must be merged before this branch is cut): `internal/perf`, `consolePerfSkip`, `Server.PerfGroups`, `consoleSpeedRows` and the Console speed section of `metrics.html`, `newConsoleFixtureWith`, `newPerfFixture`, `perfTargets`, `perfInventory`, `loadPerfBudgets`, the `perf-budgets.txt` grammar (`over:`, `calls <n>:`, `deferred:`, `skip:`), `TestConsoleScreensMeetTheBudget`, `writeTemplate`.
- Plan 2, `2026-10-25-console-perf-2-fixes.md`: Task 7's `viewMode` (`viewCached`, `viewBlocking`), `errViewPending`, `viewGet`, `viewPart{Gate, Fill, Template}`, `renderView`, the `deferred`, `asof`, `partfailed` and `partloader` partials, `getAssembled`, `s.bg.Go` and the test-only `waitBackground` (Tasks 2 and 6); Task 8's invalidation by read set (every cache entry records the keys and prefixes its load read; an acknowledged object-store write invalidates every entry that covers its key and the writing request re-reads them before it answers), which needs no per-door declaration from this plan; Task 15's loaders `fleetJSONView`, `hostRowsView`, `metricsView`, `economicsView(ctx, p, mode, period)`, `storePendingView`, `storeUsageView`, `architectureView`, each `(ctx context.Context, p *page, mode viewMode) (T, error)`. **Only this plan's Task 13 depends on plan 2**, and it runs once plan 2 Task 15 is on `main`. Plan 2 Task 15 says it wires its loaders into "Part 3's handlers if Part 3 has landed": here that means into this plan's seam functions (`opFleetJSON`, `opHostRows`, `opStorePending`, Task 8), not into templates. Plan 2 adds no operator part route and no operator template; this plan's Task 13 adds both. Plan 2 Task 15 is therefore not superseded: it must precede Task 13, and Task 13 consumes its loaders.
- The nav plan, `2026-10-25-console-ux-nav.md`, keeps `fleet.html`, `store_approvals.html`, `metrics.html`, `economics.html`, `economics_accounts.html`, `architecture.html` and `fleetdetail.html` byte-identical. This plan rewrites the first six and does not touch `fleetdetail.html` or `layout.html`. No conflict.

**Branch:** `operator-pages`, cut from amadan `main` after plan 1 has merged. Tasks 1 to 12 and 14 run alongside plan 2 and Part 1. If plan 2 Task 15 is not on `main` when Tasks 1 to 12 are done, those land as one merge with `over:` records for the operator screens that still read S3, and Task 13 follows on a second branch `operator-pages-cache` cut after plan 2 merges. *(My call.)* Each landing branch has its own census proposal: `NAME=operator-pages` for the first (overlay `testdata/plan14-root-reads-operator-pages.tsv`, card `docs/superpowers/notes/census-proposal-operator-pages.md`, rows `rev3=census-ruling-operator-pages`), and `NAME=operator-pages-cache` for the second (its own overlay, card and `rev3=census-ruling-operator-pages-cache`, appended after whatever plan 2 added, never replacing the first). Each gets its own approval on #280. When everything lands as one branch, only `operator-pages` exists.

## Global Constraints

Every task's requirements include this section.

- **Copy first.** Task 1 builds `docs/superpowers/plans/2026-10-25-operator-pages-copy.md`: every new or changed user-facing string (rail labels, headings, subheads, stat labels and notes, callout items, status words, table headings, empty states, job names, activity kinds, the stored Detail text of the new audit actions). A Luna pass (`codex exec -m gpt-5.6-luna`) reviews it before any template carries it. Later tasks write the approved text verbatim and add their ids to `operatorPagesCopyBuilt`. A string not in the record is not written.
- **House voice.** No em dashes in a new or changed string: a full stop and a new sentence, continuing in lower case. Human text only: log lines, diagnostics, route patterns, rule and job identifiers, JSON keys and data values (box labels, load words from `fleet.json`) are not copy. Strings that move unchanged from today's operator templates are not rows and are carried verbatim (count each one at the base commit with `git grep -n` before touching it).
- **No tenant names** in code, tests, fixtures or copy. Neutral names only: `shop`, `notes`, `example.com`, `fleet-a`, `box-1`. The existing fixtures (`kass`, `ops`/`bab`, `paul@keymail.dev`, the `ada-stargazing` and `grace-kayaking` box labels) may be reused, never newly introduced. The brand in copy is `<brand>` (`page.Brand`), never a literal product name.
- **The budget.** Every operator GET answers within 150 ms with at most one S3 read on a warm cache. No new polling, no timers. The dashboard's remote reads are `status/fleet.json`, the per-box snapshots behind `HostRows`, and, for a store operator, the storage queue, all through plan 2's view cache from Task 13 on: refreshed only when someone views, single flight, never on the request path of a warm view. The per-box cost is stated in Task 13 (one `List` of `status/boxes/` plus one `Get` per box, at most once per 60 s window, only when an operator views the dashboard or Boxes, which share the entry). S3 requests must not go up. Every new screen is in plan 1's walk (`TestConsoleScreensMeetTheBudget`); a screen that still reads S3 before Task 13 carries an `over:` record naming Task 13, and Task 13 deletes it.
- **Cached loaders see the object store only.** Every cached load is a plan 2 `viewLoader[A, T] func(env viewLoadEnv, key viewKey, arg A) (T, error)`: a package-level function in `internal/console/viewloaders.go`, passed to `viewGet` by name. No cached loader in this plan is a closure or a method value (`TestViewLoadersAreRestricted` refuses one), and this plan defines none of its own: all seven operator reads use plan 2 Task 15's loaders and views, and their per-request builders. What each caches (raw object-store facts) and what is derived per request:
  - `fleet.json`: `loadFleetJSON` (`{"", "", partFleetJSON}`, the parsed `*status.Fleet`), behind `fleetJSONView`; box status words, the summary-age test and attention items are per request (`s.now()`).
  - box snapshots: `loadBoxSnapshot` (`partBoxes`, the raw `boxSnapshot`), behind `hostRowsView`, which builds `HostRow`s per request; the dashboard's box rows, staleness, `Dark` and the memory meter are per request.
  - storage queue: `loadStorePending` (`partStorePending`, the entitlement objects listed and read under `store/entitlements/`), behind `storePendingView`; the account-existence filter `pendingStoreApplications` applies today (`AccountBySqid`, `apistore_entitlement.go:235`) and the count are per request.
  - store usage: `loadStoreUsage` (`partStoreUsage`, the sweep record `storeBucketCount` reads), behind `storeUsageView`.
  - metrics: plan 2's one `partMetrics` entry, `loadMetricsFacts` returning `metricsFacts` (60 s), behind `metricsView`, which builds what `LoadMetrics` returns per request from `metricsFacts` and `s.now()`. This plan reads only `metricsView` and defines no metrics type.
  - economics: plan 2's per-day `loadEconomicsDay` entries and its scenario, bill and fleet-meter entries, behind `economicsView(ctx, p, mode, period)`, which runs `buildEconomicsView` per request with account names, tiers, registry attribution and the period's dates from SQLite, the registry and `s.now()`. This plan defines no economics loader or builder.
  - architecture: `loadArchitectureFacts` (`partArchitecture`) plus the `fleet.json` and box entries above, behind `architectureView`; the route list and rate-card arithmetic are per request.
  - `loadFleetJSON`, `loadStorePending` and `loadStoreUsage` are the names this plan expects for the three loaders plan 2 Task 15 describes without naming yet; they are plan 2's to define, in `viewloaders.go`, with this signature. If plan 2 lands them under other names, Task 13 uses those and this list is the bug. Task 13 adds `TestOperatorPagesJoinLocalStatePerRequest` for the joins it can see.
- **What the view cache holds (plan 2's two rules).** Only object-store loads go through it, and only these: `fleet.json`, the box snapshots behind `HostRows`, the storage queue, metrics, economics, store usage and architecture (plan 2 Task 15's loaders). (a) A cached value holds only object-store facts; SQLite rows, registry routes and the clock are joined per request: the dashboard's counts, series, newest people and latest activity, People and accounts, Activity, the job registry and the alert projection are read per request (indexed SQLite or in-process memory), never cached, and the box status words, the "is the summary old" test and the storage count are computed per request from the cached facts. (b) A load whose key set comes from local state caches one entry per key; no operator load here does (each key set comes from a bucket listing). No deferred fragment contains a `<script>`; page behaviour initializes on load and on `carlos:part`. Background work a request starts goes through `s.bg.Go`; this plan starts none of its own.
- **Gates unchanged.** The claim SQL gate changes in one place only, Task 6A's `audit` classification, and only after its own review. `operatorOnly` (`server.go:3082`) is the first call of every operator page handler; `storePageOperator` (`storepage.go:119`) stays the gate of `/fleet/store`; `handleEconomicsAccounts`' own copy of the gate stays as it is. Every refusal is the byte-identical missing-route 404. The console's security gate order (session, CSRF, owner, `requireFreshAuth`) is unchanged. No new POST door.
- **Production wiring.** Console tests build the server with `NewServer` through `newConsoleFixture`/`newConsoleFixtureWith` (the constructor `cmd/console` calls, `cmd/console/main.go:520`) and sign in through `signInPaul`. Store tests open the database with `Open` (the flag-off constructor `openConsoleDB` uses) and, for the claim gate, `newClaimCase` (the `OpenGated` path). A pure unit test says "not acceptance" in its doc comment.
- **Targeted local tests.** `go test ./internal/console/ -run 'TestName' -count=1`; never `make test`, never a whole-package run. `TestClaimConsoleMutationInvariant` only under `nice -n 19`, once per task that changes routes. `gofmt -l .` empty, `go vet ./internal/console/ ./cmd/console/`, `GOOS=darwin GOARCH=arm64 go build ./...` and `GOOS=windows GOARCH=amd64 go build ./...` before every push. `GOFLAGS=-buildvcs=false` if the sandbox refuses VCS stamping.
- **Go cache:** leave `GOCACHE`, `GOMODCACHE` and `GOTMPDIR` at their defaults (`~/.cache/go-build`). Run go with the sandbox off if the default cache is read-only.
- **Fetches nothing from anywhere.** Every stylesheet and script an operator page loads is served by the console from `/static/`. No CDN, no webfont, no remote URL in a `<link>` or `<script>`.
- **No inline styles.** No operator page carries a `style` attribute or a `<style>` element. The chart bars' heights are attribute values styled by `static/ops.css` (`co-h="0"` to `co-h="20"`). The console's own CSS for operator pages uses the `co-` prefix and lives in `static/ops.css`.
- **Scratch.** Under a directory made with `mktemp -d "$TMPDIR/…"`, removed by its exact path with `rm -r -- "$DIR"`. Never delete by pattern or glob. Nothing started (Chromium, test servers) outlives the task. Test servers bind `127.0.0.1` (`httptest.NewServer` does).
- **Commit per task.** Every commit message ends with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`. One amadan task per plan task on the branch, advanced as each closes. A new top-level `internal/console` test taking a second or more gets a row in `.amadan/test-weights.tsv`.
- **Merge main first.** Before review and before merging: `git fetch origin && git merge origin/main`, re-run Task 15's census card, push, wait for CI on that tip, merge with `amadan branch merge carlos/platform operator-pages -expect <tip> -message "..."`. Never a bare `amadan branch merge`.

## Review Focus

1. **A browser holding a page from before a console restart** asks for `/static/<old-hash>/rastrillo/tokens.css`. A person expects a styled page, not a bare one. The console answers the current file with `Cache-Control: no-cache` instead of a 404, so nothing stale is cached for a year under the old URL. Test: Task 2, `TestStaticStaleHashServesCurrentWithoutLongCache`.
2. **Search text that is SQL-shaped.** An operator searches People for `%`, `_`, `o'brien`, or pastes 2,000 characters. They expect a literal match and an empty result, never every row and never a 500. Test: Task 4, `TestPeopleAndAccountsSearchIsLiteral`.
3. **A background job whose error is multi-line, very long, or carries markup.** The dashboard and Boxes show the first line, capped, escaped; the page still has one `<h1>`. Test: Task 7, `TestJobNoteIsTheFirstLineCappedAndEscaped`.
4. **People and rows with no account.** A person with no membership, a person whose only account was deleted, sign-in rows (`account_id` 0), and audit rows of a deleted account. Each renders (the `none` word, the account's last name) and none drops out of a count. Test: Task 4, `TestOperatorReadsSurviveMissingAndDeletedAccounts`.
5. **Paging and filter parameters that are garbage or out of range:** `page=0`, `page=-3`, `page=99999`, `page=abc`, `show=nope`, `before=-1`, `before=abc`, `kind=nope`, `account=zzzz`. A person expects the nearest sensible page, never a 500 and never another page's rows. Tests: Task 10, `TestPeoplePageClampsItsParameters`; Task 11, `TestActivityPageClampsItsParameters`.

---

## Decisions this plan makes

Each is marked *(my call)* where it appears in a task.

- **Template set-up:** `op_top`/`op_bottom` in `templates/opshell.html`, parsed by the existing `ParseFS(tmplFS, "templates/*.html")`; every operator name starts `op_` or `ops_`, so nothing collides with `top`, `bottom` or any customer partial. The shell reads `page.Op *opShell`; Rastrillo's per-page blocks (`view`, `up`, `nav`) become fields, because one shared template set cannot redefine a block per page.
- **Assets:** served at `GET /static/{hash}/{file...}` where `{hash}` is the first 12 hex digits of the file's SHA-256, `Cache-Control: public, max-age=31536000, immutable`. The template func `asset "rastrillo/tokens.css"` returns the URL. Public, no session: these files are MPL-2.0 CSS and JS, and the route reveals nothing about who is an operator. A wrong hash serves the current bytes with `no-cache`.
- **Copied files:** `tokens.css`, `themes/day.css` (as `day.css`), `shell.css`, `shell.js`, `rastrillo.js` (its light dismiss closes the bar's menus on Escape and an outside click; its polling section stays inert because no operator page emits `data-poll`), and Rastrillo's `LICENSE`. The v0.28.0 files carry no per-file licence header, so the MPL-2.0 notice is the copied `LICENSE` plus a line in `VERSION`.
- **The mockup was rendered with unreleased stylesheets** (the scaffold-shapes checkout). Every attribute it uses exists in v0.28.0's `tokens.css` (checked: `rst-stats`, `rst-stat~="lead"`, `rst-stat-delta`, `rst-lrow`, `rst-box-head`, `rst-card`, `rst-callout`, `rst-status`, `rst-meter`, `rst-btn`, `.rst-nm`, `.rst-cell-mut`, `--rst-cols`), but details may look slightly different. Task 14 compares.
- **The phone index:** a new screen `GET /fleet/index` renders the shell with `view="index"`. Every other operator page's back control is `/fleet/index#nav-<key>`. The dashboard is a content page, so a phone opens `/fleet` on the dashboard, not on the list.
- **One `<h1>`:** the bar's `<h1 rst-shell-title>` is rendered only on the index view; every content page's one `<h1>` is its page header.
- **Customer console link:** `/`, which already sends a signed-in person to the account they last used.
- **The rail hides Storage requests** from an operator who is not on `CARLOS_STORE_OPERATORS`, because `/fleet/store` answers them 404. The dashboard's storage item follows the same rule.
- **Each moved page's `<h1>` becomes its rail label** (Metrics, Storage requests, Economics, Architecture), with a one-line subhead from the copy record. Every other string on a moved page moves verbatim, including today's em dashes, which are left for a later copy pass so that this branch changes what Part 3 says it changes.
- **Dashboard Boxes table keeps the mockup's columns** (Paul approved the mockup as "perfect"; coordinator, 2026-10-25): Box, Status, Region, Load as a meter, Last report per box. The per-box data comes from `HostRows` (`status/boxes/*.json`) through plan 2's view cache, not on the request path. This overrides the spec's "`HostRows`' per-box reads stay off the dashboard" by putting them behind the cache instead. Rows are joined by label with `fleet.json`'s `FleetBox` (for the load word). The meter is memory in use (`MemTotalBytes - MemAvailBytes` over `MemTotalBytes`), the same fraction the load word is banded from (`status/snapshot.go:1023`); its text is the whole percentage. Last report is `ago` of `HostRow.LastSeen` with `fmtTime` as the `title`. A silent box shows OPS-76 for load, as the mockup does.
- **Box status words:** Stale when `fleet.json` itself is older than `3 × status.SnapshotPeriod` (every row); else Silent when `HostRow.Stale` (or `FleetBox.Stale` for a box `HostRows` did not list); else Busy when the load word is `busy` (warning tone) or `critical` (negative tone); else Healthy.
- **Attention tone:** negative when a service is down; warning for any other item; positive when there are none. Not an attention item: no `fleet.json` yet (that is the Boxes section's empty state).
- **Windows:** all UTC. "This week" is the last 7 × 24 h; "last week" the 7 × 24 h before it; "today" since UTC midnight. "Active" is `last_seen` in the window or a session created in it (sessions are purged at 30 days, so the 30-day number is right from the first day, before `last_seen` has filled). Deploys are audit rows with action `promote` or `rollback`. Apps are rows with `deleted_at = 0`; new accounts count accounts created in the window, deleted since or not.
- **Deltas:** "+n on last week" positive tone, "−n" (U+2212) neutral tone, same neutral. A fall in sign-ups is not an error, so it is never red.
- **Bars:** 30 bars, the oldest first, today last, zero days filled. Height bucket `co-h` = round(20 × n / max), at least 1 for a non-zero day, 0 for all when max is 0. The bars are `aria-hidden`; a visually hidden table (`class="rst-sr-only"`) carries day and count.
- **Newest people:** Account is the account of the person's earliest live membership (else `none`); Apps counts live apps they created (`apps.created_by`).
- **People and accounts:** one page with `seg-tabs` People and Accounts (`?show=accounts`), each with its own search (`q`, literal, at most 100 characters) and numbered pages of 50. Accounts lists live accounts only.
- **Activity:** newest first by `audit.id`, 50 per page, keyset paging (`before=<id>`, links Newest and Older) because `OFFSET` over the audit table grows. Kinds: Everything, Deploys (`promote`, `rollback`), Sign-ins (`signin`, `first-signin`), Accounts and invites (`account-created`, `account-deleted`, `invite-sent`, `invite-accepted`), Other changes (everything else). The account filter is `?account=<sqid>`, reached from the Account column's links; an unknown sqid is an empty feed. The What column is the row's stored `Detail`, as the app Activity tab shows it.
- **Account-level audit rows** have `app = ""`. Sign-ins carry `account_id = 0`; invites and account events carry their account. They are written on every console, host-claim consoles included. Today the claim gate's `audit` triggers refuse any insert without an app permit (`store_gate.go:535-585`), so Task 6A classifies `audit` with the gate's existing `FreeWhenNoApp` rule, the one `cli_tokens` already uses for its app-less user tokens (`store_gate.go:191`): a row whose `app` is `''` names no app incarnation, so no app permit can cover it, and the rule admits exactly those rows. Rows with any app (including the existing `account` and `(service credentials)` subjects) still need their permit, and moving a row into or out of an app still checks both sides. The change goes through an independent gate review recorded on #280 before merge (Task 6A). *(My call: this is the "or equivalent" to an account permit; it reuses a reviewed gate rule instead of adding a permit mode, which would need a new `CHECK` value, new trigger branches and a new grant constructor.)*
- **Last seen** is written by `session()`, by `cliRoute` for person principals (`PrincipalUser`), by `cliUser`, and by `finishSignin`: at most once an hour per address per process, `UPDATE users SET last_seen = ? WHERE address = ? AND last_seen < ?`. The hour is reserved atomically: one mutex guards the check and the reservation together (`Server.seenMu`, `Server.seen map[string]time.Time`), and the write happens after the lock is released, so concurrent requests after expiry make exactly one write attempt.
- **Job registry:** keyed by the claim worker names (`claim_workers.go`), seeded at `NewServer` as "Not run yet". A pass reports each run with `s.jobs.Run(ctx, "<worker name>", pass)`. Every pass, whether it returns an error or not, also marks the run failed with `jobFailed(ctx, err)` at each site that logs a failure and carries on (a per-item read, parse or write that is stepped over, as `alertPass` does at `alertwatch.go:121-129` before returning nil): one item failing marks the run Failed, and the pass carries on as today. A test walks the listed pass functions and refuses a swallowed failure log without `jobFailed`. A worker that returns without ever reporting a run is not configured here and drops out of the table. Display order is by label.
- **Old `/fleet` content:** `/fleet` keeps answering 200 (now the dashboard), so no HTTP redirect is needed. Every in-console link to that content (`store_approvals.html:3`, tests, claim probes) moves to `/fleet/boxes`, and the dashboard links there. No other URL changes.
- **Firing alerts are current state, not notification history.** `alert_seen` records what each recipient was told (and geoip's `geoip@N` reason rows), so it cannot say what is firing now. The alert watcher keeps an in-process projection instead (`Server.alertsNow`), replaced box by box on every pass from the published `alerts/boxes/<box>.json` objects it already reads: one entry per firing `(box, rule)`, with `since` from the rule's `FiredAt`. A box whose object failed to read or parse keeps its previous entries; a box whose object is gone is dropped. Before the first pass after a start the projection is "not known yet" and the dashboard lists no alert item. On a console with no keymail sender `alertPass` returns before reading anything (as today, so no new S3 reads); there the projection stays unknown and the Metrics page remains where alerts show. The claim runtime's receipt-database pages (`claim_runtime.go:315`, host-claim only) are not bucket alerts and stay off the dashboard this round. *(My call: in-process like the job registry, because the watcher reruns at start.)*
- **Economics scripts survive a deferred body.** A fragment inserted with `outerHTML` runs no `<script>` inside it. So each economics page's script moves out of the body into the page frame as a named, idempotent initializer (`econInit(root)`, `econAccountsInit(root)`), run once at load on the body if it is there, and again on each `carlos:part` event the part loader dispatches after inserting a fragment. Following plan 2's rule that a deferred fragment carries no `<script>` at all, the data block (`<script type="application/json" id="econ-data">`) leaves the body too: its JSON moves to a `data-econ` attribute on the body's wrapper (`<div id="econ-body" data-econ="{{.Economics.DataJSON}}">`, escaped by `html/template`), which the initializer parses.
- **Economics:** `/fleet/economics` and `/fleet/economics/accounts` both carry `seg-tabs` Overview and Accounts; the accounts page's search form and position links become one `list-bar` (search plus a filter dropdown); its "Back to the dashboard" link goes (the tabs replace it).

---

## File structure

| File | Responsibility | Task |
|---|---|---|
| `docs/superpowers/plans/2026-10-25-operator-pages-copy.md` (create) | the copy record, rows `OPS-1` on | 1 |
| `docs/superpowers/plans/LUNA-COPY-BRIEF-OPERATOR-PAGES.md`, `LUNA-COPY-REVIEW-OPERATOR-PAGES.md` (create) | Luna's brief and its answer, unedited | 1 |
| `approved_operator_pages_copy_test.go` (create, repo root) | copy gate and `operatorPagesCopyBuilt` | 1, then every task |
| `internal/console/static/rastrillo/*` (create) | the copies, `LICENSE`, `VERSION` | 2 |
| `internal/console/static/ops.css` (create) | the console's own `co-` rules | 2, 3, 9 |
| `internal/console/assets.go`, `assets_test.go` (create) | embed, hashes, `assetURL`, `handleStatic`; VERSION and hash tests | 2 |
| `internal/console/icons.go` (modify) | Lucide `menu`, `circle-check`, `circle-x`, `info`, `search`, `x` | 2 |
| `internal/console/templates/opshell.html`, `opparts.html` (create) | the layout and the `op_*` partials | 3 |
| `internal/console/opshell.go`, `opparts.go` (create) | `opShell`, `opRail`, `opPage`, partial data types, `opPages`, `opNumber`; `handleOpIndex` | 3 |
| `internal/console/templates/ops_index.html` (create) | the phone index | 3 |
| `internal/console/opshell_test.go` (create) | the shell checks over every operator screen | 3, then every page task |
| `internal/console/opstore.go`, `opstore_test.go` (create) | migration, operator reads, `TouchLastSeen` | 4 |
| `internal/console/store.go` (modify `:551`) | `migrate` calls `migrateOperatorPages` | 4 |
| `internal/console/lastseen.go`, `lastseen_test.go` (create) | `noteSeen` and its call sites | 5 |
| `internal/console/opaudit.go`, `opaudit_test.go` (create) | the six account-level actions | 6 |
| `internal/console/store_gate.go` (modify `:190`), `store_gate_test.go` (modify) | `audit` admits app-less rows under the claim gate | 6A |
| `internal/console/jobs.go`, `jobs_test.go` (create) | the registry, `jobFailed`, labels | 7 |
| `internal/console/alertnow.go`, `alertnow_test.go` (create); `alertwatch.go` (modify) | what is firing now, kept by the watcher | 7A |
| every `Start*` file listed in Task 7 (modify) | each run reports | 7 |
| `internal/console/opboxes.go`, `templates/ops_boxes.html` (create); `templates/fleet.html` (delete) | Boxes | 8 |
| `internal/console/opdashboard.go`, `opdashboard_test.go`, `templates/ops_dashboard.html` (create) | the dashboard | 9 |
| `internal/console/oppeople.go`, `oppeople_test.go`, `templates/ops_people.html` (create) | People and accounts | 10 |
| `internal/console/opactivity.go`, `opactivity_test.go`, `templates/ops_activity.html` (create) | Activity | 11 |
| `templates/store_approvals.html`, `metrics.html`, `economics.html`, `economics_accounts.html`, `architecture.html` (modify) | moved into the shell | 3, 12 |
| `internal/console/server.go` (modify) | registrations near `:1461-1477`, `page` fields, `handleFleet` replaced | 3, 8, 9, 10, 11 |
| `internal/console/opparts_view.go` (create) | `fleetParts`, `handleFleetPart` | 13 |
| `internal/console/opshots_test.go` (create) | opt-in screenshots | 14 |
| `internal/console/testdata/claim-routes.txt`, `claim_invariant_fixtures_test.go`, `claim_invariant_probes_read_test.go` (modify) | route census and probes for each new route | 2, 3, 8, 9, 10, 11, 13 |
| `internal/console/testdata/perf-budgets.txt`, `perfwiring_test.go` (modify) | records for new screens; `consolePerfSkip` covers `/static/` | 2, 8, 9, 13 |

---

### Task 1: Copy record and Luna pass

**Files:**
- Create: `docs/superpowers/plans/2026-10-25-operator-pages-copy.md`
- Create: `approved_operator_pages_copy_test.go`
- Create: `docs/superpowers/plans/LUNA-COPY-BRIEF-OPERATOR-PAGES.md`, `docs/superpowers/plans/LUNA-COPY-REVIEW-OPERATOR-PAGES.md`

**Interfaces:**
- Produces: rows `OPS-1` to `OPS-148`, all `approved`; `var operatorPagesCopyBuilt = []string{}` in the gate (later tasks append the ids they write). Placeholders are `<name>` in the record, and the gate checks the fixed text between them, as the moves gate does.

The record uses the moves record's format (one table per heading; columns id, file, text, status), and the gate reuses `parseCopyTable`, `checkMovesNoEmDash`, `checkRunBuilt` and `checkRunApplied` exactly as `approved_asset_cache_copy_test.go` does; name the helpers `operatorPagesBuiltRows`, `checkOperatorPagesBuilt`, `mustParseOperatorPagesCopyRecord`, with id pattern `^OPS-[0-9]+$`. A page's `<h1>` uses its rail row (OPS-8 to OPS-15), so h1s are not separate rows.

Draft rows (Luna may change any text; ids and files are fixed):

| id | file | draft text |
|---|---|---|
| OPS-1 | `templates/opshell.html` | CARLOS operator |
| OPS-2 | same | Skip to content |
| OPS-3 | same | Menu |
| OPS-4 | same | Back |
| OPS-5 | same | Customer console |
| OPS-6 | same | Sign out |
| OPS-7 | same | Operator pages (the rail's `aria-label`) |
| OPS-8 to OPS-15 | `opshell.go` | Dashboard · People and accounts · Activity · Boxes · Metrics · Storage requests · Economics · Architecture (one row each, in this order) |
| OPS-16 | `templates/ops_index.html` | Pick a page from the list. |
| OPS-17 | `templates/opparts.html` | Search (the search form's screen-reader submit) |
| OPS-18 | same | Clear the search |
| OPS-19 | same | Pages (the pagination's `aria-label`) |
| OPS-20 | `templates/ops_dashboard.html` | Who is using <brand>, what they are doing, and whether everything is running. |
| OPS-21 | `opdashboard.go` | Everything is running. |
| OPS-22 | same | 1 thing needs attention |
| OPS-23 | same | <n> things need attention |
| OPS-24 | same | Box <box> has stopped reporting. |
| OPS-25 | same | The fleet summary is <age> old, so box readings may be out of date. |
| OPS-26 | same | The fleet summary could not be read. |
| OPS-27 | same | <service> is down. |
| OPS-28 | same | <rule> is firing on <box>. |
| OPS-29 | same | 1 storage request is waiting for approval. |
| OPS-30 | same | <n> storage requests are waiting for approval. |
| OPS-31 | same | <job> failed on its last run. |
| OPS-32 | `templates/opparts.html` | Background jobs (heading, and the link label on job items) |
| OPS-33 | `opdashboard.go` | People |
| OPS-34 | same | <n> active in the last 30 days |
| OPS-35 | same | New people this week |
| OPS-36 | same | New accounts this week |
| OPS-37 | same | +<n> on last week |
| OPS-38 | same | −<n> on last week |
| OPS-39 | same | same as last week |
| OPS-40 | same | Apps |
| OPS-41 | same | +<n> this week |
| OPS-42 | same | none new this week |
| OPS-43 | same | Deploys today |
| OPS-44 | same | across 1 app |
| OPS-45 | same | across <n> apps |
| OPS-46 | `templates/ops_dashboard.html` | New people, last 30 days |
| OPS-47 | same | New people per day, last 30 days (the hidden table's caption) |
| OPS-48 | same | Day |
| OPS-49 | same | New people |
| OPS-50 | same | Today (the axis's last label; the first is the date, `2 Jan` format) |
| OPS-51 | same | Newest people |
| OPS-52 | same | All people |
| OPS-53 | `templates/ops_dashboard.html` | Person |
| OPS-54 | same | Account |
| OPS-55 | same | Joined |
| OPS-56 | same | none (no account, no app; the People, Accounts and Activity pages reuse it) |
| OPS-57 | same | Nobody has signed up yet. |
| OPS-58 | same | Latest activity |
| OPS-59 | same | All activity |
| OPS-60 to OPS-63 | same | When · Who · What · App (Activity reuses them) |
| OPS-64 | same | Nothing has happened yet. |
| OPS-65 | `templates/ops_dashboard.html` | All boxes |
| OPS-66 to OPS-69 | same | Box · Status · Region · Load |
| OPS-70 | same | Last report (the dashboard's column; Boxes carries OPS-147) |
| OPS-71 | same | No box has published a reading yet. |
| OPS-72 to OPS-75 | `opdashboard.go` | Healthy · Busy · Silent · Stale |
| OPS-76 | same | unknown (a box with no load word or region) |
| OPS-77 to OPS-79 | `templates/opparts.html` | Job · Last ran · Note |
| OPS-80 to OPS-82 | `jobs.go` | OK · Failed · Not run yet |
| OPS-83 to OPS-102 | `jobs.go` | one label per worker: StartHostReports "Console report", StartAlertWatcher "Alerts", StartGeoipJobs "Location database", PublishMovesConsole "Moves record", StartClaimRecoveryPass "Claim recovery", StartEconomicsPass "Economics", StartInfraPass "Architecture inventory", StartScanPass "Virus scan", StartScanDrain "Virus scan queue", StartExpiryPass "Temporary app expiry", StartPlanLimitsPass "Plan limits", StartPlanGracePass "Plan grace periods", PublishPlansMarker "Plans marker", StartRunSweep "Run cleanup", StartSeedsPass "Seed cleanup", StartRelay "Relay", StartMailEventPush "Email event delivery", StartDoorKeyResign "Door key renewal", ReportApexSquats "Apex name check", LogPlacementDiscrepancies "Placement check" |
| OPS-103 | `templates/ops_people.html` | Everyone who has signed in, and every account. |
| OPS-104 | same | Show (the seg-tabs label) |
| OPS-105 | same | Accounts (the tab; the People tab reuses OPS-33) |
| OPS-106 | same | Search people by address |
| OPS-107 | same | Search accounts by name or id |
| OPS-108 to OPS-110 | same | Active today · Active in the last 7 days · Active in the last 30 days |
| OPS-111 | same | Last seen |
| OPS-112 | same | Accounts (column) |
| OPS-113 | same | not yet |
| OPS-114 to OPS-116 | same | Created · Plan · Members |
| OPS-117 | same | Nobody matches that search. |
| OPS-118 | same | No account matches that search. |
| OPS-119 | `templates/ops_activity.html` | Everything people have done, across every account, newest first. |
| OPS-120 | same | Filter by kind: <kind> |
| OPS-121 to OPS-125 | `opactivity.go` | Everything · Deploys · Sign-ins · Accounts and invites · Other changes |
| OPS-126 | `templates/ops_activity.html` | Showing <account> only. |
| OPS-127 | same | Show every account |
| OPS-128 | same | Newest |
| OPS-129 | same | Older |
| OPS-130 | same | Nothing matches these filters. |
| OPS-131 | `opaudit.go` | Signed in for the first time |
| OPS-132 | same | Signed in |
| OPS-133 | same | Invited <address> |
| OPS-134 | same | Joined <account> from an invitation |
| OPS-135 | same | Created the account <name> |
| OPS-136 | same | Deleted the account <name> |
| OPS-137 | `templates/ops_boxes.html` | Every box, the apps on them, and the platform's background jobs. |
| OPS-138 | `templates/store_approvals.html` | Object storage applications waiting for a decision. |
| OPS-139 | `templates/metrics.html` | How each box is doing, and how fast this console answers. |
| OPS-140 | `templates/economics.html` | What the platform costs and earns. |
| OPS-141 | same | Economics sections (the seg-tabs label) |
| OPS-142 | same | Overview |
| OPS-143 | same | Accounts (the tab) |
| OPS-144 | `templates/economics_accounts.html` | Filter by free tier position: <position> |
| OPS-145 | `templates/architecture.html` | The deployment's parts and how they connect. |
| OPS-146 | `templates/ops_boxes.html` | Memory (the Hosts table's meter column) |
| OPS-147 | same | Last report |
| OPS-148 | `templates/ops_activity.html` | <account> (deleted) (the Activity filter line's name for a deleted account) |

A row's file is where the gate looks for its text; a later page that shows the same words carries them too, unchecked.

- [ ] **Step 1: Write the record** with the rows above as `pending`, one row per id (expand the grouped rows), a placeholder note (`<n>` a whole number of 2 or more where a singular row exists; `<age>` a `humanAge` value; `<brand>` the console's name), and the house rules section copied from `2026-10-24-edge-asset-cache-copy.md`. Header text: where each string shows (an operator-only console; the rail on every page; the dashboard's sections), that strings moved unchanged are not rows, and that OPS-131 to OPS-136 are stored in audit rows at write time.
- [ ] **Step 2: Write the gate** `approved_operator_pages_copy_test.go` with `TestOperatorPagesCopyInventory` (every row parses, ids unique, no em dash in any text, 148 rows) and `TestOperatorPagesCopyBuiltRowsAreApprovedAndPresent` (every id in `operatorPagesCopyBuilt` is `approved` and its fixed text is in its file).
- [ ] **Step 3: Run** `go test . -run 'TestOperatorPagesCopy' -count=1`. Expected: PASS (nothing built).
- [ ] **Step 4: Write the brief** `LUNA-COPY-BRIEF-OPERATOR-PAGES.md`: Paul delegated plan copy; read the record, spec §3.2 to §3.5 and the mockup; house rules (no em dashes, full stop and a lower-case continuation; plain words; neutral names; keep every `<placeholder>`; rail and tab labels stay short nouns; status words stay one word; facts unchanged); flag anything not human text. Output: a table `id | current | new | why`, a flags list, one count line. Commit the record, gate and brief so Luna reviews a fixed commit.
- [ ] **Step 5: Run Luna** from a script file under a scratch dir, with the sandbox off (codex writes under `~/.codex`):

```bash
codex exec -m gpt-5.6-luna -c model_reasoning_effort="medium" -s read-only \
  -c 'sandbox_permissions=["disk-full-read-access"]' \
  -C /home/paulca/amadan.net/carlos/platform/.claude/worktrees/console-ux-perf \
  -o docs/superpowers/plans/LUNA-COPY-REVIEW-OPERATOR-PAGES.md \
  "Read docs/superpowers/plans/LUNA-COPY-BRIEF-OPERATOR-PAGES.md and follow it." </dev/null
```

Expected: the review file exists with a changes table, and its header does not say `reasoning effort: none`.
- [ ] **Step 6: Apply Luna's text verbatim**, mark every row `approved` with "approved by delegation to Luna, 2026-10-25". Rows Luna flags as fact or scope questions go to Paul; only the tasks that write those rows wait.
- [ ] **Step 7: Run the gate**, expected PASS; temporarily set one row `pending` and add its id to `operatorPagesCopyBuilt`, confirm FAIL, revert. Commit, message `operator pages: copy record and Luna pass`.

### Task 2: Rastrillo v0.28.0 copied in, served at hashed URLs

**Files:**
- Create: `internal/console/static/rastrillo/{tokens.css,day.css,shell.css,shell.js,rastrillo.js,LICENSE,VERSION}`, `internal/console/static/ops.css` (a header comment only in this task)
- Create: `internal/console/assets.go`, `internal/console/assets_test.go`
- Modify: `internal/console/server.go` (`"asset": assetURL` in the FuncMap at `:67`; `s.registerRoute("GET /static/{hash}/{file...}", s.handleStatic)` beside `GET /{$}` at `:1447`)
- Modify: `internal/console/icons.go` (six Lucide icons: `menu`, `circle-check`, `circle-x`, `info`, `search`, `x`, vendored as the file's existing ones are)
- Modify: `internal/console/perfwiring_test.go` and plan 1's `consolePerfSkip` (skip paths under `/static/`), `internal/console/testdata/perf-budgets.txt` (`GET /static/{hash}/{file...} skip: static asset, not a screen; perf skips it`)
- Modify: `internal/console/testdata/claim-routes.txt` (`route GET /static/{hash}/{file...}`), `claim_invariant_fixtures_test.go` (`claimRead("public design-system file from the binary; reads nothing")`), `claim_invariant_probes_read_test.go` (`claimPageRead(nil, assetURL("rastrillo/tokens.css"), "--rst-")`)

**Interfaces:**
- Produces:
  - `//go:embed static` `var staticFS embed.FS`
  - `type assetFile struct { Body []byte; Hash, Type string }`; `var assets map[string]assetFile` keyed by the path under `static/` (`"rastrillo/tokens.css"`, `"ops.css"`), built once at package init. `Hash` is the first 12 hex digits of the SHA-256. `Type` by extension: `.css` `text/css; charset=utf-8`, `.js` `text/javascript; charset=utf-8`, otherwise `text/plain; charset=utf-8`.
  - `func assetURL(name string) string`: `"/static/" + Hash + "/" + name`; panics with `console: unknown asset <name>` (a template's call fails the render, which a test sees).
  - `func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request)`: looks `{file...}` up in `assets` only (never joins a filesystem path); unknown is `http.NotFound`. Sets `Content-Type`, `X-Content-Type-Options: nosniff`, and `Cache-Control: public, max-age=31536000, immutable` when `{hash}` equals the file's hash, `no-cache` otherwise; writes the body (HEAD is served by the GET pattern).
  - test-only: `type rastrilloVersion struct { Tag, Commit string; Files []rastrilloFile }`, `type rastrilloFile struct { Name, Source, SHA256 string }`, `func parseRastrilloVersion(r io.Reader) (rastrilloVersion, error)`.

Copy the files exactly:

```bash
R=/home/paulca/amadan.net/rastrillo/rastrillo D=internal/console/static/rastrillo
mkdir -p "$D"
for f in tokens.css themes/day.css shell.css shell.js rastrillo.js; do git -C "$R" show "v0.28.0:ui/$f" > "$D/$(basename "$f")"; done
git -C "$R" show v0.28.0:LICENSE > "$D/LICENSE"
```

`VERSION` (comment lines start `#`):

```
# Rastrillo design-system files, copied unmodified from the tag below.
# Never edit them by hand: re-copy from a tag and update this file.
# Licence: MPL-2.0, see LICENSE. The upstream files carry no per-file header.
tag v0.28.0
commit 58718d8968252ee4eeec4caafdfb14e78b34a688
file tokens.css ui/tokens.css a6e8618148323ab1c38003ff5f20cf7ae3dea4cc17d21ea0402b6adcc8fe894a
file day.css ui/themes/day.css b76151f3ed219c3153f8da589cec527f5a47e56338e7edccad0fa928466c0b1e
file shell.css ui/shell.css 566f7dfb5f3907f12b7de92d133e5430ad4537892e9e55578665a849353fb108
file shell.js ui/shell.js 6fa4c282e48d2c63b30d84ce990bf3b8fbec8a717624e3fafb73e6d3d2ac34d7
file rastrillo.js ui/rastrillo.js 665c4a111d0b11cae7a6f7f5babad81670fd6033d6db96cc6b6bb30a326e23e0
file LICENSE LICENSE 3f3d9e0024b1921b067d6f7f88deb4a60cbe7a78e76c64e3f1d7fc3b779b9d04
```

- [ ] **Step 1: Write the failing tests** in `assets_test.go`:
  - `TestRastrilloCopiesMatchVersion`: parse `static/rastrillo/VERSION`; `Tag == "v0.28.0"`; the set of `Files` names equals the directory's files minus `VERSION`; each file's SHA-256 equals its line. A one-byte edit to any copy fails it (check by hand once).
  - `TestRastrilloCopiesMatchTheTag`: skipped unless `RASTRILLO_REPO` is set; for each line, `git -C $RASTRILLO_REPO show <tag>:<source>` equals the file byte for byte, and `git rev-list -n1 <tag>` equals `Commit`.
  - `TestStaticAssetsAreServedWithLongCache` (on `newConsoleFixture`, signed out): GET `assetURL("rastrillo/tokens.css")` answers 200, `text/css; charset=utf-8`, the immutable `Cache-Control`, `nosniff`, and the file's bytes; the same for `shell.js` with `text/javascript; charset=utf-8`; a HEAD answers 200 with no body.
  - `TestStaticStaleHashServesCurrentWithoutLongCache`: `/static/000000000000/rastrillo/tokens.css` answers 200, the current bytes, `Cache-Control: no-cache`.
  - `TestStaticUnknownFileIs404`: `/static/<hash>/rastrillo/nope.css`, `/static/<hash>/rastrillo/VERSION/x` and `/static/<hash>/server.go` reach `handleStatic` and answer the mux's missing-route 404 body.
  - `TestStaticPathIsCanonicalisedByTheMux`: with the fixture's browser (redirects not followed, `server_test.go:138`), follow the chain one hop at a time: `/static/<hash>/../server.go` answers `301` with `Location: /static/server.go` (ServeMux cleans the path); `/static/server.go` answers `301` with `Location: /static/server.go/` (the mux adds the slash the `{file...}` wildcard needs); `/static/server.go/` reaches `handleStatic` with `{hash}` `server.go` and an empty file and answers the missing-route 404. No hop serves a file. This is separate from `TestStaticUnknownFileIs404`, which covers the lookup's own 404 on paths the mux leaves alone.
  - `TestAssetURLPanicsOnUnknownName`.
  - `TestStaticIsNotMeasured`: after a GET of an asset, no `fx.srv.PerfGroups()` group names `/static/`, and the response has no `Server-Timing`.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestRastrillo|TestStatic|TestAssetURL' -count=1`. Expected: FAIL.
- [ ] **Step 3: Copy the files, write `VERSION`, implement** `assets.go`, the FuncMap entry, the route, the icons and the perf skip. Add the census line, fixture and probe.
- [ ] **Step 4: Run** Step 2's command, `go test ./internal/console/ -run 'TestTemplateIconSlugsAllExist|TestClaimConsoleRouteCensus|TestPerfInventory|TestPerfBudgetsFileParses' -count=1`, `nice -n 19 go test ./internal/console/ -run '^TestClaimConsoleMutationInvariant$' -count=1` (runs the new probe), `RASTRILLO_REPO=/home/paulca/amadan.net/rastrillo/rastrillo go test ./internal/console/ -run TestRastrilloCopiesMatchTheTag -count=1`, and both cross-compiles. Expected: PASS.
- [ ] **Step 5: Commit**, message `console: Rastrillo v0.28.0 stylesheets and shell scripts, copied and served at hashed URLs`.

### Task 3: The operator shell, its partials, the phone index; Storage requests moved in

**Files:**
- Create: `internal/console/templates/opshell.html`, `templates/opparts.html`, `templates/ops_index.html`
- Create: `internal/console/opshell.go`, `internal/console/opparts.go`, `internal/console/opshell_test.go`
- Modify: `internal/console/static/ops.css` (column templates, `[co-note]`, `[co-table]`, the table wrapper)
- Modify: `internal/console/server.go` (`page` gains `Op *opShell`; FuncMap gains `opRail`, `opnum`; `s.registerRoute("GET /fleet/index", s.handleOpIndex)`)
- Modify: `internal/console/storepage.go` (`handleStoreApprovalsPage` builds its page with `opPage`), `templates/store_approvals.html`
- Modify: claim census, fixture (`claimRead("operator section index; reads nothing remote")`) and probe (`claimPageRead(nil, "/fleet/index", "rst-shell-console=\"index\"")`) for `GET /fleet/index`; the `route GET /fleet/store` probe's marker becomes `<h1>` + OPS-13 + `</h1>`

**Interfaces:**
- Consumes: `assetURL`, `icon`, approved OPS-1 to OPS-19, OPS-138.
- Produces:
  - `type opShell struct { Rail, View, Up string; StoreOperator bool }`: `Rail` is the current rail key (`""` on the index), `View` `"page"` or `"index"`, `Up` the back control's target.
  - `type opRailItem struct { Key, Href, Label string; StoreOnly bool }`; `var opRail = []opRailItem{ {"dashboard", "/fleet", OPS-8}, {"people", "/fleet/people", OPS-9}, {"activity", "/fleet/activity", OPS-10}, {"boxes", "/fleet/boxes", OPS-11}, {"metrics", "/fleet/metrics", OPS-12}, {"store", "/fleet/store", OPS-13, StoreOnly: true}, {"economics", "/fleet/economics", OPS-14}, {"architecture", "/fleet/architecture", OPS-15} }`; template func `opRail(op *opShell) []opRailItem` drops `StoreOnly` items unless `op.StoreOperator`.
  - `func (s *Server) opPage(addr, raw, rail string) page`: `Title` is the rail item's label (OPS-7 when `rail` is `""`, the index), `Address`, `CSRF`, `Op: &opShell{Rail: rail, View: "page", Up: "/fleet/index#nav-" + rail, StoreOperator: s.storeOperator(addr)}`.
  - `func (s *Server) handleOpIndex(w http.ResponseWriter, r *http.Request)`: `operatorOnly`, then `ops_index` with `View: "index"`.
  - partial data in `opparts.go`: `opHeader{Title, Sub string}`, `opPill{Label, Tone string}`, `opStat{Label, Value, Delta, Tone, Note string; Lead bool}`, `opEmpty{Title, Body string}`, `opMeter{Percent int; Text string}`, `opTab{Label, Href string; Current bool}`, `opTabs{Label string; Items []opTab}`, `opDropdown{Label, Aria string; Items []opTab}`, `opListBar{Action, Query, Placeholder, ClearHref string; Hidden [][2]string; Filter *opDropdown}`, `opPageItem{Label, Href string; Current, Disabled, Gap bool}`, `opPager{Label string; Items []opPageItem}`.
  - `func opPages(path string, q url.Values, page, pages int) []opPageItem`: first, last, current ± 2, a `Gap` between runs; each `Href` is `path` with `q` plus `page=<n>` (page 1 omits it). `func opNumber(n int) string`: thousands with commas (`1,214`).
  - partials in `opparts.html`, each one v0.28.0's `ui/partials/<name>.html` markup with `{{T …}}` replaced by the approved rows, `{{number}}` by preformatted strings and `{{icon}}` by the console's `icon`: `op_page_header` (`page-header`), `op_status` (`status-pill`), `op_stat` (`stat`), `op_empty` (`empty-state`, no CTA), `op_meter` (`meter`), `op_seg_tabs` (`seg-tabs`), `op_dropdown` (`dropdown`), `op_list_bar` (`list-bar` with `list-bar-search` inlined), `op_pagination` (`pagination`). Task 7 adds `op_jobs`.
  - test-only in `opshell_test.go`: `func signInOperator(t *testing.T, fx *consoleFixture) *http.Client` (`signInPaul`, `SetOperator(true)`, `fx.srv.cfg.StoreOperators = []string{"paul@keymail.dev"}` as `storepage_test.go:197` does); `func operatorScreens(fx *consoleFixture) []string`: every path from plan 1's `perfInventory(fx.srv.claimEntries.snapshot())` under `/fleet` with no path parameter, minus screens with a `skip:` record; `var opShellPending = map[string]bool{"/fleet": true, "/fleet/metrics": true, "/fleet/economics": true, "/fleet/economics/accounts": true, "/fleet/architecture": true}` (later tasks delete entries; Task 12 leaves it empty and Tasks 8 to 11 never add to it); `func opRailKeyFor(path string) string` (the longest `opRail` `Href` that prefixes `path`; `/fleet/index` is `""`); `func assertOpShell(t *testing.T, path, body string)`.

`op_top` is v0.28.0's `ui/layouts/console.html` ported by hand, in the same DOM order: `<!doctype html><html lang="en" dir="ltr">`, `<title>{{.Title}} · OPS-1</title>`, `<link>`s to `asset "rastrillo/tokens.css"`, `"rastrillo/day.css"`, `"rastrillo/shell.css"`, `"ops.css"`; `<script defer src=rastrillo.js>`, `<script defer blocking="render" src=shell.js>`; `<div rst-shell-console="{{.Op.View}}">`, the skip link (OPS-2), the bar with `<h1 rst-shell-title>` only when `.Op.View` is `index`, the brand link (OPS-1, `href="/fleet"`), the `rst-shell-menu` disclosure (OPS-3 with `icon "menu"`, the profile avatar placeholder and `.Address`), the tail with `rst-shell-who` (`.Address`) and the `rst-shell-account` dropdown whose summary is `.Address` and whose menu holds `<a href="/">OPS-5</a>` and a POST form to `/auth/signout` carrying `.CSRF` with a `<button type="submit">OPS-6</button>`; the back strip `<a href="{{.Op.Up}}" rel="up">OPS-4</a>`; the rail `<nav rst-shell-nav aria-label="OPS-7">` with one `<a id="nav-<key>" href>` per `opRail .Op` item, `aria-current="page"` on the one whose key is `.Op.Rail`; then `<main rst-shell-main id="main"><div rst-page>`. `op_bottom` closes them, puts today's footer line (moved verbatim from `layout.html:598`) in `<footer rst-shell-foot>`, and closes the document. Neither includes anything from `layout.html`. The account menu's form reuses the gate the customer header's sign-out form uses; nothing about sign-out changes. *(My call: the shell's per-page blocks become `opShell` fields because one shared template set cannot redefine a block per page.)*

`store_approvals.html` becomes `{{define "store_approvals"}}{{template "op_top" .}}{{template "op_page_header" (opHeader OPS-13, OPS-138)}}…{{template "op_bottom" .}}{{end}}`: its counts and paragraphs move verbatim into an `rst-card`; each application is an `rst-card` section with the existing `<h2>`; Approve is `rst-btn="primary"`, Decline `rst-btn="danger"` (check the attribute value in `tokens.css`), the reason input `rst-input`; the "Fleet status" link at `:3` goes (the rail replaces it); the empty state is `op_empty` with the existing sentence. The page's `Title` comes from `opPage`.

- [ ] **Step 1: Write the failing tests** in `opshell_test.go`:
  - `TestEveryOperatorPageRendersInTheShell`: as an operator and store operator, for each path in `operatorScreens(fx)` not in `opShellPending`, GET answers 200 and `assertOpShell` holds: the body contains `<div rst-shell-console="page">` (`"index"` for `/fleet/index`); exactly one `<h1` (count with `strings.Count`); the rail's links are the eight `opRail` hrefs in order, and exactly one `aria-current="page"` inside `<nav rst-shell-nav`, on `opRailKeyFor(path)`'s link (none on the index); no match for `(?i)\sstyle\s*=` and no `<style`; every `<link` and `<script` URL starts `/static/` and includes the tokens, day and shell stylesheets; no `data-poll`; no `rst-shell-console` duplicate.
  - `TestOperatorShellPendingShrinks`: every key of `opShellPending` is an operator screen (no stale entry).
  - `TestRailHidesStorageFromOtherOperators`: an operator not on `StoreOperators` sees seven rail links and no `/fleet/store`.
  - `TestOperatorGateUnchangedOnEveryOperatorPage`: for each operator screen (pending ones too), signed out and signed in as a non-operator, with and without a query string (`?q=x&page=2`), the status and body equal those of `/this-route-does-not-exist`.
  - `TestOperatorShellAccountMenu`: `/fleet/index` holds a link to `/` with OPS-5 and a POST form to `/auth/signout` with the session's CSRF and OPS-6; the back strip on `/fleet/store` links `/fleet/index#nav-store`; the rail link for Storage requests has `id="nav-store"`.
  - `TestCustomerPagesKeepTheirLayout`: as Paul, `/a/<sqid>/` and `/apps/kass` contain the customer `<header>` and `:root {` and contain no `rst-shell-console` and no `/static/`.
  - `TestOpPagesWindow` (not acceptance): `opPages("/fleet/people", url.Values{"q": {"a"}}, 6, 12)` gives labels `1, gap, 4, 5, 6, 7, 8, gap, 12`, current 6, and `Href` of 4 is `/fleet/people?page=4&q=a`; page 1's `Href` has no `page`. `opNumber(1214) == "1,214"`, `opNumber(7) == "7"`.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestEveryOperatorPage|TestOperatorShell|TestRailHides|TestOperatorGate|TestCustomerPagesKeep|TestOpPagesWindow|TestStoreQueue|TestStoreBucketCount|TestStoreApprovalReplay' -count=1`. Expected: the new tests FAIL.
- [ ] **Step 3: Implement** the files above; add OPS-1 to OPS-19 and OPS-138 to `operatorPagesCopyBuilt`. Update `storepage_test.go`'s assertions that read the old heading or the `Fleet status` link.
- [ ] **Step 4: Run** Step 2's command, `go test . -run TestOperatorPagesCopy -count=1`, `go test ./internal/console/ -run 'TestClaimConsoleRouteCensus|TestTemplateIconSlugsAllExist' -count=1`, `nice -n 19 go test ./internal/console/ -run '^TestClaimConsoleMutationInvariant$' -count=1` (runs the new probes), and the walk `go test ./internal/console/ -run TestConsoleScreensMeetTheBudget -count=1` (`/fleet/index` makes zero remote calls). Expected: PASS.
- [ ] **Step 5: Commit**, message `console: the operator shell on Rastrillo's console layout; the phone index; Storage requests moved in`.

### Task 4: Console store: last seen, audit indexes, operator reads

**Files:**
- Create: `internal/console/opstore.go`, `internal/console/opstore_test.go`
- Modify: `internal/console/store.go:551` (`migrate`'s last line becomes `if err := s.migratePlanGrace(); err != nil { return err }; return s.migrateOperatorPages()`)

**Interfaces:**
- Produces:
  - `func (s *Store) migrateOperatorPages() error`: `ALTER TABLE users ADD COLUMN last_seen INTEGER NOT NULL DEFAULT 0;` (a "duplicate column" error is swallowed, as the ALTER list does), `CREATE INDEX IF NOT EXISTS audit_by_time ON audit (created_at);`, `CREATE INDEX IF NOT EXISTS audit_by_account ON audit (account_id, id);`, `CREATE INDEX IF NOT EXISTS sessions_by_time ON sessions (created_at, address);`, `CREATE INDEX IF NOT EXISTS users_by_created ON users (created_at);`, `CREATE INDEX IF NOT EXISTS users_by_last_seen ON users (last_seen);`, `CREATE INDEX IF NOT EXISTS memberships_by_address ON memberships (address, added_at);`, `CREATE INDEX IF NOT EXISTS apps_by_creator ON apps (created_by);`, `CREATE INDEX IF NOT EXISTS audit_by_action ON audit (action, id);`.
  - `type OperatorAccount struct { ID int64; Sqid, Name string; Deleted bool }`; `func (s *Store) OperatorAccountBySqid(sqid string) (*OperatorAccount, error)`: the account row whatever its `deleted_at` (nil when there is no row). Operator pages only: its doc comment says it must never back a member-facing lookup, which keeps using `AccountBySqid` and its tombstone exclusion (`store.go:1068`).
  - `func (s *Store) TouchLastSeen(address string, now time.Time) error`: `UPDATE users SET last_seen = ? WHERE address = ? AND last_seen < ?` (never moves backwards; no row, no insert).
  - `type OperatorCounts struct { People, Active30, Active7, ActiveToday, NewPeople7, NewPeoplePrev7, NewAccounts7, NewAccountsPrev7, Apps, NewApps7, DeploysToday, DeployApps int }`; `func (s *Store) OperatorCounts(now time.Time) (OperatorCounts, error)` with the windows from "Decisions" (active, set-based, never a correlated subquery: `SELECT COUNT(*) FROM (SELECT address FROM users WHERE last_seen >= ?1 UNION SELECT address FROM sessions WHERE created_at >= ?1)`, served by `users_by_last_seen` and the covering `sessions_by_time`; deploys: `audit.created_at >= <UTC midnight> AND action IN deployActions`, `DeployApps` = distinct `(account_id, app)` among them).
  - `var deployActions = []string{"promote", "rollback"}` (check both strings against the `Action:` values in `server.go` and `apicli.go` before writing them).
  - `type DayCount struct { Day time.Time; N int }`; `func (s *Store) NewPeoplePerDay(now time.Time, days int) ([]DayCount, error)`: `days` entries, oldest first, the last one today (UTC), zero-filled; rows created after `now` are not counted.
  - Every statement these methods run is a package-level constant (`opSQLPeopleTotal`, `opSQLActive`, `opSQLNewPeople`, `opSQLNewAccounts`, `opSQLApps`, `opSQLDeploys`, `opSQLPerDay`, `opSQLNewestPeople`, `opSQLPeoplePage`, `opSQLAccountsPage`, `opSQLFeed…` for each filter shape) so the plan witness below can `EXPLAIN QUERY PLAN` exactly what runs. The per-person columns of `NewestPeople` and `PeoplePage` (accounts, first account, apps) are computed only for the page's rows: the `LIMIT`/`OFFSET` is applied in an inner query over `users`, and the outer query looks each row up through `memberships_by_address` and `apps_by_creator`.
  - `type PersonRow struct { Address string; Joined, LastSeen time.Time; Accounts int; FirstAccount string; Apps int }` (`LastSeen` zero when never seen; `FirstAccount` `""` when none); `func (s *Store) NewestPeople(limit int) ([]PersonRow, error)` (newest `created_at` first, ties by address); `func (s *Store) PeoplePage(q string, offset, limit int) ([]PersonRow, int, error)` (filtered by address `LIKE` with `ESCAPE '\'`, `%`, `_` and `\` escaped; newest first; returns the filtered total).
  - `type AccountRow struct { ID int64; Sqid, Name, Plan string; Created time.Time; Apps, Members int }`; `func (s *Store) AccountsPage(q string, offset, limit int) ([]AccountRow, int, error)` (live accounts, `name` or `sqid` matching literally, newest first; `Plan` from `account_plans.plan`, `""` when none).
  - `type ActivityFilter struct { AccountID int64; Actions, Exclude []string }` (`AccountID` 0 means every account, and `-1` means "an account matched nothing", which answers no rows without a query); `type FeedRow struct { ID int64; At time.Time; Address, AccountName, AccountSqid, App, Action, Detail string }`; `func (s *Store) ActivityFeed(f ActivityFilter, beforeID int64, limit int) ([]FeedRow, error)` (`ORDER BY audit.id DESC`, `id < beforeID` when `beforeID > 0`, `LEFT JOIN accounts` for name and sqid, deleted accounts included). Its shapes, each a constant: no filter walks `audit` by primary key newest first and stops at `limit`; `AccountID` alone walks `audit_by_account`; `Actions` runs one `WHERE action = ? AND id < ? ORDER BY id DESC LIMIT ?` per action through `audit_by_action` and merges the at most `limit × len(Actions)` rows in Go, newest first, cut to `limit` (so a rare kind never walks the whole table and no query sorts); `Actions` with `AccountID` runs the per-account walk with the action test in the row; `Exclude` (the `other` kind, most rows) walks by primary key with the exclusion in the row.

Every method is a read on `s.db` except `TouchLastSeen`, which writes `users`, a NonApp table (`store_gate.go:204`), so it needs no claim SQL adapter and passes the gate on a host-claim console. No method reaches a raw handle, so `TestClaimSQLSeamCallers` is unaffected. *(My call: new reads go in their own file with their own migration, "for the same reason" the other features' tables do, `store.go:524-551`.)*

- [ ] **Step 1: Write the failing tests** in `opstore_test.go`, each on a store from `Open(filepath.Join(t.TempDir(), "console.db"))` with rows written through the existing methods at fixed times (`now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)`): `EnsureUser`, `CreateSessionMethod`, `CreateAccount`, `AddMember`, `DeleteAccount`, `RecordActivity`, `RecordEvent`, `SetAlertSeen` (or whatever writes `alert_seen`, `store.go:2277`), and the app-claim method the fixtures use.
  - `TestMigrateOperatorPagesIsIdempotent`: `Open` twice on one path; `PRAGMA index_list` names all eight new indexes on their tables; `users` has `last_seen`.
  - `TestOperatorQueryPlans` (the witness): on a store migrated by `Open`, `EXPLAIN QUERY PLAN` of every `opSQL…` constant with representative arguments, checked against that query's own intended access pattern, written as a table `opQueryPlans` (`name`, the constant, its args, the plan lines that must appear, the lines that must not). Every query forbids `CORRELATED` and `USE TEMP B-TREE FOR ORDER BY`; beyond that each states its pattern:
    - `opSQLPeopleTotal` (`COUNT(*) FROM users`): a total-count scan, `SCAN users USING COVERING INDEX …`.
    - `opSQLActive`: `SEARCH users USING … INDEX users_by_last_seen` and `SEARCH sessions USING COVERING INDEX sessions_by_time`, combined by the `UNION` (its `USE TEMP B-TREE FOR UNION` is allowed: it holds only addresses in the window).
    - `opSQLNewPeople`, `opSQLPerDay`: `SEARCH users USING COVERING INDEX users_by_created`.
    - `opSQLNewestPeople` and `opSQLPeoplePage` with no search: a bounded ordered scan, `SCAN users USING INDEX users_by_created` stopped by `LIMIT`/`OFFSET`, with the per-row `SEARCH memberships USING INDEX memberships_by_address` and `SEARCH apps USING INDEX apps_by_creator`; with a search, `SCAN users` (a `LIKE '%q%'` cannot use an index).
    - `opSQLDeploys`: `SEARCH audit USING INDEX audit_by_time`.
    - `opSQLFeedAll`: a bounded ordered scan, `SCAN audit` (by primary key, newest first, stopped by `LIMIT`); `opSQLFeedBefore`: `SEARCH audit USING INTEGER PRIMARY KEY (rowid<?)`; `opSQLFeedAccount`: `SEARCH audit USING INDEX audit_by_account`; `opSQLFeedAction`: `SEARCH audit USING INDEX audit_by_action (action=? AND rowid<?)`; `opSQLFeedOther`: `SCAN audit` as for all.
    - `opSQLApps`, `opSQLAccountsPage`: scans of `accounts`, `apps`, `memberships` and `account_plans` are allowed, bounded by the number of accounts and apps.
    The pattern check is shown to bite twice, by hand, once each: dropping `sessions_by_time` turns `opSQLActive`'s sessions line into `SCAN sessions` and fails; rewriting `opSQLActive` in the earlier per-user `EXISTS` form fails on `CORRELATED SCALAR SUBQUERY`.
  - `TestOperatorCountsAtScale`: a store with 20,000 users, 60,000 sessions over 30 days, 2,000 accounts, 8,000 apps and 200,000 audit rows (inserted in one transaction through a test helper); `OperatorCounts`, `NewPeoplePerDay`, `NewestPeople`, the first `PeoplePage` and each feed kind's first page (with and without an account filter, and with a rare kind of 50 rows among the 200,000) are timed; each is printed, and under `CI` each must finish within 20 ms. Not parallel; listed in `.amadan/test-weights.tsv` if it takes a second or more.
  - `TestTouchLastSeenNeverMovesBack`: touch at `now`, then at `now-1h`: `last_seen` stays `now`; a touch for an unknown address inserts nothing.
  - `TestOperatorCountsWindows`: users created at `now-1h`, `now-6d`, `now-8d`, `now-13d`, `now-20d`; accounts at `now-2d`, `now-10d`; apps (one deleted); audit `promote` rows today for two apps and one yesterday; `last_seen` for two people and a session at `now-3d` for a third → `People 5`, `NewPeople7 2`, `NewPeoplePrev7 2`, `NewAccounts7 1`, `NewAccountsPrev7 1`, `Active30 3`, `DeploysToday 2`, `DeployApps 2`, `Apps` excludes the deleted one.
  - `TestNewPeoplePerDayFillsZeroDaysAndIgnoresFuture`: three users today, one 29 days ago, none between, one at `now+1h`: 30 entries, `[0].N == 1`, `[29].N == 3`, every other `N == 0`, `[29].Day` is 2026-10-25 UTC midnight.
  - `TestNewestPeopleAndPeoplePage`: `NewestPeople(2)` is the two newest; `PeoplePage("", 0, 2)` has total 5; `PeoplePage("exam", 0, 50)` matches `ann@example.com` only.
  - `TestPeopleAndAccountsSearchIsLiteral` (Review Focus 2): with people `a%b@example.com`, `ab@example.com`, `o'brien@example.com`: `q = "%"` matches only the first; `q = "_"` none; `q = "o'brien"` one; a 2,000-character `q` none and no error. The same for `AccountsPage` with an account named `50% off`.
  - `TestOperatorReadsSurviveMissingAndDeletedAccounts` (Review Focus 4): a person with no membership (`Accounts 0`, `FirstAccount ""`); a person whose only account is deleted (`FirstAccount ""`, still counted in `People`); an audit row with `account_id 0` and one of a deleted account both appear in `ActivityFeed` with `AccountName` `""` and the deleted name respectively.
  - `TestActivityFeedFiltersAndPages`: 120 rows across two accounts and three actions; `ActivityFeed({}, 0, 50)` is ids 120 to 71; `beforeID 71` continues at 70; `{AccountID: a}` only `a`'s; `{Actions: deployActions}` only those; `{Exclude: …}` none of them; `{AccountID: -1}` none.
  - `TestGatedStoreOpensWithTheNewSchema`: `newClaimCase(t)` opens; `cx.st.TouchLastSeen(claimFxOwner, time.Now())` succeeds.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestMigrateOperatorPages|TestOperatorQueryPlans|TestOperatorCountsAtScale|TestTouchLastSeen|TestOperatorCounts|TestNewPeoplePerDay|TestNewestPeople|TestPeopleAndAccountsSearch|TestOperatorReadsSurvive|TestActivityFeed|TestGatedStoreOpens' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement** `opstore.go` and the one-line `migrate` change.
- [ ] **Step 4: Run** Step 2's command and the store's own guards: `go test ./internal/console/ -run 'TestClaimSQL|TestStore|TestMigrate|Census' -count=1`. Expected: PASS.
- [ ] **Step 5: Commit**, message `console store: users.last_seen, audit indexes, and the operator pages' reads`.

### Task 5: Last seen, at most once an hour per person

**Files:**
- Create: `internal/console/lastseen.go`, `internal/console/lastseen_test.go`
- Modify: `internal/console/server.go:2236-2246` (`session`), `internal/console/authcli.go:441-470` (`cliRoute`) and `:1223-1230` (`cliUser`), `internal/console/emailsignin.go:258-275` (`finishSignin`)

**Interfaces:**
- Consumes: `Store.TouchLastSeen`.
- Produces: `const lastSeenEvery = time.Hour`; `Server.seenMu sync.Mutex` and `Server.seen map[string]time.Time` (address → when its current hour was reserved; made in `NewServer`); `Server.lastSeenWrites atomic.Int64` (write attempts, read by tests and by nothing else); `func (s *Server) reserveSeen(addr string, now time.Time) bool`: under `seenMu`, false when `seen[addr]` is within `lastSeenEvery` of `now`, otherwise sets `seen[addr] = now` and returns true; `func (s *Server) noteSeen(addr string, now time.Time)`: when `reserveSeen` is true, increments `lastSeenWrites` and calls `TouchLastSeen` outside the lock, logging a failure (`console: last seen %s: %v`) and keeping the reservation, so a failing database is retried an hour later, not on every request.

Call sites: `session()` after `SessionAddress` succeeds; `cliRoute` after `CLIPrincipal` succeeds and only when `p.Kind == PrincipalUser`; `cliUser` after `CLITokenAddress` succeeds; `finishSignin` after `CreateSessionMethod` succeeds (with its `now`). Synchronous: one indexed `UPDATE` per person per hour. *(My call: CLI use counts as being active; service credentials do not, since they are not people.)*

- [ ] **Step 1: Write the failing tests** on `newConsoleFixture`:
  - `TestLastSeenIsWrittenOncePerHour`: Paul signs in (`lastSeenWrites` 1, `last_seen` set); ten GETs of `/apps/kass` leave `lastSeenWrites` at 1; after setting `fx.srv.seen[addr]` to `time.Now().Add(-61*time.Minute)` under `seenMu`, one more GET makes it 2 and moves `last_seen`.
  - `TestLastSeenReservationIsAtomic`: with the reservation expired as above, 64 concurrent GETs of `/apps/kass` (one `sync.WaitGroup`, a start barrier) raise `lastSeenWrites` by exactly 1; and 64 goroutines calling `fx.srv.noteSeen(addr, now)` directly with one `now` after expiry raise it by exactly 1. Run with `-race`.
  - `TestLastSeenFromTheCLI`: a request through a CLI door with Paul's CLI token writes it; a service credential's request does not create or move anyone's `last_seen`.
  - `TestLastSeenWithNoUserRowIsHarmless`: delete Paul's `users` row through a test query on `fx.st`, clear `fx.srv.seen` under `seenMu`, GET `/apps/kass`: the page answers as it does today, no `users` row is created, and the next GET within the hour leaves `lastSeenWrites` unchanged.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestLastSeen' -count=1 -race`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** Step 2's command and `go test ./internal/console/ -run 'TestConsoleE2E|NonMember|CSRF|TestAuthCLIFamily|TestEveryCLIDoorNamesItsRoles|TestEmailSignin' -count=1`. Expected: PASS.
- [ ] **Step 5: Commit**, message `console: remember when each person was last seen, at most once an hour`.

### Task 6: Account-level activity rows

**Files:**
- Create: `internal/console/opaudit.go`, `internal/console/opaudit_test.go`
- Modify: `internal/console/emailsignin.go` (`finishSignin`), `internal/console/server.go:2382-2400` (`mintAccount`), `:2628` (invite sent), `:2836` (invite accepted), `internal/console/ownership.go:168` (account deleted)

**Interfaces:**
- Consumes: `Store.RecordActivity`, approved OPS-131 to OPS-136.
- Produces:
  - `const ( auditFirstSignin = "first-signin"; auditSignin = "signin"; auditInviteSent = "invite-sent"; auditInviteAccepted = "invite-accepted"; auditAccountCreated = "account-created"; auditAccountDeleted = "account-deleted" )` and `var accountAuditActions = []string{…all six}` (Task 11's kinds read it).
  - `func (s *Server) auditAccount(accountID int64, addr string, a Activity)`: `RecordActivity(accountID, "", addr, a, time.Now())` on every console, logging a failure (`console: account audit %s: %v`) and never failing the action. (`withAutoAppSQL` already calls straight through for `app == ""`, `claim_sql_auto.go:15`; on a host-claim console the insert is admitted by Task 6A's gate rule.)

Where each is recorded, after the action has succeeded and before the response:

| action | site | account_id | Activity |
|---|---|---|---|
| `first-signin` | `finishSignin`, when `EnsureUser` reported `created` | 0 | Detail OPS-131 |
| `signin` | `finishSignin`, otherwise | 0 | Detail OPS-132 |
| `invite-sent` | after `CreateInvite` returns a token (`server.go:2628`) | the account | TargetType `person`, Target the invitee, Detail OPS-133 |
| `invite-accepted` | after `AcceptInvite` succeeds (`server.go:2836`) | the accepted account | TargetType `account`, Target its sqid, Detail OPS-134 |
| `account-created` | after `CreateAccount` succeeds in `mintAccount` (covers the browser, the CLI and first sign-in) | the new id | TargetType `account`, Target the sqid, Detail OPS-135 |
| `account-deleted` | after `DeleteAccount` succeeds (`ownership.go:168`) | the account | TargetType `account`, Target the sqid, Detail OPS-136 |

The `app` column is `""`, so these rows never show on any app's Activity tab (`Events` filters by app). Until Task 6A lands (the next commit on this branch), a host-claim console refuses the insert and logs it; nothing else differs.

- [ ] **Step 1: Write the failing tests:**
  - `TestFirstSignInThenSignInAreRecorded`: a new address signs up (`signUp` helper): one `first-signin` row with `app ""` and `account_id 0`; signing out and in again adds one `signin`; and the account minted at landing adds one `account-created` row naming its sqid.
  - `TestInviteSentAndAcceptedAreRecorded`: Paul invites `ann@example.com` to `ops`; ann accepts; the rows carry `ops`'s id, `Detail` OPS-133 with `ann@example.com` and OPS-134 with the account name.
  - `TestAccountDeletedIsRecorded`: delete a second, empty account through its settings door (with its confirmation): one `account-deleted` row.
  - `TestRefusedActionsRecordNothing`: an invite refused by the rate limit, an `AcceptInvite` of an unknown token, and a delete refused for a non-owner write no row.
  - `TestAccountActivityNeverShowsOnAnAppTab`: after the rows above, `/apps/kass/activity` shows none of OPS-131 to OPS-136.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestFirstSignIn|TestInviteSentAndAccepted|TestAccountDeletedIsRecorded|TestRefusedActionsRecordNothing|TestAccountActivityNever' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement**; add OPS-131 to OPS-136 to `operatorPagesCopyBuilt`.
- [ ] **Step 4: Run** Step 2's command, `go test . -run TestOperatorPagesCopy -count=1`, `go test ./internal/console/ -run 'TestInvite|TestTeam|TestDeleteAccount|TestEmailSignin|TestCallback|TestActivityTab' -count=1`. Expected: PASS.
- [ ] **Step 5: Commit**, message `console: account-level activity: sign-ins, invites, accounts created and deleted`.

### Task 6A: The claim gate admits account-level audit rows, with its gate review

**Files:**
- Modify: `internal/console/store_gate.go:190` (`"audit": {Account: "account_id", App: "app", FreeWhenNoApp: true}`, with a comment giving the reason: account-level rows name no app incarnation, so no app permit can cover them; the rows are the operator's activity record of sign-ins, invites and accounts)
- Modify: `internal/console/store_gate_test.go` (the tests below), `internal/console/opaudit_test.go`

**Interfaces:**
- Consumes: the gate's `FreeWhenNoApp` (`store_gate.go:141-144`, `:535-541`), `newClaimCase`, Task 6's `auditAccount`.
- Produces: no new type or function. The gate's classification of `audit` changes in one field; every other table, the permit table, the triggers' generation and `withClaimSQL` are untouched. `claimProbeAllSQL` (`claim_probe_all_apps_test.go:57`) already leaves app-less rows of a `FreeWhenNoApp` table out of its digests, so a read probe that signs someone in still sees no app's rows change.

- [ ] **Step 1: Write the failing tests** (in `store_gate_test.go`, beside `TestClaimSQLUnauthorizedWritesDenied`, on the armed store those tests use):
  - `TestClaimSQLAuditAdmitsAppLessRows`: with no permit, `RecordActivity(0, "", addr, Activity{Action: "signin"}, now)` and `RecordActivity(acct, "", …)` succeed.
  - `TestClaimSQLAuditStillGatesAppRows`: with no permit, an insert with app `kass`, with app `account` (`accountAuditSubject`) and with app `(service credentials)` are each refused with `claimDenyMessage`, exactly as before the change.
  - `TestClaimSQLAuditCannotMoveRowsAcrossTheLine`: with no permit, an `UPDATE audit SET app = 'kass'` of an app-less row is refused (NEW is checked); an `UPDATE audit SET app = ''` of a `kass` row is refused (OLD is checked); a `DELETE` of a `kass` row is refused.
  - `TestAccountActivityRecordedUnderClaimGate` (in `opaudit_test.go`, production wiring): on `newClaimCase`, a sign-in succeeds and writes one `first-signin` (or `signin`) row with `app ""`; an invite through the browser door writes `invite-sent`.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestClaimSQLAudit|TestAccountActivityRecordedUnderClaimGate' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement** the one-field change and its comment.
- [ ] **Step 4: Run** Step 2's command, the gate's own suite `go test ./internal/console/ -run 'TestClaimSQL|TestClaimProbe|TestClaimConsoleRouteCensus' -count=1`, and `nice -n 19 go test ./internal/console/ -run '^TestClaimConsoleMutationInvariant$' -count=1`. Expected: PASS.
- [ ] **Step 5: Gate review.** Run `make census-card` and record any unit it names in Task 15's CLAIMS. Give an independent reviewer of the other model family (Astra) the diff of `store_gate.go` and these tests against the task's base, with this brief: does admitting `app = ''` rows of `audit` without a permit let any request, tenant, app or box agent change, hide or forge a row that an app permit, a purge or a restore relies on; can an app-less row be turned into an app row, or the reverse, without a permit; is any existing refusal weakened. Record the verdict on #280 with the reviewer, the tip and the lines read. An escalation goes to Paul as a decision, and Task 6A's commit waits for it (the rest of the plan does not). Then commit, message `claim gate: audit admits account-level rows (app ''), as cli_tokens does; reviewed on #280`.

### Task 7: Background job registry

**Files:**
- Create: `internal/console/jobs.go`, `internal/console/jobs_test.go`
- Modify: `internal/console/templates/opparts.html` (`op_jobs`), `internal/console/static/ops.css` (`.co-jobs`, the mockup's `--rst-cols` for the jobs grid)
- Modify: `internal/console/claim_workers.go` (declare each worker; `RunClaimWorker` reports exit), `internal/console/server.go` (`Server.jobs`, set in `NewServer` before `registerClaimWorkers`)
- Modify each pass loop: `alertwatch.go:48`, `apidoorkeys.go:350`, `apex.go:251`, `hostclaimops.go:39`, `infrapass.go:49`, `planlimits.go:22`, `plansmarker.go:23`, `economicspass.go:39`, `expirypass.go:27`, `seedsweep.go:65`, `hostreports.go:68-80`, `runsweep.go:39`, `plangracepass.go:24`, `scanpass.go:37`, `relayops.go:275`, `regiondrift.go:23`, `scandrain.go:52`, `mailpush.go:680`, `server.go:1701` (`publishMovesConsoleWorker` in `claim_workers.go`), `server.go:1724`

**Interfaces:**
- Consumes: approved OPS-32, OPS-67, OPS-77 to OPS-102.
- Produces:
  - the partial `op_jobs` (data `[]opJobRow`): `<div rst-box-head id="jobs"><h2>OPS-32</h2></div>`, then `<div rst-card class="co-jobs">` with a head row of OPS-77, OPS-67, OPS-78, OPS-79 and one `rst-lrow` per job (label, `op_status`, `ago` with `fmtTime` as the `title`, note).
  - `type jobRegistry struct { … }`, `func newJobRegistry(now func() time.Time) *jobRegistry`
  - `func (j *jobRegistry) declare(name string)`, `func (j *jobRegistry) exited(name string)` (a job with no run recorded is marked not configured and drops out of `Snapshot`)
  - `func (j *jobRegistry) Run(ctx context.Context, name string, pass func(context.Context) error) error`: records start, runs `pass` with a run handle on `ctx`, records finish and the error (`pass`'s, else the first one `jobFailed` recorded), returns that error. An undeclared name is recorded too (never a panic: a panic in a pass goroutine would take the console down); the census test below keeps names right.
  - `func jobFailed(ctx context.Context, err error)`: records `err` on the run carried by `ctx` if it is the run's first; a no-op with no run or a nil error.
  - `type JobState int; const (JobNotRun JobState = iota; JobOK; JobFailed)`; `type JobStatus struct { Name string; State JobState; LastRan time.Time; Err string }`; `func (j *jobRegistry) Snapshot() []JobStatus` (configured jobs only; `LastRan` is the last finish)
  - `var jobLabels map[string]string` (OPS-83 to OPS-102, keyed by worker name); `type opJobRow struct { Label string; Status opPill; LastRan time.Time; Note string }`; `func opJobRows(snap []JobStatus) []opJobRow`: sorted by label; OK positive, Failed negative, Not run yet neutral; `Note` is the error's first line, trimmed and capped at 160 runes with `…` (html/template escapes it).

Each loop wraps one pass in `s.jobs.Run` with its worker name as a string literal, keeping its existing log line:

- returns an error: `if err := s.jobs.Run(ctx, "StartAlertWatcher", s.alertPass); err != nil { log.Printf(…as today…) }` (adapt to each pass's signature with a closure: `economicsPass(ctx, time.Now())`, `mailPushPass(ctx, time.Now)`, `RunClaimRecoveryPass`, `infraPass`, `scanPass`, `relayReconcile` inside the lease branch only, the host report and its put in `runHostReports`, one drain tick in `StartScanDrain`, one attempt of `publishPlansMarkerOnce` (false is a failure: `errors.New("plans marker not published")`), `PublishMovesConsole`).
- returns nothing: `_ = s.jobs.Run(ctx, "StartExpiryPass", func(ctx context.Context) error { s.expiryPass(ctx, time.Now()); return nil })`.
- in both shapes, every failure the pass logs and steps over gains `jobFailed(ctx, err)` in the same block: the error-returning passes (`alertPass` at `alertwatch.go:121` and `:126`, the stage errors `economicsPass` logs and continues past, `infraPass`, `scanPass`, `relayReconcile`, `mailPushPass` (its prune failure), `RunClaimRecoveryPass`, `runHostReports`, the scan drain tick) and the void ones (`expiryPass`, `planLimitsPass`, `planGracePass`, `runSweepPass`, `seedsPass`, `resignDoorKeys`, `geoipPass`, `apexSquats`, `logPlacementDiscrepancies`). A per-item helper a pass calls that logs and swallows a failure without a `ctx` (`recordAlertSeenFor`, `alertwatch.go:243-270`) takes the pass's `ctx` so it can call `jobFailed` too.
- test-only: `var jobPassFuncs = map[string][]string{"StartAlertWatcher": {"alertPass", "alertRule", "recordAlertSeenFor", "recordAlertSeen"}, "StartEconomicsPass": {"economicsPass"}, …}`: for each worker, the function names whose bodies run inside its `Run` and may log a failure. The implementer completes it by reading each pass; the test below refuses a worker with no entry.

`registerClaimWorkers` calls `s.jobs.declare(name)` for every worker; `RunClaimWorker` calls `s.jobs.exited(name)` after `h(ctx)` returns. Sub-loops a pass starts (`relayWriterLoop`, `runCapacityPass`, `startEnrollPass`, the geoip feeder, the scan delivery pool) are not separate jobs. *(My call.)*

- [ ] **Step 1: Write the failing tests:**
  - `TestJobRegistryRecordsRuns` (not acceptance): declare two names; `Snapshot` shows both Not run yet; a `Run` returning nil makes one OK with `LastRan`; a `Run` whose pass calls `jobFailed(ctx, errors.New("a"))` and then `jobFailed(ctx, errors.New("b"))` and returns nil is Failed with `Err "a"`; a later OK run clears it; `exited` on a never-run name drops it.
  - `TestJobNoteIsTheFirstLineCappedAndEscaped` (Review Focus 3): error `"<b>disk</b> full\nsecond line"` gives note `<b>disk</b> full`; a 500-rune line gives 160 runes ending `…`; rendered through `op_jobs` the body holds `&lt;b&gt;` and still exactly one `<h1>` on the Boxes page (asserted in Task 8).
  - `TestEveryWorkerReportsItsRuns`: parse every non-test `.go` file in the package with `go/parser`; collect the string-literal second argument of every call whose selector is `.jobs.Run`; that set equals the keys of `fx.srv.claimWorkers` (built by `newConsoleFixture`), and every key has a `jobLabels` entry.
  - `TestPassFailureLogsAlsoFailTheJob`: `jobPassFuncs` has a key for every worker; for each listed function (parsed with `go/parser` from the package's non-test files; a name that resolves to no function fails), every `log.Printf` call statement with an argument that is an `error`-named identifier (`err`, `e`, or a name ending `Err`) sits in a block that also contains a `jobFailed(` call, unless the same block returns that error. A deliberately unmarked copy of one site, checked once by hand, makes it fail.
  - `TestSwallowedAlertFailureShowsAsFailed` (acceptance, production wiring): on `newConsoleFixture` with Paul an operator, write a corrupt `alerts/boxes/box-1.json` (not JSON) to `fx.rel`; run `fx.srv.RunClaimWorker(ctx, "StartAlertWatcher")` until its first run is recorded, then cancel; `Snapshot` has Alerts `JobFailed` with a note naming the unparsable key; once Task 9 has landed, GET `/fleet` shows OPS-31 for Alerts in the callout and Failed in the jobs table (the test's second half lands with Task 9 and is listed in its Step 1).
  - `TestWorkerRunsReachTheRegistry` (production wiring): on `newConsoleFixture`, start `fx.srv.RunClaimWorker(ctx, "StartAlertWatcher")` in a goroutine; wait (poll `Snapshot`, 5 s cap) until it has a run; cancel; the worker returns; its row is OK or Failed, never Not run yet. Then `RunClaimWorker(ctx, "StartRelay")` with no relay regions returns at once and `StartRelay` is absent from `Snapshot`.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestJobRegistry|TestJobNote|TestEveryWorkerReports|TestPassFailureLogs|TestSwallowedAlertFailure|TestWorkerRunsReach' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement**; add OPS-32 and OPS-77 to OPS-102 to `operatorPagesCopyBuilt` (OPS-67's file is the dashboard's; Task 9 adds it).
- [ ] **Step 4: Run** Step 2's command; the passes' own tests, `go test ./internal/console/ -run 'TestAlert|TestEconomicsPass|TestInfraPass|TestExpiryPass|TestPlanLimits|TestPlanGrace|TestRunSweep|TestSeedsPass|TestRelay|TestMailPush|TestDoorKey|TestApex|TestPlacementDiscrepanc|TestScanPass|TestScanDrain|TestHostReports|TestPlansMarker|TestGeoip|TestClaimWorker' -count=1`; and `nice -n 19 go test ./internal/console/ -run '^TestClaimConsoleMutationInvariant$' -count=1`. Expected: PASS.
- [ ] **Step 5: Commit**, message `console: every background pass reports its runs to an in-process job registry`.

### Task 7A: The alert watcher keeps what is firing now

**Files:**
- Create: `internal/console/alertnow.go`, `internal/console/alertnow_test.go`
- Modify: `internal/console/alertwatch.go:102-146` (`alertPass` feeds the projection), `internal/console/server.go` (`Server.alertsNow *alertNow`, made in `NewServer`)

**Interfaces:**
- Produces:
  - `type FiringAlert struct { Box, Rule string; Since time.Time }`
  - `type alertNow struct { … }` (a mutex, `known bool`, and per box a map of rule → since); `func newAlertNow() *alertNow`
  - `func (a *alertNow) setBox(box string, rules map[string]metrics.RuleState, now time.Time)`: replaces that box's entries with its rules whose `Firing` is true; `Since` is `FiredAt`, or, when `FiredAt` is zero, the previous `Since` for a rule already firing, else `now`.
  - `func (a *alertNow) keepOnly(boxes map[string]bool)`: drops boxes not in the set (their object is gone).
  - `func (a *alertNow) markKnown()`
  - `func (a *alertNow) Firing() (alerts []FiringAlert, known bool)`: sorted by box then rule; a copy.

`alertPass`, after its listing succeeds: for each key it reads and parses, `setBox(box, st.Rules, now)` before the mail loop for that box; a key whose read or parse fails adds its box to the kept set without calling `setBox`, so its last entries stand (and Task 7 marks the run Failed); after the loop, `keepOnly(every box listed)` then `markKnown()`. A failed listing leaves the projection as it was. Rule names come from the objects (`disk`, `mem`, `cpu`, `lag`, `geoip`), never from `alert_seen`, so `geoip@N` rows never reach it and one geoip firing is one entry. The projection is updated whatever the recipients are, before and independently of who is mailed.

- [ ] **Step 1: Write the failing tests** (production wiring: `newConsoleFixture`, alert objects written to `fx.rel` with `metrics.AlertKey`, passes run through `fx.srv.alertPass(ctx)`):
  - `TestAlertsNowFiringThenClearedWithARecipientChange`: Paul is the one operator with a grant; `box-1` publishes `disk` firing; a pass: `Firing()` is `[box-1/disk]` with `Since` the object's `FiredAt`. Then the recipients change: Paul's grant is removed (`SetGrantToken(addr, "")` or the store's revoke) and `ann@example.com` becomes an operator with a grant; `box-1` publishes `disk` cleared; a pass: `Firing()` is empty, while `alert_seen` still holds a `firing = 1` row for `box-1/disk` (Paul's or the synthetic recipient's), which is exactly the history the dashboard must not read.
  - `TestAlertsNowGeoipIsOneEntry`: `geoip` firing with value 2: `alert_seen` gains `geoip@1` to `geoip@5` rows, and `Firing()` has exactly one entry, `box-1/geoip`.
  - `TestAlertsNowKeepsABoxWhoseReadFailedAndDropsAGoneBox`: `box-1` firing; its object replaced with invalid JSON; a pass: still `box-1/disk`; the object deleted; a pass: empty.
  - `TestAlertsNowUnknownBeforeTheFirstPass`: on a fresh server `Firing()` reports `known` false; after one pass over an empty prefix it is true and empty.
  - `TestAlertsNowWithoutKeymailStaysUnknownAndReadsNothing`: with the sender unset, a pass reads no key (counted with `opProbeStore`, defined in this task, below) and `known` stays false.
  - Test helper `opProbeStore` (in `alertnow_test.go`; Task 9 reuses it): a `release.Store` wrapper with exactly plan 1's `latencyStore` method list (`Get`, `Put`, `List`, `ListDirs`, `Delete`, `DeleteIfMatch`, `ListMod`, `ListSizes`, delegating to `*deletableStore`), which records every key or prefix it is asked for and fails a `Get` whose key matches a test-set function; `TestOpProbeStoreMethodSetMatches` holds its method set to `*deletableStore`'s, as plan 1's `TestLatencyStoreMethodSetMatches` does.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestAlertsNow|TestOpProbeStore' -count=1 -race`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** Step 2's command and `go test ./internal/console/ -run 'TestAlert|TestSwallowedAlertFailure|TestPassFailureLogs' -count=1`. Expected: PASS.
- [ ] **Step 5: Commit**, message `console: the alert watcher keeps a projection of what is firing now`.

### Task 8: Boxes at `/fleet/boxes`: today's `/fleet` content, plus background jobs

**Files:**
- Create: `internal/console/opboxes.go`, `internal/console/templates/ops_boxes.html`; delete `internal/console/templates/fleet.html`
- Modify: `internal/console/server.go` (register `GET /fleet/boxes` → `handleBoxes` beside `GET /fleet`; `page` gains `Jobs []opJobRow`; `handleFleet`'s body moves to `handleBoxes`, and `handleFleet` answers what it does today until Task 9)
- Modify: `internal/console/server_test.go:1662-1760` (`TestFleetOperatorOnly`, `TestFleetEmptyState`, `TestFleetKeylessReadable` and the Hosts tests target `/fleet/boxes` and the new heading), `storepage_test.go:87`
- Modify: claim census, fixture (`claimRead("operator boxes view: fleet.json, box snapshots, the storage queue")`) and probe (`claimPageRead(nil, "/fleet/boxes", "<h1>" + OPS-11 + "</h1>")`); `perf-budgets.txt` (`GET /fleet/boxes over: reads fleet.json, every box snapshot and the storage queue until operator-pages Task 13`)

**Interfaces:**
- Consumes: `opPage`, `opJobRows(s.jobs.Snapshot())`, the `op_*` partials, OPS-11, OPS-137, OPS-146, OPS-147.
- Produces (the seams Task 13 and plan 2 Task 15 repoint; each a direct read in this task):
  - `func (s *Server) opFleetJSON(ctx context.Context, p *page) (*status.Fleet, error)`: `FleetView(ctx, s.cfg.Releases)`.
  - `func (s *Server) opHostRows(ctx context.Context, p *page) ([]HostRow, error)`: `HostRows(ctx, s.cfg.Releases, s.now())`.
  - The server clock: every operator handler and seam reads time through `s.now()`, never `time.Now()`. Plan 2 Task 6 adds `Server.now func() time.Time` (and `newPerfFixture` points it at `fx.clock`); if this task runs before plan 2 has landed, it adds that same field here, defaulting to `time.Now` in `NewServer`, and plan 2 reuses it.
  - `func (s *Server) opStorePending(ctx context.Context, p *page) (*int, error)`: for a store operator, `len(pendingStoreApplications)` under `storeTimeout`; `nil, nil` for anyone else or with no bucket.
  - `func (s *Server) handleBoxes(w http.ResponseWriter, r *http.Request)`.

`ops_boxes.html` carries today's `fleet.html` content (instances, capacity, replication, adoption, boxes, apps, services, hosts) in the same order with its strings verbatim, moved onto Rastrillo components: the tiles become one `rst-stats` band of `op_stat` (Instances as the lead, its breakdown as the note); each table sits in `<div rst-card class="co-table-wrap"><table co-table>` with each box row given `id="box-<label>"`; the stale chip and the Services chips become `op_status` (`up` positive, `down` negative, `stale` and `unreachable` negative); the Hosts table gains a Memory column (`op_meter` of used memory, `MemTotalBytes - MemAvailBytes` over `MemTotalBytes`, its text the existing `bytesOrDash` pair) and Last report (OPS-147) keeps `fmtTime .LastSeen`; `small` paragraphs become `<p co-note>`; the storage-queue link line moves verbatim into an `rst-callout` (info tone) at the top; "See the architecture" goes (the rail carries it); then `op_jobs` at the end. Header: `op_page_header` with OPS-11 and OPS-137.

- [ ] **Step 1: Write the failing tests** (moved and new):
  - `TestBoxesOperatorOnly` (`TestFleetOperatorOnly` retargeted): the same 404 ladder on `/fleet/boxes`; the operator's view contains `ada-stargazing`, `eu-west-1` and the moved section headings.
  - `TestBoxesEmptyState`, `TestBoxesKeylessReadable`, and the existing Hosts tests retargeted.
  - `TestBoxesShowsBackgroundJobs`: after `fx.srv.jobs.Run(ctx, "StartEconomicsPass", func(context.Context) error { return errors.New("could not read usage for 24 Oct") })`, `/fleet/boxes` has `id="jobs"`, the Economics label, OPS-81 and the note.
  - `TestBoxesHostMemoryMeter`: with `seedHostBoxes`, the fresh host's row has `<meter rst-meter-bar` with value 50 and the dark host's row has none.
  - `/fleet/boxes` was never in `opShellPending`, so `TestEveryOperatorPageRendersInTheShell` covers it from this task on.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestBoxes|TestEveryOperatorPage|TestFleetHosts|TestOperatorGate' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement**; add OPS-137, OPS-146, OPS-147 to `operatorPagesCopyBuilt`; add `.co-table-wrap` and `[co-table]` rules to `ops.css`.
- [ ] **Step 4: Run** Step 2's command, `go test . -run TestOperatorPagesCopy -count=1`, `go test ./internal/console/ -run 'TestClaimConsoleRouteCensus|TestStoreQueue' -count=1`, `nice -n 19 go test ./internal/console/ -run '^TestClaimConsoleMutationInvariant$' -count=1` (runs the new probe), and the walk without `CI` (prints `/fleet/boxes` as over). Expected: PASS.
- [ ] **Step 5: Commit**, message `console: Boxes, today's fleet view in the operator shell, with background jobs`.

### Task 9: The dashboard at `/fleet`

**Files:**
- Create: `internal/console/opdashboard.go`, `internal/console/opdashboard_test.go`, `internal/console/templates/ops_dashboard.html`
- Modify: `internal/console/server.go` (`handleFleet` replaced by `handleDashboard` on `GET /fleet`; `page` gains `Dash *dashView`), `internal/console/static/ops.css` (`[co-bars]`, `[co-bar]`, `[co-h="0"]` to `[co-h="20"]` as `block-size: 0%` to `100%` in steps of 5, `[co-bars-axis]`, `[co-attention]`, the four grid column templates from the mockup as `.co-people`, `.co-activity`, `.co-boxes`, `.co-jobs`)
- Modify: `opshell_test.go` (delete `/fleet` from `opShellPending`); the `route GET /fleet` probe and fixture (`claimRead("operator dashboard: SQLite counts, fleet.json, box snapshots, the storage queue")`, marker `<h1>` + OPS-8 + `</h1>`); `perf-budgets.txt` (`GET /fleet over: reads fleet.json, every box snapshot and, for a store operator, the storage queue until operator-pages Task 13`. Until Task 13 has landed this branch is not rolled to flagship: before it, the dashboard's per-box reads are on the request path. *(My call.)*)

**Interfaces:**
- Consumes: Task 4's reads, `s.jobs.Snapshot()`, `opFleetJSON`, `opHostRows`, `opStorePending`, `Server.alertsNow.Firing()` (Task 7A), `op_meter`, OPS-8, OPS-20 to OPS-76.
- Produces:
  - `type attentionItem struct { Lead, Code, Tail, Href, Link string }` (`Code` is set for a box, service, rule or job name and renders in `<code>`); `type attentionInput struct { Fleet *status.Fleet; FleetErr error; Boxes []dashBox; Now time.Time; Alerts []FiringAlert; AlertsKnown bool; StorePending *int; Jobs []JobStatus }`, where `Boxes` is the very slice the Boxes table renders, built once per request by `dashBoxes` from `HostRows` (staleness judged at request time, `status.BoxStale` against `now`), `fleet.json` and `now`; `func attentionItems(in attentionInput) (items []attentionItem, tone string)`: one item per row of `Boxes` whose status is Silent (OPS-24, link Boxes `#box-<label>`), which covers a box only `HostRows` lists, and never reads `FleetBox.Stale`, one for an old summary (OPS-25), one for a read failure (OPS-26), one per down service (OPS-27), one per firing alert when `AlertsKnown` (OPS-28, link Metrics), one storage line (OPS-29 or OPS-30, link Storage requests) when `StorePending` is non-nil and positive, one per failed job (OPS-31, link `/fleet/boxes#jobs` labelled OPS-32); tone by the rule in "Decisions".
  - `type dashBar struct { Day time.Time; N, H int }`; `func dashBars(days []DayCount) []dashBar` (the height rule in "Decisions").
  - `func dashStats(c OperatorCounts) []opStat`: People (lead; note OPS-34), New people this week (delta OPS-37/38/39 against `NewPeoplePrev7`), New accounts this week (same against `NewAccountsPrev7`), Apps (delta OPS-41 or OPS-42 from `NewApps7`), Deploys today (note OPS-44/45 when `DeploysToday > 0`). Tones per "Decisions"; numbers through `opNumber`.
  - `type dashBox struct { Label, Region string; Status opPill; Meter *opMeter; LastSeen time.Time }` (`Meter` nil for a silent box or one with no metrics block, rendered as OPS-76); `func dashBoxes(f *status.Fleet, hosts []HostRow, now time.Time) (rows []dashBox, stale bool)`: one row per `HostRow` in label order, plus a row for any `FleetBox` with no `HostRow` (Silent, no meter, no last report); the status rule in "Decisions"; an empty region is OPS-76.
  - `type dashView struct { Attention []attentionItem; Tone string; Stats []opStat; Bars []dashBar; Newest []PersonRow; Activity []FeedRow; Boxes []dashBox; HasFleet bool; Jobs []opJobRow }`
  - `func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request)`: `operatorOnly`; the SQLite reads (`OperatorCounts`, `NewPeoplePerDay(now, 30)`, `NewestPeople(5)`, `ActivityFeed({}, 0, 10)`) each log and leave their section empty on error (never a 500); `opFleetJSON`, `opHostRows` (a failure logs and the Boxes section shows its existing degrade line, never a 500), `opStorePending`, and `s.alertsNow.Firing()` (in-process, no read); render `ops_dashboard`.

`ops_dashboard.html` follows the mockup top to bottom: `op_page_header` (OPS-8, OPS-20 with `.Brand`); the callout (`rst-callout rst-tone="{{.Dash.Tone}}"`, the matching icon `circle-check`, `triangle-alert` or `circle-x`, `aria-hidden`; the title OPS-21, OPS-22 or OPS-23; a `<ul co-attention>` of items, each `{{.Lead}}<code>{{.Code}}</code>{{.Tail}} <a href="{{.Href}}">{{.Link}}</a>`); the `rst-stats rst-card` band of `op_stat`; the chart (`rst-box-head` OPS-46; `<div rst-card>`, `<div co-bars aria-hidden="true">` of `<span co-bar co-h="{{.H}}">`, the axis with the first day as `2 Jan` and OPS-50, then `<table class="rst-sr-only">` with caption OPS-47, headings OPS-48 and OPS-49 and one row per day); Newest people (OPS-51, link OPS-52 to `/fleet/people`, `.co-people` rows: address as `.rst-nm`, account or OPS-56, `ago` joined, apps); Latest activity (OPS-58, link OPS-59, `.co-activity` rows: `ago`, address, `Detail`, app or OPS-56; OPS-64 when empty); Boxes (`{{define "ops_dashboard_boxes"}}`, a partial of the dashboard body: h2 OPS-11, link OPS-65, `.co-boxes` rows of OPS-66 to OPS-70, the label as `.rst-nm` linking `/fleet/boxes#box-<label>`, `op_status`, the region, `op_meter` or OPS-76, `ago` of the last report; OPS-71 when there is no snapshot); `op_jobs`. Empty newest people is OPS-57.

- [ ] **Step 1: Write the failing tests** in `opdashboard_test.go` (with Task 7A's `opProbeStore`). `seedOperatorWorld(t, fx)` (test-only, shared with Tasks 10, 11 and 14): eight people (`ann@example.com` and others under `example.com`, joined over 30 days with two today and none 10 to 20 days ago), accounts `shop` and `notes` minted through `mintAccount`, apps under them, activity rows (two `promote` today on two apps, a `signin`, an `invite-sent`), `seedHostBoxes` (one fresh box, one dark), `box-1` publishing `disk` firing and one `alertPass` run (so the projection holds it), plus a stale `alert_seen` firing row for a cleared `box-2`/`mem` (history the dashboard must ignore), a failed `StartEconomicsPass` run; Paul is operator and store operator with one pending storage application (as `storepage_test.go` seeds one).
  - `TestAttentionItemsEachCondition` (not acceptance, table-driven over `attentionItems`): nothing wrong gives no items and `positive`; a `Boxes` row with status Silent gives OPS-24 with the label and `warning`, and a `FleetBox.Stale` with no Silent row gives nothing (the callout reads only `Boxes`); `GeneratedAt` older than 15 minutes gives OPS-25; `FleetErr` gives OPS-26; a down service gives OPS-27 and `negative`; an alert gives OPS-28; `StorePending` 1 and 3 give OPS-29 and OPS-30, nil gives none; a failed job gives OPS-31 linking `/fleet/boxes#jobs`.
  - `TestDashboardNeedsAttentionFromRealRows`: on the seeded world, the page's callout has `rst-tone="warning"`, OPS-23 with 4 (the dark box, the alert, the storage request, the failed job), and each item's link; an operator who is not a store operator sees 3 and no storage item.
  - `TestSwallowedAlertFailureShowsAsFailed`, second half (Task 7's test, extended here): after the failed alert run, GET `/fleet`: the callout lists OPS-31 naming the Alerts label with its link to `/fleet/boxes#jobs`, and the jobs table shows Alerts with OPS-81.
  - `TestDashboardIgnoresAlertHistory`: on the seeded world, no item names `box-2` or `mem`; with the projection not yet known (a fresh server, no pass), no alert item at all and the page is 200.
  - `TestDashboardAllClear`: with no problems seeded, the callout is `positive` with OPS-21 and no list.
  - `TestDashboardCountsFromFixtureRows`: the band shows People with the seeded total and OPS-34 with the active count, New people this week with its delta text, Deploys today `2` with OPS-45 for 2 apps.
  - `TestDashboardSeriesHasThirtyDaysWithZerosFilled`: 30 `co-bar` spans; the hidden table has 30 rows; the rows for days 10 to 20 ago say 0; the last row is today's and says 2; the tallest bar is `co-h="20"`; no bar of a non-zero day is `co-h="0"`.
  - `TestAttentionAndBoxesAgreeAcrossTheFifteenMinuteLine` (direct seams, injected clock; no claim about reads, since before Task 13 every GET reads again): set `fx.srv.now` to a fixed `t0`; a box heartbeat at `t0 − 14 min` and a `fleet.json` built at `t0 − 2 min` with that box not stale; GET `/fleet`: the row is Healthy and the callout has no box item. Set `fx.srv.now` to `t0 + 2 min` (the heartbeat is now 16 minutes old; the summary 4 minutes, not itself stale); GET: the row is Silent and the callout lists OPS-24 for that box with `warning`. A second, dark box present only in `HostRows` (absent from `fleet.json`) is listed in both. A seam that read `time.Now()` instead of `s.now()` fails the second GET.
  - `TestDashboardBoxStatuses` (not acceptance, over `dashBoxes`): comfortable is Healthy, busy is Busy (warning), critical is Busy (negative), a stale `HostRow` is Silent with no meter, a summary older than 15 minutes makes every row Stale, a `FleetBox` with no `HostRow` is Silent; an empty region is OPS-76.
  - `TestDashboardLatestActivityAndNewestPeople`: newest 10 activity rows, newest first, with `none` for the sign-in's app; the newest five people with their first account.
  - `TestDashboardReadFailuresDegrade`: on `newConsoleFixtureWith` with `WrapReleases` set to an `opProbeStore` failing `status/fleet.json`, the page is 200 with OPS-26 in the callout.
  - `TestDashboardBoxesKeepTheMockupColumns`: on the seeded world (`seedHostBoxes`), the Boxes section has the five headings OPS-66 to OPS-70 in order; the fresh box's row has `op_status` Healthy, region `eu-west-1`, `<meter rst-meter-bar` with value 50 and `50%`, and an `ago` last report; the dark box's row is Silent with OPS-76 and a last report about an hour ago.
  - `TestDashboardRemoteReadsAreTheDeclaredOnes`: with an `opProbeStore`, GET `/fleet`: every key it was asked for is `status/fleet.json`, the `status/boxes/` listing or a key under it, or the storage queue's. (Task 13 turns these into zero on a warm view.)
  - Walk fixture: `newPerfFixture` (plan 1, `perfwalk_test.go`) gains `seedOperatorScale(t, fx)`, so every operator screen is measured over populated tables: 300 people (joined across 60 days, half with `last_seen`, sessions for a third), 60 accounts each with 2 to 6 members, 1 to 8 apps and a plan row, and 3,000 audit rows spread over the accounts, the six account actions and `promote`/`rollback` (written in one transaction through a test helper so the walk stays well under 10 s). Neutral names (`person-<n>@example.com`, `shop-<n>`).
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestAttentionItems|TestAttentionAndBoxesAgree|TestDashboard|TestEveryOperatorPage' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement**; add OPS-20 to OPS-31 and OPS-33 to OPS-76 to `operatorPagesCopyBuilt` (OPS-8 and OPS-32 are already there).
- [ ] **Step 4: Run** Step 2's command, `go test . -run TestOperatorPagesCopy -count=1`, `go test ./internal/console/ -run 'TestOperatorGate|TestBoxes' -count=1`, `nice -n 19 go test ./internal/console/ -run '^TestClaimConsoleMutationInvariant$' -count=1`, and the walk without `CI`.
- [ ] **Step 5: Visual check.** Run Task 14's command for `dashboard` only, at 1280 and 390, light and dark; compare with the mockup. Pass: the order and shapes of the mockup; the callout lists four items; at 390 the stats band wraps and the back strip shows. Then commit, message `console: the operator dashboard`.

### Task 10: People and accounts at `/fleet/people`

**Files:**
- Create: `internal/console/oppeople.go`, `internal/console/oppeople_test.go`, `internal/console/templates/ops_people.html`
- Modify: `internal/console/server.go` (register `GET /fleet/people` → `handlePeople`; `page` gains `People *peopleView`); claim census, fixture (`claimRead("operator people and accounts list; SQLite only")`), probe (`claimPageRead(nil, "/fleet/people", "<h1>" + OPS-9 + "</h1>")`)

**Interfaces:**
- Consumes: `PeoplePage`, `AccountsPage`, `OperatorCounts`, `op_seg_tabs`, `op_list_bar`, `op_pagination`, `op_empty`, OPS-9, OPS-33, OPS-103 to OPS-118.
- Produces: `const peoplePageSize = 50`, `const searchMax = 100`; `var peopleShows = []string{"people", "accounts"}`; `type peopleQuery struct { Show, Q string; Page int }`; `func parsePeopleQuery(v url.Values) peopleQuery` (`Show` `people` unless `accounts`; `Q` trimmed and cut at `searchMax` runes; `Page` a positive integer, else 1); `type peopleView struct { Query peopleQuery; Tabs opTabs; Bar opListBar; Pager opPager; People []PersonRow; Accounts []AccountRow; Total int; Active [3]opStat }`; `func (s *Server) handlePeople(w http.ResponseWriter, r *http.Request)`. A page past the last is clamped to the last (one more query with the clamped offset).

The page: `op_page_header` (OPS-9, OPS-103); a small `rst-stats` band of Active today, 7 days, 30 days (OPS-108 to OPS-110); `op_seg_tabs` (OPS-104; OPS-33 `/fleet/people`, OPS-105 `/fleet/people?show=accounts`); an `rst-card` with `op_list_bar` (placeholder OPS-106 or OPS-107, `Hidden` carries `show`, `ClearHref` drops `q` and `page`), then `rst-lrow` rows: people (OPS-53, OPS-55, OPS-111, OPS-112; last seen `ago` or OPS-113) or accounts (OPS-54, OPS-114, OPS-115, OPS-40, OPS-116; the name links to `/fleet/activity?account=<sqid>`; plan `""` is OPS-56); `op_empty` with OPS-117 or OPS-118 for an empty search; `op_pagination` (OPS-19) when there is more than one page.

- [ ] **Step 1: Write the failing tests** on `seedOperatorWorld`:
  - `TestPeoplePageListsPeopleAndAccounts`: the people view lists every seeded person with joined and last seen; the accounts view lists `shop` and `notes` with created, plan, apps and members, and their links to `/fleet/activity?account=`.
  - `TestPeoplePageSearch`: `?q=ann` lists only `ann@example.com`; `?show=accounts&q=sho` only `shop`; an empty result shows OPS-117 / OPS-118; the clear link drops `q`.
  - `TestPeoplePagePaging`: with 120 people seeded, page 1 has 50 rows and an `op_pagination` with `aria-current="page"` on 1; `?page=3` has 20.
  - Walk targets: route enumeration cannot see query-selected views (`claim_routes.go:59` registers patterns), so `perfTargets` (plan 1, `perfwalk_test.go`) gains an explicit entry for `GET /fleet/people`: `{Path: "/fleet/people", Expect: 200}`, `{Path: "/fleet/people?show=accounts", Expect: 200}`, `{Path: "/fleet/people?q=person-1", Expect: 200}`, `{Path: "/fleet/people?show=accounts&q=shop-1", Expect: 200}`, `{Path: "/fleet/people?page=3", Expect: 200}`, all over `seedOperatorScale`'s rows. `TestPerfTargetsCoverOperatorViews` asserts every value of `show` and `kind` this plan defines (`peopleShows`, `feedKinds`) has a target.
  - `TestPeoplePageClampsItsParameters` (Review Focus 5): `page=0`, `page=-3` and `page=abc` are page 1; `page=99999` is the last page; `show=nope` is people; a 2,000-character `q` is cut and answers 200.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestPeoplePage|TestPerfTargetsCoverOperatorViews|TestEveryOperatorPage|TestOperatorGate' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement**; add OPS-103 to OPS-118 to `operatorPagesCopyBuilt`.
- [ ] **Step 4: Run** Step 2's command, `go test . -run TestOperatorPagesCopy -count=1`, `go test ./internal/console/ -run 'TestClaimConsoleRouteCensus' -count=1`, `nice -n 19 go test ./internal/console/ -run '^TestClaimConsoleMutationInvariant$' -count=1`, and the walk without `CI` (zero remote calls).
- [ ] **Step 5: Commit**, message `console: People and accounts for operators`.

### Task 11: Activity at `/fleet/activity`

**Files:**
- Create: `internal/console/opactivity.go`, `internal/console/opactivity_test.go`, `internal/console/templates/ops_activity.html`
- Modify: `internal/console/server.go` (register `GET /fleet/activity` → `handleActivity`; `page` gains `Feed *feedView`); claim census, fixture (`claimRead("operator activity feed; SQLite only")`), probe (`claimPageRead(nil, "/fleet/activity", "<h1>" + OPS-10 + "</h1>")`)

**Interfaces:**
- Consumes: `ActivityFeed`, `OperatorAccountBySqid`, `deployActions`, `accountAuditActions`, `op_dropdown`, `op_pagination`, OPS-10, OPS-119 to OPS-130, OPS-148.
- Produces: `const feedPageSize = 50`; `type feedKind struct { Key, Label string; Actions []string; Exclude bool }`; `var feedKinds = []feedKind{{"all", OPS-121}, {"deploys", OPS-122, deployActions}, {"signins", OPS-123, []string{auditSignin, auditFirstSignin}}, {"accounts", OPS-124, the four account and invite actions}, {"other", OPS-125, every action above, Exclude: true}}`; `type feedQuery struct { Kind, Account string; Before int64 }`; `func parseFeedQuery(v url.Values) feedQuery` (an unknown kind is `all`; `before` a positive integer, else 0; `account` kept as text and resolved by the handler); `type feedView struct { Query feedQuery; Kind opDropdown; AccountName string; Rows []FeedRow; Pager opPager }`; `func (s *Server) handleActivity(w http.ResponseWriter, r *http.Request)`: fetches `feedPageSize + 1` rows to know whether Older exists; the `account` parameter is resolved with `OperatorAccountBySqid` (after `operatorOnly`), so a deleted account's history stays reachable from its links; a sqid with no row at all filters with `AccountID: -1`. The filter line reads OPS-126 with the name, or with OPS-148 for a deleted account.

The page: `op_page_header` (OPS-10, OPS-119); a toolbar (`<div rst-lbar>`) with the kind `op_dropdown` (Label the current kind, Aria OPS-120); when an account filter is on, a line OPS-126 with a link OPS-127 that drops `account`; an `rst-card class="co-feed"` of rows: When (`ago`, with `fmtTime` as the `title`), Who, Account (the name linking to `?account=<sqid>`, or OPS-56), What (`Detail`), App (or OPS-56); OPS-130 when empty; `op_pagination` with Newest (when `Before > 0`, the URL without `before`) and Older (`before=<last row id>`, when there is one more row). The column template `.co-feed` goes in `ops.css`.

- [ ] **Step 1: Write the failing tests** on `seedOperatorWorld` plus 120 extra `RecordEvent` rows:
  - `TestActivityPageNewestFirstAndPaged`: the first page has 50 rows newest first and an Older link with the 50th row's id; following it continues; Newest returns to the start.
  - `TestActivityPageFiltersByKindAndAccount`: `?kind=deploys` shows only the promote rows; `?kind=signins` the sign-in; `?kind=other` none of the named actions; `?account=<shop sqid>` only shop's rows, with OPS-126 naming `shop` and the clear link.
  - Walk targets: `perfTargets` gains `GET /fleet/activity` with `{Path: "/fleet/activity"}`, one target per `feedKinds` key (`?kind=deploys` and the rest, `other` included because its `NOT IN` is the likeliest slow query), `{Path: "/fleet/activity?account=<a seeded shop sqid>"}`, and `{Path: "/fleet/activity?before=<an id 2,000 rows back>"}`, all `Expect: 200`; `TestPerfTargetsCoverOperatorViews` (Task 10) now covers `feedKinds`.
  - `TestActivityPageClampsItsParameters` (Review Focus 5): `before=-1`, `before=abc` are the first page; `kind=nope` is everything; `account=zzzz` is OPS-130, 200.
  - `TestActivityFollowsADeletedAccountsLink`: delete `notes` through its settings door; on `/fleet/activity` its `account-deleted` row links `?account=<notes sqid>`; following that link shows `notes`'s rows, the deletion included, with OPS-148 naming `notes` in the filter line; a member-facing lookup of the same sqid (`AccountBySqid`) still answers nil.
  - `TestActivityShowsAccountLevelRows`: the seeded `signin` row shows its Detail with OPS-56 for account and app.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestActivityPage|TestActivityShows|TestActivityFollowsADeleted|TestEveryOperatorPage|TestOperatorGate' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement**; add OPS-119 to OPS-130 and OPS-148 to `operatorPagesCopyBuilt`.
- [ ] **Step 4: Run** Step 2's command, `go test . -run TestOperatorPagesCopy -count=1`, `go test ./internal/console/ -run 'TestClaimConsoleRouteCensus' -count=1`, `nice -n 19 go test ./internal/console/ -run '^TestClaimConsoleMutationInvariant$' -count=1`, and the walk without `CI`.
- [ ] **Step 5: Commit**, message `console: platform-wide Activity for operators`.

### Task 12: Metrics, Economics (and its Accounts), Architecture move into the shell

**Files:**
- Modify: `internal/console/server.go` (`handleFleetMetrics`, `handleEconomics`, `handleEconomicsAccounts` build their pages with `opPage`; `page` gains `EconTabs opTabs`, `EconBar opListBar`), `internal/console/archpage.go` (`handleArchitecture` the same)
- Modify: `templates/metrics.html`, `economics.html`, `economics_accounts.html`, `architecture.html`
- Modify: `opshell_test.go` (empty `opShellPending`); the probes' markers for the four routes (`<h1>` + OPS-12/14/14/15 + `</h1>`); every existing test that asserts an old `<h1>` (`Fleet metrics`, `Fleet economics`, `Fleet economics: accounts`, `Architecture` stays)

**Interfaces:**
- Consumes: `opPage`, the `op_*` partials, plan 1's Console speed section (kept whole, moved into an `rst-card`), OPS-12, OPS-14, OPS-15, OPS-139 to OPS-145.

Each page: `op_top`, `op_page_header` (its rail label and its subhead row), then the existing body with its strings and scripts verbatim, re-dressed: flash and warning `banner`s become `rst-callout` (info or negative tone, `role="alert"` kept off); `tiles`/`tile` become `rst-stats`/`op_stat` (keep each tile's `<h2>` text as the `Label`); tables move into `<div rst-card class="co-table-wrap"><table co-table>`; chips become `op_status`; `small` becomes `<p co-note>`; buttons `rst-btn`, inputs `rst-input`. Economics: `seg-tabs` (OPS-141; OPS-142 `/fleet/economics`, OPS-143 `/fleet/economics/accounts`, each keeping the current `period`) under the header on both pages; the utilization bar at `economics.html:149` becomes `op_meter`; the hidden note at `:528` uses the `hidden` attribute and its script toggles `.hidden` instead of `style.display` (check every script line that reads or sets `style`); each page's one inline script (`economics.html:250-413`, `economics_accounts.html:180-243`) becomes a named initializer placed after the body, outside it: `function econInit(root)` and `function econAccountsInit(root)`, which find every element through `root.querySelector…` instead of `document.…` (the bill checkboxes at `:396` included), parse the page data from `root.dataset.econ` (the `data-econ` attribute that replaces the `econ-data` script block; the tests that read `econ-data` read the attribute instead), return at once when `root.dataset.econInit` is set and set it otherwise, and are called once at the end of the script with the body element (`document.getElementById("econ-body")`, a wrapper `<div id="econ-body">` round the body) when it exists. The function bodies are otherwise the existing code, so the existing script-shape tests (`TestEconomicsJSTwinsShape` and its siblings) still find their strings in the page; the accounts page's search form and position links become one `op_list_bar` (search placeholder and submit text moved verbatim from `:66`; `Filter` is a dropdown whose items are All plus each position link, Label the active one, Aria OPS-144) and its "Back to the dashboard" link goes; `js-*` classes and element ids the scripts use stay. Metrics: the alert table and per-box tiles as above; the Console speed section keeps `consoleSpeedRows` and its approved CPF rows. Architecture: content and its refresh form unchanged inside cards.

- [ ] **Step 1: Write the failing tests:**
  - `TestEveryOperatorPageRendersInTheShell` now covers all pages (`opShellPending` empty; `TestOperatorShellPendingShrinks` asserts it is empty).
  - `TestEconomicsTabs`: both pages carry `rst-seg-tabs` with `aria-current="page"` on the right tab and the current period in both links.
  - `TestEconomicsAccountsListBar`: the accounts page has one `rst-lbar` with the search and a dropdown holding All and each position; a position filter survives a search (hidden `pos`).
  - `TestEconomicsScriptsStillFindTheirElements`: every `getElementById`/`querySelector` argument in the two templates' scripts names an id or class still present in the rendered page.
  - `TestEconomicsInitializerShape`: each page defines its initializer outside `econ-body`, calls it once with `econ-body`, and has no `<script>` element of any type inside `econ-body` (plan 2's no-script rule for fragments), and `econ-body` carries `data-econ` that parses as the page's data; the initializer queries through its `root` argument (no `document.getElementById` or `document.querySelector` inside it).
  - The existing economics, metrics and architecture tests pass with their headings updated.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestEveryOperatorPage|TestOperatorShellPending|TestEconomics|TestFleetMetrics|TestArchitecture|TestArchPage|TestConsoleSpeed' -count=1`. Expected: the new ones FAIL.
- [ ] **Step 3: Implement**; add OPS-139 to OPS-145 to `operatorPagesCopyBuilt`.
- [ ] **Step 4: Run** Step 2's command, `go test . -run 'TestOperatorPagesCopy|TestConsolePerfCopy' -count=1`, `go test ./internal/console/ -run 'TestOperatorGate' -count=1`, `nice -n 19 go test ./internal/console/ -run '^TestClaimConsoleMutationInvariant$' -count=1`, and the walk without `CI`.
- [ ] **Step 5: Commit**, message `console: Metrics, Economics and Architecture in the operator shell`.

### Task 13: Operator pages through the view cache, with deferred parts (after plan 2 Task 15 is on `main`)

**Files:**
- Create: `internal/console/opparts_view.go`, `internal/console/opparts_view_test.go`
- Modify: `opboxes.go` (the three seams), `opdashboard.go`, the handlers of Task 12 (only if plan 2 Task 15 did not already swap their reads), every operator template (body wrap), `templates/opshell.html` (`op_bottom` includes `{{template "partloader" .}}`), `static/ops.css` (the `deferred` placeholder and `asof` line)
- Modify: claim census, fixture (`claimRead("deferred part of an operator page; the page's own gate")`) and probe for `GET /fleet/part/{part}`; `perfTargets` (one target per `fleetParts` key); `perf-budgets.txt` (`GET /fleet/part/{part} deferred: deferred part`; delete the `over:` records of `GET /fleet` and `GET /fleet/boxes`, and any other operator `over:` left)

**Interfaces:**
- Consumes: plan 2's `viewGet`, `viewMode`, `errViewPending`, `viewPart`, `renderView`, `getAssembled`, the `deferred`/`asof`/`partfailed`/`partloader` partials, and Task 15's `fleetJSONView`, `hostRowsView`, `storePendingView`, `storeUsageView`, `metricsView`, `economicsView`, `architectureView` over the package-level loaders in `viewloaders.go` (`loadFleetJSON`, `loadBoxSnapshot`, `loadStorePending`, `loadStoreUsage`, `loadMetricsFacts`, `loadEconomicsDay` and its siblings, `loadArchitectureFacts`), with `metricsFacts` and `buildEconomicsView` per request. Task 13 passes no closure or method value as a loader.
- Produces:
  - the seams now read through the loaders: `opFleetJSON` → `fleetJSONView(ctx, p, mode)`, `opHostRows` → `hostRowsView`, `opStorePending` → `storePendingView` (still only for a store operator); each seam gains a `mode viewMode` parameter.
  - `const boxesWindow = 60 * time.Second`: the window the per-box entry (`{"", "", partBoxes}`, plan 2's key) is read with. If plan 2 Task 15's `hostRowsView` uses `liveWindow` (30 s), Task 13 gives it a window parameter and passes `boxesWindow` from both the dashboard and Boxes, so they share one entry. *(My call on the exact value, from the coordinator's "~60 s".)*
  - `var fleetParts map[string]viewPart` with `dashboard`, `boxes`, `store`, `metrics`, `economics` and `economics-accounts` (both reading `?period=`; the accounts part also `q`, `pos`, `after`), `architecture`. `Gate` is the page's own (`operatorOnly` through a wrapper returning its `page`; `storePageOperator` for `store`; `handleEconomicsAccounts`' gate for its part); `Fill` the page's fill; `Template` `<name>_body`.
  - route `GET /fleet/part/{part}` → `handleFleetPart`, shaped like plan 2's `handleAppPart`: look up the part (unknown is the missing-route 404), run `Gate` first, `Fill(viewCached)` then `Fill(viewBlocking)` bounded by `viewLoadTimeout`, render with `Cache-Control: no-store`, 503 `partfailed` on a failure.
  - **Plan 2's part rules, which these parts follow:** a deferred fragment contains no `<script>` (the economics initializers and their `carlos:part` listeners live in the page frame; the data is an attribute), and plan 2 Task 7's `partloader` fires `carlos:part` with the inserted element after each replacement (its `TestPartLoaderFiresTheEvent`). The event's payload is plan 2's `detail: {part, root}` (`part` the part name, `root` the inserted element). Each economics page's script adds `document.addEventListener("carlos:part", e => { if (e.detail && e.detail.part === "economics") econInit(e.detail.root) })`, and the accounts page the same with `"economics-accounts"` and `econAccountsInit`; each initializer finds `#econ-body` inside `root` (the part's root is that wrapper or contains it) before it binds anything.
  - test-only: plan 2's `HoldNext("list", match)` (plan 2 Task 2, on the S3 fake's real requests) holds the next matching listing request after it has been read; this plan adds no hold helper of its own.
  - every operator template follows plan 2's shape with the operator layout: `{{define "<name>"}}{{template "op_top" .}}{{template "op_page_header" …}}{{if .Deferred}}{{template "deferred" .}}{{else}}{{template "<name>_body" .}}{{end}}{{template "op_bottom" .}}{{end}}`, and `{{define "<name>_body"}}{{template "asof" .}}…{{end}}`. The header and rail stay outside the part. People, Activity and the index read only SQLite and get no part.

On a miss of either `fleet.json` or the box entry, the dashboard's whole body is the deferred part: the callout and the Boxes table must come from the same box evidence (Task 9's `attentionInput.Boxes`), so neither renders without it. A stale entry is served at once, so this costs only the first view after a start or an invalidation. *(My call; replaces the earlier separate `dashboard-boxes` part, which could show a callout built without the box rows beside them.)*

**S3 cost of the per-box data.** One `List` of `status/boxes/` plus one `Get` per box, at most once per `boxesWindow` (60 s), and only when an operator views the dashboard or Boxes (the two share the entry; single flight, so concurrent viewers make one load; app pages that read `partBoxes` at their own window share it too). No view, no reads: no timer refreshes it. The cached entry is the raw `boxSnapshot`; `HostRow`s, status words and ages are built per request from it and the clock (rule (a)). With 10 boxes and an operator watching continuously that is at most 11 requests a minute; on top, `fleet.json` is one `Get` per `liveWindow` and the storage queue one `List` plus one `Get` per pending account per its window. A warm dashboard GET makes zero S3 reads, within the at-most-one rule.

- [ ] **Step 1: Write the failing tests:**
  - `TestOperatorPagesWarmMakeNoRemoteCalls`: one sub-test per operator screen on `newPerfFixture` with `seedOperatorWorld`, Paul as operator and store operator: `getAssembled` twice, `perfQuiesce(fx)` (plan 2's `waitBackground`), reset counts, GET: zero S3 and zero host calls.
  - `TestDashboardColdArrivesWithAPlaceholder`: a fresh fixture with latency on: the first GET of `/fleet` answers within 150 ms (time to first byte) with `data-part="/fleet/part/dashboard"` and the rail; `getAssembled` gives the dashboard with the callout.
  - `TestDashboardWaitsForBoxEvidenceAsAWhole`: `held, release := lat.HoldNext("list", func(p string) bool { return p == "status/boxes/" })`; GET `/fleet` (cold): within 150 ms, the whole-body placeholder `data-part="/fleet/part/dashboard"` and no callout; wait for `held`, then join the `fleet.json` and storage-queue loads through the seams in blocking mode (`fx.srv.opFleetJSON(ctx, &page{}, viewBlocking)`, `fx.srv.opStorePending(ctx, &storePage, viewBlocking)`, 5 s deadline); GET `/fleet` again: still the whole-body placeholder, never a callout without box rows. `release()`; the assembled page's callout and Boxes table agree (the dark seeded box is Silent in the table and listed as OPS-24 in the callout). Then advance `fx.clock` across the fifteen-minute line for the fresh box as in Task 9's test: the next assembled view, served from the cache, marks it Silent in both places. Finally `fx.srv.waitBackground()`.
  - `TestEconomicsEditAndSaveAfterColdLoad` (acceptance; skipped unless `exec.LookPath("chromium")` succeeds, and run locally before the task closes): on a fresh `newPerfFixture` (economics cold), a `127.0.0.1` test server in front of `fx.srv` adds Paul's session cookie and, for `/fleet/economics` only, appends a harness script before `</body>` that waits for the `carlos:part` event plan 2's real `partloader` dispatches (no synthetic event; the harness only listens, checking `e.detail.part === "economics"`), then, after the page's own listener has run, sets the first number input inside `#econ-live` to a new value, dispatches `input`, then copies `#scenario-json-field`'s value into a new `<pre id="harness-out">`. `chromium --headless=new --no-sandbox --disable-gpu --virtual-time-budget=15000 --dump-dom <url>` (60 s `exec.CommandContext`, profile under `t.TempDir()`). The dumped DOM's `harness-out` is valid scenario JSON that differs from the server's `scenarioJSON` in exactly that knob. The test then POSTs it to `/fleet/economics/scenarios` with a name and the CSRF token as the form does, follows the redirect, and the economics page lists the saved scenario.
  - `TestEconomicsListenerMatchesThePartLoaderPayload` (no browser): the rendered `partloader` (plan 2's partial, from the real template set) dispatches `carlos:part` with a `detail` carrying `part` and `root`; each economics frame's listener reads `e.detail.part` and `e.detail.root` and nothing else from `detail`, compares `part` with a name that is a `fleetParts` key (`economics`, `economics-accounts`), and passes `root` to its initializer. A listener that read `e.detail.id` or passed `e.detail` itself fails it.
  - `TestEconomicsPartIsInitialisedNotJustPresent` (no browser): the assembled cold economics page has the `carlos:part` listener in the frame and no `<script>` of any type inside the part body; plan 2's own no-script check over every registered part passes for `economics` and `economics-accounts`.
  - `TestAttentionAndBoxesAgreeFromTheCache` (Task 9's case, now cached): on `newPerfFixture` with `fx.clock`, the same heartbeat and summary; warm `/fleet` (`getAssembled`, `perfQuiesce`), Healthy and no box item; `ResetKeys()`; move `fx.clock` 2 minutes (inside every window); GET: the row is Silent and the callout lists OPS-24, with zero S3 requests (the staleness is judged per request from the cached snapshot).
  - `TestBoxReadsOncePerWindowOnlyOnView`: with `fx.clock`: three dashboard GETs and one Boxes GET within 60 s make one `status/boxes/` listing and one `Get` per seeded box in total (counted with plan 2's `Keys()`); moving the clock 61 s and making no request makes no read; the next view serves the old rows and starts exactly one refresh; two concurrent views after the window start one.
  - `TestEveryFleetPartGatesLikeItsPage`: for each `fleetParts` key, signed out and a non-operator get the missing-route 404 body and start no load (`perfLatency.Calls()` unchanged); an operator who is not a store operator gets the 404 for `store` and starts no `store-pending` load.
  - Operator writes rely on plan 2 Task 8's read-set invalidation; each gets a warm-before-write test (warm every reader, write through the real door, then read without waiting):
    - `TestDashboardAfterAStoreApproval`: warm `/fleet`, `/fleet/store` and the applicant's account settings (`getAssembled`, `perfQuiesce`); `ResetKeys()`; approve through `POST /fleet/store/{account}/approve`. During the POST, `Writes()` holds the entitlement key and `Keys()` shows the storage queue re-read before the 303. Then `ResetKeys()`: the next `/fleet` shows no storage item, `/fleet/store` no application, the settings page the decision, all with zero S3 requests.
    - `TestDashboardAfterAStoreDecline`: the same through `/decline` with a reason.
    - `TestEconomicsScenarioSaveWarmBeforeWrite`: warm `/fleet/economics`, `/fleet/economics/accounts` and `/fleet/architecture`; save a changed active scenario through `POST /fleet/economics/scenarios`; the next view of each shows the new scenario with zero S3 requests. Again with the economics view's refresh held in flight (`HoldNext("list", …)` on one of its listings, after moving `fx.clock` past the window) when the save lands: after `release()` and `waitBackground`, every page still shows the new scenario, never the old.
    - `TestArchitectureRefreshWarmBeforeWrite`: warm `/fleet/architecture`; `POST /fleet/architecture/refresh`; the redirect target shows the refreshed inventory with zero S3 requests.
    - `TestOperatorPagesJoinLocalStatePerRequest`: warm `/fleet`, `/fleet/store` and `/fleet/economics/accounts`; then, with no object-store write: rename an account in SQLite (the economics accounts table shows the new name at once), delete the account whose storage application is pending (the store page and the dashboard's storage item drop it at once), and move `fx.clock` 16 minutes (the dashboard says the fleet summary is old and the boxes read Stale at once); every one with zero S3 requests.
    - `TestDashboardCountsAreNeverCached`: warm `/fleet`; create a user and an audit row through the store (no object-store write); the next GET's counts and Latest activity include them at once, with zero S3 requests (rule (a)).
  - `TestEveryOperatorPageRendersInTheShell` and the page tests from Tasks 3 to 12 read assembled pages (`getAssembled`) and still pass.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestOperatorPagesWarm|TestDashboardCold|TestDashboardWaitsForBoxEvidence|TestAttentionAndBoxesAgreeFromTheCache|TestBoxReadsOncePerWindow|TestEveryFleetPart|TestDashboardAfterAStore|TestEconomicsScenarioSaveWarm|TestArchitectureRefreshWarm|TestDashboardCountsAreNeverCached|TestOperatorPagesJoinLocalState|TestEconomicsEditAndSave|TestEconomicsListenerMatches|TestEconomicsPartIsInitialised|TestEveryOperatorPage' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** Step 2's command, the page tests of Tasks 3 to 12 (`-run 'TestDashboard|TestBoxes|TestPeoplePage|TestActivityPage|TestEconomics|TestFleetMetrics|TestArchitecture|TestStoreQueue|TestOperatorGate'`), `nice -n 19 go test ./internal/console/ -run '^TestClaimConsoleMutationInvariant$' -count=1`, and the walk with `CI=1`: every operator screen within 150 ms with zero remote calls warm, and `grep -c '/fleet.* over:' internal/console/testdata/perf-budgets.txt` prints `0`.
- [ ] **Step 5: Commit**, message `console: operator pages read through the view cache; deferred parts behind each page's own gate`. If this task lands on `operator-pages-cache`, run Task 15 on that branch with `NAME=operator-pages-cache`.

### Task 14: Screenshots at 1280 and 390 px, light and dark

**Files:**
- Create: `internal/console/opshots_test.go`

**Interfaces:**
- Consumes: `seedOperatorWorld`, `signInOperator`, the session cookie the fixture's browser holds.
- Produces: `TestOperatorScreenshots`, skipped unless `CONSOLE_OPS_SHOTS_DIR` is set and `exec.LookPath("chromium")` succeeds (a review aid, not acceptance; its doc comment says so).

The test seeds the world, signs in, and starts two `httptest.NewServer`s on `127.0.0.1` in front of `fx.srv`: one adds Paul's session cookie to every request; the other does the same and, for an HTML response, rewrites the first `<html lang="en"` to `<html lang="en" data-theme="dark"`, which `day.css` honours (`:root[data-theme="dark"] { color-scheme: dark; }`). For each page (`index` `/fleet/index`, `dashboard` `/fleet`, `people`, `accounts` `/fleet/people?show=accounts`, `activity`, `boxes`, `metrics`, `store`, `economics`, `economics-accounts`, `architecture`), each width (1280, 390) and each scheme, it runs, under a 60 s `exec.CommandContext` and waits for it:

```
chromium --headless=new --no-sandbox --disable-gpu --hide-scrollbars \
  --user-data-dir=$DIR/profile --window-size=<w>,2000 \
  --screenshot=$DIR/<page>-<w>-<scheme>.png <url>
```

It asserts each PNG exists and that the light and dark dashboard PNGs differ. No process outlives the test. *(My call: dark through `data-theme` rather than a Chromium flag, so the dark shot is deterministic; "follows the system" is `day.css`'s own `light-dark()` and Rastrillo's contrast tests cover it.)*

- [ ] **Step 1: Write the test.**
- [ ] **Step 2: Run it:**

```bash
SHOTS=$(mktemp -d "$TMPDIR/opshots.XXXXXX")
CONSOLE_OPS_SHOTS_DIR="$SHOTS" go test ./internal/console/ -run '^TestOperatorScreenshots$' -count=1 -v
ls "$SHOTS"/*.png | wc -l    # 44
```

- [ ] **Step 3: Review every PNG with the Read tool**, beside the mockup. Pass at 1280: bar across the top with OPS-1 and the address menu; the rail in spec order with the current page marked; one page header; the dashboard's callout, stats band, 30 bars with the axis, three tables and jobs, in the mockup's order; every moved page's tables inside cards, nothing overflowing the page column. Pass at 390: content pages show the back strip and no rail; the index shows the rail as a list under the bar's title; nothing past the right edge; the stats band wraps. Dark: text readable on every page, pills and callouts tinted, the chart bars visible. Note any difference from the mockup that comes from v0.28.0's stylesheets (see "Decisions") for the branch description.
- [ ] **Step 4: Fix** any layout fault in `ops.css` or a template (never in the Rastrillo copies), re-run Steps 2 and 3, then `rm -r -- "$SHOTS"`.
- [ ] **Step 5: Commit**, message `console: opt-in screenshots of the operator pages`.

### Task 15: Census, full gate, review, merge

**Files:**
- Create (by the tool): the census overlay and `docs/superpowers/notes/census-proposal-<NAME>.md`, where `NAME` is the landing branch (`operator-pages`, or `operator-pages-cache` for a second landing, as "Branch" says)

- [ ] **Step 1: Census card.** `make census-card`. For every changed unit write a CLAIMS line (`<file>:<unit><TAB><what changed, and that no read was added or which one was>`): new SQLite reads and one users write, embedded static files, templates, a job registry around existing passes, the `audit` gate classification (Task 6A, reviewed on #280), no new read of root-owned state. `make census-propose NAME=<landing branch> CLAIMS=<file>`: `operator-pages` for the branch holding Tasks 1 to 12 and 14 (and 13, if it lands together), `operator-pages-cache` for a separate Task 13 landing. The second run is a new proposal with its own CLAIMS (only Task 13's units), card and ruling, not a rerun of the first: the tool replaces only its own overlay while it is the chain's last line, and plan 2's overlay sits between them. A `reads`, `new`, `removed` or `other` class is a decision for Paul on #280, not an approval.
- [ ] **Step 2: Independent approval.** Give the card and the branch diff against amadan `main` to a reviewer of the other model family (Astra for this Claude-written branch); record each verdict on #280 with the reviewer, the proposal NAME and the tip.
- [ ] **Step 3: Local gate.** `gofmt -l .` (empty), `go vet ./internal/console/ ./cmd/console/`, `go build ./...`, both cross-compiles, the targeted runs from Tasks 2 to 13, `go test . -run 'TestOperatorPagesCopy|TestConsolePerfCopy' -count=1`, one `nice -n 19` run of `TestClaimConsoleMutationInvariant`, one `go test ./internal/console/ -run 'TestJob|TestLastSeen|TestStatic' -race -count=1`, and the walk with `CI=1`. Update `.amadan/test-weights.tsv` for any new test of a second or more.
- [ ] **Step 4: Push, describe, wait for CI.** `amadan branch describe carlos/platform operator-pages -body -`: what changed, why, the decisions above, the screenshot review notes, the census approval, Task 6A's gate-review verdict on #280. `amadan ci status carlos/platform -branch operator-pages` until exit 0.
- [ ] **Step 5: Squash, re-run CI on the squashed tip, merge** with the `-expect <tip>` form. Rolling waits for Paul's go-ahead and follows the house roll order (dev boxes, dev console, check, flagship boxes, flagship console); after the roll, read `/fleet` on flagship and the Console speed table's `GET /fleet` row.

---

## Self-review

- **Astra round 2 (`d9e0277a`), findings that applied here:** 3, economics initializers run after fragment insertion, with an edit-and-save test after a cold load (Tasks 12, 13); 9, the six account actions are recorded on claim-gated consoles through the gate's `FreeWhenNoApp` rule, with its own gate review (Task 6A; the follow-up discussion is gone); 10, the last-seen hour is reserved under one mutex and write attempts are counted under concurrency (Task 5); 11, swallowed per-item failures mark the run Failed in every pass, with an AST check and an injected alert failure seen on the dashboard (Tasks 7, 9); 12b, plan 2's `HoldNext("list", …)` (no hold helper of this plan's own) and joining in-flight loads through the seams in blocking mode (Task 13); 12c, mux canonicalisation tested apart from the unknown-asset 404 (Task 2).
- **Astra round 3 (`4d963091`), findings that applied here:** 7, the dashboard reads an in-process projection of what is firing now, kept by the watcher from the published objects, one entry per rule, with firing-then-cleared across a recipient change tested (Task 7A, Task 9); 8, explicit walk targets for every query-selected view (`?show=accounts`, searches, pages, every activity kind, an account filter, a deep `before`) over a populated fixture, with a test that each `show` and `kind` has one (Tasks 9, 10, 11); R2-12c, the traversal test follows each hop of the mux's redirect chain to the final 404, apart from the unknown-asset 404 (Task 2). Economics initializers follow plan 2's no-script rule for fragments (the data moves to an attribute) and its `carlos:part` event (Tasks 12, 13).
- **Astra round 7, finding 5:** Task 9's fifteen-minute test runs over the direct seams with an injected server clock (`s.now()`, which `opHostRows` now uses) and asserts no read counts; the cached, zero-read version is Task 13's `TestAttentionAndBoxesAgreeFromTheCache`.
- **Astra round 5, findings that applied here:** 5, the economics listeners read plan 2's `{part, root}` payload and are tested against the real `partloader` (Task 13); 6, the callout and the Boxes table come from one per-request `dashBoxes` slice built from `HostRows` at request time, the separate box part is gone, and the 14-to-16-minute case is tested on the page and after a cold load (Tasks 9, 13); 7, the query-plan witness checks each query's own access pattern, allowing total-count and bounded ordered scans, kind filters go through `audit_by_action` one action at a time, the bite checks are stated correctly, and the scale witness stays (Task 4).
- **Astra round 4, findings that applied here:** 7, active counts are set-based over new covering indexes, with an `EXPLAIN QUERY PLAN` witness over every statement and a scale run (Task 4); 9, each landing branch has its own census NAME, card, overlay and ruling (Branch, Tasks 13, 15); 10, the Activity filter resolves accounts with an operator-only, tombstone-inclusive lookup, and following a deleted account's link is tested (Tasks 4, 11). Plan 2's restricted load environment: every operator load caches only object-store facts, with per-request builders for the rest (Global Constraints, Task 13).
- **Plan 2's read-set redesign (coordinator, 2026-10-25).** This plan no longer leans on a per-door effect table. Only the seven object-store loads above are cached; every SQLite count and list, the job registry and the alert projection are read per request; status words and ages are joined per request; the operator writes (store approve and decline, economics scenario save, architecture refresh) are covered by read-set invalidation with warm-before-write tests (Task 13).
- **Coordinator change (2026-10-25).** The dashboard's Boxes table keeps the mockup's columns from `HostRows` through the view cache (Decisions, Tasks 9 and 13); the spec's "`HostRows`' per-box reads stay off the dashboard" is met by keeping them off the request path of a warm view, with the per-window cost stated in Task 13.
- **Spec coverage.** §3.1: copy in (Task 2), `go:embed`, own origin, long cache, content hash (Task 2), `VERSION` and hash test (Task 2), MPL notice (Task 2, via `LICENSE` since the files carry no header), no `light.js` (not copied), fetches nothing (Task 3's shell test). §3.2: one layout ported from `console.html` (Task 3), brand and account menu with Customer console and Sign out (Task 3), rail order and labels (Tasks 1, 3), below 800 px index and page (Task 3's `/fleet/index`, Task 14), light and dark through the theme (Tasks 2, 14), `operatorOnly` unchanged (Task 3's gate test, every page task). §3.3: dashboard, page header, needs attention with all five conditions, the stats band, the 30-day bars with screen-reader numbers, newest people, latest activity, boxes, background jobs (Task 9); old `/fleet` content to Boxes (Task 8); errors and edge failures out of scope (not built). §3.4: `last_seen` with the hourly throttle (Tasks 4, 5), account-level audit rows and the feed newest-first with an index for time-window counts (Tasks 4, 6, 11), job registry, in-process, Not run yet after restart (Task 7), counts from SQLite and `fleet.json` through the view cache, per-box rows from `HostRows` through the cache too, never on a warm view's request path (Tasks 4, 9, 13), 150 ms and one S3 read (Tasks 9, 13). §3.5: People and accounts (Task 10), Activity (Task 11), Boxes plus jobs (Task 8), Metrics with Console speed, Storage requests, Economics with seg-tabs and a list-bar, Architecture (Tasks 3, 12), old URLs keep working (all registrations kept; `/fleet` stays 200). §3.6: one `<h1>`, rail `aria-current`, no inline style (Task 3, every page), screenshots (Task 14), every page in the walk (Tasks 2 to 13), Luna copy pass (Task 1). §3.7: lands after plan 1, alongside plan 2 and Part 1, Task 13 after plan 2 Task 15.
- **Names that cross plans.** From plan 1: `consolePerfSkip`, `PerfGroups`, `consoleSpeedRows`, `newConsoleFixtureWith`, `newPerfFixture`, `perfInventory`, `perfTargets`, `loadPerfBudgets`, `TestConsoleScreensMeetTheBudget`, the budgets grammar. From plan 2: `viewGet`, `viewMode`, `viewCached`, `viewBlocking`, `errViewPending`, `viewPart`, `renderView`, `getAssembled`, `perfLatency` (`Calls`, `SetFail`, `Keys`, `Writes`, `ResetKeys`, `HoldNext`), `perfQuiesce`/`waitBackground`, `s.bg.Go`, the four partials, Task 8's read-set invalidation (no per-door declaration), `viewLoader`, `viewLoadEnv`, `viewloaders.go` and its `load…` functions (`loadFleetJSON`, `loadBoxSnapshot`, `loadStorePending`, `loadStoreUsage`, `loadMetricsFacts`, `loadEconomicsDay`, `loadArchitectureFacts`), `metricsFacts`, `buildEconomicsView`, and Task 15's seven views. This plan's names used across its own tasks: `assetURL`, `opShell`, `opRail`, `opPage`, `op_top`/`op_bottom`, the `op_*` partials and their data types, `opPages`, `opNumber`, `signInOperator`, `operatorScreens`, `opShellPending`, `assertOpShell`, `deployActions`, `accountAuditActions`, `OperatorCounts`, `DayCount`, `PersonRow`, `AccountRow`, `ActivityFilter`, `FeedRow`, `FiringAlert`, `TouchLastSeen`, `OperatorAccountBySqid`, `opQueryPlans`, `OperatorAccount`, the `opSQL…` constants, `noteSeen`, `alertNow`, `alertsNow`, `seedOperatorScale`, `peopleShows`, `auditAccount`, `jobRegistry`, `jobFailed`, `JobStatus`, `opJobRows`, `opFleetJSON`, `opHostRows`, `opStorePending`, `seedOperatorWorld`, `fleetParts`, `handleFleetPart`.
