# Whole-branch review, round 1 of 3

Reviewed `ce7576a640d201360772b9b0a885dcac8bb16d02..e99738ce7c2ba0cd11db7c16c894b7f4815b2ce0` against spec rev 5, plan rev 4, the approved copy and the ledger's rulings. No subagents or implementation changes. Discussions #661 and #664 remain out of scope.

## P1

None found.

## P2

### 1. The docs promise a restore hint in a case that still recommends choosing another address or purging data

- **Problem:** `docs/site/cli.md:1260` says that if a restore would work, the ordinary-create refusal says so. C2 is reached only at the mark conflict; the unchanged leftover rail can refuse first.
- **Verified evidence:** `internal/console/apiinstances.go:2359` retains the leftover check for ordinary creates, including the choose-another-address/purge message at line 2377. The paired cases in `internal/console/restore_door_test.go:479` prove that restore succeeds over the owner's replica while ordinary create over the same eligible state gets that old refusal at line 491. This test passed in this review. The spec limits C2 to creates that reach S1 (`docs/superpowers/specs/2026-11-07-instance-restore-658-design.md:50`).
- **Failure scenario:** An eligible owner deletes an instance with replica data, tries an ordinary create, and receives no restore hint. Following the documented promise, they may conclude restore is unavailable and follow the purge advice instead.
- **Concrete fix:** Qualify the documentation: some hostname-history refusals suggest restore, but the existing leftover-data refusal can still appear for an eligible instance. Apply the same correction to the blanket hint claim in `docs/superpowers/notes/instance-restore-658-cli-request.md:21`. Keep the ordinary-create rail and its ordering unchanged, as required by the approved design.
- **Fault family:** Documentation must describe the actual refusal contract.

### 2. The docs and CLI request describe data recovery more strongly than the accepted-restore response guarantees

- **Problem:** `docs/site/cli.md:1256` promises that the instance wakes with the data it had at deletion. The CLI request also describes `restore: true` as reporting that the instance was restored (`docs/superpowers/notes/instance-restore-658-cli-request.md:18`). The approved design explicitly permits an accepted restore to wake empty when the data is absent.
- **Verified evidence:** Spec `docs/superpowers/specs/2026-11-07-instance-restore-658-design.md:48` distinguishes acceptance from recovered data. The implementation follows that rule: `internal/console/restore_proof.go:239` checks move staging and then returns eligibility at line 248; it does not verify the retained database. `internal/console/apiinstances.go:2675` sets the response field from restore intent. The field's own comment at line 1464 correctly describes acceptance only.
- **Failure scenario:** The provenance and retirement evidence remain valid but no database remains. Create returns 201 with `restore: true`, and the subsequent wake starts empty. The new docs lead the caller to interpret that response as confirmation of recovered data.
- **Concrete fix:** Describe reuse of whatever retained data remains, and state that `restore: true` confirms acceptance, not that a wake or data recovery has completed. Align the CLI request's response guidance with that meaning. Do not add a new data-existence gate or change the approved hibernation guarantee.
- **Fault family:** Documentation must distinguish restore admission from data recovery.

## P3

No additional findings beyond the deferred items triaged below.

## Deferred-minor triage

| Ledger item | Disposition | Evidence and reason |
| --- | --- | --- |
| Task 2: cleanup/orphan evidence check uses a raw count | Follow-up | `internal/console/lifetimes_store_test.go:732` already requires marking each forbidden kind to fail; line 750 additionally checks that no forbidden row was marked. Per-row assertions would improve diagnostics, not coverage of the invariant. |
| Task 2: recovery scans load every pending record body | Follow-up | `internal/console/lifetimes_store.go:332` loads the body needed to prove a lost N1 response. Profile pending-backlog memory if record sizes grow; no demonstrated regression requires changing the recovery interface before merge. |
| Task 7: foreign-data tally is not split by refusal class | Follow-up | `internal/console/restore_sim_test.go:488` checks every foreign writer against a successful restore, and line 498 checks the exact modeled answer independently. Split the tally for coverage reporting. |
| Task 7: `createClass` accepts any host-containing 409 as `held` | Follow-up | `internal/console/restore_sim_test.go:521` is broader than necessary. Match the expected holder message to strengthen ordinary-create agreement. This does not bypass the restore answer or foreign-data assertions. |
| Task 7: failed deterministic traces do not stop the seeds | Follow-up | `internal/console/restore_sim_test.go:1043` ignores the deterministic subtest results before entering the seed loop. The parent still fails; checking those results would save work after failure. |
| Task 7: oracle method shares the production verdict name | Follow-up | `internal/console/restore_sim_test.go:647` implements the table from model state, without invoking the production proof. Rename for clarity if desired. |
| Task 7: parent and child both print PASS; weight missing | Weight resolved; output cleanup is follow-up | `.amadan/test-weights.tsv:79` now assigns 36.00 seconds. `internal/console/restore_sim_test.go:1016` streams the child output and line 1017 propagates failure. Duplicate PASS output does not turn a failed child into a pass. |
| Task 7: claims, unreadable sources, shape, region and foreign-account lineage do not vary in the simulation | Follow-up | The simulation explicitly limits those dimensions (`internal/console/restore_sim_test.go:643`). `TestRestoreProof`, the generated precedence test and the door tests cover them separately. The generator exercises the required provenance histories, foreign starting data, app-lifetime changes, retirement failures and recovery; its safety assertion and independent agreement check remain intact. |

None of these deferred minors requires a pre-merge code change.

## Verification and review disposition

- Passed the focused console run covering restore proofs and doors, all five Review Focus witnesses, origin recording, retirement evidence, migration of the new columns, ordinary-create comparison tests, the fixed unmarked-predecessor trace and the short simulation (50 seeds × 30 steps): 158.944 seconds.
- Passed the separate console regression selection `HostsUsed|Leftover|LifetimeCreate|InstanceCreate|LockOrder|WholeAdmission`: 51.029 seconds.
- Passed `TestPlan9B8RecordWriteCensus`, `TestPlan14RootReadCensus` and `TestCensusScopeIsTheRootBinary`: 7.494 seconds. The final record-write census entries retain the appropriate classes for the three changed units.
- Passed the docsite checks. These check document structure and command references, not the behavioral claims identified above.
- All Go runs used `nice -n 10` and the default build cache. No repository-wide suite or live infrastructure test ran. The simulation's full 200-seed runtime was not remeasured; the ledger's accepted disk-runtime ruling remains unchanged.

The early call, deciding call and C2 consistently bind the account sqid, app lifetime, requested region and effective record shape. Origin and retirement evidence feed the proof's required rows, and a restore records `RestoreOf` so the next restore remains eligible. No new P1 was found in these seams or the ordinary-create gates.

This round has no P1. Under stopping rule 1, apply the P2 documentation corrections without reopening review; keep the deferred items as follow-ups. Earlier task and design review histories are unchanged.

READY AFTER FIXES
