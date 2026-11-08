# Instance restore (#658) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Let the owner of a deleted plain instance create it again on the same hostname with `restore: true` and wake with its own data, while every other create keeps the never-reuse rule.

**Architecture:** The original create records provenance (`host_allocations.restore_origin`); delete records proven evidence of the retired body (`record_retirements.record_body`, `restorable`). One function, `restoreProof`, decides every restore in two stages (ownership answers S1, eligibility answers R2, R4 to R8), called early at the door and again at the mark step under the create's locks. A randomized simulation guards it.

**Tech Stack:** Go, the console's SQLite store, the release store (bucket control plane), `internal/console` tests.

**Spec:** `docs/superpowers/specs/2026-11-07-instance-restore-658-design.md` (rev 5, approved by Paul 2026-11-08). Read it first; this plan argues from it and does not repeat its reasoning.

**Plan rev 4** (2026-11-08; rev 3 plus plan round 3's fixes, applied without a fourth round by Paul's go on #658). Rev 2 answered Astra plan round 1; round 2 (`CODEX-FINDINGS-instance-restore-658-plan-R2.md`, NOT READY) triggered stopping rule 2 in the refusal-precedence family, and Paul chose the cut on #658 (2026-11-08): the admission rule is stated once, as the precedence table below, enforced in `restoreProof` alone and checked against an independent oracle. Dispositions at the end.

## Global Constraints

- Every change is in `internal/console` (and docs). Nothing in the root binary changes; Task 8 confirms with `make census-card`.
- A create without `restore` behaves exactly as today: S1, S4, S5 and the leftover rail are unchanged for it (spec §2 anti-goals). Every task that touches a shared path adds a test proving that.
- A source that cannot be read refuses (R1 at the door, `errLifetimePending`-style in the core), never passes.
- Restore only: lifetimes on, `@mode` `active`, claims off; console's own region; plain shape (spec §4 stage 2 item 5).
- Copy: user-facing strings only as approved in Task 0, verbatim. No em dashes in copy.
- Local verification: changed packages only with `-run`; CI runs the full suite. Simulations run niced locally and are bounded in code (CI runs `go test` without `-short`, .amadan/test-gate.sh:225), so the full-length run must stay under 60 s on one core.
- Locks: `restoreProof` never takes the app or hostname lock. The early call holds neither and is advisory; the deciding call runs inside `createRecordWithLifetimeLocked`, which already holds both (lifetimes_create.go:47-49). Never call `hostSettling` or `withAppHost` from it (non-reentrant, lifetimes.go:181, applocks.go:38).
- Commit subjects under 80 characters, body after a blank line, ending `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.
- One amadan task per plan task on the branch.

## The admission table

`restoreProof` returns the first row that applies, in this order, and nothing else decides a restore. The table test (Task 5) and the simulation's oracle (Task 7) each encode this table independently.

| # | Condition | Answer |
|---|---|---|
| 1 | any source it reads cannot be read (mark, slot, store, record, staging list) | R1, 503 |
| 2 | the mark or the slot does not name the account and app (including an inventory mark with no owner) | S1, 409 |
| 3 | any allocation, retirement or migration for the host is pending (`PendingForHost`) | R1, 503 |
| 4 | a valid record of this account and app stands under the key | `instance <host> already exists`, 409 |
| 5 | `@mode` not `active`, or lifetimes off, or claims on | R2, 409 |
| 6 | the slot is not `retired` | R8, 409 |
| 7 | a lineage row bound to another app lifetime | R4, 409 |
| 8 | no origin, a row with neither flag, the lowest row not the origin, or no row at the slot's incarnation | R8, 409 |
| 9 | the newest retirement (by incarnation, then `created_at`, then `rowid`, all descending) is not the slot's incarnation, names someone else, or is not restorable | R8, 409 |
| 10 | the stored body, the requested kind and fields, the app's placement or pool, or the built record (deciding call) is not plain | R7, 409 (or 422; see Task 5) |
| 11 | the stored body's region is not the console's own, or the request names another region | R5, 409 |
| 12 | any object under `moves/<host>/` | R6, 409 |
| 13 | otherwise | eligible |

Rows 1 and 3 both answer R1; row 1 can fire at any row's read. Row 2 always precedes any detailed answer, so another owner sees only S1 (or R1 on a read failure).

## Review Focus

1. A restore and an ordinary create of the same hostname at the same moment: one wins, the other answers its normal refusal; never two records. (Task 6, `TestRestoreRacesOrdinaryCreate`.)
2. A restore retried after it succeeded: the same answer an ordinary create gives for an existing record (`instance <host> already exists`, 409), not R8. (Task 6, `TestRestoreRetriedAfterSuccess`.)
3. A restore while the delete's retirement is still pending: R1 (try again), and a later retry passes once it settles. (Task 5, `TestRestoreProofPendingRetirement`.)
4. Delete, restore, delete, restore: the second restore passes (lineage of origin plus `restore_of` rows). (Task 6, `TestRestoreTwice`.)
5. A restore whose request names the console's own region explicitly, or names none: both pass; any other region is R5. (Task 6, `TestRestoreRegion`.)

## Per-task review (AGENTS.md stopping rule 3)

Tasks 3, 4, 5 and 6 touch a security gate (the hostname history and the create door) and get their own cross-family review (Astra) at most three rounds each. Tasks 0, 1, 2, 7 and 8 are covered by the whole-branch Astra review before merge. Briefs follow `docs/superpowers/reviews/REVIEW-BRIEF-TEMPLATE.md`.

---

### Task 0: Copy review

**Files:**
- Create: `docs/superpowers/notes/instance-restore-658-copy.json` (the deck)

- [ ] **Step 1:** Extract spec §7's strings into the deck: R1, R2, R4, R5, R6, R7, R8, C2, and the `docs/site/cli.md` section "Restoring a deleted instance" (draft it: what restore does, that only instances created after this release can be restored, the plain-instance and own-region limits, the `--restore` flag and the `restore: true` body field).
- [ ] **Step 2:** Run the copy-review skill on the deck and wait for Paul's edits (or the reviewer he names).
- [ ] **Step 3:** Commit the approved deck verbatim. Later tasks copy strings from it, never from the spec.

### Task 1: Inventories (no code)

**Files:**
- Create: `docs/superpowers/notes/instance-restore-658-task1.md`

- [ ] **Step 1:** List every writer of `record_retirements` (`BeginRetirement`, `BeginCancellingRetirement`, `ConvertRetirementKind`, any other) and every path that removes or tombstones a data-kind record (delete door, import rollback, seed cleanup, demo claim, app trash and purge, `deleteUnderRetiredSlot`, migration, recovery). For each: does it take spec §5's rule (only a normal retirement with a proven tombstone becomes restorable), or does it leave no restorable row? Any path that does neither is a finding for Task 4.
- [ ] **Step 2:** The sibling-box warm-file check (spec §6): can a platform box in a region, other than the last one that served a host, hold a file at that host's derived path, and would a wake there prefer it over a newer replica? Answer for a hibernated instance. If yes, draft a discussion (type Issue) with the scenario; do not change restore.
- [ ] **Step 3:** Confirm whether `HostUse.Account` and `Allocation.Account` hold the sqid or the account id (`recordUse`, hostsused.go:668; `createRecordWithLifetimeLocked`, lifetimes_create.go:124). State the comparison `restoreProof` must use.
- [ ] **Step 4:** Commit the note. Stop and report to the controller before Task 4 if Step 1 found a path that does neither.

### Task 2: Store columns and accessors

**Files:**
- Modify: `internal/console/store.go` (migrations list near :519-531)
- Modify: `internal/console/lifetimes_store.go`
- Test: `internal/console/lifetimes_store_test.go`

**Interfaces:**
- Produces:
  - `Allocation` gains `RestoreOrigin bool` and `RestoreOf string`; `BeginAllocation` writes them.
  - `Retirement` gains `RecordBody []byte`; `BeginRetirement` writes it (nil allowed).
  - `func (s *Store) HostLineage(host string) ([]Allocation, error)`: every non-`void` allocation row for host, ascending by incarnation, all columns.
  - `func (s *Store) NewestRetirement(host string) (*RetirementEvidence, error)`: ordered by incarnation, then `created_at`, then `rowid`, all descending; the first row, or nil.
  - `type RetirementEvidence struct { Retirement; RecordBody []byte; Restorable bool }`
  - `func (s *Store) MarkRetirementRestorable(opID string) error`: sets `restorable = 1` on a `normal` row only; errors on any other kind or a missing row; idempotent.

- [ ] **Step 1: Write the failing tests** `TestAllocationRestoreColumns` (round-trip `RestoreOrigin`, `RestoreOf` through `BeginAllocation` and `HostLineage`; a `void` row is excluded; order is by incarnation), `TestRetirementEvidence` (round-trip `RecordBody`; `NewestRetirement` picks the highest incarnation; two rows with the same incarnation and `created_at` and opposite `restorable`, inserted in both orders: the later insert wins; `MarkRetirementRestorable` on a cleanup or orphan row errors and leaves `Restorable` false; twice on a normal row is nil), `TestRestoreColumnsMigrateOldRows` (a database created by the previous schema opens; old rows read `RestoreOrigin=false`, `RestoreOf=""`, `RecordBody=nil`, `Restorable=false`).
- [ ] **Step 2:** Run `go test ./internal/console -run 'TestAllocationRestoreColumns|TestRetirementEvidence|TestRestoreColumnsMigrateOldRows'`. Expected: FAIL (fields undefined).
- [ ] **Step 3:** Add the migrations: `ALTER TABLE host_allocations ADD COLUMN restore_origin INTEGER NOT NULL DEFAULT 0;`, `ALTER TABLE host_allocations ADD COLUMN restore_of TEXT NOT NULL DEFAULT '';`, `ALTER TABLE record_retirements ADD COLUMN record_body BLOB;`, `ALTER TABLE record_retirements ADD COLUMN restorable INTEGER NOT NULL DEFAULT 0;`. Implement the accessors; extend `retirementInsert` and every SELECT that scans these tables.
- [ ] **Step 4:** Run the same tests, then `go test ./internal/console -run 'Lifetime|Retire|Allocation'`. Expected: PASS.
- [ ] **Step 5:** Commit `console: restore columns on allocations and retirements (#658)`.

### Task 3: Record the origin at create

**Files:**
- Modify: `internal/console/hostsused.go` (`markHost` :604, `markForCreate` :631)
- Modify: `internal/console/lifetimes_create.go` (:138-146)
- Test: `internal/console/restore_origin_test.go` (new)

**Interfaces:**
- Consumes: Task 2's `Allocation.RestoreOrigin`.
- Produces:
  - `type markObservation struct { result markResult; fresh, active bool }`; `markHost` returns `(markObservation, *doorRefusal)`. `markPass`/`markConflict` keep their meaning; `markBeforeCreate` behaves exactly as today.
  - `markForCreate(ctx, u) (markObservation, *doorRefusal)`.
  - In `createRecordWithLifetimeLocked`: `a.RestoreOrigin = rec.DataKind() && obs.fresh && obs.active && s.lifetimesOn() && rec.Seed == nil` (plus any import marker Task 1 names), set before `BeginAllocation`. A restore never sets it (Task 6 sets `RestoreOf`).

- [ ] **Step 1: Write the failing tests** on `newLtOn` with the history forced active (`forceHostsState`): `TestOriginOnFreshActiveCreate` (plain data-kind create: `HostLineage` has one row with `RestoreOrigin`), `TestNoOriginBeforeActivation` (mode incomplete: no origin), `TestNoOriginOnSeed` (a `--from` seed create: no origin), `TestNoOriginOnExemptKind` (static: no row or no origin), `TestNoOriginLifetimesOff` (lifetimes off: no allocation row at all), `TestMarkStepUnchangedForCreates` (S1 on a conflicting mark once active, `markPass` before activation, exactly as before).
- [ ] **Step 2:** Run them. Expected: FAIL on the origin assertions.
- [ ] **Step 3:** Implement as the Interfaces block says.
- [ ] **Step 4:** Run them plus `go test ./internal/console -run 'HostsUsed|Mark|LifetimeCreate'`. Expected: PASS.
- [ ] **Step 5:** Commit `console: record a restore origin on a fresh create (#658)`.

### Task 4: Proven retirement evidence

**Files:**
- Modify: `internal/console/lifetimes_retire.go` (`retireRecordWithLifetimeLocked` :171, `retirementStepsLocked` :230-330)
- Modify: `internal/console/lifetimes_store.go` (`ConvertRetirementKind` :261)
- Test: `internal/console/restore_retire_test.go` (new)

**Interfaces:**
- Consumes: Task 2's `Retirement.RecordBody`, `MarkRetirementRestorable`.
- Produces: a normal retirement row carries the captured body, `obs.Raw` of the observation whose ETag is `RecordETag`. When the record was migrated in the same call (the `rec.Incarnation == 0 && slot == nil` branch, :142), store nil. A row with a nil `RecordBody` (same-call migration, or a row pending from before the columns existed) is never marked.
- A row with a non-nil body becomes restorable when, and only when, its tombstone is proven, and the mark is persisted before N2 or N3 can run:
  - N1's `WriteRecord` against `RecordETag` returns nil: mark immediately. If the mark write fails, return pending (do not go on to N2), so recovery can still observe the tombstone.
  - A later round or recovery observes, before any deletion of it, a tombstone at the key with `Retired`, `Incarnation == r.Incarnation` and `RecordSeq == seq(RecordBody) + 1` (`provision.RecordSequence`): in the `retired` branch before `deleteUnderRetiredSlot`, and in the `rec.Retired && rec.Incarnation == r.Incarnation` branch before `retireSlotStep`. Same failure rule.
- `ConvertRetirementKind` clears `restorable` and `record_body` in the same UPDATE that changes the kind, so a cleanup row never keeps restore evidence.

- [ ] **Step 1: Write the failing tests:** `TestDeleteLeavesRestorableEvidence` (create, delete through the door: `NewestRetirement` is committed, restorable, body equals the record before delete), `TestLostN1ResponseProvenByRecordSeq` (the bucket accepts N1's write but returns an error; recovery runs: restorable), `TestEvidenceWriteFailureStaysPending` (N1 lands, `MarkRetirementRestorable` fails: the row stays pending and the tombstone is still present; the next recovery marks it and finishes), `TestAbsentRecordNotRestorable` (record removed under a live slot before N1: committed, not restorable), `TestCleanupConversionNotRestorable` (corrupt body before N1: converted, not restorable), `TestConversionAfterMarkClearsEvidence` (N1 lands and is marked, the body is then replaced by corrupt bytes, the row converts to cleanup and completes: not restorable, body nil), `TestForeignTombstoneNotRestorable` (a tombstone whose `record_seq` is not candidate+1: not restorable), `TestMigratedDeleteNotRestorable` (legacy record migrated by the delete: body nil, N1 succeeds, not restorable), `TestOldPendingRowNotRestorable` (a normal row written without a body completes: not restorable), plus one test per extra path Task 1 found.
- [ ] **Step 2:** Run them. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run them plus `go test ./internal/console -run 'Retire|Lifetime'`. Expected: PASS.
- [ ] **Step 5:** Commit `console: keep proven evidence of a retired record (#658)`.

### Task 5: `restoreProof` and the staging check

**Files:**
- Create: `internal/console/restore.go`, `internal/console/restore_staging.go`
- Test: `internal/console/restore_test.go`

**Interfaces:**
- Consumes: Tasks 2-4; `hostsMode`, `lifetimesOn`, `cfg.HostClaim`, `provision.ReadHostIncarnation`, `s.store.PendingForHost(host, "")` (non-locking; never `hostSettling`), `s.readRecord`, `homeRegionIn` (apiinstancemove.go:324).
- Produces:
  - `func (s *Server) hostHasStaging(ctx context.Context, host string) (bool, error)`: lists `moves/<host>/` (trailing slash) in the console region's data bucket, any object of any name, stops at the first; errors pass through. Same prefix as promotion (backend_exec.go:3849).
  - `type restoreAsk struct { Account, App, Lifetime, Host, Region string; Shape *provision.Record; From, Import bool }`. `Region` is the request's, normalized with `homeRegionIn` (so naming the home region equals ""). `Shape` is nil at the early call and the record actually being written at the deciding call.
  - `type restoreVerdict struct { Owner, Duplicate bool; Refusal *doorRefusal; Region string; RetirementOp string; Body *provision.Record }`.
    - `Owner` false: the door answers S1 (`msgHostUsed`, 409), unless `Refusal` is R1.
    - `Duplicate` true (owner, and a valid record of this account and app stands under the key): the door answers `instance <host> already exists` (409), as an ordinary create would. Checked right after stage 1, before any eligibility item.
    - `Refusal` nil with `Owner` true and `Duplicate` false: eligible; `Region` is the record region to write (the stored body's, "" for home).
  - `func (s *Server) restoreProof(ctx context.Context, ask restoreAsk) restoreVerdict`, implementing the admission table row by row, in its order. Row 2 compares identifiers as Task 1 Step 3 says. Row 10 checks `ask.Kind`, `ask.Addrs`, `ask.Role`, `ask.From`, `ask.Import`, `ask.Placement` and `ask.Pool` at every call, and `ask.Shape` when non-nil. Strings from Task 0. R7 is 409, or 422 if the door already answers shape refusals with 422 (say which in the commit).
  - `restoreAsk` gains `Kind, Role, Placement, Pool string; Addrs []string`: the request's kind, role and addrs, `appPlacement`'s answer and the manifest pool, all known before the region block.

- [ ] **Step 1: Write the failing table test** `TestRestoreProof` over a fixture that creates `shop.example.com` with lifetimes on and the history active, deletes it, then mutates one input per row: foreign account mark (Owner false), foreign app slot (Owner false), inventory mark with no owner (Owner false), unreadable mark (R1), a valid record of the owner under the key and nothing pending (Duplicate), mode incomplete (R2), lifetimes off (R2), claims on (R2), slot live with no valid record (R8), no origin row (R8), a lineage row with neither flag (R8), a lineage row on another app lifetime (R4), no row at the slot's incarnation (R8), newest retirement not restorable (R8), stored body seeded (R7), `ask.From` (R7), `ask.Shape` with a pool (R7), `ask.Shape` with HA (R7), stored body in another region (R5), request region different (R5), request naming the home region explicitly (eligible), `moves/<host>/build-state.json` present (R6), staging list error (R1), all good (eligible, `Region` equal to the stored body's, `Body` equal to the deleted record). Plus `TestRestoreProofPendingRetirement` (Review Focus 3: a delete pending before N1 with the record still valid, after N1, and after N2: R1 each time, never `Duplicate`; eligible once recovery settles it), `TestRestoreProofPrecedence` (for every pair of rows i < j in the table, a state where both apply answers row i; generated from the table, not hand-listed), `TestRestoreProofStaticKind` (`ask.Kind` static or service: R7 at the early call) and `TestRestoreProofTakesNoLocks` (call it while holding the app lock and the hostname exclusion for the same host; it returns within 1 s).
- [ ] **Step 2:** Run `go test ./internal/console -run 'TestRestoreProof'`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `console: one proof decides every restore (#658)`.

### Task 6: The door

**Files:**
- Modify: `internal/console/apiinstances.go` (`handleAPIInstanceCreate`: body struct :1565, after host validation :1662, region :1796-1933, leftover rail :2295, dispatch :2509, response :2593-2603)
- Modify: `internal/console/lifetimes_create.go` (mark step :138-146)
- Test: `internal/console/restore_door_test.go`

**Interfaces:**
- Consumes: Task 5's `restoreProof`, `restoreAsk`, `restoreVerdict`.
- Produces:
  - Body field `Restore bool` with tag `json:"restore"`.
  - The restore intent travels to the core as `withRestore(ctx, restoreAsk) context.Context` / `restoreFrom(ctx) (restoreAsk, bool)`, set only by `handleAPIInstanceCreate`.
  - In `createRecordWithLifetimeLocked`, under the locks it holds, as its first restore-aware step: right after `regionalRecheck` and before `s.admit` (:99) and `planCreateLocked` (:103), and independent of the `rec.DataKind()` mark block (so a static or service record cannot skip it). If `restoreFrom(ctx)`, run the deciding `restoreProof` there with `Shape: &rec` (the record about to be written) and keep its verdict for the rest of this hold; nothing between it and the mark step may answer for a restore except a store or bucket error. Act on that verdict alone: eligible makes a `markConflict` a pass and sets `a.RestoreOf = verdict.RetirementOp`; `Duplicate` returns `release.ErrCASConflict` (the core's existing duplicate answer); any other verdict returns its refusal as a `hostsUsedError`.
  - C2: in the same core, when an ordinary create's mark step answers S1, run `restoreProof` with `Shape: &rec`; if eligible, the refusal message is C2 instead of S1. (`markForCreate` only sees `HostUse`, so the hint is decided here, where the record is.)
  - Response gains `"restore": true` on a restore.

- [ ] **Step 1: Write the failing door tests** through the real door (production-wired: real handler, store, `ltStore` bucket): `TestRestoreRoundTrip` (create, write a row to the replica prefix, delete, restore: 201 with `restore: true`, the record's host and region match, incarnation is N+1, the allocation carries `RestoreOf`), `TestRestoreTwice` (Review Focus 4), `TestRestoreRetriedAfterSuccess` (Review Focus 2: the first restore's response is dropped, the retry answers `instance <host> already exists`, no second allocation), `TestRestoreRecordAppearsBetweenEvaluations` (a record lands after the early proof, paused with `pauseGate`: the locked evaluation answers the duplicate), `TestRestorePendingAppearsBetweenEvaluations` (two traces, each paused after the early proof: another restore's allocation is left pending with no record; and a completed restore whose delete is left pending before N1. Each resumed restore answers R1, 503, with R1's body, and writes no allocation), `TestRestoreRegion` (Review Focus 5: none, the home region named explicitly, and the console's own region all pass; another region is R5; with the app's default region set to another region, a restore still writes the stored body's region), `TestRestoreRefusesPlacedApp` (after the delete, the app gains a fleet placement written with `s.store.SetAppPlacement` directly, since the placement door refuses changes under an active history, fleets.go:816-828: R7; and separately a manifest pool: R7), `TestRestoreKeepsRegionPolicy` (after the delete, the manifest's `Regions` no longer includes the home region: the ordinary region refusal, as an ordinary create gets), `TestRestoreStaticKindRefused` (a restore request with kind static or service: R7, and no record written), `TestRestoreStagingRefused` (any object under `moves/<host>/`, including only `build-state.json`: R6; a listing error: R1; staging appearing between the evaluations, via `pauseGate`: R6 from the locked one), `TestRestoreSkipsLeftoverRailOnlyForOwnReplica` (a restore over `instances/<host>` passes; an ordinary create over the same leftovers still gets the rail's refusal), `TestRestoreForeignOwnerSeesOnlyS1` (another account, and another app, each with a conflicting region, staging, missing body and older app lifetime: the response bytes equal an ordinary create's S1), `TestRestoreOwnerSeesDetail` (the rightful owner gets R2, R4, R5, R6, R7, R8 for the same setups), `TestOrdinaryCreateHintsRestore` (C2 for the owner; S1 for anyone else; S1, not C2, for the owner when staging holds only `build-state.json` or the staging list fails), `TestRestoreRacesOrdinaryCreate` (Review Focus 1), `TestRestoreAfterLegacyLineageRefused` (spec §8: create with lifetimes off after activation, cut over, delete, purge the app and recreate it under the same name, restore: R4 or R8, never 201), `TestRestoreAfterManagedEnrolment` (create, run `admitManagedHistory` so `@mode.At` moves, delete, restore: 201), `TestCreateWithoutRestoreUnchanged` (existing S1, S4, S5, leftover-rail and lock-order witnesses still pass unmodified; run them by name in Step 4).
- [ ] **Step 2:** Run `go test ./internal/console -run 'TestRestore|TestOrdinaryCreateHintsRestore'`. Expected: FAIL.
- [ ] **Step 3:** Implement. Order inside the handler: decode, validate host, read `appPlacement` (:1796) and the manifest pool, then if `Restore`: the early `restoreProof` with `Shape: nil` (S1, R1, duplicate or detail; a placed app is R7 there). In the region block, a restore chooses but does not skip: `raw` is the verdict's region name (the stored body's), the app-region default branch (:1815-1826) is not taken, and everything after it runs unchanged: home-name normalization, `checkReplicaCreate`, the `ValidRegion` and manifest `Regions` allow-list check (:1923-1929), the armed-placement gate and `checkPlacement`. A restore does not call `leftoverReplicaRefusal` at all (its duplicate, replica and staging answers are the admission table's rows 4 and 12); an ordinary create calls it exactly as today. Then the existing path to the core, where the deciding evaluation runs.
- [ ] **Step 4:** Run the Step 2 tests, then `go test ./internal/console -run 'HostsUsed|Leftover|LifetimeCreate|InstanceCreate|LockOrder'`. Expected: PASS.
- [ ] **Step 5:** Commit `console: restore a deleted instance through the create door (#658)`.

### Task 7: Guard simulation

**Files:**
- Create: `internal/console/restore_sim_test.go`

**Interfaces:**
- Consumes: the real create, delete, recovery and activation paths on `newLtOn`-style fixtures; `forceHostsState`; `admitManagedHistory`.
- Produces (test-only): `type stampStore struct{ release.Store; next func() time.Time }`, a release-store wrapper that, on a `Put` under `provision.HostsUsedPrefix` (marks and `@mode`), rewrites the body's `at` field to `next()` before passing the write through unchanged otherwise (create-only and CAS semantics kept). The mark and mode writers stamp with `time.Now()` (hostsused.go:613, hostsused_activate.go:441, managedhistory.go:60), which the cutover fixture clock does not reach; this wrapper is how the trace controls those stamps.

- [ ] **Step 1: Write `TestRestoreRefusesUnmarkedPredecessor`** (spec §4 Guard's fixed trace) on `stampStore`: fixture with app Q's warm database at the host's derived path on an inventoried box and no mark, slot or allocation, Q recorded as the writer in the data oracle; P creates the host with lifetimes on in incomplete mode without a wake (mark stamped T=110); activation runs with a listing that includes Q's file (stamped T=100); P deletes normally; P restores: R8. Before the restore, assert the stored stamps (mark 110, mode 100), P's surviving mark, P's slot, and no origin on P's allocation. Then evaluate rev 3's rule (mark `Source == "create"`, names P, `At > @mode.At`) on that state and assert it would admit P, so the trace discriminates.
- [ ] **Step 2: Write `TestRestoreProvenanceSimulation`:** a seeded generator over the actions of spec §4 Guard (including `stampStore` steps backwards and forwards, and managed enrolment), starting each seed from either an empty store or the Q fixture of Step 1. A data oracle records which (account, app, app lifetime) wrote each hostname's data, and its own model of the admission table (re-encoded in the test from its own state, never by calling `restoreProof`, the store accessors or the bucket). Assertions: (a) safety, a restore answers 201 only when every write under that hostname came from the restoring triple; (b) agreement, every restore's answer equals the oracle's row, which covers liveness: when the oracle's model says eligible (mode active now, lifetimes on, claims off, no pending work, origin and lineage clean, a restorable newest retirement, plain, home region, no staging), the answer is 201, and after an invalidation it is R2. Add the deterministic trace activation, create, delete, invalidate, restore (R2), reactivate, restore (201). Bounds: `-short` 50 seeds x 30 steps; otherwise 200 x 40, under 60 s on one core. Print the seed on failure.
- [ ] **Step 2b: Reduced priority in CI.** The simulation test re-executes its own test binary as a child (`os.Args[0] -test.run '^TestRestoreProvenanceSimulation$' -test.v` with `RESTORE_SIM_CHILD=1`) under `nice -n 10`, streams its output, and fails with the child's exit status; when `RESTORE_SIM_CHILD=1` it runs the simulation directly. If `nice` is not on PATH the parent fails rather than running un-niced. The child asserts its own priority on linux (skip on other GOOS) in a helper `niceValue() (int, error)` that returns `20 - raw` from `syscall.Getpriority(syscall.PRIO_PROCESS, 0)` (Linux returns 20 minus nice), and fails unless the nice value is at least 10. The parent forwards `-test.short=true` when `testing.Short()`, and `-test.timeout` equal to the parent's remaining deadline (or 5m with none); the child logs its seed and step counts. Verify: a normal parent and a parent run under `nice` both pass; a child launched without `nice` fails the priority check. Nothing else in the shard changes.
- [ ] **Step 3:** Run `nice go test ./internal/console -run 'TestRestoreRefusesUnmarkedPredecessor|TestRestoreProvenanceSimulation'` and time it. Expected: PASS within the bound. Then break `restoreProof` locally three ways and confirm each fails: drop the origin requirement (fixed trace or safety fails); refuse whenever `@mode.At` moved after the origin (agreement fails on the managed-enrolment case); swap table rows 3 and 4 (agreement and `TestRestoreProofPrecedence` fail). Restore them.
- [ ] **Step 4:** Commit `console: simulate restore provenance (#658)`.

### Task 8: Docs, census, handoff

**Files:**
- Modify: `docs/site/cli.md` (beside :1230, Task 0's approved section, verbatim)

- [ ] **Step 1:** Add the section.
- [ ] **Step 2:** Run `make census-card`. Expected: no unit or envelope changed. If anything did, stop and run the census process in AGENTS.md.
- [ ] **Step 3:** Draft the CLI's `--restore` flag request for the carlos CLI repo as an amadan discussion there, citing the body field.
- [ ] **Step 4:** Commit `docs: restoring a deleted instance (#658)`. Then the whole-branch Astra review (three rounds at most), CI green on the tip, `amadan branch describe`, and merge only with Paul's go.

After release and the dev roll: the dev witness from spec §8 (create, write a row, delete, restore, read the row back; refusals), reported on #658.

## Plan round 1 dispositions

All accepted.
1. P1 recursive lock: the proof uses `PendingForHost` and takes no lock (Global Constraints; Task 5 `TestRestoreProofTakesNoLocks`).
2. P1 duplicate unreachable: `Duplicate` verdict right after stage 1 (Task 5), carried through both evaluations (Task 6).
3. P1 migrated rows marked: only a non-nil body is ever marked; evidence-write failure stays pending (Task 4).
4. P2 staging outside the proof: `hostHasStaging` moved into `restoreProof` (Task 5), so the locked evaluation and C2 include it.
5. P2 effective shape and region: the deciding evaluation sees the built record; the restore skips region resolution; C2 is decided in the core with the record (Task 6).
6. P2 conversion keeps evidence: `ConvertRetirementKind` clears it (Task 4).
7. P2 clock: `stampStore` controls mark and mode stamps (Task 7).
8. P2 required traces: the legacy-lineage and managed-enrolment witnesses are named door tests (Task 6); the Q fixture is a generator start state; liveness is asserted; the full run is bounded in code (Task 7).

## Plan round 2 dispositions

Stopping rule 2 applied (refusal precedence, rounds 1 and 2); Paul chose the cut (#658, 2026-11-08): one admission table, enforced in `restoreProof`, pinned by a generated precedence test and an independent oracle.
1. P1 duplicate before pending: table rows 3 then 4; `TestRestoreProofPendingRetirement` covers before N1, after N1 and after N2.
2. P1 liveness after invalidation: the oracle's model includes the current mode; the invalidate, restore, reactivate, restore trace is deterministic.
3. P2 region block: a restore chooses the region but keeps every validation; placement and pool are row 10 inputs; the deciding call runs outside the `DataKind()` block; static and service are refused.
4. P2 CI priority: Task 7 Step 2b's niced child process with a priority assertion.
5. P2 tie-break: `rowid` after `created_at`.

## Plan round 3 dispositions

Paul's go on #658 (2026-11-08): apply without a fourth round; Task 6's own Astra review checks the placement in code.
1. P1 gates before the deciding proof: it now runs before `admit` and `planCreateLocked` inside the hold, and a restore bypasses the leftover rail entirely (Task 6), with the two paused traces as witnesses.
2. P1 priority inverted: `niceValue` normalizes `20 - raw` (Task 7 Step 2b).
3. P2 `-test.short` lost: forwarded, with a child timeout and logged bounds.
