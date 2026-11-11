# Member backups, slice 2a: restore tests published per box — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Every box with sleeping instances runs the restore drill nightly and publishes its own record, `control/verify/<ref>.json`, whose verdicts are bound to the instance identity they tested, and operators are alerted when a test fails, keeps being unverified, or falls more than 7 days behind.

**Plan rev 4** (2026-11-11): Astra plan round 3 READY for slice 1 and NOT READY here on the repeated group-assignment family; Fable 5.2 (`FABLE-GUIDANCE-group-assignment.md`, SOUND WITH CHANGES) showed the asymmetry yields at worst a harmless double drill, never a missed host. Paul chose to accept double drills and apply Fable's changes (2026-11-11), marked **(F2-N)**; no fourth Astra round, the whole-branch build review covers it. **Plan rev 3**: Astra plan round 2 (`CODEX-FINDINGS-member-backups-plans-R2.md`) applied, marked **(P2-N)**; for the repeated group-assignment family Paul chose to build an authoritative assignment source now (2026-11-11), Task 2. **Plan rev 2**: Astra plan round 1 (`docs/superpowers/notes/reviews/member-backups/CODEX-FINDINGS-member-backups-plans.md`, READY AFTER FIXES) fully applied; findings marked **(P-N)**.

**Architecture:** `hibernate-verify` stops sharing one deployment-wide key. Each run opens the `dbreads` identity bracket per host, plans with `dbdoor.PlanFrom`, restores pinned to that TXID, closes the bracket, and records a v2 verdict. It works oldest first inside a 45-minute budget, publishes every 10 minutes, and leaves a local copy the box agent turns into alert rules. Freshness is compared only when this box holds the host's live lease.

**Tech Stack:** Go; `internal/dbverify`, `internal/ops`, `internal/dbreads`, `internal/lease`, `internal/host` (bootstrap, agent, moves, units), `internal/metrics` + `internal/alerting` + console alert registration, `internal/release` (change index), `internal/hostops`.

**Spec:** `docs/superpowers/specs/2026-11-11-member-backups-design.md` rev 4.1 (approved by Paul 2026-11-11): §3 (all bullets except the console reader, `copy_since` and the test line, which are slice 2b) and §7's 2a row. Rulings D4. Discussion #898.

## Global Constraints

- Record key: `control/verify/<ref>.json`, one per box, written only by that box. `<ref>` is the box's lease reference (the agent's `metricsBoxLabel`), never `os.Hostname()`.
- `control/restore-verify.json` is no longer written or read by any code; its text mentions move to the new key.
- On group boxes freshness will almost always be `unknown`: a sleeping HA host's lock is a release marker `ParseOwner` refuses (`internal/hafresh/lock.go:45-53,73`), and an awake host is held by its server, which is the assigned box only about one time in n. Restore integrity is still proved. "The holder drills what it holds awake" is a later refinement (F2-3).
- Verdicts never say "current". `stale` only when proved, and only when the lock read succeeded, `held == true`, `hafresh.ParseOwner` succeeded and `Ref == self` (`lockstate.go:39-47,78` keeps an expired owner string) (P-14); otherwise freshness is `unknown`, the local database is not read, and it is not a failure.
- Budget: drills oldest first (never verified, then stalest `VerifiedAt`), 45 minutes per run by default (`-budget`), `-max` default 0 (no count cap). Publish every 10 minutes and at the end.
- The bracket: identity captured before planning, confirmed after the last replica byte AND before every replica-derived outcome is recorded (empty plan, restore error, integrity failure, stale), as `dbreads` does (`read.go:119-135,174-179`) (P-11). Any difference discards the restore and records `unverified` with reason `record_changed` (from `dbreads.CodeRecordChanged`, `"record-changed"`) or `moving`.
- The budget is a deadline, not just a start cut-off: the run context's deadline reaches planning, download, restore and `CheckDBContext`; publishing uses its own 30-second context (P-10).
- Group boxes (`CARLOS_BOX_REFERENCE=group`): a host is drilled only by the box its assignment names, where the assignment is `boxchoice.HRW(host, refs)` over that host's own `Serving` set from `Edge.DutySnapshot` (`internal/edge/wakeplacement.go:202`), the same per-host evidence and HRW the HA duties use when a host has no lock (`haduties.go:63-66,233-242`); the duties prefer the release marker's box first (`:68-70`), which the drill deliberately doesn't (F2-4). A box counts itself before it advertises a host (`wakeplacement.go:177-193`, `TestWakeSnapshotSelfAdoptsBeforePublication`), so two boxes may drill one host on the same night; that is accepted (own key per box, read-only restore). A host drilled by none needs the top scorer dead, draining unseen or unusable, all transient and recorded. The agent computes it for every HA host on a 5-minute timer, not on demand, and writes it locally (Task 2). Fixed boxes drill every local sleeping host as today (P-9, P2-9).
- Scratch stays on disk (`TMPDIR=%C/carlos-verify`, `TestVerifyDrillsRestoreToDiskNotTmpfs`).
- Alert thresholds: `verify_failed@<host>` on a failed verdict; `verify_unverified@<host>` after 3 consecutive unverified runs for any reason except `not_reached`; `verify_coverage` when any host's last decided verdict (passed or failed) is older than 7 days, or it has none and was first seen more than 7 days ago.
- Copy: only strings approved in Task 0, verbatim; no em dashes.
- Census: the root-read census (`TestPlan14RootReadCensus`) and the record-write census (`TestPlan9B8RecordWriteCensus`) both cover this slice; Task 9 handles both. Overlay name `member-backups-2a`.
- Local verification: changed packages only, `-run`. CI runs the full suite.
- Commit subjects under 80 characters, body after a blank line, ending `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`. One amadan task per plan task.

## Review Focus

1. **A host moved off this box since the last run**: its verdict leaves this box's record on the next run (Merge drops hosts not in the fleet) and no verdict for it is written mid-move. Test in Task 5.
2. **A host deleted and recreated with the same name during a drill**: the new incarnation gets no verdict from the old copy. Test in Task 5.
3. **Two boxes running at once**: neither changes the other's record (CAS on each box's own key). Test in Task 4.
4. **A box whose agent hasn't written its self label yet (fresh boot)**: the run publishes nothing and exits non-zero with a clear log line, rather than publishing under the hostname. Test in Task 5.
5. **A run killed at 30 minutes**: everything verified up to the last 10-minute publish is in the bucket. Test in Task 5.

---

### Task 0: Copy review

**Files:** Create `docs/superpowers/plans/member-backups-slice2a-copy.json`; create `approved_member_backups_2a_copy_test.go` (repo root).

- [ ] **Step 1:** Draft the operator-facing strings with IDs `MB2A-C1`..: rule texts for `verify_failed` ("A restore test failed for {host}."), `verify_unverified` ("A restore test couldn't run for {host} three nights in a row: {reason}."), `verify_coverage` ("Restore tests on {box} are more than 7 days behind."), their notify subjects, and the reason labels (`record_changed`, `moving`, `not_reached`, `nothing_replicated`, `restore_error`, `no_lease_holder`).
- [ ] **Step 2:** Run the copy-review skill; apply Paul's edits verbatim to the JSON record.
- [ ] **Step 3:** `TestApprovedMemberBackups2aCopy` via `checkApprovedCopy` (`approved_copy_test.go:71`), skipped until Task 8 lands the strings.
- [ ] **Step 4:** Commit.

### Task 1: The identity bracket as a shared function

**Files:** Create `internal/dbreads/identity.go`; modify `internal/dbreads/agent.go:209` (`check` calls it); test `internal/dbreads/identity_test.go`.

**Interfaces:**
- Produces:
  - `type Identity struct { Account, App, Host, Region, Incarnation string }`
  - `func CaptureIdentity(ctx context.Context, s release.Store, region, account, app, host string) (Identity, provision.Record, string /*code*/, error)`: the record read fresh; code `CodeRecordChanged` when missing, wrong region, pooled, fleet-placed, `ClassRefusal != ""` or a bad shape; `CodeMoving` when `rec.Move != nil`; `""` otherwise.
  - `func ConfirmIdentity(ctx context.Context, s release.Store, want Identity) (provision.Record, string, error)`: `CaptureIdentity` again, then `CodeRecordChanged` unless the identity is equal.
- `Agent.check` becomes `ConfirmIdentity(ctx, a.cfg.Store, Identity{req.Account, req.App, req.Host, a.cfg.Region, req.Incarnation})`, with no behaviour change.

- [ ] **Step 1: Failing tests:** `TestCaptureIdentityRefusals` (one row per code path above); `TestConfirmIdentityDetectsRecreate` (same name, same and another account, new `CreatedAt` → `record-changed`); `TestConfirmIdentityDetectsMove`.
- [ ] **Step 2:** `go test ./internal/dbreads -run 'Identity'` → FAIL.
- [ ] **Step 3:** Implement; refactor `check`.
- [ ] **Step 4:** `go test ./internal/dbreads -run 'Identity|Agent|Read'` → PASS (the existing `agent_test.go:31` recreation cases unchanged).
- [ ] **Step 5:** Commit.

### Task 2: The box's own reference and the drill assignment, readable by the drill (P-9, P2-9)

**Files:** Create `internal/boxself/boxself.go` (leaf package) and test; create `internal/host/verifyassign.go` and test; modify the agent start in `internal/host/agent.go` (beside `lease.SetSelf` and `svc.SetDutyView`, `:1267`) to write the self file and start the assignment loop. Add exported `HRW(host string, refs []string) (string, bool)` to `internal/boxchoice` with today's `dutyHRW` body; `dutyHRW` (`haduties.go:401`) stays as a one-line wrapper calling it, so `haduties_test.go:122` and the `go:linkname` in `internal/host/hadrain_twobox_minio_linux_test.go:85` keep working (P2-15).

**Interfaces:**
- Produces:
  - `type Self struct { Ref string; Group bool }`; `func Write(dataDir string, s Self) error` (atomic `<dataDir>/monitor/self.json`, `v: 1`, mode 0644); `func Read(dataDir string) (Self, error)` (`os.ErrNotExist` when absent; refuses an empty or invalid ref).
  - `type Assignment struct { At time.Time; Hosts map[string]string /*host -> winning ref*/; Unknown []string /*HA hosts whose snapshot was not Usable or had no serving box*/ }`; `func WriteAssignment(dataDir string, a Assignment) error` and `func ReadAssignment(dataDir string) (Assignment, error)` (atomic `<dataDir>/monitor/verify-assign.json`).
  - In `internal/host`: the closure at `agent.go:1267` is extracted and named once, `func dutyView(e *edge.Edge, lifetimes ...) func(registry.Route) boxchoice.WakeSnapshot`, and passed to both `svc.SetDutyView` and the assignment loop (F2-2).
  - In `internal/host`: `func computeAssignment(routes []registry.Route, snap func(registry.Route) boxchoice.WakeSnapshot, now time.Time) boxself.Assignment`: for each route with `rt.HA`, take `snap(rt)`; if `!Usable` or `len(Serving) == 0`, list it in `Unknown`; else `Hosts[rt.Host] = boxchoice.HRW(rt.Host, refs of Serving)`. The agent runs it every 5 minutes over the registry's routes with **the same view function it passes to `svc.SetDutyView`** (`agent.go:1267`: `SidecarDutySnapshot` for sidecars, `DutySnapshot` otherwise), named once and used by both, on group boxes only.
  - `boxchoice.HRW` byte-identical to today's `dutyHRW`.

- [ ] **Step 1: Failing tests:** `TestBoxSelfRoundTrip`, `TestBoxSelfReadMissing`, `TestBoxSelfRefusesEmpty`, `TestAssignmentRoundTrip`; in `internal/host`, `TestAgentWritesSelfRefEqualToLeaseRef` (fixed and group fixtures); `TestHRWMatchesDutyHRW` (golden values); `TestHRWAssignsEachHostOnce` (three refs, 1,000 hosts; removing one ref moves only its hosts); **in `internal/edge`** (its fixture helpers `wakeFile`/`wakeMap` are unexported, `wakeplacement_test.go:20,40`) `TestDrillAssignmentCoversEveryHost` (F2-2, F2-5): three boxes' edges files in one region; for each box compute `HRW(host, refs of DutySnapshot(rt).Serving)`; assert for every host **at least one usable box names itself, and exactly one in steady state**. Cases: steady state (exactly one); a box whose own file doesn't yet advertise the host (a double is allowed, none is forbidden); a draining box; a peer file older than 15 minutes; a box with no signing key; a sidecar route; a quiet box (HA boxes rewrite their file every 5 minutes, `internal/host/edgesfile.go:1083`). In `internal/host`: `TestComputeAssignment` over a stub view (Usable/not, empty Serving → `Unknown`), and `TestAgentUsesOneDutyView` (the same `dutyView` value reaches `SetDutyView` and the assignment loop).
- [ ] **Step 2:** Run → FAIL.
- [ ] **Step 3:** Implement. Write after the group-reference wait, alongside `lease.SetSelf`.
- [ ] **Step 4:** `go test ./internal/boxself ./internal/boxchoice ./internal/edge ./internal/host ./internal/activator -run 'BoxSelf|Assignment|SelfRef|HRW|DrillAssignment|DutyView|Duty'` → PASS.
- [ ] **Step 5:** Commit.

### Task 3: Restore pinned to a planned transaction

**Files:** Modify `internal/lease/check.go:88`; test `internal/lease/check_test.go`.

**Interfaces:**
- Produces: `func VerifyReplicaAt(ctx context.Context, bucket, prefix, region, dir string, txid uint64) (uint32, error)`: restores exactly through `txid` (Litestream restore options' TXID) under `ctx`, runs `CheckDBContext(ctx, path)` (`check.go:44`; not `CheckDB`, which uses `context.Background()`) (P-10), returns the change counter, removes the file before returning on every path. `VerifyReplica` becomes `VerifyReplicaAt(..., 0)` (0 = latest), unchanged for its callers.

- [ ] **Step 1: Failing tests:** `TestVerifyReplicaAtStopsAtTheTarget` (replicate three batches; pin to the second batch's TXID; the restored counter equals a restore of batch two, not three); `TestVerifyReplicaAtHonoursCancel` (a cancelled context stops it and leaves no file in `dir`).
- [ ] **Step 2:** `go test ./internal/lease -run VerifyReplica` → FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** PASS, existing `VerifyReplica` tests included.
- [ ] **Step 5:** Commit.

### Task 4: `dbverify` v2: one record per box

**Files:** Modify `internal/dbverify/dbverify.go` and its tests; `internal/release/changeindex.go:71` (+ `changeindex_test.go`); `internal/hostops/mutation_classifier.go:64`; `internal/moves/offline.go:72` (text only).

**Interfaces:**
- Produces:
  - `func KeyFor(ref string) string` → `"control/verify/" + ref + ".json"`; refuses an invalid ref. The old `Key` constant is removed.
  - `Verdict` v2 fields: `Result string` (`passed|failed|unverified`), `Reason string`, `Identity Identity` (a struct in `dbverify` mirroring `dbreads.Identity` field for field, so the leaf package imports nothing new; Task 5 converts), `Prefix string`, `BracketOpenedAt, VerifiedAt time.Time`, `TXID uint64`, `WrittenAt time.Time`, `RestoredBytes int64`, `Freshness string` (`stale|unknown|not_stale`), `UnverifiedRuns int`, `FirstSeen time.Time`, `LastDecidedAt time.Time` (advanced only by `passed`/`failed`) (P-12). `OK`/`Unverified` stay as derived accessors for `Failures()`/`Unverified()`.
  - `Record{V: 2, Box: ref, CheckedAt, Hosts map[string]Verdict}`.
  - `func Merge(prior *Record, ref string, now time.Time, fleet []string, results map[string]Verdict) *Record` (callers pass the run-start record as `prior` on every publish within a run, P2-16): keeps unvisited fleet hosts, drops hosts not in the fleet, adds never-seen fleet hosts as `unverified`/`not_reached` with `FirstSeen = now`, carries `FirstSeen`, and sets `UnverifiedRuns` to prior+1 for an unverified result (except `not_reached`), else 0. `LastDecidedAt` carries over through unverified results; when a result's identity differs from the prior verdict's, `FirstSeen`, `LastDecidedAt` and `UnverifiedRuns` reset (P-12).
  - `func Load(ctx, s release.Store, ref string) (*Record, error)`, `func Publish(ctx, s release.Store, rec *Record) error` (CAS on `KeyFor(rec.Box)`), `func RemoveHost(ctx, s release.Store, ref, host string) error`.
  - `ChangeScope("control/verify/<ref>.json")` → `"control/verify/<ref>", true`; anything deeper or without `.json` → false.
  - The mutation classifier gains `{prefix: "control/verify/"}` in place of the old exact row.

- [ ] **Step 1: Failing tests:** extend `TestMerge*` for `FirstSeen`, `UnverifiedRuns` (three unverified runs → 3; a pass resets; `not_reached` doesn't count), `LastDecidedAt` (a pass six days ago then two unverified nights keeps the pass's time; an identity change resets); `TestPublishWritesOnlyItsOwnKey` (two refs, interleaved publishes, each record intact); `TestRemoveHostOwnRecordOnly`; `TestChangeScope` cases for `control/verify/`; the classifier's table test.
- [ ] **Step 2:** `go test ./internal/dbverify ./internal/release ./internal/hostops -run 'Merge|Publish|RemoveHost|ChangeScope|Classif'` → FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** PASS.
- [ ] **Step 5:** Commit.

### Task 5: The nightly run

**Files:** Modify `internal/ops/ops.go:260-380` (`runHibernateVerify`), `internal/ops/hibernate_verify.go`; tests in `internal/ops/hibernate_verify_test.go`.

**Interfaces:**
- Consumes: Tasks 1-4; `boxchoice.HRW` and `boxself.Read` (Task 2).
- Produces:
  - `HibernatingRoute` gains `Account, App string` (from `registry.Route`).
  - `func VerifyHibernating(ctx context.Context, d Drill, hosts []HibernatingRoute, now func() time.Time, publish func(map[string]dbverify.Verdict)) map[string]dbverify.Verdict`, where `type Drill struct { Cfg *activator.Config; Store release.Store; Region, SelfRef, TmpDir string; Budget time.Duration; Max int; PublishEvery time.Duration }`.
  - Flags: `-budget` (default `45m`), `-max` (default 0), `-publish-every` (default `10m`, hidden).
  - The local alert copy: after each publish, the record is also written atomically to `<data>/monitor/verify.json`.

Host selection: fixed box, every local sleeping host; group box, the assignment is **read once at run start and used for the whole run** (F2-6), and only hosts whose `Hosts[host] == self.Ref` are drilled. An assignment older than 15 minutes or missing, a host listed in `Unknown`, **or a drill host that appears in neither `Hosts` nor `Unknown`** (the drill walks `ActivatorLeased() && DBPath != ""`, `hibernate_verify.go:59`, the producer walks `rt.HA`) is recorded `not_reached` with reason `no_assignment`, never skipped silently, so `verify_coverage` can fire for it (F2-1). A host assigned to another box is not in this box's record (P-9, P2-9).

Per host, in order: `CaptureIdentity` (on a code: `unverified` with that reason, next host) → `PlanFrom(ctx, rd, time.Time{})` → `VerifyReplicaAt(ctx, ..., plan.TXID)` → **`ConfirmIdentity` before any outcome is recorded**, including an empty plan, a plan error, a restore error and an integrity failure (on a code: discard, `unverified`) (P-11) → only then: `ErrNothingReplicated` → `unverified`/`nothing_replicated`; restore or integrity error → `failed`/`restore_error`; otherwise freshness: `lease.LockState` must return no error and `held`, `hafresh.ParseOwner` must succeed and `Ref == self.Ref`, then the existing `hibernateFreshness` (stale → `failed`/`stale`); in every other case `unknown`, with no local database read (P-14) → verdict with the plan's `TXID`, `At`, `RestoredBytes`. The run context carries the budget's deadline into every step (P-10); when it expires, the host in progress is abandoned (scratch removed, no verdict) and the rest become `not_reached` through `Merge`.

Empty fleet (P-13): if this box has no hosts to drill but `dbverify.Load` finds a prior record, it publishes an empty contribution and rewrites the local alert copy; if there is no prior record, it publishes nothing.

- [ ] **Step 1: Failing tests:**
  - `TestVerifyHibernatingBindsIdentity` (verdict carries identity, prefix, TXID, `WrittenAt`, bytes, bracket time).
  - `TestVerifyHibernatingBracket`: a table of deletion, same-account recreate, cross-account recreate and move, each injected during planning and during download, each combined with a successful restore, an empty plan, a restore error and an integrity failure: always `unverified` with `record_changed` or `moving`, never `failed` or `passed` (P-11).
  - `TestVerifyHibernatingFreshnessOnlyOnLeaseHolder`: lock held by another ref, expired self-owned lock, absent lock, malformed owner, unreadable lock → `unknown`, the local source never opened; held by self → stale detected as today (P-14).
  - `TestVerifyHibernatingBudget` (fake clock; budget reached after N hosts; the rest `not_reached`; oldest first kept).
  - `TestVerifyHibernatingDeadlineStopsBlockedWork`: a reader that blocks during download; at the deadline the step returns, scratch is empty, and the hosts finished before it are published through the separate publish context (P-10).
  - `TestVerifyHibernatingGroupAssignment`: with assignment files naming each host once, three boxes drill disjoint sets covering every host; a stale or missing assignment drills none and marks them `no_assignment`; a drill host absent from both `Hosts` and `Unknown` is recorded `no_assignment`; rewriting the assignment file mid-run changes nothing in that run (P-9, P2-9, F2-1, F2-6).
  - `TestVerifyHibernatingStreakOncePerRun`: one host unverified throughout a run with four periodic publishes and a final one: its `UnverifiedRuns` rises by exactly one (P2-16).
  - `TestRunHibernateVerifyEmptyFleetClearsPrior`: a prior record with one host, then a run with none, publishes an empty record and an empty local copy; with no prior record nothing is published (P-13).
  - `TestVerifyHibernatingPublishesPeriodically` (publish called at each 10-minute mark and at the end with everything finished so far).
  - `TestRunHibernateVerifyRefusesWithoutSelfRef` (no `self.json`: no publish, non-zero exit, log names the file).
  - `TestRunHibernateVerifyWritesLocalAlertCopy`.
  - Update `TestVerifyHibernatingHonoursTheCap` for `-max` default 0.
- [ ] **Step 2:** `go test ./internal/ops -run 'Hibernat'` → FAIL.
- [ ] **Step 3:** Implement. The self ref comes from `boxself.Read(dataDir)`; the region from `CARLOS_REGION` (the unit loads `/etc/carlos/host.env`). **Every periodic and final publish merges the run's cumulative results into the record loaded at run start**, never into the last publish (P2-16).
- [ ] **Step 4:** PASS, including `TestVerifyDrillsRestoreToDiskNotTmpfs`.
- [ ] **Step 5:** Commit.

### Task 6: Arm the drill

**Files:** Modify `internal/host/bootstrap.go:166-217` (move `carlos-hibernate-verify.timer` from `inertUnits` to `enabledUnits`), `internal/host/units/carlos-hibernate-verify.service` (header comment names the new key), `internal/host/host_test.go:50,1331-1352`, `internal/host/units_isolation_test.go:66` as needed.

- [ ] **Step 1: Failing test:** update `TestBootstrapPlanJSONNamesWhatALiveRunArms` so the timer is armed and only `carlos-restore-verify.timer` stays inert.
- [ ] **Step 2:** `go test ./internal/host -run 'TestBootstrapPlan|Units'` → FAIL.
- [ ] **Step 3:** Implement. A box with no sleeping hosts runs and exits 0, publishing only as Task 5's empty-fleet rule says.
- [ ] **Step 4:** PASS.
- [ ] **Step 5:** Commit.

### Task 7: Move landing uses the box's own record

**Files:** Modify `internal/host/movespass.go:576` (wire `func(ctx, s, h) error { return dbverify.RemoveHost(ctx, s, cfg.Box, h) }`), test stubs at `movesland_test.go:420,655,1727`, `movescutguard_test.go:78`, `movesinstall_test.go:230`.

The landing box clears any verdict for the host from its own record (one left from an earlier stay). The source box's verdict leaves at that box's next run, because `Merge` drops hosts no longer in its fleet; 2b's `copy_since` hides it from the console in between.

- [ ] **Step 1: Failing test:** `TestLandingRemovesHostFromOwnVerifyRecord` (seed this box's record with the host; land; the host is gone from `KeyFor(cfg.Box)` and no other key was written).
- [ ] **Step 2:** `go test ./internal/host -run 'Landing|MovesLand|MovesInstall|MovesCut'` → FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** PASS.
- [ ] **Step 5:** Commit.

### Task 8: Operator alerts

**Files:** Modify `internal/metrics/alert.go` (`Observation` gains `Verify *VerifyReading`; three rules in `Evaluate`), `internal/host/metrics_loop.go:533-545,604` (read `<data>/monitor/verify.json` into the observation each tick), `internal/alerting/ruletext.go:28`, `internal/console/alertsignals.go:447`, `internal/console/alertnotify.go` (copy keys), the `alertRuleOrder` list; remove Task 0's test skip.

**Interfaces:**
- Produces: `type VerifyReading struct { Failed []string; UnverifiedStreak map[string]int; UnverifiedReason map[string]string; Behind []string /*hosts past 7 days*/; Box string }`, built by `func ReadVerify(path string, now time.Time) (*VerifyReading, error)` in `internal/metrics` (missing file → nil, no rules).
- Rules: `verify_failed@<host>`, `verify_unverified@<host>` (streak ≥ 3), `verify_coverage` (`len(Behind) > 0`), using `RuleFor`/`SplitRule` (`alert.go:151,155`) like `restarts@<unit>`.

- [ ] **Step 1: Failing tests:** `TestEvaluateVerifyRules` (each rule fires and clears; `not_reached` never counts toward the streak; a missing reading fires nothing); `TestReadVerifyBehind` (7-day boundary, never-verified with `FirstSeen` older than 7 days); `TestAlertRuleOrderCoversVerify` (the existing order test extended); `TestApprovedMemberBackups2aCopy`.
- [ ] **Step 2:** `go test ./internal/metrics ./internal/host ./internal/console ./internal/alerting . -run 'Verify|AlertRuleOrder|ApprovedMemberBackups2a'` → FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** PASS.
- [ ] **Step 5:** Commit.

### Task 9: Census and branch close

- [ ] **Step 1:** Root-read census: `make census-card`; write the CLAIMS file; `make census-propose NAME=member-backups-2a CLAIMS=<file>`; post the proposal on #280; wait for the other-family reviewer's approval. Commit the overlay and chain line.
- [ ] **Step 2:** Record-write census: add a layered inventory function for the new `dbverify.Publish`/`RemoveHost` digests following `instance_restore_658_census_test.go`; `go test ./internal/... -run TestPlan9B8RecordWriteCensus` → PASS.
- [ ] **Step 3:** Changed packages only with `-run` for every test named above; push; `amadan ci status -branch <name>` green.
- [ ] **Step 4:** Whole-branch review: Astra, plus Fable (this arms a nightly job on every box). Three rounds at most.
- [ ] **Notes for slice 2b (F2-7), not built here:** a host reassigned between group boxes arrives on the new box as never-seen (its 7-day clock restarts, and a `failed` alert on the old box clears unresolved); 2b's reader should seed from the previous owner's newest verdict for the same identity, and ignore `control/verify/<ref>.json` records whose box has left the roster.
- [ ] **Step 5:** Release and roll, dev first. Dev check: after one night every dev box with sleeping hosts has `control/verify/<ref>.json`, `control/restore-verify.json` is untouched since the roll, a move of a dev instance clears it from the landing box's record, and no alert fired spuriously. Report on #898. Then ask Paul before the flagship roll.
