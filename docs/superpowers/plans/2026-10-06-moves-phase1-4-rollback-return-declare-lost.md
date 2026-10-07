# Moves Phase 1, Plan 4: Rollback, Return Lane and Declare-Lost Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking. **Task 9 needs claim Plan 6 (`feat/hostclaim-box`); Task 10 needs claim Plan 8 (`feat/hostclaim-leases`)**; Tasks 1 to 8 do not.

**Goal:** Bring an instance back to its source automatically when the target cannot run it (before or after the flip), carrying anything the target wrote, with every phase journaled; hold a move that cannot recover as `stuck` for an operator's `--retry`; and let an operator declare a destroyed box lost with compute fencing only.

**Architecture:** `reverting` (pre-flip) runs on the source from the claim journal's `rev_phase`. A rollback is one record CAS `landing → rolling_back` (racing the commit on the same field); the target releases with evidence and decides clean or dirty by the digests and the seal's `src_covered`; a dirty target writes its stopped database as a snapshot `[1, N']` into the source bucket's return lane and seals it; the source's `claimed` CAS takes execution back with `holder.stamp = source_stamp` (and, clean, `holder.generation = src_gen`), verifies (clean) or installs the return generation (dirty, through the installer Plan 2's landing is refactored into), probes as a cold admission (Plan 3's `ProbeWake`, kind `recovery`, nine attempts), opens, and the target cleans. Declare-lost composes claim Plan 8's `DeclareLost` with a moves `LossOperationOwner` encoding §7.10's legality table.

**Tech Stack:** Go, `internal/hostclaim` (+ Plan 8), `internal/park`, `internal/moves`, `internal/activator.ProbeWake` (Plan 3 + claim Plan 6), AWS EC2 `DescribeInstances` through the operator's credentials (CLI side, Plan 6).

**Spec:** rev 7.18 §5.1 step 9 (clean-return coverage, `writes_lost`), §7.4 `reverting`, §7.5 `rolling_back` row, §7.8, §7.10, §7.13, §7.14 (`reverting` and `restoring` rows), §19.2 K4, K8, K11. Index: `2026-10-06-moves-phase1-0-index.md`. Plans 1 to 3 (Tasks 1 to 4, 8) merged.

## Global Constraints

- Gate, cross-compile, sandboxed `GOCACHE`; tests serial and niced. No em dashes.
- A rollback's record CAS and the commit's are on the same field, so exactly one wins (§7.8).
- The `released` decision is clean only when every digest equals what was installed (or `landing_phase` never reached `probing`) **and** the seal recorded `src_covered` (rule `seal-return`, INV-15).
- `rollback.release_deadline = now + 15 min`; past it with no target evidence the move waits, paged, safe (§7.8 "Waiting"); `reverting`'s probe budget is 15 minutes then `stuck`.
- A recovery probe renders current inputs and records them as `recovery_inputs`; it is never gated on `move.inputs` (J2-R2-5).
- The `claimed` CAS writes `holder.stamp = op.journal.source_stamp`; a dirty install issues a new stamp at its probe's cold admission and never keeps `S` (claim rev 6.5 §6.4).
- `verify` is never re-run once `probing` is journaled (INV-2, joint N11).
- Declare-lost takes compute fencing only; an expired lease is never enough (model 5). A termination fence (spec rev 7.19 §7.10, region HA L14) is compute fencing with no operator, on the same path.
- Cold only (P7, index D14): every recovery probe is a cold admission; `clean-return` coverage still applies to a clean return (it is about declarations, not warmth). The switch (D13) gates every entry point here.

## Review Focus

1. A rollback whose target released **clean** but whose seal has `src_covered == false` must be treated as dirty and return the staged seal as given (witness `wSealReturn`). Test in Task 4 (`TestReleaseIsDirtyWithoutSrcCovered`).
2. A source whose recovery probe wrote rows and then crashed must not re-run `verify` or reinstall; its own new writes are authoritative (witness `wRollbackJournal`). Test in Task 5 (`TestSourceRecoveryNeverReverifiesAfterProbing`).
3. A clean return's `claimed` CAS must name the source's generation again and the source's re-admission must journal the **target's writer** as its predecessor, never the holder's reset fields (witness `wCleanReturnIdentity`, INV-16). Test in Task 2 (`TestReturnToSourceCleanNamesSrcGenAndKeepsAdmissions`).
4. The target's `cleaning` must not start before the source records `recovered_at` (§7.8). Test in Task 4 (`TestTargetCleaningWaitsForRecoveredAt`).
5. `--declare-lost` on the source, on a non-participant, or after the record's commit must be refused with the sentence, and never write the claim (§7.10). Test in Task 10 (`TestDeclareLostLegalityTable`).

---

## File structure

| path | responsibility |
|---|---|
| `internal/provision/provision.go` | rollback, revert, stuck and retry transitions |
| `internal/hostclaim/move.go` | `RollBack`, `TargetReleased`, `ReturnToSource`, `ReleaseMove`, `SetRevPhase` |
| `internal/host/movesinstall.go` | the generation installer shared by the landing and the dirty return |
| `internal/host/movesrevert.go` | `reverting` on the source |
| `internal/host/movesrollback.go` | the target's release, return and cleaning |
| `internal/host/movesrecover.go` | the source's recovery phases |
| `internal/moves/returnlane.go` | the return lane's snapshot and seal |
| `internal/moves/lossowner.go` | `LossOwner` (claim Plan 8's `LossOperationOwner`, `LossRecoveryOwner`) |
| `internal/console/apiinstancemove.go` | `resolve` with `--retry` and `--declare-lost` |

---

### Task 1: Record transitions for rollback, revert, stuck, retry

**Files:** modify `internal/provision/provision.go`; test `internal/provision/move_test.go`.

**Interfaces:**
- `MoveRollBack(g MoveGuard, rbID, reason string, now time.Time) func(*Record) error`: from `landing` (any landing phase) → `rolling_back`; `Region = From`; `Rollback = &MoveRollback{ID, RequestedAt, Reason, TargetPhase: RbTargetReleasing, SourcePhase: RbSourceWaiting, ReleaseDeadline: now + 15 min}`; refused from `committed` (`ErrMoveConflict`): the commit won.
- `MoveRollbackTargetPhase(g, from, to string, stamp func(*MoveRollback))` over the target order `releasing, released, returning, returned, cleaning, cleaned` (a clean release skips `returning`/`returned`: `released → cleaning` is legal when `!Dirty`); `MoveRollbackSourcePhase(g, from, to, stamp)` over `waiting, claimed, restoring, verified | parking, building, published, local, configured, restored, probing, probed, recovered, opened` (clean: `restoring → verified → probing`; dirty: `restoring → parking → … → restored → probing`).
- `MoveMarkStuck(g, reason)` (the constant `MoveStuck` is the state, Plan 1 Task 2; round-2 finding 2): from `rolling_back` with the source at `probing` **or at `restoring`/`verified` (a verification mismatch, INV-4)**, or from `reverting` → `stuck`, recording `Rollback.StuckAt = SourcePhase`; `MoveRetry(g)`: `stuck → rolling_back` (the source phase returns to what `StuckAt` names: a mismatch retries verification, never bypasses it) or `→ reverting` (by `Rollback == nil`), clears `Reason`.
- `MoveRollbackTargetLost(g, lossRef string, now)`: the declared-loss decision (§7.10; round-2 finding 15): legal from target phase `releasing`, `returning`, or `released` with `Dirty` (the "released dirty, not returned" window); sets `TargetPhase = RbTargetLost` (`"lost"`, a **distinct** phase), `Rollback.LossRef = lossRef` (the loss record key, or the termination fence record key, spec rev 7.19 §7.10), `LostAt = now`, and leaves `Dirty` as it was. The ordinary source recovery never consumes `lost`: its `waiting` phase requires `released` (clean) or `returned` (dirty), and the lost branch requires `lost` **and** the claim's `loss.<id>` (or C7's fence) journal entry. `MoveRollbackLossCommitted(g)`: `lost → released` with `Dirty = false`, `Evidence = LossRef`, legal only after the claim carries the declaration (the caller checks). The forward-only `MoveRollbackTargetPhase` never accepts `returning → released`, so the loss has its own closures.
- `MoveRolledBackClose(g, now)`: `rolling_back` with `RecoveredAt`, `OpenedAt`, `TargetParkedAt` set → `Move = nil` (region is `From` already) and `LastMove = &MoveOutcome{ID, Outcome: "rolled_back", At: now, OfflineS: Rollback.OpenedAt - CutAt}` (index D11). `MoveRevertClose(g, now)`: `reverting` with `rev_phase` opened (the caller checks the claim) → `Move = nil`, `LastMove{Outcome: "rolled_back"}` with `OfflineS` from `CutAt` to the reopen.
- `MoveLanding` with `landing_deadline` passed is the console sweep's trigger (Plan 5) through `MoveRollBack`.

- [ ] **Step 1: Write the failing test**: the commit/rollback race (`MoveCommit` then `MoveRollBack` → `ErrMoveConflict`; `MoveRollBack` then `MoveCommit` → `ErrMoveConflict`); `MoveRollBack` sets region `ie`, the deadline and both phases; target phases in order, the clean skip, a dirty attempt to skip `returning` refused; `MoveRollbackTargetLost` legal from `releasing`, `returning` and `released`+`Dirty`, refused from `cleaning` and from `released` clean, lands in `lost` with `Dirty` untouched; `MoveRollbackLossCommitted` from `lost` only; source phases clean and dirty orders; `MoveMarkStuck` from `verified` (mismatch) and from `probing`, and `MoveRetry` returning the source to the phase it was stuck in; `MoveRolledBackClose` refuses until all three stamps exist and writes `LastMove`.
- [ ] **Steps 2 to 4**. **Step 5: Commit**: `git commit -m "provision: rollback, revert, stuck and retry transitions (§7.8, §7.10)" ...`

---

### Task 2: Claim transitions for the rollback and the return

**Files:** modify `internal/hostclaim/move.go`; test `internal/hostclaim/move_test.go`.

**Interfaces:**
- `RollBack(opID, rbID string) func(*Claim) error`: `KindLanding` (any phase but `committed`) → `KindRestoring`, phase `"releasing"`, `Intent["rollback"] = rbID`; exec unchanged (the target still owes evidence).
- `TargetReleased(opID, targetBox, targetRegion, evidenceKey string, scope ParkScope, newID func() string) func(*Claim) error`: `KindRestoring`, `Exec == targetBox` → `ExecToNone(... JournalEvidenceTarget)`, phase `"released"`, `QueueLocationPark(opID, targetRegion, targetBox, scope, newID)` (a `park-replica` scoped to the whole location plus the box's `park-local`, D6), then `CoverRegionPredecessors(opID, "released", targetRegion)` (claim rev 6.14 item 6, R12-3).
- `ReturnToSource(opID, sourceBox string, clean bool, verifyFence func(ref string) error) func(*Claim) error` (§7.8 `claimed`, K4): `KindRestoring`; `Exec == ""` **or `"none"`** (claim Plan 8's `declareLostTransition` writes the literal `"none"`, line 1511); either `evidence_target` journalled, **or** a `loss.<id>` journal entry present (an operator's declaration), **or** `op.journal["fence.<target box>"]` present (spec rev 7.20 §7.10, claim rev 6.28 §7.3: `{"enrollment","key","sha256"}`), in which case `verifyFence(ref)` must re-read `control/box-fences/<enrollment>.json` and confirm the digest and the roster identity before the transition proceeds (the caller supplies the verifier, C7's `hostclaim.VerifyFence`; until it exists the fence form is BLOCKED-ON-CLAIM and the closure returns `ErrWrongState` for a fence-only claim); `sourceBox == participants[0]` (the lost target has been removed from `participants` by the declaration, so the source may be the only participant left) → `Exec = sourceBox`, phase `"claimed"`, `holder.stamp = ParseUint(journal[source_stamp])`; when `clean`, `holder.generation = journal[src_gen]`; `holder.admissions` untouched (R11-4). `TargetReleased` is not called for a declared-lost target: the console's resolve door queues the target region's location `park-replica` and runs `CoverRegionPredecessors` itself (Task 10), since no box can give evidence for the lost one.
- `ReleaseMove(opID, execBox string) func(*Claim) error` (K8): kind in `landing/committed`, `restoring/opened`, `reverting/opened` or `moving/aborting`; no obligation with `Op == opID` remains; sets `Op = Op{Kind: KindServing, Exec: execBox}` (participants cleared; journal dropped; the admissions stay in the holder).
- `SetRevPhase(opID, from, to string)` (`rev_phase` in the journal under `KindReverting`, order `evidence, verify, probing, probed, opened`).
- `QueueReturnLanePark(opID, sourceRegion string, scope ParkScope, newID)` (dirty: the lane `moves/<host>/<rb id>` in the source's region, queued at `probed`, §7.8).

- [ ] **Step 1: Write the failing tests**: `TestRollBackRacesTheCommitOnTheClaim` (after `Commit`, `RollBack` is `ErrWrongState`; after `RollBack`, `Commit` is `ErrWrongState`); `TestTargetReleasedCoversTheTargetRegion` (an admission record with `PredecessorRegion == "uk"` becomes covered; the two obligations exist; exec is none); `TestReturnToSourceCleanNamesSrcGenAndKeepsAdmissions` (Review Focus 3: `holder.generation == src_gen`, `holder.stamp == source_stamp`, `holder.admissions` unchanged and its last record is the target's writer); `TestReturnToSourceDirtyLeavesGeneration`; `TestReturnToSourceAfterADeclaredLoss` (the claim as Plan 8's transition leaves it: `Exec == "none"`, `participants == {source}`, journal `loss.<id>`, no `evidence_target` → accepted; the same without the loss entry → `ErrWrongState`); `TestReleaseMoveWaitsForObligations` (with a pending obligation under the op → `ErrPendingChore`; without → serving with exec); `TestRevPhaseOrder`.
- [ ] **Steps 2 to 4**. **Step 5: Commit**: `git commit -m "hostclaim: RollBack, TargetReleased, ReturnToSource, ReleaseMove, rev_phase (§7.8, K4, K8)" ...`

---

### Task 3: The installer, shared

**Files:** create `internal/host/movesinstall.go`, `internal/host/movesinstall_test.go`; modify `internal/host/movesland.go` (the landing's `parking` to `restored` call `installGeneration`).

**Interfaces:**
- `installSource{OpID, Host string; Lane string (the staging or return-lane prefix in this box's own bucket); Seal moves.Seal; GenerationOp string (the generation name: the move id for a landing, the rollback id for a dirty return); PinInputs *provision.MoveInputs (nil for a recovery install); Phase func(from, to string, stamp func(*provision.MoveState)) func(*provision.Record) error (MoveLandingPhase or MoveRollbackSourcePhase bound to the guard); Phases [6]string (the six phase names of this install in order)}`.
- `installGeneration(ctx, s, w, rec, src installSource) (done bool, rollbackReason string, err error)` runs `parking → building → published → local → configured → restored` exactly as Plan 2 Task 10 wrote them, with two differences for a recovery install: `configured` renders current inputs and records them in `Rollback.RecoveryInputs` (never compared with `move.inputs`); the stamps: a recovery install runs under the source's pre-move stamp `S` (already active after `ReturnToSource` + `Guard.Activate`), `local` runs `RetireArtifacts(S)` on the pre-move database and any leftover tagged with a retired stamp.
- The landing test suite of Plan 2 must pass unchanged after the refactor.

- [ ] **Steps 1 to 5**. Commit: `git commit -m "host: one generation installer for the landing and the dirty return (§7.6, §7.8)" ...`

---

### Task 4: The target's release, return and cleaning

**Files:** create `internal/host/movesrollback.go`, `internal/host/movesrollback_test.go`, `internal/moves/returnlane.go`, `internal/moves/returnlane_test.go`; modify `internal/host/movespass.go` (records in `rolling_back` whose `To == cfg.Region` run `rollbackTarget`; `landing` records past `landing_deadline` or marked for rollback (`markForRollback` from Plans 2 and 3 becomes `MoveRollBack` here) run the rollback CAS).

**Interfaces:**
- `moves.ReturnSeal(n uint64, snapshot SealedObject, files, timers []SealedObject, now time.Time, leaseUntil time.Time) Seal` (`FromDB: true`, `SrcCovered: true`; the lane's seal has one replica object, the snapshot); `moves.ReturnLane(host, rbID) = StagingPrefix(host, rbID)` (the lane is a staging prefix of the rollback id in the **source** bucket).
- `rollbackTarget(ctx, s, w, rec)` phases (§7.8 target table):
  - `releasing`: `SetHold(host, "releasing", rbID)`; fence; `Evidence` (ReconstructStopEvidence); incomplete → retry (the release deadline is the console's to page on).
  - `released`: digests after a final checkpoint (`Checkpoint`): database sha256, files plain (`archive.PlainDigest`), timers (`moves.TimersDigest`); `clean := (landing_phase never reached probing || all three equal Landing.InstalledDBSHA256, Source.Files.Plain, Source.TimersSHA256) && seal.SrcCovered`; write `stopped-target.json` (create-only); `MoveRollbackTargetPhase(releasing → released, Dirty = !clean, Evidence = key)`; then `hostclaim.Update(TargetReleased(id, cfg.Box, cfg.Region, key, scope{Location: TrimSuffix(holder.location,"/"), Incarnation, EvidenceAt: report.CheckedAt, RequestLimit: 120 s}, newID))`.
  - `returning` (dirty): **the return lane is a staging lane** (§7.3's rules apply to it; round-2 finding 6): the target takes the staging-work lease for `(source region, host)` (`lease.AcquireTTL(..., moves.StagingLeasePrefix(from, host), ..., moves.StagingLeaseTTL)`), writes every lane object through the guarded staging mirror (`lease.NewStagingMirror(ctx, targetRegion, sourceRegion)` under `moves.Guarded.Before`, one presigned request per call), and records the lease's `SafeUntil` at the seal as the lane's bound. If a database was restored: final checkpoint and `SyncAndWait`, `N'` = `LocalPosition`, `moves.EncodeFull` of the stopped database `[1, N']` → `PutVersioned` to `ReturnLane(host, rbID) + "replica/0009/" + ltx.FormatFilename(1, N')` in the **source** bucket (M17: the target can put into the source's `moves/*`), the files archive and the timers snapshot under `files/` and `timers/`, `move.json` create-only; else (dirty only for want of `src_covered`): copy the staged seal's versions as given (`CopyVersion` by version id from own `moves/<host>/<mv>/replica/...` into the lane, same keys) and the staged files and timers; the return seal (`moves.ReturnSeal`, with `LeaseUntil` = the lease's bound) → `SetJournal(JournalReturnSeal = "return_seal")`; `MoveRollbackTargetPhase(returning → returned)`; the lease is released. `TestReturnLaneWriterIsGuarded`: a paused return writer past its bound sends nothing, and the lane's later park (Plan 5) acknowledges at `LeaseUntil + H`, not before.
  - `cleaning`: only when `rec.Move.Rollback.RecoveredAt != nil` (Review Focus 4): run the `park-replica` obligation scoped to own `instances/<host>/<inc>` (queued by `TargetReleased`) and the `park-replica` scoped to own `moves/<host>/<mv>` (queued here if absent through `QueueStagingPark`, scope `evidence_at = seal.Bound()`), `cfg.Park.Run` each until `Parked` (D6: the location is no longer authoritative here, so the engine selects everything); `Local.RetireInstallation` (database, `.gen`, files, env); `DeleteIfHold(host, rbID)`; `ReplaceTimers(host, nil)`; `MoveRollbackTargetPhase(cleaning → cleaned, TargetParkedAt = now)`; `CompleteObligation(park-local)`.
- The rollback decision on the target: a landing failure (`markForRollback` sites) or `landing_deadline` → `provision.SetRecordMove(MoveRollBack(g, moves.NewRollbackID, reason, now))`; `ErrMoveConflict` from a won commit → proceed to open instead; then `hostclaim.Update(RollBack(id, rbID))`.

Tests (harness with a target-side cfg, a `landing/probing` record and claim): `TestRollbackCASLosesToCommit`; `TestReleaseIsCleanWhenNothingChanged` (digests equal, `src_covered` true → `Dirty == false`, exec none, the target region's predecessors covered); `TestReleaseIsDirtyWithoutSrcCovered` (Review Focus 1, witness `wSealReturn`: digests equal, `src_covered` false → `Dirty == true`, `returning` copies the staged seal's exact versions into the lane); `TestDirtyReturnSnapshotsTheStoppedDatabase` (witness `wDirtyReturn`: `[1, N']` in the lane, `Verify()` passes, the seal names it); `TestTargetCleaningWaitsForRecoveredAt` (Review Focus 4); `TestTargetCleaningLeavesNoLiveCopy` (INV-10: nothing under own `instances/<host>/<inc>/` or `moves/<host>/<mv>/` after `cleaned`; archives under `parked/<inc>/<host>/<ret>/`).

- [ ] **Steps 1 to 5**. Commit: `git commit -m "host: the rollback decision and the target's release, return lane and cleaning (§7.8)" ...`

---

### Task 5: The source's recovery

**Files:** create `internal/host/movesrecover.go`, `internal/host/movesrecover_test.go`; modify `internal/host/movespass.go` (records in `rolling_back` whose `From == cfg.Region` run `recoverSource`).

**Interfaces:**
- `recoverSource(ctx, s, w, rec)` phases (§7.8 source table):
  - `waiting`: until the target phase is `released` (clean) or `returned` (dirty) and the claim's exec is `""`.
  - `claimed`: `hostclaim.Update(ReturnToSource(id, cfg.Box, clean))`; `cfg.Guard.Activate(ctx, host, cfg.Box, nil)` (the fresh read finds `holder.stamp == S`, matching `active_stamp`, or re-initialises a lost record to `S`); `MoveRollbackSourcePhase(waiting → claimed)`.
  - `restoring`: `SetHold(host, "restoring", rbID)`.
  - clean `verified`: files plain and timers digest equal `Source.Files.Plain` and `Source.TimersSHA256`, the warm database's `<dbPath>.gen` names the pre-move generation (`src_gen`) and location; a mismatch → `MoveStuck(g, "recovery baseline mismatch")` from `restoring` (legal there, Task 1; INV-4), and `--retry` reruns the verification, never skips it.
  - dirty: `installGeneration` with `installSource{Lane: ReturnLane(host, rbID) in own bucket, Seal: return_seal, GenerationOp: rbID, PinInputs: nil, Phase: MoveRollbackSourcePhase}` (its `parking` step parks the pre-move generation's residue per generation as the landing does, D6; its `local` step retires the pre-move artifacts tagged `S` by tag, Plan 2 Task 10's order).
  - `probing` (Task 9, BLOCKED-ON-CLAIM C1): `ProbeWake` kind `recovery`, nine attempts, each a cold admission (dirty: into the return generation, `Coverage: "sealed"`; clean: warm or cold into the source's own generation, `Coverage: "clean-return"`), `recovery_inputs` recorded; a restarted probe restarts only the probe; nine failures → `MoveStuck(g, reason)`.
  - `probed`: `MoveRollbackSourcePhase(probing → probed)`; dirty: `QueueReturnLanePark(id, cfg.Region, scope{Location: ScopeLocation(host, rbID), Incarnation, EvidenceAt: returnSeal.Bound(), RequestLimit: 120 s}, newID)`.
  - `recovered`: `MoveRollbackSourcePhase(probed → recovered, RecoveredAt = now)`; `nudgeSerial` (the target's `cleaning` waits on it).
  - `opened`: `ReleaseHold(host, rbID)`; `OpenedAt`; `hostclaim.Update(SetMovePhase(id, KindRestoring, "claimed"|…, "opened"))`.
- Finalization (`rolled_back`): when `RecoveredAt`, `OpenedAt` and `TargetParkedAt` are set and no obligation under the op remains: the log event (Plan 6's `moves.LogEvent`), `hostclaim.Update(ReleaseMove(id, sourceBox))`, `MoveRolledBackClose`. Whichever actor stamps last tries; Plan 5's console pass finishes it.

Tests: `TestSourceWaitsForTargetEvidence`; `TestCleanReturnVerifiesAndOpens` (no install phases run; `holder.generation == src_gen` after `claimed`; the row is `ready` after `opened`); `TestDirtyReturnInstallsFromTheLane` (the return generation `g-<rb>/` has a snapshot and anchor; `recovery_inputs` recorded; `move.inputs` untouched; witness `wRecoveryInputs`: a bundle etag changed after admission does not block); `TestSourceRecoveryNeverReverifiesAfterProbing` (Review Focus 2); `TestVerifyMismatchIsStuck`; `TestRolledBackFinalizationReleasesTheClaim`.

- [ ] **Steps 1 to 5** (the `probing` phase stubbed behind `cfg.Probe` until Task 9). Commit: `git commit -m "host: the source's recovery, clean and dirty, through opened and the rolled_back finalization (§7.8)" ...`

---

### Task 6: `reverting` on the source

**Files:** create `internal/host/movesrevert.go`, `internal/host/movesrevert_test.go`; modify `internal/host/movespass.go` (`reverting` records whose `From == cfg.Region`).

**Interfaces:**
- `revertSource(ctx, s, w, rec)` (§7.4 reverting): claim `hostclaim.Revert(id, cfg.Box, rec.Move.To, &stagingScope, newID)` once exec is none, where `stagingScope = {Location: ScopeLocation(host, id), Incarnation, EvidenceAt: <the lane's last LeaseUntil from the receipts ledger>, RequestLimit: 120 s}` (from `stopping` the evidence was never written: `rev_phase = evidence` computes it, writes `stopped-source.json` once it is complete, `ExecToNone`, then `Revert`); `SetHold(host, "restoring", id)`; `rev_phase` from the claim journal: `evidence` (compute, start nothing until it holds), `verify` (from `stopped`, `staged`, `archived`: files and timers digests equal `Source`'s; a mismatch is `stuck`, and `--retry` reruns the verification), `probing` (Task 9: `ProbeWake` kind `recovery`, warm or cold into the source's own generation; `SetRevPhase(verify → probing)` written before the first attempt; never re-runs `verify`), `probed` (`ReleaseHold(host, id)` conditional), `opened` (wait for the lane `park-replica` obligation `Revert` queued, which the target region's box runs and acknowledges through its regional runner and the target-side pass dispatches exactly as Plan 5 Task 1 dispatches an abort's: a record in `reverting` whose `To == cfg.Region` runs `cfg.Park.Run` on it; then `ReleaseMove(id, cfg.Box)` and `MoveRevertClose(g, now)`). Fifteen minutes of failed probes: `MoveStuck`.

Tests: `TestRevertFromStoppingComputesEvidenceFirst`; `TestRevertVerifyThenProbeNeverVerifiesAgain` (witness `wRollbackJournal` for the revert); `TestRevertOpensAndReleases` (the target-side pass archives the lane under `parked/<inc>/<host>/<ret>/moves/`, the obligation acknowledges after the horizon, and only then the claim is `serving` with exec = source and `LastMove.Outcome == "rolled_back"`).

- [ ] **Steps 1 to 5**. Commit: `git commit -m "host: reverting, the pre-flip recovery, journaled in rev_phase (§7.4)" ...`

---

### Task 7: `stuck` and `--retry`

**Files:** modify `internal/console/apiinstancemove.go` (`handleAPIInstanceMoveResolve`: body `{"retry": true}`), `internal/console/apiinstancemove_test.go`.

**Interfaces:** `moveOperatorGate`; `{"retry": true}` → `provision.SetRecordMove(MoveRetry(g))` with the guard from the record; 409 unless `stuck`; the box resumes at the phase `Rollback.StuckAt` names (Task 1): a probe that failed nine times probes again with the journal's attempt counter reset to 0; a verification mismatch verifies again and is stuck again unless the operator fixed the baseline (never bypassed, INV-4); a revert resumes its `rev_phase`. Copy: M-C11 is the CLI's; the door answers the flat view.

- [ ] Test `TestResolveRetryFromStuckOnly`; implement; commit: `git commit -m "console: move resolve --retry reruns the recovery probe (§7.10)" ...`

---

### Task 8: Witness ports for the return

**Files:** `internal/hostclaim/move_test.go`, `internal/host/movesrecover_test.go`.

- `wRollbackBaselinePreserved`: after a landing's probe publication in `uk`, the source's generation (predecessor in `ie`) is **not** queued for a park by `PublishGeneration` (claim library behaviour, asserted here through the moves flow: the admission record stays uncovered until `Commit` covers it, and a `RollBack` → `TargetReleased` → `ReturnToSource(clean)` sequence finds the source's generation untouched in the ie bucket fake).
- `wReturnLostRecord`: a source whose guard record directory is deleted between `claimed` and `restoring` re-initialises to `S` from the claim and the install's artifacts are tagged `S`, never `F`.
- Each test's doc comment cites the witness.

- [ ] Write, run, commit: `git commit -m "moves: port wRollbackBaselinePreserved and wReturnLostRecord (§5.1 step 9, §6.4)" ...`

---

### Task 9: Recovery probes (BLOCKED-ON-CLAIM: C1, C2)

**Files:** modify `internal/host/movesrecover.go`, `internal/host/movesrevert.go`, their tests.

- Wire `cfg.Probe` with `activator.ProbeConfig{Op: moveID, HoldOp: rbID (a rollback) or moveID (a revert), PreparedGeneration: rbID for a dirty return, "" otherwise, Kind: "recovery", Prepared: <the return generation's install manifest for a dirty return, nil otherwise>, Seal: <return seal or nil>, Inputs: nil, CutDeadline: far future (the recovery's own deadlines apply, codex R2-10), Attempt: ...}`, nine attempts (`moves.AttemptsFor("recovery", 0)`), the admission's `Coverage` `"sealed"` (dirty) or `"clean-return"` (clean with `src_covered`), **cold in every case** (P7; a clean return is a cold admission into the source's own generation restored from this region's remote, never warm), `KeepStamp == false` for a dirty return (a writer was admitted since `S`).
- Tests: `TestDirtyReturnProbeIssuesANewStamp` (the probe's admission moves `holder.stamp` from `S` to a new value and `holder.generation` to the return generation; the guard record retires `S`); `TestCleanReturnProbeIsCoveredCleanReturn` (the admission record's `Coverage == "clean-return"`, no `writes_lost`).

- [ ] Commit: `git commit -m "host: recovery probes as cold admissions, nine attempts (§7.8, §7.14)" ...`

---

### Task 10: Declare-lost (BLOCKED-ON-CLAIM: C6, C7; the record side below is local and built first)

**Files:** create `internal/moves/lossowner.go`, `internal/moves/lossowner_test.go`; modify `internal/console/apiinstancemove.go` (`resolve` with `{"declare_lost": "<box>", "confirm": "<host>", "cloud": {...}}`), `internal/console/apiinstancemove_test.go`; modify `internal/host/movesrecover.go` (the lost-target return), `internal/host/movesrollback.go` (a returning box quarantines).

**Interfaces:**
- `moves.LossOwner{Record provision.Record}` implementing `hostclaim.LossOperationOwner.ValidateDeclareLost(c hostclaim.Claim, in hostclaim.LostDeclaration) error` with §7.10's table, read against **the record as the door re-read it after `MoveRollbackTargetLost`** (round-2 finding 15: the legality is in the `lost` phase's provenance): legal only when `in.Box` is exactly one of `c.Op.Participants` and is **not** `participants[0]` (the source); the op is a move kind; the record's `State` is not `committed` (the record's commit decides, whatever the claim says); and one of: (a) and (b) the record's target phase is `lost` with `LossRef == in.LossID`'s record key (the door wrote it from `releasing`, `returning` or `released`+`Dirty`, the only phases `MoveRollbackTargetLost` accepts); (c) the box owes only `park-local` obligations and the record's target phase is `cleaned` or the move is `committed` (legal after commit for this case alone; no record phase changes). Everything else `ErrLossRefused` with the sentence.
- `moves.LossOwner.ValidateLossRecovery(c, loss hostclaim.LossRecord, in hostclaim.Admission) error` (`hostclaim.LossRecoveryOwner`): the admission is the source's, `in.Box == participants[0]`, `c.Op.Kind == KindRestoring`, phase `claimed`, and `in.AdditionalWritesLost` names **every** session the target was admitted into since the cut (every `holder.admissions` entry with `Box == lost box` and `Session > cut_session`) plus, when the seal's `src_covered` is false, the source's cut session `{Box: source, Generation: src_gen, Session: cut_session, RemoteMaxTXID: seal.N}`; unique by `(box, session)` (witnesses `wTwoSessionDeclaration`, `wNoDuplicateDeclarationEarly`, `wNoDuplicateDeclarationLate`; the legacy identity `{session: 0, generation: "" read as @root, box: holder.writer_box}` is valid, R16-3).
- The console door, in this order (the record decides, the claim follows, §7.5; a commit that wins between the two leaves the claim untouched):
  1. `moveOperatorGate`; body `{"declare_lost": box, "confirm": host, "cloud": {"instance_id", "state", "observed_at", "region", "account", "request_id"}}` validated (`confirm` must equal the host, M-C18; `state` is `stopped` or `terminated`; every cloud field present).
  2. **The record first** (local, built now): if `landing`, `provision.SetRecordMove(MoveRollBack(g, NewRollbackID, "declared lost: "+box, now))`; `ErrMoveConflict` because the record is `committed` → 409 "this move has committed. the target is authoritative and cannot be declared lost" and nothing else happens. Then `MoveRollbackTargetLost(g, lossKey, now)` (Task 1) when the target phase is `releasing`, `returning` or `released`+`Dirty`, which lands in `lost`; a target already `released` clean or past `cleaning` → 409 (nothing to declare). **Case (c)**, a box owing only `park-local` chores, skips both record writes and every claim step below except the declaration itself, and asserts afterwards that `holder`, the regional obligations and the admissions' coverage are unchanged (round-2 finding 17).
  3. **The claim** (BLOCKED-ON-CLAIM C6: the exact lifecycle is the claim's; moves supplies the owner and the inputs listed here): `hostclaim.Read` fresh; if `Op.Kind == KindLanding` the claim half of the rollback is still owed → `hostclaim.Update(RollBack(id, rbID))` first. Then the loss sequence as `lost.go` on `feat/hostclaim-leases` requires it: `CreateLossRecord` of a `prepared` record whose `WriteSources` are composed per C6 (the latest target session as `target`, every earlier target session since `cut_session`, and the source's cut session when `src_covered` is false; moves computes the list from `holder.admissions` and the seal), with `CloudObservation{ObservedAt, Account, Region, InstanceID, State, RequestID}` from the body (every field required), `OperatorAttestation{MaintainComputeFence: true, ColdQuarantineStartOnly: true, DestroyedStorage: <the body's attested volume ids, required when any park-local is to be discharged>}`, `FencedAt: cloud.ObservedAt`, `ConfirmedConsequences` as the claim computes them from the observed claim, `Timers: TimerLoss{Knowledge: TimersPartial, Source: <the cut's timers/ object>}` when it exists else `TimersUnknown`, `Enrollment` and `QuarantineRevision` from Plan 8b's roster; `DeclareLost(ctx, s.cfg.Releases, pub, obs, lossID, moves.LossOwner{Record: *rec})`; then the record's `prepared → committed` with `ResultClaimGen` through `ReplaceLossRecord` (the claim's function; `AdmitWriterWithLoss` admits only a `committed` record, `lost.go:119`); then `MoveRollbackLossCommitted(g)` (Task 1) moves the record from `lost` to `released` clean with `Evidence = LossRef`. A crash between any two of these replays from the loss record's `State`.
  4. In one more claim CAS, cases (a) and (b) only: `QueueLocationPark(id, targetRegion, "", scope{Location: TrimSuffix(holder.location, "/"), Incarnation, EvidenceAt: FencedAt, RequestLimit: 120 s}, newID)` and `CoverRegionPredecessors(id, obs.Claim.Op.Phase, targetRegion)` (what `TargetReleased` does for a live target), and for case (b) `QueueReturnLanePark(id, sourceRegion, scope{Location: ScopeLocation(host, rbID), Incarnation, EvidenceAt: FencedAt, RequestLimit: 120 s}, newID)` (model 27). The declaration itself discharged the box's `park-local` chores (or left them for the operator path) and reassigned its regional chores to `region:<target>`.
  5. The declared timers are alerted through `host.PageOperator` (Plan 5 Task 0); the box is on `claim.Lost`. **`TargetParkedAt` for a lost target** (round-2 finding 18): the lost box's `cleaning` never runs; the console pass (Plan 5 Task 7) stamps `MoveRollbackTargetPhase(… → cleaned, TargetParkedAt)` when no obligation under the op is owned by `box:<lost box>` or by `region:<target region>` remains unacknowledged, which the surviving regional runner (C4) brings about; a region with no surviving box leaves the chores to the at-rest sweep and the close waits, paged once an hour (§7.8 "Waiting" applies to the park as it does to the evidence).
  Until claim Plan 8b lands (index), the door answers 409 "declare-lost is not enabled in this deployment yet" unless `CARLOS_MOVES_DECLARE_LOST=1` is set on the console, which only a test sets. **The termination fence (spec rev 7.20 §7.10, L14; claim rev 6.28 §7.3)** is the same record-side path with `LossRef` = the fence's journal reference (`fence.<box>`), driven by the console pass (Plan 5 Task 7) instead of an operator, with no quarantine revision and no operator attestation (L4); a target fenced after the flip takes this path; **a source fenced before the flip takes none of it**: the claim's one-CAS conversion to `relocating` at `pinning` (C7's helper) applies, and the moves side only records `move.state = "relocating"` with the reason and clears the record when the relocation releases (index D16). BLOCKED-ON-CLAIM with the rest of this task.
- The source's recovery with a lost target: `waiting` ends when the record's target phase is `released` with `Evidence == LossRef` (the door's `MoveRollbackLossCommitted`, after the loss record is `committed`) and the claim carries the `loss.<id>` entry with `Exec == "none"`; a record still at `lost` is **not** consumed (round-2 finding 15); `claimed` is `ReturnToSource(id, cfg.Box, clean = true)` (Task 2's loss form); the probe admits through `hostclaim.AdmitWriterWithLoss(ctx, s, pub, obs, admission, lossID, validated, moves.LossOwner{...})` instead of `Writer.Admit` (the moves pass passes `lossID` through `ProbeConfig.LossID`), with `validated` built from the admissions table as above (`ValidatedWriteSource{Reason: "target" | "source-cut", Box, Generation, Session, Region, Baseline, RemoteMaxTXID}`); `TestLostTargetRecoveryRunsAgainstARealDeclaration` drives the source pass from the claim Plan 8's `DeclareLost` actually produced in the previous test, not a hand-written claim.
- A returning box (`Lost` contains it) refuses every move step and runs `Local.RetireInstallation` for the host under the guard before anything else (claim §7.2 quarantine; Plan 8's `hostquarantine` when it lands, else the `park.Local` call directly).

Tests: `TestDeclareLostLegalityTable` (Review Focus 5: a table over (kind, phase, record state, box) with the expected error; the refused cases leave the claim unchanged); `TestDeclareLostLosesToAWinningCommit` (the target commits the record between the door's gate and its record write: the door answers 409, writes no loss record and no claim change, and the target opens); `TestDeclareLostCreatesARealSignedLossRecord` (through Plan 8's `CreateLossRecord` and `ReadLossRecord` with a test root signer, every field above present, `DeclareLost` accepts it, the claim's `Lost` names the box, `Exec == "none"`, the target is out of `participants`, the `loss.<id>` journal entry exists); `TestDeclareLostRefusesWithoutACloudObservation` (witness `wDeclareLostCompute`: a body whose `cloud.state` is not `stopped` or `terminated`, or absent, is refused at the door; an expired lease is never an argument); `TestReturningLostBoxQuarantinesFirst` (witness `wLostQuarantine`: a box in `claim.Lost` that comes back retires the host's local artifacts before any move step runs and refuses the step); `TestLostTargetReturnDeclaresEverySessionOnce` (witnesses `wTwoSessionDeclaration`, `wNoDuplicateDeclarationEarly/Late`: a target with a probe session that closed cleanly and a warm continuation that died → two `additional_writes_lost`; a target destroyed before its first admission with `src_covered` false → the cut session once, as the predecessor itself, never twice); `TestDeclareLostQueuesTheReturnLanePark` (model 27, witness `wLostReturnPark`: the lane's scope has `evidence_at = fenced_at`); `TestResolveDeclareLostRefusesWithoutConfirm`.

- [ ] **Steps 1 to 5**. Commit: `git commit -m "moves: declare-lost with compute fencing only; the moves LossOperationOwner and the lost-target return (§7.10, K11)" ...`

---

### Task 11: Gate and copy

- [ ] Full gate, cross-compile.
- [ ] Copy list for Plan 6: M-C8, M-C9, M-C10, M-C11, M-C18, "recovery baseline mismatch" (reason), "waiting for <to> to release" (status detail), the declare-lost refusals: "declare-lost names the source. only the target of this move can be declared lost", "<box> is not a participant of this move", "this move has committed. the target is authoritative and cannot be declared lost".

## Self-review notes

Coverage: §7.4 reverting (Task 6), §7.5 `rolling_back` row (Tasks 1, 2), §7.8 every row of both tables, the obligations paragraph, finalization and "Waiting" (Tasks 2, 4, 5), §7.10 (Tasks 7, 10), §7.13 `reverting`, `rolling_back: target phases`, `rolling_back: source phases`, `stuck` (Tasks 4, 5, 6 replay tests), §7.14 `reverting` and `restoring` rows (Task 9), §5.1 step 9's clean-return coverage and the declarations (Tasks 2, 9, 10). The console's deadline sweep that triggers `MoveRollBack` at `landing_deadline` and pages at `release_deadline` is Plan 5 Task 7.
