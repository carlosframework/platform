**Verdict: NOT READY.** One P1, with a single cause: the floor constant names a release that was already cut without this branch. Everything else I checked holds.

## Findings

### P1-1. `ProcessSizesFloor` is `v0.55.0`, which is already tagged without #1743 (Task 12)

- **Problem:** the floor must be the first release that carries this branch, and `v0.55.0` does not.
- **Evidence:** `internal/release/layoutintent.go:461` sets `ProcessSizesFloor = "v0.55.0"`. The `v0.55.0` tag points at `4b5be69ef`, the merge base (`git describe --tags 4b5be69ef` prints `v0.55.0`). The constant's own comment says to re-pin if another release is cut first.
- **Failure scenario:**
  - A box on `v0.55.0` passes `atProcessSizesFloor`, so the door and the destination gate accept it. It ignores `process_sizes` and starts the worker in the copy's slice.
  - After first use, `replicaFloorJudge` still lets the platform be published at `v0.55.0`. Root and agent on that build do not read worker slices in their host-empty proofs, so a copy can be reported empty while a capped worker runs (spec §4, anti-goal 2).
  - PZ-33 and the docs tell the operator to promote a console "of v0.55.0 or later", which every box refuses, because the `v0.55.0` console lacks the capability string.
- **Fix:** re-pin to the release that will carry the branch (`v0.56.0` today), in the same commit as:
  - `TestProcessSizesFloorIsPinned` and `psFloorWant` in `internal/release/consolefloor_processsizes_test.go`;
  - the `psfC12`, `psfC18` and `psfC49` literals in `internal/console/processfloor_test.go:31-37`;
  - copy record rows PZ-29 and PZ-31 and its lines 56 and 100;
  - `docs/site/cli.md:283,285` and `docs/site/rootfs.md:66`;
  - the census claims line.
- **Guard:** add a test that fails when the floor's tag exists and is not a descendant of the commit that adds `ProcessSizesFloor`.
- **Fault family:** version pin against a moving release line (item 5, interaction with main).
- **Cut or refuse:** neither removes it; the re-pin does.

### P2-1. A re-sign can confirm `repaired` for a revision that lacks the wanted sizes (Task 15)

- **Problem:** when the bucket object is present but does not verify, the observation is the empty event before the recorded policy is compared with the table. The pass then publishes the recorded revision and confirms it unconditionally.
- **Evidence:** `internal/console/processsizeresign.go:99-100` returns `psEvent{}` for `bucket == nil`. `internal/console/apipolicy.go:1287-1290` calls `confirmPublished` after the same-revision publish for any tracked app.
- **Failure scenario:** the state is `dropped` or `repair-pending` because the recorded policy lacks `sidekiq` (a GET detected it, or an earlier repair failed at its record). The object is unverifiable on a sole or already-touched holding. The pass publishes the recorded revision without the size and the state becomes `repaired`. `apps show` says "republished at revision N" while workers run shared, until the next pass (12 h) detects it again with a new detection time.
- **Fix:** compare recorded with the table even when the bucket does not verify, or have the same-revision path pass `psPublishFailed` unless the recorded policy carries the table's set.
- **Fault family:** publication evidence (`psPublished` must carry the table's set).
- **Likelihood:** narrow; it needs an unverifiable object during an open incident.

### P3 (follow-up list)

- **No propagation bump on two publishes.** The door's owed republish (`processSizeSettled`, `apiprocesssize.go:424`) and the pass's repair (`republishProcessSizes`, `processsizeresign.go:449`) publish changed content without `bumpSerial`, so boxes pick it up at the hourly pass. The door's ordinary write bumps at `apiprocesssize.go:317`.
- **Plan table names the wrong test for the restart.** `TestFailedPutThenClearThenRestart` has no restart; that leg is `TestResignAfterAFailedFloorPutAndARestart` (ruling C13).

## What I checked, by brief item

1. **Disposition table:** below.
2. **Plain case:** no deviation found. Both goldens pass (`TestUncappedWorkerStartIsByteIdentical`, `TestOrdinaryWorkerStopIsByteIdentical`), and the policy write, re-sign, registry column and agent launch take the old path when untracked. What a plain app does gain:
   - Local reads: the tracked marker, in the policy-row statement and on the GET; the obligation, at the top of each re-sign pass and in the floor judge; one `ReadDir` of the parent slice in each proof and in `/size`; two `lstat` per worker start or stop.
   - A behaviour change: `/sweep` now fails while any start is in flight, for every start verb, not only capped workers. I take that as Paul's Review B ruling.
3. **Root and egress:** holds.
   - A worker slice is bounded by web's read-back and is empty when web is unreadable or owes a change.
   - `worker_memory_max` is admitted only for a rootfs worker start, must be a fleet size, and passes the fleet gate before any write.
   - Proofs read both paths from the decoded instance ID.
   - Teardown needs the unit hold and the copy lock; a capped start holds both.
4. **Console:** holds apart from P2-1.
   - The door's transaction is one `BeginTx` covering the table row, marker, audit, state compare-and-set and revision.
   - Every state write is a compare-and-set on a stored read.
   - Only `confirmPublished` builds `psPublished`; only `nextProcessSizePublication` assigns a state.
   - Lock order is app, name, fleet; `lockAppNames` is the same mutex as `policyLock`.
   - PZ-59 queues before refusing. A confirmed-absent row is not in the candidate query, so its entry survives to adoption.
5. **Main's 49 commits:** P1-1. Nothing else found.
6. **Signing allowlist:** confirmed. Both new `apppolicy.Sign` calls run under the app's policy lock, directly after a `policyAttempt` on the holding, and publish through `publishPolicy`.
7. **Copy:** `TestApprovedProcessSizesCopy` passes. Every PZ id in code has a record row. The gate checks record to code only.

**Not reviewed in depth:** `internal/host` (claim stop, offline moves, metrics, size status), the CLI files, the root-runner log.

**Tests run:** every test named below, plus the capped-start set and the release floor tests. All pass. No full suites.

## Disposition table, row by row

| Row | Tests exist | Check what the row says |
|---|---|---|
| Astra P1-1, Fable P2-3 (first-use obligation) | Yes: `TestFloorObligationIsDeploymentWide`, `TestFirstSetWaitsForTheFloor`, `TestFailedPutThenClearThenRestart`, `TestResignEnsuresTheFloorFirst`, `TestDowngradeBeforeAndAfterConfirmation` | Yes, with one naming gap: the restart leg is in `TestResignAfterAFailedFloorPutAndARestart` |
| Astra P1-2, Fable P2-1 (total matrix) | Yes: `TestNextProcessSizePublicationIsTotal` (72 cells), `TestResignRepairsABucketOnlyDrop`, `TestBucketOnlyRepairLosesItsSwap` | Yes. The first asserts `repair-pending` is stored before the publish and no audit row; the second keeps the first detection time |
| Astra P1-3, Fable P2-1 (GET overwrites) | Yes: `TestGetDoesNotOverwriteAConfirmedRepair` | Yes: a real GET is parked, the pass repairs at 3, the GET loses its swap and answers `repaired` |
| Astra P1-4, Fable P1-1 (guard) | Yes: `TestSliceGuard`, `TestSliceGuardClassifiesRealSites`, `TestSliceGuardHasNoPending`, `TestSliceGuardCatchesANewCopyOnlyProof` | Yes: passes on the production tree; the two root-generation sites, `rootfsView`, `observe` and `ClaimUnits.Stop` are pinned; the negative fixture runs apart |
| Astra P1-5 (task order) | Yes: `TestSizedCreateOnASingleBoxFleet`, `…MarksTheBox`, `…OnALargerFleet`, `…OwnLines` | Yes for the instance create with lifetimes off and on. I did not open `…OwnLines` to confirm the claim create |
| Astra P1-6 (census in Task 7) | Process row; `process_formation_1743_census_test.go` and the overlay are present | Not a test claim. I did not run the provision suite |
| Astra P2 (audit outlives a failed write) | Yes: `TestProcessSizeRecordFailureLeavesNothing`, `TestRepairRecordFailureLeavesNoAudit` | Yes for the door and the pass's repair. A policy PUT's PZ-28 and PZ-38 rows are still written before signing, outside the transaction, per ruling C16 |
| Fable P2-2 (seed, import, label, race) | Yes: `TestSizedSeedAndImportRefused`, `TestSizedCreateMarksTheBox`, `TestCreateRacingTheDoor` | Yes. The seed test drives `createSeedRecord` (replica, import, file) on one and two boxes; the race test runs both orders on the app lock |
| P3s taken | No test named | `TestEnsureFloorFollowsTheObligation` covers no repeated floor PUT; the rest is plan text |
