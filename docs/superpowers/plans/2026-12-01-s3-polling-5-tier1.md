# S3 polling part 5 (Tier 1) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Cut the flagship's Tier 1 S3 requests (~1.2M LIST/day) by ~250-300k LIST/day without any cached listing deciding a change, and make the hourly `s3 requests:` line report LIST and PUT by class.

**Architecture:** Each heavy reader keeps reading the same facts, but less often: the console's expiry pass probes one page for evidence and reads each row's marker; `SyncExec` and `domains.Reconcile` cache listings by change-index generation and certify only "nothing to do"; the console's trash sweep reads its record view; log prune and db-reads skip listings that cannot find anything. The meter gains list/put classes, a data-bucket class and a Litestream label.

**Tech Stack:** Go, aws-sdk-go-v2 S3 (smithy middleware), the change index (`release.ChangeWatch`, `release.ReadGate`), the record view (`provision.RecordView`).

**Plan rev:** 3 (answers Astra plan rounds 1-2, `CODEX-FINDINGS-S3-POLLING-5-PLAN-R1.md` / `-R2.md`, marked **(plan codex N)** / **(plan codex R2-N)**).

**Spec:** `docs/superpowers/specs/2026-11-28-s3-polling-5-tier1-design.md` rev 4 (Astra review closed at round 2). Paul confirmed §8's defaults on 2026-12-01: the domains index backstop stays 30 minutes; `sweepDemoStrays` is unchanged.

## Global Constraints

- A cached listing certifies only "nothing to do" (spec A1). Any registry write, bucket write, config file write or unit restart is decided from live reads.
- §3.2 and §3.3 run only when `CARLOS_CHANGE_INDEX=read` (agent: `changeIndexArmed`, `armedChangeWatch`); disarmed, each reads exactly as today. §3.1, §3.4 (needs the console's view), §3.5 and §3.7 are unconditional.
- Backstop: `release.ChangeIndexBackstop` (30 minutes) wherever the spec says backstop.
- No new bucket objects, no new switches, no new env vars.
- Every new request path is pinned by a witness on the counting store (`internal/release/requestwitness`), cold and warm idle.
- Verification is targeted: `go test ./internal/<pkg>/... -run <Name>` on changed packages; full `make test` only once, in Task 10. Never set `GOCACHE`/`GOTMPDIR` under /tmp.
- Implementers never run `git worktree prune` and never create or remove worktrees; the controller owns the worktree.
- Commits: subject < 80 chars, body, `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.

## Review Focus

1. A pass whose cached listing is stale by a lost bump must produce exactly today's registry and files after it goes live (domains plan mode; SyncExec confirm): pinned by the "same registry as the flat pass" and "delete, failed write, recreate" tests (Tasks 5, 6, 4).
2. The empty-bucket tripwire with only trash markers, or an empty bucket, must still read "no evidence" (Task 2).
3. A store without the new capability (`ListTop`, `ListPage`), such as `DirStore` or a fleet door, must read as today, never as "nothing there" (Tasks 2, 6).
4. A process that never saw the index (start, disarmed, watch unusable) must walk, not trust an empty index (Tasks 4, 6).
5. A data-bucket or Litestream request must never be counted as `apps` (Task 1).

---

### Task 1: The meter reports Tier 1 (spec §3.7)

**Files:**
- Modify: `internal/s3meter/meter.go`
- Modify: `internal/lease/endpoint.go:149` (Litestream client options)
- Modify: the process starts that know the deployment bucket: `cmd/console/main.go` and the agent's `internal/host/logloops.go:25` (where `s3meter.LogEvery` is started) **(plan codex R2-3)**
- Modify: `internal/release/requestcount.go` (flat vs delimited listings), `internal/release/requestwitness/requestwitness.go` (`Classes`), the `DirStore` `List`/`ListDirs` count calls
- Test: `internal/s3meter/meter_test.go` (new tests, and the exact-string assertions at :242, :285, :307 become prefix assertions on today's text) **(plan codex 4)**, the existing `TestEveryS3ClientIsMetered`, `internal/release/requestcount_test.go`

**Interfaces:**
- Produces:
  - `ClassOf(key)` is **unchanged** (today's six classes), so every existing witness pin keeps its meaning **(plan codex 6)**.
  - `func FineClassOf(key, delimiter string) Class`: the finer classes below, for keys and list prefixes; used by the meter's `lists`/`puts` groups and by the counter for `apps-flat` only.
  - `const ClassAppsFlat, ClassAppsRecords, ClassAppsConfig, ClassAppsLogs, ClassDBReads, ClassData Class` = `"apps-flat"`, `"apps-records"`, `"apps-config"`, `"apps-logs"`, `"dbreads"`, `"data"`.
  - `func SetDeploymentBucket(name string)`: process-wide; empty means "unknown, never classify as data".
  - `func Label(name string) func(*awss3.Options)`: its own middleware (ID `carlosS3MeterLabel`), independent of `addMeter`'s dedup on `countID`.
  - `Snapshot` gains `ByLabel map[string]map[string]uint64` (label -> op -> n).
  - `release.RequestCounter` counts a flat listing of exactly `apps/` (DirStore `List("apps/")`) under class `apps-flat`; a delimited listing (`ListDirs`) and every other prefix keep `ClassOf`. `requestwitness.Classes` gains `ClassAppsFlat`; existing pins that counted a flat `apps/` walk under `apps` move to `apps-flat` in the same commit.
  - `Line()` keeps today's prefix byte-for-byte, then appends ` lists (<class> n, ...) puts (<class> n, ...)` over the full class order, then ` litestream (GET n LIST n PUT n DELETE n)` for each label seen, in sorted label order.

- [ ] **Step 1: Write the failing tests** in `meter_test.go`:
  - `TestClassOfListInput`: `ListObjectsV2Input{Prefix:"apps/"}` (no delimiter) is `apps-flat`; with `Delimiter:"/"` it is `apps`; `apps/a/b/instances/` and `apps/a/b/sidecars/x` are `apps-records`; `apps/a/b/instances-config/` is `apps-config`; `apps/a/b/logs/annie/2026112812/` and `apps/a/b/errors/` are `apps-logs`; `db-reads/queue/eu/2026120101/` is `dbreads`; `apps/a/b/channels/` is `apps`.
  - `TestDataBucketClass`: after `SetDeploymentBucket("dep")`, a `GetObjectInput{Bucket:"carlos-data-ie", Key:"instances/h/x"}` is `data`; with Bucket `"dep"` and key `apps/...` it is `apps`; before any `SetDeploymentBucket`, nothing is `data`.
  - `TestLabelCounts`: a client with `Option()` and `Label("litestream")` making two ListObjectsV2 attempts shows `ByLabel["litestream"]["ListObjectsV2"] == 2` and the unlabelled totals still include them; applying `Label` twice counts once.
  - `TestLineListsAndPuts`: the line starts with today's exact prefix and contains `lists (slots 0, apps 1, apps-flat 2,` for a seeded snapshot and `litestream (GET 0 LIST 2 PUT 0 DELETE 0)`.
- [ ] **Step 2: Run** `go test ./internal/s3meter/ -run 'ClassOfList|DataBucket|LabelCounts|LineListsAndPuts'`. Expected: FAIL (undefined).
- [ ] **Step 3: Implement.** `classOfInput` reads `Bucket`, `Prefix`/`Key` and `Delimiter`; data wins when the bucket is set and differs from the deployment bucket; the finer `apps-*` classes apply to keys and to list prefixes alike (`apps-flat` only for a list of exactly `apps/` with an empty delimiter). The GET+HEAD group keeps today's six classes, mapping the new ones back (`apps-*` → `apps`, `dbreads`/`data` → `other`) so today's prefix is unchanged; `lists` and `puts` use the full class list.
- [ ] **Step 4: Wire.** `lease/endpoint.go:149`: `c.ClientOptions = []func(*awss3.Options){s3meter.Option(), s3meter.Label("litestream")}`. Call `s3meter.SetDeploymentBucket(<deployment bucket>)` once where each process starts `s3meter.LogEvery`. Extend `TestEveryS3ClientIsMetered` to assert the Litestream client options carry the label.
- [ ] **Step 5: Run** `go test ./internal/s3meter/ ./internal/lease/ ./internal/release/ -run 'Meter|Class|Label|Line|Metered|RequestCount'` and `go test ./internal/console/ ./internal/host/ -run RequestWitness`. Expected: PASS.
- [ ] **Step 6: Commit** `s3meter: LIST and PUT by class, data buckets, Litestream label`.

### Task 2: Expiry pass probes for evidence and reads each row's marker (spec §3.1)

**Files:**
- Create: `internal/release/evidence.go`, `internal/release/evidence_test.go`
- Modify: `internal/console/settle.go` (`isTrashMarkerKey`, `bucketEvidence`, `listEvidence`, `doorEvidence`), `internal/console/expirypass.go` (`expiryPass`, `settleSweep`)
- Test: `internal/console/request_witness_test.go`, `internal/console/expirypass_test.go` (or the existing expiry tests), `internal/console/jobs_test.go` (the guard inventory at :49 names `evidence` instead of `listEvidence`, and `settleSweep`'s new failure log) and `internal/console/settle_test.go:85` (calls `release.IsTrashMarkerKey`) **(plan codex R2-1)**

**Interfaces:**
- Produces:
  - `func IsTrashMarkerKey(key string) bool` (moved from console, same rule).
  - `func ListEvidence(ctx context.Context, s Store, prefix string) (listed, evidence bool)`: with a `PageLister`, pages of 1,000 until the first non-marker key; without one, `s.List(prefix)` and the same rule. A listing error: `false, false`.
  - `func AppTombstoneExists(ctx context.Context, s Store, acct, app string) (bool, error)`: one `s.Get` of `AppTombstoneKey`; not-found → `false, nil`; body not parsed.
  - console: `func (s *Server) evidence(ctx context.Context) (listed, evidence bool)` replaces `listEvidence`; `settleSweep(ctx, rows []AppRow, now time.Time, ev evidenceFunc)` (no keys).

- [ ] **Step 1: Failing tests.** `TestListEvidenceStopsAtFirstNonMarker` (counting store, 2,500 keys whose first is a non-marker: exactly 1 page request, evidence true); `TestListEvidenceOnlyMarkers` (1,200 markers: every page read, evidence false); `TestListEvidenceEmptyAndError` (empty: listed true, evidence false; failing store: false, false); `TestListEvidenceWithoutPageLister` (a `Store` lacking `ListPage` uses `List`); `TestAppTombstoneExistsMalformed` (a marker with body `{` exists: true). Console: `TestSettleSweepReadsOnlyNonRestoringRows` (3 rows, one restoring, all agreeing: the sweep's own pre-lock reads are 2 marker GETs, counted before any settle runs; the restoring row is then settled, and `settleApp`'s own under-lock reads are not part of this pin) **(plan codex R2-2)**; `TestSettleSweepMarkerReadErrorSkipsRow`; witness `TestRequestWitnessExpiryPass` (warm, every row agreeing with its marker so nothing settles: `LIST 1`, `GET` = non-restoring temporary rows, no flat walk).
- [ ] **Step 2: Run** `go test ./internal/release/ -run 'ListEvidence|TombstoneExists'` and `go test ./internal/console/ -run 'SettleSweep|RequestWitnessExpiryPass|TestPassFailureLogsAlsoFailTheJob'`. Expected: FAIL.
- [ ] **Step 3: Implement** in the files above. `settleSweep` reads `AppTombstoneExists` per non-restoring row before its lock; an error logs, `jobFailed`s and skips that row. `doorEvidence` returns `s.evidence(ctx)`'s evidence. `expiryPass` calls `s.evidence` once and runs `settleSweep` only when listed, as today.
- [ ] **Step 4: Run** the step 2 commands plus `go test ./internal/console/ -run 'Expiry|Settle|Trash|Evidence'`. Expected: PASS.
- [ ] **Step 5: Commit** `console: expiry pass probes one page and reads each row's marker`.

### Task 3: Trash sweep from the console's record view (spec §3.4)

**Files:**
- Modify: `internal/release/temporary.go` (factor the per-marker filter), `internal/console/lifetimes_purge.go` (`trashSweep`)
- Test: `internal/console/request_witness_test.go`, `internal/console/lifetimes_purge_test.go`

**Interfaces:**
- Produces:
  - `func ExpiredTrashAppsByDirs(ctx context.Context, s Store, now time.Time) ([]TrashedApp, error)`: enumerates `ListDirs("apps/")` then `ListDirs("apps/<a>/")`, reads each app's marker with `ReadAppTombstone`, same validation, logging and `TrashCooloff` filter as `ExpiredTrashApps` (shared helper `expiredFromMarker(acct, app string, tomb *AppTombstone, err error, now time.Time) (TrashedApp, bool)`).
  - console `trashSweep`: `st, ok := s.recordWalkStore(ctx, s.cfg.Releases)`; `ok` → `release.ExpiredTrashAppsByDirs(ctx, st, now)`; else `release.ExpiredTrashApps(ctx, s.cfg.Releases, now)` as today. `sweepTrashedApp` unchanged (live re-read under the lock).

- [ ] **Step 1: Failing tests.** `TestTrashSweepFromViewNoRequests` (complete armed view, 3 apps, one marker older than 30 days: `ExpiredTrashAppsByDirs` over the returned snapshot store nominates it with 0 LIST and 0 GET on live; the view's own refresh and `sweepTrashedApp`'s live marker read are counted separately and keep today's counts) **(plan codex R2-2)**; `TestTrashSweepViewMarkerAndLogsOnly` (an app holding only `deleted.json` and `logs/...` is nominated); `TestTrashSweepViewIncompleteFallsBack` (incomplete snapshot: today's flat listing); `TestTrashSweepStaleViewRefusedLive` (snapshot holds a marker that was deleted live: nominated, `sweepTrashedApp` purges nothing). Add the comment at `ExpiredTrashAppsByDirs` explaining why this enumerator may use the snapshot (every app with a marker is in it; console/recordview.go:31-33 warning).
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TrashSweep'`. Expected: FAIL.
- [ ] **Step 3: Implement** as in Interfaces.
- [ ] **Step 4: Run** `go test ./internal/console/ ./internal/release/ -run 'TrashSweep|ExpiredTrash|Purge'`. Expected: PASS.
- [ ] **Step 5: Commit** `console: trash sweep nominates from the record view`.

### Task 4: `SyncExec` caches the overlay listing, confirms before writing (spec §3.2)

**Files:**
- Create: `internal/appconfig/overlayindex.go`, `internal/appconfig/overlayindex_test.go`
- Modify: `internal/appconfig/instances.go` (`instanceOverlayLoader`), `internal/appconfig/syncexec.go` (`syncOptions`, the route loop at :496, the file write path in `renderExecConfig`/`syncExecHostClaimed`), `internal/host/configbeforewake.go:231` (the shared option assembly both `SyncExec` variants receive, so fast, hourly and wake passes all get the index when armed) and the agent var holding the index **(plan codex R2-3)**
- Test: `internal/host/request_witness_test.go` or `internal/appconfig/overlayindex_test.go`

**Interfaces:**
- Produces:
  - `type OverlayIndex struct` (unexported fields: `gate *release.ReadGate`, `mu sync.Mutex`, `hosts map[[2]string]map[string]bool`).
  - `func NewOverlayIndex(w *release.ChangeWatch, maxAge time.Duration) *OverlayIndex`; nil watch → every call lists.
  - `func WithOverlayIndex(ix *OverlayIndex) SyncOption`.
  - `instanceOverlayLoader(ctx, s)` keeps its signature and behaviour; `Sync` (sync.go:242), `reach.go:162` and `reach_test.go` are untouched **(plan codex 2)**. It becomes a wrapper over `indexedOverlayLoader(ctx, s, nil)`.
  - `indexedOverlayLoader(ctx, s, ix *OverlayIndex)` returns `func(acct, app, host string) (m *Manifest, etag string, cached bool, err error)`; `cached` is true when the host set came from the index. Only `SyncExec` calls it.
  - `func (ix *OverlayIndex) Confirm(ctx context.Context, s release.Store, acct, app string) error`: lists `InstancesConfigPrefix(acct, app)` live (gen from `Due` taken before the listing), stores it, `Mark`s the scope, and makes the loader's per-pass memo for that app forget its cached answer, so the next `overlayFor` call for any route of the app resolves from the live set.
  - The agent holds one `*appconfig.OverlayIndex` built from `armedChangeWatch.Load()` and `release.ChangeIndexBackstop`, passed only when `changeIndexArmed`. The root `adopt` `Sync` is untouched.

- [ ] **Step 1: Failing tests.**
  - `TestOverlayIndexWarmIdleNoList`: armed watch, two passes, no writes: second pass 0 `instances-config/` LIST.
  - `TestOverlayIndexScopeMoveLists`: a write to `apps/a/b/x` plus a watch poll: next pass lists once.
  - `TestOverlayIndexMaxAgeLists`: fake clock past max age: lists once.
  - `TestOverlayIndexListFailureNotCached`: listing error: pass leaves the file, next pass lists again.
  - `TestSyncExecCachedRenderConfirmsBeforeWrite`: a route whose cached render differs from its file calls `Confirm` before the write, is re-resolved from the live set in the same pass, and the file, restart and ack match a pass with no index **(plan codex 5)**.
  - `TestSyncExecOverlayLostBumpDeliveredAtMaxAge`: overlay created, bump lost: file unchanged until max age, then holds the overlay and acks its etag **(plan codex 8)**.
  - `TestSyncExecOverlayDeletedRendersMerge`: overlay deleted with its bump delivered: the next pass's file is the group merge **(plan codex 8)**.
  - `TestSyncExecConfirmReadFailureSkips`: `Confirm` fails: the route's file and unit are untouched this pass.
  - `TestSyncExecDeleteFailedWriteRecreateLostBump` (spec codex 1): overlay delivered; deleted with the bump delivered; the file write fails; overlay recreated with the bump lost; next pass: the file still holds the overlay.
  - `TestSyncExecDisarmedListsEveryPass`: no option: today's count.
- [ ] **Step 2: Run** `go test ./internal/appconfig/ -run 'OverlayIndex|CachedRender|DeleteFailedWrite|DisarmedLists'`. Expected: FAIL.
- [ ] **Step 3: Implement.** The loader asks `gate.Due(scope, now)` before listing; serves the stored hosts when not due. In `SyncExec`, carry `cached` per route; immediately before the pass writes, replaces or removes a route's config file or restarts it, and only if that route's overlay answer was `cached`, call `Confirm`, then re-run `overlayFor` and the route's render from the live answer and act on that. A `Confirm` error: print `  <host>: overlay listing failed; leaving the file` and skip that route's write and restart. Per-host GETs stay live.
- [ ] **Step 4: Run** the step 2 command plus `go test ./internal/appconfig/ -run 'Sync|Overlay|Instance'` and `go test ./internal/host/ -run 'ConfigSync|SyncExec'`. Expected: PASS.
- [ ] **Step 5: Commit** `appconfig: SyncExec caches overlay listings, confirms before writing`.

### Task 5: Domains reconcile plan mode (no behaviour change) (spec §3.3, the seam)

**Files:**
- Create: `internal/domains/planreg.go`, `internal/domains/planreg_test.go`
- Modify: `internal/domains/reconcile.go` (`Reconcile`, `importJournalHosts`, the 1c/1b/1d/2/3 steps)
- Test: `internal/domains/reconcile_test.go`

**Interfaces:**
- Produces:
  - `type appRegistry interface { List() ([]registry.Route, error); Upsert(registry.Route) error; Delete(host string) error; DeleteIfUnchanged(registry.Route) (bool, error); SetAccount(host, acct string) error; ImportJournals() ([]registry.ImportJournal, error) }` **(plan codex 3)** satisfied by `*registry.Registry`.
  - `type recordingRegistry struct` wrapping an `appRegistry`: reads pass through; every mutation is recorded and not applied; `Mutations() []string` (e.g. `"upsert canary.app.bab.example"`).
  - `func reconcileApps(ctx context.Context, s release.Store, reg appRegistry, cfg Config, keys []string, known map[string]bool, routes []registry.Route, purge func(ctx context.Context, s release.Store, acct, app string, now time.Time) error) error` (the signature of `release.RequestClaimAutoPurge`, claim_purge_request.go:23) **(plan codex 3)**: steps 1c, 1b, 1d, 2, 3 exactly as today, over `keys`; the auto-purge request goes through `purge`.
  - `func planApps(ctx, s, reg appRegistry, cfg, keys, known, routes) (mutations []string, err error)`: clones `routes` (a new slice of copied `registry.Route` values) and runs `reconcileApps` over the clone, a `recordingRegistry` and a recording `purge`. The steps mutate their slice in place (reconcile.go:219 stamps, :245 compacts), so the live pass never reuses the plan's slice: it calls `reg.List()` afresh **(plan codex 1)**.
  - `Reconcile` = accounts listing, flat `List("apps/")`, `reg.List`, `materializeAccounts`, then `reconcileApps(..., release.RequestClaimAutoPurge)`; behaviour unchanged.

- [ ] **Step 1: Failing tests.** `TestPlanAppsMakesNoWrites`: a fixture that exercises every step (a trashed app with a journaled and an unjournaled route, an auto-purge-eligible app, an unstamped route, a static app needing a platform domain, a canary pointer needing a mint, a retired canary route): `planApps` returns one mutation per expected change, the registry is byte-identical before and after, the input `routes` slice is element-for-element unchanged, and the counting store saw 0 `PutObject`/`DeleteObject` **(plan codex 1)**. `TestPlanAppsNothingToDo`: a separate fixture with no auto-purge-eligible app, after a real `Reconcile` converged it: no mutations **(plan codex 7)**. `TestPlanAppsPurgeEligibleEveryPass`: an eligible app records a purge request on every plan, as today's pass requests it every pass (such an app keeps the domains pass live until its purge completes; that is today's cost, not more).
- [ ] **Step 2: Run** `go test ./internal/domains/ -run 'PlanApps'`. Expected: FAIL.
- [ ] **Step 3: Implement** the refactor; existing `Reconcile` tests must pass unchanged.
- [ ] **Step 4: Run** `go test ./internal/domains/`. Expected: PASS.
- [ ] **Step 5: Commit** `domains: reconcile apps steps over a registry seam with a plan mode`.

### Task 6: Domains app index (spec §3.3)

**Files:**
- Create: `internal/domains/appindex.go`, `internal/domains/appindex_test.go`
- Modify: `internal/release/store.go` (`ListTop`), `internal/domains/reconcile.go` (`Config`, `Reconcile`), `internal/host/agent.go` (domains loop, ~:4560-4650)
- Test: `internal/release/store_test.go` (S3 fake), `internal/host/request_witness_test.go`

**Interfaces:**
- Consumes: Task 5's `reconcileApps`, `planApps`.
- Produces:
  - `type TopLister interface { ListTop(ctx context.Context, prefix string) (files, dirs []string, err error) }`, `func AsTopLister(s Store) (TopLister, bool)` (unwraps `prefixStore` like `HasBucketListDirs`). `(*S3Store).ListTop`: `Delimiter:"/"` paged; `files` are `Contents` keys, `dirs` are `CommonPrefixes`.
  - `type AppIndex struct` (unexported: `mu`, `keys map[[2]string][]string`, `applied map[string]uint64` over every observed `apps/` scope, `builtAt time.Time`, `needBuild bool`).
  - `func NewAppIndex() *AppIndex`.
  - `func (ix *AppIndex) Keys(ctx context.Context, s release.Store, w *release.ChangeWatch, now time.Time, backstop time.Duration) (keys []string, built bool, err error)`: build or refresh per spec §3.3; returns the filtered keys (top-level objects, `apps/<a>/<b>/<child>/` markers, `channels/canary/` keys). A build: `w.Poll`, `w.Observed()`, flat `List("apps/")`, apply every observed `apps/` scope at its noted generation (empty included). A refresh: `w.Poll`; for every `apps/` scope in `Observed()` whose generation differs from `applied` or is absent: note gen, `ListTop(apps/<a>/<b>/)`, then `List(apps/<a>/<b>/channels/canary/)` when `channels/` is a dir; replace keys; apply. Any refresh error sets `needBuild` and returns the error.
  - `Config` gains `Index *AppIndex` and `Watch func() *release.ChangeWatch`.
  - `Reconcile`: when `cfg.Index != nil`, the watch is non-nil and `Usable()`, and `AsTopLister(s)` is ok: `keys` from `Index.Keys`; run `planApps`; no mutations → return after `materializeAccounts` and the plan (no apply); any mutation → log `domains: index plan has <n> changes; reconciling from the bucket`, `List("apps/")` live, rebuild the index from that listing (same build bookkeeping), run `reconcileApps` for real. A `Keys` error → log and run today's flat path. Otherwise: today's path.
  - Agent: `domainsLoop` builds one `NewAppIndex()` and sets `cfg.Index` and `cfg.Watch = armedChangeWatch.Load` only when `changeIndexArmed(os.Getenv)`; log `domains: index build (<n> keys)` per build and the live-pass line above.

- [ ] **Step 1: Failing tests.**
  - `TestS3StoreListTop` (S3 fake: files and dirs of one level, paginated).
  - `TestAppIndexWarmIdleNoAppsList`: second pass 0 `apps/` LIST; 1 conditional GET of `control/changes.json`; the accounts listing as today.
  - `TestAppIndexMovedAppTwoLists`: one moved app with `channels/`: exactly 2 LIST; without `channels/`: 1.
  - `TestAppIndexPurgedScopeNotRelisted`: a scope whose listing came back empty is not listed again until its generation moves.
  - `TestAppIndexBackstopBuild`: past the backstop: one flat walk.
  - `TestAppIndexRefreshFailureBuildsNext`.
  - `TestAppIndexDataOnlyAppOwned`: an app with only `logs/` is owned (owner stamping unchanged).
  - `TestDomainsIndexRetiredPointerNoMint` (codex 3): pointer in the index, deleted with the bump lost, a static upstream becomes ready: the plan has a mint, the live pass mints nothing.
  - `TestDomainsIndexMovedAccountMintsUnderNewOwner` (codex 2): app moved A→B with bumps lost, a route stamped A: after the pass and after the backstop, the platform domain is under B and no A-labelled platform host exists.
  - `TestDomainsIndexNewAppNotStampedOps`: new app's route, bump lost: not stamped ops.
  - `TestDomainsIndexSameRegistryAsFlat`: for each fixture above, the registry after the index path equals the registry after today's flat `Reconcile` on a copy.
  - `TestDomainsIndexDisarmedOrNoTopLister`: `cfg.Index` nil, unusable watch, or a `DirStore`: the flat walk every pass.
  - `TestDomainsIndexPointerDeletedRetired`: pointer deleted with its bump delivered: the route is retired; registry equals the flat pass's **(plan codex 8)**.
  - `TestDomainsIndexTrashedCanaryRetired`: a trashed app's canary route retires as today; registry equals the flat pass's **(plan codex 8)**.
  - Witness `TestRequestWitnessDomainsReconcile` in `internal/host`, over a test adapter that wraps the counting `DirStore` with a `ListTop` counted as one delimited `ListObjectsV2` per call **(plan codex 6)**: cold build `apps-flat` pages > 0 and equal to the fixture's page count; warm idle 0 `apps-flat` pages; one moved app ≤ 2 listings.
- [ ] **Step 2: Run** `go test ./internal/domains/ ./internal/release/ -run 'ListTop|AppIndex|DomainsIndex'`. Expected: FAIL.
- [ ] **Step 3: Implement** as in Interfaces.
- [ ] **Step 4: Run** `go test ./internal/domains/` and `go test ./internal/host/ -run 'Domains|RequestWitness'`. Expected: PASS.
- [ ] **Step 5: Commit** `domains: app index by generation; any change reconciles from the bucket`.

### Task 7: Log prune skips listings it cannot need (spec §3.5)

**Files:**
- Modify: `internal/host/logretention.go` (`pruneLedger`, `hourSizes`, `prune`), `internal/host/logship.go:138`, `internal/host/errship.go:93`
- Test: `internal/host/logship_test.go`, `internal/host/errship_test.go`, `internal/host/logretention_test.go` (the idle-prune pin at :146 changes from one `ListDirs` to zero) **(plan codex 4)**

**Interfaces:**
- Produces: `func (l *pruneLedger) forget(k applog.AppKey)`; `hourSizes` keeps `oldest string` (oldest hour folder name seen, "" for none) and `wroteSince bool`, kept whether or not a byte cap is set.

- [ ] **Step 1: Failing tests.** `TestPruneSkipsInsideBothLimits` (ledger walked, oldest hour inside age, total ≤ cap: 0 `ListDirs`); `TestPruneListsOverCap` (total > cap: lists and drops oldest); `TestPruneListsWhenOldestAges`; `TestPruneSkipsEmptyUntilWrite` (no hours, no write: skip; after `wrote`: list); `TestPruneRewalkDaily` (past `pruneRewalk`: lists); `TestUploadErrorForgetsLedger` for logship and errship (a store that commits the object then returns an error, ledger near the cap: next prune lists and drops).
- [ ] **Step 2: Run** `go test ./internal/host/ -run 'Prune|UploadErrorForgets|LogRetention'`. Expected: FAIL.
- [ ] **Step 3: Implement.** The skip check runs at the top of `prune`, before `ListDirs`, under the rule in the spec; both shippers call `ledger.forget(k)` on any `Put` error.
- [ ] **Step 4: Run** `go test ./internal/host/ -run 'Prune|Logship|Errship|UploadError|LogRetention'`. Expected: PASS.
- [ ] **Step 5: Commit** `host: log prune lists only when something can be dropped`.

### Task 8: db-reads lists last hour only inside its window (spec §3.5)

**Files:**
- Modify: `internal/dbreads/agent.go` (`Pass`)
- Test: `internal/dbreads/agent_test.go`

**Interfaces:**
- Produces: `func previousHourOpen(now time.Time) bool` = `now.Add(-PickupWindow - Skew)` falls in the hour before `now`'s.

- [ ] **Step 1: Failing tests.** `TestPassListsPreviousHourOnlyEarly`: at hh:01:30 two LISTs (both hours); at hh:02:00 one (this hour); at hh:05 one; `TestPreviousHourEntryStillServedAtMinuteOne` (an in-window entry under last hour at hh:00:50 is picked up).
- [ ] **Step 2: Run** `go test ./internal/dbreads/ -run 'PreviousHour'`. Expected: FAIL.
- [ ] **Step 3: Implement** in `Pass`.
- [ ] **Step 4: Run** `go test ./internal/dbreads/`. Expected: PASS.
- [ ] **Step 5: Commit** `dbreads: list last hour's queue only while it can hold an entry`.

### Task 9: Witness table and operator note

**Files:**
- Modify: `internal/console/request_witness_test.go`, `internal/host/request_witness_test.go` (any pin from Tasks 2-8 not yet there), `README.md` or the operator doc that documents the `s3 requests:` line (find with `grep -rn "s3 requests:" docs README.md`)

- [ ] **Step 1:** Make sure each reader in spec §5's table has its warm-idle pin; add any missing one.
- [ ] **Step 2:** Document the line's new `lists (...)`, `puts (...)` and label groups next to the existing description, in the doc's existing voice (plain words; no em dashes).
- [ ] **Step 3: Run** `go test ./internal/console/ ./internal/host/ -run RequestWitness`. Expected: PASS.
- [ ] **Step 4: Commit** `s3 polling part 5: witnesses and the line's new groups`.

### Task 10: Census and the full gate

- [ ] **Step 1:** `make census-card`; write a CLAIMS file for every changed unit and envelope (expect `domains`, `appconfig`, `release`, `host`, `dbreads`, `lease`, `s3meter`); `make census-propose NAME=s3-polling-5 CLAIMS=<file>`; commit the overlay, chain line and card.
- [ ] **Step 2:** Controller: Astra approves the card (`census-overlay-recipe`); record verdict, reviewer and tip on #280.
- [ ] **Step 3:** `make test` once. Expected: PASS apart from failures that also fail on main (name them).
- [ ] **Step 4: Commit** `census: s3-polling-5 overlay`.
