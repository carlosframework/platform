# Operator pages on the Rastrillo design system Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Revised 2026-10-26** to match what landed and what was decided since: perf plan 1 merged (`ddf3b929`) and its real names are used below; the navigation round merged (`ed03ca7d`); perf plan 2 (`2026-10-25-console-perf-2-fixes.md`) is cancelled (Paul, 2026-10-26), so this plan has no view cache, no deferred parts and no Task 13; claims are shelved, so Task 6A (the claim-gate audit permit) is gone; the census covers only the root binary (C2, `7c9e9d6a`); review is sized by AGENTS.md "Stopping rules"; Rastrillo moves to v0.29.0; tasks run in an order that shows Paul the admin UI early.

**Goal:** Move every `/fleet*` operator page into a Rastrillo v0.29.0 console shell (bar, rail, `rst-page`), add a dashboard at `/fleet` that says who is using the platform, what they are doing and whether everything is running, add People and accounts and Activity pages, move today's `/fleet` content to Boxes, and record what the dashboard needs and the console does not record yet (last seen, account-level activity, background job status).

**Architecture:** Rastrillo's stylesheets and three scripts are copied byte for byte into `internal/console/static/rastrillo/`, embedded, and served by the console at content-hashed URLs; a `VERSION` file records the tag, commit and every file's SHA-256, and a test holds the copies to it. A second layout, `op_top`/`op_bottom` in `templates/opshell.html`, is parsed into the same template set as the customer `top`/`bottom` and never shares a name with it; operator templates call it, customer templates are untouched. Operator markup is hand-written in Rastrillo's attribute vocabulary (as the approved mockup is) through small console partials (`op_*`) ported from v0.29.0's `ui/partials`. New SQLite reads live in `opstore.go`; a column (`users.last_seen`) and the operator indexes arrive in the store's existing additive-migration style. Every `Start*` worker reports each run to an in-process job registry. Remote reads: the dashboard and Boxes read exactly what today's `/fleet` reads (`status/fleet.json`, the box reports behind `HostRows`, and for a store operator the storage queue), each once per view, straight from the bucket. There is no cache in this plan (see "Decisions": operator pages are seldom viewed, so `/fleet` and `/fleet/boxes` keep honest `over:` records).

**Tech Stack:** Go 1.26, `html/template` (one set parsed from `templates/*.html`), `embed`, `net/http` mux patterns via `registerRoute`, SQLite (`modernc.org/sqlite`) through `console.Store`, Rastrillo v0.29.0 CSS/JS (copied, MPL-2.0), headless Chromium for screenshots.

**Spec:** `docs/superpowers/specs/2026-10-25-console-ux-perf-design.md`, Part 3 (§3.1 to §3.7) and the Constraints section. Read Part 2 too: this plan lives inside its 150 ms rule, with the one recorded exception above. The approved mockup is `/home/paulca/.cache/tmp/console-ux-perf/.superpowers/brainstorm/2160157-1792951277/content/fleet-dashboard.html`: it is the target markup. Where this plan and the spec disagree, the spec wins and the plan is the bug, except where "Decisions" records a later ruling.

**Related work, consumed by exact name (do not re-plan it):**
- Perf plan 1, `2026-10-25-console-perf-1-measure.md`, MERGED `ddf3b929`. On `main`: `internal/perf` (the middleware behind `Server-Timing`), `consolePerfSkip` (`internal/console/server.go`, today `r.URL.Path == "/healthz"`), `Server.PerfGroups`, `consoleSpeedRows` (`perfspeed.go`) and the Console speed section of `metrics.html` (`<h2 id="console-speed">`, copy rows `CPF-*` gated by `approved_console_perf_copy_test.go`), `internal/s3fake`, and the CI walk in `internal/console/perfwalk_test.go`: `newPerfFixture(t) (*consoleFixture, *perfLatency)` (over `newConsoleFixtureWith` and `consoleFixtureOptions{WithKey, S3, AppClient, Wrap, WrapReleases}`), `perfSeed`, `perfTargets(fx) map[string][]perfTarget` (`perfTarget{Path, Expect, Anonymous}`; only screens with a path parameter, or that do not answer 200 at their bare path, need an entry), `perfWalkTargets`, `perfStructural`, `perfInventory(entries []claimEntry)` (`perfbudgets_test.go`), `loadPerfBudgets`, `perfQuiesce`, `perfColdReset`, `TestConsoleScreensMeetTheBudget`, `TestPerfSessionS3Requests` (ceiling in `testdata/perf-session-s3.txt`), and `testdata/perf-budgets.txt` with its four record kinds (`over:`, `calls <n>:`, `deferred:`, `skip:`). `perfLatency` has `Enable`, `Calls() (s3, host int64)`, `Fake() *s3fake.Server` and `AppClient`; the fake's `OnRequest` hook records or fails requests. There is no `latencyStore`, no `fx.clock` and no `Server.now`.
- `console-perf-quick-wins` (plan `2026-10-26-console-perf-quick-wins.md`, which replaces the cancelled perf plan 2), about to merge: the per-app frame cache (`appframe.go`, `Server.frames`), the account-manifest memo (`Server.manifestSeen`), the per-request memo for GET and HEAD (`reqmemo.go`: `memoize`, `s.loadBoxes`, `s.liveEdges`, `s.instancesManifest`, installed by `registerRoute`), settings sections reading only what they show, and in `perfquickwins_test.go` the test helper `recordS3(lat, fail func(s3Req) bool) *s3Recorder`, which records every S3 request the fake answers (method, key or listing prefix) and fails the ones `fail` names with a 403. It also rewrites the `/fleet*` `over:` records in `perf-budgets.txt` and lowers the session ceiling to 320. This plan uses none of its caches (the frame cache and the memo cover app pages; no operator page reads one object twice) but uses `recordS3` from Task 7A on, and edits the same `perf-budgets.txt` lines.
- Perf plan 2, `2026-10-25-console-perf-2-fixes.md`: CANCELLED (Paul, 2026-10-26), will not be built. Nothing here depends on it: no `viewGet`, `viewLoadEnv`, read-set invalidation, deferred parts, `partloader`, `carlos:part`, `HoldNext`, `waitBackground` or loaders.
- The navigation round, `2026-10-25-console-ux-nav.md`, MERGED `ed03ca7d`. It changed the customer layout and the customer fleet pages (`layout.html`, `fleets.go`, `fleet_byo.html`) and left the operator templates (`fleet.html`, `store_approvals.html`, `metrics.html`, `economics.html`, `economics_accounts.html`, `architecture.html`, `fleetdetail.html`) as they were. This plan rewrites the first six and does not touch `fleetdetail.html` or `layout.html`. No conflict.

**Branch:** `operator-pages`, cut from amadan `main` (after plan 1 and the navigation round). Rebase it onto `main` once `console-perf-quick-wins` has merged, and before Task 7A (which uses `recordS3`) and Task 8 (which edits the `/fleet` records in `perf-budgets.txt` that quick-wins rewrites). This branch merges after `console-perf-quick-wins`. Everything lands as one merge.

**Task order and review (AGENTS.md "Stopping rules", rules 3, 1 and 6).** Tasks run in number order, which puts the shell and the dashboard first: Tasks 1 to 3 (copy, assets, shell), then the dashboard's data (Tasks 4, 5, 6, 7, 7A), then Boxes (Task 8: the dashboard replaces today's `/fleet`, so that content needs its new home first, and Task 8 defines the reads the dashboard shares), then the dashboard (Task 9; its Step 6 screenshots go to Paul as soon as it is done), then People (Task 10) and Activity (Task 11), then the moved pages (Task 12), screenshots (Task 14), close-out (Task 15). There is no Task 6A and no Task 13. Own Astra review, one per task, at most three rounds, stopping at the first round with no P1: **Task 4** (schema and migration), **Task 5** (a write on the session path and an in-process throttle), **Tasks 7 and 7A together** (the registry touches every background pass; the alert projection is an in-process cache). Every other task is covered by the one whole-branch review in Task 15. Brief every reviewer from `docs/superpowers/reviews/REVIEW-BRIEF-TEMPLATE.md`, carrying the round history.

## Global Constraints

Every task's requirements include this section.

- **Copy first.** Task 1 builds `docs/superpowers/plans/2026-10-25-operator-pages-copy.md`: every new or changed user-facing string (rail labels, headings, subheads, stat labels and notes, callout items, status words, table headings, empty states, job names, activity kinds, the stored Detail text of the new audit actions). A Luna pass (`codex exec -m gpt-5.6-luna`) reviews it before any template carries it. Later tasks write the approved text verbatim and add their ids to `operatorPagesCopyBuilt`. A string not in the record is not written.
- **House voice.** No em dashes in a new or changed string: a full stop and a new sentence, continuing in lower case. Human text only: log lines, diagnostics, route patterns, rule and job identifiers, JSON keys and data values (box labels, load words from `fleet.json`) are not copy. Strings that move unchanged from today's operator templates are not rows and are carried verbatim (count each one at the base commit with `git grep -n` before touching it).
- **No tenant names** in code, tests, fixtures or copy. Neutral names only: `shop`, `notes`, `example.com`, `fleet-a`, `box-1`. The existing fixtures (`kass`, `ops`/`bab`, `paul@keymail.dev`, the `ada-stargazing` and `grace-kayaking` box labels) may be reused, never newly introduced. The brand in copy is `<brand>` (`page.Brand`), never a literal product name.
- **The budget.** No new polling, no timers, no new per-box reads, and S3 requests must not go up. Screens that read only SQLite or memory (`/fleet/index`, `/fleet/people` and its views, `/fleet/activity` and its views) answer within 150 ms with zero remote calls and carry no `perf-budgets.txt` record. The dashboard (`GET /fleet`) and Boxes (`GET /fleet/boxes`) read exactly what today's `/fleet` reads: `status/fleet.json` once, the `status/boxes/` listing and each box report once (`HostRows`), and, for a store operator, the storage queue once. Each keeps an honest `over:` record with its measured count (today's `/fleet` record says 8 S3 calls warm and cold, median about 260 ms). Task 9 asserts that no key is read twice in one view. Every new screen is in plan 1's walk (`TestConsoleScreensMeetTheBudget`).
- **No cache in this plan.** Perf plan 2 is cancelled, and operator pages are seldom viewed, so a short-TTL cache for `fleet.json` and the box reports would buy little and need its own review and invalidation on operator writes. *(My call, from the coordinator's "prefer the simpler option", 2026-10-26.)* The request memo from `console-perf-quick-wins` is installed on every GET by `registerRoute`, so operator pages get it for free, but no operator page needs it: each reads each object once. The two in-process things this plan keeps (the job registry and the alert projection) are state the console's own passes publish, not copies of bucket objects. SQLite counts and lists, box status words, the "is the summary old" test and the storage count are computed per request.
- **Gates unchanged.** `operatorOnly` (`server.go`, today `:3357`) is the first call of every operator page handler; `storePageOperator` (`storepage.go:119`) stays the gate of `/fleet/store`; `handleEconomicsAccounts`' own copy of the gate stays as it is. Every refusal is the byte-identical missing-route 404. The console's security gate order (session, CSRF, owner, `requireFreshAuth`) is unchanged. No new POST door. The claim SQL gate (`store_gate.go`) is not touched: claims are shelved (Paul, 2026-10-25/26) and no host-claim console is deployed.
- **Production wiring.** Console tests build the server with `NewServer` through `newConsoleFixture`/`newConsoleFixtureWith` or `newPerfFixture` (the constructor `cmd/console` calls) and sign in through `signInPaul`. Tests that count or fail S3 requests use `newPerfFixture` (the real S3 client over `internal/s3fake`) with `recordS3`. Store tests open the database with `Open` (the flag-off constructor `openConsoleDB` uses). A pure unit test says "not acceptance" in its doc comment.
- **Targeted local tests.** `go test ./internal/console/ -run 'TestName' -count=1`; never `make test`, never a whole-package run. `TestClaimConsoleMutationInvariant` only under `nice -n 19`, once per task that changes routes. `gofmt -l .` empty, `go vet ./internal/console/ ./cmd/console/`, `GOOS=darwin GOARCH=arm64 go build ./...` and `GOOS=windows GOARCH=amd64 go build ./...` before every push. `GOFLAGS=-buildvcs=false` if the sandbox refuses VCS stamping.
- **Go cache:** leave `GOCACHE`, `GOMODCACHE` and `GOTMPDIR` at their defaults (`~/.cache/go-build`). Run go with the sandbox off if the default cache is read-only.
- **Fetches nothing from anywhere.** Every stylesheet and script an operator page loads is served by the console from `/static/`. No CDN, no webfont, no remote URL in a `<link>` or `<script>`.
- **No inline styles.** No operator page carries a `style` attribute or a `<style>` element. The chart bars' heights are attribute values styled by `static/ops.css` (`co-h="0"` to `co-h="20"`). The console's own CSS for operator pages uses the `co-` prefix and lives in `static/ops.css`.
- **Scratch.** Under a directory made with `mktemp -d "$TMPDIR/…"`, removed by its exact path with `rm -r -- "$DIR"`. Never delete by pattern or glob. Nothing started (Chromium, test servers) outlives the task. Test servers bind `127.0.0.1` (`httptest.NewServer` does).
- **Commit per task.** Every commit message ends with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`. One amadan task per plan task on the branch, advanced as each closes. A new top-level `internal/console` test taking a second or more gets a row in `.amadan/test-weights.tsv`.
- **Merge main first.** Before the branch review and before merging: `git fetch origin && git merge origin/main` (with `console-perf-quick-wins` already in it), re-run Task 15's census card, push, wait for CI on that tip, merge with `amadan branch merge carlos/platform operator-pages -expect <tip> -message "..."`. Never a bare `amadan branch merge`.
- **Review budget.** AGENTS.md "Stopping rules": own reviews only for Tasks 4, 5 and 7 with 7A (see "Task order and review"), one whole-branch review in Task 15, at most three rounds each, P3s to a follow-up list on the branch.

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
- **Copied files:** `tokens.css`, `themes/day.css` (as `day.css`), `shell.css`, `shell.js`, `rastrillo.js` (its light dismiss closes the bar's menus on Escape and an outside click; its polling section stays inert because no operator page emits `data-poll`, and its colour-scheme handler because none carries `rst-scheme`), `anchor.js` (new in v0.29.0's console layout: keeps a dropdown's menu on screen in a browser without CSS anchor positioning; the account menu and the filter dropdowns need it), and Rastrillo's `LICENSE`. Not copied: `light.js` (the spec leaves it out) and `busy.js`. The v0.29.0 files carry no per-file licence header, so the MPL-2.0 notice is the copied `LICENSE` plus a line in `VERSION`.
- **Rastrillo v0.29.0** (released 2026-10-26, commit `3aa8f377`), the newest released tag, not v0.28.0. The mockup was rendered from the scaffold-shapes checkout, whose `ui/tokens.css`, `ui/themes/day.css` and `ui/shell.css` are byte-identical to v0.29.0's (checked 2026-10-26; v0.28.0's `tokens.css` and `day.css` differ by about 2,100 and 490 diff lines: v0.29.0 is "a new look for `day`"). Every `rst-*` attribute and class the mockup uses exists in v0.29.0 (checked). So the pinned tag matches the approved look; Task 14 still compares. *(Changed from v0.28.0 on 2026-10-26.)*
- **The phone index:** a new screen `GET /fleet/index` renders the shell with `view="index"`. Every other operator page's back control is `/fleet/index#nav-<key>`. The dashboard is a content page, so a phone opens `/fleet` on the dashboard, not on the list.
- **One `<h1>`:** the bar's `<h1 rst-shell-title>` is rendered only on the index view; every content page's one `<h1>` is its page header.
- **Customer console link:** `/`, which already sends a signed-in person to the account they last used.
- **The rail hides Storage requests** from an operator who is not on `CARLOS_STORE_OPERATORS`, because `/fleet/store` answers them 404. The dashboard's storage item follows the same rule.
- **Each moved page's `<h1>` becomes its rail label** (Metrics, Storage requests, Economics, Architecture), with a one-line subhead from the copy record. Every other string on a moved page moves verbatim, including today's em dashes, which are left for a later copy pass so that this branch changes what Part 3 says it changes.
- **Dashboard Boxes table keeps the mockup's columns** (Paul approved the mockup as "perfect"; coordinator, 2026-10-25): Box, Status, Region, Load as a meter, Last report per box. The per-box data comes from `HostRows` (`status/boxes/*.json`), read on the request path once per view, exactly as today's `/fleet` reads it. This overrides the spec's "`HostRows`' per-box reads stay off the dashboard": with perf plan 2 cancelled there is no cache to put them behind, and operator pages are seldom viewed, so the dashboard costs what today's `/fleet` costs and keeps an honest `over:` record (coordinator, 2026-10-26). Rows are joined by label with `fleet.json`'s `FleetBox` (for the load word). The meter is memory in use (`MemTotalBytes - MemAvailBytes` over `MemTotalBytes`), the same fraction the load word is banded from (`status/snapshot.go:1023`); its text is the whole percentage. Last report is `ago` of `HostRow.LastSeen` with `fmtTime` as the `title`. A silent box shows OPS-76 for load, as the mockup does.
- **Box status words:** Stale when `fleet.json` itself is older than `3 × status.SnapshotPeriod` (every row); else Silent when `HostRow.Stale` (or `FleetBox.Stale` for a box `HostRows` did not list); else Busy when the load word is `busy` (warning tone) or `critical` (negative tone); else Healthy.
- **Attention tone:** negative when a service is down; warning for any other item; positive when there are none. Not an attention item: no `fleet.json` yet (that is the Boxes section's empty state).
- **Windows:** all UTC. "This week" is the last 7 × 24 h; "last week" the 7 × 24 h before it; "today" since UTC midnight. "Active" is `last_seen` in the window or a session created in it (sessions are purged at 30 days, so the 30-day number is right from the first day, before `last_seen` has filled). Deploys are audit rows with action `promote` or `rollback`. Apps are rows with `deleted_at = 0`; new accounts count accounts created in the window, deleted since or not.
- **Deltas:** "+n on last week" positive tone, "−n" (U+2212) neutral tone, same neutral. A fall in sign-ups is not an error, so it is never red.
- **Bars:** 30 bars, the oldest first, today last, zero days filled. Height bucket `co-h` = round(20 × n / max), at least 1 for a non-zero day, 0 for all when max is 0. The bars are `aria-hidden`; a visually hidden table (`class="rst-sr-only"`) carries day and count.
- **Newest people:** Account is the account of the person's earliest live membership (else `none`); Apps counts live apps they created (`apps.created_by`).
- **People and accounts:** one page with `seg-tabs` People and Accounts (`?show=accounts`), each with its own search (`q`, literal, at most 100 characters) and numbered pages of 50. Accounts lists live accounts only.
- **Activity:** newest first by `audit.id`, 50 per page, keyset paging (`before=<id>`, links Newest and Older) because `OFFSET` over the audit table grows. Kinds: Everything, Deploys (`promote`, `rollback`), Sign-ins (`signin`, `first-signin`), Accounts and invites (`account-created`, `account-deleted`, `invite-sent`, `invite-accepted`), Other changes (everything else). The account filter is `?account=<sqid>`, reached from the Account column's links; an unknown sqid is an empty feed. The What column is the row's stored `Detail`, as the app Activity tab shows it.
- **Account-level audit rows** have `app = ""`. Sign-ins carry `account_id = 0`; invites and account events carry their account. They are written normally through `RecordActivity`, with no gate change. Claims are shelved (Paul, 2026-10-25/26): no host-claim console runs, so the claim gate's `audit` triggers (`store_gate.go`) are not changed and the earlier Task 6A is dropped. On a store opened with `OpenGated` the insert would be refused; `auditAccount` logs that and the action goes on.
- **Last seen** is written by `session()`, by `cliRoute` for person principals (`PrincipalUser`), by `cliUser`, and by `finishSignin`: at most once an hour per address per process, `UPDATE users SET last_seen = ? WHERE address = ? AND last_seen < ?`. The hour is reserved atomically: one mutex guards the check and the reservation together (`Server.seenMu`, `Server.seen map[string]time.Time`), and the write happens after the lock is released, so concurrent requests after expiry make exactly one write attempt.
- **Job registry:** keyed by the console worker names `registerClaimWorkers` registers (`claim_workers.go`; 25 on `main` on 2026-10-26), seeded at `NewServer` as "Not run yet". A pass reports each run with `s.jobs.Run(ctx, "<worker name>", pass)`. Every pass, whether it returns an error or not, also marks the run failed with `jobFailed(ctx, err)` at each site that logs a failure and carries on (a per-item read, parse or write that is stepped over, as `alertPass` does at `alertwatch.go:121-129` before returning nil): one item failing marks the run Failed, and the pass carries on as today. A test walks the listed pass functions and refuses a swallowed failure log without `jobFailed`. A worker that returns without ever reporting a run is not configured here and drops out of the table. Display order is by label.
- **Old `/fleet` content:** `/fleet` keeps answering 200 (now the dashboard), so no HTTP redirect is needed. Every in-console link to that content (`store_approvals.html:3`, tests, claim probes) moves to `/fleet/boxes`, and the dashboard links there. No other URL changes.
- **Firing alerts are current state, not notification history.** `alert_seen` records what each recipient was told (and geoip's `geoip@N` reason rows), so it cannot say what is firing now. The alert watcher keeps an in-process projection instead (`Server.alertsNow`), replaced box by box on every pass from the published `alerts/boxes/<box>.json` objects it already reads: one entry per firing `(box, rule)`, with `since` from the rule's `FiredAt`. A box whose object failed to read or parse keeps its previous entries; a box whose object is gone is dropped. Before the first pass after a start the projection is "not known yet" and the dashboard lists no alert item. On a console with no keymail sender `alertPass` returns before reading anything (as today, so no new S3 reads); there the projection stays unknown and the Metrics page remains where alerts show. The claim runtime's receipt-database pages (`claim_runtime.go:315`, host-claim only) are not bucket alerts and stay off the dashboard this round. *(My call: in-process like the job registry, because the watcher reruns at start.)*
- **Economics scripts stay where they are.** With no deferred parts, each economics page's inline script and its `econ-data` block stay in the page verbatim; only the markup around them is re-dressed (Task 12). *(The earlier initializer and `data-econ` move existed only for plan 2's deferred fragments and is dropped.)*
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
| `internal/console/jobs.go`, `jobs_test.go` (create) | the registry, `jobFailed`, labels | 7 |
| `internal/console/alertnow.go`, `alertnow_test.go` (create); `alertwatch.go` (modify) | what is firing now, kept by the watcher | 7A |
| every `Start*` file listed in Task 7 (modify) | each run reports | 7 |
| `internal/console/opboxes.go`, `templates/ops_boxes.html` (create); `templates/fleet.html` (delete) | Boxes | 8 |
| `internal/console/opdashboard.go`, `opdashboard_test.go`, `templates/ops_dashboard.html` (create) | the dashboard | 9 |
| `internal/console/oppeople.go`, `oppeople_test.go`, `templates/ops_people.html` (create) | People and accounts | 10 |
| `internal/console/opactivity.go`, `opactivity_test.go`, `templates/ops_activity.html` (create) | Activity | 11 |
| `templates/store_approvals.html`, `metrics.html`, `economics.html`, `economics_accounts.html`, `architecture.html` (modify) | moved into the shell | 3, 12 |
| `internal/console/server.go` (modify) | registrations near `:1461-1477`, `page` fields, `handleFleet` replaced | 3, 8, 9, 10, 11 |
| `internal/console/opshots_test.go` (create) | opt-in screenshots | 14 |
| `internal/console/testdata/claim-routes.txt`, `claim_invariant_fixtures_test.go`, `claim_invariant_probes_read_test.go` (modify) | route census and probes for each new route | 2, 3, 8, 9, 10, 11 |
| `internal/console/testdata/perf-budgets.txt` (modify), `server.go` (`consolePerfSkip`), `perfwalk_test.go` (`perfTargets`, `perfSeed`) | records for new screens; `consolePerfSkip` covers `/static/`; walk targets and seeds | 2, 8, 9, 10, 11 |

---

### Task 1: Copy record and Luna pass

**Files:**
- Create: `docs/superpowers/plans/2026-10-25-operator-pages-copy.md`
- Create: `approved_operator_pages_copy_test.go`
- Create: `docs/superpowers/plans/LUNA-COPY-BRIEF-OPERATOR-PAGES.md`, `docs/superpowers/plans/LUNA-COPY-REVIEW-OPERATOR-PAGES.md`

**Interfaces:**
- Produces: rows `OPS-1` to `OPS-153`, all `approved`; `var operatorPagesCopyBuilt = []string{}` in the gate (later tasks append the ids they write). Placeholders are `<name>` in the record, and the gate checks the fixed text between them, as the moves gate does.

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
| OPS-149 to OPS-153 | `jobs.go` | labels for the five workers registered since the list above was drawn (2026-10-26): StartBillingSyncPass "Billing sync", StartLifetimesCutoverWatch "Lifetimes switch-over check", StartLifetimeRecoveryPass "Lifetime recovery", StartIncarnationMigrationPass "Incarnation migration", StartEgressReport "Egress report". If `registerClaimWorkers` names another worker when Task 7 starts, add a row for it the same way and send it through Luna before Task 7 writes it. |

A row's file is where the gate looks for its text; a later page that shows the same words carries them too, unchecked.

- [ ] **Step 1: Write the record** with the rows above as `pending`, one row per id (expand the grouped rows), a placeholder note (`<n>` a whole number of 2 or more where a singular row exists; `<age>` a `humanAge` value; `<brand>` the console's name), and the house rules section copied from `2026-10-24-edge-asset-cache-copy.md`. Header text: where each string shows (an operator-only console; the rail on every page; the dashboard's sections), that strings moved unchanged are not rows, and that OPS-131 to OPS-136 are stored in audit rows at write time.
- [ ] **Step 2: Write the gate** `approved_operator_pages_copy_test.go` with `TestOperatorPagesCopyInventory` (every row parses, ids unique, no em dash in any text, 153 rows) and `TestOperatorPagesCopyBuiltRowsAreApprovedAndPresent` (every id in `operatorPagesCopyBuilt` is `approved` and its fixed text is in its file).
- [ ] **Step 3: Run** `go test . -run 'TestOperatorPagesCopy' -count=1`. Expected: PASS (nothing built).
- [ ] **Step 4: Write the brief** `LUNA-COPY-BRIEF-OPERATOR-PAGES.md`: Paul delegated plan copy; read the record, spec §3.2 to §3.5 and the mockup; house rules (no em dashes, full stop and a lower-case continuation; plain words; neutral names; keep every `<placeholder>`; rail and tab labels stay short nouns; status words stay one word; facts unchanged); flag anything not human text. Output: a table `id | current | new | why`, a flags list, one count line. Commit the record, gate and brief so Luna reviews a fixed commit.
- [ ] **Step 5: Run Luna** from a script file under a scratch dir, with the sandbox off (codex writes under `~/.codex`):

```bash
codex exec -m gpt-5.6-luna -c model_reasoning_effort="medium" -s read-only \
  -c 'sandbox_permissions=["disk-full-read-access"]' \
  -C /home/paulca/amadan.net/carlos/platform/.claude/worktrees/operator-pages \
  -o docs/superpowers/plans/LUNA-COPY-REVIEW-OPERATOR-PAGES.md \
  "Read docs/superpowers/plans/LUNA-COPY-BRIEF-OPERATOR-PAGES.md and follow it." </dev/null
```

Expected: the review file exists with a changes table, and its header does not say `reasoning effort: none`.
- [ ] **Step 6: Apply Luna's text verbatim**, mark every row `approved` with "approved by delegation to Luna, 2026-10-25". Rows Luna flags as fact or scope questions go to Paul; only the tasks that write those rows wait.
- [ ] **Step 7: Run the gate**, expected PASS; temporarily set one row `pending` and add its id to `operatorPagesCopyBuilt`, confirm FAIL, revert. Commit, message `operator pages: copy record and Luna pass`.

### Task 2: Rastrillo v0.29.0 copied in, served at hashed URLs

**Files:**
- Create: `internal/console/static/rastrillo/{tokens.css,day.css,shell.css,shell.js,rastrillo.js,anchor.js,LICENSE,VERSION}`, `internal/console/static/ops.css` (a header comment only in this task)
- Create: `internal/console/assets.go`, `internal/console/assets_test.go`
- Modify: `internal/console/server.go` (`"asset": assetURL` in the template FuncMap; `s.registerRoute("GET /static/{hash}/{file...}", s.handleStatic)` beside `GET /{$}`; `consolePerfSkip` also skips paths under `/static/`)
- Modify: `internal/console/icons.go` (six Lucide icons: `menu`, `circle-check`, `circle-x`, `info`, `search`, `x`, vendored as the file's existing ones are)
- Modify: `internal/console/testdata/perf-budgets.txt` (`GET /static/{hash}/{file...} skip: static asset, not a screen; consolePerfSkip leaves it unmeasured`; the screen has path parameters, so without this record `perfStructural` fails the walk)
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
for f in tokens.css themes/day.css shell.css shell.js rastrillo.js anchor.js; do git -C "$R" show "v0.29.0:ui/$f" > "$D/$(basename "$f")"; done
git -C "$R" show v0.29.0:LICENSE > "$D/LICENSE"
```

`VERSION` (comment lines start `#`):

```
# Rastrillo design-system files, copied unmodified from the tag below.
# Never edit them by hand: re-copy from a tag and update this file.
# Licence: MPL-2.0, see LICENSE. The upstream files carry no per-file header.
tag v0.29.0
commit 3aa8f377718f244f1b9c0a8fb70362e39e8d6d04
file tokens.css ui/tokens.css 8a99d7e8512d89d8d2469545b57eef670836a376d1fbdbf5e26096aa9241234c
file day.css ui/themes/day.css 2deaa9f663d9929cfa9238d60ed0e532dc552313d5838b8e0d076f9991b4907f
file shell.css ui/shell.css 566f7dfb5f3907f12b7de92d133e5430ad4537892e9e55578665a849353fb108
file shell.js ui/shell.js 6fa4c282e48d2c63b30d84ce990bf3b8fbec8a717624e3fafb73e6d3d2ac34d7
file rastrillo.js ui/rastrillo.js 13a8ca6fa9ac25833f6485ab50a521dff7bd811372025dc5141b96522b60098b
file anchor.js ui/anchor.js 9a015c586428d682f5d00eb5ec33df316e48bcf2c4b6418b83400eec70c3ba08
file LICENSE LICENSE 3f3d9e0024b1921b067d6f7f88deb4a60cbe7a78e76c64e3f1d7fc3b779b9d04
```

- [ ] **Step 1: Write the failing tests** in `assets_test.go`:
  - `TestRastrilloCopiesMatchVersion`: parse `static/rastrillo/VERSION`; `Tag == "v0.29.0"`; the set of `Files` names equals the directory's files minus `VERSION`; each file's SHA-256 equals its line. A one-byte edit to any copy fails it (check by hand once).
  - `TestRastrilloCopiesMatchTheTag`: skipped unless `RASTRILLO_REPO` is set; for each line, `git -C $RASTRILLO_REPO show <tag>:<source>` equals the file byte for byte, and `git rev-list -n1 <tag>` equals `Commit`.
  - `TestStaticAssetsAreServedWithLongCache` (on `newConsoleFixture`, signed out): GET `assetURL("rastrillo/tokens.css")` answers 200, `text/css; charset=utf-8`, the immutable `Cache-Control`, `nosniff`, and the file's bytes; the same for `shell.js` with `text/javascript; charset=utf-8`; a HEAD answers 200 with no body.
  - `TestStaticStaleHashServesCurrentWithoutLongCache`: `/static/000000000000/rastrillo/tokens.css` answers 200, the current bytes, `Cache-Control: no-cache`.
  - `TestStaticUnknownFileIs404`: `/static/<hash>/rastrillo/nope.css`, `/static/<hash>/rastrillo/VERSION/x` and `/static/<hash>/server.go` reach `handleStatic` and answer the mux's missing-route 404 body.
  - `TestStaticPathIsCanonicalisedByTheMux`: with the fixture's browser (redirects not followed, `server_test.go:138`), follow the chain one hop at a time: `/static/<hash>/../server.go` answers `301` with `Location: /static/server.go` (ServeMux cleans the path); `/static/server.go` answers `301` with `Location: /static/server.go/` (the mux adds the slash the `{file...}` wildcard needs); `/static/server.go/` reaches `handleStatic` with `{hash}` `server.go` and an empty file and answers the missing-route 404. No hop serves a file. This is separate from `TestStaticUnknownFileIs404`, which covers the lookup's own 404 on paths the mux leaves alone.
  - `TestAssetURLPanicsOnUnknownName`.
  - `TestStaticIsNotMeasured`: after a GET of an asset, no `fx.srv.PerfGroups()` group names `/static/`, and the response has no `Server-Timing`.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestRastrillo|TestStatic|TestAssetURL' -count=1`. Expected: FAIL.
- [ ] **Step 3: Copy the files, write `VERSION`, implement** `assets.go`, the FuncMap entry, the route, the icons, the `consolePerfSkip` change and the `skip:` record. Add the census line, fixture and probe.
- [ ] **Step 4: Run** Step 2's command, `go test ./internal/console/ -run 'TestTemplateIconSlugsAllExist|TestClaimConsoleRouteCensus|TestPerfInventory|TestPerfBudgetsFileParses|TestHealthzIsNotMeasured' -count=1`, `nice -n 19 go test ./internal/console/ -run '^TestClaimConsoleMutationInvariant$' -count=1` (runs the new probe), `RASTRILLO_REPO=/home/paulca/amadan.net/rastrillo/rastrillo go test ./internal/console/ -run TestRastrilloCopiesMatchTheTag -count=1`, and both cross-compiles. Expected: PASS.
- [ ] **Step 5: Commit**, message `console: Rastrillo v0.29.0 stylesheets and shell scripts, copied and served at hashed URLs`.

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
  - partials in `opparts.html`, each one v0.29.0's `ui/partials/<name>.html` markup with `{{T …}}` replaced by the approved rows, `{{number}}` by preformatted strings and `{{icon}}` by the console's `icon`: `op_page_header` (`page-header`), `op_status` (`status-pill`), `op_stat` (`stat`), `op_empty` (`empty-state`, no CTA), `op_meter` (`meter`), `op_seg_tabs` (`seg-tabs`), `op_dropdown` (`dropdown`), `op_list_bar` (`list-bar` with `list-bar-search` inlined), `op_pagination` (`pagination`). Task 7 adds `op_jobs`.
  - test-only in `opshell_test.go`: `func signInOperator(t *testing.T, fx *consoleFixture) *http.Client` (`signInPaul`, `SetOperator(true)`, `fx.srv.cfg.StoreOperators = []string{"paul@keymail.dev"}` as `storepage_test.go:197` does); `func operatorScreens(fx *consoleFixture) []string`: every path from plan 1's `perfInventory(fx.srv.claimEntries.snapshot())` under `/fleet` with no path parameter, minus screens with a `skip:` record; `var opShellPending = map[string]bool{"/fleet": true, "/fleet/metrics": true, "/fleet/economics": true, "/fleet/economics/accounts": true, "/fleet/architecture": true}` (later tasks delete entries; Task 12 leaves it empty and Tasks 8 to 11 never add to it); `func opRailKeyFor(path string) string` (the longest `opRail` `Href` that prefixes `path`; `/fleet/index` is `""`); `func assertOpShell(t *testing.T, path, body string)`.

`op_top` is v0.29.0's `ui/layouts/console.html` ported by hand, in the same DOM order: `<!doctype html><html lang="en" dir="ltr">`, `<title>{{.Title}} · OPS-1</title>`, `<link>`s to `asset "rastrillo/tokens.css"`, `"rastrillo/day.css"`, `"rastrillo/shell.css"`, `"ops.css"`; `<script defer src=rastrillo.js>`, `<script defer src=anchor.js>`, `<script defer blocking="render" src=shell.js>` (v0.29.0's order, minus `busy.js` and `light.js`); `<div rst-shell-console="{{.Op.View}}">`, the skip link (OPS-2), the bar with `<h1 rst-shell-title>` only when `.Op.View` is `index`, the brand link (OPS-1, `href="/fleet"`), the `rst-shell-menu` disclosure (OPS-3 with `icon "menu"`, the profile avatar placeholder and `.Address`), the tail with `rst-shell-who` (`.Address`) and the `rst-shell-account` dropdown whose summary is `.Address` and whose menu holds `<a href="/">OPS-5</a>` and a POST form to `/auth/signout` carrying `.CSRF` with a `<button type="submit">OPS-6</button>`; the back strip `<a href="{{.Op.Up}}" rel="up">OPS-4</a>`; the rail `<nav rst-shell-nav aria-label="OPS-7">` with one `<a id="nav-<key>" href>` per `opRail .Op` item, `aria-current="page"` on the one whose key is `.Op.Rail`; then `<main rst-shell-main id="main"><div rst-page>`. `op_bottom` closes them, puts today's footer line (moved verbatim from `layout.html:598`) in `<footer rst-shell-foot>`, and closes the document. Neither includes anything from `layout.html`. The account menu's form reuses the gate the customer header's sign-out form uses; nothing about sign-out changes. *(My call: the shell's per-page blocks become `opShell` fields because one shared template set cannot redefine a block per page.)*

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
- [ ] **Step 6: Task review (schema and migration).** One Astra review of this task's diff from `REVIEW-BRIEF-TEMPLATE.md`, round budget three, stopping at the first round with no P1. What to check: the migration is additive and idempotent on a production-sized `console.db` (no table rewrite, no lock held for long: one `ALTER TABLE ... ADD COLUMN` with a constant default and `CREATE INDEX IF NOT EXISTS`), a console rolled back to the previous release still opens the migrated database, the query-plan witness checks what runs, and the search escaping is literal. Apply P2s without reopening; P3s to the branch's follow-up list.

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
- [ ] **Step 6: Task review (session path).** One Astra review of this task's diff, same budget as Task 4. What to check: no call site runs before its gate has passed (a refused session, token or sign-in writes nothing), a failing write never fails or slows the request beyond one indexed `UPDATE`, the reservation is atomic, and the `seen` map cannot grow without bound from unauthenticated input (it is keyed only by addresses that passed a gate).

### Task 6: Account-level activity rows

**Files:**
- Create: `internal/console/opaudit.go`, `internal/console/opaudit_test.go`
- Modify: `internal/console/emailsignin.go` (`finishSignin`), `internal/console/server.go:2382-2400` (`mintAccount`), `:2628` (invite sent), `:2836` (invite accepted), `internal/console/ownership.go:168` (account deleted)

**Interfaces:**
- Consumes: `Store.RecordActivity`, approved OPS-131 to OPS-136.
- Produces:
  - `const ( auditFirstSignin = "first-signin"; auditSignin = "signin"; auditInviteSent = "invite-sent"; auditInviteAccepted = "invite-accepted"; auditAccountCreated = "account-created"; auditAccountDeleted = "account-deleted" )` and `var accountAuditActions = []string{…all six}` (Task 11's kinds read it).
  - `func (s *Server) auditAccount(accountID int64, addr string, a Activity)`: `RecordActivity(accountID, "", addr, a, time.Now())`, logging a failure (`console: account audit %s: %v`) and never failing the action. No gate change: claims are shelved, and the claim gate's `audit` triggers stay as they are.

Where each is recorded, after the action has succeeded and before the response:

| action | site | account_id | Activity |
|---|---|---|---|
| `first-signin` | `finishSignin`, when `EnsureUser` reported `created` | 0 | Detail OPS-131 |
| `signin` | `finishSignin`, otherwise | 0 | Detail OPS-132 |
| `invite-sent` | after `CreateInvite` returns a token (`server.go:2628`) | the account | TargetType `person`, Target the invitee, Detail OPS-133 |
| `invite-accepted` | after `AcceptInvite` succeeds (`server.go:2836`) | the accepted account | TargetType `account`, Target its sqid, Detail OPS-134 |
| `account-created` | after `CreateAccount` succeeds in `mintAccount` (covers the browser, the CLI and first sign-in) | the new id | TargetType `account`, Target the sqid, Detail OPS-135 |
| `account-deleted` | after `DeleteAccount` succeeds (`ownership.go:168`) | the account | TargetType `account`, Target the sqid, Detail OPS-136 |

The `app` column is `""`, so these rows never show on any app's Activity tab (`Events` filters by app).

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

### Task 6A: removed

Claims are shelved (Paul, 2026-10-25/26). Account-level audit rows are written normally (Task 6) and the claim gate is not changed, so there is no gate classification change and no gate review.

### Task 7: Background job registry

**Files:**
- Create: `internal/console/jobs.go`, `internal/console/jobs_test.go`
- Modify: `internal/console/templates/opparts.html` (`op_jobs`), `internal/console/static/ops.css` (`.co-jobs`, the mockup's `--rst-cols` for the jobs grid)
- Modify: `internal/console/claim_workers.go` (declare each worker; `RunClaimWorker` reports exit), `internal/console/server.go` (`Server.jobs`, set in `NewServer` before `registerClaimWorkers`)
- Modify each pass loop: `alertwatch.go:48`, `apidoorkeys.go:350`, `apex.go:251`, `hostclaimops.go:39`, `infrapass.go:49`, `planlimits.go:22`, `plansmarker.go:23`, `economicspass.go:39`, `expirypass.go:27`, `seedsweep.go:65`, `hostreports.go:68-80`, `runsweep.go:39`, `plangracepass.go:24`, `scanpass.go:37`, `relayops.go:275`, `regiondrift.go:23`, `scandrain.go:52`, `mailpush.go:680`, `server.go:1701` (`publishMovesConsoleWorker` in `claim_workers.go`), `server.go:1724`, and the five workers registered since (find each loop by name: `StartBillingSyncPass`, `StartLifetimesCutoverWatch`, `StartLifetimeRecoveryPass`, `StartIncarnationMigrationPass`, `StartEgressReport`). Line numbers are as of 2026-10-25; find each by name.

**Interfaces:**
- Consumes: approved OPS-32, OPS-67, OPS-77 to OPS-102, OPS-149 to OPS-153.
- Produces:
  - the partial `op_jobs` (data `[]opJobRow`): `<div rst-box-head id="jobs"><h2>OPS-32</h2></div>`, then `<div rst-card class="co-jobs">` with a head row of OPS-77, OPS-67, OPS-78, OPS-79 and one `rst-lrow` per job (label, `op_status`, `ago` with `fmtTime` as the `title`, note).
  - `type jobRegistry struct { … }`, `func newJobRegistry(now func() time.Time) *jobRegistry`
  - `func (j *jobRegistry) declare(name string)`, `func (j *jobRegistry) exited(name string)` (a job with no run recorded is marked not configured and drops out of `Snapshot`)
  - `func (j *jobRegistry) Run(ctx context.Context, name string, pass func(context.Context) error) error`: records start, runs `pass` with a run handle on `ctx`, records finish and the error (`pass`'s, else the first one `jobFailed` recorded), returns that error. An undeclared name is recorded too (never a panic: a panic in a pass goroutine would take the console down); the census test below keeps names right.
  - `func jobFailed(ctx context.Context, err error)`: records `err` on the run carried by `ctx` if it is the run's first; a no-op with no run or a nil error.
  - `type JobState int; const (JobNotRun JobState = iota; JobOK; JobFailed)`; `type JobStatus struct { Name string; State JobState; LastRan time.Time; Err string }`; `func (j *jobRegistry) Snapshot() []JobStatus` (configured jobs only; `LastRan` is the last finish)
  - `var jobLabels map[string]string` (OPS-83 to OPS-102 and OPS-149 to OPS-153, keyed by worker name); `type opJobRow struct { Label string; Status opPill; LastRan time.Time; Note string }`; `func opJobRows(snap []JobStatus) []opJobRow`: sorted by label; OK positive, Failed negative, Not run yet neutral; `Note` is the error's first line, trimmed and capped at 160 runes with `…` (html/template escapes it).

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
- [ ] **Step 3: Implement**; add OPS-32, OPS-77 to OPS-102 and OPS-149 to OPS-153 to `operatorPagesCopyBuilt` (OPS-67's file is the dashboard's; Task 9 adds it).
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

- [ ] **Step 1: Write the failing tests** (production wiring: `newPerfFixture`, so the console reads through the real S3 client over `internal/s3fake`; alert objects written to `fx.rel`, the store under the fake, with `metrics.AlertKey`; passes run through `fx.srv.alertPass(ctx)`; S3 requests recorded with `recordS3` from `console-perf-quick-wins`, which is why the branch is rebased onto `main` after that merges and before this task):
  - `TestAlertsNowFiringThenClearedWithARecipientChange`: Paul is the one operator with a grant; `box-1` publishes `disk` firing; a pass: `Firing()` is `[box-1/disk]` with `Since` the object's `FiredAt`. Then the recipients change: Paul's grant is removed (`SetGrantToken(addr, "")` or the store's revoke) and `ann@example.com` becomes an operator with a grant; `box-1` publishes `disk` cleared; a pass: `Firing()` is empty, while `alert_seen` still holds a `firing = 1` row for `box-1/disk` (Paul's or the synthetic recipient's), which is exactly the history the dashboard must not read.
  - `TestAlertsNowGeoipIsOneEntry`: `geoip` firing with value 2: `alert_seen` gains `geoip@1` to `geoip@5` rows, and `Firing()` has exactly one entry, `box-1/geoip`.
  - `TestAlertsNowKeepsABoxWhoseReadFailedAndDropsAGoneBox`: `box-1` firing; its object replaced with invalid JSON; a pass: still `box-1/disk`; the object deleted; a pass: empty.
  - `TestAlertsNowUnknownBeforeTheFirstPass`: on a fresh server `Firing()` reports `known` false; after one pass over an empty prefix it is true and empty.
  - `TestAlertsNowWithoutKeymailStaysUnknownAndReadsNothing`: with the sender unset, a pass makes no S3 request (`recordS3(lat, nil)` records none) and `known` stays false.
  - No store wrapper of this plan's own: request counting and failure injection go through `recordS3` on the fake, which sees what the real client sends (Task 9 uses it the same way).
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestAlertsNow' -count=1 -race`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** Step 2's command and `go test ./internal/console/ -run 'TestAlert|TestSwallowedAlertFailure|TestPassFailureLogs' -count=1`. Expected: PASS.
- [ ] **Step 5: Commit**, message `console: the alert watcher keeps a projection of what is firing now`.
- [ ] **Step 6: Task review (Tasks 7 and 7A together).** One Astra review of the two tasks' diff, round budget three, stopping at the first round with no P1. What to check: every registered worker reports through `s.jobs.Run` and no pass changes behaviour beyond reporting (same errors returned, same logs, same retries); `jobFailed` sits beside every swallowed failure; a pass panicking or a name typo cannot take the console down; the alert projection's replace-by-box, keep-on-read-failure and drop-on-gone rules, and that it adds no S3 read.

### Task 8: Boxes at `/fleet/boxes`: today's `/fleet` content, plus background jobs

**Files:**
- Create: `internal/console/opboxes.go`, `internal/console/templates/ops_boxes.html`; delete `internal/console/templates/fleet.html`
- Modify: `internal/console/server.go` (register `GET /fleet/boxes` → `handleBoxes` beside `GET /fleet`; `page` gains `Jobs []opJobRow`; `handleFleet`'s body moves to `handleBoxes`, and `handleFleet` answers what it does today until Task 9)
- Modify: `internal/console/server_test.go:1662-1760` (`TestFleetOperatorOnly`, `TestFleetEmptyState`, `TestFleetKeylessReadable` and the Hosts tests target `/fleet/boxes` and the new heading), `storepage_test.go:87`
- Modify: claim census, fixture (`claimRead("operator boxes view: fleet.json, box snapshots, the storage queue")`) and probe (`claimPageRead(nil, "/fleet/boxes", "<h1>" + OPS-11 + "</h1>")`); `perf-budgets.txt` (`GET /fleet/boxes over: <what it reads and its measured count, in the form of today's GET /fleet record: fleet.json, the box reports listed and read once each, and the storage entitlements; operator pages are seldom viewed and carry no cache>`; write the count the walk prints, not a guess)

**Interfaces:**
- Consumes: `opPage`, `opJobRows(s.jobs.Snapshot())`, the `op_*` partials, OPS-11, OPS-137, OPS-146, OPS-147.
- Produces (the reads the dashboard shares with Boxes, so both read the same way; each a direct read, once per view):
  - `func (s *Server) opFleetJSON(ctx context.Context, p *page) (*status.Fleet, error)`: `FleetView(ctx, s.cfg.Releases)`.
  - `func (s *Server) opHostRows(ctx context.Context, p *page) ([]HostRow, error)`: `HostRows(ctx, s.cfg.Releases, s.now())`.
  - The server clock: every operator handler and seam reads time through `s.now()`, never `time.Now()`. `main` has no console server clock, so this task adds one in the house style of `relayNow`: a field `Server.opNow func() time.Time` (nil means `time.Now`, so `&Server{}` literals stay safe) and `func (s *Server) now() time.Time`. Tests set `fx.srv.opNow`.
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
- Modify: `opshell_test.go` (delete `/fleet` from `opShellPending`); the `route GET /fleet` probe and fixture (`claimRead("operator dashboard: SQLite counts, fleet.json, box snapshots, the storage queue")`, marker `<h1>` + OPS-8 + `</h1>`); `perf-budgets.txt` (the existing `GET /fleet over:` record stays, its reason rewritten for the dashboard with the count the walk prints: `status/fleet.json`, the box reports listed and read once each, and for a store operator the storage entitlements, the same reads today's `/fleet` makes; operator pages are seldom viewed and carry no cache. The SQLite reads add no remote call.)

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

- [ ] **Step 1: Write the failing tests** in `opdashboard_test.go` (request counting and failure injection with `recordS3` on `newPerfFixture`). `seedOperatorWorld(t, fx)` (test-only, shared with Tasks 10, 11 and 14): eight people (`ann@example.com` and others under `example.com`, joined over 30 days with two today and none 10 to 20 days ago), accounts `shop` and `notes` minted through `mintAccount`, apps under them, activity rows (two `promote` today on two apps, a `signin`, an `invite-sent`), `seedHostBoxes` (one fresh box, one dark), `box-1` publishing `disk` firing and one `alertPass` run (so the projection holds it), plus a stale `alert_seen` firing row for a cleared `box-2`/`mem` (history the dashboard must ignore), a failed `StartEconomicsPass` run; Paul is operator and store operator with one pending storage application (as `storepage_test.go` seeds one).
  - `TestAttentionItemsEachCondition` (not acceptance, table-driven over `attentionItems`): nothing wrong gives no items and `positive`; a `Boxes` row with status Silent gives OPS-24 with the label and `warning`, and a `FleetBox.Stale` with no Silent row gives nothing (the callout reads only `Boxes`); `GeneratedAt` older than 15 minutes gives OPS-25; `FleetErr` gives OPS-26; a down service gives OPS-27 and `negative`; an alert gives OPS-28; `StorePending` 1 and 3 give OPS-29 and OPS-30, nil gives none; a failed job gives OPS-31 linking `/fleet/boxes#jobs`.
  - `TestDashboardNeedsAttentionFromRealRows`: on the seeded world, the page's callout has `rst-tone="warning"`, OPS-23 with 4 (the dark box, the alert, the storage request, the failed job), and each item's link; an operator who is not a store operator sees 3 and no storage item.
  - `TestSwallowedAlertFailureShowsAsFailed`, second half (Task 7's test, extended here): after the failed alert run, GET `/fleet`: the callout lists OPS-31 naming the Alerts label with its link to `/fleet/boxes#jobs`, and the jobs table shows Alerts with OPS-81.
  - `TestDashboardIgnoresAlertHistory`: on the seeded world, no item names `box-2` or `mem`; with the projection not yet known (a fresh server, no pass), no alert item at all and the page is 200.
  - `TestDashboardAllClear`: with no problems seeded, the callout is `positive` with OPS-21 and no list.
  - `TestDashboardCountsFromFixtureRows`: the band shows People with the seeded total and OPS-34 with the active count, New people this week with its delta text, Deploys today `2` with OPS-45 for 2 apps.
  - `TestDashboardSeriesHasThirtyDaysWithZerosFilled`: 30 `co-bar` spans; the hidden table has 30 rows; the rows for days 10 to 20 ago say 0; the last row is today's and says 2; the tallest bar is `co-h="20"`; no bar of a non-zero day is `co-h="0"`.
  - `TestAttentionAndBoxesAgreeAcrossTheFifteenMinuteLine` (direct seams, injected clock; no claim about reads, since every GET reads again): set `fx.srv.opNow` to a fixed `t0`; a box heartbeat at `t0 − 14 min` and a `fleet.json` built at `t0 − 2 min` with that box not stale; GET `/fleet`: the row is Healthy and the callout has no box item. Set `fx.srv.opNow` to `t0 + 2 min` (the heartbeat is now 16 minutes old; the summary 4 minutes, not itself stale); GET: the row is Silent and the callout lists OPS-24 for that box with `warning`. A second, dark box present only in `HostRows` (absent from `fleet.json`) is listed in both. A seam that read `time.Now()` instead of `s.now()` fails the second GET.
  - `TestDashboardBoxStatuses` (not acceptance, over `dashBoxes`): comfortable is Healthy, busy is Busy (warning), critical is Busy (negative), a stale `HostRow` is Silent with no meter, a summary older than 15 minutes makes every row Stale, a `FleetBox` with no `HostRow` is Silent; an empty region is OPS-76.
  - `TestDashboardLatestActivityAndNewestPeople`: newest 10 activity rows, newest first, with `none` for the sign-in's app; the newest five people with their first account.
  - `TestDashboardReadFailuresDegrade`: on `newPerfFixture` with `recordS3` failing the `status/fleet.json` read, the page is 200 with OPS-26 in the callout; failing the `status/boxes/` listing instead, the page is 200 and the Boxes section shows its degrade line.
  - `TestDashboardBoxesKeepTheMockupColumns`: on the seeded world (`seedHostBoxes`), the Boxes section has the five headings OPS-66 to OPS-70 in order; the fresh box's row has `op_status` Healthy, region `eu-west-1`, `<meter rst-meter-bar` with value 50 and `50%`, and an `ago` last report; the dark box's row is Silent with OPS-76 and a last report about an hour ago.
  - `TestDashboardRemoteReadsAreTheDeclaredOnes`: on `newPerfFixture` with `recordS3`, GET `/fleet` as a store operator: every request is `status/fleet.json`, the `status/boxes/` listing or a key under it, or the storage queue's; no key and no listing prefix is requested twice in the view; and the total is no more than the same fixture's GET `/fleet/boxes` makes (which reads what today's `/fleet` reads). As an operator who is not a store operator, no storage-queue request.
  - Walk fixture: `perfSeed` (`perfwalk_test.go`, under `newPerfFixture`) calls a new `seedOperatorScale(t, fx)`, so every operator screen is measured over populated tables: 300 people (joined across 60 days, half with `last_seen`, sessions for a third), 60 accounts each with 2 to 6 members, 1 to 8 apps and a plan row, and 3,000 audit rows spread over the accounts, the six account actions and `promote`/`rollback` (written in one transaction through a test helper so the walk stays well under 10 s). Neutral names (`person-<n>@example.com`, `shop-<n>`).
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestAttentionItems|TestAttentionAndBoxesAgree|TestDashboard|TestEveryOperatorPage' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement**; add OPS-20 to OPS-31 and OPS-33 to OPS-76 to `operatorPagesCopyBuilt` (OPS-8 and OPS-32 are already there).
- [ ] **Step 4: Run** Step 2's command, `go test . -run TestOperatorPagesCopy -count=1`, `go test ./internal/console/ -run 'TestOperatorGate|TestBoxes' -count=1`, `nice -n 19 go test ./internal/console/ -run '^TestClaimConsoleMutationInvariant$' -count=1`, and the walk without `CI`.
- [ ] **Step 5: Commit**, message `console: the operator dashboard`.
- [ ] **Step 6: Show Paul (the first thing he sees).** Write `opshots_test.go` now, as Task 14 describes it, with the pages that exist so far (`index`, `dashboard`, `boxes`, `store`); Task 14 adds the rest. Run it with Task 14's Step 2 command; check the dashboard shots against the mockup (the order and shapes of the mockup; the callout lists four items; at 390 the stats band wraps and the back strip shows) and fix `ops.css` or the template if not. Then give Paul the dashboard and Boxes PNGs at 1280 and 390, light and dark, in the session (paths under the scratch dir, or attached), with one line on what is not built yet (People, Activity, the moved pages). Commit the test (`console: opt-in screenshots of the operator pages built so far`), keep the PNGs until Paul has seen them, then remove the scratch dir by its exact path. Do not wait for his answer to start Task 10; a change he asks for becomes a task on this branch.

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
- Consumes: `opPage`, the `op_*` partials, plan 1's Console speed section (`<h2 id="console-speed">` and its `consoleSpeedRows` table, kept whole, moved into an `rst-card`), OPS-12, OPS-14, OPS-15, OPS-139 to OPS-145.

Each page: `op_top`, `op_page_header` (its rail label and its subhead row), then the existing body with its strings and scripts verbatim, re-dressed: flash and warning `banner`s become `rst-callout` (info or negative tone, `role="alert"` kept off); `tiles`/`tile` become `rst-stats`/`op_stat` (keep each tile's `<h2>` text as the `Label`); tables move into `<div rst-card class="co-table-wrap"><table co-table>`; chips become `op_status`; `small` becomes `<p co-note>`; buttons `rst-btn`, inputs `rst-input`. Economics: `seg-tabs` (OPS-141; OPS-142 `/fleet/economics`, OPS-143 `/fleet/economics/accounts`, each keeping the current `period`) under the header on both pages; the utilization bar at `economics.html:149` becomes `op_meter`; the hidden note at `:528` uses the `hidden` attribute and its script toggles `.hidden` instead of `style.display` (check every script line that reads or sets `style`); each page's inline script (`economics.html:250-413`, `economics_accounts.html:180-243`) and the `econ-data` block stay in the page verbatim, so the existing script-shape tests (`TestEconomicsJSTwinsShape` and its siblings) still find their strings; the accounts page's search form and position links become one `op_list_bar` (search placeholder and submit text moved verbatim from `:66`; `Filter` is a dropdown whose items are All plus each position link, Label the active one, Aria OPS-144) and its "Back to the dashboard" link goes; `js-*` classes and element ids the scripts use stay. Metrics: the alert table and per-box tiles as above; the Console speed section keeps `consoleSpeedRows` and its approved CPF rows. Architecture: content and its refresh form unchanged inside cards.

- [ ] **Step 1: Write the failing tests:**
  - `TestEveryOperatorPageRendersInTheShell` now covers all pages (`opShellPending` empty; `TestOperatorShellPendingShrinks` asserts it is empty).
  - `TestEconomicsTabs`: both pages carry `rst-seg-tabs` with `aria-current="page"` on the right tab and the current period in both links.
  - `TestEconomicsAccountsListBar`: the accounts page has one `rst-lbar` with the search and a dropdown holding All and each position; a position filter survives a search (hidden `pos`).
  - `TestEconomicsScriptsStillFindTheirElements`: every `getElementById`/`querySelector` argument in the two templates' scripts names an id or class still present in the rendered page.
  - The existing economics, metrics and architecture tests pass with their headings updated.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestEveryOperatorPage|TestOperatorShellPending|TestEconomics|TestFleetMetrics|TestArchitecture|TestArchPage|TestConsoleSpeed' -count=1`. Expected: the new ones FAIL.
- [ ] **Step 3: Implement**; add OPS-139 to OPS-145 to `operatorPagesCopyBuilt`.
- [ ] **Step 4: Run** Step 2's command, `go test . -run 'TestOperatorPagesCopy|TestConsolePerfCopy' -count=1`, `go test ./internal/console/ -run 'TestOperatorGate' -count=1`, `nice -n 19 go test ./internal/console/ -run '^TestClaimConsoleMutationInvariant$' -count=1`, and the walk without `CI`.
- [ ] **Step 5: Commit**, message `console: Metrics, Economics and Architecture in the operator shell`.

### Task 13: removed

It put the operator pages behind perf plan 2's view cache with deferred parts; plan 2 is cancelled (Paul, 2026-10-26). The simpler option was chosen over a short-TTL cache of `fleet.json` and the box reports: operator pages are seldom viewed, and such a cache would need operator-write invalidation and a review of its own for little gain. So `/fleet` and `/fleet/boxes` read what today's `/fleet` reads, once per view, and keep honest `over:` records (Tasks 8, 9). If Paul later wants them inside 150 ms, that is a new plan, briefed against whatever cache the console has by then.

### Task 14: Screenshots at 1280 and 390 px, light and dark, every page

**Files:**
- Modify: `internal/console/opshots_test.go` (created in Task 9 Step 6 with four pages; this task adds the rest)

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

- [ ] **Step 1: Extend the test** to every page below.
- [ ] **Step 2: Run it:**

```bash
SHOTS=$(mktemp -d "$TMPDIR/opshots.XXXXXX")
CONSOLE_OPS_SHOTS_DIR="$SHOTS" go test ./internal/console/ -run '^TestOperatorScreenshots$' -count=1 -v
ls "$SHOTS"/*.png | wc -l    # 44
```

- [ ] **Step 3: Review every PNG with the Read tool**, beside the mockup. Pass at 1280: bar across the top with OPS-1 and the address menu; the rail in spec order with the current page marked; one page header; the dashboard's callout, stats band, 30 bars with the axis, three tables and jobs, in the mockup's order; every moved page's tables inside cards, nothing overflowing the page column. Pass at 390: content pages show the back strip and no rail; the index shows the rail as a list under the bar's title; nothing past the right edge; the stats band wraps. Dark: text readable on every page, pills and callouts tinted, the chart bars visible. Note any difference from the mockup for the branch description (v0.29.0's stylesheets are the mockup's, so a difference is this branch's markup or `ops.css`, and gets fixed in Step 4).
- [ ] **Step 4: Fix** any layout fault in `ops.css` or a template (never in the Rastrillo copies), re-run Steps 2 and 3, then `rm -r -- "$SHOTS"`.
- [ ] **Step 5: Commit**, message `console: opt-in screenshots of every operator page`.

### Task 15: Census check, full gate, branch review, merge

**Files:**
- None expected from the census (see Step 1).

- [ ] **Step 1: Census check.** `make census-card`. The census now covers only what the root binary compiles (C2, `7c9e9d6a`; AGENTS.md "The census: the reviewer decides"), and this branch changes only the console binary's packages (`internal/console` and its templates and static files), a copy gate test at the repo root, and docs, all out of scope. Expected: it names nothing. If it names a unit (a file in scope was touched by mistake or by a merge of `main`), first check whether the change belongs on this branch at all; if it does, follow AGENTS.md "Getting a change approved" (CLAIMS file, `make census-propose NAME=operator-pages CLAIMS=<file>`, a reviewer of the other family decides every class, verdict on #280). Nothing goes to Paul.
- [ ] **Step 2: Local gate.** `gofmt -l .` (empty), `go vet ./internal/console/ ./cmd/console/`, `go build ./...`, both cross-compiles, the targeted runs from Tasks 2 to 12, `go test . -run 'TestOperatorPagesCopy|TestConsolePerfCopy' -count=1`, one `nice -n 19` run of `TestClaimConsoleMutationInvariant`, one `go test ./internal/console/ -run 'TestJob|TestLastSeen|TestStatic|TestAlertsNow' -race -count=1`, the walk with `CI=1` (`go test ./internal/console/ -run 'TestConsoleScreensMeetTheBudget|TestPerfSessionS3Requests' -count=1`: the new SQLite-only screens within budget with zero remote calls, `/fleet` and `/fleet/boxes` printed against their `over:` records, the session ceiling held). Update `.amadan/test-weights.tsv` for any new test of a second or more. Local runs stay targeted; CI runs the full suite.
- [ ] **Step 3: Branch review.** Merge `main` first (Global Constraints). One whole-branch Astra review of the diff against amadan `main`, briefed from `REVIEW-BRIEF-TEMPLATE.md`: round 1 of 3, the per-task review verdicts (Tasks 4, 5, 7 with 7A) listed as fixed, and the Review Focus items above as "What to check", plus the gate test on every operator page and the shell markup against the mockup. Stop at the first round with no P1; apply that round's P2s without reopening; P3s go to a follow-up list in the branch description. A fourth round needs Paul's go.
- [ ] **Step 4: Push, describe, wait for CI.** `amadan branch describe carlos/platform operator-pages -body -`: what changed, why, the decisions above (with the Task 13 and Task 6A removals and the Rastrillo tag), the screenshot review notes, the review verdicts and follow-ups, and that the census card named nothing. `amadan ci status carlos/platform -branch operator-pages` until exit 0.
- [ ] **Step 5: Squash, re-run CI on the squashed tip, merge** with the `-expect <tip>` form, after `console-perf-quick-wins` has merged. Rolling waits for Paul's go-ahead and follows the house roll order (dev boxes, dev console, check, flagship boxes, flagship console); after the roll, read `/fleet` on flagship and the Console speed table's `GET /fleet` row.

---

## Self-review

- **Revision of 2026-10-26 (this one).** Plan 1's names checked against `main` (`ddf3b929`): `consolePerfSkip` and `PerfGroups` live in `server.go`; there is no `latencyStore`, `fx.clock` or `Server.now`, so Task 8 adds `Server.opNow`/`s.now()` and S3 counting uses `recordS3` from `console-perf-quick-wins`. Everything that leaned on perf plan 2 (Task 13, deferred parts, the economics initializer move, the view-cache constraints) is gone; `/fleet` and `/fleet/boxes` keep honest `over:` records. Task 6A is gone (claims shelved). Task 15's census step expects an empty card (C2 scope). Rastrillo moves to v0.29.0, whose stylesheets are the mockup's; `anchor.js` joins the copies. Five workers registered since the copy record was drawn get label rows OPS-149 to OPS-153. Task 9 ends by showing Paul the dashboard. Own reviews only for Tasks 4, 5 and 7 with 7A; one branch review.
- **Plan review history.** The plan went through Astra rounds 1 to 7 on 2026-10-25 (round 2 `d9e0277a`, round 3 `4d963091`, rounds 4, 5 and 7 recorded below). That is past the three-round budget in AGENTS.md "Stopping rules", so this revision, which removes scope and corrects names, is not sent for another plan review: the per-task reviews and the branch review in Task 15 are the reviews left, each with its own budget of three.
- **Earlier findings still applied here.** Round 2: 9 (the six account actions, Task 6; its gate half is gone with Task 6A), 10 (the last-seen hour reserved under one mutex, write attempts counted under concurrency, Task 5), 11 (swallowed per-item failures mark the run Failed in every pass, with an AST check and an injected alert failure seen on the dashboard, Tasks 7, 9), 12c (mux canonicalisation tested apart from the unknown-asset 404, Task 2). Round 3: 7 (the dashboard reads an in-process projection of what is firing now, Tasks 7A, 9), 8 (explicit walk targets for every query-selected view over a populated fixture, Tasks 9, 10, 11), R2-12c (Task 2). Round 4: 7 (set-based active counts over covering indexes, the `EXPLAIN QUERY PLAN` witness and the scale run, Task 4), 10 (the operator-only, tombstone-inclusive account lookup, Tasks 4, 11). Round 5: 6 (the callout and the Boxes table come from one per-request `dashBoxes` slice built from `HostRows`, Task 9), 7 (the query-plan witness checks each query's own access pattern, Task 4). Round 7: 5 (Task 9's fifteen-minute test runs over the seams with an injected server clock). Findings that were about plan 2's cache, deferred parts or the claim gate (round 2: 3, 12b; round 4: 9; round 5: 5) no longer apply.
- **Coordinator change (2026-10-25, revised 2026-10-26).** The dashboard's Boxes table keeps the mockup's columns from `HostRows` (Decisions, Task 9). With no cache, those reads are on the request path, once per view, as today's `/fleet` makes them; this is recorded in "Decisions" as a ruling over the spec's "`HostRows`' per-box reads stay off the dashboard".
- **Spec coverage.** §3.1: copy in (Task 2), `go:embed`, own origin, long cache, content hash (Task 2), `VERSION` and hash test (Task 2), MPL notice (Task 2, via `LICENSE` since the files carry no header), no `light.js` (not copied), fetches nothing (Task 3's shell test). §3.2: one layout ported from `console.html` (Task 3), brand and account menu with Customer console and Sign out (Task 3), rail order and labels (Tasks 1, 3), below 800 px index and page (Task 3's `/fleet/index`, Task 14), light and dark through the theme (Tasks 2, 14), `operatorOnly` unchanged (Task 3's gate test, every page task). §3.3: dashboard, page header, needs attention with all five conditions, the stats band, the 30-day bars with screen-reader numbers, newest people, latest activity, boxes, background jobs (Task 9); old `/fleet` content to Boxes (Task 8); errors and edge failures out of scope (not built). §3.4: `last_seen` with the hourly throttle (Tasks 4, 5), account-level audit rows and the feed newest-first with an index for time-window counts (Tasks 4, 6, 11), job registry, in-process, Not run yet after restart (Task 7), counts from SQLite and `fleet.json`, per-box rows from `HostRows` (Tasks 4, 9). 150 ms and one S3 read: met by the SQLite-only screens; not met by `/fleet` and `/fleet/boxes`, which keep `over:` records by the ruling in "Decisions". §3.5: People and accounts (Task 10), Activity (Task 11), Boxes plus jobs (Task 8), Metrics with Console speed, Storage requests, Economics with seg-tabs and a list-bar, Architecture (Tasks 3, 12), old URLs keep working (all registrations kept; `/fleet` stays 200). §3.6: one `<h1>`, rail `aria-current`, no inline style (Task 3, every page), screenshots (Tasks 9, 14), every page in the walk (Tasks 2 to 12), Luna copy pass (Task 1). §3.7: lands after plan 1 and after `console-perf-quick-wins`; perf plan 2 is cancelled.
- **Names that cross plans.** From plan 1 (on `main`): `consolePerfSkip`, `PerfGroups`, `consoleSpeedRows`, `newConsoleFixtureWith`, `consoleFixtureOptions`, `newPerfFixture`, `perfSeed`, `perfLatency` (`Enable`, `Calls`, `Fake`, `AppClient`), `perfInventory`, `perfTargets`, `perfTarget`, `perfWalkTargets`, `perfStructural`, `loadPerfBudgets`, `TestConsoleScreensMeetTheBudget`, `TestPerfSessionS3Requests`, the budgets grammar, `internal/s3fake` (`OnRequest`). From `console-perf-quick-wins`: `recordS3`, `s3Recorder`, `s3Req` (test helpers), and on the request path, untouched by this plan, `memoize`, `s.loadBoxes`, `Server.frames`, `Server.manifestSeen`. This plan's names used across its own tasks: `assetURL`, `opShell`, `opRail`, `opPage`, `op_top`/`op_bottom`, the `op_*` partials and their data types, `opPages`, `opNumber`, `signInOperator`, `operatorScreens`, `opShellPending`, `assertOpShell`, `deployActions`, `accountAuditActions`, `OperatorCounts`, `DayCount`, `PersonRow`, `AccountRow`, `ActivityFilter`, `FeedRow`, `FiringAlert`, `TouchLastSeen`, `OperatorAccountBySqid`, `opQueryPlans`, `OperatorAccount`, the `opSQL…` constants, `noteSeen`, `alertNow`, `alertsNow`, `seedOperatorScale`, `peopleShows`, `auditAccount`, `jobRegistry`, `jobFailed`, `JobStatus`, `opJobRows`, `opFleetJSON`, `opHostRows`, `opStorePending`, `Server.opNow`, `seedOperatorWorld`.
