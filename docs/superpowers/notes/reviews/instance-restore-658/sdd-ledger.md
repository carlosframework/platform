# SDD ledger — plan: docs/superpowers/plans/2026-11-08-instance-restore-658.md

Spec: docs/superpowers/specs/2026-11-07-instance-restore-658-design.md (rev 5, approved by Paul 2026-11-08).
Branch design-instance-restore-658, worktree /home/paulca/.cache/design-instance-restore-658. Start tip e6930bae.
Reviews: Tasks 3-6 by Astra (codex -m gpt-6-astra, effort high; AGENTS.md rule 3, cross-family); Tasks 1, 2, 7, 8 by a Claude task reviewer; whole-branch by Astra.

## Pre-flight scan

| Pair / task | Produces vs consumes | Finding |
|---|---|---|
| T2 -> T3 | Allocation.RestoreOrigin / RestoreOf, BeginAllocation writes them | consistent |
| T2 -> T4 | Retirement.RecordBody, MarkRetirementRestorable; T4 also edits ConvertRetirementKind (store) | consistent; T4 owns the ConvertRetirementKind change |
| T2 -> T5 | HostLineage, NewestRetirement (incarnation, created_at, rowid desc), RetirementEvidence | consistent |
| T1 -> T3 | import marker for the origin exclusion | T3 waits on T1's note |
| T1 -> T4 | extra retirement paths become T4 tests | consistent |
| T1 -> T5 | identifier comparison for stage 1 / row 2 | consistent |
| T3 -> T6 | markForCreate returns (markObservation, *doorRefusal); core sets origin | T6 edits the same core block; consistent |
| T5 -> T6 | restoreProof, restoreAsk (incl. Kind, Role, Placement, Pool, Addrs), restoreVerdict (Owner, Duplicate) | consistent |
| T5/T6 -> T7 | real paths for the simulation; oracle must not call restoreProof | consistent |
| T0 -> T5/T6/T8 | approved strings in docs/superpowers/notes/instance-restore-658-copy.json | ids restore.R1..R8, restore.C2, docs.restore.* |
| T6 self | test name TestRestoreSkipsLeftoverRailOnlyForOwnReplica vs rev 4 "restore does not call the rail" | wording only: the test asserts restore passes over leftovers and ordinary create still refused |
| T1 self | Step 2 may "draft a discussion" | Ruling: the implementer writes the draft into the note; the controller posts it — posting is outside the worktree |
| T7 self | Step 2b child re-exec + niceValue | consistent after rev 4 |

Ruling: Task 0 is complete (copy deck approved by Paul with no edits, commit 769a26fa) — already done in-session — none.
Task 0: complete (commit 769a26fa, Paul approved)
Task 1: dispatched (opus, agent acc33794da8baaac7, BASE e6930bae)
Task 1: report DONE_WITH_CONCERNS (commit bbfacc81). Warm-file draft posted as discussion #664 (Issue).
Ruling: table row 9 requires the newest retirement to be kind normal AND state committed AND restorable — a row flagged at N1 can still end cleanup/void/refused — carried into Task 5 — cost if wrong: an eligible restore refused (R8), visible in tests.
Ruling: restore_origin is set only for a create entering through handleAPIInstanceCreate without from/import (a ctx flag the door sets), and only when rec.Seed, rec.Demo and rec.DemoClaim are nil — the core is shared with attach, seed, import and demo writers — carried into Task 3 — cost if wrong: some legitimate creates are never restorable (R8), never a safety loss.
Ruling: the claims on -> off cross-mode gap is accepted under the R2 non-goal (restore refuses with claims on; claims are shelved and never re-enabled) plus row 9's slot-incarnation match — cost if wrong: after a claims round trip, a restore could read stale evidence; revisit if claims ever return.
Task 1: fix round 1/5 dispatched (resume acc33794): :351 void row + 4 minors
Task 1: fix round 1/5 (5 addressed, 0 open; commits bbfacc81..b361f4e1)
Task 1: complete (commits e6930bae..b361f4e1, review clean)
Task 2: dispatched (sonnet, BASE b361f4e1)
Ruling: RetirementEvidence = Retirement (which now carries RecordBody) + Restorable; no shadowing RecordBody field — the plan listed RecordBody on both — none (naming only).
Ruling: MarkRetirementRestorable does not judge state; restoreProof requires normal+committed+restorable — consistent with the Task 1 ruling — none.
Task 2: complete (commits b361f4e1..39266bed, review clean)
Task 2: minor (deferred): TestRetirementEvidence's cleanup/orphan check is a raw count (error assertions already cover it)
Task 2: minor (deferred): pendingRetirements now loads record_body on every recovery scan; watch if bodies grow
Task 3: dispatched (opus, BASE 39266bed)
Task 3: report DONE (commit 25eab939); Astra review r1 launched
Task 3: complete (commits 39266bed..25eab939, Astra READY round 1)
Task 4: dispatched (opus, BASE 25eab939)
Task 4: report DONE (commit 5e78782e); Astra review r1 launched
Task 4: Astra r1 NOT READY: P1 record-write census (TestPlan9B8RecordWriteCensus) fails for retireRecordWithLifetimeLocked, retirementStepsLocked, and Task 3's createRecordWithLifetimeLocked.
Ruling: Task 3's census entry is fixed in Task 4's fix round (same gate, one layered inventory file) rather than reopening Task 3 — Task 3's Astra review missed it; the Task 4 re-review by Astra approves all three classifications — cost if wrong: none beyond review scope.
Task 4: fix round 1/5 dispatched (resume a5e546fb)
Task 4: fix round 1 committed 6fdc6b19; Astra re-review r2 launched
Task 4: fix round 1/5 (1 addressed, 0 open — record-write census layer; commits 5e78782e..6fdc6b19)
Task 4: complete (commits 25eab939..6fdc6b19, Astra READY round 2; census entries for 3 units approved by Astra)
Ruling: restoreAsk gains AccountID int64 (AppLife is keyed by acct.ID, Task 1 Step 3) alongside Account (sqid) — the plan's struct lacked it — none.
Ruling: row 7's "current app lifetime" L is the lifetime the door already resolves (doorLifetime / AppLife(acct.ID, app)); the proof compares lineage rows' AppLifetime to it — none.
Task 5: dispatched (opus, BASE 6fdc6b19)
Task 5: report DONE (commit f2dbba60); files restore_proof.go, restore_staging.go, restore_proof_test.go (restore.go already holds app trash restore).
Ruling: R4 only for lineage rows naming this account and app on another app lifetime; a row naming anyone else is R8 — R4's text would otherwise be false and reveal another owner — carried into Task 7's oracle — cost if wrong: an owner sees R8 instead of R4 in a cross-owner lineage that stage 1 already makes unlikely.
Ruling: the staging list uses the leftover rail's bounded raw listing on the data bucket (not hostHoldsReplicaData, which sees LTX only); no data bucket configured answers R1 — matches promotion's whole-prefix boundary — cost if wrong: R1 on a console without a data bucket, where restore cannot work anyway.
Ruling: R7 answers 409 (the door's shape refusals are 400; the plan allowed 409 or the door's code; 409 keeps every restore refusal one class) — cost if wrong: a client keyed on 400 for shape errors.
Task 5: Astra review r1 launched
Task 5: Astra r1 NOT READY: P1 LifetimeCorrupt falls through to eligible; P2 explicit home region on non-home console; P2 undecodable record_body answers R8 not R1.
Task 5: fix round 1/5 dispatched (resume a4082831)
Task 5: fix round 1 committed 55229427; Astra re-review r2 launched
Task 5: fix round 1/5 (3 addressed, 0 open — corrupt record R1, RegionSpecified, body decode R1; commits f2dbba60..55229427)
Task 5: complete (commits 6fdc6b19..55229427, Astra READY round 2)
Ruling: C2 probe in the core builds restoreAsk from the record with RegionSpecified true and Region rec.Region; only an eligible verdict swaps S1 for C2 — the plan left the probe's region inputs open — cost if wrong: C2 shown or hidden in an edge case; S1 otherwise unchanged.
Task 6: dispatched (opus, agent ac0390d0, BASE 55229427)
Task 6: report DONE (commit b908ffb9); re-fingerprinted createRecordWithLifetimeLocked only.
Ruling: the door's extra R2 for a restore admitted as legacy (before the cutover) is row 5 ("lifetimes off") as admitted — without it a restore would fall into the legacy create path — cost if wrong: none; owner-only answer.
Ruling: C2 only on the instance door's plain create (originEligible), never on seed/import/attach — matches the origin rule — cost if wrong: those doors never hint restore.
Task 6: Astra review r1 launched
Task 6: Astra r1 NOT READY: P1 hostHolder/sibling/claim refusals precede the early proof and can name another owner; P2 gateDataCreate (S4/S5) can answer between the deciding proof and the mark.
Ruling: for a restore, the core runs gateDataCreate before the deciding restoreProof (inside the same hold) and not again after it; ordinary creates keep today's order — S4/S5 are history-safety answers about the region, not the host's owner, so answering them before ownership discloses nothing tenant-specific, and the deciding proof stays the last non-I/O decision before the mark — cost if wrong: an owner sees S4/S5 where the table would have said R1 (pending) or duplicate, both retryable.
Task 6: fix round 1/5 dispatched (resume ac0390d0)
Task 6: fix round 1 committed e2a33b0a; Astra re-review r2 launched
Task 6: fix round 1/5 (2 addressed, 0 open — early proof before holder checks; admission before deciding proof; commits b908ffb9..e2a33b0a)
Task 6: complete (commits 55229427..e2a33b0a, Astra READY round 2; census entry e338351f approved)
Task 7: dispatched (opus, BASE e2a33b0a)
Task 7: report DONE (commit 85f425ec); full run 35.7 s on tmpfs, 2m21s on disk-backed TMPDIR (fsync); rows 1, 10, 11 and claims not varied (covered by TestRestoreProof and door tests).
Ruling: accept the on-disk time — CI jobs run with a tmpfs /tmp, and an in-memory store would bypass the store's witnesses — cost if wrong: a slow local full run; CI time measured at merge.
Ruling: add a test-weights.tsv entry for TestRestoreProvenanceSimulation in Task 8 so the shard balancer weighs it — cost if wrong: one unbalanced shard.
Task 7: complete (commits e2a33b0a..85f425ec, review clean)
Task 7: minor (deferred): foreign-data restore tally not split by answer class (S1 vs R4/R8)
Task 7: minor (deferred): createClass "held" matches any 409 containing the host; match the exact holder string
Task 7: minor (deferred): a failed deterministic trace does not stop the seeds
Task 7: minor (deferred): simOracle.restoreVerdict shares a name with the production type; rename modelRow
Task 7: minor (deferred): parent+child both print PASS under -json; test-weights.tsv row missing (Task 8 adds the weight)
Task 7: minor (deferred): claims, rows 1/10/11 and a foreign account's lineage never vary in the simulation (unit tests cover them)
Task 8: dispatched (sonnet, BASE 85f425ec)
Task 8: report DONE (commit e99738ce); census-card clean
Task 8: complete (commits 85f425ec..e99738ce, review clean)
Final: Astra whole-branch review r1 launched (ce7576a640d201360772b9b0a885dcac8bb16d02..e99738ce7c2ba0cd11db7c16c894b7f4815b2ce0)
Final: Astra whole-branch r1 READY AFTER FIXES: P2 docs promise the restore hint on every refusal (leftover rail answers first); P2 docs/CLI request say data comes back (restore: true is acceptance only). All 8 deferred minors triaged follow-up.
Ruling: the two P2s change approved copy, so the corrected docs.restore.service and docs.restore.without go back through copy review before the fix dispatch; the CLI request note is an amadan post draft, not copy, and is fixed directly in the same dispatch — cost if wrong: none.
Final: copy corrections approved by Paul unedited (review 67scetqm); CI passed on e99738ce; final fix dispatched (sonnet, FIX_BASE e99738ce)
Final: fix wave d8d3ec53 re-review: 2 addressed, 0 open. Final review complete (Astra READY AFTER FIXES round 1, fixes applied).
Final: out-of-scope (follow-up): CLI request draft's "print that the instance was restored" could read as completion; reword when posting.
