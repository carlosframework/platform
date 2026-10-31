# Managed fleets 1b: each instance runs on one named box Implementation Plan (rev 4)

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** On a fleet with two or more boxes, each instance runs on exactly one box the console chose, traffic goes straight to it, a lost or drained box's instances move to the survivors, and no box boots a stale local copy or loses unreplicated writes (#470).

**Architecture:** The console stamps the chosen box's label and an assignment time on the instance record, conditional on the record's placement and label at the time. A fleet box mints only records labelled for it (or unlabelled ones, as today). The hub's forward row carries the label as its authoritative box; the edge never falls back to another box for a labelled row. A console worker labels existing records to the box already serving them, moves records off silent boxes, and drives two-step drains. A box sets a stale local copy aside (never deletes it) and restores, or refuses to start when there is nothing to restore.

**Tech Stack:** Go. `internal/provision`, `internal/registry`, `internal/edge`, `internal/console`, `internal/activator`, `internal/host`, `cmd/console`.

**Spec:** `docs/superpowers/specs/2026-10-28-managed-fleets-design.md` §4 Phase 1, "1b addendum", rules 1-10 (approved by Paul 2026-10-30; rule 6 his option 1; rule 8 his "gate and alert"; rules 5 and 10 revised after plan review R1). Code: main 65fd8060 (1a merged). Review history: round 1 `CODEX-FINDINGS-MANAGED-FLEETS-1B-PLAN-R1.md` (7 P1, 4 P2), round 2 `CODEX-FINDINGS-MANAGED-FLEETS-1B-PLAN-R2.md` (2 P1, 5 P2; stopping rule 2 on the restore and drain families; Paul chose "one rule each, enforced in one place"), both in `docs/superpowers/plans/`; dispositions at the end. Round 3 (`...-R3.md`, 4 P1, 3 P2, 1 P3) was the last: Paul ruled to skip a fourth round, apply the refusals below, and build subagent-driven with Astra on Tasks 3, 4 and 6 and the whole branch.

## Global Constraints

> **Superseded in part (Paul, 2026-10-31, after the whole-branch review R1):** the drain rule (`drainDone`), the heartbeat fields `LeasesHeld`/`ReplicationFailures` and Task 6a's durable records were removed. A box that has ever held labelled records is detached only with `--terminated`. A wake on a labelled fleet route re-checks its registry row and its record under the lease. See spec "1b addendum" item 5 and `docs/superpowers/notes/managed-fleets-1b-ledger.md`.

- Unlabelled records behave exactly as on main. Single-box fleets, fleets with sidecars, and fleets holding any record the platform does not run (`Addr`/`Addrs` set, or a binary with hibernation off) are never labelled (`movable(rec)`, Task 2).
- **Activation gate** (`release.FleetBoxLabelFloor = "v0.33.0"`; the release that ships this must be v0.33.0 or later): the console labels a fleet only when (a) the fleet has two or more active boxes, (b) the fleet has no sidecar records, (c) every box in the deployment, platform and fleet, reports a version at or above the floor in its heartbeat (the same complete box listing `carlos system status` reads; an incomplete listing counts as not met), and (d) the console's own version is at or above it.
- **Alert:** once a fleet has labels, a box in it reporting a version below the floor pauses all relabelling for that fleet and raises an alert (an ERROR log line naming fleet, box and version, plus `LABELS PAUSED` in `carlos fleets ls`), until every box is back at or above the floor.
- Every label write is a conditional update: the record's region, current label and `CreatedAt` must equal what the decision read, rechecked inside every retry of the update.
- **The start rule** (one function, `startAllowed`, Task 4): a fleet instance starts only from a copy kept under its current assignment, a restored replica, or empty when its record has never moved (`FleetBoxMoved` false) and no set-aside copy of it exists on this box. Stale copies are set aside, never deleted; the set-aside copy is the persistent reason to refuse.
- **The drain rule** (one function, `drainDone`, Task 6): a draining box may be detached only when its newest heartbeat was composed after `draining_since` and reports no routes for the fleet, no held leases and no unresolved failed final replications. No other detach path for a box that holds or held labelled records.
- The lease stays the one-writer guarantee. Lease take and release are unchanged.
- Lost box: no fresh heartbeat for `lease.LeaseTTL + 5*time.Minute` (20 minutes).
- **Request budget** (asserted by store-call counting tests in Tasks 2 and 6). The console keeps an in-process inventory cache per fleet: record and sidecar keys with their ETags from the LIST, and the decoded record; a record is re-read only when its ETag changed; any LIST error makes the inventory incomplete (no writes that pass). Per pass, per fleet with two or more active boxes: one heartbeat LIST plus one GET per box (memoised), one deployment-wide heartbeat listing for the gate (shared across fleets in the pass), and one instance LIST plus one sidecar LIST per placed app; record GETs only for changed ETags (zero when idle); lifetime validity is not cached: each pass re-reads each record's incarnation slot through the lifetime judge (one GET per record per pass when lifetimes are on; counted in the test), and an unreadable slot makes the inventory incomplete; zero PUTs when nothing is unlabelled, lost or draining. A create uses the same cache under the fleet lock. First labelling: the inventory reads above, one GET per binding object, then per labelled record one conditional update (a judged re-read and a PUT, plus one more of each per lost-race retry). A move or drain: the same per moved record. Drain completion reads only the box's heartbeat.
- Member-facing strings (drain and detach refusals, the sidecar refusal, the paused state) get a Luna copy pass before merge; log lines do not.
- Local tests: touched packages with `-run`; activator and host e2e tests need a short temp root for Unix socket paths (memory "Gate tmp exec wrapper"): `R=$(mktemp -d /tmp/k.XXXX) && TMPDIR=$R go test ...; rm -r $R` (small, owned, removed; a ruling: `/var/tmp` roots exceed the 107-byte socket path, as the gate recipe found, so this one exception to "no scratch in /tmp" stays, kept tiny and removed); Go builds in a worktree with `GOFLAGS=-buildvcs=false`; CI runs the full suite. Darwin and windows must cross-compile.
- Neutral names (`shop`, `example.com`, fleet `pi`, boxes `pi-1`, `pi-2`).

## Review Focus

1. **A box partitioned from the console but still renewing its lease** while its records move. Expect: the destination waits out the lease; the source drops the rows when it next reads the record; no writes are lost (the source's copy is set aside on any later return). Task 7.
2. **First labelling of a running fleet.** Expect: every record is labelled to the box already serving it; nothing moves; each box sets its copy aside once and restores the same data. Tasks 4, 6, 7.
3. **A rollback of one box below the floor after labelling.** Expect: relabelling pauses with an alert; nothing else changes. Task 6.
4. **Drain with one record that has nowhere to go.** Expect: the drain refuses up front, naming the app, and relabels nothing. Task 6.
5. **A placement change racing a relabel.** Expect: the relabel loses (`ErrFleetBoxMoved`) and the record stays unlabelled in its new fleet. Tasks 1 and 6.

---

### Task 1: The record carries a box and an assignment time

**Files:** Modify `internal/provision/provision.go` (Record; `SetRecordRegion` :1023); create `internal/provision/fleetbox.go`; test `internal/provision/fleetbox_test.go`; census `internal/provision/plan9_b8_census_test.go` (name table :52-76, the inventory the test selects :369) and a new overlay layered on `fleetPublicRoutesWriteCensusInventory`.

**Interfaces (produces):**
- `Record.FleetBox string` (`json:"fleet_box,omitempty"`), `Record.FleetBoxAt string` (`json:"fleet_box_at,omitempty"`, RFC 3339 nanoseconds, UTC), `Record.FleetBoxMoved bool` (`json:"fleet_box_moved,omitempty"`): set true by a relabel from one non-empty label to another, never cleared (first labelling from "" leaves it false).
- `type FleetBoxExpect struct { Region, Label string; CreatedAt time.Time }`.
- `func SetRecordFleetBox(ctx context.Context, s release.Store, acct, app, host string, want FleetBoxExpect, label string, at time.Time) error` writes both fields when the current record's Region, FleetBox and CreatedAt equal `want`, rechecked inside each retry of the update; else `ErrFleetBoxMoved`.
- `SetRecordRegion` clears both fields when the region changes.

- [ ] **Step 1: Write the failing tests.** `TestRecordFleetBoxRoundTrip`; `TestSetRecordFleetBoxIsConditional` (label, then a stale `want` loses); `TestSetRecordFleetBoxLosesToAPlacementChange` (region changed between read and write: `ErrFleetBoxMoved`, record unlabelled); `TestSetRecordFleetBoxLosesToARecreate` (same host recreated with a new `CreatedAt`); `TestMovedIsSetByABoxToBoxRelabelOnly` (""→`pi-1` false; `pi-1`→`pi-2` true; `pi-2`→`pi-1` stays true; `SetRecordRegion` clears label and time but the record is new in its fleet only if recreated: keep `FleetBoxMoved` as is); `TestSetRecordRegionClearsTheBox`.
- [ ] **Step 2: Run them to see them fail.** `go test ./internal/provision/ -run 'RecordFleetBox|SetRecordFleetBox|SetRecordRegionClears'` → FAIL.
- [ ] **Step 3: Implement** through the record's update scaffold (the path `SetRecordRegion` uses, `provision.go:1093-1139`), the expectation checked inside the mutation.
- [ ] **Step 4: Census.** Add `SetRecordFleetBox` to the typed-writer name table, extend the rejection witnesses, add the overlay and switch the test's selected inventory to it. `go test ./internal/provision/ -run 'RecordFleetBox|SetRecordFleetBox|SetRecordRegion|TestPlan9B8RecordWriteCensus'` → PASS.
- [ ] **Step 5: Commit.**

### Task 2: The console labels at create, behind the activation gate (rules 1, 7, 8, 10)

**Files:** create `internal/console/fleetbox.go`; modify `internal/console/apiinstances.go` (before the record create, ~:2264), `internal/console/apisidecars.go` (the create door), `internal/console/rootfs.go:189-244`, `internal/release/layoutintent.go` (the floor), the store (`AppsPlacedOn`); tests `internal/console/fleetbox_test.go`, `rootfs_test.go`, `apisidecars_test.go`.

**Interfaces (produces):**
- `const release.FleetBoxLabelFloor = "v0.33.0"`.
- `type fleetView struct { Boxes []fleetBoxView; Active, HasSidecars, DeploymentCurrent bool; Load map[string]int }`; `type fleetBoxView struct { Label string; Fresh, Draining, RootfsReady, AtRootfsFloor, AtLabelFloor bool; LastSeen time.Time }`.
- `func (s *Server) loadDeploymentBoxesComplete(ctx context.Context) (boxes []status.Box, complete bool, err error)`: every heartbeat prefix (platform regions, pools, every fleet) through `loadBoxes`, AND-ing each prefix's completeness flag; a skipped or unreadable heartbeat makes it incomplete. Not `systemBoxes`, which drops that flag (`apisystemupdate.go:270-287`).
- `type fleetInventory struct` (the cache in Global Constraints) with `func (s *Server) fleetInventoryFor(ctx context.Context, fleet string) (records []provision.Record, sidecars int, complete bool, err error)`: per placed app, the instance LIST (as `ListRecordsCompleteJudged` reads) and the sidecar LIST (as `ListSidecarRecordsStrict`, `sidecar.go:404`, reads), re-reading only changed ETags; an unreadable record or sidecar makes it incomplete.
- `func (s *Server) loadFleetView(ctx context.Context, fleet string) (fleetView, error)`: the fleet's heartbeats, the deployment listing for (c), and the inventory for `Load` and `HasSidecars`. Anything incomplete leaves `Active` false.
- `func (v fleetView) labelActive() bool`: the Global Constraints gate, including no record failing `movable`.
- `func movable(rec provision.Record) bool`: true only for a record the activator runs and can stop and start elsewhere: no `Addr`, no `Addrs`, and either a rootfs runtime or hibernation not switched off.
- `func (v fleetView) chooseDestination(rootfs bool, exclude string) string`: among boxes that are fresh, not draining, at the label floor (and rootfs-ready at the rootfs floor for a rootfs record), the lowest load, ties by label; "" when none. Independent of whether other boxes are fresh.
- `func (s *Server) lockFleet(fleet string) (unlock func())`: one mutex per fleet, held from `loadFleetView` through the record create.
- Store `AppsPlacedOn(ctx context.Context, placement string) ([]AppRef, error)`.
- Copy: `msgSidecarNeedsSingleBoxFleet(fleet string) string`.

- [ ] **Step 1: Write the failing tests.** `TestCreateOnASingleBoxFleetLeavesNoLabel`; `TestCreateLabelsTheLeastLoadedReadyBox`; `TestCreateSkipsStaleDrainingAndDetachedBoxes`; `TestGateNeedsEveryDeploymentBoxCurrent` (a platform box below the floor: no label); `TestGateClosedForAFleetWithSidecars`; `TestGateClosedForAnUnmanagedRecord` (an `Addr` record; a binary with hibernation off: no labels anywhere in the fleet); `TestGateClosedOnAnIncompleteListing` (through `loadDeploymentBoxesComplete`: a skipped below-floor heartbeat and a capped listing both close the gate); `TestSidecarOnlyAppClosesTheGate`; `TestInventoryRereadsOnlyChangedRecords` (store-call counter: an unchanged second load does zero record GETs); `TestConcurrentCreatesSpreadAcrossBoxes`; `TestSidecarCreateRefusedOnAMultiBoxFleet` (and allowed on a single-box fleet); `TestRootfsAdmissionFollowsTheChosenBox`; `TestCreateOnALabelledFleetCostsOneInventory` (store-call counter: one LIST per placed app, zero record PUTs beyond the create). Existing `rootfs_test.go` and `TestAPIInstanceCreateInheritsFleetPlacement` still pass.
- [ ] **Step 2: Run them to see them fail.** `go test ./internal/console/ -run 'FleetBox|LeastLoaded|SkipsStale|Gate|ConcurrentCreatesSpread|SidecarCreateRefused|RootfsAdmissionFollows|CostsOneInventory'` → FAIL.
- [ ] **Step 3: Implement.** Freshness and readiness reuse `status.BoxStale`, `boxRootfsReady`, `boxAtRootfsFloor` and the join at `rootfs.go:212-238`. The create door stamps the label only when `labelActive()`; a rootfs create on an active fleet with no rootfs-ready destination is refused with today's rootfs refusal.
- [ ] **Step 4: Run them to see them pass,** plus `-run 'Rootfs|FleetPlacement|Sidecar'` → PASS.
- [ ] **Step 5: Commit.**

### Task 3: A fleet box mints only its own records (rules 2, 9)

**Files:** modify `internal/provision/reconcile.go` (`ReconcileConfig`; `inScope` callers :1253, :2182, :2263), `internal/provision/seedreconcile.go:177`, `internal/registry` (Route `Assigned`, column `fleet_assigned`, migration), `internal/host/agent.go:3504` (`provisionTickConfig`); tests in `internal/provision/reconcile_test.go`, `reconcile_lifetime_test.go`, `internal/registry`, `internal/host/host_test.go`.

**Interfaces (produces):** `ReconcileConfig.FleetBox string` (from `resolveFleetIdentity`); `func (cfg ReconcileConfig) ownsRecord(rec Record) bool` (true off a fleet, for an unlabelled record, or when the label is `cfg.FleetBox`); `registry.Route.Assigned string` and `registry.Route.Moved bool` (columns `fleet_assigned`, `fleet_moved`), minted from `rec.FleetBoxAt` and `rec.FleetBoxMoved` on the box's own row and rewritten when they change.

- [ ] **Step 1: Write the failing tests.** `TestFleetBoxMintsOnlyItsOwnRecords`; `TestRelabelledRowIsRemovedNotKept` (lifetimes on and off; copy `TestOutOfScopeValidRecordFollowsTodaysRemoval`); `TestRelabelledSeedIsNotAdopted`; `TestMintedRowCarriesTheAssignment`; `TestProvisionTickConfigCarriesTheFleetBox`.
- [ ] **Step 2: Run them to see them fail.** `go test ./internal/provision/ ./internal/registry/ ./internal/host/ -run 'FleetBoxMints|RelabelledRow|RelabelledSeed|MintedRowCarries|ProvisionTickConfigCarries'` → FAIL.
- [ ] **Step 3: Implement.** `ownsRecord` is checked at every place `inScope` admits a record or keeps a row on a fleet box. A removed row retires its instance through `RetireExcept`; a rootfs entry's workers are stopped by the rootfs worker shutdown at `activator.go:4388` (`:5642` is the standalone-worker exclusion, not this path): add `TestRetiredRowStopsItsWorkers` if no existing test covers a retired rootfs entry with workers.
- [ ] **Step 4: Run them to see them pass,** plus `-run 'Reconcile|Seed|Retire'` → PASS.
- [ ] **Step 5: Commit.**

### Task 4: The start rule (rule 6, #470)

**Files:** modify `internal/activator/backend_exec.go` (`restorePlain` :864, beside `reconcileSeedMarker` at :879, and the fresh-boot branch ~:962); create `internal/activator/startrule.go`; tests `internal/activator/startrule_test.go`, beside `TestExecBackendRestoreWarmCacheIsNotFresh` (:5774).

**Interfaces (produces):**
- `func (b *ExecBackend) reconcileAssignment(rt registry.Route, dbPath string) error`: when `rt.Assigned` is set and the marker `dbPath + ".assigned"` is missing or differs, move the database and its litestream sidecar state (the files `reconcileSeedMarker` would remove) into `<data dir>/.superseded/<host>/<unix nanos>.partial/`, then rename that directory to drop `.partial`. An interrupted move leaves a `.partial` directory, which counts as set aside.
- `func (b *ExecBackend) startAllowed(rt registry.Route, haveLocal, restored bool) error`: the one rule. Returns nil for a kept copy under the current marker or a successful restore; for neither, nil only when `!rt.Moved` and no `.superseded/<host>/` entry exists; otherwise `ErrNothingToRestore`, whose message names the set-aside path (or says the instance has moved and no replica was found). Every start path on a fleet box that would boot without a restored or kept copy calls it.
- The marker records that the local copy belongs to the current assignment. It is written atomically and durably (temp file, fsync, rename, fsync of the directory) when the copy is established: after a successful restore, when a kept copy matches, or when `startAllowed` permits an empty start, before the spawn (controller ruling during the build; a new instance whose first start fails must not refuse forever).

- [ ] **Step 1: Write the failing tests** (fault injection where named). `TestAssignmentChangeSetsTheCopyAside` (files moved, nothing deleted, restore runs, marker updated); `TestSameAssignmentKeepsTheWarmCopy`; `TestUnassignedRouteIgnoresTheRule` (today's behaviour); `TestMissingMarkerSetsAside`; `TestNothingToRestoreRefusesEveryTime` (set aside, no replica: the first wake, a second wake, and a wake through a fresh `ExecBackend` over the same data dir (agent restart) all refuse; no fresh boot); `TestInterruptedSetAsideRefuses` (a `.partial` directory left by a crash: refused); `TestMovedInstanceOnACleanBoxRefusesWithoutReplica`; `TestNewInstanceBootsFresh` (never moved, nothing set aside, no replica: fresh boot, marker written); `TestFailedRestoreLeavesNoMarker`; `TestUnreplicatedTailSurvives`; `TestEveryFreshBootPathConsultsTheRule` (a guard test over the fresh-boot call sites: each one on a fleet box goes through `startAllowed`).
- [ ] **Step 2: Run them to see them fail.** `R=$(mktemp -d /tmp/k.XXXX) && TMPDIR=$R go test ./internal/activator/ -run 'AssignmentChange|SameAssignment|UnassignedRoute|MissingMarker|NothingToRestore|InterruptedSetAside|MovedInstance|NewInstanceBootsFresh|FailedRestoreLeaves|UnreplicatedTail|EveryFreshBootPath'; rm -r $R` → FAIL.
- [ ] **Step 3: Implement.** HA routes keep `restoreHA`, unchanged.
- [ ] **Step 4: Run them to see them pass,** plus `-run 'Assignment|Marker|WarmCache|Seed|Restore'` → PASS.
- [ ] **Step 5: Commit.**

### Task 5: The forward row's box is authoritative when labelled (rule 3)

**Files:** modify `internal/provision/forward.go` (`forwardRowFor` :25, `forwardCurrent` :43), `internal/registry/forward.go` (`putForwardSQL` :260-285, `PutForward` :297, `SetFleetBoxIf` :29, `forwardShape` :93), `internal/edge/edge.go` (`fleetChannelFor` :3223, `fleetProxy`); tests in `internal/provision/forward_test.go`, `internal/registry/forward_test.go`, `fleetbox_if_test.go`, `internal/edge/fleet_route_test.go`.

**Interfaces (produces):** `registry.Route.FleetLabel string` (column `fleet_label`, forward rows only); `PutForward` writes `fleet_label`, and `fleet_box = fleet_label` when the label is set; `SetFleetBoxIf` changes nothing on a row with a label; `func fleetChannelFor(fleet, boxLabel string, authoritative bool, hub *TunnelHub) string` (no fallback when `authoritative`).

- [ ] **Step 1: Write the failing tests.** `TestForwardRowCarriesTheLabel`; `TestQuietPassWritesNothingForABoundUnlabelledRow` (write counter over three passes: zero writes after the first); `TestPutForwardWritesTheLabelAsFleetBox`; `TestBindingDoesNotOverrideALabel`; `TestBindingStillBindsUnlabelledRows`; `TestLabelledForwardDoesNotFallBack` (row labelled `pi-2`, only `pi-1` connected: 503 with `Retry-After`); `TestUnlabelledForwardStillFallsBack`. Update `TestForwardShapeClassesEveryField`.
- [ ] **Step 2: Run them to see them fail.** `go test ./internal/provision/ ./internal/registry/ ./internal/edge/ -run 'ForwardRowCarries|QuietPass|PutForwardWritesTheLabel|BindingDoesNotOverride|BindingStillBinds|LabelledForward|UnlabelledForward|ForwardShape'` → FAIL.
- [ ] **Step 3: Implement.** `forwardCurrent` compares `FleetLabel`, and compares `FleetBox` only when the wanted row has a label.
- [ ] **Step 4: Run them to see them pass,** plus `-run 'Forward|FleetRoute|FleetBox'` → PASS.
- [ ] **Step 5: Commit.**

### Task 6: The relabel worker, two-step drain, pause and alert (rules 2, 4, 5, 8)

**Files:** create `internal/console/fleetrelabel.go`; modify `internal/console/claim_workers.go`, `cmd/console/main.go`, `internal/console/testdata/claim-routes.txt`, `internal/console/fleets.go` (new drain door; detach doors :544, :1455), `internal/registry/fleets.go` (`draining` column on `fleet_boxes`; `FleetChannelAuth` still admits a draining active box), `fleets.go` at the repo root (the CLI: `carlos fleets drain`, `LABELS PAUSED` in `fleets ls`); tests `internal/console/fleetrelabel_test.go`, `cmd/console/claimworkers_started_test.go`, `internal/registry` fleet tests, `cli_test.go` patterns for the CLI; docs `docs/site/cli.md` (document `fleets drain`, drain refusal and completion, detach after a drain, `LABELS PAUSED`, and revise the existing detach-first advice at :2168 for a leaked key: a box that holds nothing can be detached at once; otherwise drain first, which needs the box's current token, then detach and rotate. Rotating first would cut the box off before it can see the drain).

**Interfaces (produces):** worker `FleetRelabel` every 5 minutes, started like `StartRunSweep`; `func (s *Server) fleetRelabelPass(ctx context.Context) error`; `func (s *Server) relabelFleet(ctx context.Context, fleet string, v fleetView) (moved int, err error)`; `func (s *Server) drainBox(ctx context.Context, fleet, label string) (stuck []string, err error)`; `func drainDone(hb status.Box, drainingSince time.Time) bool` (the drain rule: `hb` composed after `drainingSince`, no routes for the fleet, `LeasesHeld == 0`, `ReplicationFailures == 0`), the only check both detach doors make for any box that holds or held labelled records, with no exception for a silent box; `status.Box.LeasesHeld int` (`json:"leases_held"`) and `status.Box.ReplicationFailures int` (`json:"replication_failures"`), filled by the box when it composes the heartbeat: held leases from the activator, and failed final replications from a durable record the activator writes under its data dir when a final sync fails (`activator.go:4877`, `lease.go:557`) and clears when a later replication of that host succeeds; the drain also refuses a record failing `movable`, naming the app; `fleet_boxes.draining_since` (timestamp; null when not draining); `const fleetBoxLostAfter = lease.LeaseTTL + 5*time.Minute`; copy `msgDrainStrandsApps(fleet, label string, apps []string) string`, `msgDetachNotDrained(fleet, label string) string`.

Per fleet, per pass: if a labelled fleet has a box below the floor, log the alert and skip it (paused). Else if `labelActive()`: label each unlabelled record to the box its binding names (`fleets/<f>/bindings/<host>.json`) when that box is a valid destination; an existing record with no such binding stays unlabelled this pass (never `chooseDestination`: that would let a clean box boot it empty); records created after activation are labelled at create (Task 2); move each record whose box is lost to `chooseDestination(rootfs, lost)`; move each record of a draining box likewise. All writes use `SetRecordFleetBox` with the expectation read in this pass; `ErrFleetBoxMoved` is skipped until the next pass. Truncated or skipped records make the pass write nothing for that fleet.

- [ ] **Step 1: Write the failing tests.** `TestFirstLabellingFollowsBindings` (three running records, bindings on `pi-1`, `pi-1`, `pi-2`: labelled the same; nothing moves); `TestRelabelPassLeavesAnUngatedFleetAlone`; `TestLostBoxMovesToTheSurvivor` (two-box fleet, `pi-1` silent 21 minutes: all its records to `pi-2`; 19 minutes: nothing); `TestRelabelLosesToAPlacementChange`; `TestBelowFloorBoxPausesAndAlerts`; `TestDrainMovesEverythingOrNothing` (one record with no destination: refused naming the app, nothing written); `TestDrainingBoxKeepsFleetAccess` (`FleetChannelAuth` still lists it); `TestDrainDoneNeedsAPostDrainHeartbeat` (an empty heartbeat composed before `draining_since`: not done); `TestDrainDoneNeedsNoLeases` (no routes but one lease held: not done); `TestDrainDoneNeedsNoFailedReplication` (fault injection: the final sync fails but the lease is released; the box reports 1; not done; a later successful replication clears it); `TestSilentBoxCannotBeDetached` (a box silent 21 minutes whose records moved: detach refused at both doors); `TestFirstLabellingSkipsAnUnboundRecord` (no binding: stays unlabelled; a clean box never gets it); `TestDrainRefusesAnUnmanagedRecord`; `TestBothDetachDoorsUseDrainDone` (API and page); `TestHeartbeatCountsHeldLeases` (in `internal/host` or `internal/status`: a box holding two leases reports 2, after release 0); `TestIdlePassCostsTheBudget` (store-call counter for an idle labelled fleet: per the Global Constraints); `TestEveryRegisteredClaimWorkerIsStarted` with `FleetRelabel`; CLI tests for `carlos fleets drain` and the `LABELS PAUSED` column.
- [ ] **Step 2: Run them to see them fail.** `go test ./internal/console/ ./internal/registry/ ./cmd/console/ . -run 'FirstLabelling|RelabelPass|LostBox|RelabelLoses|BelowFloor|Drain|Detach|IdlePass|ClaimWorker|FleetsDrain|LabelsPaused'` → FAIL.
- [ ] **Step 3: Implement.** Log one line per moved record (host, from, to, reason).
- [ ] **Step 4: Run them to see them pass.** Same command → PASS.
- [ ] **Step 5: Commit.**

### Task 7: A real two-box fleet test

**Files:** create `internal/host/fleettwobox_e2e_test.go` with its own fixture (borrowing from `newE2EWorld`, `internal/host/movesoffline_e2e_test.go:215`), plus the smallest production seams it needs.

**Fixture requirements:** one fake S3 (`leasetest.NewS3Server`) holding one shared fleet data bucket; two real `ExecBackend`s with their own data directories and their own lease identities (`pi-1`, `pi-2`). The lease's owner is process-global today (`internal/lease/self.go`), so add an injectable identity used when set, defaulting to `lease.CurrentSelf()` in production, and a test that production wiring still uses the default. A short lease TTL set by the fixture (seconds, not 15 minutes) for deterministic expiry. The console pass is reached through an exported method `func (s *Server) RunFleetRelabelPass(ctx context.Context, now time.Time) error` (the worker calls it with `time.Now()`). A "partitioned" box: its lease keeps renewing while its record reads fail.

- [ ] **Step 1: Write the test** `TestTwoBoxFleetEndToEnd_Real`: (1) two instances land one per box, with forward rows naming them; (2) each box mints only its own and each lock names its box; (3) `a` on `pi-1` writes `1`; `pi-1` is partitioned: the relabel moves `a` to `pi-2`, which waits while `pi-1` renews; heal the partition: `pi-1` reads the relabel, drops the row, releases; `pi-2` restores, reads `1`, writes `2`; (4) drain `pi-2`: `a` moves to `pi-1`, which sets its old copy aside, restores and reads `2`; (5) a first-labelling run over a fleet started unlabelled moves nothing and loses nothing; (6) stopped renewal: `pi-1`'s agent is stopped without releasing, its records move, and `pi-2` takes the lease after it expires (short TTL), restores and serves.
- [ ] **Step 2: Run it.** `R=$(mktemp -d /tmp/k.XXXX) && TMPDIR=$R go test ./internal/host/ -run TestTwoBoxFleetEndToEnd_Real -v; rm -r $R` → PASS. A failure is fixed in the code, not the test.
- [ ] **Step 3: Commit.**

### Task 8: Census, copy, review, merge

- [ ] **Step 1:** `go test ./internal/provision/ -run TestPlan14RootReadCensus`; on failure, AGENTS.md "The census" (`make census-card`, CLAIMS, `make census-propose NAME=<branch>`); include the three new route columns (`fleet_assigned`, `fleet_moved`, `fleet_label`) and the `fleet_boxes.draining` and `draining_since` columns, and the heartbeat fields `leases_held` and `replication_failures`. The reviewer decides; record on #280.
- [ ] **Step 2:** Luna copy pass on the drain, detach and sidecar refusals, the `LABELS PAUSED` state and the drain help text; apply verbatim.
- [ ] **Step 3:** Whole-branch Astra review from `docs/superpowers/reviews/REVIEW-BRIEF-TEMPLATE.md`, round 1 of 3, with this plan's Review Focus; name Tasks 3, 4 and 6 as production storage and removal.
- [ ] **Step 4:** CI green on the tip; merge with `amadan branch merge carlos/platform <branch> -squash` on Paul's go.

### Task 9: Prove it on dev

Live action, needs Paul's go with the scoped plan: account dev (kass), eu-west-1, one extra t4g.small fleet box `box-2` added to r10r and bootstrapped like box-1, for about two hours, then drained, detached and terminated. Cost about $0.05.

- [ ] **Step 1:** After v0.33.0 or later is on every dev box and the dev console, add `box-2`; within one pass, `shop` and `railsdemo` are labelled to `box-1` (their binding) and nothing moves.
- [ ] **Step 2:** Create a throwaway app on r10r: it lands on `box-2`; its public URL serves from it.
- [ ] **Step 3:** `carlos fleets drain r10r box-2`: the app moves to `box-1` and serves; detach then succeeds; terminate `box-2`.
- [ ] **Step 4:** Post results on #457; close #470.

---

## Round 1 dispositions (`CODEX-FINDINGS-MANAGED-FLEETS-1B-PLAN-R1.md`)

| # | Sev | Finding | Disposition |
|---|---|---|---|
| 1 | P1 | Purge can destroy the only surviving writes | Accepted. Task 4 sets aside, never deletes; refuses on no replica; fresh boot only for a new instance; marker written atomically after success; tests for tail, absent replica, failed restore. First labelling follows bindings (Task 6) so it moves nothing. |
| 2 | P1 | Floor misses hub, writers and later boxes | Accepted with Paul's ruling "gate and alert" (spec rule 8): the gate covers every deployment box and the console; a below-floor box in a labelled fleet pauses relabelling and alerts. Fail-closed region encoding was offered and declined. |
| 3 | P1 | Detach revokes before drain | Accepted: two-step drain (spec rule 5); draining boxes keep fleet access; detach refused until drained and empty (Task 6). |
| 4 | P1 | Freshness gate blocks lost-box failover | Accepted: activation (`labelActive`) separated from destination choice (`chooseDestination`), which needs only one eligible survivor (Tasks 2, 6). |
| 5 | P1 | `fleetChannelFor` falls back past the label | Accepted: `authoritative` parameter; labelled rows never fall back (Task 5). |
| 6 | P1 | Sidecars unimplemented; worker shutdown unproven | Sidecars: cut (spec rule 10); fleets with sidecars are not labelled and new sidecars are refused on multi-box fleets (Task 2). Workers: Task 3 names `StopRetired`'s worker path and adds a test if none covers it. |
| 7 | P1 | Old-label-only CAS can label across fleets | Accepted: `FleetBoxExpect{Region, Label, CreatedAt}` checked inside every retry (Task 1); race tests in Tasks 1 and 6. |
| 8 | P2 | Unconditional `FleetBox` compare rewrites forever | Accepted: compare `FleetLabel`, and `FleetBox` only when labelled; write-counter test (Task 5). |
| 9 | P2 | Task 7 harness needs extensions | Accepted: shared bucket, per-box lease identity seam, short TTL, injected clock, partition (Task 7). Declined: disk-backed test roots for activator/host e2e; they need `/tmp/k` for the Unix socket path limit (memory "Gate tmp exec wrapper"). |
| 10 | P2 | Request budgets and counting tests | Accepted: budgets in Global Constraints; counting tests in Tasks 2 and 6; one inventory per pass; incomplete listings write nothing. |
| 11 | P2 | Census name table and selected inventory | Accepted: Task 1 Step 4; Task 8 Step 1 adds the new columns. |

## Round 2 dispositions (`CODEX-FINDINGS-MANAGED-FLEETS-1B-PLAN-R2.md`)

Stopping rule 2 triggered on two families (restore, drain completion). Paul chose: one rule each, enforced in one place, with fault-injection tests.

| # | Sev | Finding | Disposition |
|---|---|---|---|
| 1 | P1 | A second wake boots empty after a refusal | Accepted: the start rule (`startAllowed`, Task 4) decides from the record's `FleetBoxMoved` flag and the presence of any set-aside copy, so refusal persists across wakes and restarts; `.partial` counts as set aside; a moved instance on a clean box refuses without a replica; guard test over every fresh-boot path. |
| 2 | P1 | Empty heartbeat does not prove drain completion | Accepted: the drain rule (`drainDone`, Task 6): a heartbeat composed after `draining_since` with no fleet routes and `LeasesHeld == 0`; leases are released only after the stop is proven and the final replication ran. Both detach doors use it. |
| 3 | P2 | System-status listing drops completeness | Accepted: `loadDeploymentBoxesComplete` (Task 2) with tests through it. |
| 4 | P2 | Inventory cannot see sidecars; wrong worker line | Accepted: sidecar LIST in `fleetInventoryFor`; sidecar-only app test; worker reference corrected to `activator.go:4388`. |
| 5 | P2 | Idle budget contradicts the readers | Accepted: the inventory cache re-reads only changed ETags; budget restated; cold and unchanged passes tested separately. |
| 6 | P2 | Fixture seam, expiry case, scratch path | Accepted: exported `RunFleetRelabelPass`; stopped-renewal expiry case; owned short temp roots (`mktemp -d /tmp/k.XXXX`, removed), since socket paths rule out the longer `$TMPDIR`. |
| 7 | P2 | CLI docs | Accepted: `docs/site/cli.md` in Task 6, including the revised leaked-key advice. |

## Round 3 dispositions (`CODEX-FINDINGS-MANAGED-FLEETS-1B-PLAN-R3.md`)

Paul: skip a fourth round, apply the refusals, build subagent-driven with Astra on Tasks 3, 4, 6 and the whole branch.

| # | Sev | Finding | Disposition |
|---|---|---|---|
| 1 | P1 | First labelling can boot an existing instance empty | Accepted (refusal): existing records are labelled only to the box their binding names; unbound ones stay unlabelled (Task 6; spec rule 6). |
| 2 | P1 | Lost-box detach exception | Accepted (refusal): exception removed; detach always needs `drainDone` (Task 6; spec rule 5). |
| 3 | P1 | Zero leases does not prove final replication | Accepted: `ReplicationFailures` from a durable record of failed final syncs; `drainDone` requires zero; fault-injection test (Task 6). |
| 4 | P1 | Unmanaged process shapes | Accepted (refusal): `movable(rec)`; fleets with any unmovable record are not labelled; drains refuse them (Tasks 2, 6; spec rule 11). |
| 5 | P2 | Lifetime freshness and read counts | Accepted: lifetime slots re-read every pass, counted; mutation re-reads and retries counted (Global Constraints). |
| 6 | P2 | Scratch under /tmp | Declined with reason: socket paths exceed 107 bytes under `/var/tmp` (gate recipe); kept to a tiny owned `/tmp/k.XXXX`, removed after each run. |
| 7 | P2 | Rotate-then-drain advice | Accepted: drain first, then detach and rotate (Task 6 docs). |
| P3 | P3 | Census checklist columns | Accepted: Task 8 lists every new column and heartbeat field. |
