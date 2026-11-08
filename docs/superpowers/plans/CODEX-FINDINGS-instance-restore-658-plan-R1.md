# Instance restore #658: implementation-plan review, round 1

Reviewed `design-instance-restore-658` at `b769582f394cdb2244cc0810a2d0b581deb4046b`, as requested. The brief names `2dab3aa0b2e91f51682e3d54a776b53a18ac23d0`; the plan is unchanged between those commits. Authorities were the approved rev 5 spec and the existing implementation. The diff against the amadan remote's local `origin/main` (`f864af5efe6ad301a3e507e99c5c07589c24a186`) contains only the nine restore design/review/plan documents, so the inspected implementation is merged code. No subagents or tests were run. Only this findings file was written.

This is implementation-plan round 1. The spec's three completed rounds remain closed; none of the findings below reopens the approved provenance rule or the accepted hibernation guarantee.

## P1

### 1. The proof's pending-operation helper reacquires locks held by its second caller

**Tasks:** 5 and 6.

**Problem and evidence:** Task 5 explicitly consumes `hostSettling` (`docs/superpowers/plans/2026-11-08-instance-restore-658.md:125`), while Task 6 runs the same proof at the mark step under the create's locks (`:150`). `hostSettling` is a locking wrapper: it calls `withAppHost` (`internal/console/lifetimes.go:329`). That wrapper takes the app and hostname locks (`:206`, `:216`). The lifetime create already holds both when it enters `createRecordWithLifetimeLocked` (`internal/console/lifetimes_create.go:47`, `:49`) and reaches its mark step (`:138`). The app lock uses a plain `sync.Mutex` (`internal/console/applocks.go:38`, `:65`); hostname exclusion is also explicitly non-reentrant (`internal/console/lifetimes.go:181`).

**Failure scenario:** An otherwise eligible restore passes the early proof and reaches the second proof. Its call to `hostSettling` waits for the app lock that the same request holds. It never reaches `BeginAllocation`, and the mutex wait does not end when the request context expires. Subsequent work for that app also blocks. Calling the proof from the ordinary create's locked S1/C2 path has the same problem.

**Concrete fix:** Make the pending-operation read inside the proof non-locking, using `PendingForHost(host, "")` or the existing `admit` core (`internal/console/lifetimes.go:224`, `internal/console/lifetimes_store.go:345`). State which caller holds the locks: the early read is advisory; the second read is under the existing create hold. Do not invoke `hostSettling` from that hold. Add a bounded real-door witness and run the existing lock-order witness with it.

**Invariant:** Restore admission must finish under one app/hostname lock hold, without recursive acquisition.

### 2. The early proof makes the promised duplicate response unreachable

**Tasks:** 5 and 6; Review Focus 2.

**Problem and evidence:** The plan promises the ordinary `already exists` response after a successful restore (`docs/superpowers/plans/2026-11-08-instance-restore-658.md:27`, `:154`). However, Task 5 explicitly makes a live slot R8 (`:131`), and Task 6 returns the early proof's refusal immediately after host validation (`:156`). The existing duplicate checks run much later: the leftover rail reads the record and returns its duplicate response (`internal/console/apiinstances.go:2295`, `:2302`, `:2309`; `internal/console/createleftovers.go:151`), and the locked create returns a conflict for a valid record (`internal/console/lifetimes_create.go:213`). Neither is reached after the early R8.

**Failure scenario:** Restore succeeds, but its 201 response is lost. The owner retries the identical request. Ownership still passes, but the slot is now live, so the new early proof returns R8. `TestRestoreRetriedAfterSuccess` fails: the result says restore was unavailable for the old instance instead of saying this instance already exists.

**Concrete fix:** Specify an owner-authorized existing-record check before the live-slot eligibility refusal. Preserve S1 for foreign ownership, R1 for pending work, and R8 for a live slot without a valid existing record. Carry the duplicate result through the door without treating it as restore eligibility; retain the locked duplicate check for races. Include the lost-response retry and a record appearing between the two evaluations.

**Invariant:** Retrying an accepted create must retain the ordinary duplicate response, without weakening ownership or authorizing another allocation.

### 3. Successful N1 marks migrated deletions restorable despite the task's required assertion

**Task:** 4, supported by Task 2.

**Problem and evidence:** Task 4 says to mark a normal row immediately whenever N1's `WriteRecord` returns nil (`docs/superpowers/plans/2026-11-08-instance-restore-658.md:107`). It separately requires a nil candidate body after migration in the same delete call (`:110`) and a test asserting that this row is not restorable (`:112`). Task 2's setter checks only normal kind and row existence (`:71`). On main, the migration branch replaces `rec` and its ETag and then creates a normal retirement (`internal/console/lifetimes_retire.go:142`, `:157`, `:171`). That row proceeds through the same successful N1 write as any other normal retirement (`:317`, `:323`).

**Failure scenario:** Delete a legacy record with lifetimes on. Migration succeeds, the planned candidate body is nil, and N1 succeeds. The specified success hook sets `restorable = 1`, so `TestMigratedDeleteNotRestorable` fails. The same unconditional hook can mark an old pending normal row that was created before the new columns existed. The missing origin may still prevent restore, but the retirement evidence itself contradicts the task's contract.

**Concrete fix:** Make the successful-write rule conditional on a valid captured candidate bound to `RecordETag`. Explicitly leave nil-body rows unmarked, including same-call migrations and old pending retirements. If the candidate cannot be proven, complete retirement without restore evidence. If persisting valid evidence fails, return pending before N2/N3 so recovery can still inspect the tombstone. Add witnesses for both nil-body cases and a failed evidence write.

**Invariant:** A restorable flag attests to the stored candidate body; successful retirement alone is insufficient.

## P2

### 4. Staging is excluded from the shared proof, so the locked evaluation and C2 are incomplete

**Tasks:** 5 and 6.

**Problem and evidence:** The approved spec includes staging in stage 2 and requires both stages to run again under the create locks; C2 requires both stages to pass (`docs/superpowers/specs/2026-11-07-instance-restore-658-design.md:38`, `:50`, `:54`, `:69`). The plan explicitly excludes R6 from `restoreProof` and places it only after the early call (`docs/superpowers/plans/2026-11-08-instance-restore-658.md:129`, `:156`). The locked call and C2 call invoke only that incomplete proof (`:150`, `:152`). The old leftover check cannot substitute: it enumerates LTX files, not arbitrary objects (`internal/console/createleftovers.go:71`, `:85`), while promotion lists and mirrors the entire staging prefix (`internal/activator/backend_exec.go:3849`, `:3862`).

**Failure scenario:** With only `moves/<host>/build-state.json` present, an ordinary create can pass the LTX rail and reach S1. The planned C2 probe says it is eligible and advertises restore, but the actual restore door returns R6. Also, a staging object or listing failure introduced between the early proof and the locked proof is absent from the deciding evaluation. The planned staging test only exercises the early check.

**Concrete fix:** Put `hostHasStaging` inside the shared proof after ownership, shape and region checks, and call it on every deciding evaluation. Move its implementation dependency into Task 5, or an earlier task. Add C2 cases with staging and listing errors, plus a paused-door case changing the staging answer before the locked evaluation.

**Invariant:** The door, the locked admission and the restore hint must use the same complete eligibility rule.

### 5. The plan does not connect the early request shape to the record that will actually be written

**Tasks:** 5 and 6.

**Problem and evidence:** `restoreAsk.Shape` is defined as the record the door built (`docs/superpowers/plans/2026-11-08-instance-restore-658.md:127`), but the proposed first call is immediately after host validation (`:156`). At that point no such record exists: main resolves fleet placement at `internal/console/apiinstances.go:1796`, the channel/runtime at `:2013` and `:2066`, constructs `rec` at `:2091`, sets its runtime at `:2121`, and stamps HA at `:2371`. Task 6 transports the early `restoreAsk` in context (`docs/superpowers/plans/2026-11-08-instance-restore-658.md:149`) without specifying that the final evaluation replaces its shape with the actual `rec`.

The region instruction also needs an explicit branch through this construction. Home records use `""`, even when the caller names the home region (`internal/console/apiinstancemove.go:320`). Merely forcing that empty value before the existing region block leaves app-region defaulting enabled (`internal/console/apiinstances.go:1815`, `:1824`); fleet placement can override it later (`:1922`). The approved spec forbids those placement decisions for a restore (`docs/superpowers/specs/2026-11-07-instance-restore-658-design.md:39`).

**Failure scenario:** After a plain predecessor is deleted, the app acquires a pool or fleet placement. A proof built only from the decoded request sees a plain shape; the later constructor adds the new placement. Replaying the unchanged context value does not validate that resulting record. Likewise, an eligible home restore with no requested region can be redirected by the app's default region if the builder only assigns the early verdict to `req.Region`.

**Concrete fix:** Specify how ownership precedes the reads needed to derive the effective request shape, and how that shape includes manifest pool, placement, runtime and prospective HA. Preserve the request's original region separately, normalize explicit home names, and bypass app/nearest-region selection for restores while retaining placement validation. At the locked evaluation, validate the actual record being passed to the create core. State how ordinary S1 handling supplies its complete shape to C2 too: `markForCreate` currently receives only `HostUse`, which contains no pool, runtime, HA or lifetime (`internal/console/hostsused.go:631`, `:668`; `internal/provision/hostsused.go:51`). Add effective-shape and home-default witnesses.

**Invariant:** The proof must authorize the shape and region actually published, including values derived by the server.

### 6. Cleanup conversion can retain a flag set earlier in the same retirement

**Tasks:** 2 and 4.

**Problem and evidence:** The spec requires conversion to cleanup to leave `restorable` unset (`docs/superpowers/specs/2026-11-07-instance-restore-658-design.md:79`). Task 4 adds marking immediately after N1 and tests a cleanup conversion, but does not specify clearing already-persisted evidence (`docs/superpowers/plans/2026-11-08-instance-restore-658.md:108`, `:112`). The dispatcher observes again on every round (`internal/console/lifetimes_retire.go:253`) and can convert a normal row after observing corruption (`:294`). `ConvertRetirementKind` currently updates only kind and ETag (`internal/console/lifetimes_store.go:265`). Restricting the setter to normal rows does not prevent a marked normal row from subsequently becoming cleanup.

**Failure scenario:** N1 succeeds and evidence is marked. Before the next classification, the record body is replaced by corrupt bytes. The dispatcher converts the pending row to cleanup and completes it. Unless conversion clears the flag, the newest evidence still reports restorable. A test that introduces corruption before N1 will not cover this transition.

**Concrete fix:** Clear `restorable` atomically in the normal-to-cleanup update, and ensure the candidate is no longer usable as restore evidence after its ETag is replaced. Add the sequence successful N1 → marked evidence → corrupt body → cleanup conversion, asserting the final flag is false.

**Invariant:** Cleanup retirement must never retain normal-retirement restore authority.

### 7. The supplied fixture clock cannot drive the timestamp discriminator

**Task:** 7.

**Problem and evidence:** Task 7 consumes the fixture clock and requires a backward step followed by real activation; the old timestamp rule must then admit the final state (`docs/superpowers/plans/2026-11-08-instance-restore-658.md:166`, `:168`). The fixture clock changes only `lifetimesNow` (`internal/console/lifetimes_cutover_test.go:45`). Mark timestamps use `time.Now().UTC()` (`internal/console/hostsused.go:613`), activation uses its own `time.Now().UTC()` (`internal/console/hostsused_activate.go:441`, `:468`), and managed enrollment does likewise (`internal/console/managedhistory.go:60`). None reads that fixture clock.

**Failure scenario:** Implement the fixed trace with `l.clock.Advance` as the named fixture supports. The mark and activation still receive advancing wall-clock timestamps, so the final assertion that rev 3's `mark.At > mode.At` would admit P fails. Omitting that assertion instead lets the test pass without reproducing the earlier timestamp failure.

**Concrete fix:** Add an explicit deterministic timestamp mechanism to the test design: a clock seam used by these writers, or a test store wrapper that assigns controlled timestamps at their writes while preserving their create-only/CAS behavior. Assert the stored timestamps, retained P mark, absent origin and Q data-oracle ownership before comparing the old and new rules. Do not rely on the cutover clock to control unrelated writers.

**Invariant:** The fixed trace must actually discriminate the rejected timestamp rule from the approved origin rule.

### 8. Required delivery witnesses are left to random action selection, and the oracle cannot detect lost eligibility

**Tasks:** 5–7.

**Problem and evidence:** Spec §8 explicitly requires the post-activation lifetimes-off create → cutover → delete → app purge/recreate refusal, and a managed-fleet enrollment after origin that remains restorable (`docs/superpowers/specs/2026-11-07-instance-restore-658-design.md:109`). Neither is a named door witness in Tasks 5 or 6 (`docs/superpowers/plans/2026-11-08-instance-restore-658.md:131`, `:154`). Task 7 includes the spec's actions by reference, but its only required generated assertion is that every accepted restore belongs to the writer triple (`:169`). It does not require either full trace to occur or assert that an eligible restore succeeds.

**Failure scenario:** A regression that refuses every restore after managed enrollment satisfies the simulation's one-way safety assertion. A bounded random run may also never assemble the lifetimes-off/cutover/purge sequence, so it need not exercise round 2's empty-lineage failure. A table row with a manually changed app lifetime is not the real migration-and-recreation witness required by §8.

**Concrete fix:** Add both deterministic real-door traces, with a required refusal for the legacy lineage and a required success after managed enrollment. Keep the randomized actions as additional coverage. Also make the historical Q-data fixture explicitly available as a generator starting state, as §4 Guard requires, rather than only as the separate fixed test. Specify how the simulation runs niced in CI: the plan currently applies `nice` only to its local command (`:170`), while the CI shard invokes ordinary `go test` (`.amadan/test-gate.sh:225`).

**Invariant:** The regression suite must exercise both prior provenance failures and preserve eligibility across unrelated mode-timestamp rewrites.

## P3

None.

**NOT READY**
