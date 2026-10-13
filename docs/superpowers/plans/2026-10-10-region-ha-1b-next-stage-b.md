# Region HA 1b-next Stage B: Relocation Wired Into the Claim Assembly Implementation Plan (rev 5.4.1)

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Bind stage A's relocation (the claim transitions, the worker, the participant, the release effects) to the box assembly as main now has it after claim Plans 5, 6b, 8/8b, 9 and 11 and moves Plans 1 to 5, so that with `CARLOS_HOST_CLAIM`, `CARLOS_MOVES_PHASE1` and `CARLOS_REGION_HA` all on a box releases, builds, installs, probes, stops its probe and completes a relocation; and keep every flag off, so nothing changes until the rollout checklist is walked.

**Architecture:** Stage B replaces the gated Tasks 8a, 8b, 8c, 9 and 10 of `2026-10-07-region-ha-1b-next-relocation.md` (rev 19, lines 11793 to 13557) and absorbs its Task 11. Every task builds on main's types: `ClaimOwnerDispatch.Relocation`, `ClaimRelocationOwners`, `RegisterProductionClaimRelocationSource`, `StopWriters`, `ClaimAssembly.WritersStopped`, `CollectWritersStopped`, `RelocationReleaseReceipts`, `QueueRelocationRelease`, `Policy.WithRefusals` and `PolicyRefusal`. The participation controller is main's (`productionClaimLocal`), the install's authority is main's WorkSource, P's opening publishes through main's prepared-publication contract, root reads relocation's attempts with region HA on, and a passed probe is stopped with root's receipt before the serving CAS, its participation discharged by that receipt (C10) and the first serving wake handed over from it (N6). Seven tasks, in order, each compiling and passing its own tests at its own commit: 8a the participation and release providers with the claim's probe-stop primitives, 8b O2′ and P's build from an empty target, 8c the local install, 8d the relocation owner set and root's attempt reader, 9 the probe stop, C10, N6 and the hold release, 10 the pass behind the flags with the rollout checklist, 11 the merge gate. Every open ask on amadan #236 and every claim or moves ask this plan raises is a dependency with a named fallback or an explicit activation gate, never an assumption.

**Tech Stack:** Go 1.26, module `github.com/carlosframework/platform`; `release.Store`; `hostclaim`, `hostactors`, `hostfence`, `hostguard`, `hostexec`, `hostbox`, `hostrelocate`, `hostfiles`, `genselect`, `moves`, `lease`, `activator`, `registry`, `appconfig`, `edgesfile`, `instancekey`, `release`.

**Spec:** `docs/superpowers/specs/2026-10-04-region-ha-box-placement-design.md` (rev 5.4 with §24): §5.3, §5.8, §6, §8. The 1b-next plan's rulings 1 to 27 stand; this plan's rulings continue the numbering at 28. Claim Plan 11 (`docs/superpowers/plans/2026-10-09-host-lifecycle-claim-11-region-ha-integration.md` on `origin/design-replica-ownership`, "Region HA integration and rollout", items 1 to 7) and the #236 answers (R1 to R10, C1 to C5, M1 to M3, J2, J3) are the contracts. Rev 5.3's code was compiled and run on this branch at b9a753f0 with `internal/instancekey` from `instance-key-build` Task 1 as built (e8487c3a; its API is unchanged since); file:line cites are to this branch.

**Rev 5 in one paragraph.** Rev 5 is the build-ready consolidation of rev 4.2 against the pre-flight scan (`.superpowers/sdd/2026-10-10-region-ha-1b-next-stage-b/preflight-scan.md`, K1 to K25 and D1 to D9). Every task's code was written out, compiled and run task by task in a throwaway copy, and each task's text below is generated from its own commit there: its Files, its tests, its `-run` filter and its `git add` match its code. No task depends on a later task. Nothing in a task refers to a revision section; the revision layers (rev 2 to 4.2) are folded into the tasks, and their disposition tables are kept below as history. Every test has a body that asserts behaviour, and every function has its body. C10 is committed in Task 9 as region HA code behind the activation gate. Four promised tests are withdrawn with reasons (R5-2, R5-4), and one rev 1 change is withdrawn (R5-1); they are listed under "Unresolved in rev 5".

**Rev 5.1 in one paragraph.** Astra's round 6 on rev 5 found four P2s and no P1, accepted R5-1, R5-3 (with Task 10b mandatory before activation) and R5-4, and judged R5-2's replacement coverage insufficient for a successor relocation. Rev 5.1 fixes each finding the way the review directs: the probe stop's activator fence is owned and checked under the activator's lock (findings 1 and 2, rulings 75 and 76), a successor cannot start from a box that has not discharged its completed relocation (finding 3, ruling 77), and the landing conversion runs under the worker's own checks (finding 4, ruling 78). Task 10b is named and mandatory before activation (ruling 79). Every task was rebuilt and rerun in order (the record below).

**Rev 5.2 in one paragraph.** Astra's round 7 closed round 6's findings 1, 2 and 4 and left finding 3 with two P2s. Rev 5.2 fixes both. The completed relocation is finished from the claim's record on every pass, never from the row, with the mark last and every step idempotent (ruling 80). The discharge barrier is one function that both the shared `StartGuard` and the relocation start guard call, so a successor move, delete, purge or placement waits for it exactly as a relocation does (ruling 81; named change N13, claim ask C12). Every task was rebuilt and rerun in order.

**Rev 5.3 in one paragraph.** Astra's round 8 closed round 7's findings and left one P2: with `CARLOS_REGION_HA` off after a failed mark, no runtime finished the completion and the barrier stayed. Ruling 82 (binding) makes the completion pass run whenever claim mode is on. With region HA off, or the relocation owners not bound, the agent runs a completion-only runtime that finishes a relocation already completed on the box and does nothing else. The operator path for a box that can never run its pass is the existing loss path, documented in the checklist (item 19). Only Task 10 changed; every task was rebuilt and rerun in order.

---

## Rev 5.4.1: Astra round 1 on Task 10b

| # | Finding | Fix in rev 5.4.1 | Where |
|---|---|---|---|
| 1 (P2) | A source whose fence closed but whose next reconcile ran after `ToInstalling` had advanced `holder.stamp` was refused by `EmptyInstallationCensus.CheckLocal` (it looks for the target's stamp on the source, `ErrTypedInventory`) before `holdOnly`, so its row stayed `ready` for good. The tests stubbed `CheckLocal`. | Ruling (Astra, binding): the hold-only path checks the source's own existing installation, never the target's stamp, and grants nothing. `Reconciler.CheckHeld` replaces `CheckLocal` on the hold-only path; `EmptyInstallationCensus.CheckHeld` reads the row and its installation's inventory at the row's own stamp (this box, this enrollment, the route entry naming the row's owner and identity); `ReconcileAdapter.Install` sets it from its census; nil, a missing or a contradicting inventory refuses. Tests through the real adapter, census and provision pass, with the first post-fence reconcile delayed to `installing`: `TestReconcileHoldsTheSourceWhenItsFirstPassAfterTheFenceIsAtInstalling`, `TestCensusCheckHeldRefusesAContradictingOrMissingSourceInventory`; mutation-checked (the task's record). | 10b (decision 6) |

## Rev 5.4: Task 10b written

Task 10b (R5-3, the gate of ruling 79 and checklist item 18) is no longer a stub: its Files, Interfaces, decisions, complete code and test bodies, `-run` filters and commit are written against the branch after c9b51c47, and its code was compiled and its tests run in a throwaway copy (the record in the task). With `CARLOS_REGION_HA` on, the box's reconciler holds the source's row for the op in `relocating` once the host guard's admission fence for the host closes in `releasing`, through the existing `registry.SetHoldIf` under the `hold_op` guard; the completion queues the source's park-local, whose retirement ends the hold; a failover's fenced source is left to its park-local; with the flag off reconcile is main's. No other task changed. The task is written, not landed: the activation gate stands until it lands and its tests pass.

## Rev 5.3: Astra round 8

| # | Finding | Fix in rev 5.3 | Where |
|---|---|---|---|
| 1 (P2) | With `CARLOS_REGION_HA` off after a failed mark, `NewRelocationRuntime` returned nil, completion recovery never ran, and `StartGuard`'s barrier stayed for good. | Ruling 82. `NewRelocationRuntime` returns nil only with claim mode off. With region HA off, or the owners unbound, it is `newCompletionRuntime`: `Finish` (`relocationReleaseHold`: discharge, hold release, owned-fence lift, mark) over the hosts of this box's own registry rows, and no worker, participant or conversion. The agent opens the claim assembly in claim mode (as the claim factory would) and always starts a pass there. Tests: `TestCompletionPassFinishesWithRegionHAOff` (A to B completes, the mark's CAS fails, B restarts with region HA off, and the completion-only runtime lifts and marks so the barrier opens); `TestCompletionPassChangesNothingWithoutACompletion` (no claim, row, journal or fence changes on a box that never completed a relocation, including beside another box's completion); `TestRelocationRuntimeFollowsTheFlags`. Operator path when the box can never run its pass: checklist item 19 (no new console API or CLI). | 10; checklist |

## Rev 5.2: Astra round 7

| # | Finding | Fix in rev 5.2 | Where |
|---|---|---|---|
| 1 (P2) | `relocationReleaseHold` released the hold before the lift and the mark, and the pass found completions only through a row still held, so a failed mark CAS, a lost race or a crash after the release made the retry unreachable, blocked successors for good and could leave admission fenced. | Ruling 80. `RelocationRuntime.finishCompletion` replaces `releaseCompletedHold`: every pass, for every claim whose serving op records a completion on this box that is not yet `Discharged`, it calls `Finish` with that op, reading the claim afresh after the pass's steps. The runtime no longer reads the registry. The order is: while the row is held for the op, discharge (C10), then release the hold; then lift the owned fence; then the mark, last. Every step is idempotent and the record stays unmarked until the end, so a failure or a crash at any point resumes on the next pass. A lift that never ran is retried, and after a restart there is no fence to lift. Test through `RelocationRuntime.once`: `TestRelocatePassFinishesACompletionFromItsRecord`, which covers one pass, a failed discharge, a failed mark CAS (the next pass marks with the row already released), a lift that never ran after the hold went, and a restart after the hold release. Each case ends discharged exactly once, unheld, unfenced, marked, with the barrier open and the op's journals swept. | 9 (comment), 10 |
| 2 (P2) | The barrier was only in `RelocationStartGuard`; a B to C move through `BeginMove` and `StartGuard` could start before B's discharge. | Ruling 81. One function, `hostclaim.completionBarrier(c, fencedSource)`, is called by `RelocationStartGuard` (with a failover's fenced source) and by `StartGuard` (N13), so moves, deletes, purges and placements wait exactly as relocations do. A completion box on `lost` holds nothing. `StartGuard` is claim-owned: the change is one line, named N13, and asked as **C12** on #236. Fallback: relocation stays off until C12 is confirmed (activation gate). Test: `TestMoveSuccessorWaitsForTheCompletedDischarge` (A to B through every real transition; `BeginAdmittedMove` and `BeginDelete` from B refused with the claim unchanged; a lost B holds nothing; after the mark the real move start CAS succeeds). | 8a |

## Rev 5.1: Astra round 6

| # | Finding | Fix in rev 5.1 | Where |
|---|---|---|---|
| 1 (P2) | The probe stop's marker recorded only the session. After a restart it survived while the activator's fence did not, so it could authorize `FenceAndStop` over another operation's lower or equal fence, which completion then lifted. | The fence is owned (ruling 75). The activator gains `FenceAndStopAs(ctx, host, generation, owner)` and `LiftFenceAs(host, generation, owner)`: under the lock that installs, a held fence is the caller's only when `FenceAndStopAs` installed it with that owner at that generation, and anything else is `ErrFenceHeld` with nothing stopped. Fences live only in the activator's process, so a marker that survives a restart matches no fence. `RelocationActivator` is `ProbeWake`, `FenceAndStopAs` and `LiftFenceAs`; plain `FenceAndStop`, `FenceAndStopIfUnfenced` and `LiftFence` are no longer reachable from relocation. Tests: `TestFenceAndStopAsMeetsOnlyItsOwnFence`, `TestAPlainFenceTakesOwnershipAway`, `TestLiftFenceAsLiftsOnlyTheOwnersFence` (activator); `TestRelocationStopProbeAfterARestartNeverTakesAForeignFence` (a restart, then a foreign fence at 5 and at 12: `ErrFenceHeld`, the fence as it was, root not asked, then the stop completes once the other fence goes); `TestRelocationReleaseHoldWaitsForDischarge`'s restart case (the foreign fence is never lifted). | 8a (activator, interface), 9 |
| 2 (P2) | The fence went in before its marker was written; a failed write left every retry at `ErrFenceHeld` with no marker, stuck. | The owner is persisted first (`probe-fence.json`: host, session, owner), then `FenceAndStopAs` is asked. A failed write installs nothing, and the next pass writes it again and proceeds. A retry after the fence went in meets its own fence under the persisted owner. The journal sweep keeps the op's directory until the completion is marked discharged (ruling 76), so the lift always finds the owner. Tests: `TestRelocationStopProbeRetriesAFailedMarkerWrite` (the first write fails: nothing asked of the activator, no fence; the retry persists, fences under that owner and stops), `TestRelocationJournalsOfACompletedOpStayUntilItsDischarge`. | 8a (sweep), 9 |
| 3 (P2) | A to B completes, then B to C starts before B's C10 discharge; B's slot is still the old op's, so main's `Prepare` answers `ErrLost` for the successor for good. R5-2's replacements had no successor test. | Prevented (ruling 77). `CompletedRelocation` gains `Discharged`, set by `hostclaim.MarkCompletedDischarged(op)`. `RelocationStartGuard` refuses (`ErrPendingChore`) while the serving op's completed relocation is undischarged, unless the start is a failover citing the completion box's fence. The target's hold release ends by marking it (ruling 76: discharge, release the hold, lift the owned fence, mark). Tests through the real start CAS: `TestRelocationSuccessorWaitsForTheCompletedDischarge` (hostclaim: A to B through every real transition, then B to C refused for drain and rebalance with the claim unchanged, allowed after the mark, and a failover from a fenced B allowed at once), `TestAParticipantFinishesItsControllerOnceTheOperationIsOver` (hostrelocate: `Worker.Start` refuses the third relocation until the second target's Sweep finished it), `TestRelocationSuccessorStartsOnlyAfterTheTargetsDischarge` (host: the real hold release, refused then succeeding, gating `StartRelocation`). | 8a (claim, sweep), 9 |
| 4 (P2) | `convertFencedLanding` never checked the converting worker's enrollment, status or region. | `hostrelocate.Worker.ConvertLanding` (ruling 78) runs `Worker.self` first, exactly as `Step` does (the roster entry is this box, active, at the enrollment it runs as, in its region, unfenced; else `ErrNotWorker`), then leaves alone a landing whose `to` region is not the worker's. It replaces `Worker.Fence`; `convertFencedLanding` only calls it. Tests: `TestRelocatePassConversionRefusesAnUnauthorizedWorker` (a revoked enrollment, a retired worker, a worker enrolled in another region, a fenced worker: `ErrNotWorker`; a worker of another region: left alone; the claim's ETag unchanged in every case). | 10 |
| R5-3 | Accepted while dormant, on condition that Task 10b is mandatory before activation and checklist item 18 drops "if wired". | Task 10b is named after Task 10 and is a gate in the activation line, the checklist (item 18) and "After this plan" (ruling 79). | 10b |
| R5-2 | Replacement coverage insufficient (finding 3). | The successor case is prevented and tested through the real start transitions (finding 3). The ported lifecycle property stays withdrawn. | 8a, 9 |

## Rev 5: pre-flight scan

Each row is the scan's finding and rev 5's fix, verified in the task-by-task build.

| # | Finding | Fix in rev 5 | Where |
|---|---|---|---|
| K1 **B** | `RelocationEffects.StopProbe` and `EndProbe` (8a) used `hostclaim.ProbeStop` from Task 9. | The claim's probe-stop primitives (`ProbeStop`, `RecordProbeStop`, `probeStopped`, `Probe.At`, `CompletedRelocation`, `JournalCompleted`, `ReadCompletedRelocation`, `ToInstalledAt`, `CompleteRelocation`'s gate and `released_move`) move to Task 8a, their earliest user. | 8a step 3 |
| K2 **B** | `relocationPreflight` (8a) returned `hostrelocate.ErrLaterAttemptUnlaunchable` from 8d. | The participant's patch (`Effects.Preflight`, `Effects.EndProbe`, the gate, the probe-stop branch, `sameInstallation`, `ErrLaterAttemptUnlaunchable`, `CertifiedFor`) moves to 8a. | 8a step 4 |
| K3 **B** | `PreflightKind` was set in 8a with `cfg` and in 8d without. | Set once, in 8a: `PreflightKind: a.relocationPreflight(cfg)`. 8d does not touch it. | 8a step 7 |
| K4 | `relocation_rev2_test.go` was in two tasks' Create lists; `relocationparticipation_linux_test.go` was committed but not listed. | The rev 2 file is gone. Its tests live with their code: the attempt journal, root's reader and the route in 8d's `relocationattempts_test.go`; the install policy in 8c's `relocationinstall_test.go`; the C8 refusal in 8d's `relocationowners_test.go`; the lease region in Task 10. The participation test is in 8a's Files. | 8a, 8c, 8d, 10 |
| K5 **B** | 8d's participant patch and its fake used Task 9's hostclaim symbols. | Resolved by K1 and K2: all of them are 8a's. | 8a |
| K6 **B** | 8d's test called Task 10's `openRelocationStores`. | The lease-region test moves to Task 10, folded into `TestRelocationRuntimeOpensADataBucketStore` (the store opened, the region signed for, the config built). | 10 |
| K7 **B** | `relocationBuildP` had three shapes, and the cited 1b-next body was another function. | One shape, written out in 8b: `func(ctx, o, auth func(context.Context) error) error`, the lease on `LeaseRegion`, P under `moves.GenerationPrefix`, scratch at `relocationBuildDir`, `auth` before the manifest copy, before the database build and before every builder write (`authorityStore`). | 8b step 5 |
| K8 **B** | 8b needed 8c's and 8d's symbols. | Everything 8b's code calls is in 8b or earlier: `relocationActionInstall`, `relocationInstallStamp`, `relocationInstallAuthority`, `relocationInstallLocal`, `relocationActivationReader`, `relocationActivate`, `relocationBuildAuthority` (`relocationinstall.go`, created in 8b); `relocationBuild`, `relocationBuildP`, `authorityStore`, `relocationBuildDir`, `removeRelocationScratch`, `readInstallManifest`, `PreparedFromInstallManifest` (`relocationbuild.go`). | 8b |
| K9 | 8b's O2 text was stale (the presence of an env key as evidence). | 8b is O2′ exactly (instance-key plan rev 3): Produces, Files and the commit message say so; presence is never evidence (ruling 55). | 8b |
| K10 **B** | Rev 4.2's restart test and the `plan9_production_test.go` edits needed C10, which stage B did not commit. | C10 is committed in Task 9 as region HA code behind the activation gate: `claimparticipation_completed.go` and the binding argument at all of `cleanup`'s call sites (`claimparticipation.go`, `claimparticipation_stale.go`, `plan9_production_test.go`). The claim session still confirms it on #236. The tests compile and run unconditionally, and removing C10's call fails them. | 9 step 3 |
| K11 **B** | N6's sixth parameter broke `wireClaimAdmission`'s callers at plan11_fix1_relocation_test.go:29 and :117. | Both pass `nil`, in Task 9. | 9 step 1 |
| K12 | Task 9's Files, test list, filter and `git add` missed rev 3 and rev 4's additions. | Regenerated from Task 9's commit. | 9 |
| K13 | 8a's lists missed `relocationsweep.go`, N9, the census and O5 tests, the sweep test and the property. | Regenerated from 8a's commit; the property is withdrawn (R5-2). | 8a |
| K14 | `TestReleaseNeverReturnsBeforeRootsReceipt` and `TestReleaseAfterARestartRecoversTheRecordedOwner` were named but never written. | Written in 8a's `relocationeffects_test.go`: root fails after the producers closed (the release returns an error with its positions kept, and the retry runs only queue, producers, receipt and complete); and both restarts (new ids, and the same ids in a new process) ask root as the recorded owner's recovery. | 8a |
| K15 | `DischargeCompleted` was in 8a and in Task 9. | Task 9 only, with `RelocationAssemblyConfig.Discharge`. | 9 step 5 |
| K16 **B** | Task 10 called `relocationAssemblyConfig` with six arguments; it took seven. | One signature, called once: `relocationAssemblyConfig(a, providers, stores, reg, act, directory, optDir, discharge)`. | 10 step 5 |
| K17 | N5's site was the call at claimproduction.go:150, outside the gate. | N5 is in `openClaimRelocationOwners` (claimrelocation.go), inside its region HA gate, before `source.Open`. | 10 step 6 |
| K18 **B** | 8d's "complete" `relocationowners.go` held Task 9's `relocationStopProbe` and `relocationReleaseHold`. | Both are Task 9's. | 9 step 5 |
| K19 | The spec expected `ErrFenceHeld` from `FenceAndStop`, which never returns it. | `relocationStopProbe` takes the fence with `FenceAndStopIfUnfenced`: another operation's fence is `ErrFenceHeld`, with nothing asked of root. A repeat of this probe's own stop finds its fence recorded under `relocate/ops/<op>/probe-fence.json` and re-collects with `FenceAndStop` at the same generation. `RelocationActivator` gains `FenceAndStopIfUnfenced`. Ruling 71. Superseded in rev 5.1 by the owned fence (ruling 75). | 9 step 5 |
| K20 | Task 10 step 9's heading was duplicated. | One step. | 10 |
| K21 | The self-review said `MintHeld` is called by 8c and 9. | 8c only. | Self-review |
| K22 | The obligations table cited `releaseDrain.resumed`, which no longer exists. | The row says what holds: main's producers' drain, called at most once per stop by the release (the retry after root's failure resumes at the producers, `TestReleaseNeverReturnsBeforeRootsReceipt`). | Obligations |
| K23 | The IK-1 row left out `SourcePlatform` and `SourceConfig`. | Added, and IK-1 is pinned to `instance-key-build` Task 1 as built (e8487c3a; its API is unchanged since), which rev 5 compiled against. | Open dependencies |
| K24 | `Worker.Relocatable` was named as `relocationRecord`, a different shape. | `relocationRelocatable(dataDir, store)`, an adapter over `relocationRecord`. | 10 step 5 |
| K25 | A blocked stage left `<DataDir>/moves/held-stage/<host>.json`, a host-named file outside the census-opaque set, and root's pass leaves `moves/held-staged/<host>.json`. | Moves ask **M-K25**: classify `moves/held-stage` and `moves/held-staged` as census-opaque, or key the relay by op. Fallback, committed: **N11**, region HA's entry in `claimDataCensus` classifies both directories opaque (`TestCensusInitializesWithAHeldStageRequest`; `TestNoRelocationFileNamesTheHostOutsideItsInstallation` allows exactly them). Ruling 73. | 8c step 5 |
| D1 | Tests with `/* */` bodies. | Every test in the tasks has a body. The four that could not be written as specified are withdrawn (R5-2, R5-4). | all |
| D2 | `TestWorkerBoundsAPassedProbeAwaitingItsStop` ran one scenario twice. | One case at the worker, which sees only "no `probe_stop`"; the two causes are the participant's tests (`TestParticipantEndsNoProbeWithoutItsLease`, `TestParticipantRecordsNoProbeStopWhileRootRefuses`). | 8a |
| D3 | `var _ = registry.IsHold` and `var _ = os.ErrNotExist` kept imports alive. | Gone. | 8b, 8d |
| D4 | `RelocationSource.Open` locked before its nil check. | The nil check comes first. | 8d |
| D5 | Duplicated logic: (a) C10 twice in the document; (b) the install Selection twice; (c) the op-id check twice; (d) the acknowledgement binding check twice; (e) the writer-session receipt scan twice; (f) K20. | (a) C10 once, in Task 9's code; (b) `relocationInstallLocal`; (c) `validOpID`; (d) `RelocationEffects.Acknowledge` only; (e) `writerSessionReceipt`; (f) as K20. | 8a, 8b, 9 |
| D6 | `relocationFence` only called `writerFence`. | Removed; the inputs call `writerFence`. | 8d |
| D7 | No placeholder markers existed. | None to replace. | none |
| D8 | Bodies cited, not given. | Written: `relocationBuildP`, `authorityStore`, `PreparedFromInstallManifest.Verify` (8b); `NewRelocationRuntime` with the worker literal, `Run`, `convertFencedLanding`, `Worker.Fence` (rev 5.1: `Worker.ConvertLanding`), the no-target bound, `edgesfile.LiveSnapshot` (10). Not needed: `relocationAppAdmission`, `localBoxReport` and `hostfloor.Read` served only `Worker.Start`, which the pass never calls; its `Admission` and `Census` refuse (ruling 72). `expectedSecretsFP` is `edgesFileSecretsFP`; `MovesRecordsFrom` exists (movespolicy.go). Every rev 1 test name is written or withdrawn. | 8b, 10 |
| D9 | Typed-nil returns through interfaces. | `relocationLeases` and the files-store wrappers return a nil interface on error. | 10 |
| R5-1 | Rev 1's Task 9 made every `RowHeld` hold-only in `hostbox/reconcile.go`. Stage A's `check` already refuses the executor's reconcile under a relocating claim before any write, and the change broke stage A's `TestReconcileRelocationTargetWithNoLocalRecordIsRefusedBeforeActivation`. | Withdrawn. Reconcile leaves the target's row to its install (`TestReconcileLeavesARelocatingTargetsRowToItsInstall`); after completion and the hold release, reconcile keeps the row ready under the same ownership (`TestReconcileAdapterClearsTheHoldAfterCompletion`). Ruling 31 is corrected. | 9 |
| R5-2 | Rev 3's ported 200-seed lifecycle property (ruling 63) needs main's participation owner to open controllers under a test clock and to replay root's stops, beyond any seam main has. | Withdrawn and replaced by deterministic tests of region HA's parts: C10 (`TestRelocationCompletionDischargesParticipationWithoutRestart`, `TestRelocationRestartAfterServingCASRecoversParticipation`, `TestRelocationRestartDischargeSurvivesAFailedClaimRead`, each failing with C10's call removed), `sameInstallation` (`TestParticipantRecordsItsReceiptAfterAnEffectWroteTheClaim`, `TestRelocationInstallRecordsItsReceiptThroughParticipantStep`), retired stamps (`TestRelocationEnsureLocalRefusesARetiredStamp`, `TestRelocationBuildActivatesTheGuardFromAnEmptyTarget`), and C6's first outcome (`TestRelocationAcknowledgesThroughMainsParticipation`, the op ending without the box). **Unresolved: needs acceptance.** | 8a to 9 |
| R5-3 | `Reconciler.FenceClosed` and `HoldRow` are never set in production. Stage A's comment says Task 10 sets them; no stage B revision did. | Rev 5 leaves them unset, so reconcile under a relocating claim is main's `Serving` path: refused, every row unchanged. The source's row is not held during `releasing`. **Unresolved: needs a decision**, and `registry.SetClaimHold` sets only `hold_op`, not the status the edge reads. Rollout gate (checklist item 18). | 10 |
| R5-4 | `TestRelocationFromAnEmptyTargetToTheServingWake` (two boxes, a real probe through the activator, the serving request) and rev 4's harness tests 1 and 2 need a two-box harness and an exported activator test service that do not exist. | Withdrawn from the tasks. Every hop is an integration test over the real code: the build from an empty box (8b), the install through the production census (8c), the probe admission and P's marker through the claim's wake runtime (8d), the probe stop, C10 and N6 over main's participation owner and the guard (9), one pass per host (10). The two-box run is checklist item 12 and Task 11's joint round. **Unresolved.** | 9, 10, 11 |
| R5-11 | `TestRootLaunchesLaterRelocationAttempts` (rev 3) was written against C11's patch, which is not stage B's. | It is C11's test and goes with the ask; stage B tests its side: the reader's later-attempt start (`TestRootReadsTheRelocationAttemptJournal`) and no attempt made until C11 (`TestParticipantFailsAProbeRootCannotRelaunch`). | 8a, 8d |
| R5-5 | Main's participation owner opens its controllers with locks under `/run/carlos` and the update-floor check, so no test could open one through `Prepare`. | **N12**, a test seam: `productionClaimLocal.lockRoot` puts both locks under a test directory and skips the floor check (main's floor tests cover it). Production is unchanged (empty). | 8a step 5 |
| R5-6 | The release-verification hook took the concrete `StopReceiptReleases`. | `relocationBeforeAdmission` takes `hostclaim.ReleaseAuthority`. | 8d |
| R5-7 | The install read `release.OptDir()` and called the held render and stage directly. | `RelocationAssemblyConfig.OptDir` (filled from the claim runtime resources), and two unexported seams (`render`, `materialize`; nil is production's). | 8c |
| R5-8 | The live edges read was the console's. | Moved unchanged to `internal/edgesfile` (`ReadSnapshot`, `ReadLiveSnapshot`, `Snapshot.BoxChoice`, `LiveSnapshot`); the console reads through aliases and keeps its own diagnostic throttle. | 10 step 3 |
| R5-9 | Test files named for revisions. | `participant_gate_test.go`, `worker_bounds_test.go`. | 8a |
| R5-10 | New tests used unix-only helpers in files without a build tag; `GOOS=windows go vet` failed. | `//go:build unix` on `relocationcensus_test.go`, `relocationheldstage_census_test.go` and `relocationreleasehold_test.go`. | 8a, 8c, 9 |

## Rev 5: the task order

The labels and their order are rev 4.2's (8a, 8b, 8c, 8d, 9, 10, 11). What moved is code, to the earliest task that uses it, so no task depends on a later one:

| Code | Rev 4.2 | Rev 5 |
|---|---|---|
| The claim's probe-stop primitives, `Probe.At`, `ToInstalledAt`, `CompleteRelocation`'s gate | 9 | 8a |
| The participant's gate and probe-stop branch, `ErrLaterAttemptUnlaunchable`, `sameInstallation`, `CertifiedFor` | 8d | 8a |
| The worker's probe-stop wait and its `installed` and passed-probe bounds | 9 | 8a |
| `relocationsweep.go`, N9, O5's flush | rev 3/4.1 prose for 8a | 8a, listed |
| `relocationActivate`, `relocationBuildAuthority` and their helpers | 8c's file, "land them in 8b" | 8b, in the file 8b creates |
| `relocationBuild`, `relocationBuildDir`, `removeRelocationScratch` | 8d's file | 8b (`relocationbuild.go`) |
| `readInstallManifest` | 8d | 8b |
| `relocationPolicy` | 8d | 8c |
| `TestRelocationInstallPolicyIsTyped` | 8d (`relocation_rev2_test.go`) | 8c |
| `relocationStopProbe`, `relocationReleaseHold` | 8d's file | 9 |
| `DischargeCompleted`, `RelocationAssemblyConfig.Discharge` | 8a and 9 | 9 |
| C10 | carried, not committed | 9, committed |
| `boundAssembly` | 8a | 10 |
| The lease-region test | 8d (`relocation_rev2_test.go`) | 10 |
| The hold-only reconcile change | 9 | withdrawn (R5-1) |

## Per-task compile and test record (rev 5.3)

Each task was committed in a throwaway copy of this branch (code as at b9a753f0; the branch has only plan commits since), on top of `internal/instancekey` from `instance-key-build` Task 1 as built (e8487c3a), in the order 8a, 8b, 8c, 8d, 9, 10 (rev 5.3), and checked at its own commit with `GOFLAGS=-buildvcs=false`, niced, and the socket tests run outside the sandbox with `TMPDIR` in a private `/tmp/k.XXXX`. Each task's code in this plan was then extracted from the text into a second copy and found identical, file for file, to the commit that was checked.

| Task | `go build ./...` | `go vet` (touched packages) | `gofmt -l` | Tests at the task's commit |
|---|---|---|---|---|
| IK-1 (precondition) | clean | clean: instancekey | empty | `instancekey` passes in full |
| 8a | clean | clean: host, hostclaim, hostrelocate, activator, hostops | empty | `hostclaim`, `hostrelocate` and `hostops` (whose purge and placement starts pass `StartGuard`) pass in full; the activator's fence and maintenance tests (the owned fence's three among them) pass; host's release, census, sweep and participation tests and the Plan 9 and Plan 11 regressions pass |
| 8b | clean | clean: host, hostrelocate | empty | `hostrelocate` passes in full; the build and verifier tests pass |
| 8c | clean | clean: host, hostbox, hostfiles, registry, provision | empty | `registry` and `hostfiles` pass in full; hostbox's adapter and census tests, provision's reconcile and route tests and host's install tests pass |
| 8d | clean | clean: host | empty | the owner, wake, attempt and root tests pass, with the moves probe-owner, Plan 9 D5, Plan 11 and claim-launch regressions |
| 9 | clean | clean: host, hostbox | empty | hostbox's reconcile tests and host's probe-stop (restart, failed marker write), hold-release, successor, discharge, handover, sweep, Plan 9, Plan 11 and handover regressions pass |
| 10 | clean | clean: host, hostrelocate, edgesfile, console | empty | `hostrelocate` and `edgesfile` pass in full; the console's edges, eligibility, placement, region, executor and claim-runtime tests pass; 82 region HA host tests pass with the Plan 9, Plan 11, claim-launch, moves and handover regressions |
| 10b (rev 5.4.1, at 1d6e75a5) | clean | clean: host, hostbox, registry | empty | `hostbox`, `registry` and `host` pass in full; the eight Task 10b tests pass, two through the production adapter and census; darwin, windows and linux/arm64 builds clean; each guard mutation-checked (the task's record) |

At Task 10 the whole `internal/hostclaim`, `internal/hostops`, `internal/hostrelocate`, `internal/hostbox` and `internal/host` (47s) packages also pass, once, outside the sandbox (rev 5.3). The whole `internal/activator` package passed at rev 5.1 and rev 5.2 does not touch it; the console's passed at rev 5 and neither revision since touches it. At Task 10, `GOOS=darwin`, `GOOS=windows` and `GOARCH=arm64` builds of `./...` are clean, and so is `go vet` of host, hostrelocate, hostclaim, hostops and edgesfile for all three (and, at rev 5.1, of activator for darwin). Two windows vets fail at b9a753f0 already and this plan does not touch either cause: `./internal/hostbox/` (`plan9_fix2_minors_test.go:100`, `undefined: plan9D1Probe`) and `./internal/activator/` (`activator_test.go:4528`, `undefined: unix.Mkfifo`).

## Disposition history (rev 2 to rev 4.2)

These are the rounds' disposition tables as each revision wrote them. The code each round specified is in the tasks below; rev 5 folded it there. Test names in these tables are the round's: rev 5's are in the tasks, and the Rev 5 table records each one rewritten, renamed or withdrawn.

### Rev 4.2: round 4

Astra's round 4 (`CODEX-PLAN-REGION-HA-STAGE-B-R4.md`) closed every round 3 finding but one, held ruling 66, and accepted the post-render key check. It found one P1, verified against the code: `completedRelocationDischarge` returned `(false, nil)` on a failed claim read, so `cleanup` fell through to ordinary cleanup. **Accepted 1, changed 0, declined 0.**

| # | Task | Finding | Disposition | Change | Test |
|---|---|---|---|---|---|
| 1 (P1) | 9 (C10) | After a restart between the serving CAS and the discharge, a failure of only C10's re-read fell through to ordinary cleanup. Its serving-shaped stop's `BeginFence` replaces the completed probe's active fence, and `BeginColdHandover` (hostguard/coldhandover.go:42) then refuses N6's receipt for good. | accepted | Ruling 70. A claim read error is `(true, err)`, and `cleanup` also stops on any error (`done \|\| err != nil`). This holds at all three call sites, because they share `cleanup`. The cleanup fails, nothing is stopped, and the next pass retries. | `TestRelocationRestartDischargeSurvivesAFailedClaimRead`, written and passing (below). It sets up a real guard with the probe's completed writer-session fence and receipt, and a serving claim journaling `completed_relocation`. It calls `cleanup` with the restart's current observation and persisted binding, with only C10's claim read failing once. It asserts the error is the read error, no stop was asked, and the probe receipt is unchanged. On retry it asserts discharge, N6's `Before` verifying, N6's prior being the probe receipt, and `BeginColdHandover` accepting the serving barrier, which a replacement fence refuses with `ErrFenceActive`. Mutation: reverting the fix (fall through on a read error) fails it. |

### Rev 4.1: O2′ aligned to the instance-key plan rev 3 (3947e1d9)

Rev 4.1 adopted the instance-key plan rev 3's O2′ for stage B exactly: its `pin.go` diff (`PinObject.InstanceKey *KeyPin`, `pinnedWriter`, `adoptedKey`), the adoption record and item (`instancekey.Adoption`, `ParseAdoption`, `Binds`, `AdoptionItem`), the shared env parser (`instancekey.ParseEnv`, `Effective`) and `TestStorePinnerKeyEvidence` (17 cases). It deleted rev 4's ruling 65, its key-evidence reader and N10's activator export (ruling 69). Ruling 55 cites the instance-key plan's rulings 19 to 24. O3′ (`instancekey.VerifyDelivered` after the render) and O5 (the flush stages the releasing writer's adoption item) came with it, and O6 and O7 became dependencies.

### Rev 4: round 3

Astra's round 3 (`CODEX-PLAN-REGION-HA-STAGE-B-R3.md`) raised 3 P1s and 2 P2s and found the plan converging: N6 is judged sound and C11's fallback safe. Every cited path was read at 49277296, and all five findings reproduce. Counts: **accepted 5, accepted-changed 0, declined 0**.

| # | Task | Finding | Disposition | Change | Test |
|---|---|---|---|---|---|
| 1 (P1) | 8b, 8c | *(Change superseded in rev 4.1 by the instance-key plan rev 3's O2′, adopted exactly.)* Rev 3's O2′ accepted any non-empty env key with an adoption source, never comparing the record's digest to the key; `KeyConfig` read no env at all; the custom parser accepted `export CARLOS_INSTANCE_KEY=`, which the launch parser does not treat as that variable. | accepted | Ruling 65, which supersedes 55. O2′ has exactly two sources, per instance-key rev 3 R-B: (a) `instance.key`; or (b′) the pinned writer's own adoption record (host, incarnation, session, generation all equal to the pinned holder's) whose `key_sha256` is the digest of the exact key the target will deliver. That key is the pinned env item over the configured env, parsed and layered by the activator's own launch code (`activator.ParseEnv`, `MergeEnv`: named change N10, an unexported-to-exported wrapper; no custom parser). Source (c) is dropped. The digest is pinned (`FilesPin.KeySHA256`), and the install derives the key again from the restored env and the config it has just rendered, refusing on any difference. | `TestStorePinnerNeedsTheWritersAdoptionOfTheDeliveredKey` (written, passes; 15 cases). The cases: the nil-reader unused key; a platform key with no record; a mismatched adoption; another session's and another generation's record; a configured key overridden by the env (refuses), and the overriding env key adopted (passes); a configured key adopted; an unreadable env item (an error, never "unevidenced"); a duplicate assignment (the last wins, as at launch); an `export` line, which is not the variable; an empty key. Plus `TestRelocationInstallRefusesAKeyChangedSinceThePin` (Task 8c, specified: configuration changed between pin and install, so the install refuses). |
| 2 (P1) | 9 | Completion released the hold and lifted the fence without closing the participation. An immediate request could be admitted (`writer.Admit` and `AfterAdmission` run before `persistPrelaunch` selects work, claimwakeassembly.go:311, :529), moving the holder off the probe session, after which C10's `completedPrior` refuses for good. | accepted | Ruling 66. `relocationReleaseHold` first calls `cfg.Discharge` = `productionClaimLocal.DischargeCompleted` (N1's third accessor). That is main's own `Prepare` on the serving observation, which closes the slot through C10's discharge and clears `.hostexec`, succeeding only when neither a slot nor a record is left. Only then does it release the hold and lift the activator fence. Until that point the held row keeps the edge from routing, and the fence keeps the activator from waking, so no serving admission is possible. | **Test 1**, `TestRelocationCompletionServesOnlyAfterDischarge` (harness, Task 9): the participation loop paused; a request immediately after the serving CAS is refused with the row held and nothing admitted; one pass discharges, then releases; the next request is admitted through N6 with no serving-shaped fence. Mutation: releasing the hold before the discharge fails it. Plus `TestRelocationReleaseHoldWaitsForDischarge` (unit, specified: a refusing `Discharge` leaves `ReleaseHold` and `LiftFence` uncalled). |
| 3 (P1) | 9 | After a crash between completion and cleanup, `clearUntracked` passes the current serving observation to `cleanup` (claimparticipation_stale.go:31). C10 rejected it for not being a captured relocating claim, so cleanup ran a serving-shaped stop whose `BeginFence` replaces the probe's fence, and `BeginColdHandover` then refuses N6's receipt (hostguard/coldhandover.go:42). | accepted | Ruling 66. C10's text changes: the discharge is keyed by the persisted participation binding (the slot's `Config.Binding`, or after a restart the `.hostexec` record's `state.Binding`), not by any observation. It runs first in every cleanup path, so no ordinary cleanup, and no serving-shaped stop, runs for a completed relocation. `productionClaimLocal.cleanup` takes the binding (three call sites: the slot's `Cleanup`, `prepareWith`'s close, `clearUntracked`). | **Test 2**, `TestRelocationRestartAfterServingCASRecoversParticipation` (harness): the agent crashes after the serving CAS and before `ClearStale`. On restart the first participation pass runs `clearUntracked`, then C10 by binding, then `ClearStale`; the guard journal shows no new fence. The pass releases the hold, and the first serving request's N6 handover is accepted by `BeginColdHandover` with the original probe receipt. Main's `TestPlan9ParticipationCleanup*` pass with an empty binding (C10 falls through). |
| 4 (P2) | 9 | With `probe` journaled and no `probe_stop`, the worker returned before any deadline; a lease lost after `RecordProbe` left a live target in `probing` indefinitely. | accepted | Ruling 67. `Probe.At` records when the probe passed (`RecordProbe` from the participant's clock). `ReleaseDeadline` after it with no stop receipt, the worker marks the op `stuck` for an operator, releasing nothing (denial, hold and session stay). A probe without `At` counts from `probing_since + ProbeDeadline`. | `TestWorkerBoundsAPassedProbeAwaitingItsStop` (written, passes): the lease lost right after `RecordProbe`, and a persistent stop refusal. Not stuck at the bound, stuck one second after; still relocating, exec unchanged, no `probe_stop`. `TestWorkerBoundsAnInstallThatNeverProbes` (ruling 60, written, passes). |
| 5 (P2) | 8c | The install checked only map membership for `EnvItem`, then fetched a tombstone's (absent) object and failed, never removing a stale local env file. | accepted | Ruling 68. A deleted `EnvItem` is the same as none: the install removes any local env file and journals `env: none`. The repairing `EnsureLocal` goes through the same `Install`. | `TestRelocationInstallRemovesAStaleEnvForADeletedItem` (specified, Task 8c harness), through `Install` and through a repairing `EnsureLocal`, with a stale `<host>.env` left by an earlier install. |

### Rev 3: round 2

Astra's round 2 (`CODEX-PLAN-REGION-HA-STAGE-B-R2.md`) raised 7 P1s and 4 P2s, and its verdict was not ready. Every cited file:line was read at 7a41192c, and all eleven findings reproduce. Nine are accepted as framed and two are accepted with a different fix; none is declined. Counts: **accepted 9, accepted-changed 2, declined 0**.

| # | Task | Finding | Disposition | Change | Test |
|---|---|---|---|---|---|
| 1 (P1) | 8b | Rev 2's O2 accepted any non-empty `CARLOS_INSTANCE_KEY` in the pinned env. An app can ignore it, seal with its own `instance.key`, and die before publishing that file. | accepted | Ruling 55: rev 2's presence-only O2 is withdrawn and ruling 25's refusal stands. The pinner implements O2' from the instance-key plan rev 2 (branch `instance-key-build`). Three sources count: the `instance.key` file; the platform key in the pinned env plus the agent's durable adoption record for the incarnation; or the bucket-held config's key. They are read through `StorePinner.KeyEvidence`, which is nil until that plan lands, so only the file counts until then. | `TestStorePinnerNeedsPositiveEvidenceForAnEnvKey` (written, passes). Its first case is Astra's: an unused platform key plus an unpublished app key refuses. Also: adoption without the platform key refuses, an empty key refuses, a reader error refuses, and config evidence passes. |
| 2 (P1) | 8c | `park.Local.RecordInventory` updates the claim on every call (park/local.go:330), so `Participant.Step`'s `RecordLocalInstall` on its original observation (participant.go:165) conflicts every time. | accepted | Ruling 62. `Participant.sameInstallation` re-reads the claim after `InstallLocal` and after every `EnsureLocal`, requires the same op, executor, phase, P, install stamp and holder, and makes the transition on that fresh read. The install calls `RecordInventory` only when the box's claim inventory does not already say nested. | `TestRelocationInstallRecordsItsReceiptThroughParticipantStep`: `Participant.Step` over the real effects records `local_install` on the first pass, then enters probing. Also a repairing `EnsureLocal` followed by `ToProbing`, with no conflict loop. |
| 3 (P1) | 8c | Rev 2 made `InstanceDir` with `MkdirAll`. `PrepareState` refuses an existing directory without its typed, materialized path entry (claimroleassembly_linux.go:339-347). | accepted | Ruling 57. The install calls main's own `ClaimRoleAssembly.PrepareState` under the install work, after `MintHeld` and before any file: intended entry, mkdir, then materialized with device and inode. The probe's `PrepareState` then accepts the directory as its own. `MkdirAll` is gone. | `TestRelocationFromAnEmptyTargetToTheServingWake` keeps the real `PrepareState` on both sides; `TestRelocationInstallMaterializesTheInstanceDirectoryTyped` checks the inventory entry and inode. |
| 4 (P1) | 8d | Root's reader required `holder.stamp == install_stamp`, which only P's opening keeps; later cold admissions take a new stamp (generation.go:141-143). Main's own `claimLaunchAuthority` pins every relocating launch to `install_stamp` too (claimlaunch_root.go:129-132). | accepted-changed | Ruling 58. The reader applies the install-stamp check only to P's opening and validates a later attempt's start at the current writer stamp. Main's root pin is a claim rule, so it is claim ask **C11**. Until C11, a later attempt is never made: `Preflight` answers `ErrLaterAttemptUnlaunchable` once P has opened, and the participant moves the op to `probe-failed` at once rather than spending attempts root refuses. | `TestRootReadsTheRelocationAttemptJournal` (extended, passes): a second attempt at its own stamp and generation reads its start. `TestParticipantFailsAProbeRootCannotRelaunch`: after P's opening fails, the next pass makes `probe-failed` and counts no attempt. Successful second and third launches through root wait on C11 (`TestRootLaunchesLaterRelocationAttempts`, written against C11's patch). |
| 5 (P1) | 9 | Main's participation cleanup stops the observation captured when its controller opened (claimparticipation.go:127, :184). After the serving CAS that no longer matches the writer, `stopCapturedSession` refuses, and the slot and `.hostexec` record deny serving for good. | accepted-changed | Ruling 56. The participation is discharged by the exact completed probe evidence: the serving op's `CompletedRelocation` (`completed_relocation`) names the op and the probe stop, and root's receipt for it is in this box's guard journal. That is a new CC9 discharge rule, so it is claim ask **C10**, with its patch written and compiled. Without it completion cannot serve, so C10 is an activation gate. | `TestRelocationCompletionDischargesParticipationWithoutRestart`: completion with the same agent process, no restart; the slot closes, `ClearStale` removes the record, the serving `Check` passes, and the serving wake admits. Written against C10's patch. |
| 6 (P1) | 9 | Rev 2's C7 proposed a serving-shaped re-stop of S. `ClaimProducers.DrainClaim` rejects a second fence for the same producers (claimstop_producers.go:77), and `ColdHandover.Run` (hostbox/coldhandover.go:59) already accepts an exact prior receipt beside a separately validated successor, without matching op ids. | accepted | Ruling 56. **C7 is withdrawn.** `CompleteRelocation` journals the probe stop on the serving op. On the first serving cold wake on that box, `BeforeAdmission` finds and verifies that receipt and stops nothing, and `AfterAdmission` hands it to root's `/claim/handover`, so `Run` runs with prior = the probe stop's target. That needs no new claim semantic, only agent-side routing (named change N6: `coldHandoverWith` extracted from `coldAdmissionHook`, and a completed-relocation branch in `wireClaimAdmission`). | Main's handover tests pass unchanged with N6, run outside the sandbox. `TestRelocationFromAnEmptyTargetToTheServingWake` exercises `Run` with the probe receipt as prior and a cold serving successor. |
| 7 (P1) | 8b | The remote build checked claim fields and the guard stamp, but `Local` ran only at activation, so a lost execution lease did not stop later writes. | accepted | Ruling 59. `relocationBuildAuthority` re-reads the claim and guard and runs main's `WorkSource.Local` (the participation slot's binding, deadline and loss latch, plus identity and quarantine) before every durable build write. `relocationBuildP` takes it and calls it in `authorityStore` and before the manifest copy. | `TestRelocationBuildStopsWhenOnlyTheExecutionLeaseIsLost`: the replica lease, claim and guard stay valid, the hostexec deadline passes between the snapshot and the anchor, and the next write is refused. |
| 8 (P2) | 8a, 10 | The census refuses every unclassified regular file (empty_census.go:144), not only host-named ones, and `claimDataCensus` does not classify `relocate/`. | accepted | Ruling 61. Named change N9 classifies `relocate` as opaque in `claimDataCensus`, as the claim's own `.hostclaims` and `.hostexec` are. Lifecycle: `sweepRelocationJournals` removes `ops/<op>`, `release/<op>.json` and `build/<op>` once the host's claim no longer runs that op, once per pass. | `TestCensusInitializesWithOldRelocationJournals` (written, passes): an empty installation initialises with a previous relocation's install, attempt, position and scratch files present, and refuses without N9. `TestRelocationJournalsAreSweptWhenTheirOpEnds`. |
| 9 (P2) | 8c | `Present` accepted any existing env path. | accepted | Ruling 64. The env file must be a regular file at the platform entry's size and sha256; a deleted or absent entry means no file. | `TestPresentReadsTheEnvBack` (written, passes): truncated, another key at the same size, a directory and a symlink all fail; a deleted entry needs absence. |
| 10 (P2) | 9 | The probe deadline starts only at `ToProbing`, so a refusing `EnsureLocal` in `installed` waits forever. In `probing`, C1 also blocks automatic replacement of a live target. | accepted | Ruling 60. `ToInstalledAt` journals `installed_at`, and the worker marks the op `stuck` `ProbeDeadline` after it if the target never entered probing. In `probing`, the probe deadline gives `probe-failed`, then `stuck` at `ReleaseDeadline` (ruling 26's bound). Neither phase replaces a live target automatically while C1 is open. Ruling 52's promised replacement is corrected to these outcomes. | `TestWorkerBoundsAnInstallThatNeverProbes` (installed) and `TestWorkerBoundsARefusedProbe` (probing then probe-failed then stuck), each with a retired stamp. |
| 11 (P2) | 8a | C6's fallback said main's census always keeps denial; `CheckLocal` returns at once for a complete matching installation (empty_census.go:58-63). The deleted 200-seed property was not replaced. | accepted | Ruling 63. C6's fallback is corrected: both outcomes are safe. The 200-seed lifecycle property is ported to `productionClaimLocal` (`TestProductionParticipationLifecycleProperties`, specified below). | The ported property, plus the two C6 outcomes as named cases. |

### Rev 2: round 1

Astra's round 1 (`CODEX-PLAN-REGION-HA-STAGE-B-R1.md`) raised 10 P1s and 4 P2s and judged rev 1 not ready. Every cited file:line was read on this branch at 808c36a7 before acting. All fourteen findings reproduce. Ten are accepted as Astra framed them and four are accepted with a different fix; none is declined. Counts: **accepted 10, accepted-changed 4, declined 0**.

| # | Task | Finding | Disposition | Change | Test |
|---|---|---|---|---|---|
| 1 (P1) | 8a | Rev 1 opened a second hostexec controller per relocation while main's `productionClaimLocal` already opens one for every non-serving op that lists the box (claimparticipation.go:318 `participateHost`, :188 `execlease.Open`); both take the host's lifetime lock. | accepted | Ruling 42. Main's participation owner is the only one: `RelocationEffects.Acknowledge`/`Ready` read it through `productionClaimLocal.Acknowledged` (new file, named change N1: `Prepare` plus the slot's `Ready`, no new authority). Stage A's `RelocationControllers`, its participation journal, `handover`, `openBounded`, `execController`, `OpenRelocationController` and their tests are deleted; `Retained` is empty, so `Participant.Sweep` has nothing to do, and main closes, cleans and clears the controller when the op drops the box. | `TestRelocationAcknowledgesThroughMainsParticipation`, both orders: the claim's participation loop first, then the relocation pass; the pass first, then the loop. Real `productionClaimLocal` in agent mode over a temp `.hostexec`; one `.hostexec/<host>.json`, one lease ETag, the second caller never `ErrControllerBusy` after the first is ready. |
| 2 (P1) | 8b | The build needs `hostguard.Capture` at `install_stamp` in `installing`; reconcile never activates under a relocating claim (reconcile.go:147-156 refuses before any write) and rev 1 activated only in the local install, so a fresh target could never build P. Rev 1's fixture hid this by pre-activating the guard. | accepted | Ruling 43. The build's first act is `relocationActivate`: `Guard.Activate` under a validating reader (this box's installing op, holder stamp equal to `install_stamp`, not stuck, not lost, and main's `WorkSource.Local` passing), creating the record on an empty box. | `TestRelocationFromAnEmptyTargetToTheServingWake` (Task 9): no guard record, no row, empty data roots, flags on; the build activates, P builds, the install runs, the probe passes through `ProbeWake`, the serving wake admits. Plus `TestRelocationBuildActivatesTheGuardFromAnEmptyTarget` (no fixture activation; refuses when `op.exec` is another box, or `Local` refuses). |
| 3 (P1) | 8c | Rev 1 restored files and imported wake state before `MintHeld`: `ImportWake` needs a route (hostfiles/wake.go:85), and `EmptyInstallationCensus.Initialize` refuses existing rows, timers and any host-named path (hostbox/empty_census.go:69-95, :131). | accepted | Ruling 44. Order: activation (43); typed inventory (`park.Local.RecordInventory`, nested, before any `With`, as reconcile does); in one install `With`: `MintHeld` first, then files, env, wake state; then the held render and release; then the journal. And no region HA file under a managed root names a host: journals are keyed by op id (`<DataDir>/relocate/ops/<op>/`), and the build's `<WorkDir>/<op>/<host>.db` is removed after the build and again before the install. | `TestRelocationInstallFromAnEmptyTargetThroughTheProductionCensus` (real census, roots and `claimGlobalSharedPaths`; timers carry the row's `ClaimOwnership` through `ReplaceTimers`); `TestNoRelocationFileNamesTheHostOutsideItsInstallation` (walks the data root after build, install and a probe attempt). |
| 4 (P1) | 8c | `NestedPaths` on `registry.Route{Host: …}` is always false, so rev 1 always minted flat; the isolated launch requires the nested database and socket (claimroleassembly.go:93, :119). | accepted-changed | Ruling 45. Astra asked for the authoritative layout; under the claim the only launch is the isolated one, which accepts nothing but nested, so a relocation target always mints `provision.RouteFor(record, dataDir, "", true)` and refuses a record that would not nest (not path-deriving, not hibernating, unit-backed). Files and env paths are derived from the minted route by one helper (`relocationPathsFor`, activator's classification); the source's flush reads its own row the same way. | `TestRelocationRouteIsNestedAndPathsAgree` (written below; passes): the minted route is `NestedDBPath`/`NestedSocket`, `claimIsolatedPaths` accepts it, files and env sit in `InstanceDir`. |
| 5 (P1) | 8c | `release.MaterializeHeld` returns `ErrHeldClaimWired` with `CARLOS_HOST_CLAIM` on (materializeheld.go:428-432); rev 1 handled only `ErrStageBlocked`. | accepted | The install uses `release.MaterializeHeldUnder` (materializeheld.go:156, the claim path that never consults the flag) with a `held-release` selection of the install authority, and `appconfig.RenderHeldUnder` with a `held-config` selection; `ErrStageBlocked` still leaves root's relay request (M3). | `TestRelocationInstallStagesThroughTheClaimPathWithClaimsOn`: `t.Setenv` of all three flags; a read-only opt dir leaves the request at `install_release`; a writable one swaps `live/<host>`; `MaterializeHeld` is never called. |
| 6 (P1) | 8d | `ClaimWakeAssembly` calls `Inputs.Publish` before replication when `in.Prepared` and skips `PublishFenced` (claimwakeassembly.go:420-424, :465-471); rev 1's `Publish` always refused. | accepted | Ruling 47. Main's prepared-publication contract, in moves' shape (movesprobeowners.go:668-760, :889-919): `Materialize` records the admitted spawn selection as the session's fence and publishes P's marker under it; `Publish` (prepared only) finds or writes it under that fence and records the receipt; `PublishFenced` is main's fresh-generation writer (`claimServingOwners.publishFresh`, extracted, named change N3) for later attempts and for an empty P, which is selected with `Prepared` false so main's root-pending wait applies. No change to the shared assembly. | `TestRelocationFirstProbePublishesThroughTheAssembly`: drives the real `ClaimWakeAssembly` runtime's `Prepare` → `Materialize` → `Replicate` → `Publish` over the dispatcher; the marker names P, `PublicationEvidence` passes; the empty-pin variant goes through `PublishFenced` and `ErrClaimRootPending`. |
| 7 (P1) | 8d | Production root leaves `ClaimLaunchRoot.Attempts` empty (claimlaunch_production.go:81), so `PreflightKind(relocating)` refuses (claimlaunch_root.go:94-98); Plan 11 requires the reader; and rev 1 counted `BeginProbeAttempt` before any preflight. | accepted | Ruling 48. `relocationAttemptReader` reads the op's attempt journal and returns the reserved start only for the exact op at probing, attempt k, session, generation and install stamp; root construction installs it for `KindRelocating` with `CARLOS_REGION_HA` on (named change N2, the step Plan 11 assigns to stage B). New `Effects.Preflight` (root's protocol and its relocating capability) runs in the participant before `BeginProbeAttempt`; a refusal counts nothing. | `TestRootReadsTheRelocationAttemptJournal` (written below; passes); `TestRootInstallsTheRelocationReaderOnlyWithRegionHA`; `TestParticipantCountsNoAttemptWhileRootRefusesTheKind` (hostrelocate: `probe_attempts.<box>` unchanged while `Preflight` refuses). |
| 8 (P1) | 9 | `RetireExcept` keeps an entry whose row is in the edge's ready set (activator.go:4083-4088), and after the kind-changing CAS the captured relocating session no longer matches `sameStopWriter` (claimwakestop.go:273, :336), so releasing the hold does not stop the probe. Rev 1's adapter-only test hid it. | accepted-changed | Ruling 49 (amends 32). The cold restart is an explicit sequence while the op is still `relocating/probing`: the activator's `FenceAndStop` at the session; main's `Wake.Stop`, a writer-session stop root authorizes (`RelocationWriterStop`); root's receipt read from the guard's journal (`CompletedWriterStops`); `RecordProbeStop` journals it; the worker's `CompleteRelocation` now requires it; the serving box releases its hold and lifts the fence; the next request wakes cold as serving. The serving wake's handover from that stopped session is claim ask C7, an activation gate. | `TestRelocationFromAnEmptyTargetToTheServingWake` (Task 9; real probe, real flags, through the serving wake); `TestCompleteRelocationRequiresTheProbeStop` (hostclaim). |
| 9 (P1) | 10 | Rev 1 asserted `a.Data.(release.Store)`; production's `out.Data` is `lease.NewVersionedS3`, not a `release.Store` (claimproduction.go:125). | accepted | Ruling 50. The data bucket gets its own `release.Store` (`release.NewS3Store`), opened by `openRelocationStores` and by `RelocationSource.Open` through an injected constructor; no type assertion anywhere. | `TestRelocationRuntimeOpensADataBucketStore`: a `lease.VersionedStore` fake that is not a `release.Store` builds the runtime. |
| 10 (P1) | 8c | Rev 1's pass-through `Work` inside `Guard.With` checked claim fields only, never main's local execution authority, deadline or quarantine (`WorkSource.Local`, work.go:30-31, :87); its cancellation hooks were no-ops. | accepted-changed | Ruling 46 (supersedes 34). The install's authority is main's own WorkSource (the bound assembly's `ClaimProviders.Selector`: guard, identity, `Prepare` and `Local`), with only its `Policy` replaced by `relocationInstallPolicy` for three actions. Every `With` re-runs `Local` (identity and quarantine, the participation lease's deadline and loss latch) before the policy. Moving those actions into the claim's Policy is claim ask C9. The no-op hooks are gone with ruling 42 (main's owner cancels the host's work). | `TestRelocationInstallPolicyIsTyped` (written below; passes); `TestRelocationInstallStopsWhenTheLeaseIsLost`: real `productionClaimLocal`, the lease expires between the restore and the render; the next `With` refuses (`execlease.ErrLost`), nothing after it is written, the claim is unchanged; and a quarantined roster entry refuses the same way. |
| 11 (P2) | 10 | C8 was recorded as met; this branch has the interface and a test implementation, no production `Establish`, and nothing calls `RegisterProductionClaimMoveSources`. | accepted | Ruling 53. Dependency C8 (owner moves, platform-d8, per #236) with O1. Fallback: `RelocationSource.Open` returns the zero owner set while no C8 provider is bound, so relocating stays refused and the pass stays off. Activation test and a checklist line. | `TestRelocationStaysUnboundWithoutTheC8Provider` (written below; passes); `TestRelocationBindsWithARegisteredMovesSource`. |
| 12 (P2) | 10 | Rev 1 passed the logical region to `lease.Acquire`, whose region argument is the S3 signing region; main passes `actor.Cloud.Region` (claimassembly.go:186). | accepted | Ruling 51. `RelocationAssemblyConfig` and `relocationStores` carry `Region` (logical) and `LeaseRegion` (`Cloud.Region`); every `lease.Acquire` and `NewVersionedS3` takes the latter. | `TestRelocationLeasesSignForTheCloudRegion` (written below; passes): `ie` against `eu-west-1`. |
| 13 (P2) | 8c | `Guard.Activate` refuses a retired stamp (guard.go:207-210), so rev 1's "restore a retired install" could not run; its install check also took only `installed` though the participant calls `EnsureLocal` in `probing`. | accepted-changed | Ruling 52. Astra asked to restore the recovery test; the recovery it describes cannot exist, so the claim is retired instead: an install stamp is never reactivated. `EnsureLocal` repairs damage only under the still-active stamp (installed, or probing before P); a retired stamp or a lost lease (main's retained denial) refuses, the probe deadline makes the op `probe-failed` and the worker replaces the target at a new stamp. | `TestEnsureLocalRepairsOnlyUnderTheActiveStampBeforePOpens` (stage A's test, renamed, passes); `TestRelocationEnsureLocalRefusesARetiredStamp` (a real guard record retired: `ErrRefused`, no `Activate`, no write). |
| 14 (P2) | 8d | `RelocationWakeInputs` declared `Files` twice, and `Host, Op string \`json:"host","op"\`` gave both fields one JSON name. | accepted | Fields renamed (`FilesManifest`, `FilesStore`); the journal has one field per tag. Every assembled snippet compiled as described above. | `TestRelocationAttemptJournalRoundTrips` (written below; passes). |


## Claim asks, moves asks and named changes

### Claim asks

- **C6** (rev 2): a kind-scoped CC9 discharge for a relocation target the op excluded while its unopened install remains. Fallback: ruling 63's two safe outcomes.
- **C7** (rev 2): **withdrawn in rev 3** (ruling 56). Root's `ColdHandover.Run` takes the probe stop's exact receipt as the prior, and the agent routes it there (N6).
- **C9** (rev 2): the claim's `Policy` admits relocating `install`, `held-config` and `held-release` for `op.exec` in `installed` and in `probing` before P opens. Fallback: `relocationInstallPolicy` on main's WorkSource (ruling 46).
- **C10** (rev 3, text changed in rev 4 and rev 4.2; **code committed in rev 5, Task 9**): a CC9 discharge of a relocation participation by its persisted binding and its exact completed probe evidence. The text on #236:

  > **C10 (rev 4).** A CC9 discharge of a region HA relocation participation by its persisted binding and exact completed probe evidence. In every `productionClaimLocal` cleanup path (the slot's close, `prepareWith`'s close of a retained slot, and `clearUntracked` after a restart), before any ordinary cleanup, read the claim. If it now serves on the binding's box, its op journals `completed_relocation` for exactly the binding's op, its holder is that record's stopped probe session (session, stamp, generation, writer box, incarnation equal to the binding's), and root's completed `writer-session-<S>` receipt with the recorded fence id, phase and digest is in this box's guard journal and verifies, then the participation is discharged: no stop is requested and `ClearStale` follows. Otherwise main's cleanup runs unchanged. Region HA guarantees the precondition: it releases the row's hold and the activator fence only after this discharge has cleared the slot and the record, so no serving admission can move the holder first. Any error while making this check, a failed claim read included, ends the cleanup with that error: it never falls through to main's ordinary cleanup, so no serving-shaped stop or `BeginFence` runs, and the next pass retries.

  **Rev 5 (rule 5 of the consolidation):** the code is committed in Task 9 as region HA code (`claimparticipation_completed.go`, and `cleanup` taking the binding at its call sites), behind the activation gate. The claim session still confirms it on #236; the flags stay off until it does, and if it is refused the commit is reverted.
- **C12** (rev 5.2; **code committed in Task 8a as N13**): the completion barrier in `StartGuard`. Fallback: relocation stays off until it is confirmed (activation gate). The text for #236:

> **C12 (region HA rev 5.2).** One line in `hostclaim.StartGuard` (ops.go): after its kind check, `completionBarrier(c, "")`. While a serving op journals `completed_relocation` without `discharged`, the box the relocation completed on still holds that op's participation slot, so main's `Prepare` for any successor operation's participation there answers `ErrLost`. Every start from serving that goes through `StartGuard` (`BeginMove`/`BeginAdmittedMove`, `BeginDelete`, `hostops.BeginPurge`, `hostops.BeginPlacement`) is then refused with `ErrPendingChore` until that box marks the completion discharged (`MarkCompletedDischarged`, written by the box after C10's discharge, its hold release and its fence lift). A completion box on `lost` holds nothing, so the barrier does not apply to it. `completionBarrier` is region HA's (relocation_probestop.go) and is also the barrier `RelocationStartGuard` uses, so there is one implementation. It changes nothing for a claim that has never completed a relocation. Please confirm, or name the guard you would rather it sat in.

- **C11** (rev 3): `claimLaunchAuthority` pins a relocating launch to `install_stamp` only for P's opening and validates a later attempt at the admitted writer's stamp through root's attempt reader. Fallback: one launchable attempt per target (ruling 58).

### Moves asks

- **M1, M2, M3** as the #236 answers (see "Open dependencies").
- **M-K25** (rev 5): moves' held-stage relay writes `<DataDir>/moves/held-stage/<host>.json`, and root's pass leaves `<DataDir>/moves/held-staged/<host>.json`: host-named files outside every installation, which the empty-installation census refuses for any other host's installation on the box. Ask: classify both directories census-opaque in moves' own census entry (their requests are validated field by field by root against the claim before any effect, and the acks are hints), or key the relay by op. Fallback, committed: N11.

### Named changes to claim-owned code

Each is minimal and changes no claim semantics; anything that would is an ask instead.

| # | File | Change | Why it is not an ask | Task |
|---|---|---|---|---|
| N1 | `internal/host/claimparticipation_relocation.go` (new) | `(*productionClaimLocal).Acknowledged` (8a), `DischargeCompleted` (9), `boundAssembly` (10) | Read-only accessors over main's own `Prepare`, `prepareWith` and slot | 8a, 9, 10 |
| N2 | `internal/host/claimlaunch_production.go` | Root's relocating attempt reader, only with `CARLOS_REGION_HA` on | Claim Plan 11's rollout text assigns the reader to stage B | 8d |
| N3 | `internal/host/claimowners.go` | `publishFresh`, `freshEvidence` extracted after their kind checks | A pure extraction | 8d |
| N4 | `internal/hostbox/reconcile_adapter.go` | `ownedRow` extracted from `Install` unchanged; `MintHeld` added | `Install`'s behaviour is unchanged; `MintHeld` has one caller, the relocation install | 8c |
| N5 | `internal/host/claimrelocation.go` | `SetServingSources(out.Serving)` in `openClaimRelocationOwners`, inside its gate, before `Open` | Hands main's own serving sources to the source; unreachable with region HA off | 10 |
| N6 | `claimhandover_transport.go`, `claimhandover_crossbox.go`, `claimconstruction.go` | `coldHandoverWith` extracted; `relocationBefore`/`relocationAfter` named; `wireClaimAdmission` gains the completed-relocation branch | Root's `Run` stays the authority; the agent only chooses which completed receipt to hand it | 9 |
| N9 | `internal/host/claimcensus.go` | `relocate` census-opaque | Region HA's self-verifying journals, swept by op | 8a |
| N11 | `internal/host/claimcensus.go` | `moves/held-stage` and `moves/held-staged` census-opaque | M-K25's fallback; moves' relay files, validated by root before any effect | 8c |
| N12 | `internal/host/claimparticipation.go` | `productionClaimLocal.lockRoot`, a test seam: locks under a test directory and no update-floor check; empty in production | Production is unchanged; it lets tests open main's real controllers through `Prepare` | 8a |
| N13 | `internal/hostclaim/ops.go` | `StartGuard` calls `completionBarrier(c, "")` after its kind check | It changes claim semantics for successors of a completed relocation, so it is also asked as **C12**; unreachable for a claim that never completed a relocation | 8a |

N7 and N8 were never used; N10 was withdrawn in rev 4.1. C10's code (Task 9) is the claim ask's content, committed as region HA code, not a named change.

## What this plan replaces, and what it keeps

| 1b-next section | Here |
|---|---|
| Stage B re-plan table (L11793) | "Obligations" below: each met, re-homed or retired |
| Task 8a | Task 8a (rewritten: main's participation owner, `WritersStopped`, `ReleaseObligation`, `CollectClaimStop`) |
| Task 8b | Task 8b (rewritten against `moves.BuildGeneration` as merged) |
| Task 8c | Tasks 8c and 8d (the local install now mints the held row; the probe goes through `OperationAttempts` and `ProbeWake`, not a bespoke `Probe` method) |
| Task 9 | Task 9 (the probe stop, C10, N6 and the completion's hold release; reconcile is left as stage A built it, R5-1) |
| Task 10 | Task 10 (the source registration, the passes, the console chooser, the rollout checklist) |
| Task 11 | Task 11, unchanged in substance |

Stage A (Tasks 1 to 7, 9a), the merge of main (dc333fb5 and its fix round), R9 (ccce3672) and J3 (2ced0c5d, b250a1fc) are done and are not reopened.

## Obligations from the 1b-next re-plan table

| Obligation (round) | Disposition |
|---|---|
| Release providers bound to the real attempt: identity, producers, collect, writers-only stop, descriptors recorded at open (1, 2) | **Met, Task 8a.** `localStopIdentity` (claimwakestop.go:79), `ClaimWakeAssembly.Producers` (claimwakeassembly.go:98), `CollectClaimStop` (claimstop_transport.go:121), `ClaimAssembly.WritersStopped` (claimstop_writers.go:203) which runs `StopWriters` (claimwakewriters.go:118) and root's observation with the hints `recordReplicatorHints` took at open (claimwakewriters.go:228). |
| Every stage A provider a test stubs is tested with its production value (10) | **Met across 8a to 10.** Each task names the production value and the test over real evidence; the pinner's `SelectDB` over a versioned fixture is Task 10's `TestRelocationPinnerSelectsOverTheVersionedBucket`. |
| A production probe launches only through the reservation-bearing isolated root launch; refused at `Preflight` without it; passes off until then (12) | **Met by main, re-homed to Task 10's checklist.** R10 is built (Plan 11 Task D, `isolated-unit-v2`; `ClaimRoleAssembly.Preflight`, claimroleassembly.go:60, refuses with `activator.ErrClaimIsolationUnavailable`). Every probe goes through `ClaimWakeAssembly.Build`'s `Prerequisites` (claimwakeassembly.go:211), which calls `Preflight` first. While root refuses, nothing is counted (Task 8a, `TestParticipantCountsNoAttemptWhileRootRefusesTheKind`). |
| P's prepared files manifest create-only at sequence 0, bound to {location, P, op, stamp}; the first admission takes it by digest (14) | **Met, Tasks 8b and 8c.** `CopyPinnedManifest` (pin.go:355) writes sequence 0; `PreparedFromInstallManifest` reports it; `RelocationWakeInputs.AdmissionEvidence` (8d) refuses a baseline whose files manifest digest is not `prepared_authority.files_manifest_sha256`. |
| `EnsureLocal`'s production body: verify under `install_stamp`, restore a retired install, never reinstall an opened P (14) | **Met in part, part retired (rev 2, ruling 52).** Damage is repaired under the still-active install stamp (Task 8c); restoring a *retired* install is retired, because `Guard.Activate` refuses retired stamps (guard.go:207-210): the probe deadline replaces the target instead. An opened P is never reinstalled. |
| A source's ordinary cold wake in `starting`/`releasing` dispatches while its fence is open (14) | **Retired.** Claim Plan 11 R1 as accepted: `WakePhase` admits no ordinary relocating wake (hostbox/wakepolicy.go:36-42), and the merge aligned `RelocationRow` to it. A source in `starting` keeps serving on the session it already has; nothing new is admitted. |
| `Receipt`'s production body; a missing receipt after P opened marks stuck (15) | **Met, Task 8c.** `relocationReceipt` reads `<DataDir>/relocate/ops/<op>/install.json`; `VerifyReceipt` is `RelocationEffects.VerifyReceipt` (Task 8a). |
| Every cold admission writes its files manifest before the app starts (17) | **Re-homed to moves' C8 provider, not yet built (rev 2, finding 11).** `ClaimFilesManifest.Establish` runs in `Materialize` before the app executes; Task 8d's `Materialize` delegates to it. This branch has only the interface. Dependency C8 with O1; until it lands relocation stays unbound (ruling 53). |
| The producers' drain is idempotent (7) | **Met by main.** The release offers main's producers' drain at most once per stop: a retry after root's failure resumes at the producers with the recorded positions and flushes nothing again (Task 8a, `TestReleaseNeverReturnsBeforeRootsReceipt`), and a restarted process offers no drain (`TestReleaseAfterARestartRecoversTheRecordedOwner`). |
| The complete writers-stopped scan is root's, authenticated (2) | **Met by main.** `ClaimStopCoordinator.WritersStopped` (claimstop_writers.go:338) and `LinuxStopKernel.VerifyWritersStopped` (claimstop_writers_linux.go:54). |
| `Region` on every stop request; `Recover` after a restart (2, 3, 4) | **Met, Task 8a.** `releaseStopRequest` already sets `Region` (relocationeffects.go:741); `Collect` sets `StopRequest.Recover` (claimstop.go:53) for a `RecoveryReleaseDrain`. |
| The controller's cleanup scoped; `Clear` is `ClearStale` (3, 4) | **Re-homed to main (rev 2, ruling 42).** Main's participation owner cleans (`productionClaimLocal.cleanup`, claimparticipation.go:207-238) and clears (`execlease.ClearStale`) its own controller; region HA opens none. An excluded target's unopened install is retired by its `park-local` (C6 for better). |
| Clearing rests on a cleanup that succeeded now; the journal under `<DataDir>/relocate/participations` (5) | **Re-homed to main (rev 2, ruling 42).** Main's `CleanupSucceeded` and its `.hostexec` record (claimparticipation.go:126-140, `clearUntracked` for a restart) are the one implementation; stage A's controller set and journal are deleted. |
| The env file restored exactly; `ENOENT` means none (5) | **Met, Task 8c** (`ReadPlatform` on `hostfiles.EnvItem`, written byte for byte, O3; `StagePlatformDelete` on the flush, relocationflush.go:68-74). |
| P built under the location lease, authority re-checked at every write (1, 3, 4) | **Met, Task 8b.** |
| The local install under `install_stamp`; destination inventoried first; held staging through root's relay; never remade after P's admission (1, 4) | **Met, Tasks 8b and 8c** (rev 2: the guard activated at `installing`, ruling 43; the row minted first, ruling 44; main's WorkSource, ruling 46), with M3 as a dependency (below). |
| The probe: P opened once, later attempts ordinary, `"probe"` work, one attempt per `BeginProbeAttempt` (1, 2, 3, 4) | **Met, Tasks 8c and 8d.** The action is main's `claimSpawnAction` (claimoperations.go, `"probe"` for relocating); the attempt count is the claim's (`BeginProbeAttempt`, relocation.go:941) and the start count the activator's (`probeMaxStarts`). |
| Reconcile through 6b's adapter: conditional holds, the completed hold cleared, nothing minted for a box with no role (1, 2, 3, 4) | **Met in part (rev 5).** Reconcile never activates under a relocating claim (stage A's `check`, ruling 31); the target's row is minted by its install (Task 8c) and its hold released by the completion (Task 9). The conditional hold writes (`Reconciler.HoldRow`, `FenceClosed`) are not wired (R5-3). |
| Production wiring flag-gated; the passes with the sweep; create's chooser only with HA on (2, 3, 4) | **Met, Task 10.** `applyRegionHA` and R8 are gone; the owners are registered through `RegisterProductionClaimRelocationSource` (claimrelocation.go:32) and opened only with `CARLOS_REGION_HA` on (claimrelocation.go:53). |

## Ledger notes for stage B

| Note | Disposition |
|---|---|
| Task 10 wires `ConfigureClaimRuntime` and the `RegionChooser` | Task 10 steps 5 and 6. |
| 8a sets `Recover`; `ReleasePositions` is `Record`/`Recorded` | Task 8a (`relocationeffects.go`, `ReleasePositions`). |
| 6b's adapter limits `RelocationRow` to relocating claims | **Retired: done.** `Reconciler.relocates` (hostbox/reconcile.go:53) scopes every row decision to `KindRelocating`. |
| IAM allows writes to the evidence prefix | **Rollout checklist (Task 10).** Root writes `control/hosts/<host>/evidence/<op>/<box>/<id>.json` and `.sig` (claimstop.go:490-494). Not checkable in this repository. |
| Root's scan needs the host PID namespace and `CAP_SYS_PTRACE` | **Rollout checklist.** `carlos-instance-control.service` runs as root with no `CapabilityBoundingSet`, no `PrivatePIDs`, no `ProtectProc` (internal/host/units/carlos-instance-control.service), so it has both today; the dev-box check proves it. |
| `PinAfterRelease` and roster-removed refusals have no time bound | **Retired with reason (ruling 36):** no bound; the pass alerts once per host and cause. A refusal is visible and safe; a bound would move a live host's operation to `stuck` on a transient read error. |
| The replicator descriptor is matched by PID, number and path | **Retired: main's shape.** Root matches the authenticated peer's descriptors by `(fd, device, inode)` (`stopevidence.DescriptorHint`, holders.go:26) against its own `/proc` scan. The residual, the replicator closing a descriptor and other agent code reopening the same file at the same number, stands as accepted: no agent code but the replicator opens a tenant database. Raised if the live witness (dependency W1) shows otherwise. |

## Review findings carried in

| Finding | Disposition |
|---|---|
| Merge review 5: an owed `relocation-release` has no way out and wedges the host | Dependency C1 with its fallback; ruling 33. |
| Merge review 8: release order versus Plan 11 item 4 | Ruling 28: Plan 11's order. Task 8a restructures `Release`. |
| Merge review 8: Litestream's lazily opened descriptors | Dependency W1 (the live witness); ruling 29. |
| R9-2: `Route.Version` versus `GoodVersion`; the pinner's principal | Ruling 30: the channel pointer, read from the control bucket; Task 10 wires `StorePinner.Release`. |
| J3-3: a conversion waiting for a target, unbounded | Ruling 35; Task 10 step 4 (the bound into stuck after `ReleaseDeadline` from the fence) and the pass's one alert per host and cause. |
| `CommittedLandingGuard`'s production implementation | Task 10 step 5 (`CommittedLandingRecords` over `MovesRecordsFrom`). |
| Task 8c reads `install_release` and fills `HeldStageRequest.Stamp` | Task 8c; `Stamp` is dependency M3. |
| Rounds 1 to 4 (`CODEX-PLAN-REGION-HA-STAGE-B-R1.md` to `-R4.md`) and the pre-flight scan | "Disposition history" and "Rev 5: pre-flight scan". |

## Open dependencies

Each is modelled as a dependency with a fallback. None is assumed. Rev 2 added C6, C7, C9, C8 with O1, and N2's reader; rev 3 withdrew C7 and added C10 and C11; rev 5 commits C10's code behind the gate and adds M-K25.

| # | To | Ask | Fallback until answered | Where |
|---|---|---|---|---|
| C1 | claim | A discharge for a fenced or stuck source's `relocation-release`, an op-scoped ID or a fence rule, and release authority for a `probe-failed` target | **Drains stay off** (spec §8 item 4 already holds them). Failover never queues the obligation (`Release` runs only for a live executor in `releasing`/`probe-failed`; `QueueRelocationRelease`, relocationrelease.go:7, refuses `probe-failed`), so a failover-only region cannot wedge. A failed probe on a failover's target goes `stuck` at the deadline for an operator. Task 10's checklist marks C1 as the gate for `reason: drain`. | ruling 33, Task 10 |
| C2 | claim | Verify-only `RelocationReleaseReceipts.Verify` | `Complete`'s replay form (claimrelocationrelease.go:75-82) writes nothing; `ReleaseObligation.Verify` (relocationreleases.go:143) keeps using it; its no-write test stands. | none |
| C3 | claim | Four receipt checks in `Complete` | None needed: parity only. | none |
| C4 | claim | `PredecessorCertified` as the relocation release's certification | Kept as built (`relocationProbeOpening`, generation.go:307). If the claim adds a `released` coverage value instead, Task 8d's `Select` sets `Coverage` from the same rule and `PredecessorCertified` false: one function changes. | Task 8d |
| C5 | claim | The claim's kind in `AdmitWriter`'s op match | `RelocationWakeInputs.Select` refuses any kind but relocating, and the dispatcher routes by kind (claimowners.go:208). | none |
| **C6** | claim | A kind-scoped CC9 discharge for a relocation target the op excluded (`replaceTargetSlot` removes it from participants, relocation.go:1091) while its unopened install and held row remain. | **Rev 3, ruling 63: two safe outcomes.** If the slot was captured at the target's own install stamp, main's `CheckLocal` finds the complete installation and cleanup succeeds, so `ClearStale` removes the denial while the inert, held, never-reactivated installation waits for its `park-local`. If it was captured earlier, the census refuses the row and the denial stands until `park-local`. No writer can start there either way. Rev 5 tests the first outcome (Task 8a, the op ending without the box); the second is main's census, unchanged. | rulings 42, 63 |
| ~~C7~~ | claim | **Withdrawn in rev 3 (ruling 56).** `ColdHandover.Run` accepts the probe stop's exact receipt as prior beside a validated cold serving successor without matching op ids; the agent supplies it through N6. Nothing is re-stopped or relabelled. | none | ruling 56 |
| **C10** | claim | A CC9 discharge of a relocation participation keyed by the persisted binding and the exact completed probe evidence, first in every cleanup path, the slot's close and `clearUntracked` alike (text under "Claim asks"). **Rev 5 commits its code in Task 9** as region HA code; the claim session confirms it on #236. | **An activation gate.** The flags stay off until the claim confirms C10. If it is refused, Task 9's C10 commit is reverted and region HA releases nothing (ruling 66): the target stays held and unserved, alerting once; nothing unsafe is admitted. | rulings 56, 66, 70, Task 9 |
| **C12** | claim | `StartGuard` passes the completion barrier (text under "Claim asks"). **Rev 5.2 commits it in Task 8a** (N13). | Relocation stays off until C12 is confirmed on #236; if it is refused, N13 is reverted and the guard it names takes the one-line call instead. | 8a; activation |
| **IK-1** | instance-key plan, Task 1 (`instance-key-build` Task 1 as built, e8487c3a) | `internal/instancekey` on main (`ParseEnv`, `Effective`, `Digest`, `Binding`, `Adoption`, `AdoptionRecord`, `ParseAdoption`, `Binds`, `VerifyDelivered`, `AdoptionItem`, `AdoptionSuffix`, `SourcePlatform`, `SourceConfig`). Rev 5 compiled against e8487c3a's package. | Stage B's pinner, install and flush import it, so stage B merges after it; until then relocation is not built. | rulings 55, 68 |
| **O6** | instance-key plan rev 3 (claim Plan 9 Group D's launcher) | Claim launches bind a control socket and mount the adoption verb, with `CARLOS_INSTANCE_KEY_SOURCE` (instance-key ruling 23). | **An explicit refusal.** An app whose key is not its own `instance.key` cannot report adoption on a claim box, so its relocation refuses (`stuck`). It is not HA-supported until O6. | ruling 55, checklist item 9 |
| **O7** | instance-key plan rev 3 (moves) | Moves' journalled artifact lists retire the flat `<host>.instance-key-adoption.json` (instance-key ruling 24). O6 does not ship before O7. | None needed before O6: no record exists anywhere until O6 ships. | ruling 55 |
| **C11** | claim | `claimLaunchAuthority` (claimlaunch_root.go:129-132) pins a relocating launch to `install_stamp` only for P's opening, and validates a later attempt at the admitted writer's stamp through root's attempt reader. | **One launchable attempt per target.** `Preflight` answers `ErrLaterAttemptUnlaunchable` once P has opened, and the participant makes `probe-failed` at once (no attempts spent on refusals). `RelocationAssemblyConfig.LaterProbeAttempts` is set when C11 lands. | ruling 58, Task 8d |
| C8 + **O1′** | moves (platform-d8, #236) | The production `ClaimFilesManifest.Establish` provider and its `RegisterProductionClaimMoveSources` caller (none on this branch). O1′ (instance-key plan rev 3): `Establish` publishes `<host>.env`'s exact bytes, starts each admission with no adoption item (`StagePlatformDelete`) and removes the local record under the start's work, before it returns; an error fails the wake. | **Relocation stays unbound** (ruling 53). `RelocationSource.Open` returns the zero owner set while `ClaimServingSources.Files` is nil, `claimRelocationC1` answers (false, nil), relocating is refused as before Plan 11, and the runtime is not built. | ruling 53, Tasks 8d and 10 |
| **C9** | claim | The claim's `Policy` admits relocating `install`, `held-config` and `held-release` for `op.exec` in `installed`, and in `probing` before P opens, with the hold absent or the op's own. Its `WithRefusals` then also run for them. | `relocationInstallPolicy` on main's WorkSource (ruling 46): the same `Guard`, `Prepare` and `Local` main uses, so the claim's execution, deadline and quarantine checks run on every `With`; the policy itself is region HA's, followed by region HA's `Policy.Relocation` owner. | ruling 46, Task 8c |
| M1 | moves | Close the move record after a converted landing (`released_move`) | Region HA's half is built here (Task 9): `CompleteRelocation` journals `released_move` when `conversion == committed-landing`. Until moves relaxes `closeMove`, a converted host cannot move again: operator path. | Task 9 |
| M2 | moves | `sourceOf` accepting a converted claim | Nothing to build here. The source's `park-local` waits; the row is held (`RowRetiring`). | none |
| **M-K25** | moves | The held-stage relay's two directories (`moves/held-stage`, `moves/held-staged`, keyed by host) classified census-opaque by moves' own census entry, or the relay keyed by op. | **N11**: region HA's `claimDataCensus` entry classifies both directories opaque (ruling 73). | Task 8c Also `<DataDir>/.moves/held-<host>.lock`, which `withHeldStageLock` leaves and never removes (Task 8c); region HA classifies `.moves` as a `CensusTree` (ce6f8bb6), and a box that once held host X's lock refuses a later from-empty install of X until moves removes or op-keys the lock. |
| M3 | moves | The held-stage relay's relocating branch, with `Stamp` on `HeldStageRequest` | Task 8c writes the request with `Version` = `op.journal.install_release` and today's fields (materializeheld.go:451-458); `Stamp` is added the day the field lands. Until the branch exists the request is refused as stale, the install re-requests on every pass and waits in `installed`. **Activation gate:** the dev-box check must show the relay serving a relocating request. | Task 8c, Task 10 |
| J2 | moves | Plan 5 Task 9's park arming with the files live set | Not stage B's. Task 11's joint round waits for it. | Task 11 |
| W1 | this plan | The live Litestream witness for lazily opened descriptors (Plan 11 item 4) | If root's observation refuses a hint that misses a descriptor the replicator opened after `Replicate`, the drain fails closed and the operation goes `stuck` at `ReleaseDeadline`; failover is unaffected. Then a claim ask: widen the hint (ruling 29). | Task 10 checklist |
| W2 | this plan | Root's writers-stopped scan on the deployed unit (PID namespace, ptrace) | Fails closed; same cost as W1. | Task 10 checklist |
| W3 | infrastructure | The box role may `PutObject` create-only under `control/hosts/*/evidence/` and `control/relocations/` | Root's receipt write fails, the release fails, the operation goes `stuck`; a pin write fails, the worker retries. | Task 10 checklist |
| W4 | this plan | Root's relocating attempt reader on the deployed unit (N2) reads `<DataDir>/relocate/ops/<op>/attempts.json` written by the agent | Without it every relocating launch is refused at `PreflightKind`; ruling 48's gate counts no attempt, the probe deadline moves the op to `probe-failed`, then a replacement or `stuck`. | Task 10 checklist |

## Rulings

Rulings 28 to 41 are rev 1's; 42 to 54 rev 2's; 55 to 64 rev 3's; 65 to 69 rev 4's; 70 rev 4.2's; 71 to 74 rev 5's. Amended: 32 by 49, 34 by 46, 41's path by 44, 54 by 55, 65 and 69 withdrawn in rev 4.1; rev 5 corrects 31, 49 and 63. Text stands where it is not overridden.

28. **The release runs in Plan 11's order** (merge review 8; Plan 11 item 4): writers stopped and observed, the database and files flushed and the positions recorded at the claim as observed; then the obligation queued (`ReleaseObligation.Queue`); then root's full stop with the producers' own drain alone; then `Complete`. Root's `WritersStopped` needs no obligation (`StopAuthorityMatches`, hostguard/fence.go:266-278: a relocating target with an empty obligation id needs only `op.exec == box`), so nothing is asked of root inside its own fence, and the drain callback never makes a root request. *Cost if wrong:* if `Queue` then refuses (the operation moved), the source's writers are stopped for an operation that is `releasing` anyway; the next pass retries `Queue` with the recorded positions. A stop whose operation goes `stuck` leaves the host down on the source until the operator resolves it, as before.
29. **The replicator hint is main's; the live witness decides whether it is complete** (W1). This plan changes no hint. If the witness shows descriptors opened after `Replicate`, the ask is to re-take the hint from `/proc/self` at `StopWriters` time. *Cost if wrong:* a drain fails closed until the hint is widened.
30. **The pinned release is the channel pointer's current version** (R9-2): `release.Channel(ctx, store, pub, holder.Account, holder.App, record.Channel).Version` (release.go:1220), read from the control bucket by the worker. No box's registry row is read. *Cost if wrong:* a relocation during a bad deploy installs the bad build; the probe's three attempts catch it.
31. **Reconcile never activates under a relocating claim.** Plan 11's policy admits only `"probe"` for relocating and stage A's `check` refuses the executor's reconcile before any write (reconcile.go:147-156). So the target's held row is minted by the target's local install (Task 8c, `ReconcileAdapter.MintHeld`) and left to it by reconcile, and `RowReady` for the source in `starting`/`releasing` is "leave the row as it is". (Rev 5, R5-1: rev 1's hold-only change is withdrawn; the conditional hold writes are R5-3.) The guard record the install needs is activated by the target itself at `installing` (ruling 43). *Cost if wrong:* the row's authority is the install's stamp rather than a reconcile activation; both are the same stamp.
32. **A relocation ends with one cold restart on the new box**, by ruling 49's explicit sequence (rev 2). `CompleteRelocation` goes straight to kind `serving`; Plan 11 item 2 says the kind change ends the probe's session and requires a separate serving wake. The `relocating/serving` phase is not used. *Cost if wrong:* a few seconds' cut per relocation; the host is already unserved while its row is held, so the cost is the cold start. The zero-downtime variant is a follow-up after Task 11.
33. **Drains wait for C1; failovers do not.** *Cost if wrong:* none for failover; a drain started before C1 is answered can wedge its host's claim (merge review 5c).
34. *Superseded by ruling 46.* (Rev 1: a pass-through `hostwrite.Work` inside `Guard.With`, which lost main's local execution checks: finding 10.)
35. **A conversion with no target is bounded like a dead target with no spare** (J3-3): `ReleaseDeadline` after the fence's `observed_at`, the worker marks the operation `stuck`, and the pass alerts once per host before that. *Cost if wrong:* an operator instead of a later automatic start.
36. **Refusals in `pinning`, `installing` and `probing` stay unbounded; the pass alerts once.** *Cost if wrong:* an operator instead of a timer.
37. **The owner set is complete or nothing.** `claimRelocationC1` (claimowners.go:87-95) refuses a partial set with `hostwrite.ErrUnavailable`. `RelocationSource.Open` returns every field, an error, or (ruling 53) the zero set. *Cost if wrong:* a box with the flag on and a bad source refuses every claim wake at startup, which is loud and safe.
38. **The target's held row has status `relocating`.** `registry.HoldStatuses` (registry.go:1164) gains the entry. *Cost if wrong:* one map entry.
39. **Refusals registered through `WithRefusals` are two:** a relocating selection whose captured stamp is not the holder's, and any selection on a host whose claim lists this box in `lost`. They can only refuse. *Cost if wrong:* a redundant check.
40. **L21's platform side is its own plan, not stage B** (below). Stage B carries O2′ (rev 2's O2 withdrawn), O3, O3′ and O5, and depends on O1′, O6 and O7.
41. **The relocation's attempt journal is one file per operation**, written whole and renamed, modelled on `movesProbeAttempts` (movesprobeattempts.go:57) without the record; rev 2 places it at `<DataDir>/relocate/ops/<op>/attempts.json` (ruling 44) and binds each start to the session, generation and stamp root's reader checks (ruling 48). *Cost if wrong:* a second attempt journal shape beside moves'; both answer the same `OperationAttempts` contract.
42. **One participation owner per box: main's** (finding 1). `productionClaimLocal` opens the box's one hostexec controller for every non-serving op that lists the box, from its 30 s participation loop (claimparticipation.go:351-404) and from `WorkSource.Prepare`. Region HA reads that slot (`Acknowledged`, N1) for its acknowledgement and its `Ready`. It opens nothing, journals nothing, and finishes nothing. Main's `prepareWith` closes, cleans and clears the slot when the op no longer lists the box (claimparticipation.go:84-140). Stage A's controller set and its lifecycle property test are deleted with it. Two of rev 1's obligation rows are re-homed to main: "clearing rests on a cleanup that succeeded now" (`CleanupSucceeded`) and the participations journal (main's `.hostexec` record and `clearUntracked`). *Cost if wrong:* main's cleanup is the census proof of absence, which refuses an excluded target's unopened install. That box is denied until the completion's `park-local` retires it (C6 asks for better).
43. **The target activates its guard at `install_stamp` as the first act of `installing`** (finding 2), before the remote build calls `hostguard.Capture`: `Guard.Activate(host, box, nil)` with the guard's claim reader replaced by `relocationActivationReader`, whose every fresh read must be this box's relocating op at `installing`, holder stamp equal to the journaled `install_stamp` (`install()` sets both, relocation.go:807-813), not stuck and not lost, and must pass main's `WorkSource.Local` for that capture (identity and quarantine, the participation lease). On an empty target `Activate` creates the record (guard.go:200-202). It is idempotent on the same stamp and refuses a retired one. *Cost if wrong:* a box replaced during `installing` keeps an active stamp with no row and no files. The guard directory is opaque to the census, so main's cleanup still proves absence, and a later install on that box takes a higher stamp, which `Activate` moves to.
44. **The local install's order follows main's census and registry, and no region HA file under a managed root names a host** (finding 3). The order is: activation (43); `park.Local.RecordInventory(captured, "nested", nil, check)` before any `With`, since it takes the guard itself, as `Reconciler.Install` does (reconcile.go:226-245); then one install `With`: `MintHeld` first (the census's `Initialize` runs on an empty installation: no row, no timers, no launch, no host-named path), then the files, the env file, and `ImportWake` (the row exists; `ReplaceTimers` copies its `ClaimOwnership` onto the timers, timers.go:146-157); then the held render and release; then the journal. Every region HA journal is keyed by op id under `<DataDir>/relocate/ops/<op>/` (`install.json`, `attempts.json`), and release positions under `relocate/release/` are keyed by op (Task 8a). The build's `<WorkDir>/<op>/<host>.db` is removed after the build and again before the install. *Cost if wrong:* journals are found by op id, not host name; the host is inside each file.
45. **A relocation target always mints the nested layout** (finding 4). Under the claim the probe launches only through the isolated unit, which accepts only the nested database directly in the instance directory and the nested socket (`claimIsolatedPaths`, claimroleassembly.go:114-127; `PreflightLaunch` :76-100). So `relocationRecord` mints `provision.RouteFor(record, dataDir, "", true)` (exported from `routeFor`, reconcile.go:425) and refuses a record that would not nest: not path-deriving, not hibernating, or unit-backed. Files and env paths come from the minted route by activator's classification (`relocationPathsFor`: `InstanceDir/<host>` and `InstanceDir/<host>.env`, as activator/paths.go:36-51 places a nested row's files). The source's flush reads its own row the same way. *Cost if wrong:* an always-on instance cannot relocate. It is refused at `Relocatable`, before any CAS.
46. **The install's authority is main's WorkSource, with only its policy replaced** (findings 5 and 10; supersedes 34). `relocationInstallSource` copies the bound assembly's `hostbox.WorkSource` (`ClaimProviders.Selector`, claimassembly.go:156 and :177-183: `Guard`, `Box`, `Region`, `Now`, `Prepare` = `productionClaimLocal.Prepare`, `Local` = `Identity.Local(productionClaimLocal)`), sets `Continue` nil, and sets `Policy` to `relocationInstallPolicy`. That policy admits only `install`, `held-config` and `held-release` under `relocationInstallAuthority` (installed, or probing before P), at the holder's capture, with the hold absent or the op's, then runs region HA's `Policy.Relocation` owner. `WorkSource.With` runs `Local` before `Policy` on every call (work.go:80-101, `Local` at :93), so a lost lease, a passed deadline or a quarantine stops the next write. The held config goes through `RenderHeldUnder` with a `held-config` selection, and the release through `MaterializeHeldUnder` with a `held-release` selection (finding 5; never `MaterializeHeld`, which refuses under the claim). *Cost if wrong:* the three actions' policy is region HA's rather than the claim's until C9. Every other check is main's.
47. **P's opening publishes through main's prepared-publication contract** (finding 6), as moves' landing probe does. `Materialize` records the admitted spawn selection as the session's fence and, for a prepared admission, publishes P's marker under it (`preparedMarker`: install.json must be the prepared authority's bytes; the marker names P with the build's pin, or is already P's). `Publish`, which the assembly calls before replication only for a prepared admission, finds or writes it under that recorded fence and records the receipt. `PublishFenced` is main's `publishFresh` (N3) for a later attempt's fresh generation and for an empty P, which `Select` marks `Prepared` false so the assembly's root-pending wait applies (claimwakeassembly.go:612-617). `PublicationEvidence` checks the prepared receipt, or delegates to main's `freshEvidence`. *Cost if wrong:* none beyond moves'; no shared assembly change.
48. **Root reads relocation's attempts, and nothing is counted until it can** (finding 7). `relocationAttemptReader.ReadAttempt` returns the reserved start of attempt k = `probe_attempts.<op.exec>` only when the claim is the relocating op at `probing`, unstuck, holder stamp equal to `install_stamp`, and the journal binds the holder's session to k with the same generation and stamp. Root's `authorize` then binds the reservation id, invocation, launch-input digest and peer (claimlaunch_authority.go:67-112). Root construction installs it with `CARLOS_REGION_HA` on (N2). The participant calls the new `Effects.Preflight` (root's protocol, then `PreflightKind(relocating)`) before `BeginProbeAttempt`; a refusal returns `ErrNotYet` with nothing counted. *Cost if wrong:* while root refuses, the probe deadline passes with no attempt counted and the op goes `probe-failed`, then a replacement or `stuck`. It is visible and spends no attempt.
49. **The cold restart is an explicit stop, receipt and completion** (finding 8; amends 32). After `RecordProbe`, the target, with the op still `relocating/probing` so the captured session still matches `sameStopWriter`: (1) `activator.Service.FenceAndStopAs(host, S, owner)`, under the owner persisted first, closes local admission for the host and stops the probe entry through the activator's own stop path (maintenance.go), never over another operation's fence (rulings 71, 75); `ErrStopUnproven` still means the fence is installed and is accepted, any other error stops here. (2) `ClaimWakeAssembly.Stop` (main's `stopCapturedSession`) asks root for a writer-session stop of S, which `RelocationWriterStop` authorizes (hostguard/writerstop.go:72-88); its obligation id is deterministic, so a repeat meets the same fence and receipt, and main then releases the attempt's lease. (3) Root's receipt for S is read from this box's guard journal (`CompletedWriterStops`), and `RecordProbeStop` journals `probe_stop` {box, session, fence id, sha256}. (4) The worker's `CompleteRelocation` requires `probe_stop` naming the holder's session. (5) The serving box releases its row's hold (`ReleaseHold`), lifts the fence at S under its persisted owner (`LiftFenceAs`), and marks the completion discharged (rulings 66, 76, 77). (6) The next request wakes the host cold as serving; rev 3 (ruling 56): its handover runs root's `ColdHandover.Run` with S's receipt as prior (N6), and the participation is discharged by the same evidence (C10). The pass runs participant, worker and completed hold in that order per host, so steps 1 to 5 take one pass. *Cost if wrong:* without C10 the completed target's participation denies serving; that is the activation gate (rev 3), proved by the end-to-end test.
50. **The data bucket is opened as a `release.Store` of its own** (finding 9): `release.NewS3Store(ctx, dataBucket)` (store.go:680) beside the versioned client, in `openRelocationStores` (the runtime) and through `RelocationSource.FilesStore` (the owners). No type assertion. *Cost if wrong:* `NewS3Store` signs with the default chain's region, the box's own, which is the hibernate bucket's region for a box in its region; a cross-region data bucket would need a region-pinned client, which no relocation uses (a relocation never leaves its region).
51. **The lease signs for the AWS region; everything else uses the logical one** (finding 12). `LeaseRegion` = roster `Cloud.Region`, as `Wake.LeaseRegion` (claimassembly.go:186), for `lease.Acquire` and `NewVersionedS3`. `Region` = roster `Region` for genselect, pins, the worker and the chooser. *Cost if wrong:* none; two fields.
52. **An install stamp is never reactivated** (finding 13). `Guard.Activate` refuses retired stamps (guard.go:207-210), so stage A's "restore a retired install" was unreachable and is retired. `EnsureLocal` repairs damage only while the install stamp is the active one (the install checks `Capture` equals `install_stamp` and accepts `installed` and `probing` before P). A retired stamp, or a lost lease, which is main's retained denial (ruling 42), refuses. The probe deadline then makes the op `probe-failed` and the worker replaces the target, whose `install()` issues a new stamp. *Cost if wrong:* a damaged install after a lease loss costs a target replacement rather than a repair.
53. **Relocation stays unbound without moves' C8 provider** (finding 11). `RelocationSource.Open` returns the zero owner set and no refusals while `ClaimServingSources.Files` is nil and logs it once. `claimRelocationC1` then answers (false, nil) (claimowners.go:87-89), relocating stays refused as before Plan 11, and `NewRelocationRuntime` is not built. *Cost if wrong:* nothing relocates until moves registers its source, which is the dependency's point.
54. *Withdrawn in rev 3 by ruling 55 (Astra round 2 finding 1).* **The instance key is evidenced by the file or by the env** (O2, a stage A fix in Task 8b). The pinner's `needKey` refusal (ruling 25, pin.go:250) also accepts a pinned manifest whose platform `EnvItem` holds a non-empty `CARLOS_INSTANCE_KEY` (a `KEY=value` line, optionally `export`ed or quoted), read through `hostfiles.ReadPlatform` over the pin's origins. An env item that is named but unreadable is an error, never "no key". The install writes `EnvItem` byte for byte and never mints a key (O3). *Cost if wrong:* a host whose env names the variable with a value the app does not use is pinned as keyed. Its data is still sealed under whatever key the app reads from the same env, which is the env pinned.

55. **The instance key is evidenced by (a) `instance.key` or (b′) an adoption record bound to the pinned writer for the key the target delivers, pinned by digest** (rewritten in rev 4.1; instance-key plan rev 3, 3947e1d9, rulings 19 to 24). Ruling 19: the record is a trusted-helper assertion, stopping accidental loss, never a boundary between tenants. Ruling 20: a nonempty database pins only with (a) or (b′). (b′) is the `instance-key-adoption.json` platform item binding exactly the pinned writer (`pinnedWriter`: host, incarnation, session, generation), whose digest is the key the target delivers. A `platform` record must match the env item's own key. A `config` record needs an env item with no own key. Source (c) is gone, and every new admission starts with no record. Ruling 21: the agent writes the record from its own launch state. Ruling 22: it is published on the running session. Ruling 23: O6 gates platform-key and configured-key relocation, and refuses until then. Ruling 24: O7 retires the flat record with moves. The env item is parsed with `instancekey.ParseEnv`. The key is pinned (`PinObject.InstanceKey`) and verified again at install (O3′, `instancekey.VerifyDelivered`). *Cost if wrong:* a host whose writer's report has not landed is `stuck`, not relocated. That is safe and visible.
56. **Completion hands over from the probe's existing receipt, and discharges its participation with it** (findings 5 and 6; C7 withdrawn, C10 raised). `CompleteRelocation` journals `completed_relocation` on the serving op: the op, the probe stop (box, session, fence id, receipt digest), the stamp, phase and generation of the stopped session. On the first serving cold wake on that box, N6 does three things. Before admission, `relocationCompletedHandover.Before` finds the exact receipt in this box's guard journal (`CompletedWriterStops` with matching fence id, obligation `writer-session-S`, phase and digest) and verifies it, in place of `Wake.Stop`, which would ask a second, serving-shaped fence that S's producers reject. After admission, `coldHandoverWith` posts that receipt's target as `Prior` to root's `/claim/handover`. Root's `ColdHandover.Run` takes `prior` as it is: it checks the successor's stamp and session above the prior's, same box and enrollment, the receipt and the prior's exact inventory, and never matches op ids. The participation slot opened at acknowledgement is discharged by the same evidence (C10). *Cost if wrong:* if C10 is refused, the completed target's slot denies serving; C10 is an activation gate, and the flags stay off.
57. **The instance directory is made by main's `PrepareState`** (finding 3). The install reads the claim fresh after `MintHeld`, checks its authority, and calls `ClaimRoleAssembly.PrepareState(ctx, installed, work, {DBPath})` under the install work, then restores into the materialized directory. On a non-Linux build `PrepareState` refuses, so the install refuses there; relocation is Linux-only. *Cost if wrong:* none beyond main's protocol.
58. **A later probe attempt is made only when root can launch it** (finding 4). The reader validates a later attempt at the current writer stamp. Main's `claimLaunchAuthority` still pins `install_stamp`, so until C11 `Preflight` answers `ErrLaterAttemptUnlaunchable` once P has opened, and the participant makes `probe-failed` at once. *Cost if wrong:* one probe attempt per target until C11; a failed P opening goes `probe-failed` sooner.
59. **Every durable build write rechecks the execution lease** (finding 7). `relocationBuildAuthority` is the claim at `installing` and the install stamp, the guard's capture, and main's `WorkSource.Local`. *Cost if wrong:* one claim read and one guard read per build write.
60. **`installed` and `probing` are bounded by real outcomes** (finding 10; corrects 52's promise). `installed_at` plus `ProbeDeadline` gives `stuck` from `installed`. The probe deadline gives `probe-failed`, then `stuck` at `ReleaseDeadline` while C1 is open. No automatic live-target replacement is claimed. *Cost if wrong:* an operator instead of a replacement, as ruling 26.
61. **Region HA's journals are census-opaque and swept by op** (finding 8). N9 adds `relocate` to `claimDataCensus`, and `sweepRelocationJournals` runs once per pass. *Cost if wrong:* a stale journal for a removed host sits under an opaque directory until the next pass reads its claim as gone.
62. **Each participant transition is made on a fresh read of the same installation** (finding 2). `Participant.sameInstallation` checks op, executor, phase, P, install stamp, incarnation, session and stamp. `RecordInventory` runs only when the claim's inventory is not already nested. *Cost if wrong:* one claim read per transition.
63. **C6's fallback is two safe outcomes** (finding 11). If the excluded target's slot was captured at its own install stamp, main's `CheckLocal` finds the complete installation and cleanup succeeds; `ClearStale` then removes the denial while the inert, held, never-reactivated installation waits for its `park-local`. If it was captured at an earlier stamp, the census refuses the row and the denial stands until `park-local`. Either way no writer can start there (`WakePhase` needs `op.exec`; the row is held; the stamp is never reactivated). *Cost if wrong:* an executable update may run on a box holding an inert installation, which the update path already tolerates for parked residue. (Rev 5, R5-2: the ported lifecycle property is withdrawn; the first outcome is tested in Task 8a.)
64. **Recovery verifies the env file's bytes** (finding 9). `hostfiles.Present` requires a regular file at the platform entry's size and digest, and absence for a deleted or missing entry.

65. *Withdrawn in rev 4.1: replaced by the instance-key plan rev 3's O2′ exactly (rewritten ruling 55).* **O2′ is exactly (a) or (b′)** (finding 1; supersedes 55; dependency IK-R-B). (a) The pinned manifest holds `instance.key`. (b′) The pinned manifest's `instance-key-adoption` platform item is a strictly decoded `AdoptionRecord`: v 1, host, incarnation, session and generation equal to the pinned holder's, and `key_sha256` equal to `sha256` of `EffectiveInstanceKey(configured env, pinned env item)`, which is `activator.MergeEnv(activator.ParseEnv(config), activator.ParseEnv(env))["CARLOS_INSTANCE_KEY"]`, the launch's own reading and layering. The configured env comes from `KeyEvidence.ConfiguredEnv`, rendered for the pinned release. Whichever source yields the key, it is accepted only through the writer's own adoption of it, and configuration is never evidence by itself. The digest is pinned as `FilesPin.KeySHA256`. After the held render the install computes the key again from the restored `<host>.env` and the rendered `<host>.config.env`, and refuses unless it has that digest. An unreadable env or adoption item is an error, never "no evidence". *Cost if wrong:* a host whose writer has not yet reported adoption (each new admission starts without a record) is `stuck` until its app restarts once, which is ruling 25's behaviour.
66. **Participation is discharged before any serving admission is possible, by binding, in every cleanup path** (findings 2 and 3; C10's text changed). Completion's hold release waits for `DischargeCompleted`, and the activator fence lifts after it. C10 keys the discharge by the persisted binding and runs it before ordinary cleanup, so after a restart `clearUntracked` discharges the completed relocation and never asks a serving-shaped stop that would replace the probe's fence. *Cost if wrong:* if C10 is refused, the hold stays and the host is unserved on the target; the pass alerts once (the gate, as before).
67. **A passed probe waiting for its stop is bounded** (finding 4). `ReleaseDeadline` after `Probe.At`, the op is `stuck` for an operator with everything held. *Cost if wrong:* an operator acts on a session whose stop root could not certify, which is the outcome Astra asks for.
68. **A deleted `EnvItem` installs as none** (finding 5). Install and repair remove any stale local env file. *Cost if wrong:* none.
69. *Withdrawn in rev 4.1: the shared parser is `instancekey.ParseEnv`.* **N10: the activator's env parser and layering are exported unchanged** (`ParseEnv`, `MergeEnv` in admintoken.go). They are the one implementation the pinner and the install use; the activator is not claim-owned code. *Cost if wrong:* none.

70. **C10 never falls through on an error** (Astra round 4). A failed claim read in `completedRelocationDischarge` is `(true, err)`, and `productionClaimLocal.cleanup` returns on any error from it, so no ordinary cleanup, serving-shaped stop or `BeginFence` runs while the claim read fails. The participation stays denied, the row stays held (ruling 66), and the next pass retries. *Cost if wrong:* none. A pass is lost to a transient read error.

71. **The probe stop never takes over another operation's fence** (K19; amended by 75, which replaces the session-only record and `FenceAndStopIfUnfenced` with an owned fence). `relocationStopProbe` installs its activator fence with `FenceAndStopIfUnfenced`. Another operation's fence is `ErrFenceHeld`: nothing is stopped and nothing is asked of root, and the participant retries on the next pass (the passed probe is bounded by ruling 67). Once installed, the fence's session is recorded under `<DataDir>/relocate/ops/<op>/probe-fence.json`, so a repeat of the same stop recognises its own fence and re-collects the stop evidence with `FenceAndStop` at the same generation. `ReleaseHold`'s `LiftFence` therefore only ever lifts this probe's fence. *Cost if wrong:* a probe whose stop meets a foreign fence waits for it, then goes `stuck` at `ReleaseDeadline` after the probe passed, for an operator.
72. **The relocation pass starts no relocation** (D8). `Worker.Start` is the operator's (`carlos ops host relocate`) and spec 3's placer's; the pass only replays. The pass's worker therefore has an `Admission` and a `Census` that refuse (`errRelocationNotStarted`), and rev 1's `relocationAppAdmission`, `localBoxReport` and `hostfloor.Read` belong to that starter's plan. *Cost if wrong:* none here; a starter binds its own.
73. **Moves' held-stage relay is census-opaque until moves classifies it** (K25, M-K25, N11). A relocation target whose stage is blocked leaves a request keyed by its host, and root's pass leaves an ack; both live under `moves/`, outside every installation. Region HA's `claimDataCensus` entry classifies `moves/held-stage` and `moves/held-staged` opaque, as N9 does `relocate`, so another host's empty installation still initialises on the box. *Cost if wrong:* the census does not look inside two relay directories whose contents root validates before any effect.
74. **Every task compiles and passes its tests at its own commit** (rev 5). Code lives in the earliest task that uses it; a later task may extend an earlier task's file, never the reverse. *Cost if wrong:* none.
75. **The probe stop's fence is owned** (Astra round 6 findings 1 and 2; amends 71). `relocationStopProbe` persists `{host, session, owner}` in `relocate/ops/<op>/probe-fence.json` before asking the activator, with a fresh random owner unless one is persisted for this host and session. `activator.FenceAndStopAs` installs only on an unfenced host, or meets again exactly the fence it installed under that owner at that generation, deciding under the lock that installs; any other fence is `ErrFenceHeld`, never replaced. `LiftFenceAs` lifts only that fence. A failed marker write installs nothing; a restart empties the activator, so a surviving owner matches no fence. *Cost if wrong:* a probe stop waits behind another operation's fence until ruling 67's bound.
76. **The target ends a completed relocation by marking it discharged** (Astra round 6 findings 2 and 3; extends 66). `relocationReleaseHold`: while the row is held for the op, the holder must still be the probe session, then main's discharge (C10), then `registry.ReleaseHold`; then `LiftFenceAs` under the persisted owner; then `hostclaim.MarkCompletedDischarged`. Once the row is no longer held for the op, a replay only lifts and marks; a missing row is refused. The journal sweep keeps a completed op's directory until the mark. *Cost if wrong:* a replay after a crash between the release and the mark repeats one lift.
77. **No successor relocation starts from an undischarged completion** (Astra round 6 finding 3; one barrier for every start since ruling 81). `RelocationStartGuard` refuses with `ErrPendingChore` while the serving op's `CompletedRelocation` is not `Discharged`, unless the start is a failover citing the completion box's fence (a dead box's slot binds nothing on the new target). *Cost if wrong:* a drain from a just-completed target waits one pass.
78. **The landing conversion is the worker's, under Step's checks** (Astra round 6 finding 4). `hostrelocate.Worker.ConvertLanding` checks this box's current roster entry (enrollment, `active`, region, no termination fence) as `Step` does, and converts only a landing into its own region. *Cost if wrong:* none.
79. **Task 10b is mandatory before activation** (Astra round 6 on R5-3). The source's row is held at its fence's close by Task 10b; relocation is not switched on anywhere until it has landed and its tests pass. *Cost if wrong:* none while dormant.
80. **A completion is finished from its record, the mark last** (Astra round 7 finding 1; amends 76). The pass hands `Finish` every serving claim whose `completed_relocation` names this box and is not `Discharged`, on every pass and independent of the row. `relocationReleaseHold`: while the row is held for the op, the holder must be the probe session, then the discharge, then `ReleaseHold`; then `LiftFenceAs` under the persisted owner; then `MarkCompletedDischarged`. Once the row is not held for the op, the discharge has happened (only this function releases a completed op's hold), so a replay skips it and lifts and marks. The journal sweep keeps the op's journals, with the fence owner, until the mark. *Cost if wrong:* if the discharge could be undone after the hold went, a replay would mark a box whose slot is not discharged and a successor's `Prepare` would answer `ErrLost`, which is the stuck state the mark prevents. Nothing in main releases a relocating hold, so this would take a new writer of `hold_op`.
81. **One discharge barrier for every start** (Astra round 7 finding 2; extends 77). `completionBarrier` is called by `RelocationStartGuard` and by `StartGuard` (N13, claim ask C12), so a move, delete, purge, placement or relocation from serving waits for the mark. The exemptions are a completion box on `lost` and a failover citing that box's fence. *Cost if wrong:* an operator's move or delete of a host that has just relocated waits one pass of the target's finish; if the target cannot finish (its discharge refused), every start waits until it can or the box is fenced.
82. **The completion pass runs whenever claim mode is on** (Astra round 8; binding, in the ledger). The completion pass (discharge, hold release, owned-fence lift, mark) cleans up a relocation that already happened, so it runs whenever the box holds an undischarged completion naming it, whatever `CARLOS_REGION_HA` says. Only starting relocations, the worker's and participant's passes and the new owners need the flag. With the flag off, or the owners unbound, the agent runs the smallest runtime that does this alone (`newCompletionRuntime`). It reads only the claims of the box's own registry rows and writes nothing on a box that never completed a relocation. When the box can never run its pass, the operator path is the existing loss path: terminate the box, or have it declared lost. Either one lifts the barrier through its exemption (checklist item 19); no console API or CLI is added. *Cost if wrong:* every claim-mode box reads its own hosts' claims once per pass, about every 30 seconds.

## L21: where the platform-provisioned `CARLOS_INSTANCE_KEY` belongs

**Recommendation: its own plan** (`docs/superpowers/plans/2026-10-10-instance-key-provision.md` on `instance-key-provision`, 151c4d94), as ruling 40 holds. **Correction from rev 1:** the key lives in `<host>.env`, the platform env file that also carries `CARLOS_ADMIN_TOKEN` and that the files manifest publishes as the platform item `EnvItem`. It does not live in appconfig's `<host>.config.env` or the `ApplyInstance` overlay, which rev 1 named. Stage B carries the three obligations that plan places on relocation:

- **O1** (dependency on C8, owner moves): `Establish` publishes `<host>.env`'s exact bytes before it returns, and an error fails the wake. Without it, a key minted into the env after the last manifest could be missing from the pin.
- **O2′** (ruling 55, Task 8b step 3; rev 2's O2 and ruling 54 withdrawn): the pinner accepts (a) `instance.key` or (b′) an adoption record bound to the pinned writer for the key the target delivers; the presence of a key in the env or the configuration is never evidence.
- **O3** (Task 8c): the install restores `EnvItem` verbatim (`hostfiles.ReadPlatform` then `writeFileSynced`, no edit, no mint), with a test. **O3′** (Task 8c): with a pinned key, the env the target will launch with must deliver exactly it (`instancekey.VerifyDelivered`). **O5** (Task 8a): the release's flush publishes the releasing writer's adoption item alone.

Stage B's cost without the L21 plan is unchanged from rev 1: a host whose app minted its key after its last manifest goes `stuck` rather than relocating (ruling 25).

## Global Constraints

- **Dormant.** Nothing changes on a box or console where `CARLOS_REGION_HA` is unset or not true (`regionHAEnabled`, boxrecord.go:25). The relocation owners open only with it on (claimrelocation.go:53) and with moves' C8 provider bound (ruling 53); root installs its relocating attempt reader only with it on (N2); the passes start only with it and `CARLOS_HOST_CLAIM` on; the console's chooser only with `Config.RegionHA`.
- **Activation gate (claim §1.1, L18).** Relocation does not merge until Task 11's joint round passes on the two-box model, and is not switched on until the claim confirms C10 and C12, C8 with O1 is registered, Task 10b has landed (R5-3, ruling 79), and the two-box run passes on a dev box (checklist item 12).
- **One implementation per concept; main's wins.** No second scanner, receipt verifier, roster reader, fence writer, inventory, retirement, marker publisher, participation controller or WorkSource. The probe is main's attempt path; the attempt journal is region HA's only because `OperationAttempts` is per kind. The install policy is region HA's only until C9.
- **Absence is never evidence.** A fence, receipt, pin, manifest, env item or inventory that cannot be read is an error.
- **No region HA file under a managed root names a host** (ruling 44): journals under `<DataDir>/relocate/ops/<op>/`, positions under `<DataDir>/relocate/release/<op>.json`, the build's scratch removed before the install.
- **Exact values** as the 1b-next plan: `FailoverPinDelay` 30 s, `ProbeDeadline` and `ReleaseDeadline` 10 min, `MaxTargetReplacements` 2, `MaxProbeAttempts` 3, obligation `relocation-release`, pin key `control/relocations/<host>/<op>/pin-<gen>.json`. New: hold status `relocating`; `attempts.json` and `install.json` under `relocate/ops/<op>/`; claim journal key `probe_stop`.
- **No new module dependencies. Do not add a method to `release.Store`.** Linux-only code in `*_linux.go` with a `!linux` stub; CI cross-compiles darwin, windows and linux/arm64.
- **Copy.** No user-facing copy. Log lines are operator-facing in the surrounding style.
- **Go environment.** `GOFLAGS=-buildvcs=false`; `GOCACHE=$TMPDIR/gocache` only if the sandbox refuses the default; socket tests (`listen unix`) need the sandbox off and `TMPDIR=$(mktemp -d /tmp/k.XXXX)`, removed afterwards; tests niced and targeted (`nice -n 19 go test ./pkg -run X -count=1`). No sweeps.
- **Gate before each commit:** `go build ./... && go vet ./<pkgs>/ && gofmt -l <dirs>` (empty), the task's tests (its "Run the tests" step), then `GOOS=darwin go build ./... && GOOS=windows go build ./...` and `GOOS=windows go vet` of the task's packages (tests included).
- Commit messages: lowercase `area:` prefix, a sentence stating the behaviour, a blank line, `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`. Branch `region-ha-1b-next-build`. Merging is Paul's, through `amadan branch merge`, after Task 11.

## Review Focus

1. **A probe admission certifying the wrong predecessor.** `PredecessorCertified` only on P's opening after this operation's verified release. Task 8d `TestRelocationSelectCertifiesOnlyPsOpeningAfterItsRelease`.
2. **The target's row minted or kept for an installation that is not this box's**, or minted over existing host state. Task 8c `TestMintHeldBindsTheRowToTheInstallStamp`, `TestRelocationInstallFromAnEmptyTargetThroughTheProductionCensus`.
3. **A release returned from a writers-stopped witness alone.** Task 8a `TestReleaseNeverReturnsBeforeRootsReceipt`.
4. **A later probe attempt reopening P.** Task 8d `TestRelocationSelectNeverReopensP`.
5. **An install write after the participation lost its lease.** Task 8c `TestRelocationInstallStopsWhenTheLeaseIsLost`.
6. **An attempt counted while root cannot launch it.** Task 8d `TestParticipantCountsNoAttemptWhileRootRefusesTheKind`.
7. **The probe's session left running, or the host left unserved, after the serving CAS.** Task 9 `TestRelocationStopProbeFencesStopsAndReadsRootsReceipt`, `TestRelocationReleaseHoldWaitsForDischarge`, `TestRelocationCompletionDischargesParticipationWithoutRestart`, `TestRelocationCompletedHandoverRoutesOnlyTheCompletedPrior`; the two-box run is checklist item 12 (R5-4).

## File Structure

Non-test files only; each task lists its tests.

| Path | Responsibility | Task |
|---|---|---|
| `internal/hostclaim/relocation.go` | `Probe.At`; `CompleteRelocation` requires the probe stop, journals `completed_relocation` and, for a converted landing, `released_move` | 8a |
| `internal/hostclaim/relocation_probestop.go` (new) | `ProbeStop`, `RecordProbeStop`, `CompletedRelocation`, `ReadCompletedRelocation`, `ToInstalledAt` | 8a |
| `internal/hostrelocate/participant.go` | `Effects.Preflight`, `Effects.EndProbe`; the gate; the probe-stop branch; `sameInstallation`; `ErrLaterAttemptUnlaunchable`; `CertifiedFor` | 8a |
| `internal/hostrelocate/worker.go` | Completion waits for `probe_stop`; the `installed` and passed-probe bounds (8a); `ConvertLanding` and the no-target bound (10) | 8a, 10 |
| `internal/host/claimparticipation_relocation.go` (new, N1) | `Acknowledged` (8a), `DischargeCompleted` (9), `boundAssembly` (10) | 8a, 9, 10 |
| `internal/host/claimparticipation.go` | N12 (8a); C10's binding argument to `cleanup` (9) | 8a, 9 |
| `internal/host/relocationeffects.go` | Rewritten: main's participation; `Release` in ruling 28's order; `Preflight`, `EndProbe`; `Finish` is the hold release | 8a |
| `internal/host/relocationassembly.go` (new) | `RelocationActivator`, `RelocationAssemblyConfig`, `(ClaimAssembly) RelocationEffects`, paths, `relocationFlushDB`, `relocationPreflight`; each later provider is set by its task | 8a to 9 |
| `internal/host/relocationflush.go` | Positions keyed by op (`validOpID`); O5 | 8a |
| `internal/host/claimcensus.go` | N9 (8a), N11 (8c) | 8a, 8c |
| `internal/host/relocationsweep.go` (new) | `sweepRelocationJournals` | 8a |
| `internal/hostrelocate/pin.go` | O2′ | 8b |
| `internal/host/relocationinstall.go` (new) | Activation and the build authority (8b); the install, `VerifyLocal`, `Receipt`, the install policy and source (8c) | 8b, 8c |
| `internal/host/relocationbuild.go` (new) | `relocationBuild`, `relocationBuildP`, `authorityStore`, the build's scratch, `readInstallManifest`, `PreparedFromInstallManifest` | 8b |
| `internal/hostbox/reconcile_adapter.go` (N4) | `ownedRow` extracted; `MintHeld` | 8c |
| `internal/provision/reconcile.go` | `routeFor` exported as `RouteFor` | 8c |
| `internal/registry/registry.go` | `HoldStatuses["relocating"]` | 8c |
| `internal/hostfiles/present.go` (new) | `Present` | 8c |
| `internal/host/claimowners.go` (N3) | `publishFresh`, `freshEvidence` | 8d |
| `internal/host/claimlaunch_production.go` (N2) | The relocating attempt reader with region HA on | 8d |
| `internal/host/relocationwake.go` (new) | `RelocationWakeInputs` | 8d |
| `internal/host/relocationattempts.go` (new) | `relocationProbeAttempts`, `relocationAttemptReader` | 8d |
| `internal/host/relocationowners.go` (new) | `RelocationSource`, refusals, hooks, `relocationAdmit` (8d); `relocationStopProbe`, the probe stop's persisted fence owner, `relocationReleaseHold` with its discharge mark (9) | 8d, 9 |
| `internal/host/claimparticipation_completed.go` (new, C10) | `completedRelocationDischarge` | 9 |
| `internal/host/claimparticipation_stale.go` | C10's binding at `clearUntracked` | 9 |
| `internal/host/relocationhandover.go` (new, N6) | `relocationCompletedHandover`, `writerSessionReceipt` | 9 |
| `internal/host/claimhandover_transport.go`, `claimhandover_crossbox.go`, `claimconstruction.go` (N6) | `coldHandoverWith`; the completed branch of `wireClaimAdmission` | 9 |
| `internal/host/relocatepass.go` (new) | Stores, leases, the config, the runtime, the pass, the conversion, the registration and the agent's start | 10 |
| `internal/host/relocationlanding.go` (new) | `CommittedLandingRecords` | 10 |
| `internal/host/claimrelocation.go` (N5), `agent.go` | `SetServingSources` inside the gate; the source registered and the pass started | 10 |
| `internal/edgesfile/snapshot.go` (new) | The live placement read, moved from the console | 10 |
| `internal/console/` (`instancesplacement.go`, `boxchoice.go`, `apiinstances.go`, `boxselect.go`, `regiondefault.go`, `regioncandidates.go`, `claim_runtime.go`) | Read through `edgesfile`; the create door's chooser with region HA on | 10 |

---

### Task 8a: Main's participation owner, the release providers, and the probe-stop primitives

Region HA reads main's one participation controller per box instead of opening its own (ruling 42), and the release runs in claim Plan 11's order (ruling 28). The claim's probe-stop primitives, the participant's preflight gate and probe-stop branch, and the worker's bounds land here too, because `RelocationEffects` implements `hostrelocate.Effects` in this task and every later task builds on those types (K1, K2, K5: rev 4.2 had them in Tasks 8d and 9). Stage A's controller set and its two tests are deleted. The journals are census-opaque (N9) and swept by op (ruling 61), release positions are keyed by op with one op-id check (`validOpID`, D5c), and the flush publishes the releasing writer's adoption item alone (O5). N12 is a test seam in main's participation owner. Rev 5.1 adds the activator's owned fence (ruling 75), the completed relocation's discharge mark and the one barrier both start guards call (rulings 77 and 81; `StartGuard`'s call is N13, claim ask C12), and keeps a completed op's journals until that mark (ruling 76).

Order notes:

- `RelocationEffects` is complete in shape here. Its later providers are set by the task that writes them: `BuildP` (8b), `Install`, `VerifyLocal` and `Receipt` (8c), `Admit` (8d), `StopProbe` and `ReleaseHold` (9). `PreflightKind` is set here (K3).
- `DischargeCompleted` (N1's third accessor) is Task 9's, where C10 lands (K15). `boundAssembly` is Task 10's, its first user.
- The binding check on an acknowledgement (op, incarnation, host) lives once, in `RelocationEffects.Acknowledge` (D5d).

**Files:**
- Create: `internal/activator/fenceowner_test.go`, `internal/host/claimparticipation_relocation.go`, `internal/host/relocationassembly.go`, `internal/host/relocationcensus_test.go`, `internal/host/relocationflush_adoption_test.go`, `internal/host/relocationparticipation_linux_test.go`, `internal/host/relocationsweep.go`, `internal/host/relocationsweep_test.go`, `internal/hostclaim/relocation_probestop.go`, `internal/hostclaim/relocation_probestop_test.go`, `internal/hostrelocate/participant_gate_test.go`, `internal/hostrelocate/worker_bounds_test.go`
- Modify: `internal/activator/activator.go` (`fenceOwners`), `internal/activator/maintenance.go` (`FenceAndStopAs`, `LiftFenceAs`), `internal/host/claimcensus.go` (N9), `internal/host/claimparticipation.go` (N12 only), `internal/host/relocationeffects.go`, `internal/host/relocationeffects_test.go`, `internal/host/relocationflush.go`, `internal/hostclaim/ops.go` (N13: `StartGuard` calls `completionBarrier`), `internal/hostclaim/relocation.go`, `internal/hostclaim/relocation_test.go` (each `CompleteRelocation` preceded by `RecordProbeStop`), `internal/hostrelocate/participant.go`, `internal/hostrelocate/participant_test.go` (the fake's `Finish` marks the completion discharged, as production's hold release does), `internal/hostrelocate/worker.go`, `internal/hostrelocate/worker_test.go` (`TestWorkerDrivesADrain` waits for the probe stop)
- Delete: `internal/host/relocationcontrollers_linux_test.go`, `internal/host/relocationlifecycle_linux_test.go` (they test stage A's controller set, which this task deletes, ruling 42)

**Interfaces:**
- Consumes: main's `productionClaimLocal` (`Prepare`, `prepareWith`, `slots`, `claimParticipation`: claimparticipation.go); `execlease.State`, `ErrLost`, `ErrInactive`, `InspectLocal`; `ClaimAssembly` as `Build` binds it, `localStopIdentity`, `ClaimWakeAssembly.Producers`, `get`, `Roles` (`Preflight`, `PreflightKind`); `ClaimAssembly.WritersStopped`; `CollectClaimStop`; `StopRequest.Recover`; `ReleaseObligation`; `ReleaseFlushFiles`; `genselect.Select`, `Plan.MaxLevel0TXID`; `activator.Classify`; `provision.InstanceDir`; hostclaim's `requireRelocation`, `readJournal`, `journalJSON`, `isHex64`, `ToInstalled`, `MarkStuck`, `RelocationStartGuard`; the activator's fence map and `fenceAndStop` (maintenance.go); `instancekey` (IK-1: `Binding`, `ParseAdoption`, `Binds`, `AdoptionItem`, `AdoptionSuffix`).
- Produces: `hostclaim.ProbeStop`, `RecordProbeStop`, `Probe.At`, `CompletedRelocation`, `JournalCompleted`, `ReadCompletedRelocation`, `ToInstalledAt`, `CompleteRelocation`'s probe-stop gate and `released_move`; `CompletedRelocation.Discharged`, `MarkCompletedDischarged`, `completionBarrier`, called by `RelocationStartGuard` and `StartGuard` (rulings 77, 81; N13); `activator.(*Service).FenceAndStopAs`, `LiftFenceAs` (ruling 75); `hostrelocate.Effects.Preflight` and `EndProbe`, `ErrLaterAttemptUnlaunchable`, `Participant.sameInstallation`, `CertifiedFor`, the worker's probe-stop wait and its `installed` and passed-probe bounds; `(*productionClaimLocal).Acknowledged` (N1), the N12 seam (`lockRoot`, `lockDir`, `updateFloor`); `RelocationActivator`, `RelocationAssemblyConfig`, `(ClaimAssembly) RelocationEffects`, `relocationPreflight`, `relocationPathsFor`, `relocationHostPaths`, `relocationFlushDB`; the rewritten `RelocationEffects`; `validOpID`; `sweepRelocationJournals`, which keeps a completed op's journals until its discharge mark (ruling 76).

- [ ] **Step 1: Write the failing tests**

The release tests drive `RelocationEffects.Release` over recording providers (`effectsFixture`). `TestRelocationAcknowledgesThroughMainsParticipation` runs main's real `productionClaimLocal` in agent mode over real hostexec controllers, a signed roster and the real census, with its locks under the N12 seam. It is Linux-only and runs inside the sandbox.

New tests: `TestFenceAndStopAsMeetsOnlyItsOwnFence`, `TestAPlainFenceTakesOwnershipAway`, `TestLiftFenceAsLiftsOnlyTheOwnersFence`, `TestRelocationJournalsOfACompletedOpStayUntilItsDischarge`, `TestRelocationSuccessorWaitsForTheCompletedDischarge`, `TestMoveSuccessorWaitsForTheCompletedDischarge`, `TestCensusInitializesWithOldRelocationJournals`, `TestReleaseFlushPublishesOnlyTheReleasingWritersAdoption`, `TestRelocationAcknowledgesThroughMainsParticipation`, `TestRelocationJournalsAreSweptWhenTheirOpEnds`, `TestCompleteRelocationRequiresTheProbeStop`, `TestCompleteRelocationJournalsReleasedMoveForAConvertedLanding`, `TestToInstalledAtJournalsItsStart`, `TestParticipantCountsNoAttemptWhileRootRefusesTheKind`, `TestParticipantFailsAProbeRootCannotRelaunch`, `TestParticipantRecordsItsReceiptAfterAnEffectWroteTheClaim`, `TestParticipantEndsNoProbeWithoutItsLease`, `TestParticipantRecordsNoProbeStopWhileRootRefuses`, `TestWorkerBoundsAPassedProbeAwaitingItsStop`, `TestWorkerBoundsAnUntimedPassedProbeFromProbingSince`, `TestWorkerBoundsAnInstallThatNeverProbes`, `TestWorkerBoundsARefusedProbe`, `TestReleaseStopsWritersAndFlushesBeforeItQueues`, `TestReleaseNeverReturnsBeforeRootsReceipt`, `TestReleaseAfterARestartRecoversTheRecordedOwner`, `TestEnsureLocalRepairsOnlyUnderTheActiveStampBeforePOpens`.

`internal/host/relocationcensus_test.go` (new):

```go
//go:build unix

package host

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// Astra round 2 finding 8, ruling 61: an empty installation initialises with
// a previous relocation's journals present under relocate/ (N9 classifies
// the directory as the claim classifies its own journals); without the
// classification the same tree refuses, which is the defect.
func TestCensusInitializesWithOldRelocationJournals(t *testing.T) {
	ctx := t.Context()
	r := claimCensusBox(t)
	reg, err := registry.Open(filepath.Join(r.DataDir, "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	inventory, err := hostbox.OpenStopInventoryDB(filepath.Join(r.DataDir, ".hostclaims", "inventory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer inventory.Close()
	launches, err := hostbox.OpenLaunchJournal(filepath.Join(r.DataDir, ".hostclaims", "launches.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer launches.Close()
	for path, body := range map[string]string{
		"relocate/ops/op-old/install.json":     `{"v":1,"host":"old.example","op":"op-old"}`,
		"relocate/ops/op-old/attempts.json":    `{"v":1,"host":"old.example","op":"op-old"}`,
		"relocate/release/op-old.json":         `{"v":1,"request":{"Host":"old.example"}}`,
		"relocate/build/op-old/old.example.db": "scratch",
	} {
		full := filepath.Join(r.DataDir, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	store := release.NewDirStore(t.TempDir())
	created := time.Date(2026, 10, 7, 0, 0, 0, 0, time.UTC)
	record := provision.Record{Schema: 1, Host: "shop.example", Slug: "shop", App: "app", Account: "acct", Region: "ie", Channel: "stable", CreatedAt: created}
	if err := provision.CreateRecord(ctx, store, record); err != nil {
		t.Fatal(err)
	}
	key := provision.RecordKey(record.Account, record.App, record.Host)
	obs, err := hostclaim.Read(ctx, store, record.Host)
	if err != nil {
		t.Fatal(err)
	}
	obs, err = hostclaim.Update(ctx, store, obs, hostclaim.Adopt(hostclaim.NewHolder{Family: "instance", Key: key, Account: record.Account, App: record.App, Host: record.Host, Region: record.Region, CreatedAt: created}, "box", nil, nil, "adopt", func() string { return "id" }))
	if err != nil {
		t.Fatal(err)
	}
	selected := hostbox.RecordSelection{Host: record.Host, Incarnation: obs.Claim.Holder.Incarnation}
	census := hostbox.EmptyInstallationCensus{Inventory: inventory, Registry: reg, Launches: launches, Box: "box", Enrollment: "enrollment", DirectoryRevision: "1",
		Roots: map[string]string{"data": r.DataDir, "opt": r.OptDir, "units": r.UnitsDir}, SharedPaths: claimGlobalSharedPaths(r)}
	unclassified := census
	unclassified.SharedPaths = map[string][]string{}
	for root, entries := range claimGlobalSharedPaths(r) {
		for _, e := range entries {
			if e != "relocate" {
				unclassified.SharedPaths[root] = append(unclassified.SharedPaths[root], e)
			}
		}
	}
	if err := unclassified.Initialize(ctx, obs, selected); !errors.Is(err, hostbox.ErrTypedInventory) {
		t.Fatalf("without N9 the journals were accepted: %v", err)
	}
	if err := census.Initialize(ctx, obs, selected); err != nil {
		t.Fatalf("initialisation with old relocation journals: %v", err)
	}
}
```

`internal/host/relocationflush_adoption_test.go` (new):

```go
package host

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/instancekey"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// O5 (instance-key plan rev 3): the release flush publishes the adoption
// record in the same commit as the env item only when it binds exactly the
// releasing writer; a stale record, or none, publishes none.
func TestReleaseFlushPublishesOnlyTheReleasingWritersAdoption(t *testing.T) {
	ctx := context.Background()
	const host = "shop.example"
	writer := instancekey.Binding{Host: host, Incarnation: "inc-1", Session: 6, Generation: "g6"}
	for _, tc := range []struct {
		name   string
		record []byte // nil is no file
		want   bool
	}{
		{"the releasing writer's record", instancekey.AdoptionRecord(writer, instancekey.SourcePlatform, instancekey.Digest("k1")), true},
		{"a stale record from session 5", instancekey.AdoptionRecord(instancekey.Binding{Host: host, Incarnation: "inc-1", Session: 5, Generation: "g5"}, instancekey.SourcePlatform, instancekey.Digest("k1")), false},
		{"a malformed record", []byte(`{"v":1}`), false},
		{"no record", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := release.NewDirStore(t.TempDir())
			reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { reg.Close() })
			if err := reg.Upsert(registry.Route{Host: host, Kind: "service", Addr: "10.0.0.1:3000", Status: "ready", Hibernate: true}); err != nil {
				t.Fatal(err)
			}
			dir, envDir := t.TempDir(), t.TempDir()
			if err := os.WriteFile(filepath.Join(envDir, host+".env"), []byte("CARLOS_INSTANCE_KEY=k1\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.record != nil {
				if err := os.WriteFile(filepath.Join(envDir, host+instancekey.AdoptionSuffix), tc.record, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			f := ReleaseFlushFiles{Data: data, Registry: reg, FilesDir: func(string) string { return dir }, EnvPath: func(h string) string { return filepath.Join(envDir, h+".env") }}
			obs := hostclaim.Observed{Host: host, Claim: &hostclaim.Claim{Host: host, Holder: &hostclaim.Holder{Location: "instances/" + host + "/inc", Incarnation: "inc-1", Session: 6, Generation: "g6"}}}
			seq, err := f.Flush(ctx, obs)
			if err != nil {
				t.Fatal(err)
			}
			prefix := "instances/" + host + "/inc/files/g6/"
			m, ok, err := hostfiles.Load(ctx, data, prefix)
			if err != nil || !ok || m.Seq != seq {
				t.Fatalf("manifest: %v %v", ok, err)
			}
			got, err := hostfiles.ReadPlatform(ctx, data, prefix, m, instancekey.AdoptionItem, nil)
			if tc.want && (err != nil || string(got) != string(tc.record)) {
				t.Fatalf("the writer's record was not published: %q %v", got, err)
			}
			if !tc.want && err == nil {
				t.Fatalf("a record not the releasing writer's was published: %q", got)
			}
		})
	}
}
```

`internal/host/relocationparticipation_linux_test.go` (new):

```go
//go:build linux

package host

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostactors"
	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
	execlease "github.com/carlosframework/platform/internal/hostexec"
	"github.com/carlosframework/platform/internal/hostguard"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

const participationHost = "shop.example"

// participationBox is box "dst" of a relocation of shop.example from
// "src", with main's participation owner as production builds it: a real
// productionClaimLocal in agent mode over a DirStore control bucket with a
// signed roster, real hostexec controllers (their locks under the N12 test
// seam), the real census over empty roots, the launch journal, and a
// recording transport where root would be asked for a stop.
type participationBox struct {
	t        *testing.T
	store    *release.DirStore
	data     string
	actor    hostbox.Actor
	guard    hostguard.Guard
	p        *productionClaimLocal
	stops    int // stops asked of root
	census   *hostbox.EmptyInstallationCensus
	launches *hostbox.LaunchJournal
}

func newParticipationBox(t *testing.T) *participationBox {
	t.Helper()
	ctx := t.Context()
	b := &participationBox{t: t, store: release.NewDirStore(t.TempDir()), data: t.TempDir()}
	for _, name := range []string{"hostguard", ".hostexec"} {
		if err := os.Mkdir(filepath.Join(b.data, name), 0o770); err != nil {
			t.Fatal(err)
		}
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	enrollment := func(box string) string { return strings.Repeat(map[string]string{"src": "b", "dst": "c"}[box], 32) }
	roster := hostactors.Roster{V: 1, DeploymentBucket: "bucket", Revision: 4, Regions: map[string]hostactors.Region{"ie": {Account: "123", AWSRegion: "eu-west-1"}},
		Boxes: map[string]hostactors.Box{}, Consoles: map[string]hostactors.Console{}, Holds: map[string]hostactors.Reservation{}, Activations: map[string]hostactors.Reservation{}}
	for _, box := range []string{"src", "dst"} {
		roster.Boxes[box] = hostactors.Box{Enrollment: enrollment(box), Namespace: "platform", BoxID: box, Label: box, Region: "ie", Pool: "default",
			Cloud: hostactors.Cloud{Provider: "aws", Account: "123", Region: "eu-west-1", InstanceID: "i-" + box}, EvidenceSHA256: strings.Repeat("c", 64), State: "active"}
	}
	raw, err := release.SignRootEnvelope(release.RootSigner(key), roster)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.store.Put(ctx, hostactors.Key, raw, ""); err != nil {
		t.Fatal(err)
	}
	b.actor = hostbox.Actor{Box: "dst", Enrollment: enrollment("dst"), Region: "ie", Revision: 4}

	created := time.Date(2026, 10, 7, 1, 0, 0, 0, time.UTC)
	nh := hostclaim.NewHolder{Family: "instance", Key: "apps/acct/app/instances/" + participationHost + ".json", Account: "acct", App: "app", Host: participationHost, Region: "ie", RecordRegion: "ie", CreatedAt: created}
	body := []byte(`{"host":"` + participationHost + `","account":"acct","app":"app","region":"ie","created_at":"2026-10-07T01:00:00Z"}`)
	obs, err := hostclaim.Read(ctx, b.store, participationHost)
	if err != nil {
		t.Fatal(err)
	}
	for _, tr := range []func(*hostclaim.Claim) error{
		hostclaim.BeginCreateOn(nh, body, "c1", "console", created, hostclaim.ExecutorSelection{Box: "src", Enrollment: enrollment("src")}),
		hostclaim.CompleteCreate("c1", "src"),
		hostclaim.AdmitWriter(hostclaim.Admission{Box: "src", Mode: "cold", NewGeneration: "g1", Region: "ie", KeepStamp: true}),
		func(c *hostclaim.Claim) error {
			c.Op = hostclaim.Op{Kind: hostclaim.KindRelocating, ID: "rel-1", Phase: hostclaim.PhaseInstalling, Exec: "dst", Participants: []string{"src", "dst"},
				Intent: map[string]string{"region": "ie", "source_box": "src", "target_box": "dst", "target_enrollment": enrollment("dst")}}
			return nil
		},
	} {
		if obs, err = hostclaim.Update(ctx, b.store, obs, tr); err != nil {
			t.Fatal(err)
		}
	}
	locks := t.TempDir()
	for _, name := range []string{"hostguard", "hostexec"} {
		if err := os.Mkdir(filepath.Join(locks, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	b.guard = hostguard.Guard{DataDir: b.data, LockDir: filepath.Join(locks, "hostguard"), Claims: hostguard.StoreReader{Store: b.store}}
	inventory, err := hostbox.OpenStopInventoryDB(filepath.Join(t.TempDir(), "inventory.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { inventory.Close() })
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	launches, err := hostbox.OpenLaunchJournal(filepath.Join(t.TempDir(), "launches.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { launches.Close() })
	b.launches = launches
	b.census = &hostbox.EmptyInstallationCensus{Inventory: inventory, Registry: reg, Launches: launches, Box: "dst", Enrollment: b.actor.Enrollment, DirectoryRevision: "4",
		Roots: map[string]string{"data": b.data, "opt": t.TempDir(), "units": t.TempDir()}, SharedPaths: map[string][]string{"data": {".hostexec", "hostguard"}}}
	a := &ClaimAssembly{Claims: b.store, Guard: b.guard, Wake: &ClaimWakeAssembly{}, Launches: launches, Reconcile: &hostbox.ReconcileAdapter{Census: b.census},
		collectStop: func(context.Context, StopRequest, StopDrainer) (StopResult, error) {
			b.stops++
			return StopResult{}, errors.New("root: no stop in this fixture")
		}}
	b.p = &productionClaimLocal{Resources: ClaimRuntimeResources{Mode: "agent", DataDir: b.data, OptDir: t.TempDir()}, Identity: handoverRecoveryIdentity(t, b.actor),
		Directory: hostactors.Directory{Store: b.store, PublicKey: pub, Bucket: "bucket"}, Store: b.store, slots: map[string]*claimParticipation{},
		assembly: a, lifetime: ctx, lockRoot: locks}
	t.Cleanup(b.closeAll)
	return b
}

func (b *participationBox) read() hostclaim.Observed {
	b.t.Helper()
	o, err := hostclaim.Read(context.Background(), b.store, participationHost)
	if err != nil {
		b.t.Fatal(err)
	}
	return o
}

func (b *participationBox) update(tr func(*hostclaim.Claim) error) hostclaim.Observed {
	b.t.Helper()
	o, err := hostclaim.Update(context.Background(), b.store, b.read(), tr)
	if err != nil {
		b.t.Fatal(err)
	}
	return o
}

// records is the box's .hostexec records.
func (b *participationBox) records() []string {
	b.t.Helper()
	entries, err := os.ReadDir(filepath.Join(b.data, ".hostexec"))
	if err != nil {
		b.t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

// closeAll stands for the agent's exit: every open controller is closed.
func (b *participationBox) closeAll() {
	b.p.mu.Lock()
	slots := b.p.slots
	b.p.mu.Unlock()
	for _, s := range slots {
		if s.Controller != nil {
			_ = s.Controller.Close(context.Background())
		}
	}
}

// Finding 1, ruling 42: one controller per {host, op}, whichever asks
// first. The relocation pass's acknowledgement (Acknowledged, through
// RelocationEffects) and main's participation (Prepare, as the loop and
// WorkSource.Prepare call it) open or reuse the box's one slot: one
// .hostexec record, one lease, one controller id. When the op ends without
// the box, main's next Prepare closes the controller, runs its cleanup,
// clears the record and drops the slot, and the relocation's Ready refuses.
func TestRelocationAcknowledgesThroughMainsParticipation(t *testing.T) {
	for _, first := range []string{"relocation pass", "participation loop"} {
		t.Run(first+" first", func(t *testing.T) {
			ctx := t.Context()
			b := newParticipationBox(t)
			obs := b.read()
			effects := &RelocationEffects{Participation: b.p.Acknowledged}
			var ack hostclaim.ExecutionAcknowledgement
			acknowledge := func() {
				t.Helper()
				var err error
				if ack, err = effects.Acknowledge(ctx, obs); err != nil {
					t.Fatalf("acknowledge: %v", err)
				}
			}
			participate := func() {
				t.Helper()
				if err := b.p.Prepare(ctx, obs); err != nil {
					t.Fatalf("main's Prepare: %v", err)
				}
			}
			if first == "relocation pass" {
				acknowledge()
				participate()
			} else {
				participate()
				acknowledge()
			}
			b.p.mu.Lock()
			slot := b.p.slots[participationHost]
			n := len(b.p.slots)
			b.p.mu.Unlock()
			if slot == nil || n != 1 || slot.Controller == nil {
				t.Fatalf("want one slot with a controller, have %d", n)
			}
			opened, err := slot.Controller.Ready(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if ack.Op != "rel-1" || ack.ControllerID != opened.ControllerID || ack.LeaseETag == "" || ack.LeaseETag != opened.LeaseETag || ack.Enrollment != b.actor.Enrollment {
				t.Fatalf("the acknowledgement is not main's controller: %+v, opened %+v", ack, opened.Binding)
			}
			again, err := effects.Acknowledge(ctx, obs)
			if err != nil || again.ControllerID != ack.ControllerID || again.LeaseETag != ack.LeaseETag {
				t.Fatalf("a second acknowledgement saw another controller: %+v %v", again, err)
			}
			if err := effects.Ready(ctx, obs); err != nil {
				t.Fatalf("ready: %v", err)
			}
			if got := b.records(); len(got) != 1 || got[0] != participationHost+".json" {
				t.Fatalf("records %v", got)
			}

			// The op ends without this box: the source serves again.
			dropped := b.update(func(c *hostclaim.Claim) error {
				c.Op = hostclaim.Op{Kind: hostclaim.KindServing, Exec: "src", Participants: []string{"src"}}
				return nil
			})
			if err := b.p.Prepare(ctx, dropped); err != nil {
				t.Fatalf("main's Prepare did not discharge the participation: %v", err)
			}
			if !slot.CleanupSucceeded || len(b.p.slots) != 0 || len(b.records()) != 0 {
				t.Fatalf("the participation outlived its op: cleanup=%v slots=%d records=%v", slot.CleanupSucceeded, len(b.p.slots), b.records())
			}
			if err := effects.Ready(ctx, dropped); !errors.Is(err, hostbox.ErrChanged) {
				t.Fatalf("ready after the op ended: %v", err)
			}
			if _, err := execlease.InspectLocal(b.data, participationHost); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("record: %v", err)
			}
		})
	}
}
```

`internal/host/relocationsweep_test.go` (new):

```go
package host

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// Ruling 61: a relocation journal lives while its op runs. Once the host's
// claim runs another op, or the claim is gone, the sweep removes the op's
// install and attempt journals, its release positions and its build
// scratch. The live op's files stay, and a journal whose host cannot be
// read stays and is reported: absence is never evidence.
func TestRelocationJournalsAreSweptWhenTheirOpEnds(t *testing.T) {
	ctx := t.Context()
	store := release.NewDirStore(t.TempDir())
	created := time.Date(2026, 10, 7, 0, 0, 0, 0, time.UTC)
	record := provision.Record{Schema: 1, Host: "shop.example", Slug: "shop", App: "app", Account: "acct", Region: "ie", Channel: "stable", CreatedAt: created}
	if err := provision.CreateRecord(ctx, store, record); err != nil {
		t.Fatal(err)
	}
	obs, err := hostclaim.Read(ctx, store, record.Host)
	if err != nil {
		t.Fatal(err)
	}
	obs, err = hostclaim.Update(ctx, store, obs, hostclaim.Adopt(hostclaim.NewHolder{Family: "instance", Key: provision.RecordKey(record.Account, record.App, record.Host),
		Account: record.Account, App: record.App, Host: record.Host, Region: record.Region, CreatedAt: created}, "src", nil, nil, "adopt", func() string { return "id" }))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = hostclaim.Update(ctx, store, obs, func(c *hostclaim.Claim) error {
		c.Op = hostclaim.Op{Kind: hostclaim.KindRelocating, ID: "rel-live", Phase: hostclaim.PhaseInstalling, Exec: "dst", Participants: []string{"src", "dst"},
			Intent: map[string]string{"region": "ie", "source_box": "src", "target_box": "dst"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	data := t.TempDir()
	files := map[string]string{
		"relocate/ops/rel-live/install.json":      `{"v":1,"host":"shop.example","op":"rel-live"}`,
		"relocate/ops/rel-old/install.json":       `{"v":1,"host":"shop.example","op":"rel-old"}`,
		"relocate/ops/rel-old/attempts.json":      `{"v":1,"host":"shop.example","op":"rel-old"}`,
		"relocate/ops/rel-gone/attempts.json":     `{"v":1,"host":"gone.example","op":"rel-gone"}`,
		"relocate/ops/rel-torn/install.json":      `{"v":1,"host":`,
		"relocate/release/rel-live.json":          `{"request":{"Host":"shop.example"}}`,
		"relocate/release/rel-old.json":           `{"request":{"Host":"shop.example"}}`,
		"relocate/build/rel-live/shop.example.db": "scratch",
		"relocate/build/rel-old/shop.example.db":  "scratch",
	}
	for path, body := range files {
		full := filepath.Join(data, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := sweepRelocationJournals(ctx, data, store); err == nil {
		t.Fatal("a torn journal was not reported")
	}
	for path := range files {
		_, err := os.Stat(filepath.Join(data, filepath.FromSlash(path)))
		live := filepath.Base(filepath.Dir(path)) == "rel-live" || filepath.Base(path) == "rel-live.json" || filepath.Base(filepath.Dir(path)) == "rel-torn"
		switch {
		case live && err != nil:
			t.Errorf("%s was swept while its op runs or its host is unread: %v", path, err)
		case !live && !errors.Is(err, os.ErrNotExist):
			t.Errorf("%s survived the end of its op: %v", path, err)
		}
	}
	for _, dir := range []string{"relocate/ops/rel-old", "relocate/ops/rel-gone", "relocate/build/rel-old"} {
		if _, err := os.Stat(filepath.Join(data, filepath.FromSlash(dir))); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s was left behind: %v", dir, err)
		}
	}
	// A second pass over what is left removes nothing more and still
	// reports the torn journal.
	if err := sweepRelocationJournals(ctx, data, store); err == nil {
		t.Fatal("the torn journal stopped being reported")
	}
	if _, err := os.Stat(filepath.Join(data, "relocate/ops/rel-live/install.json")); err != nil {
		t.Fatalf("the second pass swept the live op: %v", err)
	}
}

// Ruling 76: the op a serving claim records as completed keeps its
// journals, the probe stop's fence owner among them, until the completed
// relocation is marked discharged, so the hold release always finds the
// owner it lifts under. Then the next sweep removes them.
func TestRelocationJournalsOfACompletedOpStayUntilItsDischarge(t *testing.T) {
	ctx := t.Context()
	store := release.NewDirStore(t.TempDir())
	created := time.Date(2026, 10, 7, 0, 0, 0, 0, time.UTC)
	record := provision.Record{Schema: 1, Host: "shop.example", Slug: "shop", App: "app", Account: "acct", Region: "ie", Channel: "stable", CreatedAt: created}
	if err := provision.CreateRecord(ctx, store, record); err != nil {
		t.Fatal(err)
	}
	obs, err := hostclaim.Read(ctx, store, record.Host)
	if err != nil {
		t.Fatal(err)
	}
	obs, err = hostclaim.Update(ctx, store, obs, hostclaim.Adopt(hostclaim.NewHolder{Family: "instance", Key: provision.RecordKey(record.Account, record.App, record.Host),
		Account: record.Account, App: record.App, Host: record.Host, Region: record.Region, CreatedAt: created}, "dst", nil, nil, "adopt", func() string { return "id" }))
	if err != nil {
		t.Fatal(err)
	}
	done, _ := json.Marshal(hostclaim.CompletedRelocation{Op: "rel-done", Stop: hostclaim.ProbeStop{Box: "dst", Session: 12, Receipt: "fence-1", ReceiptSHA256: strings.Repeat("a", 64)}, Phase: hostclaim.PhaseRelocatingProbing})
	if obs, err = hostclaim.Update(ctx, store, obs, func(c *hostclaim.Claim) error {
		c.Op = hostclaim.Op{Kind: hostclaim.KindServing, Exec: "dst", Participants: []string{"dst"}, Journal: map[string]string{hostclaim.JournalCompleted: string(done)}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	data := t.TempDir()
	files := []string{"relocate/ops/rel-done/install.json", "relocate/ops/rel-done/probe-fence.json", "relocate/ops/rel-fence-only/probe-fence.json"}
	bodies := []string{`{"v":1,"host":"shop.example","op":"rel-done"}`, `{"host":"shop.example","session":12,"owner":"0123"}`, `{"host":"shop.example","session":3,"owner":"4567"}`}
	for i, path := range files {
		full := filepath.Join(data, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(bodies[i]), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := sweepRelocationJournals(ctx, data, store); err != nil {
		t.Fatal(err)
	}
	for _, path := range files[:2] {
		if _, err := os.Stat(filepath.Join(data, filepath.FromSlash(path))); err != nil {
			t.Fatalf("%s was swept before the discharge: %v", path, err)
		}
	}
	if _, err := os.Stat(filepath.Join(data, "relocate/ops/rel-fence-only")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an ended op known only by its fence owner survived: %v", err)
	}
	if _, err := hostclaim.Update(ctx, store, obs, hostclaim.MarkCompletedDischarged("rel-done")); err != nil {
		t.Fatal(err)
	}
	if err := sweepRelocationJournals(ctx, data, store); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(data, "relocate/ops/rel-done")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the discharged op's journals survived: %v", err)
	}
}
```

`internal/hostclaim/relocation_probestop_test.go` (new):

```go
package hostclaim

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// probedDrain drives a drain of the serving fixture to a passed probe on
// relTarget: released, pinned, installed, probing, P admitted, the probe
// journaled with its time.
func probedDrain(t *testing.T) (func(func(*Claim) error) Observed, func() Observed) {
	t.Helper()
	ctx := context.Background()
	s, cur := probedDrainIn(t)
	apply := func(tr func(*Claim) error) Observed {
		t.Helper()
		next, err := Update(ctx, s, cur, tr)
		if err != nil {
			t.Fatal(err)
		}
		cur = next
		return next
	}
	return apply, func() Observed { return cur }
}

// probedDrainIn is probedDrain's claim and its store.
func probedDrainIn(t *testing.T) (release.Store, Observed) {
	t.Helper()
	ctx := context.Background()
	s, o := relServing(t)
	o, err := StartRelocation(ctx, s, o, relStart(ReasonDrain, nil), relAuthority{})
	if err != nil {
		t.Fatal(err)
	}
	o = step(t, s, o, ack(relSource))
	o = step(t, s, o, ack(relTarget))
	o = step(t, s, o, ToReleasing("rel-1", relObserved))
	h := o.Claim.Holder
	o = step(t, s, o, JournalRelease("rel-1", Release{ReleasedBy: relSource, Enrollment: relEnrollment(relSource), Generation: h.Generation, Session: h.Session, FinalTXID: 40, ManifestSeq: 7, Receipt: "control/stop/r.json", ReceiptSHA256: strings.Repeat("d", 64)}))
	if o, err = PinAfterRelease(ctx, s, o, "rel-1", relReleases{}, nil); err != nil {
		t.Fatal(err)
	}
	o = step(t, s, o, JournalPin("rel-1", relPin(o, 40, 7, relObserved)))
	o = toProbing(t, s, o, "P1", 40)
	o = step(t, s, o, AdmitWriter(Admission{ObservedOpID: "rel-1", ObservedPhase: PhaseRelocatingProbing, ObservedSession: o.Claim.Holder.Session, ObservedGeneration: o.Claim.Holder.Generation,
		Box: relTarget, Mode: "cold", NewGeneration: "P1", KeepStamp: true, PredecessorCertified: true, Region: "ie", PredecessorRegion: "ie"}))
	o = step(t, s, o, RecordProbe("rel-1", Probe{Box: relTarget, Session: o.Claim.Holder.Session, At: relObserved.Add(time.Minute)}))
	return s, o
}

// copyOf is a deep copy, for trying a transition without writing it.
func copyOf(t *testing.T, c *Claim) *Claim {
	t.Helper()
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var out Claim
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return &out
}

func stopOf(o Observed) ProbeStop {
	return ProbeStop{Box: relTarget, Session: o.Claim.Holder.Session, Receipt: "fence-1", ReceiptSHA256: strings.Repeat("e", 64)}
}

// Ruling 49 step 4: the serving CAS requires the probe's stop, journaled
// for exactly the passed probe's box and session; it then records the
// completed relocation on the serving op (ruling 56).
func TestCompleteRelocationRequiresTheProbeStop(t *testing.T) {
	apply, cur := probedDrain(t)
	o := cur()
	var p Probe
	if !readJournal(o.Claim.Op, "probe", &p) || p.At.IsZero() {
		t.Fatalf("the probe has no time: %+v", p)
	}
	if err := CompleteRelocation("rel-1", counter())(copyOf(t, o.Claim)); !errors.Is(err, ErrRelocation) {
		t.Fatalf("completed with the probe's session running: %v", err)
	}
	for name, s := range map[string]ProbeStop{
		"another session": {Box: relTarget, Session: o.Claim.Holder.Session + 1, Receipt: "fence-1", ReceiptSHA256: strings.Repeat("e", 64)},
		"another box":     {Box: relSource, Session: o.Claim.Holder.Session, Receipt: "fence-1", ReceiptSHA256: strings.Repeat("e", 64)},
		"no receipt":      {Box: relTarget, Session: o.Claim.Holder.Session, ReceiptSHA256: strings.Repeat("e", 64)},
		"a bad digest":    {Box: relTarget, Session: o.Claim.Holder.Session, Receipt: "fence-1", ReceiptSHA256: "short"},
	} {
		if err := RecordProbeStop("rel-1", s)(copyOf(t, o.Claim)); !errors.Is(err, ErrRelocation) {
			t.Fatalf("%s: recorded: %v", name, err)
		}
	}
	stop := stopOf(o)
	o = apply(RecordProbeStop("rel-1", stop))
	if err := RecordProbeStop("rel-1", stop)(copyOf(t, o.Claim)); !errors.Is(err, ErrAlreadyRecorded) {
		t.Fatalf("a replay: %v", err)
	}
	other := stop
	other.Receipt = "fence-2"
	if err := RecordProbeStop("rel-1", other)(copyOf(t, o.Claim)); !errors.Is(err, ErrRelocation) {
		t.Fatalf("a second, different stop: %v", err)
	}
	o = apply(CompleteRelocation("rel-1", counter()))
	done, ok := ReadCompletedRelocation(o.Claim)
	if !ok || done.Op != "rel-1" || done.Stop != stop || done.Stamp != o.Claim.Holder.Stamp || done.Phase != PhaseRelocatingProbing || done.Generation != "P1" {
		t.Fatalf("completed relocation: %+v %v", done, ok)
	}
	if o.Claim.Op.Journal["released_move"] != "" {
		t.Fatal("a plain relocation named a move")
	}
}

// M1: a converted landing's completion names the move on the serving op,
// beside the completed relocation.
func TestCompleteRelocationJournalsReleasedMoveForAConvertedLanding(t *testing.T) {
	apply, cur := probedDrain(t)
	apply(func(c *Claim) error { c.Op.Journal["conversion"] = "committed-landing"; return nil })
	apply(RecordProbeStop("rel-1", stopOf(cur())))
	o := apply(CompleteRelocation("rel-1", counter()))
	if o.Claim.Op.Journal["released_move"] != "rel-1" {
		t.Fatalf("serving op journal: %v", o.Claim.Op.Journal)
	}
	if _, ok := ReadCompletedRelocation(o.Claim); !ok {
		t.Fatal("no completed relocation beside the released move")
	}
}

// Ruling 60: installed starts its own bound.
func TestToInstalledAtJournalsItsStart(t *testing.T) {
	ctx := context.Background()
	s, o := relServing(t)
	o, err := StartRelocation(ctx, s, o, relStart(ReasonDrain, nil), relAuthority{})
	if err != nil {
		t.Fatal(err)
	}
	o = step(t, s, o, ack(relSource))
	o = step(t, s, o, ack(relTarget))
	o = step(t, s, o, ToReleasing("rel-1", relObserved))
	h := o.Claim.Holder
	o = step(t, s, o, JournalRelease("rel-1", Release{ReleasedBy: relSource, Enrollment: relEnrollment(relSource), Generation: h.Generation, Session: h.Session, FinalTXID: 40, ManifestSeq: 7, Receipt: "control/stop/r.json", ReceiptSHA256: strings.Repeat("d", 64)}))
	if o, err = PinAfterRelease(ctx, s, o, "rel-1", relReleases{}, nil); err != nil {
		t.Fatal(err)
	}
	o = step(t, s, o, JournalPin("rel-1", relPin(o, 40, 7, relObserved)))
	o = step(t, s, o, ToInstalling("rel-1", Target{relTarget, relEnrollment(relTarget)}, "P1"))
	if err := ToInstalledAt("rel-1", relPrepared("P1", 40, 7), time.Time{})(copyOf(t, o.Claim)); !errors.Is(err, ErrRelocation) {
		t.Fatalf("installed without a start: %v", err)
	}
	o = step(t, s, o, ToInstalledAt("rel-1", relPrepared("P1", 40, 7), relObserved))
	if o.Claim.Op.Phase != PhaseInstalled || o.Claim.Op.Journal["installed_at"] != relObserved.Format(time.RFC3339Nano) {
		t.Fatalf("installed: %s %v", o.Claim.Op.Phase, o.Claim.Op.Journal)
	}
}

// Astra round 6, finding 3: A to B completes, then a successor B to C
// asks to start before B has discharged its probe's participation (C10).
// Through the real start CAS: a drain or rebalance from B is refused, with
// the claim unchanged, until MarkCompletedDischarged; a failover that
// cites B's termination fence is not, since a dead B's slot binds nothing
// on C.
func TestRelocationSuccessorWaitsForTheCompletedDischarge(t *testing.T) {
	ctx := context.Background()
	successor := func(reason string, fence *FenceRef) RelocationStart {
		return RelocationStart{OpID: "rel-2", By: "worker", Now: relObserved.Add(time.Hour), Region: "ie", Reason: reason,
			SourceBox: relTarget, SourceEnrollment: relEnrollment(relTarget), TargetBox: relSpare, TargetEnrollment: relEnrollment(relSpare),
			DirectoryRevision: 9, AdmissionID: "adm-2", Fence: fence}
	}
	completed := completedDrain
	t.Run("a drain from B waits for B's discharge", func(t *testing.T) {
		s, o := completed(t)
		for _, reason := range []string{ReasonDrain, ReasonRebalance} {
			if _, err := StartRelocation(ctx, s, o, successor(reason, nil), relAuthority{}); !errors.Is(err, ErrPendingChore) {
				t.Fatalf("%s started before the discharge: %v", reason, err)
			}
		}
		if now, err := Read(ctx, s, o.Claim.Host); err != nil || now.ETag != o.ETag {
			t.Fatalf("a refused start wrote the claim: %v", err)
		}
		if _, err := Update(ctx, s, o, MarkCompletedDischarged("rel-9")); !errors.Is(err, ErrRelocation) {
			t.Fatalf("another op's discharge: %v", err)
		}
		o = step(t, s, o, MarkCompletedDischarged("rel-1"))
		if _, err := Update(ctx, s, o, MarkCompletedDischarged("rel-1")); !errors.Is(err, ErrAlreadyRecorded) {
			t.Fatalf("a repeat: %v", err)
		}
		if done, ok := ReadCompletedRelocation(o.Claim); !ok || !done.Discharged || done.Stop != stopOf(o) {
			t.Fatalf("the mark changed the record: %+v", done)
		}
		next, err := StartRelocation(ctx, s, o, successor(ReasonDrain, nil), relAuthority{})
		if err != nil {
			t.Fatalf("the successor after the discharge: %v", err)
		}
		if next.Claim.Op.ID != "rel-2" || next.Claim.Op.Intent["source_box"] != relTarget || next.Claim.Op.Intent["target_box"] != relSpare {
			t.Fatalf("successor op %+v", next.Claim.Op)
		}
	})
	t.Run("a failover from a fenced B does not wait", func(t *testing.T) {
		s, o := completed(t)
		ref := putFence(t, s, relTarget)
		next, err := StartRelocation(ctx, s, o, successor(ReasonFailover, &ref), relAuthority{})
		if err != nil {
			t.Fatalf("failover from the fenced source: %v", err)
		}
		if next.Claim.Op.Exec != "none" || !slices.Contains(next.Claim.Lost, relTarget) {
			t.Fatalf("failover op %+v lost %v", next.Claim.Op, next.Claim.Lost)
		}
	})
	t.Run("no completed relocation, nothing to mark", func(t *testing.T) {
		_, o := relServing(t)
		if err := MarkCompletedDischarged("rel-1")(copyOf(t, o.Claim)); !errors.Is(err, ErrWrongState) {
			t.Fatalf("%v", err)
		}
	})
}

// completedDrain is A to B through every real transition, completed and
// not yet discharged on B.
func completedDrain(t *testing.T) (release.Store, Observed) {
	t.Helper()
	s, o := probedDrainIn(t)
	o = step(t, s, o, RecordProbeStop("rel-1", stopOf(o)))
	o = step(t, s, o, CompleteRelocation("rel-1", counter()))
	if done, ok := ReadCompletedRelocation(o.Claim); !ok || done.Discharged || o.Claim.Op.Exec != relTarget {
		t.Fatalf("A to B did not complete undischarged: %+v %v", done, ok)
	}
	return s, o
}

// Astra round 7, finding 2: the discharge barrier is StartGuard's too, so
// a move from B (and a delete) after A to B completes is refused, with the
// claim unchanged, until B marks the completion discharged; then the real
// move start CAS succeeds. A completion box on lost holds nothing.
func TestMoveSuccessorWaitsForTheCompletedDischarge(t *testing.T) {
	ctx := context.Background()
	s, o := completedDrain(t)
	move := BeginAdmittedMove("mv-1", "console", relTarget, relSpare, "uk", relObserved.Add(time.Hour),
		MoveAdmission{AppID: "app-1", AdmissionID: "mv-1", SourceEnrollment: relEnrollment(relTarget), TargetEnrollment: relEnrollment(relSpare)})
	if _, err := Update(ctx, s, o, move); !errors.Is(err, ErrPendingChore) {
		t.Fatalf("a move started before B's discharge: %v", err)
	}
	if _, err := Update(ctx, s, o, BeginDelete("del-1", "console", "etag-1", relObserved.Add(time.Hour), []string{"ie"}, []string{relTarget})); !errors.Is(err, ErrPendingChore) {
		t.Fatalf("a delete started before B's discharge: %v", err)
	}
	if now, err := Read(ctx, s, o.Claim.Host); err != nil || now.ETag != o.ETag {
		t.Fatalf("a refused start wrote the claim: %v", err)
	}
	lost := copyOf(t, o.Claim)
	lost.Lost = append(lost.Lost, relTarget)
	if err := StartGuard(lost, []string{"uk"}, []string{relSpare}); err != nil {
		t.Fatalf("a lost completion box still holds the barrier: %v", err)
	}
	o = step(t, s, o, MarkCompletedDischarged("rel-1"))
	next, err := Update(ctx, s, o, move)
	if err != nil {
		t.Fatalf("the move after the discharge: %v", err)
	}
	if next.Claim.Op.Kind != KindMoving || next.Claim.Op.ID != "mv-1" || next.Claim.Op.Exec != relTarget {
		t.Fatalf("move op %+v", next.Claim.Op)
	}
}
```

`internal/activator/fenceowner_test.go` (new):

```go
package activator

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

// TestFenceAndStopAsMeetsOnlyItsOwnFence: an owned fence is the caller's
// again only when it holds at the same generation with the same owner.
// Any other fence (a plain one at a lower, equal or higher generation, or
// another owner's at the same generation) refuses with ErrFenceHeld and
// stays exactly as it was, with nothing stopped.
func TestFenceAndStopAsMeetsOnlyItsOwnFence(t *testing.T) {
	t.Run("own fence, re-collected", func(t *testing.T) {
		a, e, _, _, _ := maintenanceAwake(t)
		proof, err := a.FenceAndStopAs(maintenanceContext(t, time.Second), e.host, 12, "owner-1")
		if err != nil || !proof.Matches(e.host, 12) {
			t.Fatalf("first install: %v", err)
		}
		again, err := a.FenceAndStopAs(maintenanceContext(t, time.Second), e.host, 12, "owner-1")
		if err != nil || !again.Matches(e.host, 12) {
			t.Fatalf("the owner's repeat: %v", err)
		}
		if g := a.FenceGeneration(e.host); g != 12 {
			t.Fatalf("generation %d, want 12", g)
		}
	})
	type held struct {
		gen   uint64
		owner string
	}
	for _, h := range []held{{5, ""}, {12, ""}, {20, ""}, {12, "owner-2"}, {5, "owner-1"}} {
		t.Run(fmt.Sprintf("held %d by %q", h.gen, h.owner), func(t *testing.T) {
			a, e, main, _, _ := maintenanceAwake(t)
			a.mu.Lock()
			a.fences = map[string]uint64{e.host: h.gen}
			if h.owner != "" {
				a.fenceOwners = map[string]string{e.host: h.owner}
			}
			a.mu.Unlock()
			if _, err := a.FenceAndStopAs(maintenanceContext(t, time.Second), e.host, 12, "owner-1"); !errors.Is(err, ErrFenceHeld) {
				t.Fatalf("err = %v, want ErrFenceHeld", err)
			}
			a.mu.Lock()
			gen, owner := a.fences[e.host], a.fenceOwners[e.host]
			a.mu.Unlock()
			if gen != h.gen || owner != h.owner {
				t.Fatalf("held fence is %d by %q, want %d by %q", gen, owner, h.gen, h.owner)
			}
			if main.calls.Load() != 0 || !a.Owns(e.host) {
				t.Fatal("a refused owned fence stopped the host")
			}
		})
	}
	t.Run("an empty owner", func(t *testing.T) {
		a, e, _, _, _ := maintenanceAwake(t)
		if _, err := a.FenceAndStopAs(maintenanceContext(t, time.Second), e.host, 12, ""); !errors.Is(err, ErrFenceGeneration) || a.Fenced(e.host) {
			t.Fatalf("err = %v, fenced %v", err, a.Fenced(e.host))
		}
	})
}

// TestAPlainFenceTakesOwnershipAway: FenceAndStop at the same generation
// over an owned fence leaves a fence that is no longer the owner's, so
// the owner can neither re-collect under it nor lift it.
func TestAPlainFenceTakesOwnershipAway(t *testing.T) {
	a, e, _, _, _ := maintenanceAwake(t)
	if _, err := a.FenceAndStopAs(maintenanceContext(t, time.Second), e.host, 12, "owner-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.FenceAndStop(maintenanceContext(t, time.Second), e.host, 12); !errors.Is(err, ErrStopUnproven) && err != nil {
		t.Fatal(err)
	}
	if _, err := a.FenceAndStopAs(maintenanceContext(t, time.Second), e.host, 12, "owner-1"); !errors.Is(err, ErrFenceHeld) {
		t.Fatalf("err = %v, want ErrFenceHeld", err)
	}
	if a.LiftFenceAs(e.host, 12, "owner-1") {
		t.Fatal("the owner lifted a fence it no longer owns")
	}
	if !a.Fenced(e.host) {
		t.Fatal("the plain fence was lifted")
	}
}

// TestLiftFenceAsLiftsOnlyTheOwnersFence: the lift names the generation
// and the owner, and a plain LiftFence also clears the owner.
func TestLiftFenceAsLiftsOnlyTheOwnersFence(t *testing.T) {
	a, e, _, _, _ := maintenanceAwake(t)
	if _, err := a.FenceAndStopAs(maintenanceContext(t, time.Second), e.host, 12, "owner-1"); err != nil {
		t.Fatal(err)
	}
	if a.LiftFenceAs(e.host, 12, "owner-2") || a.LiftFenceAs(e.host, 11, "owner-1") || a.LiftFenceAs(e.host, 12, "") {
		t.Fatal("lifted with the wrong owner or generation")
	}
	if !a.LiftFenceAs(e.host, 12, "owner-1") || a.Fenced(e.host) {
		t.Fatal("the owner's lift did not lift its fence")
	}
	if _, err := a.FenceAndStopAs(maintenanceContext(t, time.Second), e.host, 13, "owner-1"); err != nil && !errors.Is(err, ErrStopUnproven) {
		t.Fatal(err)
	}
	if !a.LiftFence(e.host, 13) {
		t.Fatal("plain lift")
	}
	a.mu.Lock()
	_, left := a.fenceOwners[e.host]
	a.mu.Unlock()
	if left {
		t.Fatal("a plain lift left the owner behind")
	}
}
```

`internal/hostrelocate/participant_gate_test.go` (new):

```go
package hostrelocate

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/carlosframework/platform/internal/hostclaim"
)

// driveToProbing runs a drain until dst's participant is in probing with
// its local install recorded and no attempt counted.
func driveToProbing(t *testing.T, f *fixture, src, dst *fakeBox) (Participant, Participant) {
	t.Helper()
	ctx := context.Background()
	if _, err := f.w.Start(ctx, host, Request{Reason: hostclaim.ReasonDrain, Source: "src", Target: "dst"}); err != nil {
		t.Fatal(err)
	}
	ps := Participant{Claims: f.s, Box: "src", Enrollment: enrollment("src"), Effects: src, Now: f.clock}
	pd := Participant{Claims: f.s, Box: "dst", Enrollment: enrollment("dst"), Effects: dst, Now: f.clock}
	for i := 0; i < 40; i++ {
		if o := f.claim(); o.Claim.Op.Phase == hostclaim.PhaseRelocatingProbing {
			return ps, pd
		}
		f.w.Step(ctx, host)
		ps.Step(ctx, host)
		if f.claim().Claim.Op.Phase == hostclaim.PhaseInstalled && f.claim().Claim.Op.Journal["local_install"] != "" {
			pd.Step(ctx, host) // ToProbing
			continue
		}
		pd.Step(ctx, host)
	}
	t.Fatalf("never probing: %+v", f.claim().Claim.Op)
	return ps, pd
}

// Ruling 48: while root refuses the relocating kind, the participant
// counts no attempt; once it answers, the next pass counts one.
func TestParticipantCountsNoAttemptWhileRootRefusesTheKind(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	src, dst := &fakeBox{f: f, box: "src"}, &fakeBox{f: f, box: "dst", preflightErr: errors.New("root: relocating unsupported")}
	_, pd := driveToProbing(t, f, src, dst)
	for i := 0; i < 3; i++ {
		if _, err := pd.Step(ctx, host); !errors.Is(err, ErrNotYet) {
			t.Fatalf("pass %d: %v", i, err)
		}
		if n := f.claim().Claim.Op.Journal["probe_attempts.dst"]; n != "" {
			t.Fatalf("an attempt was counted while root refused: %s", n)
		}
	}
	dst.preflightErr = nil
	if _, err := pd.Step(ctx, host); err != nil && !errors.Is(err, ErrNotYet) {
		t.Fatal(err)
	}
	if n := f.claim().Claim.Op.Journal["probe_attempts.dst"]; n != "1" {
		t.Fatalf("attempts after root answered: %q", n)
	}
}

// Ruling 58: once P's opening failed, an attempt root cannot launch is not
// made; the operation goes probe-failed at once, with one attempt counted.
func TestParticipantFailsAProbeRootCannotRelaunch(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	src, dst := &fakeBox{f: f, box: "src"}, &fakeBox{f: f, box: "dst", failProbes: true}
	_, pd := driveToProbing(t, f, src, dst)
	if _, err := pd.Step(ctx, host); !errors.Is(err, ErrNotYet) {
		t.Fatalf("the first attempt: %v", err)
	}
	if !hostclaim.PreparedOpened(f.claim().Claim) {
		t.Fatal("P was not opened by the first attempt")
	}
	dst.preflightErr = ErrLaterAttemptUnlaunchable
	o, err := pd.Step(ctx, host)
	if err != nil {
		t.Fatal(err)
	}
	if o.Claim.Op.Phase != hostclaim.PhaseProbeFailed || o.Claim.Op.Journal["probe_attempts.dst"] != "1" || len(dst.certified) != 1 {
		t.Fatalf("phase %s attempts %q admissions %d", o.Claim.Op.Phase, o.Claim.Op.Journal["probe_attempts.dst"], len(dst.certified))
	}
}

// Ruling 62: an install that writes the claim (the typed inventory) has its
// receipt recorded on a fresh read, not a conflict loop on the stale one.
func TestParticipantRecordsItsReceiptAfterAnEffectWroteTheClaim(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	src, dst := &fakeBox{f: f, box: "src"}, &fakeBox{f: f, box: "dst", writesOnInstall: true}
	if _, err := f.w.Start(ctx, host, Request{Reason: hostclaim.ReasonDrain, Source: "src", Target: "dst"}); err != nil {
		t.Fatal(err)
	}
	ps := Participant{Claims: f.s, Box: "src", Enrollment: enrollment("src"), Effects: src, Now: f.clock}
	pd := Participant{Claims: f.s, Box: "dst", Enrollment: enrollment("dst"), Effects: dst, Now: f.clock}
	for i := 0; i < 40 && f.claim().Claim.Op.Phase != hostclaim.PhaseInstalled; i++ {
		f.w.Step(ctx, host)
		ps.Step(ctx, host)
		pd.Step(ctx, host)
	}
	if f.claim().Claim.Op.Phase != hostclaim.PhaseInstalled {
		t.Fatalf("never installed: %+v", f.claim().Claim.Op)
	}
	if _, err := pd.Step(ctx, host); err != nil {
		t.Fatalf("the receipt after an effect wrote the claim: %v", err)
	}
	c := f.claim().Claim
	if c.Op.Journal["local_install"] == "" || c.Op.Journal["test.inventory"] != "dst" {
		t.Fatalf("receipt %q inventory %q", c.Op.Journal["local_install"], c.Op.Journal["test.inventory"])
	}
}

// passProbe runs dst's first attempt to a journaled passing probe.
func passProbe(t *testing.T, f *fixture, pd Participant) {
	t.Helper()
	if _, err := pd.Step(context.Background(), host); err != nil {
		t.Fatalf("the probe: %v", err)
	}
	if f.claim().Claim.Op.Journal["probe"] == "" {
		t.Fatal("no probe journaled")
	}
}

// Ruling 67's first scenario: the execution lease is lost right after
// RecordProbe. The participant reopens a controller and ends nothing, so
// no probe_stop is ever journaled by it (the worker's bound decides).
func TestParticipantEndsNoProbeWithoutItsLease(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	src, dst := &fakeBox{f: f, box: "src"}, &fakeBox{f: f, box: "dst"}
	_, pd := driveToProbing(t, f, src, dst)
	passProbe(t, f, pd)
	dst.restarted = true // the lease is gone; Ready reports no controller
	dst.effects = nil
	if _, err := pd.Step(ctx, host); !errors.Is(err, ErrNotYet) {
		t.Fatalf("a step without the lease: %v", err)
	}
	if slices.Contains(dst.effects, "end-probe") || f.claim().Claim.Op.Journal["probe_stop"] != "" {
		t.Fatalf("ended the probe without a ready controller: %v", dst.effects)
	}
}

// Ruling 67's second scenario: root keeps refusing the stop. The error is
// returned and nothing is journaled; a later pass that gets the receipt
// records it.
func TestParticipantRecordsNoProbeStopWhileRootRefuses(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	src, dst := &fakeBox{f: f, box: "src"}, &fakeBox{f: f, box: "dst"}
	_, pd := driveToProbing(t, f, src, dst)
	passProbe(t, f, pd)
	refused := errors.New("root: stop refused")
	dst.endProbeErr = refused
	for i := 0; i < 2; i++ {
		if _, err := pd.Step(ctx, host); !errors.Is(err, refused) || f.claim().Claim.Op.Journal["probe_stop"] != "" {
			t.Fatalf("pass %d: %v", i, err)
		}
	}
	dst.endProbeErr = nil
	if _, err := pd.Step(ctx, host); err != nil || f.claim().Claim.Op.Journal["probe_stop"] == "" {
		t.Fatalf("the stop once root answered: %v", err)
	}
}
```

`internal/hostrelocate/worker_bounds_test.go` (new):

```go
package hostrelocate

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostclaim"
)

// releasedAndInstalling drives a drain to installing on dst, released.
func releasedAndInstalling(t *testing.T, f *fixture) string {
	t.Helper()
	ctx := context.Background()
	if _, err := f.w.Start(ctx, host, Request{Reason: hostclaim.ReasonDrain, Source: "src", Target: "dst"}); err != nil {
		t.Fatal(err)
	}
	f.ack("src")
	f.ack("dst")
	f.worker(nil) // releasing
	h := f.claim().Claim.Holder
	id := f.claim().Claim.Op.ID
	f.participant(hostclaim.JournalRelease(id, hostclaim.Release{ReleasedBy: "src", Enrollment: enrollment("src"), Generation: h.Generation, Session: h.Session, FinalTXID: 40, ManifestSeq: 7, Receipt: "r", ReceiptSHA256: strings.Repeat("d", 64)}))
	f.worker(nil) // pinning
	f.worker(nil) // pin
	f.worker(nil) // installing on dst
	return id
}

// Astra round 3 finding 4, ruling 67: a passed probe whose stop receipt
// never comes is bounded. ReleaseDeadline after the probe passed, the op
// is stuck for an operator; before it, nothing changes; nothing is
// released. Why the receipt never comes is the participant's (its two
// scenarios are TestParticipantEndsNoProbeWithoutItsLease and
// TestParticipantRecordsNoProbeStopWhileRootRefuses); the worker sees
// only a probe with no probe_stop.
func TestWorkerBoundsAPassedProbeAwaitingItsStop(t *testing.T) {
	f := newFixture(t)
	id := releasedAndInstalling(t, f)
	f.installAndProbe("dst")
	o := f.claim()
	f.participant(hostclaim.RecordProbe(id, hostclaim.Probe{Box: "dst", Session: o.Claim.Holder.Session, At: f.now}))
	f.now = f.now.Add(ReleaseDeadline)
	if o := f.worker(ErrNotYet); o.Claim.Op.Journal["stuck"] != "" || o.Claim.Op.Kind != hostclaim.KindRelocating {
		t.Fatalf("stuck before the bound: %+v", o.Claim.Op.Journal)
	}
	f.now = f.now.Add(time.Second)
	o = f.worker(nil)
	if o.Claim.Op.Journal["stuck"] == "" || o.Claim.Op.Kind != hostclaim.KindRelocating || o.Claim.Op.Exec != "dst" || o.Claim.Op.Journal["probe_stop"] != "" {
		t.Fatalf("not stuck for an operator, or something released: %+v", o.Claim.Op)
	}
}

// A probe journaled before rev 4 has no At: the bound counts from
// probing_since plus ProbeDeadline.
func TestWorkerBoundsAnUntimedPassedProbeFromProbingSince(t *testing.T) {
	f := newFixture(t)
	id := releasedAndInstalling(t, f)
	f.installAndProbe("dst")
	o := f.claim()
	f.participant(hostclaim.RecordProbe(id, hostclaim.Probe{Box: "dst", Session: o.Claim.Holder.Session}))
	f.now = f.now.Add(ProbeDeadline + ReleaseDeadline)
	if o := f.worker(ErrNotYet); o.Claim.Op.Journal["stuck"] != "" {
		t.Fatal("stuck before probing_since + ProbeDeadline + ReleaseDeadline")
	}
	f.now = f.now.Add(time.Second)
	if o := f.worker(nil); o.Claim.Op.Journal["stuck"] == "" {
		t.Fatalf("not stuck: %+v", o.Claim.Op)
	}
}

// Ruling 60: an install that never enters probing (its stamp retired, its
// participation denied) is stuck ProbeDeadline after installed_at.
func TestWorkerBoundsAnInstallThatNeverProbes(t *testing.T) {
	f := newFixture(t)
	releasedAndInstalling(t, f)
	f.worker(ErrNotYet) // P is not built yet
	p := f.claim().Claim.Op.Journal["prepared"]
	f.participant(func(c *hostclaim.Claim) error { c.Op.Journal["test.built"] = p; return nil })
	if o := f.worker(nil); o.Claim.Op.Phase != hostclaim.PhaseInstalled || o.Claim.Op.Journal["installed_at"] == "" {
		t.Fatalf("installed with its start: %s %+v", o.Claim.Op.Phase, o.Claim.Op.Journal)
	}
	f.now = f.now.Add(ProbeDeadline)
	if o := f.worker(ErrNotYet); o.Claim.Op.Journal["stuck"] != "" {
		t.Fatal("stuck before the bound")
	}
	f.now = f.now.Add(time.Second)
	if o := f.worker(nil); o.Claim.Op.Journal["stuck"] == "" || o.Claim.Op.Phase != hostclaim.PhaseInstalled {
		t.Fatalf("not stuck: %+v", o.Claim.Op)
	}
}

// Ruling 60: a target that enters probing but never admits (its stamp
// retired, root refusing) is probe-failed at the probe deadline, then
// stuck ReleaseDeadline later for an operator. A live target is never
// replaced automatically while claim ask C1 is open: exec stays dst
// throughout.
func TestWorkerBoundsARefusedProbe(t *testing.T) {
	f := newFixture(t)
	id := releasedAndInstalling(t, f)
	p := f.claim().Claim.Op.Journal["prepared"]
	f.worker(ErrNotYet) // P is not built yet
	f.participant(func(c *hostclaim.Claim) error { c.Op.Journal["test.built"] = p; return nil })
	f.worker(nil) // installed
	var stamp uint64
	if err := json.Unmarshal([]byte(f.claim().Claim.Op.Journal["install_stamp"]), &stamp); err != nil {
		t.Fatal(err)
	}
	f.participant(hostclaim.RecordLocalInstall(id, hostclaim.LocalInstall{Box: "dst", Enrollment: enrollment("dst"), InstallStamp: stamp, FilesManifestVersion: 1, JournalSHA256: strings.Repeat("d", 64)}))
	f.participant(hostclaim.ToProbing(id, f.now))
	f.now = f.now.Add(ProbeDeadline)
	if o := f.worker(ErrNotYet); o.Claim.Op.Phase != hostclaim.PhaseRelocatingProbing {
		t.Fatalf("probe-failed before the probe deadline: %s", o.Claim.Op.Phase)
	}
	f.now = f.now.Add(time.Second)
	if o := f.worker(nil); o.Claim.Op.Phase != hostclaim.PhaseProbeFailed || o.Claim.Op.Exec != "dst" {
		t.Fatalf("not probe-failed on dst: %s %s", o.Claim.Op.Phase, o.Claim.Op.Exec)
	}
	f.now = f.now.Add(ReleaseDeadline)
	if o := f.worker(ErrNotYet); o.Claim.Op.Journal["stuck"] != "" || o.Claim.Op.Exec != "dst" {
		t.Fatalf("stuck or replaced before the release deadline: %+v", o.Claim.Op)
	}
	f.now = f.now.Add(time.Second)
	if o := f.worker(nil); o.Claim.Op.Journal["stuck"] == "" || o.Claim.Op.Exec != "dst" || o.Claim.Op.Phase != hostclaim.PhaseProbeFailed {
		t.Fatalf("not stuck on dst for an operator: %+v", o.Claim.Op)
	}
}
```

`internal/host/relocationeffects_test.go`, replaced whole:

```go
package host

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
	execctl "github.com/carlosframework/platform/internal/hostexec"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/hostguard"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

type recordingDrain struct{ calls *[]string }

func (d recordingDrain) DrainClaim(context.Context, StopRequest, string) (DrainAcknowledgement, error) {
	*d.calls = append(*d.calls, "producers")
	return DrainAcknowledgement{FenceID: "fence"}, nil
}

type memPositions struct {
	calls *[]string
	p     ReleasePosition
	ok    bool
}

func (m *memPositions) Record(_ context.Context, p ReleasePosition) error {
	*m.calls = append(*m.calls, "record")
	m.p, m.ok = p, true
	return nil
}
func (m *memPositions) Recorded(_ context.Context, r StopRequest) (ReleasePosition, bool, error) {
	if !m.ok || !sameStop(m.p.Request, r) {
		return ReleasePosition{}, false, nil
	}
	return m.p, true, nil
}

// writersStoppedFor is a complete StopWriters witness and root observation
// for o's writer session, by "src" (main's ClaimAssembly.WritersStopped).
func writersStoppedFor(o hostclaim.Observed) (ClaimWritersDrained, WritersStoppedEvidence, error) {
	h := o.Claim.Holder
	at := time.Date(2026, 10, 7, 9, 0, 0, 0, time.UTC)
	target := hostguard.FenceTarget{Host: o.Host, Incarnation: h.Incarnation, Stamp: h.Stamp, Session: h.Session, Box: "src", Enrollment: "enr", BootID: "boot", ControllerID: "ctl"}
	drained := ClaimWritersDrained{Target: target, Generation: h.Generation, WriterBox: h.WriterBox, FenceClosed: true, LaunchJoined: true, WorkDrained: true, SpawnsSettled: true,
		CgroupEmpty: true, Cgroup: "carlos/shop", DBPaths: []string{"/data/shop.db"}, CheckedAt: at}
	seen := WritersStoppedEvidence{Host: o.Host, Incarnation: h.Incarnation, InstallationStamp: h.Stamp, WriterSession: h.Session, Box: "src", Enrollment: "enr",
		BootID: "boot", ControllerID: "ctl", ClaimETag: o.ETag, CheckedAt: at}
	return drained, seen, nil
}

// fakeReleaseObligation records main's relocation-release CASes: Queue
// before root's stop, Complete with its receipt.
type fakeReleaseObligation struct {
	calls       *[]string
	queueErr    error
	completeErr error
	completed   []string
}

func (f *fakeReleaseObligation) Queue(_ context.Context, o hostclaim.Observed) (hostclaim.Observed, error) {
	*f.calls = append(*f.calls, "queue")
	return o, f.queueErr
}

func (f *fakeReleaseObligation) Verify(context.Context, hostclaim.Observed, string, string) error {
	*f.calls = append(*f.calls, "verify")
	return nil
}

func (f *fakeReleaseObligation) Complete(_ context.Context, o hostclaim.Observed, key, digest string) (hostclaim.Observed, error) {
	*f.calls = append(*f.calls, "complete")
	f.completed = append(f.completed, key+"@"+digest)
	return o, f.completeErr
}

func effectsFixture(t *testing.T) (*RelocationEffects, hostclaim.Observed, *[]string, *StopRequest) {
	t.Helper()
	calls := &[]string{}
	seen := &StopRequest{}
	exp := time.Date(2026, 10, 7, 10, 0, 0, 0, time.UTC)
	e := &RelocationEffects{
		Participation: func(context.Context, hostclaim.Observed) (execctl.State, error) {
			return execctl.State{Binding: execctl.Binding{Host: "shop.example", Incarnation: "inc", Op: "rel-1", Enrollment: "enr", BootID: "boot", ControllerID: "c9"}, LeaseETag: "lease-1", Expires: exp}, nil
		},
		Identity: func(context.Context) (RelocationIdentity, error) {
			return RelocationIdentity{Actor: hostbox.Actor{Box: "src", Enrollment: "enr", Revision: 4}, BootID: "boot", ControllerID: "ctl", PID: 100, ProcessStart: "5000"}, nil
		},
		Producers: func(context.Context, hostclaim.Observed) (StopDrainer, error) { return recordingDrain{calls}, nil },
		WritersStopped: func(_ context.Context, o hostclaim.Observed) (ClaimWritersDrained, WritersStoppedEvidence, error) {
			*calls = append(*calls, "writers-stopped")
			return writersStoppedFor(o)
		},
		Releases: &fakeReleaseObligation{calls: calls},
		FlushDB: func(context.Context, hostclaim.Observed) (uint64, error) {
			*calls = append(*calls, "db")
			return 41, nil
		},
		FlushFiles: func(context.Context, hostclaim.Observed) (int64, error) {
			*calls = append(*calls, "files")
			return 8, nil
		},
		Positions: &memPositions{calls: calls},
		Collect: func(ctx context.Context, r StopRequest, d StopDrainer) (StopResult, error) {
			*seen = r
			if _, err := d.DrainClaim(ctx, r, "fence"); err != nil {
				return StopResult{}, err
			}
			*calls = append(*calls, "receipt")
			return StopResult{Key: "control/hosts/shop.example/evidence/rel-1/src/r.json", Digest: strings.Repeat("a", 64)}, nil
		},
	}
	obs := hostclaim.Observed{Host: "shop.example", ETag: "etag-7", Claim: &hostclaim.Claim{Host: "shop.example",
		Holder: &hostclaim.Holder{Incarnation: "inc", Stamp: 5, Session: 6, Generation: "g6", WriterBox: "src"},
		Op:     hostclaim.Op{Kind: hostclaim.KindRelocating, ID: "rel-1", Phase: hostclaim.PhaseReleasing, Exec: "src"}}}
	return e, obs, calls, seen
}

func TestReleaseStopsWritersAndFlushesBeforeItQueues(t *testing.T) {
	e, obs, calls, seen := effectsFixture(t)
	r, err := e.Release(context.Background(), obs)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"writers-stopped", "db", "files", "record", "queue", "producers", "receipt", "complete"}; !slices.Equal(*calls, want) {
		t.Fatalf("order %v, want %v", *calls, want)
	}
	if r.FinalTXID != 41 || r.ManifestSeq != 8 || r.Session != 6 || r.Generation != "g6" || r.ReleasedBy != "src" || r.Receipt == "" {
		t.Fatalf("release: %+v", r)
	}
	if seen.ObligationID != RelocationReleaseObligation || seen.Phase != hostclaim.PhaseReleasing || seen.ExpectedClaimETag != "etag-7" || seen.ExpectedDirectoryRevision != "4" {
		t.Fatalf("stop request: %+v", *seen)
	}
}

func TestRelocationReleaseStopsAtTheFirstFailedStep(t *testing.T) {
	failure := errors.New("sync failed")
	for _, tc := range []struct {
		name   string
		change func(*RelocationEffects)
		want   []string
	}{
		{"the obligation cannot be queued", func(e *RelocationEffects) {
			e.Releases.(*fakeReleaseObligation).queueErr = failure
		}, []string{"writers-stopped", "db", "files", "record", "queue"}},
		{"the writers cannot be stopped", func(e *RelocationEffects) {
			e.WritersStopped = func(context.Context, hostclaim.Observed) (ClaimWritersDrained, WritersStoppedEvidence, error) {
				return ClaimWritersDrained{}, WritersStoppedEvidence{}, failure
			}
		}, nil},
		{"writers still running", func(e *RelocationEffects) {
			e.WritersStopped = func(_ context.Context, o hostclaim.Observed) (ClaimWritersDrained, WritersStoppedEvidence, error) {
				*e.Positions.(*memPositions).calls = append(*e.Positions.(*memPositions).calls, "writers-stopped")
				d, ev, err := writersStoppedFor(o)
				d.WorkDrained = false
				return d, ev, err
			}
		}, []string{"writers-stopped"}},
		{"root observed another session", func(e *RelocationEffects) {
			e.WritersStopped = func(_ context.Context, o hostclaim.Observed) (ClaimWritersDrained, WritersStoppedEvidence, error) {
				*e.Positions.(*memPositions).calls = append(*e.Positions.(*memPositions).calls, "writers-stopped")
				d, ev, err := writersStoppedFor(o)
				ev.WriterSession++
				return d, ev, err
			}
		}, []string{"writers-stopped"}},
		{"the database flush", func(e *RelocationEffects) {
			e.FlushDB = func(context.Context, hostclaim.Observed) (uint64, error) { return 0, failure }
		}, []string{"writers-stopped"}},
		{"the files flush", func(e *RelocationEffects) {
			e.FlushFiles = func(context.Context, hostclaim.Observed) (int64, error) { return 0, failure }
		}, []string{"writers-stopped", "db"}},
		{"the receipt does not discharge the obligation", func(e *RelocationEffects) {
			e.Releases.(*fakeReleaseObligation).completeErr = failure
		}, []string{"writers-stopped", "db", "files", "record", "queue", "producers", "receipt", "complete"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, obs, calls, _ := effectsFixture(t)
			tc.change(e)
			if _, err := e.Release(context.Background(), obs); err == nil {
				t.Fatal("released")
			}
			if !slices.Equal(*calls, tc.want) {
				t.Fatalf("ran %v, want %v: nothing after a failed step", *calls, tc.want)
			}
		})
	}
}

func TestRelocationReleaseReplaysOnlyRecordedPositions(t *testing.T) {
	replayed := func(context.Context, StopRequest, StopDrainer) (StopResult, error) {
		return StopResult{Key: "k", Digest: strings.Repeat("a", 64)}, nil // root replayed; no drain ran here
	}
	t.Run("no record", func(t *testing.T) {
		// Ruling 28: without a recorded flush the release flushes first.
		// A process with no admitted attempt cannot stop or flush the
		// writers, so it never reaches the obligation or root.
		e, obs, calls, _ := effectsFixture(t)
		e.Collect = replayed
		e.WritersStopped = func(context.Context, hostclaim.Observed) (ClaimWritersDrained, WritersStoppedEvidence, error) {
			return ClaimWritersDrained{}, WritersStoppedEvidence{}, ErrClaimStopUnavailable
		}
		if _, err := e.Release(context.Background(), obs); !errors.Is(err, ErrClaimStopUnavailable) || len(*calls) != 0 {
			t.Fatalf("got %v, ran %v", err, *calls)
		}
	})
	t.Run("the lost response", func(t *testing.T) {
		// The first call flushed and recorded; root completed its receipt;
		// the response was lost. The retry pairs the replayed receipt with
		// the recorded positions.
		e, obs, _, _ := effectsFixture(t)
		collect := e.Collect
		e.Collect = func(ctx context.Context, r StopRequest, d StopDrainer) (StopResult, error) {
			_, err := collect(ctx, r, d)
			return StopResult{}, errors.Join(err, errors.New("connection reset"))
		}
		if _, err := e.Release(context.Background(), obs); err == nil {
			t.Fatal("the lost response released")
		}
		e.Collect = replayed
		r, err := e.Release(context.Background(), obs)
		if err != nil || r.FinalTXID != 41 || r.ManifestSeq != 8 {
			t.Fatalf("replay: %+v %v", r, err)
		}
	})
	t.Run("an identity without its process", func(t *testing.T) {
		e, obs, calls, _ := effectsFixture(t)
		e.Identity = func(context.Context) (RelocationIdentity, error) {
			return RelocationIdentity{Actor: hostbox.Actor{Box: "src", Enrollment: "enr", Revision: 4}, BootID: "boot", ControllerID: "ctl"}, nil
		}
		if _, err := e.Release(context.Background(), obs); !errors.Is(err, ErrClaimStopUnavailable) || len(*calls) != 0 {
			t.Fatalf("released without a process identity: %v ran %v", err, *calls)
		}
	})
	t.Run("a record of another session", func(t *testing.T) {
		e, obs, _, _ := effectsFixture(t)
		if _, err := e.Release(context.Background(), obs); err != nil {
			t.Fatal(err)
		}
		e.Collect = replayed
		obs.Claim.Holder.Session = 7
		*e.Positions.(*memPositions).calls = nil
		if _, err := e.Release(context.Background(), obs); err != nil || !slices.Contains(*e.Positions.(*memPositions).calls, "writers-stopped") {
			t.Fatalf("another session's positions were used: %v ran %v", err, *e.Positions.(*memPositions).calls)
		}
	})
}

// Review Focus 3: a release never returns before root's receipt. Root
// fails after the producers closed (kernel verification or CompleteFence),
// so no receipt is durable: the release returns an error with its
// positions recorded, and the retry, same controller, no restart, resumes
// at the producers' drain with the recorded positions. No step of the
// release runs twice.
func TestReleaseNeverReturnsBeforeRootsReceipt(t *testing.T) {
	// Round 7: the drain flushed, recorded and closed the producers;
	// root then failed before its receipt was durable (kernel
	// verification or CompleteFence). The retry, same controller, no
	// restart, resumes at the producers' drain with the recorded
	// positions: no step of the release runs again.
	e, obs, calls, seen := effectsFixture(t)
	collect := e.Collect
	e.Collect = func(ctx context.Context, r StopRequest, d StopDrainer) (StopResult, error) {
		if _, err := d.DrainClaim(ctx, r, "fence"); err != nil {
			return StopResult{}, err
		}
		return StopResult{}, errors.New("verify stopped: cgroup not yet empty") // no receipt persisted
	}
	if _, err := e.Release(context.Background(), obs); err == nil {
		t.Fatal("a release without a receipt succeeded")
	}
	if want := []string{"writers-stopped", "db", "files", "record", "queue", "producers"}; !slices.Equal(*calls, want) {
		t.Fatalf("the first call ran %v, want %v", *calls, want)
	}
	*calls = nil
	e.Collect = collect
	// Round 8 finding 2: the roster moved on between the attempts
	// (same boot, same controller); the retry still names the
	// revision the stop was flushed under.
	e.Identity = func(context.Context) (RelocationIdentity, error) {
		return RelocationIdentity{Actor: hostbox.Actor{Box: "src", Enrollment: "enr", Revision: 5}, BootID: "boot", ControllerID: "ctl", PID: 100, ProcessStart: "5000"}, nil
	}
	r, err := e.Release(context.Background(), obs)
	if err != nil || r.FinalTXID != 41 || r.ManifestSeq != 8 {
		t.Fatalf("retry: %+v %v", r, err)
	}
	if want := []string{"queue", "producers", "receipt", "complete"}; !slices.Equal(*calls, want) {
		t.Fatalf("the retry ran %v, want %v (no flush, no record, no writers stop again)", *calls, want)
	}
	if seen.ExpectedDirectoryRevision != "4" || seen.BootID != "boot" || seen.ControllerID != "ctl" {
		t.Fatalf("the retry asked root under another stop: %+v", *seen)
	}
	if p := e.Positions.(*memPositions); !p.ok || p.p.TXID != 41 || p.p.Seq != 8 {
		t.Fatalf("the positions were not kept for the retry: %+v", p)
	}
}

// A restarted agent asks root as the recorded owner's recovery: the
// request names the boot and controller the flush was made under, offers
// no drain, and pairs root's replayed receipt with the recorded positions.
// Both restarts count: new ids, and the same ids in a new process (main's
// claimLaunchOwner.local).
func TestReleaseAfterARestartRecoversTheRecordedOwner(t *testing.T) {
	t.Run("after a restart the recorded identity asks root", func(t *testing.T) {
		// The agent flushed and recorded under controller "ctl", root
		// completed its receipt, the agent restarted. The new process asks
		// root under the recorded boot and controller (so root finds that
		// stop's durable receipt), offers no drain of its own, and pairs
		// the replayed receipt with the recorded positions.
		e, obs, _, _ := effectsFixture(t)
		if _, err := e.Release(context.Background(), obs); err != nil {
			t.Fatal(err)
		}
		e.Identity = func(context.Context) (RelocationIdentity, error) {
			return RelocationIdentity{Actor: hostbox.Actor{Box: "src", Enrollment: "enr", Revision: 5}, BootID: "boot-2", ControllerID: "ctl-2", PID: 200, ProcessStart: "9000"}, nil
		}
		var asked StopRequest
		recovery := false
		e.Collect = func(_ context.Context, r StopRequest, d StopDrainer) (StopResult, error) {
			asked = r
			_, recovery = d.(RecoveryReleaseDrain) // Task 8a sets req.Recover from this
			if _, err := d.DrainClaim(context.Background(), r, "fence"); !errors.Is(err, ErrClaimStopIdentity) {
				return StopResult{}, errors.New("a restarted agent offered a drain for another process's stop")
			}
			return StopResult{Key: "k", Digest: strings.Repeat("a", 64)}, nil
		}
		r, err := e.Release(context.Background(), obs)
		if err != nil || r.FinalTXID != 41 || r.ManifestSeq != 8 {
			t.Fatalf("after restart: %+v %v", r, err)
		}
		if asked.BootID != "boot" || asked.ControllerID != "ctl" || asked.ExpectedDirectoryRevision != "4" || !recovery {
			t.Fatalf("root was not asked as the recorded owner's recovery: %+v recovery=%v", asked, recovery)
		}
	})
	t.Run("a restarted process with the same boot and controller ids recovers", func(t *testing.T) {
		// Fix round 1 (I-2), main's claimLaunchOwner.local: the same boot
		// and controller ids in a restarted process are not this process.
		// Its producers ended with the old one, so the request is a
		// recovery under the recorded owner and no drain is offered.
		e, obs, calls, _ := effectsFixture(t)
		if _, err := e.Release(context.Background(), obs); err != nil {
			t.Fatal(err)
		}
		*calls = nil
		e.Identity = func(context.Context) (RelocationIdentity, error) {
			return RelocationIdentity{Actor: hostbox.Actor{Box: "src", Enrollment: "enr", Revision: 4}, BootID: "boot", ControllerID: "ctl", PID: 101, ProcessStart: "6000"}, nil
		}
		var asked StopRequest
		recovery := false
		e.Collect = func(_ context.Context, r StopRequest, d StopDrainer) (StopResult, error) {
			asked = r
			_, recovery = d.(RecoveryReleaseDrain)
			if _, err := d.DrainClaim(context.Background(), r, "fence"); !errors.Is(err, ErrClaimStopIdentity) {
				return StopResult{}, errors.New("a restarted process offered its producers for the old process's stop")
			}
			return StopResult{Key: "k", Digest: strings.Repeat("a", 64)}, nil
		}
		r, err := e.Release(context.Background(), obs)
		if err != nil || r.FinalTXID != 41 || r.ManifestSeq != 8 {
			t.Fatalf("same ids, new process: %+v %v", r, err)
		}
		if !recovery || asked.BootID != "boot" || asked.ControllerID != "ctl" || !slices.Equal(*calls, []string{"queue", "complete"}) {
			t.Fatalf("not a recovery: recovery=%v asked=%+v ran %v", recovery, asked, *calls)
		}
	})
}

func TestReleasePositionsFileBindsTheExactStop(t *testing.T) {
	ctx := context.Background()
	f := ReleasePositionsFile{Dir: filepath.Join(t.TempDir(), "relocate")}
	r := StopRequest{Host: "shop.example", Incarnation: "inc", InstallationStamp: 5, WriterSession: 6, OperationID: "rel-1", Phase: "releasing", ObligationID: RelocationReleaseObligation,
		Box: "src", Enrollment: "enr", BootID: "boot", ControllerID: "ctl", ExpectedClaimETag: "e1", ExpectedDirectoryRevision: "4"}
	if _, ok, err := f.Recorded(ctx, r); ok || err != nil {
		t.Fatalf("before any record: %v %v", ok, err)
	}
	if err := f.Record(ctx, ReleasePosition{Request: r, TXID: 41, Seq: 8}); !errors.Is(err, ErrClaimStopUnavailable) {
		t.Fatalf("a record without its process: %v", err)
	}
	if err := f.Record(ctx, ReleasePosition{Request: r, PID: 100, ProcessStart: "5000", TXID: 41, Seq: 8}); err != nil {
		t.Fatal(err)
	}
	moved := r
	moved.ExpectedClaimETag, moved.ExpectedDirectoryRevision = "e2", "5" // a target replacement moved the claim
	if rec, ok, err := f.Recorded(ctx, moved); !ok || err != nil || rec.TXID != 41 || rec.Seq != 8 || rec.Request.ControllerID != "ctl" || rec.PID != 100 || rec.ProcessStart != "5000" {
		t.Fatalf("recorded: %+v %v %v", rec, ok, err)
	}
	// A restarted controller of the same installation finds the record,
	// and gets the identity the flush was made under.
	restarted := r
	restarted.BootID, restarted.ControllerID = "boot-2", "ctl-2"
	if rec, ok, err := f.Recorded(ctx, restarted); !ok || err != nil || rec.Request.BootID != "boot" || rec.Request.ControllerID != "ctl" {
		t.Fatalf("after a restart: %+v %v %v", rec, ok, err)
	}
	for name, change := range map[string]func(*StopRequest){
		"session":   func(r *StopRequest) { r.WriterSession = 7 },
		"stamp":     func(r *StopRequest) { r.InstallationStamp = 6 },
		"operation": func(r *StopRequest) { r.OperationID = "rel-2" },
		"phase":     func(r *StopRequest) { r.Phase = "probe-failed" },
		"box":       func(r *StopRequest) { r.Box = "dst" },
	} {
		other := r
		change(&other)
		if _, ok, _ := f.Recorded(ctx, other); ok {
			t.Fatalf("%s: another stop's positions were returned", name)
		}
	}
	if err := os.WriteFile(filepath.Join(f.Dir, "rel-1.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.Recorded(ctx, r); !errors.Is(err, ErrClaimStopReceipt) {
		t.Fatalf("a damaged record: %v", err)
	}
	// A record that names no process would read as this process's own
	// under claimLaunchOwner.local: it is damaged, never trusted.
	if err := os.WriteFile(filepath.Join(f.Dir, "rel-1.json"), []byte(`{"v":1,"request":{"Host":"shop.example"},"txid":41,"seq":8}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.Recorded(ctx, r); !errors.Is(err, ErrClaimStopReceipt) {
		t.Fatalf("a record without its process: %v", err)
	}
}

func TestReleaseFlushFilesCarriesTheLastWakeStateAndEnv(t *testing.T) {
	ctx := context.Background()
	data := release.NewDirStore(t.TempDir())
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	const host = "shop.example"
	if err := reg.Upsert(registry.Route{Host: host, Kind: "service", Addr: "10.0.0.1:3000", Status: "ready", Hibernate: true}); err != nil {
		t.Fatal(err)
	}
	dir, envDir := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(envDir, host+".env"), []byte("KEY=v\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := ReleaseFlushFiles{Data: data, Registry: reg, FilesDir: func(string) string { return dir }, EnvPath: func(h string) string { return filepath.Join(envDir, h+".env") }}
	obs := hostclaim.Observed{Host: host, Claim: &hostclaim.Claim{Host: host, Holder: &hostclaim.Holder{Location: "instances/" + host + "/inc", Generation: "g6"}}}
	first, err := f.Flush(ctx, obs)
	if err != nil || first == 0 {
		t.Fatalf("first flush: %d %v", first, err)
	}
	// A timer registered immediately before the release, and a new file.
	if err := reg.ReplaceTimers(host, []registry.Timer{{Host: host, Name: "late", Kind: "schedule", Spec: "0 3 * * *", Path: "/n", NextAt: 5000, CreatedAt: 10, DueAt: 5000, Registration: "reg-late"}}); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetNextDue(host, 7777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.txt"), []byte("later"), 0o644); err != nil {
		t.Fatal(err)
	}
	seq, err := f.Flush(ctx, obs)
	if err != nil || seq <= first {
		t.Fatalf("second flush: %d %v", seq, err)
	}
	prefix := "instances/" + host + "/inc/files/g6/"
	m, ok, err := hostfiles.Load(ctx, data, prefix)
	if err != nil || !ok || m.Seq != seq {
		t.Fatalf("manifest: %+v %v %v", m, ok, err)
	}
	if _, ok := m.Entries["b.txt"]; !ok {
		t.Fatal("the file written before the release is not in the manifest")
	}
	ws, ok, err := hostfiles.LoadWake(ctx, data, prefix, m, nil)
	if err != nil || !ok || len(ws.Timers) != 1 || ws.Timers[0].Name != "late" || ws.NextDue != 7777 {
		t.Fatalf("wake state: %+v %v %v", ws, ok, err)
	}
	env, err := hostfiles.ReadPlatform(ctx, data, prefix, m, hostfiles.EnvItem, nil)
	if err != nil || string(env) != "KEY=v\n" {
		t.Fatalf("env: %q %v", env, err)
	}
	// Nothing changed: the same sequence, still the final state.
	again, err := f.Flush(ctx, obs)
	if err != nil || again != seq {
		t.Fatalf("repeat: %d %v", again, err)
	}
	// The env file is removed before a later release: the flush stages its
	// deletion, so the final state carries no env, not the old KEY=v.
	if err := os.Remove(filepath.Join(envDir, host+".env")); err != nil {
		t.Fatal(err)
	}
	gone, err := f.Flush(ctx, obs)
	if err != nil || gone <= seq {
		t.Fatalf("flush after the env file was removed: %d %v", gone, err)
	}
	m, ok, err = hostfiles.Load(ctx, data, prefix)
	if err != nil || !ok || m.Seq != gone {
		t.Fatalf("manifest after removal: %+v %v %v", m, ok, err)
	}
	if env, err := hostfiles.ReadPlatform(ctx, data, prefix, m, hostfiles.EnvItem, nil); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a removed env file was still published: %q %v", env, err)
	}
	if again, err := f.Flush(ctx, obs); err != nil || again != gone {
		t.Fatalf("repeat after removal: %d %v", again, err)
	}
	var raw map[string]any
	body, _, _ := data.Get(ctx, hostfiles.ManifestKey(prefix))
	_ = json.Unmarshal(body, &raw)
	if raw["v"] != float64(hostfiles.ManifestVersion) {
		t.Fatalf("manifest version: %v", raw["v"])
	}
}

// Round 14 finding 2: EnsureLocal verifies the receipt's install, restores
// a retired one under the same stamp and verifies it again, refuses a
// restore that is not the receipt's, and never touches an opened P.
func TestEnsureLocalRepairsOnlyUnderTheActiveStampBeforePOpens(t *testing.T) {
	ctx := context.Background()
	e, obs, _, _ := effectsFixture(t)
	receipt := hostclaim.LocalInstall{Box: "dst", Enrollment: "enr-d", InstallStamp: 9, FilesManifestVersion: 1, JournalSHA256: strings.Repeat("e", 64)}
	raw, _ := json.Marshal(receipt)
	obs.Claim.Op.Phase = hostclaim.PhaseRelocatingProbing
	obs.Claim.Op.Journal = map[string]string{"local_install": string(raw), "prepared": "P1", "install_stamp": "9"}
	present, installs := true, 0
	e.VerifyLocal = func(context.Context, hostclaim.Observed, hostclaim.LocalInstall) (bool, error) { return present, nil }
	restored := receipt
	e.Install = func(context.Context, hostclaim.Observed) (hostclaim.LocalInstall, error) {
		installs++
		present = true
		return restored, nil
	}
	if err := e.EnsureLocal(ctx, obs); err != nil || installs != 0 {
		t.Fatalf("a complete install: %v installs=%d", err, installs)
	}
	present = false
	if err := e.EnsureLocal(ctx, obs); err != nil || installs != 1 || !present {
		t.Fatalf("a damaged install under its active stamp: %v installs=%d", err, installs)
	}
	present, restored.InstallStamp = false, 10
	if err := e.EnsureLocal(ctx, obs); !errors.Is(err, ErrClaimStopReceipt) {
		t.Fatalf("a restore under another stamp: %v", err)
	}
	present, installs = false, 0
	obs.Claim.Op.Journal["prepared_opened"] = "P1"
	if err := e.EnsureLocal(ctx, obs); err != nil || installs != 0 {
		t.Fatalf("an opened P was reinstalled: %v installs=%d", err, installs)
	}
}

// Round 15 finding 1: after P opens, VerifyReceipt compares the box's
// durable receipt with the journaled one and nothing else: a missing or
// different receipt is false (the participant marks the operation stuck);
// changed files never trigger a restore.
func TestVerifyReceiptChecksTheReceiptOnly(t *testing.T) {
	ctx := context.Background()
	e, obs, _, _ := effectsFixture(t)
	receipt := hostclaim.LocalInstall{Box: "dst", Enrollment: "enr-d", InstallStamp: 9, FilesManifestVersion: 1, JournalSHA256: strings.Repeat("e", 64)}
	raw, _ := json.Marshal(receipt)
	obs.Claim.Op.Journal = map[string]string{"local_install": string(raw), "prepared": "P1", "prepared_opened": "P1", "install_stamp": "9"}
	stored, present := receipt, true
	e.Receipt = func(context.Context, hostclaim.Observed) (hostclaim.LocalInstall, bool, error) {
		return stored, present, nil
	}
	touched := 0
	e.VerifyLocal = func(context.Context, hostclaim.Observed, hostclaim.LocalInstall) (bool, error) {
		touched++
		return false, nil
	}
	e.Install = func(context.Context, hostclaim.Observed) (hostclaim.LocalInstall, error) {
		touched++
		return receipt, nil
	}
	if ok, err := e.VerifyReceipt(ctx, obs); !ok || err != nil || touched != 0 {
		t.Fatalf("an intact receipt over changed files: %v %v touched=%d", ok, err, touched)
	}
	present = false
	if ok, err := e.VerifyReceipt(ctx, obs); ok || err != nil {
		t.Fatalf("a missing receipt: %v %v", ok, err)
	}
	present, stored.InstallStamp = true, 8
	if ok, err := e.VerifyReceipt(ctx, obs); ok || err != nil {
		t.Fatalf("another installation's receipt: %v %v", ok, err)
	}
}
```

`internal/hostclaim/relocation_test.go`:

```diff
--- a/internal/hostclaim/relocation_test.go
+++ b/internal/hostclaim/relocation_test.go
@@ -206,6 +206,7 @@ func TestRelocationDrainEndToEnd(t *testing.T) {
 		t.Fatalf("certified admission: %+v stamp %d", last, o.Claim.Holder.Stamp)
 	}
 	o = step(t, s, o, RecordProbe("rel-1", Probe{Box: relTarget, Session: o.Claim.Holder.Session}))
+	o = step(t, s, o, RecordProbeStop("rel-1", ProbeStop{Box: relTarget, Session: o.Claim.Holder.Session, Receipt: "fence-1", ReceiptSHA256: strings.Repeat("a", 64)}))
 	o = step(t, s, o, CompleteRelocation("rel-1", counter()))
 	c := o.Claim
 	if c.Op.Kind != KindServing || c.Op.ID != "" || c.Op.Exec != relTarget || !slices.Equal(c.Op.Participants, []string{relTarget}) {
@@ -261,6 +262,7 @@ func TestRelocationFailoverCitesTheFenceAndDeclaresTheLoss(t *testing.T) {
 			t.Fatalf("failover must declare the source's session: %+v", last)
 		}
 		o = step(t, s, o, RecordProbe("rel-1", Probe{Box: relTarget, Session: o.Claim.Holder.Session}))
+		o = step(t, s, o, RecordProbeStop("rel-1", ProbeStop{Box: relTarget, Session: o.Claim.Holder.Session, Receipt: "fence-1", ReceiptSHA256: strings.Repeat("a", 64)}))
 		o = step(t, s, o, CompleteRelocation("rel-1", counter()))
 		owes := slices.ContainsFunc(o.Claim.Obligations, func(ob Obligation) bool { return ob.Kind == "park-local" && ob.Box == relSource })
 		if owes == qualified {
@@ -277,7 +279,8 @@ func TestRelocationFailoverCitesTheFenceAndDeclaresTheLoss(t *testing.T) {
 			l.Session != sourceSession || l.Generation != "g1" || l.Discharge.Qualified != qualified || l.Timers != TimersUnknown || l.Reported {
 			t.Fatalf("retained loss: %+v", l)
 		}
-		if c.Op.Journal != nil || !slices.Contains(c.Lost, relSource) {
+		done, ok := ReadCompletedRelocation(c)
+		if len(c.Op.Journal) != 1 || !ok || done.Op != "rel-1" || done.Stop.Session != c.Holder.Session || done.Phase != PhaseRelocatingProbing || !slices.Contains(c.Lost, relSource) {
 			t.Fatalf("serving kept the journal, or lost the box: %+v %v", c.Op, c.Lost)
 		}
 	}
@@ -619,6 +622,7 @@ func TestRelocationProbeFailureIsANestedRelocation(t *testing.T) {
 	o = step(t, s, o, AdmitWriter(Admission{ObservedOpID: "rel-1", ObservedPhase: PhaseRelocatingProbing, ObservedSession: o.Claim.Holder.Session, ObservedGeneration: o.Claim.Holder.Generation,
 		Box: relSpare, Mode: "cold", NewGeneration: "P2", KeepStamp: true, PredecessorCertified: true, Region: "ie", PredecessorRegion: "ie"}))
 	o = step(t, s, o, RecordProbe("rel-1", Probe{Box: relSpare, Session: o.Claim.Holder.Session}))
+	o = step(t, s, o, RecordProbeStop("rel-1", ProbeStop{Box: relSpare, Session: o.Claim.Holder.Session, Receipt: "fence-1", ReceiptSHA256: strings.Repeat("a", 64)}))
 	o = step(t, s, o, CompleteRelocation("rel-1", counter()))
 	var owed []string
 	for _, ob := range o.Claim.Obligations {
@@ -863,6 +867,7 @@ func TestRelocationRetainsEveryFencedBoxAcrossCompletion(t *testing.T) {
 	o = step(t, s, o, AdmitWriter(Admission{ObservedOpID: "rel-1", ObservedPhase: PhaseRelocatingProbing, ObservedSession: o.Claim.Holder.Session, ObservedGeneration: o.Claim.Holder.Generation,
 		Box: relSpare, Mode: "cold", NewGeneration: "P2", KeepStamp: true, PredecessorCertified: true, Region: "ie", PredecessorRegion: "ie"}))
 	o = step(t, s, o, RecordProbe("rel-1", Probe{Box: relSpare, Session: o.Claim.Holder.Session}))
+	o = step(t, s, o, RecordProbeStop("rel-1", ProbeStop{Box: relSpare, Session: o.Claim.Holder.Session, Receipt: "fence-1", ReceiptSHA256: strings.Repeat("a", 64)}))
 	o = step(t, s, o, CompleteRelocation("rel-1", counter()))
 	c := o.Claim
 	if len(c.EvidenceRefs) != 1 || c.EvidenceRefs[0].Box != relTarget || c.EvidenceRefs[0].Role != "target" || c.EvidenceRefs[0].Session != 0 || !slices.Contains(c.LossRefs, c.EvidenceRefs[0].ID) {
@@ -1096,6 +1101,7 @@ func TestRelocationParksEveryAbandonedPreparedGeneration(t *testing.T) {
 	o = step(t, s, o, AdmitWriter(Admission{ObservedOpID: "rel-1", ObservedPhase: PhaseRelocatingProbing, ObservedSession: o.Claim.Holder.Session, ObservedGeneration: o.Claim.Holder.Generation,
 		Box: relSpare, Mode: "cold", NewGeneration: "P2", KeepStamp: true, PredecessorCertified: true, Region: "ie", PredecessorRegion: "ie"}))
 	o = step(t, s, o, RecordProbe("rel-1", Probe{Box: relSpare, Session: o.Claim.Holder.Session}))
+	o = step(t, s, o, RecordProbeStop("rel-1", ProbeStop{Box: relSpare, Session: o.Claim.Holder.Session, Receipt: "fence-1", ReceiptSHA256: strings.Repeat("a", 64)}))
 	o = step(t, s, o, CompleteRelocation("rel-1", counter()))
 	var parks []string
 	for _, ob := range o.Claim.Obligations {
@@ -1139,6 +1145,7 @@ func TestRelocationParksAPDroppedFromProbeFailed(t *testing.T) {
 	o = step(t, s, o, AdmitWriter(Admission{ObservedOpID: "rel-1", ObservedPhase: PhaseRelocatingProbing, ObservedSession: o.Claim.Holder.Session, ObservedGeneration: o.Claim.Holder.Generation,
 		Box: relSpare, Mode: "cold", NewGeneration: "P2", KeepStamp: true, Region: "ie", PredecessorRegion: "ie"}))
 	o = step(t, s, o, RecordProbe("rel-1", Probe{Box: relSpare, Session: o.Claim.Holder.Session}))
+	o = step(t, s, o, RecordProbeStop("rel-1", ProbeStop{Box: relSpare, Session: o.Claim.Holder.Session, Receipt: "fence-1", ReceiptSHA256: strings.Repeat("a", 64)}))
 	o = step(t, s, o, CompleteRelocation("rel-1", counter()))
 	parked := false
 	for _, ob := range o.Claim.Obligations {
@@ -1298,6 +1305,7 @@ func TestRelocationInstallReleaseFollowsThePin(t *testing.T) {
 	t.Run("the serving CAS drops both", func(t *testing.T) {
 		s, o := relAtPhase(t, "probing+P")
 		o = step(t, s, o, RecordProbe("rel-1", Probe{Box: relTarget, Session: o.Claim.Holder.Session}))
+		o = step(t, s, o, RecordProbeStop("rel-1", ProbeStop{Box: relTarget, Session: o.Claim.Holder.Session, Receipt: "fence-1", ReceiptSHA256: strings.Repeat("a", 64)}))
 		o = step(t, s, o, CompleteRelocation("rel-1", counter()))
 		pair(t, o.Claim)
 		if o.Claim.Op.Journal["install_stamp"] != "" {
```

`internal/hostrelocate/participant_test.go`:

```diff
--- a/internal/hostrelocate/participant_test.go
+++ b/internal/hostrelocate/participant_test.go
@@ -35,6 +35,14 @@ type fakeBox struct {
 	restores, reinstalls, probedMissing int
 	// receiptLost: the box's durable local install receipt is gone.
 	receiptLost bool
+	// preflightErr is root refusing the relocating kind, or
+	// ErrLaterAttemptUnlaunchable (rulings 48, 58).
+	preflightErr error
+	// endProbeErr is a stop root keeps refusing (ruling 67).
+	endProbeErr error
+	// writesOnInstall: the install writes the claim (the typed inventory),
+	// as the production install's RecordInventory does (ruling 62).
+	writesOnInstall bool
 }
 
 func (b *fakeBox) Acknowledge(_ context.Context, o hostclaim.Observed) (hostclaim.ExecutionAcknowledgement, error) {
@@ -48,10 +56,19 @@ func (b *fakeBox) Retained() ([]Participation, error) {
 	}
 	return []Participation{{Host: host, Op: b.op}}, b.retainedErr
 }
-func (b *fakeBox) Finish(_ context.Context, h, op string) error {
+func (b *fakeBox) Finish(ctx context.Context, h, op string) error {
 	b.finished = true
 	b.effects = append(b.effects, "finish "+op)
-	return nil
+	// Production's Finish is the target's hold release, which ends by
+	// marking the completed relocation discharged (region HA ruling 76).
+	obs, err := hostclaim.Read(ctx, b.f.s, h)
+	if err != nil {
+		return err
+	}
+	if done, ok := hostclaim.ReadCompletedRelocation(obs.Claim); ok && done.Op == op && done.Stop.Box == b.box && !done.Discharged {
+		_, err = hostclaim.Update(ctx, b.f.s, obs, hostclaim.MarkCompletedDischarged(op))
+	}
+	return err
 }
 func (b *fakeBox) Ready(context.Context, hostclaim.Observed) error {
 	b.effects = append(b.effects, "ready")
@@ -71,6 +88,9 @@ func (b *fakeBox) Build(context.Context, hostclaim.Observed) error {
 }
 func (b *fakeBox) InstallLocal(_ context.Context, o hostclaim.Observed) (hostclaim.LocalInstall, error) {
 	b.effects = append(b.effects, "install")
+	if b.writesOnInstall {
+		b.f.participant(func(c *hostclaim.Claim) error { c.Op.Journal["test.inventory"] = b.box; return nil })
+	}
 	n, _ := strconv.ParseUint(o.Claim.Op.Journal["install_stamp"], 10, 64)
 	return hostclaim.LocalInstall{Box: b.box, Enrollment: enrollment(b.box), InstallStamp: n, FilesManifestVersion: 1, JournalSHA256: strings.Repeat("e", 64)}, nil
 }
@@ -273,11 +293,19 @@ func TestAParticipantFinishesItsControllerOnceTheOperationIsOver(t *testing.T) {
 	if dst.opened != before+1 {
 		t.Fatalf("the second relocation did not open its own controller: %d -> %d", before, dst.opened)
 	}
-	// Mid-operation, Sweep keeps the controller.
+	// No third relocation starts from spa until spa has finished the
+	// second one (region HA ruling 77); then, mid-operation, Sweep keeps
+	// the controller.
+	pspa := Participant{Claims: f.s, Box: "spa", Enrollment: enrollment("spa"), Effects: spa, Now: f.clock}
+	if _, err := f.w.Start(ctx, host, Request{Reason: hostclaim.ReasonDrain, Source: "spa", Target: "sp2"}); !errors.Is(err, hostclaim.ErrPendingChore) {
+		t.Fatalf("a successor started before spa finished: %v", err)
+	}
+	if err := pspa.Sweep(ctx); err != nil || !spa.finished {
+		t.Fatalf("spa kept the second relocation's controller: %v", err)
+	}
 	if _, err := f.w.Start(ctx, host, Request{Reason: hostclaim.ReasonDrain, Source: "spa", Target: "sp2"}); err != nil {
 		t.Fatal(err)
 	}
-	pspa := Participant{Claims: f.s, Box: "spa", Enrollment: enrollment("spa"), Effects: spa, Now: f.clock}
 	spa.finished = false
 	if _, err := pspa.Step(ctx, host); err != nil {
 		t.Fatal(err)
@@ -390,3 +418,16 @@ func TestAParticipantRestoresALocalInstallRetiredAfterItEntersProbing(t *testing
 		t.Fatalf("restores %d, probes over a missing install %d, reinstalls after P %d", dst.restores, dst.probedMissing, dst.reinstalls)
 	}
 }
+
+func (b *fakeBox) Preflight(context.Context, hostclaim.Observed) error {
+	b.effects = append(b.effects, "preflight")
+	return b.preflightErr
+}
+
+func (b *fakeBox) EndProbe(_ context.Context, o hostclaim.Observed) (hostclaim.ProbeStop, error) {
+	b.effects = append(b.effects, "end-probe")
+	if b.endProbeErr != nil {
+		return hostclaim.ProbeStop{}, b.endProbeErr
+	}
+	return hostclaim.ProbeStop{Box: b.box, Session: o.Claim.Holder.Session, Receipt: "fence-" + b.box, ReceiptSHA256: strings.Repeat("a", 64)}, nil
+}
```

`internal/hostrelocate/worker_test.go`:

```diff
--- a/internal/hostrelocate/worker_test.go
+++ b/internal/hostrelocate/worker_test.go
@@ -284,6 +284,8 @@ func TestWorkerDrivesADrain(t *testing.T) {
 	f.worker(ErrNotYet) // probing, no probe result, within the deadline
 	o = f.claim()
 	f.participant(hostclaim.RecordProbe(o.Claim.Op.ID, hostclaim.Probe{Box: "dst", Session: o.Claim.Holder.Session}))
+	f.worker(ErrNotYet) // the probe passed; its session is not stopped yet (ruling 49)
+	f.participant(hostclaim.RecordProbeStop(o.Claim.Op.ID, hostclaim.ProbeStop{Box: "dst", Session: o.Claim.Holder.Session, Receipt: "fence-1", ReceiptSHA256: strings.Repeat("a", 64)}))
 	if o = f.worker(nil); o.Claim.Op.Kind != hostclaim.KindServing || o.Claim.Op.Exec != "dst" {
 		t.Fatalf("serving: %+v", o.Claim.Op)
 	}
```

Delete `internal/host/relocationcontrollers_linux_test.go`: they test stage A's controller set, which this task deletes, ruling 42.

Delete `internal/host/relocationlifecycle_linux_test.go`: they test stage A's controller set, which this task deletes, ruling 42.

- [ ] **Step 2: Run them to see them fail**

Run:

```bash
nice -n 19 go test ./internal/host/ -count=1 -run '^(TestRelease|TestRelocationRelease|TestRelocationJournals|TestRelocationAcknowledges|TestCensusInitializesWithOld)' 
nice -n 19 go test ./internal/hostclaim/ ./internal/hostrelocate/ -count=1
nice -n 19 go test ./internal/activator/ -count=1 -run 'TestFenceAndStopAs|TestAPlainFence|TestLiftFenceAs'
```

Expected: FAIL to compile: `undefined: hostclaim.ProbeStop`, `a.FenceAndStopAs undefined`.

- [ ] **Step 3: The claim's probe-stop primitives**

Ruling 49 step 4, ruling 56's record, ruling 60's `installed_at`, ruling 67's `Probe.At`, and ruling 77's discharge mark with ruling 81's one barrier, which `StartGuard` calls too (N13).

`internal/hostclaim/relocation.go`:

```diff
--- a/internal/hostclaim/relocation.go
+++ b/internal/hostclaim/relocation.go
@@ -165,6 +165,10 @@ type LocalInstall struct {
 type Probe struct {
 	Box     string `json:"box"`
 	Session uint64 `json:"session"`
+	// At is when the probe passed (rev 4, ruling 67): the start of the
+	// bound on obtaining its stop receipt. Zero in a probe journaled before
+	// rev 4; the worker then counts from probing_since.
+	At time.Time `json:"at,omitzero"`
 }
 
 // Target names a box for the relocation's target slot.
@@ -258,6 +262,13 @@ func RelocationStartGuard(c *Claim, region, source, target string, sourceFenced
 	if c.Holder == nil || c.Op.Kind != KindServing || c.Op.ID != "" {
 		return fmt.Errorf("%w: kind %q", ErrWrongState, c.Op.Kind)
 	}
+	fenced := ""
+	if sourceFenced {
+		fenced = source
+	}
+	if err := completionBarrier(c, fenced); err != nil {
+		return err
+	}
 	for _, o := range c.Obligations {
 		switch {
 		case o.Kind == "park-replica" && o.Region == region:
@@ -1009,6 +1020,11 @@ func CompleteRelocation(opID string, newID func() string) func(*Claim) error {
 		if !readJournal(c.Op, "probe", &p) || p.Box != c.Op.Exec || p.Session != c.Holder.Session || c.Holder.WriterBox != p.Box {
 			return fmt.Errorf("%w: no passing probe of the current session", ErrRelocation)
 		}
+		if !probeStopped(c, p) {
+			// Ruling 49: the kind change ends the probe's session, so the
+			// session is stopped, with root's receipt, before it.
+			return fmt.Errorf("%w: the probe's session is not stopped", ErrRelocation)
+		}
 		target := c.Op.Exec
 		var owed []string
 		readJournal(c.Op, "installed_boxes", &owed)
@@ -1052,7 +1068,21 @@ func CompleteRelocation(opID string, newID func() string) func(*Claim) error {
 				c.Obligations = append(c.Obligations, Obligation{ID: newID(), Op: opID, Kind: "park-generation", Region: region, Generation: g, Retirement: newID(), Owner: "region:" + region})
 			}
 		}
-		c.Op = Op{Kind: KindServing, Exec: target, Participants: []string{target}}
+		var stop ProbeStop
+		readJournal(c.Op, "probe_stop", &stop)
+		done, err := json.Marshal(CompletedRelocation{Op: opID, Stop: stop, Stamp: c.Holder.Stamp, Phase: c.Op.Phase, Generation: c.Holder.Generation})
+		if err != nil {
+			return err
+		}
+		// Ruling 56: the serving op keeps the stopped probe session's
+		// receipt reference for the next cold wake's handover.
+		next := Op{Kind: KindServing, Exec: target, Participants: []string{target}, Journal: map[string]string{JournalCompleted: string(done)}}
+		if c.Op.Journal["conversion"] == "committed-landing" {
+			// M1 on amadan #236: the move this relocation finished is named
+			// on the serving op, so moves' close can find it.
+			next.Journal["released_move"] = opID
+		}
+		c.Op = next
 		return nil
 	}
 }
```

`internal/hostclaim/relocation_probestop.go` (new):

```go
package hostclaim

import (
	"fmt"
	"slices"
	"time"
)

// ProbeStop is the target's journaled stop of its passed probe session
// (region HA ruling 49): root's full-stop receipt for the writer-session
// stop (hostguard.WriterStopObligation) of exactly that session, taken
// while the op is still relocating/probing. The serving CAS requires it,
// so the kind change never strands a running session.
type ProbeStop struct {
	Box           string `json:"box"`
	Session       uint64 `json:"session"`
	Receipt       string `json:"receipt"`
	ReceiptSHA256 string `json:"receipt_sha256"`
}

// RecordProbeStop journals the executor's stop of its passed probe session.
// It is bound to op.exec, the journaled passing probe and the holder's
// current session; a different stop already journaled is refused.
func RecordProbeStop(opID string, s ProbeStop) func(*Claim) error {
	return func(c *Claim) error {
		if err := requireRelocation(c, opID, PhaseRelocatingProbing); err != nil {
			return err
		}
		var p Probe
		if !readJournal(c.Op, "probe", &p) || p.Box != c.Op.Exec || p.Session != c.Holder.Session {
			return fmt.Errorf("%w: no passing probe of the current session to stop", ErrRelocation)
		}
		if s.Box != p.Box || s.Session != p.Session || s.Receipt == "" || !isHex64(s.ReceiptSHA256) {
			return fmt.Errorf("%w: the stop is not of the probe's session", ErrRelocation)
		}
		var old ProbeStop
		if readJournal(c.Op, "probe_stop", &old) {
			if old == s {
				return ErrAlreadyRecorded
			}
			return fmt.Errorf("%w: a different probe stop is journaled", ErrRelocation)
		}
		return journalJSON(c, "probe_stop", s)
	}
}

// probeStopped reports whether the journaled probe stop names the passed
// probe's session (CompleteRelocation's gate).
func probeStopped(c *Claim, p Probe) bool {
	var s ProbeStop
	return readJournal(c.Op, "probe_stop", &s) && s.Box == p.Box && s.Session == p.Session && s.Receipt != ""
}

// CompletedRelocation is the serving op's record of the relocation it
// ended (region HA ruling 56): the op, and the probe session's stop that
// root receipted at relocating/probing. The next serving cold wake on Box
// hands over from exactly that receipt (ColdHandover.Run takes the prior
// receipt's target as it is), and the participation discharge (claim ask
// C10) reads it. Journaled by CompleteRelocation under JournalCompleted.
type CompletedRelocation struct {
	Op         string    `json:"op"`
	Stop       ProbeStop `json:"stop"`
	Stamp      uint64    `json:"stamp"`      // the stopped session's installation stamp
	Phase      string    `json:"phase"`      // the stop's phase: probing
	Generation string    `json:"generation"` // the stopped session's generation
	// Discharged is set by MarkCompletedDischarged once the box the
	// relocation completed on has discharged its probe's participation
	// (claim ask C10). Until then no successor relocation starts from that
	// box (RelocationStartGuard): its participation slot is still the old
	// op's, and main's Prepare for a successor would answer ErrLost.
	Discharged bool `json:"discharged,omitempty"`
}

// JournalCompleted is the serving op's journal key for CompletedRelocation.
const JournalCompleted = "completed_relocation"

// ReadCompletedRelocation reads the serving op's record; false when none.
func ReadCompletedRelocation(c *Claim) (CompletedRelocation, bool) {
	var r CompletedRelocation
	if c == nil || c.Op.Kind != KindServing || !readJournal(c.Op, JournalCompleted, &r) || r.Op == "" || r.Stop.Box == "" || r.Stop.Session == 0 {
		return CompletedRelocation{}, false
	}
	return r, true
}

// completionBarrier is region HA ruling 77, the one barrier every start
// from serving passes (StartGuard for moves, deletes, purges and
// placements; RelocationStartGuard for relocations): while the serving
// op's completed relocation is not marked discharged, the box it completed
// on still holds that op's participation slot, and main's Prepare for any
// successor operation would answer ErrLost, so nothing starts. A
// completion box on lost, or the one the start itself cites as fenced
// (fencedSource, a failover's source), holds nothing a successor needs: a
// dead box's slot binds nothing on another box.
func completionBarrier(c *Claim, fencedSource string) error {
	done, ok := ReadCompletedRelocation(c)
	if !ok || done.Discharged || slices.Contains(c.Lost, done.Stop.Box) || (fencedSource != "" && fencedSource == done.Stop.Box) {
		return nil
	}
	return fmt.Errorf("%w: relocation %s is not yet discharged on %s", ErrPendingChore, done.Op, done.Stop.Box)
}

// MarkCompletedDischarged records, on the serving op, that the box the
// relocation opID completed on has discharged its participation. It
// changes nothing else; a repeat is ErrAlreadyRecorded. A serving op with
// no completed relocation is ErrWrongState, and one that records another
// op is ErrRelocation.
func MarkCompletedDischarged(opID string) func(*Claim) error {
	return func(c *Claim) error {
		r, ok := ReadCompletedRelocation(c)
		if !ok {
			return fmt.Errorf("%w: no completed relocation on the serving op", ErrWrongState)
		}
		if r.Op != opID {
			return fmt.Errorf("%w: the serving op records %s, not %s", ErrRelocation, r.Op, opID)
		}
		if r.Discharged {
			return ErrAlreadyRecorded
		}
		r.Discharged = true
		return journalJSON(c, JournalCompleted, r)
	}
}

// ToInstalledAt is ToInstalled that also journals installed_at, the start
// of the installed bound (ruling 60).
func ToInstalledAt(opID string, a PreparedAuthority, now time.Time) func(*Claim) error {
	inner := ToInstalled(opID, a)
	return func(c *Claim) error {
		if now.IsZero() {
			return fmt.Errorf("%w: installed needs its start time", ErrRelocation)
		}
		if err := inner(c); err != nil {
			return err
		}
		c.Op.Journal["installed_at"] = now.UTC().Format(time.RFC3339Nano)
		return nil
	}
}
```

`internal/hostclaim/ops.go`:

```diff
--- a/internal/hostclaim/ops.go
+++ b/internal/hostclaim/ops.go
@@ -22,10 +22,15 @@ func RequireOp(id string) func(*Claim) error {
 
 // StartGuard is §4: one operation at a time, started from serving, and
 // CC11: never over a chore in a region or box the operation will write.
+// Region HA N13 (ruling 77): nor while a completed relocation's box has
+// not discharged its participation (completionBarrier).
 func StartGuard(c *Claim, regions, boxes []string) error {
 	if c.Holder == nil || c.Op.Kind != KindServing {
 		return fmt.Errorf("%w: kind %q", ErrWrongState, c.Op.Kind)
 	}
+	if err := completionBarrier(c, ""); err != nil {
+		return err
+	}
 	inR, inB := set(regions), set(boxes)
 	for _, o := range c.Obligations {
 		if (o.Region != "" && inR[o.Region]) || (o.Box != "" && inB[o.Box]) {
```

The activator's owned fence (ruling 75). `FenceAndStopAs` is `FenceAndStopIfUnfenced` that also meets again exactly the fence its owner installed at that generation; a plain install or lift clears the owner.

`internal/activator/maintenance.go`:

```diff
--- a/internal/activator/maintenance.go
+++ b/internal/activator/maintenance.go
@@ -51,7 +51,7 @@ func (o *stopObservation) complete() bool {
 // ErrStopUnproven guarantees this call installed a fence, but proves no stop.
 // A missing entry is not evidence that a prior process or replica stopped.
 func (a *Service) FenceAndStop(ctx context.Context, host string, generation uint64) (*StopEvidence, error) {
-	return a.fenceAndStop(ctx, host, generation, false)
+	return a.fenceAndStop(ctx, host, generation, false, "")
 }
 
 // FenceAndStopIfUnfenced is FenceAndStop for a caller that must never take
@@ -62,10 +62,28 @@ func (a *Service) FenceAndStop(ctx context.Context, host string, generation uint
 // generation, it answers ErrFenceHeld, installs nothing and stops nothing.
 // Otherwise it is FenceAndStop, answers included.
 func (a *Service) FenceAndStopIfUnfenced(ctx context.Context, host string, generation uint64) (*StopEvidence, error) {
-	return a.fenceAndStop(ctx, host, generation, true)
+	return a.fenceAndStop(ctx, host, generation, true, "")
 }
 
-func (a *Service) fenceAndStop(ctx context.Context, host string, generation uint64, exclusive bool) (*StopEvidence, error) {
+// FenceAndStopAs is FenceAndStopIfUnfenced for a caller that must be able
+// to meet its own fence again: a retry after a lost answer, or after the
+// caller's own later step failed. owner is the caller's persisted name for
+// this one fence. Under the lock that installs, a held fence is the
+// caller's only when it was installed by FenceAndStopAs with exactly this
+// owner at exactly this generation; then the call is FenceAndStop under it
+// (it re-collects the stop evidence). Any other held fence, of any
+// generation and however installed, answers ErrFenceHeld, installs nothing
+// and stops nothing. Fences live only in this process, so after a restart
+// no fence is the caller's, whatever it persisted. An empty owner is
+// ErrFenceGeneration.
+func (a *Service) FenceAndStopAs(ctx context.Context, host string, generation uint64, owner string) (*StopEvidence, error) {
+	if owner == "" {
+		return nil, ErrFenceGeneration
+	}
+	return a.fenceAndStop(ctx, host, generation, true, owner)
+}
+
+func (a *Service) fenceAndStop(ctx context.Context, host string, generation uint64, exclusive bool, owner string) (*StopEvidence, error) {
 	if a == nil || !controlname.ValidHostShape(host) || generation == 0 {
 		return nil, ErrFenceGeneration
 	}
@@ -100,17 +118,32 @@ func (a *Service) fenceAndStop(ctx context.Context, host string, generation uint
 			a.fences = make(map[string]uint64)
 		}
 		prior := a.fences[host]
+		own := owner != "" && prior == generation && a.fenceOwners[host] == owner
 		// Only before this call installs: on a later round of the loop the
 		// fence held is this call's own.
-		if exclusive && !installed && prior != 0 {
+		if exclusive && !installed && prior != 0 && !own {
 			a.mu.Unlock()
 			return nil, ErrFenceHeld
 		}
+		if owner != "" && installed && !own {
+			// An owned fence replaced while this call waited is no longer
+			// this call's: it installed one, and proves nothing more.
+			a.mu.Unlock()
+			return nil, ErrStopUnproven
+		}
 		if prior > generation {
 			a.mu.Unlock()
 			return nil, ErrFenceGeneration
 		}
 		a.fences[host] = generation
+		if owner != "" {
+			if a.fenceOwners == nil {
+				a.fenceOwners = make(map[string]string)
+			}
+			a.fenceOwners[host] = owner
+		} else {
+			delete(a.fenceOwners, host)
+		}
 		installed = true
 		e := a.entries[host]
 		if e == nil {
@@ -165,6 +198,25 @@ func (a *Service) LiftFence(host string, generation uint64) bool {
 		return false
 	}
 	delete(a.fences, host)
+	delete(a.fenceOwners, host)
+	return true
+}
+
+// LiftFenceAs is LiftFence for an owned fence: it lifts host's fence only
+// when it is exactly the one FenceAndStopAs installed with owner at
+// generation, and reports whether it lifted anything. A fence another
+// operation installed at the same generation stays.
+func (a *Service) LiftFenceAs(host string, generation uint64, owner string) bool {
+	if a == nil || generation == 0 || owner == "" {
+		return false
+	}
+	a.mu.Lock()
+	defer a.mu.Unlock()
+	if a.fences[host] != generation || a.fenceOwners[host] != owner {
+		return false
+	}
+	delete(a.fences, host)
+	delete(a.fenceOwners, host)
 	return true
 }
 
```

`internal/activator/activator.go`:

```diff
--- a/internal/activator/activator.go
+++ b/internal/activator/activator.go
@@ -943,7 +943,10 @@ type Service struct {
 	// converges (recycleWorkerLocked), so the two share one pace. Under a.mu.
 	convergeBudget int
 
-	fences            map[string]uint64
+	fences map[string]uint64
+	// fenceOwners names the owner of an owned fence (FenceAndStopAs), by
+	// host. A fence installed any other way has no entry. Under a.mu.
+	fenceOwners       map[string]string
 	tokenPreparations map[string]chan struct{}
 	stopHistory       map[string]*stopObservation
 	// straySidecars are legacy sidecars whose termination is unproven, per
```

- [ ] **Step 4: The participant's gate and probe stop, and the worker's bounds**

Ruling 48 (nothing counted while root refuses the kind), ruling 58 (`ErrLaterAttemptUnlaunchable` until C11), ruling 62 (`sameInstallation`), ruling 49 (the probe-stop branch), and rulings 60 and 67 (the bounds).

`internal/hostrelocate/participant.go`:

```diff
--- a/internal/hostrelocate/participant.go
+++ b/internal/hostrelocate/participant.go
@@ -4,6 +4,7 @@ import (
 	"context"
 	"encoding/json"
 	"errors"
+	"fmt"
 	"slices"
 	"time"
 
@@ -70,6 +71,15 @@ type Effects interface {
 	// caller counts an attempt in the claim before each call, so a Probe
 	// that returned early would spend the attempts without probing.
 	Probe(ctx context.Context, obs hostclaim.Observed, certified bool) (session uint64, passed bool, err error)
+	// Preflight is called in probing before an attempt is counted (region
+	// HA ruling 48): root's isolated launch must speak the protocol and
+	// install an attempt reader for relocating, or nothing is counted.
+	Preflight(context.Context, hostclaim.Observed) error
+	// EndProbe stops this box's passed probe session while the op is still
+	// relocating/probing and returns root's receipt for it (ruling 49):
+	// the activator's local fence and stop, then the claim's writer-session
+	// stop through root. Idempotent for one session.
+	EndProbe(context.Context, hostclaim.Observed) (hostclaim.ProbeStop, error)
 	// Retained lists the participations whose execution controllers this
 	// box still holds; Finish closes one and releases its lifetime lock.
 	// A controller is finished once the claim no longer runs that
@@ -152,8 +162,15 @@ func (p Participant) Step(ctx context.Context, host string) (hostclaim.Observed,
 			if err := p.Effects.EnsureLocal(ctx, obs); err != nil {
 				return obs, err
 			}
+			// A repairing EnsureLocal may have written the claim (the
+			// typed inventory): the transition is made on a fresh read of
+			// the same installation (rev 3, Astra round 2 finding 2).
+			fresh, err := p.sameInstallation(ctx, obs, hostclaim.PhaseInstalled)
+			if err != nil {
+				return obs, err
+			}
 			// The target enters probing itself (§5.8 phase table).
-			return p.update(ctx, obs, hostclaim.ToProbing(id, p.Now()))
+			return p.update(ctx, fresh, hostclaim.ToProbing(id, p.Now()))
 		}
 		l, err := p.Effects.InstallLocal(ctx, obs)
 		if err != nil {
@@ -162,7 +179,14 @@ func (p Participant) Step(ctx context.Context, host string) (hostclaim.Observed,
 		if l.Box != p.Box || l.Enrollment != p.Enrollment {
 			return obs, ErrRefused
 		}
-		return p.update(ctx, obs, hostclaim.RecordLocalInstall(id, l))
+		// The install recorded its typed inventory in the claim (park's
+		// RecordInventory): record the receipt on a fresh read of the
+		// same installation, never on the stale observation.
+		fresh, err := p.sameInstallation(ctx, obs, hostclaim.PhaseInstalled)
+		if err != nil {
+			return obs, err
+		}
+		return p.update(ctx, fresh, hostclaim.RecordLocalInstall(id, l))
 	case executor && c.Op.Phase == hostclaim.PhaseRelocatingProbing && c.Op.Journal["probe"] == "":
 		if !hostclaim.PreparedOpened(c) {
 			// Before P's first admission the local install must be whole.
@@ -180,6 +204,24 @@ func (p Participant) Step(ctx context.Context, host string) (hostclaim.Observed,
 				return p.update(ctx, obs, hostclaim.MarkStuck(id, "the local install receipt is missing after P was admitted (§5.8, B2-5)"))
 			}
 		}
+		// EnsureLocal may have written the claim: count on a fresh read
+		// of the same installation.
+		if !hostclaim.PreparedOpened(c) {
+			fresh, err := p.sameInstallation(ctx, obs, hostclaim.PhaseRelocatingProbing)
+			if err != nil {
+				return obs, err
+			}
+			obs, c = fresh, fresh.Claim
+		}
+		// Root must be able to authorize a relocating launch before an
+		// attempt is spent (ruling 48): a refusal counts nothing. A later
+		// attempt root cannot launch (ruling 58, until claim ask C11) is
+		// probe-failed now, not three uncountable refusals.
+		if err := p.Effects.Preflight(ctx, obs); errors.Is(err, ErrLaterAttemptUnlaunchable) {
+			return p.update(ctx, obs, hostclaim.ToProbeFailed(id, p.Now()))
+		} else if err != nil {
+			return obs, errors.Join(ErrNotYet, err)
+		}
 		// The attempt is counted in the claim before it is made (§5.8:
 		// at most three); the fourth is probe-failed, by this CAS.
 		counted, err := hostclaim.Update(ctx, p.Claims, obs, hostclaim.BeginProbeAttempt(id, p.Box))
@@ -190,7 +232,7 @@ func (p Participant) Step(ctx context.Context, host string) (hostclaim.Observed,
 			return obs, err
 		}
 		obs, c = counted, counted.Claim
-		session, passed, err := p.Effects.Probe(ctx, obs, certifiedFor(c))
+		session, passed, err := p.Effects.Probe(ctx, obs, CertifiedFor(c))
 		if err != nil || !passed {
 			return obs, errors.Join(ErrNotYet, err)
 		}
@@ -200,11 +242,45 @@ func (p Participant) Step(ctx context.Context, host string) (hostclaim.Observed,
 		if err != nil || fresh.Absent {
 			return obs, errors.Join(ErrNotYet, err)
 		}
-		return p.update(ctx, fresh, hostclaim.RecordProbe(id, hostclaim.Probe{Box: p.Box, Session: session}))
+		return p.update(ctx, fresh, hostclaim.RecordProbe(id, hostclaim.Probe{Box: p.Box, Session: session, At: p.Now()}))
+	case executor && c.Op.Phase == hostclaim.PhaseRelocatingProbing && c.Op.Journal["probe_stop"] == "":
+		// Ruling 49: the passed probe's session is stopped, with root's
+		// receipt, before the serving CAS ends it.
+		s, err := p.Effects.EndProbe(ctx, obs)
+		if err != nil {
+			return obs, err
+		}
+		fresh, err := hostclaim.Read(ctx, p.Claims, host)
+		if err != nil || fresh.Absent {
+			return obs, errors.Join(ErrNotYet, err)
+		}
+		return p.update(ctx, fresh, hostclaim.RecordProbeStop(id, s))
 	}
 	return obs, ErrNotYet
 }
 
+// ErrLaterAttemptUnlaunchable is Preflight's answer for a cold attempt
+// after P's opening while root pins every relocating launch to
+// install_stamp (claimLaunchAuthority, claim ask C11; ruling 58).
+var ErrLaterAttemptUnlaunchable = errors.New("hostrelocate: root cannot launch a relocation attempt after P's opening")
+
+// sameInstallation re-reads the claim after an effect that may have written
+// it and requires the same operation, executor, phase, prepared P and
+// install stamp, unstuck: only the effect's own bookkeeping may differ.
+func (p Participant) sameInstallation(ctx context.Context, obs hostclaim.Observed, phase string) (hostclaim.Observed, error) {
+	fresh, err := hostclaim.Read(ctx, p.Claims, obs.Host)
+	if err != nil {
+		return obs, err
+	}
+	a, b := obs.Claim, fresh.Claim
+	if fresh.Absent || b == nil || b.Holder == nil || b.Op.Kind != hostclaim.KindRelocating || b.Op.ID != a.Op.ID || b.Op.Exec != p.Box || b.Op.Phase != phase ||
+		b.Op.Journal["prepared"] != a.Op.Journal["prepared"] || b.Op.Journal["install_stamp"] != a.Op.Journal["install_stamp"] || b.Op.Journal["stuck"] != "" ||
+		b.Holder.Incarnation != a.Holder.Incarnation || b.Holder.Session != a.Holder.Session || b.Holder.Stamp != a.Holder.Stamp {
+		return obs, errors.Join(ErrNotYet, fmt.Errorf("%w: the installation changed under the effect", ErrRefused))
+	}
+	return fresh, nil
+}
+
 // Sweep finishes every retained controller whose participation is over:
 // the claim no longer runs that operation, or this box is no longer a
 // participant of it. It runs once per pass, for hosts the pass itself
@@ -231,7 +307,7 @@ func (p Participant) Sweep(ctx context.Context) error {
 	return errors.Join(errs...)
 }
 
-// certifiedFor is whether the probe admission certifies its predecessor
+// CertifiedFor is whether the probe admission certifies its predecessor
 // (§5.8, L9): only the admission that opens P, when this operation
 // journaled a release whose session is the predecessor writer's. Claim
 // Plan 11 gives a relocation no coverage value of its own, so the release
@@ -239,7 +315,7 @@ func (p Participant) Sweep(ctx context.Context) error {
 // opening only with that release and a pin reaching it
 // (relocationProbeOpening). Otherwise false: a failover, a later attempt,
 // or a host that never had a writer is an uncertified cold admission.
-func certifiedFor(c *hostclaim.Claim) bool {
+func CertifiedFor(c *hostclaim.Claim) bool {
 	var r hostclaim.Release
 	if json.Unmarshal([]byte(c.Op.Journal["release"]), &r) != nil || r.ReleasedBy == "" {
 		return false
```

`internal/hostrelocate/worker.go`:

```diff
--- a/internal/hostrelocate/worker.go
+++ b/internal/hostrelocate/worker.go
@@ -394,13 +394,31 @@ func (w Worker) Step(ctx context.Context, host string) (hostclaim.Observed, erro
 		if err != nil {
 			return obs, err
 		}
-		if c.Op.Journal["probe"] != "" {
+		if c.Op.Journal["probe"] != "" && c.Op.Journal["probe_stop"] != "" {
 			next, err := w.update(ctx, obs, hostclaim.CompleteRelocation(id, w.NewID))
 			if err == nil {
 				w.Notify(ctx)
 			}
 			return next, err
 		}
+		if c.Op.Journal["probe"] != "" {
+			// The target stops its probe session first (ruling 49). Ruling
+			// 67: bounded. If root's stop receipt cannot be had (the
+			// execution lease lost after RecordProbe, so the participant
+			// never passes Ready; a stop root keeps refusing), the op is
+			// stuck ReleaseDeadline after the probe passed, for an operator.
+			// Nothing is released: the participation's denial, the row's
+			// hold and the session stay as they are.
+			var p hostclaim.Probe
+			passed := since.Add(ProbeDeadline)
+			if json.Unmarshal([]byte(c.Op.Journal["probe"]), &p) == nil && !p.At.IsZero() {
+				passed = p.At
+			}
+			if w.Now().Sub(passed) > ReleaseDeadline {
+				return w.update(ctx, obs, hostclaim.MarkStuck(id, fmt.Sprintf("%s passed its probe but no root stop receipt for session %d within %s: an operator must obtain the stop", c.Op.Exec, p.Session, ReleaseDeadline)))
+			}
+			return obs, ErrNotYet
+		}
 		if w.Now().Sub(since) > ProbeDeadline {
 			return w.update(ctx, obs, hostclaim.ToProbeFailed(id, w.Now()))
 		}
@@ -410,9 +428,19 @@ func (w Worker) Step(ctx context.Context, host string) (hostclaim.Observed, erro
 		if err != nil || !done || !acked(c) {
 			return obs, errors.Join(ErrNotYet, err)
 		}
-		return w.update(ctx, obs, hostclaim.ToInstalled(id, a))
+		return w.update(ctx, obs, hostclaim.ToInstalledAt(id, a, w.Now()))
+	case hostclaim.PhaseInstalled:
+		// The target's local install and its entry into probing (Plan 6b).
+		// Ruling 60: bounded. A target that cannot enter probing within
+		// ProbeDeadline (a retired stamp, a participation main denies) is
+		// stuck for an operator: no automatic replacement of a live target
+		// is made here.
+		at, err := time.Parse(time.RFC3339Nano, c.Op.Journal["installed_at"])
+		if err == nil && w.Now().Sub(at) > ProbeDeadline {
+			return w.update(ctx, obs, hostclaim.MarkStuck(id, fmt.Sprintf("%s did not enter probing within %s of installed", c.Op.Exec, ProbeDeadline)))
+		}
+		return obs, ErrNotYet
 	}
-	// installed is the target's: its local install and its probe (Plan 6b).
 	return obs, ErrNotYet
 }
 
```

- [ ] **Step 5: Main's participation owner (N1) and the N12 seam**

`internal/host/claimparticipation_relocation.go` (new):

```go
package host

import (
	"context"

	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
	execlease "github.com/carlosframework/platform/internal/hostexec"
)

// Acknowledged is region HA's read of main's participation for a
// relocating operation (rev 2, ruling 42). It adds no authority: it is
// Prepare, exactly as WorkSource.Prepare and the participation loop call
// it, then the slot's own Ready. Whichever caller comes first opens the
// box's one controller for {host, op}; every later caller gets that same
// controller's state. A lost or failed controller is main's retained
// denial (CC9), returned as its error and never replaced here.
func (p *productionClaimLocal) Acknowledged(ctx context.Context, o hostclaim.Observed) (execlease.State, error) {
	if o.Claim == nil || o.Claim.Holder == nil || o.Claim.Op.Kind != hostclaim.KindRelocating {
		return execlease.State{}, hostbox.ErrChanged
	}
	if err := p.Prepare(ctx, o); err != nil {
		return execlease.State{}, err
	}
	p.mu.Lock()
	slot := p.slots[o.Host]
	p.mu.Unlock()
	if slot == nil {
		return execlease.State{}, execlease.ErrInactive
	}
	select {
	case <-slot.Ready:
	case <-ctx.Done():
		return execlease.State{}, ctx.Err()
	}
	if slot.Err != nil {
		return execlease.State{}, slot.Err
	}
	if slot.Controller == nil {
		return execlease.State{}, execlease.ErrInactive
	}
	return slot.Controller.Ready(ctx)
}
```

`internal/host/claimparticipation.go`:

```diff
--- a/internal/host/claimparticipation.go
+++ b/internal/host/claimparticipation.go
@@ -42,6 +42,30 @@ type productionClaimLocal struct {
 	loopCancel   context.CancelFunc
 	loopDone     chan struct{}
 	stopIdentity *claimStopLocal
+	// lockRoot is a test seam (region HA N12). Set, the participation's
+	// hostguard and hostexec locks live under it and its controllers skip
+	// the update-floor check (their UpdateGuardDir is empty; main's floor
+	// tests cover it). Empty is production: /run/carlos's locks and the
+	// floor under OptDir.
+	lockRoot string
+}
+
+// lockDir is the named lock directory under lockRoot, or "" (the
+// package's default) when lockRoot is unset.
+func (p *productionClaimLocal) lockDir(name string) string {
+	if p.lockRoot == "" {
+		return ""
+	}
+	return filepath.Join(p.lockRoot, name)
+}
+
+// updateFloor is the controller's update-floor guard directory and
+// journal: production's under OptDir, none under the N12 test seam.
+func (p *productionClaimLocal) updateFloor() (string, string) {
+	if p.lockRoot != "" {
+		return "", ""
+	}
+	return filepath.Join(p.Resources.OptDir, "system", "guard"), filepath.Join(p.Resources.OptDir, "system", "router", "journal.json")
 }
 
 func (p *productionClaimLocal) bind(ctx context.Context, a *ClaimAssembly) error {
@@ -106,7 +130,7 @@ func (p *productionClaimLocal) prepareWith(ctx context.Context, actor hostbox.Ac
 			if err != nil {
 				return err
 			}
-			return p.clearUntracked(ctx, actor, o, state, execlease.Config{Binding: state.Binding, Guard: hostguard.Guard{DataDir: p.Resources.DataDir, Claims: hostguard.StoreReader{Store: p.Store}}})
+			return p.clearUntracked(ctx, actor, o, state, execlease.Config{Binding: state.Binding, Guard: hostguard.Guard{DataDir: p.Resources.DataDir, LockDir: p.lockDir("hostguard"), Claims: hostguard.StoreReader{Store: p.Store}}, LockDir: p.lockDir("hostexec")})
 		}
 		select {
 		case <-old.Ready:
@@ -179,7 +203,8 @@ func (p *productionClaimLocal) prepareWith(ctx context.Context, actor hostbox.Ac
 	p.slots[o.Host] = slot
 	p.mu.Unlock()
 	binding := execlease.Binding{Box: actor.Box, Enrollment: actor.Enrollment, Host: o.Host, Incarnation: c.Holder.Incarnation, Op: c.Op.ID, BootID: strings.TrimSpace(string(boot))}
-	slot.Config = execlease.Config{Binding: binding, Store: p.Store, Guard: hostguard.Guard{DataDir: p.Resources.DataDir, Claims: hostguard.StoreReader{Store: p.Store}}, Directory: p.Directory, Clock: execlease.SystemClock{}, UpdateGuardDir: filepath.Join(p.Resources.OptDir, "system", "guard"), UpdateJournal: filepath.Join(p.Resources.OptDir, "system", "router", "journal.json"),
+	floor, journal := p.updateFloor()
+	slot.Config = execlease.Config{Binding: binding, Store: p.Store, Guard: hostguard.Guard{DataDir: p.Resources.DataDir, LockDir: p.lockDir("hostguard"), Claims: hostguard.StoreReader{Store: p.Store}}, Directory: p.Directory, Clock: execlease.SystemClock{}, UpdateGuardDir: floor, UpdateJournal: journal, LockDir: p.lockDir("hostexec"),
 		CloseAdmission: func() { p.cancelWork(o.Host) }, CancelWork: func() { p.cancelWork(o.Host) }, Cleanup: func(ctx context.Context) error {
 			err := p.cleanup(ctx, o)
 			slot.CleanupSucceeded = err == nil
```

- [ ] **Step 6: `RelocationEffects`, rewritten**

`internal/host/relocationeffects.go`, replaced whole:

```go
package host

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/carlosframework/platform/internal/hostclaim"
	execctl "github.com/carlosframework/platform/internal/hostexec"
	"github.com/carlosframework/platform/internal/hostrelocate"
)

// RelocationIdentity is this box's verified actor and stop identity, as
// Plan 6b's assembly reports it: main's claimStopLocal, which
// localStopIdentity fills (actor, boot, controller, and this process's PID
// and start time). Release records the process with the flushed positions
// and decides whether a recorded flush is this process's own with main's
// claimLaunchOwner.local rule.
type RelocationIdentity = claimStopLocal

// writeFileSynced writes path whole: a synced temporary file renamed into
// place, then the directory synced, so a committed entry survives a crash.
func writeFileSynced(path string, body []byte, mode os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, body, mode); err != nil {
		return err
	}
	f, err := os.Open(tmp)
	if err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	_ = f.Close()
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// ReleasePosition is one recorded release: the exact stop request, the
// process that flushed it (PID and start time, beside the request's boot
// and controller), and the positions its flush reached.
type ReleasePosition struct {
	Request      StopRequest `json:"request"`
	PID          int         `json:"pid"`
	ProcessStart string      `json:"process_start"`
	TXID         uint64      `json:"txid"`
	Seq          int64       `json:"seq"`
}

// owner is the recorded flush's launch tuple in main's form, so the
// decision whether it is this process's own is claimLaunchOwner.local's.
func (p ReleasePosition) owner() claimLaunchOwner {
	return claimLaunchOwner{BootID: p.Request.BootID, ControllerID: p.Request.ControllerID, DirectoryRevision: p.Request.ExpectedDirectoryRevision,
		PID: p.PID, ProcessStart: p.ProcessStart}
}

// ReleasePositions keeps the flushed positions of one release durably,
// bound to the exact stop request (host, incarnation, stamp, session,
// operation, phase, box, enrollment, boot, controller) and the flushing
// process, from before root completes its receipt. A replayed receipt (root's durable fence after a
// lost response or a crash before JournalRelease) is paired with them;
// without a record for that exact request the release is refused rather
// than guessed.
// Recorded matches the stop's installation and session (host, incarnation,
// stamp, session, operation, phase, obligation, box, enrollment), not its
// controller identity: a restarted agent asks with a new boot and
// controller id (or the same ids in a new process), and gets back the
// request the flush was made under, so it can ask root for that stop's
// durable receipt.
type ReleasePositions interface {
	Record(ctx context.Context, p ReleasePosition) error
	Recorded(ctx context.Context, r StopRequest) (recorded ReleasePosition, ok bool, err error)
}

// RelocationEffects is hostrelocate.Effects over providers the claim
// assembly supplies (rev 2). It owns only the order of §5.8's release
// sequence and the shape of each record; every provider acts under the
// host guard. The execution controller is main's: one participation owner
// per box (ruling 42), opened by productionClaimLocal for every non-serving
// operation that lists this box, whichever of the claim's participation
// loop, WorkSource.Prepare or this pass asks first.
type RelocationEffects struct {
	// Participation is main's participation owner for the observed
	// operation (productionClaimLocal.Acknowledged): it opens or reuses
	// the box's one hostexec controller for {host, op} and returns its
	// ready state. A lost lease stays main's denial (CC9).
	Participation func(context.Context, hostclaim.Observed) (execctl.State, error)
	Identity      func(context.Context) (RelocationIdentity, error)
	// Producers is the admitted session's drain (ClaimWakeAssembly.Producers).
	Producers func(context.Context, hostclaim.Observed) (StopDrainer, error)
	// Collect asks root for full stop evidence (CollectClaimStop over the
	// instance-control socket); a RecoveryReleaseDrain is submitted as a
	// recovery request.
	Collect func(context.Context, StopRequest, StopDrainer) (StopResult, error)
	// WritersStopped is release step 1, action and observation: main's
	// ClaimAssembly.WritersStopped for the claim's host.
	WritersStopped func(context.Context, hostclaim.Observed) (ClaimWritersDrained, WritersStoppedEvidence, error)
	// Releases is main's relocation-release obligation (claim Plan 11).
	Releases RelocationReleaseDischarge
	// FlushDB and FlushFiles are release steps 2 and 3.
	FlushDB    func(context.Context, hostclaim.Observed) (uint64, error)
	FlushFiles func(context.Context, hostclaim.Observed) (int64, error)
	// Positions is the durable record of the flushed positions.
	Positions ReleasePositions
	// BuildP, Install, VerifyLocal, Receipt, Admit: Tasks 8b to 8d.
	BuildP      func(context.Context, hostclaim.Observed) error
	Install     func(context.Context, hostclaim.Observed) (hostclaim.LocalInstall, error)
	VerifyLocal func(context.Context, hostclaim.Observed, hostclaim.LocalInstall) (bool, error)
	Receipt     func(context.Context, hostclaim.Observed) (hostclaim.LocalInstall, bool, error)
	Admit       func(context.Context, hostclaim.Observed, bool) (uint64, bool, error)
	// PreflightKind is root's isolated-launch capability for kind
	// relocating (ClaimRoleAssembly.Preflight then PreflightKind; ruling 48).
	PreflightKind func(context.Context, hostclaim.Observed) error
	// StopProbe is ruling 49's stop of the passed probe session (Task 9).
	StopProbe func(context.Context, hostclaim.Observed) (hostclaim.ProbeStop, error)
	// ReleaseHold releases this box's row hold for a completed operation it
	// serves, and lifts the activator fence StopProbe installed (Task 9).
	ReleaseHold func(ctx context.Context, host, op string) error
}

var _ hostrelocate.Effects = (*RelocationEffects)(nil)

// Acknowledge returns the lease of main's participation controller for the
// operation (ruling 42). The claim keeps the first acknowledgement; a
// restarted agent's later controller is main's to open.
func (e *RelocationEffects) Acknowledge(ctx context.Context, obs hostclaim.Observed) (hostclaim.ExecutionAcknowledgement, error) {
	if e.Participation == nil || obs.Claim == nil || obs.Claim.Holder == nil {
		return hostclaim.ExecutionAcknowledgement{}, ErrClaimStopUnavailable
	}
	st, err := e.Participation(ctx, obs)
	if err != nil {
		return hostclaim.ExecutionAcknowledgement{}, err
	}
	if st.Op != obs.Claim.Op.ID || st.Incarnation != obs.Claim.Holder.Incarnation || st.Host != obs.Host {
		return hostclaim.ExecutionAcknowledgement{}, execctl.ErrLost
	}
	return hostclaim.ExecutionAcknowledgement{Op: obs.Claim.Op.ID, Enrollment: st.Enrollment, BootID: st.BootID, ControllerID: st.ControllerID, LeaseETag: st.LeaseETag, Expires: st.Expires}, nil
}

// Ready checks main's participation controller is active now. A lost one
// is main's retained denial, never reopened here.
func (e *RelocationEffects) Ready(ctx context.Context, obs hostclaim.Observed) error {
	_, err := e.Acknowledge(ctx, obs)
	return err
}

// Release runs §5.8's release in claim Plan 11 item 4's order (ruling 28):
// writers stopped and observed, the database and files flushed and the
// positions recorded at the claim as observed; then the obligation queued;
// then root's full stop with the producers' own drain; then Complete.
func (e *RelocationEffects) Release(ctx context.Context, obs hostclaim.Observed) (hostclaim.Release, error) {
	if e.Identity == nil || e.Producers == nil || e.Collect == nil || e.WritersStopped == nil || e.Releases == nil || e.FlushDB == nil || e.FlushFiles == nil || e.Positions == nil || obs.Claim == nil || obs.Claim.Holder == nil {
		return hostclaim.Release{}, ErrClaimStopUnavailable
	}
	id, err := e.Identity(ctx)
	if err != nil {
		return hostclaim.Release{}, err
	}
	if id.PID <= 0 || id.ProcessStart == "" {
		return hostclaim.Release{}, ErrClaimStopUnavailable
	}
	if key, digest := obs.Claim.Op.Journal["release_stop_receipt"], obs.Claim.Op.Journal["release_stop_sha256"]; key != "" || digest != "" {
		return e.replayDischarged(ctx, obs, id, key, digest)
	}
	h := obs.Claim.Holder
	req := releaseStopRequest(obs, id)
	recorded, flushed, err := e.Positions.Recorded(ctx, req)
	if err != nil {
		return hostclaim.Release{}, err
	}
	if !flushed {
		drained, seen, err := e.WritersStopped(ctx, obs)
		if err != nil {
			return hostclaim.Release{}, err
		}
		if err := drained.For(obs); err != nil {
			return hostclaim.Release{}, err
		}
		if seen.Host != obs.Host || seen.Incarnation != h.Incarnation || seen.InstallationStamp != h.Stamp || seen.WriterSession != h.Session ||
			seen.Box != id.Actor.Box || seen.Enrollment != id.Actor.Enrollment || seen.CheckedAt.IsZero() {
			return hostclaim.Release{}, fmt.Errorf("%w: writers-stopped evidence names another session", ErrClaimStopIdentity)
		}
		txid, err := e.FlushDB(ctx, obs)
		if err != nil {
			return hostclaim.Release{}, err
		}
		seq, err := e.FlushFiles(ctx, obs)
		if err != nil {
			return hostclaim.Release{}, err
		}
		recorded = ReleasePosition{Request: req, PID: id.PID, ProcessStart: id.ProcessStart, TXID: txid, Seq: seq}
		if err := e.Positions.Record(ctx, recorded); err != nil {
			return hostclaim.Release{}, err
		}
	}
	// Root fences a relocation-release stop only while the claim owes it
	// (hostguard.StopAuthorityMatches): queued now, at the flushed claim.
	if obs, err = e.Releases.Queue(ctx, obs); err != nil {
		return hostclaim.Release{}, err
	}
	req = releaseStopRequest(obs, id)
	req.ExpectedDirectoryRevision = recorded.Request.ExpectedDirectoryRevision
	var d StopDrainer = RecoveryReleaseDrain{}
	if recorded.owner().local(id) {
		inner, err := e.Producers(ctx, obs)
		if err != nil {
			return hostclaim.Release{}, err
		}
		d = &releaseDrain{inner: inner}
	} else {
		req.BootID, req.ControllerID = recorded.Request.BootID, recorded.Request.ControllerID
	}
	result, err := e.Collect(ctx, req, d)
	if err != nil {
		return hostclaim.Release{}, err
	}
	if _, err := e.Releases.Complete(ctx, obs, result.Key, result.Digest); err != nil {
		return hostclaim.Release{}, err
	}
	return hostclaim.Release{ReleasedBy: id.Actor.Box, Enrollment: id.Actor.Enrollment, Generation: h.Generation, Session: h.Session,
		FinalTXID: recorded.TXID, ManifestSeq: recorded.Seq, Receipt: result.Key, ReceiptSHA256: result.Digest}, nil
}

// releaseStopRequest is the release's stop request for obs's session, as
// this box's identity id asks it.
func releaseStopRequest(obs hostclaim.Observed, id RelocationIdentity) StopRequest {
	c, h := obs.Claim, obs.Claim.Holder
	return StopRequest{Region: id.Actor.Region, Host: c.Host, Incarnation: h.Incarnation, InstallationStamp: h.Stamp, WriterSession: h.Session,
		OperationID: c.Op.ID, Phase: c.Op.Phase, ObligationID: RelocationReleaseObligation, Box: id.Actor.Box, Enrollment: id.Actor.Enrollment,
		BootID: id.BootID, ControllerID: id.ControllerID, ExpectedClaimETag: obs.ETag, ExpectedDirectoryRevision: fmt.Sprint(id.Actor.Revision)}
}

// replayDischarged returns the release whose receipt already discharged
// the obligation: the claim journals key and digest and owes the operation
// nothing, the receipt verifies again (main's Complete in its replay form),
// and this box recorded the positions its flush reached for this stop.
// Without a recorded flush it refuses rather than guess, as a replayed
// receipt always does.
func (e *RelocationEffects) replayDischarged(ctx context.Context, obs hostclaim.Observed, id RelocationIdentity, key, digest string) (hostclaim.Release, error) {
	c, h := obs.Claim, obs.Claim.Holder
	if err := releaseDischarged(c, key, digest); err != nil {
		return hostclaim.Release{}, err
	}
	if err := e.Releases.Verify(ctx, obs, key, digest); err != nil {
		return hostclaim.Release{}, err
	}
	recorded, flushed, err := e.Positions.Recorded(ctx, releaseStopRequest(obs, id))
	if err != nil {
		return hostclaim.Release{}, err
	}
	if !flushed {
		return hostclaim.Release{}, fmt.Errorf("%w: a discharged receipt has no recorded flushed positions for this stop", ErrClaimStopReceipt)
	}
	return hostclaim.Release{ReleasedBy: id.Actor.Box, Enrollment: id.Actor.Enrollment, Generation: h.Generation, Session: h.Session,
		FinalTXID: recorded.TXID, ManifestSeq: recorded.Seq, Receipt: key, ReceiptSHA256: digest}, nil
}

// RecoveryReleaseDrain refuses: a restarted agent's producers are not the
// stop's, and root must replay the durable receipt or nothing. It is
// main's recoveryStopDrain, under the name the Collect provider matches.
type RecoveryReleaseDrain = recoveryStopDrain

// releaseDrain is the producers' own drain: steps 1 to 3 ran before the
// obligation was queued (ruling 28), so root's collection closes the
// producers and acknowledges, nothing more.
type releaseDrain struct{ inner StopDrainer }

func (d *releaseDrain) DrainClaim(ctx context.Context, r StopRequest, fence string) (DrainAcknowledgement, error) {
	if d.inner == nil {
		return DrainAcknowledgement{}, ErrClaimStopUnavailable
	}
	return d.inner.DrainClaim(ctx, r, fence)
}

// Retained is empty: main's participation owner keeps and finishes every
// controller (ruling 42), so the participant's Sweep has nothing to do.
func (e *RelocationEffects) Retained() ([]hostrelocate.Participation, error) { return nil, nil }

// Finish releases the completed operation's row hold on the serving box
// and lifts the probe's activator fence (ruling 49 step 5). The controller
// is main's to close.
func (e *RelocationEffects) Finish(ctx context.Context, host, op string) error {
	if e.ReleaseHold == nil {
		return ErrClaimStopUnavailable
	}
	return e.ReleaseHold(ctx, host, op)
}

func (e *RelocationEffects) Build(ctx context.Context, obs hostclaim.Observed) error {
	if e.BuildP == nil {
		return ErrClaimStopUnavailable
	}
	return e.BuildP(ctx, obs)
}

func (e *RelocationEffects) InstallLocal(ctx context.Context, obs hostclaim.Observed) (hostclaim.LocalInstall, error) {
	if e.Install == nil {
		return hostclaim.LocalInstall{}, ErrClaimStopUnavailable
	}
	return e.Install(ctx, obs)
}

// EnsureLocal is hostrelocate.Effects' check before P's first admission
// (ruling 52): the journaled receipt's install is verified and, when it is
// damaged while its install stamp is still the active one, made whole by
// the same Install provider under that stamp. A retired stamp is never
// reactivated: Install refuses it, and the probe deadline replaces the
// target. An opened P is never reinstalled.
func (e *RelocationEffects) EnsureLocal(ctx context.Context, obs hostclaim.Observed) error {
	if e.VerifyLocal == nil || e.Install == nil || obs.Claim == nil {
		return ErrClaimStopUnavailable
	}
	c := obs.Claim
	if hostclaim.PreparedOpened(c) {
		return nil
	}
	var l hostclaim.LocalInstall
	if err := json.Unmarshal([]byte(c.Op.Journal["local_install"]), &l); err != nil || l.InstallStamp == 0 {
		return fmt.Errorf("%w: no local install receipt to verify", ErrClaimStopReceipt)
	}
	if ok, err := e.VerifyLocal(ctx, obs, l); err != nil || ok {
		return err
	}
	got, err := e.Install(ctx, obs)
	if err != nil {
		return err
	}
	if got.Box != l.Box || got.Enrollment != l.Enrollment || got.InstallStamp != l.InstallStamp {
		return fmt.Errorf("%w: the restored install is not the receipt's", ErrClaimStopReceipt)
	}
	ok, err := e.VerifyLocal(ctx, obs, l)
	if err == nil && !ok {
		err = fmt.Errorf("%w: the restored install did not verify", ErrClaimStopReceipt)
	}
	return err
}

// VerifyReceipt is hostrelocate.Effects' check before every admission
// after P is opened: the box's durable receipt must be the one the claim
// journaled, exactly. It reads the receipt alone: the files, env and
// timers are the admitted writers' now, and nothing is restored.
func (e *RelocationEffects) VerifyReceipt(ctx context.Context, obs hostclaim.Observed) (bool, error) {
	if e.Receipt == nil || obs.Claim == nil {
		return false, ErrClaimStopUnavailable
	}
	var want hostclaim.LocalInstall
	if err := json.Unmarshal([]byte(obs.Claim.Op.Journal["local_install"]), &want); err != nil || want.InstallStamp == 0 {
		return false, nil // no journaled receipt to match: nothing vouches for the local state
	}
	got, ok, err := e.Receipt(ctx, obs)
	if err != nil {
		return false, err
	}
	return ok && got == want, nil
}

func (e *RelocationEffects) Probe(ctx context.Context, obs hostclaim.Observed, certified bool) (uint64, bool, error) {
	if e.Admit == nil {
		return 0, false, ErrClaimStopUnavailable
	}
	return e.Admit(ctx, obs, certified)
}

// Preflight refuses before an attempt is counted while root cannot launch
// a relocating probe (ruling 48).
func (e *RelocationEffects) Preflight(ctx context.Context, obs hostclaim.Observed) error {
	if e.PreflightKind == nil || obs.Claim == nil || obs.Claim.Op.Kind != hostclaim.KindRelocating {
		return ErrClaimStopUnavailable
	}
	return e.PreflightKind(ctx, obs)
}

// EndProbe is ruling 49's stop of the passed probe session.
func (e *RelocationEffects) EndProbe(ctx context.Context, obs hostclaim.Observed) (hostclaim.ProbeStop, error) {
	if e.StopProbe == nil {
		return hostclaim.ProbeStop{}, ErrClaimStopUnavailable
	}
	return e.StopProbe(ctx, obs)
}
```

- [ ] **Step 7: The assembly's providers**

`internal/host/relocationassembly.go` (new):

```go
package host

import (
	"context"
	"crypto/ecdh"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/controlsock"
	"github.com/carlosframework/platform/internal/genselect"
	"github.com/carlosframework/platform/internal/hostactors"
	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
	execctl "github.com/carlosframework/platform/internal/hostexec"
	"github.com/carlosframework/platform/internal/hostrelocate"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// RelocationActivator is the part of activator.Service relocation uses:
// the probe attempt (Task 8d) and the local fence that ends a passed
// probe's session before the serving CAS (ruling 49). The fence is an
// owned one (ruling 75): taken and met again only under the owner the
// probe stop persisted, and lifted only under it.
type RelocationActivator interface {
	ProbeWake(context.Context, activator.ProbeConfig) (activator.ProbeResult, error)
	FenceAndStopAs(context.Context, string, uint64, string) (*activator.StopEvidence, error)
	LiftFenceAs(string, uint64, string) bool
}

var _ RelocationActivator = (*activator.Service)(nil)

// RelocationAssemblyConfig is what the relocation providers need beyond
// the bound claim assembly. Task 10 fills it once per agent.
type RelocationAssemblyConfig struct {
	Directory hostactors.Directory
	// Data is the region's data bucket as a release.Store (files
	// manifests), built with release.NewS3Store (ruling 50); Versions is
	// the same bucket's versioned client (LTX, install manifests).
	Data     release.Store
	Versions lease.VersionedStore
	Bucket   string
	// Region is the logical placement region (genselect requests, pins,
	// the worker). LeaseRegion is the AWS region lease.Acquire signs for:
	// the roster's Cloud.Region, as main's Wake.LeaseRegion (ruling 51).
	Region, LeaseRegion string
	Registry            *registry.Registry
	DataDir             string // hostguard.Guard.DataDir, the managed data root
	WorkDir             string // the build's scratch: <DataDir>/relocate/build
	ReleaseDir          string // <DataDir>/relocate/release
	SecretsKey          *ecdh.PrivateKey
	Activator           RelocationActivator
	// Source is the bound assembly's WorkSource (ClaimProviders.Selector):
	// the install authority's guard, identity, Local and Prepare (ruling 46).
	Source hostbox.WorkSource
	// LaterProbeAttempts is set only once claim ask C11 is answered on
	// main: root then authorizes a relocating launch at the admitted
	// writer's stamp, not only at install_stamp (ruling 58).
	LaterProbeAttempts bool
	Now                func() time.Time
}

// RelocationEffects binds every provider to this bound assembly. ack is
// main's participation owner (productionClaimLocal.Acknowledged).
func (a ClaimAssembly) RelocationEffects(cfg RelocationAssemblyConfig, ack func(context.Context, hostclaim.Observed) (execctl.State, error)) *RelocationEffects {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	receipts := RelocationReleaseReceipts{Store: a.Claims, Directory: cfg.Directory}
	paths := relocationHostPaths(cfg.DataDir, cfg.Registry)
	return &RelocationEffects{
		Participation: ack,
		Identity:      func(ctx context.Context) (RelocationIdentity, error) { return a.localStopIdentity(ctx) },
		Producers: func(ctx context.Context, o hostclaim.Observed) (StopDrainer, error) {
			if a.Wake == nil || a.Wake.Producers == nil {
				return nil, ErrClaimStopUnavailable
			}
			p, err := a.Wake.Producers(ctx, o)
			if err != nil {
				return nil, err
			}
			return p, nil
		},
		Collect: func(ctx context.Context, r StopRequest, d StopDrainer) (StopResult, error) {
			if _, ok := d.(RecoveryReleaseDrain); ok {
				r.Recover = true // 6b's authenticated recovery path: root replays the durable receipt
			}
			if a.collectStop != nil {
				return a.collectStop(ctx, r, d)
			}
			return CollectClaimStop(ctx, controlsock.Path, r, d)
		},
		WritersStopped: func(ctx context.Context, o hostclaim.Observed) (ClaimWritersDrained, WritersStoppedEvidence, error) {
			return a.WritersStopped(ctx, o.Host)
		},
		Releases: ReleaseObligation{Receipts: receipts},
		FlushDB:  a.relocationFlushDB(cfg),
		FlushFiles: ReleaseFlushFiles{Data: cfg.Data, Registry: cfg.Registry,
			FilesDir: func(host string) string { return paths(host).FilesDir }, EnvPath: func(host string) string { return paths(host).EnvPath }}.Flush,
		Positions:     ReleasePositionsFile{Dir: cfg.ReleaseDir},
		PreflightKind: a.relocationPreflight(cfg),
	}
}

// relocationPreflight is ruling 48's gate before an attempt is counted:
// root speaks the isolated launch protocol, and its capability for kind
// relocating answers only with the attempt reader installed (Task 8d).
func (a ClaimAssembly) relocationPreflight(cfg RelocationAssemblyConfig) func(context.Context, hostclaim.Observed) error {
	return func(ctx context.Context, o hostclaim.Observed) error {
		if a.Wake == nil || a.Wake.Roles == nil || o.Claim == nil {
			return activator.ErrClaimIsolationUnavailable
		}
		// Ruling 58: main's root pins every relocating launch to
		// install_stamp (claimLaunchAuthority), and a cold attempt after
		// P's opening runs at a new stamp. Until claim ask C11 relaxes the
		// pin to P's opening, such an attempt is not made.
		if hostclaim.PreparedOpened(o.Claim) && !cfg.LaterProbeAttempts {
			return hostrelocate.ErrLaterAttemptUnlaunchable
		}
		if err := a.Wake.Roles.Preflight(ctx, ClaimLaunchInputs{}); err != nil {
			return err
		}
		return a.Wake.Roles.PreflightKind(ctx, hostclaim.KindRelocating)
	}
}

// relocationPaths are one host's files directory and env file, derived
// from its route by the layout the activator would classify it with
// (design §3.1: a nested row's files live in its instance directory with
// the same names). Every relocation target route is nested (ruling 45).
type relocationPaths struct{ FilesDir, EnvPath string }

func relocationPathsFor(dataDir string, rt registry.Route) relocationPaths {
	dir := dataDir
	if layout, _ := activator.Classify(rt, activator.LayoutInputs{DataDir: dataDir}); layout == activator.LayoutNested {
		dir = provision.InstanceDir(dataDir, rt.Host)
	}
	return relocationPaths{FilesDir: filepath.Join(dir, rt.Host), EnvPath: filepath.Join(dir, rt.Host+".env")}
}

// relocationHostPaths reads the host's own row: the source's flush
// publishes the paths its writer used. No row is no paths, which the
// flush refuses rather than guess.
func relocationHostPaths(dataDir string, reg *registry.Registry) func(string) relocationPaths {
	return func(host string) relocationPaths {
		if reg == nil {
			return relocationPaths{}
		}
		rt, err := reg.Get(host)
		if err != nil || rt == nil {
			return relocationPaths{}
		}
		return relocationPathsFor(dataDir, *rt)
	}
}

// relocationFlushDB is release step 2 (ruling 8): SyncAndWait with every
// writer stopped, then N is the newest level-0 MaxTXID, which must equal
// the plan's MaxTXID. A listing with no LTX file is the stopped writer
// vouching that it never committed: N is 0.
func (a ClaimAssembly) relocationFlushDB(cfg RelocationAssemblyConfig) func(context.Context, hostclaim.Observed) (uint64, error) {
	return func(ctx context.Context, o hostclaim.Observed) (uint64, error) {
		if a.Wake == nil || o.Claim == nil || o.Claim.Holder == nil {
			return 0, ErrClaimStopUnavailable
		}
		att := a.Wake.get(o.Host)
		if att == nil || att.rep == nil || cfg.Versions == nil || cfg.Bucket == "" {
			return 0, ErrClaimStopUnavailable
		}
		if err := att.rep.SyncAndWait(ctx); err != nil {
			return 0, err
		}
		plan, err := genselect.Select(ctx, cfg.Versions, genselect.Request{Bucket: cfg.Bucket, Region: cfg.Region, Host: o.Host, Holder: *o.Claim.Holder})
		if errors.Is(err, genselect.ErrEmpty) {
			return 0, nil
		}
		if err != nil {
			return 0, err
		}
		if plan.MaxLevel0TXID != plan.MaxTXID {
			return 0, fmt.Errorf("%w: level 0 at %d, the database at %d", ErrClaimStopUnavailable, plan.MaxLevel0TXID, plan.MaxTXID)
		}
		return plan.MaxTXID, nil
	}
}
```

- [ ] **Step 8: Positions keyed by op, and the release's adoption item (O5)**

`internal/host/relocationflush.go`:

```diff
--- a/internal/host/relocationflush.go
+++ b/internal/host/relocationflush.go
@@ -7,10 +7,12 @@ import (
 	"fmt"
 	"os"
 	"path/filepath"
+	"strings"
 
 	"github.com/carlosframework/platform/internal/controlname"
 	"github.com/carlosframework/platform/internal/hostclaim"
 	"github.com/carlosframework/platform/internal/hostfiles"
+	"github.com/carlosframework/platform/internal/instancekey"
 	"github.com/carlosframework/platform/internal/registry"
 	"github.com/carlosframework/platform/internal/release"
 )
@@ -73,6 +75,22 @@ func (f ReleaseFlushFiles) Flush(ctx context.Context, obs hostclaim.Observed) (i
 	default:
 		return 0, err
 	}
+	// O5 (instance-key plan rev 3): the adoption record beside the env
+	// file is staged in the same commit when it parses and binds exactly
+	// the releasing writer; otherwise its deletion is staged, so a stale
+	// record, or none, is never published as this writer's.
+	writer := instancekey.Binding{Host: obs.Host, Incarnation: h.Incarnation, Session: h.Session, Generation: h.Generation}
+	rec, err := os.ReadFile(filepath.Join(filepath.Dir(f.EnvPath(obs.Host)), obs.Host+instancekey.AdoptionSuffix))
+	if err != nil && !errors.Is(err, os.ErrNotExist) {
+		return 0, err
+	}
+	if a, perr := instancekey.ParseAdoption(rec); err == nil && perr == nil && a.Binds(writer) {
+		if err := p.StagePlatform(ctx, instancekey.AdoptionItem, rec); err != nil {
+			return 0, err
+		}
+	} else if err := p.StagePlatformDelete(instancekey.AdoptionItem); err != nil {
+		return 0, err
+	}
 	st, err := hostfiles.SyncDir(ctx, p, f.FilesDir(obs.Host), f.Skip)
 	if err != nil {
 		return 0, err
@@ -93,24 +111,26 @@ type releasePosition struct {
 	ReleasePosition
 }
 
-// ReleasePositionsFile is ReleasePositions on disk: one file per host under
-// Dir, written whole and renamed into place, read back against the exact
-// stop request. The claim's ETag and the directory revision are not part
+// ReleasePositionsFile is ReleasePositions on disk: one file per operation
+// under Dir, named by the op id so no file under a managed root names a
+// host (region HA ruling 44), written whole and renamed into place, read
+// back against the exact stop request (whose host it names). The claim's ETag and the directory revision are not part
 // of the match: a target replacement moves both while the source's stop
 // stays the same stop.
 type ReleasePositionsFile struct {
 	Dir string
 }
 
-func (f ReleasePositionsFile) path(host string) (string, error) {
-	if f.Dir == "" || !controlname.ValidHostShape(host) {
+func (f ReleasePositionsFile) path(r StopRequest) (string, error) {
+	op := r.OperationID
+	if f.Dir == "" || !controlname.ValidHostShape(r.Host) || !validOpID(op) {
 		return "", ErrClaimStopUnavailable
 	}
-	return filepath.Join(f.Dir, host+".json"), nil
+	return filepath.Join(f.Dir, op+".json"), nil
 }
 
 func (f ReleasePositionsFile) Record(_ context.Context, p ReleasePosition) error {
-	path, err := f.path(p.Request.Host)
+	path, err := f.path(p.Request)
 	if err != nil {
 		return err
 	}
@@ -158,7 +178,7 @@ func sameStop(a, b StopRequest) bool {
 }
 
 func (f ReleasePositionsFile) Recorded(_ context.Context, r StopRequest) (ReleasePosition, bool, error) {
-	path, err := f.path(r.Host)
+	path, err := f.path(r)
 	if err != nil {
 		return ReleasePosition{}, false, err
 	}
@@ -180,3 +200,11 @@ func (f ReleasePositionsFile) Recorded(_ context.Context, r StopRequest) (Releas
 	}
 	return p.ReleasePosition, true, nil
 }
+
+// validOpID is the one check that an op id can name a file or directory
+// under the data root (region HA ruling 44): non-empty, not "." or "..",
+// no separator or NUL. Release positions and every relocation journal use
+// it.
+func validOpID(op string) bool {
+	return op != "" && op != "." && op != ".." && !strings.ContainsAny(op, "/\\\x00")
+}
```

- [ ] **Step 9: Census-opaque journals (N9) and their sweep (ruling 61)**

`internal/host/claimcensus.go`:

```diff
--- a/internal/host/claimcensus.go
+++ b/internal/host/claimcensus.go
@@ -45,7 +45,11 @@ func claimDataCensus(dataDir string) []string {
 	// census reads neither. The registry is bootstrap's file, shared by
 	// every host, plus SQLite's sidecars once something has opened it.
 	reg := claimCensusRel(dataDir, filepath.Join(dataDir, "registry.db"))
-	return []string{".hostclaims", ".hostexec", "hostguard", hostbox.CensusFile(reg), hostbox.CensusFile(reg + "-wal"), hostbox.CensusFile(reg + "-shm")}
+	// Region HA's relocation journals (N9) verify their own contents, like
+	// the claim's: install and attempt journals, release positions and the
+	// build's scratch, every one keyed by op id under relocate/ and swept
+	// once its operation is over. No installation artifact lives there.
+	return []string{".hostclaims", ".hostexec", "hostguard", "relocate", hostbox.CensusFile(reg), hostbox.CensusFile(reg + "-wal"), hostbox.CensusFile(reg + "-shm")}
 }
 
 func claimOptCensus(optDir string) []string {
```

`internal/host/relocationsweep.go` (new):

```go
package host

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/release"
)

// sweepRelocationJournals is the lifecycle half of N9 (ruling 61): every
// region HA journal under <DataDir>/relocate names its host inside and its
// op in its path, and is removed once the host's claim no longer runs that
// op (completed and marked discharged, replaced by a successor, or the
// claim gone). Positions,
// attempts and install journals are needed only while their op runs;
// the build scratch only while its op is installing. A journal that
// cannot be read is left in place and reported: it is census-opaque, so
// it blocks nothing, and absence is never evidence.
func sweepRelocationJournals(ctx context.Context, dataDir string, claims release.Store) error {
	root := filepath.Join(dataDir, "relocate")
	var errs []error
	gone := func(host, op string) (bool, error) {
		obs, err := hostclaim.Read(ctx, claims, host)
		if err != nil {
			return false, err
		}
		if obs.Absent || obs.Claim == nil {
			return true, nil
		}
		// Ruling 76: a completed relocation's journals, the probe stop's
		// fence owner among them, stay until the box it completed on has
		// discharged, released its hold, lifted its fence and marked it.
		if done, ok := hostclaim.ReadCompletedRelocation(obs.Claim); ok && done.Op == op && !done.Discharged {
			return false, nil
		}
		return obs.Claim.Op.ID != op, nil
	}
	hostOf := func(path string) (string, error) {
		raw, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		var probe struct {
			Host    string `json:"host"`
			Request struct{ Host string }
		}
		if err := json.Unmarshal(raw, &probe); err != nil {
			return "", err
		}
		if probe.Host != "" {
			return probe.Host, nil
		}
		return probe.Request.Host, nil
	}
	// ops/<op>/{install,attempts}.json
	ops, err := os.ReadDir(filepath.Join(root, "ops"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, e := range ops {
		dir := filepath.Join(root, "ops", e.Name())
		host, readErr := "", error(nil)
		for _, name := range []string{"install.json", "attempts.json", "probe-fence.json"} {
			h, err := hostOf(filepath.Join(dir, name))
			if err == nil && h != "" {
				host = h
				break
			}
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				readErr = errors.Join(readErr, err)
			}
		}
		if host == "" {
			errs = append(errs, readErr)
			continue
		}
		if done, err := gone(host, e.Name()); err != nil {
			errs = append(errs, err)
		} else if done {
			errs = append(errs, os.RemoveAll(dir))
		}
	}
	// release/<op>.json
	positions, err := os.ReadDir(filepath.Join(root, "release"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, e := range positions {
		op, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok {
			continue
		}
		path := filepath.Join(root, "release", e.Name())
		host, err := hostOf(path)
		if err != nil || host == "" {
			errs = append(errs, err)
			continue
		}
		if done, err := gone(host, op); err != nil {
			errs = append(errs, err)
		} else if done {
			errs = append(errs, os.Remove(path))
		}
	}
	// build/<op>/<host>.db: the scratch of a build whose op is over.
	builds, err := os.ReadDir(filepath.Join(root, "build"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.Join(append(errs, err)...)
	}
	for _, e := range builds {
		dir := filepath.Join(root, "build", e.Name())
		files, err := os.ReadDir(dir)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, f := range files {
			host, ok := strings.CutSuffix(f.Name(), ".db")
			if !ok {
				continue
			}
			if done, err := gone(host, e.Name()); err != nil {
				errs = append(errs, err)
			} else if done {
				errs = append(errs, os.RemoveAll(dir))
			}
			break
		}
	}
	return errors.Join(errs...)
}
```

- [ ] **Step 10: Run the tests**

Run:

```bash
nice -n 19 go test ./internal/hostclaim/ ./internal/hostrelocate/ ./internal/hostops/ -count=1
nice -n 19 go test ./internal/activator/ -count=1 -run 'TestFenceAndStopAs|TestAPlainFence|TestLiftFenceAs|TestFenceAndStopIfUnfenced|TestFenced|TestFenceGeneration|TestMaintenance'
TMPDIR=$(mktemp -d /tmp/k.XXXX) nice -n 19 go test ./internal/host/ -count=1 -run '^(TestRelease|TestRelocationRelease|TestEnsureLocal|TestVerifyReceipt|TestCensusInitializesWithOld|TestRelocationJournals|TestRelocationAcknowledges|TestPlan9|TestPlan11|TestClaimCensus)'
```

Expected: PASS. Run outside the sandbox (the `TestPlan9`/`TestPlan11` regressions listen on unix sockets), with `TMPDIR=$(mktemp -d /tmp/k.XXXX)`, removed afterwards.

- [ ] **Step 11: Commit**

```bash
git rm internal/host/relocationcontrollers_linux_test.go internal/host/relocationlifecycle_linux_test.go
git add internal/activator/fenceowner_test.go internal/activator/activator.go internal/activator/maintenance.go internal/host/claimparticipation_relocation.go internal/host/relocationassembly.go internal/host/relocationcensus_test.go internal/host/relocationflush_adoption_test.go internal/host/relocationparticipation_linux_test.go internal/host/relocationsweep.go internal/host/relocationsweep_test.go internal/hostclaim/relocation_probestop.go internal/hostclaim/relocation_probestop_test.go internal/hostrelocate/participant_gate_test.go internal/hostrelocate/worker_bounds_test.go internal/host/claimcensus.go internal/host/claimparticipation.go internal/host/relocationeffects.go internal/host/relocationeffects_test.go internal/host/relocationflush.go internal/hostclaim/ops.go internal/hostclaim/relocation.go internal/hostclaim/relocation_test.go internal/hostrelocate/participant.go internal/hostrelocate/participant_test.go internal/hostrelocate/worker.go internal/hostrelocate/worker_test.go
git commit -m "host: relocation reads main's participation owner and releases in Plan 11's order; hostclaim: a relocation completes only after its passed probe is stopped with root's receipt, and no operation starts from it before its target discharges it; activator: owned fences

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 8b: O2′, the guard from an empty target, and P's build

The pinner needs positive evidence of a nonempty database's key (O2′, ruling 55, the instance-key plan rev 3 O2′ for stage B exactly). The target activates its guard at `install_stamp` from an empty box (ruling 43), and every durable build write re-checks the build's authority: the claim, the guard's capture and main's `Local` (ruling 59).

`relocationBuildP` has one shape (K7): `func(ctx, o, auth func(context.Context) error) error`. `auth` is `relocationBuildAuthority`, and the capture it checks is the one activation returned. Everything 8b's code calls is in 8b or earlier (K8): `relocationActionInstall`, `relocationInstallStamp`, `relocationInstallAuthority`, `relocationActivationReader`, `relocationActivate` and `relocationBuildAuthority` in `relocationinstall.go` (created here); `relocationBuild`, `relocationBuildP`, `authorityStore`, `relocationBuildDir`, `removeRelocationScratch`, `readInstallManifest` (the one install.json reader, D8) and `PreparedFromInstallManifest` in `relocationbuild.go`. The Selection both activation and the build authority ask main's `Local` with is built once (`relocationInstallLocal`, D5b). P's files manifest is a prepared manifest at sequence 0 with the pinned entries (`CopyPinnedManifest`), so `Verify` checks sequence 0 and the entries, and reports `SourceFilesSeq` as the pin's sequence, which `ToInstalled` requires.

**Files:**
- Create: `internal/host/relocationbuild.go`, `internal/host/relocationbuild_test.go`, `internal/host/relocationinstall.go`, `internal/hostrelocate/pin_envkey_test.go`
- Modify: `internal/host/relocationassembly.go`, `internal/hostrelocate/pin.go`

**Interfaces:**
- Consumes: `StorePinner.filesPin`, `liveEntry`, `InstanceKeyPath`, `referencedOrigins` (pin.go); `instancekey` (IK-1: `Binding`, `Adoption`, `ParseAdoption`, `Binds`, `Digest`, `ParseEnv`, `Effective`, `AdoptionItem`, `SourcePlatform`, `SourceConfig`, `AdoptionRecord`); `hostfiles.ReadPlatform`, `EnvItem`; `hostguard.Guard.Activate`, `Capture`, `ErrStampMismatch`, `ErrRetiredStamp`, `RetireInstallation`; `hostbox.WorkSource.Local`, `Selection`; `hostrelocate.ReadPin`, `CopyPinnedManifest`; `moves.BuildGeneration`, `BuildInputs`, `GenerationPrefix`, `InstallManifestKey`, `SnapshotKey`, `AnchorKey`; `lease.Acquire`, `CheckDB`.
- Produces: `KeyPin`, `PinObject.InstanceKey`, `pinnedWriter`, `adoptedKey`; `relocationActionInstall`, `relocationInstallStamp`, `relocationInstallAuthority`, `relocationInstallLocal`, `relocationActivationReader`, `(ClaimAssembly) relocationActivate`, `relocationBuildAuthority`, `relocationBuild`, `relocationBuildP`; `authorityStore`; `relocationBuildDir`, `removeRelocationScratch`; `readInstallManifest`; `PreparedFromInstallManifest`; `RelocationEffects.BuildP` set.

- [ ] **Step 1: Write the failing tests**

`TestStorePinnerKeyEvidence` is the instance-key plan rev 3's O2′ test, byte for byte. The build tests run real litestream over real SQLite sealed into a versioned bucket served on a loopback S3 endpoint (`leasetest.NewS3Server` under `httptest`, 127.0.0.1 only), so the replica lease is `lease.Acquire`'s own, against an empty guard directory and main's `Local` recorded.

New tests: `TestPreparedFromInstallManifestNeedsBothManifests`, `TestPreparedRefusesAPartialBuild`, `TestRelocationBuildStopsWhenAuthorityChanges`, `TestRelocationBuildStopsWhenOnlyTheExecutionLeaseIsLost`, `TestRelocationBuildReplaysToTheSameBytes`, `TestRelocationBuildActivatesTheGuardFromAnEmptyTarget`, `TestStorePinnerKeyEvidence`.

`internal/host/relocationbuild_test.go` (new):

```go
package host

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/carlosframework/platform/internal/genselect"
	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
	execlease "github.com/carlosframework/platform/internal/hostexec"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/hostguard"
	"github.com/carlosframework/platform/internal/hostrelocate"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/leasetest"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/release"
	"github.com/superfly/ltx"
)

const buildHost = "shop.example"

// buildFixture is a relocation target at installing on an empty box: the
// claim journals a pin of a real litestream replica sealed into a
// versioned bucket (served over a loopback S3 endpoint, so the replica
// lease is lease.Acquire's own), a retained files manifest with one entry,
// an empty guard directory, and main's Local recorded.
type buildFixture struct {
	t        *testing.T
	claims   *release.DirStore
	files    *hookedStore
	bucket   *leasetest.VersionedBucket
	versions *hookedVersions
	a        ClaimAssembly
	cfg      RelocationAssemblyConfig
	obs      hostclaim.Observed
	locals   []hostbox.Selection
	localErr error
	verifier PreparedFromInstallManifest
}

// hookedStore and hookedVersions run after, once a write has landed, so a
// test can move the build's authority between two durable writes.
type hookedStore struct {
	release.Store
	afterPut func(key string)
}

func (s *hookedStore) Put(ctx context.Context, key string, body []byte, etag string) (string, error) {
	out, err := s.Store.Put(ctx, key, body, etag)
	if err == nil && s.afterPut != nil {
		s.afterPut(key)
	}
	return out, err
}

type hookedVersions struct {
	lease.VersionedStore
	afterPut func(key string)
}

func (s *hookedVersions) PutIfAbsent(ctx context.Context, bucket, key string, body []byte) (string, error) {
	out, err := s.VersionedStore.PutIfAbsent(ctx, bucket, key, body)
	if err == nil && s.afterPut != nil {
		s.afterPut(key)
	}
	return out, err
}

// buildOptions shape a buildFixture: a pin with or without a database, the
// data root (a fresh one with a hostguard directory when empty), and the
// pinned manifest's entries and platform items, each stored as an object
// under the source generation's prefix.
type buildOptions struct {
	DB       bool
	Data     string
	Files    map[string]string
	Platform map[string]string
}

func newBuildFixture(t *testing.T, withDB bool) *buildFixture {
	return newBuildFixtureWith(t, buildOptions{DB: withDB, Files: map[string]string{"public/hello.txt": "hello"}})
}

func newBuildFixtureWith(t *testing.T, o buildOptions) *buildFixture {
	t.Helper()
	ctx := t.Context()
	withDB := o.DB
	f := &buildFixture{t: t, claims: release.NewDirStore(t.TempDir()), bucket: leasetest.NewVersionedBucket()}
	f.bucket.AddBucket("data")
	f.files = &hookedStore{Store: release.NewDirStore(t.TempDir())}
	f.versions = &hookedVersions{VersionedStore: f.bucket}
	handler, _ := leasetest.NewS3Server(f.bucket, "data")
	srv := httptest.NewServer(handler) // 127.0.0.1 only
	t.Cleanup(srv.Close)
	t.Setenv("CARLOS_S3_ENDPOINT", srv.URL)
	t.Setenv("AWS_ACCESS_KEY_ID", "test-key")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test-secret")
	t.Setenv("AWS_SESSION_TOKEN", "")
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_REGION", "")

	created := time.Date(2026, 10, 7, 1, 0, 0, 0, time.UTC)
	enrollment := strings.Repeat("a", 32)
	nh := hostclaim.NewHolder{Family: "instance", Key: "apps/acct/app/instances/" + buildHost + ".json", Account: "acct", App: "app", Host: buildHost, Region: "ie", RecordRegion: "ie", CreatedAt: created}
	body := []byte(`{"host":"` + buildHost + `","account":"acct","app":"app","region":"ie","created_at":"2026-10-07T01:00:00Z"}`)
	obs, err := hostclaim.Read(ctx, f.claims, buildHost)
	if err != nil {
		t.Fatal(err)
	}
	for _, tr := range []func(*hostclaim.Claim) error{
		hostclaim.BeginCreateOn(nh, body, "c1", "console", created, hostclaim.ExecutorSelection{Box: "src", Enrollment: enrollment}),
		hostclaim.CompleteCreate("c1", "src"),
		hostclaim.AdmitWriter(hostclaim.Admission{Box: "src", Mode: "cold", NewGeneration: "g1", Region: "ie", KeepStamp: true}),
	} {
		if obs, err = hostclaim.Update(ctx, f.claims, obs, tr); err != nil {
			t.Fatal(err)
		}
	}
	location := obs.Claim.Holder.Location
	const op = "rel-1"

	pin := hostrelocate.PinObject{V: 1, Host: buildHost, Op: op, ClaimGen: obs.Claim.Gen, PinnedAt: created, Release: "v1"}
	if withDB {
		files, n := sealedReplica(t, f.bucket, moves.GenerationPrefix(location, "g1"))
		pin.DB = &genselect.Plan{Generation: "g1", Files: files, MaxTXID: n, MaxLevel0TXID: n}
	} else {
		pin.Empty = "session-0"
	}
	srcPrefix := location + "/files/g1/"
	pinned := hostfiles.Manifest{V: hostfiles.ManifestVersion, Seq: 5, Platform: map[string]hostfiles.Entry{}, Entries: map[string]hostfiles.Entry{}}
	object := func(body string, mode uint32) hostfiles.Entry {
		sum := sha256.Sum256([]byte(body))
		sha := hex.EncodeToString(sum[:])
		key := srcPrefix + "objects/" + fmt.Sprintf("%016d-%s", 5, sha)
		if _, err := f.files.Store.Put(ctx, key, []byte(body), ""); err != nil {
			t.Fatal(err)
		}
		return hostfiles.Entry{Object: key, SHA256: sha, Size: int64(len(body)), Mode: mode, Seq: 5}
	}
	for rel, body := range o.Files {
		pinned.Entries[rel] = object(body, 0o644)
	}
	for name, body := range o.Platform {
		pinned.Platform[name] = object(body, 0o600)
	}
	pinnedRaw, err := json.Marshal(pinned)
	if err != nil {
		t.Fatal(err)
	}
	pinnedSum := sha256.Sum256(pinnedRaw)
	retained := hostrelocate.RetainedManifestKey(buildHost, op, hex.EncodeToString(pinnedSum[:]))
	if _, err := f.claims.Put(ctx, retained, pinnedRaw, ""); err != nil {
		t.Fatal(err)
	}
	pin.Files = hostrelocate.FilesPin{Prefix: srcPrefix, Seq: 5, SHA256: hex.EncodeToString(pinnedSum[:]), Origins: []string{srcPrefix}, Retained: retained}
	pinRaw, err := json.Marshal(pin)
	if err != nil {
		t.Fatal(err)
	}
	pinKey := hostrelocate.PinKey(buildHost, op, obs.Claim.Gen)
	if _, err := f.claims.Put(ctx, pinKey, pinRaw, ""); err != nil {
		t.Fatal(err)
	}
	pinSum := sha256.Sum256(pinRaw)
	ref := hostclaim.RecoveryPin{Key: pinKey, SHA256: hex.EncodeToString(pinSum[:]), Generation: "g1", FilesManifest: retained, FilesSeq: 5, PinnedAt: created, Release: "v1", Empty: pin.DB == nil}
	if pin.DB != nil {
		ref.MaxTXID = pin.DB.MaxTXID
	}
	refRaw, err := json.Marshal(ref)
	if err != nil {
		t.Fatal(err)
	}
	// The installing CAS: this box executes the op, the holder's stamp is
	// the install stamp, P is named (hostclaim's install()).
	if obs, err = hostclaim.Update(ctx, f.claims, obs, func(c *hostclaim.Claim) error {
		stamp := c.Gen + 1
		c.Holder.Stamp = stamp
		c.Op = hostclaim.Op{Kind: hostclaim.KindRelocating, ID: op, Phase: hostclaim.PhaseInstalling, Exec: "dst", Participants: []string{"src", "dst"},
			Intent:  map[string]string{"region": "ie", "source_box": "src", "target_box": "dst"},
			Journal: map[string]string{"pin": string(refRaw), "prepared": "p1", "install_stamp": strconv.FormatUint(stamp, 10), "install_release": "v1"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f.obs = obs

	data := o.Data
	if data == "" {
		data = t.TempDir()
	}
	if err := os.MkdirAll(filepath.Join(data, "hostguard"), 0o770); err != nil {
		t.Fatal(err)
	}
	f.a = ClaimAssembly{Claims: f.claims, Guard: hostguard.Guard{DataDir: data, LockDir: t.TempDir(), Claims: hostguard.StoreReader{Store: f.claims}}}
	f.cfg = RelocationAssemblyConfig{Data: f.files, Versions: f.versions, Bucket: "data", Region: "ie", LeaseRegion: "eu-west-1", DataDir: data,
		WorkDir: filepath.Join(data, "relocate", "build"), Now: func() time.Time { return created.Add(time.Hour) },
		Source: hostbox.WorkSource{Box: "dst", Region: "ie", Local: func(_ context.Context, c *hostclaim.Claim, s hostbox.Selection) error {
			f.locals = append(f.locals, s)
			return f.localErr
		}}}
	f.verifier = PreparedFromInstallManifest{Claims: f.claims, Files: f.files, Data: f.bucket, Bucket: "data"}
	return f
}

// sealedReplica writes a real SQLite database through litestream's file
// replica and seals every LTX file into the bucket under prefix, keyed as
// genselect lists a generation (<prefix><level>/<min>-<max>.ltx, prefix
// moves.GenerationPrefix).
func sealedReplica(t *testing.T, b *leasetest.VersionedBucket, prefix string) ([]genselect.File, uint64) {
	t.Helper()
	ctx := t.Context()
	dir := t.TempDir()
	path := filepath.Join(dir, "src.db")
	write := func(n int) {
		d, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		if _, err := d.Exec(`CREATE TABLE IF NOT EXISTS t (id INTEGER PRIMARY KEY, body TEXT)`); err != nil {
			t.Fatal(err)
		}
		for range n {
			if _, err := d.Exec(`INSERT INTO t (body) VALUES (?)`, strings.Repeat("x", 100)); err != nil {
				t.Fatal(err)
			}
		}
	}
	write(1)
	client := lsfile.NewReplicaClient(filepath.Join(dir, "replica"))
	db := litestream.NewDB(path)
	db.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	db.SetMetaPath(filepath.Join(dir, "meta"))
	db.MonitorInterval = time.Hour
	db.Replica = litestream.NewReplicaWithClient(db, client)
	db.Replica.SyncInterval = time.Hour
	if err := db.Open(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := db.SyncAndWait(ctx); err != nil {
			t.Fatal(err)
		}
		write(2)
	}
	if err := db.SyncAndWait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(ctx); err != nil {
		t.Fatal(err)
	}
	var out []genselect.File
	var n uint64
	for level := 0; level <= litestream.SnapshotLevel; level++ {
		itr, err := client.LTXFiles(ctx, level, 0, false)
		if err != nil {
			t.Fatal(err)
		}
		infos, err := ltx.SliceFileIterator(itr)
		if err != nil {
			t.Fatal(err)
		}
		for _, info := range infos {
			rc, err := client.OpenLTXFile(ctx, info.Level, info.MinTXID, info.MaxTXID, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(rc)
			rc.Close()
			if err != nil {
				t.Fatal(err)
			}
			key := prefix + fmt.Sprintf("%04x/", level) + ltx.FormatFilename(info.MinTXID, info.MaxTXID)
			v := b.Put("data", key, body)
			out = append(out, genselect.File{Key: key, VersionID: v, Level: level, MinTXID: uint64(info.MinTXID), MaxTXID: uint64(info.MaxTXID), Size: int64(len(body))})
			if level == 0 && uint64(info.MaxTXID) > n {
				n = uint64(info.MaxTXID)
			}
		}
	}
	if n == 0 {
		t.Fatal("the source replica has no level-0 files")
	}
	return out, n
}

func (f *buildFixture) build() error {
	return f.a.relocationBuild(f.cfg)(f.t.Context(), f.obs)
}

func (f *buildFixture) prefix() string {
	return moves.GenerationPrefix(f.obs.Claim.Holder.Location, "p1")
}

func (f *buildFixture) installManifestExists() bool {
	_, ok := f.bucket.Current("data", moves.InstallManifestKey(f.prefix()))
	return ok
}

// moveExec moves the op to another executor, as a replaced target sees it.
func (f *buildFixture) moveExec() {
	f.t.Helper()
	o, err := hostclaim.Read(context.Background(), f.claims, buildHost)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := hostclaim.Update(context.Background(), f.claims, o, func(c *hostclaim.Claim) error {
		c.Op.Exec, c.Op.Intent["target_box"] = "other", "other"
		c.Op.Participants = []string{"src", "other"}
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *buildFixture) retireStamp() {
	f.t.Helper()
	if err := f.a.Guard.RetireInstallation(context.Background(), buildHost, func(*hostclaim.Claim) error { return nil }); err != nil {
		f.t.Fatal(err)
	}
}

// Prepared is done only when P's files manifest and, for a non-empty pin,
// its install manifest both verify; an unconfigured verifier reports
// nothing built. Done carries what ToInstalled requires: P's manifest at
// sequence 0 built from the pinned sequence, and the install manifest at
// the pin's N.
func TestPreparedFromInstallManifestNeedsBothManifests(t *testing.T) {
	if _, done, err := (PreparedFromInstallManifest{}).Verify(t.Context(), hostclaim.Observed{Claim: &hostclaim.Claim{Holder: &hostclaim.Holder{}}}); done || err == nil {
		t.Fatalf("an unconfigured verifier reported P built: %v", err)
	}
	f := newBuildFixture(t, true)
	if _, done, err := f.verifier.Verify(t.Context(), f.obs); done || err != nil {
		t.Fatalf("before the build: done=%v %v", done, err)
	}
	if err := f.build(); err != nil {
		t.Fatal(err)
	}
	a, done, err := f.verifier.Verify(t.Context(), f.obs)
	if err != nil || !done {
		t.Fatalf("after the build: done=%v %v", done, err)
	}
	var ref hostclaim.RecoveryPin
	_ = json.Unmarshal([]byte(f.obs.Claim.Op.Journal["pin"]), &ref)
	if a.Generation != "p1" || a.FilesSeq != 0 || a.SourceFilesSeq != 5 || len(a.FilesManifestSHA256) != 64 ||
		a.InstallManifest != moves.InstallManifestKey(f.prefix()) || len(a.SHA256) != 64 || a.SnapshotTXID != ref.MaxTXID {
		t.Fatalf("authority: %+v", a)
	}
	// An empty bootstrap needs only P's files manifest.
	empty := newBuildFixture(t, false)
	if err := empty.build(); err != nil {
		t.Fatal(err)
	}
	if a, done, err := empty.verifier.Verify(t.Context(), empty.obs); err != nil || !done || a.InstallManifest != "" || a.SnapshotTXID != 0 {
		t.Fatalf("empty bootstrap: %+v done=%v %v", a, done, err)
	}
	if empty.installManifestExists() {
		t.Fatal("an empty pin built a snapshot")
	}
}

// A crash after the files manifest and before the install manifest, and a
// store holding the install manifest without P's files manifest, each
// leave P unverified, never an error that would stop the worker.
func TestPreparedRefusesAPartialBuild(t *testing.T) {
	t.Run("files manifest only", func(t *testing.T) {
		f := newBuildFixture(t, true)
		// The process dies after P's files manifest: the next authority
		// check refuses, as a crash would stop it.
		f.files.afterPut = func(string) { f.localErr = errors.New("crashed") }
		if err := f.build(); err == nil {
			t.Fatal("the stopped build succeeded")
		}
		if _, _, err := f.files.Get(t.Context(), hostfiles.ManifestKey(f.obs.Claim.Holder.Location+"/files/p1/")); err != nil {
			t.Fatalf("P's files manifest was not written first: %v", err)
		}
		if _, done, err := f.verifier.Verify(t.Context(), f.obs); done || err != nil {
			t.Fatalf("done=%v err=%v", done, err)
		}
	})
	t.Run("install manifest only", func(t *testing.T) {
		f := newBuildFixture(t, true)
		if err := f.build(); err != nil {
			t.Fatal(err)
		}
		v := f.verifier
		v.Files = release.NewDirStore(t.TempDir()) // P's files manifest is not there
		if _, done, err := v.Verify(t.Context(), f.obs); done || err != nil {
			t.Fatalf("done=%v err=%v", done, err)
		}
	})
	t.Run("a files manifest that is not the pinned entries", func(t *testing.T) {
		f := newBuildFixture(t, true)
		bad := hostfiles.Manifest{V: hostfiles.ManifestVersion, Entries: map[string]hostfiles.Entry{}, Platform: map[string]hostfiles.Entry{}}
		raw, _ := json.Marshal(bad)
		if _, err := f.files.Store.Put(t.Context(), hostfiles.ManifestKey(f.obs.Claim.Holder.Location+"/files/p1/"), raw, ""); err != nil {
			t.Fatal(err)
		}
		if _, done, err := f.verifier.Verify(t.Context(), f.obs); done || !errors.Is(err, hostrelocate.ErrRefused) {
			t.Fatalf("done=%v err=%v", done, err)
		}
	})
}

// A build whose authority moved under it stops before the next durable
// write: after P's files manifest the executor moved; after the snapshot
// PUT the executor moved, or the guard retired the stamp. No install
// manifest is written for a box that no longer builds.
func TestRelocationBuildStopsWhenAuthorityChanges(t *testing.T) {
	for _, tc := range []struct {
		name  string
		hook  func(f *buildFixture)
		after string
	}{
		{"after the files manifest", func(f *buildFixture) { f.moveExec() }, "files"},
		{"after the snapshot PUT", func(f *buildFixture) { f.moveExec() }, "snapshot"},
		{"after the stamp is retired", func(f *buildFixture) { f.retireStamp() }, "snapshot"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBuildFixture(t, true)
			fired := false
			fire := func(string) {
				if !fired {
					fired = true
					tc.hook(f)
				}
			}
			if tc.after == "files" {
				f.files.afterPut = fire
			} else {
				f.versions.afterPut = func(key string) {
					if strings.HasPrefix(key, f.prefix()) && strings.HasSuffix(key, ".ltx") {
						fire(key)
					}
				}
			}
			if err := f.build(); !errors.Is(err, hostrelocate.ErrRefused) || !fired {
				t.Fatalf("the build went on after its authority changed: %v (fired %v)", err, fired)
			}
			if f.installManifestExists() {
				t.Fatal("the install manifest was written for a box that no longer builds")
			}
		})
	}
}

// Ruling 59: the replica lease, the claim and the guard all stay valid;
// only main's Local refuses (the execution lease lost), and the next write
// is refused with its error.
func TestRelocationBuildStopsWhenOnlyTheExecutionLeaseIsLost(t *testing.T) {
	f := newBuildFixture(t, true)
	f.versions.afterPut = func(key string) {
		if strings.HasSuffix(key, ".ltx") {
			f.localErr = execlease.ErrLost
		}
	}
	if err := f.build(); !errors.Is(err, execlease.ErrLost) {
		t.Fatalf("the build went on without its execution lease: %v", err)
	}
	if f.installManifestExists() {
		t.Fatal("the install manifest was written after the execution lease was lost")
	}
	if c, err := hostguard.Capture(f.a.Guard.DataDir, buildHost); err != nil || c.Stamp != f.obs.Claim.Holder.Stamp {
		t.Fatalf("the guard moved: %+v %v", c, err)
	}
}

// A replay from installing (a crash after the build, before ToInstalled)
// is a success that changes nothing: the same files manifest bytes, the
// same install manifest version.
func TestRelocationBuildReplaysToTheSameBytes(t *testing.T) {
	f := newBuildFixture(t, true)
	if err := f.build(); err != nil {
		t.Fatal(err)
	}
	key := moves.InstallManifestKey(f.prefix())
	first := f.bucket.LatestID("data", key)
	filesKey := hostfiles.ManifestKey(f.obs.Claim.Holder.Location + "/files/p1/")
	before, _, err := f.files.Get(t.Context(), filesKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.build(); err != nil {
		t.Fatalf("replay: %v", err)
	}
	after, _, err := f.files.Get(t.Context(), filesKey)
	if err != nil || string(after) != string(before) || f.bucket.LatestID("data", key) != first {
		t.Fatalf("the replay rewrote P: %v", err)
	}
	if _, done, err := f.verifier.Verify(t.Context(), f.obs); !done || err != nil {
		t.Fatalf("after the replay: done=%v %v", done, err)
	}
}

// Finding 2, ruling 43: the build activates the target's guard at
// install_stamp from an empty box, under main's Local, before Capture;
// never for another executor, never past a refusing Local, never at
// another phase, never a retired stamp. The build's host-named scratch is
// gone once P is built.
func TestRelocationBuildActivatesTheGuardFromAnEmptyTarget(t *testing.T) {
	t.Run("from an empty box", func(t *testing.T) {
		f := newBuildFixture(t, true)
		if err := f.build(); err != nil {
			t.Fatal(err)
		}
		c, err := hostguard.Capture(f.a.Guard.DataDir, buildHost)
		if err != nil || c.Incarnation != f.obs.Claim.Holder.Incarnation || c.Stamp != f.obs.Claim.Holder.Stamp {
			t.Fatalf("capture %+v %v", c, err)
		}
		if len(f.locals) == 0 || f.locals[0].Action != relocationActionInstall || f.locals[0].Captured.Stamp != f.obs.Claim.Holder.Stamp || f.locals[0].Box != "dst" {
			t.Fatalf("main's Local was not asked for the install: %+v", f.locals)
		}
		if _, err := os.Stat(filepath.Join(f.cfg.WorkDir, "rel-1")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the build's scratch survived: %v", err)
		}
	})
	for _, tc := range []struct {
		name   string
		change func(f *buildFixture)
		want   error
	}{
		{"another executor", func(f *buildFixture) {
			f.moveExec()
			f.obs, _ = hostclaim.Read(context.Background(), f.claims, buildHost)
		}, hostrelocate.ErrRefused},
		{"main's Local refuses", func(f *buildFixture) { f.localErr = execlease.ErrLost }, execlease.ErrLost},
		{"installed, not installing", func(f *buildFixture) {
			o, _ := hostclaim.Read(context.Background(), f.claims, buildHost)
			f.obs, _ = hostclaim.Update(context.Background(), f.claims, o, func(c *hostclaim.Claim) error { c.Op.Phase = hostclaim.PhaseInstalled; return nil })
		}, hostrelocate.ErrRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBuildFixture(t, true)
			tc.change(f)
			before := f.bucket.Snapshot()
			if err := f.build(); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if entries, _ := os.ReadDir(filepath.Join(f.a.Guard.DataDir, "hostguard")); len(entries) != 0 {
				t.Fatalf("the guard was written: %v", entries)
			}
			if f.bucket.Snapshot() != before {
				t.Fatal("the bucket was written")
			}
		})
	}
	t.Run("a retired stamp", func(t *testing.T) {
		f := newBuildFixture(t, true)
		if _, err := f.a.relocationActivate(f.cfg)(t.Context(), f.obs); err != nil {
			t.Fatal(err)
		}
		f.retireStamp()
		before := f.bucket.Snapshot()
		if err := f.build(); !errors.Is(err, hostguard.ErrRetiredStamp) {
			t.Fatalf("a retired stamp was reactivated: %v", err)
		}
		if f.bucket.Snapshot() != before {
			t.Fatal("the bucket was written")
		}
	})
}
```

`internal/hostrelocate/pin_envkey_test.go` (new):

```go
package hostrelocate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/instancekey"
	"github.com/carlosframework/platform/internal/release"
)

// O2' (instance-key plan rev 3, replacing stage B's O2 and ruling 55's
// KeyEvidence reader): a nonempty database's pinned manifest evidences its
// key by (a) instance.key, or (b') an adoption record bound to the pinned
// writer for the key the target will deliver. Presence of a key, in the env
// or in the configuration, is never evidence (Astra rounds 1 and 2).
func TestStorePinnerKeyEvidence(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 10, 7, 9, 0, 0, 0, time.UTC)
	const key = "q+/Zk3vJ0aW1Yx9sR7tUe2oPl4mN8bC6dF5gH0iJ1kA="
	writer := instancekey.Binding{Host: host, Incarnation: "inc-1", Session: 3, Generation: "g3"}
	earlier := instancekey.Binding{Host: host, Incarnation: "inc-1", Session: 2, Generation: "g2"}
	envWithKey := "CARLOS_ADMIN_TOKEN=t\nCARLOS_INSTANCE_KEY=" + key + "\n"
	rec := func(b instancekey.Binding, source, k string) string {
		return string(instancekey.AdoptionRecord(b, source, instancekey.Digest(k)))
	}
	for _, tc := range []struct {
		name          string
		appKey        bool   // (a) instance.key in the manifest
		env, adoption string // "" is no item
		unreadable    string // a named item whose object is missing
		holder        func(*hostclaim.Holder)
		want          error
		pinned        *KeyPin
	}{
		{name: "(a) the app's own instance.key", appKey: true, env: envWithKey, want: nil},
		{name: "(b') the platform key, adopted by the pinned writer", env: envWithKey, adoption: rec(writer, "platform", key), pinned: &KeyPin{Source: "platform", SHA256: instancekey.Digest(key)}},
		{name: "(b') a configured key, adopted by the pinned writer", env: "CARLOS_ADMIN_TOKEN=t\n", adoption: rec(writer, "config", "configured-A"), pinned: &KeyPin{Source: "config", SHA256: instancekey.Digest("configured-A")}},
		{name: "(b') a configured key under an empty override", env: "CARLOS_ADMIN_TOKEN=t\nCARLOS_INSTANCE_KEY=\n", adoption: rec(writer, "config", "configured-A"), pinned: &KeyPin{Source: "config", SHA256: instancekey.Digest("configured-A")}},
		{name: "a backed-up platform key, the app's own key missing", env: envWithKey, want: ErrFilesUnevidenced},
		{name: "configured A, the app's own unpublished B: no report, no record", env: "CARLOS_ADMIN_TOKEN=t\n", want: ErrFilesUnevidenced},
		{name: "a stale record from a previous release", env: envWithKey, adoption: rec(earlier, "platform", key), want: ErrFilesUnevidenced},
		{name: "a rollback: a new session, the old session's record", env: envWithKey, adoption: rec(writer, "platform", key),
			holder: func(h *hostclaim.Holder) {
				h.Session, h.Generation = 4, "g4"
				h.Admissions = append(h.Admissions, hostclaim.AdmissionRecord{Generation: "g4", Predecessor: "g3", Session: 4})
			}, want: ErrFilesUnevidenced},
		{name: "a record from another installation", env: envWithKey, adoption: rec(instancekey.Binding{Host: host, Incarnation: "inc-0", Session: 3, Generation: "g3"}, "platform", key), want: ErrFilesUnevidenced},
		{name: "a platform record for another key", env: envWithKey, adoption: rec(writer, "platform", "another-key"), want: ErrFilesUnevidenced},
		{name: "a config record while the env's own key overrides it", env: envWithKey, adoption: rec(writer, "config", key), want: ErrFilesUnevidenced},
		{name: "a platform record without the platform key", env: "CARLOS_ADMIN_TOKEN=t\n", adoption: rec(writer, "platform", key), want: ErrFilesUnevidenced},
		{name: "an exported key line is not what the app receives", env: "export CARLOS_INSTANCE_KEY=" + key + "\n", adoption: rec(writer, "platform", key), want: ErrFilesUnevidenced},
		{name: "a malformed record", env: envWithKey, adoption: `{"v":1}`, want: ErrFilesUnevidenced},
		{name: "no admitted writer for the pinned generation", env: envWithKey, adoption: rec(writer, "platform", key), holder: func(h *hostclaim.Holder) { h.Incarnation = "" }, want: ErrFilesUnevidenced},
		{name: "a named adoption item that cannot be read", env: envWithKey, unreadable: instancekey.AdoptionItem, want: errUnreadable},
		{name: "a named env item that cannot be read", adoption: rec(writer, "config", "configured-A"), unreadable: hostfiles.EnvItem, want: errUnreadable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			claims, data := release.NewDirStore(t.TempDir()), release.NewDirStore(t.TempDir())
			obs := pinClaim()
			obs.Claim.Holder.Incarnation = "inc-1"
			gen := "g3"
			if tc.holder != nil {
				tc.holder(obs.Claim.Holder)
				gen = obs.Claim.Holder.Generation
			}
			m := hostfiles.Manifest{V: hostfiles.ManifestVersion, Seq: 4, Entries: map[string]hostfiles.Entry{}, Platform: map[string]hostfiles.Entry{}}
			if tc.appKey {
				m = keyed(m)
			}
			item := func(name, body string, put bool) {
				sum := sha256.Sum256([]byte(body))
				sha := hex.EncodeToString(sum[:])
				obj := pinLocation + "/files/" + gen + "/objects/" + fmt.Sprintf("%016d-%s", 4, sha)
				if put {
					if _, err := data.Put(ctx, obj, []byte(body), ""); err != nil {
						t.Fatal(err)
					}
				}
				m.Platform[name] = hostfiles.Entry{Object: obj, SHA256: sha, Size: int64(len(body)), Mode: 0o600, Seq: 4}
			}
			if tc.env != "" {
				item(hostfiles.EnvItem, tc.env, true)
			}
			if tc.adoption != "" {
				item(instancekey.AdoptionItem, tc.adoption, true)
			}
			if tc.unreadable != "" {
				item(tc.unreadable, "never stored\n", false)
			}
			putManifest(t, data, gen, m)
			p := StorePinner{Claims: claims, Data: data, Release: routeRelease, Bucket: "data", Region: "ie", SelectDB: selectAt(41)}
			ref, err := p.Pin(ctx, obs, at)
			switch {
			case tc.want == errUnreadable:
				if err == nil || errors.Is(err, ErrFilesUnevidenced) {
					t.Fatalf("got %v, want a read error, never a refusal for no evidence", err)
				}
				return
			case !errors.Is(err, tc.want):
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if err != nil {
				return
			}
			raw, _, err := claims.Get(ctx, ref.Key)
			if err != nil {
				t.Fatal(err)
			}
			var obj PinObject
			if err := json.Unmarshal(raw, &obj); err != nil {
				t.Fatal(err)
			}
			if (obj.InstanceKey == nil) != (tc.pinned == nil) || (tc.pinned != nil && *obj.InstanceKey != *tc.pinned) {
				t.Fatalf("pinned key %+v, want %+v", obj.InstanceKey, tc.pinned)
			}
		})
	}
}

var errUnreadable = errors.New("sentinel: any read error")
```

- [ ] **Step 2: Run them to see them fail**

Run:

```bash
nice -n 19 go test ./internal/hostrelocate/ -run TestStorePinner -count=1
nice -n 19 go test ./internal/host/ -count=1 -run '^(TestPreparedFromInstallManifest|TestPreparedRefuses|TestRelocationBuild)'
```

Expected: FAIL to compile: `undefined: KeyPin`, `undefined: PreparedFromInstallManifest`.

- [ ] **Step 3: O2′: positive key evidence (ruling 55)**

The check moves after `referencedOrigins`, so the env item is read over the complete origin set. Sources (a) `instance.key` and (b′) an adoption record bound to the pinned writer count; nothing else does.

`internal/hostrelocate/pin.go`:

```diff
--- a/internal/hostrelocate/pin.go
+++ b/internal/hostrelocate/pin.go
@@ -15,6 +15,7 @@ import (
 	"github.com/carlosframework/platform/internal/genselect"
 	"github.com/carlosframework/platform/internal/hostclaim"
 	"github.com/carlosframework/platform/internal/hostfiles"
+	"github.com/carlosframework/platform/internal/instancekey"
 	"github.com/carlosframework/platform/internal/release"
 )
 
@@ -37,6 +38,18 @@ type PinObject struct {
 	// Release is the app release version the relocation installs, read
 	// at pinning from StorePinner.Release (R9); a reuse carries it.
 	Release string `json:"release"`
+	// InstanceKey is the key a nonempty database is sealed with when the
+	// pinned manifest evidences it by an adoption record rather than by
+	// instance.key (O2', instance-key plan rev 3): its digest and source.
+	// The install delivers exactly this key or refuses (O3').
+	InstanceKey *KeyPin `json:"instance_key,omitempty"`
+}
+
+// KeyPin is a pinned instance key: the SHA-256 of the key and the file
+// that supplies it at launch (instancekey.SourcePlatform or SourceConfig).
+type KeyPin struct {
+	Source string `json:"source"`
+	SHA256 string `json:"sha256"`
 }
 
 // FilesPin names one generation's files manifest by prefix, sequence and
@@ -142,11 +155,15 @@ func (p StorePinner) Pin(ctx context.Context, obs hostclaim.Observed, now time.T
 	// that writer's instance.key: the pinned manifest must carry it (rev
 	// 18, round 17 finding 1).
 	needKey := c.Holder.Session != 0 && obj.DB != nil && obj.DB.MaxTXID > 0
-	files, retained, err := p.filesPin(ctx, c.Holder, released && rel.ManifestSeq == 0, needKey)
+	// The writer whose data is pinned: the session admitted as the pinned
+	// database's generation (O2', instance-key plan ruling 20). Asked only
+	// when instance.key is missing.
+	writer := func() (instancekey.Binding, error) { return pinnedWriter(c, obj.DB.Generation) }
+	files, keyPin, retained, err := p.filesPin(ctx, writer, c.Holder, released && rel.ManifestSeq == 0, needKey)
 	if err != nil {
 		return hostclaim.RecoveryPin{}, err
 	}
-	obj.Files = files
+	obj.Files, obj.InstanceKey = files, keyPin
 	if released && obj.Files.Seq < rel.ManifestSeq {
 		return hostclaim.RecoveryPin{}, fmt.Errorf("%w: the files manifest is at %d, the release at %d", ErrNotYet, obj.Files.Seq, rel.ManifestSeq)
 	}
@@ -221,7 +238,7 @@ var ErrFilesUnevidenced = errors.New("hostrelocate: the files evidence does not
 // stays restorable at g10. Every referenced object must lie under this
 // holder's location (its incarnation) in this region's data bucket, at
 // files/<generation>/objects/; any other reference refuses the pin.
-func (p StorePinner) filesPin(ctx context.Context, h *hostclaim.Holder, releasedEmpty, needKey bool) (FilesPin, []byte, error) {
+func (p StorePinner) filesPin(ctx context.Context, writer func() (instancekey.Binding, error), h *hostclaim.Holder, releasedEmpty, needKey bool) (FilesPin, *KeyPin, []byte, error) {
 	chain := []string{h.Generation}
 	for i := len(h.Admissions) - 1; i >= 0; i-- {
 		chain = append(chain, h.Admissions[i].Generation, h.Admissions[i].Predecessor)
@@ -241,24 +258,33 @@ func (p StorePinner) filesPin(ctx context.Context, h *hostclaim.Holder, released
 			continue
 		}
 		if err != nil {
-			return FilesPin{}, nil, err
+			return FilesPin{}, nil, nil, err
 		}
 		var m hostfiles.Manifest // decoded from the bytes the digest names
 		if err := json.Unmarshal(raw, &m); err != nil || m.V != hostfiles.ManifestVersion {
-			return FilesPin{}, nil, errors.Join(fmt.Errorf("%w: files manifest %s", ErrRefused, prefix), err)
-		}
-		if needKey && !liveEntry(m, InstanceKeyPath) {
-			// The manifest was copied before the app started and the
-			// key it minted afterwards never published (§5.6's
-			// continuous-sync window, L21): installing this set would mint
-			// a new key over data sealed with the old one.
-			return FilesPin{}, nil, fmt.Errorf("%w: %s's pinned manifest has no %s for a nonempty database", ErrFilesUnevidenced, prefix, InstanceKeyPath)
+			return FilesPin{}, nil, nil, errors.Join(fmt.Errorf("%w: files manifest %s", ErrRefused, prefix), err)
 		}
 		if origins, err = referencedOrigins(h.Location, origins, m); err != nil {
-			return FilesPin{}, nil, err
+			return FilesPin{}, nil, nil, err
+		}
+		var keyPin *KeyPin
+		if needKey && !liveEntry(m, InstanceKeyPath) {
+			// (a) failed: no instance.key. (b'): an adoption record bound
+			// to the pinned writer, for the key the target will deliver
+			// (O2', instance-key plan rev 3). Without it the manifest may
+			// have been copied before the app minted a key of its own
+			// (§5.6's continuous-sync window), and installing this set
+			// would mint a new key over data sealed with the old one.
+			w, err := writer()
+			if err != nil {
+				return FilesPin{}, nil, nil, err
+			}
+			if keyPin, err = p.adoptedKey(ctx, w, prefix, m, origins); err != nil {
+				return FilesPin{}, nil, nil, err
+			}
 		}
 		sum := sha256.Sum256(raw)
-		return FilesPin{Prefix: prefix, Seq: m.Seq, SHA256: hex.EncodeToString(sum[:]), Origins: origins}, raw, nil
+		return FilesPin{Prefix: prefix, Seq: m.Seq, SHA256: hex.EncodeToString(sum[:]), Origins: origins}, keyPin, raw, nil
 	}
 	// No manifest anywhere in the chain. An empty files pin needs the
 	// same kind of evidence an empty database pin does (ruling 15): no
@@ -272,14 +298,14 @@ func (p StorePinner) filesPin(ctx context.Context, h *hostclaim.Holder, released
 	// 17, finding F2), never an install that mints a fresh key over data
 	// sealed with the old one.
 	if h.Session != 0 && !releasedEmpty {
-		return FilesPin{}, nil, fmt.Errorf("%w: %s has admitted a writer but no files manifest exists in its chain", ErrFilesUnevidenced, h.Location)
+		return FilesPin{}, nil, nil, fmt.Errorf("%w: %s has admitted a writer but no files manifest exists in its chain", ErrFilesUnevidenced, h.Location)
 	}
 	gen := h.Generation
 	if gen == "" {
 		gen = hostclaim.RootGeneration
 	}
 	prefix := h.Location + "/files/" + gen + "/"
-	return FilesPin{Prefix: prefix, Origins: []string{prefix}}, nil, nil
+	return FilesPin{Prefix: prefix, Origins: []string{prefix}}, nil, nil, nil
 }
 
 // referencedOrigins adds to origins the files prefix of every generation
@@ -395,3 +421,72 @@ func CopyPinnedManifest(ctx context.Context, claims, data release.Store, pin Fil
 	}
 	return pinned, nil
 }
+
+// pinnedWriter is the writer whose data a pin of generation gen holds: the
+// holder's own session when gen is the holder's generation, else the
+// admitted session recorded for gen. A generation no admission names has
+// no writer to bind evidence to, and refuses.
+func pinnedWriter(c *hostclaim.Claim, gen string) (instancekey.Binding, error) {
+	h := c.Holder
+	w := instancekey.Binding{Host: c.Host, Incarnation: h.Incarnation, Generation: gen}
+	if gen == h.Generation {
+		w.Session = h.Session
+	}
+	for i := len(h.Admissions) - 1; w.Session == 0 && i >= 0; i-- {
+		if h.Admissions[i].Generation == gen {
+			w.Session = h.Admissions[i].Session
+		}
+	}
+	if w.Session == 0 || w.Incarnation == "" || gen == "" {
+		return instancekey.Binding{}, fmt.Errorf("%w: no admitted writer for generation %q", ErrFilesUnevidenced, gen)
+	}
+	return w, nil
+}
+
+// adoptedKey is O2' source (b') (instance-key plan rev 3, ruling 20): the
+// pinned manifest's adoption record must bind exactly the pinned writer,
+// and name the key the target will deliver. A platform-sourced record must
+// match the env item's own key, which the install restores byte for byte.
+// A config-sourced record needs an env item with no own key (one would
+// override the configuration at launch); its digest is pinned, and the
+// install verifies the configuration it renders still delivers it (O3').
+// The env item is parsed with instancekey.ParseEnv, the activator's own
+// rule. A named item that cannot be read is an error, never "no evidence".
+func (p StorePinner) adoptedKey(ctx context.Context, writer instancekey.Binding, prefix string, m hostfiles.Manifest, origins []string) (*KeyPin, error) {
+	read := func(name string) ([]byte, bool, error) {
+		if e, ok := m.Platform[name]; !ok || e.Deleted {
+			return nil, false, nil
+		}
+		raw, err := hostfiles.ReadPlatform(ctx, p.Data, prefix, m, name, origins)
+		return raw, err == nil, err
+	}
+	rec, ok, err := read(instancekey.AdoptionItem)
+	if err != nil {
+		return nil, err
+	}
+	refuse := func(why string) (*KeyPin, error) {
+		return nil, fmt.Errorf("%w: %s's pinned manifest has no %s and %s, for a nonempty database", ErrFilesUnevidenced, prefix, InstanceKeyPath, why)
+	}
+	if !ok {
+		return refuse("no adoption record")
+	}
+	a, err := instancekey.ParseAdoption(rec)
+	if err != nil {
+		return refuse("its adoption record is malformed")
+	}
+	if !a.Binds(writer) {
+		return refuse("its adoption record is not the pinned writer's")
+	}
+	env, _, err := read(hostfiles.EnvItem)
+	if err != nil {
+		return nil, err
+	}
+	own, _ := instancekey.Effective(nil, instancekey.ParseEnv(env))
+	switch {
+	case a.Source == instancekey.SourcePlatform && own != "" && instancekey.Digest(own) == a.SHA256:
+	case a.Source == instancekey.SourceConfig && own == "":
+	default:
+		return refuse("its adoption record does not name the key the env delivers")
+	}
+	return &KeyPin{Source: a.Source, SHA256: a.SHA256}, nil
+}
```

- [ ] **Step 4: Activation and the build authority (rulings 43, 59)**

`internal/host/relocationinstall.go` (new):

```go
package host

import (
	"context"
	"fmt"
	"slices"
	"strconv"

	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostguard"
	"github.com/carlosframework/platform/internal/hostrelocate"
	"github.com/carlosframework/platform/internal/release"
)

// relocationActionInstall is the install authority's action for the
// target's guard activation, its build writes and its local install
// (ruling 46). The claim's Policy admits no action for relocating (R1);
// main's Local is asked for this one until claim ask C9 moves the install
// into the claim.
const relocationActionInstall = "install"

func relocationInstallStamp(c *hostclaim.Claim) (uint64, error) {
	stamp, err := strconv.ParseUint(c.Op.Journal["install_stamp"], 10, 64)
	if err != nil || stamp == 0 {
		return 0, fmt.Errorf("%w: no install stamp", hostrelocate.ErrRefused)
	}
	return stamp, nil
}

// relocationInstallAuthority is the install's claim check (rulings 43, 46,
// 52): this box executes this relocating op at one of phases, P unopened,
// not stuck, not lost, and the holder's stamp is the journaled install
// stamp.
func relocationInstallAuthority(c *hostclaim.Claim, op, box string, phases ...string) error {
	if c == nil || c.Holder == nil || c.Op.Kind != hostclaim.KindRelocating || c.Op.ID != op || c.Op.Exec != box || c.Op.Journal["stuck"] != "" ||
		slices.Contains(c.Lost, box) || !slices.Contains(phases, c.Op.Phase) || hostclaim.PreparedOpened(c) {
		return fmt.Errorf("%w: the install's authority changed", hostrelocate.ErrRefused)
	}
	stamp, err := relocationInstallStamp(c)
	if err != nil {
		return err
	}
	if c.Holder.Stamp != stamp {
		return fmt.Errorf("%w: the holder's stamp is not the install stamp", hostrelocate.ErrRefused)
	}
	return nil
}

// relocationInstallLocal is main's Local check (identity, quarantine, the
// participation slot's binding, deadline and loss latch) for an install
// action on c at captured: the one Selection both the guard activation
// and every build write ask with.
func relocationInstallLocal(ctx context.Context, src hostbox.WorkSource, c *hostclaim.Claim, captured hostguard.Captured) error {
	sel := hostbox.Selection{Host: c.Host, Action: relocationActionInstall, Box: src.Box, Region: src.Region, Captured: captured,
		Kind: c.Op.Kind, Op: c.Op.ID, Phase: c.Op.Phase, Generation: c.Holder.Generation, Session: c.Holder.Session}
	return src.Local(ctx, c, sel)
}

// relocationActivationReader validates every fresh read the guard makes
// while it activates the target's installation (ruling 43), as reconcile's
// activationReader does for its own.
type relocationActivationReader struct {
	claims release.Store
	check  func(context.Context, *hostclaim.Claim) error
}

func (r relocationActivationReader) Read(ctx context.Context, host string) (hostclaim.Observed, error) {
	obs, err := hostclaim.Read(ctx, r.claims, host)
	if err != nil {
		return obs, err
	}
	if obs.Absent || obs.Claim == nil {
		return hostclaim.Observed{}, hostbox.ErrChanged
	}
	if err := r.check(ctx, obs.Claim); err != nil {
		return hostclaim.Observed{}, err
	}
	return obs, nil
}

// relocationActivate is ruling 43: the first act of installing, before the
// remote build reads hostguard.Capture. It activates this box's guard
// record at install_stamp (Activate takes holder.stamp, which the
// installing CAS set to install_stamp), creating the record on an empty
// target, under a reader that refuses any read that is not this box's
// installing op at that stamp or that main's Local check refuses.
// Idempotent on the same stamp; a retired stamp is ErrRetiredStamp, never
// reactivated (ruling 52).
func (a ClaimAssembly) relocationActivate(cfg RelocationAssemblyConfig) func(context.Context, hostclaim.Observed) (hostguard.Captured, error) {
	return func(ctx context.Context, o hostclaim.Observed) (hostguard.Captured, error) {
		src := cfg.Source
		if src.Local == nil || src.Box == "" || o.Claim == nil || o.Claim.Holder == nil {
			return hostguard.Captured{}, ErrClaimStopUnavailable
		}
		op := o.Claim.Op.ID
		guard := a.Guard
		guard.Claims = relocationActivationReader{claims: a.Claims, check: func(ctx context.Context, c *hostclaim.Claim) error {
			if err := relocationInstallAuthority(c, op, src.Box, hostclaim.PhaseInstalling); err != nil {
				return err
			}
			return relocationInstallLocal(ctx, src, c, hostguard.Captured{Incarnation: c.Holder.Incarnation, Stamp: c.Holder.Stamp})
		}}
		if err := guard.Activate(ctx, o.Host, src.Box, nil); err != nil {
			return hostguard.Captured{}, err
		}
		captured, err := hostguard.Capture(a.Guard.DataDir, o.Host)
		if err != nil {
			return hostguard.Captured{}, err
		}
		stamp, err := relocationInstallStamp(o.Claim)
		if err != nil {
			return hostguard.Captured{}, err
		}
		if captured.Stamp != stamp || captured.Incarnation != o.Claim.Holder.Incarnation {
			return hostguard.Captured{}, hostguard.ErrStampMismatch
		}
		return captured, nil
	}
}

// relocationBuildAuthority is the remote build's check before every
// durable write (ruling 59): the claim still runs this box's installing op
// at the install stamp with the same P and pin, the guard still captures
// that installation, and main's Local still admits it. Local is the
// execution lease's own check, so an execution lease lost while the
// replica lease, claim and guard are unchanged stops the next write.
func (a ClaimAssembly) relocationBuildAuthority(cfg RelocationAssemblyConfig, o hostclaim.Observed, captured hostguard.Captured) func(context.Context) error {
	return func(ctx context.Context) error {
		src := cfg.Source
		if src.Local == nil || src.Box == "" || o.Claim == nil {
			return ErrClaimStopUnavailable
		}
		fresh, err := hostclaim.Read(ctx, a.Claims, o.Host)
		if err != nil {
			return err
		}
		c := fresh.Claim
		if err := relocationInstallAuthority(c, o.Claim.Op.ID, src.Box, hostclaim.PhaseInstalling); err != nil {
			return err
		}
		if c.Op.Journal["prepared"] != o.Claim.Op.Journal["prepared"] || c.Op.Journal["pin"] != o.Claim.Op.Journal["pin"] {
			return fmt.Errorf("%w: the build's P or pin changed", hostrelocate.ErrRefused)
		}
		now, err := hostguard.Capture(a.Guard.DataDir, o.Host)
		if err != nil {
			return err
		}
		if now != captured || captured.Stamp != c.Holder.Stamp {
			return fmt.Errorf("%w: this box's installation is not the one the installing CAS issued (%w)", hostrelocate.ErrRefused, hostguard.ErrStampMismatch)
		}
		return relocationInstallLocal(ctx, src, c, captured)
	}
}
```

- [ ] **Step 5: The build and the verifier**

`internal/host/relocationbuild.go` (new):

```go
package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/carlosframework/platform/internal/genselect"
	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/hostrelocate"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/release"
)

// relocationBuild is the target's build at installing: its guard
// activated at install_stamp from an empty box (ruling 43), then P built
// under the replica lease with every durable write behind the build
// authority (ruling 59), then the build's host-named scratch removed
// (ruling 44).
func (a ClaimAssembly) relocationBuild(cfg RelocationAssemblyConfig) func(context.Context, hostclaim.Observed) error {
	activate := a.relocationActivate(cfg)
	build := a.relocationBuildP(cfg)
	return func(ctx context.Context, o hostclaim.Observed) error {
		captured, err := activate(ctx, o)
		if err != nil {
			return err
		}
		if err := build(ctx, o, a.relocationBuildAuthority(cfg, o, captured)); err != nil {
			return err
		}
		return removeRelocationScratch(cfg, o.Claim.Op.ID)
	}
}

// relocationBuildP builds P from the journaled pin (§5.8 "Building the
// prepared generation", L16, L17) under the replica lease on
// holder.location, taken for the roster's cloud region (ruling 51); the
// lease's loss cancels what follows. auth is the build authority, run
// before the manifest copy, before the database build, and before every
// write the builder makes (authorityStore). P's files manifest is written
// first, so a crash between the two steps leaves an install manifest never
// ahead of its files manifest. A replay from installing finds its own
// manifest copy (CopyPinnedManifest is create-exact) and its own intent,
// snapshot and anchor (moves §7.6).
func (a ClaimAssembly) relocationBuildP(cfg RelocationAssemblyConfig) func(context.Context, hostclaim.Observed, func(context.Context) error) error {
	return func(ctx context.Context, o hostclaim.Observed, auth func(context.Context) error) error {
		if cfg.Versions == nil || cfg.Data == nil || cfg.Bucket == "" || cfg.LeaseRegion == "" || auth == nil || o.Claim == nil || o.Claim.Holder == nil {
			return ErrClaimStopUnavailable
		}
		c := o.Claim
		var ref hostclaim.RecoveryPin
		if err := json.Unmarshal([]byte(c.Op.Journal["pin"]), &ref); err != nil {
			return err
		}
		pin, err := hostrelocate.ReadPin(ctx, a.Claims, ref)
		if err != nil {
			return err
		}
		p := c.Op.Journal["prepared"]
		work, err := relocationBuildDir(cfg, c.Op.ID)
		if err != nil || p == "" {
			return errors.Join(fmt.Errorf("%w: no prepared generation to build", hostrelocate.ErrRefused), err)
		}
		held, err := lease.Acquire(ctx, cfg.Bucket, c.Holder.Location, cfg.LeaseRegion)
		if err != nil {
			return err
		}
		defer func() { _ = held.Release(context.WithoutCancel(ctx)) }()
		alive, stop := context.WithCancel(ctx)
		defer stop()
		go func() {
			select {
			case <-held.Lost():
				stop()
			case <-alive.Done():
			}
		}()
		check := func() error {
			if err := auth(alive); err != nil {
				return err
			}
			return alive.Err()
		}
		if err := check(); err != nil {
			return err
		}
		if _, err := hostrelocate.CopyPinnedManifest(alive, a.Claims, cfg.Data, pin.Files, c.Holder.Location+"/files/"+p+"/"); err != nil {
			return err
		}
		if pin.DB == nil {
			return nil // an evidenced empty bootstrap: no snapshot, no anchor (claim P6-D3 forbids [1, 0])
		}
		if err := check(); err != nil {
			return err
		}
		src := make([]moves.SealedObject, 0, len(pin.DB.Files))
		for _, f := range pin.DB.Files {
			src = append(src, moves.SealedObject{Key: f.Key, VersionID: f.VersionID, Size: f.Size})
		}
		if err := os.MkdirAll(work, 0o700); err != nil {
			return err
		}
		_, err = moves.BuildGeneration(alive, moves.BuildInputs{Store: authorityStore{VersionedStore: cfg.Versions, check: check}, Bucket: cfg.Bucket, Source: src, N: pin.DB.MaxTXID,
			GenerationPrefix: moves.GenerationPrefix(c.Holder.Location, p), Op: c.Op.ID, Host: o.Host, WorkDir: work, Now: cfg.Now, Verify: lease.CheckDB})
		return err
	}
}

// authorityStore is the versioned store the builder writes through: every
// write re-checks the build's authority first, so a delayed build whose
// phase, executor, stamp, execution lease or replica lease moved writes
// nothing more. Reads are the store's own; the build never deletes.
type authorityStore struct {
	lease.VersionedStore
	check func() error
}

func (s authorityStore) PutIfAbsent(ctx context.Context, bucket, key string, body []byte) (string, error) {
	if err := s.check(); err != nil {
		return "", err
	}
	return s.VersionedStore.PutIfAbsent(ctx, bucket, key, body)
}

func (s authorityStore) CopyVersion(ctx context.Context, sb, sk, sv, db, dk string, createOnly bool) (string, string, error) {
	if err := s.check(); err != nil {
		return "", "", err
	}
	return s.VersionedStore.CopyVersion(ctx, sb, sk, sv, db, dk, createOnly)
}

func (s authorityStore) DeleteVersion(context.Context, string, string, string) error {
	return fmt.Errorf("%w: the build never deletes", hostrelocate.ErrRefused)
}

// relocationBuildDir is the build's scratch for op, moves.BuildInputs'
// WorkDir: <WorkDir>/<op>, where BuildGeneration leaves <host>.db.
func relocationBuildDir(cfg RelocationAssemblyConfig, op string) (string, error) {
	if cfg.WorkDir == "" || !validOpID(op) {
		return "", ErrClaimStopUnavailable
	}
	return filepath.Join(cfg.WorkDir, op), nil
}

// removeRelocationScratch removes the build's scratch for op, which names
// the host (<WorkDir>/<op>/<host>.db). The build removes it once P is
// built; the local install removes it again first, so a crash in between
// never leaves a host-named file for the census.
func removeRelocationScratch(cfg RelocationAssemblyConfig, op string) error {
	dir, err := relocationBuildDir(cfg, op)
	if err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

// readInstallManifest is the current install.json of a generation prefix,
// its bytes, and its version: the one reader for the build verifier, the
// prepared marker and the probe driver. No current version is an error
// that is both hostbox.ErrChanged and os.ErrNotExist.
func readInstallManifest(ctx context.Context, data genselect.Reader, bucket, prefix string) (moves.InstallManifest, []byte, error) {
	key := moves.InstallManifestKey(prefix)
	versions, err := data.ListVersions(ctx, bucket, key)
	if err != nil {
		return moves.InstallManifest{}, nil, err
	}
	id := ""
	for _, v := range versions {
		if v.Key == key && v.IsLatest && !v.DeleteMarker {
			id = v.VersionID
		}
	}
	if id == "" {
		return moves.InstallManifest{}, nil, fmt.Errorf("%w: %s has no install.json (%w)", hostbox.ErrChanged, prefix, os.ErrNotExist)
	}
	raw, err := data.GetVersion(ctx, bucket, key, id)
	if err != nil {
		return moves.InstallManifest{}, nil, err
	}
	var m moves.InstallManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return moves.InstallManifest{}, nil, err
	}
	return m, raw, nil
}

// PreparedFromInstallManifest is hostrelocate.Prepared: P is built when a
// fresh read verifies its files manifest (sequence 0, exactly the pinned
// entries) and, unless the pin is empty, its completed install manifest at
// the pin's N whose snapshot and anchor versions exist.
type PreparedFromInstallManifest struct {
	Claims release.Store        // pin objects and the retained manifest
	Files  release.Store        // files manifests
	Data   lease.VersionedStore // LTX files and install manifests
	Bucket string
}

var _ hostrelocate.Prepared = PreparedFromInstallManifest{}

func (v PreparedFromInstallManifest) Verify(ctx context.Context, o hostclaim.Observed) (hostclaim.PreparedAuthority, bool, error) {
	if v.Claims == nil || v.Files == nil || v.Data == nil || v.Bucket == "" || o.Claim == nil || o.Claim.Holder == nil {
		return hostclaim.PreparedAuthority{}, false, ErrClaimStopUnavailable
	}
	c := o.Claim
	var ref hostclaim.RecoveryPin
	if err := json.Unmarshal([]byte(c.Op.Journal["pin"]), &ref); err != nil {
		return hostclaim.PreparedAuthority{}, false, err
	}
	pin, err := hostrelocate.ReadPin(ctx, v.Claims, ref)
	if err != nil {
		return hostclaim.PreparedAuthority{}, false, err
	}
	p := c.Op.Journal["prepared"]
	raw, _, err := v.Files.Get(ctx, hostfiles.ManifestKey(c.Holder.Location+"/files/"+p+"/"))
	if errors.Is(err, os.ErrNotExist) {
		return hostclaim.PreparedAuthority{}, false, nil // not built yet
	}
	if err != nil {
		return hostclaim.PreparedAuthority{}, false, err
	}
	var m hostfiles.Manifest
	if err := json.Unmarshal(raw, &m); err != nil || m.V != hostfiles.ManifestVersion || m.Seq != 0 {
		return hostclaim.PreparedAuthority{}, false, fmt.Errorf("%w: P's files manifest is not a prepared manifest", hostrelocate.ErrRefused)
	}
	pinned := hostfiles.Manifest{Entries: map[string]hostfiles.Entry{}, Platform: map[string]hostfiles.Entry{}}
	if pin.Files.Retained != "" {
		// The pinner's retained copy of the pinned bytes, never the source
		// prefix (ruling 21): P's entries must be exactly theirs.
		pinnedRaw, _, err := v.Claims.Get(ctx, pin.Files.Retained)
		if err != nil {
			return hostclaim.PreparedAuthority{}, false, err
		}
		if sum := sha256.Sum256(pinnedRaw); hex.EncodeToString(sum[:]) != pin.Files.SHA256 {
			return hostclaim.PreparedAuthority{}, false, fmt.Errorf("%w: the pinned files manifest changed", hostrelocate.ErrRefused)
		}
		if err := json.Unmarshal(pinnedRaw, &pinned); err != nil {
			return hostclaim.PreparedAuthority{}, false, err
		}
	}
	if !sameEntries(m, pinned) {
		return hostclaim.PreparedAuthority{}, false, fmt.Errorf("%w: P's files manifest is not the pinned manifest", hostrelocate.ErrRefused)
	}
	filesSum := sha256.Sum256(raw)
	auth := hostclaim.PreparedAuthority{Generation: p, FilesSeq: 0, SourceFilesSeq: pin.Files.Seq, FilesManifestSHA256: hex.EncodeToString(filesSum[:])}
	if pin.DB == nil {
		return auth, true, nil
	}
	prefix := moves.GenerationPrefix(c.Holder.Location, p)
	im, body, err := readInstallManifest(ctx, v.Data, v.Bucket, prefix)
	if errors.Is(err, os.ErrNotExist) {
		return hostclaim.PreparedAuthority{}, false, nil // the build has not completed
	}
	if err != nil {
		return hostclaim.PreparedAuthority{}, false, err
	}
	key := moves.InstallManifestKey(prefix)
	if im.Op != c.Op.ID || im.Host != o.Host || im.N != pin.DB.MaxTXID || im.SnapshotKey != moves.SnapshotKey(prefix, im.N) || im.AnchorKey != moves.AnchorKey(prefix, im.N) ||
		im.SnapshotVersion == "" || im.AnchorVersion == "" || im.IntegrityCheck != "ok" {
		return hostclaim.PreparedAuthority{}, false, fmt.Errorf("%w: install manifest %s is not this pin's build of P", hostrelocate.ErrRefused, key)
	}
	for _, want := range []struct{ key, version string }{{im.SnapshotKey, im.SnapshotVersion}, {im.AnchorKey, im.AnchorVersion}} {
		vs, err := v.Data.ListVersions(ctx, v.Bucket, want.key)
		if err != nil {
			return hostclaim.PreparedAuthority{}, false, err
		}
		found := false
		for _, ov := range vs {
			if ov.Key == want.key && ov.VersionID == want.version && !ov.DeleteMarker {
				found = true
			}
		}
		if !found {
			return hostclaim.PreparedAuthority{}, false, fmt.Errorf("%w: %s@%s named by the install manifest is not there", hostrelocate.ErrRefused, want.key, want.version)
		}
	}
	sum := sha256.Sum256(body)
	auth.InstallManifest, auth.SHA256, auth.SnapshotTXID = key, hex.EncodeToString(sum[:]), im.N
	return auth, true, nil
}

// sameEntries compares two manifests' entries and platform items, nothing
// else: P's prepared copy differs from the pinned bytes only in Seq.
func sameEntries(a, b hostfiles.Manifest) bool {
	type entries struct{ E, P map[string]hostfiles.Entry }
	norm := func(m map[string]hostfiles.Entry) map[string]hostfiles.Entry {
		if m == nil {
			return map[string]hostfiles.Entry{}
		}
		return m
	}
	ra, _ := json.Marshal(entries{norm(a.Entries), norm(a.Platform)})
	rb, _ := json.Marshal(entries{norm(b.Entries), norm(b.Platform)})
	return string(ra) == string(rb)
}
```

`internal/host/relocationassembly.go`:

```diff
--- a/internal/host/relocationassembly.go
+++ b/internal/host/relocationassembly.go
@@ -104,6 +104,7 @@ func (a ClaimAssembly) RelocationEffects(cfg RelocationAssemblyConfig, ack func(
 			FilesDir: func(host string) string { return paths(host).FilesDir }, EnvPath: func(host string) string { return paths(host).EnvPath }}.Flush,
 		Positions:     ReleasePositionsFile{Dir: cfg.ReleaseDir},
 		PreflightKind: a.relocationPreflight(cfg),
+		BuildP:        a.relocationBuild(cfg),
 	}
 }
 
```

- [ ] **Step 6: Run the tests**

Run:

```bash
nice -n 19 go test ./internal/hostrelocate/ -count=1
nice -n 19 go test ./internal/host/ -count=1 -run '^(TestPreparedFromInstallManifest|TestPreparedRefuses|TestRelocationBuild)'
```

Expected: PASS.

- [ ] **Step 7: Commit**

```bash
git add internal/host/relocationbuild.go internal/host/relocationbuild_test.go internal/host/relocationinstall.go internal/hostrelocate/pin_envkey_test.go internal/host/relocationassembly.go internal/hostrelocate/pin.go
git commit -m "host: a relocation target activates its guard at the install stamp from an empty box and builds P under the replica lease, rechecking its authority before every write; the pin needs positive evidence of the instance key

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 8c: The local install under main's WorkSource, its held row, and the held stage

The target's local install, in ruling 44's order and under main's WorkSource with only its policy replaced (ruling 46): the typed inventory once; the build's scratch removed; the held row minted through the typed census (N4, `MintHeld`); the instance directory through main's `PrepareState` (ruling 57); the files, env (O3) and wake state; the held config, with the pinned key checked against the env the target will launch with (O3′); the pinned release through the claim-aware held stage. A blocked stage leaves moves' relay request (M3), whose directory is census-opaque under N11 until moves takes ask M-K25 (K25).

`relocationPolicy` (region HA's relocating policy owner) is defined here, its first user (it was 8d's in rev 4.2). The held config and the held stage are reached through two unexported seams on `RelocationAssemblyConfig` (`render`, `materialize`; nil is production's `RenderHeldUnder` and `MaterializeHeldUnder`), so the install tests drive the real selections without a release store or config bundles. `OptDir` is the box's opt root, passed in (Task 10 passes the agent's, the root the claim runtime resources carry); the install never reads `release.OptDir()` itself.

**Files:**
- Create: `internal/host/relocationheldstage_census_test.go`, `internal/host/relocationinstall_linux_test.go`, `internal/host/relocationinstall_test.go`, `internal/hostbox/reconcile_adapter_mint_test.go`, `internal/hostfiles/present.go`, `internal/hostfiles/present_test.go`, `internal/registry/relocating_test.go`
- Modify: `internal/host/claimcensus.go` (N11), `internal/host/relocationassembly.go`, `internal/host/relocationcensus_test.go` (its body becomes `censusWithSharedFiles`, shared with N11's test), `internal/host/relocationinstall.go`, `internal/hostbox/reconcile_adapter.go`, `internal/provision/reconcile.go` (`routeFor` exported as `RouteFor`), `internal/provision/reconcile_test.go` (the renamed callers), `internal/registry/registry.go` (`relocating` is a hold status)

**Interfaces:**
- Consumes: `ReconcileAdapter.Install` (reconcile_adapter.go), `EmptyInstallationCensus.Initialize` and `CheckLocal`; `park.Local.RecordInventory`; `hostbox.WorkSource.SelectAt`, `RegistryHoldPolicy`; `ClaimRoleAssembly.PrepareState`; `registry.Upsert`, `IsHold`, `ReleaseHold`, `TimersFor`; `hostfiles.Restore`, `ReadPlatform`, `LoadWake`, `ImportWake`, `WakeItem`; `appconfig.RenderHeldUnder`, `HeldRender`; `release.MaterializeHeldUnder`, `ErrStageBlocked`, `HeldStageRequest`, `HeldStageDir`, `HeldStagedDir`, `LiveVersion`, `NewProofGate`; `writeHeldStageRequest`, `heldIdentityWork`, `HeldConfigIdentity`; `hostops.ReadRecord`; `provision.RecordKey`, `NestedDBPath`, `NestedSocket`, `NestedPaths`, `Record.DerivesPaths`, `HibernateOrDefault`; `instancekey.VerifyDelivered` (IK-1).
- Produces: `(ReconcileAdapter) ownedRow`, `MintHeld` (N4); `provision.RouteFor`; `registry.HoldStatuses["relocating"]`; `hostfiles.Present`; `relocationActionHeldConfig`, `relocationActionHeldRelease`, `relocationInstallJournal`, `relocationOpDir`, `relocationInstallPath`, `relocationRecord`, `relocationPolicy`, `relocationInstallPolicy`, `relocationInstallSource`, `(ClaimAssembly) relocationInstall`, `relocationVerifyLocal`, `relocationReceipt`; `RelocationAssemblyConfig.OptDir`; N11 in `claimDataCensus`; `RelocationEffects.Install`, `VerifyLocal`, `Receipt` set.

- [ ] **Step 1: Write the failing tests**

The install tests (`relocationinstall_linux_test.go`) start from a bootstrapped box (`claimCensusBox`): the real `EmptyInstallationCensus` with `claimGlobalSharedPaths`, the real `ReconcileAdapter` with `park.Local`, main's `ClaimRoleAssembly.PrepareState`, the flags on with `t.Setenv`, and the claim, record and P's files manifest as Task 8b's build left them (the build runs first, from the build fixture). They are Linux-only and run inside the sandbox.

New tests: `TestCensusInitializesWithAHeldStageRequest`, `TestRelocationInstallFromAnEmptyTargetThroughTheProductionCensus`, `TestRelocationInstallMaterializesTheInstanceDirectoryTyped`, `TestRelocationInstallKeepsThePublishedEnvByteForByte`, `TestRelocationInstallRemovesAStaleEnvForADeletedItem`, `TestNoRelocationFileNamesTheHostOutsideItsInstallation`, `TestRelocationInstallStagesThroughTheClaimPathWithClaimsOn`, `TestRelocationInstallStopsWhenTheLeaseIsLost`, `TestRelocationInstallRefusesAKeyChangedSinceThePin`, `TestRelocationEnsureLocalRefusesARetiredStamp`, `TestRelocationVerifyLocalReadsTheInstallBack`, `TestRelocationReceiptIsTheDurableJournal`, `TestRelocationInstallRecordsItsReceiptThroughParticipantStep`, `TestRelocationInstallPolicyIsTyped`, `TestMintHeldBindsTheRowToTheInstallStamp`, `TestPresentReadsTheEnvBack`, `TestPresentReadsTheManifestBack`, `TestRelocatingIsAHoldStatus`.

`internal/host/relocationheldstage_census_test.go` (new):

```go
//go:build unix

package host

import "testing"

// K25, N11: a relocation target whose stage is blocked leaves moves'
// held-stage request, keyed by its host, and root's pass leaves an ack
// beside it. Another host's empty installation still initialises on the
// box: the relay's two directories are census-opaque.
func TestCensusInitializesWithAHeldStageRequest(t *testing.T) {
	censusWithSharedFiles(t, "moves/held-stage", map[string]string{
		"moves/held-stage/other.example.json": `{"account":"acct","app":"app","host":"other.example","version":"v1","op":"op-1","box":"box"}`,
	})
	censusWithSharedFiles(t, "moves/held-staged", map[string]string{
		"moves/held-staged/other.example.json": `{"version":"v1","op":"op-1","at":"2026-10-07T00:00:00Z"}`,
	})
}
```

`internal/host/relocationinstall_linux_test.go` (new):

```go
//go:build linux

package host

import (
	"context"
	"crypto/ecdh"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
	execlease "github.com/carlosframework/platform/internal/hostexec"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/hostguard"
	"github.com/carlosframework/platform/internal/hostrelocate"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/instancekey"
	"github.com/carlosframework/platform/internal/park"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

const installEnv = "# the host's own env\nCARLOS_ADMIN_TOKEN=t0k3n\n  CARLOS_INSTANCE_KEY = q+/Zk3vJ0aW1Yx9sR7tUe2oPl4mN8bC6dF5gH0iJ1kA=\nAPP_MODE=prod"

// installFixture is a fresh spare at installed, after P's build: the
// production box layout (bootstrap), the real EmptyInstallationCensus with
// claimGlobalSharedPaths, the real ReconcileAdapter with park.Local, main's
// ClaimRoleAssembly.PrepareState, and the claim, record and P's files
// manifest as the build left them. The held config render and the held
// stage are seams that select their work exactly as production does.
type installFixture struct {
	*buildFixture
	r        ClaimRuntimeResources
	reg      *registry.Registry
	inv      *hostbox.StopInventoryDB
	actor    hostbox.Actor
	stageErr error // the held stage's answer; nil points live/<host> at the version
	renders  int
	configs  map[string]string // the rendered config's variables
}

func newInstallFixture(t *testing.T, platform map[string]string) *installFixture {
	t.Helper()
	ctx := t.Context()
	for _, k := range []string{"CARLOS_HOST_CLAIM", "CARLOS_MOVES_PHASE1", "CARLOS_REGION_HA"} {
		t.Setenv(k, "1")
	}
	r := claimCensusBox(t)
	if platform == nil {
		ws, _ := json.Marshal(hostfiles.WakeState{V: 1, Host: buildHost, NextDue: 1700000000, Timers: []hostfiles.WakeTimer{
			{Name: "nightly", Kind: "cron", Spec: "0 3 * * *", Path: "/jobs/nightly", NextAt: 1700000000, CreatedAt: 1690000000, Registration: "r1"},
			{Name: "hourly", Kind: "cron", Spec: "0 * * * *", Path: "/jobs/hourly", NextAt: 1700000100, CreatedAt: 1690000000, Registration: "r2"},
		}})
		platform = map[string]string{hostfiles.EnvItem: installEnv, hostfiles.WakeItem: string(ws)}
	}
	b := newBuildFixtureWith(t, buildOptions{Data: r.DataDir, Platform: platform, Files: map[string]string{"public/index.html": "<h1>shop</h1>", "uploads/a/b.png": "png-bytes"}})
	f := &installFixture{buildFixture: b, r: r, actor: hostbox.Actor{Box: "dst", Enrollment: strings.Repeat("a", 32), Region: "ie", Revision: 4}}
	// The record the claim's holder names: a hibernating instance that
	// derives its paths.
	if err := provision.CreateRecord(ctx, b.claims, provision.Record{Schema: 1, Host: buildHost, Slug: "shop", App: "app", Account: "acct", Region: "ie", Channel: "stable", CreatedAt: time.Date(2026, 10, 7, 1, 0, 0, 0, time.UTC)}); err != nil && !errors.Is(err, release.ErrCASConflict) {
		t.Fatal(err)
	}
	if err := b.build(); err != nil {
		t.Fatal(err)
	}
	o, err := hostclaim.Update(ctx, b.claims, b.obs, func(c *hostclaim.Claim) error {
		c.Op.Phase = hostclaim.PhaseInstalled
		c.Op.Intent["target_enrollment"] = f.actor.Enrollment
		c.Op.Journal["exec_ack.src"], c.Op.Journal["exec_ack.dst"] = `{"op":"rel-1"}`, `{"op":"rel-1"}`
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	b.obs = o
	if f.reg, err = registry.Open(filepath.Join(r.DataDir, "registry.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.reg.Close() })
	if f.inv, err = hostbox.OpenStopInventoryDB(filepath.Join(r.DataDir, ".hostclaims", "inventory.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.inv.Close() })
	launches, err := hostbox.OpenLaunchJournal(filepath.Join(r.DataDir, ".hostclaims", "launches.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { launches.Close() })
	census := &hostbox.EmptyInstallationCensus{Inventory: f.inv, Registry: f.reg, Launches: launches, Box: "dst", Enrollment: f.actor.Enrollment, DirectoryRevision: "4",
		Roots: map[string]string{"data": r.DataDir, "opt": r.OptDir, "units": r.UnitsDir}, SharedPaths: claimGlobalSharedPaths(r)}
	guard := b.a.Guard
	b.a.Reconcile = &hostbox.ReconcileAdapter{Registry: f.reg, Inventory: f.inv, Census: census, Box: "dst", Enrollment: f.actor.Enrollment, DirectoryRevision: "4",
		Reconciler: hostbox.Reconciler{Claims: b.claims, Guard: guard, Box: "dst", Region: "ie", Local: park.Local{Guard: guard, Claims: b.claims, DataDir: r.DataDir, Box: "dst"}}}
	b.a.Wake = &ClaimWakeAssembly{Roles: &ClaimRoleAssembly{Inventory: f.inv, Identity: handoverRecoveryIdentity(t, f.actor), ManagedRoots: map[string]string{"data": r.DataDir}}}
	b.a.stopLocal = func(context.Context) (claimStopLocal, error) {
		return claimStopLocal{Actor: f.actor, BootID: "boot", ControllerID: "ctl", PID: 100, ProcessStart: "5000"}, nil
	}
	b.cfg.Registry, b.cfg.OptDir = f.reg, r.OptDir
	b.cfg.Source.Guard, b.cfg.Source.Now = guard, time.Now
	b.cfg.render = f.render
	b.cfg.materialize = f.materialize
	return f
}

// render stands for appconfig.RenderHeldUnder: it selects its work with
// the merged versions, as production does, and writes the held config in
// the host's instance directory through that work.
func (f *installFixture) render(ctx context.Context, _ release.Store, _ *ecdh.PrivateKey, dataDir string, rt registry.Route, op, box string, work func(appconfig.HeldRender) (hostwrite.Work, error)) (appconfig.HeldRender, error) {
	f.renders++
	pre := appconfig.HeldRender{BundleETags: map[string]string{"default": "d1", "environment": "e1"}, OverlayETag: "o1"}
	w, err := work(pre)
	if err != nil {
		return appconfig.HeldRender{}, err
	}
	if rt.Status != "relocating" || rt.HoldOp != op || box != "dst" {
		return appconfig.HeldRender{}, appconfig.ErrNotHeld
	}
	var body strings.Builder
	for k, v := range f.configs {
		body.WriteString(k + "=" + v + "\n")
	}
	path := filepath.Join(provision.InstanceDir(dataDir, rt.Host), "config.env")
	if err := w.With(ctx, hostwrite.Identity{}, func() error { return os.WriteFile(path, []byte(body.String()), 0o600) }); err != nil {
		return appconfig.HeldRender{}, err
	}
	sum := sha256.Sum256([]byte(body.String()))
	pre.Path, pre.SHA256 = path, hex.EncodeToString(sum[:])
	return pre, nil
}

// materialize stands for release.MaterializeHeldUnder: blocked (the edge
// unit cannot write the version store) or, through its work, live/<host>
// pointed at the pinned version.
func (f *installFixture) materialize(ctx context.Context, _ release.Store, optDir string, rt registry.Route, version string, _ *release.ProofGate, work hostwrite.Work, _ func(func() error) error) (*release.Manifest, error) {
	if f.stageErr != nil {
		return nil, f.stageErr
	}
	return &release.Manifest{}, work.With(ctx, hostwrite.Identity{Release: version}, func() error { return f.publishLive(rt.Account, rt.App, version) })
}

func (f *installFixture) publishLive(acct, app, version string) error {
	// The box's version store already holds the release (bootstrap staged
	// it); a fresh store gets a directory for it.
	target := release.VersionPath(f.r.OptDir, acct, version, app)
	if _, err := os.Lstat(target); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(target, 0o755); err != nil {
			return err
		}
	}
	link := release.LiveLink(f.r.OptDir, buildHost)
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		return err
	}
	_ = os.Remove(link)
	return os.Symlink(target, link)
}

func (f *installFixture) install() (hostclaim.LocalInstall, error) {
	return f.a.relocationInstall(f.cfg)(f.t.Context(), f.read())
}

func (f *installFixture) read() hostclaim.Observed {
	f.t.Helper()
	o, err := hostclaim.Read(f.t.Context(), f.claims, buildHost)
	if err != nil {
		f.t.Fatal(err)
	}
	return o
}

func (f *installFixture) paths() relocationPaths {
	return relocationPathsFor(f.r.DataDir, registry.Route{Host: buildHost, DBPath: provision.NestedDBPath(f.r.DataDir, buildHost), Socket: provision.NestedSocket(buildHost)})
}

func (f *installFixture) effects() *RelocationEffects {
	return &RelocationEffects{Install: f.a.relocationInstall(f.cfg), VerifyLocal: f.a.relocationVerifyLocal(f.cfg), Receipt: f.a.relocationReceipt(f.cfg)}
}

// Findings 3 and 5, Review Focus 2: from an empty target, the install mints
// the held row first (the census initialises), makes the instance
// directory through main's PrepareState, restores files and env into the
// nested paths, imports the wake state (timers owned by the row), renders
// the held config and stages the pinned release, with the flags on.
func TestRelocationInstallFromAnEmptyTargetThroughTheProductionCensus(t *testing.T) {
	f := newInstallFixture(t, nil)
	ctx := t.Context()
	l, err := f.install()
	if err != nil {
		t.Fatal(err)
	}
	stamp := f.obs.Claim.Holder.Stamp
	row, err := f.reg.Get(buildHost)
	if err != nil || row == nil {
		t.Fatalf("row: %v", err)
	}
	if row.Status != "relocating" || row.HoldOp != "rel-1" || row.DBPath != provision.NestedDBPath(f.r.DataDir, buildHost) || row.ClaimOwnership.ClaimStamp != stamp {
		t.Fatalf("row %+v", row)
	}
	timers, err := f.reg.TimersFor(buildHost)
	if err != nil || len(timers) != 2 {
		t.Fatalf("timers %+v %v", timers, err)
	}
	for _, tm := range timers {
		if tm.ClaimOwner != row.ClaimOwnership.ClaimOwner {
			t.Fatalf("timer %s is not owned by the row: %+v", tm.Name, tm)
		}
	}
	p := f.paths()
	for rel, want := range map[string]string{"public/index.html": "<h1>shop</h1>", "uploads/a/b.png": "png-bytes"} {
		got, err := os.ReadFile(filepath.Join(p.FilesDir, filepath.FromSlash(rel)))
		if err != nil || string(got) != want {
			t.Fatalf("%s: %q %v", rel, got, err)
		}
	}
	if env, err := os.ReadFile(p.EnvPath); err != nil || string(env) != installEnv {
		t.Fatalf("env %q %v", env, err)
	}
	if live, err := release.LiveVersion(f.r.OptDir, buildHost); err != nil || live != "v1" {
		t.Fatalf("live %q %v", live, err)
	}
	path, _ := relocationInstallPath(f.r.DataDir, "rel-1")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	if l.Box != "dst" || l.Enrollment != f.actor.Enrollment || l.InstallStamp != stamp || l.JournalSHA256 != hex.EncodeToString(sum[:]) || l.FilesManifestVersion != 0 {
		t.Fatalf("receipt %+v", l)
	}
	again, err := f.install()
	if err != nil || again != l {
		t.Fatalf("a second install: %+v %v", again, err)
	}
	if ok, err := f.a.relocationVerifyLocal(f.cfg)(ctx, f.read(), l); err != nil || !ok {
		t.Fatalf("verify: %v %v", ok, err)
	}
}

// Rev 3 finding 3, ruling 57: the instance directory is main's typed path
// entry, intended then materialized with its device and inode, so the
// probe's own PrepareState accepts it as its own.
func TestRelocationInstallMaterializesTheInstanceDirectoryTyped(t *testing.T) {
	f := newInstallFixture(t, nil)
	if _, err := f.install(); err != nil {
		t.Fatal(err)
	}
	h := f.read().Claim.Holder
	in, err := f.inv.ReadInstallation(t.Context(), buildHost, h.Incarnation, h.Stamp)
	if err != nil {
		t.Fatal(err)
	}
	dir := provision.InstanceDir(f.r.DataDir, buildHost)
	rel, _ := filepath.Rel(f.r.DataDir, dir)
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range in.Entries {
		if e.Kind == "path" && e.ManagedRoot == "data" && e.RelativePath == rel {
			found = e.Materialization == "materialized" && e.Inode == inodeOf(t, info)
		}
	}
	if !found {
		t.Fatalf("no materialized path entry for %s: %+v", rel, in.Entries)
	}
	// The probe's own PrepareState finds it as its own.
	work, err := relocationInstallSource(f.cfg.Source, f.reg).SelectAt(t.Context(), buildHost, relocationActionInstall, hostguard.Captured{Incarnation: h.Incarnation, Stamp: h.Stamp})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.a.Wake.Roles.PrepareState(t.Context(), f.read(), work, ClaimLaunchInputs{DBPath: provision.NestedDBPath(f.r.DataDir, buildHost)}); err != nil {
		t.Fatalf("PrepareState refused the install's directory: %v", err)
	}
}

// O3: the env file is P's EnvItem byte for byte, its comments, spacing and
// unterminated last line included; nothing is minted.
func TestRelocationInstallKeepsThePublishedEnvByteForByte(t *testing.T) {
	f := newInstallFixture(t, nil)
	if _, err := f.install(); err != nil {
		t.Fatal(err)
	}
	p := f.paths()
	if env, err := os.ReadFile(p.EnvPath); err != nil || string(env) != installEnv {
		t.Fatalf("env %q %v", env, err)
	}
	if _, err := os.Stat(filepath.Join(p.FilesDir, hostrelocate.InstanceKeyPath)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an instance key was minted: %v", err)
	}
}

// Astra round 3 finding 5: a deleted EnvItem is no env file. A repeated
// install (a crash before its journal) removes a stray env file at the
// path and writes none.
func TestRelocationInstallRemovesAStaleEnvForADeletedItem(t *testing.T) {
	f := newInstallFixture(t, map[string]string{})
	o := f.read()
	key := hostfiles.ManifestKey(o.Claim.Holder.Location + "/files/p1/")
	raw, etag, err := f.files.Get(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	var m hostfiles.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	m.Platform[hostfiles.EnvItem] = hostfiles.Entry{Deleted: true, Seq: 4}
	raw, _ = json.Marshal(m)
	if _, err := f.files.Store.Put(t.Context(), key, raw, etag); err != nil {
		t.Fatal(err)
	}
	if _, err := f.install(); err != nil {
		t.Fatal(err)
	}
	p := f.paths()
	if _, err := os.Stat(p.EnvPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an env file was written for a deleted item: %v", err)
	}
	// A crash before the journal, and an env file at the path meanwhile.
	journal, _ := relocationInstallPath(f.r.DataDir, "rel-1")
	if err := os.Remove(journal); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.EnvPath, []byte("STALE=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.install(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p.EnvPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a stale env survived a deleted item: %v", err)
	}
}

// Ruling 44 and K25: nothing region HA leaves under the data root names the
// host outside the host's own installation, except main's own shared paths
// and moves' held-stage relay (census-opaque, N11). The build's scratch
// left by a crash is removed by the install.
func TestNoRelocationFileNamesTheHostOutsideItsInstallation(t *testing.T) {
	f := newInstallFixture(t, nil)
	scratch := filepath.Join(f.cfg.WorkDir, "rel-1", buildHost+".db")
	if err := os.MkdirAll(filepath.Dir(scratch), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(scratch, []byte("left by a crash"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.stageErr = release.ErrStageBlocked
	if _, err := f.install(); !errors.Is(err, hostrelocate.ErrNotYet) {
		t.Fatalf("blocked stage: %v", err)
	}
	f.stageErr = nil
	if _, err := f.install(); err != nil {
		t.Fatal(err)
	}
	inst := provision.InstanceDir(f.r.DataDir, buildHost)
	allowed := []string{inst, filepath.Join(f.r.DataDir, "hostguard"), filepath.Join(f.r.DataDir, ".hostexec"), filepath.Join(f.r.DataDir, ".hostclaims"),
		release.HeldStageDir(f.r.DataDir), release.HeldStagedDir(f.r.DataDir)}
	err := filepath.WalkDir(f.r.DataDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !strings.Contains(path, buildHost) {
			return err
		}
		for _, a := range allowed {
			if path == a || strings.HasPrefix(path, a+string(filepath.Separator)) {
				return nil
			}
		}
		t.Errorf("%s names the host outside its installation", path)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ops, err := os.ReadDir(filepath.Join(f.r.DataDir, "relocate", "ops", "rel-1"))
	if err != nil || len(ops) != 1 || ops[0].Name() != "install.json" {
		t.Fatalf("relocate/ops/rel-1: %v %v", ops, err)
	}
	if _, err := os.Stat(scratch); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the build's scratch survived the install: %v", err)
	}
}

// Finding 5, M3: MaterializeHeld is never called; a blocked stage leaves
// root's relay request at install_release (never the route's version) and
// the receipt waits for live/<host>.
func TestRelocationInstallStagesThroughTheClaimPathWithClaimsOn(t *testing.T) {
	f := newInstallFixture(t, nil)
	f.stageErr = release.ErrStageBlocked
	if _, err := f.install(); !errors.Is(err, hostrelocate.ErrNotYet) {
		t.Fatalf("got %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(release.HeldStageDir(f.r.DataDir), buildHost+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var req release.HeldStageRequest
	if err := json.Unmarshal(raw, &req); err != nil || req.Version != "v1" || req.Op != "rel-1" || req.Box != "dst" || req.Host != buildHost || req.App != "app" {
		t.Fatalf("request %+v %v", req, err)
	}
	if _, ok, _ := f.a.relocationReceipt(f.cfg)(t.Context(), f.read()); ok {
		t.Fatal("a receipt before the release is live")
	}
	// Root's pass serves the request.
	if err := f.publishLive("acct", "app", "v1"); err != nil {
		t.Fatal(err)
	}
	if l, err := f.install(); err != nil || l.InstallStamp == 0 {
		t.Fatalf("after the stage: %+v %v", l, err)
	}
}

// Finding 10: every install write runs main's Local first. With the
// execution lease lost after the install work and before the render, the
// held-config selection refuses: no config, no request, no journal, and
// the claim is not written.
func TestRelocationInstallStopsWhenTheLeaseIsLost(t *testing.T) {
	f := newInstallFixture(t, nil)
	f.cfg.render = func(ctx context.Context, s release.Store, k *ecdh.PrivateKey, d string, rt registry.Route, op, box string, work func(appconfig.HeldRender) (hostwrite.Work, error)) (appconfig.HeldRender, error) {
		f.localErr = execlease.ErrLost
		return f.render(ctx, s, k, d, rt, op, box, work)
	}
	before := f.read()
	if _, err := f.install(); !errors.Is(err, execlease.ErrLost) {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(filepath.Join(provision.InstanceDir(f.r.DataDir, buildHost), "config.env")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a config was written: %v", err)
	}
	if _, err := os.Stat(filepath.Join(release.HeldStageDir(f.r.DataDir), buildHost+".json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a stage request was written: %v", err)
	}
	if _, ok, _ := f.a.relocationReceipt(f.cfg)(t.Context(), f.read()); ok {
		t.Fatal("a journal was written")
	}
	// park's RecordInventory wrote the claim's inventory once, before; the
	// lost lease wrote nothing more.
	after := f.read()
	if after.Claim.Gen != before.Claim.Gen+1 || after.Claim.Inventory["dst"].Layout != "nested" {
		t.Fatalf("the claim moved: gen %d -> %d", before.Claim.Gen, after.Claim.Gen)
	}
}

// O3' (instance-key plan rev 3): when the pin carries the key by an
// adoption record, a configuration that no longer delivers that key
// refuses the install before anything launches.
func TestRelocationInstallRefusesAKeyChangedSinceThePin(t *testing.T) {
	const configured = "configured-key"
	for _, tc := range []struct {
		name   string
		config string
		want   error
	}{
		{"the configured key the pin names", configured, nil},
		{"a key changed since the pin", "another-key", hostrelocate.ErrRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newInstallFixture(t, map[string]string{hostfiles.EnvItem: "CARLOS_ADMIN_TOKEN=t\n"})
			f.configs = map[string]string{"CARLOS_INSTANCE_KEY": tc.config}
			repinWithKey(t, f.buildFixture, &hostrelocate.KeyPin{Source: instancekey.SourceConfig, SHA256: instancekey.Digest(configured)})
			_, err := f.install()
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if tc.want != nil {
				if _, ok, _ := f.a.relocationReceipt(f.cfg)(t.Context(), f.read()); ok {
					t.Fatal("a refused key left a receipt")
				}
			}
		})
	}
}

// repinWithKey rewrites the fixture's pin object with an instance key pin
// and journals its new digest, as the pinner would have.
func repinWithKey(t *testing.T, f *buildFixture, key *hostrelocate.KeyPin) {
	t.Helper()
	ctx := t.Context()
	o, err := hostclaim.Read(ctx, f.claims, buildHost)
	if err != nil {
		t.Fatal(err)
	}
	var ref hostclaim.RecoveryPin
	if err := json.Unmarshal([]byte(o.Claim.Op.Journal["pin"]), &ref); err != nil {
		t.Fatal(err)
	}
	pin, err := hostrelocate.ReadPin(ctx, f.claims, ref)
	if err != nil {
		t.Fatal(err)
	}
	pin.InstanceKey = key
	raw, _ := json.Marshal(pin)
	ref.Key += ".keyed"
	if _, err := f.claims.Put(ctx, ref.Key, raw, ""); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	ref.SHA256 = hex.EncodeToString(sum[:])
	refRaw, _ := json.Marshal(ref)
	if f.obs, err = hostclaim.Update(ctx, f.claims, o, func(c *hostclaim.Claim) error { c.Op.Journal["pin"] = string(refRaw); return nil }); err != nil {
		t.Fatal(err)
	}
}

// Ruling 52 and finding 13: a damaged install is repaired under its active
// stamp, in installed and in probing before P; a retired stamp refuses and
// is never reactivated.
func TestRelocationEnsureLocalRefusesARetiredStamp(t *testing.T) {
	f := newInstallFixture(t, nil)
	ctx := t.Context()
	l, err := f.install()
	if err != nil {
		t.Fatal(err)
	}
	receipt, _ := json.Marshal(l)
	if f.obs, err = hostclaim.Update(ctx, f.claims, f.read(), func(c *hostclaim.Claim) error { c.Op.Journal["local_install"] = string(receipt); return nil }); err != nil {
		t.Fatal(err)
	}
	e := f.effects()
	file := filepath.Join(f.paths().FilesDir, "public", "index.html")
	for _, phase := range []string{hostclaim.PhaseInstalled, hostclaim.PhaseRelocatingProbing} {
		o, err := hostclaim.Update(ctx, f.claims, f.read(), func(c *hostclaim.Claim) error { c.Op.Phase = phase; return nil })
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
		if err := e.EnsureLocal(ctx, o); err != nil {
			t.Fatalf("%s: %v", phase, err)
		}
		if got, err := os.ReadFile(file); err != nil || string(got) != "<h1>shop</h1>" {
			t.Fatalf("%s: not restored: %q %v", phase, got, err)
		}
	}
	if err := f.a.Guard.RetireInstallation(ctx, buildHost, func(*hostclaim.Claim) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := e.EnsureLocal(ctx, f.read()); !errors.Is(err, hostrelocate.ErrRefused) {
		t.Fatalf("a retired stamp was repaired: %v", err)
	}
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a retired stamp's install was written: %v", err)
	}
	if c, err := hostguard.Capture(f.a.Guard.DataDir, buildHost); err == nil && c.Stamp == l.InstallStamp {
		t.Fatalf("the retired stamp was reactivated: %+v", c)
	}
}

func TestRelocationVerifyLocalReadsTheInstallBack(t *testing.T) {
	f := newInstallFixture(t, nil)
	ctx := t.Context()
	l, err := f.install()
	if err != nil {
		t.Fatal(err)
	}
	verify := f.a.relocationVerifyLocal(f.cfg)
	if ok, err := verify(ctx, f.read(), l); err != nil || !ok {
		t.Fatalf("after the install: %v %v", ok, err)
	}
	other := l
	other.InstallStamp++
	if ok, err := verify(ctx, f.read(), other); err != nil || ok {
		t.Fatalf("another receipt verified: %v %v", ok, err)
	}
	if err := os.Remove(filepath.Join(f.paths().FilesDir, "uploads", "a", "b.png")); err != nil {
		t.Fatal(err)
	}
	if ok, err := verify(ctx, f.read(), l); err != nil || ok {
		t.Fatalf("a missing file verified: %v %v", ok, err)
	}
}

func TestRelocationReceiptIsTheDurableJournal(t *testing.T) {
	f := newInstallFixture(t, nil)
	ctx := t.Context()
	receipt := f.a.relocationReceipt(f.cfg)
	if _, ok, err := receipt(ctx, f.read()); ok || err != nil {
		t.Fatalf("a receipt before the install: %v %v", ok, err)
	}
	l, err := f.install()
	if err != nil {
		t.Fatal(err)
	}
	if got, ok, err := receipt(ctx, f.read()); err != nil || !ok || got != l {
		t.Fatalf("receipt %+v %v %v", got, ok, err)
	}
	path, _ := relocationInstallPath(f.r.DataDir, "rel-1")
	if err := os.WriteFile(path, []byte(`{"v":1,"host":"`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := receipt(ctx, f.read()); ok || err != nil {
		t.Fatalf("a damaged journal: %v %v", ok, err)
	}
}

// Rev 3 finding 2, ruling 62: Participant.Step over the real effects
// records local_install on the first pass (the install wrote the claim's
// inventory, so the receipt is recorded on a fresh read), then enters
// probing on the next, with no conflict loop.
func TestRelocationInstallRecordsItsReceiptThroughParticipantStep(t *testing.T) {
	f := newInstallFixture(t, nil)
	e := f.effects()
	e.Participation = func(context.Context, hostclaim.Observed) (execlease.State, error) {
		return execlease.State{Binding: execlease.Binding{Host: buildHost, Incarnation: f.obs.Claim.Holder.Incarnation, Op: "rel-1"}}, nil
	}
	p := hostrelocate.Participant{Claims: f.claims, Box: "dst", Enrollment: f.actor.Enrollment, Effects: e, Now: time.Now}
	o, err := p.Step(t.Context(), buildHost)
	if err != nil || o.Claim.Op.Journal["local_install"] == "" || o.Claim.Op.Phase != hostclaim.PhaseInstalled {
		t.Fatalf("first pass: %v %+v", err, o.Claim.Op.Journal)
	}
	o, err = p.Step(t.Context(), buildHost)
	if err != nil {
		t.Fatalf("second pass: %v", err)
	}
	if o.Claim.Op.Phase != hostclaim.PhaseRelocatingProbing {
		t.Fatalf("second pass: %s", o.Claim.Op.Phase)
	}
}

func inodeOf(t *testing.T, info os.FileInfo) uint64 {
	t.Helper()
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatal("no stat")
	}
	return st.Ino
}
```

`internal/host/relocationinstall_test.go` (new):

```go
package host

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostguard"
	"github.com/carlosframework/platform/internal/hostwrite"
)

// Finding 10, ruling 46: the install policy admits only the install
// actions of this box's relocating op at installed or probing before P,
// at the install stamp, with no other op's hold, and refuses a stale
// capture.
func TestRelocationInstallPolicyIsTyped(t *testing.T) {
	hold := ""
	held := func(context.Context, string) (string, error) { return hold, nil }
	policy := relocationInstallPolicy(held, relocationPolicy("dst"))
	c := &hostclaim.Claim{Host: "shop.example", Holder: &hostclaim.Holder{Incarnation: "inc", Stamp: 9},
		Op: hostclaim.Op{Kind: hostclaim.KindRelocating, ID: "op1", Phase: hostclaim.PhaseInstalled, Exec: "dst", Participants: []string{"src", "dst"}, Journal: map[string]string{"install_stamp": "9", "prepared": "P1"}}}
	sel := hostbox.Selection{Host: "shop.example", Action: relocationActionInstall, Box: "dst", Op: "op1", Captured: hostguard.Captured{Incarnation: "inc", Stamp: 9}}
	for _, action := range []string{relocationActionInstall, relocationActionHeldConfig, relocationActionHeldRelease} {
		s := sel
		s.Action = action
		if err := policy(context.Background(), c, s, hostwrite.Identity{}); err != nil {
			t.Fatalf("%s: %v", action, err)
		}
	}
	hold = "op1"
	if err := policy(context.Background(), c, sel, hostwrite.Identity{}); err != nil {
		t.Fatalf("its own hold: %v", err)
	}
	for name, tweak := range map[string]func(*hostclaim.Claim, *hostbox.Selection){
		"a probe action":   func(_ *hostclaim.Claim, s *hostbox.Selection) { s.Action = "probe" },
		"installing":       func(c *hostclaim.Claim, _ *hostbox.Selection) { c.Op.Phase = hostclaim.PhaseInstalling },
		"P opened":         func(c *hostclaim.Claim, _ *hostbox.Selection) { c.Op.Journal["prepared_opened"] = "P1" },
		"another executor": func(c *hostclaim.Claim, _ *hostbox.Selection) { c.Op.Exec = "src" },
		"a stale capture":  func(_ *hostclaim.Claim, s *hostbox.Selection) { s.Captured.Stamp = 8 },
		"lost":             func(c *hostclaim.Claim, _ *hostbox.Selection) { c.Lost = []string{"dst"} },
		"not a participant": func(c *hostclaim.Claim, _ *hostbox.Selection) {
			c.Op.Participants = []string{"src"}
		},
		"stuck": func(c *hostclaim.Claim, _ *hostbox.Selection) { c.Op.Journal["stuck"] = "x" },
	} {
		raw, _ := json.Marshal(c)
		var copy hostclaim.Claim
		_ = json.Unmarshal(raw, &copy)
		s := sel
		tweak(&copy, &s)
		if err := policy(context.Background(), &copy, s, hostwrite.Identity{}); err == nil {
			t.Fatalf("%s: admitted", name)
		}
	}
	hold = "another-op"
	if err := policy(context.Background(), c, sel, hostwrite.Identity{}); err == nil {
		t.Fatal("another op's hold admitted")
	}
}
```

`internal/hostbox/reconcile_adapter_mint_test.go` (new):

```go
//go:build unix

package hostbox

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostguard"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// N4: a relocation target's held row is minted through the same typed
// inventory as reconcile's own (ownedRow): on an empty installation the
// census initialises, the route entry is recorded and materialized, and
// the row is held by the op with its ClaimOwnership bound to the captured
// stamp. A second call is idempotent. Another incarnation and a flat route
// refuse with ErrChanged; a host-named file under the data root refuses
// with ErrTypedInventory before any row is written.
func TestMintHeldBindsTheRowToTheInstallStamp(t *testing.T) {
	type mint struct {
		f        admissionFixture
		reg      *registry.Registry
		inv      *StopInventoryDB
		adapter  ReconcileAdapter
		rec      provision.ClaimRecord
		captured hostguard.Captured
	}
	setup := func(t *testing.T) mint {
		t.Helper()
		f := newAdmissionFixture(t, false)
		reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { reg.Close() })
		inv, err := OpenStopInventoryDB(filepath.Join(t.TempDir(), "inventory.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { inv.Close() })
		launches, err := OpenLaunchJournal(filepath.Join(t.TempDir(), "launches.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { launches.Close() })
		census := &EmptyInstallationCensus{Inventory: inv, Registry: reg, Launches: launches, Box: "box", Enrollment: "en", DirectoryRevision: "1",
			Roots: map[string]string{"data": f.data, "opt": t.TempDir(), "units": t.TempDir()}, SharedPaths: map[string][]string{"data": {"hostguard"}}}
		adapter := ReconcileAdapter{Registry: reg, Inventory: inv, Census: census, Box: "box", Enrollment: "en", DirectoryRevision: "1",
			Reconciler: Reconciler{Claims: f.store, Box: "box", Region: "ie", Guard: hostguard.Guard{DataDir: f.data, LockDir: t.TempDir(), Claims: hostguard.StoreReader{Store: f.store}}}}
		record := provision.Record{Schema: 1, Host: f.host, Slug: "shop", App: "app", Account: f.account, Region: "ie", Channel: "stable", CreatedAt: time.Date(2026, 10, 7, 0, 0, 0, 0, time.UTC)}
		rec := provision.ClaimRecord{Host: f.host, Key: f.key, Family: "instance", Account: f.account, App: "app", CreatedAt: record.CreatedAt, Value: record,
			Route: provision.RouteFor(record, f.data, "", true)}
		return mint{f: f, reg: reg, inv: inv, adapter: adapter, rec: rec, captured: hostguard.Captured{Incarnation: f.holder.Incarnation, Stamp: f.holder.Stamp}}
	}
	ctx := t.Context()
	t.Run("from an empty installation", func(t *testing.T) {
		m := setup(t)
		if err := m.adapter.MintHeld(ctx, m.rec, m.captured, "relocating", "op-1"); err != nil {
			t.Fatal(err)
		}
		row, err := m.reg.Get(m.f.host)
		if err != nil || row == nil {
			t.Fatalf("row: %+v %v", row, err)
		}
		sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%d\x00%s", m.f.host, m.captured.Incarnation, m.captured.Stamp, "box")))
		if row.Status != "relocating" || row.HoldOp != "op-1" || row.ClaimOwnership.ClaimStamp != m.captured.Stamp || row.ClaimOwnership.ClaimOwner != hex.EncodeToString(sum[:]) ||
			row.ClaimOwnership.ClaimIncarnation != m.captured.Incarnation || !provision.NestedPaths(m.f.data, *row) {
			t.Fatalf("row %+v", row)
		}
		in, err := m.inv.ReadInstallation(ctx, m.f.host, m.captured.Incarnation, m.captured.Stamp)
		if err != nil || !in.Complete {
			t.Fatalf("inventory: %+v %v", in, err)
		}
		materialized := 0
		for _, e := range in.Entries {
			if e.Kind == "route" && e.RelativePath == m.f.host && e.Materialization == "materialized" && e.RowIdentity == row.ClaimOwnership.ClaimRowID {
				materialized++
			}
		}
		if materialized != 1 {
			t.Fatalf("route entries: %+v", in.Entries)
		}
		if err := m.adapter.MintHeld(ctx, m.rec, m.captured, "relocating", "op-1"); err != nil {
			t.Fatalf("a second mint: %v", err)
		}
		again, err := m.reg.Get(m.f.host)
		if err != nil || *again != *row {
			t.Fatalf("the second mint changed the row: %+v %v", again, err)
		}
		if err := m.adapter.MintHeld(ctx, m.rec, m.captured, "relocating", "op-2"); !errors.Is(err, registry.ErrClaimOwnership) {
			t.Fatalf("another op's mint over a held row: %v", err)
		}
	})
	t.Run("another incarnation", func(t *testing.T) {
		m := setup(t)
		m.captured.Incarnation = "other"
		if err := m.adapter.MintHeld(ctx, m.rec, m.captured, "relocating", "op-1"); !errors.Is(err, ErrChanged) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("a flat route", func(t *testing.T) {
		m := setup(t)
		m.rec.Route = provision.RouteFor(m.rec.Value.(provision.Record), m.f.data, "", false)
		if err := m.adapter.MintHeld(ctx, m.rec, m.captured, "relocating", "op-1"); !errors.Is(err, ErrChanged) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("not a hold status", func(t *testing.T) {
		m := setup(t)
		if err := m.adapter.MintHeld(ctx, m.rec, m.captured, "ready", "op-1"); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("a host-named file under the data root", func(t *testing.T) {
		m := setup(t)
		if err := os.WriteFile(filepath.Join(m.f.data, m.f.host+".env"), []byte("X=1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := m.adapter.MintHeld(ctx, m.rec, m.captured, "relocating", "op-1"); !errors.Is(err, ErrTypedInventory) {
			t.Fatalf("got %v", err)
		}
		if row, err := m.reg.Get(m.f.host); err != nil || row != nil {
			t.Fatalf("a row was written: %+v %v", row, err)
		}
	})
}
```

`internal/hostfiles/present_test.go` (new):

```go
package hostfiles

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

// Astra round 2 finding 9: after a good install, a truncated env, another
// key, a directory or a symlink in its place is not present; a deleted
// entry wants no env file.
func TestPresentReadsTheEnvBack(t *testing.T) {
	env := []byte("CARLOS_ADMIN_TOKEN=t\nCARLOS_INSTANCE_KEY=k1\n")
	sum := sha256.Sum256(env)
	m := Manifest{V: ManifestVersion, Entries: map[string]Entry{}, Platform: map[string]Entry{EnvItem: {Object: "o", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(env)), Seq: 1}}}
	for name, tc := range map[string]struct {
		make func(path string) error
		want bool
	}{
		"the published bytes": {func(p string) error { return os.WriteFile(p, env, 0o600) }, true},
		"truncated":           {func(p string) error { return os.WriteFile(p, env[:10], 0o600) }, false},
		"another key, same size": {func(p string) error {
			other := append([]byte(nil), env...)
			other[len(other)-2] = '2'
			return os.WriteFile(p, other, 0o600)
		}, false},
		"a directory": {func(p string) error { return os.Mkdir(p, 0o700) }, false},
		"a symlink to the bytes": {func(p string) error {
			real := p + ".real"
			if err := os.WriteFile(real, env, 0o600); err != nil {
				return err
			}
			return os.Symlink(real, p)
		}, false},
		"absent": {func(string) error { return nil }, false},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "shop.example.env")
			if err := tc.make(path); err != nil {
				t.Fatal(err)
			}
			if ok, err := Present(t.TempDir(), path, m); err != nil || ok != tc.want {
				t.Fatalf("Present = %v, %v; want %v", ok, err, tc.want)
			}
		})
	}
	deleted := m
	deleted.Platform = map[string]Entry{EnvItem: {Deleted: true, Seq: 2}}
	dir := t.TempDir()
	path := filepath.Join(dir, "shop.example.env")
	if ok, err := Present(dir, path, deleted); err != nil || !ok {
		t.Fatalf("a deleted entry with no env file: %v %v", ok, err)
	}
	if err := os.WriteFile(path, env, 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, _ := Present(dir, path, deleted); ok {
		t.Fatal("a deleted entry accepted an env file")
	}
}

// Ruling 52: Present reads every live entry back at its size and digest;
// deleted, torn and skipped entries are not looked for; a missing, short,
// changed or non-regular file is not present; extra files are not checked.
func TestPresentReadsTheManifestBack(t *testing.T) {
	entry := func(body string) Entry {
		sum := sha256.Sum256([]byte(body))
		return Entry{Object: "o", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(body)), Seq: 1}
	}
	m := Manifest{V: ManifestVersion, Platform: map[string]Entry{}, Entries: map[string]Entry{
		"public/a.txt": entry("alpha"),
		"b/c/d.bin":    entry("delta"),
		"gone.txt":     {Deleted: true, Seq: 2},
		"torn.db":      {Torn: true, Seq: 2},
		"skipped/big":  {Skipped: "too large", Seq: 2},
	}}
	write := func(t *testing.T, dir string, files map[string]string) {
		t.Helper()
		for rel, body := range files {
			p := filepath.Join(dir, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	env := filepath.Join(t.TempDir(), "shop.example.env") // no EnvItem: absence wanted
	for name, tc := range map[string]struct {
		files  map[string]string
		mutate func(t *testing.T, dir string)
		want   bool
	}{
		"every live entry":         {map[string]string{"public/a.txt": "alpha", "b/c/d.bin": "delta"}, nil, true},
		"plus files the app wrote": {map[string]string{"public/a.txt": "alpha", "b/c/d.bin": "delta", "extra": "x"}, nil, true},
		"one missing":              {map[string]string{"public/a.txt": "alpha"}, nil, false},
		"one short":                {map[string]string{"public/a.txt": "alph", "b/c/d.bin": "delta"}, nil, false},
		"same size, other bytes":   {map[string]string{"public/a.txt": "alphA", "b/c/d.bin": "delta"}, nil, false},
		"a directory in its place": {map[string]string{"b/c/d.bin": "delta"}, func(t *testing.T, dir string) {
			if err := os.MkdirAll(filepath.Join(dir, "public", "a.txt"), 0o700); err != nil {
				t.Fatal(err)
			}
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, tc.files)
			if tc.mutate != nil {
				tc.mutate(t, dir)
			}
			if ok, err := Present(dir, env, m); err != nil || ok != tc.want {
				t.Fatalf("Present = %v, %v; want %v", ok, err, tc.want)
			}
		})
	}
	dir := t.TempDir()
	write(t, dir, map[string]string{"public/a.txt": "alpha", "b/c/d.bin": "delta"})
	if err := os.WriteFile(env, []byte("X=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, err := Present(dir, env, m); err != nil || ok {
		t.Fatalf("an env file with no EnvItem was accepted: %v %v", ok, err)
	}
}
```

`internal/registry/relocating_test.go` (new):

```go
package registry

import (
	"path/filepath"
	"testing"
)

// Region HA ruling 31: "relocating" is a hold status. The edge never
// serves it and ticks refuse it (IsHold); SetHold accepts it; the hold is
// released only under its own op.
func TestRelocatingIsAHoldStatus(t *testing.T) {
	if !IsHold("relocating") {
		t.Fatal("relocating is not a hold")
	}
	reg, err := Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	if err := reg.Upsert(Route{Host: "shop.example", Status: "ready", Socket: "/run/shop.sock"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetHold("shop.example", "relocating", "op-1"); err != nil {
		t.Fatal(err)
	}
	if changed, err := reg.ReleaseHold("shop.example", "op-2"); err != nil || changed {
		t.Fatalf("another op released the hold: %v %v", changed, err)
	}
	row, err := reg.Get("shop.example")
	if err != nil || row.Status != "relocating" || row.HoldOp != "op-1" {
		t.Fatalf("row %+v %v", row, err)
	}
	if changed, err := reg.ReleaseHold("shop.example", "op-1"); err != nil || !changed {
		t.Fatalf("its own op did not release the hold: %v %v", changed, err)
	}
	if row, _ := reg.Get("shop.example"); row.Status != "ready" || row.HoldOp != "" {
		t.Fatalf("after release: %+v", row)
	}
}
```

`internal/host/relocationcensus_test.go`:

```diff
--- a/internal/host/relocationcensus_test.go
+++ b/internal/host/relocationcensus_test.go
@@ -21,6 +21,20 @@ import (
 // the directory as the claim classifies its own journals); without the
 // classification the same tree refuses, which is the defect.
 func TestCensusInitializesWithOldRelocationJournals(t *testing.T) {
+	censusWithSharedFiles(t, "relocate", map[string]string{
+		"relocate/ops/op-old/install.json":     `{"v":1,"host":"old.example","op":"op-old"}`,
+		"relocate/ops/op-old/attempts.json":    `{"v":1,"host":"old.example","op":"op-old"}`,
+		"relocate/release/op-old.json":         `{"v":1,"request":{"Host":"old.example"}}`,
+		"relocate/build/op-old/old.example.db": "scratch",
+	})
+}
+
+// censusWithSharedFiles plants files under a production box's data root
+// and checks an empty installation of another host initialises with them,
+// and refuses once the shared entry named classified is taken out of
+// claimGlobalSharedPaths.
+func censusWithSharedFiles(t *testing.T, classified string, files map[string]string) {
+	t.Helper()
 	ctx := t.Context()
 	r := claimCensusBox(t)
 	reg, err := registry.Open(filepath.Join(r.DataDir, "registry.db"))
@@ -38,12 +52,7 @@ func TestCensusInitializesWithOldRelocationJournals(t *testing.T) {
 		t.Fatal(err)
 	}
 	defer launches.Close()
-	for path, body := range map[string]string{
-		"relocate/ops/op-old/install.json":     `{"v":1,"host":"old.example","op":"op-old"}`,
-		"relocate/ops/op-old/attempts.json":    `{"v":1,"host":"old.example","op":"op-old"}`,
-		"relocate/release/op-old.json":         `{"v":1,"request":{"Host":"old.example"}}`,
-		"relocate/build/op-old/old.example.db": "scratch",
-	} {
+	for path, body := range files {
 		full := filepath.Join(r.DataDir, filepath.FromSlash(path))
 		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
 			t.Fatal(err)
@@ -74,15 +83,15 @@ func TestCensusInitializesWithOldRelocationJournals(t *testing.T) {
 	unclassified.SharedPaths = map[string][]string{}
 	for root, entries := range claimGlobalSharedPaths(r) {
 		for _, e := range entries {
-			if e != "relocate" {
+			if e != classified {
 				unclassified.SharedPaths[root] = append(unclassified.SharedPaths[root], e)
 			}
 		}
 	}
 	if err := unclassified.Initialize(ctx, obs, selected); !errors.Is(err, hostbox.ErrTypedInventory) {
-		t.Fatalf("without N9 the journals were accepted: %v", err)
+		t.Fatalf("without %s classified the files were accepted: %v", classified, err)
 	}
 	if err := census.Initialize(ctx, obs, selected); err != nil {
-		t.Fatalf("initialisation with old relocation journals: %v", err)
+		t.Fatalf("initialisation with %s present: %v", classified, err)
 	}
 }
```

`internal/provision/reconcile_test.go`:

```diff
--- a/internal/provision/reconcile_test.go
+++ b/internal/provision/reconcile_test.go
@@ -1072,7 +1072,7 @@ func TestReconcileConvergesLegacyAddrToAddrs(t *testing.T) {
 	// (shapeMismatch is the adoption gate AND the drift test — the two failures
 	// the un-cleared addr caused, asserted at their source).
 	seed := seedJSON(&Manifest{Seed: []string{"seed"}}) // setup()'s manifest
-	if reason := shapeMismatch(after, routeFor(rec, cfg.DataDir, seed, false)); reason != "" {
+	if reason := shapeMismatch(after, RouteFor(rec, cfg.DataDir, seed, false)); reason != "" {
 		t.Errorf("converged row still diverges from its record (%s) — the pass would log this every tick and refuse re-adoption", reason)
 	}
 
@@ -2655,10 +2655,10 @@ func TestEverywhereClassAgreesAcrossRecordAndRow(t *testing.T) {
 				t.Fatalf("fixture is not a shape this pass would ever see: %v", err)
 			}
 			fromRecord := everywhereClass(f.rec)
-			fromRow := everywhereRoute(routeFor(f.rec, "/data", `["seed"]`, false))
+			fromRow := everywhereRoute(RouteFor(f.rec, "/data", `["seed"]`, false))
 			if fromRecord != fromRow {
 				t.Fatalf("class disagrees across the mint and removal gates: everywhereClass = %v, "+
-					"everywhereRoute(routeFor(...)) = %v — a record this box mints must be a row it can retire",
+					"everywhereRoute(RouteFor(...)) = %v — a record this box mints must be a row it can retire",
 					fromRecord, fromRow)
 			}
 		})
@@ -2674,7 +2674,7 @@ func TestEverywhereClassAgreesAcrossRecordAndRow(t *testing.T) {
 func TestRouteForCarriesAddrsAndHealth(t *testing.T) {
 	rec := Record{Host: "m.example.com", App: "web", Account: "bab", Channel: "stable",
 		Kind: "service", Addrs: []string{"10.0.0.1:3000", "10.0.0.2:3000"}}
-	rt := routeFor(rec, "/data", "seed", false)
+	rt := RouteFor(rec, "/data", "seed", false)
 	if rt.Addrs != "10.0.0.1:3000,10.0.0.2:3000" {
 		t.Fatalf("Addrs = %q", rt.Addrs)
 	}
@@ -2687,7 +2687,7 @@ func TestRouteForCarriesAddrsAndHealth(t *testing.T) {
 	}
 	// Legacy single-addr record: byte-identical route to before this change.
 	old := Record{Host: "s.example.com", App: "web", Account: "bab", Channel: "stable", Kind: "service", Addr: "10.0.0.9:3000"}
-	ort := routeFor(old, "/data", "seed", false)
+	ort := RouteFor(old, "/data", "seed", false)
 	if ort.Addrs != "" || ort.Health != "" || ort.Addr != "10.0.0.9:3000" {
 		t.Fatalf("legacy record's route changed shape: %+v", ort)
 	}
@@ -2703,7 +2703,7 @@ func TestRouteForMaterializesPartialHealthDefaults(t *testing.T) {
 	rec := Record{Host: "m.example.com", App: "web", Account: "bab", Channel: "stable",
 		Kind: "service", Addrs: []string{"10.0.0.1:3000", "10.0.0.2:3000"},
 		Health: &Health{Path: "/healthz"}}
-	rt := routeFor(rec, "/data", "seed", false)
+	rt := RouteFor(rec, "/data", "seed", false)
 	var h Health
 	if err := json.Unmarshal([]byte(rt.Health), &h); err != nil {
 		t.Fatalf("health JSON = %q (%v)", rt.Health, err)
@@ -2851,11 +2851,11 @@ func TestReconcileUnsetInboundMintsAsBefore(t *testing.T) {
 // onto the route, byte for byte — no derivation, unlike Hibernate/StatusNamed.
 func TestRouteForCarriesSteering(t *testing.T) {
 	rec := Record{Host: "m.example.com", App: "web", Account: "bab", Channel: "stable", Steering: "latency"}
-	if got := routeFor(rec, "/data", "seed", false).Steering; got != "latency" {
+	if got := RouteFor(rec, "/data", "seed", false).Steering; got != "latency" {
 		t.Fatalf("Steering = %q, want latency", got)
 	}
 	unsteered := Record{Host: "s.example.com", App: "web", Account: "bab", Channel: "stable"}
-	if got := routeFor(unsteered, "/data", "seed", false).Steering; got != "" {
+	if got := RouteFor(unsteered, "/data", "seed", false).Steering; got != "" {
 		t.Fatalf("Steering = %q, want empty for a record that never mentioned it", got)
 	}
 }
@@ -3207,7 +3207,7 @@ func TestReconcileHoldsParticipantRows(t *testing.T) {
 	}
 
 	// The ie box: the source's moving row, held by the move.
-	ieRow := routeFor(acmeRecord(sqid), "/data", `["seed"]`, false)
+	ieRow := RouteFor(acmeRecord(sqid), "/data", `["seed"]`, false)
 	ieRow.Status, ieRow.HoldOp = "moving", "mv_acme"
 	ie := regWith(t, ieRow)
 	keep := true
@@ -3307,7 +3307,7 @@ func TestReconcileHoldsAnExistingRow(t *testing.T) {
 	if err := CreateRecord(ctx, s, rec); err != nil {
 		t.Fatal(err)
 	}
-	owned := routeFor(rec, "/data", `["seed"]`, false)
+	owned := RouteFor(rec, "/data", `["seed"]`, false)
 	cases := []struct {
 		name               string
 		row                registry.Route
@@ -3408,7 +3408,7 @@ func TestReconcileHoldRereadsTheRecordBeforeHoldingARow(t *testing.T) {
 	m.State = MoveCommitted
 	committed.Move = &m
 	cs := &changingStore{Store: s, key: RecordKey(rec.Account, rec.App, rec.Host), first: mustJSON(t, rec), later: mustJSON(t, committed)}
-	reg := regWith(t, routeFor(rec, "/data", `["seed"]`, false)) // the target's row, opened
+	reg := regWith(t, RouteFor(rec, "/data", `["seed"]`, false)) // the target's row, opened
 	var wrote holdLog
 	cfg := ReconcileConfig{Region: "uk", Pools: []string{"tito"}, DataDir: "/data", HoldWritten: wrote.written,
 		Hold: func(r Record) (string, string, bool) { return "landing", r.Move.ID, r.Move.State == MoveLanding }}
@@ -3434,7 +3434,7 @@ func TestReconcileHoldWriteIsRefusedWhenAnotherOpTookTheRow(t *testing.T) {
 	if err := CreateRecord(ctx, s, rec); err != nil {
 		t.Fatal(err)
 	}
-	reg := regWith(t, routeFor(rec, "/data", `["seed"]`, false)) // unheld at the listing
+	reg := regWith(t, RouteFor(rec, "/data", `["seed"]`, false)) // unheld at the listing
 	var wrote holdLog
 	cfg := ReconcileConfig{Region: "uk", Pools: []string{"tito"}, DataDir: "/data", HoldWritten: wrote.written,
 		Hold: func(r Record) (string, string, bool) { return "landing", r.Move.ID, r.Move.State == MoveLanding }}
@@ -3475,7 +3475,7 @@ func TestReconcileHoldWriteIsSerialisedWithTheMoveOpening(t *testing.T) {
 	if err := CreateRecord(ctx, s, rec); err != nil {
 		t.Fatal(err)
 	}
-	reg := regWith(t, routeFor(rec, "/data", `["seed"]`, false))
+	reg := regWith(t, RouteFor(rec, "/data", `["seed"]`, false))
 	var wrote holdLog
 	cfg := ReconcileConfig{Region: "uk", Pools: []string{"tito"}, DataDir: "/data", HoldWritten: wrote.written,
 		Hold: func(r Record) (string, string, bool) { return "landing", r.Move.ID, r.Move.State == MoveLanding }}
```

- [ ] **Step 2: Run them to see them fail**

Run:

```bash
nice -n 19 go test ./internal/hostbox/ ./internal/registry/ ./internal/hostfiles/ -run 'MintHeld|RelocatingIsAHold|Present' -count=1
nice -n 19 go test ./internal/host/ -count=1 -run '^(TestRelocationInstall|TestNoRelocationFile|TestRelocationEnsureLocal|TestRelocationVerifyLocal|TestRelocationReceipt|TestCensusInitializesWith)'
```

Expected: FAIL to compile: `undefined: hostfiles.Present`, `a.MintHeld undefined`.

- [ ] **Step 3: N4, `RouteFor`, the hold status, `Present`**

`ownedRow` is `Install`'s typed-inventory half, extracted unchanged; `MintHeld` calls it for a relocation target's row. `routeFor` is exported (reconcile.go and reconcile_test.go are its only callers).

`internal/hostbox/reconcile_adapter.go`:

```diff
--- a/internal/hostbox/reconcile_adapter.go
+++ b/internal/hostbox/reconcile_adapter.go
@@ -86,77 +86,125 @@ func (a ReconcileAdapter) Install(ctx context.Context, rec provision.ClaimRecord
 		if captured.Incarnation != inc {
 			return ErrChanged
 		}
-		in, err := a.Inventory.ReadInstallation(ctx, rec.Host, inc, captured.Stamp)
-		if errors.Is(err, sql.ErrNoRows) {
-			if a.Census == nil {
-				return ErrTypedInventory
-			}
-			observed, e := hostclaim.Read(ctx, a.Reconciler.Claims, rec.Host)
-			if e != nil {
-				return e
-			}
-			if observed.Claim == nil || observed.Claim.Holder == nil || observed.Claim.Holder.Incarnation != captured.Incarnation || observed.Claim.Holder.Stamp != captured.Stamp {
-				return ErrChanged
-			}
-			if e = a.Census.Initialize(ctx, observed, selected); e != nil {
-				return e
-			}
-			in, err = a.Inventory.ReadInstallation(ctx, rec.Host, inc, captured.Stamp)
+		return a.ownedRow(ctx, rec, inc, selected, captured, write)
+	})
+}
+
+// ownedRow is the typed-inventory half of a row write under the host guard
+// at captured (extracted unchanged from Install): the installation's
+// inventory (initialised by the census when none exists), one route entry
+// owned by captured's digest, write(owner), and the entry materialized.
+// Install calls it inside Reconciler.Install's selected work; MintHeld
+// inside a relocation install's typed work (region HA rulings 44, 46).
+func (a ReconcileAdapter) ownedRow(ctx context.Context, rec provision.ClaimRecord, inc string, selected RecordSelection, captured hostguard.Captured, write func(registry.ClaimOwnership) error) error {
+	in, err := a.Inventory.ReadInstallation(ctx, rec.Host, inc, captured.Stamp)
+	if errors.Is(err, sql.ErrNoRows) {
+		if a.Census == nil {
+			return ErrTypedInventory
 		}
-		if err != nil {
-			return err
+		observed, e := hostclaim.Read(ctx, a.Reconciler.Claims, rec.Host)
+		if e != nil {
+			return e
 		}
-		if !in.Complete || in.Box != a.Box || in.Enrollment != a.Enrollment || in.DirectoryRevision != a.DirectoryRevision {
-			return ErrTypedInventory
+		if observed.Claim == nil || observed.Claim.Holder == nil || observed.Claim.Holder.Incarnation != captured.Incarnation || observed.Claim.Holder.Stamp != captured.Stamp {
+			return ErrChanged
 		}
-		ownerDigest := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%d\x00%s", rec.Host, inc, captured.Stamp, a.Box)))
-		owner := registry.ClaimOwnership{ClaimIncarnation: inc, ClaimStamp: captured.Stamp, ClaimOwner: hex.EncodeToString(ownerDigest[:])}
-		entry := -1
-		for i, e := range in.Entries {
-			if e.Kind == "route" && e.RelativePath == rec.Host {
-				if entry != -1 || e.Ownership != owner.ClaimOwner || e.RowIdentity == "" {
-					return ErrTypedInventory
-				}
-				entry = i
-				owner.ClaimRowID = e.RowIdentity
-			}
+		if e = a.Census.Initialize(ctx, observed, selected); e != nil {
+			return e
 		}
-		if entry < 0 {
-			var id [16]byte
-			if _, err = rand.Read(id[:]); err != nil {
-				return err
-			}
-			owner.ClaimRowID = hex.EncodeToString(id[:])
-			entry = len(in.Entries)
-			in.Entries = append(in.Entries, StopInventoryEntry{Kind: "route", ArtifactID: owner.ClaimRowID, ManagedRoot: "registry", RelativePath: rec.Host, RowIdentity: owner.ClaimRowID, Ownership: owner.ClaimOwner, Materialization: "intended"})
-			if err = a.Inventory.WriteStopInventory(ctx, in); err != nil {
-				return err
+		in, err = a.Inventory.ReadInstallation(ctx, rec.Host, inc, captured.Stamp)
+	}
+	if err != nil {
+		return err
+	}
+	if !in.Complete || in.Box != a.Box || in.Enrollment != a.Enrollment || in.DirectoryRevision != a.DirectoryRevision {
+		return ErrTypedInventory
+	}
+	ownerDigest := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%d\x00%s", rec.Host, inc, captured.Stamp, a.Box)))
+	owner := registry.ClaimOwnership{ClaimIncarnation: inc, ClaimStamp: captured.Stamp, ClaimOwner: hex.EncodeToString(ownerDigest[:])}
+	entry := -1
+	for i, e := range in.Entries {
+		if e.Kind == "route" && e.RelativePath == rec.Host {
+			if entry != -1 || e.Ownership != owner.ClaimOwner || e.RowIdentity == "" {
+				return ErrTypedInventory
 			}
+			entry = i
+			owner.ClaimRowID = e.RowIdentity
 		}
-		row, err := a.Registry.Get(rec.Host)
-		if err != nil {
+	}
+	if entry < 0 {
+		var id [16]byte
+		if _, err = rand.Read(id[:]); err != nil {
 			return err
 		}
-		if row == nil && in.Entries[entry].Materialization == "materialized" {
-			return ErrTypedInventory
-		}
-		if row != nil && row.ClaimOwnership != owner {
-			return registry.ErrClaimOwnership
-		}
-		if err = write(owner); err != nil {
+		owner.ClaimRowID = hex.EncodeToString(id[:])
+		entry = len(in.Entries)
+		in.Entries = append(in.Entries, StopInventoryEntry{Kind: "route", ArtifactID: owner.ClaimRowID, ManagedRoot: "registry", RelativePath: rec.Host, RowIdentity: owner.ClaimRowID, Ownership: owner.ClaimOwner, Materialization: "intended"})
+		if err = a.Inventory.WriteStopInventory(ctx, in); err != nil {
 			return err
 		}
-		row, err = a.Registry.Get(rec.Host)
+	}
+	row, err := a.Registry.Get(rec.Host)
+	if err != nil {
+		return err
+	}
+	if row == nil && in.Entries[entry].Materialization == "materialized" {
+		return ErrTypedInventory
+	}
+	if row != nil && row.ClaimOwnership != owner {
+		return registry.ErrClaimOwnership
+	}
+	if err = write(owner); err != nil {
+		return err
+	}
+	row, err = a.Registry.Get(rec.Host)
+	if err != nil {
+		return err
+	}
+	if row == nil || row.ClaimOwnership != owner {
+		return registry.ErrClaimOwnership
+	}
+	in.Entries[entry].Materialization = "materialized"
+	return a.Inventory.WriteStopInventory(ctx, in)
+}
+
+// MintHeld mints, or keeps, the host's row held by op with status under the
+// installation captured, for a relocation target's local install (region
+// HA rulings 31, 44): the route reconcile would mint for rec, nested
+// (ruling 45), with its ClaimOwnership, status and hold_op set in one
+// Upsert; an existing row must already be this installation's and held by
+// op. It runs inside the install's typed work, first, before any file,
+// timer or env is written, so the census initialises the installation
+// from an empty box.
+func (a ReconcileAdapter) MintHeld(ctx context.Context, rec provision.ClaimRecord, captured hostguard.Captured, status, op string) error {
+	if !registry.IsHold(status) || op == "" || a.Registry == nil || a.Inventory == nil || a.Box == "" || a.Enrollment == "" || a.DirectoryRevision == "" {
+		return ErrUnsupported
+	}
+	inc, err := hostclaim.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
+	if err != nil {
+		return err
+	}
+	if captured.Incarnation != inc || rec.Family != "instance" || !provision.NestedPaths(a.Reconciler.Guard.DataDir, rec.Route) {
+		return ErrChanged
+	}
+	selected := RecordSelection{Host: rec.Host, Key: rec.Key, Incarnation: inc, Family: rec.Family, Layout: "nested"}
+	return a.ownedRow(ctx, rec, inc, selected, captured, func(owner registry.ClaimOwnership) error {
+		row, err := a.Registry.Get(rec.Host)
 		if err != nil {
 			return err
 		}
-		if row == nil || row.ClaimOwnership != owner {
-			return registry.ErrClaimOwnership
+		if row != nil {
+			if row.ClaimOwnership != owner || row.HoldOp != op || !registry.IsHold(row.Status) {
+				return registry.ErrClaimOwnership
+			}
+			return nil
 		}
-		in.Entries[entry].Materialization = "materialized"
-		return a.Inventory.WriteStopInventory(ctx, in)
+		rt := rec.Route
+		rt.ClaimOwnership, rt.Status, rt.HoldOp = owner, status, op
+		return a.Registry.Upsert(rt)
 	})
 }
+
 func (a ReconcileAdapter) Retire(ctx context.Context, row registry.Route) error {
 	if a.Registry == nil || a.Inventory == nil || a.Stop == nil || !row.ClaimOwnership.Valid() {
 		return ErrUnsupported
```

`internal/provision/reconcile.go`:

```diff
--- a/internal/provision/reconcile.go
+++ b/internal/provision/reconcile.go
@@ -422,7 +422,7 @@ func (cfg ReconcileConfig) inScope(region, pool string, everywhere bool) bool {
 // move a flat row to. Only the mint branch passes true, from
 // ReconcileConfig.Layout; the drift and adoption comparisons derive flat
 // and judge a nested row by NestedPaths.
-func routeFor(rec Record, dataDir, seed string, nested bool) registry.Route {
+func RouteFor(rec Record, dataDir, seed string, nested bool) registry.Route {
 	rt := registry.Route{
 		Host: rec.Host, Slug: rec.Slug, Kind: rec.KindOrDefault(), Unit: rec.Unit,
 		App: rec.App, Account: rec.Account, Pool: rec.Pool, Region: rec.Region,
@@ -1137,7 +1137,7 @@ func Reconcile(ctx context.Context, s release.Store, reg *registry.Registry, cfg
 		// exact route this branch hardcoded before they existed — that is
 		// the additivity rule, pinned by TestRecordWireShapeIsAdditive and
 		// TestReconcileMints.
-		nr := routeFor(rec, cfg.DataDir, seed, nested)
+		nr := RouteFor(rec, cfg.DataDir, seed, nested)
 		// A box that cannot provide this instance's config must not
 		// admit it: it would start without its secrets, and a keyed
 		// sibling would be left with a route that lost the race to one
@@ -1255,7 +1255,7 @@ func Reconcile(ctx context.Context, s release.Store, reg *registry.Registry, cfg
 				// by design (the layout pass moved them), so when that is the
 				// only difference the line says so, rather than pointing an
 				// operator at `carlos remove`.
-				want := routeFor(rec, cfg.DataDir, seed, false)
+				want := RouteFor(rec, cfg.DataDir, seed, false)
 				unitDrift := rec.Unit != "" && want.Unit != existing.Unit
 				if want.Kind != existing.Kind || unitDrift ||
 					want.Socket != existing.Socket || want.DBPath != existing.DBPath {
@@ -1282,7 +1282,7 @@ func Reconcile(ctx context.Context, s release.Store, reg *registry.Registry, cfg
 				// A hand-added row on a nested box (`carlos add` there mints
 				// nested too) matches the record at the nested paths; the row's
 				// own shape says which derivation to compare against.
-				want := routeFor(rec, cfg.DataDir, seed, NestedPaths(cfg.DataDir, existing))
+				want := RouteFor(rec, cfg.DataDir, seed, NestedPaths(cfg.DataDir, existing))
 				if reason := shapeMismatch(existing, want); reason != "" {
 					log.Printf("provision: %s exists but is not the route this record describes (%s) — leaving it alone",
 						rec.Host, reason)
@@ -1450,7 +1450,7 @@ func mintHeld(ctx context.Context, reg *registry.Registry, cfg ReconcileConfig,
 			"CARLOS_INBOUND=none (no-inbound) and cannot serve routed instance traffic", rec.Host, rec.App, rec.Account)
 		return
 	}
-	nr := routeFor(rec, cfg.DataDir, seed, false)
+	nr := RouteFor(rec, cfg.DataDir, seed, false)
 	nr.Status, nr.HoldOp = status, op
 	if cfg.ConfigGate != nil {
 		if err := cfg.ConfigGate(ctx, nr); err != nil {
```

`internal/registry/registry.go`:

```diff
--- a/internal/registry/registry.go
+++ b/internal/registry/registry.go
@@ -1161,7 +1161,7 @@ AND routes.claim_owner=excluded.claim_owner AND routes.claim_row_id=excluded.cla
 
 // HoldStatuses are the row statuses the edge never serves, ticks refuse and
 // no ordinary wake reaches (moves spec §5.2).
-var HoldStatuses = map[string]bool{"moving": true, "landing": true, "restoring": true, "releasing": true}
+var HoldStatuses = map[string]bool{"moving": true, "landing": true, "restoring": true, "releasing": true, "relocating": true}
 
 // IsHold reports whether status is one of HoldStatuses.
 func IsHold(status string) bool { return HoldStatuses[status] }
```

`internal/hostfiles/present.go` (new):

```go
package hostfiles

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
)

// Present reports, read-only, whether dir and envPath hold exactly what m
// names (region HA ruling 52, VerifyLocal): every live, non-skipped,
// non-torn entry present as a regular file at its size and sha256, and
// the env file a regular file at its platform entry's size and sha256, or
// absent when m carries none or a deleted one. Extra files are not
// checked: the app may write after P's opening, and Present is called
// only before it.
func Present(dir, envPath string, m Manifest) (bool, error) {
	for rel, e := range m.Entries {
		if e.Deleted || e.Torn || e.Skipped != "" {
			continue
		}
		ok, err := presentFile(filepath.Join(dir, filepath.FromSlash(rel)), e.Size, e.SHA256)
		if err != nil || !ok {
			return false, err
		}
	}
	// The env file is the platform entry's exact bytes (Astra round 2
	// finding 9): a regular file at its size and digest; a deleted or
	// absent entry means no env file at all.
	e, wantEnv := m.Platform[EnvItem]
	if wantEnv && e.Deleted {
		wantEnv = false
	}
	if !wantEnv {
		_, err := os.Lstat(envPath)
		if errors.Is(err, os.ErrNotExist) {
			return true, nil
		}
		return false, err
	}
	if e.Torn || e.Skipped != "" || e.SHA256 == "" {
		return false, nil
	}
	return presentFile(envPath, e.Size, e.SHA256)
}

func presentFile(path string, size int64, sum string) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() || info.Size() != size {
		return false, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false, err
	}
	return hex.EncodeToString(h.Sum(nil)) == sum, nil
}
```

- [ ] **Step 4: The install**

`internal/host/relocationinstall.go`, replaced whole:

```go
package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/hostguard"
	"github.com/carlosframework/platform/internal/hostops"
	"github.com/carlosframework/platform/internal/hostrelocate"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/instancekey"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// The install authority's actions (ruling 46): the target's guard
// activation, its build writes and its local install; its held config;
// its held release. The claim's Policy admits none of them for relocating
// (R1); relocationInstallPolicy does, on main's WorkSource, until claim
// ask C9 moves them into the claim.
const (
	relocationActionInstall     = "install"
	relocationActionHeldConfig  = "held-config"
	relocationActionHeldRelease = "held-release"
)

func relocationInstallStamp(c *hostclaim.Claim) (uint64, error) {
	stamp, err := strconv.ParseUint(c.Op.Journal["install_stamp"], 10, 64)
	if err != nil || stamp == 0 {
		return 0, fmt.Errorf("%w: no install stamp", hostrelocate.ErrRefused)
	}
	return stamp, nil
}

// relocationInstallAuthority is the install's claim check (rulings 43, 46,
// 52): this box executes this relocating op at one of phases, P unopened,
// not stuck, not lost, and the holder's stamp is the journaled install
// stamp.
func relocationInstallAuthority(c *hostclaim.Claim, op, box string, phases ...string) error {
	if c == nil || c.Holder == nil || c.Op.Kind != hostclaim.KindRelocating || c.Op.ID != op || c.Op.Exec != box || c.Op.Journal["stuck"] != "" ||
		slices.Contains(c.Lost, box) || !slices.Contains(phases, c.Op.Phase) || hostclaim.PreparedOpened(c) {
		return fmt.Errorf("%w: the install's authority changed", hostrelocate.ErrRefused)
	}
	stamp, err := relocationInstallStamp(c)
	if err != nil {
		return err
	}
	if c.Holder.Stamp != stamp {
		return fmt.Errorf("%w: the holder's stamp is not the install stamp", hostrelocate.ErrRefused)
	}
	return nil
}

// relocationInstallLocal is main's Local check (identity, quarantine, the
// participation slot's binding, deadline and loss latch) for an install
// action on c at captured: the one Selection both the guard activation
// and every build write ask with.
func relocationInstallLocal(ctx context.Context, src hostbox.WorkSource, c *hostclaim.Claim, captured hostguard.Captured) error {
	sel := hostbox.Selection{Host: c.Host, Action: relocationActionInstall, Box: src.Box, Region: src.Region, Captured: captured,
		Kind: c.Op.Kind, Op: c.Op.ID, Phase: c.Op.Phase, Generation: c.Holder.Generation, Session: c.Holder.Session}
	return src.Local(ctx, c, sel)
}

// relocationActivationReader validates every fresh read the guard makes
// while it activates the target's installation (ruling 43), as reconcile's
// activationReader does for its own.
type relocationActivationReader struct {
	claims release.Store
	check  func(context.Context, *hostclaim.Claim) error
}

func (r relocationActivationReader) Read(ctx context.Context, host string) (hostclaim.Observed, error) {
	obs, err := hostclaim.Read(ctx, r.claims, host)
	if err != nil {
		return obs, err
	}
	if obs.Absent || obs.Claim == nil {
		return hostclaim.Observed{}, hostbox.ErrChanged
	}
	if err := r.check(ctx, obs.Claim); err != nil {
		return hostclaim.Observed{}, err
	}
	return obs, nil
}

// relocationActivate is ruling 43: the first act of installing, before the
// remote build reads hostguard.Capture. It activates this box's guard
// record at install_stamp (Activate takes holder.stamp, which the
// installing CAS set to install_stamp), creating the record on an empty
// target, under a reader that refuses any read that is not this box's
// installing op at that stamp or that main's Local check refuses.
// Idempotent on the same stamp; a retired stamp is ErrRetiredStamp, never
// reactivated (ruling 52).
func (a ClaimAssembly) relocationActivate(cfg RelocationAssemblyConfig) func(context.Context, hostclaim.Observed) (hostguard.Captured, error) {
	return func(ctx context.Context, o hostclaim.Observed) (hostguard.Captured, error) {
		src := cfg.Source
		if src.Local == nil || src.Box == "" || o.Claim == nil || o.Claim.Holder == nil {
			return hostguard.Captured{}, ErrClaimStopUnavailable
		}
		op := o.Claim.Op.ID
		guard := a.Guard
		guard.Claims = relocationActivationReader{claims: a.Claims, check: func(ctx context.Context, c *hostclaim.Claim) error {
			if err := relocationInstallAuthority(c, op, src.Box, hostclaim.PhaseInstalling); err != nil {
				return err
			}
			return relocationInstallLocal(ctx, src, c, hostguard.Captured{Incarnation: c.Holder.Incarnation, Stamp: c.Holder.Stamp})
		}}
		if err := guard.Activate(ctx, o.Host, src.Box, nil); err != nil {
			return hostguard.Captured{}, err
		}
		captured, err := hostguard.Capture(a.Guard.DataDir, o.Host)
		if err != nil {
			return hostguard.Captured{}, err
		}
		stamp, err := relocationInstallStamp(o.Claim)
		if err != nil {
			return hostguard.Captured{}, err
		}
		if captured.Stamp != stamp || captured.Incarnation != o.Claim.Holder.Incarnation {
			return hostguard.Captured{}, hostguard.ErrStampMismatch
		}
		return captured, nil
	}
}

// relocationBuildAuthority is the remote build's check before every
// durable write (ruling 59): the claim still runs this box's installing op
// at the install stamp with the same P and pin, the guard still captures
// that installation, and main's Local still admits it. Local is the
// execution lease's own check, so an execution lease lost while the
// replica lease, claim and guard are unchanged stops the next write.
func (a ClaimAssembly) relocationBuildAuthority(cfg RelocationAssemblyConfig, o hostclaim.Observed, captured hostguard.Captured) func(context.Context) error {
	return func(ctx context.Context) error {
		src := cfg.Source
		if src.Local == nil || src.Box == "" || o.Claim == nil {
			return ErrClaimStopUnavailable
		}
		fresh, err := hostclaim.Read(ctx, a.Claims, o.Host)
		if err != nil {
			return err
		}
		c := fresh.Claim
		if err := relocationInstallAuthority(c, o.Claim.Op.ID, src.Box, hostclaim.PhaseInstalling); err != nil {
			return err
		}
		if c.Op.Journal["prepared"] != o.Claim.Op.Journal["prepared"] || c.Op.Journal["pin"] != o.Claim.Op.Journal["pin"] {
			return fmt.Errorf("%w: the build's P or pin changed", hostrelocate.ErrRefused)
		}
		now, err := hostguard.Capture(a.Guard.DataDir, o.Host)
		if err != nil {
			return err
		}
		if now != captured || captured.Stamp != c.Holder.Stamp {
			return fmt.Errorf("%w: this box's installation is not the one the installing CAS issued (%w)", hostrelocate.ErrRefused, hostguard.ErrStampMismatch)
		}
		return relocationInstallLocal(ctx, src, c, captured)
	}
}

// relocationInstallJournal is the box's durable record of its install for
// one operation; its digest is the receipt's journal_sha256.
type relocationInstallJournal struct {
	V            int               `json:"v"`
	Host         string            `json:"host"`
	Op           string            `json:"op"`
	Box          string            `json:"box"`
	Enrollment   string            `json:"enrollment"`
	InstallStamp uint64            `json:"install_stamp"`
	Prepared     string            `json:"prepared"`
	Steps        map[string]string `json:"steps"` // row, files, env, wake, render, key, materialize
}

// relocationOpDir is the operation's local journal directory (ruling 44):
// keyed by the op id, never by the host, so no region HA file under a
// managed root names a host and the empty-installation census never sees
// one (N9 makes relocate/ opaque).
func relocationOpDir(dataDir, op string) (string, error) {
	if dataDir == "" || !validOpID(op) {
		return "", ErrClaimStopUnavailable
	}
	return filepath.Join(dataDir, "relocate", "ops", op), nil
}

func relocationInstallPath(dataDir, op string) (string, error) {
	dir, err := relocationOpDir(dataDir, op)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "install.json"), nil
}

// relocationRecord reads the host's authoritative record and the route
// this box mints for it (ruling 45): always the nested layout, which the
// isolated launch requires, so only a hibernating, path-deriving instance
// record relocates.
func relocationRecord(ctx context.Context, dataDir string, claims release.Store, o hostclaim.Observed) (provision.ClaimRecord, error) {
	if o.Claim == nil || o.Claim.Holder == nil {
		return provision.ClaimRecord{}, hostbox.ErrChanged
	}
	rec, err := hostops.ReadRecord(ctx, claims, o.Claim.Holder.Key)
	if err != nil {
		return provision.ClaimRecord{}, err
	}
	var record provision.Record
	if err := json.Unmarshal(rec.Body, &record); err != nil {
		return provision.ClaimRecord{}, err
	}
	if record.Host != o.Host || !record.DerivesPaths() || !record.HibernateOrDefault() || record.Unit != "" {
		return provision.ClaimRecord{}, fmt.Errorf("%w: %s is not a relocatable hibernating instance record", hostrelocate.ErrRefused, o.Host)
	}
	rt := provision.RouteFor(record, dataDir, "", true)
	if rt.DBPath != provision.NestedDBPath(dataDir, o.Host) || rt.Socket != provision.NestedSocket(o.Host) {
		return provision.ClaimRecord{}, fmt.Errorf("%w: %s does not mint nested", hostrelocate.ErrRefused, o.Host)
	}
	return provision.ClaimRecord{Host: o.Host, Key: provision.RecordKey(record.Account, record.App, record.Host), Family: "instance", Account: record.Account, App: record.App, CreatedAt: record.CreatedAt, Value: record, Route: rt}, nil
}

// relocationPolicy is region HA's relocating owner: it runs after the
// claim's own gate and only refuses. The captured installation must be the
// holder's, this box a participant and not lost.
func relocationPolicy(box string) func(context.Context, *hostclaim.Claim, hostbox.Selection, hostwrite.Identity) error {
	return func(_ context.Context, c *hostclaim.Claim, s hostbox.Selection, _ hostwrite.Identity) error {
		if c == nil || c.Holder == nil || s.Box != box || !slices.Contains(c.Op.Participants, box) || slices.Contains(c.Lost, box) {
			return hostbox.ErrChanged
		}
		if s.Captured.Incarnation != c.Holder.Incarnation || s.Captured.Stamp != c.Holder.Stamp {
			return hostbox.ErrChanged
		}
		return nil
	}
}

// relocationInstallPolicy is the typed install authority's policy (ruling
// 46): only the three install actions, only under
// relocationInstallAuthority at installed or probing, and a registry hold
// absent or this op's; then region HA's relocating owner, which checks the
// captured installation and can only refuse.
func relocationInstallPolicy(held func(context.Context, string) (string, error), owner func(context.Context, *hostclaim.Claim, hostbox.Selection, hostwrite.Identity) error) func(context.Context, *hostclaim.Claim, hostbox.Selection, hostwrite.Identity) error {
	return func(ctx context.Context, c *hostclaim.Claim, s hostbox.Selection, id hostwrite.Identity) error {
		switch s.Action {
		case relocationActionInstall, relocationActionHeldConfig, relocationActionHeldRelease:
		default:
			return hostbox.ErrChanged
		}
		if held == nil || owner == nil {
			return hostbox.ErrUnsupported
		}
		if err := relocationInstallAuthority(c, s.Op, s.Box, hostclaim.PhaseInstalled, hostclaim.PhaseRelocatingProbing); err != nil {
			return errors.Join(hostbox.ErrChanged, err)
		}
		hold, err := held(ctx, s.Host)
		if err != nil {
			return err
		}
		if hold != "" && hold != c.Op.ID {
			return hostbox.ErrChanged
		}
		return owner(ctx, c, s, id)
	}
}

// relocationInstallSource is main's WorkSource with only its Policy
// replaced (ruling 46): Guard, Box, Region, Now, Prepare (main's
// participation) and Local (identity and quarantine, the lease's deadline
// and loss latch, failed cleanup) are the assembly's own, and every With
// re-checks them. Continue is nil: a phase change ends the selection.
func relocationInstallSource(src hostbox.WorkSource, reg *registry.Registry) hostbox.WorkSource {
	src.Policy = relocationInstallPolicy(hostbox.RegistryHoldPolicy(reg), relocationPolicy(src.Box))
	src.Continue = nil
	return src
}

// relocationInstall is §5.8's local install (B1-2) in ruling 44's order,
// every write through the typed install authority (ruling 46):
//
//  1. the captured installation must be the active install stamp
//     (activated at installing; never reactivated, ruling 52);
//  2. the claim's typed inventory says nested (park.Local, once);
//  3. the build's scratch is removed (ruling 44);
//  4. in the install work: MintHeld first (the census initialises the
//     installation from an empty box; the route entry; the row held by
//     the op with status relocating); then the instance directory through
//     main's PrepareState (ruling 57); then the files and env from P's
//     manifest into the nested paths, and the wake state;
//  5. the held config (held-config selection), and the pinned key checked
//     against the env the target will launch with (O3');
//  6. the pinned release (held-release selection; a blocked stage leaves
//     root's relay request, M3);
//  7. the journal, then the receipt.
//
// Idempotent: a pass that ends in ErrNotYet is repeated whole.
func (a ClaimAssembly) relocationInstall(cfg RelocationAssemblyConfig) func(context.Context, hostclaim.Observed) (hostclaim.LocalInstall, error) {
	render, materialize := cfg.render, cfg.materialize
	if render == nil {
		render = appconfig.RenderHeldUnder
	}
	if materialize == nil {
		materialize = release.MaterializeHeldUnder
	}
	return func(ctx context.Context, o hostclaim.Observed) (hostclaim.LocalInstall, error) {
		if cfg.Data == nil || cfg.Registry == nil || cfg.OptDir == "" || a.Reconcile == nil || cfg.Source.Box == "" || o.Claim == nil || o.Claim.Holder == nil {
			return hostclaim.LocalInstall{}, ErrClaimStopUnavailable
		}
		c := o.Claim
		local, err := a.localStopIdentity(ctx)
		if err != nil {
			return hostclaim.LocalInstall{}, err
		}
		box := local.Actor.Box
		check := func(fresh *hostclaim.Claim) error {
			return relocationInstallAuthority(fresh, c.Op.ID, box, hostclaim.PhaseInstalled, hostclaim.PhaseRelocatingProbing)
		}
		if err := check(c); err != nil {
			return hostclaim.LocalInstall{}, err
		}
		stamp, _ := relocationInstallStamp(c)
		var ref hostclaim.RecoveryPin
		if err := json.Unmarshal([]byte(c.Op.Journal["pin"]), &ref); err != nil {
			return hostclaim.LocalInstall{}, err
		}
		pin, err := hostrelocate.ReadPin(ctx, a.Claims, ref)
		if err != nil {
			return hostclaim.LocalInstall{}, err
		}
		p := c.Op.Journal["prepared"]
		prefix := c.Holder.Location + "/files/" + p + "/"
		origins := append(append([]string(nil), pin.Files.Origins...), prefix)
		rec, err := relocationRecord(ctx, cfg.DataDir, a.Claims, o)
		if err != nil {
			return hostclaim.LocalInstall{}, err
		}
		rt := rec.Route
		paths := relocationPathsFor(cfg.DataDir, rt)
		captured, err := hostguard.Capture(a.Guard.DataDir, o.Host)
		if err != nil {
			return hostclaim.LocalInstall{}, err
		}
		if captured.Stamp != stamp || captured.Incarnation != c.Holder.Incarnation {
			return hostclaim.LocalInstall{}, fmt.Errorf("%w: the install stamp %d is not active here (%w)", hostrelocate.ErrRefused, stamp, hostguard.ErrStampMismatch)
		}
		src := relocationInstallSource(cfg.Source, cfg.Registry)
		work, err := src.SelectAt(ctx, o.Host, relocationActionInstall, captured)
		if err != nil {
			return hostclaim.LocalInstall{}, err
		}
		// The claim's typed inventory for this box, once: RecordInventory
		// writes the claim on every call, so a repeated install (a retry, a
		// repairing EnsureLocal) does not rewrite it once it says nested
		// (Astra round 2 finding 2; the participant re-reads after).
		if entry, ok := c.Inventory[box]; !ok || entry.Layout != "nested" {
			if err := a.Reconcile.Reconciler.Local.RecordInventory(ctx, o.Host, captured, "nested", nil, check); err != nil {
				return hostclaim.LocalInstall{}, err
			}
		}
		// The build's scratch names the host: gone before the census runs
		// (ruling 44), even after a crash between the build and here.
		if err := removeRelocationScratch(cfg, c.Op.ID); err != nil {
			return hostclaim.LocalInstall{}, err
		}
		journal := relocationInstallJournal{V: 1, Host: o.Host, Op: c.Op.ID, Box: box, Enrollment: local.Actor.Enrollment, InstallStamp: stamp, Prepared: p, Steps: map[string]string{}}
		if err := work.With(ctx, hostwrite.Identity{}, func() error {
			return a.Reconcile.MintHeld(ctx, rec, captured, "relocating", c.Op.ID)
		}); err != nil {
			return hostclaim.LocalInstall{}, err
		}
		journal.Steps["row"] = c.Op.ID
		// The instance directory through main's typed protocol (ruling 57):
		// ClaimRoleAssembly.PrepareState records the path entry intended,
		// makes the directory, then records its device and inode
		// materialized, under the install work; the probe's own
		// PrepareState then finds it as its own. Never MkdirAll.
		if a.Wake == nil || a.Wake.Roles == nil {
			return hostclaim.LocalInstall{}, ErrClaimStopUnavailable
		}
		installed, err := hostclaim.Read(ctx, a.Claims, o.Host)
		if err != nil {
			return hostclaim.LocalInstall{}, err
		}
		if err := check(installed.Claim); err != nil {
			return hostclaim.LocalInstall{}, err
		}
		if err := a.Wake.Roles.PrepareState(ctx, installed, work, ClaimLaunchInputs{DBPath: rt.DBPath}); err != nil {
			return hostclaim.LocalInstall{}, err
		}
		var m hostfiles.Manifest
		if err := work.With(ctx, hostwrite.Identity{}, func() error {
			if err := os.MkdirAll(paths.FilesDir, 0o700); err != nil {
				return err // inside the materialized instance directory
			}
			var err error
			if m, _, err = hostfiles.Restore(ctx, cfg.Data, prefix, paths.FilesDir, origins); err != nil {
				return err
			}
			journal.Steps["files"] = strconv.FormatInt(m.Seq, 10)
			// O3: the env file is P's EnvItem byte for byte; nothing is
			// minted. A deleted EnvItem is the same as none (Astra round 3
			// finding 5): any env file here is not the host's, so it goes.
			if e, ok := m.Platform[hostfiles.EnvItem]; ok && !e.Deleted {
				env, err := hostfiles.ReadPlatform(ctx, cfg.Data, prefix, m, hostfiles.EnvItem, origins)
				if err != nil {
					return err
				}
				if err := writeFileSynced(paths.EnvPath, env, 0o600); err != nil {
					return err
				}
				journal.Steps["env"] = "written"
			} else if err := os.Remove(paths.EnvPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			} else {
				journal.Steps["env"] = "none"
			}
			ws, ok, err := hostfiles.LoadWake(ctx, cfg.Data, prefix, m, origins)
			if err != nil {
				return err
			}
			journal.Steps["wake"] = "none"
			if ok {
				if err := hostfiles.ImportWake(cfg.Registry, o.Host, ws); err != nil {
					return err
				}
				journal.Steps["wake"] = "imported"
			}
			return nil
		}); err != nil {
			return hostclaim.LocalInstall{}, err
		}
		held := rt
		held.Status, held.HoldOp = "relocating", c.Op.ID
		rendered, err := render(ctx, a.Claims, cfg.SecretsKey, cfg.DataDir, held, c.Op.ID, box, func(pre appconfig.HeldRender) (hostwrite.Work, error) {
			w, err := src.SelectAt(ctx, o.Host, relocationActionHeldConfig, captured)
			if err != nil {
				return nil, err
			}
			return heldIdentityWork{Work: w, ID: HeldConfigIdentity(pre.BundleETags, pre.OverlayETag)}, nil
		})
		if err != nil {
			return hostclaim.LocalInstall{}, err
		}
		journal.Steps["render"] = rendered.SHA256
		// O3' (instance-key plan rev 3; ruling 55): when the pin carries the
		// key by an adoption record, the env files this install will launch
		// with must deliver exactly that key; a configuration changed since
		// the pin refuses here, before anything launches. The adoption item
		// itself is never restored: the target's sessions are new writers.
		if pin.InstanceKey != nil {
			configEnv, err := os.ReadFile(rendered.Path)
			if err != nil {
				return hostclaim.LocalInstall{}, err
			}
			ownEnv, err := os.ReadFile(paths.EnvPath)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return hostclaim.LocalInstall{}, err
			}
			if err := instancekey.VerifyDelivered(configEnv, ownEnv, pin.InstanceKey.SHA256); err != nil {
				return hostclaim.LocalInstall{}, errors.Join(hostrelocate.ErrRefused, err)
			}
			journal.Steps["key"] = pin.InstanceKey.SHA256
		}
		// The pinned release (R9): install_release, never the route's
		// version, through the claim-aware held stage (never MaterializeHeld,
		// which refuses with CARLOS_HOST_CLAIM on). The edge unit cannot
		// write the version store: ErrStageBlocked leaves root's relay
		// request (M3) and the receipt waits for live/<host>.
		version := c.Op.Journal["install_release"]
		if version == "" {
			return hostclaim.LocalInstall{}, fmt.Errorf("%w: no install_release journaled", hostrelocate.ErrRefused)
		}
		released, err := src.SelectAt(ctx, o.Host, relocationActionHeldRelease, captured)
		if err != nil {
			return hostclaim.LocalInstall{}, err
		}
		proof := release.NewProofGate(release.ProofPolicyPath, cfg.DataDir)
		_, err = materialize(ctx, a.Claims, cfg.OptDir, held, version, proof, heldIdentityWork{Work: released, ID: hostwrite.Identity{Release: version}}, nil)
		switch {
		case errors.Is(err, release.ErrStageBlocked):
			req := release.HeldStageRequest{Account: rec.Account, App: rec.App, Host: o.Host, Version: version, Op: c.Op.ID, Box: box}
			if err := writeHeldStageRequest(cfg.DataDir, req); err != nil {
				return hostclaim.LocalInstall{}, err
			}
		case err != nil:
			return hostclaim.LocalInstall{}, err
		}
		if live, err := release.LiveVersion(cfg.OptDir, o.Host); err != nil || live != version {
			return hostclaim.LocalInstall{}, errors.Join(fmt.Errorf("%w: the pinned release %s is not staged yet (live %q)", hostrelocate.ErrNotYet, version, live), err)
		}
		journal.Steps["materialize"] = version
		raw, err := json.Marshal(journal)
		if err != nil {
			return hostclaim.LocalInstall{}, err
		}
		path, err := relocationInstallPath(cfg.DataDir, c.Op.ID)
		if err != nil {
			return hostclaim.LocalInstall{}, err
		}
		if err := work.With(ctx, hostwrite.Identity{}, func() error {
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				return err
			}
			return writeFileSynced(path, raw, 0o600)
		}); err != nil {
			return hostclaim.LocalInstall{}, err
		}
		sum := sha256.Sum256(raw)
		return hostclaim.LocalInstall{Box: box, Enrollment: local.Actor.Enrollment, InstallStamp: stamp, FilesManifestVersion: m.Seq, JournalSHA256: hex.EncodeToString(sum[:])}, nil
	}
}

// relocationVerifyLocal reports whether the receipt's install is whole on
// this box now: the journal at the receipt's digest, the guard record
// active at its stamp, the row held by the operation, and every manifest
// entry and the env file as P's manifest says (hostfiles.Present).
func (a ClaimAssembly) relocationVerifyLocal(cfg RelocationAssemblyConfig) func(context.Context, hostclaim.Observed, hostclaim.LocalInstall) (bool, error) {
	receipt := a.relocationReceipt(cfg)
	return func(ctx context.Context, o hostclaim.Observed, l hostclaim.LocalInstall) (bool, error) {
		if cfg.Registry == nil || cfg.Data == nil || o.Claim == nil || o.Claim.Holder == nil {
			return false, ErrClaimStopUnavailable
		}
		got, ok, err := receipt(ctx, o)
		if err != nil || !ok || got != l {
			return false, err
		}
		captured, err := hostguard.Capture(a.Guard.DataDir, o.Host)
		if errors.Is(err, hostguard.ErrNoRecord) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if captured.Stamp != l.InstallStamp {
			return false, nil
		}
		row, err := cfg.Registry.Get(o.Host)
		if err != nil {
			return false, err
		}
		if row == nil || row.HoldOp != o.Claim.Op.ID || !registry.IsHold(row.Status) {
			return false, nil
		}
		p := o.Claim.Op.Journal["prepared"]
		raw, _, err := cfg.Data.Get(ctx, hostfiles.ManifestKey(o.Claim.Holder.Location+"/files/"+p+"/"))
		if err != nil {
			return false, err
		}
		var m hostfiles.Manifest
		if err := json.Unmarshal(raw, &m); err != nil {
			return false, err
		}
		paths := relocationPathsFor(cfg.DataDir, *row)
		return hostfiles.Present(paths.FilesDir, paths.EnvPath, m)
	}
}

// relocationReceipt reads this box's durable install journal for the
// claim's operation; false when there is none, it is damaged, or it is not
// this operation's.
func (a ClaimAssembly) relocationReceipt(cfg RelocationAssemblyConfig) func(context.Context, hostclaim.Observed) (hostclaim.LocalInstall, bool, error) {
	return func(_ context.Context, o hostclaim.Observed) (hostclaim.LocalInstall, bool, error) {
		if o.Claim == nil {
			return hostclaim.LocalInstall{}, false, ErrClaimStopUnavailable
		}
		path, err := relocationInstallPath(cfg.DataDir, o.Claim.Op.ID)
		if err != nil {
			return hostclaim.LocalInstall{}, false, err
		}
		raw, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			return hostclaim.LocalInstall{}, false, nil
		}
		if err != nil {
			return hostclaim.LocalInstall{}, false, err
		}
		var j relocationInstallJournal
		if err := json.Unmarshal(raw, &j); err != nil || j.V != 1 || j.Host != o.Host || j.Op != o.Claim.Op.ID || j.Steps["materialize"] == "" {
			return hostclaim.LocalInstall{}, false, nil
		}
		seq, _ := strconv.ParseInt(j.Steps["files"], 10, 64)
		sum := sha256.Sum256(raw)
		return hostclaim.LocalInstall{Box: j.Box, Enrollment: j.Enrollment, InstallStamp: j.InstallStamp, FilesManifestVersion: seq, JournalSHA256: hex.EncodeToString(sum[:])}, true, nil
	}
}
```

`internal/host/relocationassembly.go`:

```diff
--- a/internal/host/relocationassembly.go
+++ b/internal/host/relocationassembly.go
@@ -9,6 +9,7 @@ import (
 	"time"
 
 	"github.com/carlosframework/platform/internal/activator"
+	"github.com/carlosframework/platform/internal/appconfig"
 	"github.com/carlosframework/platform/internal/controlsock"
 	"github.com/carlosframework/platform/internal/genselect"
 	"github.com/carlosframework/platform/internal/hostactors"
@@ -16,6 +17,7 @@ import (
 	"github.com/carlosframework/platform/internal/hostclaim"
 	execctl "github.com/carlosframework/platform/internal/hostexec"
 	"github.com/carlosframework/platform/internal/hostrelocate"
+	"github.com/carlosframework/platform/internal/hostwrite"
 	"github.com/carlosframework/platform/internal/lease"
 	"github.com/carlosframework/platform/internal/provision"
 	"github.com/carlosframework/platform/internal/registry"
@@ -51,6 +53,7 @@ type RelocationAssemblyConfig struct {
 	Region, LeaseRegion string
 	Registry            *registry.Registry
 	DataDir             string // hostguard.Guard.DataDir, the managed data root
+	OptDir              string // the box's opt root: the version store and live/<host>
 	WorkDir             string // the build's scratch: <DataDir>/relocate/build
 	ReleaseDir          string // <DataDir>/relocate/release
 	SecretsKey          *ecdh.PrivateKey
@@ -63,6 +66,11 @@ type RelocationAssemblyConfig struct {
 	// writer's stamp, not only at install_stamp (ruling 58).
 	LaterProbeAttempts bool
 	Now                func() time.Time
+
+	// render and materialize are appconfig.RenderHeldUnder and
+	// release.MaterializeHeldUnder; nil is those. Tests replace them.
+	render      func(context.Context, release.Store, *ecdh.PrivateKey, string, registry.Route, string, string, func(appconfig.HeldRender) (hostwrite.Work, error)) (appconfig.HeldRender, error)
+	materialize func(context.Context, release.Store, string, registry.Route, string, *release.ProofGate, hostwrite.Work, func(func() error) error) (*release.Manifest, error)
 }
 
 // RelocationEffects binds every provider to this bound assembly. ack is
@@ -105,6 +113,9 @@ func (a ClaimAssembly) RelocationEffects(cfg RelocationAssemblyConfig, ack func(
 		Positions:     ReleasePositionsFile{Dir: cfg.ReleaseDir},
 		PreflightKind: a.relocationPreflight(cfg),
 		BuildP:        a.relocationBuild(cfg),
+		Install:       a.relocationInstall(cfg),
+		VerifyLocal:   a.relocationVerifyLocal(cfg),
+		Receipt:       a.relocationReceipt(cfg),
 	}
 }
 
```

- [ ] **Step 5: N11: moves' held-stage relay is census-opaque (K25's fallback)**

Moves ask M-K25 asks moves to classify the two relay directories itself, or key them by op. Until it does, region HA's census entry keeps another host's installation initialisable while a relocation's request or ack is there.

`internal/host/claimcensus.go`:

```diff
--- a/internal/host/claimcensus.go
+++ b/internal/host/claimcensus.go
@@ -49,7 +49,14 @@ func claimDataCensus(dataDir string) []string {
 	// the claim's: install and attempt journals, release positions and the
 	// build's scratch, every one keyed by op id under relocate/ and swept
 	// once its operation is over. No installation artifact lives there.
-	return []string{".hostclaims", ".hostexec", "hostguard", "relocate", hostbox.CensusFile(reg), hostbox.CensusFile(reg + "-wal"), hostbox.CensusFile(reg + "-shm")}
+	// Moves' held-stage relay (N11, until moves ask M-K25 classifies it):
+	// requests and acks are keyed by host, validated field by field by
+	// root against the claim before any effect, and never an installation
+	// artifact. A relocation target whose stage is blocked leaves its
+	// request there (M3).
+	stage := claimCensusRel(dataDir, release.HeldStageDir(dataDir))
+	staged := claimCensusRel(dataDir, release.HeldStagedDir(dataDir))
+	return []string{".hostclaims", ".hostexec", "hostguard", "relocate", stage, staged, hostbox.CensusFile(reg), hostbox.CensusFile(reg + "-wal"), hostbox.CensusFile(reg + "-shm")}
 }
 
 func claimOptCensus(optDir string) []string {
```

- [ ] **Step 6: Run the tests**

Run:

```bash
nice -n 19 go test ./internal/hostbox/ -run 'MintHeld|ReconcileAdapter|Adapter|Census' -count=1
nice -n 19 go test ./internal/registry/ ./internal/hostfiles/ -count=1
nice -n 19 go test ./internal/provision/ -run 'Reconcile|Route' -count=1
nice -n 19 go test ./internal/host/ -count=1 -run '^(TestRelocationInstall|TestNoRelocationFile|TestRelocationEnsureLocal|TestRelocationVerifyLocal|TestRelocationReceipt|TestCensusInitializesWith|TestClaimCensus)'
```

Expected: PASS.

- [ ] **Step 7: Commit**

```bash
git add internal/host/relocationheldstage_census_test.go internal/host/relocationinstall_linux_test.go internal/host/relocationinstall_test.go internal/hostbox/reconcile_adapter_mint_test.go internal/hostfiles/present.go internal/hostfiles/present_test.go internal/registry/relocating_test.go internal/host/claimcensus.go internal/host/relocationassembly.go internal/host/relocationcensus_test.go internal/host/relocationinstall.go internal/hostbox/reconcile_adapter.go internal/provision/reconcile.go internal/provision/reconcile_test.go internal/registry/registry.go
git commit -m "host: a relocation target mints its held row through the typed census and installs files, env and wake state under main's WorkSource, then the held config and the pinned release

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 8d: The relocation owner set, root's attempt reader, and the probe attempt

The relocating kind's owners for main's dispatcher: the wake inputs over main's prepared-publication contract (ruling 47), the op-keyed attempt journal (ruling 41) that root reads with region HA on (N2, ruling 48), the admission hooks, the refusals and the probe attempt through the activator. `RelocationSource.Open` returns the zero owner set while moves' C8 provider is not bound (ruling 53).

The reader validates P's opening at `install_stamp` and a later attempt at its own stamp (ruling 58; root's own pin is claim ask C11). `relocationFence` is gone: the inputs call main's `writerFence` (D6). `RelocationSource.Open` checks a nil source before it locks (D4). The hooks take `hostclaim.ReleaseAuthority`, so their test verifies a drain's release without the receipt machinery. `relocationStopProbe` and `relocationReleaseHold` are Task 9's (K18).

**Files:**
- Create: `internal/host/relocationattempts.go`, `internal/host/relocationattempts_test.go`, `internal/host/relocationowners.go`, `internal/host/relocationowners_test.go`, `internal/host/relocationwake.go`, `internal/host/relocationwake_test.go`
- Modify: `internal/host/claimlaunch_production.go`, `internal/host/claimowners.go`, `internal/host/relocationassembly.go`

**Interfaces:**
- Consumes: `ClaimRelocationOwners`, `claimRelocationC1`, `ClaimOwnerDispatch`, `ClaimKindOwners`; `ClaimProductionRelocationSource`; `ClaimWakeInputs`, `ClaimLaunchInputs`, `ClaimPublication`, `ClaimFencedPublication`; `claimServingOwners.PublishFenced`, `publicationEvidence`; `movesProbeOwners.currentMarker`, `markerKey`, `manifestPin`, `writerFence`, `probeAlive`, `sameStartOwner`, `boundAttempt`, `probeReserved`/`probeFailed`/`probeHealthy`; `OperationAttempts`, `OperationStart`, `ClaimLaunchDigest`, `claimSameWriter`, `claimFreshGeneration`, `claimPublishedKey`; `claimLaunchAttemptReader`, `ClaimLaunchRoot.Attempts`, `claimLaunchFor`; `genselect.Select`, `SelectPrepared`, `Marker`; `moves.InstallManifest`, `GenerationPrefix`, `SettleSeconds`, `ProbeSeconds`; `activator.ProbeWake`, `ProbeConfig`, `ErrProbeFailed`, `ErrAttemptOver`; `hostclaim.MaxProbeAttempts`; `hostrelocate.CertifiedFor`, `ProbeDeadline`.
- Produces: `publishFresh`, `freshEvidence` (N3); `claimLaunchEnv` and the relocating reader with region HA on (N2); `RelocationWakeInputs`, `preparedAuthority`; `relocationAttemptJournal`, `relocationStart`, `relocationAttemptsPath`, `readRelocationAttempts`, `relocationProbeAttempts`, `relocationAttemptReader`; `RelocationSource` with `SetServingSources`, `newClaimID`, `refuseStaleStamp`, `refuseLostBox`, `relocationBeforeAdmission`, `relocationAfterAdmission`, `(ClaimAssembly) relocationAdmit`; `RelocationEffects.Admit` set.

- [ ] **Step 1: Write the failing tests**

The owner tests run over a claim at relocating/probing as `ToProbing` leaves it, P's snapshot, anchor and install manifest in a versioned bucket, and P's prepared files manifest in the data bucket. `TestRelocationFirstProbePublishesThroughTheAssembly` drives the claim's own wake runtime (the recovery fixture's controller) with the relocation dispatch and the attempt router bound as `claimGroupDWiring` binds them.

New tests: `TestRelocationAttemptJournalRoundTrips`, `TestRootReadsTheRelocationAttemptJournal`, `TestRelocationRouteIsNestedAndPathsAgree`, `TestRootInstallsTheRelocationReaderOnlyWithRegionHA`, `TestRelocationSelectCertifiesOnlyPsOpeningAfterItsRelease`, `TestRelocationSelectNeverReopensP`, `TestRelocationSelectRefusesEverythingButThisBoxsProbe`, `TestRelocationAdmissionEvidenceBindsTheBaselineAndThePreparedManifest`, `TestRelocationProbeAttemptsBindOneSessionPerRecordAttempt`, `TestRelocationAdmissionHooksVerifyReleaseAndInstall`, `TestRelocationAdmitRunsOneProbeAttempt`, `TestRelocationSourceOpensACompleteOwnerSet`, `TestRelocationStaysUnboundWithoutTheC8Provider`, `TestRelocationFirstProbePublishesThroughTheAssembly`, `TestRelocationLaterAttemptsPublishFenced`.

`internal/host/relocationattempts_test.go` (new):

```go
package host

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostguard"
	"github.com/carlosframework/platform/internal/provision"
)

// Finding 14: every journal field has its own JSON name and survives a
// round trip; a journal for another host or op is refused.
func TestRelocationAttemptJournalRoundTrips(t *testing.T) {
	dd := t.TempDir()
	j, err := readRelocationAttempts(dd, "shop.example", "op1")
	if err != nil {
		t.Fatal(err)
	}
	j.Opened["1"] = time.Date(2026, 10, 10, 9, 0, 0, 0, time.UTC)
	j.Sessions["7"] = 1
	j.Starts["1"] = relocationStart{Session: 7, Generation: "P1", Stamp: 9, State: probeReserved, Attempt: hostclaim.WakeRetryAttempt{ID: "a", InvocationID: "b", Session: 7, Box: "dst"}}
	if err := j.write(dd); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dd, "relocate", "ops", "op1", "attempts.json"))
	for _, key := range []string{`"host":"shop.example"`, `"op":"op1"`} {
		if !strings.Contains(string(raw), key) {
			t.Fatalf("%s missing from %s", key, raw)
		}
	}
	got, err := readRelocationAttempts(dd, "shop.example", "op1")
	if err != nil || got.Starts["1"] != j.Starts["1"] || got.Sessions["7"] != 1 || !got.Opened["1"].Equal(j.Opened["1"]) {
		t.Fatalf("round trip: %+v %v", got, err)
	}
	if _, err := readRelocationAttempts(dd, "other.example", "op1"); !errors.Is(err, hostbox.ErrChanged) {
		t.Fatalf("another host's journal was read: %v", err)
	}
}

// Finding 7: root's reader returns the reserved start only for the exact
// op at probing, the executor's attempt k, session, generation and stamp.
func TestRootReadsTheRelocationAttemptJournal(t *testing.T) {
	dd := t.TempDir()
	j, _ := readRelocationAttempts(dd, "shop.example", "op1")
	j.Sessions["7"] = 1
	attempt := hostclaim.WakeRetryAttempt{ID: "a", InvocationID: "b", Session: 7, Box: "dst"}
	j.Starts["1"] = relocationStart{Session: 7, Generation: "P1", Stamp: 9, State: probeReserved, Attempt: attempt}
	if err := j.write(dd); err != nil {
		t.Fatal(err)
	}
	claim := func() *hostclaim.Claim {
		return &hostclaim.Claim{Host: "shop.example", Holder: &hostclaim.Holder{Incarnation: "inc", Stamp: 9, Session: 7, Generation: "P1", WriterBox: "dst"},
			Op: hostclaim.Op{Kind: hostclaim.KindRelocating, ID: "op1", Phase: hostclaim.PhaseRelocatingProbing, Exec: "dst", Journal: map[string]string{"install_stamp": "9", "prepared": "P1", "probe_attempts.dst": "1"}}}
	}
	r := relocationAttemptReader{DataDir: dd}
	got, err := r.ReadAttempt(context.Background(), hostclaim.Observed{Host: "shop.example", Claim: claim()})
	if err != nil || got != attempt {
		t.Fatalf("read %+v %v", got, err)
	}
	// Astra round 2 finding 4: a later cold attempt runs at its own
	// admission's stamp; the reader takes the journaled start at that
	// stamp (root's claimLaunchAuthority pin is claim ask C11).
	j2, _ := readRelocationAttempts(dd, "shop.example", "op1")
	j2.Sessions["14"] = 2
	later := hostclaim.WakeRetryAttempt{ID: "c", InvocationID: "d", Session: 14, Box: "dst"}
	j2.Starts["2"] = relocationStart{Session: 14, Generation: "g2", Stamp: 14, State: probeReserved, Attempt: later}
	if err := j2.write(dd); err != nil {
		t.Fatal(err)
	}
	second := claim()
	second.Holder.Stamp, second.Holder.Session, second.Holder.Generation = 14, 14, "g2"
	second.Op.Journal["probe_attempts.dst"] = "2"
	second.Op.Journal["prepared_opened"] = "P1"
	if got, err := r.ReadAttempt(context.Background(), hostclaim.Observed{Host: "shop.example", Claim: second}); err != nil || got != later {
		t.Fatalf("second attempt: %+v %v", got, err)
	}
	for name, change := range map[string]func(*hostclaim.Claim){
		"another session":                    func(c *hostclaim.Claim) { c.Holder.Session = 8 },
		"another generation":                 func(c *hostclaim.Claim) { c.Holder.Generation = "g2" },
		"another stamp":                      func(c *hostclaim.Claim) { c.Holder.Stamp = 10; c.Op.Journal["install_stamp"] = "10" },
		"P at a stamp not the install stamp": func(c *hostclaim.Claim) { c.Op.Journal["install_stamp"] = "8" },
		"a later attempt":                    func(c *hostclaim.Claim) { c.Op.Journal["probe_attempts.dst"] = "2" },
		"installed":                          func(c *hostclaim.Claim) { c.Op.Phase = hostclaim.PhaseInstalled },
		"stuck":                              func(c *hostclaim.Claim) { c.Op.Journal["stuck"] = "x" },
	} {
		c := claim()
		change(c)
		if _, err := r.ReadAttempt(context.Background(), hostclaim.Observed{Host: "shop.example", Claim: c}); err == nil {
			t.Fatalf("%s: read", name)
		}
	}
}

// Finding 4: a relocation target's route is the nested layout, and the
// files and env paths are the instance directory's.
func TestRelocationRouteIsNestedAndPathsAgree(t *testing.T) {
	dd := "/data"
	rt := provision.RouteFor(provision.Record{Host: "shop.example", App: "shop", Account: "acct", Channel: "stable"}, dd, "", true)
	if rt.DBPath != provision.NestedDBPath(dd, "shop.example") || rt.Socket != provision.NestedSocket("shop.example") {
		t.Fatalf("not nested: %+v", rt)
	}
	p := relocationPathsFor(dd, rt)
	dir := provision.InstanceDir(dd, "shop.example")
	if p.FilesDir != filepath.Join(dir, "shop.example") || p.EnvPath != filepath.Join(dir, "shop.example.env") {
		t.Fatalf("paths %+v", p)
	}
	if _, err := claimIsolatedPaths(map[string]string{"data": dd}, "shop.example", ClaimLaunchInputs{DBPath: rt.DBPath, Limit: cgroup.Limit{MemoryMax: cgroup.TierDefault.MemoryMax}}); err != nil {
		t.Fatalf("the isolated launch refuses the minted route: %v", err)
	}
}

// Finding 7, ruling 48: root installs the relocation attempt reader only
// with region HA on; its launch capability answers for kind relocating
// only then.
func TestRootInstallsTheRelocationReaderOnlyWithRegionHA(t *testing.T) {
	journal, err := hostbox.OpenLaunchJournal(filepath.Join(t.TempDir(), "launch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	inner := stopKernelFunc(func(context.Context, hostguard.FenceTarget, StopInventory, DrainAcknowledgement) (StopKernelEvidence, error) {
		return StopKernelEvidence{}, nil
	})
	root := ClaimRootHTTP{Launches: journal, Stop: ClaimStopHTTP{Authenticate: func(context.Context, net.Conn) (StopPeer, error) { return StopPeer{}, nil },
		Coordinator: ClaimStopCoordinator{Kernel: inner, Guard: hostguard.Guard{DataDir: "/data", Claims: &launchClaims{}}}}}
	actor := func(context.Context) (hostbox.Actor, error) { return hostbox.Actor{}, nil }
	saved := claimLaunchEnv
	t.Cleanup(func() { claimLaunchEnv = saved })
	q := hostbox.RoleLaunchRequest{V: hostbox.RoleLaunchV, Op: hostbox.RoleLaunchCapability, Kind: hostclaim.KindRelocating}
	for _, on := range []bool{true, false} {
		value := ""
		if on {
			value = "1"
		}
		claimLaunchEnv = func(k string) string {
			if k == "CARLOS_REGION_HA" {
				return value
			}
			return ""
		}
		wrapped, err := claimLaunchFor(root, actor, map[string]string{"opt": "/opt/carlos", "data": "/data"})
		if err != nil {
			t.Fatal(err)
		}
		reader, installed := wrapped.Launch.Attempts[hostclaim.KindRelocating].(relocationAttemptReader)
		if installed != on || (on && reader.DataDir != "/data") || (!on && wrapped.Launch.Attempts != nil) {
			t.Fatalf("region HA %v: attempts %+v", on, wrapped.Launch.Attempts)
		}
		f := newLaunchFixture(t, servingOp())
		f.root.Attempts = wrapped.Launch.Attempts
		_, err = f.root.Serve(t.Context(), f.peer, q)
		if on && err != nil {
			t.Fatalf("the relocating capability with region HA on: %v", err)
		}
		if !on && !errors.Is(err, hostbox.ErrUnsupported) {
			t.Fatalf("the relocating capability with region HA off: %v", err)
		}
	}
}
```

`internal/host/relocationowners_test.go` (new):

```go
package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/genselect"
	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/hostguard"
	"github.com/carlosframework/platform/internal/hostrelocate"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/lease/leasetest"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/superfly/ltx"
)

const (
	roHost = "shop.example"
	roOp   = "rel-1"
	roP    = "P1"
)

var roProbe = activator.StartPolicy{MaxStarts: 5, Window: 30 * time.Second, Probe: true}

// roReleases is the release authority the owners verify a drain's release
// with; it records every call.
type roReleases struct {
	calls int
	err   error
}

func (r *roReleases) VerifyRelease(context.Context, hostclaim.Claim, hostclaim.Release) error {
	r.calls++
	return r.err
}

// roFiles is moves' C8 provider: it records each Establish under the work
// it is given.
type roFiles struct{ established []string }

func (f *roFiles) Establish(ctx context.Context, o hostclaim.Observed, in ClaimLaunchInputs, work hostwrite.Work) error {
	return work.With(ctx, in.Identity, func() error {
		f.established = append(f.established, fmt.Sprintf("%s@%d", o.Host, o.Claim.Holder.Session))
		return nil
	})
}

// roFixture is a relocation target at relocating/probing, P built and not
// opened: the claim as the participant's ToProbing leaves it, P's snapshot,
// anchor and install manifest in the versioned bucket, P's prepared files
// manifest in the data bucket, and the wake inputs bound as RelocationSource
// binds them.
type roFixture struct {
	t        *testing.T
	claims   *release.DirStore
	files    *release.DirStore
	bucket   *leasetest.VersionedBucket
	releases *roReleases
	c8       *roFiles
	inputs   *RelocationWakeInputs
	route    registry.Route
	manifest moves.InstallManifest
	seq      int
	stamp    uint64
}

type roOptions struct {
	empty    bool // an evidenced empty pin: no snapshot, no install manifest
	failover bool // no journaled release; the source lost and fenced
}

func newROFixture(t *testing.T, o roOptions) *roFixture {
	t.Helper()
	ctx := t.Context()
	f := &roFixture{t: t, claims: release.NewDirStore(t.TempDir()), files: release.NewDirStore(t.TempDir()), bucket: leasetest.NewVersionedBucket(), releases: &roReleases{}, c8: &roFiles{}}
	f.bucket.AddBucket("data")
	created := time.Date(2026, 10, 7, 1, 0, 0, 0, time.UTC)
	enrollment := strings.Repeat("a", 32)
	nh := hostclaim.NewHolder{Family: "instance", Key: "apps/acct/app/instances/" + roHost + ".json", Account: "acct", App: "app", Host: roHost, Region: "ie", RecordRegion: "ie", CreatedAt: created}
	body := []byte(`{"host":"` + roHost + `","account":"acct","app":"app","region":"ie","created_at":"2026-10-07T01:00:00Z"}`)
	obs, err := hostclaim.Read(ctx, f.claims, roHost)
	if err != nil {
		t.Fatal(err)
	}
	for _, tr := range []func(*hostclaim.Claim) error{
		hostclaim.BeginCreateOn(nh, body, "c1", "console", created, hostclaim.ExecutorSelection{Box: "src", Enrollment: enrollment}),
		hostclaim.CompleteCreate("c1", "src"),
		hostclaim.AdmitWriter(hostclaim.Admission{Box: "src", Mode: "cold", NewGeneration: "g1", Region: "ie", KeepStamp: true}),
	} {
		if obs, err = hostclaim.Update(ctx, f.claims, obs, tr); err != nil {
			t.Fatal(err)
		}
	}
	h := obs.Claim.Holder
	prefix := moves.GenerationPrefix(h.Location, roP)
	auth := hostclaim.PreparedAuthority{Generation: roP, SourceFilesSeq: 5}
	ref := hostclaim.RecoveryPin{Key: "control/relocations/" + roHost + "/" + roOp + "/pin-1.json", SHA256: strings.Repeat("e", 64), Generation: "g1", FilesSeq: 5, Release: "v1"}
	if o.empty {
		ref.Empty = true
	} else {
		ref.MaxTXID = 42
		snap, anchor := moves.SnapshotKey(prefix, 42), moves.AnchorKey(prefix, 42)
		f.manifest = moves.InstallManifest{V: 1, Op: roOp, Host: roHost, N: 42, SnapshotKey: snap, SnapshotVersion: f.bucket.Put("data", snap, ltxHeader(t, 1, 42)), SnapshotCRC64: 7,
			AnchorKey: anchor, AnchorVersion: f.bucket.Put("data", anchor, ltxHeader(t, 42, 42)), IntegrityCheck: "ok", DBSHA256: strings.Repeat("d", 64)}
		raw, _ := json.Marshal(f.manifest)
		f.bucket.Put("data", moves.InstallManifestKey(prefix), raw)
		sum := sha256.Sum256(raw)
		auth.InstallManifest, auth.SHA256, auth.SnapshotTXID = moves.InstallManifestKey(prefix), hex.EncodeToString(sum[:]), 42
	}
	pm, _ := json.Marshal(hostfiles.Manifest{V: hostfiles.ManifestVersion, Entries: map[string]hostfiles.Entry{}, Platform: map[string]hostfiles.Entry{}})
	if _, err := f.files.Put(ctx, hostfiles.ManifestKey(h.Location+"/files/"+roP+"/"), pm, ""); err != nil {
		t.Fatal(err)
	}
	pmSum := sha256.Sum256(pm)
	auth.FilesManifestSHA256 = hex.EncodeToString(pmSum[:])
	if obs, err = hostclaim.Update(ctx, f.claims, obs, func(c *hostclaim.Claim) error {
		f.stamp = c.Gen + 1
		c.Holder.Stamp = f.stamp
		auth.InstallStamp = f.stamp
		stamp := strconv.FormatUint(f.stamp, 10)
		journal := map[string]string{"pin": string(mustJSON(t, ref)), "prepared": roP, "install_stamp": stamp, "install_release": "v1",
			"prepared_authority": string(mustJSON(t, auth)), "probing_since": created.Add(time.Hour).Format(time.RFC3339Nano),
			"exec_ack.src": `{"op":"rel-1"}`, "exec_ack.dst": `{"op":"rel-1"}`,
			"local_install": string(mustJSON(t, hostclaim.LocalInstall{Box: "dst", Enrollment: enrollment, InstallStamp: f.stamp, JournalSHA256: strings.Repeat("c", 64)}))}
		if !o.failover {
			journal["release"] = string(mustJSON(t, hostclaim.Release{ReleasedBy: "src", Enrollment: enrollment, Generation: c.Holder.Generation, Session: c.Holder.Session, FinalTXID: ref.MaxTXID, ManifestSeq: 5, Receipt: "r", ReceiptSHA256: strings.Repeat("f", 64)}))
		} else {
			c.Lost = []string{"src"}
			journal["fence.src"] = "control/hosts/" + roHost + "/fences/src.json"
		}
		c.Op = hostclaim.Op{Kind: hostclaim.KindRelocating, ID: roOp, Phase: hostclaim.PhaseRelocatingProbing, Exec: "dst", Participants: []string{"src", "dst"},
			Intent: map[string]string{"region": "ie", "source_box": "src", "target_box": "dst", "target_enrollment": enrollment}, Journal: journal}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f.route = registry.Route{Host: roHost, Kind: "instance", App: "app", Account: "acct", Status: "relocating", HoldOp: roOp, DBPath: provision.NestedDBPath("/data", roHost), Socket: provision.NestedSocket(roHost)}
	f.inputs = &RelocationWakeInputs{
		Launch: func(context.Context, registry.Route) (ClaimServingLaunch, error) {
			return ClaimServingLaunch{Identity: hostwrite.Identity{Config: "sha256:config", Release: "sha256:release"}, Executable: "/opt/carlos/live/" + roHost, ExecutableSHA256: strings.Repeat("b", 64), Version: "v1"}, nil
		},
		FilesManifest: f.c8, Markers: plan9D5Markers{f.bucket}, Claims: f.claims, FilesStore: f.files, Data: f.bucket, Bucket: "data", Region: "ie", Box: "dst",
		NewID: func() string { f.seq++; return fmt.Sprintf("fresh%d", f.seq) }, Now: func() time.Time { return created.Add(2 * time.Hour) }, Releases: f.releases}
	return f
}

func ltxHeader(t *testing.T, min, max uint64) []byte {
	t.Helper()
	body, err := (&ltx.Header{Version: ltx.Version, Flags: ltx.HeaderFlagNoChecksum, PageSize: 4096, MinTXID: ltx.TXID(min), MaxTXID: ltx.TXID(max)}).MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func (f *roFixture) read() hostclaim.Observed {
	f.t.Helper()
	o, err := hostclaim.Read(f.t.Context(), f.claims, roHost)
	if err != nil {
		f.t.Fatal(err)
	}
	return o
}

func (f *roFixture) update(tr func(*hostclaim.Claim) error) hostclaim.Observed {
	f.t.Helper()
	o, err := hostclaim.Update(f.t.Context(), f.claims, f.read(), tr)
	if err != nil {
		f.t.Fatal(err)
	}
	return o
}

// admit counts the attempt and applies the selected admission with the
// claim's own CAS, as the participant and the wake do.
func (f *roFixture) admit(o hostclaim.Observed, in ClaimLaunchInputs) hostclaim.Observed {
	f.t.Helper()
	counted, err := hostclaim.Update(f.t.Context(), f.claims, o, hostclaim.BeginProbeAttempt(roOp, "dst"))
	if err != nil {
		f.t.Fatal(err)
	}
	in.Admission.ObservedSession, in.Admission.ObservedGeneration = counted.Claim.Holder.Session, counted.Claim.Holder.Generation
	admitted, err := hostclaim.Update(f.t.Context(), f.claims, counted, hostclaim.AdmitWriter(in.Admission))
	if err != nil {
		f.t.Fatal(err)
	}
	return admitted
}

// C4, ruling 47: P's first opening is cold into P, keeping the install
// stamp, prepared from P's snapshot, and certified only by this
// operation's verified release; a failover's opening is not certified; an
// empty pin's opening is empty, with no baseline.
func TestRelocationSelectCertifiesOnlyPsOpeningAfterItsRelease(t *testing.T) {
	ctx := t.Context()
	t.Run("a drain's release", func(t *testing.T) {
		f := newROFixture(t, roOptions{})
		o := f.read()
		in, err := f.inputs.Select(ctx, f.route, o, roProbe)
		if err != nil {
			t.Fatal(err)
		}
		h := o.Claim.Holder
		want := hostclaim.Admission{ObservedOpID: roOp, ObservedPhase: hostclaim.PhaseRelocatingProbing, ObservedSession: h.Session, ObservedGeneration: h.Generation,
			Box: "dst", Mode: "cold", NewGeneration: roP, KeepStamp: true, PredecessorCertified: true, Region: "ie", PredecessorRegion: "ie", RemoteMaxTXID: 42}
		if !reflect.DeepEqual(in.Admission, want) {
			t.Fatalf("admission:\n got %+v\nwant %+v", in.Admission, want)
		}
		if !in.Prepared || in.Empty || in.Baseline == nil || in.Baseline.Generation != roP || in.Baseline.MaxTXID != 42 || f.releases.calls != 1 {
			t.Fatalf("prepared=%v empty=%v baseline=%+v release checks=%d", in.Prepared, in.Empty, in.Baseline, f.releases.calls)
		}
		if in.DBPath != f.route.DBPath || in.Version != "v1" || len(in.Roles) != 1 || in.Roles[0] != "main" || in.ReadyPath != "/" {
			t.Fatalf("launch inputs %+v", in)
		}
		f.releases.err = errors.New("the receipt does not verify")
		if _, err := f.inputs.Select(ctx, f.route, o, roProbe); !errors.Is(err, f.releases.err) {
			t.Fatalf("an unverified release certified: %v", err)
		}
	})
	t.Run("a failover", func(t *testing.T) {
		f := newROFixture(t, roOptions{failover: true})
		in, err := f.inputs.Select(ctx, f.route, f.read(), roProbe)
		if err != nil {
			t.Fatal(err)
		}
		if in.Admission.PredecessorCertified || !in.Admission.KeepStamp || in.Admission.NewGeneration != roP || f.releases.calls != 0 {
			t.Fatalf("failover admission %+v (release checks %d)", in.Admission, f.releases.calls)
		}
	})
	t.Run("an empty pin", func(t *testing.T) {
		f := newROFixture(t, roOptions{empty: true})
		in, err := f.inputs.Select(ctx, f.route, f.read(), roProbe)
		if err != nil {
			t.Fatal(err)
		}
		if !in.Empty || in.Prepared || in.Baseline != nil || in.Admission.NewGeneration != roP || !in.Admission.KeepStamp || in.Admission.RemoteMaxTXID != 0 {
			t.Fatalf("empty opening %+v", in)
		}
		if err := f.inputs.EmptyAuthority(ctx, f.read(), in); err != nil {
			t.Fatalf("the evidenced empty pin: %v", err)
		}
	})
}

// P is opened once. After its opening every attempt is a fresh generation
// from the predecessor, keeping no stamp, never certified, and evidence for
// P's opening is refused on the opened claim.
func TestRelocationSelectNeverReopensP(t *testing.T) {
	f := newROFixture(t, roOptions{})
	ctx := t.Context()
	first, err := f.inputs.Select(ctx, f.route, f.read(), roProbe)
	if err != nil {
		t.Fatal(err)
	}
	opened := f.admit(f.read(), first)
	if !hostclaim.PreparedOpened(opened.Claim) || opened.Claim.Holder.Stamp != f.stamp {
		t.Fatalf("P's opening: %+v", opened.Claim.Holder)
	}
	again, err := f.inputs.Select(ctx, f.route, opened, roProbe)
	if err != nil {
		t.Fatal(err)
	}
	a := again.Admission
	if a.NewGeneration != "fresh1" || a.KeepStamp || a.PredecessorCertified || again.Prepared || a.ObservedGeneration != roP || a.ObservedSession != opened.Claim.Holder.Session {
		t.Fatalf("the later attempt %+v prepared=%v", a, again.Prepared)
	}
	if err := f.inputs.AdmissionEvidence(ctx, opened, again.Admission, again.Baseline); err != nil {
		t.Fatalf("the later attempt's evidence: %v", err)
	}
	reopen := again.Admission
	reopen.NewGeneration, reopen.KeepStamp = roP, true
	if err := f.inputs.AdmissionEvidence(ctx, opened, reopen, first.Baseline); !errors.Is(err, hostbox.ErrChanged) {
		t.Fatalf("P reopened: %v", err)
	}
}

// The inputs serve only this box's relocation probe, of the pinned
// release, at a nested route.
func TestRelocationSelectRefusesEverythingButThisBoxsProbe(t *testing.T) {
	ctx := t.Context()
	for name, tc := range map[string]struct {
		claim  func(*hostclaim.Claim) error
		policy activator.StartPolicy
		route  func(*registry.Route)
		launch string
		want   error
	}{
		"installed":           {claim: func(c *hostclaim.Claim) error { c.Op.Phase = hostclaim.PhaseInstalled; return nil }, policy: roProbe, want: hostrelocate.ErrRefused},
		"another executor":    {claim: func(c *hostclaim.Claim) error { c.Op.Exec, c.Op.Intent["target_box"] = "src", "src"; return nil }, policy: roProbe, want: hostrelocate.ErrRefused},
		"stuck":               {claim: func(c *hostclaim.Claim) error { c.Op.Journal["stuck"] = "an operator"; return nil }, policy: roProbe, want: hostrelocate.ErrRefused},
		"not a probe":         {policy: activator.StartPolicy{MaxStarts: 5, Window: time.Minute}, want: hostrelocate.ErrRefused},
		"another release":     {policy: roProbe, launch: "v2", want: hostrelocate.ErrRefused},
		"a relative database": {policy: roProbe, route: func(rt *registry.Route) { rt.DBPath = "shop.db" }, want: hostbox.ErrUnsupported},
		"another host":        {policy: roProbe, route: func(rt *registry.Route) { rt.Host = "other.example" }, want: hostbox.ErrUnsupported},
	} {
		t.Run(name, func(t *testing.T) {
			f := newROFixture(t, roOptions{})
			if tc.claim != nil {
				f.update(tc.claim)
			}
			rt := f.route
			if tc.route != nil {
				tc.route(&rt)
			}
			if tc.launch != "" {
				launch := f.inputs.Launch
				f.inputs.Launch = func(ctx context.Context, rt registry.Route) (ClaimServingLaunch, error) {
					l, err := launch(ctx, rt)
					l.Version = tc.launch
					return l, err
				}
			}
			if _, err := f.inputs.Select(ctx, rt, f.read(), tc.policy); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}

// Ruling 47: P's opening is bound to its observation, its certified
// baseline (P's snapshot at the pin's N) and P's prepared files manifest by
// the digest prepared_authority journals, read again.
func TestRelocationAdmissionEvidenceBindsTheBaselineAndThePreparedManifest(t *testing.T) {
	ctx := t.Context()
	f := newROFixture(t, roOptions{})
	o := f.read()
	in, err := f.inputs.Select(ctx, f.route, o, roProbe)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.inputs.AdmissionEvidence(ctx, o, in.Admission, in.Baseline); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*hostclaim.Admission, *genselect.Plan){
		"a stale baseline":    func(a *hostclaim.Admission, p *genselect.Plan) { p.MaxTXID, a.RemoteMaxTXID = 41, 41 },
		"another generation":  func(_ *hostclaim.Admission, p *genselect.Plan) { p.Generation = "g1" },
		"stamp not kept":      func(a *hostclaim.Admission, _ *genselect.Plan) { a.KeepStamp = false },
		"not certified":       func(a *hostclaim.Admission, _ *genselect.Plan) { a.PredecessorCertified = false },
		"another box":         func(a *hostclaim.Admission, _ *genselect.Plan) { a.Box = "src" },
		"sealed coverage":     func(a *hostclaim.Admission, _ *genselect.Plan) { a.Coverage = "sealed" },
		"another region":      func(a *hostclaim.Admission, _ *genselect.Plan) { a.Region = "uk" },
		"another session":     func(a *hostclaim.Admission, _ *genselect.Plan) { a.ObservedSession++ },
		"warm":                func(a *hostclaim.Admission, _ *genselect.Plan) { a.Mode = "warm" },
		"lost writes claimed": func(a *hostclaim.Admission, _ *genselect.Plan) { a.AdditionalWritesLost = []hostclaim.WritesLost{{}} },
	} {
		a, p := in.Admission, *in.Baseline
		mutate(&a, &p)
		if err := f.inputs.AdmissionEvidence(ctx, o, a, &p); !errors.Is(err, hostbox.ErrChanged) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// P's files manifest replaced after the build: the digest no longer
	// matches the authority.
	key := hostfiles.ManifestKey(o.Claim.Holder.Location + "/files/" + roP + "/")
	_, etag, err := f.files.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	other, _ := json.Marshal(hostfiles.Manifest{V: hostfiles.ManifestVersion, Seq: 0, Entries: map[string]hostfiles.Entry{"x": {Seq: 1, Deleted: true}}, Platform: map[string]hostfiles.Entry{}})
	if _, err := f.files.Put(ctx, key, other, etag); err != nil {
		t.Fatal(err)
	}
	if err := f.inputs.AdmissionEvidence(ctx, o, in.Admission, in.Baseline); !errors.Is(err, hostbox.ErrChanged) {
		t.Fatalf("another files manifest: %v", err)
	}
	// An empty pin's opening has no baseline; a non-empty one must.
	e := newROFixture(t, roOptions{empty: true})
	eo := e.read()
	ein, err := e.inputs.Select(ctx, e.route, eo, roProbe)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.inputs.AdmissionEvidence(ctx, eo, ein.Admission, nil); err != nil {
		t.Fatalf("the empty opening: %v", err)
	}
	if err := f.inputs.AdmissionEvidence(ctx, o, in.Admission, nil); !errors.Is(err, hostbox.ErrChanged) {
		t.Fatalf("a non-empty opening without its baseline: %v", err)
	}
}

// Ruling 41: one admitted session is bound to one record attempt k (the
// claim's probe_attempts.<box>); the attempt's first app start is kept
// across restarts; a start is reserved, settled and re-reserved under the
// same session; a session bound to k is refused once the record moves on.
// The journal is keyed by op (ruling 44).
func TestRelocationProbeAttemptsBindOneSessionPerRecordAttempt(t *testing.T) {
	ctx := t.Context()
	f := newROFixture(t, roOptions{})
	in, err := f.inputs.Select(ctx, f.route, f.read(), roProbe)
	if err != nil {
		t.Fatal(err)
	}
	admitted := f.admit(f.read(), in)
	h := admitted.Claim.Holder
	dataDir := t.TempDir()
	now := time.Date(2026, 10, 7, 4, 0, 0, 0, time.UTC)
	p := &relocationProbeAttempts{Claims: f.claims, DataDir: dataDir, Box: "dst", NewID: f.inputs.NewID, Now: func() time.Time { return now }}
	owner := hostguard.FenceTarget{Region: "ie", Host: roHost, Incarnation: h.Incarnation, Stamp: h.Stamp, Session: h.Session, Box: "dst", Enrollment: strings.Repeat("a", 32), BootID: "boot", ControllerID: "ctl"}
	s := OperationStart{Admitted: admitted, Policy: roProbe, Inputs: in, Owner: owner}
	opened, err := p.OpenProbe(ctx, s, now)
	if err != nil || !opened.Equal(now) {
		t.Fatalf("open %v %v", opened, err)
	}
	if again, err := p.OpenProbe(ctx, s, now.Add(time.Minute)); err != nil || !again.Equal(now) {
		t.Fatalf("a restart moved the attempt's first start: %v %v", again, err)
	}
	if err := p.Reserve(ctx, s, 0); err != nil {
		t.Fatal(err)
	}
	a := p.CurrentAttempt(s)
	if a.ID == "" || a.Session != h.Session || a.Box != "dst" || a.ControllerID != "ctl" {
		t.Fatalf("the reservation %+v", a)
	}
	if got, err := (relocationAttemptReader{DataDir: dataDir}).ReadAttempt(ctx, admitted); err != nil || got != a {
		t.Fatalf("root reads %+v %v", got, err)
	}
	if err := p.Reserve(ctx, s, 0); err != nil || p.CurrentAttempt(s) != a {
		t.Fatalf("a repeated reservation: %v", err)
	}
	if err := p.Reserve(ctx, s, 1); !errors.Is(err, hostbox.ErrChanged) {
		t.Fatalf("a restart before the first start settled: %v", err)
	}
	if err := p.Failed(ctx, s, 0); err != nil {
		t.Fatal(err)
	}
	if err := p.Reserve(ctx, s, 1); err != nil {
		t.Fatalf("the restart after a failed start: %v", err)
	}
	if b := p.CurrentAttempt(s); b.Session != h.Session || b.LaunchInputs != a.LaunchInputs {
		t.Fatalf("the restart %+v", b)
	}
	path, _ := relocationAttemptsPath(dataDir, roOp)
	if strings.Contains(path, roHost) || filepath.Base(filepath.Dir(path)) != roOp {
		t.Fatalf("the journal path %s", path)
	}
	// The record attempt moves on with the same session admitted: the
	// session is bound to attempt 1 and refused for attempt 2.
	moved := f.update(func(c *hostclaim.Claim) error { c.Op.Journal["probe_attempts.dst"] = "2"; return nil })
	s.Admitted = moved
	if err := p.Reserve(ctx, s, 0); !errors.Is(err, hostbox.ErrChanged) {
		t.Fatalf("one session, two record attempts: %v", err)
	}
	// Another session than the admitted writer is refused before any journal.
	other := OperationStart{Admitted: admitted, Policy: roProbe, Inputs: in, Owner: owner}
	other.Owner.Session++
	if _, err := p.OpenProbe(ctx, other, now); !errors.Is(err, hostbox.ErrChanged) {
		t.Fatalf("another session: %v", err)
	}
}

// The admission hooks: before P's first admission the source's release is
// verified at its receipt (a drain) or its fence is journaled with the
// source lost (a failover); after it, this box's install journal is the
// receipt's and P keeps the install stamp.
func TestRelocationAdmissionHooksVerifyReleaseAndInstall(t *testing.T) {
	ctx := t.Context()
	releases := &roReleases{}
	before := relocationBeforeAdmission("dst", releases)
	f := newROFixture(t, roOptions{})
	if err := before(ctx, f.read()); err != nil || releases.calls != 1 {
		t.Fatalf("a drain's release: %v (%d checks)", err, releases.calls)
	}
	releases.err = errors.New("no receipt")
	if err := before(ctx, f.read()); !errors.Is(err, releases.err) {
		t.Fatalf("an unverified release: %v", err)
	}
	g := newROFixture(t, roOptions{failover: true})
	if err := before(ctx, g.read()); err != nil {
		t.Fatalf("a fenced failover: %v", err)
	}
	unfenced := g.update(func(c *hostclaim.Claim) error { delete(c.Op.Journal, "fence.src"); return nil })
	if err := before(ctx, unfenced); !errors.Is(err, hostrelocate.ErrRefused) {
		t.Fatalf("neither release nor fence: %v", err)
	}
	if err := relocationBeforeAdmission("other", releases)(ctx, f.read()); !errors.Is(err, hostbox.ErrChanged) {
		t.Fatalf("another box: %v", err)
	}

	// After: the install journal at the receipt's digest.
	dataDir := t.TempDir()
	after := relocationAfterAdmission(dataDir, "dst")
	in, err := f.inputs.Select(ctx, f.route, f.read(), roProbe)
	if err != nil {
		t.Fatal(err)
	}
	prior := f.read()
	path, _ := relocationInstallPath(dataDir, roOp)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	journal := []byte(`{"v":1,"host":"shop.example","op":"rel-1"}`)
	if err := os.WriteFile(path, journal, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(journal)
	f.update(func(c *hostclaim.Claim) error {
		var l hostclaim.LocalInstall
		_ = json.Unmarshal([]byte(c.Op.Journal["local_install"]), &l)
		l.JournalSHA256 = hex.EncodeToString(sum[:])
		c.Op.Journal["local_install"] = string(mustJSON(t, l))
		return nil
	})
	admitted := f.admit(f.read(), in)
	if err := after(ctx, prior, admitted); err != nil {
		t.Fatalf("after P's opening: %v", err)
	}
	if err := os.WriteFile(path, []byte(`{"v":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := after(ctx, prior, admitted); !errors.Is(err, hostbox.ErrChanged) {
		t.Fatalf("another install journal: %v", err)
	}
	if err := relocationAfterAdmission(dataDir, "src")(ctx, prior, admitted); !errors.Is(err, hostbox.ErrChanged) {
		t.Fatalf("another box's admission: %v", err)
	}
}

// relocationProbeActivator is the activator's probe and fence, recorded.
type relocationProbeActivator struct {
	probes []activator.ProbeConfig
	result activator.ProbeResult
	err    error
}

func (a *relocationProbeActivator) ProbeWake(_ context.Context, pc activator.ProbeConfig) (activator.ProbeResult, error) {
	a.probes = append(a.probes, pc)
	return a.result, a.err
}

// The probe attempt never fences: a fence asked of this double fails the
// test's call with an error naming it, and lifts nothing.
func (a *relocationProbeActivator) FenceAndStopAs(context.Context, string, uint64, string) (*activator.StopEvidence, error) {
	return nil, errors.New("the probe attempt asked for a fence")
}

func (a *relocationProbeActivator) LiftFenceAs(string, uint64, string) bool { return false }

// One probe attempt is one ProbeWake, bounded by the probe deadline,
// carrying P's install manifest on P's opening; a failed or overdue
// attempt is not passed, and any other error is returned.
func TestRelocationAdmitRunsOneProbeAttempt(t *testing.T) {
	ctx := t.Context()
	f := newROFixture(t, roOptions{})
	act := &relocationProbeActivator{result: activator.ProbeResult{Session: 99}}
	admit := ClaimAssembly{}.relocationAdmit(RelocationAssemblyConfig{Activator: act, Versions: f.bucket, Bucket: "data"})
	o := f.read()
	session, passed, err := admit(ctx, o, true)
	if err != nil || !passed || session != 99 || len(act.probes) != 1 {
		t.Fatalf("passed: %d %v %v", session, passed, err)
	}
	pc := act.probes[0]
	since, _ := time.Parse(time.RFC3339Nano, o.Claim.Op.Journal["probing_since"])
	if pc.Host != roHost || pc.Op != roOp || pc.HoldOp != roOp || !pc.Deadline.Equal(since.Add(hostrelocate.ProbeDeadline)) || pc.Prepared == nil || *pc.Prepared != f.manifest {
		t.Fatalf("probe config %+v", pc)
	}
	for _, failed := range []error{activator.ErrProbeFailed, activator.ErrAttemptOver} {
		act.err = failed
		if _, passed, err := admit(ctx, o, true); passed || err != nil {
			t.Fatalf("%v: passed=%v %v", failed, passed, err)
		}
	}
	act.err = errors.New("the activator is closing")
	if _, _, err := admit(ctx, o, true); !errors.Is(err, act.err) {
		t.Fatalf("another error: %v", err)
	}
	if _, _, err := admit(ctx, o, false); !errors.Is(err, hostrelocate.ErrRefused) {
		t.Fatalf("certification disagreed: %v", err)
	}
	if n := len(act.probes); n != 4 {
		t.Fatalf("%d probes, want 4", n)
	}
}

// Rulings 37 and 39: with moves' C8 provider bound, Open returns the
// complete owner set and the two refusals; the relocating dispatch binds.
// Without the region's bucket or a store constructor it is unavailable,
// and a nil source is refused before it is locked.
func TestRelocationSourceOpensACompleteOwnerSet(t *testing.T) {
	ctx := t.Context()
	var opened []string
	src := &RelocationSource{DataDir: t.TempDir(), FilesStore: func(_ context.Context, bucket string) (release.Store, error) {
		opened = append(opened, bucket)
		return release.NewDirStore(t.TempDir()), nil
	}}
	src.SetServingSources(ClaimServingSources{
		Launch:  func(context.Context, registry.Route) (ClaimServingLaunch, error) { return ClaimServingLaunch{}, nil },
		Markers: plan9D5Markers{leasetest.NewVersionedBucket()},
		Files:   &roFiles{},
	})
	actor := hostbox.Actor{Box: "dst", Bucket: "data-ie", Region: "ie"}
	owners, refusals, err := src.Open(ctx, release.NewDirStore(t.TempDir()), &fakeVersioned{}, actor)
	if err != nil {
		t.Fatal(err)
	}
	if owners.zero() || !owners.complete() || owners.Operations == nil || owners.Policy == nil || owners.BeforeAdmission == nil || owners.AfterAdmission == nil || len(refusals) != 2 {
		t.Fatalf("owners %+v refusals %d", owners, len(refusals))
	}
	if len(opened) != 1 || opened[0] != "data-ie" {
		t.Fatalf("the files store was opened for %v", opened)
	}
	if bound, err := claimRelocationC1(plan11Env("1", "1"), true, owners); !bound || err != nil {
		t.Fatalf("the relocating dispatch did not bind: %v %v", bound, err)
	}
	if _, _, err := src.Open(ctx, release.NewDirStore(t.TempDir()), &fakeVersioned{}, hostbox.Actor{Box: "dst", Region: "ie"}); !errors.Is(err, hostwrite.ErrUnavailable) {
		t.Fatalf("no bucket: %v", err)
	}
	var none *RelocationSource
	if _, _, err := none.Open(ctx, release.NewDirStore(t.TempDir()), &fakeVersioned{}, actor); !errors.Is(err, hostwrite.ErrUnavailable) {
		t.Fatalf("a nil source: %v", err)
	}
}

// Finding 11 (C8): without moves' files-manifest provider the source opens
// no owners, and the dispatcher keeps relocating refused.
func TestRelocationStaysUnboundWithoutTheC8Provider(t *testing.T) {
	src := &RelocationSource{DataDir: t.TempDir(), FilesStore: func(context.Context, string) (release.Store, error) { return release.NewDirStore(t.TempDir()), nil }}
	src.SetServingSources(ClaimServingSources{Launch: func(context.Context, registry.Route) (ClaimServingLaunch, error) { return ClaimServingLaunch{}, nil }, Markers: nil})
	owners, refusals, err := src.Open(context.Background(), release.NewDirStore(t.TempDir()), &fakeVersioned{}, hostbox.Actor{Box: "dst", Bucket: "data-ie", Region: "ie"})
	if err != nil || !owners.zero() || refusals != nil {
		t.Fatalf("opened without C8: %+v %v %v", owners, refusals, err)
	}
	bound, err := claimRelocationC1(plan11Env("1", "1"), true, owners)
	if bound || err != nil {
		t.Fatalf("relocating bound without C8: %v %v", bound, err)
	}
}
```

`internal/host/relocationwake_test.go` (new):

```go
package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/genselect"
	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/lease/leasetest"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// Finding 6, ruling 47: P's first probe publishes through the shared
// assembly. The claim's own runtime (the recovery fixture's controller)
// admits P's opening through the relocation dispatch, binds region HA's
// attempt journal to the probe start, and Materialize, under the admitted
// spawn selection, runs moves' C8 Establish and writes P's marker: P as
// the marker's op, the install manifest's pin, prepared_authority's
// digest. Publish (the pre-replication call) finds that marker and
// records the receipt; PublicationEvidence then passes. Publish without
// Materialize's fence refuses.
func TestRelocationFirstProbePublishesThroughTheAssembly(t *testing.T) {
	f := newRecoveryFixture(t)
	ctx := t.Context()
	bucket := leasetest.NewVersionedBucket()
	bucket.AddBucket("data")
	files := release.NewDirStore(t.TempDir())
	o := f.read()
	h := o.Claim.Holder
	prefix := moves.GenerationPrefix(h.Location, roP)
	snap, anchor := moves.SnapshotKey(prefix, 42), moves.AnchorKey(prefix, 42)
	im := moves.InstallManifest{V: 1, Op: roOp, Host: recoveryHost, N: 42, SnapshotKey: snap, SnapshotVersion: bucket.Put("data", snap, ltxHeader(t, 1, 42)), SnapshotCRC64: 7,
		AnchorKey: anchor, AnchorVersion: bucket.Put("data", anchor, ltxHeader(t, 42, 42)), IntegrityCheck: "ok", DBSHA256: strings.Repeat("d", 64)}
	imRaw := mustJSON(t, im)
	bucket.Put("data", moves.InstallManifestKey(prefix), imRaw)
	pm := mustJSON(t, hostfiles.Manifest{V: hostfiles.ManifestVersion, Entries: map[string]hostfiles.Entry{}, Platform: map[string]hostfiles.Entry{}})
	if _, err := files.Put(ctx, hostfiles.ManifestKey(h.Location+"/files/"+roP+"/"), pm, ""); err != nil {
		t.Fatal(err)
	}
	imSum, pmSum := sha256.Sum256(imRaw), sha256.Sum256(pm)
	auth := hostclaim.PreparedAuthority{Generation: roP, InstallManifest: moves.InstallManifestKey(prefix), SHA256: hex.EncodeToString(imSum[:]), SnapshotTXID: 42, SourceFilesSeq: 5, FilesManifestSHA256: hex.EncodeToString(pmSum[:])}
	ref := hostclaim.RecoveryPin{Key: "control/relocations/" + recoveryHost + "/" + roOp + "/pin-1.json", SHA256: strings.Repeat("e", 64), Generation: h.Generation, MaxTXID: 42, FilesSeq: 5, Release: "v1"}
	o, err := hostclaim.Update(ctx, f.claims, o, func(c *hostclaim.Claim) error {
		c.Holder.Stamp = c.Gen + 1
		auth.InstallStamp = c.Holder.Stamp
		c.Op = hostclaim.Op{Kind: hostclaim.KindRelocating, ID: roOp, Phase: hostclaim.PhaseRelocatingProbing, Exec: "box-1", Participants: []string{"box-0", "box-1"},
			Intent: map[string]string{"region": "ie", "source_box": "box-0", "target_box": "box-1", "target_enrollment": "enrollment-1"},
			Journal: map[string]string{"pin": string(mustJSON(t, ref)), "prepared": roP, "install_stamp": strconv.FormatUint(c.Holder.Stamp, 10), "install_release": "v1",
				"prepared_authority": string(mustJSON(t, auth)), "probing_since": f.now.Format(time.RFC3339Nano), "exec_ack.box-0": `{"op":"rel-1"}`, "exec_ack.box-1": `{"op":"rel-1"}`,
				"local_install": string(mustJSON(t, hostclaim.LocalInstall{Box: "box-1", Enrollment: "enrollment-1", InstallStamp: c.Holder.Stamp, JournalSHA256: strings.Repeat("c", 64)}))}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if o, err = hostclaim.Update(ctx, f.claims, o, hostclaim.BeginProbeAttempt(roOp, "box-1")); err != nil {
		t.Fatal(err)
	}
	c8 := &roFiles{}
	inputs := &RelocationWakeInputs{
		Launch: func(context.Context, registry.Route) (ClaimServingLaunch, error) {
			return ClaimServingLaunch{Identity: hostwrite.Identity{Config: "sha256:config", Release: "sha256:release"}, Executable: "/usr/bin/true", ExecutableSHA256: strings.Repeat("a", 64), Version: "v1"}, nil
		},
		FilesManifest: c8, Markers: plan9D5Markers{bucket}, Claims: f.claims, FilesStore: files, Data: bucket, Bucket: "data", Region: "ie", Box: "box-1",
		NewID: f.newID, Now: func() time.Time { return f.now }, Releases: &roReleases{}}
	attempts := &relocationProbeAttempts{Claims: f.claims, DataDir: t.TempDir(), Box: "box-1", NewID: f.newID, Now: func() time.Time { return f.now }}
	c := f.controller("boot-1", "controller-1", 4101, "start-1")
	c.wake.Inputs = ClaimOwnerDispatch{Relocation: &ClaimKindOwners{Inputs: inputs, AdmissionEvidence: inputs.AdmissionEvidence, PublicationEvidence: inputs.PublicationEvidence}}
	c.wake.Continue = hostclaim.SessionContinues
	// As claimGroupDWiring routes them once the relocation owners bind.
	ready := func(context.Context, *exec.Cmd, registry.Route, ClaimLaunchInputs, string) error { return nil }
	c.wake.Operations = claimOperationRouter{hostclaim.KindRelocating: {Attempts: attempts, ProbeReady: ready}}
	live, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan struct{})
	go func() { <-live.Done(); close(done) }()
	c.wake.mu.Lock()
	c.wake.pending[recoveryHost] = &claimWakeAttempt{observed: o, held: recoveryHeld{}, ctx: live, cancel: cancel, done: done}
	c.wake.mu.Unlock()
	route := registry.Route{Host: recoveryHost, Kind: "instance", App: "jam", Account: "bab", Status: "relocating", HoldOp: roOp, Socket: filepath.Join(f.guard.DataDir, "app.sock"), DBPath: filepath.Join(f.guard.DataDir, "state", "data.db")}

	admitted, err := c.runtime.Admit(ctx, route, o, roProbe)
	if err != nil {
		t.Fatal(err)
	}
	ah := admitted.Claim.Holder
	if ah.Generation != roP || ah.Stamp != o.Claim.Holder.Stamp || ah.WriterBox != "box-1" || !hostclaim.PreparedOpened(admitted.Claim) {
		t.Fatalf("P's opening: %+v", ah)
	}
	s, err := c.runtime.Prepare(ctx, route, admitted, roProbe)
	if err != nil {
		t.Fatal(err)
	}
	if s.OpenProbe == nil {
		t.Fatal("the probe start carries no attempt journal")
	}
	if _, err := s.OpenProbe(ctx, f.now); err != nil {
		t.Fatal(err)
	}
	if err := s.Reserve(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if a := s.CurrentAttempt(); a.ID == "" || a.Session != ah.Session || a.ControllerID != "controller-1" {
		t.Fatalf("the reservation: %+v", a)
	}
	if err := s.Materialize(ctx); err != nil {
		t.Fatal(err)
	}
	if len(c8.established) != 1 {
		t.Fatalf("C8 established %v", c8.established)
	}
	markerKey := strings.TrimSuffix(h.Location, "/") + "/generation.json"
	body, ok := bucket.Current("data", markerKey)
	var m genselect.Marker
	if !ok || json.Unmarshal(body, &m) != nil || m.Op != roP || m.Box != "box-1" || m.Host != recoveryHost || m.ManifestSHA256 != auth.SHA256 || m.Pin != manifestPin(im) {
		t.Fatalf("P's marker: %s", body)
	}
	written := bucket.LatestID("data", markerKey)
	// The pre-replication publish (ClaimWakeAssembly s.Replicate's first
	// call for a prepared admission) finds the marker and records it.
	in, err := inputs.Select(ctx, route, o, roProbe)
	if err != nil {
		t.Fatal(err)
	}
	if err := inputs.Publish(ctx, admitted, in); err != nil {
		t.Fatal(err)
	}
	if bucket.LatestID("data", markerKey) != written {
		t.Fatal("Publish rewrote P's marker")
	}
	if err := inputs.PublicationEvidence(ctx, admitted); err != nil {
		t.Fatalf("publication evidence: %v", err)
	}
	// A fresh wake inputs (another process) has no fence for the session.
	other := &RelocationWakeInputs{Launch: inputs.Launch, FilesManifest: c8, Markers: inputs.Markers, Claims: f.claims, FilesStore: files, Data: bucket, Bucket: "data", Region: "ie", Box: "box-1",
		NewID: f.newID, Now: inputs.Now, Releases: inputs.Releases}
	if err := other.Publish(ctx, admitted, in); !errors.Is(err, hostbox.ErrChanged) {
		t.Fatalf("Publish without Materialize's fence: %v", err)
	}
}

// Ruling 47: a later attempt's fresh generation, and an empty P's opening,
// publish through main's fenced writer only after their first root.
func TestRelocationLaterAttemptsPublishFenced(t *testing.T) {
	ctx := t.Context()
	f := newROFixture(t, roOptions{})
	first, err := f.inputs.Select(ctx, f.route, f.read(), roProbe)
	if err != nil {
		t.Fatal(err)
	}
	opened := f.admit(f.read(), first)
	again, err := f.inputs.Select(ctx, f.route, opened, roProbe)
	if err != nil {
		t.Fatal(err)
	}
	later := f.admit(opened, again)
	gen := later.Claim.Holder.Generation
	synced := 0
	pub := ClaimPublication{Sync: func(context.Context) error { synced++; return nil }, Check: func(context.Context) error { return nil }}
	if err := f.inputs.Publish(ctx, later, again); !errors.Is(err, hostbox.ErrChanged) {
		t.Fatalf("an unfenced marker for a fresh generation: %v", err)
	}
	if _, err := f.inputs.PublishFenced(ctx, later, again, pub); err == nil || synced != 1 {
		t.Fatalf("a marker before the root: %v synced=%d", err, synced)
	}
	root := moves.SnapshotKey(moves.GenerationPrefix(later.Claim.Holder.Location, gen), 44)
	f.bucket.Put("data", root, ltxHeader(t, 1, 44))
	receipt, err := f.inputs.PublishFenced(ctx, later, again, pub)
	if err != nil || receipt.Root.Key != root || receipt.MarkerVersion == "" {
		t.Fatalf("publish: %+v %v", receipt, err)
	}
	if err := f.inputs.PublicationEvidence(ctx, later); err != nil {
		t.Fatalf("fresh evidence: %v", err)
	}
	prepared := again
	prepared.Prepared = true
	if _, err := f.inputs.PublishFenced(ctx, later, prepared, pub); !errors.Is(err, hostbox.ErrChanged) {
		t.Fatalf("a prepared admission through the fenced writer: %v", err)
	}

	// An empty P: no snapshot, no root until the first transaction.
	e := newROFixture(t, roOptions{empty: true})
	ein, err := e.inputs.Select(ctx, e.route, e.read(), roProbe)
	if err != nil {
		t.Fatal(err)
	}
	eopened := e.admit(e.read(), ein)
	if _, err := e.inputs.PublishFenced(ctx, eopened, ein, pub); err == nil {
		t.Fatal("an empty P published a marker with no root")
	}
}
```

- [ ] **Step 2: Run them to see them fail**

Run:

```bash
nice -n 19 go test ./internal/host/ -count=1 -run '^(TestRelocationSelect|TestRelocationAdmission|TestRelocationProbeAttempts|TestRelocationAdmit|TestRelocationSource|TestRelocationStays|TestRelocationAttemptJournal|TestRootReads|TestRootInstalls|TestRelocationRouteIsNested|TestRelocationFirstProbe|TestRelocationLaterAttempts)'
```

Expected: FAIL to compile: `undefined: RelocationWakeInputs`.

- [ ] **Step 3: N3 and N2**

N3 is a pure extraction after the kind check. N2 installs root's reader only with `CARLOS_REGION_HA` on (claim Plan 11 assigns that reader to stage B).

`internal/host/claimowners.go`:

```diff
--- a/internal/host/claimowners.go
+++ b/internal/host/claimowners.go
@@ -489,6 +489,13 @@ func (s *claimServingOwners) PublishFenced(ctx context.Context, o hostclaim.Obse
 	if err := s.serving(o); err != nil {
 		return ClaimPublicationReceipt{}, err
 	}
+	return s.publishFresh(ctx, o, in, pub)
+}
+
+// publishFresh is PublishFenced after its kind check, unchanged: the one
+// fresh-generation marker writer, which region HA's later probe attempts
+// also use (rev 2, ruling 47).
+func (s *claimServingOwners) publishFresh(ctx context.Context, o hostclaim.Observed, in ClaimLaunchInputs, pub ClaimPublication) (ClaimPublicationReceipt, error) {
 	if pub.Sync == nil || pub.Check == nil {
 		return ClaimPublicationReceipt{}, hostwrite.ErrUnavailable
 	}
@@ -616,6 +623,11 @@ func (s *claimServingOwners) publicationEvidence(ctx context.Context, o hostclai
 	if err := s.serving(o); err != nil {
 		return err
 	}
+	return s.freshEvidence(ctx, o)
+}
+
+// freshEvidence is publicationEvidence after its kind check, unchanged.
+func (s *claimServingOwners) freshEvidence(ctx context.Context, o hostclaim.Observed) error {
 	h := o.Claim.Holder
 	s.mu.Lock()
 	receipt, ok := s.published[claimPublishedKey(o.Host, h.Session)]
```

`internal/host/claimlaunch_production.go`:

```diff
--- a/internal/host/claimlaunch_production.go
+++ b/internal/host/claimlaunch_production.go
@@ -3,12 +3,14 @@ package host
 import (
 	"context"
 	"net/http"
+	"os"
 	"os/exec"
 	"path/filepath"
 	"strings"
 
 	"github.com/carlosframework/platform/internal/controlsock"
 	"github.com/carlosframework/platform/internal/hostbox"
+	"github.com/carlosframework/platform/internal/hostclaim"
 	execlease "github.com/carlosframework/platform/internal/hostexec"
 	"github.com/carlosframework/platform/internal/instancectl"
 )
@@ -80,10 +82,19 @@ func claimLaunchFor(root ClaimRootHTTP, actor func(context.Context) (hostbox.Act
 	}
 	launch := &ClaimLaunchRoot{ValidateExecutable: claimStagedExecutable(&instancectl.Server{OptDir: roots["opt"], HostApp: instanceRegistryHostApp(nil)}), DataRoot: roots["data"], Clock: execlease.SystemClock{}, Authenticate: root.Stop.Authenticate, Guard: coordinator.Guard, Actor: actor, Journal: root.Launches, Units: units,
 		Kernel: linuxClaimLaunchKernel{OptRoot: roots["opt"], CgroupRoot: "/sys/fs/cgroup", ProcRoot: "/proc"}}
+	if regionHAEnabled(claimLaunchEnv) {
+		// Claim Plan 11 "Region HA integration and rollout": the root-owned
+		// authoritative attempt reader for kind relocating (region HA ruling
+		// 48). Off, Attempts stays empty and the kind is refused as before.
+		launch.Attempts = map[string]claimLaunchAttemptReader{hostclaim.KindRelocating: relocationAttemptReader{DataDir: roots["data"]}}
+	}
 	root.Stop.Coordinator.Kernel = claimUnitStopKernel{Inner: coordinator.Kernel, Journal: root.Launches, Units: units}
 	return ClaimRootWithLaunch{Root: root, Launch: launch}, nil
 }
 
+// claimLaunchEnv is the process environment; tests replace it.
+var claimLaunchEnv = os.Getenv
+
 func claimLaunchAbs(p string) bool { return filepath.IsAbs(p) && filepath.Clean(p) == p }
 
 func claimStagedExecutable(server *instancectl.Server) func(string, string, string) error {
```

- [ ] **Step 4: The wake inputs (ruling 47)**

`internal/host/relocationwake.go` (new):

```go
package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/genselect"
	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/hostrelocate"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// RelocationWakeInputs is the relocating kind's ClaimWakeInputs (claim
// Plan 11 R1). Field names are distinct (finding 14): FilesManifest is
// moves' C8 provider, FilesStore the data bucket as a release.Store.
type RelocationWakeInputs struct {
	Launch        func(context.Context, registry.Route) (ClaimServingLaunch, error)
	FilesManifest ClaimFilesManifest
	Markers       ClaimMarkerStore
	Claims        release.Store
	FilesStore    release.Store
	Data          genselect.Reader
	Bucket        string
	Region        string
	Box           string
	NewID         func() string
	Now           func() time.Time
	// Releases verifies a journaled release at its receipt (stage A's
	// StopReceiptReleases over main's Complete).
	Releases hostclaim.ReleaseAuthority

	mu        sync.Mutex
	fences    map[string]hostwrite.Work          // host\x00session: the admitted spawn selection Materialize ran under
	published map[string]ClaimPublicationReceipt // host\x00session: P's prepared marker
	fresh     *claimServingOwners                // a fresh generation's marker: main's writer (ruling 47)
}

var (
	_ ClaimWakeInputs        = (*RelocationWakeInputs)(nil)
	_ ClaimFencedPublication = (*RelocationWakeInputs)(nil)
)

func (r *RelocationWakeInputs) valid() bool {
	return r != nil && r.Launch != nil && r.FilesManifest != nil && r.Markers != nil && r.Claims != nil && r.FilesStore != nil && r.Data != nil &&
		r.Bucket != "" && r.Region != "" && r.Box != "" && r.NewID != nil && r.Now != nil && r.Releases != nil
}

func (r *RelocationWakeInputs) probe(o hostclaim.Observed, p activator.StartPolicy) error {
	if !r.valid() {
		return hostwrite.ErrUnavailable
	}
	c := o.Claim
	if o.Absent || c == nil || c.Holder == nil || c.Op.Kind != hostclaim.KindRelocating || c.Op.Phase != hostclaim.PhaseRelocatingProbing || c.Op.Exec != r.Box || !p.Probe || c.Op.Journal["stuck"] != "" {
		return fmt.Errorf("%w: not this box's relocation probe", hostrelocate.ErrRefused)
	}
	return nil
}

// freshOwners is main's serving publisher bound to this box and region,
// used only through its kind-free halves (publishFresh, freshEvidence).
func (r *RelocationWakeInputs) freshOwners() *claimServingOwners {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fresh == nil {
		r.fresh = &claimServingOwners{Data: r.Data, Bucket: r.Bucket, Region: r.Region, Box: r.Box, NewID: r.NewID, Now: r.Now, Sources: ClaimServingSources{Markers: r.Markers}}
	}
	return r.fresh
}

func (r *RelocationWakeInputs) request(o hostclaim.Observed) genselect.Request {
	return genselect.Request{Bucket: r.Bucket, Region: r.Region, Host: o.Host, Holder: *o.Claim.Holder}
}

func preparedAuthority(c *hostclaim.Claim) (hostclaim.PreparedAuthority, error) {
	var auth hostclaim.PreparedAuthority
	if json.Unmarshal([]byte(c.Op.Journal["prepared_authority"]), &auth) != nil || auth.Generation == "" || auth.Generation != c.Op.Journal["prepared"] {
		return hostclaim.PreparedAuthority{}, hostbox.ErrChanged
	}
	return auth, nil
}

// Select (§5.8 "The probe's admission"): the first attempt opens P with
// KeepStamp, certified only by this operation's verified release (C4);
// it is a prepared admission (Prepared, main's pre-replication marker)
// when P has a snapshot, and an empty one otherwise (ruling 47). Every
// later attempt is cold into a fresh generation from the predecessor.
func (r *RelocationWakeInputs) Select(ctx context.Context, rt registry.Route, o hostclaim.Observed, p activator.StartPolicy) (ClaimLaunchInputs, error) {
	if err := r.probe(o, p); err != nil {
		return ClaimLaunchInputs{}, err
	}
	c, h := o.Claim, o.Claim.Holder
	if rt.Host != o.Host || !strings.HasPrefix(rt.DBPath, "/") {
		return ClaimLaunchInputs{}, hostbox.ErrUnsupported
	}
	l, err := r.Launch(ctx, rt)
	if err != nil {
		return ClaimLaunchInputs{}, err
	}
	if l.Identity.Config == "" || l.Identity.Release == "" || l.Executable == "" || len(l.ExecutableSHA256) != 64 || l.Version == "" {
		return ClaimLaunchInputs{}, hostwrite.ErrUnavailable
	}
	if l.Version != c.Op.Journal["install_release"] {
		return ClaimLaunchInputs{}, fmt.Errorf("%w: the staged release %s is not the pinned %s", hostrelocate.ErrRefused, l.Version, c.Op.Journal["install_release"])
	}
	prepared := c.Op.Journal["prepared"]
	in := ClaimLaunchInputs{Roles: []string{"main"}, Identity: l.Identity, Executable: l.Executable, ExecutableSHA256: l.ExecutableSHA256, Args: append([]string(nil), l.Args...), Env: append([]string(nil), l.Env...),
		DBPath: rt.DBPath, Version: l.Version, Limit: l.Limit, ReadyPath: "/"}
	adm := hostclaim.Admission{ObservedOpID: c.Op.ID, ObservedPhase: hostclaim.PhaseRelocatingProbing, ObservedSession: h.Session, ObservedGeneration: h.Generation,
		Box: r.Box, Mode: "cold", Region: r.Region, PredecessorRegion: r.Region}
	if n := len(h.Admissions); n > 0 {
		adm.PredecessorRegion = h.Admissions[n-1].Region
	}
	if !hostclaim.PreparedOpened(c) {
		certified := hostrelocate.CertifiedFor(c)
		if certified {
			var rel hostclaim.Release
			if json.Unmarshal([]byte(c.Op.Journal["release"]), &rel) != nil {
				return ClaimLaunchInputs{}, hostbox.ErrChanged
			}
			if err := r.Releases.VerifyRelease(ctx, *c, rel); err != nil {
				return ClaimLaunchInputs{}, err
			}
		}
		auth, err := preparedAuthority(c)
		if err != nil {
			return ClaimLaunchInputs{}, err
		}
		adm.NewGeneration, adm.KeepStamp, adm.PredecessorCertified = prepared, true, certified
		if auth.InstallManifest == "" {
			// An evidenced empty pin opened as P: no snapshot, so no root
			// until the first transaction; main's fenced publisher waits
			// for it (ErrClaimRootPending).
			in.Empty = true
			in.Admission = adm
			return in, nil
		}
		im, _, err := readInstallManifest(ctx, r.Data, r.Bucket, moves.GenerationPrefix(h.Location, prepared))
		if err != nil {
			return ClaimLaunchInputs{}, err
		}
		plan, err := genselect.SelectPrepared(ctx, r.Data, r.request(o), genselect.PreparedPin{Generation: prepared, SnapshotKey: im.SnapshotKey, SnapshotVersion: im.SnapshotVersion, SnapshotTXID: im.N, SnapshotCRC64: im.SnapshotCRC64})
		if err != nil {
			return ClaimLaunchInputs{}, err
		}
		in.Prepared = true
		adm.RemoteMaxTXID, in.Baseline = plan.MaxTXID, plan
		in.Admission = adm
		return in, nil
	}
	adm.NewGeneration = r.NewID()
	if !claimFreshGeneration(h, adm.NewGeneration) {
		return ClaimLaunchInputs{}, hostwrite.ErrUnavailable
	}
	plan, err := genselect.Select(ctx, r.Data, r.request(o))
	switch {
	case errors.Is(err, genselect.ErrEmpty):
		in.Empty = true
	case err != nil:
		return ClaimLaunchInputs{}, err
	default:
		adm.RemoteMaxTXID, in.Baseline = plan.MaxTXID, plan
	}
	in.Admission = adm
	return in, nil
}

// Materialize, under the admitted spawn selection: the held identities
// proved, C8 establishes the files manifest (Establish publishes
// <host>.env's exact bytes before it returns, O1), the selection is
// recorded as the session's fence, and on P's prepared opening P's marker
// is published under that fence (main's prepared-publication contract,
// ruling 47). The held render and release ran at the local install.
func (r *RelocationWakeInputs) Materialize(ctx context.Context, o hostclaim.Observed, in ClaimLaunchInputs, work hostwrite.Work) error {
	if err := r.probe(o, activator.StartPolicy{Probe: true}); err != nil {
		return err
	}
	if work == nil || in.Identity.Config == "" || in.Identity.Release == "" {
		return hostwrite.ErrUnavailable
	}
	fence := writerFence(work, in.Identity)
	if err := fence(ctx); err != nil {
		return err
	}
	if err := r.FilesManifest.Establish(ctx, o, in, work); err != nil {
		return err
	}
	h := o.Claim.Holder
	r.mu.Lock()
	if r.fences == nil {
		r.fences = map[string]hostwrite.Work{}
	}
	r.fences[claimPublishedKey(o.Host, h.Session)] = work
	r.mu.Unlock()
	if !in.Prepared {
		return nil
	}
	receipt, err := r.preparedMarker(ctx, o, fence)
	if err != nil {
		return err
	}
	r.record(o.Host, h.Session, receipt)
	return nil
}

func (r *RelocationWakeInputs) record(host string, session uint64, receipt ClaimPublicationReceipt) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.published == nil {
		r.published = map[string]ClaimPublicationReceipt{}
	}
	r.published[claimPublishedKey(host, session)] = receipt
}

// preparedMarker establishes P's verified marker under fence: install.json
// is the journaled prepared authority's bytes, and the location's
// generation.json names P with the build's pin (left as it is when it
// already does) or supersedes the current marker by its exact ETag.
func (r *RelocationWakeInputs) preparedMarker(ctx context.Context, o hostclaim.Observed, fence func(context.Context) error) (ClaimPublicationReceipt, error) {
	c, h := o.Claim, o.Claim.Holder
	auth, err := preparedAuthority(c)
	if err != nil {
		return ClaimPublicationReceipt{}, err
	}
	bounded, cancel := context.WithTimeout(ctx, hostbox.RequestLimit)
	defer cancel()
	im, raw, err := readInstallManifest(bounded, r.Data, r.Bucket, moves.GenerationPrefix(h.Location, auth.Generation))
	if err != nil {
		return ClaimPublicationReceipt{}, err
	}
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != auth.SHA256 || im.Host != o.Host || im.N != auth.SnapshotTXID || h.Generation != auth.Generation {
		return ClaimPublicationReceipt{}, fmt.Errorf("%w: install.json is not the prepared authority's", hostbox.ErrChanged)
	}
	root := genselect.File{Key: im.SnapshotKey, VersionID: im.SnapshotVersion, Level: 9, MinTXID: 1, MaxTXID: im.N}
	current, err := (&movesProbeOwners{Data: r.Data, Bucket: r.Bucket}).currentMarker(bounded, h) // moves' reader, one implementation
	if err != nil {
		return ClaimPublicationReceipt{}, err
	}
	expected := ""
	if current != nil {
		got, err := r.Data.GetVersion(bounded, r.Bucket, markerKey(h), current.ID)
		if err != nil {
			return ClaimPublicationReceipt{}, err
		}
		var marker genselect.Marker
		if err := json.Unmarshal(got, &marker); err != nil {
			return ClaimPublicationReceipt{}, err
		}
		if marker.Op == auth.Generation {
			if marker.Incarnation != h.Incarnation || marker.Host != o.Host || marker.Box != r.Box || marker.ManifestSHA256 != auth.SHA256 {
				return ClaimPublicationReceipt{}, hostbox.ErrChanged
			}
			return ClaimPublicationReceipt{MarkerVersion: current.ID, Root: root}, nil
		}
		expected = current.ETag
	}
	body, err := json.Marshal(genselect.Marker{Op: auth.Generation, Incarnation: h.Incarnation, Host: o.Host, Box: r.Box, InstalledAt: r.Now().UTC(), ManifestSHA256: auth.SHA256, Pin: manifestPin(im)})
	if err != nil {
		return ClaimPublicationReceipt{}, err
	}
	if err := fence(bounded); err != nil {
		return ClaimPublicationReceipt{}, err
	}
	version, err := r.Markers.PutMarker(bounded, r.Bucket, markerKey(h), body, expected, fence)
	if err != nil {
		return ClaimPublicationReceipt{}, err
	}
	if version == "" {
		return ClaimPublicationReceipt{}, hostwrite.ErrUnavailable
	}
	return ClaimPublicationReceipt{MarkerVersion: version, Root: root}, nil
}

// EmptyAuthority: P's opening is empty only with an evidenced empty pin;
// a later attempt over an empty predecessor is an ordinary empty cold
// admission (a complete listing of the location holds nothing).
func (r *RelocationWakeInputs) EmptyAuthority(ctx context.Context, o hostclaim.Observed, in ClaimLaunchInputs) error {
	if err := r.probe(o, activator.StartPolicy{Probe: true}); err != nil {
		return err
	}
	if !in.Empty || in.Baseline != nil || in.Prepared {
		return hostbox.ErrChanged
	}
	if in.Admission.NewGeneration == o.Claim.Op.Journal["prepared"] {
		var ref hostclaim.RecoveryPin
		if json.Unmarshal([]byte(o.Claim.Op.Journal["pin"]), &ref) != nil || !ref.Empty {
			return fmt.Errorf("%w: no evidenced empty pin", hostrelocate.ErrRefused)
		}
		return nil
	}
	versions, err := r.Data.ListVersions(ctx, r.Bucket, strings.TrimSuffix(o.Claim.Holder.Location, "/")+"/")
	if err != nil {
		return err
	}
	if len(versions) != 0 {
		return hostbox.ErrChanged
	}
	return nil
}

// Publish is main's pre-replication call for a prepared admission
// (ClaimWakeAssembly s.Replicate when in.Prepared). It finds, or writes,
// P's marker under the fence Materialize recorded for the admitted session
// and records the receipt; without that fence it refuses. Any other call
// is refused: a fresh generation is published fenced (PublishFenced).
func (r *RelocationWakeInputs) Publish(ctx context.Context, o hostclaim.Observed, in ClaimLaunchInputs) error {
	if err := r.probe(o, activator.StartPolicy{Probe: true}); err != nil {
		return err
	}
	h := o.Claim.Holder
	if !in.Prepared || in.Admission.NewGeneration != o.Claim.Op.Journal["prepared"] || h.Generation != in.Admission.NewGeneration {
		return hostbox.ErrChanged
	}
	r.mu.Lock()
	work := r.fences[claimPublishedKey(o.Host, h.Session)]
	r.mu.Unlock()
	if work == nil {
		return fmt.Errorf("%w: no admitted writer's fence for session %d", hostbox.ErrChanged, h.Session)
	}
	receipt, err := r.preparedMarker(ctx, o, writerFence(work, in.Identity))
	if err != nil {
		return err
	}
	r.record(o.Host, h.Session, receipt)
	return nil
}

// PublishFenced is main's fresh-generation marker writer, for a later
// attempt's generation and an empty P's opening (ruling 47).
func (r *RelocationWakeInputs) PublishFenced(ctx context.Context, o hostclaim.Observed, in ClaimLaunchInputs, pub ClaimPublication) (ClaimPublicationReceipt, error) {
	if err := r.probe(o, activator.StartPolicy{Probe: true}); err != nil {
		return ClaimPublicationReceipt{}, err
	}
	if in.Prepared {
		return ClaimPublicationReceipt{}, hostbox.ErrChanged
	}
	return r.freshOwners().publishFresh(ctx, o, in, pub)
}

// AdmissionEvidence binds a relocation probe admission to its observation
// and to the certified baseline, read again: on P's opening the exact
// prepared pin and P's files manifest by digest (prepared_authority); on a
// later attempt the predecessor's fresh baseline.
func (r *RelocationWakeInputs) AdmissionEvidence(ctx context.Context, o hostclaim.Observed, in hostclaim.Admission, baseline *genselect.Plan) error {
	if err := r.probe(o, activator.StartPolicy{Probe: true}); err != nil {
		return err
	}
	c, h := o.Claim, o.Claim.Holder
	if in.ObservedOpID != c.Op.ID || in.ObservedPhase != hostclaim.PhaseRelocatingProbing || in.ObservedSession != h.Session || in.ObservedGeneration != h.Generation || in.Box != r.Box || in.Mode != "cold" || in.Coverage != "" || len(in.AdditionalWritesLost) != 0 || in.Region != r.Region {
		return hostbox.ErrChanged
	}
	prepared := c.Op.Journal["prepared"]
	if in.NewGeneration == prepared {
		if !in.KeepStamp || hostclaim.PreparedOpened(c) || in.PredecessorCertified != hostrelocate.CertifiedFor(c) {
			return hostbox.ErrChanged
		}
		auth, err := preparedAuthority(c)
		if err != nil {
			return err
		}
		raw, _, err := r.FilesStore.Get(ctx, hostfiles.ManifestKey(h.Location+"/files/"+prepared+"/"))
		if err != nil {
			return err
		}
		if sum := sha256.Sum256(raw); hex.EncodeToString(sum[:]) != auth.FilesManifestSHA256 {
			return fmt.Errorf("%w: P's files manifest is not the prepared authority's", hostbox.ErrChanged)
		}
		if baseline == nil {
			var ref hostclaim.RecoveryPin
			if json.Unmarshal([]byte(c.Op.Journal["pin"]), &ref) != nil || !ref.Empty || in.RemoteMaxTXID != 0 || auth.InstallManifest != "" {
				return hostbox.ErrChanged
			}
			return nil
		}
		if baseline.Generation != prepared || baseline.MaxTXID != in.RemoteMaxTXID || baseline.MaxTXID != auth.SnapshotTXID {
			return hostbox.ErrChanged
		}
		return nil
	}
	if in.KeepStamp || in.PredecessorCertified || !claimFreshGeneration(h, in.NewGeneration) {
		return hostbox.ErrChanged
	}
	if baseline == nil {
		return nil // an empty predecessor, proved by EmptyAuthority
	}
	fresh, err := genselect.Select(ctx, r.Data, r.request(o))
	if err != nil {
		return err
	}
	if fresh.Generation != baseline.Generation || fresh.MaxTXID != baseline.MaxTXID || in.RemoteMaxTXID != fresh.MaxTXID || !reflect.DeepEqual(fresh.Files, baseline.Files) {
		return hostbox.ErrChanged
	}
	return nil
}

// PublicationEvidence: on P's prepared opening, this process's receipt for
// the admitted session with the marker still exactly that version; on any
// fresh generation, main's freshEvidence.
func (r *RelocationWakeInputs) PublicationEvidence(ctx context.Context, o hostclaim.Observed) error {
	if err := r.probe(o, activator.StartPolicy{Probe: true}); err != nil {
		return err
	}
	h := o.Claim.Holder
	r.mu.Lock()
	receipt, prepared := r.published[claimPublishedKey(o.Host, h.Session)]
	r.mu.Unlock()
	if !prepared {
		return r.freshOwners().freshEvidence(ctx, o)
	}
	current, err := (&movesProbeOwners{Data: r.Data, Bucket: r.Bucket}).currentMarker(ctx, h)
	if err != nil {
		return err
	}
	if current == nil || current.ID != receipt.MarkerVersion || h.Generation != o.Claim.Op.Journal["prepared"] {
		return hostbox.ErrChanged
	}
	return nil
}
```

- [ ] **Step 5: The attempt journal and root's reader (rulings 41, 48, 58)**

`internal/host/relocationattempts.go` (new):

```go
package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/release"
)

// relocationAttemptJournal is one operation's probe journal, at
// <DataDir>/relocate/ops/<op>/attempts.json (ruling 41, keyed by op per
// ruling 44), written whole and renamed. The claim's probe_attempts.<box>
// is the record attempt k; the journal binds each admitted session to one
// k, keeps each k's first app start, and each k's current start. Every
// field has its own JSON name (finding 14).
type relocationAttemptJournal struct {
	V        int                        `json:"v"`
	Host     string                     `json:"host"`
	Op       string                     `json:"op"`
	Opened   map[string]time.Time       `json:"opened"`   // "k" -> the attempt's first app start
	Sessions map[string]int             `json:"sessions"` // "session" -> k
	Starts   map[string]relocationStart `json:"starts"`   // "k" -> the attempt's current start
}

// relocationStart is one start's reservation, bound to the admitted
// session and generation root's reader validates (Plan 11: the exact
// operation, phase, generation, stamp and session).
type relocationStart struct {
	Session    uint64                     `json:"session"`
	Generation string                     `json:"generation"`
	Stamp      uint64                     `json:"stamp"`
	N          int                        `json:"n"`
	Attempt    hostclaim.WakeRetryAttempt `json:"attempt"`
	State      string                     `json:"state"` // reserved, failed, healthy
}

func relocationAttemptsPath(dataDir, op string) (string, error) {
	dir, err := relocationOpDir(dataDir, op)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "attempts.json"), nil
}

func readRelocationAttempts(dataDir, host, op string) (relocationAttemptJournal, error) {
	path, err := relocationAttemptsPath(dataDir, op)
	if err != nil {
		return relocationAttemptJournal{}, err
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return relocationAttemptJournal{V: 1, Host: host, Op: op, Opened: map[string]time.Time{}, Sessions: map[string]int{}, Starts: map[string]relocationStart{}}, nil
	}
	if err != nil {
		return relocationAttemptJournal{}, err
	}
	var j relocationAttemptJournal
	if err := json.Unmarshal(raw, &j); err != nil || j.V != 1 || j.Host != host || j.Op != op || j.Opened == nil || j.Sessions == nil || j.Starts == nil {
		return relocationAttemptJournal{}, fmt.Errorf("%w: relocation attempt journal %s", hostbox.ErrChanged, op)
	}
	return j, nil
}

func (j relocationAttemptJournal) write(dataDir string) error {
	path, err := relocationAttemptsPath(dataDir, j.Op)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(j)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return writeFileSynced(path, raw, 0o600)
}

// relocationProbeAttempts is region HA's OperationAttempts for a probe
// admitted under relocating/probing (claim Plan 11 R1, D2), modelled on
// movesProbeAttempts without the record. Every method refuses
// (hostbox.ErrChanged) once the claim no longer names the admitted writer
// at probing, unstuck, with k = probe_attempts.<box> in 1..MaxProbeAttempts.
type relocationProbeAttempts struct {
	Claims        release.Store
	DataDir       string
	Box           string
	NewID         func() string
	Now           func() time.Time
	Settle, Ready time.Duration
	mu            sync.Mutex
	current       map[string]boundAttempt // host\x00session
}

var _ OperationAttempts = (*relocationProbeAttempts)(nil)

func (p *relocationProbeAttempts) bound(ctx context.Context, s OperationStart) (int, error) {
	if p == nil || p.Claims == nil || p.DataDir == "" || p.Box == "" || p.NewID == nil || p.Now == nil {
		return 0, hostwrite.ErrUnavailable
	}
	a := s.Admitted
	if a.Claim == nil || a.Claim.Holder == nil || a.Claim.Op.Kind != hostclaim.KindRelocating || !s.Policy.Probe {
		return 0, hostbox.ErrUnsupported
	}
	h := a.Claim.Holder
	if s.Owner.Host != a.Host || s.Owner.Session != h.Session || s.Owner.Stamp != h.Stamp || s.Owner.Incarnation != h.Incarnation || s.Owner.Box != p.Box {
		return 0, hostbox.ErrChanged
	}
	fresh, err := hostclaim.Read(ctx, p.Claims, a.Host)
	if err != nil {
		return 0, err
	}
	if !claimSameWriter(a, fresh, hostclaim.SessionContinues) || fresh.Claim.Op.Phase != hostclaim.PhaseRelocatingProbing || fresh.Claim.Op.Journal["stuck"] != "" || fresh.Claim.Op.Exec != p.Box {
		return 0, hostbox.ErrChanged
	}
	k, err := strconv.Atoi(fresh.Claim.Op.Journal["probe_attempts."+p.Box])
	if err != nil || k < 1 || k > hostclaim.MaxProbeAttempts {
		return 0, hostbox.ErrChanged
	}
	return k, nil
}

func relocationSessionKey(s OperationStart) string {
	return s.Admitted.Host + "\x00" + strconv.FormatUint(s.Owner.Session, 10)
}

// bind checks, and with write records, the session's record attempt.
func (j relocationAttemptJournal) bind(session uint64, k int, write bool) error {
	key := strconv.FormatUint(session, 10)
	got, ok := j.Sessions[key]
	switch {
	case ok && got == k:
		return nil
	case ok:
		return fmt.Errorf("%w: session %d is bound to attempt %d, not %d", hostbox.ErrChanged, session, got, k)
	case !write:
		return fmt.Errorf("%w: session %d is bound to no attempt", hostbox.ErrChanged, session)
	}
	j.Sessions[key] = k
	return nil
}

func (p *relocationProbeAttempts) OpenProbe(ctx context.Context, s OperationStart, proposed time.Time) (time.Time, error) {
	k, err := p.bound(ctx, s)
	if err != nil {
		return time.Time{}, err
	}
	if proposed.IsZero() {
		return time.Time{}, hostwrite.ErrUnavailable
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	j, err := readRelocationAttempts(p.DataDir, s.Admitted.Host, s.Admitted.Claim.Op.ID)
	if err != nil {
		return time.Time{}, err
	}
	if err := j.bind(s.Owner.Session, k, true); err != nil {
		return time.Time{}, err
	}
	key := strconv.Itoa(k)
	opened, ok := j.Opened[key]
	if !ok {
		opened = proposed.UTC()
		j.Opened[key] = opened
	}
	return opened, j.write(p.DataDir)
}

func (p *relocationProbeAttempts) Reserve(ctx context.Context, s OperationStart, n int) error {
	k, err := p.bound(ctx, s)
	if err != nil {
		return err
	}
	digest, err := ClaimLaunchDigest(s.Inputs)
	if err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	j, err := readRelocationAttempts(p.DataDir, s.Admitted.Host, s.Admitted.Claim.Op.ID)
	if err != nil {
		return err
	}
	if err := j.bind(s.Owner.Session, k, n == 0); err != nil {
		return err
	}
	key := strconv.Itoa(k)
	st, ok := j.Starts[key]
	same := ok && st.Session == s.Owner.Session
	h := s.Admitted.Claim.Holder
	switch {
	case n < 0:
		return hostbox.ErrChanged
	case n == 0 && same:
		if st.N != 0 || st.State != probeReserved || !sameStartOwner(st.Attempt, s, digest) || st.Generation != h.Generation || st.Stamp != h.Stamp {
			return hostbox.ErrChanged
		}
	case n == 0:
		st = relocationStart{Session: s.Owner.Session, Generation: h.Generation, Stamp: h.Stamp, State: probeReserved}
	default:
		if !same || st.N != n-1 || st.State != probeFailed || st.Attempt.LaunchInputs != digest {
			return hostbox.ErrChanged
		}
		st = relocationStart{Session: s.Owner.Session, Generation: h.Generation, Stamp: h.Stamp, N: n, State: probeReserved}
	}
	if st.Attempt.ID == "" {
		o := s.Owner
		st.Attempt = hostclaim.WakeRetryAttempt{ID: p.NewID(), Box: o.Box, Enrollment: o.Enrollment, BootID: o.BootID, ControllerID: o.ControllerID, Session: o.Session, InvocationID: p.NewID(), LaunchInputs: digest}
		if st.Attempt.ID == "" || st.Attempt.InvocationID == "" || st.Attempt.ID == st.Attempt.InvocationID {
			return hostwrite.ErrUnavailable
		}
		j.Starts[key] = st
	}
	if err := j.write(p.DataDir); err != nil {
		return err
	}
	if p.current == nil {
		p.current = map[string]boundAttempt{}
	}
	p.current[relocationSessionKey(s)] = boundAttempt{k: k, attempt: st.Attempt}
	return nil
}

func (p *relocationProbeAttempts) CurrentAttempt(s OperationStart) hostclaim.WakeRetryAttempt {
	if p == nil {
		return hostclaim.WakeRetryAttempt{}
	}
	p.mu.Lock()
	cur, ok := p.current[relocationSessionKey(s)]
	p.mu.Unlock()
	if !ok {
		return hostclaim.WakeRetryAttempt{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if k, err := p.bound(ctx, s); err != nil || k != cur.k {
		return hostclaim.WakeRetryAttempt{}
	}
	return cur.attempt
}

func (p *relocationProbeAttempts) Failed(ctx context.Context, s OperationStart, n int) error {
	recovery, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return p.settle(recovery, s, n, probeFailed)
}

func (p *relocationProbeAttempts) settle(ctx context.Context, s OperationStart, n int, state string) error {
	k, err := p.bound(ctx, s)
	if err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	j, err := readRelocationAttempts(p.DataDir, s.Admitted.Host, s.Admitted.Claim.Op.ID)
	if err != nil {
		return err
	}
	if err := j.bind(s.Owner.Session, k, false); err != nil {
		return err
	}
	key := strconv.Itoa(k)
	st, ok := j.Starts[key]
	cur := p.current[relocationSessionKey(s)]
	if !ok || st.Session != s.Owner.Session || st.N != n || st.State != probeReserved || cur.k != k || st.Attempt != cur.attempt {
		return hostbox.ErrChanged
	}
	st.State = state
	j.Starts[key] = st
	return j.write(p.DataDir)
}

// Healthy is movesProbeAttempts.Healthy's settle and second request
// (moves §7.7), which the relocation probe shares (spec §5.8).
func (p *relocationProbeAttempts) Healthy(ctx context.Context, s OperationStart, n int, cmd *exec.Cmd, again func(context.Context) error) error {
	if _, err := p.bound(ctx, s); err != nil {
		return err
	}
	if again == nil || !probeAlive(cmd) {
		return hostbox.ErrChanged
	}
	settle, ready := p.Settle, p.Ready
	if settle <= 0 {
		settle = time.Duration(moves.SettleSeconds * float64(time.Second))
	}
	if ready <= 0 {
		ready = time.Duration(moves.ProbeSeconds * float64(time.Second))
	}
	timer := time.NewTimer(settle)
	select {
	case <-ctx.Done():
		timer.Stop()
		return ctx.Err()
	case <-timer.C:
	}
	if !probeAlive(cmd) {
		return fmt.Errorf("%w: the app exited during the settle", hostbox.ErrChanged)
	}
	asked, cancel := context.WithTimeout(ctx, ready)
	err := again(asked)
	cancel()
	if err != nil {
		return err
	}
	if !probeAlive(cmd) {
		return fmt.Errorf("%w: the app exited after the second request", hostbox.ErrChanged)
	}
	return p.settle(ctx, s, n, probeHealthy)
}

// relocationAttemptReader is root's authoritative attempt reader for kind
// relocating (ruling 48; claim Plan 11 "install and test root-owned
// authoritative attempt readers"): it reads the operation's durable
// journal and returns the reserved start only for exactly the observed
// op at probing, its executor's attempt k, the holder's session,
// generation and stamp (the journaled install stamp). Root's authorize
// then binds the reservation, the launch-input digest and the peer.
type relocationAttemptReader struct{ DataDir string }

func (r relocationAttemptReader) ReadAttempt(_ context.Context, o hostclaim.Observed) (hostclaim.WakeRetryAttempt, error) {
	c := o.Claim
	if r.DataDir == "" || c == nil || c.Holder == nil || c.Op.Kind != hostclaim.KindRelocating || c.Op.Phase != hostclaim.PhaseRelocatingProbing || c.Op.Journal["stuck"] != "" {
		return hostclaim.WakeRetryAttempt{}, hostbox.ErrChanged
	}
	h := c.Holder
	// P's opening keeps the install stamp; a later cold attempt runs at
	// its own admission's stamp (generation.go: !KeepStamp sets stamp to
	// the session), which the journaled start must name (Astra round 2
	// finding 4). Main's claimLaunchAuthority still pins every relocating
	// launch to install_stamp until claim ask C11.
	if h.Generation == c.Op.Journal["prepared"] && c.Op.Journal["install_stamp"] != strconv.FormatUint(h.Stamp, 10) {
		return hostclaim.WakeRetryAttempt{}, hostbox.ErrChanged
	}
	k, err := strconv.Atoi(c.Op.Journal["probe_attempts."+c.Op.Exec])
	if err != nil || k < 1 || k > hostclaim.MaxProbeAttempts {
		return hostclaim.WakeRetryAttempt{}, hostbox.ErrChanged
	}
	j, err := readRelocationAttempts(r.DataDir, o.Host, c.Op.ID)
	if err != nil {
		return hostclaim.WakeRetryAttempt{}, err
	}
	if j.Sessions[strconv.FormatUint(h.Session, 10)] != k {
		return hostclaim.WakeRetryAttempt{}, hostbox.ErrChanged
	}
	st, ok := j.Starts[strconv.Itoa(k)]
	if !ok || st.State != probeReserved || st.Session != h.Session || st.Generation != h.Generation || st.Stamp != h.Stamp || st.Attempt.Session != h.Session || st.Attempt.Box != c.Op.Exec {
		return hostclaim.WakeRetryAttempt{}, hostbox.ErrChanged
	}
	return st.Attempt, nil
}
```

- [ ] **Step 6: The source, the hooks and the probe attempt**

`internal/host/relocationowners.go` (new):

```go
package host

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/hostactors"
	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostrelocate"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/release"
)

// RelocationSource is region HA's ClaimProductionRelocationSource (claim
// Plan 11 R1, R8), registered once at agent startup (Task 10) and opened
// by the production provider only with CARLOS_REGION_HA on. Open returns
// the complete owner set and two refusals (rulings 37, 39), or, while
// moves' C8 provider is not bound (dependency C8, ruling 53), the zero
// owner set: relocating stays refused exactly as before Plan 11.
type RelocationSource struct {
	DataDir   string
	Directory hostactors.Directory
	// FilesStore opens the data bucket as a release.Store (ruling 50);
	// production is release.NewS3Store.
	FilesStore func(ctx context.Context, bucket string) (release.Store, error)

	mu      sync.Mutex
	serving ClaimServingSources
}

var _ ClaimProductionRelocationSource = (*RelocationSource)(nil)

// SetServingSources hands the source the serving launch, markers and the
// C8 provider before Open (claimproduction.go, inside the region HA gate).
func (s *RelocationSource) SetServingSources(src ClaimServingSources) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.serving = src
}

func (s *RelocationSource) Open(ctx context.Context, store release.Store, data lease.VersionedStore, actor hostbox.Actor) (ClaimRelocationOwners, []hostbox.PolicyRefusal, error) {
	if s == nil {
		return ClaimRelocationOwners{}, nil, hostwrite.ErrUnavailable
	}
	s.mu.Lock()
	src := s.serving
	s.mu.Unlock()
	if store == nil || data == nil || actor.Box == "" || actor.Bucket == "" || actor.Region == "" || s.DataDir == "" || s.FilesStore == nil {
		return ClaimRelocationOwners{}, nil, hostwrite.ErrUnavailable
	}
	if src.Files == nil {
		// C8 unbound (ruling 53): no owners, no refusals. The dispatcher
		// keeps relocating refused and Task 10's pass stays off.
		log.Printf("region HA: relocation owners not opened: the moves C8 files-manifest provider is not bound")
		return ClaimRelocationOwners{}, nil, nil
	}
	if src.Launch == nil || src.Markers == nil {
		return ClaimRelocationOwners{}, nil, hostwrite.ErrUnavailable
	}
	files, err := s.FilesStore(ctx, actor.Bucket)
	if err != nil {
		return ClaimRelocationOwners{}, nil, err
	}
	releases := StopReceiptReleases{Receipts: RelocationReleaseReceipts{Store: store, Directory: s.Directory}}
	inputs := &RelocationWakeInputs{Launch: src.Launch, FilesManifest: src.Files, Markers: src.Markers, Claims: store, FilesStore: files,
		Data: hostbox.RequestStore{Store: data, Check: func(context.Context) error { return nil }}, Bucket: actor.Bucket, Region: actor.Region, Box: actor.Box,
		NewID: newClaimID, Now: time.Now, Releases: releases}
	attempts := &relocationProbeAttempts{Claims: store, DataDir: s.DataDir, Box: actor.Box, NewID: newClaimID, Now: time.Now}
	owners := ClaimRelocationOwners{
		BeforeAdmission: relocationBeforeAdmission(actor.Box, releases),
		AfterAdmission:  relocationAfterAdmission(s.DataDir, actor.Box),
		ClaimKindOwners: ClaimKindOwners{Inputs: inputs, AdmissionEvidence: inputs.AdmissionEvidence, PublicationEvidence: inputs.PublicationEvidence},
		Operations:      attempts,
		Policy:          relocationPolicy(actor.Box),
	}
	return owners, []hostbox.PolicyRefusal{refuseStaleStamp, refuseLostBox}, nil
}

func (s *RelocationSource) Close(context.Context) error { return nil }

// newClaimID is the 16-byte hex id claimconstruction.go's newID makes.
func newClaimID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	return hex.EncodeToString(b[:])
}

func refuseStaleStamp(_ context.Context, c *hostclaim.Claim, s hostbox.Selection, _ hostwrite.Identity) error {
	if c != nil && c.Op.Kind == hostclaim.KindRelocating && (c.Holder == nil || s.Captured.Incarnation != c.Holder.Incarnation || s.Captured.Stamp != c.Holder.Stamp) {
		return hostbox.ErrChanged
	}
	return nil
}

func refuseLostBox(_ context.Context, c *hostclaim.Claim, s hostbox.Selection, _ hostwrite.Identity) error {
	if c != nil && slices.Contains(c.Lost, s.Box) {
		return hostbox.ErrChanged
	}
	return nil
}

// relocationBeforeAdmission verifies the source's release (a drain's
// journaled release at its receipt) or its fence (a failover) before the
// target's first admission; a later attempt's predecessor is this box's
// own session, which main's Stop ended.
func relocationBeforeAdmission(box string, releases hostclaim.ReleaseAuthority) func(context.Context, hostclaim.Observed) error {
	return func(ctx context.Context, prior hostclaim.Observed) error {
		c := prior.Claim
		if c == nil || c.Holder == nil || c.Op.Kind != hostclaim.KindRelocating || c.Op.Exec != box {
			return hostbox.ErrChanged
		}
		if hostclaim.PreparedOpened(c) {
			return nil
		}
		var rel hostclaim.Release
		if json.Unmarshal([]byte(c.Op.Journal["release"]), &rel) == nil && rel.ReleasedBy != "" {
			return releases.VerifyRelease(ctx, *c, rel)
		}
		src := c.Op.Intent["source_box"]
		if slices.Contains(c.Lost, src) && c.Op.Journal["fence."+src] != "" {
			return nil
		}
		return fmt.Errorf("%w: no release and no fence for %s", hostrelocate.ErrRefused, src)
	}
}

// relocationAfterAdmission verifies the target's installation after the
// admission: the local install receipt is this box's, as journaled, and
// P's opening keeps install_stamp.
func relocationAfterAdmission(dataDir, box string) func(context.Context, hostclaim.Observed, hostclaim.Observed) error {
	return func(_ context.Context, prior, admitted hostclaim.Observed) error {
		c, n := prior.Claim, admitted.Claim
		if c == nil || n == nil || n.Holder == nil || n.Op.ID != c.Op.ID || n.Op.Exec != box || n.Holder.WriterBox != box {
			return hostbox.ErrChanged
		}
		var l hostclaim.LocalInstall
		if json.Unmarshal([]byte(n.Op.Journal["local_install"]), &l) != nil || l.Box != box || l.InstallStamp == 0 {
			return hostbox.ErrChanged
		}
		path, err := relocationInstallPath(dataDir, n.Op.ID)
		if err != nil {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if sum := sha256.Sum256(raw); hex.EncodeToString(sum[:]) != l.JournalSHA256 {
			return hostbox.ErrChanged
		}
		if n.Holder.Generation == n.Op.Journal["prepared"] && n.Holder.Stamp != l.InstallStamp {
			return hostbox.ErrChanged
		}
		return nil
	}
}

// relocationAdmit is one probe attempt: the activator's ProbeWake with the
// probe deadline and, on P's prepared opening, P's install manifest.
func (a ClaimAssembly) relocationAdmit(cfg RelocationAssemblyConfig) func(context.Context, hostclaim.Observed, bool) (uint64, bool, error) {
	return func(ctx context.Context, o hostclaim.Observed, certified bool) (uint64, bool, error) {
		if cfg.Activator == nil || cfg.Versions == nil || o.Claim == nil || o.Claim.Holder == nil {
			return 0, false, ErrClaimStopUnavailable
		}
		c := o.Claim
		if certified != hostrelocate.CertifiedFor(c) {
			return 0, false, fmt.Errorf("%w: the participant and the owners disagree on certification", hostrelocate.ErrRefused)
		}
		since, err := time.Parse(time.RFC3339Nano, c.Op.Journal["probing_since"])
		if err != nil {
			return 0, false, err
		}
		pc := activator.ProbeConfig{Host: o.Host, Op: c.Op.ID, HoldOp: c.Op.ID, Deadline: since.Add(hostrelocate.ProbeDeadline)}
		if !hostclaim.PreparedOpened(c) {
			auth, err := preparedAuthority(c)
			if err != nil {
				return 0, false, err
			}
			if auth.InstallManifest != "" {
				im, _, err := readInstallManifest(ctx, cfg.Versions, cfg.Bucket, moves.GenerationPrefix(c.Holder.Location, auth.Generation))
				if err != nil {
					return 0, false, err
				}
				pc.Prepared = &im
			}
		}
		res, err := cfg.Activator.ProbeWake(ctx, pc)
		switch {
		case err == nil:
			return res.Session, true, nil
		case errors.Is(err, activator.ErrProbeFailed), errors.Is(err, activator.ErrAttemptOver):
			return 0, false, nil
		default:
			return 0, false, err
		}
	}
}
```

`internal/host/relocationassembly.go`:

```diff
--- a/internal/host/relocationassembly.go
+++ b/internal/host/relocationassembly.go
@@ -116,6 +116,7 @@ func (a ClaimAssembly) RelocationEffects(cfg RelocationAssemblyConfig, ack func(
 		Install:       a.relocationInstall(cfg),
 		VerifyLocal:   a.relocationVerifyLocal(cfg),
 		Receipt:       a.relocationReceipt(cfg),
+		Admit:         a.relocationAdmit(cfg),
 	}
 }
 
```

- [ ] **Step 7: Run the tests**

Run:

```bash
TMPDIR=$(mktemp -d /tmp/k.XXXX) nice -n 19 go test ./internal/host/ -count=1 -run '^(TestRelocationSelect|TestRelocationAdmission|TestRelocationProbeAttempts|TestRelocationAdmit|TestRelocationSource|TestRelocationStays|TestRelocationAttemptJournal|TestRootReads|TestRootInstalls|TestRelocationRouteIsNested|TestRelocationFirstProbe|TestRelocationLaterAttempts|TestMovesProbeOwners|TestPlan9D5|TestPlan11|TestClaimLaunch|TestProductionClaimLaunch)'
```

Expected: PASS. Run outside the sandbox (the `TestPlan9`/`TestPlan11` regressions listen on unix sockets), with `TMPDIR=$(mktemp -d /tmp/k.XXXX)`, removed afterwards.

- [ ] **Step 8: Commit**

```bash
git add internal/host/relocationattempts.go internal/host/relocationattempts_test.go internal/host/relocationowners.go internal/host/relocationowners_test.go internal/host/relocationwake.go internal/host/relocationwake_test.go internal/host/claimlaunch_production.go internal/host/claimowners.go internal/host/relocationassembly.go
git commit -m "host: the relocation owner set: wake inputs over main's prepared publication, an op-keyed attempt journal that root reads with region HA on, the admission hooks and the probe attempt

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 9: The probe stop, C10's discharge, the serving handover, and the hold release

Ruling 49's sequence on the target: the activator's fence and stop, main's writer-session stop through root, root's receipt journaled as `probe_stop`; then, after the worker's serving CAS, main's participation discharged by that receipt (C10) before the row's hold is released and the fence lifted (ruling 66); then the first serving wake hands over from the same receipt (N6).

C10 is committed here as region HA code behind the activation gate (rule 5 of rev 5): `completedRelocationDischarge` (`claimparticipation_completed.go`) and the binding argument to main's `productionClaimLocal.cleanup`, first in every cleanup path. The claim session still confirms it on #236; the flags stay off until it does. Its tests compile and run unconditionally.

Rulings 75 and 76 (Astra round 6 findings 1 to 3): `relocationStopProbe` persists its fence's owner (`relocate/ops/<op>/probe-fence.json`: host, session, owner) before it asks the activator, then takes the fence with `FenceAndStopAs`, which answers `ErrFenceHeld` for any fence that is not exactly the one it installed under that owner at that session, including one another operation installed after an agent restart. A failed write installs nothing and is retried; a repeat meets its own fence. `relocationReleaseHold` discharges, releases the hold, lifts the fence with `LiftFenceAs` under the persisted owner, and marks the completed relocation discharged, which is what lets a successor start from this box (ruling 77). The writer-session receipt is read by one function for the stop and for N6 (`writerSessionReceipt`, D5e). `DischargeCompleted` and `RelocationAssemblyConfig.Discharge` are here (K15). Rev 1's hold-only change to `hostbox/reconcile.go` is withdrawn (R5-1): stage A's `check` already refuses the target's reconcile before any write.

**Files:**
- Create: `internal/host/claimparticipation_completed.go`, `internal/host/relocationdischarge_linux_test.go`, `internal/host/relocationdischarge_restart_unix_test.go`, `internal/host/relocationhandover.go`, `internal/host/relocationhandover_unix_test.go`, `internal/host/relocationreleasehold_test.go`, `internal/host/relocationstopprobe_unix_test.go`, `internal/hostbox/reconcile_relocation_target_test.go`
- Modify: `internal/host/claimconstruction.go` (N6), `internal/host/claimhandover_crossbox.go` (N6), `internal/host/claimhandover_transport.go` (N6), `internal/host/claimparticipation.go` (C10: `cleanup` takes the binding), `internal/host/claimparticipation_relocation.go`, `internal/host/claimparticipation_stale.go` (C10), `internal/host/plan11_fix1_relocation_test.go` (K11: `wireClaimAdmission`'s sixth argument), `internal/host/plan9_production_test.go` (C10: `cleanup`'s binding), `internal/host/relocationassembly.go`, `internal/host/relocationowners.go`

**Interfaces:**
- Consumes: `RelocationActivator.FenceAndStopAs`, `LiftFenceAs` (8a), `activator.ErrFenceHeld`, `ErrStopUnproven`; `hostclaim.MarkCompletedDischarged`, `ErrAlreadyRecorded` (8a); `ClaimWakeAssembly.Stop`; `hostguard.CompletedWriterStops`, `WriterStopObligation`, `FenceReceipt`, `BeginColdHandover`; `verifyRetirementReceipt`; `coldAdmissionHook`, `claimPredecessorStop`, `claimAdmissionHandover`, `wireClaimAdmission`; `productionClaimLocal.cleanup`, `prepareWith`, `clearUntracked`; `execlease.Binding`, `ClearStale`; `registry.ReleaseHold`; `hostclaim.ReadCompletedRelocation`.
- Produces: `completedRelocationDischarge` and the three-argument `cleanup` (C10); `relocationCompletedHandover`, `writerSessionReceipt`, `coldHandoverWith`, `relocationBefore`, `relocationAfter`, `wireClaimAdmission`'s completed branch (N6); `(*productionClaimLocal).DischargeCompleted`; `RelocationAssemblyConfig.Discharge`; `relocationStopProbe`, `relocationProbeFencePath`, `relocationProbeFence`, `relocationProbeFenceOwner`, `readRelocationProbeFence`, `relocationReleaseHold` with its discharge mark; `RelocationEffects.StopProbe`, `ReleaseHold` set.

- [ ] **Step 1: Write the failing tests**

The discharge tests (`relocationdischarge_linux_test.go`) use Task 8a's participation box: main's real `productionClaimLocal`, its real controller opened by `Prepare` at installing, the probe's launch in the box's launch journal (so main's ordinary cleanup would ask root to stop that session), and root's writer-session receipt completed in the guard. With C10's call removed from `cleanup`, both fail; with it, both pass. `TestRelocationCompletedHandoverRoutesOnlyTheCompletedPrior` posts to a unix socket and runs outside the sandbox. The two hostbox reconcile tests pass before this task's code: they pin stage A's behaviour, which rev 5 keeps (R5-1).

New tests: `TestRelocationCompletionDischargesParticipationWithoutRestart`, `TestRelocationRestartAfterServingCASRecoversParticipation`, `TestRelocationRestartDischargeSurvivesAFailedClaimRead`, `TestRelocationCompletedHandoverRoutesOnlyTheCompletedPrior`, `TestRelocationReleaseHoldWaitsForDischarge`, `TestRelocationSuccessorStartsOnlyAfterTheTargetsDischarge`, `TestRelocationStopProbeFencesStopsAndReadsRootsReceipt`, `TestRelocationStopProbeAfterARestartNeverTakesAForeignFence`, `TestRelocationStopProbeRetriesAFailedMarkerWrite`, `TestReconcileLeavesARelocatingTargetsRowToItsInstall`, `TestReconcileAdapterClearsTheHoldAfterCompletion`.

`internal/host/relocationdischarge_linux_test.go` (new):

```go
//go:build linux

package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostguard"
)

// probeStopped moves the participation box's relocation to a passed and
// stopped probe: dst's session 12 admitted into P1 at the install stamp,
// the guard activated there, and root's writer-session stop of session 12
// completed with its receipt in the guard journal (ruling 49). It returns
// the probing observation, the stop's fence target and root's receipt.
func (b *participationBox) probeStopped() (hostclaim.Observed, hostguard.FenceTarget, []byte) {
	b.t.Helper()
	ctx := b.t.Context()
	probing := b.update(func(c *hostclaim.Claim) error {
		stamp := c.Gen + 1
		c.Holder.Stamp, c.Holder.Session, c.Holder.Generation, c.Holder.WriterBox = stamp, 12, "P1", "dst"
		c.Holder.Admissions = append(c.Holder.Admissions, hostclaim.AdmissionRecord{Session: 12, Box: "dst", Generation: "P1", Predecessor: "g1", Mode: "cold", Region: "ie"})
		probe, _ := json.Marshal(hostclaim.Probe{Box: "dst", Session: 12, At: time.Date(2026, 10, 7, 3, 0, 0, 0, time.UTC)})
		c.Op.Phase = hostclaim.PhaseRelocatingProbing
		c.Op.Journal = map[string]string{"install_stamp": strconv.FormatUint(stamp, 10), "prepared": "P1", "prepared_opened": "P1", "probe": string(probe)}
		return nil
	})
	if err := b.guard.Activate(ctx, participationHost, "dst", nil); err != nil {
		b.t.Fatal(err)
	}
	h := probing.Claim.Holder
	target := hostguard.FenceTarget{FenceID: "fence-1", Region: "ie", Host: participationHost, Incarnation: h.Incarnation, Stamp: h.Stamp, Session: 12, Op: "rel-1", Phase: hostclaim.PhaseRelocatingProbing,
		ObligationID: hostguard.WriterStopObligation(12), Box: "dst", Enrollment: b.actor.Enrollment, BootID: "boot", ControllerID: "ctl", ClaimETag: probing.ETag, DirectoryRevision: "4"}
	// The probe's launch is in the box's launch journal, as the wake
	// journals it: main's ordinary cleanup would stop that session again.
	if err := b.launches.Prelaunch(ctx, hostbox.LaunchInventory{ControllerPID: 4101, ProcessStart: "start-1", Target: target,
		Groups: []hostbox.LaunchGroup{{RelativePath: "carlos/" + claimContainmentName(target), Device: 1, Inode: 12}}, NoState: true}); err != nil {
		b.t.Fatal(err)
	}
	if _, err := b.guard.BeginFence(ctx, target); err != nil {
		b.t.Fatal(err)
	}
	at := time.Date(2026, 10, 7, 3, 1, 0, 0, time.UTC)
	receipt := mustMarshalStopReceipt(StopReceipt{V: 1, ID: "r1", Kind: StopReceiptStopped, Region: "ie", ClaimETag: probing.ETag, ObligationID: target.ObligationID, FenceID: "fence-1", Host: participationHost,
		Incarnation: h.Incarnation, InstallationStamp: h.Stamp, WriterSession: 12, OperationID: "rel-1", Phase: hostclaim.PhaseRelocatingProbing, Box: "dst", Enrollment: b.actor.Enrollment,
		BootID: "boot", ControllerID: "ctl", DirectoryRevision: "4", EvidenceAt: at})
	if err := b.guard.CompleteFence(ctx, target, receipt, at, func(context.Context, hostguard.FenceTarget, []byte, time.Time) error { return nil }); err != nil {
		b.t.Fatal(err)
	}
	return probing, target, receipt
}

// serve is CompleteRelocation's serving CAS as the box sees it: kind
// serving on dst, the holder still the stopped probe session, and the
// serving op recording the stop.
func (b *participationBox) serve(receipt []byte) hostclaim.Observed {
	b.t.Helper()
	sum := sha256.Sum256(receipt)
	return b.update(func(c *hostclaim.Claim) error {
		done, _ := json.Marshal(hostclaim.CompletedRelocation{Op: "rel-1", Stop: hostclaim.ProbeStop{Box: "dst", Session: 12, Receipt: "fence-1", ReceiptSHA256: hex.EncodeToString(sum[:])},
			Stamp: c.Holder.Stamp, Phase: hostclaim.PhaseRelocatingProbing, Generation: c.Holder.Generation})
		c.Op = hostclaim.Op{Kind: hostclaim.KindServing, Exec: "dst", Participants: []string{"dst"}, Journal: map[string]string{hostclaim.JournalCompleted: string(done)}}
		return nil
	})
}

func (b *participationBox) servingCheck(o hostclaim.Observed) error {
	h := o.Claim.Holder
	return b.p.Check(b.t.Context(), b.actor, o.Claim, hostbox.Selection{Host: participationHost, Box: "dst", Region: "ie", Captured: hostguard.Captured{Incarnation: h.Incarnation, Stamp: h.Stamp}})
}

// Rev 3 finding 5, rulings 56 and 66, C10: completion without an agent
// restart. While the participation slot is open the serving Check denies
// (the wake cannot admit); DischargeCompleted closes the slot through main's
// Prepare, whose cleanup is C10's discharge by the slot's binding and the
// probe's receipt (no stop asked of root), ClearStale removes the record,
// the serving Check passes, and N6's handover finds the probe's receipt.
func TestRelocationCompletionDischargesParticipationWithoutRestart(t *testing.T) {
	ctx := t.Context()
	b := newParticipationBox(t)
	if err := b.p.Prepare(ctx, b.read()); err != nil { // acknowledged at installing
		t.Fatal(err)
	}
	_, target, receipt := b.probeStopped()
	serving := b.serve(receipt)
	if err := b.servingCheck(serving); err == nil {
		t.Fatal("the serving wake was admissible with the participation open")
	}
	if err := b.p.DischargeCompleted(ctx, serving); err != nil {
		t.Fatalf("discharge: %v", err)
	}
	if b.stops != 0 {
		t.Fatalf("the discharge asked root for %d stops", b.stops)
	}
	if len(b.p.slots) != 0 || len(b.records()) != 0 {
		t.Fatalf("slots %d records %v", len(b.p.slots), b.records())
	}
	if err := b.servingCheck(b.read()); err != nil {
		t.Fatalf("the serving Check after the discharge: %v", err)
	}
	h := relocationCompletedHandover{Guard: b.guard, Box: "dst"}
	if err := h.Before(ctx, b.read()); err != nil {
		t.Fatalf("N6 before admission: %v", err)
	}
	if r, err := h.receipt(ctx, b.read()); err != nil || r.Target != target {
		t.Fatalf("N6's prior: %+v %v", r.Target, err)
	}
}

// Rev 4 finding 3, ruling 66: the agent restarts after the serving CAS,
// with the participation's .hostexec record left behind. The new process's
// DischargeCompleted reaches clearUntracked, C10 discharges by the
// record's binding (no stop asked, the probe's fence untouched),
// ClearStale removes the record, and the first serving wake's handover
// from the probe's receipt is accepted by the guard.
func TestRelocationRestartAfterServingCASRecoversParticipation(t *testing.T) {
	ctx := t.Context()
	b := newParticipationBox(t)
	if err := b.p.Prepare(ctx, b.read()); err != nil { // acknowledged at installing
		t.Fatal(err)
	}
	slot := b.p.slots[participationHost]
	_, target, receipt := b.probeStopped()
	serving := b.serve(receipt)
	// The crash: the process ends and its controller with it; the record
	// stays. The restarted agent has no slot.
	_ = slot.Controller.Close(ctx)
	b.p.mu.Lock()
	b.p.slots = map[string]*claimParticipation{}
	b.p.mu.Unlock()
	if len(b.records()) != 1 {
		t.Fatalf("records after the crash: %v", b.records())
	}
	if err := b.p.DischargeCompleted(ctx, serving); err != nil {
		t.Fatalf("discharge after the restart: %v", err)
	}
	if b.stops != 0 || len(b.records()) != 0 {
		t.Fatalf("stops %d records %v", b.stops, b.records())
	}
	h := serving.Claim.Holder
	got, err := b.guard.CompletedWriterStops(ctx, participationHost, hostguard.Captured{Incarnation: h.Incarnation, Stamp: h.Stamp}, "rel-1", "dst")
	if err != nil || len(got) != 1 || got[0].Target != target {
		t.Fatalf("the probe's receipt changed: %+v %v", got, err)
	}
	if err := b.servingCheck(b.read()); err != nil {
		t.Fatalf("the serving Check: %v", err)
	}
	// The first serving wake: a cold admission at session and stamp 40;
	// the guard's handover barrier over the probe's receipt is accepted.
	admitted := b.update(func(c *hostclaim.Claim) error {
		c.Holder.Stamp, c.Holder.Session, c.Holder.Generation = 40, 40, "g40"
		c.Holder.Admissions = append(c.Holder.Admissions, hostclaim.AdmissionRecord{Session: 40, Box: "dst", Generation: "g40", Predecessor: "P1", Mode: "cold", Region: "ie"})
		return nil
	})
	barrier := target
	barrier.FenceID, barrier.Stamp, barrier.Session, barrier.Op, barrier.Phase, barrier.ObligationID, barrier.ClaimETag = "handover-1", 40, 40, "", "", "", admitted.ETag
	if err := b.guard.BeginColdHandover(ctx, target, barrier, func(*hostclaim.Claim) error { return nil }); err != nil {
		t.Fatalf("the serving handover from the probe's receipt: %v", err)
	}
}
```

`internal/host/relocationdischarge_restart_unix_test.go` (new):

```go
//go:build unix

package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
	execlease "github.com/carlosframework/platform/internal/hostexec"
	"github.com/carlosframework/platform/internal/hostguard"
	"github.com/carlosframework/platform/internal/release"
)

// guardClaims is the guard's claim reader, set by the test.
type guardClaims struct {
	mu  sync.Mutex
	obs hostclaim.Observed
}

func (g *guardClaims) set(o hostclaim.Observed) { g.mu.Lock(); g.obs = o; g.mu.Unlock() }
func (g *guardClaims) Read(context.Context, string) (hostclaim.Observed, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.obs, nil
}

// failFirstClaimRead fails the first Get of the claim key only: C10's
// re-read (Astra round 4).
type failFirstClaimRead struct {
	release.Store
	key    string
	failed bool
	mu     sync.Mutex
}

var errClaimReadDown = errors.New("control store unreachable")

func (s *failFirstClaimRead) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.mu.Lock()
	first := key == s.key && !s.failed
	if first {
		s.failed = true
	}
	s.mu.Unlock()
	if first {
		return nil, "", errClaimReadDown
	}
	return s.Store.Get(ctx, key)
}

// Astra round 4 (rev 4.2, ruling 70): after a restart between the serving
// CAS and the participation discharge, a failure of only C10's claim
// re-read never falls through to ordinary cleanup. Cleanup fails with that
// error, nothing is stopped, the completed probe's fence is not replaced;
// on retry the participation is discharged by the binding and the probe's
// receipt, and the first serving wake's cold handover (N6's prior, the
// probe's receipt) is accepted by the guard.
func TestRelocationRestartDischargeSurvivesAFailedClaimRead(t *testing.T) {
	ctx := t.Context()
	const host, box = "shop.example", "dst"
	created := time.Date(2026, 10, 7, 0, 0, 0, 0, time.UTC)
	inc, err := hostclaim.Incarnation("acct", "app", host, created)
	if err != nil {
		t.Fatal(err)
	}
	holder := func(session, stamp uint64, gen string) *hostclaim.Holder {
		return &hostclaim.Holder{Family: "instance", Key: "apps/acct/app/instances/" + host + ".json", Account: "acct", App: "app", Incarnation: inc, CreatedAt: created,
			Location: "instances/" + host, Stamp: stamp, Session: session, Generation: gen, WriterBox: box,
			Admissions: []hostclaim.AdmissionRecord{{Session: 12, Box: box, Generation: "P1", Mode: "cold", Region: "ie"}}}
	}
	probing := hostclaim.Observed{Host: host, ETag: "e1", Claim: &hostclaim.Claim{V: 2, Gen: 30, Host: host, Holder: holder(12, 9, "P1"),
		Op: hostclaim.Op{Kind: hostclaim.KindRelocating, ID: "rel-1", Phase: hostclaim.PhaseRelocatingProbing, Exec: box, Participants: []string{box}}}}
	reader := &guardClaims{obs: probing}
	dataDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dataDir, "hostguard"), 0o770); err != nil {
		t.Fatal(err)
	}
	guard := hostguard.Guard{DataDir: dataDir, LockDir: t.TempDir(), Claims: reader}
	if err := guard.Activate(ctx, host, box, nil); err != nil {
		t.Fatal(err)
	}
	// The probe's writer-session stop, completed with root's receipt
	// (ruling 49), while the op was still relocating/probing.
	prior := hostguard.FenceTarget{FenceID: "fence-1", Region: "ie", Host: host, Incarnation: inc, Stamp: 9, Session: 12, Op: "rel-1", Phase: hostclaim.PhaseRelocatingProbing,
		ObligationID: hostguard.WriterStopObligation(12), Box: box, Enrollment: "enr", BootID: "boot", ControllerID: "ctl", ClaimETag: "e1", DirectoryRevision: "1"}
	if _, err := guard.BeginFence(ctx, prior); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 10, 11, 9, 0, 0, 0, time.UTC)
	receipt := mustMarshalStopReceipt(StopReceipt{V: 1, ID: "r1", Kind: StopReceiptStopped, Region: "ie", ClaimETag: "e1", ObligationID: prior.ObligationID, FenceID: "fence-1", Host: host, Incarnation: inc,
		InstallationStamp: 9, WriterSession: 12, OperationID: "rel-1", Phase: hostclaim.PhaseRelocatingProbing, Box: box, Enrollment: "enr", BootID: "boot", ControllerID: "ctl", DirectoryRevision: "1", EvidenceAt: at})
	if err := guard.CompleteFence(ctx, prior, receipt, at, func(context.Context, hostguard.FenceTarget, []byte, time.Time) error { return nil }); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(receipt)
	done, _ := json.Marshal(hostclaim.CompletedRelocation{Op: "rel-1", Stop: hostclaim.ProbeStop{Box: box, Session: 12, Receipt: "fence-1", ReceiptSHA256: hex.EncodeToString(sum[:])}, Stamp: 9, Phase: hostclaim.PhaseRelocatingProbing, Generation: "P1"})
	serving := &hostclaim.Claim{V: 2, Gen: 31, Host: host, Holder: holder(12, 9, "P1"),
		Op: hostclaim.Op{Kind: hostclaim.KindServing, Exec: box, Participants: []string{box}, Journal: map[string]string{hostclaim.JournalCompleted: string(done)}}}
	raw, err := json.Marshal(serving)
	if err != nil {
		t.Fatal(err)
	}
	key, _ := hostclaim.Key(host)
	dir := release.NewDirStore(t.TempDir())
	if _, err := dir.Put(ctx, key, raw, ""); err != nil {
		t.Fatal(err)
	}
	if obs, err := hostclaim.Read(ctx, dir, host); err != nil || obs.Claim.Op.Kind != hostclaim.KindServing {
		t.Fatalf("the serving claim does not read back: %v", err)
	}
	reader.set(hostclaim.Observed{Host: host, ETag: "e2", Claim: serving})
	store := &failFirstClaimRead{Store: dir, key: key}
	stops := 0
	a := &ClaimAssembly{Claims: store, Guard: guard, Wake: &ClaimWakeAssembly{}, Launches: &hostbox.LaunchJournal{},
		Reconcile: &hostbox.ReconcileAdapter{Census: &hostbox.EmptyInstallationCensus{}},
		collectStop: func(context.Context, StopRequest, StopDrainer) (StopResult, error) {
			stops++
			return StopResult{}, errors.New("a serving-shaped stop")
		}}
	p := &productionClaimLocal{assembly: a, slots: map[string]*claimParticipation{}}
	// The restart: clearUntracked hands cleanup the current serving
	// observation and the persisted .hostexec binding.
	binding := execlease.Binding{Box: box, Enrollment: "enr", Host: host, Incarnation: inc, Op: "rel-1", BootID: "boot-0"}
	current := hostclaim.Observed{Host: host, ETag: "e2", Claim: serving}

	if err := p.cleanup(ctx, current, binding); !errors.Is(err, errClaimReadDown) {
		t.Fatalf("a failed C10 read fell through: %v", err)
	}
	if stops != 0 {
		t.Fatal("ordinary cleanup asked a stop while the claim read was failing")
	}
	if got, err := guard.CompletedWriterStops(ctx, host, hostguard.Captured{Incarnation: inc, Stamp: 9}, "rel-1", box); err != nil || len(got) != 1 || got[0].Target != prior {
		t.Fatalf("the probe's receipt changed: %+v %v", got, err)
	}

	// The retry: storage recovered.
	if err := p.cleanup(ctx, current, binding); err != nil {
		t.Fatalf("the retry did not discharge: %v", err)
	}
	if stops != 0 {
		t.Fatal("the discharge asked a stop")
	}
	// The first serving wake: N6's Before verifies the receipt, stopping
	// nothing; after its cold admission (session and stamp 40), the
	// guard's handover barrier over the probe's receipt is accepted,
	// which a replacement fence would have refused (ErrFenceActive).
	h := relocationCompletedHandover{Guard: guard, Box: box}
	if err := h.Before(ctx, current); err != nil {
		t.Fatalf("N6 before admission: %v", err)
	}
	r, err := h.receipt(ctx, current)
	if err != nil || r.Target != prior {
		t.Fatalf("N6's prior is not the probe's receipt: %+v %v", r.Target, err)
	}
	admitted := *serving
	admitted.Holder = holder(40, 40, "g40")
	admitted.Holder.Admissions = append(admitted.Holder.Admissions, hostclaim.AdmissionRecord{Session: 40, Box: box, Generation: "g40", Mode: "cold", Region: "ie"})
	reader.set(hostclaim.Observed{Host: host, ETag: "e3", Claim: &admitted})
	barrier := prior
	barrier.FenceID, barrier.Stamp, barrier.Session, barrier.Op, barrier.Phase, barrier.ObligationID, barrier.ClaimETag = "handover-1", 40, 40, "", "", "", "e3"
	if err := guard.BeginColdHandover(ctx, prior, barrier, func(*hostclaim.Claim) error { return nil }); err != nil {
		t.Fatalf("the serving handover from the probe's receipt: %v", err)
	}
}
```

`internal/host/relocationhandover_unix_test.go` (new):

```go
//go:build unix

package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
)

// N6, ruling 56: wireClaimAdmission with the completed-relocation branch.
// The first serving wake after a relocation completed on this box hands
// over from the probe's existing receipt: before admission the receipt is
// found and verified and nothing is stopped; after it, root's
// /claim/handover is posted that receipt's target as the prior. Any other
// serving prior keeps main's stop and main's local handover.
func TestRelocationCompletedHandoverRoutesOnlyTheCompletedPrior(t *testing.T) {
	ctx := t.Context()
	f := newStopProbeFixture(t)
	if _, err := f.stop(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(f.receipt)
	done, _ := json.Marshal(hostclaim.CompletedRelocation{Op: "rel-1", Stop: hostclaim.ProbeStop{Box: "dst", Session: 12, Receipt: "fence-1", ReceiptSHA256: hex.EncodeToString(sum[:])},
		Stamp: 9, Phase: hostclaim.PhaseRelocatingProbing, Generation: "P1"})
	serving := func(journal map[string]string) hostclaim.Observed {
		c := *f.obs.Claim
		c.Op = hostclaim.Op{Kind: hostclaim.KindServing, Exec: "dst", Participants: []string{"dst"}, Journal: journal}
		return hostclaim.Observed{Host: f.obs.Host, ETag: "e2", Claim: &c}
	}
	completedPrior := serving(map[string]string{hostclaim.JournalCompleted: string(done)})
	plainPrior := serving(nil)
	admitted := func(prior hostclaim.Observed) hostclaim.Observed {
		c := *prior.Claim
		h := *c.Holder
		h.Stamp, h.Session, h.Generation = 40, 40, "g40"
		c.Holder = &h
		return hostclaim.Observed{Host: prior.Host, ETag: "e3", Claim: &c}
	}

	// Root's handover endpoint, recording what it is posted.
	socket := filepath.Join(t.TempDir(), "c.sock")
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	var posted []coldHandoverRequest
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req coldHandoverRequest
		if r.URL.Path != "/claim/handover" || json.NewDecoder(r.Body).Decode(&req) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		posted = append(posted, req)
		w.WriteHeader(http.StatusNoContent)
	})}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })

	stops, locals := 0, 0
	w := &ClaimWakeAssembly{Stop: func(context.Context, hostclaim.Observed) error { stops++; return nil }}
	local := func(context.Context, hostclaim.Observed, hostclaim.Observed) error { locals++; return nil }
	identity := handoverRecoveryIdentity(t, hostbox.Actor{Box: "dst", Enrollment: "enr", Region: "ie", Revision: 1})
	completed := &relocationCompletedHandover{Guard: f.a.Guard, Identity: identity, Socket: socket, Box: "dst"}
	wireClaimAdmission(w, "dst", local, claimCrossBoxHandover{}, &ClaimRelocationOwners{}, completed)

	if err := w.BeforeAdmission(ctx, completedPrior); err != nil || stops != 0 {
		t.Fatalf("before the completed prior's admission: %v (stops %d)", err, stops)
	}
	if err := w.AfterAdmission(ctx, completedPrior, admitted(completedPrior)); err != nil {
		t.Fatalf("after the completed prior's admission: %v", err)
	}
	if len(posted) != 1 || posted[0].Prior != f.target || posted[0].Next.Session != 40 || posted[0].Next.Box != "dst" || locals != 0 {
		t.Fatalf("root was posted %+v (locals %d)", posted, locals)
	}

	if err := w.BeforeAdmission(ctx, plainPrior); err != nil || stops != 1 {
		t.Fatalf("a serving prior without the record: %v (stops %d)", err, stops)
	}
	if err := w.AfterAdmission(ctx, plainPrior, admitted(plainPrior)); err != nil || locals != 1 || len(posted) != 1 {
		t.Fatalf("a serving prior's handover: %v (locals %d, posted %d)", err, locals, len(posted))
	}

	// A record whose stop is not root's receipt is refused before anything.
	forged := serving(map[string]string{hostclaim.JournalCompleted: string(mustJSON(t, hostclaim.CompletedRelocation{Op: "rel-1",
		Stop: hostclaim.ProbeStop{Box: "dst", Session: 12, Receipt: "fence-1", ReceiptSHA256: hex.EncodeToString(make([]byte, 32))}, Stamp: 9, Phase: hostclaim.PhaseRelocatingProbing, Generation: "P1"}))})
	if err := w.BeforeAdmission(ctx, forged); err == nil || stops != 1 {
		t.Fatalf("a forged record: %v (stops %d)", err, stops)
	}
}
```

`internal/host/relocationreleasehold_test.go` (new):

```go
//go:build unix

package host

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostrelocate"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// Ruling 66 (Astra round 3 finding 2) and ruling 76 (Astra round 6
// findings 1 and 3): after the serving CAS, the target discharges main's
// participation, releases its row's relocating hold, lifts the fence its
// probe stop installed under the persisted owner, and marks the completed
// relocation discharged, in that order. A refused discharge leaves all of
// it, so the edge keeps the row held, the activator wakes nothing and no
// successor starts; a holder moved off the probe session while the row is
// held is refused; another operation's fence is never lifted; a replay
// after the hold went only lifts and marks; a claim that does not serve on
// this box is left alone.
func TestRelocationReleaseHoldWaitsForDischarge(t *testing.T) {
	const host, box = "shop.example", "dst"
	ctx := t.Context()
	created := time.Date(2026, 10, 7, 0, 0, 0, 0, time.UTC)
	inc, err := hostclaim.Incarnation("acct", "app", host, created)
	if err != nil {
		t.Fatal(err)
	}
	done, _ := json.Marshal(hostclaim.CompletedRelocation{Op: "rel-1", Stop: hostclaim.ProbeStop{Box: box, Session: 12, Receipt: "fence-1", ReceiptSHA256: strings.Repeat("a", 64)}, Stamp: 9, Phase: hostclaim.PhaseRelocatingProbing, Generation: "P1"})
	claim := func(change func(*hostclaim.Claim)) *hostclaim.Claim {
		c := &hostclaim.Claim{V: 2, Gen: 31, Host: host,
			Holder: &hostclaim.Holder{Family: "instance", Key: "apps/acct/app/instances/" + host + ".json", Account: "acct", App: "app", Incarnation: inc, CreatedAt: created,
				Location: "instances/" + host, Stamp: 9, Session: 12, Generation: "P1", WriterBox: box, Admissions: []hostclaim.AdmissionRecord{{Session: 12, Box: box, Generation: "P1", Mode: "cold", Region: "ie"}}},
			Op: hostclaim.Op{Kind: hostclaim.KindServing, Exec: box, Participants: []string{box}, Journal: map[string]string{hostclaim.JournalCompleted: string(done)}}}
		if change != nil {
			change(c)
		}
		return c
	}
	type world struct {
		order     []string
		store     release.Store
		reg       *registry.Registry
		act       *stopProbeActivator
		owner     string
		discharge error
		hold      func(context.Context, string, string) error
	}
	setup := func(t *testing.T, c *hostclaim.Claim) *world {
		t.Helper()
		w := &world{store: release.NewDirStore(t.TempDir())}
		raw, _ := json.Marshal(c)
		key, _ := hostclaim.Key(host)
		if _, err := w.store.Put(ctx, key, raw, ""); err != nil {
			t.Fatal(err)
		}
		if w.reg, err = registry.Open(filepath.Join(t.TempDir(), "registry.db")); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { w.reg.Close() })
		if err := w.reg.Upsert(registry.Route{Host: host, Status: "relocating", HoldOp: "rel-1", Socket: "/run/shop.sock"}); err != nil {
			t.Fatal(err)
		}
		// The probe stop's fence, under the owner it persisted.
		dataDir := t.TempDir()
		marker, err := relocationProbeFencePath(dataDir, "rel-1")
		if err != nil {
			t.Fatal(err)
		}
		if w.owner, err = relocationProbeFenceOwner(marker, host, 12); err != nil {
			t.Fatal(err)
		}
		w.act = newStopProbeActivator(&w.order)
		fctx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		if _, err := w.act.svc.FenceAndStopAs(fctx, host, 12, w.owner); err != nil && !errors.Is(err, activator.ErrStopUnproven) {
			t.Fatal(err)
		}
		a := ClaimAssembly{Claims: w.store, stopLocal: func(context.Context) (claimStopLocal, error) {
			return claimStopLocal{Actor: hostbox.Actor{Box: box}}, nil
		}}
		cfg := RelocationAssemblyConfig{Registry: w.reg, Activator: w.act, DataDir: dataDir, Discharge: func(_ context.Context, o hostclaim.Observed) error {
			if row, _ := w.reg.Get(host); row == nil || row.HoldOp != "rel-1" {
				t.Error("the hold was released before the discharge")
			}
			w.order = append(w.order, "discharge")
			return w.discharge
		}}
		w.hold = a.relocationReleaseHold(cfg)
		return w
	}
	held := func(w *world) bool {
		row, err := w.reg.Get(host)
		return err == nil && row != nil && row.Status == "relocating" && row.HoldOp == "rel-1"
	}
	marked := func(w *world) bool {
		obs, err := hostclaim.Read(ctx, w.store, host)
		if err != nil {
			t.Fatal(err)
		}
		r, ok := hostclaim.ReadCompletedRelocation(obs.Claim)
		return ok && r.Discharged
	}
	t.Run("the discharge first, then the hold, the fence and the mark", func(t *testing.T) {
		w := setup(t, claim(nil))
		if err := w.hold(ctx, host, "rel-1"); err != nil {
			t.Fatal(err)
		}
		if want := []string{"discharge", "lift"}; !slices.Equal(w.order, want) || held(w) || w.act.svc.Fenced(host) || !marked(w) {
			t.Fatalf("order %v held=%v fenced=%v marked=%v", w.order, held(w), w.act.svc.Fenced(host), marked(w))
		}
		// A replay of a marked relocation does nothing at all.
		w.order = nil
		if err := w.hold(ctx, host, "rel-1"); err != nil || len(w.order) != 0 {
			t.Fatalf("replay: %v %v", err, w.order)
		}
	})
	t.Run("a refused discharge keeps everything", func(t *testing.T) {
		w := setup(t, claim(nil))
		w.discharge = errors.New("the participation slot is still open")
		if err := w.hold(ctx, host, "rel-1"); !errors.Is(err, w.discharge) {
			t.Fatalf("got %v", err)
		}
		if want := []string{"discharge"}; !slices.Equal(w.order, want) || !held(w) || w.act.svc.FenceGeneration(host) != 12 || marked(w) {
			t.Fatalf("order %v held=%v fence=%d marked=%v", w.order, held(w), w.act.svc.FenceGeneration(host), marked(w))
		}
	})
	t.Run("another operation's fence after a restart stays", func(t *testing.T) {
		w := setup(t, claim(nil))
		w.act.svc = &activator.Service{} // the restart: this box's fence is gone
		w.act.foreignFence(t, host, 12)
		if err := w.hold(ctx, host, "rel-1"); err != nil {
			t.Fatal(err)
		}
		if held(w) || w.act.svc.FenceGeneration(host) != 12 || !marked(w) {
			t.Fatalf("held=%v fence=%d marked=%v", held(w), w.act.svc.FenceGeneration(host), marked(w))
		}
	})
	t.Run("a replay after the hold went only lifts and marks", func(t *testing.T) {
		// The hold was released, then the agent stopped before the lift;
		// a serving wake has since moved the holder on.
		w := setup(t, claim(func(c *hostclaim.Claim) { c.Holder.Session = 13 }))
		if _, err := w.reg.ReleaseHold(host, "rel-1"); err != nil {
			t.Fatal(err)
		}
		if err := w.hold(ctx, host, "rel-1"); err != nil {
			t.Fatal(err)
		}
		if want := []string{"lift"}; !slices.Equal(w.order, want) || w.act.svc.Fenced(host) || !marked(w) {
			t.Fatalf("order %v fenced=%v marked=%v", w.order, w.act.svc.Fenced(host), marked(w))
		}
	})
	t.Run("a holder moved off the probe session while held", func(t *testing.T) {
		w := setup(t, claim(func(c *hostclaim.Claim) { c.Holder.Session, c.Holder.Stamp = 40, 40 }))
		if err := w.hold(ctx, host, "rel-1"); !errors.Is(err, hostrelocate.ErrRefused) || len(w.order) != 0 || !held(w) || marked(w) {
			t.Fatalf("%v order %v held=%v", err, w.order, held(w))
		}
	})
	t.Run("no row is refused", func(t *testing.T) {
		w := setup(t, claim(nil))
		if err := w.reg.Delete(host); err != nil {
			t.Fatal(err)
		}
		if err := w.hold(ctx, host, "rel-1"); !errors.Is(err, hostrelocate.ErrRefused) || len(w.order) != 0 || marked(w) {
			t.Fatalf("%v order %v", err, w.order)
		}
	})
	for name, change := range map[string]func(*hostclaim.Claim){
		"still relocating": func(c *hostclaim.Claim) {
			c.Op = hostclaim.Op{Kind: hostclaim.KindRelocating, ID: "rel-1", Phase: hostclaim.PhaseRelocatingProbing, Exec: box, Participants: []string{"src", box},
				Intent: map[string]string{"region": "ie", "source_box": "src", "target_box": box}}
		},
		"serving on another box": func(c *hostclaim.Claim) {
			c.Op.Exec, c.Op.Participants, c.Holder.WriterBox = "src", []string{"src"}, "src"
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := setup(t, claim(change))
			if err := w.hold(ctx, host, "rel-1"); err != nil || len(w.order) != 0 || !held(w) || w.act.svc.FenceGeneration(host) != 12 {
				t.Fatalf("%v order %v held=%v", err, w.order, held(w))
			}
		})
	}
}

// Astra round 6, finding 3, through the target's real hold release and
// the real start CAS: a successor relocation from the box a relocation
// completed on starts only once that box has discharged its probe's
// participation and marked it.
func TestRelocationSuccessorStartsOnlyAfterTheTargetsDischarge(t *testing.T) {
	const host, box = "shop.example", "dst"
	ctx := t.Context()
	created := time.Date(2026, 10, 7, 0, 0, 0, 0, time.UTC)
	inc, err := hostclaim.Incarnation("acct", "app", host, created)
	if err != nil {
		t.Fatal(err)
	}
	done, _ := json.Marshal(hostclaim.CompletedRelocation{Op: "rel-1", Stop: hostclaim.ProbeStop{Box: box, Session: 12, Receipt: "fence-1", ReceiptSHA256: strings.Repeat("a", 64)}, Stamp: 9, Phase: hostclaim.PhaseRelocatingProbing, Generation: "P1"})
	c := &hostclaim.Claim{V: 2, Gen: 31, Host: host,
		Holder: &hostclaim.Holder{Family: "instance", Key: "apps/acct/app/instances/" + host + ".json", Account: "acct", App: "app", Incarnation: inc, CreatedAt: created,
			Location: "instances/" + host, Stamp: 9, Session: 12, Generation: "P1", WriterBox: box, Admissions: []hostclaim.AdmissionRecord{{Session: 12, Box: box, Generation: "P1", Mode: "cold", Region: "ie"}}},
		Op: hostclaim.Op{Kind: hostclaim.KindServing, Exec: box, Participants: []string{box}, Journal: map[string]string{hostclaim.JournalCompleted: string(done)}}}
	store := release.NewDirStore(t.TempDir())
	raw, _ := json.Marshal(c)
	key, _ := hostclaim.Key(host)
	if _, err := store.Put(ctx, key, raw, ""); err != nil {
		t.Fatal(err)
	}
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	if err := reg.Upsert(registry.Route{Host: host, Status: "relocating", HoldOp: "rel-1", Socket: "/run/shop.sock"}); err != nil {
		t.Fatal(err)
	}
	var order []string
	refused := errors.New("the participation slot is still open")
	discharge := refused
	a := ClaimAssembly{Claims: store, stopLocal: func(context.Context) (claimStopLocal, error) {
		return claimStopLocal{Actor: hostbox.Actor{Box: box}}, nil
	}}
	hold := a.relocationReleaseHold(RelocationAssemblyConfig{Registry: reg, Activator: newStopProbeActivator(&order), DataDir: t.TempDir(),
		Discharge: func(context.Context, hostclaim.Observed) error { return discharge }})
	start := func() error {
		obs, err := hostclaim.Read(ctx, store, host)
		if err != nil {
			t.Fatal(err)
		}
		_, err = hostclaim.StartRelocation(ctx, store, obs, hostclaim.RelocationStart{OpID: "rel-2", By: "box:wrk", Now: created.Add(3 * time.Hour), Region: "ie", Reason: hostclaim.ReasonDrain,
			SourceBox: box, SourceEnrollment: strings.Repeat("c", 32), TargetBox: "spa", TargetEnrollment: strings.Repeat("d", 32), DirectoryRevision: 2, AdmissionID: "adm-2"}, nil)
		return err
	}
	if err := hold(ctx, host, "rel-1"); !errors.Is(err, refused) {
		t.Fatalf("hold: %v", err)
	}
	if err := start(); !errors.Is(err, hostclaim.ErrPendingChore) {
		t.Fatalf("the successor started before the target's discharge: %v", err)
	}
	discharge = nil
	if err := hold(ctx, host, "rel-1"); err != nil {
		t.Fatal(err)
	}
	if err := start(); err != nil {
		t.Fatalf("the successor after the discharge: %v", err)
	}
}
```

`internal/host/relocationstopprobe_unix_test.go` (new):

```go
//go:build unix

package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostguard"
)

// stopProbeActivator is a real activator.Service's fences, the calls
// recorded in order. Replacing svc is an agent restart: the activator's
// fences live only in its process. failNext, when set, is the next
// FenceAndStopAs's answer instead of the service's.
type stopProbeActivator struct {
	order    *[]string
	svc      *activator.Service
	failNext error
}

func newStopProbeActivator(order *[]string) *stopProbeActivator {
	return &stopProbeActivator{order: order, svc: &activator.Service{}}
}

func (a *stopProbeActivator) ProbeWake(context.Context, activator.ProbeConfig) (activator.ProbeResult, error) {
	return activator.ProbeResult{}, errors.New("not a probe")
}

func (a *stopProbeActivator) FenceAndStopAs(ctx context.Context, host string, generation uint64, owner string) (*activator.StopEvidence, error) {
	*a.order = append(*a.order, "fence-as")
	if err := a.failNext; err != nil {
		a.failNext = nil
		return nil, err
	}
	return a.svc.FenceAndStopAs(ctx, host, generation, owner)
}

func (a *stopProbeActivator) LiftFenceAs(host string, generation uint64, owner string) bool {
	*a.order = append(*a.order, "lift")
	return a.svc.LiftFenceAs(host, generation, owner)
}

// foreignFence installs another operation's plain fence on a.svc.
func (a *stopProbeActivator) foreignFence(t *testing.T, host string, generation uint64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err := a.svc.FenceAndStop(ctx, host, generation); err != nil && !errors.Is(err, activator.ErrStopUnproven) {
		t.Fatal(err)
	}
}

// stopProbeFixture is a target at relocating/probing whose probe passed
// with session 12: the guard activated at the install stamp, main's
// Wake.Stop standing for root's writer-session stop (it fences and
// completes the stop in the guard journal with a receipt), and the probe
// stop's provider bound to them.
type stopProbeFixture struct {
	t       *testing.T
	order   []string
	act     *stopProbeActivator
	a       ClaimAssembly
	cfg     RelocationAssemblyConfig
	obs     hostclaim.Observed
	receipt []byte
	target  hostguard.FenceTarget
}

func newStopProbeFixture(t *testing.T) *stopProbeFixture {
	t.Helper()
	ctx := t.Context()
	const host, box = "shop.example", "dst"
	created := time.Date(2026, 10, 7, 0, 0, 0, 0, time.UTC)
	inc, err := hostclaim.Incarnation("acct", "app", host, created)
	if err != nil {
		t.Fatal(err)
	}
	probe, _ := json.Marshal(hostclaim.Probe{Box: box, Session: 12, At: created.Add(time.Hour)})
	f := &stopProbeFixture{t: t}
	f.obs = hostclaim.Observed{Host: host, ETag: "e1", Claim: &hostclaim.Claim{V: 2, Gen: 30, Host: host,
		Holder: &hostclaim.Holder{Family: "instance", Key: "apps/acct/app/instances/" + host + ".json", Account: "acct", App: "app", Incarnation: inc, CreatedAt: created,
			Location: "instances/" + host, Stamp: 9, Session: 12, Generation: "P1", WriterBox: box, Admissions: []hostclaim.AdmissionRecord{{Session: 12, Box: box, Generation: "P1", Mode: "cold", Region: "ie"}}},
		Op: hostclaim.Op{Kind: hostclaim.KindRelocating, ID: "rel-1", Phase: hostclaim.PhaseRelocatingProbing, Exec: box, Participants: []string{"src", box}, Journal: map[string]string{"probe": string(probe)}}}}
	dataDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dataDir, "hostguard"), 0o770); err != nil {
		t.Fatal(err)
	}
	guard := hostguard.Guard{DataDir: dataDir, LockDir: t.TempDir(), Claims: &guardClaims{obs: f.obs}}
	if err := guard.Activate(ctx, host, box, nil); err != nil {
		t.Fatal(err)
	}
	f.target = hostguard.FenceTarget{FenceID: "fence-1", Region: "ie", Host: host, Incarnation: inc, Stamp: 9, Session: 12, Op: "rel-1", Phase: hostclaim.PhaseRelocatingProbing,
		ObligationID: hostguard.WriterStopObligation(12), Box: box, Enrollment: "enr", BootID: "boot", ControllerID: "ctl", ClaimETag: "e1", DirectoryRevision: "1"}
	at := created.Add(2 * time.Hour)
	f.receipt = mustMarshalStopReceipt(StopReceipt{V: 1, ID: "r1", Kind: StopReceiptStopped, Region: "ie", ClaimETag: "e1", ObligationID: f.target.ObligationID, FenceID: "fence-1", Host: host, Incarnation: inc,
		InstallationStamp: 9, WriterSession: 12, OperationID: "rel-1", Phase: hostclaim.PhaseRelocatingProbing, Box: box, Enrollment: "enr", BootID: "boot", ControllerID: "ctl", DirectoryRevision: "1", EvidenceAt: at})
	wake := &ClaimWakeAssembly{Stop: func(ctx context.Context, o hostclaim.Observed) error {
		f.order = append(f.order, "wake-stop")
		// Root's writer-session stop: deterministic, so a repeat meets the
		// same, already completed, fence.
		if got, err := guard.CompletedWriterStops(ctx, host, hostguard.Captured{Incarnation: inc, Stamp: 9}, "rel-1", box); err == nil && len(got) == 1 {
			return nil
		}
		if _, err := guard.BeginFence(ctx, f.target); err != nil {
			return err
		}
		return guard.CompleteFence(ctx, f.target, f.receipt, at, func(context.Context, hostguard.FenceTarget, []byte, time.Time) error { return nil })
	}}
	f.act = newStopProbeActivator(&f.order)
	f.a = ClaimAssembly{Guard: guard, Wake: wake, stopLocal: func(context.Context) (claimStopLocal, error) {
		return claimStopLocal{Actor: hostbox.Actor{Box: box, Enrollment: "enr", Region: "ie", Revision: 1}, BootID: "boot", ControllerID: "ctl", PID: 100, ProcessStart: "5000"}, nil
	}}
	f.cfg = RelocationAssemblyConfig{Activator: f.act, DataDir: dataDir}
	return f
}

func (f *stopProbeFixture) stop() (hostclaim.ProbeStop, error) {
	return f.a.relocationStopProbe(f.cfg)(f.t.Context(), f.obs)
}

// marker is the probe stop's persisted owner for rel-1.
func (f *stopProbeFixture) marker() relocationProbeFence {
	f.t.Helper()
	path, err := relocationProbeFencePath(f.cfg.DataDir, "rel-1")
	if err != nil {
		f.t.Fatal(err)
	}
	rec, ok, err := readRelocationProbeFence(path)
	if err != nil || !ok {
		f.t.Fatalf("no probe-fence marker: %v", err)
	}
	return rec
}

// Ruling 49 steps 1 to 3 with ruling 75's owned fence, against the real
// activator: the owner is persisted, then the fence goes in before root is
// asked; an unproven stop (the probe's entry is gone) still asks root;
// root's receipt is the guard journal's writer-session stop of the probe's
// session; a repeat meets its own fence and returns the same ProbeStop;
// another operation's fence and an uninstalled fence stop everything with
// nothing asked of root and the other fence as it was.
func TestRelocationStopProbeFencesStopsAndReadsRootsReceipt(t *testing.T) {
	sum := func(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
	const host = "shop.example"
	t.Run("the probe's session", func(t *testing.T) {
		f := newStopProbeFixture(t)
		s, err := f.stop()
		if err != nil {
			t.Fatal(err)
		}
		if want := (hostclaim.ProbeStop{Box: "dst", Session: 12, Receipt: "fence-1", ReceiptSHA256: sum(f.receipt)}); s != want {
			t.Fatalf("stop %+v, want %+v", s, want)
		}
		if want := []string{"fence-as", "wake-stop"}; !slices.Equal(f.order, want) {
			t.Fatalf("order %v, want %v", f.order, want)
		}
		m := f.marker()
		if m.Host != host || m.Session != 12 || len(m.Owner) != 32 || f.act.svc.FenceGeneration(host) != 12 {
			t.Fatalf("marker %+v, fence %d", m, f.act.svc.FenceGeneration(host))
		}
		// A repeat (the claim CAS lost, or a later pass) meets its own
		// fence under the same owner.
		f.order = nil
		again, err := f.stop()
		if err != nil || again != s {
			t.Fatalf("repeat: %+v %v", again, err)
		}
		if want := []string{"fence-as", "wake-stop"}; !slices.Equal(f.order, want) || f.marker() != m {
			t.Fatalf("repeat order %v, marker %+v", f.order, f.marker())
		}
	})
	for _, gen := range []uint64{5, 12, 20} {
		t.Run(fmt.Sprintf("another operation's fence at %d", gen), func(t *testing.T) {
			f := newStopProbeFixture(t)
			f.act.foreignFence(t, host, gen)
			if _, err := f.stop(); !errors.Is(err, activator.ErrFenceHeld) {
				t.Fatalf("got %v, want ErrFenceHeld", err)
			}
			if want := []string{"fence-as"}; !slices.Equal(f.order, want) || f.act.svc.FenceGeneration(host) != gen {
				t.Fatalf("root was asked or the fence changed: %v, fence %d", f.order, f.act.svc.FenceGeneration(host))
			}
		})
	}
	t.Run("no fence installed", func(t *testing.T) {
		f := newStopProbeFixture(t)
		f.act.failNext = activator.ErrFenceNotInstalled
		if _, err := f.stop(); !errors.Is(err, activator.ErrFenceNotInstalled) {
			t.Fatalf("got %v", err)
		}
		if want := []string{"fence-as"}; !slices.Equal(f.order, want) {
			t.Fatalf("root was asked: %v", f.order)
		}
	})
	t.Run("not the probe's session", func(t *testing.T) {
		f := newStopProbeFixture(t)
		f.obs.Claim.Holder.Session = 13
		if _, err := f.stop(); !errors.Is(err, hostbox.ErrChanged) || len(f.order) != 0 {
			t.Fatalf("%v %v", err, f.order)
		}
	})
}

// Astra round 6, finding 1: the agent restarts after the probe stop
// installed its fence and persisted its owner. The restart empties the
// activator's fences; the marker survives. Another operation then fences
// the host at a lower or equal generation. The surviving marker must not
// let the probe stop take that fence over: ErrFenceHeld, the other fence
// exactly as it was, root not asked. Once the other operation lifts its
// fence, the next pass installs this probe's own fence and completes.
func TestRelocationStopProbeAfterARestartNeverTakesAForeignFence(t *testing.T) {
	const host = "shop.example"
	for _, gen := range []uint64{5, 12} {
		t.Run(fmt.Sprint(gen), func(t *testing.T) {
			f := newStopProbeFixture(t)
			first, err := f.stop()
			if err != nil {
				t.Fatal(err)
			}
			before := f.marker()
			f.act.svc = &activator.Service{} // the restart
			f.act.foreignFence(t, host, gen)
			f.order = nil
			if _, err := f.stop(); !errors.Is(err, activator.ErrFenceHeld) {
				t.Fatalf("got %v, want ErrFenceHeld", err)
			}
			if want := []string{"fence-as"}; !slices.Equal(f.order, want) || f.act.svc.FenceGeneration(host) != gen || f.marker() != before {
				t.Fatalf("order %v, fence %d, marker %+v", f.order, f.act.svc.FenceGeneration(host), f.marker())
			}
			if f.act.svc.LiftFenceAs(host, gen, before.Owner) {
				t.Fatal("the surviving owner lifted the other operation's fence")
			}
			if !f.act.svc.LiftFence(host, gen) {
				t.Fatal("the other operation's fence was not as it installed it")
			}
			f.order = nil
			again, err := f.stop()
			if err != nil || again != first || f.act.svc.FenceGeneration(host) != 12 {
				t.Fatalf("after the other fence went: %+v %v, fence %d", again, err, f.act.svc.FenceGeneration(host))
			}
		})
	}
}

// Astra round 6, finding 2: the owner is persisted before the activator is
// asked, so a failed write installs nothing and blocks nothing. The
// retry persists it and proceeds, under the owner it persisted.
func TestRelocationStopProbeRetriesAFailedMarkerWrite(t *testing.T) {
	const host = "shop.example"
	f := newStopProbeFixture(t)
	path, err := relocationProbeFencePath(f.cfg.DataDir, "rel-1")
	if err != nil {
		t.Fatal(err)
	}
	// The op's journal directory cannot be made: a file stands in its way.
	if err := os.MkdirAll(filepath.Dir(filepath.Dir(path)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Dir(path), []byte("in the way"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.stop(); err == nil {
		t.Fatal("the probe stop went on without its owner persisted")
	}
	if len(f.order) != 0 || f.act.svc.Fenced(host) {
		t.Fatalf("the activator was asked before the owner was persisted: %v", f.order)
	}
	if err := os.Remove(filepath.Dir(path)); err != nil {
		t.Fatal(err)
	}
	s, err := f.stop()
	if err != nil || s.Session != 12 {
		t.Fatalf("retry: %+v %v", s, err)
	}
	if want := []string{"fence-as", "wake-stop"}; !slices.Equal(f.order, want) {
		t.Fatalf("retry order %v", f.order)
	}
	if m := f.marker(); !f.act.svc.LiftFenceAs(host, 12, m.Owner) {
		t.Fatal("the fence installed is not the persisted owner's")
	}
}
```

`internal/hostbox/reconcile_relocation_target_test.go` (new):

```go
//go:build unix

package hostbox

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostguard"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/park"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// relocationReconcile is the box "box" as a relocation target: the
// production adapter with the real census and park.Local, region HA's
// relocation-aware reconciler (FenceClosed and HoldRow set), and the
// target's row minted held by MintHeld at the install stamp.
type relocationReconcile struct {
	f        admissionFixture
	reg      *registry.Registry
	adapter  ReconcileAdapter
	cfg      provision.ReconcileConfig
	captured hostguard.Captured
	holds    []string
}

func newRelocationReconcile(t *testing.T) *relocationReconcile {
	t.Helper()
	ctx := t.Context()
	f := newAdmissionFixture(t, false)
	r := &relocationReconcile{f: f}
	var err error
	if r.reg, err = registry.Open(filepath.Join(t.TempDir(), "registry.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.reg.Close() })
	inv, err := OpenStopInventoryDB(filepath.Join(t.TempDir(), "inventory.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { inv.Close() })
	launches, err := OpenLaunchJournal(filepath.Join(t.TempDir(), "launches.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { launches.Close() })
	census := &EmptyInstallationCensus{Inventory: inv, Registry: r.reg, Launches: launches, Box: "box", Enrollment: "en", DirectoryRevision: "1",
		Roots: map[string]string{"data": f.data, "opt": t.TempDir(), "units": t.TempDir()}, SharedPaths: map[string][]string{"data": {"hostguard"}}}
	guard := hostguard.Guard{DataDir: f.data, LockDir: t.TempDir(), Claims: hostguard.StoreReader{Store: f.store}}
	source := WorkSource{Guard: guard, Box: "box", Region: "ie", Now: time.Now,
		Policy: func(context.Context, *hostclaim.Claim, Selection, hostwrite.Identity) error { return nil },
		Local:  func(context.Context, *hostclaim.Claim, Selection) error { return nil }}
	r.adapter = ReconcileAdapter{Registry: r.reg, Inventory: inv, Census: census, Box: "box", Enrollment: "en", DirectoryRevision: "1",
		Reconciler: Reconciler{Claims: f.store, Box: "box", Region: "ie", Guard: guard, Writes: hostwrite.Config{Enabled: true, Selector: source},
			Local: park.Local{Guard: guard, Claims: f.store, DataDir: f.data, Box: "box"},
			Now:   func() time.Time { return time.Unix(100, 0) }, CheckRecord: func(context.Context, RecordSelection) error { return nil }, CheckLocal: census.CheckLocal,
			FenceClosed: func(context.Context, hostclaim.Observed) (bool, error) { return false, nil },
			HoldRow: func(_ context.Context, host, op string) error {
				r.holds = append(r.holds, op)
				row, err := r.reg.Get(host)
				if err != nil || row == nil {
					return ErrChanged
				}
				if row.HoldOp == op {
					return nil
				}
				return r.reg.SetHold(host, "relocating", op)
			}}}
	r.cfg = provision.ReconcileConfig{DataDir: f.data, Region: "ie"}
	r.cfg.Layout = func(context.Context, release.Store) (string, error) { return release.LayoutModeNested, nil }
	r.adapter.Configure(&r.cfg)
	// The installing CAS: this box executes rel-1 at the install stamp.
	o, err := hostclaim.Read(ctx, f.store, f.host)
	if err != nil {
		t.Fatal(err)
	}
	if o, err = hostclaim.Update(ctx, f.store, o, func(c *hostclaim.Claim) error {
		c.Holder.Stamp = c.Gen + 1
		c.Op = hostclaim.Op{Kind: hostclaim.KindRelocating, ID: "rel-1", Phase: hostclaim.PhaseInstalling, Exec: "box", Participants: []string{"src", "box"},
			Intent: map[string]string{"region": "ie", "source_box": "src", "target_box": "box"}, Journal: map[string]string{"install_stamp": strconv.FormatUint(c.Holder.Stamp, 10)}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := guard.Activate(ctx, f.host, "box", nil); err != nil {
		t.Fatal(err)
	}
	r.captured = hostguard.Captured{Incarnation: o.Claim.Holder.Incarnation, Stamp: o.Claim.Holder.Stamp}
	record := provision.Record{Schema: 1, Host: f.host, Slug: "shop", App: "app", Account: f.account, Region: "ie", Channel: "stable", CreatedAt: time.Date(2026, 10, 7, 0, 0, 0, 0, time.UTC)}
	rec := provision.ClaimRecord{Host: f.host, Key: f.key, Family: "instance", Account: f.account, App: "app", CreatedAt: record.CreatedAt, Value: record, Route: provision.RouteFor(record, f.data, "", true)}
	if err := r.adapter.MintHeld(ctx, rec, r.captured, "relocating", "rel-1"); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *relocationReconcile) phase(t *testing.T, tr func(*hostclaim.Claim)) hostclaim.Observed {
	t.Helper()
	o, err := hostclaim.Read(t.Context(), r.f.store, r.f.host)
	if err != nil {
		t.Fatal(err)
	}
	if o, err = hostclaim.Update(t.Context(), r.f.store, o, func(c *hostclaim.Claim) error { tr(c); return nil }); err != nil {
		t.Fatal(err)
	}
	return o
}

func targetGuardFiles(t *testing.T, data string) map[string]string {
	t.Helper()
	out := map[string]string{}
	entries, err := os.ReadDir(filepath.Join(data, "hostguard"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join(data, "hostguard", e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out[e.Name()] = string(raw)
	}
	return out
}

// Ruling 31: under a relocating claim reconcile never activates the
// target. The target's held row (minted by its install) is left to the
// install at installing, installed and probing: stage A's check refuses
// the executor's reconcile before any write (claim Plan 11 admits no
// reconcile action under relocating), so the row, the guard record and
// the claim are unchanged and no hold is written.
func TestReconcileLeavesARelocatingTargetsRowToItsInstall(t *testing.T) {
	ctx := t.Context()
	r := newRelocationReconcile(t)
	before, err := r.reg.Get(r.f.host)
	if err != nil || before == nil {
		t.Fatal(err)
	}
	for _, phase := range []string{hostclaim.PhaseInstalling, hostclaim.PhaseInstalled, hostclaim.PhaseRelocatingProbing} {
		o := r.phase(t, func(c *hostclaim.Claim) { c.Op.Phase = phase })
		guard := targetGuardFiles(t, r.f.data)
		r.holds = nil
		if err := r.f.pass(ctx, r.f.store, r.reg, r.cfg); err != nil {
			t.Fatalf("%s: %v", phase, err)
		}
		row, err := r.reg.Get(r.f.host)
		if err != nil || row == nil || *row != *before {
			t.Fatalf("%s: the row changed: %+v %v", phase, row, err)
		}
		if len(r.holds) != 0 {
			t.Fatalf("%s: a hold was written: %v", phase, r.holds)
		}
		if got := targetGuardFiles(t, r.f.data); len(got) != len(guard) || got[r.f.host+".json"] != guard[r.f.host+".json"] {
			t.Fatalf("%s: the guard record changed", phase)
		}
		after, err := hostclaim.Read(ctx, r.f.store, r.f.host)
		if err != nil || after.ETag != o.ETag {
			t.Fatalf("%s: the claim was written: %v", phase, err)
		}
	}
}

// Rev 1 finding 5: after completion the target serves at the install
// stamp; relocationReleaseHold releases the row's hold (registry
// ReleaseHold, under the op); reconcile's real adapter then finds the
// installation's inventory coherent and keeps the row, ready and owned by
// the same installation.
func TestReconcileAdapterClearsTheHoldAfterCompletion(t *testing.T) {
	ctx := t.Context()
	r := newRelocationReconcile(t)
	minted, err := r.reg.Get(r.f.host)
	if err != nil || minted == nil {
		t.Fatal(err)
	}
	r.phase(t, func(c *hostclaim.Claim) {
		c.Op = hostclaim.Op{Kind: hostclaim.KindServing, Exec: "box", Participants: []string{"box"}}
		c.Holder.WriterBox = "box"
	})
	if changed, err := r.reg.ReleaseHold(r.f.host, "rel-1"); err != nil || !changed {
		t.Fatalf("release hold: %v %v", changed, err)
	}
	if err := r.f.pass(ctx, r.f.store, r.reg, r.cfg); err != nil {
		t.Fatalf("the serving reconcile: %v", err)
	}
	row, err := r.reg.Get(r.f.host)
	if err != nil || row == nil || row.Status == "relocating" || row.HoldOp != "" || row.ClaimOwnership != minted.ClaimOwnership || !provision.NestedPaths(r.f.data, *row) {
		t.Fatalf("after completion: %+v %v (minted %+v)", row, err, minted.ClaimOwnership)
	}
	if len(r.holds) != 0 {
		t.Fatalf("a serving claim took the hold-only path: %v", r.holds)
	}
}
```

`internal/host/plan11_fix1_relocation_test.go`:

```diff
--- a/internal/host/plan11_fix1_relocation_test.go
+++ b/internal/host/plan11_fix1_relocation_test.go
@@ -26,7 +26,7 @@ func TestPlan11Fix1RelocationAdmissionHooks(t *testing.T) {
 				calls = append(calls, "relocation-after")
 				return nil
 			}}
-			wireClaimAdmission(w, "target", local, claimCrossBoxHandover{}, &reloc)
+			wireClaimAdmission(w, "target", local, claimCrossBoxHandover{}, &reloc, nil)
 			o := plan11Relocating("probing")
 			o.Claim.Op.Exec = "target"
 			o.Claim.Holder.WriterBox = writer
@@ -117,7 +117,7 @@ func TestPlan11Fix1RelocationComposedAdmission(t *testing.T) {
 	wireClaimAdmission(c.wake, "box-1", func(context.Context, hostclaim.Observed, hostclaim.Observed) error {
 		t.Fatal("remote predecessor reached local handover")
 		return nil
-	}, claimCrossBoxHandover{}, &owners)
+	}, claimCrossBoxHandover{}, &owners, nil)
 	prior := f.read()
 	if err := c.wake.stopPredecessor(t.Context(), prior); !errors.Is(err, refusal) {
 		t.Fatalf("release refusal lost: %v", err)
```

`internal/host/plan9_production_test.go`:

```diff
--- a/internal/host/plan9_production_test.go
+++ b/internal/host/plan9_production_test.go
@@ -121,7 +121,7 @@ func TestPlan9ParticipationCleanupDoesNotWaitForItsOpeningSlot(t *testing.T) {
 	p := &productionClaimLocal{assembly: &controller.assembly, slots: map[string]*claimParticipation{recoveryHost: pending}}
 	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
 	defer cancel()
-	if err := p.cleanup(ctx, o); err != nil {
+	if err := p.cleanup(ctx, o, execlease.Binding{}); err != nil {
 		t.Fatal(err)
 	}
 	select {
@@ -169,7 +169,7 @@ func TestPlan9ParticipationCleanupSurvivesRosterWithdrawal(t *testing.T) {
 	controller.assembly.Identity = hostbox.IdentityProvider{}
 	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
 	defer cancel()
-	if err := p.cleanup(ctx, o); err != nil {
+	if err := p.cleanup(ctx, o, execlease.Binding{}); err != nil {
 		t.Fatalf("withdrawal prevented cleanup: %v", err)
 	}
 	if len(f.receipts()) != 1 {
```

- [ ] **Step 2: Run them to see them fail**

Run:

```bash
nice -n 19 go test ./internal/host/ -count=1 -run '^(TestRelocationStopProbe|TestRelocationReleaseHold|TestRelocationSuccessor|TestRelocationCompletionDischarges|TestRelocationRestart|TestRelocationCompletedHandover)'
```

Expected: FAIL to compile: `undefined: relocationCompletedHandover`.

- [ ] **Step 3: C10: the completed relocation's discharge (activation gate)**

`internal/host/claimparticipation_completed.go` (new):

```go
package host

import (
	"context"

	"github.com/carlosframework/platform/internal/hostclaim"
	execlease "github.com/carlosframework/platform/internal/hostexec"
)

// completedRelocationDischarge is claim ask C10's CC9 discharge, rev 2 of
// its text (region HA rulings 56 and 66; Astra round 3 findings 2 and 3).
// It is keyed by the persisted participation binding (the slot's, or after
// a restart the .hostexec record's), never by a captured observation:
// when the claim now serves on the binding's box, its holder is still the
// stopped probe session the serving op records as completed for exactly
// the binding's op and incarnation, and root's completed writer-session
// receipt for it is in this box's guard journal and verifies, the session
// is stopped with root's evidence and the participation is discharged.
// Nothing is stopped again. It runs first in every cleanup path, the
// slot's close and clearUntracked alike. done false with no error falls
// through to main's cleanup unchanged. Any error, a failed claim read
// included, is (true, err), and the caller also stops on any error: the
// cleanup fails, nothing is stopped, and the next pass retries (rev 4.2).
// Region HA never releases the row's hold or the activator fence before
// this has succeeded (ruling 66), so no serving admission can move the
// holder off the probe session first.
func (a ClaimAssembly) completedRelocationDischarge(ctx context.Context, binding execlease.Binding) (done bool, err error) {
	if binding.Host == "" || binding.Op == "" || binding.Box == "" {
		return false, nil
	}
	now, err := hostclaim.Read(ctx, a.Claims, binding.Host)
	if err != nil {
		// Rev 4.2 (Astra round 4): a failed read never falls through to
		// ordinary cleanup, whose serving-shaped stop would replace the
		// completed probe's active fence (BeginFence) and make the first
		// serving wake's handover refuse for good. The cleanup fails and
		// is retried on the next pass, with nothing stopped.
		return true, err
	}
	if now.Absent || now.Claim == nil || now.Claim.Holder == nil {
		return false, nil
	}
	h := relocationCompletedHandover{Guard: a.Guard, Box: binding.Box}
	record, ok := h.completedPrior(now)
	if !ok || record.Op != binding.Op || now.Claim.Holder.Incarnation != binding.Incarnation {
		return false, nil
	}
	r, err := h.receipt(ctx, now)
	if err != nil {
		return true, err
	}
	return true, verifyRetirementReceipt(ctx, r)
}
```

`internal/host/claimparticipation.go`:

```diff
--- a/internal/host/claimparticipation.go
+++ b/internal/host/claimparticipation.go
@@ -148,7 +148,7 @@ func (p *productionClaimLocal) prepareWith(ctx context.Context, actor hostbox.Ac
 		// A previous failed cleanup remains denial until this fresh positive
 		// proof succeeds. Its historical error must not veto CC9 forever.
 		if !old.CleanupSucceeded {
-			if err = p.cleanup(ctx, old.Captured); err != nil {
+			if err = p.cleanup(ctx, old.Captured, old.Config.Binding); err != nil {
 				return err
 			}
 		}
@@ -206,7 +206,7 @@ func (p *productionClaimLocal) prepareWith(ctx context.Context, actor hostbox.Ac
 	floor, journal := p.updateFloor()
 	slot.Config = execlease.Config{Binding: binding, Store: p.Store, Guard: hostguard.Guard{DataDir: p.Resources.DataDir, LockDir: p.lockDir("hostguard"), Claims: hostguard.StoreReader{Store: p.Store}}, Directory: p.Directory, Clock: execlease.SystemClock{}, UpdateGuardDir: floor, UpdateJournal: journal, LockDir: p.lockDir("hostexec"),
 		CloseAdmission: func() { p.cancelWork(o.Host) }, CancelWork: func() { p.cancelWork(o.Host) }, Cleanup: func(ctx context.Context) error {
-			err := p.cleanup(ctx, o)
+			err := p.cleanup(ctx, o, binding)
 			slot.CleanupSucceeded = err == nil
 			return err
 		}}
@@ -229,7 +229,7 @@ func (p *productionClaimLocal) cancelWork(host string) {
 		}
 	}
 }
-func (p *productionClaimLocal) cleanup(ctx context.Context, o hostclaim.Observed) error {
+func (p *productionClaimLocal) cleanup(ctx context.Context, o hostclaim.Observed, binding execlease.Binding) error {
 	p.mu.Lock()
 	a := p.assembly
 	local := p.stopIdentity
@@ -244,6 +244,14 @@ func (p *productionClaimLocal) cleanup(ctx context.Context, o hostclaim.Observed
 		return hostwrite.ErrUnavailable
 	}
 	p.cancelWork(o.Host)
+	// Claim ask C10 (region HA rulings 56, 66): a relocation that completed
+	// on this box is discharged by the persisted participation binding and
+	// its exact completed probe evidence, before any ordinary cleanup, so
+	// no serving-shaped stop ever replaces the probe's fence. The captured
+	// observation is not consulted: after a restart it is the current one.
+	if done, err := a.completedRelocationDischarge(ctx, binding); done || err != nil {
+		return err
+	}
 	// Cleanup uses the journal and producer set directly. It must never call
 	// WorkSource.Select: Open is still waiting for this cleanup to finish.
 	has, err := a.Launches.HasHost(ctx, o.Host)
```

`internal/host/claimparticipation_stale.go`:

```diff
--- a/internal/host/claimparticipation_stale.go
+++ b/internal/host/claimparticipation_stale.go
@@ -29,7 +29,7 @@ func (p *productionClaimLocal) clearUntracked(ctx context.Context, actor hostbox
 		return execlease.ErrState
 	}
 	if o.Claim != nil && o.Claim.Holder != nil && state.Incarnation == o.Claim.Holder.Incarnation {
-		if err := p.cleanup(ctx, o); err != nil {
+		if err := p.cleanup(ctx, o, state.Binding); err != nil {
 			return err
 		}
 		return execlease.ClearStale(ctx, cfg)
```

- [ ] **Step 4: N6: the serving handover from the probe's receipt**

`internal/host/relocationhandover.go` (new):

```go
package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostguard"
)

// relocationCompletedHandover is the first serving cold wake after a
// relocation completed on this box (rulings 49 and 56; Astra round 2
// finding 6). The predecessor is the probe session S that the target
// stopped at relocating/probing with root's writer-session receipt, and
// the serving op journals that stop (CompletedRelocation). Nothing is
// stopped again and nothing is relabelled: before admission the receipt
// is found and verified in this box's guard journal (in place of main's
// Wake.Stop, which would ask a serving-shaped re-stop of S); after
// admission it is handed to root's ColdHandover.Run as the exact prior,
// which Run accepts beside the separately validated successor without
// matching their operation ids.
type relocationCompletedHandover struct {
	Guard    hostguard.Guard
	Identity hostbox.IdentityProvider
	Socket   string
	Box      string
}

// completedPrior reports whether prior is a serving claim whose writer is
// the stopped probe session this box completed a relocation with.
func (h relocationCompletedHandover) completedPrior(prior hostclaim.Observed) (hostclaim.CompletedRelocation, bool) {
	c := prior.Claim
	if c == nil || c.Holder == nil || c.Op.Kind != hostclaim.KindServing || c.Op.Exec != h.Box || c.Holder.WriterBox != h.Box {
		return hostclaim.CompletedRelocation{}, false
	}
	done, ok := hostclaim.ReadCompletedRelocation(c)
	if !ok || done.Stop.Box != h.Box || done.Stop.Session != c.Holder.Session || done.Stamp != c.Holder.Stamp || done.Generation != c.Holder.Generation {
		return hostclaim.CompletedRelocation{}, false
	}
	return done, true
}

// receipt is root's completed writer-session stop of S, exactly the one
// the serving op journals: fence id, phase and the receipt bytes' digest.
func (h relocationCompletedHandover) receipt(ctx context.Context, prior hostclaim.Observed) (hostguard.FenceReceipt, error) {
	done, ok := h.completedPrior(prior)
	if !ok {
		return hostguard.FenceReceipt{}, hostbox.ErrChanged
	}
	r, err := writerSessionReceipt(ctx, h.Guard, prior.Host, hostguard.Captured{Incarnation: prior.Claim.Holder.Incarnation, Stamp: done.Stamp}, done.Op, h.Box, done.Stop.Session)
	if err != nil {
		return hostguard.FenceReceipt{}, err
	}
	sum := sha256.Sum256(r.Bytes)
	if r.Target.FenceID != done.Stop.Receipt || r.Target.Phase != done.Phase || hex.EncodeToString(sum[:]) != done.Stop.ReceiptSHA256 {
		return hostguard.FenceReceipt{}, fmt.Errorf("%w: session %d's stop under %s is not the one the serving op records", ErrClaimStopReceipt, done.Stop.Session, done.Op)
	}
	return r, nil
}

// writerSessionReceipt is root's completed writer-session stop of session
// (hostguard.WriterStopObligation) for op on box, from this box's guard
// journal: the one reader of a probe's stop, for the probe stop and for
// the serving handover after it.
func writerSessionReceipt(ctx context.Context, guard hostguard.Guard, host string, captured hostguard.Captured, op, box string, session uint64) (hostguard.FenceReceipt, error) {
	receipts, err := guard.CompletedWriterStops(ctx, host, captured, op, box)
	if err != nil {
		return hostguard.FenceReceipt{}, err
	}
	want := hostguard.WriterStopObligation(session)
	for _, r := range receipts {
		if r.Target.Session == session && r.Target.ObligationID == want {
			return r, nil
		}
	}
	return hostguard.FenceReceipt{}, fmt.Errorf("%w: root has no completed stop of session %d under %s", ErrClaimStopReceipt, session, op)
}

// Before replaces the predecessor stop for exactly this prior: the stop
// already happened, so its receipt is found and verified, nothing more.
func (h relocationCompletedHandover) Before(ctx context.Context, prior hostclaim.Observed) error {
	r, err := h.receipt(ctx, prior)
	if err != nil {
		return err
	}
	return verifyRetirementReceipt(ctx, r)
}

// After is main's cold handover with that receipt as the prior.
func (h relocationCompletedHandover) After() func(context.Context, hostclaim.Observed, hostclaim.Observed) error {
	return coldHandoverWith(h.Identity, h.Socket, h.receipt)
}
```

`internal/host/claimhandover_transport.go`:

```diff
--- a/internal/host/claimhandover_transport.go
+++ b/internal/host/claimhandover_transport.go
@@ -51,12 +51,22 @@ func (h ClaimRootHTTP) serveColdHandover(w http.ResponseWriter, r *http.Request,
 	w.WriteHeader(http.StatusNoContent)
 }
 func coldAdmissionHook(guard hostguard.Guard, identity hostbox.IdentityProvider, socket string) func(context.Context, hostclaim.Observed, hostclaim.Observed) error {
+	return coldHandoverWith(identity, socket, func(ctx context.Context, prior hostclaim.Observed) (hostguard.FenceReceipt, error) {
+		old := prior.Claim.Holder
+		return guard.CompletedColdPredecessor(ctx, prior.Host, hostguard.Captured{Incarnation: old.Incarnation, Stamp: old.Stamp}, old.Session, prior.Claim.Op.ID, prior.Claim.Op.Phase)
+	})
+}
+
+// coldHandoverWith is coldAdmissionHook with the predecessor's completed
+// receipt found by find (extracted unchanged; region HA N6): root's
+// ColdHandover.Run validates the exact prior receipt and the successor.
+func coldHandoverWith(identity hostbox.IdentityProvider, socket string, find func(context.Context, hostclaim.Observed) (hostguard.FenceReceipt, error)) func(context.Context, hostclaim.Observed, hostclaim.Observed) error {
 	return func(ctx context.Context, prior, admitted hostclaim.Observed) error {
 		if prior.Claim == nil || prior.Claim.Holder == nil || admitted.Claim == nil || admitted.Claim.Holder == nil || prior.Host != admitted.Host {
 			return hostbox.ErrChanged
 		}
-		old, next := prior.Claim.Holder, admitted.Claim.Holder
-		receipt, err := guard.CompletedColdPredecessor(ctx, prior.Host, hostguard.Captured{Incarnation: old.Incarnation, Stamp: old.Stamp}, old.Session, prior.Claim.Op.ID, prior.Claim.Op.Phase)
+		next := admitted.Claim.Holder
+		receipt, err := find(ctx, prior)
 		if err != nil {
 			return err
 		}
```

`internal/host/claimhandover_crossbox.go`:

```diff
--- a/internal/host/claimhandover_crossbox.go
+++ b/internal/host/claimhandover_crossbox.go
@@ -140,28 +140,30 @@ func claimPredecessorStop(w *ClaimWakeAssembly, box string, crossBox func(contex
 
 // wireClaimAdmission routes the source proof to its operation owner before
 // lease acquisition and checks the target installation after admission.
-func wireClaimAdmission(w *ClaimWakeAssembly, box string, local func(context.Context, hostclaim.Observed, hostclaim.Observed) error, landing claimCrossBoxHandover, relocation *ClaimRelocationOwners) {
+func wireClaimAdmission(w *ClaimWakeAssembly, box string, local func(context.Context, hostclaim.Observed, hostclaim.Observed) error, landing claimCrossBoxHandover, relocation *ClaimRelocationOwners, completed *relocationCompletedHandover) {
 	before := landing.Before
 	after := landing.After
-	if relocation != nil {
-		before = func(ctx context.Context, prior hostclaim.Observed) error {
-			if prior.Claim.Op.Kind != hostclaim.KindRelocating {
-				return landing.Before(ctx, prior)
-			}
-			if relocation.BeforeAdmission == nil || prior.Claim.Op.Exec != box || prior.Claim.Op.Phase != "probing" {
-				return hostbox.ErrChanged
+	if relocation != nil && completed != nil {
+		// Region HA N6: the first serving wake after a relocation completed
+		// on this box hands over from the probe's existing receipt; every
+		// other serving prior keeps main's stop and local handover.
+		completedAfter := completed.After()
+		w.BeforeAdmission = func(ctx context.Context, prior hostclaim.Observed) error {
+			if _, ok := completed.completedPrior(prior); ok {
+				return completed.Before(ctx, prior)
 			}
-			return relocation.BeforeAdmission(ctx, prior)
+			return claimPredecessorStop(w, box, relocationBefore(landing, relocation, box))(ctx, prior)
 		}
-		after = func(ctx context.Context, prior, admitted hostclaim.Observed) error {
-			if prior.Claim.Op.Kind != hostclaim.KindRelocating {
-				return landing.After(ctx, prior, admitted)
-			}
-			if relocation.AfterAdmission == nil || prior.Claim.Op.Exec != box || prior.Claim.Op.Phase != "probing" {
-				return hostbox.ErrChanged
+		w.AfterAdmission = func(ctx context.Context, prior, admitted hostclaim.Observed) error {
+			if _, ok := completed.completedPrior(prior); ok {
+				return completedAfter(ctx, prior, admitted)
 			}
-			return relocation.AfterAdmission(ctx, prior, admitted)
+			return claimAdmissionHandover(box, local, relocationAfter(landing, relocation, box))(ctx, prior, admitted)
 		}
+		return
+	}
+	if relocation != nil {
+		before, after = relocationBefore(landing, relocation, box), relocationAfter(landing, relocation, box)
 	}
 	w.BeforeAdmission = claimPredecessorStop(w, box, before)
 	w.AfterAdmission = claimAdmissionHandover(box, local, after)
@@ -173,3 +175,30 @@ func claimRemotePredecessor(prior hostclaim.Observed, box string) bool {
 	}
 	return prior.Claim.Op.Kind == hostclaim.KindRelocating || (prior.Claim.Op.Kind == hostclaim.KindLanding && prior.Claim.Holder.WriterBox != "")
 }
+
+// relocationBefore and relocationAfter are wireClaimAdmission's relocating
+// routing (Plan 11), unchanged, named so the completed-relocation branch
+// (N6) can fall through to them.
+func relocationBefore(landing claimCrossBoxHandover, relocation *ClaimRelocationOwners, box string) func(context.Context, hostclaim.Observed) error {
+	return func(ctx context.Context, prior hostclaim.Observed) error {
+		if prior.Claim.Op.Kind != hostclaim.KindRelocating {
+			return landing.Before(ctx, prior)
+		}
+		if relocation.BeforeAdmission == nil || prior.Claim.Op.Exec != box || prior.Claim.Op.Phase != "probing" {
+			return hostbox.ErrChanged
+		}
+		return relocation.BeforeAdmission(ctx, prior)
+	}
+}
+
+func relocationAfter(landing claimCrossBoxHandover, relocation *ClaimRelocationOwners, box string) func(context.Context, hostclaim.Observed, hostclaim.Observed) error {
+	return func(ctx context.Context, prior, admitted hostclaim.Observed) error {
+		if prior.Claim.Op.Kind != hostclaim.KindRelocating {
+			return landing.After(ctx, prior, admitted)
+		}
+		if relocation.AfterAdmission == nil || prior.Claim.Op.Exec != box || prior.Claim.Op.Phase != "probing" {
+			return hostbox.ErrChanged
+		}
+		return relocation.AfterAdmission(ctx, prior, admitted)
+	}
+}
```

`internal/host/claimconstruction.go`:

```diff
--- a/internal/host/claimconstruction.go
+++ b/internal/host/claimconstruction.go
@@ -284,7 +284,11 @@ func OpenProductionClaimAssembly(ctx context.Context, store release.Store, r Cla
 		if groupD.Dispatch.Relocation != nil {
 			relocation = &owners.Relocation
 		}
-		wireClaimAdmission(wake, actor.Box, wake.AfterAdmission, handover, relocation)
+		var completed *relocationCompletedHandover
+		if relocation != nil {
+			completed = &relocationCompletedHandover{Guard: guard, Identity: owners.Identity, Socket: controlsock.Path, Box: actor.Box}
+		}
+		wireClaimAdmission(wake, actor.Box, wake.AfterAdmission, handover, relocation, completed)
 		retirement := park.Local{Authorize: func(ctx context.Context, c *hostclaim.Claim, o hostclaim.Obligation) error {
 			return owners.Authorize(ctx, hostclaim.Observed{Host: c.Host, Claim: c}, o)
 		}, Guard: guard, Claims: store, DataDir: r.DataDir, Box: actor.Box}
```

- [ ] **Step 5: The probe stop and the hold release (rulings 49, 66, 75, 76)**

`internal/host/relocationowners.go`:

```diff
--- a/internal/host/relocationowners.go
+++ b/internal/host/relocationowners.go
@@ -10,6 +10,7 @@ import (
 	"fmt"
 	"log"
 	"os"
+	"path/filepath"
 	"slices"
 	"sync"
 	"time"
@@ -18,6 +19,7 @@ import (
 	"github.com/carlosframework/platform/internal/hostactors"
 	"github.com/carlosframework/platform/internal/hostbox"
 	"github.com/carlosframework/platform/internal/hostclaim"
+	"github.com/carlosframework/platform/internal/hostguard"
 	"github.com/carlosframework/platform/internal/hostrelocate"
 	"github.com/carlosframework/platform/internal/hostwrite"
 	"github.com/carlosframework/platform/internal/lease"
@@ -211,3 +213,203 @@ func (a ClaimAssembly) relocationAdmit(cfg RelocationAssemblyConfig) func(contex
 		}
 	}
 }
+
+// relocationStopProbe is ruling 49 steps 1 to 3, while the op is still
+// relocating/probing so the captured session still matches: the
+// activator's local fence at the session and its stop of the probe entry;
+// main's writer-session stop through root (deterministic, so a repeat
+// meets the same fence and receipt), which also releases the attempt's
+// lease; then root's receipt for exactly that session.
+//
+// The fence is an owned one (ruling 75, Astra round 6 findings 1 and 2).
+// Before anything is asked of the activator, the owner this probe stop
+// will install under is persisted with the session in the op's journal
+// directory (probe-fence.json); a failed write installs nothing, and the
+// next pass writes it again. FenceAndStopAs then installs only on an
+// unfenced host, or meets again exactly the fence it installed under
+// that owner at that session, deciding under the activator's own lock.
+// Any other fence (another operation's, of any generation, including one
+// installed after an agent restart emptied the activator's fences while
+// the marker survived) is ErrFenceHeld, with nothing stopped and nothing
+// asked of root, and is never replaced, so ReleaseHold's lift can never
+// reopen admission another operation closed.
+func (a ClaimAssembly) relocationStopProbe(cfg RelocationAssemblyConfig) func(context.Context, hostclaim.Observed) (hostclaim.ProbeStop, error) {
+	return func(ctx context.Context, o hostclaim.Observed) (hostclaim.ProbeStop, error) {
+		if cfg.Activator == nil || a.Wake == nil || a.Wake.Stop == nil || o.Claim == nil || o.Claim.Holder == nil {
+			return hostclaim.ProbeStop{}, ErrClaimStopUnavailable
+		}
+		local, err := a.localStopIdentity(ctx)
+		if err != nil {
+			return hostclaim.ProbeStop{}, err
+		}
+		c, h, box := o.Claim, o.Claim.Holder, local.Actor.Box
+		var p hostclaim.Probe
+		if json.Unmarshal([]byte(c.Op.Journal["probe"]), &p) != nil || p.Box != box || p.Session != h.Session || c.Op.Exec != box || c.Op.Phase != hostclaim.PhaseRelocatingProbing || h.WriterBox != box {
+			return hostclaim.ProbeStop{}, hostbox.ErrChanged
+		}
+		marker, err := relocationProbeFencePath(cfg.DataDir, c.Op.ID)
+		if err != nil {
+			return hostclaim.ProbeStop{}, err
+		}
+		owner, err := relocationProbeFenceOwner(marker, o.Host, h.Session)
+		if err != nil {
+			return hostclaim.ProbeStop{}, err // nothing installed: the next pass persists it again
+		}
+		fenced, cancel := context.WithTimeout(ctx, hostbox.RequestLimit)
+		_, err = cfg.Activator.FenceAndStopAs(fenced, o.Host, h.Session, owner)
+		cancel()
+		if err != nil && !errors.Is(err, activator.ErrStopUnproven) {
+			return hostclaim.ProbeStop{}, err // not this probe's fence: nothing stopped, nothing asked
+		}
+		if err := a.Wake.Stop(ctx, o); err != nil {
+			return hostclaim.ProbeStop{}, err
+		}
+		r, err := writerSessionReceipt(ctx, a.Guard, o.Host, hostguard.Captured{Incarnation: h.Incarnation, Stamp: h.Stamp}, c.Op.ID, box, h.Session)
+		if err != nil {
+			return hostclaim.ProbeStop{}, err
+		}
+		sum := sha256.Sum256(r.Bytes)
+		return hostclaim.ProbeStop{Box: box, Session: h.Session, Receipt: r.Target.FenceID, ReceiptSHA256: hex.EncodeToString(sum[:])}, nil
+	}
+}
+
+// relocationProbeFencePath is where this box's probe stop persists the
+// owner of the activator fence it installs, with the session and host:
+// <DataDir>/relocate/ops/<op>/probe-fence.json. The journal sweep keeps
+// the op's directory until the completed relocation is marked discharged
+// (ruling 76), so the lift always finds it.
+func relocationProbeFencePath(dataDir, op string) (string, error) {
+	dir, err := relocationOpDir(dataDir, op)
+	if err != nil {
+		return "", err
+	}
+	return filepath.Join(dir, "probe-fence.json"), nil
+}
+
+// relocationProbeFence is the persisted owner of one probe stop's fence.
+type relocationProbeFence struct {
+	Host    string `json:"host"`
+	Session uint64 `json:"session"`
+	Owner   string `json:"owner"`
+}
+
+// relocationProbeFenceOwner returns the owner persisted for host's probe
+// session, or persists a new, random one first. A marker for another
+// session, or one that does not read, is replaced: a fresh owner can only
+// ever match a fence installed under it, so replacing one takes nothing
+// over.
+func relocationProbeFenceOwner(path, host string, session uint64) (string, error) {
+	if rec, ok, err := readRelocationProbeFence(path); err == nil && ok && rec.Host == host && rec.Session == session && rec.Owner != "" {
+		return rec.Owner, nil
+	}
+	var b [16]byte
+	if _, err := rand.Read(b[:]); err != nil {
+		return "", err
+	}
+	rec := relocationProbeFence{Host: host, Session: session, Owner: hex.EncodeToString(b[:])}
+	raw, err := json.Marshal(rec)
+	if err != nil {
+		return "", err
+	}
+	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
+		return "", err
+	}
+	if err := writeFileSynced(path, raw, 0o600); err != nil {
+		return "", err
+	}
+	return rec.Owner, nil
+}
+
+// readRelocationProbeFence reads the persisted owner; false when there is
+// none.
+func readRelocationProbeFence(path string) (relocationProbeFence, bool, error) {
+	raw, err := os.ReadFile(path)
+	if errors.Is(err, os.ErrNotExist) {
+		return relocationProbeFence{}, false, nil
+	}
+	if err != nil {
+		return relocationProbeFence{}, false, err
+	}
+	var rec relocationProbeFence
+	if err := json.Unmarshal(raw, &rec); err != nil {
+		return relocationProbeFence{}, false, err
+	}
+	return rec, true, nil
+}
+
+// relocationReleaseHold finishes a completed relocation on the box it
+// completed on (ruling 49 step 5, rulings 76 and 80), in this order: while
+// the row is held for the op, the holder must still be the stopped probe
+// session, main's participation is discharged (C10) and the hold is
+// released (ruling 66: nothing is released before the discharge); then
+// the activator fence the probe stop installed under its persisted owner
+// is lifted; last, the serving op's completed relocation is marked
+// discharged, which is what lets any successor start (the completion
+// barrier, ruling 77). The pass calls it for every serving claim whose
+// completion record names this box and is not yet marked, never from the
+// row (ruling 80), and every step is idempotent, so a failure or a crash
+// at any point leaves the record unmarked and the next pass resumes where
+// it stopped. Once the row is no longer held for the op, the discharge has
+// happened (nothing else releases a relocating hold for a completed op),
+// and a replay only lifts and marks. A missing row is refused: absence is
+// never evidence of the discharge. Anything else leaves everything: an
+// excluded box's row is its park-local's.
+func (a ClaimAssembly) relocationReleaseHold(cfg RelocationAssemblyConfig) func(context.Context, string, string) error {
+	return func(ctx context.Context, host, op string) error {
+		if cfg.Registry == nil || cfg.Activator == nil || cfg.Discharge == nil {
+			return ErrClaimStopUnavailable
+		}
+		local, err := a.localStopIdentity(ctx)
+		if err != nil {
+			return err
+		}
+		obs, err := hostclaim.Read(ctx, a.Claims, host)
+		if err != nil {
+			return err
+		}
+		if obs.Absent || obs.Claim.Holder == nil || obs.Claim.Op.Kind != hostclaim.KindServing || obs.Claim.Op.Exec != local.Actor.Box || obs.Claim.Holder.WriterBox != local.Actor.Box {
+			return nil
+		}
+		done, ok := hostclaim.ReadCompletedRelocation(obs.Claim)
+		if !ok || done.Op != op || done.Stop.Box != local.Actor.Box {
+			return fmt.Errorf("%w: %s's serving op does not record %s as completed on this box", hostrelocate.ErrRefused, host, op)
+		}
+		if done.Discharged {
+			return nil
+		}
+		row, err := cfg.Registry.Get(host)
+		if err != nil {
+			return err
+		}
+		if row == nil {
+			return fmt.Errorf("%w: %s has no row on this box", hostrelocate.ErrRefused, host)
+		}
+		if row.HoldOp == op {
+			if done.Stop.Session != obs.Claim.Holder.Session {
+				return fmt.Errorf("%w: %s's serving holder is not %s's stopped probe session", hostrelocate.ErrRefused, host, op)
+			}
+			if err := cfg.Discharge(ctx, obs); err != nil {
+				return err
+			}
+			if _, err := cfg.Registry.ReleaseHold(host, op); err != nil {
+				return err
+			}
+		}
+		marker, err := relocationProbeFencePath(cfg.DataDir, op)
+		if err != nil {
+			return err
+		}
+		fence, found, err := readRelocationProbeFence(marker)
+		if err != nil {
+			return err // the owner is unreadable: the fence stays, the claim is not marked
+		}
+		if found && fence.Host == host && fence.Session == done.Stop.Session {
+			cfg.Activator.LiftFenceAs(host, fence.Session, fence.Owner)
+		}
+		_, err = hostclaim.Update(ctx, a.Claims, obs, hostclaim.MarkCompletedDischarged(op))
+		if errors.Is(err, hostclaim.ErrAlreadyRecorded) {
+			return nil
+		}
+		return err
+	}
+}
```

`internal/host/claimparticipation_relocation.go`:

```diff
--- a/internal/host/claimparticipation_relocation.go
+++ b/internal/host/claimparticipation_relocation.go
@@ -2,6 +2,8 @@ package host
 
 import (
 	"context"
+	"errors"
+	"os"
 
 	"github.com/carlosframework/platform/internal/hostbox"
 	"github.com/carlosframework/platform/internal/hostclaim"
@@ -41,3 +43,39 @@ func (p *productionClaimLocal) Acknowledged(ctx context.Context, o hostclaim.Obs
 	}
 	return slot.Controller.Ready(ctx)
 }
+
+// DischargeCompleted is ruling 66's gate before a completed relocation's
+// hold is released: main's own Prepare for the serving observation, which
+// closes the participation slot (its cleanup is C10's discharge, first)
+// and clears the .hostexec record, or, after a restart, clears the
+// untracked record through clearUntracked (the same discharge, keyed by
+// the persisted binding). It succeeds only once neither a slot nor a
+// record is left for the host. N1's third accessor; no new authority.
+func (p *productionClaimLocal) DischargeCompleted(ctx context.Context, o hostclaim.Observed) error {
+	if o.Claim == nil || o.Claim.Holder == nil || o.Claim.Op.Kind != hostclaim.KindServing {
+		return hostbox.ErrChanged
+	}
+	actor, err := p.Identity.Verify(ctx)
+	if err != nil {
+		return err
+	}
+	return p.dischargeCompletedAs(ctx, actor, o)
+}
+
+// dischargeCompletedAs is DischargeCompleted for a verified actor: main's
+// prepareWith, then nothing of the participation may be left.
+func (p *productionClaimLocal) dischargeCompletedAs(ctx context.Context, actor hostbox.Actor, o hostclaim.Observed) error {
+	if err := p.prepareWith(ctx, actor, o); err != nil {
+		return err
+	}
+	p.mu.Lock()
+	slot := p.slots[o.Host]
+	p.mu.Unlock()
+	if slot != nil {
+		return execlease.ErrInactive
+	}
+	if _, err := execlease.InspectLocal(p.Resources.DataDir, o.Host); !errors.Is(err, os.ErrNotExist) {
+		return errors.Join(execlease.ErrInactive, err)
+	}
+	return nil
+}
```

`internal/host/relocationassembly.go`:

```diff
--- a/internal/host/relocationassembly.go
+++ b/internal/host/relocationassembly.go
@@ -65,7 +65,11 @@ type RelocationAssemblyConfig struct {
 	// main: root then authorizes a relocating launch at the admitted
 	// writer's stamp, not only at install_stamp (ruling 58).
 	LaterProbeAttempts bool
-	Now                func() time.Time
+	// Discharge is main's participation discharge for a completed
+	// relocation (productionClaimLocal.DischargeCompleted, N1). The hold
+	// and the activator fence are released only after it (ruling 66).
+	Discharge func(context.Context, hostclaim.Observed) error
+	Now       func() time.Time
 
 	// render and materialize are appconfig.RenderHeldUnder and
 	// release.MaterializeHeldUnder; nil is those. Tests replace them.
@@ -117,6 +121,8 @@ func (a ClaimAssembly) RelocationEffects(cfg RelocationAssemblyConfig, ack func(
 		VerifyLocal:   a.relocationVerifyLocal(cfg),
 		Receipt:       a.relocationReceipt(cfg),
 		Admit:         a.relocationAdmit(cfg),
+		StopProbe:     a.relocationStopProbe(cfg),
+		ReleaseHold:   a.relocationReleaseHold(cfg),
 	}
 }
 
```

- [ ] **Step 6: Run the tests**

Run:

```bash
nice -n 19 go test ./internal/hostbox/ -run TestReconcile -count=1
TMPDIR=$(mktemp -d /tmp/k.XXXX) nice -n 19 go test ./internal/host/ -count=1 -run '^(TestRelocationStopProbe|TestRelocationReleaseHold|TestRelocationSuccessor|TestRelocationCompletionDischarges|TestRelocationRestart|TestRelocationCompletedHandover|TestRelocationAcknowledges|TestRelocationJournals|TestPlan9|TestPlan11|TestClaimHandover|TestCold)'
```

Expected: PASS. Run outside the sandbox (the `TestPlan9`/`TestPlan11` regressions listen on unix sockets), with `TMPDIR=$(mktemp -d /tmp/k.XXXX)`, removed afterwards.

- [ ] **Step 7: Commit**

```bash
git add internal/host/claimparticipation_completed.go internal/host/relocationdischarge_linux_test.go internal/host/relocationdischarge_restart_unix_test.go internal/host/relocationhandover.go internal/host/relocationhandover_unix_test.go internal/host/relocationreleasehold_test.go internal/host/relocationstopprobe_unix_test.go internal/hostbox/reconcile_relocation_target_test.go internal/host/claimconstruction.go internal/host/claimhandover_crossbox.go internal/host/claimhandover_transport.go internal/host/claimparticipation.go internal/host/claimparticipation_relocation.go internal/host/claimparticipation_stale.go internal/host/plan11_fix1_relocation_test.go internal/host/plan9_production_test.go internal/host/relocationassembly.go internal/host/relocationowners.go
git commit -m "host: the passed probe is stopped with root's receipt under an owned fence, its participation is discharged by that receipt before the hold is released and the completion is marked (C10), and the first serving wake hands over from it (N6)

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 10: The pass behind `CARLOS_REGION_HA`, the shared edges read, and the rollout checklist

Every box with the claim and region HA on, and moves' C8 provider bound, replays its region's relocations: per host, the participant, then the worker, then the completion this box has not yet finished, found from the claim's record (ruling 80), so a passed probe completes in one pass (ruling 49); a landing whose target is fenced is converted when its move committed (J3); the journals of ended operations are swept (ruling 61). With claim mode on and region HA off, or the owners not bound, the agent runs the completion-only runtime instead, which only finishes a relocation already completed on the box (ruling 82). The pass starts no relocation: `Worker.Start` is the operator's and spec 3's placer's, so the worker's `Admission` and `Census` refuse here (D8: rev 1's `relocationAppAdmission`, `localBoxReport` and `hostfloor.Read` belong to that starter, not to this pass).

The agent registers the source with the roster directory the claim's owners read, and opens the claim assembly before the wiring so the pass binds to the same one (`ensureProductionClaimAssembly`). N5 is in `openClaimRelocationOwners`, inside its region HA gate, before the source opens (K17). `relocationAssemblyConfig` takes the discharge and the opt root (K16). `Worker.Relocatable` is `relocationRelocatable`, an adapter over `relocationRecord` (K24). The chooser's fingerprint is the box's own (`edgesFileSecretsFP`). The console's live edges read moves to `internal/edgesfile` unchanged (`ReadSnapshot`, `ReadLiveSnapshot`, `Snapshot.BoxChoice`, `LiveSnapshot`), and the console reads through aliases.

**Files:**
- Create: `internal/console/claim_runtime_chooser_test.go`, `internal/edgesfile/snapshot.go`, `internal/edgesfile/snapshot_test.go`, `internal/host/relocatepass.go`, `internal/host/relocatepass_test.go`, `internal/host/relocationfinish_unix_test.go`, `internal/host/relocationlanding.go`, `internal/host/relocationlanding_test.go`, `internal/hostrelocate/pin_versioned_test.go`
- Modify: `internal/console/apiinstances.go`, `internal/console/boxchoice.go`, `internal/console/boxselect.go`, `internal/console/claim_runtime.go` (`Executors`), `internal/console/instancesplacement.go`, `internal/console/regioncandidates.go`, `internal/console/regioncandidates_test.go` (`snap.EvidenceComplete()`), `internal/console/regiondefault.go`, `internal/host/agent.go` (register the source with region HA on; open the claim assembly in claim mode; start the pass, completion-only with region HA off), `internal/host/claimparticipation_relocation.go`, `internal/host/claimrelocation.go` (N5), `internal/hostrelocate/worker.go`, `internal/hostrelocate/worker_bounds_test.go`

**Interfaces:**
- Consumes: `hostrelocate.Worker`, `Participant`, `RegionChooser`, `StorePinner`; `hostfence.ClaimFenceAuthority`; `StopReceiptReleases`, `RelocationReleaseReceipts`; `hostops.ExecutorChooser`, `ClaimLoads`; `release.Channel`, `NewS3Store`, `BumpSerial`, `ParsePublicKey`; `lease.Acquire`, `NewVersionedS3`; `genselect.Select`; `provision.GetRecord`, `MoveState`, `MoveCommitted`; `moves.CommitScopes`; `hostclaim.ConvertCommittedLanding`, `CommittedLandingGuard`; `boxvolumes.List`, `Discharge`; `hostfloor.ReadEnrollment`; `appconfig.ParsePrivateKey`; `edgesFileSecretsFP`, `MovesRecordsFrom`; `ensureProductionClaimAssembly`, `claimEntry`; `status.LoadBoxesComplete`, `BoxStale`.
- Produces: `RelocationRuntime` (`Run`, `once`, `hosts`, `finishCompletion`, `alert`; `Hosts`; no registry), `newCompletionRuntime` (ruling 82), `relocationStepper`, `relocationStores`, `openRelocationStores`, `relocationLeases`, `relocationAssemblyConfig`, `channelRelease`, `volumeDischarge`, `relocationRelocatable`, `relocationStartRefused`, `relocationRuntimeInputs`, `productionRelocationRuntimeInputs`, `NewRelocationRuntime`, `wakeDispatch`, `convertFencedLanding`, `registerRelocationSource`, `startRelocationPass`; `(*productionClaimLocal).boundAssembly` (N1); `CommittedLandingRecords`; `hostrelocate.Worker.ConvertLanding` (ruling 78), `newestFenceObservation` and the no-target bound; `edgesfile.PlacementView`, `Snapshot`, `ReadSnapshot`, `ReadLiveSnapshot`, `LiveSnapshot`; `ProductionAuthority.Executors` from the console's chooser.

- [ ] **Step 1: Write the failing tests**

The pass tests drive `once` over a DirStore control bucket with recording steppers; `TestRelocatePassFinishesACompletionFromItsRecord` drives it over the production `Finish` (`relocationReleaseHold`) with a real registry and the real activator's owned fence, through a failed discharge, a failed mark CAS, a lift that never ran and a restart (ruling 80); the steps test holds a landing claim beside the relocating ones and asserts only it is offered to `Convert` and nothing steps it. `TestRelocatePassConvertsAFencedCommittedLanding` runs the production conversion over a real landing claim, a signed roster, a termination fence and the authoritative record, committed and not; `TestRelocatePassConversionRefusesAnUnauthorizedWorker` runs it as a revoked, retired, fenced, wrongly enrolled or other-region worker and finds the claim unwritten each time (ruling 78). `TestRelocationReleaseIsTheChannelPointer` ships and promotes real releases with a generated root key. `TestRelocationPinnerSelectsOverTheVersionedBucket` (hostrelocate) runs the pinner over `genselect.Select` and a versioned bucket holding a marker, a snapshot and a level-0 file. Rev 1's `TestRelocatePassStaysOffWhileThePreflightRefuses` is not a pass test in rev 5: the preflight is the participant's (Task 8a, `TestParticipantCountsNoAttemptWhileRootRefusesTheKind`). Finding 12's test (`TestRelocationLeasesSignForTheCloudRegion`) is folded into `TestRelocationRuntimeOpensADataBucketStore` (K6).

New tests: `TestCreateDoorUsesTheChooserOnlyWithRegionHAOn`, `TestLiveSnapshotJoinsEdgesFilesWithLiveness`, `TestRelocationRuntimeFollowsTheFlags`, `TestCompletionPassChangesNothingWithoutACompletion`, `TestCompletionPassFinishesWithRegionHAOff`, `TestRelocatePassStepsEveryRelocationAndSweeps`, `TestRelocatePassAlertsOnceWhileAConversionWaitsForATarget`, `TestRelocatePassStopsCompletesAndReleasesInOnePass`, `TestRelocatePassFinishesACompletionFromItsRecord`, `TestCommittedLandingRecordsAdmitOnlyACommittedMove`, `TestRelocationReleaseIsTheChannelPointer`, `TestDischargeIsUnqualifiedWithoutEnrolledAt`, `TestRelocationRuntimeOpensADataBucketStore`, `TestRelocationBindsWithARegisteredMovesSource`, `TestRelocatePassConvertsAFencedCommittedLanding`, `TestRelocatePassConversionRefusesAnUnauthorizedWorker`, `TestRelocationPinnerSelectsOverTheVersionedBucket`, `TestWorkerBoundsAConversionWaitingForATarget`.

`internal/console/claim_runtime_chooser_test.go` (new):

```go
package console

import "testing"

// Region HA §5.2 (L8), stage B Task 10: ConfigureClaimRuntime gives the
// create door the executor chooser only with RegionHA on. Off, create is
// today's (no Executors).
func TestCreateDoorUsesTheChooserOnlyWithRegionHAOn(t *testing.T) {
	off := newClaimCase(t)
	if off.srv.cfg.ClaimAuthority.Executors != nil {
		t.Fatal("a chooser with region HA off: create would change")
	}
	on := newClaimCaseWith(t, func(c *Config) { c.RegionHA = true })
	x := on.srv.cfg.ClaimAuthority.Executors
	if x == nil || x.Edges == nil || x.Loads == nil || x.Now == nil || x.HomeName != on.srv.cfg.HomeRegion || x.SecretsKeyFP != on.srv.expectedSecretsFP() {
		t.Fatalf("chooser with region HA on: %+v", x)
	}
	if x.Directory.Store == nil {
		t.Fatal("the chooser reads no roster")
	}
}
```

`internal/edgesfile/snapshot_test.go` (new):

```go
package edgesfile

import (
	"context"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// Stage B Task 10: the console's automatic-eligibility read and the box
// agent's relocation chooser read the same live snapshot. Every listed
// edges file is read, each box's liveness is its status snapshot's
// freshness, a stale snapshot is a retired box (complete evidence, not
// fresh), and a file with no snapshot at all, or an unreadable file, makes
// the evidence incomplete. BoxChoice carries every field the predicate
// reads.
func TestLiveSnapshotJoinsEdgesFilesWithLiveness(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	s := release.NewDirStore(t.TempDir())
	put := func(box, body string) {
		t.Helper()
		if _, err := s.Put(ctx, Key(box), []byte(body), ""); err != nil {
			t.Fatal(err)
		}
	}
	snapshot := func(box string, at time.Time) {
		t.Helper()
		if err := status.WriteBox(ctx, s, status.Box{Label: box, GeneratedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	put("box-a", `{"v":1,"box":"box-a","box_id":"i-a","eip":"203.0.113.1","region":"eu-west-1","placement":"ie","hibernation_configured":true,"secrets_key_fp":"fp","capabilities":["region-ha-1"],"headroom":{"mem_free_mib":512,"disk_free_mib":2048,"awake":3},"hosts":{}}`)
	put("box-b", `{"v":1,"box":"box-b","eip":"203.0.113.2","region":"eu-west-1","placement":"ie","hosts":{}}`)
	snapshot("box-a", now.Add(-time.Second))
	snapshot("box-b", now.Add(-24*time.Hour))

	live, err := ReadLiveSnapshot(ctx, s, now)
	if err != nil {
		t.Fatal(err)
	}
	if !live.EvidenceComplete() || len(live.Files) != 2 {
		t.Fatalf("snapshot %+v", live)
	}
	fresh := map[string]bool{}
	for _, f := range live.Files {
		fresh[f.Box] = f.Fresh
	}
	if !fresh["box-a"] || fresh["box-b"] {
		t.Fatalf("liveness %v: box-a fresh, box-b retired", fresh)
	}
	choice, err := LiveSnapshot(ctx, s, now)
	if err != nil || !choice.Complete || len(choice.Boxes) != 2 {
		t.Fatalf("boxchoice %+v %v", choice, err)
	}
	for _, b := range choice.Boxes {
		if b.Box == "box-a" && (b.BoxID != "i-a" || b.SecretsKeyFP != "fp" || !b.Fresh || b.Headroom == nil || b.Headroom.Awake != 3 || len(b.Capabilities) != 1 || b.HibernationConfigured == nil || !*b.HibernationConfigured) {
			t.Fatalf("box-a lost a field: %+v", b)
		}
	}

	// A box with an edges file and no status snapshot: unknown liveness.
	put("box-c", `{"v":1,"box":"box-c","region":"eu-west-1","placement":"ie","hosts":{}}`)
	if live, err = ReadLiveSnapshot(ctx, s, now); err != nil || live.EvidenceComplete() {
		t.Fatalf("a file with no snapshot left the evidence complete: %+v %v", live, err)
	}
	// An unreadable file: incomplete, the others still read.
	put("box-d", `not json`)
	plain, err := ReadSnapshot(ctx, s)
	if err != nil || plain.Complete || len(plain.Files) != 3 {
		t.Fatalf("an unreadable file: %+v %v", plain, err)
	}
}
```

`internal/host/relocatepass_test.go` (new):

```go
package host

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/boxvolumes"
	"github.com/carlosframework/platform/internal/hostactors"
	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostguard"
	"github.com/carlosframework/platform/internal/hostrelocate"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/leasetest"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/termfence"
	"github.com/superfly/ltx"
)

// passClaim writes a claim for host into store with op as given; serving
// claims have no op id.
func passClaim(t *testing.T, store release.Store, host string, op hostclaim.Op) {
	t.Helper()
	ctx := t.Context()
	created := time.Date(2026, 10, 7, 1, 0, 0, 0, time.UTC)
	nh := hostclaim.NewHolder{Family: "instance", Key: "apps/bab/jam/instances/" + host + ".json", Account: "bab", App: "jam", Host: host, Region: "ie", RecordRegion: "ie", CreatedAt: created}
	body := []byte(`{"host":"` + host + `","account":"bab","app":"jam","region":"ie","created_at":"2026-10-07T01:00:00Z"}`)
	obs, err := hostclaim.Read(ctx, store, host)
	if err != nil {
		t.Fatal(err)
	}
	for _, tr := range []func(*hostclaim.Claim) error{
		hostclaim.BeginCreateOn(nh, body, "c1", "console", created, hostclaim.ExecutorSelection{Box: "src", Enrollment: strings.Repeat("b", 32)}),
		hostclaim.CompleteCreate("c1", "src"),
		hostclaim.AdmitWriter(hostclaim.Admission{Box: "src", Mode: "cold", NewGeneration: "g1", Region: "ie", KeepStamp: true}),
		func(c *hostclaim.Claim) error {
			if op.Kind != "" {
				c.Op = op
			}
			return nil
		},
	} {
		if obs, err = hostclaim.Update(ctx, store, obs, tr); err != nil {
			t.Fatal(err)
		}
	}
}

func relocatingOp(id string) hostclaim.Op {
	return hostclaim.Op{Kind: hostclaim.KindRelocating, ID: id, Phase: hostclaim.PhaseInstalling, Exec: "dst", Participants: []string{"src", "dst"},
		Intent: map[string]string{"region": "ie", "source_box": "src", "target_box": "dst"}}
}

// stepRecorder is a worker or participant that records each Step.
type stepRecorder struct {
	name  string
	order *[]string
	err   error
}

func (s stepRecorder) Step(_ context.Context, host string) (hostclaim.Observed, error) {
	*s.order = append(*s.order, s.name+":"+host)
	return hostclaim.Observed{}, s.err
}

// Spec §8 step 2 and ruling 82: nothing runs with CARLOS_HOST_CLAIM off.
// With claim mode on, CARLOS_REGION_HA off, or the relocation owners not
// bound, the runtime is the completion-only one: it steps nothing,
// converts nothing and reads only this box's registry rows.
func TestRelocationRuntimeFollowsTheFlags(t *testing.T) {
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	local := &productionClaimLocal{assembly: &ClaimAssembly{Guard: hostguard.Guard{DataDir: t.TempDir()}}}
	for _, tc := range []struct {
		claim, ha  string
		completion bool
	}{{"", "", false}, {"", "1", false}, {"1", "", true}, {"1", "1", true}} {
		getenv := func(k string) string {
			switch k {
			case "CARLOS_HOST_CLAIM":
				return tc.claim
			case "CARLOS_REGION_HA":
				return tc.ha
			}
			return ""
		}
		r, err := NewRelocationRuntime(t.Context(), getenv, release.NewDirStore(t.TempDir()), local, ClaimProviders{}, reg, &activator.Service{}, relocationRuntimeInputs{})
		if err != nil {
			t.Fatalf("claim %q region HA %q: %v", tc.claim, tc.ha, err)
		}
		if !tc.completion {
			if r != nil {
				t.Fatalf("claim %q region HA %q: built %+v", tc.claim, tc.ha, r)
			}
			continue
		}
		// With region HA on, the owners are not bound here (no wake
		// dispatcher), so this is the completion-only runtime too.
		if r == nil || r.Worker != nil || r.Participant != nil || r.Convert != nil || r.Finish == nil || r.Hosts == nil {
			t.Fatalf("claim %q region HA %q: not a completion-only runtime: %+v", tc.claim, tc.ha, r)
		}
	}
}

// Ruling 82: on a box with region HA off that never completed a
// relocation, the completion pass writes nothing. Its hosts are its own
// rows; a serving claim with no completion is left alone, and so is one
// whose completion names another box.
func TestCompletionPassChangesNothingWithoutACompletion(t *testing.T) {
	ctx := t.Context()
	store := release.NewDirStore(t.TempDir())
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	passClaim(t, store, "a.example", hostclaim.Op{})
	passClaim(t, store, "b.example", hostclaim.Op{})
	completeOn(t, store, "b.example", "rel-b", "spa", false)
	passClaim(t, store, "c.example", hostclaim.Op{}) // no row here
	for _, host := range []string{"a.example", "b.example"} {
		if err := reg.Upsert(registry.Route{Host: host, Status: "ready", Socket: "/run/" + host + ".sock"}); err != nil {
			t.Fatal(err)
		}
	}
	before := map[string]string{}
	for _, host := range []string{"a.example", "b.example", "c.example"} {
		obs, err := hostclaim.Read(ctx, store, host)
		if err != nil {
			t.Fatal(err)
		}
		before[host] = obs.ETag
	}
	rowsBefore, err := reg.List()
	if err != nil {
		t.Fatal(err)
	}
	data := t.TempDir()
	local := &productionClaimLocal{assembly: &ClaimAssembly{Claims: store, Guard: hostguard.Guard{DataDir: data}, stopLocal: func(context.Context) (claimStopLocal, error) {
		return claimStopLocal{Actor: hostbox.Actor{Box: "dst"}}, nil
	}}}
	claimOnly := func(k string) string {
		if k == "CARLOS_HOST_CLAIM" {
			return "1"
		}
		return ""
	}
	svc := &activator.Service{}
	r, err := NewRelocationRuntime(ctx, claimOnly, store, local, ClaimProviders{}, reg, svc, relocationRuntimeInputs{})
	if err != nil || r == nil {
		t.Fatal(err)
	}
	r.once(ctx, store)
	for host, etag := range before {
		if obs, err := hostclaim.Read(ctx, store, host); err != nil || obs.ETag != etag {
			t.Fatalf("%s was written: %v", host, err)
		}
	}
	if rows, err := reg.List(); err != nil || !reflect.DeepEqual(rows, rowsBefore) {
		t.Fatalf("the registry changed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(data, "relocate")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the pass made journals: %v", err)
	}
	if svc.Fenced("a.example") || svc.Fenced("b.example") {
		t.Fatal("the pass fenced a host")
	}
}

// One pass steps every relocating claim (participant, then worker), hands
// every landing to the J3 conversion, leaves serving claims alone, and
// sweeps the journals of operations that are over (ruling 61).
func TestRelocatePassStepsEveryRelocationAndSweeps(t *testing.T) {
	ctx := t.Context()
	store := release.NewDirStore(t.TempDir())
	passClaim(t, store, "a.example", relocatingOp("rel-a"))
	passClaim(t, store, "b.example", relocatingOp("rel-b"))
	passClaim(t, store, "c.example", hostclaim.Op{})
	enrollment := map[string]string{"src": strings.Repeat("b", 32), "dst": strings.Repeat("c", 32)}
	landingAtProbed(t, store, "d.example", "mv_abcdefghijklmnopqrstuvwxyz", time.Date(2026, 10, 7, 9, 0, 0, 0, time.UTC), enrollment)
	data := t.TempDir()
	stale := filepath.Join(data, "relocate", "ops", "rel-gone", "install.json")
	if err := os.MkdirAll(filepath.Dir(stale), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale, []byte(`{"v":1,"host":"c.example","op":"rel-gone"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var order, converted []string
	r := &RelocationRuntime{Worker: stepRecorder{name: "worker", order: &order}, Participant: stepRecorder{name: "participant", order: &order}, Box: "dst", DataDir: data,
		Convert: func(_ context.Context, _ release.Store, o hostclaim.Observed) error {
			converted = append(converted, o.Claim.Host)
			return nil
		}}
	r.once(ctx, store)
	want := []string{"participant:a.example", "worker:a.example", "participant:b.example", "worker:b.example"}
	if !slices.Equal(order, want) {
		t.Fatalf("stepped %v, want %v", order, want)
	}
	if !slices.Equal(converted, []string{"d.example"}) {
		t.Fatalf("offered for conversion %v, want only the landing d.example", converted)
	}
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an ended op's journal survived the pass: %v", err)
	}
}

// Rulings 35 and 36: a refusal that never clears (a conversion waiting for
// a target) is logged once per host and cause, never per pass.
func TestRelocatePassAlertsOnceWhileAConversionWaitsForATarget(t *testing.T) {
	ctx := t.Context()
	store := release.NewDirStore(t.TempDir())
	passClaim(t, store, "a.example", relocatingOp("rel-a"))
	buf := captureRacyLog(t)
	var order []string
	none := errors.New("no eligible box for the converted landing")
	r := &RelocationRuntime{Worker: stepRecorder{name: "worker", order: &order, err: none}, Participant: stepRecorder{name: "participant", order: &order, err: hostrelocate.ErrNotYet}, Box: "dst"}
	for range 3 {
		r.once(ctx, store)
	}
	if n := strings.Count(buf.String(), none.Error()); n != 1 {
		t.Fatalf("logged %d times, want once:\n%s", n, buf.String())
	}
	if strings.Contains(buf.String(), hostrelocate.ErrNotYet.Error()) {
		t.Fatalf("ErrNotYet was alerted:\n%s", buf.String())
	}
}

// Ruling 49: one pass completes a passed probe on the target: the
// participant (its probe stop), then the worker (the serving CAS), then
// Finish for the row this box still holds relocating.
func TestRelocatePassStopsCompletesAndReleasesInOnePass(t *testing.T) {
	ctx := t.Context()
	store := release.NewDirStore(t.TempDir())
	passClaim(t, store, "a.example", relocatingOp("rel-a"))
	// Ruling 80: completions are found from the claim's record. One this
	// box finished already, and one another box finishes, are left alone.
	passClaim(t, store, "b.example", hostclaim.Op{})
	completeOn(t, store, "b.example", "rel-b", "dst", true)
	passClaim(t, store, "c.example", hostclaim.Op{})
	completeOn(t, store, "c.example", "rel-c", "spa", false)
	var order []string
	r := &RelocationRuntime{Worker: completingWorker{order: &order, store: store}, Participant: stepRecorder{name: "participant", order: &order}, Box: "dst",
		Finish: func(_ context.Context, host, op string) error {
			order = append(order, "finish:"+host+":"+op)
			return nil
		}}
	r.once(ctx, store)
	if want := []string{"participant:a.example", "worker:a.example", "finish:a.example:rel-a"}; !slices.Equal(order, want) {
		t.Fatalf("order %v, want %v", order, want)
	}
}

// completeOn writes host's serving op with op's completed relocation on
// box, marked discharged or not.
func completeOn(t *testing.T, store release.Store, host, op, box string, discharged bool) hostclaim.Observed {
	t.Helper()
	ctx := t.Context()
	obs, err := hostclaim.Read(ctx, store, host)
	if err != nil {
		t.Fatal(err)
	}
	done, _ := json.Marshal(hostclaim.CompletedRelocation{Op: op, Stop: hostclaim.ProbeStop{Box: box, Session: obs.Claim.Holder.Session, Receipt: "fence-1", ReceiptSHA256: strings.Repeat("a", 64)},
		Phase: hostclaim.PhaseRelocatingProbing, Discharged: discharged})
	obs, err = hostclaim.Update(ctx, store, obs, func(c *hostclaim.Claim) error {
		c.Op = hostclaim.Op{Kind: hostclaim.KindServing, Exec: box, Participants: []string{box}, Journal: map[string]string{hostclaim.JournalCompleted: string(done)}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return obs
}

// completingWorker is the worker as the pass sees it when its Step makes
// the serving CAS: the claim then serves on dst with the completion.
type completingWorker struct {
	order *[]string
	store release.Store
}

func (w completingWorker) Step(ctx context.Context, host string) (hostclaim.Observed, error) {
	*w.order = append(*w.order, "worker:"+host)
	obs, err := hostclaim.Read(ctx, w.store, host)
	if err != nil {
		return obs, err
	}
	done, _ := json.Marshal(hostclaim.CompletedRelocation{Op: obs.Claim.Op.ID, Stop: hostclaim.ProbeStop{Box: "dst", Session: obs.Claim.Holder.Session, Receipt: "fence-1", ReceiptSHA256: strings.Repeat("a", 64)},
		Phase: hostclaim.PhaseRelocatingProbing})
	return hostclaim.Update(ctx, w.store, obs, func(c *hostclaim.Claim) error {
		c.Op = hostclaim.Op{Kind: hostclaim.KindServing, Exec: "dst", Participants: []string{"dst"}, Journal: map[string]string{hostclaim.JournalCompleted: string(done)}}
		return nil
	})
}

// J3: the guard admits a conversion only for the move the claim's op
// names, committed for this incarnation with no rollback; anything else is
// moves' case (ErrWrongState).
func TestCommittedLandingRecordsAdmitOnlyACommittedMove(t *testing.T) {
	ctx := t.Context()
	inc, err := hostclaim.Incarnation("bab", "jam", "a.example", time.Date(2026, 10, 7, 1, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	committedAt := time.Date(2026, 10, 7, 5, 0, 0, 0, time.UTC)
	flipped := committedAt.Add(-time.Hour)
	o := hostclaim.Observed{Host: "a.example", Claim: &hostclaim.Claim{Host: "a.example", Holder: &hostclaim.Holder{Account: "bab", App: "jam", Incarnation: inc, Location: "instances/a.example"},
		Op: hostclaim.Op{Kind: hostclaim.KindLanding, ID: "mv-1", Phase: "probed", Journal: map[string]string{hostclaim.JournalSeal: moves.Seal{V: moves.SealVersion, N: 42, FromDB: true, SrcCovered: true,
			SealedAt: flipped.Add(-time.Minute), LeaseUntil: flipped, Replica: []moves.SealedObject{{Key: "moves/a.example/mv-1/replica/0009/" + ltx.FormatFilename(1, 42), VersionID: "v1", Size: 100}}}.Encode()}}}}
	record := func(change func(*provision.MoveState)) MovesRecordReader {
		return func(context.Context, string, string, string) (*provision.Record, error) {
			m := &provision.MoveState{ID: "mv-1", Incarnation: inc, From: "uk", To: "ie", State: provision.MoveCommitted, CommittedAt: &committedAt, FlippedAt: &flipped}
			if change != nil {
				change(m)
			}
			return &provision.Record{Host: "a.example", Account: "bab", App: "jam", Move: m}, nil
		}
	}
	for name, change := range map[string]func(*provision.MoveState){
		"not committed":       func(m *provision.MoveState) { m.State = provision.MoveLanding },
		"another move":        func(m *provision.MoveState) { m.ID = "mv-2" },
		"another incarnation": func(m *provision.MoveState) { m.Incarnation = "other" },
		"rolled back":         func(m *provision.MoveState) { m.Rollback = &provision.MoveRollback{} },
		"no commit time":      func(m *provision.MoveState) { m.CommittedAt = nil },
	} {
		if _, err := (CommittedLandingRecords{Records: record(change)}).CheckLandingCommitted(ctx, o, "mv-1"); !errors.Is(err, hostclaim.ErrWrongState) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	got, err := (CommittedLandingRecords{Records: record(nil)}).CheckLandingCommitted(ctx, o, "mv-1")
	if err != nil {
		t.Fatalf("a committed move: %v", err)
	}
	source, staging, err := moves.CommitScopes(o.Claim, &flipped)
	if err != nil || got.FromRegion != "uk" || got.ToRegion != "ie" || !reflect.DeepEqual(got.SourceScope, source) || !reflect.DeepEqual(got.StagingScope, staging) {
		t.Fatalf("the commit's regions and scopes: %+v (%v)", got, err)
	}
	if _, err := (CommittedLandingRecords{Records: record(nil)}).CheckLandingCommitted(ctx, o, "mv-other"); !errors.Is(err, hostclaim.ErrWrongState) {
		t.Fatalf("another op id: %v", err)
	}
}

// Ruling 30: the release a relocation installs is the host's channel
// pointer, verified with the release key; an unverifiable pointer refuses.
func TestRelocationReleaseIsTheChannelPointer(t *testing.T) {
	ctx := t.Context()
	store := release.NewDirStore(t.TempDir())
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	passClaim(t, store, "a.example", hostclaim.Op{})
	if err := provision.CreateRecord(ctx, store, provision.Record{Schema: 1, Host: "a.example", Slug: "a", App: "jam", Account: "bab", Region: "ie", Channel: "stable", CreatedAt: time.Date(2026, 10, 7, 1, 0, 0, 0, time.UTC)}); err != nil && !errors.Is(err, release.ErrCASConflict) {
		t.Fatal(err)
	}
	plat := release.AdoptPlatform()
	for _, v := range []string{"v1.4.0", "v1.5.0"} {
		m := release.Manifest{App: "jam", Version: v, Kind: "binary", Artifacts: map[string]release.Artifact{plat: {}}}
		if err := release.Ship(ctx, store, "bab", m, map[string][]byte{plat: []byte("build " + v)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := release.Promote(ctx, store, priv, "bab", "jam", "stable", "v1.5.0"); err != nil {
		t.Fatal(err)
	}
	got, err := channelRelease(store, pub)(ctx, "a.example")
	if err != nil || got != "v1.5.0" {
		t.Fatalf("release %q %v", got, err)
	}
	other, _, _ := ed25519.GenerateKey(rand.Reader)
	if _, err := channelRelease(store, other)(ctx, "a.example"); err == nil {
		t.Fatal("an unverifiable pointer answered")
	}
	if _, err := channelRelease(store, pub)(ctx, "absent.example"); !errors.Is(err, hostrelocate.ErrRefused) {
		t.Fatalf("a host with no claim: %v", err)
	}
}

// Ruling 3: a terminated box's local state is discharged only with the
// roster's enrolled_at; without it the discharge is unqualified, with it
// boxvolumes.Discharge's verdict.
func TestDischargeIsUnqualifiedWithoutEnrolledAt(t *testing.T) {
	ctx := t.Context()
	store := release.NewDirStore(t.TempDir())
	discharge := volumeDischarge(store)
	fence := termfence.Record{ObservedAt: time.Date(2026, 10, 7, 9, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)}
	box := hostactors.Box{BoxID: "src", Enrollment: strings.Repeat("b", 32), Cloud: hostactors.Cloud{Provider: "aws", Account: "123", Region: "eu-west-1", InstanceID: "i-src"}}
	if d := discharge(ctx, box, fence); d == nil || d.Qualified || !strings.Contains(d.Reason, "enrollment time") {
		t.Fatalf("without enrolled_at: %+v", d)
	}
	box.EnrolledAt = time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	records, err := boxvolumes.List(ctx, store, box.Enrollment)
	if err != nil {
		t.Fatal(err)
	}
	at, _ := time.Parse(time.RFC3339Nano, fence.ObservedAt)
	want := boxvolumes.Discharge(records, boxvolumes.Entry{Box: box.BoxID, Enrollment: box.Enrollment, Cloud: box.Cloud}, box.EnrolledAt, at)
	if d := discharge(ctx, box, fence); d == nil || d.Qualified != want.Discharge || d.Reason != want.Reason {
		t.Fatalf("with enrolled_at: %+v, want %+v", d, want)
	}
	if d := discharge(ctx, box, termfence.Record{ObservedAt: "not a time"}); d == nil || d.Qualified {
		t.Fatalf("an unreadable observation: %+v", d)
	}
}

// Rulings 50 and 51: the data bucket is opened as a release.Store of its
// own (production's lease.VersionedStore is never asserted to one), the
// versioned client and the leases sign for the roster's cloud region, and
// genselect, pins and the worker use the logical region.
func TestRelocationRuntimeOpensADataBucketStore(t *testing.T) {
	ctx := t.Context()
	files := release.NewDirStore(t.TempDir())
	var opened, signed string
	self := hostactors.Box{Region: "ie", Cloud: hostactors.Cloud{Region: "eu-west-1"}}
	s, err := openRelocationStores(ctx, self, "data-ie",
		func(_ context.Context, bucket string) (release.Store, error) { opened = bucket; return files, nil },
		func(_ context.Context, _ string, region string) (lease.VersionedStore, error) {
			signed = region
			return leasetest.NewVersionedBucket(), nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if opened != "data-ie" || signed != "eu-west-1" || s.Files != files || s.LeaseRegion != "eu-west-1" || s.Region != "ie" || s.Bucket != "data-ie" {
		t.Fatalf("stores %+v (opened %q, signed %q)", s, opened, signed)
	}
	guard := ClaimAssembly{}
	guard.Guard.DataDir = "/data"
	src := hostbox.WorkSource{Box: "dst", Region: "ie"}
	cfg, err := relocationAssemblyConfig(&guard, ClaimProviders{Selector: src}, s, &registry.Registry{}, &relocationProbeActivator{}, hostactors.Directory{}, "/opt/carlos",
		func(context.Context, hostclaim.Observed) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Data != files || cfg.Versions != s.Versions || cfg.LeaseRegion != "eu-west-1" || cfg.Region != "ie" || cfg.WorkDir != "/data/relocate/build" || cfg.ReleaseDir != "/data/relocate/release" || cfg.OptDir != "/opt/carlos" || cfg.Source.Box != "dst" {
		t.Fatalf("config %+v", cfg)
	}
	if _, err := openRelocationStores(ctx, hostactors.Box{Region: "ie"}, "data-ie", func(context.Context, string) (release.Store, error) { return files, nil },
		func(context.Context, string, string) (lease.VersionedStore, error) { return nil, nil }); err == nil {
		t.Fatal("opened with no cloud region to sign for")
	}
}

// Finding 11, N5, ruling 53: region HA's owners bind only with moves' C8
// provider. The production gate hands the registered source main's own
// serving sources before it opens; with C8 bound the owners are complete
// and relocating binds; without it, or with region HA off, nothing binds.
func TestRelocationBindsWithARegisteredMovesSource(t *testing.T) {
	ctx := t.Context()
	actor := hostbox.Actor{Box: "dst", Bucket: "data-ie", Region: "ie"}
	serving := func(files ClaimFilesManifest) ClaimOwnerBindings {
		var out ClaimOwnerBindings
		out.Serving = ClaimServingSources{Launch: func(context.Context, registry.Route) (ClaimServingLaunch, error) { return ClaimServingLaunch{}, nil },
			Markers: plan9D5Markers{leasetest.NewVersionedBucket()}, Files: files}
		return out
	}
	source := func() *RelocationSource {
		return &RelocationSource{DataDir: t.TempDir(), FilesStore: func(context.Context, string) (release.Store, error) { return release.NewDirStore(t.TempDir()), nil }}
	}
	out := serving(&roFiles{})
	closeSource, err := openClaimRelocationOwners(ctx, plan11Env("1", "1"), source(), release.NewDirStore(t.TempDir()), &fakeVersioned{}, actor, &out)
	if err != nil || closeSource == nil {
		t.Fatalf("open: %v", err)
	}
	if bound, err := claimRelocationC1(plan11Env("1", "1"), true, out.Relocation); !bound || err != nil || len(out.PolicyRefusals) != 2 {
		t.Fatalf("with C8: bound %v %v refusals %d", bound, err, len(out.PolicyRefusals))
	}
	without := serving(nil)
	if _, err := openClaimRelocationOwners(ctx, plan11Env("1", "1"), source(), release.NewDirStore(t.TempDir()), &fakeVersioned{}, actor, &without); err != nil || !without.Relocation.zero() {
		t.Fatalf("without C8: %+v %v", without.Relocation, err)
	}
	off := serving(&roFiles{})
	if closeSource, err := openClaimRelocationOwners(ctx, plan11Env("1", ""), source(), release.NewDirStore(t.TempDir()), &fakeVersioned{}, actor, &off); err != nil || closeSource != nil || !off.Relocation.zero() {
		t.Fatalf("region HA off: %+v %v", off.Relocation, err)
	}
	// Without the bound owners there is no relocation pass, only the
	// completion-only runtime (ruling 82).
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	local := &productionClaimLocal{assembly: &ClaimAssembly{Wake: &ClaimWakeAssembly{Inputs: ClaimOwnerDispatch{}}, Guard: hostguard.Guard{DataDir: t.TempDir()}}}
	r, err := NewRelocationRuntime(ctx, plan11Env("1", "1"), release.NewDirStore(t.TempDir()), local, ClaimProviders{}, reg, &activator.Service{}, relocationRuntimeInputs{})
	if err != nil || r == nil || r.Worker != nil || r.Participant != nil || r.Finish == nil {
		t.Fatalf("a runtime without the relocation owners: %+v %v", r, err)
	}
}
```

`internal/host/relocationfinish_unix_test.go` (new):

```go
//go:build unix

package host

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostguard"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// failingClaimPut is a control bucket whose next fail writes of one claim
// key fail: a lost or failed claim CAS.
type failingClaimPut struct {
	release.Store
	key  string
	fail int
}

func (s *failingClaimPut) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if key == s.key && s.fail > 0 {
		s.fail--
		return "", errors.New("the claim CAS failed")
	}
	return s.Store.Put(ctx, key, body, ifMatch)
}

// finishWorld is a host that serves on dst after relocation rel-1
// completed there, undischarged: its row held for rel-1, the probe stop's
// owned fence on the activator, and the pass of dst with the production
// Finish (relocationReleaseHold).
type finishWorld struct {
	t          *testing.T
	store      *failingClaimPut
	reg        *registry.Registry
	act        *stopProbeActivator
	order      []string
	discharged int
	discharge  error
	runtime    *RelocationRuntime
	dataDir    string
	assembly   *ClaimAssembly
}

const finishHost = "shop.example"

func newFinishWorld(t *testing.T) *finishWorld {
	t.Helper()
	ctx := t.Context()
	w := &finishWorld{t: t, dataDir: t.TempDir()}
	created := time.Date(2026, 10, 7, 0, 0, 0, 0, time.UTC)
	inc, err := hostclaim.Incarnation("acct", "app", finishHost, created)
	if err != nil {
		t.Fatal(err)
	}
	done, _ := json.Marshal(hostclaim.CompletedRelocation{Op: "rel-1", Stop: hostclaim.ProbeStop{Box: "dst", Session: 12, Receipt: "fence-1", ReceiptSHA256: strings.Repeat("a", 64)}, Stamp: 9, Phase: hostclaim.PhaseRelocatingProbing, Generation: "P1"})
	c := &hostclaim.Claim{V: 2, Gen: 31, Host: finishHost,
		Holder: &hostclaim.Holder{Family: "instance", Key: "apps/acct/app/instances/" + finishHost + ".json", Account: "acct", App: "app", Incarnation: inc, CreatedAt: created,
			Location: "instances/" + finishHost, Stamp: 9, Session: 12, Generation: "P1", WriterBox: "dst", Admissions: []hostclaim.AdmissionRecord{{Session: 12, Box: "dst", Generation: "P1", Mode: "cold", Region: "ie"}}},
		Op: hostclaim.Op{Kind: hostclaim.KindServing, Exec: "dst", Participants: []string{"dst"}, Journal: map[string]string{hostclaim.JournalCompleted: string(done)}}}
	key, _ := hostclaim.Key(finishHost)
	w.store = &failingClaimPut{Store: release.NewDirStore(t.TempDir()), key: key}
	raw, _ := json.Marshal(c)
	if _, err := w.store.Put(ctx, key, raw, ""); err != nil {
		t.Fatal(err)
	}
	if w.reg, err = registry.Open(filepath.Join(t.TempDir(), "registry.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.reg.Close() })
	if err := w.reg.Upsert(registry.Route{Host: finishHost, Status: "relocating", HoldOp: "rel-1", Socket: "/run/shop.sock"}); err != nil {
		t.Fatal(err)
	}
	marker, err := relocationProbeFencePath(w.dataDir, "rel-1")
	if err != nil {
		t.Fatal(err)
	}
	owner, err := relocationProbeFenceOwner(marker, finishHost, 12)
	if err != nil {
		t.Fatal(err)
	}
	w.act = newStopProbeActivator(&w.order)
	fctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if _, err := w.act.svc.FenceAndStopAs(fctx, finishHost, 12, owner); err != nil && !errors.Is(err, activator.ErrStopUnproven) {
		t.Fatal(err)
	}
	a := ClaimAssembly{Claims: w.store, Guard: hostguard.Guard{DataDir: w.dataDir}, stopLocal: func(context.Context) (claimStopLocal, error) {
		return claimStopLocal{Actor: hostbox.Actor{Box: "dst"}}, nil
	}}
	w.assembly = &a
	cfg := RelocationAssemblyConfig{Registry: w.reg, Activator: w.act, DataDir: w.dataDir, Discharge: func(context.Context, hostclaim.Observed) error {
		w.discharged++
		return w.discharge
	}}
	var steps []string
	w.runtime = &RelocationRuntime{Worker: stepRecorder{name: "worker", order: &steps}, Participant: stepRecorder{name: "participant", order: &steps}, Box: "dst",
		Finish: a.relocationReleaseHold(cfg), DataDir: w.dataDir}
	return w
}

func (w *finishWorld) pass() { w.runtime.once(w.t.Context(), w.store) }

func (w *finishWorld) held() bool {
	row, err := w.reg.Get(finishHost)
	return err == nil && row != nil && row.Status == "relocating" && row.HoldOp == "rel-1"
}

// marked reads the record, and whether a successor (a move from dst) may
// start: the completion barrier.
func (w *finishWorld) marked() (bool, error) {
	obs, err := hostclaim.Read(w.t.Context(), w.store, finishHost)
	if err != nil {
		w.t.Fatal(err)
	}
	done, ok := hostclaim.ReadCompletedRelocation(obs.Claim)
	return ok && done.Discharged, hostclaim.StartGuard(obs.Claim, []string{"uk"}, []string{"spa"})
}

// done asserts the finished state: discharged once in all, the hold
// released, no fence, the completion marked so a successor may start, and
// the op's journals swept by the same pass.
func (w *finishWorld) done(discharges int) {
	w.t.Helper()
	ok, barrier := w.marked()
	if w.discharged != discharges || w.held() || w.act.svc.Fenced(finishHost) || !ok || barrier != nil {
		w.t.Fatalf("discharged %d (want %d) held=%v fenced=%v marked=%v barrier=%v", w.discharged, discharges, w.held(), w.act.svc.Fenced(finishHost), ok, barrier)
	}
	if _, err := os.Stat(filepath.Join(w.dataDir, "relocate", "ops", "rel-1")); !errors.Is(err, os.ErrNotExist) {
		w.t.Fatalf("the finished op's journals survived: %v", err)
	}
}

// Astra round 7, finding 1 (ruling 80): a completion is finished from the
// claim's record on every pass, whatever the row says, and every step
// resumes after a failure or a crash at any point, through the pass.
func TestRelocatePassFinishesACompletionFromItsRecord(t *testing.T) {
	t.Run("in one pass", func(t *testing.T) {
		w := newFinishWorld(t)
		w.pass()
		w.done(1)
		w.pass()
		w.done(1)
	})
	t.Run("a failed discharge keeps everything, the next pass finishes", func(t *testing.T) {
		w := newFinishWorld(t)
		w.discharge = errors.New("the participation slot is still open")
		w.pass()
		if ok, barrier := w.marked(); w.discharged != 1 || !w.held() || w.act.svc.FenceGeneration(finishHost) != 12 || ok || !errors.Is(barrier, hostclaim.ErrPendingChore) {
			t.Fatalf("discharged %d held=%v fence=%d marked=%v barrier=%v", w.discharged, w.held(), w.act.svc.FenceGeneration(finishHost), ok, barrier)
		}
		w.discharge = nil
		w.pass()
		w.done(2)
	})
	t.Run("the mark's CAS fails, the next pass marks", func(t *testing.T) {
		w := newFinishWorld(t)
		w.store.fail = 1
		w.pass()
		if ok, barrier := w.marked(); w.discharged != 1 || w.held() || w.act.svc.Fenced(finishHost) || ok || !errors.Is(barrier, hostclaim.ErrPendingChore) {
			t.Fatalf("discharged %d held=%v fenced=%v marked=%v barrier=%v", w.discharged, w.held(), w.act.svc.Fenced(finishHost), ok, barrier)
		}
		// The row is no longer held: the record alone brings it back.
		w.pass()
		w.done(1)
	})
	t.Run("the lift never ran after the hold went, the next pass lifts", func(t *testing.T) {
		w := newFinishWorld(t)
		// An earlier call discharged and released the hold, then failed.
		w.discharged = 1
		if _, err := w.reg.ReleaseHold(finishHost, "rel-1"); err != nil {
			t.Fatal(err)
		}
		w.pass()
		w.done(1)
	})
	t.Run("a restart after the hold release", func(t *testing.T) {
		w := newFinishWorld(t)
		w.discharged = 1
		if _, err := w.reg.ReleaseHold(finishHost, "rel-1"); err != nil {
			t.Fatal(err)
		}
		w.act.svc = &activator.Service{} // the restart: the fence went with the process
		w.pass()
		w.done(1)
	})
}

// Astra round 8 (ruling 82): A to B completes, the mark's CAS fails, and B
// restarts with CARLOS_REGION_HA off. Claim mode alone builds the
// completion-only runtime, which steps nothing, and its pass still lifts
// and marks, so the barrier opens.
func TestCompletionPassFinishesWithRegionHAOff(t *testing.T) {
	w := newFinishWorld(t)
	w.store.fail = 1
	w.pass()
	if ok, barrier := w.marked(); ok || w.held() || !errors.Is(barrier, hostclaim.ErrPendingChore) {
		t.Fatalf("the first pass marked or kept the hold: marked=%v held=%v barrier=%v", ok, w.held(), barrier)
	}
	w.act.svc = &activator.Service{} // the restart
	claimOnly := func(k string) string {
		if k == "CARLOS_HOST_CLAIM" {
			return "1"
		}
		return ""
	}
	r, err := NewRelocationRuntime(t.Context(), claimOnly, w.store, &productionClaimLocal{assembly: w.assembly}, ClaimProviders{}, w.reg, w.act, relocationRuntimeInputs{})
	if err != nil || r == nil || r.Worker != nil || r.Participant != nil || r.Convert != nil || r.Finish == nil {
		t.Fatalf("not a completion-only runtime: %+v %v", r, err)
	}
	w.runtime = r
	w.pass()
	w.done(1)
}
```

`internal/host/relocationlanding_test.go` (new):

```go
package host

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostactors"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostfence"
	"github.com/carlosframework/platform/internal/hostrelocate"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/termfence"
	"github.com/superfly/ltx"
)

// landingWorld is a landing claim at probed whose target dst is
// terminated (its fence in the roster's bucket), the authoritative record
// of its move (committed or still landing) and a signed roster in which
// wrk, the converting worker, is as change leaves it.
type landingWorld struct {
	store      release.Store
	directory  hostactors.Directory
	obs        hostclaim.Observed
	now        time.Time
	enrollment map[string]string
}

func newLandingWorld(t *testing.T, committed bool, change func(*hostactors.Roster)) landingWorld {
	t.Helper()
	ctx := t.Context()
	const host, id = "shop.example", "mv_abcdefghijklmnopqrstuvwxyz"
	w := landingWorld{store: release.NewDirStore(t.TempDir()), now: time.Date(2026, 10, 7, 9, 0, 0, 0, time.UTC),
		enrollment: map[string]string{"src": strings.Repeat("b", 32), "dst": strings.Repeat("c", 32), "spa": strings.Repeat("d", 32), "wrk": strings.Repeat("e", 32)}}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	roster := hostactors.Roster{V: 1, DeploymentBucket: "bucket", Revision: 1,
		Regions: map[string]hostactors.Region{"ie": {Account: "123", AWSRegion: "eu-west-1"}, "uk": {Account: "123", AWSRegion: "eu-west-2"}},
		Boxes:   map[string]hostactors.Box{}, Consoles: map[string]hostactors.Console{}, Holds: map[string]hostactors.Reservation{}, Activations: map[string]hostactors.Reservation{}}
	for box, enr := range w.enrollment {
		roster.Boxes[box] = hostactors.Box{Enrollment: enr, Namespace: "platform", BoxID: box, Label: box, Region: "ie", Pool: "default",
			Cloud: hostactors.Cloud{Provider: "aws", Account: "123", Region: "eu-west-1", InstanceID: "i-" + box}, EvidenceSHA256: strings.Repeat("c", 64), State: "active"}
	}
	if change != nil {
		change(&roster)
	}
	raw, err := release.SignRootEnvelope(release.RootSigner(key), roster)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.store.Put(ctx, hostactors.Key, raw, ""); err != nil {
		t.Fatal(err)
	}
	w.directory = hostactors.Directory{Store: w.store, PublicKey: pub, Bucket: "bucket"}
	w.obs = landingAtProbed(t, w.store, host, id, w.now, w.enrollment)
	dst := roster.Boxes["dst"]
	fence, _ := json.Marshal(termfence.Record{V: 1, Box: "dst", Enrollment: dst.Enrollment, Cloud: dst.Cloud, State: "terminated", ObservedAt: w.now.Add(-time.Minute).Format(time.RFC3339Nano),
		Via: termfence.ViaDescribe, RequestID: "req", WrittenBy: termfence.WrittenBy{Box: "spa", Enrollment: w.enrollment["spa"]}})
	if _, err := w.store.Put(ctx, hostfence.FenceKey(dst.Enrollment), fence, ""); err != nil {
		t.Fatal(err)
	}
	created := time.Date(2026, 10, 4, 1, 0, 0, 0, time.UTC)
	state, committedAt, flipped := provision.MoveLanding, (*time.Time)(nil), w.now.Add(-90*time.Minute)
	if committed {
		at := w.now.Add(-30 * time.Minute)
		state, committedAt = provision.MoveCommitted, &at
	}
	record := provision.Record{Schema: 1, Host: host, Slug: "shop", App: "jam", Account: "bab", Region: "ie", Channel: "stable", CreatedAt: created,
		Move: &provision.MoveState{ID: id, Incarnation: w.obs.Claim.Holder.Incarnation, From: "uk", To: "ie", State: state, CommittedAt: committedAt, FlippedAt: &flipped}}
	if err := provision.CreateRecord(ctx, w.store, record); err != nil {
		t.Fatal(err)
	}
	return w
}

// worker is the converting worker: wrk, running as enrollment, in region.
func (w landingWorld) worker(enrollment, region string) hostrelocate.Worker {
	now := func() time.Time { return w.now }
	return hostrelocate.Worker{Claims: w.store, Directory: w.directory, Fences: hostfence.ClaimFenceAuthority{Directory: w.directory, Now: now},
		Discharge: func(context.Context, hostactors.Box, termfence.Record) *hostclaim.LocalDischarge { return nil },
		Self:      termfence.WrittenBy{Box: "wrk", Enrollment: enrollment}, Region: region, NewID: newClaimID, Now: now}
}

// J3: the pass converts a landing whose target box is terminated into a
// failover relocation when the move committed, through
// CommittedLandingRecords over the authoritative record; a move that has
// not committed is moves' case, and nothing is written.
func TestRelocatePassConvertsAFencedCommittedLanding(t *testing.T) {
	for _, committed := range []bool{true, false} {
		name := "uncommitted"
		if committed {
			name = "committed"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			w := newLandingWorld(t, committed, nil)
			if err := convertFencedLanding(w.worker(w.enrollment["wrk"], "ie"), w.store)(ctx, w.store, w.obs); err != nil {
				t.Fatalf("convert: %v", err)
			}
			after, err := hostclaim.Read(ctx, w.store, w.obs.Host)
			if err != nil {
				t.Fatal(err)
			}
			if !committed {
				if after.ETag != w.obs.ETag || after.Claim.Op.Kind != hostclaim.KindLanding {
					t.Fatalf("an uncommitted landing was written: %+v", after.Claim.Op)
				}
				return
			}
			c := after.Claim
			if c.Op.Kind != hostclaim.KindRelocating || c.Op.Phase != hostclaim.PhaseStarting || c.Op.Intent["source_box"] != "dst" || c.Op.Journal["conversion"] != "committed-landing" {
				t.Fatalf("not converted: %+v", c.Op)
			}
		})
	}
}

// Astra round 6, finding 4: the conversion is the worker's, under Step's
// own checks of the caller. A worker whose roster entry is another
// enrollment (revoked and re-enrolled), one that is not active, one that
// is fenced, or one enrolled outside the region it claims, is refused
// with ErrNotWorker; a worker of another region leaves the landing alone.
// None of them writes the claim, though the move committed and its target
// is fenced.
func TestRelocatePassConversionRefusesAnUnauthorizedWorker(t *testing.T) {
	type tc struct {
		name               string
		change             func(*hostactors.Roster)
		enrollment, region string
		want               error
	}
	moved := func(state, region string) func(*hostactors.Roster) {
		return func(r *hostactors.Roster) {
			b := r.Boxes["wrk"]
			if state != "" {
				b.State = state
			}
			if region != "" {
				b.Region = region
			}
			r.Boxes["wrk"] = b
		}
	}
	for _, c := range []tc{
		{name: "a revoked enrollment", enrollment: strings.Repeat("f", 32), region: "ie", want: hostrelocate.ErrNotWorker},
		{name: "a retired worker", change: moved("retired", ""), region: "ie", want: hostrelocate.ErrNotWorker},
		{name: "enrolled in another region", change: moved("", "uk"), region: "ie", want: hostrelocate.ErrNotWorker},
		{name: "a worker of another region", change: moved("", "uk"), region: "uk"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := t.Context()
			w := newLandingWorld(t, true, c.change)
			if c.enrollment == "" {
				c.enrollment = w.enrollment["wrk"]
			}
			err := convertFencedLanding(w.worker(c.enrollment, c.region), w.store)(ctx, w.store, w.obs)
			if c.want == nil && err != nil || c.want != nil && !errors.Is(err, c.want) {
				t.Fatalf("got %v, want %v", err, c.want)
			}
			after, err := hostclaim.Read(ctx, w.store, w.obs.Host)
			if err != nil {
				t.Fatal(err)
			}
			if after.ETag != w.obs.ETag || after.Claim.Op.Kind != hostclaim.KindLanding {
				t.Fatalf("an unauthorized worker wrote the claim: %+v", after.Claim.Op)
			}
		})
	}
	t.Run("a fenced worker", func(t *testing.T) {
		ctx := t.Context()
		w := newLandingWorld(t, true, nil)
		o, err := w.directory.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		wrk := o.Roster.Boxes["wrk"]
		fence, _ := json.Marshal(termfence.Record{V: 1, Box: "wrk", Enrollment: wrk.Enrollment, Cloud: wrk.Cloud, State: "terminated", ObservedAt: w.now.Add(-time.Minute).Format(time.RFC3339Nano),
			Via: termfence.ViaDescribe, RequestID: "req", WrittenBy: termfence.WrittenBy{Box: "spa", Enrollment: w.enrollment["spa"]}})
		if _, err := w.store.Put(ctx, hostfence.FenceKey(wrk.Enrollment), fence, ""); err != nil {
			t.Fatal(err)
		}
		if err := convertFencedLanding(w.worker(w.enrollment["wrk"], "ie"), w.store)(ctx, w.store, w.obs); !errors.Is(err, hostrelocate.ErrNotWorker) {
			t.Fatalf("got %v", err)
		}
		if after, err := hostclaim.Read(ctx, w.store, w.obs.Host); err != nil || after.ETag != w.obs.ETag {
			t.Fatalf("a fenced worker wrote the claim: %v", err)
		}
	})
}

// landingAtProbed is a landing claim as moves leaves it at probed: the
// move from src to dst flipped, the target's probe admitted. Its seal is a
// real one, so moves.CommitScopes reads it.
func landingAtProbed(t *testing.T, store release.Store, host, id string, now time.Time, enrollment map[string]string) hostclaim.Observed {
	t.Helper()
	ctx := t.Context()
	created := time.Date(2026, 10, 4, 1, 0, 0, 0, time.UTC)
	nh := hostclaim.NewHolder{Family: "instance", Key: provision.RecordKey("bab", "jam", host), Account: "bab", App: "jam", Host: host, Region: "ie", RecordRegion: "ie", CreatedAt: created}
	body := []byte(`{"host":"` + host + `","account":"bab","app":"jam","region":"ie","created_at":"2026-10-04T01:00:00Z"}`)
	o, err := hostclaim.Read(ctx, store, host)
	if err != nil {
		t.Fatal(err)
	}
	step := func(tr func(*hostclaim.Claim) error) {
		t.Helper()
		if o, err = hostclaim.Update(ctx, store, o, tr); err != nil {
			t.Fatal(err)
		}
	}
	seal := moves.Seal{V: moves.SealVersion, N: 7, FromDB: true, SrcCovered: true, SealedAt: now.Add(-2 * time.Hour), LeaseUntil: now.Add(-time.Hour),
		Replica: []moves.SealedObject{{Key: "moves/" + host + "/" + id + "/replica/0009/" + ltx.FormatFilename(1, 7), VersionID: "v1", Size: 100}}}
	step(hostclaim.BeginCreateOn(nh, body, "c1", "console", created, hostclaim.ExecutorSelection{Box: "src", Enrollment: enrollment["src"]}))
	step(hostclaim.CompleteCreate("c1", "src"))
	step(hostclaim.AdmitWriter(hostclaim.Admission{Box: "src", Mode: "cold", NewGeneration: "g1", Region: "ie", KeepStamp: true}))
	step(hostclaim.BeginAdmittedMove(id, "ops", "src", "dst", "ie", now.Add(-3*time.Hour), hostclaim.MoveAdmission{AppID: "app-canonical", AdmissionID: id, SourceEnrollment: enrollment["src"], TargetEnrollment: enrollment["dst"]}))
	step(hostclaim.ExecToNone(id, "src", "moves/"+host+"/"+id+"/stopped-source.json", hostclaim.JournalEvidenceSource))
	step(hostclaim.SetJournal(id, map[string]string{hostclaim.JournalSeal: seal.Encode(), hostclaim.JournalCutSession: "1"}))
	step(hostclaim.SetMovePhase(id, hostclaim.KindMoving, hostclaim.PhaseMoving, hostclaim.PhaseSealed))
	step(hostclaim.Flip(id, "dst", o.Claim.Holder.Stamp, o.Claim.Holder.Generation))
	for _, p := range [][2]string{{"checking", "parking"}, {"parking", "building"}, {"building", "published"}, {"published", "local"}, {"local", "configured"}, {"configured", "restored"}, {"restored", "probing"}, {"probing", "probed"}} {
		step(hostclaim.SetMovePhase(id, hostclaim.KindLanding, p[0], p[1]))
	}
	step(func(c *hostclaim.Claim) error {
		h := c.Holder
		h.Session++
		h.Admissions = append(h.Admissions, hostclaim.AdmissionRecord{Region: "ie", PredecessorRegion: "ie", Session: h.Session, Box: "dst", Generation: "gen-landed", Predecessor: h.Generation, Mode: "cold", Coverage: "sealed"})
		h.Generation, h.WriterBox = "gen-landed", "dst"
		return nil
	})
	return o
}
```

`internal/hostrelocate/pin_versioned_test.go` (new):

```go
package hostrelocate

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/genselect"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/lease/leasetest"
	"github.com/carlosframework/platform/internal/release"
	"github.com/superfly/ltx"
)

// Stage B Task 10's binding: the pass's StorePinner selects the database
// with genselect.Select over the region's versioned data bucket. The pin
// names exactly the versions the bucket holds for the holder's generation
// (its marker's snapshot and the level-0 file after it), the plan's MaxTXID,
// and the release the pinner's Release answers.
func TestRelocationPinnerSelectsOverTheVersionedBucket(t *testing.T) {
	ctx := context.Background()
	hdr := func(min, max uint64) []byte {
		b, err := (&ltx.Header{Version: ltx.Version, Flags: ltx.HeaderFlagNoChecksum, PageSize: 4096, MinTXID: ltx.TXID(min), MaxTXID: ltx.TXID(max)}).MarshalBinary()
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	b := leasetest.NewVersionedBucket()
	b.AddBucket("data")
	snap := pinLocation + "/g-g3/0009/" + ltx.FormatFilename(1, 40)
	snapVersion := b.Put("data", snap, hdr(1, 40))
	tail := pinLocation + "/g-g3/0000/" + ltx.FormatFilename(41, 41)
	tailVersion := b.Put("data", tail, hdr(41, 41))
	marker, _ := json.Marshal(genselect.Marker{Op: "g3", Incarnation: "inc", Host: host, Box: "src", InstalledAt: time.Date(2026, 10, 7, 8, 0, 0, 0, time.UTC),
		ManifestSHA256: strings.Repeat("a", 64), Pin: genselect.Pin{SnapshotKey: snap, SnapshotVersion: snapVersion, SnapshotTXID: 40, SnapshotCRC64: 1}})
	b.Put("data", pinLocation+"/generation.json", marker)
	claims, data := release.NewDirStore(t.TempDir()), release.NewDirStore(t.TempDir())
	putManifest(t, data, "g3", keyed(hostfiles.Manifest{V: hostfiles.ManifestVersion, Seq: 5, Entries: map[string]hostfiles.Entry{}, Platform: map[string]hostfiles.Entry{}}))
	p := StorePinner{Claims: claims, Data: data, Release: routeRelease, Bucket: "data", Region: "ie",
		SelectDB: func(ctx context.Context, r genselect.Request) (*genselect.Plan, error) {
			return genselect.Select(ctx, b, r)
		}}
	obs := pinClaim()
	obs.Claim.Holder.Incarnation = "inc"
	pin, err := p.Pin(ctx, obs, time.Date(2026, 10, 7, 9, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if pin.Generation != "g3" || pin.MaxTXID != 41 || pin.Release != "v1.4.2" || pin.FilesSeq != 5 || pin.Empty {
		t.Fatalf("pin %+v", pin)
	}
	obj, err := ReadPin(ctx, claims, pin)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, f := range obj.DB.Files {
		got[f.Key] = f.VersionID
	}
	if obj.DB.MaxTXID != 41 || got[snap] != snapVersion || got[tail] != tailVersion || len(got) != 2 {
		t.Fatalf("pinned files %v (max %d)", got, obj.DB.MaxTXID)
	}
}
```

`internal/console/regioncandidates_test.go`:

```diff
--- a/internal/console/regioncandidates_test.go
+++ b/internal/console/regioncandidates_test.go
@@ -197,7 +197,7 @@ func TestEdgesFileWithoutAnyStatusSnapshotIsIncompleteEvidence(t *testing.T) {
 	if err != nil {
 		t.Fatal(err)
 	}
-	if snap.complete() {
+	if snap.EvidenceComplete() {
 		t.Fatalf("a keyless edges file with NO status object left the evidence complete (edges %v, boxes %v)", snap.Complete, snap.BoxesComplete)
 	}
 	if c, _ := findCandidate(regionCandidates(snap, "ie", testKeyFP), "uk"); c.Eligible {
@@ -213,7 +213,7 @@ func TestEdgesFileWithoutAnyStatusSnapshotIsIncompleteEvidence(t *testing.T) {
 	if err != nil {
 		t.Fatal(err)
 	}
-	if !snap.complete() {
+	if !snap.EvidenceComplete() {
 		t.Fatalf("a stale snapshot beside its edges file made the evidence incomplete (edges %v, boxes %v); a retired box is complete evidence", snap.Complete, snap.BoxesComplete)
 	}
 	if c, _ := findCandidate(regionCandidates(snap, "ie", testKeyFP), "uk"); !c.Eligible {
```

`internal/hostrelocate/worker_bounds_test.go`:

```diff
--- a/internal/hostrelocate/worker_bounds_test.go
+++ b/internal/hostrelocate/worker_bounds_test.go
@@ -3,6 +3,7 @@ package hostrelocate
 import (
 	"context"
 	"encoding/json"
+	"errors"
 	"strings"
 	"testing"
 	"time"
@@ -127,3 +128,37 @@ func TestWorkerBoundsARefusedProbe(t *testing.T) {
 		t.Fatalf("not stuck on dst for an operator: %+v", o.Claim.Op)
 	}
 }
+
+// J3-3: a converted landing waits for an eligible target in starting, the
+// chooser's refusal returned each pass, and is stuck ReleaseDeadline after
+// its target's fence was observed, never pinned without a target.
+func TestWorkerBoundsAConversionWaitingForATarget(t *testing.T) {
+	f := newFixture(t)
+	converted := f.convertedLanding()
+	var fenced time.Time
+	for k, v := range converted.Claim.Op.Journal {
+		if strings.HasPrefix(k, "fence.") && strings.HasSuffix(k, ".observed_at") {
+			at, err := time.Parse(time.RFC3339Nano, v)
+			if err != nil {
+				t.Fatal(err)
+			}
+			fenced = at
+		}
+	}
+	if fenced.IsZero() {
+		t.Fatalf("the conversion journals no fence observation: %+v", converted.Claim.Op.Journal)
+	}
+	none := errors.New("no eligible box")
+	f.w.Choose = func(context.Context, hostclaim.Observed, []string) (hostclaim.Target, error) {
+		return hostclaim.Target{}, none
+	}
+	f.now = fenced.Add(ReleaseDeadline)
+	if o := f.worker(none); o.Claim.Op.Journal["stuck"] != "" || o.Claim.Op.Intent["target_box"] != "" {
+		t.Fatalf("stuck or named before the bound: %+v", o.Claim.Op)
+	}
+	f.now = f.now.Add(time.Second)
+	o := f.worker(nil)
+	if o.Claim.Op.Journal["stuck"] == "" || o.Claim.Op.Phase != hostclaim.PhaseStarting || o.Claim.Op.Journal["pin"] != "" {
+		t.Fatalf("not stuck for an operator: %+v", o.Claim.Op)
+	}
+}
```

- [ ] **Step 2: Run them to see them fail**

Run:

```bash
nice -n 19 go test ./internal/host/ -count=1 -run '^(TestRelocatePass|TestRelocationRuntimeFollows|TestCompletionPass|TestCommittedLanding|TestRelocationReleaseIsTheChannel|TestDischargeIsUnqualified|TestRelocationRuntimeOpens|TestRelocationBindsWith)'
nice -n 19 go test ./internal/edgesfile/ ./internal/hostrelocate/ -run 'LiveSnapshot|TestRelocationPinnerSelects|TestWorkerBoundsAConversion' -count=1
```

Expected: FAIL to compile: `undefined: RelocationRuntime`, `undefined: ReadLiveSnapshot`.

- [ ] **Step 3: The edges snapshot, shared**

The console's read moves unchanged; `edgesSnapshot.complete()` becomes `Snapshot.EvidenceComplete()`, and the console keeps its own throttle for its own diagnostic.

`internal/edgesfile/snapshot.go` (new):

```go
package edgesfile

import (
	"context"
	"encoding/json"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// The deployment-wide placement read: every box's edges file joined with
// its liveness. The console's automatic-eligibility doors and the box
// agent's relocation chooser (region HA stage B Task 10) read through it,
// so a relocation's target and a create's executor come from the same
// evidence. Moved here unchanged from the console (instancesplacement.go,
// boxchoice.go).

// PlacementView is the reader's half of the edges-file schema this
// join needs: version, box, region, and the host set. Roles are not
// consulted — a host a box names under ANY role is served there in some
// capacity, and "where is this instance" is the question, not "who is its
// write home" (that is the home map's question, internal/edge).
type PlacementView struct {
	V         int    `json:"v"`
	Box       string `json:"box"`
	EIP       string `json:"eip"`
	Region    string `json:"region"`
	Placement string `json:"placement"`
	// DataBucket is the box's CARLOS_HIBERNATE_BUCKET, verbatim
	// (internal/host/edgesfile.go writes it from that env and omits the key
	// entirely when it is unset). It carries the move lane's actual
	// coordinates, and doubles as positive hosting evidence from a writer
	// too old to publish HibernationConfigured.
	DataBucket string `json:"data_bucket"`
	// HibernationConfigured is the box's own answer to "is my hibernation
	// activator wired" (internal/host/edgesfile.go). A POINTER because
	// absent and false are different facts and the difference is the whole
	// point: absent is a writer that predates the field, whose capability is
	// UNKNOWN, while false is a box that published the field and said no.
	// Reading absence as no is what made an earlier version withdraw healthy
	// regions mid-roll — see placements.
	HibernationConfigured *bool `json:"hibernation_configured"`
	// ServesSharedPool and AcceptsInbound: POINTERS, absent = a writer
	// predating them (unknown). SecretsKeyFP: absent = no key, or a writer
	// predating it; AcceptsInbound's presence tells the two apart
	// (nearest-region spec §6.1, R9).
	ServesSharedPool *bool  `json:"serves_shared_pool"`
	AcceptsInbound   *bool  `json:"accepts_inbound"`
	SecretsKeyFP     string `json:"secrets_key_fp"`
	// Box evidence (region HA spec 1 §5.1). All absent on a writer that
	// predates it: BoxID "", Capabilities nil, Draining false, Headroom nil.
	BoxID        string   `json:"box_id"`
	Capabilities []string `json:"capabilities"`
	Draining     bool     `json:"draining"`
	Headroom     *struct {
		MemFreeMiB  int64 `json:"mem_free_mib"`
		DiskFreeMiB int64 `json:"disk_free_mib"`
		Awake       int   `json:"awake"`
	} `json:"headroom"`
	Hosts map[string]json.RawMessage `json:"hosts"`
	// The moves protocol (moves spec §11), read only by the Phase 1 move
	// door's floor check (selectMoveBoxes); Task 13 adds the writer's side.
	// MovesProtocol is the protocol the box speaks (absent: 0).
	// MovesFloorMinRelease is the published floor's min_release the box
	// has armed locally. PrevRelease is its carlos.prev's release, "none"
	// when it keeps none, and PrevAllowedFor the floor's min_release that
	// carlos.prev was judged at or above.
	MovesProtocol        int    `json:"moves_protocol"`
	MovesFloorMinRelease string `json:"moves_floor_min_release"`
	PrevRelease          string `json:"prev_release"`
	PrevAllowedFor       string `json:"prev_allowed_for"`
	// Fresh is not on the wire: ReadLiveSnapshot sets it when the
	// box's own status snapshot is still fresh (status.BoxStale). An edges
	// file is not liveness, see ReadLiveSnapshot.
	Fresh bool `json:"-"`
}

// livenessSaid throttles ReadLiveSnapshot's two diagnostics to once
// per process, the way noPointSaid does for a code with no point.
var livenessSaid sync.Map

// ReadLiveSnapshot is ReadSnapshot joined with box liveness, for
// AUTOMATIC eligibility (regionCandidates). An edges file is not evidence
// that its box is alive: nothing deletes a retired box's file, and the
// file's own Generation moves only when the file is rewritten, so a
// healthy box's is arbitrarily old (internal/edgesfile.EdgeIPs's doc
// comment has the whole argument). The status snapshot is written every
// tick, so status.BoxStale is a real liveness signal, and this is the same
// join EdgeIPs makes, over the same period.
//
// A box with no fresh snapshot, and every box when the snapshots cannot be
// loaded, is simply not Fresh. The fold then counts it for nothing, so a
// deployment whose status store is split from its deployment bucket
// (CARLOS_STATUS_BUCKET, which the console does not read) degrades to
// home-only guesses. That is safe but invisible, so both cases are said
// once: the load failure, and files found with no snapshot matching any.
// The explicit door's placements stay on the generous file-only read; a
// person asked for that region and can see it refused later.
func ReadLiveSnapshot(ctx context.Context, s release.Store, now time.Time) (Snapshot, error) {
	snap, err := ReadSnapshot(ctx, s)
	if err != nil {
		return snap, err
	}
	if len(snap.Files) == 0 {
		snap.BoxesComplete = true // nothing to be incomplete about
		return snap, nil
	}
	// Completeness is carried separately from staleness: LoadBoxesComplete
	// returns what LoadBoxes would, plus whether every listed snapshot was
	// actually read. A skipped read leaves that box's liveness UNKNOWN,
	// and unknown is never "stale".
	boxes, boxesComplete, err := status.LoadBoxesComplete(ctx, s)
	if err != nil {
		if _, said := livenessSaid.LoadOrStore("load", true); !said {
			log.Printf("edges: could not load box snapshots (%v), so no box outside the home counts for automatic region placement until they load", err)
		}
		return snap, nil
	}
	snap.BoxesComplete = boxesComplete
	// known is every box with a status object at all; live is the fresh
	// subset. The join key is the status snapshot's Label against the edges
	// file's own box field, the pair edgesfile.EdgeIPs joins on; the object
	// key names play no part.
	known, live := map[string]bool{}, map[string]bool{}
	for _, b := range boxes {
		known[b.Label] = true
		if !status.BoxStale(b, now, status.SnapshotPeriod) {
			live[b.Label] = true
		}
	}
	published := make(map[string]bool, len(snap.Files))
	joined := 0
	for i := range snap.Files {
		published[snap.Files[i].Box] = true
		snap.Files[i].Fresh = live[snap.Files[i].Box]
		if snap.Files[i].Fresh {
			joined++
		}
		// Ruling (B) reversed, re-review r2, on production evidence: every
		// box writes both objects and a retired box leaves both behind, so
		// an ABSENT snapshot is unknown liveness (incomplete evidence,
		// whole-request) and a STALE one is the retired box (not fresh,
		// counts for neither side, evidence complete).
		if !known[snap.Files[i].Box] {
			snap.BoxesComplete = false
			if _, said := livenessSaid.LoadOrStore("nostatus", true); !said {
				log.Printf("edges: box %q has an edges file under %s but no status snapshot at all, so no region outside the home is automatically eligible until it reports; said once", snap.Files[i].Box, Prefix)
			}
		}
	}
	// Ruling (A), re-review r2: a FRESH snapshot whose box has no edges
	// file is incomplete evidence, whole-request, like a failed read.
	// Reconcile admits a box without its edges file (its publication may
	// simply have failed), so a live box the fold cannot see could still
	// take the record. A stale snapshot with no file is a retired box and
	// is ignored.
	for label := range live {
		if !published[label] {
			snap.BoxesComplete = false
			if _, said := livenessSaid.LoadOrStore("unmatched", true); !said {
				log.Printf("edges: box %q has a fresh status snapshot but no edges file under %s, so no region outside the home is automatically eligible until it publishes one; said once", label, Prefix)
			}
		}
	}
	if joined == 0 {
		if _, said := livenessSaid.LoadOrStore("none", true); !said {
			log.Printf("edges: %d edges file(s) under %s but no fresh box snapshot matched any of them, so automatic region placement sees the home alone (are edges and status in different buckets? see CARLOS_STATUS_BUCKET/CARLOS_STATUS_PREFIX)", len(snap.Files), Prefix)
		}
	}
	return snap, nil
}

// Snapshot is one read of control/edges/. Complete is false when any
// listed file could not be read or parsed: positive facts about the boxes
// that WERE read still hold, but nothing may be concluded about "every
// box" (R9's NoKeyProven, codex plan-R2 1).
type Snapshot struct {
	Files    []PlacementView
	Complete bool
	// BoxesComplete: every listed status snapshot was read, and every box
	// on either side has its counterpart, so each file's Fresh is a KNOWN
	// answer. Set only by ReadLiveSnapshot; a plain ReadSnapshot
	// carries no liveness evidence at all. Unknown liveness is not stale
	// (re-review r1 hole 2, r2 rulings (A) and (B) reversed): a snapshot
	// that could not be read, a fresh snapshot with no edges file, or an
	// edges file with no snapshot at all each make the evidence incomplete.
	BoxesComplete bool
}

// EvidenceComplete is the evidence bar for AUTOMATIC non-home eligibility: every
// listed edges file read and parsed, and every listed status snapshot
// read. Short of it a failing sibling may simply be missing from the fold,
// so nothing non-home is eligible for the request (ruling, re-review r1).
func (s Snapshot) EvidenceComplete() bool { return s.Complete && s.BoxesComplete }

// ReadSnapshot REPORTS a failed listing instead of answering empty:
// the door must tell "could not read" (503, C28) from "no box publishes
// this code" (codex R2-2). A single unreadable or malformed file is
// skipped, as before, and marks the snapshot incomplete.
func ReadSnapshot(ctx context.Context, s release.Store) (Snapshot, error) {
	keys, err := s.List(ctx, Prefix)
	if err != nil {
		return Snapshot{}, err
	}
	snap := Snapshot{Complete: true}
	for _, key := range keys {
		name, ok := strings.CutPrefix(key, Prefix)
		if !ok || !strings.HasSuffix(name, ".json") || strings.Contains(name, "/") {
			continue
		}
		body, _, err := s.Get(ctx, key)
		if err != nil {
			log.Printf("edges: could not read %s for the placement join: %v", key, err)
			snap.Complete = false
			continue
		}
		var f PlacementView
		if err := json.Unmarshal(body, &f); err != nil || f.V < 1 || f.Box == "" {
			log.Printf("edges: skipping %s in the placement join: not a versioned edges file", key)
			snap.Complete = false
			continue
		}
		snap.Files = append(snap.Files, f)
	}
	return snap, nil
}

// BoxChoice is the snapshot as boxchoice's predicate reads it. Every field
// the predicate reads is carried: a dropped field would silently read as
// absent, so the console's eligibility tests run through this conversion.
func (s Snapshot) BoxChoice() boxchoice.Snapshot {
	out := boxchoice.Snapshot{Complete: s.EvidenceComplete(), Boxes: make([]boxchoice.Box, 0, len(s.Files))}
	for _, f := range s.Files {
		b := boxchoice.Box{
			Box: f.Box, BoxID: f.BoxID, EIP: f.EIP, Region: f.Region, Placement: f.Placement,
			HibernationConfigured: f.HibernationConfigured, ServesSharedPool: f.ServesSharedPool,
			AcceptsInbound: f.AcceptsInbound, SecretsKeyFP: f.SecretsKeyFP, Capabilities: f.Capabilities,
			Draining: f.Draining, Fresh: f.Fresh,
		}
		if f.Headroom != nil {
			b.Headroom = &boxchoice.Headroom{MemFreeMiB: f.Headroom.MemFreeMiB, DiskFreeMiB: f.Headroom.DiskFreeMiB, Awake: f.Headroom.Awake}
		}
		out.Boxes = append(out.Boxes, b)
	}
	return out
}

// LiveSnapshot is ReadLiveSnapshot in boxchoice's form: the read
// hostops.ExecutorChooser's Edges takes.
func LiveSnapshot(ctx context.Context, s release.Store, now time.Time) (boxchoice.Snapshot, error) {
	snap, err := ReadLiveSnapshot(ctx, s, now)
	if err != nil {
		return boxchoice.Snapshot{}, err
	}
	return snap.BoxChoice(), nil
}
```

`internal/console/instancesplacement.go`, replaced whole:

```go
package console

import (
	"context"
	"log"
	"sort"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/release"
)

// livenessSaid throttles the console's own incomplete-evidence diagnostic
// to once per process (the liveness join's are edgesfile's).
var livenessSaid sync.Map

// edgesFilePrefix is where every box publishes what it serves — one object
// per box, control/edges/<box>.json, written by internal/host's edges-file
// pass and read by every edge's home map. This is the third reader of that
// prefix (internal/edge, internal/steering) and, like them, declares its own
// view of the wire shape rather than sharing a type: the writer's schema
// grows additively and each reader names only the fields it needs.
const edgesFilePrefix = "control/edges/"

// servedBy is one box that serves a host, as the instances API reports it
// (issue #337). Region is the box's AWS region as the edges file carries it
// (e.g. "eu-west-1") — the vocabulary a consumer fleet surface already shows
// from its own IMDS read — and omitted when the file predates the field.
type servedBy struct {
	Box    string `json:"box"`
	Region string `json:"region,omitempty"`
}

// edgesFilePlacementView is the edges-file placement view, shared with
// the box agent's relocation chooser through internal/edgesfile (region HA
// stage B Task 10): one read for every automatic-eligibility caller.
type edgesFilePlacementView = edgesfile.PlacementView

// loadEdgesJoin folds every readable edges file into host → the boxes that
// serve it, box-sorted so two consoles answer identically. Best-effort in
// the same spirit as loadBoxJoin: a failed list, an unreadable object, a
// parse failure or an unversioned file each cost only the answer that object
// would have contributed — the instances themselves are the record store's
// story and must never fail to list because a placement hint is missing.
// Keys that are not <box>.json directly under the prefix are not read at
// all, the same shape filter the other readers apply.
func loadEdgesJoin(ctx context.Context, s release.Store) map[string][]servedBy {
	out := map[string][]servedBy{}
	for _, f := range readEdgesFiles(ctx, s) {
		for host := range f.Hosts {
			out[host] = append(out[host], servedBy{Box: f.Box, Region: f.Region})
		}
	}
	for host := range out {
		sort.Slice(out[host], func(i, j int) bool { return out[host][i].Box < out[host][j].Box })
	}
	return out
}

// readEdgesFiles is the shared best-effort read under both consumers:
// list, shape-filter, parse, skip anything unreadable or unversioned. A
// failed list is an empty answer, logged — the callers each degrade to
// their pre-#337/#329 behaviour rather than failing the request. It is
// readEdgesSnapshot with the listing error folded into that empty answer.
func readEdgesFiles(ctx context.Context, s release.Store) []edgesFilePlacementView {
	if s == nil {
		return nil
	}
	snap, err := readEdgesSnapshot(ctx, s)
	if err != nil {
		log.Printf("console: api instances: could not list %s for the placement join: %v", edgesFilePrefix, err)
		return nil
	}
	return snap.Files
}

// edgesSnapshot is one read of control/edges/ (edgesfile.Snapshot).
type edgesSnapshot = edgesfile.Snapshot

// readEdgesSnapshot is edgesfile.ReadSnapshot.
func readEdgesSnapshot(ctx context.Context, s release.Store) (edgesSnapshot, error) {
	return edgesfile.ReadSnapshot(ctx, s)
}

// readLiveEdgesSnapshot is edgesfile.ReadLiveSnapshot: the edges files
// joined with box liveness, for automatic eligibility.
func readLiveEdgesSnapshot(ctx context.Context, s release.Store, now time.Time) (edgesSnapshot, error) {
	return edgesfile.ReadLiveSnapshot(ctx, s, now)
}

// placementCapability is what one placement code's boxes can do, folded
// across every box publishing that code. Three separate facts, because the
// three doors that consult them are asking three different questions, and
// conflating those is how a static site came to be refused for want of an
// activator it never needed.
type placementCapability struct {
	// Reachable: some box publishing this code has a dial address. A box
	// nothing can reach is not a landing target for anything.
	Reachable bool
	// Hosting: some reachable box publishing this code has its hibernation
	// activator configured. Only a SOCKET-BACKED INSTANCE needs this — a
	// static route is served from bucket bytes by every edge, and an
	// addr-backed service proxies to a process the platform never spawns.
	Hosting bool
	// Staging: some reachable box publishing this code publishes actual
	// data-bucket COORDINATES, which is the move door's requirement and is
	// strictly stronger than Hosting. internal/host's moveTargets drops any
	// target whose file carries no data_bucket, and runMoveRound then
	// reports "target region %s publishes no data bucket yet — waiting" for
	// as long as the record lives. A door admitting such a move promises
	// something the worker refuses forever.
	Staging bool
}

// placements folds the fleet's edges files into each published placement
// code's capability (issue #329, discussion #110). The second return reports
// whether ANY file carried a placement code at all: false means the fleet
// predates the field (or the read failed) and the create gate stays DORMANT,
// accepting what it always accepted, so rolling boxes and console in either
// order is safe.
//
// The hosting question is answered PER BOX, from that box's own
// hibernation_configured field, and is never inferred across boxes. That
// distinction is what discussion #110's review paid for. An earlier version
// keyed hosting on data_bucket alone — and because an absent data_bucket is
// exactly what an OLD WRITER and a bucket-less new box both produce, it had
// to decide when silence meant "no". It decided by asking whether any OTHER
// box had spoken, so the first box in a fleet to adopt a bucket-publishing
// build withdrew every region that had not yet rolled, all of them healthy:
// minutes for an uninterrupted fleet-wide roll, hours at one box an hour,
// unbounded if a roll stalled. One writer's upgrade cannot establish another
// writer's capabilities.
//
// So each file answers only for itself, and UNKNOWN is not NO:
//
//	hibernation_configured present → that box's own answer, believed
//	absent                         → a writer predating the field: unknown,
//	                                 and it keeps the eligibility it had
//	                                 before the field existed
//
// That last line is what makes a box roll safe in either direction, and it
// is deliberately generous. A genuinely unconfigured box on an old build
// stays eligible until it rolls and says so, so a create into it can still
// strand — but that is the bug we already had, whereas refusing creates into
// regions that host perfectly well would be a new one, caused BY the fix.
//
// None of these three is a promise that a wake will SUCCEED. A box whose IAM
// role cannot reach the bucket it names, or whose CARLOS_HIBERNATE_REGION is
// wrong, publishes hibernation_configured true and fails every lease. This
// is configuration, which is all an edges file can honestly carry.
func placements(ctx context.Context, s release.Store) (caps map[string]placementCapability, published bool) {
	caps = map[string]placementCapability{}
	for _, f := range readEdgesFiles(ctx, s) {
		if f.Placement == "" {
			continue
		}
		published = true
		c := caps[f.Placement]
		// Every capability below is gated on reachability: a box with no
		// dial address contributes nothing, however well configured it is.
		// The code is still RECORDED, so an unreachable region reads as
		// known-and-unarmed rather than as absent.
		if f.EIP == "" {
			caps[f.Placement] = c
			continue
		}
		// Unknown is not no. An absent hibernation_configured with no
		// data_bucket is a writer that predates the field, and it keeps the
		// eligibility it had before the field existed.
		hosting := true
		if f.HibernationConfigured != nil {
			hosting = *f.HibernationConfigured
		}
		c.Reachable = true
		c.Hosting = c.Hosting || hosting
		c.Staging = c.Staging || f.DataBucket != ""
		caps[f.Placement] = c
	}
	return caps, published
}

// armedPlacements is the picker answer in the shape its callers have always
// taken: code -> "can take an instance right now", which is Reachable AND
// Hosting.
func armedPlacements(ctx context.Context, s release.Store) (set map[string]bool, published bool) {
	caps, published := placements(ctx, s)
	return hostingSet(caps), published
}

// hostingSet and reachableSet project a capability map onto the one axis a
// particular refusal is about, so the list a caller is handed names regions
// that would actually satisfy the bar they just failed.
func hostingSet(caps map[string]placementCapability) map[string]bool {
	set := make(map[string]bool, len(caps))
	for code, c := range caps {
		set[code] = c.Reachable && c.Hosting
	}
	return set
}

func reachableSet(caps map[string]placementCapability) map[string]bool {
	set := make(map[string]bool, len(caps))
	for code, c := range caps {
		set[code] = c.Reachable
	}
	return set
}
```

`internal/console/boxchoice.go`, replaced whole:

```go
package console

import (
	"github.com/carlosframework/platform/internal/boxchoice"
)

// The box eligibility predicate and the choice live in internal/boxchoice,
// the contract console and moves share. These names keep console's own
// vocabulary.
type (
	boxCandidate = boxchoice.Candidate
	rosterBox    = boxchoice.RosterBox
	boxLoad      = boxchoice.Load
)

// eligibleBoxes is boxchoice.Eligible on console's edges snapshot. The
// snapshot is complete only when both its files and its liveness are
// (edgesSnapshot.complete).
func eligibleBoxes(snap edgesSnapshot, roster map[string]rosterBox, placement, awsRegion, homeName, expectedFP string, lost map[string]bool) []boxCandidate {
	return boxchoice.Eligible(boxSnapshot(snap), roster, placement, awsRegion, homeName, expectedFP, lost)
}

// boxSnapshot is edgesfile.Snapshot.BoxChoice.
func boxSnapshot(snap edgesSnapshot) boxchoice.Snapshot { return snap.BoxChoice() }

// chooseBox is boxchoice.Choose.
func chooseBox(host string, cands []boxCandidate, running map[string]boxLoad, app string) (boxCandidate, bool) {
	return boxchoice.Choose(host, cands, running, app)
}
```

`internal/console/apiinstances.go`:

```diff
--- a/internal/console/apiinstances.go
+++ b/internal/console/apiinstances.go
@@ -872,7 +872,7 @@ func (s *Server) handleAPIInstanceCreate(w http.ResponseWriter, r *http.Request)
 		// (C28, the same answer as a failed listing), not C16: the region
 		// may well be fine, and a box that could not be read is the one
 		// that may not be (re-review r1). The home needs no evidence.
-		if region != "" && !snap.complete() {
+		if region != "" && !snap.EvidenceComplete() {
 			log.Printf("console: api instances create %s/%s: incomplete edges or snapshot read, region %s unconfirmed", acct.Sqid, app, region)
 			jsonError(w, http.StatusServiceUnavailable, msgAppRegionUnconfirmed(s.homeRegionOut(region)))
 			return
```

`internal/console/boxselect.go`:

```diff
--- a/internal/console/boxselect.go
+++ b/internal/console/boxselect.go
@@ -74,7 +74,7 @@ var errEdgesIncomplete = errors.New("console: the fleet's edges files could not
 // a box that stopped reporting may come back.
 func (s *Server) selectMoveBoxes(ctx context.Context, host, to, from, app string) (moveSelection, error) {
 	snap, err := s.liveEdges(ctx)
-	if err != nil || !snap.complete() {
+	if err != nil || !snap.EvidenceComplete() {
 		return moveSelection{}, errEdgesIncomplete
 	}
 	floor, err := moves.ReadFloor(ctx, s.cfg.Releases)
```

`internal/console/regiondefault.go`:

```diff
--- a/internal/console/regiondefault.go
+++ b/internal/console/regiondefault.go
@@ -78,7 +78,7 @@ func (s *Server) appDefault(ctx context.Context, acct *Account, app string) appD
 		// Nothing is stated about it, and no reason either: the placement
 		// WAS read (controller ruling PF7).
 		return v
-	case ferr != nil, stored != "" && !snap.complete():
+	case ferr != nil, stored != "" && !snap.EvidenceComplete():
 		// A failed listing, or (for a non-home region) a listing with an
 		// edges file or a box snapshot unread: the evidence is not there
 		// to say the region can take an instance, and the create door
```

`internal/console/regioncandidates.go`:

```diff
--- a/internal/console/regioncandidates.go
+++ b/internal/console/regioncandidates.go
@@ -164,7 +164,7 @@ func regionCandidates(snap edgesSnapshot, homeName, expectedFP string) []regionC
 	// failing sibling may be the box that is missing, and the keyed box
 	// that WAS read would speak for the region alone. Whole-request scope,
 	// deliberately: simpler, and stricter than per region.
-	evidence := snap.complete()
+	evidence := snap.EvidenceComplete()
 	if !evidence && len(by) > 1 {
 		if _, said := livenessSaid.LoadOrStore("incomplete", true); !said {
 			log.Printf("console: an incomplete read of the edges files or box snapshots (edges complete %v, snapshots complete %v), so no region outside the home is automatically eligible this request; said once", snap.Complete, snap.BoxesComplete)
```

- [ ] **Step 4: The worker's landing conversion and the no-target bound (J3-3, rulings 35, 78)**

`internal/hostrelocate/worker.go`:

```diff
--- a/internal/hostrelocate/worker.go
+++ b/internal/hostrelocate/worker.go
@@ -20,6 +20,7 @@ import (
 	"fmt"
 	"os"
 	"slices"
+	"strings"
 	"time"
 
 	"github.com/carlosframework/platform/internal/hostactors"
@@ -195,6 +196,55 @@ func (w Worker) fence(ctx context.Context, o hostactors.Observed, box string) (*
 	return &hostclaim.FenceRef{Enrollment: b.Enrollment, Key: key, SHA256: hex.EncodeToString(sum[:])}, f, nil
 }
 
+// ConvertLanding is J3 for one landing claim, under the same worker
+// authorization as Step (Astra round 6 finding 4): this box must be an
+// active, unfenced worker whose current roster entry is the enrollment it
+// runs as, in the region the landing lands in. A landing whose op.exec
+// box (the move's target) has a termination fence becomes a failover
+// relocation when its move committed (guard); an uncommitted one is
+// moves' case (ErrWrongState). A landing into another region, one with no
+// executor, or one whose target has no fence is left alone with nothing
+// written; a caller that is not such a worker is ErrNotWorker with nothing
+// written.
+func (w Worker) ConvertLanding(ctx context.Context, obs hostclaim.Observed, guard hostclaim.CommittedLandingGuard) (hostclaim.Observed, error) {
+	if w.Claims == nil || w.Directory.Store == nil || w.Fences == nil || w.Discharge == nil || w.NewID == nil || w.Now == nil || w.Self.Box == "" || w.Self.Enrollment == "" || w.Region == "" || guard == nil {
+		return obs, ErrUnsupported
+	}
+	o, err := w.self(ctx)
+	if err != nil {
+		return obs, err
+	}
+	if obs.Absent || obs.Claim == nil {
+		return obs, nil
+	}
+	c := obs.Claim
+	box := c.Op.Exec
+	if c.Op.Kind != hostclaim.KindLanding || c.Op.Intent["to"] != w.Region || box == "" || box == "none" {
+		return obs, nil
+	}
+	ref, record, err := w.fence(ctx, o, box)
+	if err != nil || ref == nil {
+		return obs, err
+	}
+	d := w.Discharge(ctx, o.Roster.Boxes[box], record)
+	return hostclaim.ConvertCommittedLanding(ctx, w.Claims, obs, c.Op.ID, box, *ref, w.Fences, guard, d, w.NewID)
+}
+
+// newestFenceObservation is the latest fence.<box>.observed_at the op
+// journals.
+func newestFenceObservation(c *hostclaim.Claim) (time.Time, bool) {
+	var newest time.Time
+	for k, v := range c.Op.Journal {
+		if !strings.HasPrefix(k, "fence.") || !strings.HasSuffix(k, ".observed_at") {
+			continue
+		}
+		if at, err := time.Parse(time.RFC3339Nano, v); err == nil && at.After(newest) {
+			newest = at
+		}
+	}
+	return newest, !newest.IsZero()
+}
+
 // Start writes the start CAS for req (§5.8 "The start CAS", §5.10). It
 // refuses unless the claim serves on req.Source; the roster shows the
 // starter, the target and (for a drain) the source active, unfenced and
@@ -344,6 +394,13 @@ func (w Worker) Step(ctx context.Context, host string) (hostclaim.Observed, erro
 			// as an initial failover's target does.
 			next, err := w.next(ctx, obs)
 			if err != nil {
+				// J3-3: bounded. A converted landing with no eligible
+				// target is stuck ReleaseDeadline after its target's
+				// fence was observed; before that the chooser's refusal
+				// is returned and the pass alerts once.
+				if at, ok := newestFenceObservation(c); ok && w.Now().Sub(at) > ReleaseDeadline {
+					return w.update(ctx, obs, hostclaim.MarkStuck(id, fmt.Sprintf("no eligible box for the converted landing after %s: %v", ReleaseDeadline, err)))
+				}
 				return obs, err
 			}
 			return w.update(ctx, obs, hostclaim.NameTarget(id, next))
```

- [ ] **Step 5: The runtime and the pass**

`internal/host/relocatepass.go` (new):

```go
package host

import (
	"context"
	"crypto/ecdh"
	"crypto/ed25519"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/boxvolumes"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/genselect"
	"github.com/carlosframework/platform/internal/hostactors"
	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostfence"
	"github.com/carlosframework/platform/internal/hostfloor"
	"github.com/carlosframework/platform/internal/hostops"
	"github.com/carlosframework/platform/internal/hostrelocate"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/termfence"
)

// RelocationRuntime is one agent's relocation: its worker, participant and
// effects, built once the claim assembly is bound. It replays relocations;
// it starts none (Worker.Start is the operator's and the placer's, not
// this pass's).
type RelocationRuntime struct {
	Worker      relocationStepper
	Participant relocationStepper
	Box         string // this box: its alerts, and the completions it finishes
	// Convert is J3 for a landing claim (convertFencedLanding); Finish is
	// RelocationEffects.Finish for a completion this box has not yet
	// marked discharged (ruling 80).
	Convert func(context.Context, release.Store, hostclaim.Observed) error
	Finish  func(ctx context.Context, host, op string) error
	// Hosts, when set, is the hosts a pass reads instead of every claim
	// in the bucket: the completion-only runtime's (ruling 82) are this
	// box's own registry rows, since a completion this box can finish
	// always has its row here.
	Hosts   func() ([]string, error)
	DataDir string   // the managed data root: relocate/ journals (N9)
	alerted sync.Map // host\x00cause: one alert per host and cause (rulings 35, 36)
}

// relocationStepper is hostrelocate.Worker's and Participant's Step.
type relocationStepper interface {
	Step(context.Context, string) (hostclaim.Observed, error)
}

// relocationStores is rulings 50 and 51: the data bucket as a release.Store
// of its own (production's lease.VersionedStore is not one), and the AWS
// signing region kept apart from the logical placement region.
type relocationStores struct {
	Files       release.Store
	Versions    lease.VersionedStore
	Bucket      string
	Region      string // logical: genselect, pins, the worker, the chooser
	LeaseRegion string // AWS: lease.Acquire, lease.NewVersionedS3
}

func openRelocationStores(ctx context.Context, self hostactors.Box, dataBucket string, files func(context.Context, string) (release.Store, error), versioned func(context.Context, string, string) (lease.VersionedStore, error)) (relocationStores, error) {
	if dataBucket == "" || self.Region == "" || self.Cloud.Region == "" || files == nil || versioned == nil {
		return relocationStores{}, hostwrite.ErrUnavailable
	}
	f, err := files(ctx, dataBucket)
	if err != nil {
		return relocationStores{}, err
	}
	v, err := versioned(ctx, dataBucket, self.Cloud.Region)
	if err != nil {
		return relocationStores{}, err
	}
	return relocationStores{Files: f, Versions: v, Bucket: dataBucket, Region: self.Region, LeaseRegion: self.Cloud.Region}, nil
}

// relocationLeases is the worker's lease provider (ruling 51): the replica
// lease on a holder's location, signed for the cloud region.
func relocationLeases(s relocationStores) func(context.Context, string) (hostrelocate.Lease, error) {
	return func(ctx context.Context, location string) (hostrelocate.Lease, error) {
		held, err := lease.Acquire(ctx, s.Bucket, location, s.LeaseRegion)
		if err != nil {
			return nil, err
		}
		return held, nil
	}
}

// relocationAssemblyConfig fills Task 8a's config from the bound assembly,
// the stores and main's participation discharge.
func relocationAssemblyConfig(a *ClaimAssembly, providers ClaimProviders, s relocationStores, reg *registry.Registry, act RelocationActivator, d hostactors.Directory, optDir string, discharge func(context.Context, hostclaim.Observed) error) (RelocationAssemblyConfig, error) {
	src, ok := providers.Selector.(hostbox.WorkSource)
	if !ok || a == nil || reg == nil || act == nil || discharge == nil || optDir == "" || a.Guard.DataDir == "" {
		return RelocationAssemblyConfig{}, hostwrite.ErrUnavailable
	}
	dd := a.Guard.DataDir
	return RelocationAssemblyConfig{Directory: d, Data: s.Files, Versions: s.Versions, Bucket: s.Bucket, Region: s.Region, LeaseRegion: s.LeaseRegion,
		Registry: reg, DataDir: dd, OptDir: optDir, WorkDir: filepath.Join(dd, "relocate", "build"), ReleaseDir: filepath.Join(dd, "relocate", "release"),
		Activator: act, Source: src, Discharge: discharge, Now: time.Now}, nil
}

// channelRelease is ruling 30: the host's channel pointer in the control
// bucket, by the holder's account and app and the record's channel.
func channelRelease(store release.Store, pub ed25519.PublicKey) func(context.Context, string) (string, error) {
	return func(ctx context.Context, host string) (string, error) {
		obs, err := hostclaim.Read(ctx, store, host)
		if err != nil || obs.Absent || obs.Claim.Holder == nil {
			return "", errors.Join(err, hostrelocate.ErrRefused)
		}
		rec, err := provision.GetRecord(ctx, store, obs.Claim.Holder.Account, obs.Claim.Holder.App, host)
		if err != nil {
			return "", err
		}
		p, err := release.Channel(ctx, store, pub, obs.Claim.Holder.Account, obs.Claim.Holder.App, rec.Channel)
		if err != nil {
			return "", err
		}
		return p.Version, nil
	}
}

// volumeDischarge is ruling 3 with enrolled_at in the roster: unqualified
// without it.
func volumeDischarge(store release.Store) func(context.Context, hostactors.Box, termfence.Record) *hostclaim.LocalDischarge {
	return func(ctx context.Context, b hostactors.Box, f termfence.Record) *hostclaim.LocalDischarge {
		if b.EnrolledAt.IsZero() {
			return &hostclaim.LocalDischarge{Reason: "the roster records no enrollment time"}
		}
		at, err := time.Parse(time.RFC3339Nano, f.ObservedAt)
		if err != nil {
			return &hostclaim.LocalDischarge{Reason: err.Error()}
		}
		records, err := boxvolumes.List(ctx, store, b.Enrollment)
		if err != nil {
			return &hostclaim.LocalDischarge{Reason: err.Error()}
		}
		v := boxvolumes.Discharge(records, boxvolumes.Entry{Box: b.BoxID, Enrollment: b.Enrollment, Cloud: b.Cloud}, b.EnrolledAt, at)
		return &hostclaim.LocalDischarge{Qualified: v.Discharge, Reason: v.Reason}
	}
}

// relocationRelocatable is Worker.Relocatable over relocationRecord (K24):
// only a hibernating, path-deriving instance record that mints nested
// relocates (ruling 45).
func relocationRelocatable(dataDir string, store release.Store) func(context.Context, hostclaim.Observed) error {
	return func(ctx context.Context, obs hostclaim.Observed) error {
		_, err := relocationRecord(ctx, dataDir, store, obs)
		return err
	}
}

// errRelocationNotStarted is the pass's answer to Worker.Start's two
// providers: this runtime replays relocations and never starts one. The
// app admission and the census are the starter's (the operator's carlos
// ops host relocate and spec 3's placer), with their own bindings.
var errRelocationNotStarted = errors.New("host: the relocation pass starts no relocation")

type relocationStartRefused struct{}

func (relocationStartRefused) Register(context.Context, hostclaim.Observed, hostrelocate.Owner, string) (string, error) {
	return "", errRelocationNotStarted
}

func (relocationStartRefused) Recheck(context.Context, string) error { return errRelocationNotStarted }

// relocationRuntimeInputs is what NewRelocationRuntime binds beyond the
// claim's own: the box's enrollment, the release key, the bucket
// constructors (production's S3; tests' fakes).
type relocationRuntimeInputs struct {
	Enrollment hostfloor.Enrollment
	Pub        ed25519.PublicKey
	Files      func(context.Context, string) (release.Store, error)
	Versioned  func(context.Context, string, string) (lease.VersionedStore, error)
	OptDir     string
}

// productionRelocationRuntimeInputs reads the box's enrollment and the
// release key, and opens the data bucket with release.NewS3Store and
// lease.NewVersionedS3.
func productionRelocationRuntimeInputs(getenv func(string) string, optDir string) (relocationRuntimeInputs, error) {
	pub, err := release.ParsePublicKey(getenv("CARLOS_RELEASE_PUBKEY"), "CARLOS_RELEASE_PUBKEY")
	if err != nil {
		return relocationRuntimeInputs{}, err
	}
	enrollment, err := hostfloor.ReadEnrollment("/etc/carlos/host-actor.json")
	if err != nil {
		return relocationRuntimeInputs{}, err
	}
	return relocationRuntimeInputs{Enrollment: enrollment, Pub: pub, OptDir: optDir,
		Files: func(ctx context.Context, bucket string) (release.Store, error) {
			s, err := release.NewS3Store(ctx, bucket)
			if err != nil {
				return nil, err
			}
			return s, nil
		},
		Versioned: func(ctx context.Context, bucket, region string) (lease.VersionedStore, error) {
			return lease.NewVersionedS3(ctx, map[string]string{bucket: region})
		}}, nil
}

// NewRelocationRuntime builds the agent's relocation runtime from the bound
// claim assembly. It returns (nil, nil) unless CARLOS_HOST_CLAIM is on.
// With CARLOS_REGION_HA off, or the relocation owners not bound into the
// wake's dispatcher (ruling 53: they need moves' C8 provider), it is the
// completion-only runtime (ruling 82): a relocation that already completed
// on this box is still finished. Only with both on and the owners bound is
// it the full pass.
func NewRelocationRuntime(ctx context.Context, getenv func(string) string, store release.Store, local *productionClaimLocal, providers ClaimProviders, reg *registry.Registry, act RelocationActivator, in relocationRuntimeInputs) (*RelocationRuntime, error) {
	if !hostwrite.Enabled(getenv) || local == nil {
		return nil, nil
	}
	if !regionHAEnabled(getenv) {
		return newCompletionRuntime(local, reg, act)
	}
	a := local.boundAssembly()
	if a == nil {
		return nil, hostwrite.ErrUnavailable
	}
	if d, ok := wakeDispatch(a); !ok || d.Relocation == nil {
		return newCompletionRuntime(local, reg, act)
	}
	if a.RetirementAuthority == nil || store == nil || reg == nil || act == nil || len(in.Pub) != ed25519.PublicKeySize || in.Enrollment.Box == "" {
		return nil, hostwrite.ErrUnavailable
	}
	d := a.RetirementAuthority.Directory
	roster, err := d.Read(ctx)
	if err != nil {
		return nil, err
	}
	self, ok := roster.Roster.Boxes[in.Enrollment.Box]
	if !ok || self.Enrollment != in.Enrollment.Enrollment {
		return nil, hostbox.ErrChanged
	}
	stores, err := openRelocationStores(ctx, self, getenv("CARLOS_HIBERNATE_BUCKET"), in.Files, in.Versioned)
	if err != nil {
		return nil, err
	}
	cfg, err := relocationAssemblyConfig(a, providers, stores, reg, act, d, in.OptDir, local.DischargeCompleted)
	if err != nil {
		return nil, err
	}
	if raw := getenv("CARLOS_SECRETS_KEY"); raw != "" {
		var key *ecdh.PrivateKey
		if key, err = appconfig.ParsePrivateKey(raw, "CARLOS_SECRETS_KEY"); err != nil {
			return nil, err
		}
		cfg.SecretsKey = key
	}
	effects := a.RelocationEffects(cfg, local.Acknowledged)
	chooser := hostrelocate.RegionChooser{Records: store, Namespace: self.Namespace, Region: stores.Region,
		Executors: hostops.ExecutorChooser{Directory: d, Namespace: self.Namespace, Pool: self.Pool, HomeName: stores.Region, Now: time.Now,
			Edges: func(ctx context.Context) (boxchoice.Snapshot, error) {
				return edgesfile.LiveSnapshot(ctx, store, time.Now())
			},
			Loads: func(ctx context.Context) (map[string]boxchoice.Load, error) { return hostops.ClaimLoads(ctx, store) },
			// The fingerprint this box's own edges file publishes: a target
			// must hold the same secrets key to render the held config.
			SecretsKeyFP: edgesFileSecretsFP(getenv)}}
	worker := hostrelocate.Worker{Claims: store, Directory: d,
		Fences:    hostfence.ClaimFenceAuthority{Directory: d, Now: time.Now},
		Releases:  StopReceiptReleases{Receipts: RelocationReleaseReceipts{Store: store, Directory: d}},
		Admission: relocationStartRefused{},
		Census:    func(context.Context, string, []string) error { return errRelocationNotStarted },
		Choose:    chooser.Choose, Eligible: chooser.Eligible,
		Relocatable: relocationRelocatable(cfg.DataDir, store),
		Leases:      relocationLeases(stores),
		Pins: hostrelocate.StorePinner{Claims: store, Data: stores.Files, Bucket: stores.Bucket, Region: stores.Region,
			SelectDB: func(ctx context.Context, r genselect.Request) (*genselect.Plan, error) {
				return genselect.Select(ctx, stores.Versions, r)
			},
			Release: channelRelease(store, in.Pub)},
		Prepared:  PreparedFromInstallManifest{Claims: store, Files: stores.Files, Data: stores.Versions, Bucket: stores.Bucket},
		Discharge: volumeDischarge(store),
		Notify:    func(ctx context.Context) { _ = release.BumpSerial(ctx, store, time.Now()) },
		Self:      termfence.WrittenBy{Box: in.Enrollment.Box, Enrollment: in.Enrollment.Enrollment},
		Region:    stores.Region, Controller: newClaimID(), NewID: newClaimID, Now: time.Now}
	participant := hostrelocate.Participant{Claims: store, Box: in.Enrollment.Box, Enrollment: in.Enrollment.Enrollment, Effects: effects, Now: time.Now}
	return &RelocationRuntime{Worker: worker, Participant: participant, Box: in.Enrollment.Box, Convert: convertFencedLanding(worker, store), Finish: effects.Finish, DataDir: cfg.DataDir}, nil
}

// newCompletionRuntime is ruling 82: the smallest runtime that finishes a
// relocation already completed on this box (discharge, hold release,
// owned-fence lift, mark; relocationReleaseHold) and does nothing else. It
// steps no relocation, converts no landing and starts nothing, and it
// reads only the claims of this box's own registry rows, so a box that
// never completed a relocation reads its own hosts' claims and writes
// nothing.
func newCompletionRuntime(local *productionClaimLocal, reg *registry.Registry, act RelocationActivator) (*RelocationRuntime, error) {
	a := local.boundAssembly()
	if a == nil || reg == nil || act == nil || a.Guard.DataDir == "" {
		return nil, hostwrite.ErrUnavailable
	}
	cfg := RelocationAssemblyConfig{Registry: reg, Activator: act, DataDir: a.Guard.DataDir, Discharge: local.DischargeCompleted, Now: time.Now}
	hosts := func() ([]string, error) {
		rows, err := reg.List()
		if err != nil {
			return nil, err
		}
		out := make([]string, 0, len(rows))
		for _, row := range rows {
			out = append(out, row.Host)
		}
		return out, nil
	}
	return &RelocationRuntime{Finish: a.relocationReleaseHold(cfg), Hosts: hosts, DataDir: a.Guard.DataDir}, nil
}

// wakeDispatch is the wake's owner dispatcher, as Build bound it.
func wakeDispatch(a *ClaimAssembly) (ClaimOwnerDispatch, bool) {
	if a == nil || a.Wake == nil {
		return ClaimOwnerDispatch{}, false
	}
	d, ok := a.Wake.Inputs.(ClaimOwnerDispatch)
	return d, ok
}

// Run is one pass every 30 seconds and on a control serial change, each
// bounded at two minutes.
func (r *RelocationRuntime) Run(ctx context.Context, store release.Store, serial <-chan struct{}) {
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		pass, cancel := context.WithTimeout(ctx, 2*time.Minute)
		r.once(pass, store)
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-serial:
		}
	}
}

// once is one pass. Per host, in this order, so a passed probe completes
// in one pass (ruling 49): the participant (its probe stop), the worker
// (the serving CAS), then the completion this box has not yet finished,
// found from the claim's record (ruling 80). A landing whose target is
// fenced is converted when its move committed (J3).
func (r *RelocationRuntime) once(ctx context.Context, store release.Store) {
	hosts, err := r.hosts(ctx, store)
	if err != nil {
		log.Printf("relocate: list hosts: %v", err)
		return
	}
	for _, host := range hosts {
		obs, err := hostclaim.Read(ctx, store, host)
		if err != nil || obs.Absent {
			continue
		}
		switch obs.Claim.Op.Kind {
		case hostclaim.KindLanding:
			if r.Convert != nil {
				if err := r.Convert(ctx, store, obs); err != nil {
					r.alert(host, "convert", err)
				}
			}
		case hostclaim.KindRelocating:
			if r.Participant != nil {
				if _, err := r.Participant.Step(ctx, host); err != nil && !errors.Is(err, hostrelocate.ErrNotYet) {
					r.alert(host, r.Box, err)
				}
			}
			if r.Worker != nil {
				if _, err := r.Worker.Step(ctx, host); err != nil && !errors.Is(err, hostrelocate.ErrNotYet) {
					r.alert(host, "worker", err)
				}
			}
		}
		r.finishCompletion(ctx, store, host)
	}
	// Ruling 61: journals of operations that are over go, once per pass.
	if r.DataDir != "" {
		if err := sweepRelocationJournals(ctx, r.DataDir, store); err != nil {
			log.Printf("relocate: sweep journals: %v", err)
		}
	}
}

// hosts is every claim in the bucket, or Hosts when it is set.
func (r *RelocationRuntime) hosts(ctx context.Context, store release.Store) ([]string, error) {
	if r.Hosts != nil {
		return r.Hosts()
	}
	keys, err := store.List(ctx, "control/hosts/")
	if err != nil {
		return nil, err
	}
	var out []string
	for _, key := range keys {
		host, ok := strings.CutSuffix(strings.TrimPrefix(key, "control/hosts/"), ".json")
		if ok && !strings.Contains(host, "/") {
			out = append(out, host)
		}
	}
	return out, nil
}

// finishCompletion is ruling 80: a serving claim whose completed
// relocation names this box and is not yet marked discharged is handed to
// Finish (the hold release, relocationReleaseHold) on every pass, read
// afresh after this pass's steps so a serving CAS made just now is
// finished in the same pass. The work is found from the claim's record,
// never from the row: a row already released, a lift that never ran or a
// mark whose CAS failed is retried until the mark is written.
func (r *RelocationRuntime) finishCompletion(ctx context.Context, store release.Store, host string) {
	if r.Finish == nil {
		return
	}
	obs, err := hostclaim.Read(ctx, store, host)
	if err != nil || obs.Absent {
		return
	}
	done, ok := hostclaim.ReadCompletedRelocation(obs.Claim)
	if !ok || done.Discharged || (r.Box != "" && done.Stop.Box != r.Box) {
		// The completion-only runtime has no roster read and so no Box;
		// Finish checks the claim serves on this box before anything.
		return
	}
	if err := r.Finish(ctx, host, done.Op); err != nil {
		r.alert(host, "finish", err)
	}
}

// convertFencedLanding is J3 through the worker's own authorization
// (hostrelocate.Worker.ConvertLanding): a landing whose op.exec box has a
// termination fence becomes a failover relocation when its move committed
// (CommittedLandingRecords). An uncommitted one is moves' case and answers
// nil (ErrWrongState); any other refusal, a caller that is not an active
// worker of the landing's region included, is returned for the pass to
// alert once.
func convertFencedLanding(w hostrelocate.Worker, store release.Store) func(context.Context, release.Store, hostclaim.Observed) error {
	return func(ctx context.Context, _ release.Store, obs hostclaim.Observed) error {
		_, err := w.ConvertLanding(ctx, obs, CommittedLandingRecords{Records: MovesRecordsFrom(store)})
		if errors.Is(err, hostclaim.ErrWrongState) {
			return nil
		}
		return err
	}
}

func (r *RelocationRuntime) alert(host, who string, err error) {
	if _, said := r.alerted.LoadOrStore(host+"\x00"+err.Error(), struct{}{}); !said {
		log.Printf("relocate %s: %s: %v", host, who, err)
	}
}

// registerRelocationSource registers region HA's owner source with the
// roster directory the claim's own owners read (claimproduction.go).
func registerRelocationSource(claimCtx context.Context, dataDir string) error {
	store := claimStore(claimCtx)
	pub, err := release.ParsePublicKey(os.Getenv("CARLOS_RELEASE_PUBKEY"), "CARLOS_RELEASE_PUBKEY")
	if err != nil || store == nil {
		return errors.Join(hostwrite.ErrUnavailable, err)
	}
	return RegisterProductionClaimRelocationSource(&RelocationSource{DataDir: dataDir,
		Directory: hostactors.Directory{Store: store, PublicKey: pub, Bucket: os.Getenv("CARLOS_DEPLOYMENT_BUCKET")},
		FilesStore: func(ctx context.Context, bucket string) (release.Store, error) {
			s, err := release.NewS3Store(ctx, bucket)
			if err != nil {
				return nil, err
			}
			return s, nil
		}})
}

// startRelocationPass builds the relocation runtime from the claim entry's
// assembly and starts its loop. With claim mode on it always starts one:
// the full pass with region HA on and the owners bound, otherwise the
// completion-only pass (ruling 82). Nil with claim mode off, with no
// activator, or when not even the completion pass can be built (logged).
func startRelocationPass(agentCtx, claimCtx context.Context, claims *ClaimWiring, reg *registry.Registry, svc *activator.Service) *RelocationRuntime {
	getenv := claimEntryEnv(claimCtx)
	if !hostwrite.Enabled(getenv) || claims == nil || svc == nil {
		return nil
	}
	entry, _ := claimCtx.Value(claimEntryKey{}).(claimEntry)
	if entry.Assembly == nil {
		return nil
	}
	local, ok := entry.Assembly.Local.(*productionClaimLocal)
	if !ok {
		log.Printf("agent: region HA: relocation pass not started: the assembly has no production participation owner")
		return nil
	}
	var runtime *RelocationRuntime
	var err error
	if regionHAEnabled(getenv) {
		var in relocationRuntimeInputs
		if in, err = productionRelocationRuntimeInputs(os.Getenv, release.OptDir()); err == nil {
			runtime, err = NewRelocationRuntime(agentCtx, getenv, entry.Store, local, claims.Providers, reg, svc, in)
		}
		if err != nil {
			log.Printf("agent: region HA: relocation pass not started, finishing completions only: %v", err)
		}
	}
	if runtime == nil {
		// Ruling 82: with claim mode on, a relocation that completed here
		// is finished whatever CARLOS_REGION_HA says.
		if runtime, err = newCompletionRuntime(local, reg, svc); err != nil {
			log.Printf("agent: relocation completion pass not started: %v", err)
			return nil
		}
	}
	go runtime.Run(agentCtx, entry.Store, nil)
	return runtime
}
```

`internal/host/relocationlanding.go` (new):

```go
package host

import (
	"context"

	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/provision"
)

// CommittedLandingRecords is hostclaim.CommittedLandingGuard over the
// authoritative instance record: the move named by the claim's op has
// committed for this incarnation (provision.MoveCommitted, no rollback),
// and the regions and park scopes are the commit's (moves.CommitScopes).
type CommittedLandingRecords struct{ Records MovesRecordReader }

var _ hostclaim.CommittedLandingGuard = CommittedLandingRecords{}

func (g CommittedLandingRecords) CheckLandingCommitted(ctx context.Context, o hostclaim.Observed, opID string) (hostclaim.CommittedLanding, error) {
	c := o.Claim
	if g.Records == nil || c == nil || c.Holder == nil || c.Op.ID != opID {
		return hostclaim.CommittedLanding{}, hostclaim.ErrWrongState
	}
	rec, err := g.Records(ctx, c.Holder.Account, c.Holder.App, o.Host)
	if err != nil {
		return hostclaim.CommittedLanding{}, err
	}
	if rec == nil || rec.Move == nil {
		return hostclaim.CommittedLanding{}, hostclaim.ErrWrongState
	}
	m := rec.Move
	if m.ID != opID || m.Incarnation != c.Holder.Incarnation || m.State != provision.MoveCommitted || m.Rollback != nil || m.CommittedAt == nil {
		return hostclaim.CommittedLanding{}, hostclaim.ErrWrongState
	}
	source, staging, err := moves.CommitScopes(c, m.FlippedAt)
	if err != nil {
		return hostclaim.CommittedLanding{}, err
	}
	return hostclaim.CommittedLanding{FromRegion: m.From, ToRegion: m.To, SourceScope: source, StagingScope: staging}, nil
}
```

`internal/host/claimparticipation_relocation.go`:

```diff
--- a/internal/host/claimparticipation_relocation.go
+++ b/internal/host/claimparticipation_relocation.go
@@ -44,6 +44,15 @@ func (p *productionClaimLocal) Acknowledged(ctx context.Context, o hostclaim.Obs
 	return slot.Controller.Ready(ctx)
 }
 
+// boundAssembly is the assembly Build bound this owner to: the copy whose
+// reconcile adapter, census and guard reader Build configured. Nil before
+// Build. N1's second accessor.
+func (p *productionClaimLocal) boundAssembly() *ClaimAssembly {
+	p.mu.Lock()
+	defer p.mu.Unlock()
+	return p.assembly
+}
+
 // DischargeCompleted is ruling 66's gate before a completed relocation's
 // hold is released: main's own Prepare for the serving observation, which
 // closes the participation slot (its cleanup is C10's discharge, first)
```

- [ ] **Step 6: N5, the agent and the console**

`internal/host/claimrelocation.go`:

```diff
--- a/internal/host/claimrelocation.go
+++ b/internal/host/claimrelocation.go
@@ -53,6 +53,11 @@ func openClaimRelocationOwners(ctx context.Context, getenv func(string) string,
 	if source == nil || getenv == nil || !regionHAEnabled(getenv) {
 		return nil, nil
 	}
+	// N5: region HA's source gets main's own serving launch, markers and
+	// C8 provider, inside the region HA gate, before it opens.
+	if s, ok := source.(*RelocationSource); ok {
+		s.SetServingSources(out.Serving)
+	}
 	owners, refusals, err := source.Open(ctx, store, data, actor)
 	if err != nil {
 		return nil, err
```

`internal/host/agent.go`:

```diff
--- a/internal/host/agent.go
+++ b/internal/host/agent.go
@@ -276,6 +276,21 @@ func runAgent(args []string, buildClaims ClaimFactory) {
 		log.Fatalf("agent: %v", err)
 	}
 	claimCtx = withClaimRuntimeResources(claimCtx, ClaimRuntimeResources{Mode: "agent", Registry: reg, Manager: cgm, DataDir: dd, OptDir: release.OptDir(), UnitsDir: "/etc/systemd/system"})
+	if hostwrite.Enabled(claimEntryEnv(claimCtx)) {
+		// Region HA (stage B Task 10): with CARLOS_REGION_HA on, the
+		// relocation owner source is registered before the claim's owners
+		// open. In claim mode the assembly is opened here, as the claim
+		// factory would open it, so the relocation pass, or with region HA
+		// off the completion pass (ruling 82), binds to the same one.
+		if regionHAEnabled(claimEntryEnv(claimCtx)) {
+			if err := registerRelocationSource(claimCtx, dd); err != nil {
+				log.Fatalf("agent: region HA: %v", err)
+			}
+		}
+		if claimCtx, err = ensureProductionClaimAssembly(claimCtx); err != nil {
+			log.Fatalf("agent: host claims: %v", err)
+		}
+	}
 	claims, err := newClaimWiring(claimCtx, claimEntryEnv(claimCtx), buildClaims)
 	if err != nil {
 		log.Fatalf("agent: host claims: %v", err)
@@ -590,6 +605,9 @@ func runAgent(args []string, buildClaims ClaimFactory) {
 		}
 	}()
 
+	if relocation := startRelocationPass(agentCtx, claimCtx, claims, reg, svc); relocation != nil {
+		log.Printf("agent: relocation pass started (completions only: %v)", relocation.Worker == nil)
+	}
 	go adoptLoop(reg, svc, sd, claims.Writes)
 	go fastConvergeLoop(reg, svc, sd, claims.Writes, serialClaims, claims.Providers.Provision)
 	if logSink != nil {
```

`internal/console/claim_runtime.go`:

```diff
--- a/internal/console/claim_runtime.go
+++ b/internal/console/claim_runtime.go
@@ -70,6 +70,9 @@ func (s *Server) ConfigureClaimRuntime(ctx context.Context) error {
 	}
 	a := &hostops.ProductionAuthority{Store: data, Control: control, Directory: d, Now: time.Now, ConsoleID: s.cfg.HostConsoleID, Enrollment: self.Enrollment, Namespace: self.Namespaces[0], Signer: release.RootSigner(s.cfg.Key)}
 	a.Backfill = &hostops.Backfill{Store: data, Directory: d}
+	// Region HA §5.2 (L8): create's executor from the chooser, only with
+	// Config.RegionHA on; nil keeps today's create path.
+	a.Executors = s.executorChooser(d)
 	a.Evidence = hostactors.ExactEvidence{PublicKey: s.cfg.ReleasePub, Store: data, Boxes: d.PrivateBoxReport, Self: s.localHostReport}
 	c := hostops.Controller{Store: data, Control: control, Authority: a, Now: time.Now, NewID: claimOperationID}
 	owner := hostops.RegistrationOwner{Console: s.cfg.HostConsoleID, Enrollment: self.Enrollment, Controller: claimOperationID()}
```

- [ ] **Step 7: Run the tests**

Run:

```bash
nice -n 19 go test ./internal/hostrelocate/ ./internal/edgesfile/ -count=1
nice -n 19 go test ./internal/console/ -run 'Edges|Eligib|Placement|Region|Candidate|BoxSelect|Executor|LiveEdges|CreateDoor|ClaimRuntime' -count=1
TMPDIR=$(mktemp -d /tmp/k.XXXX) nice -n 19 go test ./internal/host/ -count=1 -run '^(TestRelocat|TestRoot|TestCompletionPass|TestCommittedLanding|TestDischargeIsUnqualified|TestPrepared|TestNoRelocation|TestRelease|TestEnsureLocal|TestVerifyReceipt|TestCensus|TestClaimCensus|TestPlan9|TestPlan11|TestClaimLaunch|TestProductionClaimLaunch|TestMovesProbeOwners|TestClaimHandover|TestCold)'
```

Expected: PASS. Run outside the sandbox (the `TestPlan9`/`TestPlan11` regressions listen on unix sockets), with `TMPDIR=$(mktemp -d /tmp/k.XXXX)`, removed afterwards.

- [ ] **Step 8: Commit**

```bash
git add internal/console/claim_runtime_chooser_test.go internal/edgesfile/snapshot.go internal/edgesfile/snapshot_test.go internal/host/relocatepass.go internal/host/relocatepass_test.go internal/host/relocationfinish_unix_test.go internal/host/relocationlanding.go internal/host/relocationlanding_test.go internal/hostrelocate/pin_versioned_test.go internal/console/apiinstances.go internal/console/boxchoice.go internal/console/boxselect.go internal/console/claim_runtime.go internal/console/instancesplacement.go internal/console/regioncandidates.go internal/console/regioncandidates_test.go internal/console/regiondefault.go internal/host/agent.go internal/host/claimparticipation_relocation.go internal/host/claimrelocation.go internal/hostrelocate/worker.go internal/hostrelocate/worker_bounds_test.go
git commit -m "host: with the claim and region HA on and moves' files provider bound, every box replays its region's relocations one pass per host and converts a fenced committed landing; edgesfile: the live placement read the console and the pass share

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

- [ ] **Step 9: The rollout checklist** (not code; recorded in the plan and in the handoff)

**Rev 5.4 (Task 10 fix round 1, review I1): the activation record.** This is the whole list of what must be true before relocation is switched on anywhere: the gate table first, every ask, dependency and task named with its owner and its status, then the dev-box checks in order. The "After this plan" row "Switching relocation on anywhere" points here. Status is as of 2026-10-12 (branch tip at this commit); a gate is open until its status says otherwise.

**Gates.**

| Gate | What must be true | Owner | Status | Until then |
|---|---|---|---|---|
| **C1** | A discharge for a fenced or stuck source's `relocation-release`, and release authority for a `probe-failed` target | claim session (#236) | Asked; open | **Drains (`drain`, `rebalance`) stay off.** Failover is unaffected (ruling 33). |
| **C4** | `PredecessorCertified` accepted as the relocation release's certification | claim session (#236) | Asked; open (`hostbox.Writer.Admit` refuses `PredecessorCertified` today) | **Drains stay off** (Task 8d ruling): a drain cannot open P. |
| **C6** | A kind-scoped CC9 discharge for an excluded target | claim session (#236) | Asked; open | Ruling 63's two safe outcomes; checked on dev (item 11). Not a switch-on gate. |
| ~~C7~~ | ~~Re-labelled handover~~ | claim | **Withdrawn** (rev 3, ruling 56): root's `ColdHandover.Run` takes the probe's receipt (N6) | none |
| **C9** | The claim's `Policy` admits the install's three actions | claim session (#236) | Asked; open | `relocationInstallPolicy` (ruling 46). Not a switch-on gate. |
| **C10** | The CC9 discharge of a relocation participation by its binding and completed probe evidence | claim session (#236) | Code committed (Task 9); **confirmation outstanding** | **Switch-on gate.** If refused, Task 9's C10 commit is reverted and region HA releases nothing (ruling 66). |
| **C11** | A relocating launch pinned to `install_stamp` only for P's opening | claim session (#236) | Asked; open | One launchable probe attempt per target (ruling 58); `LaterProbeAttempts` stays false (item 16). |
| **C12** | `StartGuard`'s completion barrier (N13) | claim session (#236) | Code committed (Task 8a, N13); **confirmation outstanding** | **Switch-on gate.** If refused, N13 is reverted and the guard the claim names takes the one-line call (item 20). |
| **C13** | The loss route in claim mode for a completion box that is permanently dead and never terminated (ruling 84's residual): the claim's scoped loss writer | claim session (#236) | Asked with the ruling 84 residual; open | Such a host waits for the claim's loss path; the console's `declare-lost` refuses in claim mode (item 19). Not a switch-on gate. |
| **C14** | Root reading the agent-written `relocate/ops/<op>/attempts.json` (hardened read, Task 8d fix round) as its relocating attempt authority | claim session (#236) | Posted; open | **Gate on W4** (item 14). If refused, a root-side attempt record is built first. |
| **M1** | Moves closes the move record after a converted landing (`released_move`) | moves session (#236) | Asked; open | A converted host cannot move again until an operator closes it (item 8). |
| **M2** | Moves' `sourceOf` accepts a converted claim | moves session (#236) | Asked; open | The source's `park-local` waits; the row stays held (item 8). |
| **M3** | Moves' held-stage relay serves a relocating request (`Stamp` on `HeldStageRequest`) | moves session (#236) | Asked; open | **Switch-on gate** (item 6): relocation waits in `installed`. |
| **M-K25** | Moves classifies `moves/held-stage` and `moves/held-staged` census-opaque, or keys the relay by op | moves session | Asked; open | N11 (committed) classifies them; item 15 checks the census. Not a switch-on gate. |
| **J2** | Moves Plan 5 Task 9's park arming with the files live set | moves session | Open | Task 11's joint round waits for it. |
| **Task 11** | The joint round on the two-box model passes, then the branch gate (L18) | region HA (this plan) | Not run; waits on J2 | **Merge and switch-on gate** (item 21). |
| **C8 + O1′** | Moves' production `ClaimFilesManifest` provider registered on every box (`RegisterProductionClaimMoveSources`), `Establish` publishing `<host>.env`'s exact bytes and starting each admission with no adoption item | moves session (platform-d8, #236); O1′ from the instance-key plan | Not built on this branch | **Switch-on gate** (item 13): relocation stays unbound (ruling 53). |
| **W5** | Wake state published continuously, outside the release flush (spec A1-7) | region HA follow-up (the plan after this one; it lands beside O1's provider, moves session, #236) | Not built | **Switch-on gate** (item 13): failover refuses at install, `stuck`. |
| **Instance-key plan** | `internal/instancekey` (IK-1, merged at cf22260a) and the rest of the instance-key plan rolled to the region's boxes, with its rollout step 1 pre-roll check run first (every replica's key against its home's, into `CARLOS_REPLICA_HOME_KEYS`) | instance-key plan (`instance-key-build`) | IK-1 merged; the plan's later tasks and roll not done | **Switch-on gate** (item 9). |
| **O2′, O3′, O5** | The pinner's key evidence, the install's delivered-key check, the flush's adoption item | region HA (Tasks 8a to 8c) | Built on this branch | Checked on dev (item 17). |
| **O6** | Claim launches bind a control socket and mount the adoption verb, with `CARLOS_INSTANCE_KEY_SOURCE` | claim Plan 9 Group D (instance-key plan obligation) | Not built; ships only after O7 | **Explicit refusal** (ruling 55, item 9): platform-key and configured-key apps' relocations refuse (`stuck`). |
| **O7** | Moves' journalled artifact lists retire the adoption record | moves session (instance-key plan obligation) | Not built | Before O6 nothing writes a record; O6 does not ship without it. |
| **O8** | A keyless replica handed its home's platform-minted key (replica placements, #162) | replica placements (#162) | Not built (instance-key ruling 28) | A relocated keyless replica keeps refusing to start unless it has a verified configured key or a control socket (`replicaKeyGate`); item 9. |
| **Task 10b** | The source's row held at its fence's close (`Reconciler.FenceClosed`, `HoldRow`) | region HA | **built** (0eec5d78..cb62db09), reviewed; Astra R2 passed the plan | — |
| **#279** | hostfiles resource bounds on tenant-writable trees: bounded, cancellable `RemoveAll` in Restore; batched directory reads with a total traversal budget; linear (not O(D³)) Restore | region HA follow-up on main's `hostfiles` (amadan #279) | open | relocation stays off; a tenant tree could exhaust or stall the agent while the host guard is held |
| **Tenant-dir unit config** | The agent's unit does not hide `/proc` (`OpenRootBeneath` needs `/proc/self/fd`); a flat row's data directory path contains no symlinks; no `carlos`-uid process outside the tenant unit can race the install (mixed-layout boxes) | rollout (dev-box check) | open | installs refuse (no `/proc`), or a racing process could block the install |
| **Path cap** | Trees with a path over 4095 bytes refuse relocation (`ErrTooDeep`) and wait for an operator | runbook | accepted cost | that host's relocation is stuck |
| **Checklist 12** | The two-box dev run: failover, the completion, the first serving wake handed over from the probe's receipt | region HA, on dev (operator: Paul) | Not run | **Switch-on gate** (R5-4). The unit e2e (`TestCompletionPassThenFirstServingWakeWithRegionHAOff`) runs the wake runtime, not `OpenProductionClaimAssembly` in agent mode, which needs root's socket, the carlos uid and a cgroup manager. |
| **W1** | The live Litestream witness for a drain | region HA, on dev | Not run | Drains fail closed (`stuck`); with C1/C4 drains are off anyway (item 5). |
| **W2** | Root's writers-stopped scan under the deployed unit (host PID namespace, ptrace) | region HA, on dev | Not run | Releases fail closed (item 4). |
| **W3** | IAM: create-only `PutObject` under `control/hosts/*/evidence/*`, `control/relocations/*` and the data bucket's `instances/*/files/*/` | infrastructure (tofu; Paul) | Not applied | **Switch-on gate** (item 3): receipts and pins fail to write. |
| **W4** | Root's relocating attempt reader live under the deployed unit | region HA, on dev | Not run; rests on C14 | **Switch-on gate** (item 14): every relocating launch is refused at `PreflightKind`. |
| **Root capability** | Every box's root runs `isolated-unit-v3` and answers the relocating capability; every box and edge publishes `region-ha-1` | region HA, on dev; the release floor | Not run | **Switch-on gate** (items 1, 2, 10). |

**Dev-box checks**, in order, on dev with two fixed boxes, before `CARLOS_REGION_HA` is set on any box with a second box in its region:

1. **Floor and flags.** The release floor includes claim Plan 11's additions (its rollout section); `CARLOS_HOST_CLAIM` and `CARLOS_MOVES_PHASE1` are on; claim Plan 9's activation census and floor guard pass (`#250`); every box's root runs `isolated-unit-v3`.
2. **Preflight.** On each box, a serving wake passes `ClaimRoleAssembly.Preflight` (the isolated launch). While root refuses the relocating kind, the participant counts no attempt and the pass logs the refusal once per host and step.
3. **IAM (W3).** The box role may create-only `PutObject` under `control/hosts/*/evidence/*`, `control/relocations/*` and the data bucket's `instances/*/files/*/` prefixes; `DeleteObject` denies do not cover them (the lease-release outage rule).
4. **Root's scan (W2).** Terminate a drain on dev: root's writers-stopped observation passes under the deployed `carlos-instance-control.service` (host PID namespace, ptrace), and the full stop's receipt lands with its `.sig`.
5. **The live witness (W1).** With the real Litestream replicator, a drain's `WritersStopped` passes; if root refuses on a descriptor outside the hint, file the claim ask of ruling 29 and keep drains off.
6. **M3.** Root's held-stage relay serves a relocating request (the target's `live/<host>` names `install_release`). Until then relocation waits in `installed`.
7. **C1 and C4.** Drains stay off until the claim answers C1 (ruling 33) and accepts C4. Test failover first: terminate the executor of one host; watch `starting -> pinning -> installing -> installed -> probing -> serving`, one cold restart on the target, the source's `park-local` left open (no `enrolled_at` discharge yet unless the roster has it).
8. **J3, M1 and M2.** A committed landing whose target is terminated converts. Until moves' M1 and M2 land, the converted host cannot move again and the source's `park-local` waits; an operator closes the move record.
9. **L21 (the instance-key plan, O6, O7, O8).** The instance-key plan is rolled to the region's boxes after its pre-roll check (its rollout step 1: every replica's key against its home's, into `CARLOS_REPLICA_HOME_KEYS`), and O1′, O2′, O3′, O5 and O7 are in. **O6 gates platform-key and configured-key relocation:** until claim launches bind a control socket and mount the adoption verb, an app whose key is not its own `instance.key` cannot report adoption on a claim box, and its relocation refuses (stuck). That is an explicit refusal, not HA support for those apps. Apps must also run a rastrillo release with the adoption call (#66 ask and addendum). **O8:** until it lands, a keyless replica relocated to a new box is still refused unless it has a verified configured key or a control socket.
10. **Capabilities.** Every box and edge publishes `region-ha-1` (spec §8 step 3).
11. **C6.** An excluded target's participation ends in one of ruling 63's two safe outcomes. Check that no writer starts on it and that its `park-local` retires the inert installation.
12. **C10 and the two-box run (gate; R5-4).** With C10 confirmed on #236: after a failover on dev, the first request after completion is served on the target from a cold serving wake, handed over from the probe's receipt (N6), with no agent restart; `.hostexec/<host>.json` is gone on the target before its row leaves `relocating`.
13. **C8 with O1, and W5 (gate).** Moves' `ClaimProductionMoveSources` is registered on every box, with `Establish` publishing `<host>.env`'s exact bytes. Without it, the agent logs "relocation owners not opened" and nothing relocates. **Failover refuses at install until both O1/C8 (`<host>.env` published at admission) and W5 (wake state published outside the release flush, spec A1-7) exist:** the pinner and the install refuse a missing env or wake item without evidence of its absence, and the op goes `stuck` for an operator. Until both are in, failover is not HA.
14. **W4 and C14.** Root's relocating attempt reader is live: `carlos-instance-control` answers the relocating capability, and a probe's first launch is authorized from `<DataDir>/relocate/ops/<op>/attempts.json`. That reading rests on claim ask **C14** (root reading the agent-written journal); if the claim refuses it, a root-side attempt record is built first and this item waits for it.
15. **Census and M-K25.** After a relocation completes on dev, `find /data -path '*<host>*'` on the target lists only the host's instance directory, the census-opaque `relocate/` (N9) and moves' relay directories (N11, until M-K25), and on the source nothing outside them after its `park-local`; within a pass of the completion's mark `relocate/` holds nothing of that op.
16. **C11.** Until it lands each target gets one launchable probe attempt; set `LaterProbeAttempts` only after it does.
17. **O2′ on dev.** A relocation of an app on its own `instance.key` pins with no `InstanceKey`. After O6, a relocation of a platform-key app pins `InstanceKey`, and changing a configured key between pin and install makes the install refuse (`VerifyDelivered`).
18. **Task 10b (gate; R5-3).** Task 10b has landed and its tests pass: `Reconciler.FenceClosed` and `HoldRow` are wired, the source's row goes held at its fence's close with a status the edge does not serve, and the completion or the source's park-local ends the hold. Relocation is not switched on anywhere before this.
19. **A completion its box cannot finish (ruling 82; runbook; C13).** With claim mode on, every box runs the completion pass, whatever `CARLOS_REGION_HA` says: the agent logs "relocation pass started (completions only: true)" with region HA off, and "relocation completion pass not started" with its reason if it cannot start one. With region HA on the full pass is built on the pass's first, bounded, run and retried every pass until it builds (said once per cause). The completion pass reads this box's registry rows and every host its `relocate/ops/*/{probe-fence,attempts}.json` journals name, so a completion whose row is gone is still visited and its refusal ("has no row on this box") said once. A host whose serving op shows `completed_relocation` without `discharged` refuses every start (moves, deletes, purges, placements, relocations) with "relocation <op> is not yet discharged on <box>" until that box's pass marks it. Usually the next pass does. If the box can never run its pass (it will not boot, or its discharge is refused for good), use the existing loss path; there is no override: A second known stuck cause (Task 9, ruling 92): a repeated probe stop after a roster change and a failed serving CAS leaves two completed stops of one session, which `writerSessionReceipt` refuses rather than guess; the relocation stays stuck until an operator resolves it through the same route.
    - **Terminate the box.** The termination worker writes its fence. A failover relocation from the box then cites that fence, which the barrier exempts (ruling 81), and puts the box on `lost`. After that every start passes.
    - **Or have the box declared lost** through the claim's loss declaration (`hostclaim.DeclareLost`), which puts it on `lost`. The console's `declare-lost` action refuses while claim mode is on (apihostclaim.go), so in claim mode this path waits for the claim's scoped writer: claim ask **C13** (ruling 84's residual).
    - Never edit the claim by hand to clear the record. That reopens round 7's conflict: the box's participation slot is still the old op's, and the successor's `Prepare` answers `ErrLost`.
20. **C12 (gate).** C12 is confirmed on #236: `StartGuard`'s completion barrier (N13) is the claim's. If it is refused, N13 is reverted and the guard the claim names takes the one-line call; relocation is not switched on before one of the two is on main.
21. **Task 11 and J2 (gate).** Task 11's joint round has passed on the two-box model, after moves' J2 (Plan 5 Task 9's park arming with the files live set), and the branch gate has run. Relocation does not merge or switch on before.

**Switching `CARLOS_REGION_HA` off while a relocation is in flight** (final review minor 8; runbook). The agent and root's instance-control each read the flag at their own start, so switching it off is a restart of both with it unset, and this is what that box then does. The relocation owner source is not registered and the full pass is not built: the box runs the completion-only pass (ruling 82), steps no relocation it takes part in, converts no landing and starts nothing, and root's relocating attempt reader is not installed, so every relocating wake on the box is refused. An in-flight operation is not abandoned by the claim, only by this box: a worker on any box still running the full pass keeps driving it, deployment-wide, and its deadlines decide it. A target that was `installing`, `installed` or `probing` here stops participating and reaches `stuck` (installed, ruling 60) or `probe_failed` (ProbeDeadline) for an operator; a probe that had passed here and is not stopped by this box goes `stuck` at ReleaseDeadline with its session left running until an operator stops it (ruling 67); a source `releasing` here never runs its release, so the op waits for its deadline, and an obligation it had already queued stays. Completions still finish here (ruling 82), and the first serving wake of a completed relocation still hands over from the probe's receipt (N6, wired whenever claim mode is on). So: before switching the flag off on a box, wait for every relocation naming that box to reach `serving` (or resolve the ones that cannot), or expect them to go `stuck` or `probe_failed` for an operator; never switch it off to cancel a relocation, which has no cancel.

---

### Task 10b: The source's row held at its fence's close (R5-3), mandatory before activation

Astra round 6 accepted R5-3 deferred while relocation is dormant, on one condition: this task lands, with its tests passing, before relocation is switched on anywhere (ruling 79; checklist item 18; the activation line in Global Constraints; "After this plan"). Nothing in Tasks 8a to 11 depends on it. Rev 5.4 writes it against the branch as it is after c9b51c47; rev 5.4.1 answers Astra's round 1 on it (`CODEX-PLAN-REGION-HA-TASK-10B-R1.md`). Its code was compiled and its tests run in a throwaway copy (the record below).

**What it does.** Stage A's `hostbox.Reconciler` has two hooks no production assembly set: `FenceClosed(ctx, obs) (bool, error)` and `HoldRow(ctx, host, holdOp) error` (hostbox/reconcile.go). With both nil, reconcile under a relocating claim is main's `Serving` path, which refuses and leaves every row unchanged, so the source's row stayed ready through `releasing` and the edge kept routing to a source whose admission was closed. This task sets both, with `CARLOS_REGION_HA` on only, where the box's reconciler is built (`OpenProductionClaimAssembly`, whose adapter `ClaimAssembly.Build` copies). Stage A's row decision (`RelocationRow`, `rowDecision`, `holdOnly`) is unchanged: the source in `releasing` stays ready until this box's admission fence for the host closes, and then it is held for the op; every other relocating participant keeps an existing row held and mints none.

- `FenceClosed` is `hostbox.AdmissionFenceClosed(guard)`: the host guard's admission fence for the installation the guard record has active, read exactly as `With` reads it (`hostguard.Guard.AdmissionFenced` over `hostguard.Capture`). An unreadable or missing record, or a claim for another host or incarnation, is an error, never "open"; the reconciler then keeps every row and mints none.
- The hold-only path checks this box's own existing installation, not the claim holder's (rev 5.4.1, Astra round 1, binding): `Reconciler.CheckHeld` takes `CheckLocal`'s place there, and `ReconcileAdapter.Install` sets it to `EmptyInstallationCensus.CheckHeld`. Without it, a source whose first reconcile after its fence closed ran once `ToInstalling` had moved `holder.stamp` to the target's install stamp was refused by `CheckLocal` (it looks for that stamp's inventory on the source, finds the source's row, and answers `ErrTypedInventory`, empty_census.go:58) before `holdOnly`, and no later pass repaired it.
- `HoldRow` is `hostbox.RegistryHoldRow(reg)`: `registry.SetHoldIf(host, "relocating", op, "")`, status and `hold_op` in one statement under the `hold_op` guard. A row already held for the op is a replay and nothing is written; a row another op holds is `ErrChanged` with nothing written; no row is `ErrChanged` and nothing is minted; an unreadable row is its error.

**Decisions** (each verified against the code at HEAD; none reopens a ruling):

1. **The fence is the host guard's durable admission fence, not the activator's.** Root writes it with `Guard.BeginFence` before any privileged stop work when it serves the source's `relocation-release` stop (`ClaimStopCoordinator.FenceAndStop`, claimstop.go); it survives an agent restart, and a completed stop still reads closed. `FenceAndStopAs` is the target's probe stop (ruling 75) and never runs on the source, and the activator's fences live only in its process, so after a restart an activator reading would say "unfenced": absence taken as evidence. Stage A's reconcile tests already used this observer. Under ruling 28's order root's fence comes after the writers are stopped (root's writers-stopped observation installs no fence, `TestWritersStoppedRootObservesWithItsOwnPeer`) and after the flush, so the hold lands then, not at step 1. *Cost if wrong:* for the flush and the queue (seconds, bounded by `ReleaseDeadline`) the source's row is still ready while its process tree is already stopped, so the edge sends requests to a source whose wake is refused (a relocating claim admits no serving wake), as it does today for the whole release. The hold is not what keeps writers out: the claim kind and the attempt's fence already do.
2. **No new registry write: `SetHoldIf` is the write the stub describes.** It sets a hold status and `hold_op` together, only while `hold_op` is the expected value, refuses a takeover, and is already moves' hold for an existing row (`holdExisting`). `SetClaimHold` does not fit: it sets `hold_op` alone and would leave the status `ready`, which the edge serves. The write is not bound to the row's claim ownership: a hold grants nothing and only stops serving, and the park-local retires by ownership, which the write leaves as it was. *Cost if wrong:* a row for the host that belonged to some other installation on the source would be held too, and stay unserved until its own retirement; nothing could serve from such a row during a relocation anyway.
3. **Nothing releases the source's hold.** The fenced installation never serves again. The completion (`hostclaim.CompleteRelocation`) queues the live source's `park-local`, and the park-local's typed retirement (`hostbox.RegistryRows` to `registry.RetireClaimRows`) deletes the row by ownership whether it is held or not; that ends the hold. `relocationReleaseHold` is unchanged: it releases the completion box's own row (the target's), the source is never the completion box (`StartRelocation` and `replaceTargetSlot` refuse a target that is the source), and a source branch there would be a second writer releasing a relocating hold, which ruling 80's argument relies on not existing. After a failover from a fenced source the source is on `lost`, so `RelocationRow` never gives it a held row: reconcile neither asks its fence nor writes its row, before or after the completion, and the row is left to the park-local. *Cost if wrong:* until the source's park-local runs (it waits on M2 after a converted landing, checklist item 8), the source keeps a held, unserved row while the host serves on the target, as a move's source does.
4. **The stage-requested marker is not touched.** `SetHold`'s comment asks every caller to touch it so root re-judges a held release stage (moves' G10). Relocation stages nothing under the source's hold, and Task 8c's held mint does not touch it either. *Cost if wrong:* root re-judges the source's staged release at its next timer pass rather than at once; the source serves nothing meanwhile.
5. **The hooks follow `CARLOS_REGION_HA` alone**, not whether the relocation owners are bound (ruling 53). With the flag on and C8 unbound this box starts nothing, but a worker elsewhere may still drive a relocation it is the source of, and holding its row then is right. Every assembly mode gets them, but only the agent runs provision's pass with the adapter (agent.go, `instancesLoop` and `fastConvergeLoop`), so root's assemblies never call them. *Cost if wrong:* if the flag is switched off in the one provision pass between the source's fence closing and the hold landing, the row stays ready until the op completes and the park-local retires it; with the flag off the source never runs its release, so its fence does not close then.
6. **The hold-only local check is the census's `CheckHeld`, at the row's own stamp** (rev 5.4.1; Astra round 1's ruling: holding is not installing). It reads the host's row and the inventory of the installation the row's ownership names: complete, this host, incarnation and stamp, this box and enrollment, and exactly one route entry naming the row's owner and row identity, materialized. It never reads `holder.stamp`, writes nothing and grants nothing. No row is `ErrChanged`; a row without valid ownership, a missing inventory or a contradicting one is `ErrTypedInventory`; a read failure is its error; a nil `CheckHeld` refuses the hold. It lives on the census beside `CheckLocal` (one owner of the inventory checks) and the adapter sets it, so every production reconcile through the adapter gets it. The directory revision is not compared: it records which roster admitted the installation, and the hold needs only that the installation is this box's. *Cost if wrong:* if the directory revision should bind, a source whose inventory was recorded under an older roster revision is still held; a hold only stops serving.

**Files:**
- Create: `internal/hostbox/relocationsource.go`, `internal/host/relocationsourcehold.go`, `internal/hostbox/reconcile_relocation_source_test.go`, `internal/hostbox/reconcile_relocation_source_census_test.go`, `internal/host/relocationsourcehold_test.go`, `internal/host/relocationsourcehold_linux_test.go`
- Modify: `internal/hostbox/reconcile.go` (`CheckHeld` and its use on the hold-only path; comments on who sets the hooks), `internal/hostbox/empty_census.go` (`CheckHeld`), `internal/hostbox/reconcile_adapter.go` (sets `CheckHeld` from its census), `internal/host/claimconstruction.go` (the call), `internal/hostbox/reconcile_relocation_test.go` (stage A's fixture gains a `CheckHeld`, as it has a `CheckLocal`), `internal/registry/relocating_test.go` (the `SetHoldIf` contract this task relies on)
- Not modified, and why: `internal/registry/registry.go` (decision 2), `internal/host/relocationowners.go` (decision 3).

**Interfaces:**
- Consumes: `hostbox.Reconciler` (`FenceClosed`, `HoldRow`, `CheckLocal`, `Install`, `checkOn`, `holdOnly`, `rowDecision`, `RelocationRow`), `hostbox.ReconcileAdapter` (`Install`, `Census`), `hostbox.EmptyInstallationCensus`, `hostbox.StopInventoryDB.ReadInstallation`, `hostbox.RegistryRows`, `hostguard.Guard.AdmissionFenced`, `hostguard.Capture`, `hostguard.Guard.BeginFence`, `registry.SetHoldIf`, `registry.Get`, `registry.IsHold`, `registry.RetireClaimRows`, `provision.Reconcile`, `hostclaim.CompleteRelocation`, `hostclaim.OwesLocal`, `hostclaim.AdmitWriter`, `regionHAEnabled`, `claimEntryEnv`, `OpenProductionClaimAssembly`; the test fixtures `newAdmissionFixture` (admission_refusal_test.go), `targetGuardFiles` (reconcile_relocation_target_test.go) and `fix4JournalFixture` (plan9fix4_claimjournal_migration_linux_test.go).
- Produces: `hostbox.AdmissionFenceClosed`, `hostbox.RegistryHoldRow`, `hostbox.EmptyInstallationCensus.CheckHeld`, `hostbox.Reconciler.CheckHeld`, `relocationSourceRows`.

- [ ] **Step 1: Write the failing tests**

Four required tests, one per stub item, plus the delayed source reconcile, the registry contract and the call site:

1. `TestReconcileHoldsTheSourcesRowAtItsFencesClose` (hostbox): before the fence closes the row is unchanged (dry run and real); an unreadable fence is the read's error with the row unchanged; a dry run after the close writes nothing; with no `CheckHeld` nothing is held; then the row is `relocating`, held for `rel-1`, every other column as it was.
2. `TestReconcileSourceHoldNeverTakesAnotherOpsRow` (hostbox) and `TestSetHoldIfRelocatingNeverTakesAnotherOpsRow` (registry): another op's row is never taken, a replay writes nothing, no row is minted, an unreadable row is an error; the held row keeps its ownership and the park-local's `RetireClaimRows` deletes it.
3. `TestRelocationSourceHoldEndsWithTheCompletionOrTheParkLocal` (host): the held row through the real `CompleteRelocation`, reconcile leaving it, then the park-local's retirement; a failover from a fenced source, with the row ready or already held when fenced, left as it was during the failover and after its completion, then retired.
4. `TestRelocationSourceHoldFollowsTheFlag` (host): with `CARLOS_REGION_HA` unset, `0`, `false`, `off` or unparseable, no hook is set and a fenced source in `releasing` is refused with the row, the claim and the guard record unchanged, while the serving executor still writes; with `1` or `true` the same box holds the row. `TestProductionClaimAssemblySetsTheSourceHoldOnlyWithRegionHA` (host, linux) opens the production assembly and checks the hooks are set with the flag on and not with it off.
5. Astra round 1 (rev 5.4.1), through the production `ReconcileAdapter`, the real census, `park.Local` and provision's pass, no stubbed local check: `TestReconcileHoldsTheSourceWhenItsFirstPassAfterTheFenceIsAtInstalling` (hostbox) mints the source's row with a serving pass, closes its fence in `releasing`, moves the claim to `installing` with `holder.stamp` at the target's install stamp, and only then runs the first pass: the row is held, its ownership, the guard record and the claim unchanged, and a replay changes nothing. `TestCensusCheckHeldRefusesAContradictingOrMissingSourceInventory` (hostbox): `CheckHeld` accepts the source's own installation where `CheckLocal` refuses, and refuses another box, another enrollment, no inventory, a row owned by another row identity, another incarnation, no row and an unreadable registry; through the pass, a contradicting inventory leaves the row exactly as it was.

The registry test passes before this task's code (it pins the existing `SetHoldIf`); the others fail to compile. Before `CheckHeld` existed, the first test of item 5 failed with the row `ready` and provision logging `claim install shop.example: hostbox: invalid typed retirement inventory`: Astra's finding, reproduced.

`internal/hostbox/reconcile_relocation_source_test.go` (new):

```go
//go:build unix

package hostbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostguard"
	"github.com/carlosframework/platform/internal/registry"
)

// sourceRows is relocationReconciler with Task 10b's production hooks: the
// host guard's admission fence (AdmissionFenceClosed) and the registry
// hold write (RegistryHoldRow), over a registry holding the source's ready
// row, owned by the installation the guard has active.
func sourceRows(t *testing.T) (Reconciler, RecordSelection, *registry.Registry, hostguard.Guard) {
	t.Helper()
	r, selected, _, guard := relocationReconciler(t)
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	captured, err := hostguard.Capture(guard.DataDir, selected.Host)
	if err != nil {
		t.Fatal(err)
	}
	owner := registry.ClaimOwnership{ClaimIncarnation: captured.Incarnation, ClaimStamp: captured.Stamp, ClaimOwner: "owner-1", ClaimRowID: "row-1"}
	if err := reg.Upsert(registry.Route{Host: selected.Host, Status: "ready", Socket: "/run/shop.sock", ClaimOwnership: owner}); err != nil {
		t.Fatal(err)
	}
	r.FenceClosed, r.HoldRow = AdmissionFenceClosed(guard), RegistryHoldRow(reg)
	return r, selected, reg, guard
}

// closeSourceFence is root beginning the source's stop for the op: the
// durable admission fence in the guard record (BeginFence).
func closeSourceFence(t *testing.T, r Reconciler, selected RecordSelection, guard hostguard.Guard) {
	t.Helper()
	ctx := context.Background()
	captured, err := hostguard.Capture(guard.DataDir, selected.Host)
	if err != nil {
		t.Fatal(err)
	}
	obs, err := hostclaim.Read(ctx, r.Claims, selected.Host)
	if err != nil {
		t.Fatal(err)
	}
	target := hostguard.FenceTarget{FenceID: "fence-1", Host: selected.Host, Incarnation: captured.Incarnation, Stamp: captured.Stamp, Session: obs.Claim.Holder.Session,
		Op: "rel-1", Phase: hostclaim.PhaseReleasing, Box: "box", Enrollment: "enrollment-1", BootID: "boot", ControllerID: "ctl", ClaimETag: obs.ETag, DirectoryRevision: "4"}
	if _, err := guard.BeginFence(ctx, target); err != nil {
		t.Fatal(err)
	}
}

func rowOf(t *testing.T, reg *registry.Registry, host string) *registry.Route {
	t.Helper()
	row, err := reg.Get(host)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

// Task 10b test 1 (R5-3): during releasing the source's row is unchanged
// until this box's admission fence for the host closes; reconcile then
// holds it for the op in "relocating", a status the edge never serves,
// with every other column as it was, its claim ownership included. A dry
// run writes nothing, an unreadable fence is an error with the row left
// as it was, never "open", and with no hold-only local check (CheckHeld)
// nothing is held.
func TestReconcileHoldsTheSourcesRowAtItsFencesClose(t *testing.T) {
	r, selected, reg, guard := sourceRows(t)
	ctx := context.Background()
	obs := relocate(t, r, selected.Host, hostclaim.PhaseReleasing)
	before := *rowOf(t, reg, selected.Host)
	writes := 0
	for _, dry := range []bool{true, false} {
		sel := selected
		sel.DryRun = dry
		if err := r.Install(ctx, sel, func() error { writes++; return nil }); !errors.Is(err, ErrChanged) {
			t.Fatalf("the source before its fence closed (dry run %v): %v", dry, err)
		}
	}
	if got := rowOf(t, reg, selected.Host); writes != 0 || *got != before {
		t.Fatalf("before the fence closed: writes %d row %+v (want %+v)", writes, got, before)
	}
	if now, err := hostclaim.Read(ctx, r.Claims, selected.Host); err != nil || now.ETag != obs.ETag {
		t.Fatalf("the claim was written before the fence closed: %v", err)
	}
	// An unreadable fence is an error, never "open": the row stays.
	record := filepath.Join(guard.DataDir, "hostguard", selected.Host+".json")
	if err := os.Rename(record, record+".away"); err != nil {
		t.Fatal(err)
	}
	if err := r.Install(ctx, selected, func() error { writes++; return nil }); err == nil || errors.Is(err, ErrChanged) {
		t.Fatalf("an unreadable fence: %v (want the read's error)", err)
	}
	if err := os.Rename(record+".away", record); err != nil {
		t.Fatal(err)
	}
	if got := rowOf(t, reg, selected.Host); writes != 0 || *got != before {
		t.Fatalf("an unreadable fence changed the row: %+v", got)
	}
	closeSourceFence(t, r, selected, guard)
	dry := selected
	dry.DryRun = true
	if err := r.Install(ctx, dry, func() error { writes++; return nil }); err != nil {
		t.Fatalf("the fenced source's dry run: %v", err)
	}
	if got := rowOf(t, reg, selected.Host); *got != before {
		t.Fatalf("a dry run held the row: %+v", got)
	}
	// The hold-only path's local check is required: without it nothing
	// is held.
	checkHeld := r.CheckHeld
	r.CheckHeld = nil
	if err := r.Install(ctx, selected, func() error { writes++; return nil }); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("no hold-only check: %v", err)
	}
	if got := rowOf(t, reg, selected.Host); *got != before {
		t.Fatalf("a hold without its local check: %+v", got)
	}
	r.CheckHeld = checkHeld
	if err := r.Install(ctx, selected, func() error { writes++; return nil }); err != nil {
		t.Fatalf("the fenced source's hold: %v", err)
	}
	got := rowOf(t, reg, selected.Host)
	if writes != 0 || got.Status != "relocating" || got.HoldOp != "rel-1" || !registry.IsHold(got.Status) {
		t.Fatalf("after the fence closed: writes %d row %+v", writes, got)
	}
	unheld := *got
	unheld.Status, unheld.HoldOp = before.Status, before.HoldOp
	if unheld != before {
		t.Fatalf("the hold changed more than status and hold_op: %+v (was %+v)", got, before)
	}
}

// Task 10b test 2: the hold write never takes a row another op holds, a
// replay changes nothing, a missing row is not minted, and an unreadable
// row is an error, never "held". Through the reconciler, a fenced source
// whose row another op holds is refused with the row as it was.
func TestReconcileSourceHoldNeverTakesAnotherOpsRow(t *testing.T) {
	r, selected, reg, guard := sourceRows(t)
	ctx := context.Background()
	hold := RegistryHoldRow(reg)
	relocate(t, r, selected.Host, hostclaim.PhaseReleasing)
	closeSourceFence(t, r, selected, guard)

	if ok, err := reg.SetHoldIf(selected.Host, "moving", "mv-9", ""); err != nil || !ok {
		t.Fatalf("another op's hold: %v %v", ok, err)
	}
	other := *rowOf(t, reg, selected.Host)
	if err := hold(ctx, selected.Host, "rel-1"); !errors.Is(err, ErrChanged) {
		t.Fatalf("another op's row: %v", err)
	}
	if err := r.Install(ctx, selected, func() error { return nil }); !errors.Is(err, ErrChanged) {
		t.Fatalf("reconcile over another op's row: %v", err)
	}
	if got := rowOf(t, reg, selected.Host); *got != other {
		t.Fatalf("another op's row was taken: %+v (was %+v)", got, other)
	}
	if ok, err := reg.ReleaseHold(selected.Host, "mv-9"); err != nil || !ok {
		t.Fatalf("release the other op's hold: %v %v", ok, err)
	}

	if err := r.Install(ctx, selected, func() error { return nil }); err != nil {
		t.Fatalf("the hold: %v", err)
	}
	held := *rowOf(t, reg, selected.Host)
	for i := 0; i < 2; i++ {
		if err := hold(ctx, selected.Host, "rel-1"); err != nil {
			t.Fatalf("a replay of the write: %v", err)
		}
		if err := r.Install(ctx, selected, func() error { return nil }); err != nil {
			t.Fatalf("a replay through reconcile: %v", err)
		}
		if got := rowOf(t, reg, selected.Host); *got != held {
			t.Fatalf("a replay changed the row: %+v (was %+v)", got, held)
		}
	}

	if err := hold(ctx, "absent.example", "rel-1"); !errors.Is(err, ErrChanged) {
		t.Fatalf("no row: %v", err)
	}
	if got := rowOf(t, reg, "absent.example"); got != nil {
		t.Fatalf("the hold minted a row: %+v", got)
	}
	if err := reg.Close(); err != nil {
		t.Fatal(err)
	}
	if err := hold(ctx, selected.Host, "rel-1"); err == nil || errors.Is(err, ErrChanged) {
		t.Fatalf("an unreadable row: %v (want the read's error)", err)
	}
}
```

`internal/hostbox/reconcile_relocation_source_census_test.go` (new):

```go
//go:build unix

package hostbox

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostguard"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/park"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// sourceReconcile is the box "box" as a relocation's source, built as the
// claim assembly builds it: the production ReconcileAdapter with the real
// census and park.Local, provision's pass, and Task 10b's production
// hooks. Its row is minted by a serving pass, then one cold writer session
// is admitted at the same stamp.
type sourceReconcile struct {
	f       admissionFixture
	reg     *registry.Registry
	inv     *StopInventoryDB
	census  *EmptyInstallationCensus
	guard   hostguard.Guard
	adapter ReconcileAdapter
	cfg     provision.ReconcileConfig
}

func newSourceReconcile(t *testing.T) *sourceReconcile {
	t.Helper()
	s := &sourceReconcile{f: newAdmissionFixture(t, false)}
	var err error
	if s.reg, err = registry.Open(filepath.Join(t.TempDir(), "registry.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.reg.Close() })
	if s.inv, err = OpenStopInventoryDB(filepath.Join(t.TempDir(), "inventory.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.inv.Close() })
	launches, err := OpenLaunchJournal(filepath.Join(t.TempDir(), "launches.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { launches.Close() })
	s.census = &EmptyInstallationCensus{Inventory: s.inv, Registry: s.reg, Launches: launches, Box: "box", Enrollment: "en", DirectoryRevision: "1",
		Roots: map[string]string{"data": s.f.data, "opt": t.TempDir(), "units": t.TempDir()}, SharedPaths: map[string][]string{"data": {"hostguard"}}}
	s.guard = hostguard.Guard{DataDir: s.f.data, LockDir: t.TempDir(), Claims: hostguard.StoreReader{Store: s.f.store}}
	source := WorkSource{Guard: s.guard, Box: "box", Region: "ie", Now: time.Now,
		Policy: func(context.Context, *hostclaim.Claim, Selection, hostwrite.Identity) error { return nil },
		Local:  func(context.Context, *hostclaim.Claim, Selection) error { return nil }}
	s.adapter = ReconcileAdapter{Registry: s.reg, Inventory: s.inv, Census: s.census, Box: "box", Enrollment: "en", DirectoryRevision: "1",
		Reconciler: Reconciler{Claims: s.f.store, Box: "box", Region: "ie", Guard: s.guard, Writes: hostwrite.Config{Enabled: true, Selector: source},
			Local: park.Local{Guard: s.guard, Claims: s.f.store, DataDir: s.f.data, Box: "box"},
			Now:   func() time.Time { return time.Unix(100, 0) }, CheckRecord: func(context.Context, RecordSelection) error { return nil }, CheckLocal: s.census.CheckLocal,
			FenceClosed: AdmissionFenceClosed(s.guard), HoldRow: RegistryHoldRow(s.reg)}}
	s.cfg = provision.ReconcileConfig{DataDir: s.f.data, Region: "ie"}
	s.cfg.Layout = func(context.Context, release.Store) (string, error) { return release.LayoutModeNested, nil }
	s.adapter.Configure(&s.cfg)
	s.pass(t)
	if row := s.row(t); row == nil || row.Status != "ready" || row.HoldOp != "" || !row.ClaimOwnership.Valid() {
		t.Fatalf("the serving pass minted %+v", row)
	}
	s.update(t, func(c *hostclaim.Claim) error {
		return hostclaim.AdmitWriter(hostclaim.Admission{Box: "box", Mode: "cold", NewGeneration: "g1", Region: "ie", KeepStamp: true})(c)
	})
	return s
}

func (s *sourceReconcile) pass(t *testing.T) {
	t.Helper()
	if err := s.f.pass(t.Context(), s.f.store, s.reg, s.cfg); err != nil {
		t.Fatal(err)
	}
}

func (s *sourceReconcile) row(t *testing.T) *registry.Route {
	t.Helper()
	row, err := s.reg.Get(s.f.host)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func (s *sourceReconcile) update(t *testing.T, change func(*hostclaim.Claim) error) hostclaim.Observed {
	t.Helper()
	o, err := hostclaim.Read(t.Context(), s.f.store, s.f.host)
	if err != nil {
		t.Fatal(err)
	}
	if o, err = hostclaim.Update(t.Context(), s.f.store, o, change); err != nil {
		t.Fatal(err)
	}
	return o
}

// releasingThenInstalling moves the claim through a drain from "box" to
// "dst": releasing, root's release stop fencing the source's admission
// (BeginFence), then the installing CAS, which advances holder.stamp to
// the target's install stamp. No reconcile runs on the source in between.
func (s *sourceReconcile) releasingThenInstalling(t *testing.T) hostclaim.Observed {
	t.Helper()
	ctx := t.Context()
	o := s.update(t, func(c *hostclaim.Claim) error {
		c.Op = hostclaim.Op{Kind: hostclaim.KindRelocating, ID: "rel-1", Phase: hostclaim.PhaseReleasing, Exec: "box", Participants: []string{"box", "dst"},
			Intent: map[string]string{"region": "ie", "reason": "drain", "source_box": "box", "target_box": "dst"}, Journal: map[string]string{"exec_ack.box": "{}", "exec_ack.dst": "{}"}}
		return nil
	})
	captured, err := hostguard.Capture(s.f.data, s.f.host)
	if err != nil {
		t.Fatal(err)
	}
	target := hostguard.FenceTarget{FenceID: "fence-1", Host: s.f.host, Incarnation: captured.Incarnation, Stamp: captured.Stamp, Session: o.Claim.Holder.Session,
		Op: "rel-1", Phase: hostclaim.PhaseReleasing, Box: "box", Enrollment: "en", BootID: "boot", ControllerID: "ctl", ClaimETag: o.ETag, DirectoryRevision: "1"}
	if _, err := s.guard.BeginFence(ctx, target); err != nil {
		t.Fatal(err)
	}
	return s.update(t, func(c *hostclaim.Claim) error {
		c.Holder.Stamp = c.Gen + 1
		c.Op.Phase, c.Op.Exec = hostclaim.PhaseInstalling, "dst"
		c.Op.Journal["install_stamp"] = strconv.FormatUint(c.Holder.Stamp, 10)
		return nil
	})
}

// Astra Task 10b round 1 (P2; rev 5.4.1): the source's fence closes in
// releasing, but its first reconcile after that runs only once the claim
// is at installing, with holder.stamp at the target's install stamp, which
// this box never had. Through the production adapter, census and
// provision pass, the source's row is held all the same, its ownership
// unchanged: the hold-only path checks the source's own installation (the
// row's stamp and its inventory), never the holder's stamp, and grants
// nothing, so the guard record and the claim are unchanged. A replay
// changes nothing.
func TestReconcileHoldsTheSourceWhenItsFirstPassAfterTheFenceIsAtInstalling(t *testing.T) {
	s := newSourceReconcile(t)
	minted := *s.row(t)
	o := s.releasingThenInstalling(t)
	if o.Claim.Holder.Stamp == minted.ClaimStamp {
		t.Fatal("the installing CAS kept the source's stamp")
	}
	guard := targetGuardFiles(t, s.f.data)
	for i := 0; i < 2; i++ {
		s.pass(t)
		row := s.row(t)
		if row == nil || row.Status != "relocating" || row.HoldOp != "rel-1" || row.ClaimOwnership != minted.ClaimOwnership {
			t.Fatalf("pass %d at installing: the source's row is %+v (minted %+v)", i, row, minted)
		}
		held := *row
		held.Status, held.HoldOp = minted.Status, minted.HoldOp
		if held != minted {
			t.Fatalf("pass %d: the hold changed more than status and hold_op: %+v", i, row)
		}
		if got := targetGuardFiles(t, s.f.data); got[s.f.host+".json"] != guard[s.f.host+".json"] {
			t.Fatalf("pass %d: the guard record changed", i)
		}
		after, err := hostclaim.Read(t.Context(), s.f.store, s.f.host)
		if err != nil || after.ETag != o.ETag {
			t.Fatalf("pass %d: the claim was written: %v", i, err)
		}
	}
}

// The hold-only check (EmptyInstallationCensus.CheckHeld) accepts the
// source's own existing installation at installing, where main's
// CheckLocal refuses (it asks for the target's stamp). Absence is never
// evidence: an inventory of another box or enrollment, no inventory, a
// row owned by another row identity, another incarnation, no row and an
// unreadable registry all refuse. Through the pass, a contradicting
// inventory leaves the row exactly as it was.
func TestCensusCheckHeldRefusesAContradictingOrMissingSourceInventory(t *testing.T) {
	ctx := t.Context()
	s := newSourceReconcile(t)
	minted := *s.row(t)
	o := s.releasingThenInstalling(t)
	selected := RecordSelection{Host: s.f.host, Incarnation: o.Claim.Holder.Incarnation}
	if err := s.census.CheckHeld(ctx, o, selected); err != nil {
		t.Fatalf("the source's own installation: %v", err)
	}
	if err := s.census.CheckLocal(ctx, o, selected); !errors.Is(err, ErrTypedInventory) {
		t.Fatalf("main's CheckLocal at installing: %v (it asks for the target's stamp)", err)
	}
	empty, err := OpenStopInventoryDB(filepath.Join(t.TempDir(), "inventory.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { empty.Close() })
	otherRows, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { otherRows.Close() })
	stranger := minted
	stranger.ClaimRowID = "another-row"
	if err := otherRows.Upsert(stranger); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		change func(*EmptyInstallationCensus, *RecordSelection)
		want   error
	}{
		"another box":         {func(c *EmptyInstallationCensus, _ *RecordSelection) { c.Box = "dst" }, ErrTypedInventory},
		"another enrollment":  {func(c *EmptyInstallationCensus, _ *RecordSelection) { c.Enrollment = "en-2" }, ErrTypedInventory},
		"no inventory":        {func(c *EmptyInstallationCensus, _ *RecordSelection) { c.Inventory = empty }, ErrTypedInventory},
		"another row id":      {func(c *EmptyInstallationCensus, _ *RecordSelection) { c.Registry = otherRows }, ErrTypedInventory},
		"another incarnation": {func(_ *EmptyInstallationCensus, sel *RecordSelection) { sel.Incarnation = "inc-other" }, ErrChanged},
	} {
		c, sel := *s.census, selected
		tc.change(&c, &sel)
		if err := c.CheckHeld(ctx, o, sel); !errors.Is(err, tc.want) {
			t.Fatalf("%s: %v, want %v", name, err, tc.want)
		}
	}
	noRow, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { noRow.Close() })
	c := *s.census
	c.Registry = noRow
	if err := c.CheckHeld(ctx, o, selected); !errors.Is(err, ErrChanged) {
		t.Fatalf("no row: %v", err)
	}
	closed, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()
	c.Registry = closed
	if err := c.CheckHeld(ctx, o, selected); err == nil || errors.Is(err, ErrChanged) || errors.Is(err, ErrTypedInventory) {
		t.Fatalf("an unreadable registry: %v (want the read's error)", err)
	}
	// Through the pass: a contradicting inventory refuses the hold.
	contradicting := *s.census
	contradicting.Enrollment = "en-2"
	s.adapter.Census = &contradicting
	s.adapter.Configure(&s.cfg)
	s.pass(t)
	if row := s.row(t); *row != minted {
		t.Fatalf("a contradicting inventory: the row is %+v (was %+v)", row, minted)
	}
}
```

Stage A's fixture (`relocationReconciler`) gains the hold-only check beside its `CheckLocal` stub, so its hold-only tests keep running.

`internal/hostbox/reconcile_relocation_test.go`, replace:

```go
		CheckLocal:  func(context.Context, hostclaim.Observed, RecordSelection) error { return nil },
```

with:

```go
		CheckLocal:  func(context.Context, hostclaim.Observed, RecordSelection) error { return nil },
		CheckHeld:   func(context.Context, hostclaim.Observed, RecordSelection) error { return nil },
```

`internal/registry/relocating_test.go`: add `"context"` to the imports, and append:

```go
// Region HA Task 10b (R5-3): the source's row is held with SetHoldIf
// expecting it unheld. That write never takes a row another op holds, a
// replay of it matches nothing and changes nothing, it mints no row, and
// it leaves the row's claim ownership as it was, so the source's
// park-local retires the held row by ownership (RetireClaimRows), which
// ends the hold.
func TestSetHoldIfRelocatingNeverTakesAnotherOpsRow(t *testing.T) {
	ctx := context.Background()
	reg, err := Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	owner := ClaimOwnership{ClaimIncarnation: "inc-1", ClaimStamp: 7, ClaimOwner: "owner-1", ClaimRowID: "row-1"}
	if err := reg.Upsert(Route{Host: "shop.example", Status: "ready", Socket: "/run/shop.sock", ClaimOwnership: owner}); err != nil {
		t.Fatal(err)
	}
	if held, err := reg.SetHoldIf("shop.example", "relocating", "rel-1", ""); err != nil || !held {
		t.Fatalf("the hold: %v %v", held, err)
	}
	held, err := reg.Get("shop.example")
	if err != nil || held.Status != "relocating" || held.HoldOp != "rel-1" || held.ClaimOwnership != owner {
		t.Fatalf("held row %+v %v", held, err)
	}
	// A replay matches nothing and changes nothing.
	if again, err := reg.SetHoldIf("shop.example", "relocating", "rel-1", ""); err != nil || again {
		t.Fatalf("a replay wrote: %v %v", again, err)
	}
	// Another op neither takes the hold expecting an unheld row nor by
	// naming the holder.
	if took, err := reg.SetHoldIf("shop.example", "relocating", "rel-2", ""); err != nil || took {
		t.Fatalf("another op took the row: %v %v", took, err)
	}
	if took, err := reg.SetHoldIf("shop.example", "relocating", "rel-2", "rel-1"); err == nil || took {
		t.Fatalf("a takeover was accepted: %v %v", took, err)
	}
	if now, err := reg.Get("shop.example"); err != nil || *now != *held {
		t.Fatalf("the row changed: %+v (was %+v) %v", now, held, err)
	}
	// No row: nothing matches and nothing is minted.
	if minted, err := reg.SetHoldIf("absent.example", "relocating", "rel-1", ""); err != nil || minted {
		t.Fatalf("a missing row: %v %v", minted, err)
	}
	if row, err := reg.Get("absent.example"); err != nil || row != nil {
		t.Fatalf("a row was minted: %+v %v", row, err)
	}
	// The park-local's retirement deletes the held row by its ownership.
	target := []ClaimRow{{Kind: "route", Host: "shop.example", Ownership: owner}}
	if err := reg.RetireClaimRows(ctx, "retire-1", target, func([]ClaimRowArchive) error { return nil }); err != nil {
		t.Fatalf("the park-local's retirement of the held row: %v", err)
	}
	if row, err := reg.Get("shop.example"); err != nil || row != nil {
		t.Fatalf("after the retirement: %+v %v", row, err)
	}
}
```

`internal/host/relocationsourcehold_test.go` (new):

```go
//go:build unix

package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostguard"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/park"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

const sourceHoldHost = "shop.example"

// sourceHoldBox is the relocation's source "box" with its installation
// active in the host guard, one cold writer session admitted, a ready row
// owned by that installation, and the reconciler the claim assembly
// builds (the WorkSource selector, park.Local), its hooks set by
// relocationSourceRows under getenv and counted.
type sourceHoldBox struct {
	t        *testing.T
	store    release.Store
	reg      *registry.Registry
	guard    hostguard.Guard
	r        hostbox.Reconciler
	selected hostbox.RecordSelection
	owner    registry.ClaimOwnership
	asked    int // FenceClosed calls
	holds    int // HoldRow calls
	writes   int // the activation path's row writes
}

func newSourceHoldBox(t *testing.T, getenv func(string) string) *sourceHoldBox {
	t.Helper()
	ctx := t.Context()
	b := &sourceHoldBox{t: t, store: release.NewDirStore(t.TempDir())}
	dir := t.TempDir()
	locks := filepath.Join(dir, "locks")
	for _, p := range []string{locks, filepath.Join(dir, "hostguard")} {
		if err := os.Mkdir(p, 0770); err != nil {
			t.Fatal(err)
		}
	}
	obs, err := hostclaim.Read(ctx, b.store, sourceHoldHost)
	if err != nil {
		t.Fatal(err)
	}
	obs, err = hostclaim.Update(ctx, b.store, obs, hostclaim.Adopt(hostclaim.NewHolder{Family: "instance", Key: "apps/acct/app/instances/" + sourceHoldHost + ".json", Account: "acct", App: "app", Host: sourceHoldHost, Region: "ie"}, "box", nil, nil, "adopt", func() string { return "id" }))
	if err != nil {
		t.Fatal(err)
	}
	b.guard = hostguard.Guard{DataDir: dir, LockDir: locks, Claims: hostguard.StoreReader{Store: b.store}}
	if err := b.guard.Activate(ctx, sourceHoldHost, "box", nil); err != nil {
		t.Fatal(err)
	}
	obs, err = hostclaim.Update(ctx, b.store, obs, hostclaim.AdmitWriter(hostclaim.Admission{Box: "box", Mode: "cold", NewGeneration: "g1", Region: "ie", KeepStamp: true}))
	if err != nil {
		t.Fatal(err)
	}
	captured, err := hostguard.Capture(dir, sourceHoldHost)
	if err != nil {
		t.Fatal(err)
	}
	if b.reg, err = registry.Open(filepath.Join(t.TempDir(), "registry.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.reg.Close() })
	b.owner = registry.ClaimOwnership{ClaimIncarnation: captured.Incarnation, ClaimStamp: captured.Stamp, ClaimOwner: "owner-1", ClaimRowID: "row-1"}
	if err := b.reg.Upsert(registry.Route{Host: sourceHoldHost, Status: "ready", Socket: "/run/shop.sock", ClaimOwnership: b.owner}); err != nil {
		t.Fatal(err)
	}
	now := func() time.Time { return time.Unix(100, 0) }
	source := hostbox.WorkSource{Guard: b.guard, Box: "box", Region: "ie", Now: now,
		Policy: hostbox.Policy{Held: func(context.Context, string) (string, error) { return "", nil }, Relocation: func(context.Context, *hostclaim.Claim, hostbox.Selection, hostwrite.Identity) error { return nil }}.Check,
		Local:  func(context.Context, *hostclaim.Claim, hostbox.Selection) error { return nil }}
	h := obs.Claim.Holder
	b.selected = hostbox.RecordSelection{Host: sourceHoldHost, Key: h.Key, ETag: "record-etag", Incarnation: h.Incarnation, Family: h.Family, Layout: "flat", Paths: []string{"shop.example.db"}}
	b.r = hostbox.Reconciler{Claims: b.store, Guard: b.guard, Local: park.Local{Guard: b.guard, Claims: b.store, DataDir: dir, Box: "box"}, Writes: hostwrite.Config{Enabled: true, Selector: source}, Box: "box", Region: "ie", Now: now,
		CheckRecord: func(context.Context, hostbox.RecordSelection) error { return nil },
		CheckLocal:  func(context.Context, hostclaim.Observed, hostbox.RecordSelection) error { return nil },
		CheckHeld:   func(context.Context, hostclaim.Observed, hostbox.RecordSelection) error { return nil }}
	relocationSourceRows(getenv, &b.r, b.guard, b.reg)
	if fence := b.r.FenceClosed; fence != nil {
		b.r.FenceClosed = func(ctx context.Context, o hostclaim.Observed) (bool, error) { b.asked++; return fence(ctx, o) }
	}
	if hold := b.r.HoldRow; hold != nil {
		b.r.HoldRow = func(ctx context.Context, host, op string) error { b.holds++; return hold(ctx, host, op) }
	}
	return b
}

func (b *sourceHoldBox) update(change func(*hostclaim.Claim)) hostclaim.Observed {
	b.t.Helper()
	ctx := b.t.Context()
	obs, err := hostclaim.Read(ctx, b.store, sourceHoldHost)
	if err != nil {
		b.t.Fatal(err)
	}
	obs, err = hostclaim.Update(ctx, b.store, obs, func(c *hostclaim.Claim) error { change(c); return nil })
	if err != nil {
		b.t.Fatal(err)
	}
	return obs
}

// releasing is a drain from "box" to "dst" in releasing, both
// acknowledged.
func (b *sourceHoldBox) releasing() hostclaim.Observed {
	return b.update(func(c *hostclaim.Claim) {
		c.Op = hostclaim.Op{Kind: hostclaim.KindRelocating, ID: "rel-1", Phase: hostclaim.PhaseReleasing, Exec: "box", Participants: []string{"box", "dst"},
			Intent: map[string]string{"region": "ie", "reason": "drain", "source_box": "box", "target_box": "dst"}, Journal: map[string]string{"exec_ack.box": "{}", "exec_ack.dst": "{}"}}
	})
}

// closeFence is root beginning the source's release stop: the durable
// admission fence in the guard record (hostguard.Guard.BeginFence).
func (b *sourceHoldBox) closeFence() {
	b.t.Helper()
	ctx := b.t.Context()
	captured, err := hostguard.Capture(b.guard.DataDir, sourceHoldHost)
	if err != nil {
		b.t.Fatal(err)
	}
	obs, err := hostclaim.Read(ctx, b.store, sourceHoldHost)
	if err != nil {
		b.t.Fatal(err)
	}
	target := hostguard.FenceTarget{FenceID: "fence-1", Host: sourceHoldHost, Incarnation: captured.Incarnation, Stamp: captured.Stamp, Session: obs.Claim.Holder.Session,
		Op: "rel-1", Phase: hostclaim.PhaseReleasing, Box: "box", Enrollment: "enrollment-1", BootID: "boot", ControllerID: "ctl", ClaimETag: obs.ETag, DirectoryRevision: "4"}
	if _, err := b.guard.BeginFence(ctx, target); err != nil {
		b.t.Fatal(err)
	}
}

func (b *sourceHoldBox) install(dry bool) error {
	sel := b.selected
	sel.DryRun = dry
	return b.r.Install(b.t.Context(), sel, func() error { b.writes++; return nil })
}

func (b *sourceHoldBox) row() *registry.Route {
	b.t.Helper()
	row, err := b.reg.Get(sourceHoldHost)
	if err != nil {
		b.t.Fatal(err)
	}
	return row
}

func (b *sourceHoldBox) guardRecord() []byte {
	b.t.Helper()
	raw, err := os.ReadFile(filepath.Join(b.guard.DataDir, "hostguard", sourceHoldHost+".json"))
	if err != nil {
		b.t.Fatal(err)
	}
	return raw
}

// retireRow is the source's park-local retiring its row: the typed
// retirement's registry step (hostbox.RegistryRows, the one park-local
// row write), by the row's claim ownership, held or not.
func (b *sourceHoldBox) retireRow() {
	b.t.Helper()
	rows := hostbox.RegistryRows{Registry: b.reg, Inventory: hostbox.RetirementInventory{Host: sourceHoldHost, Captured: hostguard.Captured{Incarnation: b.owner.ClaimIncarnation, Stamp: b.owner.ClaimStamp}, Ownership: b.owner.ClaimOwner}}
	route := hostbox.Artifact{Kind: hostbox.ArtifactRoute, Root: "registry", Name: sourceHoldHost, Owner: b.owner.ClaimOwner, RowID: b.owner.ClaimRowID}
	if err := rows.RetireRowsJournal(b.t.Context(), "retire-1", b.owner.ClaimOwner, []hostbox.Artifact{route}, func(json.RawMessage) error { return nil }); err != nil {
		b.t.Fatalf("the park-local's row retirement: %v", err)
	}
}

func regionHA(on bool) func(string) string {
	return func(k string) string {
		if k == "CARLOS_REGION_HA" && on {
			return "1"
		}
		return ""
	}
}

// complete is the target's probe passing and root's stop of the probe
// session, then the real serving CAS (hostclaim.CompleteRelocation),
// which queues the source's park-local unless a fence discharged it.
func (b *sourceHoldBox) complete() hostclaim.Observed {
	b.t.Helper()
	b.update(func(c *hostclaim.Claim) {
		h := c.Holder
		h.Stamp, h.Session, h.Generation, h.WriterBox = h.Stamp+5, h.Session+1, "P1", "dst"
		h.Admissions = append(h.Admissions, hostclaim.AdmissionRecord{Session: h.Session, Box: "dst", Generation: "P1", Predecessor: "g1", Mode: "cold", Region: "ie"})
		probe, _ := json.Marshal(hostclaim.Probe{Box: "dst", Session: h.Session, At: time.Unix(90, 0).UTC()})
		stop, _ := json.Marshal(hostclaim.ProbeStop{Box: "dst", Session: h.Session, Receipt: "probe-fence-1", ReceiptSHA256: strings.Repeat("a", 64)})
		c.Op.Phase, c.Op.Exec = hostclaim.PhaseRelocatingProbing, "dst"
		c.Op.Journal["probe"], c.Op.Journal["probe_stop"] = string(probe), string(stop)
	})
	ctx := b.t.Context()
	obs, err := hostclaim.Read(ctx, b.store, sourceHoldHost)
	if err != nil {
		b.t.Fatal(err)
	}
	n := 0
	obs, err = hostclaim.Update(ctx, b.store, obs, hostclaim.CompleteRelocation("rel-1", func() string { n++; return "id-" + strconv.Itoa(n) }))
	if err != nil {
		b.t.Fatalf("the serving CAS: %v", err)
	}
	if obs.Claim.Op.Kind != hostclaim.KindServing || obs.Claim.Op.Exec != "dst" || !hostclaim.OwesLocal(obs.Claim, "box") {
		b.t.Fatalf("after the completion: op %+v obligations %+v", obs.Claim.Op, obs.Claim.Obligations)
	}
	return obs
}

// leaves asserts reconcile, dry run or not, refuses with nothing done:
// the row exactly as before, the fence not asked, nothing held or
// written, and the guard record as it was.
func (b *sourceHoldBox) leaves(what string, before registry.Route, record []byte) {
	b.t.Helper()
	asked, holds, writes := b.asked, b.holds, b.writes
	for _, dry := range []bool{true, false} {
		if err := b.install(dry); !errors.Is(err, hostbox.ErrChanged) {
			b.t.Fatalf("%s (dry run %v): %v", what, dry, err)
		}
	}
	if got := b.row(); got == nil || *got != before || b.asked != asked || b.holds != holds || b.writes != writes || !bytes.Equal(b.guardRecord(), record) {
		b.t.Fatalf("%s: row %+v (was %+v) fence asked %d holds %d writes %d", what, got, before, b.asked-asked, b.holds-holds, b.writes-writes)
	}
}

// Task 10b test 3. The completion: the source's row, held at its fence's
// close, stays held through the real serving CAS. Reconcile neither
// renews nor releases it (the source is no longer a participant, and
// reconcile under a serving claim is main's), and the completion queues
// the source's park-local, whose retirement deletes the held row by its
// ownership: that ends the hold, and nothing is minted after. A failover
// from a fenced source: the source is on lost, so reconcile neither asks
// its fence nor holds its row, whether the row was ready or already held
// when the box was fenced, both while the failover runs and after its
// completion queues the park-local; the row is left exactly as it was,
// and the park-local's retirement removes it.
func TestRelocationSourceHoldEndsWithTheCompletionOrTheParkLocal(t *testing.T) {
	t.Run("completion", func(t *testing.T) {
		b := newSourceHoldBox(t, regionHA(true))
		b.releasing()
		b.closeFence()
		if err := b.install(false); err != nil {
			t.Fatalf("the fenced source's hold: %v", err)
		}
		held := *b.row()
		if held.Status != "relocating" || held.HoldOp != "rel-1" || b.holds != 1 {
			t.Fatalf("held row %+v holds %d", held, b.holds)
		}
		b.complete()
		b.leaves("the source after the completion", held, b.guardRecord())
		b.retireRow()
		holds := b.holds
		if err := b.install(false); !errors.Is(err, hostbox.ErrChanged) || b.row() != nil || b.holds != holds {
			t.Fatalf("after the park-local: %v row %+v holds %d", err, b.row(), b.holds-holds)
		}
	})
	for _, fencedHeld := range []bool{false, true} {
		name := "failover, row ready when fenced"
		if fencedHeld {
			name = "failover, row already held when fenced"
		}
		t.Run(name, func(t *testing.T) {
			b := newSourceHoldBox(t, regionHA(true))
			b.releasing()
			if fencedHeld {
				b.closeFence()
				if err := b.install(false); err != nil {
					t.Fatalf("the fenced source's hold: %v", err)
				}
			}
			before, record := *b.row(), b.guardRecord()
			// hostclaim.FenceSource on a source terminated before its
			// release is journaled: a failover in pinning, the source off
			// the participants and on lost, its fence journaled.
			b.update(func(c *hostclaim.Claim) {
				c.Op.Phase, c.Op.Exec, c.Op.Participants = hostclaim.PhasePinning, "none", []string{"dst"}
				c.Op.Journal["reason"], c.Op.Journal["fence.box"] = hostclaim.ReasonFailover, `{"key":"fences/box.json"}`
				c.Lost = append(c.Lost, "box")
			})
			b.leaves("the fenced source during the failover", before, record)
			// No qualified discharge: the completion queues its park-local.
			b.complete()
			b.leaves("the fenced source after the failover's completion", before, record)
			b.retireRow()
			if got := b.row(); got != nil {
				t.Fatalf("the park-local left the row: %+v", got)
			}
		})
	}
}

// Task 10b test 4. With CARLOS_REGION_HA off, or any value that is not
// true, relocationSourceRows sets neither hook and reconcile is main's:
// the serving executor writes its row through the activation path, and a
// relocating claim is refused by Serving with the row, the claim and the
// guard record unchanged, even once the source's fence has closed. With
// it on, the same box holds the row at the fence's close.
func TestRelocationSourceHoldFollowsTheFlag(t *testing.T) {
	for _, v := range []string{"", "0", "false", "off", "yes please", "1", "true"} {
		on := v == "1" || v == "true"
		t.Run("CARLOS_REGION_HA="+v, func(t *testing.T) {
			b := newSourceHoldBox(t, func(k string) string {
				if k == "CARLOS_REGION_HA" {
					return v
				}
				return ""
			})
			if (b.r.FenceClosed != nil) != on || (b.r.HoldRow != nil) != on {
				t.Fatalf("hooks set %v %v with the flag %q", b.r.FenceClosed != nil, b.r.HoldRow != nil, v)
			}
			if err := b.install(false); err != nil || b.writes != 1 {
				t.Fatalf("the serving executor: %v writes %d", err, b.writes)
			}
			b.releasing()
			b.closeFence()
			before, record := *b.row(), b.guardRecord()
			obs, err := hostclaim.Read(t.Context(), b.store, sourceHoldHost)
			if err != nil {
				t.Fatal(err)
			}
			if on {
				if err := b.install(false); err != nil {
					t.Fatalf("region HA on: %v", err)
				}
				if got := b.row(); got.Status != "relocating" || got.HoldOp != "rel-1" {
					t.Fatalf("region HA on: row %+v", got)
				}
				return
			}
			for _, dry := range []bool{true, false} {
				if err := b.install(dry); !errors.Is(err, hostbox.ErrChanged) {
					t.Fatalf("region HA off (dry run %v): %v", dry, err)
				}
			}
			now, err := hostclaim.Read(t.Context(), b.store, sourceHoldHost)
			if err != nil {
				t.Fatal(err)
			}
			if got := b.row(); *got != before || b.writes != 1 || now.ETag != obs.ETag || !bytes.Equal(b.guardRecord(), record) {
				t.Fatalf("region HA off changed something: row %+v (was %+v) writes %d claim %v", got, before, b.writes, now.ETag != obs.ETag)
			}
		})
	}
}
```

`internal/host/relocationsourcehold_linux_test.go` (new):

```go
//go:build linux

package host

import (
	"os"
	"testing"
)

// Task 10b: the box's claim assembly is where its Reconciler is built
// (OpenProductionClaimAssembly, whose adapter ClaimAssembly.Build copies).
// It sets FenceClosed and HoldRow with CARLOS_REGION_HA on, and neither
// with it off, so reconcile there is main's.
func TestProductionClaimAssemblySetsTheSourceHoldOnlyWithRegionHA(t *testing.T) {
	for _, v := range []string{"", "0", "1"} {
		on := v == "1"
		t.Run("CARLOS_REGION_HA="+v, func(t *testing.T) {
			t.Setenv("CARLOS_REGION_HA", v)
			store, resources, owners, legacy := fix4JournalFixture(t)
			if err := os.Remove(legacy); err != nil {
				t.Fatal(err)
			}
			assembly, err := OpenProductionClaimAssembly(t.Context(), store, resources, owners)
			if err != nil {
				t.Fatal(err)
			}
			defer assembly.Close(t.Context())
			r := assembly.Reconcile.Reconciler
			if (r.FenceClosed != nil) != on || (r.HoldRow != nil) != on {
				t.Fatalf("CARLOS_REGION_HA=%q: FenceClosed set %v, HoldRow set %v", v, r.FenceClosed != nil, r.HoldRow != nil)
			}
		})
	}
}
```

- [ ] **Step 2: Run them to see them fail**

Run:

```bash
nice -n 19 go test ./internal/hostbox/ -count=1 -run '^(TestReconcileHoldsTheSourcesRowAtItsFencesClose|TestReconcileSourceHoldNeverTakesAnotherOpsRow|TestReconcileHoldsTheSourceWhenItsFirstPassAfterTheFenceIsAtInstalling|TestCensusCheckHeldRefusesAContradictingOrMissingSourceInventory)$'
```

Expected: FAIL to compile: `undefined: AdmissionFenceClosed`, `undefined: RegistryHoldRow`, `CheckHeld undefined`. (`./internal/host/` fails to compile the same way, with `undefined: relocationSourceRows`.)

- [ ] **Step 3: The guard's fence, the hold write and the hold-only check**

`internal/hostbox/relocationsource.go` (new):

```go
package hostbox

import (
	"context"
	"fmt"

	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostguard"
	"github.com/carlosframework/platform/internal/registry"
)

// AdmissionFenceClosed is Reconciler.FenceClosed over this box's host
// guard (region HA §5.3, R5-3): whether the host's admission is closed
// for the installation the guard record has active, on the claim
// observed, read exactly as With reads it (hostguard.Guard.AdmissionFenced).
// Root writes that fence durably when it begins the source's stop
// (hostguard.Guard.BeginFence, before any privileged stop work), so it
// survives an agent restart and a completed stop still reads closed. It
// is not the activator's in-process fence (FenceAndStopAs), which a
// restart empties. A record that cannot be read, or a claim for another
// host or incarnation, is an error, never "open": absence is never
// evidence, and the Reconciler then keeps every row and mints none. It
// takes no lock: Install asks it outside the host lock and holdOnly
// under it, and the record is replaced atomically.
func AdmissionFenceClosed(g hostguard.Guard) func(context.Context, hostclaim.Observed) (bool, error) {
	return func(ctx context.Context, o hostclaim.Observed) (bool, error) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		captured, err := hostguard.Capture(g.DataDir, o.Host)
		if err != nil {
			return false, err
		}
		return g.AdmissionFenced(o.Host, o.Claim, captured)
	}
}

// RegistryHoldRow is Reconciler.HoldRow over this box's registry (R5-3):
// it keeps the host's existing row held for op in "relocating", a status
// the edge never serves (registry.HoldStatuses), with registry.SetHoldIf
// expecting the row unheld, the conditional write moves' holdExisting
// makes. A row already held for op is a replay and is left exactly as it
// is: nothing is written. A row another op holds is never taken, and
// neither is one whose hold changed between the read and the write
// (SetHoldIf matches only an unheld row): both are ErrChanged with
// nothing written, and the next pass judges afresh. No row is ErrChanged
// and nothing is minted (ruling 17); a row that cannot be read is its
// error. Neither is ever "held". The write sets status and hold_op only,
// so the row's claim ownership stays as it was and the park-local's
// retirement, which deletes by ownership whatever the hold, still finds
// it.
func RegistryHoldRow(reg *registry.Registry) func(context.Context, string, string) error {
	return func(ctx context.Context, host, op string) error {
		if reg == nil || host == "" || op == "" {
			return ErrUnsupported
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		row, err := reg.Get(host)
		if err != nil {
			return err
		}
		switch {
		case row == nil:
			return fmt.Errorf("%w: %s has no row to hold for %s", ErrChanged, host, op)
		case row.HoldOp == op && registry.IsHold(row.Status):
			return nil
		case row.HoldOp != "":
			return fmt.Errorf("%w: %s's row is held by %q, not %s", ErrChanged, host, row.HoldOp, op)
		}
		held, err := reg.SetHoldIf(host, "relocating", op, "")
		if err != nil {
			return err
		}
		if !held {
			return fmt.Errorf("%w: %s's row changed before it was held for %s", ErrChanged, host, op)
		}
		return nil
	}
}
```

`CheckHeld` goes directly before `CheckLocal`.

`internal/hostbox/empty_census.go`, replace:

```go
func (c EmptyInstallationCensus) CheckLocal(ctx context.Context, obs hostclaim.Observed, selected RecordSelection) error {
```

with:

```go
// CheckHeld is the hold-only path's local check (region HA R5-3; Astra
// Task 10b round 1): the row this box would hold for a relocation must be
// its own existing installation's, for the record's incarnation. It reads
// the host's row and that installation's inventory at the row's own stamp,
// never at the claim holder's: a relocation's source is held after
// ToInstalling has moved holder.stamp to the target's install stamp, which
// this box never had, and CheckLocal would ask for that. It writes nothing
// and grants nothing: holding is not installing. The directory revision is
// not compared: it says which roster admitted the installation, and a hold
// needs only that the installation is this box's. Absence is never
// evidence: no row is ErrChanged (there is nothing to hold); a row with no
// valid ownership, no complete inventory of this box and enrollment at its
// stamp, or a route entry that does not name exactly its owner and row
// identity, is ErrTypedInventory; a read failure is its error.
func (c EmptyInstallationCensus) CheckHeld(ctx context.Context, obs hostclaim.Observed, selected RecordSelection) error {
	if c.Inventory == nil || c.Registry == nil || obs.Claim == nil || obs.Claim.Holder == nil || c.Box == "" || c.Enrollment == "" {
		return ErrUnsupported
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if obs.Host != selected.Host || selected.Incarnation == "" || obs.Claim.Holder.Incarnation != selected.Incarnation {
		return ErrChanged
	}
	row, err := c.Registry.Get(selected.Host)
	if err != nil {
		return err
	}
	if row == nil {
		return ErrChanged
	}
	own := row.ClaimOwnership
	if !own.Valid() || own.ClaimIncarnation != selected.Incarnation {
		return ErrTypedInventory
	}
	in, err := c.Inventory.ReadInstallation(ctx, selected.Host, own.ClaimIncarnation, own.ClaimStamp)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrTypedInventory
	}
	if err != nil {
		return err
	}
	if !in.Complete || in.Host != selected.Host || in.Incarnation != own.ClaimIncarnation || in.InstallationStamp != own.ClaimStamp || in.Box != c.Box || in.Enrollment != c.Enrollment {
		return ErrTypedInventory
	}
	routes := 0
	for _, e := range in.Entries {
		if e.Kind != "route" || e.RelativePath != selected.Host {
			continue
		}
		routes++
		if e.Ownership != own.ClaimOwner || e.RowIdentity != own.ClaimRowID || e.Materialization != "materialized" {
			return ErrTypedInventory
		}
	}
	if routes != 1 {
		return ErrTypedInventory
	}
	return nil
}

func (c EmptyInstallationCensus) CheckLocal(ctx context.Context, obs hostclaim.Observed, selected RecordSelection) error {
```

`internal/hostbox/reconcile.go`: the `Reconciler` fields from `CheckLocal` to the end of the struct (`CheckHeld` added; the hooks' comments say who sets them).

`internal/hostbox/reconcile.go`, replace:

```go
	// CheckLocal includes complete census and journal recovery before initialization.
	CheckLocal func(context.Context, hostclaim.Observed, RecordSelection) error
	// Adopt is Plan 5's #232 backfill coordinator, never a second adoption rule.
	Adopt func(context.Context, RecordSelection) (hostclaim.Observed, error)
	// FenceClosed reports whether this box's admission fence for the host
	// is closed on the claim given (region HA §5.3: the source in
	// releasing is ready until then). It is asked only where the row
	// decision depends on it (rowDecision). It is called under the host lock
	// and must not take it (hostguard.Guard.AdmissionFenced). nil: never
	// closed, today's behaviour. An error keeps rows and mints none (C6).
	FenceClosed func(context.Context, hostclaim.Observed) (bool, error)
	// HoldRow keeps an existing row held for an operation without
	// installation authority (ruling 17); 6b's adapter supplies it.
	HoldRow func(ctx context.Context, host, holdOp string) error
```

with:

```go
	// CheckLocal includes complete census and journal recovery before initialization.
	CheckLocal func(context.Context, hostclaim.Observed, RecordSelection) error
	// CheckHeld is the hold-only path's local check, in CheckLocal's place
	// there: this box's own existing installation for the row it would
	// hold, never the claim holder's stamp (Task 10b, Astra round 1).
	// Production: EmptyInstallationCensus.CheckHeld, which
	// ReconcileAdapter.Install sets from its census. nil refuses the hold.
	CheckHeld func(context.Context, hostclaim.Observed, RecordSelection) error
	// Adopt is Plan 5's #232 backfill coordinator, never a second adoption rule.
	Adopt func(context.Context, RecordSelection) (hostclaim.Observed, error)
	// FenceClosed reports whether this box's admission fence for the host
	// is closed on the claim given (region HA §5.3: the source in
	// releasing is ready until then). It is asked only where the row
	// decision depends on it (rowDecision). It is called under the host lock
	// and must not take it (hostguard.Guard.AdmissionFenced). nil: never
	// closed, today's behaviour. An error keeps rows and mints none (C6).
	// Production: AdmissionFenceClosed, region HA on only (Task 10b).
	FenceClosed func(context.Context, hostclaim.Observed) (bool, error)
	// HoldRow keeps an existing row held for an operation without
	// installation authority (ruling 17). Production: RegistryHoldRow,
	// region HA on only (Task 10b).
	HoldRow func(ctx context.Context, host, holdOp string) error
```

`relocationAware`'s comment:

`internal/hostbox/reconcile.go`, replace:

```go
// relocationAware is region HA on: Task 10 sets FenceClosed and HoldRow
// only with CARLOS_REGION_HA. With neither, reconcile is today's: the
// serving executor alone (Serving), and no hold-only path.
```

with:

```go
// relocationAware is region HA on: Task 10b sets FenceClosed and HoldRow
// only with CARLOS_REGION_HA (host's relocationSourceRows). With neither,
// reconcile is today's: the serving executor alone (Serving), and no
// hold-only path.
```

The end of `checkOn`: the hold-only path takes `CheckHeld` in `CheckLocal`'s place.

`internal/hostbox/reconcile.go`, replace:

```go
	if err := r.CheckRecord(ctx, selected); err != nil {
		return err
	}
	return r.CheckLocal(ctx, obs, selected)
}
```

with:

```go
	if err := r.CheckRecord(ctx, selected); err != nil {
		return err
	}
	if holdOnly {
		// Holding is not installing (Task 10b, Astra round 1): the source
		// at installing or later is held against its own installation,
		// which CheckHeld checks; CheckLocal would ask for the holder's
		// stamp, the target's, and refuse for good.
		if r.CheckHeld == nil {
			return ErrUnsupported
		}
		return r.CheckHeld(ctx, obs, selected)
	}
	return r.CheckLocal(ctx, obs, selected)
}
```

`holdOnly`'s comment:

`internal/hostbox/reconcile.go`, replace:

```go
// holdOnly keeps an existing row held for the operation, with no
// installation authority: the write is conditional on the row's recorded
// ownership and its observed hold (6b's registry.SetClaimHold, through
// HoldRow), under the host's flock. The decision is remade on a fresh
// read under that lock. ErrChanged when there is no row: nothing is
// minted.
```

with:

```go
// holdOnly keeps an existing row held for the operation, with no
// installation authority: the write is conditional on the row's observed
// hold (registry.SetHoldIf, through RegistryHoldRow), under the host's
// flock. The decision is remade on a fresh read under that lock.
// ErrChanged when there is no row: nothing is minted.
```

`ReconcileAdapter.Install` sets the hold-only check from its census, after its record check:

`internal/hostbox/reconcile_adapter.go`, replace:

```go
		if priorCheck != nil {
			return priorCheck(ctx, selected)
		}
		return nil
	}
```

with:

```go
		if priorCheck != nil {
			return priorCheck(ctx, selected)
		}
		return nil
	}
	if reconciler.CheckHeld == nil && a.Census != nil {
		// The hold-only path's local check is the census's own (Task 10b).
		reconciler.CheckHeld = a.Census.CheckHeld
	}
```

- [ ] **Step 4: Wire the hooks where the box's reconciler is built**

`internal/host/relocationsourcehold.go` (new):

```go
package host

import (
	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostguard"
	"github.com/carlosframework/platform/internal/registry"
)

// relocationSourceRows sets the box's Reconciler hooks for region HA
// §5.3 (R5-3, Task 10b), with CARLOS_REGION_HA on only: FenceClosed reads
// this box's admission fence for the host from the host guard
// (hostbox.AdmissionFenceClosed), and HoldRow holds the row for the op in
// "relocating" (hostbox.RegistryHoldRow). The source in releasing is then
// held at its fence's close, and every other relocating participant keeps
// an existing row held. Nothing here releases a source's hold: the
// fenced installation never serves again, so the completion queues the
// source's park-local (hostclaim.CompleteRelocation), whose retirement
// deletes the row by ownership, held or not. With the flag off both hooks
// stay nil and reconcile is main's: Serving alone, which refuses every
// relocating claim with every row unchanged.
func relocationSourceRows(getenv func(string) string, r *hostbox.Reconciler, guard hostguard.Guard, reg *registry.Registry) {
	if r == nil {
		return
	}
	r.FenceClosed, r.HoldRow = nil, nil
	if getenv == nil || !regionHAEnabled(getenv) {
		return
	}
	r.FenceClosed = hostbox.AdmissionFenceClosed(guard)
	r.HoldRow = hostbox.RegistryHoldRow(reg)
}
```

In `OpenProductionClaimAssembly`, directly after the `ReconcileAdapter` is constructed (`ClaimAssembly.Build` already sets `Reconcile.Census`, which the adapter's `Install` turns into `CheckHeld`):

`internal/host/claimconstruction.go`, replace:

```go
	reconcile := &hostbox.ReconcileAdapter{Registry: r.Registry, Inventory: inventory, Retirement: hostbox.TypedRetirement{JournalDir: claimRetireJournalDir(r.Mode, r.DataDir)}}
```

with:

```go
	reconcile := &hostbox.ReconcileAdapter{Registry: r.Registry, Inventory: inventory, Retirement: hostbox.TypedRetirement{JournalDir: claimRetireJournalDir(r.Mode, r.DataDir)}}
	// Region HA R5-3 (Task 10b): the source's row held at its fence's
	// close, with CARLOS_REGION_HA on only. Build copies the adapter and
	// sets the reconciler's other fields; it keeps these two.
	relocationSourceRows(claimEntryEnv(ctx), &reconcile.Reconciler, guard, r.Registry)
```

- [ ] **Step 5: Run the tests**

Run:

```bash
nice -n 19 go test ./internal/hostbox/ -count=1 -run '^(TestReconcileHoldsTheSourcesRowAtItsFencesClose|TestReconcileSourceHoldNeverTakesAnotherOpsRow|TestReconcileHoldsTheSourceWhenItsFirstPassAfterTheFenceIsAtInstalling|TestCensusCheckHeldRefusesAContradictingOrMissingSourceInventory|TestReconcile|TestEmptyInstallationCensus)'
nice -n 19 go test ./internal/registry/ -count=1 -run '^(TestSetHoldIfRelocatingNeverTakesAnotherOpsRow|TestRelocatingIsAHoldStatus)$'
nice -n 19 go test ./internal/host/ -count=1 -run '^(TestRelocationSourceHold|TestProductionClaimAssemblySetsTheSourceHold)'
```

Expected: PASS. The task's tests open no socket and pass inside the sandbox. Then the gate in Global Constraints, with `GOOS=windows go vet` of `./internal/host/` and `./internal/registry/` (hostbox's windows vet fails at the base already, at `plan9_fix2_minors_test.go:100`, which this task does not touch).

**Compile and test record (rev 5.4.1).** In a throwaway copy of the branch at 1d6e75a5 (code as after c9b51c47; the commits since add only plans and reviews), with `GOFLAGS=-buildvcs=false`, niced: `go build ./...` clean; `go vet` of host, hostbox and registry clean; `gofmt -l` empty; the eight tests above pass; the whole `internal/hostbox`, `internal/registry` and `internal/host` packages pass (outside the sandbox with `TMPDIR=/tmp/k`); `GOOS=darwin`, `GOOS=windows` and `GOARCH=arm64` builds of `./...` clean; `GOOS=windows go vet` of host and registry clean, and `GOOS=darwin go vet` of all three clean. The code in this section was then pulled back out of the text into a second copy of the branch and found identical, file for file, to the copy that was checked. Each guard was mutated in the copy and the task's tests run again:

| Mutation | Caught by |
|---|---|
| The replay check removed (`row.HoldOp == op`) | `TestReconcileSourceHoldNeverTakesAnotherOpsRow` |
| The explicit other-op refusal removed and the write made unconditional (`SetHold`) | `TestReconcileSourceHoldNeverTakesAnotherOpsRow` |
| No row answered as held | `TestReconcileSourceHoldNeverTakesAnotherOpsRow` |
| An unreadable row answered as held | `TestReconcileSourceHoldNeverTakesAnotherOpsRow` |
| An unreadable fence answered as open | `TestReconcileHoldsTheSourcesRowAtItsFencesClose` |
| The fence always closed | `TestReconcileHoldsTheSourcesRowAtItsFencesClose` |
| The fence never closed | both hostbox fence tests, `TestRelocationSourceHoldEndsWithTheCompletionOrTheParkLocal`, `TestRelocationSourceHoldFollowsTheFlag` |
| The hold status changed (`moving` for `relocating`) | `TestReconcileHoldsTheSourcesRowAtItsFencesClose`, `TestRelocationSourceHoldEndsWithTheCompletionOrTheParkLocal`, `TestRelocationSourceHoldFollowsTheFlag` |
| The `CARLOS_REGION_HA` gate removed from `relocationSourceRows` | `TestRelocationSourceHoldFollowsTheFlag`, `TestProductionClaimAssemblySetsTheSourceHoldOnlyWithRegionHA` |
| The call in `OpenProductionClaimAssembly` removed | `TestProductionClaimAssemblySetsTheSourceHoldOnlyWithRegionHA` |
| `SetHoldIf`'s `hold_op` guard dropped from its statement | `TestSetHoldIfRelocatingNeverTakesAnotherOpsRow` |
| The hold-only path back on `CheckLocal` (Astra round 1's finding) | `TestReconcileHoldsTheSourceWhenItsFirstPassAfterTheFenceIsAtInstalling` |
| The adapter not setting `CheckHeld` | `TestReconcileHoldsTheSourceWhenItsFirstPassAfterTheFenceIsAtInstalling` |
| A nil `CheckHeld` allowing the hold | `TestReconcileHoldsTheSourcesRowAtItsFencesClose` |
| `CheckHeld` reading the holder's stamp instead of the row's | both round 1 tests |
| `CheckHeld` accepting a missing inventory | `TestCensusCheckHeldRefusesAContradictingOrMissingSourceInventory` |
| `CheckHeld` not comparing box and enrollment | `TestCensusCheckHeldRefusesAContradictingOrMissingSourceInventory` |
| `CheckHeld` not comparing the route entry's owner and row identity | `TestCensusCheckHeldRefusesAContradictingOrMissingSourceInventory` |
| `CheckHeld` not comparing the incarnation | `TestCensusCheckHeldRefusesAContradictingOrMissingSourceInventory` |
| `CheckHeld` answering no row, or an unreadable registry, as held | `TestCensusCheckHeldRefusesAContradictingOrMissingSourceInventory` |

One mutation survives, by design: removing only the explicit other-op refusal (`row.HoldOp != ""`) leaves `SetHoldIf`'s own guard, which still refuses, so the behaviour is unchanged; the explicit case gives the clearer error. The second row of the table shows the test catches the takeover once that guard is gone too.

- [ ] **Step 6: Commit**

```bash
git add internal/hostbox/relocationsource.go internal/host/relocationsourcehold.go internal/hostbox/reconcile_relocation_source_test.go internal/hostbox/reconcile_relocation_source_census_test.go internal/host/relocationsourcehold_test.go internal/host/relocationsourcehold_linux_test.go internal/hostbox/reconcile.go internal/hostbox/empty_census.go internal/hostbox/reconcile_adapter.go internal/host/claimconstruction.go internal/hostbox/reconcile_relocation_test.go internal/registry/relocating_test.go
git commit -m "host: with region HA on, the source's row is held for its relocation once this box's admission fence for the host closes, checked against the source's own installation, and only the source's park-local ends that hold (R5-3)

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

**Gate:** relocation is not switched on anywhere until this task has landed and its tests pass.

### Task 11: The merge gate (L18)

Unchanged from the 1b-next plan's Task 11 (L13558-13586), with the model at `origin/region-ha-two-box-build` (e814ece3 keeps the landing's op id). Add to the joint round's list: the committed-landing conversion on both sides of the commit; the one-cold-restart completion by ruling 49's sequence, through the serving wake's N6 handover with C10; a drain under ruling 28's order; a probe-failed target with C1 open going `stuck` at the deadline and never queuing an obligation; a target replaced mid-install keeping main's denial until its `park-local` (C6); and no attempt counted while root refuses the kind (ruling 48).

- [ ] **Step 1: Confirm the joint round has passed** (as L13562-13566; stop otherwise and record the gap on amadan #236), and that the per-task tests of Tasks 8a to 10 pass at the branch tip (their "Run the tests" steps).
- [ ] **Step 2: Run the branch gate** once, outside the sandbox: `K=$(mktemp -d /tmp/k.XXXX) && go build ./... && TMPDIR=$K nice -n 19 make test; rm -rf "$K"`, then the three cross-builds and `GOOS=windows go vet` of the touched packages.
- [ ] **Step 3: Push and read CI**: `git push origin region-ha-1b-next-build && amadan ci status carlos/platform -branch region-ha-1b-next-build`. Merging is Paul's, through `amadan branch merge`, after re-merging main and waiting for CI on the merged tip.

---

## After this plan

| What | Waits for |
|---|---|
| Drains (`reason: drain`, `rebalance`) | C1 |
| Switching relocation on anywhere | Every switch-on gate in Task 10 step 9's activation record (rev 5.4): C10 and C12 confirmed on #236, C8 with O1 and W5, M3, W3, W4 with C14, the instance-key plan rolled, Task 10b landed (R5-3), the two-box run on dev (checklist item 12), Task 11 after J2 |
| More than one probe attempt per target | C11. Its follow-up also moves `relocationAdmit`'s install-manifest read and ProbeWake's non-probe errors before the count (final review minor 11; Task 8d's R1 and R2): today an attempt spent on transient I/O after `BeginProbeAttempt` is an attempt, so three attempts are not three probes |
| A shorter denial for an excluded target | C6 |
| The install's three actions under the claim's own Policy | C9 |
| Moves' relay directories classified by moves | M-K25 (N11 until then) |
| The zero-downtime completion through `relocating/serving` | Task 11's round; a follow-up plan |
| A region-scoped claim listing for the full pass | A plan note (final review minor 12): with region HA on, every box lists and reads every claim under `control/hosts/` every 30 s, deployment-wide, as designed for replay; when the deployment outgrows that, the pass lists its region's hosts, which needs a region-keyed index the claim does not have today |
| The L21 instance key's platform side | its own plan, rastrillo #66 |
| Automatic discharge of a fenced box's chores | roster entries with `enrolled_at` |
| Starting relocations: `carlos ops host relocate`, the console's view, spec 3's placer, with `Worker.Start`'s app admission and census | Paul's copy review; spec 3 (ruling 72) |
| `control/relocations/` create-only policy | a tofu change (ruling 5) |

## What cannot be planned yet

- **C10's and C12's answers.** Their code is committed (Tasks 9 and 8a); the claim confirms or refuses each on #236.
- **The two-box end-to-end run** (R5-4) needs a two-box harness and an activator test service; until one exists it is checklist item 12 and Task 11's joint round.
- **W1, W2 and W4** are observable only on a box.

## Unresolved in rev 5.3

- **R5-2.** Rev 3's ported lifecycle property (ruling 63) stays withdrawn. The successor case Astra named is now prevented (ruling 77) and tested through the real start transitions; other interleavings the property explored are covered only by the per-hop tests.
- **R5-3.** Accepted while dormant; Task 10b is written (rev 5.4) and must land, with its tests passing, before activation (ruling 79).
- **R5-4.** Accepted as an explicit activation gate (checklist item 12), with no claim that the per-hop tests are equivalent integration coverage.
- **M-K25** is a new moves ask; N11 is its committed fallback.
- **C10** is committed as region HA code; the claim session's confirmation is outstanding.
- **C12** (N13, `StartGuard`'s completion barrier) is committed in Task 8a; the claim session's confirmation is outstanding.
- **The loss path in claim mode** (ruling 82, checklist item 19): today it is a termination followed by a failover start, and that start needs a starter (`Worker.Start`'s operator door or spec 3's placer), which this plan does not build. The console's `declare-lost` is refused in claim mode until the claim supplies its scoped writer.

## Self-review

- **Spec coverage.** §5.8 release (8a), pin and build (8b), local install and receipt (8c), probe admission with `KeepStamp`, `PredecessorCertified`, P opened once, P's marker (8d), the end of the probe and the serving restart (9), who acts and the passes (10); §5.3 under ruling 31 (reconcile leaves relocating rows, R5-1; the source's hold is Task 10b); §6 and §8 as the checklist (10); L18 (11).
- **Order.** No task uses a symbol a later task introduces: each task's code compiled and its tests passed at its own commit (the rev 5.1 record). Task 10b is written (rev 5.4) and checked in a throwaway copy, not yet built on the branch; nothing depends on it.
- **Placeholders.** None. Every function has its body and every test asserts behaviour; the withdrawn tests are named in R5-2 and R5-4.
- **Type consistency.** `RelocationEffects`' fields are 8a's; `RelocationAssemblyConfig` is 8a's, extended by 8c (`OptDir`, the two seams) and 9 (`Discharge`); `relocationOpDir` names every op journal; `CertifiedFor` is shared by the participant and 8d; `MintHeld(rec, captured, status, op)` is called by 8c only; `ProbeStop` by the participant, 9 and N6; `writerSessionReceipt` by 9's stop and N6.
- **Dependencies.** Every open ask is in the dependency table with a fallback or an explicit activation gate. C7 is withdrawn.
