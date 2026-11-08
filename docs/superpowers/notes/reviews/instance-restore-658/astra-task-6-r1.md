# Task 6 review, round 1

Reviewed `55229427..b908ffb953a85477b91d8694b98c44cc5f8ce4f2` against the task brief, spec rev 5, plan rev 4 and the ledger's rulings. The findings below are from code inspection; the focused tests passed.

## P1 — The early proof runs after checks that disclose another owner's use

**Evidence:** The new restore branch starts at `internal/console/apiinstances.go:1825`, but `hostHolder` has already run at `apiinstances.go:1769` and its answer has already been returned at `apiinstances.go:1778`. `internal/console/apex.go:117` reads the route, and `apex.go:121` returns its app and account when they differ from the caller's. `apex.go:287` includes both identifiers in the resulting response. The sibling-record path also returns the other app at `apex.go:177`. These paths precede the ownership check at `internal/console/restore_proof.go:160`.

**Failure scenario:** Account A creates and deletes a restorable instance. Its mark and retired slot still name A, and its route remains visible until reconciliation removes it. Account B, with a manifest allowing the same hostname, sends `restore: true`. Instead of S1, B receives the existing holder response naming A and its app. The same bypass occurs for another app while the owner's record is live. Ownership should fail before any such detail is returned. The new foreign-owner tests at `internal/console/restore_door_test.go:553` exercise retired fixtures without a remaining route or live sibling record, so they do not cover this case.

**Fix:** For restores, run the early proof immediately after host validation and the placement/pool reads it requires, before the sibling, holder and claim refusals. Preserve the current order for ordinary creates, and retain those validations after a restore has passed ownership. Add foreign-account and foreign-app cases with a remaining registry route and a live sibling record; compare the restore response to the exact S1 body and verify no allocation is written.

**Fault family:** Ownership-before-disclosure / restore refusal precedence. Spec §3 item 1 and admission-table row 2 require another owner to receive only S1, or R1 for an unreadable source. Task 6 step 3 explicitly places the early proof after host validation and its placement inputs.

## P2 — A non-I/O refusal remains between the deciding proof and the mark

**Evidence:** The deciding proof is correctly placed at `internal/console/lifetimes_create.go:109`, before admission and planning and outside the data-kind block. However, the unconditional `gateDataCreate` at `lifetimes_create.go:159` can still return a separate verdict before `markForCreate` at line 163. `internal/console/hostsused.go:326` calls the target gate, then line 329 calls the coverage gate. At `hostsused.go:267`, a newly observed target absent from the activation inventory produces a 409 S4 refusal. This requires no store or bucket error. `restoreProof` does not examine that inventory: its platform check at `internal/console/restore_proof.go:187` reads only the history mode, lifetimes and claims settings.

**Failure scenario:** A plain home-region instance has a valid origin and retirement, no pending work and no staging. After its deletion, an ordinary platform box joins the home region without being in `RegionTargets`; the mode remains active. Both restore proofs return eligible. The door's target check passes for the home region, but the core's later coverage check answers S4. Thus the saved deciding verdict is not the only non-I/O decision in the interval specified by Task 6. The existing coverage witness at `internal/console/hostsused_coverage_test.go:160` demonstrates how such a target is represented; the new restore tests do not combine that state with an eligible restore.

**Fix:** Keep the coverage safety check, but resolve the required S4/S5 preconditions outside the deciding-proof-to-mark interval for restores and avoid evaluating them again inside that interval. Preserve ordinary-create ordering and the table's pending/duplicate precedence. Add a restore witness with an unexamined home-region target, and a controlled history change around the deciding call, so the required ordering is checked rather than inferred from passing eligible fixtures.

**Fault family:** Single deciding admission boundary / restore refusal precedence. Plan Task 6's interface at `docs/superpowers/plans/2026-11-08-instance-restore-658.md:181` permits only store or bucket errors between the deciding evaluation and the mark. This finding concerns that missing ordering guarantee; S4 must remain fail-closed.

## Verification and census

- Ran one focused, niced `go test` invocation over `internal/console` and `internal/provision`, with an anchored expression selecting the 19 new door tests and `TestPlan9B8RecordWriteCensus`, with `-count=1`. Both packages passed: console 26.288s, provision 1.005s. GOCACHE was left at its default. No full suite or mutation test was run.
- Read `TestRestorePendingAppearsBetweenEvaluations` at `restore_door_test.go:260`: both traces use the real handler and leave real pending operations. Without the deciding proof, `s.admit` returns `errLifetimeSettling`, mapped to a different status/body by `lifetimes.go:143`; its R1 assertions therefore discriminate. The round-trip test also requires the replica-rail bypass and `RestoreOf` on the persisted allocation.
- Checked lock re-entry risk through `withAppHost`, `lockAppHost`, `restoreProof`, and `restoreHint`: the app/hostname lock order remains unchanged, and the proof uses the non-locking pending query. Checked `markHost`/`markForCreate`: exact status-and-message matching in `restore_door.go:37` identifies their sole S1 branch without accepting the 503 refusals.
- Checked the region block and dispatch: stored-region selection bypasses the app default while retaining normalization, replica validation, allow-list and placement checks. Restores bypass the leftover rail, carry `RestoreOf`, and do not receive the origin context flag. C2 retains S1 for every ineligible or foreign-owner proof result. No other ordinary-create response change was found in the diff.
- Approve the census classification at `internal/provision/instance_restore_658_census_test.go:33`: `Server.createRecordWithLifetimeLocked` remains `key-site / key:RecordKey`. Its direct key site remains `lifetimes_create.go:151`; publication still goes through the existing allocation path and `allocRecordLocked`'s `WriteRecord` at line 479. The new proof and hint add reads, and `RestoreOf` adds SQL allocation metadata; neither adds a record-write site. The updated fingerprint passed the census test. This classification approval does not approve the two integration defects above.

No P3 findings.

**NOT READY**
