# Scan on demand: implementation plan

**Status:** draft 2 (closes plan review 1).
**Spec:** `docs/superpowers/specs/2026-09-02-scan-on-demand-design.md` (draft 7,
cleared after six review rounds).
**Branch:** `worktree-store-scan-on-demand`, stacked on the landed scanner work.

Seventeen tasks, each its own commit, each TDD.

---

## Global constraints

- `go build ./...`, `go vet ./...`, `gofmt -l .` clean before every commit.
- **No new third-party dependencies.** Signing is `crypto/hmac` + `crypto/sha256`.
  **There is no ULID library in this repo and none is being added** — queue ids
  are hand-rolled: a big-endian millisecond timestamp plus random bytes,
  base32-encoded, with a test that they sort by time.
- Prefix Go commands with `GOCACHE=/home/paulca/.cache/tmp/claude-1001/gocache`.
- Five root-package tests (`TestAccountsList*`, `TestResolveMode*`) fail on this
  machine for an environmental reason confirmed at `8103270`. Not a regression.
- **`s3:PutObjectTagging` must never enter the app's policy.**
- `grant` and `provisioned` in `store.json` stay frozen.

### The mistake this design keeps making

Three review rounds caught the same class of bug: **a new durable fact about an
object, introduced without carrying the object version across the seam.** The
ETag binding, then `Status` versus `Verdict`, then the result object. Tasks 7,
11 and 13 carry the tests that exist because of it.

### Helpers that already exist — use them, do not invent

`storeArmed` (`apistore_test.go:505`), `scanArmed` (`apiscan_test.go:24`),
`putRecord`/`storedRecord` (`apistore_test.go:60,48`), `cliToken`
(`authcli_test.go:474`), `newConsoleFixture` (`server_test.go:44`),
`sweepFixture`/`memLister`/`memLister.before` (`sweep_test.go:88,19,206`),
`stubScanS3`/`fakeEngine`/`taggingOutput` (`clamav_test.go:24,55,264`),
`rotateFixture`/`testSealKeypair`/`testDeployment` (`walk_test.go:573,20,52`),
`closedDoors` (`svcroutes_test.go:83`), **`serviceToken`
(`svcfixture_test.go:14`)** for the role tests, **`brokenStore`
(`apiledger_test.go:658`)** for read-error tests, `refusingLister`/`withLister`
(`scanpass_test.go:36,64`).

---

## Task 1: `svcrole.Service`, and per-app scope

**Files:** `internal/svcrole/svcrole.go`, `internal/console/svcprincipal.go`,
`apiservices.go`, `svcpage.go`, root `services.go`.
**Tests:** `svcrole_test.go`, `apiservices_test.go`.

- [ ] `TestServiceRoleIsMintable` — `Parse` round-trips, `All()` includes it, so
  the mint door and the form pick it up unchanged.
- [ ] `TestServiceCredentialCannotBeAccountScoped` — in `NewServicePrincipal`
  (`svcprincipal.go:170-172`), **not** a handler: two mint doors exist
  (`apiservices.go:211`, `svcpage.go:299`) and a handler check leaves one open.
  New sentinel `ErrAccountScopedService`, with its own 400 arm in both —
  `apiservices.go:211-215` matches only `ErrServiceNameTaken` today.
- [ ] Confirm `TestInstanceRoleMatchesTodaysAppTokenReach`
  (`svcroutes_test.go:262-291`) still passes rather than writing a second one.

**Gotcha:** `services.go` hardcodes the role list **three times** (`:33`, `:157`,
`:164`).

**Commit:** `svcrole: a Service role for apps calling platform services`

---

## Task 2: the deployment settings record

**Files:** `internal/release/system.go` + test.

- [ ] `TestSystemKeyShape`, `TestAntivirusSchemaRefusesUnknown` (schema 2 is an
  error, not a guess — this record decides whether tenant bytes get read),
  `TestPutAntivirusCreateOnlyThenReplace`.

**Commit:** `release: system/<name>.json, a typed deployment settings record`

---

## Task 3: clamd over TCP

**Moved ahead of the wiring task.** If wiring lands first,
`CARLOS_CLAMD_ADDR=host:port` is accepted and then dialled as a unix path —
`clamd.go:130` is the only `"unix"` literal and is unchanged until this commit.

**Files:** `internal/clamd/clamd.go` + test.

- [ ] `TestNewDialsTCPWhenAddrIsHostPort`, `TestNewDialsUnixWhenAddrBeginsWithSlash`.
- [ ] The existing INSTREAM tests pass unchanged over TCP — framing, deadlines
  and parsing are transport-independent (`clamd.go:76-79,173-187`).

`New(addr, timeouts)` keeps its arity, so no caller moves.

**Commit:** `clamd: dial tcp or unix, decided by the address`

---

## Task 4: wiring, migration and the seed

**Files:** `cmd/console/main.go`, `internal/console/server.go`, `scanpass.go`.
**Tests:** `scanpass_test.go`, `cmd/console/main_test.go`.

- [ ] `TestScannerWiringAcceptsDeprecatedVar` / `...FatalsOnUnknownEngine` /
  `...FatalsOnConflictingAddrAndSocket`. **Refactor a pure
  `scannerWiring(getenv func(string) string) (addr string, seed bool, err error)`**
  so the fatal path is testable; `main.go` calls `log.Fatal` on its error.
  `main_test.go` exists today with only `TestMain`/`TestMigrateAppVerb`.
- [ ] `TestScanPassSeedsRecordOnFirstTick` — create-only, `by: "migration from
  CARLOS_STORE_SCANNER"`.
- [ ] `TestScanPassSeedDoesNotOverrideExistingRecord`.
- [ ] `TestScanPassSeedIsSilentOnReadError` — use `brokenStore`. Seeding on a
  failed read would enable scanning on a deployment that had disabled it.
- [ ] `TestScanPassDoesNothingWhenDisabled` — `refusingLister`.

**Gotchas.** The seed goes at the top of the first tick, not `storeScannerFor`,
which runs at `main.go:262` before `openStore()` at `:269`; `StartScanPass` runs
`scanPass` before waiting on the ticker (`scanpass.go:43-49`), so it happens at
boot in practice. `ErrCASConflict` is success.

**This task breaks five existing tests and must fix them in the same commit:**
`TestScanPassSweepsOnlyEnabledStores`, `...HonoursReSweepInterval`,
`...ContinuesPastOneAppsFailure`, `...AlwaysContinuesAnInFlightSweep`,
`...ResweepsAfterReattestationToPlaintext` (`scanpass_test.go:93-275`) all drive
`scanPass` and expect a sweep. `enableStore` (`scanpass_test.go:44`) writes an
enabled `system/antivirus.json`.

**Commit:** `console: antivirus policy moves to a record, wiring stays in env`

---

## Task 5: the doors and `RunSweep` read the record

**The plan's first draft omitted this entirely, so `disable` did not disable.**
The tick went quiet while `carlos store scan sweep` still read tenant bytes.

**Files:** `internal/console/apiscan.go`, `scanpass.go`, `internal/objstore/sweep.go`,
plus the comment sweep in `objstore.go:86`, `scanner.go:89`, `server.go:522-523`,
`main.go:772`.

- [ ] `TestScanGrantRefusedWhenDeploymentDisabled` (`apiscan.go:252`).
- [ ] `TestSweepNowRefusedWhenDeploymentDisabled` (`scanpass.go:198`).
- [ ] `TestRunSweepRefusesWhenDeploymentDisabled` — `sweep.go:163` still reads
  `if sc == nil … (set CARLOS_STORE_SCANNER)`.
- [ ] `TestScanStatusReportsDisabledDistinctFromUnreachable` (`apiscan.go:71-81`).
- [ ] Update the two tests pinning the old wording: `apiscan_test.go:84` and
  `:353` both assert `strings.Contains(msg, "CARLOS_STORE_SCANNER")`.
- [ ] `apiscan.go:45`'s message names `carlos system antivirus enable`.

**Commit:** `console: disable actually disables`

---

## Task 6: `system antivirus` doors and CLI

**Files:** `internal/console/apisystem.go` (new), `authcli.go`,
`svcroutes_test.go` (closedDoors), root `system.go` (new), `apimode.go`,
root `store.go` (dispatch only).

- [ ] `TestSystemAntivirusNeedsOperator` — `storeOperator(addr)`
  (`apistore.go:383`). Operators are addresses (`server.go:558-571`); a service
  actor is `service:`/`app:` (`apicli.go:89-100`) and can never match, which is
  why the role gate is not the authority here.
- [ ] `TestSystemAntivirusEnableRefusesWithoutScanner` — 503.
- [ ] `TestSystemAntivirusStatusReportsWiredWithNoRecord`.
- [ ] `TestPrintSystemAntivirusStatus` — against a literal reply.

Registered `svcrole.Set{}` and added to `closedDoors`; no bespoke
"refuses service principals" test is needed —
`TestEveryClosedDoorRefusesAServiceCredential` (`svcroutes_test.go:640`) already
dials every closed door with a live Admin credential.

**Gotcha:** no `{account}` segment, so `apiPrincipalAccount`
(`apicli.go:176-187`) cannot resolve it. `GET /api/cli/apps` (`authcli.go:471`)
is the person-only precedent.

**Commit:** `console: carlos system antivirus`

---

## Task 7: `Scanner.Status`, and `Scan` reports whether it recorded

**Files:** `internal/objstore/scanner.go`, `clamav.go`, `memscanner.go`, `sweep.go`.
**Tests:** `scanner_contract_test.go`, `clamav_test.go`, `sweep_test.go`.

- [ ] `TestStatusReturnsObjectSoCallerCanScan` — the `ScanObject` is populated
  on the no-tag path. `Scan` needs version and size and the drain has no
  listing page, so a verdict-only `Status` forces a `HeadObject` outside the
  scanner — what keeping the token inside it forbids.
- [ ] `TestStatusDoesNotApplyTheReIssueRule` — a stored `failed`/`denied` comes
  back as itself. `Verdict` keeps mapping them to `Unknown`
  (`clamav.go:151-163`) so the sweep retries; that is retry policy, and leaving
  it in `Status` makes a failed scan read `pending` forever.
- [ ] `TestStatusOnDeniedHead` — `(VerdictDenied, ScanObject{}, nil)`.
- [ ] `TestStatusOnMissingObject` — `ErrObjectGone`.
- [ ] `TestScanReportsUnrecorded` — the ten-tag cap (`clamav.go:306-308`).
- [ ] `TestSweepCountsUnchangedByRecordedFlag`.

**Gotchas.** `tag()` returns `nil` silently at `clamav.go:291,307`; it must
report whether it wrote or `recorded` is a lie. `Scan`'s denied path
(`clamav.go:203`) discards `tag`'s result — `recorded` is `false` there. The new
return touches **17 call sites in `clamav_test.go` and 5 in the contract test**.
`MemScanner.Verdict` (`memscanner.go:89-100`) does not apply the re-issue rule
today, so it gains it; `MemScanner` also gains `PutObject` and
`Unrecordable(key)`. `scanS3API` and `stubScanS3` gain `HeadObject`.

Large, and necessarily atomic — the signature change cannot be split.

**Commit:** `objstore: Status answers about an object, Verdict decides retries`

---

## Task 8: `release.PageLister`

**Files:** `internal/release/store.go` + test.

- [ ] `TestDirStorePageListerOrdersAndBounds` — `ListMod` is already key-sorted
  (`release/store.go:290`).
- [ ] `TestS3StorePageLister` — **RGW-gated**, like every other S3Store test
  (`store_rgw_test.go:94,151,184`); `S3Store.Client` is a concrete
  `*awss3.Client` (`store.go:429-432`) with no seam.

An **optional interface** type-asserted at the call site as `SizeLister`
(`release/store.go:181-185`) is at `economicspass.go:141` — not a method on
`release.Store`, which has eleven implementations.

**Commit:** `release: PageLister, an optional bounded listing`

---

## Task 9: the queue core

**Files:** `internal/objstore/queue.go` (new) + test.

**Produces:** `QueueKey`, `QueueItem`, `NewQueueID`, **exported**
`QueueIndex{Bump, Observe, Release}`, and `DrainApp(ctx, s, sc, acct, app, cap)`.

**The index and the drain core live in `objstore`, not `console`.** Draft 1 put
an unexported `queueIndex` in objstore and used it from `console` — which does
not compile. Mirror `RunSweep`/`scanPass`: the walk lives in objstore, the
goroutine and ticker in console.

- [ ] `TestQueueIDSortsByTime` — hand-rolled, no ULID dependency.
- [ ] `TestEnqueueWritesObjectBeforeBump` — a 202 between the two invites a
  client to stop retrying an item nothing points at.
- [ ] `TestIndexEntrySurvivesEnqueueDuringDrain` — the generation counter.
- [ ] `TestIndexEntrySurvivesPartialDrain` — **the test that would have caught
  review 3's blocker.** More items than the cap: the entry stays, successive
  calls drain the rest.
- [ ] `TestIndexEntryReleasedOnlyOnEmptyListing` — "not truncated" was vacuous;
  `release.Store.List` never truncates (`release/store.go:555-569`).
- [ ] `TestDrainAppReChecksConsentChain`, `TestDrainAppSkipsTrashedApp`
  (`sweep.go:135-141`), `TestDrainAppReIssuesFailedAndDenied`,
  `TestDrainAppKeepsItemsOnReadError` (absence is `os.ErrNotExist`,
  `trash.go:64`, never error), `TestDrainAppDedupesByKey`.

**Commit:** `objstore: the scan queue, its index and its drain`

---

## Task 10: the enqueue door

**Files:** `internal/console/apiscan.go`, `authcli.go`,
`internal/console/scanhook.go` (new — the path validator only).

- [ ] One test per refusal: `not_granted`, `not_requested`, `encrypted`,
  `not_enabled`, `disabled`, 429.
- [ ] `TestEnqueueRefusesWithoutAttestation` — **the consent hole review 3
  found.** The sweep refuses without the member's attestation
  (`sweep.go:151-160`) and grant refuses without a request
  (`apiscan.go:268-285`); a door checking only the deployment switch went
  straight through it.
- [ ] `TestEnqueueRequiresServiceRole` — `serviceToken`; `Admin` reaches it by
  construction (`svcrole.go:109`), which the test states rather than fights.
- [ ] **`TestCallbackPathValidation`** — the §6.2 hostile table lands **here**,
  not in the webhook task: absolute URLs, `//evil/x`, `/\evil/x`,
  `@`-authority, traversal, raw and encoded CRLF, fragments, >1KB. Draft 1
  accepted the field in this task and validated it four commits later, so
  commits in between stored hostile paths.

**Commit:** `console: the scan enqueue door, behind the consent chain`

---

## Task 11: the result object

**Files:** `internal/objstore/scanresult.go` (new) + test.

**Produces:** `WriteScanResult`, `ReadScanResult(ctx, s, acct, app, key,
currentVersion)` — absent on version mismatch, so the door does no comparison
of its own.

- [ ] `TestResultObjectIsVersionBound` — **review 5's blocker, the third
  appearance of this bug class.** A result written for v1 must not answer for
  v2. Unit-level: `ReadScanResult` with a different `currentVersion` returns
  absent.
- [ ] `TestResultObjectReplacesOnSecondWrite` — read-then-CAS. `Put` has only
  create-only and replace (`release/store.go:37-45`); a create-only second
  write returns `ErrCASConflict` and silently drops the v2 verdict.
- [ ] `TestResultObjectNotWrittenUnderPurgedPrefix` — the `store.json` re-read
  guard (`sweep.go:358-367`), using `memLister.before`. A stranded queue item is
  drained next tick; a stranded **result** object is found by nothing, blocks
  the claim gate (`server.go:2921`), and — because `materialize.go:333-345,377-382`
  counts any key and restores a trashed row — **resurrects the app** on the next
  boot.
- [ ] `TestResultObjectCollectedByAge` — with a `ModLister`
  (`release/store.go:161`) fallback that skips and logs once, as `storagePass`
  does (`economicspass.go:141-145`).

**Commit:** `objstore: the scan result object, version-bound and guarded`

---

## Task 12: the drain goroutine and the boot rebuild

**The boot rebuild had no task in draft 1**, though the spec calls it "the only
thing that collects a stranded item, so it is not optional" and task 11's age
test would have tested a collector nobody called.

**Files:** `internal/console/scandrain.go` (new) + test.

- [ ] `TestBootRebuildFindsStrandedItem` — an item written with no index entry
  is drained after a rebuild.
- [ ] `TestBootRebuildCollectsExpiredItemsAndResults` — both prefixes, 24h TTL.
- [ ] `TestDrainRunsWhileSweepIsBlocked` — **observable**, not nominal:
  `TestDrainIsItsOwnGoroutine` as named would pass against anything. Park
  `scanPass` in a blocking lister and assert an item still drains. `scanPass`
  sweeps apps sequentially for a full budget each (`scanpass.go:86-103`), so a
  queue phase behind it starves for up to N × 60s.
- [ ] `TestDrainRoundRobinFairness` — one app's flood does not delay another's
  item beyond one tick.
- [ ] `TestDrainAgeSweepsResultObjects` — per visited app, so a console that
  never restarts does not accumulate them.
- [ ] `TestQueueDepthReported` — §4.4 and §10 both want it; **it is delivered
  here**, and surfaced by tasks 6 and 17.

Implements: 30s ticker, 50 items per app per tick, in-process notify for
waiters, deleting the result object when a later scan records a real verdict.

**Commit:** `console: the scan drain, its own goroutine and its own clock`

---

## Task 13: the status door and long-poll

**Files:** `internal/console/apiscan.go` + test.

- [ ] `TestStatusDoorReadsTagThenResultObject`.
- [ ] `TestStatusDoorRefusesStaleResultObject` — the door-level half of task
  11's unit test.
- [ ] `TestStatusDoorReportsFailedAndDenied` — as themselves, never `pending`.
- [ ] `TestStatusDoorGoneForMissingObject`.
- [ ] `TestLongPollWakesOnDrain`, `TestLongPollCapsWaiters` — global **and**
  per-app.

**Commit:** `console: the scan status door, long-polling and honest`

---

## Task 14: callback signing (pure)

**Files:** `internal/console/scanhook.go` + test.

- [ ] `TestSignatureRejectsTamperedBody`, `TestSignatureIsPerApp` (app A's does
  not verify for app B), `TestSignatureRejectsStaleTimestamp`,
  `TestTwoMasterRotationVerifies`, `TestTargetURLBuiltStructurally`.

Per-app key `HMAC(master, sqid + "/" + app)` derived at sign time — nothing
extra stored, and without it one deployment secret lets app A forge callbacks
to app B. Delimiter is injection-safe: sqid `^[a-z]{3,16}$` (`qualified.go:56`),
app `^[a-z][a-z0-9-]{0,31}$` (`release.go:242`).

**Commit:** `console: per-app callback signing`

---

## Task 15: key delivery and rotation

**Files:** `cmd/console/main.go` and `server.go` (both masters into `Config`),
`internal/console/apiscan.go` (`regrantForScanning`, `apiscan.go:492`, is the
hook), `apisystem.go`, root `system.go`, `authcli.go`.

- [ ] `TestGrantDeliversWebhookKey` — sealed via `appconfig.Apply`
  (`generation.go:119`), gated by `storeSealKey` (`apistore.go:425`).
- [ ] `TestRotateWebhookKeyIsIdempotent` — a re-run with an unchanged master
  re-seals identical plaintext and restarts nothing.
- [ ] `TestRotateWebhookKeyDoesNotDropPrevious` — dropping `_PREVIOUS` is a
  separate operator step, because "done" means sealed, not converged
  (`server.go:566-569` makes this point for store rotation).

**Commit:** `console: webhook key delivery and rotation`

---

## Task 16: delivery

**Files:** `internal/console/scandrain.go`, `scanhook.go`.

- [ ] `TestCallbackGoesToPlatformHostOnly` — never a custom domain; the
  outbound fetcher picks the first ready non-static route
  (`instances.go:88-97`), which a tenant can point where they like.
- [ ] `TestCallbackRefusesRedirects` — Go follows them by default and a tenant
  302 turns a signed POST into a GET at an internal address
  (`sesevents.go:143-158` is the precedent).
- [ ] `TestCallbackRetriesAreBounded` — §6.4.
- [ ] `TestDroppedCallbackStillReadableFromStatusDoor` — the §13 promise that
  makes lazy retries acceptable.
- [ ] `TestCallbackBodyCarriesRecorded` — or a callback saying `clean` and a
  door saying `recorded:false` disagree.

**Commit:** `console: callback delivery, bounded and backstopped by the door`

---

## Task 17: metering, surfaces and docs

**Files:** `internal/usage/scan.go` + **`scan_test.go` (new)**,
`internal/console/scandrain.go` (the per-tick fold), `apiscan.go`, root
`scan.go` and `store.go`, `docs/site/cli.md`,
`docs/superpowers/plans/2026-09-01-carloku-scanning-rollout.md`.

- [ ] `TestScanUsageCountsOnDemandOnly` — sweep scans are not attributed to a
  tenant who did not ask for them.
- [ ] `TestScanUsageFoldsPerTick` — not per object.
- [ ] `TestStoreScanStatusReportsDeploymentState` — a per-app record saying
  `enabled: clamav` while the deployment switch is off is a new way for the
  status output to lie.
- [ ] `TestPrintScanStatusShowsQueueDepth`.

`usage/scan/<date>.json`, CAS-merged as `UpsertEdgeDay` (`edge.go:85-116`);
meter names frozen once merged (`usage.go:4-5`). Rollout plan step 4 becomes
`CARLOS_CLAMD_ADDR` + `enable`; rollback becomes `disable`, no restart.

**Commit:** `console+cli: scan metering, surfaces and docs`

---

## Remaining §13 coverage, assigned

First-tick warning when wired with no record → task 4. `request`/`revoke`/
`enforce off` still work while **disabled** → extend
`TestScanRevokeAndEnforceOffWorkWithoutScanner` in task 5. Enqueue racing
`PurgeApp` leaves no orphan beyond one tick → task 12.

## Sequencing

1, 2, 3 are independent. 4 needs 2 and 3. 5 needs 4. 7 and 8 are independent
seams. 9 needs 7 and 8. 10 needs 9. 11 is independent. 12 needs 9, 11. 13 needs
11, 12. 14 is pure. 15 needs 14. 16 needs 12, 14, 15. 17 last, so the docs
describe what exists.

**Docs hold until task 17.** The `carlos store scan` section drafted for the
skills repo describes hourly-sweep behaviour and is in copy review; it is
revised here rather than shipped twice.
