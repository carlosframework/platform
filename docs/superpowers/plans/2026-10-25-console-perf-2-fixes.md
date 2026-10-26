# Console perf, plan 2: make every screen fast Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Bring every console screen under 150 ms to first byte with zero remote calls on a warm-cache GET, so that `internal/console/testdata/perf-budgets.txt` ends the round with no `over:` records, while total S3 requests go down.

**Architecture:** First stop doing work nobody needs (spec §2.4 C): one gate read per request through a request memo, the account manifest checked off the response path, a last-account write only on change, an edge fold that refreshes behind the request, one pipeline read, the settings page building only the section shown, no read done twice inside one page. Then an in-process view cache (§2.4 A, `internal/console/viewcache.go`) holds the remote reads behind every screen, keyed by account and app, as immutable values. A view serves what the cache holds and, when an entry is older than its window, starts one background refresh for that key. A miss renders the page frame with a placeholder that a small script fills from a deferred-part endpoint (§2.4 B), following the Logs tab's `fetch()` pattern; the endpoint runs the page's own full authorization first. Every mutation, at the point where it has been admitted and has succeeded, declares the cache entries it changed. The console invalidates them by generation (which also kills loads already in flight), then re-reads them inside the POST before the response goes out; a failed re-read leaves them invalidated.

**Tech Stack:** Go 1.26 generics, `net/http`, `html/template`, inline vanilla JS (no framework; the console sets no CSP today), SQLite (`modernc.org/sqlite`), `release.Store`.

**Spec:** `docs/superpowers/specs/2026-10-25-console-ux-perf-design.md`, §2.4 (A, B, C and the console DB question), §2.5 step 3, §2.6. Read Part 2 whole. Where this plan and the spec disagree, the spec wins and the plan is the bug.

**Depends on, and lands after:**
- Plan 1, `2026-10-25-console-perf-1-measure.md`, merged and rolled (its Task 12 recorded the "before" numbers). This plan uses its names exactly: `perf.SpanContext`, `perf.TimeDoer`, `Config.Perf`, `Server.PerfGroups`, `Server.PerfBackground`, `newPerfFixture`, `newConsoleFixtureWith`, `perfTargets`, `perfTarget`, `perfQuiesce`, `perfColdReset`, `perfLatency` (`Enable`, `Calls`, `Fake`), the S3 fake (`s3fake.Server`, `OnRequest`, `Requests`), `TimeS3Store`, `loadPerfBudgets`, `TestPerfSessionS3Requests` and `testdata/perf-session-s3.txt`, the `perf-budgets.txt` grammar, `Assemble(ctx, …)`, `Versions(ctx, …)`, `writeTemplate`. From the nav plan it uses the Releases pager as it stands: `VersionsPage` (taken here as `VersionsPage(ctx, s, acct, app, page) ([]VersionView, bool, error)`, the nav signature with the request context Astra round 2 finding 2 asks it to carry), `versionsPageParam`, the page fields `VersionsPageNum` and `VersionsMore`, and its acceptance test `TestReleasesOlderVersionsAreReachable`.
- The nav plan, `2026-10-25-console-ux-nav.md` (spec Part 1), merged. This plan is written against the code after it: nine one-level tabs; Releases as one page (What's next, pending, Live now from `liveNowTargets(p.Detail, assembleDeploymentTargets(p.Detail, acct.Sqid))`, Versions, then folds for channels and the ladder, canaries and tags; `templates/app_deployments.html` deleted); `GET …/deployments`, `GET …/pipeline` and `…/settings/advanced` are 303s through `appRedirect` (an `accountApp` gate, no remote read); Placement is the settings section `placement` (`populateAppPlacement`, local reads only); the error level and the analytics switch are the settings section `errors-analytics`; Advanced is folded into General. Read the nav plan's Tasks 3, 5 and 7 before Tasks 4, 10, 11 and 13 here.

**Branch:** `console-perf-2`, cut from amadan `main` once both have landed.

**Part 3 owns the operator pages.** The spec's Part 3 (plan `2026-10-25-operator-pages.md`) redesigns `/fleet*` on the Rastrillo design system and owns those templates and the shape of their handlers. Task 15 here provides the cache-backed loaders and write effects its Task 13 consumes by name (`fleetJSONView`, `hostRowsView`, `storePendingView`, `metricsView`, `economicsView`, `storeUsageView`, `architectureView`), and must be on `main` before that task. It adds no operator templates, placeholders or part endpoints; Part 3's Task 13 adds `/fleet/part/{part}` and the placeholders.

## Global Constraints

Every task's requirements include this section.

- **Targeted local tests; CI runs the full suite.** `go test ./internal/console/ -run 'TestName' -count=1`; never `make test`, never a whole `internal/console` run. `go build ./...`, `go vet ./...`, `gofmt -l .` clean. `GOFLAGS=-buildvcs=false` if the sandbox refuses VCS stamping. The walk (`TestConsoleScreensMeetTheBudget`) runs with `CI=1` once at the end of each task that deletes `over:` records, not in a loop. `TestClaimConsoleMutationInvariant` runs under `nice -n 19`, once per task that changes routes or doors.
- **Cross-compiles stay green:** `GOOS=darwin GOARCH=arm64 go build ./...` and `GOOS=windows GOARCH=amd64 go build ./...` before every push.
- **Go cache:** leave `GOCACHE`, `GOMODCACHE` and `GOTMPDIR` at their defaults. Run go with the sandbox off if `~/.cache/go-build` is read-only.
- **Production wiring, not stand-ins.** Console tests build the server with `NewServer` through `newConsoleFixtureWith` or `newPerfFixture`, the constructor `cmd/console` uses. The only injected seams are the S3 fake behind a real `release.S3Store` (plan 1 Task 9) and `Config.AppClient`. A test never plants a value in `s.views`: it makes reads happen by viewing pages or parts. Moving the cache's clock (`fx.clock`) is the one direct touch allowed. Unit tests of `viewCache` itself build their own cache.
- **S3 requests cost money.** Total S3 requests go down, not just warm-page counts: `TestPerfSessionS3Requests`' ceiling falls (Task 17) and the Console speed table's per-route and background counts fall on flagship. Refresh happens only when someone views the screen (a page GET, a part fetch) or inside a mutation's own request. No timers, no tickers, no per-app or per-box polling, no warm-up at start. A background load is one goroutine per key, started by a view, ended within `viewLoadTimeout`.
- **Freshness, verbatim from the spec.** About 30 s for live data (instance health, observed versions, box snapshots, edges, app self-reports, logs, errors and analytics windows): `liveWindow = 30 * time.Second`. About 5 min for data only console writes change (manifests, channels, pipeline, account manifest, settings records): `writtenWindow = 5 * time.Minute`.
- **Cached values are immutable.** `viewGet` hands every caller its own copy (`viewClone`). No consumer can change what the next request sees. Pointer fields inside a cached value are never written through.
- **Read your own writes, by read set** (Task 8). Every cache entry records the object keys its load read and the prefixes it listed. Every acknowledged object-store write invalidates, at once, every entry whose read set covers its key, bumping its generation, which also covers a load already in flight; such a load can never publish. The writing request re-reads those entries before it answers. If the re-read fails, the write still stands and the entries stay invalidated: the next GET is a miss. A refused request writes nothing and so touches nothing. The pre-write value is never served after the user's own write. Two rules keep read sets complete: a cached value holds only object-store facts (routes, SQLite rows and the clock are joined per request), and a load whose key set comes from local state caches one entry per key. The first is structural: loaders are package-level functions given only `viewLoadEnv` (the observed store, the release key, a read time, DNS), checked by the compiler and by `TestViewLoadersAreRestricted` (Task 6). A server with no store tracker caches nothing.
- **Deferred parts.** The page arrives within 150 ms. A part the cache does not hold renders as a placeholder that a `fetch()` fills, following the Logs tab's pattern (`templates/app_logs.html:66-196`: inline script, an `AbortController` with a 20 s timeout, an `Accept` header). Parts are HTML fragments rendered by the same templates as the page. No new JS framework. With JavaScript off the page is still usable minus that part, and its placeholder says how to see it. A part endpoint runs its page's own full authorization before it touches the cache. Independent reads that remain on a request path run concurrently; removing them is the goal.
- **Console security gate order is unchanged:** session, then CSRF, then owner (byte-identical 404), then `requireFreshAuth`. A request the gate refuses starts no load and makes no remote call.
- **New routes pass the existing route gates.** Every registration this plan adds gets its line in `internal/console/testdata/claim-routes.txt`, a classification in `claimFixtures` (`claim_invariant_fixtures_test.go:722`) and a probe in `claimReadProbes` (`claim_invariant_probes_read_test.go:112`), in the task that adds it.
- **Copy goes through a Luna pass before it is written into a template** (Task 1). House voice: no em dashes (a full stop and a new sentence, continuing in lower case); human text only. No tenant names: neutral names in code, tests and fixtures (`shop`, `example.com`; the existing fixture app `kass`, the claim world's `bab` and `titogo`, and account `ops` may be reused, never newly introduced).
- **`over:` records.** Each task deletes the `over:` records of the screens it makes fast, in the same commit, and the walk passes with `CI=1` before that commit. A screen that needs a remote call on a warm GET gets a `calls <n>: <reason>` record only with a reason a reviewer accepts; the target is none.
- **Tests that read a converted page see what a browser sees.** The default fixtures (no tracker) read inline, so existing tests keep working unchanged. Tests on a cached server (`newPerfFixture`, the claim world) read bodies with `getAssembled` (Task 7), which follows deferred parts the way the loader script does. The task that converts a screen runs that screen's existing acceptance tests on `newPerfFixture` too: the nav plan's Releases tests at least, as Task 10 lists. Claim probes splice parts.
- **No script inside a deferred fragment** (Task 7). Page behaviour lives in the frame, as an initializer run on load and on `carlos:part`.
- **Commit per task.** Every commit message ends with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.
- **Amadan tasks:** one per plan task on the branch, advanced as each closes. **Test weights:** a new top-level `internal/console` test of a second or more gets a row in `.amadan/test-weights.tsv`. **Merge main first** before review and before merging, re-run the census card, wait for CI on that tip, merge with `amadan branch merge carlos/platform console-perf-2 -expect <tip> -message "..."`. Never a bare `amadan branch merge`.

## Review Focus

1. **A probe of someone else's app part.** A signed-in non-member requests `/a/<their-sqid>/apps/<app>/part/overview`. They must get the byte-identical 404 a page probe gets, and the console must start no load: a probe that triggers S3 reads is both a cost and an oracle. Test: Task 7, `TestEveryPartGatesLikeItsPage`.
2. **A refresh, or a first load, that started before the user's write and finishes after it.** It read the pre-write state and must never publish. Test: Task 6, `TestLoadInFlightAtAWriteNeverPublishes` (both a first load and a refresh); Task 10, `TestPromoteDuringABackgroundRefreshShowsTheNewVersion`.
3. **Two people viewing the same app at once.** The cache shares values across requests; one page decorating channels or versions must not leak into another's or race it. Test: Task 9, `TestConcurrentViewsShareNoState` (run with `-race`).
4. **A refresh that hangs.** S3 stalls for a minute while people keep opening the app. They expect the last reading with its "as of" age, not a pile of goroutines, and the next view after the hang ends to try again. Test: Task 6, `TestHungLoadIsBoundedAndRetried`.
5. **A write whose effect reaches another screen.** Deleting an app changes Trash; an operator's storage approval changes that account's settings page; a CLI promote changes the browser's Releases. A person expects each to show at once. Test: Task 8, the coverage check in `TestClaimConsoleMutationInvariant` and the warm-before-write cases; Task 14, `TestDeletedAppShowsInTrash` and `TestStoreDecisionShowsOnTheAccount`; Task 10, `TestCLIPromoteShowsInTheBrowser`.

---

## File structure

| File | Responsibility |
|---|---|
| `internal/console/pagememo.go` (create) | per-request memo: `withPageMemo`, `memoOnce`. |
| `internal/console/viewcache.go` (create) | the view cache: keys, windows, generations, single-flight loads, `wrote`, eviction, quiesce. |
| `internal/console/viewparts.go` (create) | `viewMode`, `errViewPending`, `viewGet`, the part tables and handlers, `renderView`, `asOfText`. |
| `internal/console/viewtrack.go` (create), `internal/release/store.go` and the `DirStore` file (modify) | the store observer, `StoreTracker`, write sets and the re-read writer. |
| `internal/console/bgwork.go` (create) | `bgWork`: every request-triggered goroutine, so tests can wait for all of them. |
| `internal/console/templates/parts.html` (create) | `deferred`, `asof`, `partfailed`, `partloader`, `part_text`. |
| `internal/console/claim_routes.go` (modify `:59-69`) | `registerRoute` installs the request memo. |
| `internal/console/server.go`, `view.go`, `appsettings.go`, `deployments.go`, `instancepage.go`, `errorsview.go`, `analyticsview.go`, `accountfleet.go`, `fleets.go`, `ownership.go`, `storepage.go`, `archpage.go`, `pipelinepage.go`, `pendinghandlers.go`, `regiondefault.go`, `regioncandidates.go`, `apisystemupdate.go`, `apiinstances.go`, `accountreview.go`, `instances.go`, `apidomains.go`, `appdomains.go`, `controlplane.go`, `appswap.go`, `apitemporary.go`, `apicli.go` and the other write doors (modify) | screens read through the memo and the cache. |
| `internal/console/templates/*.html` (modify) | each converted screen's body wrapped in `{{define "<name>_body"}}`, an `asof` line, a placeholder branch. Operator templates are not touched. |
| `internal/console/store.go` (modify, Task 16 only if the measurement calls for it) | a read-only pool for the gate's reads. |
| `internal/provision/provision.go` (modify) | export `ListRecordHosts` over `recordHosts` (`:2859`). |
| `internal/console/testdata/claim-routes.txt`, `claim_invariant_fixtures_test.go`, `claim_invariant_probes_read_test.go` (modify) | the two part routes. |
| `internal/console/perfwalk_test.go`, `perflatency_test.go` (modify) | `perfQuiesce`, part targets, `getAssembled`, the latency store's key log, failure and hold switches. |
| `internal/console/testdata/perf-budgets.txt`, `perf-session-s3.txt` (modify) | `over:` records deleted task by task; the session ceiling lowered. |

---

### Task 1: Copy rows for the cache and the deferred parts

**Files:**
- Modify: `docs/superpowers/plans/2026-10-25-console-perf-copy.md` (rows from `CPF-20`)
- Modify: `docs/superpowers/plans/LUNA-COPY-BRIEF-CONSOLE-PERF.md` (a plan 2 section)
- Create: `docs/superpowers/plans/LUNA-COPY-REVIEW-CONSOLE-PERF-2.md`

**Interfaces:**
- Produces: approved rows `CPF-20` to `CPF-28`. Tasks 6 and 7 add them to `consolePerfCopyBuilt` (`approved_console_perf_copy_test.go`) when they write them.

| id | file | draft text |
|---|---|---|
| CPF-20 | `internal/console/viewparts.go` | As of <age> ago. |
| CPF-21 | same | less than a minute |
| CPF-22 | same | 1 minute |
| CPF-23 | same | <n> minutes |
| CPF-24 | same | 1 hour |
| CPF-25 | same | <n> hours |
| CPF-26 | `internal/console/templates/parts.html` | Loading the latest from the platform. |
| CPF-27 | same (inside `<noscript>`) | This part is still loading. Reload the page in a moment to see it. |
| CPF-28 | same | This part could not be read just now. Reload the page to try again. |

- [ ] **Step 1: Add the rows** as `pending`, placeholders noted (`<age>` is one of CPF-21 to CPF-25; `<n>` a whole number of 2 or more).
- [ ] **Step 2: Extend the brief** with a plan 2 section: where each string shows (small text under a section of an app or account page; a placeholder in place of a section while it loads; the same placeholder with JavaScript off; the text a failed load leaves), and that CPF-20 is assembled with one of CPF-21 to CPF-25. Commit, then run Luna exactly as plan 1 Task 1 Step 5, with output `LUNA-COPY-REVIEW-CONSOLE-PERF-2.md` and the prompt naming rows CPF-20 to CPF-28.
- [ ] **Step 3: Apply Luna's text verbatim**, mark rows `approved` (delegation note as in plan 1), run `go test . -run TestConsolePerfCopy -count=1` (PASS), commit with message `console perf: copy for the view cache and deferred parts`, ending with the Co-Authored-By line.

### Task 2: One gate read per request; the account manifest off the response path; last-account written on change

Spec §2.4 C rows 1 to 3: `ensureAccountManifest` re-reads on every app tab; `SetLastAccount` writes on every view; `AccountsFor` runs three times and the route table is read twice per app tab.

**Files:**
- Create: `internal/console/pagememo.go`; Test: `internal/console/pagememo_test.go`
- Create: `internal/console/bgwork.go`: `type bgWork struct{…}` with `Go(f func())` and `Wait()`; `Server.bg bgWork`. Every goroutine a request starts runs through `s.bg.Go`: this task's account-manifest check, Task 3's edge-fold refresh, Task 6's view loads and the inner metrics and economics sweeps, so a test can wait for all of them (Task 6's `waitBackground`).
- Modify: `internal/console/claim_routes.go:59-69` (`registerRoute`)
- Modify: `internal/console/server.go`: `account` (`:2426`), `accountPage` (`:3344`, `:3353`), `memberAccount` (`:2361`), `ensureAccountManifest` (`:4087-4103`), `appPage` (`:3406`, `:3424`)
- Modify: `internal/console/accountreview.go:37`, `:41` (`appAccountReview` gains `ctx context.Context` as its first parameter)
- Modify: `internal/console/view.go:558` (`Assemble`'s route read)
- Modify: `internal/console/perflatency_test.go` (switches on `perfLatency`)

**Interfaces:**
- Produces:
  - `func withPageMemo(ctx context.Context) context.Context`
  - `func memoOnce[T any](ctx context.Context, key string, f func() (T, error)) (T, error)`: the first call per key per request runs `f`; later calls return its result (error included); with no memo in `ctx` it just runs `f`.
  - `var pageMemoHits atomic.Int64`: incremented on every memo hit (read by tests).
  - `func (s *Server) accountsFor(ctx context.Context, addr string) ([]Account, error)` (memo key `accounts:<addr>`) and the package-level `func memoRoutes(ctx context.Context, regPath string) ([]registry.Route, error)` (memo key `routes:<regPath>`, through `openRegistry`), so `Assemble` and `appAccountReview` share one route read. Every page-path caller of `s.store.AccountsFor` and of `reg.List()` with a request context uses these. Callers copy before sorting or appending.
  - `func (s *Server) ensureAccountManifestLater(acct *Account)`: replaces the synchronous call at `server.go:3406`. It returns at once. When `Server.manifestSeen` (a `sync.Map`, sqid to `struct{}`) does not hold the sqid and no check is running for it, it starts one goroutine (through `s.bg.Go`, Task 6) that runs today's `ensureAccountManifest` body on `context.WithTimeout(context.Background(), viewLoadTimeout)` and records the sqid on success. The check is still triggered only by a view. *(My call: the backfill is best-effort today; moving it off the response path keeps that and removes the only remote read left in the gates.)*
  - `func (s *Server) noteLastAccount(addr string, id int64) (wrote bool)`: writes `SetLastAccount` only when `Server.lastAccount` (a `sync.Map` addr to id, filled on write and by `memberAccount`'s `LastAccount` read) differs from `id`.
  - test-only, on plan 1's `perfLatency`, all built on the S3 fake's `OnRequest` hook so they act on real HTTP requests: `Keys() []string` (the object key of every `GetObject`, `PutObject` and `DeleteObject` and the prefix of every `ListObjectsV2`, in order); `Writes() []string` (the keys of the `PutObject` and `DeleteObject` requests alone, in order: the write oracle Task 8 checks against); `ResetKeys()` (clears both logs); `SetFail(match func(key string) bool)` (a matching request answers 500 after counting; nil clears it); `HoldNext(op string, match func(key string) bool) (held <-chan struct{}, release func())` with `op` `"get"` or `"list"` (the next matching request, and only that one, is read by the fake, then closes `held` and waits for `release` before its response is written, so it returns what was read before the hold); `OnPut(f func(key string))` (runs after each `PutObject` has been stored). Later tasks use these by name.

`registerRoute` wraps every handler with `withPageMemo` inside the mux (the mux has already set the pattern for plan 1's perf middleware) and keeps its existing claim-entry wrapping and order.

- [ ] **Step 1: Write the failing tests:**
  - `TestMemoOnceRunsOncePerRequest`: three `memoOnce(ctx, "k", f)` calls on one memo context run `f` once and return the same value; a second `withPageMemo(context.Background())` runs it again; a context with no memo runs `f` every time.
  - `TestSlowManifestReadDoesNotDelayThePage`: on `newPerfFixture`, `HoldNext("get", …)` on `accounts/<sqid>/account.json`; GET `/apps/kass` answers within 150 ms while the hold is in place; `release()`; after quiesce (wait for `held` closed and the check to finish), a second GET makes no `account.json` read.
  - `TestAppPageReadsAccountManifestOnce`: across two GETs of `/apps/kass` and a quiesce, `Keys()` holds `accounts/<sqid>/account.json` at most once.
  - `TestMissingAccountManifestIsStillBackfilled`: delete the manifest from `fx.rel`; GET `/apps/kass`; after the check finishes the manifest exists (the existing `TestAppPageBackfillsAccountManifest`, `server_test.go:1439`, passes after it waits the same way).
  - `TestNoteLastAccountWritesOnlyOnChange`: `noteLastAccount(a, 1)` is true, again false, `noteLastAccount(a, 2)` true; `fx.st.LastAccount(a)` is 2.
  - `TestAppTabReusesGateReads`: `pageMemoHits` rises by at least 3 across one GET of `/apps/kass` (two repeat `AccountsFor` reads and one repeat route read).
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestMemoOnce|TestSlowManifestRead|TestAppPageReadsAccountManifestOnce|TestMissingAccountManifest|TestAppPageBackfillsAccountManifest|TestNoteLastAccount|TestAppTabReusesGateReads' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement** the interfaces above and switch the call sites listed.
- [ ] **Step 4: Run** Step 2's command plus `go test ./internal/console/ -run 'TestConsoleE2E|NonMember|Picker|TestAccountReview|TestTeamPage' -count=1`. Expected: PASS.
- [ ] **Step 5: Walk** with `CI=1`; delete any `over:` record it now reports under budget. Commit, message `console: one gate read per request; account manifest checked behind the page; last-account write only on change`, ending with the Co-Authored-By line.

### Task 3: The edge fold refreshes behind the request; one pipeline read; bounded and wasted reads

Spec §2.4 C rows 5 to 7, plus two wasted reads the 2026-10-25 inventory found.

**Files:**
- Modify: `internal/console/server.go:1281-1306` (`foldedEdgeIPs`), `:3467-3492` (`applyPipelineView`), `handleAccountSettings` (its `telemetry.Resolve(…, "")` at `:3328`), `handleAppLogs` (host list at `:3793-3805`)
- Modify: `internal/console/view.go` (`AppView` gains `PipelineErr error`), `:941` (`Versions` bounds its own context)
- Modify: `internal/console/pendinghandlers.go:473` (`pendingPipeline`), `internal/console/pipelinepage.go` (`handlePipelineSettingsPage`'s second `GetPipeline`, today `:228`)
- Modify: `internal/provision/provision.go` (export `ListRecordHosts`)
- Test: `internal/console/perffixes_test.go` (create), `internal/provision/provision_test.go` (extend)

**Interfaces:**
- Produces:
  - `foldedEdgeIPs` never waits on a fold: it returns the last fold (or nothing before the first) and, when the fold is older than `edgeFoldTTL` and none is running, starts one in a goroutine (through `s.bg.Go`, Task 6). The empty-fold rule (`:1281-1286`) is kept. The fold is still triggered only by a request.
  - `AppView.PipelineErr error`: set by `applyPipelineView` when the read fails, so `Pipeline == nil && PipelineErr == nil` means "no pipeline". `func pipelineOf(view *AppView) (*release.Pipeline, error)` replaces the second `GetPipeline` in `pendingPipeline`'s callers (the Overview and the Releases page's pending section) and in `handlePipelineSettingsPage`.
  - `var versionsTimeout = instanceStoreTimeout`: `Versions` and the nav plan's `VersionsPage` wrap their `ctx` with it.
  - Account settings resolve the account level only: `telemetry.Read(ctx, s.cfg.Releases, telemetry.AccountKey(sqid))` folded with `telemetry.Fold(acct, telemetry.Settings{})`, instead of `telemetry.Resolve(…, "")`, which reads `apps/<sqid>//telemetry.json`, a key nothing writes.
  - `func ListRecordHosts(ctx context.Context, s release.Store, acct, app string, max int) ([]string, error)` in `internal/provision`: one listing of the records prefix through `recordHosts`, no `Get`. The Logs tab's host picker uses it instead of `ListRecords`, which fetched every record (up to 500) only for its host name.

- [ ] **Step 1: Write the failing tests** in `perffixes_test.go`:
  - `TestEdgeFoldNeverBlocksARequest`: set `fx.srv.foldEdgeIPs` to a func that blocks on a channel; age the fold past `edgeFoldTTL`; two concurrent `fx.srv.dnsTargets()` calls return within 50 ms with the previous IPs; release the channel; the fold ran once.
  - `TestOverviewReadsThePipelineOnce`: seed a pipeline and one pending change for `kass`; `ResetKeys()`; GET `/apps/kass`; `pipeline.json` appears once in `Keys()`.
  - `TestPipelinePageReadsThePipelineOnce`: the same for `/apps/kass/settings/pipeline`.
  - `TestPipelineReadErrorStillSaysSo`: with `SetFail` matching keys ending `pipeline.json`, the pipeline section still shows its existing flash error and makes one pipeline read.
  - `TestVersionsGivesUpAtItsDeadline`: `versionsTimeout = 50 * time.Millisecond` for the test; a store whose listing blocks until its context ends; `Versions` returns an error within 200 ms.
  - `TestAccountSettingsReadsNoAppTelemetryKey`: GET the account's `/settings`; no key in `Keys()` contains `//`.
  - `TestLogsHostPickerReadsNoRecords`: with three instance records seeded; GET `/apps/kass/logs`; no `Get` of a key under `apps/<sqid>/kass/instances/`; all three hosts are in the picker.
  - `TestListRecordHostsMatchesListRecords` (in `internal/provision`): over a `DirStore` with records and a nested key, `ListRecordHosts` returns the hosts `ListRecords` returns, in the same order.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestEdgeFold|TestOverviewReadsThePipelineOnce|TestPipelinePage|TestPipelineReadError|TestVersionsGivesUp|TestAccountSettingsReads|TestLogsHostPicker' -count=1` and `go test ./internal/provision/ -run TestListRecordHosts -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** Step 2's commands plus `go test ./internal/console/ -run 'TestDomainGuidance|TestPending|TestPipeline|TestAccountSettingsPage|TestAppLogs' -count=1`. Expected: PASS.
- [ ] **Step 5: Walk** with `CI=1`, delete the `over:` records it now passes, commit, message `console: edge fold behind the request, one pipeline read, bounded Versions, no wasted telemetry or record reads`, ending with the Co-Authored-By line.

### Task 4: Settings builds only the section shown

Spec §2.4 C rows "Settings, `populateAppSettings`", "`appDeployEmpty`" and "`envCards` + `storeEnvCards`".

**Files:**
- Modify: `internal/console/server.go` (`handleAppSettings`, `populateAppSettings`, `renderAppSettingsForm`, as the nav plan leaves them)
- Modify: `internal/console/appsettings.go` (`assembleSettings`, `envCards`, `storeEnvCards`, `appDeployEmpty`; today `:328-401`, `:502-570`, `:751-762`)
- Test: `internal/console/appsettings_sections_test.go` (extend)

**Interfaces:**
- Produces:
  - `func (s *Server) assembleSettings(ctx context.Context, p *page, acct *Account, section string) *SettingsView` (new last parameter; the direct caller at `appsettings_test.go:1139` passes the section it asserts on). It always returns a non-nil view, sets `NoBucket` for every section, and builds only:

    | section (after the nav plan) | builds |
    |---|---|
    | general | `AppFlags` (the control-plane card now lives here), `appDeployEmpty` (only when owner, not control plane and no routes), the mismatch target (`AccountBySqid`, `Role`), `loadSwapPolicy` |
    | domains | `settingsDomains` (claims, `aliasReadings`, `warmRecords`, catch-all views), `readyRouteHost`, `settingsGates` |
    | placement | `populateAppPlacement` (SQLite and registry only) |
    | pipeline | the pipeline from `pipelineOf(p.Detail)` (Task 3) |
    | environments | `envCards` |
    | storage | `storeCard`, `storeEnvCards` |
    | email | `mailCard` |
    | features | `featuresCard` |
    | errors-analytics | `telemetry.Resolve` |
    | delete | nothing beyond `appPage` |

    `StoreUnavailable`, `MailUnavailable` and `FeaturesUnavailable` (`appsettings.go:388-390` today) are set only inside their own section's builder, so an unbuilt section never reads as unavailable. `populateAppSettings(r, p, acct)` passes `p.SettingsSection`; `renderAppSettingsForm` passes the form's section.
  - `appDeployEmpty` asks each prefix for one key: `release.PageLister.ListPage(ctx, prefix, "", 1)`, falling back to `List` when the store is not a `PageLister` or answers `errors.ErrUnsupported` or `hostops.ErrContract` (the claim boundary's answer for a store without it, `hostops/mutation_boundary.go:135`). The rename door's uses (`appsettings.go:860`, `:915` today) get the same.
  - `envCards` and `storeEnvCards` share one read of each `stores/<env>.json`: `func (s *Server) storeRecords(ctx context.Context, sqid, app string) (map[string]*objstore.Record, error)` behind the request memo (key `stores:<sqid>/<app>`). In strict mode the strict listing's records are reused instead of read again.

- [ ] **Step 1: Write the failing tests** (fixture seeded as plan 1's `newPerfFixture` seeds it: records, environments, stores, mail, features, a domain claim):
  - `TestSettingsGeneralReadsNoOtherSection`: `ResetKeys()`; GET `/apps/kass/settings`; no key in `Keys()` is under `apps/<sqid>/kass/instances/`, `status/boxes/`, `control/cert-warm/`, `stores/`, the config environments prefix, or a `telemetry.json`.
  - `TestSettingsDomainsReadsNoEnvironments`: GET `/settings/domains`; no `stores/` or environments key; the gates table still renders.
  - `TestEveryUnbuiltSectionIsNotUnavailable`: for general, domains, placement, environments, delete: the body has none of the storage, email or features "unavailable" texts.
  - `TestStoreRecordReadOncePerPage`: GET `/settings/storage` with one environment store; its `stores/<env>.json` key appears once.
  - `TestAppDeployEmptyAsksForOneKey`: a test store with `ListPage` that records `limit`; `appDeployEmpty` calls it with limit 1 and never calls `List`; over a store without `ListPage` it falls back to `List` and answers the same.
  - Existing: `TestBucketlessSettingsSectionsExplainConfiguration` (`appsettings_sections_test.go:100`), the nav plan's `TestAppSettingsSectionRoutes`, `TestErrorsAndAnalyticsSection` and `TestAppSettingsPlacementSection` still pass.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestSettings|TestEveryUnbuiltSection|TestStoreRecordReadOnce|TestAppDeployEmpty|TestBucketless|TestAppSettings|TestErrorsAndAnalyticsSection' -count=1`. Expected: the new tests FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** Step 2's command and `go test ./internal/console/ -run 'TestAppRename|TestAppDomain|TestAppGate|TestStoreDestroy|TestAppSwap|TestControlPlane|TestAppPlace' -count=1`. Expected: PASS.
- [ ] **Step 5: Walk** with `CI=1`, delete the settings `over:` records it now passes, commit, message `console: settings builds only the section shown; one-key emptiness check; store records read once`, ending with the Co-Authored-By line.

### Task 5: No read twice inside one page

**Files:**
- Modify: `internal/console/instancepage.go:285-298`, `internal/console/apisystemupdate.go:269` (`systemBoxes`), `internal/console/apiinstances.go:491-512` (`loadBoxJoin`, `loadBoxJoinComplete`), `:540` (`loadRolloutJoin`), the geoip inventory reached from `updatesPage` (`apisystemgeoip.go:241`, `:252`), `internal/console/apidomains.go:1361` (`aliasReadings`)
- Modify: `internal/console/server.go` (`handleAppInstances`: `appDefault` and the second `liveEdges`), `internal/console/regiondefault.go:34-41`, `internal/console/regioncandidates.go:203` (`liveEdges`), `:285` (`appPolicy`), `server.go:5250` (`instanceDomainFor`)
- Test: `internal/console/perffixes_test.go` (extend)

**Interfaces:**
- Produces:
  - `type boxSnapshot struct { Boxes []status.Box; Complete bool; Err error }`: what `status.LoadBoxesComplete` (`status/fleet.go:224`) returns, kept whole so a reader that must fail closed on partial evidence still can.
  - `func (s *Server) platformBoxes(ctx context.Context) boxSnapshot` (memo key `boxes:platform`), read once per request. Strict readers (`loadBoxJoinComplete`, automatic placement) use `Complete` and `Err` exactly as they use `LoadBoxesComplete`'s results today; lenient readers (`loadBoxJoin`, `systemBoxes`, `geoipInventory`, `aliasReadings`) take `Boxes` and treat `Err` as they treat `LoadBoxes`' error today.
  - `liveEdges` behind the memo (key `edges`); `instanceDomainFor` and `appPolicy`'s instance-manifest read behind the memo (key `instances-manifest:<sqid>/<app>`).

- [ ] **Step 1: Write the failing tests:**
  - `TestInstancePageLoadsBoxesOnce`: GET `/apps/kass/instances/kass.carlosapp.dev`; the `status/boxes/` listing appears once in `Keys()`.
  - `TestRunningTabReadsEdgesAndManifestOnce`: GET `/apps/kass/instances`; `control/edges/` listed at most once and `instances.json` read at most once.
  - `TestPartialBoxListingStaysPartial`: with `SetFail` matching one box snapshot key, `platformBoxes` reports `Complete == false` and `Err == nil`, and the strict caller still refuses as it does today (the existing completeness test for the deploy watch, `loadBoxJoinComplete`'s, still passes).
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestInstancePageLoadsBoxesOnce|TestRunningTabReadsEdgesAndManifestOnce|TestPartialBoxListingStaysPartial' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** Step 2's command and `go test ./internal/console/ -run 'TestInstancePage|TestInstancesTab|TestRegion|TestBrowserUpdates|TestSystemUpdate|TestBoxJoin|TestAPIInstances' -count=1`. Expected: PASS.
- [ ] **Step 5: Walk** with `CI=1`, delete records it now passes, commit, message `console: each remote read once per page; box completeness kept`, ending with the Co-Authored-By line.

### Task 6: The view cache

**Files:**
- Create: `internal/console/viewcache.go`; Test: `internal/console/viewcache_test.go`
- Create: `internal/console/viewloaders.go` (every loader lives here; empty but for the probe's in this task); Test: `internal/console/viewloaders_test.go` (`TestViewLoadersAreRestricted`)
- Modify: `internal/console/server.go` (`Server.views *viewCache`, set in `NewServer` to `newViewCache(s.now, viewCacheMax)`; `Server.now func() time.Time`, `time.Now` by default, the clock every request-time derivation in Tasks 9 to 14 reads)
- Modify: `internal/console/perfwalk_test.go` (`perfQuiesce = func(fx *consoleFixture) { fx.srv.waitBackground() }`; `perfColdReset = func(fx *consoleFixture) { fx.srv.resetForColdView() }`; `newPerfFixture` sets `fx.clock` and points `fx.srv.now` at it)
- Modify: `internal/console/metricsview.go:361`, `internal/console/economicsview.go:288-300` (their own background sweeps run through `s.bg.Go`, Task 2's `bgWork`, as view loads do from this task on).
- Create: `internal/console/viewreset_test.go`: `func (s *Server) waitBackground()` (test-only: `s.bg.Wait()`) and `func (s *Server) resetForColdView()` (test-only), which first waits for background work and then gives the server what a restart would: a fresh `newViewCache(s.now, viewCacheMax)`, an empty `manifestSeen`, an unset edge fold, and empty inner caches in `LoadMetrics` and `LoadEconomics`. `perfQuiesce` is `fx.srv.waitBackground()`, so counts and resets never run while a request-triggered worker is still reading. *(Astra round 3, finding 9.)*

**Interfaces:**
- Produces:
  - `type viewKey struct { Acct, App, Part string }`: `Acct` is the account sqid, `""` for deployment-wide entries; `App` is `""` for account-wide entries; `Part` names the read and, for filtered reads, carries the filter key (Task 12).
  - part-name constants used by every later task: `partCore`, `func versionsPart(page int) string` (`versions?page=<n>`), `partTags`, `partRetention`, `partInstancesManifest`, `partAppReport`, `partTelemetry`, `partGates`, `partClaims`, `partCertWarm`, `partCatchall`, `partDeployEmpty`, `partEnvs`, `partStore`, `partMail`, `partFeatures`, `partSwap`, `partRecordHosts`, `partApps`, `func trashPart(app string) string` (one tombstone per entry, see Task 8's second rule), `partEntitlement`, `partAccountTelemetry`, `func fleetBoxesPart(fleet string) string`, `partFleetJSON`, `partBoxes`, `partEdges`, `partMetrics`, `func economicsPart(period string) string`, `partStorePending`, `partStoreUsage`, `partArchitecture`.
  - `const (liveWindow = 30 * time.Second; writtenWindow = 5 * time.Minute; viewCacheMax = 4096)` and `var viewLoadTimeout = 15 * time.Second` (a var so a test can shorten it).
  - `type viewCloner[T any] interface { viewClone() T }`: every cached type implements it, copying every slice and map it holds (pointer fields are shared and read-only).
  - `type viewResult[T any] struct { Val T; At time.Time; Stale bool }`
  - `func newViewCache(now func() time.Time, max int) *viewCache`
  - **The restricted loader** (rule (a), made structural; Astra round 4, findings 2 to 4):
    - `type viewLoadEnv struct { Ctx context.Context; Store release.Store; Pub ed25519.PublicKey; ReadAt time.Time; LookupTXT func(ctx context.Context, name string) ([]string, error) }`, built by the cache for each load. It holds the observed object store, the release key, the time the load started (only for library calls that need a read time, such as the box listing's 24-hour horizon; nothing derived from it is shown), and DNS as one explicit, named dependency. It holds no `*Server`, no console `Store`, no registry and no clock.
    - `type viewLoader[A, T any] func(env viewLoadEnv, key viewKey, arg A) (T, error)`. Every loader is a package-level function in `internal/console/viewloaders.go`, so it can reach neither a `*Server` nor the console `Store`: it is given neither, and that is checked by the compiler. `arg` carries the load's inputs as plain data (a page number, a filter, a period's dates).
    - `TestViewLoadersAreRestricted` (`viewloaders_test.go`, built on `go/parser`) closes the remaining doors, which are package-level globals. (1) At every call of `viewPeek`, `viewWait` and `viewGet`, the loader argument is an identifier naming a function declared in `viewloaders.go`: no function literal, no method value, nothing that could capture state. (2) No function in `viewloaders.go`, nor any package-level function of package `console` they call, transitively by name, mentions `openRegistry`, `memoRoutes`, `registry.`, `database/sql`, `time.Now`, `time.Since`, `time.Until`, `context.Background` or `context.TODO` (a store call off `env.Ctx` would escape the read set), or has a receiver. (3) Every `A` and `T` named in `var viewLoaderTypes` (one entry per loader, kept complete by (1)'s scan) is, by `reflect`, plain data, with no pointer to anything mutable outside the value, no func, chan or interface field. The two read-only pointers `appCore` holds (`*release.Pipeline`, `*release.ProductionFlag`) are listed by name as allowed.
    - Everything that needs local state, the registry or the clock is joined per request, in the screen's fill, from the cached facts. Each later task names, per loader, what is cached and what is joined.
  - `func viewPeek[A any, T viewCloner[T]](c *viewCache, key viewKey, window time.Duration, load viewLoader[A, T], arg A) (viewResult[T], bool)`: never blocks. A valid entry returns a clone and `true`, with `Stale` when older than `window`, in which case a refresh is started unless one is running at the entry's current generation. A missing or invalid entry returns `false` and starts a load unless one is running at the current generation.
  - `func viewWait[A any, T viewCloner[T]](ctx context.Context, c *viewCache, key viewKey, window time.Duration, load viewLoader[A, T], arg A) (viewResult[T], error)`: a valid entry returns a clone at once; otherwise joins the load running at the current generation or starts one, and waits for it or for `ctx`.
  - read sets: every entry carries `type readSet struct { keys map[string]bool; prefixes []string }`, the object keys its load read and the prefixes it listed, filled while the load runs by Task 8's tracker through the load's context (`withReadSet(ctx, *readSet) context.Context`). An entry keeps two: the **published** set, of the value it is serving, and the **in-flight** set, of the load running now. A load starts with an empty in-flight set. Only a successful publish replaces the published set with the in-flight one. A failed or discarded load drops its in-flight set and leaves the published set alone. *(Astra round 4, finding 1: a refresh that has not yet reached a key must not hide that the value being served depends on it.)*
  - `func (c *viewCache) touched(key string) []viewKey`: for every entry whose published or in-flight read set holds `key` or a prefix of it (an entry exists, with its set, from the moment its first load starts), bump its generation and mark it invalid; a load that started at an older generation, first load or refresh, then discards its result. Returns the entries it invalidated.
  - `func (c *viewCache) reread(ctx context.Context, keys []viewKey) (failed int)`: for each key that has an entry, start a load at its current generation; all run concurrently under `ctx`, and `reread` waits for them. A success publishes; a failure leaves the entry invalid and counts in `failed`.
  - `func (c *viewCache) snapshot() []viewEntryInfo` (test-only: key, generation, valid, read set), for Task 8's coverage check.
  - `func asOfText(now, at time.Time) string`: CPF-20 with CPF-21 to CPF-25 (under a minute, 1 minute, n minutes, 1 hour, n hours).

The rules the implementation keeps:
- A load runs in its own goroutine (through `s.bg.Go`) on `context.WithTimeout(context.Background(), viewLoadTimeout)`, never on a request's context, so a closed tab does not cancel a load other viewers share and no span lands on a finished request. (Its S3 requests are counted in `Server.PerfBackground()` by plan 1's `TimeDoer`.) `reread`'s loads run on the mutation's own context, bounded the same way.
- Each entry stores its loader and argument (bound as `func(viewLoadEnv) (any, error)`) so `reread` can re-run it, plus its value, `At`, generation and the generation of the load in flight, if any. Single flight is per key and generation.
- A refresh that fails leaves the previous valid value in place (the next view retries once the window has passed again) but never makes an invalid entry valid.
- Over `max` entries, the least recently used entries with no load in flight are dropped.
- Nothing runs on a timer, and no goroutine outlives its load.

- [ ] **Step 1: Write the failing tests** (a controllable clock; loaders that count and block on channels; a test type `testVal` with `viewClone`):
  - `TestViewPeekMissStartsOneLoad`: two peeks on a miss both return `false`; the loader runs once; after `quiesce`, a peek returns the value, not stale.
  - `TestViewPeekStaleServesAndRefreshesOnce`: after `window` passes, three peeks return the old value with `Stale` and the loader runs once more.
  - `TestViewWaitJoinsTheRunningLoad`: a peek starts a blocked load; `viewWait` waits; releasing the loader returns its value to both, with one run.
  - `TestViewWaitHonoursItsContext`: a blocked loader and a 20 ms `ctx`: `viewWait` returns `ctx.Err()`.
  - `TestLoadInFlightAtAWriteNeverPublishes`: two sub-tests. *First load:* a peek on a miss starts a load that records key `k` in its read set, reads value A and blocks; `touched("k")` then `reread` with a loader now answering B; release the first load; the entry holds B, never A, at any point a peek can see. *Refresh:* the same with a warm stale entry whose refresh reads A.
  - `TestWriteToADependencyTheRefreshHasNotReachedInvalidates`: a warm entry whose published set holds `a` and `b`; a refresh starts, reads `a` and blocks before `b`; `touched("b")` invalidates the entry (from the published set), and the refresh, released, discards its result.
  - `TestWriteAfterAFailedRefreshStillInvalidates`: a warm entry whose published set holds `b`; a refresh that fails after reading only `a`; the entry still serves its old value (stale) with its published set intact; `touched("b")` invalidates it.
  - `TestTouchedCoversExactKeysAndListedPrefixes`: three entries, one that read `a/x`, one that listed `a/`, one that read `b/y`; `touched("a/x")` invalidates the first two and not the third; `touched("a/z")` invalidates only the lister.
  - `TestRereadFailureLeavesEntryInvalid`: the re-read fails; `failed == 1`; the next peek is a miss, not the pre-write value.
  - `TestBackgroundWaitCoversEveryWorker`: a view load, a `bg.Go` worker and a held loader; `waitBackground` returns only after all three end.
  - `TestHungLoadIsBoundedAndRetried`: with `viewLoadTimeout` shortened to 50 ms, a loader that blocks until its context ends; while it runs, peeks start no second goroutine; after it ends, the next peek of the stale entry starts one.
  - `TestViewKeysAreAccountScoped`: `{Acct: "a", App: "api"}` and `{Acct: "b", App: "api"}` hold different values.
  - `TestViewCacheEvictsLeastRecentlyUsed`: `max` 3; four keys loaded; the least recently peeked is gone; an entry mid-load is not evicted.
  - `TestViewValuesAreCopies`: changing a slice element of a peeked value does not change the next peek's value.
  - `TestAsOfText`: 20 s → CPF-20 with CPF-21; 60 s → CPF-22; 150 s → CPF-23 with 2; 1 h → CPF-24; 3 h → CPF-25 with 3 (approved text verbatim).
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestView|TestLoadInFlight|TestWriteToADependency|TestWriteAfterAFailedRefresh|TestTouched|TestRereadFailure|TestBackgroundWait|TestHungLoad|TestAsOfText' -count=1 -race`. Expected: FAIL.
- [ ] **Step 3: Implement**; add CPF-20 to CPF-25 to `consolePerfCopyBuilt`; set `perfQuiesce` and the fixture clock.
- [ ] **Step 4: Run** Step 2's command and `go test . -run TestConsolePerfCopy -count=1`. Expected: PASS.
- [ ] **Step 5: Commit**, message `console: in-process view cache: view-triggered single-flight refresh, read sets, generations that cover in-flight loads, immutable values`, ending with the Co-Authored-By line.

### Task 7: Deferred parts

**Files:**
- Create: `internal/console/viewparts.go`; Test: `internal/console/viewparts_test.go`
- Create: `internal/console/templates/parts.html`
- Modify: `internal/console/server.go` (two registrations beside `:1525` and `:1512`; `page` gains `Deferred string` and `AsOf time.Time`)
- Modify: `internal/console/templates/layout.html` (the `partloader` partial, included once before `</body>`)
- Modify: `internal/console/testdata/claim-routes.txt` (two lines), `claim_invariant_fixtures_test.go` (two `claimRead` entries), `claim_invariant_probes_read_test.go` (`claimPageRead` follows deferred parts; two probes)
- Modify: `internal/console/perfwalk_test.go` (`perfTargets` gains one target per registered part; `getAssembled`), `internal/console/testdata/perf-budgets.txt` (two `deferred: deferred part` records)

**Interfaces:**
- Consumes: `viewPeek`, `viewWait`, `asOfText`, approved CPF-26 to CPF-28.
- Produces:
  - `type viewMode int; const (viewCached viewMode = iota; viewBlocking)`
  - `var errViewPending = errors.New("console: part not loaded yet")`
  - `func viewGet[A any, T viewCloner[T]](ctx context.Context, s *Server, p *page, mode viewMode, key viewKey, window time.Duration, load viewLoader[A, T], arg A) (T, error)`: `viewCached` peeks and returns `errViewPending` on a miss; `viewBlocking` waits under `ctx`. A stale result sets `p.AsOf` to the oldest stale `At` seen on this page.
  - `type viewPart struct { Gate func(s *Server, w http.ResponseWriter, r *http.Request) (page, *Account, bool); Fill func(s *Server, r *http.Request, p *page, acct *Account, mode viewMode) error; Template string }`. `Gate` is the very function the part's page calls first (for app parts, `appPage`'s gates, which the tab handlers already share; for an account page, the gate that page calls, including any role or owner check and any check on a query parameter that the page does on its path, such as the instance page's host or the fleet page's `resolveOwnedFleet`). `Fill` is the page's own fill. A part is never registered without its page's gate.
  - `var appParts, accountParts map[string]viewPart` (empty in this task; Tasks 9 to 14 add entries)
  - routes `GET /a/{sqid}/apps/{app}/part/{part}` → `handleAppPart` and `GET /a/{sqid}/part/{part}` → `handleAccountPart`. Each looks up the part first (unknown is `http.NotFound`), runs its `Gate` before anything else, then `Fill(viewCached)` (which starts every missing load at once, so independent reads run concurrently) and `Fill(viewBlocking)` under `r.Context()` bounded by `viewLoadTimeout`; renders `Template` with `Cache-Control: no-store`; on an error that is not a rendered degrade answers 503 with the `partfailed` partial (CPF-28). Query parameters pass through to `Fill` (filters, `host`, `section`, `fleet`). There are no operator part routes (Part 3 owns those pages).
  - `func (s *Server) renderView(w http.ResponseWriter, r *http.Request, p page, name, partURL string, fill error)`: `errViewPending` sets `p.Deferred = partURL` and renders `name` (whose body branch shows the placeholder); any other error is the screen's existing error handling; nil renders normally.
  - partials in `parts.html`: `deferred` (`<div class="deferred" data-part="{{.Deferred}}">` with CPF-26 and a `<noscript>` CPF-27), `asof` (CPF-20 in small text when `.AsOf` is set), `partfailed` (CPF-28), `partloader` (the inline script), `part_text` (`{{template "asof" .}}<p>{{.Msg}}</p>`, the fragment the tests' probe part renders).
  - test-only: `func getAssembled(t *testing.T, c *http.Client, u string) (status int, body string)`: GET `u`; then, up to five rounds, replace each `<div class="deferred" data-part="X">…</div>` with the body of a GET of `X` on the same client, as the loader script does. `claimPageRead` uses the same splice, so claim probes assert on the assembled page.
  - test-only: `func registerProbePart(t *testing.T, key viewKey, objectKey string)`: adds an app part `probe` (gate: `appPage`'s) whose `Fill` reads `objectKey` through `viewGet` with the loader `loadProbeObject` (in `viewloaders.go`: one `env.Store.Get` of its `arg`) into `p.Msg` and renders `part_text`; removed in `t.Cleanup`. Tests that use it are not parallel.

The loader script, in the Logs tab's style: for each `[data-part]` element, `fetch(el.dataset.part, {headers: {Accept: "text/html"}, signal})` with an `AbortController` aborting after 20 s; on `ok` replace the element's `outerHTML` with the response text; otherwise (or on abort) replace it with the response text when there is one, else with CPF-28. After each replacement it dispatches `document.dispatchEvent(new CustomEvent("carlos:part", {detail: {part: <the part URL>, root: <the inserted element>}}))`. This plan owns that event; the operator-pages plan uses the same one. No polling and no retry: a part is fetched once per page view.

**No script inside a deferred fragment.** A fragment inserted with `outerHTML` does not run its `<script>` elements, so a template rendered as a part never contains one. A page's behaviour lives in its frame as an initializer that runs once on `DOMContentLoaded` over the whole document and again on every `carlos:part` over `event.detail.root`, finds its elements by id or attribute inside the root it is given, and never uses `document.currentScript`. *(Astra round 3, finding 5.)* With JavaScript off the `<noscript>` text stands, and a reload is a warm view because the miss started the load.

Every screen converted in Tasks 9 to 14 follows one shape: its template becomes `{{define "<name>"}}{{template "top" .}}…chrome (flash, appnav, banners, page head)…{{if .Deferred}}{{template "deferred" .}}{{else}}{{template "<name>_body" .}}{{end}}{{template "bottom" .}}{{end}}` and `{{define "<name>_body"}}{{template "asof" .}}…the existing body…{{end}}`; its handler becomes the gate, `Fill(viewCached)`, `renderView`; its part entry reuses the same `Gate`, `Fill` and `<name>_body`. Each cached read named in Tasks 9 to 15 becomes a loader in `viewloaders.go`, named `load<Read>` (for example `loadTags`, `loadRetention`, `loadRecordHosts`, `loadEnvFacts`), returning only what it read. The fill joins anything local afterwards. Where a task names no loader, that is the rule. *(My call: on a miss the whole body is the deferred part, except where a section can render without the missing data, which Tasks 10, 11 and 13 make parts of their own: Releases' Versions, Running's app self-report and Domains' box readings. The change to each template stays at its first and last lines.)*

- [ ] **Step 1: Write the failing tests** (the probe part stores `"one"` at `apps/<sqid>/kass/probe.json` in `fx.rel`):
  - `TestEveryPartGatesLikeItsPage`: for each registered part (the probe here; Tasks 9 to 14 add theirs, and this test walks both tables, so each new part is covered without an edit): signed out gives the same 302 to `/` the pages give; a signed-in non-member gives a 404 whose body equals that user's 404 for `/a/<sqid>/apps/kass` (app parts) or `/a/<sqid>/` (account parts); for all, `perfLatency.Calls()` is unchanged. An unknown part name is a 404 with no call. Parts with an extra check get their own refusal test in the task that adds them (Tasks 11, 13, 14).
  - `TestPartRendersTheValue`: Paul GETs `/apps/kass/part/probe`: 200, `one`, `Cache-Control: no-store`; a second GET makes zero S3 calls.
  - `TestPartFailureAnswers503WithCopy`: with `SetFail` matching `probe.json`, the part answers 503 and its body is CPF-28.
  - `TestDeferredPartialsCarryTheirCopy`: executing `deferred` with `page{Deferred: "/x"}` gives `data-part="/x"`, CPF-26, and CPF-27 inside `<noscript>`; `asof` with a zero `AsOf` gives nothing and with one three minutes old gives CPF-20 with CPF-23.
  - `TestAsOfShowsOnStaleData`: with `fx.clock` moved past `writtenWindow`, the part still answers `one` and now carries CPF-20.
  - `TestGetAssembledFollowsParts`: a body holding one `deferred` div for the probe assembles to `one`.
  - `TestNoDeferredFragmentHasAScript`: on `newPerfFixture` with every seed, for every key of `appParts` and `accountParts` (the tables, so later parts are covered without an edit) and every target `perfTargets` gives it, the fragment's body contains no `<script` (case-insensitive). Tasks 9 to 14 keep it passing.
  - `TestPartLoaderFiresTheEvent`: the rendered `partloader` contains `carlos:part` and dispatches it after the `outerHTML` replacement (a source assertion on the partial; no browser in CI).
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestEveryPartGates|TestPartRenders|TestPartFailure|TestDeferredPartials|TestAsOfShows|TestGetAssembled|TestNoDeferredFragmentHasAScript|TestPartLoaderFiresTheEvent' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement**; add CPF-26 to CPF-28 to `consolePerfCopyBuilt`. Add `route GET /a/{sqid}/apps/{app}/part/{part}` and `route GET /a/{sqid}/part/{part}` to `claim-routes.txt` in its sorted place; `claimFixtures` entries `claimRead("deferred part of an app page; the page's own gate")` and `claimRead("deferred part of an account page; the page's own gate")`; `claimReadProbes` entries `claimPageRead(nil, "/a/bab/apps/titogo/part/<a part Task 9 adds>", <its marker>)` and the account equivalent (until Tasks 9 and 14 add parts, point them at an unknown part name and expect the 404, then repoint them in those tasks). Add the two routes to `perfTargets` (one target per key of each table) and record each `deferred: deferred part`.
- [ ] **Step 4: Run** Step 2's command, `go test ./internal/console/ -run 'TestClaimRouteInventory|TestClaimFixture|TestClaimRead' -count=1`, `nice -n 19 go test ./internal/console/ -run '^TestClaimConsoleMutationInvariant$' -count=1`, `go test . -run TestConsolePerfCopy -count=1`, and the walk with `CI=1`. Expected: PASS.
- [ ] **Step 5: Commit**, message `console: deferred parts behind their page's own gate; loader script; route census entries`, ending with the Co-Authored-By line.

### Task 8: A write invalidates exactly what it touched; the request re-reads it before answering

The design, and why it replaces the declared-effect table. Three review rounds found effects missing from a hand-kept table (R1-2, R2-4, R3-3), each the same class: a write changed a key some cached read depended on, and nobody listed the pair. So the console now records the dependency instead of declaring it. Every cache entry records the keys its load read and the prefixes it listed (its read set). Every successful object-store write reports its key. A write invalidates, at once, every entry whose read set holds that key or a prefix of it. The request that wrote then re-reads those entries before it answers. Correctness then rests on two things a test can check directly, rather than on a list that has to be complete:

1. **Every object-store access is reported.** The two stores the console runs on report every access through one hook. A table test covers every exported method, and fails when a method is added without coverage.
2. **Two caching rules hold:**
   - **(a) A cached value holds only facts read from the object store.** Anything joined from local state is joined per request, from the cached facts. That covers registry routes, SQLite rows and the clock. Task 9 does this for bake state and the production nudge. Task 13 does it for the route-derived hosts in `partEnvs`.
   - **(b) A load whose set of keys comes from local state caches one entry per key.** Trash reads one tombstone per trashed app named in SQLite, so it caches one entry per tombstone (`trashPart(app)`). A newly trashed app is then a miss, never a stale list.

What the read sets cannot see (data the cache does not hold) needs no effect, because the cache holds only object-store reads. Writes made by other processes are still covered by the windows. *(Session lead's request, round 3: "choose the simpler-to-prove design and say why". This is it. The declared table, `wroteView` and its census go.)*

Admission falls out of the design. A refused request (session, CSRF, owner, confirmation page, validation error) writes nothing, so it invalidates nothing and re-reads nothing. A request that writes and then fails invalidates exactly what it wrote, which is correct.

**Files:**
- Modify: `internal/release/store.go` (`S3Store`: `SetObserver`, a report from each exported method), the `DirStore` file (`DirStore`: the same), `internal/release/changeindex.go` (the index's own raw read and write report too)
- Create: `internal/release/observer_test.go`
- Create: `internal/console/viewtrack.go`; Test: `internal/console/viewtrack_test.go`
- Modify: `internal/console/server.go` (`Config.Track`; `NewServer` binds it), `internal/console/claim_routes.go:59-69` (`registerRoute`: non-GET, non-HEAD requests get a write set and the re-read writer)
- Modify: `cmd/console/main.go` (`openStore` sets the observer on the store it opens; `serve()` passes the tracker in `Config.Track`); Test: `cmd/console/perfs3_test.go` (extend)
- Modify: `internal/console/claim_invariant_world_test.go` (`newClaimCaseWith`: when an option sets `Config.Track`, the claim world's `DirStore` gets its observer), `internal/console/claim_invariant_test.go` (`runClaimDoor`: the coverage check)

**Interfaces:**
- Consumes: `viewCache.touched`, `viewCache.reread`, `viewCache.snapshot`, `withReadSet`, plan 2 Task 2's `perfLatency.Keys`.
- Produces:
  - `internal/release`: `type AccessOp int` with `AccessRead`, `AccessList`, `AccessWrite`; `type AccessObserver func(ctx context.Context, op AccessOp, key string)`; `func (s *S3Store) SetObserver(f AccessObserver)` and `func (s *DirStore) SetObserver(f AccessObserver)`. Reads (`Get`, `Open`, `GetIfChanged`) report the key before the request goes out. Listings (`List`, `ListMod`, `ListPage`, `ListDirs` with its trailing `/` added, `ListETags`, `ListSizes`) report the prefix before the request goes out. Writes (`Put`, `PutFrom`, `Delete`, `DeleteIfMatch`, and the change index's own write) report the key after the store has acknowledged the write. A failed write reports nothing. Set it before the store is shared; it is not synchronised.
  - `internal/console`: `type StoreTracker struct{…}`; `func NewStoreTracker() *StoreTracker`; `func (t *StoreTracker) Observe(ctx context.Context, op release.AccessOp, key string)`; `Config.Track *StoreTracker`.
    - On a read or a listing, it adds the key or prefix to the read set in `ctx`, if any.
    - On a write, it calls `views.touched(key)` and adds the invalidated entries to the request's write set in `ctx`, if any.
    - One mutex orders it with `touched`. A load records a key before it reads, and a write is checked after it lands, so a read that saw the old value is always caught. The only read that can escape the check is one that started after the write, and that read saw the new value.
  - `NewServer`: with `Config.Track` set, binds it to `s.views` and the cache is on. With it nil, the cache is off: `viewGet` in either mode runs the loader inline on the request's own context, with no entry and no placeholder. *(My call: a store the console cannot observe could not be invalidated, so it is never cached.)* Production always sets it: `cmd/console`'s `openStore` sets the observer on the `S3Store` or `DirStore` it opens.
    - The default test fixtures build on `deletableStore` and pass no tracker. Their tests therefore run every read inline, exactly as today. That is plan 1's deliberately synchronous seam, and it keeps plan 1's instrumentation tests meaningful (Task 11).
    - `newPerfFixture` passes one, as does the claim world (this task), so the cached path is tested where it is turned on.
  - `func withWriteSet(ctx context.Context) (context.Context, *writeSet)` and `type viewRereadWriter struct { http.ResponseWriter; … }` (`WriteHeader`, `Write`, `Flush`, `Hijack`, `Unwrap`; it edits no header). `registerRoute` installs both on every request that is not GET or HEAD.
    - On the first `WriteHeader`, or a `Write` without one, it re-reads the write set's entries through `s.views.reread`, on `context.WithTimeout(context.WithoutCancel(r.Context()), viewLoadTimeout)`, and then passes the call down.
    - An empty write set does nothing. A write made after the response has started, or by a background pass, invalidates and is not re-read.
  - **Primers**, for an entry that a write creates rather than changes (Astra round 4, finding 5): `type viewPrimer struct { Match func(key string) (viewKey, bool); Load any }` (the loader and its `arg` derived from the key), `var viewPrimers []viewPrimer`. When a write's key matches a primer, the tracker adds the primer's entry to the request's write set even though no entry exists yet. The re-read writer then loads it, a real read through the observed store, before the response goes out. One primer exists: an app tombstone's key primes `{sqid, "", trashPart(app)}` (Task 14). A primed entry is a validated read, never a value written from the request's own state.
  - test-only: `func assertWriteCoverage(t *testing.T, before []viewEntryInfo, after []viewEntryInfo, written []string)`. Every entry in `before` that was valid and whose read set holds a written key, or a prefix of one, must have a newer generation in `after`; anything else fails, naming the entry and the key.

- [ ] **Step 1: Write the failing tests:**
  - `TestStoreObserverCoversEveryMethod` (`internal/release`): one table row per exported method of `*S3Store` (against the S3 fake) and of `*DirStore`. Each row calls the method and asserts the op and key reported; writes are reported only after success, and a refused conditional `Put` reports nothing. The test compares the table's method names with `reflect` over both types, so a method added without a row fails.
  - `TestReadRecordedBeforeAWriteIsNeverLost` (`internal/console`, `-race`, 1,000 iterations): a load that records `k` and reads it, racing a write of `k` and its `touched`. The entry never ends valid holding the pre-write value.
  - `TestUntrackedServerReadsInline`: `newConsoleFixture` (no tracker): the first GET of the Overview has no `data-part` and shows `v1`, and `fx.srv.views.snapshot()` is empty afterwards.
  - `TestProductionStoreIsObserved` (`cmd/console`): `openStore(rec)` over `CARLOS_DEPLOYMENT_DIR` and over the S3 fake both return a store whose observer feeds the tracker `serve()` passes in `Config.Track` (exercise the wiring helper `serve()` uses).
  - Warm-before-write acceptance, on `newPerfFixture`. For each case: view the screens, `waitBackground`, `snapshot`; do the write through its real door; `waitBackground`, `snapshot`. Pass both snapshots, with the keys the S3 fake saw written (`Writes()`: the oracle, independent of the tracker), to `assertWriteCoverage`. Then check the screen shows the new state with zero S3 requests on its next view. The cases Astra named, and the earlier ones:
    - `TestShipRefreshesDeployEmpty`: a new app `shop` with no routes; its General section warm (deploy-empty answers empty); ship `v1` through the CLI ship door; General no longer says the app is empty.
    - `TestInstanceCreateRefreshesHostsAndEnvs`: Logs' host picker (`partRecordHosts`) and Environments (`partEnvs`) warm; create an instance through the CLI door; the picker lists the new host and Environments shows it (its host join is per request, rule (a)).
    - `TestScenarioActivationRefreshesArchitecture`: Architecture warm; activate a scenario through the economics door; Architecture's rate card is the new scenario's.
    - `TestRefusedWritesInvalidateNothing`: a CSRF failure, a non-member, a plain member on an owner door, a validation error, and a promote stopped at its confirmation page. For each, the fake saw no write and every entry's generation is unchanged.
  - `TestReadSetsCoverEveryRead`: on `newPerfFixture`, for each target plan 1's `perfWalkTargets(fx)` gives (every screen in `perfInventory` with its defaults expanded exactly as the walk expands them, `skip` records excluded; Astra round 4, finding 6): `resetForColdView`, `ResetKeys`, `getAssembled`, `waitBackground`. Every `GetObject` key and `ListObjectsV2` prefix the fake saw is held by some entry's read set, or is on a short allowlist of reads the cache does not hold: the account-manifest check, the change index, and reads that plan 1's warm walk already allows by a `calls` record.
  - The coverage check inside `TestClaimConsoleMutationInvariant`. The suite builds its door consoles with `newClaimCaseWith(t, func(c *Config) { c.Track = NewStoreTracker() })`; `newClaimCaseWith`, seeing `Track` set after the options run, calls `dir.SetObserver(cfg.Track.Observe)` on the claim world's `DirStore` (`claim_invariant_world_test.go:464`). Every other `newClaimCase` user stays untracked and reads inline, unchanged. In each door's `setup`, outside every measured window, `runClaimDoor` assembles every app tab, settings section and account page of the door's account and app, then calls `waitBackground` and `snapshot`. After each run, it calls `waitBackground` and `snapshot` and runs `assertWriteCoverage` with that run's written keys from the suite's own raw-store recorder (`claimRawStore`'s events: an oracle the tracker does not feed). For a foreign run (`check(…, false)`), which writes nothing, no generation may move.
- [ ] **Step 2: Run** `go test ./internal/release/ -run 'TestStoreObserver' -count=1`, `go test ./internal/console/ -run 'TestReadRecordedBefore|TestUntrackedServer|TestShipRefreshes|TestInstanceCreateRefreshes|TestScenarioActivation|TestRefusedWrites|TestReadSetsCoverEveryRead' -count=1 -race`, `go test ./cmd/console/ -run TestProductionStoreIsObserved -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.** Some of these tests need screens converted later (Logs in Task 12, Architecture in Task 15). Write them now with `t.Skip("cached in Task N")` and remove the skip in that task. Every other case runs here, with the probe part standing in for a cached screen.
- [ ] **Step 4: Run** Step 2's commands, the gate-order tests `go test ./internal/console/ -run 'NonMember|CSRF|StepUp|FreshAuth|TestEveryCLIDoorNamesItsRoles|TestAuthCLIFamily|TestPromoteFlow|TestRollbackFlow' -count=1`, and `nice -n 19 go test ./internal/console/ -run '^TestClaimConsoleMutationInvariant$' -count=1`. The claim run's background reads happen in setup, outside measured windows. A door's own re-reads are reads inside its window. If the suite's recorder treats them as anything but the door's reads, record them as the door's reads; never silence the check. Expected: PASS.
- [ ] **Step 5: Prove the check bites.** Make one loader read a key without recording it (an `env.Store` call on `context.Background()` instead of `env.Ctx`, with the AST rule against it temporarily disabled). `TestReadSetsCoverEveryRead` must name that key, and the matching warm-before-write case must fail. Restore, then commit with message `console: writes invalidate what they touched, by read set; the writing request re-reads it before answering`, ending with the Co-Authored-By line.

### Task 9: App core through the cache: every app tab's shared reads

Spec §2.4 C row `assembleChannels`: List plus one Get per channel, sequential, on every app tab.

**Files:**
- Modify: `internal/console/view.go:552-643` (`Assemble`), `:761-805` (`assembleProduction`)
- Modify: `internal/console/server.go` (`appPage`, `applyPipelineView`, `handleApp`, `handleAppActivity`), `internal/console/accountreview.go` (`handleAppAccountReview`)
- Modify: `internal/console/templates/app_overview.html`, `app_activity.html`, `account_review.html` (the body wrap)
- Test: `internal/console/viewscreens_test.go` (create)

**Interfaces:**
- Produces:
  - `type appCore struct { Channels []ChannelView; ProductionFlag *release.ProductionFlag; ProductionErr error; Pipeline *release.Pipeline; PipelineErr error }` with `viewClone` (copies `Channels`; the two pointers are read-only), and `func loadAppCore(ctx context.Context, s release.Store, pub ed25519.PublicKey, acct, app string) (appCore, error)`: `assembleChannels`, `release.GetProduction` and `release.GetPipeline`, under `ctx`. It holds only what is read remotely, and only facts that do not change with the clock: every cached `ChannelView` has a zero `BakedUntil`, and the core keeps `PromotedAt`, `FastTrack` and the channel name from which it is derived. *(Astra round 2, finding 6.)*
  - `assembleChannels` loses its `now` parameter and its bake computation (`view.go:749-753`); `func channelBakes(channels []ChannelView, pipe *release.Pipeline, prod ProductionView, now time.Time)` sets `BakedUntil` on the request's copy: the legacy hold (`release.HoldFor(release.DefaultHolds, name)`) when there is no pipeline, the pipeline's `holdWindow` when there is (what `applyPipelineView` does today, `server.go:3480-3490`), cleared for fast-tracked channels and when production is off (`view.go:615-626`). `Assemble` calls it with its `now` argument and `applyPipelineView` with `s.now()`; the ladder is rebuilt from its result. Production's turning-off estimate is already derived per request in `productionView`.
  - `func productionView(flag *release.ProductionFlag, err error, channels []ChannelView, routes []RouteView, now time.Time) ProductionView` (`now` is `s.now()`): `assembleProduction` minus its read (`view.go:763`), so the route-dependent nudge (`:794-803`) is still computed from the request's routes. *(Astra finding 6: the routes are a local registry read and are never cached.)*
  - `Assemble(ctx context.Context, regPath string, s release.Store, pub ed25519.PublicKey, acct string, apps []string, dns DNSTargets, now time.Time, core func(app string) (appCore, error)) ([]AppView, error)`: `now` is explicit (screens pass `s.now()`, tests their clock, `storeCore` callers `time.Now()`), so the clock-dependent derivation below has a clock; routes come from `memoRoutes`; each app's channels, production flag and pipeline from `core`; `productionView`, the channel post-processing at `:615-626` and the ladder run on the request's own copy. An error from `core` is returned (callers map `errViewPending` to the placeholder).
  - `func storeCore(ctx context.Context, s release.Store, pub ed25519.PublicKey, acct string) func(app string) (appCore, error)`: `loadAppCore` with no cache, for callers that are not screens and for `view_test.go`'s existing `Assemble` calls (which pass `time.Now()` as `now`).
  - `func (s *Server) appCoreView(ctx context.Context, p *page, mode viewMode, sqid, app string) (appCore, error)`: `viewGet` with key `{sqid, app, partCore}`, `writtenWindow`.
  - `appPage` keeps the gates and chrome and no longer assembles. `func (s *Server) fillAppDetail(r *http.Request, p *page, acct *Account, mode viewMode) error` sets `p.Detail` (`Assemble` with `appCoreView`), the account review and `applyPipelineView` (from the core, no read). Every tab's `Fill` calls it first; anything that reads `p.Detail` (the nav plan's `liveNowTargets`, `assembleDeploymentTargets`, the ladder, `hasPublishedChannel`) runs after it.
  - parts `overview`, `activity`, `account-review` in `appParts`; the Overview's extra reads through `viewGet`: page 1 of the version list (`{sqid, app, versionsPart(1)}`, `writtenWindow`, a `versionPage{Views []VersionView; More bool}` with `viewClone`, loaded by `VersionsPage(ctx, …, 1)`; the same entry as Releases' first page), `appResourceMetrics` through the one metrics entry, `{"", "", partMetrics}`, defined here for every consumer: loader `loadMetricsFacts` (the uncached sweep `LoadMetrics` runs on a miss, `metricsview.go:257-410`; never `LoadMetrics` itself, whose inner-cache hit would read nothing and record nothing), result `metricsFacts` (the raw hourly samples and alert records per box), window `metricsWindow = 60 * time.Second` (the inner cache's own freshness, so S3 use does not rise). Per request, the app's rows (filtered to the app's own hosts by the account check at `server.go:3509-3531`), the staleness verdicts and the sparklines are built from the facts with `s.now()`. Task 15's operator metrics read the same entry, loader, type and window. *(Astra round 4, finding 3.)* `loadBoxJoin` (`{"", "", partBoxes}`, `liveWindow`, loader `loadBoxSnapshot` returning the `boxSnapshot` from Task 5; staleness and the join are computed per request). `loadAppCore` becomes the loader `loadAppCore(env viewLoadEnv, key viewKey, _ struct{}) (appCore, error)`; `VersionsPage` is wrapped as `loadVersionPage(env, key, page int)`. SQLite reads (events, pending changes) stay direct.

- [ ] **Step 1: Write the failing tests:**
  - `TestOverviewWarmMakesNoRemoteCalls`: `getAssembled` `/apps/kass` and quiesce; reset counts; GET: zero S3 and zero host calls, 200, shows `v1` on `stable`.
  - `TestOverviewColdArrivesWithAPlaceholder`: fresh `newPerfFixture`, latency on: the first GET's time to first byte is under 150 ms and the body has `data-part` for `overview`; `getAssembled` shows `v1`.
  - `TestBakeStateFollowsTheClockNotTheCache`: a legacy app (no pipeline) with production on and `stable` promoted 10 minutes ago, warm; the Releases page shows the bake delay and its skip control; move `fx.clock` past the hold's end (the cached core is now stale but still served); the next GET shows no bake delay and no skip control, before any refresh has finished (hold the refresh with `HoldNext("get", …)` on the channel pointer). The same with a pipeline's own window.
  - `TestDeferredReadsCountAsBackground`: on `newPerfFixture`, a cold Overview: its sample's `Calls["s3"]` is 0 and `fx.srv.PerfBackground()["s3"]` rose by the fake's request count for that load. Plan 1's `TestOverBudgetPageIsLogged` still passes on its untracked fixture, where the Overview's reads run inline on the request (the synchronous seam); if its only slow read was the account manifest, it now sleeps on every `Get`.
  - `TestProductionNudgeStillUsesRoutes`: with production off and a stable route present, the Overview shows the production-wiring nudge exactly as before; with no such route it does not.
  - `TestSameAppNameInTwoAccountsNeverShares`: a second account owning an app `kass` with a different channel version; each member sees only their own version, warm.
  - `TestConcurrentViewsShareNoState` (run with `-race`): warm Overview, Activity and account review (and, as Tasks 10 to 14 land, their screens: the test walks `appParts` and `accountParts`); eight goroutines each `getAssembled` every one five times; every body for one URL is identical to the first.
  - `TestActivityAndAccountReviewWarmMakeNoCalls`.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestOverview|TestBakeStateFollowsTheClock|TestDeferredReadsCountAsBackground|TestOverBudgetPageIsLogged|TestProductionNudge|TestSameAppNameInTwoAccounts|TestConcurrentViews|TestActivityAndAccountReview' -count=1 -race`. Expected: FAIL.
- [ ] **Step 3: Implement.** The existing tests of these screens run on the untracked fixture and need no change. Run `TestOverviewIsALadderNotAnEverythingPage` and `TestRecentActivity` on `newPerfFixture` as well, through `getAssembled`. Repoint Task 7's app-part probe at `overview`.
- [ ] **Step 4: Run** Step 2's command, `go test ./internal/console/ -run 'TestAssemble|TestAppPage|TestOverviewIsALadder|TestRecentActivity|TestActivityTab|TestAccountReview|TestAppTabBar|TestClaimRead' -count=1`, and the walk with `CI=1`.
- [ ] **Step 5: Delete** the `over:` records for `GET /a/{sqid}/apps/{app}`, `GET /a/{sqid}/apps/{app}/activity` and `GET /a/{sqid}/apps/{app}/account-review`; walk with `CI=1` (PASS); commit, message `console: app core, Overview, Activity and account review read through the view cache`, ending with the Co-Authored-By line.

### Task 10: Releases

**Files:**
- Modify: `internal/console/server.go` (`handleAppReleases` as the nav plan leaves it, `attachHint`, `instanceDomainFor`), `internal/console/deployments.go`
- Modify: `internal/console/templates/app_releases.html` (body wrap; the Versions section becomes its own part)
- Test: `internal/console/viewscreens_test.go` (extend); the nav plan's Releases tests in `deployments_test.go` and `server_test.go` (convert)

**Interfaces:**
- Produces:
  - part `releases`: `fillAppDetail`, then what the nav plan builds on `p.Detail` (`ReleaseSummary`, `PromoteChannels`, pending, `DeploymentTargets` from `liveNowTargets(p.Detail, assembleDeploymentTargets(p.Detail, acct.Sqid))`, the folds), plus `release.ListTags` through `viewGet` (`{sqid, app, partTags}`, `writtenWindow`, a `tagList` with `viewClone`; on the load's context, not `context.Background()`), whose pills decorate the request's copy of the channels. A tags load error degrades to no pills, as today (`server.go:3609-3622`).
  - part `releases-versions`, the Versions section alone, page-aware: it reads `versionsPageParam(r)` like the page and passes it through (`/apps/<app>/part/releases-versions?page=<n>`); the page's placeholder carries the same `page`. Its reads: that page of the version list (`{sqid, app, versionsPart(n)}`, `writtenWindow`, `versionPage` from `VersionsPage(ctx, s, acct, app, n)`), `release.GetRetention` (`{sqid, app, partRetention}`, `writtenWindow`), the tag pills on the request's copy of the views. It sets `VersionsPageNum` and `VersionsMore` from the cached `versionPage`, so the nav plan's pager (`rel="next"` while `More`, `rel="prev"` above page 1) renders inside the fragment unchanged. On the page, a miss of only these renders the rest of Releases and a placeholder for this section. *(Astra round 2, finding 1.)* A Versions load error is a rendered degrade inside the section ("Could not list this app's releases.", today's text) with a 200, never the generic CPF-28 fragment, so Live now survives a failed listing as the nav plan requires.
  - `attachHint`'s `instanceDomainFor` through `viewGet` (`{sqid, app, partInstancesManifest}`, `writtenWindow`).

- [ ] **Step 1: Write the failing tests:**
  - `TestReleasesWarmMakesNoRemoteCalls` (same shape as Task 9's).
  - `TestReleasesLiveNowRendersWhileVersionsLoad`: the core warmed through Activity (which reads no versions; the Overview would warm page 1) and the version list never viewed: the first Releases GET has `id="live-now"` with its Roll back and a `data-part` for `releases-versions`.
  - `TestReleasesPagesAreCachedApart`: with 23 versions (the nav test's setup), warm pages 1 and 2; each warm GET makes zero S3 requests; page 1 has 20 rows and `rel="next"`, page 2 has 3 rows and `rel="prev"`; a ship of one more version writes under the releases prefix both pages listed, so both are invalidated by read set and re-read inside the ship request, after which page 1 starts with the new version and page 2 starts with the version page 1 used to end on.
  - `TestPromoteShowsTheNewVersionOnTheNextView`: warm `/apps/kass/releases`; promote `v2` to `stable` through the browser form (with its confirmation step); 303; `ResetKeys()`; `getAssembled` the redirect target: zero S3 calls and `v2` on `stable`.
  - `TestPromoteDuringABackgroundRefreshShowsTheNewVersion`: warm; move `fx.clock` past `writtenWindow`; `HoldNext("get", …)` on the `stable` channel pointer key; a GET starts a refresh, which reads `v1` and blocks (wait for `held`); promote `v2` (the promote's own read of the pointer is not held, since `HoldNext` holds one read); `release()`; quiesce; the next GET shows `v2`, never `v1`.
  - `TestPromoteCoverage`: the promote case through `assertWriteCoverage` (Task 8).
  - `TestCLIPromoteShowsInTheBrowser`: the same promote through the CLI door; the next browser GET shows `v2` with zero S3 calls.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestReleasesWarm|TestReleasesLiveNowRenders|TestReleasesPagesAreCachedApart|TestPromoteShows|TestPromoteDuring|TestCLIPromoteShows' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.** These keep passing unchanged on the untracked fixture, and each also runs on `newPerfFixture` through `getAssembled` with every assertion kept (a helper `onBothFixtures(t, func(t *testing.T, fx *consoleFixture, get func(path string) string))`): `TestReleasesTab` (`server_test.go:514`), the nav plan's `TestReleasesPageOrder`, `TestReleasesPageHasOneRollBack`, `TestReleasesOlderVersionsAreReachable` (its 23-version page 1 and page 2 assertions, read assembled; it must pass unchanged in substance), `TestVersionsPageMatchesVersionsOnPageOne`, `TestDeploymentRoutesAndHistory`, `TestNoLinkPointsAtDeployments`, `TestOneChannelAppHidesChannelVocabulary`, `TestOneChannelAppKeepsCanariesAndRollback`, `TestChannelsTableAndPipelineCardAgreeOnBakeWindow`, `TestReleaseSummaryStripRenders`, `TestFirstPromoteChannelOptions`. `TestReleasesLiveNowSurvivesListingFailure` keeps its assertions on both: on the untracked fixture as written (`fx.srv.cfg.Releases = listFailStore{fx.rel}`); on `newPerfFixture` with `SetFail` matching listings of the releases prefix. Both must show 200, "Could not list this app", `id="live-now"` and the instances link. Update the claim probe for `GET …/releases` if its marker moved into a part.
- [ ] **Step 4: Run** Step 2's command, `go test ./internal/console/ -run 'TestReleases|TestDeployment|TestNoLinkPointsAtDeployments|TestOneChannelApp|TestChannelsTableAndPipelineCard|TestReleaseSummary|TestFirstPromote|TestPromoteFlow|TestRollbackFlow|TestCanaryFlow|TestRetireCanary|TestClaimRead' -count=1`, and the walk with `CI=1`.
- [ ] **Step 5: Delete** the `over:` record for `/releases`; walk (PASS); commit, message `console: Releases reads through the view cache; Versions loads as its own part`, ending with the Co-Authored-By line.

### Task 11: Running, the instance page and the app's self-report

Spec §2.4 C row `instances.Report`: HTTP to the app host, 30 s cache, blocks up to 1.5 s on a miss; deferred part on a miss, cached readings otherwise.

**Files:**
- Modify: `internal/console/instances.go` (the fetcher keeps its client, scheme, timeout, host choice and size caps; its own cache map goes: the view cache holds reports now)
- Modify: `internal/console/server.go` (`handleAppInstances` as the nav plan leaves it: no Placement; the region line stays), `internal/console/instancepage.go:242-298` (`handleAppInstance`)
- Modify: `internal/console/templates/app_instances.html`, `app_instance.html` (body wrap; the self-report section becomes its own part)
- Test: `internal/console/viewscreens_test.go` (extend)

**Interfaces:**
- Produces:
  - parts `instances`, `instance` (its `Gate` checks `?host=` against the app's own routes exactly as the page checks `{host}`, else 404), and `instances-report` (the self-report section alone).
  - `instances.Report` (its only caller is the Running tab) through `viewGet` with `{sqid, app, partAppReport}`, `liveWindow`. A miss of the report alone renders the rest of the tab and a placeholder for `instances-report` only (the part the spec names).
  - Reads through `viewGet`: `appResourceMetrics` (Task 9's key), `liveEdges` (`{"", "", partEdges}`, `liveWindow`), `platformBoxes` (Task 9's `partBoxes`, the whole `boxSnapshot`), the instance manifest (Task 10's key), the instance page's fleet boxes (`{sqid, "", "fleet-boxes:<fleet>"}`, `liveWindow`, a `boxSnapshot` each), `updatesPage`'s record and manifest (`{sqid, app, "updates:<host>"}`, `liveWindow`), the geoip inventory (`{"", "", "geoip-inventory"}`, `liveWindow`). The region line's reads go through the same entries. Registry and SQLite reads stay direct.

- [ ] **Step 1: Write the failing tests:**
  - `TestRunningWarmMakesNoRemoteCalls` and `TestInstancePageWarmMakesNoRemoteCalls`.
  - `TestRunningTabNeverWaitsOnTheAppHost`: `HostDelay` 1 s; a cold Running tab answers within 150 ms with the instances table and a `data-part` for `instances-report`; after quiesce the report shows; exactly one host call was made.
  - `TestAppReportNeverWakesAHibernatingHost`: with every route `Hibernate`, no host call is ever made (the rule at `instances.go:83-92`).
  - `TestInstancePartRefusesAForeignHost`: `/apps/kass/part/instance?host=otherapp.carlosapp.dev` (the fixture's other app's route) is the same 404 the page gives for that host, with no S3 call.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestRunningWarm|TestInstancePageWarm|TestRunningTabNeverWaits|TestAppReportNeverWakes|TestInstancePartRefuses|TestRunningTabTimesTheAppHost|TestDeferredAppReportCountsAsBackground' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.** This task's existing tests run unchanged on the untracked fixture. Plan 1's `TestRunningTabTimesTheAppHost` stays meaningful there: the report is fetched inline on the request, so the `box` span is in its `Server-Timing`. Add `TestDeferredAppReportCountsAsBackground`: on `newPerfFixture`, a cold Running tab's sample has no `box` call, `PerfBackground()["box"]` rose by one, and the `instances-report` part's assembled body has the report. Update the claim probes whose markers moved into a part.
- [ ] **Step 4: Run** Step 2's command, `go test ./internal/console/ -run 'TestInstancesTab|TestRunningTab|TestRunningLeftovers|TestInstancePage|TestBrowserRestart|TestBrowserUpdates|TestInstanceReport|TestClaimRead' -count=1`, and the walk with `CI=1`.
- [ ] **Step 5: Delete** the `over:` records for `/instances` and `/instances/{host}`; walk (PASS); commit, message `console: Running and the instance page read through the view cache; the app's self-report is a deferred part`, ending with the Co-Authored-By line.

### Task 12: Logs, Errors, Availability, Analytics

**Files:**
- Modify: `internal/console/server.go` (`handleAppLogs`, `handleAppLogsData`), `internal/console/errorsview.go:228-290` (`serveErrorView`), `internal/console/analyticsview.go:384-420` (`handleAppAnalytics`)
- Modify: `internal/console/templates/app_logs.html` (the existing script loads once at page load when the rows are pending), `app_errors.html`, `app_availability.html`, `app_analytics.html` (body wrap)
- Test: `internal/console/viewscreens_test.go` (extend)

**Interfaces:**
- Produces:
  - `func viewFilterKey(prefix string, filter any) string`: `prefix + "?" +` the hex SHA-256 of the canonical JSON encoding of the effective filter the loader runs with (`applog.Filter` after `browserLogsFilterFromQuery` and the page's default window; the errors, availability and analytics option structs after their own parsing). It keys on what the read will actually do, losslessly: no trimming, no truncation, no parameter the loader ignores. Two requests share an entry exactly when their loads would read the same thing. *(Astra round 2, finding 5.)* Time-relative filters ("the last hour") are made absolute by the parser; the key then carries the window's start rounded down to `liveWindow`, so a view within the same 30 s shares the entry and a later one does not.
  - `func (s *Server) logWindowView(ctx context.Context, p *page, mode viewMode, sqid, app string, f applog.Filter, key string) (logWindow, error)`: the first window of rows for a filter (`applog.ReadWindow`, `{sqid, app, viewFilterKey("logs", f)}`, `liveWindow`, a `logWindow` with `viewClone`), shared by the page and by `/logs/data`. `handleAppLogs` reads it in `viewCached` mode: a miss renders the table empty with `data-load-now` on the form, and the existing script (`app_logs.html:66-196`) calls its fetch of `/logs/data` once at load without starting to follow. `handleAppLogsData` without a `cursor` reads the same entry in `viewBlocking` mode, so it joins the load the page started instead of reading the window again; with a `cursor` (following) it reads as today, uncached. *(Astra finding 10.)*
  - the host picker (`ListRecordHosts`, `{sqid, app, partRecordHosts}`, `liveWindow`) as its own part `logs-hosts`: the `<select name="host">` element alone, from the template's existing markup with the current `?host=` selected. On a miss, the page renders the picker from the routes it already has (local) and a placeholder for the select. The loader replaces it with the full list; with JavaScript off, a reload shows it. The select keeps its `name`, so the filter form submits it as before, and it holds no script. *(Astra round 3, finding 4.)*
  - parts `errors`, `availability`, `analytics`; reads through `viewGet`: `telemetry.Resolve` (`{sqid, app, partTelemetry}`, `writtenWindow`; the error-level and analytics-setting doors re-read it, Task 8), `apperr.ReadWindow` and the platform-stream `applog.ReadWindow` (`viewFilterKey("errors", …)`, `viewFilterKey("availability", …)`, `liveWindow`), `analytics.ReadRange` (`viewFilterKey("analytics", …)`, `liveWindow`).

- [ ] **Step 1: Write the failing tests:**
  - `TestLogsWarmMakesNoRemoteCalls`.
  - `TestColdLogsFillsTheHostPicker`: with a record-only host (an instance record with no route), the cold page's picker lacks it; `getAssembled` of the page has it in the `select`, still `name="host"`; selecting it (`?host=<it>`) is preserved in the assembled select.
  - `TestColdLogsReadTheWindowOnce`: fresh fixture; GET `/apps/kass/logs` (cold: `data-load-now`, no rows); GET `/logs/data` with the page's own query and no cursor; across both, the log prefix's listings appear in `Keys()` exactly as many times as one `ReadWindow` makes them; `/logs/data` answers the rows.
  - `TestLogsFollowStillReadsLive`: a `/logs/data` with a cursor reads the store each time.
  - `TestErrorsAvailabilityAnalyticsWarmMakeNoCalls`.
  - `TestFilterKeysAreLossless`: `?since=1h&host=a` and `?host=a&since=1h&junk=x` share one entry (same effective filter); `text=failed` and `text=%20failed` do not; two 300-byte searches that differ only in their last byte do not.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestLogsWarm|TestColdLogsFillsTheHostPicker|TestColdLogsRead|TestLogsFollow|TestErrorsAvailabilityAnalytics|TestFilterKeysAreLossless|TestInstanceCreateRefreshes' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.** Existing tests run unchanged on the untracked fixture; run the nav plan's `TestLogsToolbar` on `newPerfFixture` too, through `getAssembled`. Remove `TestInstanceCreateRefreshesHostsAndEnvs`' skip (Task 8) once Environments is cached in Task 13, if it is not yet. Update claim probes whose markers moved.
- [ ] **Step 4: Run** Step 2's command, `go test ./internal/console/ -run 'TestAppLogs|TestLogsToolbar|TestAppErrors|TestAppAvailability|TestAppAnalytics|TestErrorLevel|TestAnalyticsSetting|TestTelemetryHints|TestClaimRead' -count=1`, and the walk with `CI=1`.
- [ ] **Step 5: Delete** the `over:` records for `/logs`, `/errors`, `/availability`, `/analytics`; walk (PASS); commit, message `console: Logs, Errors, Availability and Analytics read through the view cache; the first log window is read once`, ending with the Co-Authored-By line.

### Task 13: Settings sections

Spec §2.4 C rows `settingsGates` (cache), `aliasReadings`/`LoadBoxes` (cache, or a deferred part on Domains).

**Files:**
- Modify: `internal/console/appsettings.go` (the section builders from Task 4), `internal/console/apidomains.go:1361-1420` (`aliasReadings`, `warmRecords`), `internal/console/server.go` (`handleAppSettings`, `renderAppSettingsForm`), `internal/console/pipelinepage.go` (`handlePipelineSettingsPage`)
- Modify: `internal/console/templates/app_settings.html`, `pipeline.html` (body wrap per section; the box readings become their own part)
- Test: `internal/console/viewscreens_test.go` (extend)

**Interfaces:**
- Produces: parts `settings` (its `Gate` reads `?section=` and refuses one not in `appSettingsSections`, as the page refuses the path) and `domain-readings` (the box readings on Domains alone, deferred on a miss of `partBoxes` while the rest of Domains renders). Reads through `viewGet`, keyed `{sqid, app, …}` with `writtenWindow` unless marked live: `settingsGates`' records (`partGates`; the plan limits shown beside them, `EffectiveLimits`, are SQLite and joined per request), the claims listing (`partClaims`; `ClaimCache` stays underneath), `warmRecords` (`partCertWarm`, live), catch-all facts, not views (Astra round 4, finding 4): the release manifest each catch-all claim derives from (`{sqid, app, partCatchall}`, `writtenWindow`, loader `loadCatchallManifests`), and each proof TXT answer (`{"", "", "dns:" + name}`, `liveWindow`, loader `loadCatchallTXT` through `env.LookupTXT`: DNS is outside the object store, so its entry has no read set and is refreshed by its window alone, which is the same freshness the live check has today). The catch-all rows (`domaincatchall.go:279-320`) are built per request from those facts, the current `partBoxes` readings, the certificate records and `s.now()`, `appDeployEmpty` (`partDeployEmpty`), `envCards` (`partEnvs`: the config bundles and store records only; the route-derived host list each card shows is joined per request from `p.Detail.Routes`, rule (a)), `storeCard` and `storeEnvCards` (`partStore`), `mailCard` (`partMail`), `featuresCard` (`partFeatures`), `telemetry.Resolve` on `errors-analytics` (Task 12's key), `loadSwapPolicy` (`partSwap`); `aliasReadings` reads the shared `partBoxes` entry. Placement is local and stays direct. The pipeline section reads the core's pipeline (Task 9).

- [ ] **Step 1: Write the failing tests:**
  - `TestEverySettingsSectionWarmMakesNoCalls` (one sub-test per key of `appSettingsSections`, with the populated seeds).
  - `TestDomainsArrivesBeforeBoxReadings`: cold, latency on, 50 fresh box snapshots seeded: Domains answers within 150 ms with a `data-part` for `domain-readings`.
  - `TestDomainAttachShowsTheNewDomain`: warm Domains; attach `shop.example.com`; the redirect target shows it with zero S3 calls.
  - `TestPipelineSaveShowsTheNewPipeline`: warm the pipeline section; save a changed pipeline; the redirect target shows it with zero S3 calls.
  - `TestRenameFailureRerendersWithoutStaleData`: the existing rename-failure re-render (`renderAppSettingsForm`) still shows its message and the current values.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestEverySettingsSection|TestDomainsArrives|TestDomainAttachShows|TestPipelineSaveShows|TestRenameFailureRerenders' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.** Existing settings tests run unchanged on the untracked fixture; run the nav plan's `TestAppSettingsSectionRoutes` and `TestErrorsAndAnalyticsSection` on `newPerfFixture` too. Remove the skips of `TestShipRefreshesDeployEmpty` and `TestInstanceCreateRefreshesHostsAndEnvs` (Task 8). Update the `settings/{section}` claim probe if its marker moved.
- [ ] **Step 4: Run** Step 2's command, `go test ./internal/console/ -run 'TestAppSettings|TestBucketless|TestDomain|TestAppGate|TestAppRateLimit|TestStoreDestroy|TestPipeline|TestAppSwap|TestControlPlane|TestErrorsAndAnalyticsSection|TestClaimRead' -count=1`, and the walk with `CI=1`.
- [ ] **Step 5: Delete** the `over:` records for the settings sections and `/settings`; walk (PASS); commit, message `console: settings sections read through the view cache; box readings deferred on Domains`, ending with the Co-Authored-By line.

### Task 14: Account pages

**Files:**
- Modify: `internal/console/server.go` (`handleAccountHome`, `handleAccountSettings`, `handleNewAppForm`), `internal/console/accountfleet.go:82-210`, `internal/console/fleets.go:1061-1160`, `internal/console/ownership.go:188` (`handleTrash`), `internal/console/view.go:484` (`TrashedApps`), `internal/console/regionpicker.go:35`, `internal/console/storepage.go:43` (`accountStorePane`)
- Modify: the templates `apps.html` (account home), `account_settings.html`, `account_fleet.html`, `fleetdetail.html`, `trash.html`, `app_new.html` (body wrap; the nav plan's page heads stay in the chrome)
- Test: `internal/console/viewscreens_test.go` (extend)

**Interfaces:**
- Produces: parts in `accountParts`: `apps` (the account home's app list; each app's channels through Task 9's per-app `partCore` entries, so the home page and the app tabs share them), `settings` (its `Fill` keeps the owner-only panes behind the role check the page uses), `fleet`, `fleets` (its `Gate` reads `?fleet=` and runs `resolveOwnedFleet` as the page does), `trash` (the delete form for owners only, as the page), `new-app`. Reads through `viewGet`: `fleet.json` (`{"", "", partFleetJSON}`, `liveWindow`), each owned fleet's boxes (Task 11's key), the store entitlement (`{sqid, "", partEntitlement}`, `writtenWindow`), the account telemetry (`{sqid, "", partAccountTelemetry}`, `writtenWindow`), tombstones, one entry per trashed app (`{sqid, "", trashPart(app)}`, `writtenWindow`, loader `loadTombstone`; the list of trashed apps is SQLite, read per request, rule (b); a delete's tombstone write primes the new app's entry through Task 8's one primer, so the redirect's Trash view makes no read), the region picker's edges snapshot and boxes (the shared `partEdges` and `partBoxes`). Minting a first account (`server.go:2382`) is a write, unchanged.
- `app_new.html`'s region and timezone initializer (today an inline script in the body using `document.currentScript`, `templates/app_new.html:22`) moves into the frame. It runs once on `DOMContentLoaded` and again on `carlos:part` for the `new-app` part, and finds the hidden timezone input and the automatic-region label by id inside the root it is given. The fragment carries no script. *(Astra round 3, finding 5.)*

- [ ] **Step 1: Write the failing tests:**
  - `TestAccountPagesWarmMakeNoRemoteCalls` (one sub-test each for `/a/{sqid}/`, `/settings`, `/fleet`, `/fleets/fleet-a`, `/trash`, `/apps/new`).
  - `TestAccountHomeSharesAppCoreWithAppTabs`: `getAssembled` `/apps/kass` and quiesce; the account home then makes zero channel reads for `kass`.
  - `TestNewAppAppearsOnHomeAfterCreate`: create `shop`; the redirect target lists it.
  - `TestTombstonePrimerReadsThroughTheStore`: the primed entry's read set holds the tombstone key and the S3 fake saw its `GetObject` inside the delete request.
  - `TestDeletedAppShowsInTrash`: warm `/trash`; delete `kass` through its settings door (with its confirmation); `getAssembled` `/trash` lists `kass` with zero S3 calls.
  - `TestNewAppInitializerSurvivesAColdLoad`: on `newPerfFixture` with `CONSOLE_APP_REGIONS` on, a cold `/apps/new`: the frame holds the initializer (it listens for `carlos:part` and `DOMContentLoaded`, and does not use `document.currentScript`). The part's fragment has no `<script`. The assembled page holds every id the initializer looks up. When `chromium` is on `PATH` (skipped otherwise, as the nav plan's snapshots are), a headless load of the cold page served by the test server ends with the hidden timezone input non-empty.
  - `TestStoreDecisionShowsOnTheAccount`: the account's settings warm (its entitlement entry); the operator approves its storage application; the warm-before-write check (Task 8) passes and the account's next settings view shows the approval with zero S3 calls.
  - `TestAccountPartsKeepOwnerOnlyContent`: a plain member's assembled `/settings` and `/trash` have no owner-only form, exactly as the pages today.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestAccountPagesWarm|TestAccountHomeShares|TestNewAppAppears|TestTombstonePrimer|TestDeletedAppShowsInTrash|TestNewAppInitializerSurvives|TestStoreDecisionShowsOnTheAccount|TestAccountPartsKeepOwnerOnly' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.** Existing tests run unchanged on the untracked fixture; run the nav plan's `TestPageHeadsOnAccountPages` and `TestTrashDeleteSitsInItsRow` on `newPerfFixture` too. Update claim probes whose markers moved; repoint Task 7's account-part probe at `apps`.
- [ ] **Step 4: Run** Step 2's command, `go test ./internal/console/ -run 'TestEmptyStateWelcomesNewUser|TestCreateApp|TestAccountSettings|TestAccountFleet|TestFleetPage|TestTrash|TestRegionPicker|TestPageHeads|TestClaimRead' -count=1`, and the walk with `CI=1`.
- [ ] **Step 5: Delete** the account pages' `over:` records; walk (PASS); commit, message `console: account pages read through the view cache`, ending with the Co-Authored-By line.

### Task 15: Operator pages: shared loaders for Part 3

Part 3 (`2026-10-25-operator-pages.md`) owns the `/fleet*` templates and the shape of their handlers. This task changes neither; it provides the loaders Part 3's Task 13 consumes. Order: this task lands (with the rest of plan 2) before Part 3's Task 13, which repoints Part 3's seam functions `opFleetJSON`, `opHostRows` and `opStorePending` (Part 3 Task 8) at `fleetJSONView`, `hostRowsView` and `storePendingView`, adds a `mode viewMode` parameter to each, adds `/fleet/part/{part}` and deletes the operator `over:` records.

**Files:**
- Create: `internal/console/viewoperator.go`; Test: `internal/console/viewoperator_test.go`
- Modify, in one of two cases decided by what `main` holds when this task starts:
  - **Part 3's Task 8 is not on `main`:** the reads inside today's `handleFleet`, `handleFleetMetrics`, `handleEconomics`, `handleEconomicsAccounts` (`server.go:3104-3200`), `handleStoreApprovalsPage` (`storepage.go:131-210`) and `handleArchitecture` (`archpage.go:23-110`) swap to the loaders below in `viewBlocking` mode; no template or flow change. Part 3's Task 8 then defines its seams over these loaders' plain reads, and its Task 13 repoints them.
  - **Part 3's seams are on `main`:** leave `opFleetJSON`, `opHostRows`, `opStorePending` and Part 3's handlers alone (Part 3's Task 13 repoints them; doing it here would collide). Swap only the reads Part 3 has not wrapped in a seam (metrics, economics, store usage, architecture) if its Task 12 handlers still read directly, again in `viewBlocking` mode.

**Interfaces:**
- Produces, the exact signatures Part 3's plan names (`(ctx context.Context, p *page, mode viewMode) (T, error)`), with `T` the type Part 3's seam returns so its Task 13 is a one-line swap:
  - `func (s *Server) fleetJSONView(ctx context.Context, p *page, mode viewMode) (*status.Fleet, error)` (`{"", "", partFleetJSON}`, `liveWindow`; loader `loadFleetJSON`; the read `opFleetJSON` makes, `FleetView`)
  - `func (s *Server) hostRowsView(ctx context.Context, p *page, mode viewMode) ([]HostRow, error)` (rows built per request from the shared `partBoxes` `boxSnapshot`, as `HostRows` builds them; what `opHostRows` returns)
  - `func (s *Server) storePendingView(ctx context.Context, p *page, mode viewMode) (storePendingList, error)` (`partStorePending`; loader `loadStorePending` (object-store reads only; the per-account SQLite lookup is joined per request); `storePendingList` is the slice `pendingStoreApplications` returns, with `viewClone`; `opStorePending` takes its length and keeps its own store-operator and no-bucket checks)
  - `func (s *Server) metricsView(ctx context.Context, p *page, mode viewMode) (metricsResult, error)`: Task 9's `partMetrics` entry, loader `loadMetricsFacts`, `metricsWindow`, unchanged; `metricsResult` (what `LoadMetrics` returns today) is built per request from `metricsFacts` and `s.now()`.
  - `func (s *Server) economicsView(ctx context.Context, p *page, mode viewMode, period string) (*EconomicsView, error)`: the period's dates are computed per request from `s.now()`. The remote facts are cached: one entry per day of usage (`{"", "", economicsPart(day)}`, loader `loadEconomicsDay`: the day's metrics, edge and storage objects that `sweepUsage` and `foldStorageAndCensus` read, `economicspass.go:318`, `:486`; `liveWindow` for today, `writtenWindow` for earlier days), the active scenario and scenario names (`economics-scenarios`, `writtenWindow`), the recent bills (`economics-bills`, `writtenWindow`) and the fleet meter objects (`economics-fleet-meters`, `liveWindow`). Then `buildEconomicsView` (`economicsview.go:401`) runs per request over those facts. The account names and tiers (`Accounts`, `AccountTiers`, SQLite), the registry attribution (`loadRoutesForEconomics`, `:729`, and `ListFleets`/`ListFleetBoxes`) and the period arithmetic are read and computed per request, never cached. *(Astra round 4, finding 2.)*
  - Both screens use their loaders, never `LoadMetrics`' or `LoadEconomics`' inner caches, whose hits record no reads. The inner caches stay for the callers that use them today (the CLI's economics door, `OwnerAppMetrics` outside views).
  - `func (s *Server) storeUsageView(ctx context.Context, p *page, mode viewMode) (storeUsage, error)` (`partStoreUsage`; loader `loadStoreUsage`; what `storeBucketCount` returns)
  - `func (s *Server) architectureView(ctx context.Context, p *page, mode viewMode) (architectureData, error)`: cached facts are the inventory object and the active scenario (`partArchitecture`, `writtenWindow`, loader `loadArchitectureFacts`), `fleet.json` (`partFleetJSON`) and the boxes (`partBoxes`); the registry route list and the rate card's arithmetic are joined per request.
- A loader assumes its caller already ran the page's full gate: `operatorOnly` for all of them, and `storePageOperator` (`storepage.go:119`, `operatorOnly` plus `storeOperator`'s check of `Config.StoreOperators`, `apistore.go:645`) for the two store loaders. Each loader's doc comment names the gate. Part 3, if it adds deferred parts for these pages, gives each part its page's gate (Task 7's `viewPart.Gate` rule); this task adds no operator part route.
- Writes from operator doors (store decision, economics saves, architecture refresh) invalidate these entries by read set (Task 8); this task's tests check the redirect targets.
- In `viewBlocking` mode a stale entry is served at once with a background refresh, and only a miss waits, so an operator page is warm-fast now and pays one read on its first view per window, as today. The placeholder for that first view is Part 3's, with its templates.

- [ ] **Step 1: Write the failing tests:**
  - `TestOperatorPagesWarmMakeNoRemoteCalls` (one sub-test per page, Paul as operator and store operator).
  - `TestStoreQueueRefusedOperatorStartsNoLoad`: an operator not in `Config.StoreOperators` GETs `/fleet/store`: the same 404 as today, and `perfLatency.Calls()` is unchanged, no `store-pending` load started.
  - `TestStoreDecisionShowsOnRedirect`: warm `/fleet/store` and the applicant account's settings; approve; both redirect targets show the decision with zero S3 calls.
  - `TestEconomicsSaveShowsOnRedirect`: warm `/fleet/economics` (and, with it, `LoadEconomics`' inner cache through the CLI economics door); save a changed active scenario; follow the redirect: the page shows the new scenario. Again with the view's sweep held in flight (`HoldNext("list", …)` on one of its listings) when the save lands: after release, the page still shows the new scenario.
  - Remove `TestScenarioActivationRefreshesArchitecture`'s skip (Task 8).
  - `TestTierSaveShowsOnRedirect`: warm `/fleet/economics/accounts` (and `/fleet/economics`); save a new tier for an account through `/fleet/economics/tier`; follow the redirect: the account's tier and its revenue line are the new ones. The tier is SQLite, joined per request, so no invalidation is involved, and the test pins that.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestOperatorPagesWarm|TestStoreQueueRefused|TestStoreDecisionShows|TestEconomicsSaveShows|TestScenarioActivationRefreshesArchitecture|TestTierSaveShowsOnRedirect|TestViewLoadersAreRestricted' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** Step 2's command, `go test ./internal/console/ -run 'TestFleet|TestStoreApprovals|TestEconomics|TestArchitecture|TestArchPage|TestClaimRead' -count=1`, and the walk with `CI=1`.
- [ ] **Step 5: Keep every operator screen's `over:` record**, in both cases. In `viewBlocking` mode each of them still waits for its remote reads on the walk's cold request (plan 1 Task 10), and only Part 3's Task 13, which adds their placeholders, makes the cold request fast. Each record's reason becomes "blocks on a cold view until operator-pages Task 13"; that task deletes them. Walk (PASS: warm views have zero remote calls and are fast; the recorded screens are exempt from the cold check). Commit, message `console: cache-backed loaders for the operator pages, for Part 3`, ending with the Co-Authored-By line. *(Astra round 3, finding 2.)*

### Task 16: The console DB: measure, then decide on a read pool

Spec §2.4 C last row: `SetMaxOpenConns(1)` (`store.go:99`, `store_gate.go:1828`) makes request queries queue behind background passes; WAL plus a separate read pool is the likely fix; the builder decides whether it is needed once the rest has landed.

**Files:**
- Test: `internal/console/storereadpool_test.go` (create)
- Modify only if Step 2 says so: `internal/console/store.go:42-130` (`Store.readDB`, `Open`, `Close`), the gate reads in `server.go` that plan 1 Task 5 lists

**Interfaces:**
- Produces (only if built): `Store.readDB *sql.DB` (nil under `OpenGated`) and `func (s *Store) reader() sqlHandle` (the read pool when set, else `s.db`). Opened in `Open` on the same path, read-only and `query_only`, `busy_timeout=5000`, `SetMaxOpenConns(4)`. Used only by `SessionAddress`, `AccountsFor`, `HasAppIn`, `IsOperator`, `LastAccount`, `Role`, `AccountByID`, `AppLife`, `Events`. Writes and every transaction stay on the single writer, which `NewServicePrincipal`'s count-then-insert relies on (`authstore.go:294-302`).

- [ ] **Step 1: Measure.** Write `TestGateReadsUnderAConcurrentWriter`: a goroutine holds a write transaction on the console store for 200 ms while Paul GETs `/apps/kass` warm; log the page's `db` span from `Server-Timing`. Run it locally. Read flagship's `db` spans and the Console speed table from plan 1 Task 12, and dev's after Tasks 2 to 15 have rolled there.
- [ ] **Step 2: Decide.** If the `db` span on app pages stays under 20 ms at p95 on dev and flagship, and the queueing in Step 1 traces only to a writer no background pass holds that long in practice, record "read pool not needed" with the numbers in the branch description, keep the test as a pin of today's behaviour (asserting nothing about time), and go to Step 6. Otherwise build it (Steps 3 to 5).
- [ ] **Step 3: Write the failing tests:** `TestReadPoolServesGateReadsDuringAWrite` (with a 200 ms write transaction held, `SessionAddress` and `AccountsFor` return within 50 ms and see every committed row), `TestReadPoolRefusesWrites` (an `Exec` of an `INSERT` through `reader()` fails), `TestGatedStoreHasNoReadPool` (`OpenGated` leaves `readDB` nil).
- [ ] **Step 4: Implement**, then run Step 3's tests and the store's own census and claim SQL tests: `go test ./internal/console/ -run 'TestReadPool|TestGatedStore|Census|ClaimSQL|TestStore' -count=1`. Expected: PASS.
- [ ] **Step 5: For the gated store**, open an amadan discussion (`amadan discuss new carlos/platform -title "Console read pool under CARLOS_HOST_CLAIM" -body -`) describing why a second armed pool needs its own design (the claim gate arms each connection, `store_gate.go:1791-1850`), instead of building it here.
- [ ] **Step 6: Commit**, message `console: measure gate reads under a concurrent writer; <read pool for the ungated store | read pool not needed, with numbers>`, ending with the Co-Authored-By line.

### Task 17: No `over:` records left; total S3 down; census; review; roll and check

**Files:**
- Modify: `internal/console/testdata/perf-budgets.txt`, `internal/console/testdata/perf-session-s3.txt`
- Create (by the tool): the census overlay and `docs/superpowers/notes/census-proposal-console-perf-2.md`

- [ ] **Step 1: The file holds no `over:` records** apart from the operator screens recorded "blocks on a cold view until operator-pages Task 13" (Task 15), which that task deletes, so the file is empty of `over:` lines by the end of the round. `grep ' over:' internal/console/testdata/perf-budgets.txt` prints nothing else. Any record left is a `skip:`, `deferred:` or `calls <n>:` line with a reason; a `calls` record names the call and why no cache can hold it.
- [ ] **Step 2: The walk passes with `CI=1`** in under 10 s, its cold pass included (every screen's first response, from a console reset by `resetForColdView`, within 150 ms), and the nav plan's `TestReleasesOlderVersionsAreReachable` passes: `CI=1 go test ./internal/console/ -run TestConsoleScreensMeetTheBudget -count=1 -v`. Update the row in `.amadan/test-weights.tsv`.
- [ ] **Step 3: Total S3 use went down.** Run `TestPerfSessionS3Requests`; it prints the session's total, which counts cold views, deferred loads, the promote's own re-read and repeat views. It must be below plan 1's recorded ceiling; write the new total into `perf-session-s3.txt` with the reason `after plan 2, <date>` so a later change cannot raise it unnoticed. If it is not below, the cache is costing more than it saves: stop and find the read before going on.
- [ ] **Step 4: Census card**, as plan 1 Task 11 Step 1 (`NAME=console-perf-2`), CLAIMS naming each changed unit: cached reads of the same keys, no read added; `internal/provision` gains `ListRecordHosts`, a listing the unit already made. Approval by a reviewer of the other model family, recorded on #280.
- [ ] **Step 5: Local gate** (`gofmt -l .`, `go vet ./...`, `go build ./...`, both cross-compiles, `go test ./internal/console/ -run 'TestView|TestPart|TestWrote|TestEveryWriteRoute|TestConcurrentViews|TestLoadInFlight' -race -count=1`, `nice -n 19 go test ./internal/console/ -run '^TestClaimConsoleMutationInvariant$' -count=1`), push, describe, wait for CI, squash, re-run CI, merge with `-expect`.
- [ ] **Step 6: Roll and check** (after merge; ask Paul before the flagship console): dev boxes, dev console, check, flagship boxes, flagship console. On flagship (spec §2.6): the four pages from spec "Why" show `Server-Timing: app` under 150 ms on a second view; a browser's time to first byte drops by about as much as `app` does; the first view of an app after the console restart arrives within 150 ms with placeholders; after a day, the Console speed table shows every screen's p95 under 150 ms, and its per-route S3 column and background count are below plan 1 Task 12's readings. Check the S3 request line in Cost Explorer a week later against the week before. Post the numbers to the branch's amadan discussion.

---

## Self-review

- **Spec coverage.** §2.4 C, row by row: account manifest (Task 2, now off the response path), `SetLastAccount` (Task 2), `AccountsFor` and `registry.List` once (Task 2), `assembleChannels` (Task 9), `dnsTargets` fold (Task 3), Overview `Versions` bounded and cached (Tasks 3, 9), pipeline once (Task 3), `instances.Report` (Task 11), `populateAppSettings` (Task 4), `appDeployEmpty` (Task 4), `settingsGates` (Task 13), `aliasReadings` (Task 13), `envCards` + `storeEnvCards` (Task 4), console DB (Task 16). Concurrency as a fallback: part endpoints start every missing load before waiting (Task 7). §2.4 A: serve cached, background refresh single flight (Task 6), miss renders a placeholder (Tasks 7, 9 to 14), read your own writes declared at the mutation, generations covering in-flight loads, re-read in the request, invalidated on failure (Tasks 6, 8; end to end in Tasks 10, 13, 14, 15), refresh only on view (Global Constraints, Task 6), windows (Task 6), "as of" (Tasks 6, 7). §2.4 B: fetch parts following the Logs pattern, HTML fragments from the same templates, no framework, usable without JavaScript, gated like their page (Task 7; Logs through its own data endpoint in Task 12). §2.5 step 3 order: C (Tasks 2 to 5), then A and B (Tasks 6 to 15). §2.6: Task 17. Every task that makes a screen fast deletes its `over:` records; Task 17 ends with none and with a lower whole-session S3 total.
- **Review round 1 (Astra, at `e9f42e19`), findings that applied here:** 1 parts run their page's own gate, no operator part routes, refused store operator tested (Tasks 7, 15); 2 effects declared per door with cross-scope rules (Task 8; Tasks 14, 15 tests); 3 generations cover first loads and refreshes in flight (Task 6); 4 marking at the mutation after admission and success, refusals tested (Task 8); 5 immutable values with `viewClone` and a concurrent `-race` render test (Tasks 6, 9); 6 the production flag cached, the route-dependent view derived per request (Task 9); 7 claim route, fixture and probe entries (Task 7); 8 `HoldNext` keeps the read's result and holds one read only (Tasks 2, 10); 10 page and `/logs/data` share the first window (Task 12); 11 the manifest check off the response path, tested with a held read (Task 2); 12 written against the nav plan's code, test conversion owned here, Live now survives a failed listing (Branch notes, Tasks 9, 10); 13 `boxSnapshot` keeps completeness (Task 5); 14 whole-session S3 ceiling (Task 17, with plan 1 Task 10).
- **Astra round 4 (`CODEX-FINDINGS-CONSOLE-PLANS-R4.md`):** rule (a) made structural, `viewLoadEnv` and `TestViewLoadersAreRestricted` (Task 6); 1 published and in-flight read sets, published replaced only on success (Task 6); 2 economics caches per-day usage, scenario, bill and fleet-meter facts, with tiers, accounts, registry and period derived per request, plus a tier-save witness (Task 15); 3 one metrics entry, loader, type and window (Task 9, consumed by Task 15); 4 catch-all caches manifest and TXT facts, rows per request (Task 13); 5 a tombstone primer (Tasks 8, 14); 6 the coverage oracle walks `perfWalkTargets` (Task 8).
- **Astra round 3 (`CODEX-FINDINGS-CONSOLE-PLANS-R3.md`):** the class behind R1-2, R2-4 and R3-3 is fixed by invalidating by read set (Task 8), checked by the coverage oracle in `TestClaimConsoleMutationInvariant` and the warm-before-write cases (deploy-empty on ship, record hosts and environments on instance create, Architecture on scenario activation); the scripts class (R2-3, R3-5) by the no-script-in-fragments rule, the `carlos:part` event and `app_new.html`'s initializer (Tasks 7, 14); 2 operator records kept until operator-pages Task 13 in both orders (Task 15); 4 the host picker is its own part (Task 12); 6 untracked fixtures read inline, so plan 1's instrumentation tests keep their meaning, and background attribution is asserted (Tasks 8, 9, 11); 9 `bgWork` and `waitBackground` cover every request-triggered worker (Task 6); R2-6 `Assemble` takes `now` (Task 9).
- **Astra round 2 (`CODEX-FINDINGS-CONSOLE-PLANS-R2.md`):** 1 the pager kept, one cache entry and fragment per page (Tasks 8, 10); 4 economics saves empty and generation-guard `LoadEconomics`' inner cache before re-reading (Tasks 8, 15); 5 filter keys are a hash of the whole effective filter (Task 12); 6 only clock-independent facts are cached and bake state is derived per request from `s.now()` (Tasks 6, 9); 7 the cold pass reset is `resetForColdView` (Task 6; plan 1 Task 10 runs it); 8 is plan 1's; 12a the cold Versions test warms the core through Activity (Task 10); R1 #14 counts come from the S3 fake at the transport (plan 1 Task 9), so `Keys`, `SetFail` and `HoldNext` act on real requests and `HoldNext` can hold a listing (Task 2).
- **Round 2 (session lead):** the success-path gap is closed by the witness in `TestClaimConsoleMutationInvariant` (Task 8); Task 15's loaders carry the signatures and seams `2026-10-25-operator-pages.md` names (its Task 8 seams, its Task 13 after this plan).
- **Names used from plan 1:** listed under "Depends on". This plan adds `Keys`, `ResetKeys`, `SetFail`, `HoldNext`, `OnPut` to `perfLatency`, and `Assemble` gains the `core` parameter (Task 9).
