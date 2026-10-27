# Region HA P1b-1: takeover of a terminated box's hosts Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A born-HA host whose box is terminated comes back on a surviving box of its pool once its lease has expired (within about 15 minutes of the death), instead of never.

**Architecture:**
- **The pure decision.** `hafresh.DecideAcquire` gains one proof, `Proofs.OwnerTerminated`, and one row: another box's **expired** lock whose instance EC2 confirms `terminated` is taken. Every other row is P1a's, unchanged.
- **The oracle.** `termfence` gains a confirmer: one `DescribeInstances` for the owner's instance id, checked against this box's own account and region, with spec §9.2's cache (positive 24 h, negative 10 s).
- **The wiring.** The box learns its account and region from the identity document it already reads. The activator hands the proof to `lease.AcquireHA`. Every takeover is request-driven: the first request for the host at a survivor after expiry runs the acquire.

**Tech Stack:** Go 1.26, aws-sdk-go-v2 (S3 conditional writes, EC2 `DescribeInstances`), `internal/lease/leasetest`, the seeded simulation in `internal/sim/regionha`.

**Spec:** `docs/superpowers/specs/2026-10-26-region-ha-without-claims-design.md` (rev 6.1) §9.2, §9.4's "owner confirmed terminated" row (narrowed by N-HA9), and Paul's rulings below. P1a's plan, `docs/superpowers/plans/2026-10-26-region-ha-p1a-first-slice.md`, is the base this slice changes.

**Status: rev 3.1. Astra round 3 (final): READY AFTER FIXES; its one P2 (r3.1, the third box's outputs and `tofu init`) is fixed in Task 6 Step 2. Review closed.**

## Rulings

**N-HA8 (Paul, 2026-10-27).** P1b is cut into slices. This slice, P1b-1, is takeover on confirmed termination, request-driven. No SQS consumer, no scan, no duties. Why now: under P1a, a born-HA host on a dead box never comes back, which is worse than a legacy host.

**N-HA9 (Paul, 2026-10-27, after Astra rounds 1 and 2; stopping rule 2).** A survivor takes a terminated box's lock **only once that lock has also expired**. Same-box re-take stays at expiry, exactly as in P1a. Why: an upload the dead process already sent can still land; `CompleteMultipartUpload` can run for minutes after S3 receives it (AWS API reference), and replica and manifest keys carry no ownership generation. A time margin shorter than the lease is not defensible. The 15-minute lease is the margin every legacy host's takeover and P1a's same-box recovery already rely on, so this slice adds no new timing assumption. Making either path faster needs storage fencing, its own design (follow-ups).

Deferred to later slices: storage fencing, same-box re-take before expiry, forwarding (§6), duties and the scan (§7), the termination queue consumer (§9.1), deleting the dead box's edges file (§9.3 step 2), the serving latch and lifecycle hook (§10), hairpin (§12.4), roles.

Task 1 writes both rulings into the spec.

## Round history

| Round | File | Verdict |
|---|---|---|
| 1 | `CODEX-PLAN-REGION-HA-P1B1-R1.md` | NOT READY: 3 P1, 2 P2 |
| 2 | `CODEX-PLAN-REGION-HA-P1B1-R2.md` | NOT READY: 1 P1, 2 P2 |
| 3 | `CODEX-PLAN-REGION-HA-P1B1-R3.md` | READY AFTER FIXES: 1 P2 (fixed in rev 3.1) |

| Finding | Disposition in rev 3 |
|---|---|
| r1.1 / r2.1 P1: a dead process's already-sent upload can land after the take (fault family I1, storage writes crossing ownership generations) | **Cut by N-HA9.** The early rows (unexpired takeover, same-box before expiry) and the 60 s settle are gone. The takeover row requires expiry. |
| r1.2 P1: a partial identity never retries | Resolved in rev 2 (r2 confirmed); kept: Task 3. |
| r1.3 P1: an uncatchable sim rule | The rule is gone with the early same-box row. |
| r1.4 / r2.2 P2: I5 fairness | Task 5's finalization: the visibility bound and expiry, then confirmation attempts, then fault-free wakes, independent of the mutated confirmer; a witness with no requests between termination and finalization. |
| r1.5 P2: graceful stop | Resolved in rev 2 (r2 confirmed); kept: Task 6. |
| r2.3 P2: no drill observation points | Task 2 logs every real describe and the first accepted evidence per instance id; Task 6 collects them from the journal. |

## Global Constraints

- **Termination is evidence only when** a `DescribeInstances` reply names the owner's instance id in this box's own account and region, in state exactly `terminated` (§9.2). `shutting-down`, `stopped`, `stopping`, a missing instance and an error are not evidence. Absence is never evidence.
- **Takeover needs both:** the lock has expired by this box's clock, and the owner is confirmed terminated. An unexpired lock of another box is held, and the confirmer is not asked.
- **Cache:** a confirmed termination is kept 24 h; a "not terminated" answer, or an error, 10 s, per instance id.
- **Who may take over:** only a box that already serves the host's route (its pool), because the request has to reach that box's activator. No new placement rule.
- **No proof without identity.** An HA acquire refuses when this box's reference, instance id, account or region is unknown (`lease.ErrNoSelf`). A lock without `iid=` can never be confirmed terminated or re-taken.
- **Same-box recovery:** unchanged from P1a (expiry plus `sameBoxProven`).
- **Restore after a takeover** is P1a's no-marker restore: the local copy is never kept (`hafresh.KeepNoMarker`).
- **Owner format unchanged:** `box/v1;ref=<ref>;iid=<iid>;pid=<pid>;ha=1`. Account and region are not added to it.
- **Budget:** a takeover wake is P1a's 1 GET + 1 conditional PUT, plus 1 EC2 `DescribeInstances` (no S3 cost). A wake refused on another box's expired lock adds at most one describe per 10 s per owner instance id. Non-HA hosts and unexpired locks: unchanged.
- **IAM:** none new. The box role's inventory statement already allows `ec2:DescribeInstances` (`infra/modules/region-host/main.tf:211-235`).
- **Cross-compile:** darwin and windows build. Nothing here is linux-only.
- **Copy:** none. Log lines are diagnostics.
- **Tests:** locally, touched packages only: `nice -n 19 go test <pkg> -run '<names>' -count=1`. Leave `GOCACHE` at its default.
- **Simulation:** one 3000-seed sweep per revision, serial, `nice -n 19`, `PAR=2`.

## Review Focus

1. **A stopped box, not terminated** (EC2 stop, a hibernating spot instance). Its HA hosts stay down until it starts or is terminated; no survivor takes them. Task 1: `TestDecideAcquireStoppedOwnerIsNotTaken`; Task 2: `TestConfirmStatesOtherThanTerminated`.
2. **A describe that fails** (throttling, a network error, a missing IAM grant). The host stays refused, the failure is cached 10 s, and the next request tries again. Task 2: `TestConfirmErrorIsCachedBriefly`; Task 4: `TestTakeoverDescribeFailureKeepsHostDown`.
3. **An owner instance id from another account or region** (a copied bucket, a cross-region lock). Never evidence. Task 2: `TestConfirmRefusesOtherAccountOrRegion`.
4. **A terminated owner whose lock has not expired yet.** Held, and no describe is made. Task 1: `TestDecideAcquireProofScope`; Task 4: `TestTakeoverWaitsForExpiry`.
5. **A box that has not learned its full identity yet** (IMDS slow or partial at boot). Its HA wakes refuse until the retry sets it; legacy hosts are unaffected. Task 3: `TestAcquireHARefusesWithoutInstanceID`, `TestAgentRetriesAPartialIdentity`.

---

Tasks 1, 2 and 4 are **[own review]** (stopping rule 3): they decide when a second box may write. Task 5 is the simulation **[own review]**. Task 6 is the dev drill and needs Paul's go before anything touches dev.

### Task 1: The acquire table takes a terminated owner's expired lock [own review]

**Files:**
- Modify: `internal/hafresh/acquire.go` (`Proofs`, the reason constants, `DecideAcquire`)
- Modify: `internal/hafresh/owner.go` (`Self`, `Self.Complete`)
- Test: `internal/hafresh/acquire_test.go`, `internal/hafresh/owner_test.go`
- Modify: `docs/superpowers/specs/2026-10-26-region-ha-without-claims-design.md` (§2, §9.4, §9.6, §9.8, §19: N-HA8, N-HA9)

**Interfaces:**
- Produces:
  - `type Self struct{ Ref, IID, Account, Region string }`. `OwnerFor` still writes only `Ref` and `IID`. Positional literals `Self{"b", "i-b"}` in tests become keyed.
  - `func (s Self) Complete() bool`: all four fields non-empty.
  - `type Proofs struct { SameBoxEmpty func() (bool, error); OwnerTerminated func(iid string) (bool, error) }`
  - `const ReasonTerminated = "holder terminated"`. The existing take reason `"same box, proven empty"` becomes `const ReasonSameBox`.

The table, in this order. Only the bold row is new:

| Lock | Proof | Decision |
|---|---|---|
| absent | | create |
| not HA-format | | refuse, leftover lock |
| release marker | | take |
| HA owner, unparseable | | refuse, malformed marker |
| unexpired, any owner | | held by the owner (no proof is called) |
| expired, owner IID is self.IID (non-empty) | SameBoxEmpty true | take, `ReasonSameBox` |
| expired, owner IID is self.IID | missing, false or error | refuse, `ReasonSameBoxUnsure` |
| **expired, owner IID another non-empty IID** | **OwnerTerminated(o.IID) true** | **take, `ReasonTerminated`** |
| expired, owner IID another or empty | missing, false or error | refuse, `ReasonOtherExpired` (plus `": " + err` on an error) |

`OwnerTerminated` is called only for an expired lock of another non-empty IID. `SameBoxEmpty` is called only for an expired lock of this box's IID.

- [ ] **Step 1: Write the failing tests:**
  - `TestDecideAcquireTable`: existing rows unchanged. Add: `{expired, other, terminated}` → `ActTake`; `{unexpired, other, terminated}` → `ActHeld`; `{expired, other, terminatedErr}` → `ActRefuse`; `{expired, iid-less other owner, terminated}` → `ActRefuse`.
  - `TestDecideAcquireReasons`: the terminated take's reason is `ReasonTerminated`; an error from `OwnerTerminated` gives a reason starting `ReasonOtherExpired + ": "`.
  - `TestDecideAcquireProofScope`: with proofs that record their calls, `OwnerTerminated` is called once with `"i-b"` for an expired lock of `i-b`, and never for an unexpired one, this box's own, or an `iid`-less owner's; `SameBoxEmpty` is never called for another box's lock.
  - `TestDecideAcquireStoppedOwnerIsNotTaken`: `OwnerTerminated` answering false on an expired lock of `i-b` → `ActRefuse`, `ReasonOtherExpired`.
  - `owner_test.go`, `TestSelfComplete`: each field missing in turn is incomplete; all four is complete.
- [ ] **Step 2: Run** `nice -n 19 go test ./internal/hafresh -run 'TestDecideAcquire|TestSelfComplete' -count=1`. Expected: FAIL (undefined fields and constants).
- [ ] **Step 3: Implement** the table in `DecideAcquire(v View, self Self, now time.Time, p Proofs) Decision`, `Self` and `Complete`. Update the doc comment's list to the table.
- [ ] **Step 4: Run** the Step 2 command, then `nice -n 19 go build ./... && GOOS=darwin go build ./... && GOOS=windows go build ./...`. Expected: PASS and clean builds (fix positional `Self{...}` literals the build reports).
- [ ] **Step 5: Write N-HA8 and N-HA9 into the spec:** both under §2's rulings; §9.4's row "Expired or unexpired, owner confirmed terminated" becomes "Expired, owner confirmed terminated (N-HA9)", with one sentence on why; §9.6's last bullet names storage fencing as the precondition for same-box takeover before expiry; §19's table gains a P1b-1 row above P1b; §9.8's timeline gains one line: until storage fencing, takeover also waits for the lease to expire, so the totals are up to about 15 minutes after the last renewal.
- [ ] **Step 6: Commit** `region-ha p1b-1: the acquire table takes a terminated owner's expired lock`.

### Task 2: `termfence.Confirmer`: is this instance terminated, in this box's account and region [own review]

**Files:**
- Create: `internal/termfence/confirm.go`
- Test: `internal/termfence/confirm_test.go`

**Interfaces:**
- Consumes: `termfence.EC2`, `DescribeInstance`, `FromDescribe` (existing).
- Produces:
  - `func SameAccountTerminated(self boxid.Cloud, iid string, o Observation) error`: nil only when `self.Complete()`, `iid != ""`, `iid != self.InstanceID`, and `o` is `Via == ViaDescribe`, `Found`, `o.InstanceID == iid`, `o.Account == self.Account`, `o.Region == self.Region`, `o.State == "terminated"`. Every refusal wraps `ErrNotEvidence`.
  - `type Confirmer struct { API func(ctx context.Context, region string) (EC2, error); Self func() boxid.Cloud; Now func() time.Time; Logf func(string, ...any); /* unexported cache, mutex */ }`
  - `func (c *Confirmer) Terminated(ctx context.Context, iid string) (bool, error)`: on a cache miss, one describe through `DescribeInstance(ctx, api, boxid.Cloud{Provider: "aws", Account: self.Account, Region: self.Region, InstanceID: iid})`; true only when `SameAccountTerminated` is nil. `ErrNotEvidence` answers `(false, nil)`; any other error `(false, err)`. A true answer is cached `ConfirmPositiveTTL`; false and errors `ConfirmNegativeTTL`. `API` is called lazily, once, and its client kept. An incomplete `Self()` answers `(false, err)` with no describe.
  - `const ConfirmPositiveTTL = 24 * time.Hour`, `ConfirmNegativeTTL = 10 * time.Second`.
  - **Observation points (r2.3).** Every real describe logs `termfence: describe %s: %s` (the iid, then the state, `not found`, or the error). The first accepted evidence for an iid logs `termfence: %s confirmed terminated (first evidence, request %s)` once per process. A cache hit logs nothing. Nil `Logf` means `log.Printf`.

- [ ] **Step 1: Write the failing tests** with the package's existing fake `EC2` (see `fence_test.go`'s describe fake), capturing `Logf`:
  - `TestConfirmTerminatedOwner`: a reply naming `i-b`, account and region equal to self's, state `terminated` → `(true, nil)`; the request asked for `i-b` alone in self's region; one `describe` line and one `first evidence` line.
  - `TestConfirmStatesOtherThanTerminated`: `running`, `stopped`, `stopping`, `shutting-down`, `pending` → `(false, nil)`; an empty reply (NotFound) → `(false, nil)`.
  - `TestConfirmRefusesOtherAccountOrRegion`: the reply's `OwnerId` differs → false; self's region is `eu-west-1` and the describe is issued only there.
  - `TestConfirmRefusesSelfAndIncompleteIdentity`: `iid == self.InstanceID` → false with no describe; `Self()` missing the account → `(false, err)` with no describe.
  - `TestConfirmCachesPositiveForADay`: two calls 23 h apart make one describe and one `first evidence` line; a call at 24 h + 1 s makes a second describe and no second `first evidence` line.
  - `TestConfirmErrorIsCachedBriefly`: a describe error → `(false, err)`; a call 5 s later makes no describe and answers `(false, err)` again; a call at 11 s describes again.
  - `TestConfirmNegativeCachedTenSeconds`: `running`, then a call at 9 s makes no describe; at 11 s with `terminated` → true.
- [ ] **Step 2: Run** `nice -n 19 go test ./internal/termfence -run 'TestConfirm' -count=1`. Expected: FAIL (undefined).
- [ ] **Step 3: Implement** `confirm.go` with the signatures above. The cache stores the answer and the error per iid.
- [ ] **Step 4: Run** the Step 2 command and the whole package: `nice -n 19 go test ./internal/termfence -count=1`. Expected: PASS.
- [ ] **Step 5: Commit** `region-ha p1b-1: termfence.Confirmer, one cached describe per owner`.

### Task 3: The box knows its account and region; an HA acquire refuses without the full identity

**Files:**
- Modify: `internal/host/haself.go` (`haSelfNow`, `haSelfRetry`, `readInstanceID` → `readIdentity`)
- Modify: `internal/host/agent.go:232` (the retry starts on `!self.Complete()`)
- Modify: `internal/lease/ha.go:66-70` (the self check in `acquireHATTL`)
- Test: `internal/host/haself_test.go`, `internal/lease/ha_test.go`

**Interfaces:**
- Consumes: `hafresh.Self` with `Account`, `Region`, and `Self.Complete` (Task 1).
- Produces:
  - `func readIdentity(client *http.Client, base string) (iid, account, region string, err error)`: the same IMDSv2 token and document read, within `haIdentityRead`, decoding `instanceId`, `accountId` and `region`.
  - `haSelfNow` fills all four fields; `haSelfRetry` sets the identity only once it is `Complete()`, and `agent.go:232` starts it whenever the startup identity is not `Complete()`. One predicate, both places (r1.2).
  - `lease.AcquireHA` returns `ErrNoSelf` when the self is not `Complete()`. Its message becomes `"lease: this box's identity (reference, instance id, account, region) is not known yet; HA acquire refused"`.

- [ ] **Step 1: Write the failing tests:**
  - `TestHASelfNowNamesTheBox` (extend): the fake IMDS document carries `accountId` `111122223333` and `region` `eu-west-1`; `haSelfNow` returns both.
  - `TestHASelfRetryWaitsForTheWholeIdentity`: a document with `instanceId` but no `region` does not call `set`; the next tick with all three does, once.
  - `TestHASelfRetrySetsALateInstanceID` (update): its fake document gains `accountId` and `region`.
  - `TestAgentRetriesAPartialIdentity`: through the production entry (the code at `agent.go:232`, extracted to a function if needed): a startup identity with `IID` but no `Region` starts the retry, and a later complete document reaches `lease.CurrentSelf()`.
  - `TestAcquireHARefusesWithoutInstanceID`: `lease.SetSelf(hafresh.Self{Ref: "a"})`, then `AcquireHA` → `errors.Is(err, ErrNoSelf)` with zero requests on the fake store; the same with `IID` set and `Region` empty.
- [ ] **Step 2: Run** `nice -n 19 go test ./internal/host -run 'TestHASelf|TestAgentRetriesAPartialIdentity' -count=1` and `nice -n 19 go test ./internal/lease -run 'TestAcquireHARefusesWithout' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement** the changes. Update every `lease` and `activator` test fixture that sets an HA self with only `Ref` or `Ref` and `IID` so it carries all four (the build and `go test ./internal/lease ./internal/activator -run 'HA|SameBox' -count=1` find them).
- [ ] **Step 4: Run** the Step 2 commands and `nice -n 19 go test ./internal/lease ./internal/activator -run 'HA|SameBox|Lease' -count=1`. Expected: PASS.
- [ ] **Step 5: Commit** `region-ha p1b-1: the box's lease identity carries its account and region`.

### Task 4: The activator hands the proof to the HA acquire; the agent wires the confirmer [own review]

**Files:**
- Modify: `internal/activator/hawake.go:317` (the `Proofs` built in `acquireClassified`)
- Modify: `internal/activator/activator.go` (a new `ExecBackend` field next to `StartupSwept`)
- Modify: `internal/lease/ha.go` (the acquire's log word)
- Modify: `internal/host/agent.go:476` (the wiring)
- Test: `internal/activator/hatakeover_test.go` (create), `internal/lease/ha_test.go`, the nearest existing agent-wiring test in `internal/host`

**Interfaces:**
- Consumes: `hafresh.Proofs.OwnerTerminated` (Task 1), `termfence.Confirmer.Terminated` (Task 2), the full `hafresh.Self` (Task 3).
- Produces:
  - `ExecBackend.OwnerTerminated func(ctx context.Context, iid string) (bool, error)`. Nil: no takeover (as in P1a).
  - `func (b *ExecBackend) ownerTerminated(ctx context.Context, rt registry.Route) func(iid string) (bool, error)`: nil when the field is nil. On true it logs `activator: %s: the holder %s is terminated (EC2) and its lease expired; taking the host over`. On an error it logs at most once a minute per host (a twin of `sameBoxState.alarm`'s throttle).
  - `lease`: the acquire's log word follows the winning round's decision: `first wake`, `clean marker`, `unclean marker`, `same-box takeover`, `holder terminated`. `classifyAndTake`'s callback keeps the last `hafresh.Decision` it saw.
  - The agent builds one `termfence.Confirmer` with `Self` from `lease.CurrentSelf()` (as `boxid.Cloud{Provider: "aws", ...}`) and `API` building an `ec2.Client` through `rootaws.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))`, and sets `eb.OwnerTerminated = confirmer.Terminated`.

- [ ] **Step 1: Write the failing tests:**
  - `hatakeover_test.go`, `TestTakeoverOfATerminatedHolder`: a fake HA lock owned by `box/v1;ref=b;iid=i-b;pid=7;ha=1`, expired; `OwnerTerminated` answers true for `i-b`. The wake acquires, the lock's new owner names this box with generation + 1, the lease log says `holder terminated`, and the wake restores (`haWake.view` has no marker; the keep reason is `no-marker`).
  - `TestTakeoverWaitsForExpiry`: the same lock, unexpired: the wake fails with `errLeaseHeld`, `OwnerTerminated` is not called, nothing written.
  - `TestTakeoverDescribeFailureKeepsHostDown`: expired; `OwnerTerminated` answers an error: `errLeaseRefused`, lock unchanged.
  - `TestNoTakeoverWithoutTheOracle`: `OwnerTerminated` nil; an expired lock of `i-b` is refused, nothing written.
  - An agent-wiring test: `eb.OwnerTerminated` is set when the agent builds the backend.
- [ ] **Step 2: Run** `nice -n 19 go test ./internal/activator -run 'TestTakeover|TestNoTakeover' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement** the field, `ownerTerminated`, the `Proofs` at `hawake.go:317` (`hafresh.Proofs{SameBoxEmpty: b.sameBoxEmpty(ctx, rt), OwnerTerminated: b.ownerTerminated(ctx, rt)}`), the log word and the agent wiring.
- [ ] **Step 4: Run** the Step 2 command, then `nice -n 19 go test ./internal/activator ./internal/lease ./internal/host -run 'HA|SameBox|Takeover|Lease|AgentEntry' -count=1`, then the three `go build` targets from Task 1 Step 4. Expected: PASS and clean builds.
- [ ] **Step 5: Commit** `region-ha p1b-1: the HA wake takes a terminated holder's host once its lease expired`.

### Task 5: The simulation terminates boxes [own review]

**Files:**
- Modify: `internal/sim/regionha/world_test.go` (termination truth, the confirmer), `actions_test.go` (`terminate`, `lateUpload`, `decideAcquire`'s proofs), `invariants_test.go` (I5 after a termination), `rules_test.go` (new rules), `witness_test.go` (one witness per new rule), `sim_test.go` (the action mix, the finalization)
- Modify: `internal/sim/regionha/expected-outcomes.txt` only if a rule is a documented miss

**Interfaces:**
- Consumes: `hafresh.DecideAcquire` with `OwnerTerminated` (Task 1). The model drives the real decision; mutations change only what the model hands it.
- Produces:
  - `func (w *world) terminate(b *box)`: everything `crash` does, plus every unit's processes gone (stragglers included), the box's disk and local copies gone, and the box never restarts. `w.terminated[iid]` (with its tick) is world truth, read by the oracles. EC2 visibility follows 1 to 12 ticks later (`w.visibleAt[iid]`).
  - The confirmer, a separate model function the mutations change: true only once visible; a seeded 10 % of its calls answer an error while faults are on.
  - **`lateUpload`:** a process that dies (crash or terminate) with a replica or manifest upload in flight lands it at a seeded tick from 0 up to `TTL - 1` ticks after its last renewal, through the existing `replicaWrite` / `manifestWrite` with the dead pid. This models P1a's and the legacy path's assumption: an upload already sent settles within the lease. The existing writer oracle fails I1 if it lands after another process took the lock.
  - **Finalization and I5 after a termination (r1.4, r2.2):** at the end of a run, for every host whose lock names a box terminated in truth, if some live box of the host's pool exists: turn faults off; advance past the visibility bound and the lock's expiry; give each such box one confirmation attempt, then one fault-free wake attempt. Only then fail I5 if no box holds the host. The schedule reads world truth, never the confirmer, so a mutated confirmer cannot skip the check. With no eligible survivor, I5 does not apply.
- New rules (each caught alone, each with a witness):
  - `"takeover-unconfirmed"`: the confirmer answers true for a box that is alive or hung. Expected: I1.
  - `"takeover-before-expiry"`: the model hands `DecideAcquire` a lock whose expiry it moved to the past, for a terminated owner. Witness: terminate with a replica upload in flight that lands at tick `TTL - 2`, a survivor's wake right after visibility. Expected: I1 (the late write after the take).
  - `"no-takeover"`: the confirmer never answers true. Witness: terminate, no requests at all until finalization. Expected: I5.

- [ ] **Step 1: Write the three witnesses** in `witness_test.go` and add the rules to `allRules`.
- [ ] **Step 2: Run** `nice -n 19 go test ./internal/sim/regionha -run 'TestWitness' -count=1`. Expected: FAIL (the actions and rules are not modelled).
- [ ] **Step 3: Implement** `terminate`, visibility, the confirmer, `lateUpload`, the finalization, the I5 check and the action mix (terminate at about the rate of `crash`).
- [ ] **Step 4: Run** the witnesses, then one sweep as `mutate.sh`'s header says: `D=$(mktemp -d -p "$TMPDIR" rhasim.XXXXXX); go test -c -o "$D/regionha.test" ./internal/sim/regionha/ && RHASIM_PAR=2 nice -n 19 internal/sim/regionha/mutate.sh "$D/regionha.test" 3000; rm -r "$D"`. Expected: every rule caught alone, no EXPECTED-MISS change, the unmutated sweep clean.
- [ ] **Step 5: Commit** `region-ha p1b-1: the simulation terminates boxes`.

### Task 6: Dev drill. Needs Paul's go before anything touches dev.

Release and roll by the platform release recipe in the README and the roll-order rule (dev boxes, dev console, check; flagship only after this drill passes, with `CONSOLE_HA_REGIONS` unset there). Log every step with UTC times in the session's own roll log. Collect the observation points with `journalctl -u carlos-edge --since <t> | grep -E 'termfence: |holder terminated|taking the host over|restored \('` on each survivor.

- [ ] **Step 1: Pre-checks on dev.** On leo and sophie, from the agent's environment: `aws ec2 describe-instances --instance-ids <the other box's id> --region eu-west-1` answers (the role allows it). Both boxes run the new release; `agent: lease locks name this box` shows the iid. Every HA lock on dev carries `iid=`.
- [ ] **Step 2: The third box.** In `platform-infrastructure/dev`, add `region-ie-c.tf`, a copy of `region-ie-b.tf` with `host_ie_c`, `carlos-dev-ie-c`, `carlos-dev-host-c`, and its outputs renamed `ie_c_eip` and `ie_c_instance_id` (referencing `module.host_ie_c`). Run `tofu init` (the new module) and `tofu validate`, read `tofu plan -target=module.host_ie_c`, then apply only that module (`tofu apply -target=module.host_ie_c`; a whole-root apply restarts every box). Bootstrap it as ie-b was, with `CARLOS_POOLS=hapair`, and check `hapair-a1`'s route is nested on it and its certificate is mirrored.
- [ ] **Step 3: Stop drill.** Wake `hapair-a1` on box C (requests through C only) and write a row. Read `lock.json`: C's owner, no marker. `aws ec2 stop-instances --skip-os-shutdown` C, and read `lock.json` again: unchanged. Probe through leo and sophie every 5 s until 5 minutes past the lock's `expires_at`. Expected: held until expiry, refused after (`stopped` in the describe lines); never taken; at most one `termfence: describe` line per 10 s per box.
- [ ] **Step 4: Takeover drill.** `aws ec2 start-instances` C and wait for its agent. Wake `hapair-a1` on C again (requests through C only), write rows w1 to w3, check `lock.json` is C's non-marker lock, then `aws ec2 terminate-instances --skip-os-shutdown` C, probing through leo and sophie every 5 s, and check `lock.json` is still C's. Expected: held until expiry; then `termfence: ... confirmed terminated (first evidence ...)`, `the holder ... is terminated (EC2) and its lease expired; taking the host over`, `HA lease acquired ... (holder terminated)`, `restored (no-marker)`; rows w1 to w3 present except at most the last second's (stream class). Record separately: the terminate call, the lock's `expires_at`, each survivor's first evidence, the take, `restored`, first 200. **Pass: no take before `expires_at`; first 200 within 1 minute after `expires_at`; no write lost before the last second.**
- [ ] **Step 5: Clean up.** `tofu destroy -target=module.host_ie_c` and delete `region-ie-c.tf` (one commit adding, one removing, or neither pushed: say which in the log). `hapair-a1` asleep behind a clean marker. Pools on leo and sophie stay.
- [ ] **Step 6: Report** on the branch's amadan discussion: both timelines, describe counts, and any deviation.

## Census

Agent-run changes only (`internal/hafresh`, `internal/termfence`, `internal/lease`, `internal/activator`, `internal/host`'s agent wiring and identity read). Expected classes: `body` and `sites`. Run `make census-card`, CLAIMS, `make census-propose`; a cross-model reviewer approves.

## Spec gaps and follow-ups

- **Storage fencing** (r1.1, r2.1): replica and manifest writes carry no ownership generation, so every takeover, legacy hosts' included, relies on an upload settling within the 15-minute lease. A generation-isolated layout (or publication conditional on the lock's generation) is its own design. It is the precondition for same-box re-take before expiry and for takeover before expiry. To be filed on amadan with the round 1 and 2 findings.
- **A lock without `iid=`** written by P1a on a box that had not learned its instance id can never be taken over. Task 3 stops new ones; Task 6 Step 1 checks dev for old ones.
- **Cross-region requests** for a taken-over host may still dial the dead box until its edges entry ages out (§9.3 step 2 is deferred). Step 4 notes whether dev sees it.
- **Always-on workers and due wakes** of a dead box's host wait for a request (no scan in this slice).
- **#440** items (publisher mutex, files outside the files dir, BindsTo premise) stay on #440.
