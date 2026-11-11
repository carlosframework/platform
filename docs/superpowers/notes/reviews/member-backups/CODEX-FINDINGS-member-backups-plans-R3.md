| Finding | Disposition | Evidence in rev 3 |
|---|---|---|
| R1-9 — Group-box assignment | **PARTLY** | [Task 2](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/docs/superpowers/plans/2026-11-11-member-backups-slice2a.md:75) adds periodic production and integration tests, but its source still cannot guarantee agreement between boxes. Details below. |
| 15 — `dutyHRW` consumers | **FIXED** | [Line 69](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/docs/superpowers/plans/2026-11-11-member-backups-slice2a.md:69) preserves the private wrapper, covering both the direct test caller and the existing `go:linkname`. |
| 16 — Once-per-run streak | **FIXED** | [Line 149](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/docs/superpowers/plans/2026-11-11-member-backups-slice2a.md:149) requires the immutable run-start baseline for every publication; line 142 adds the integration test. |
| 17 — Response key set | **FIXED** | [Line 115](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/docs/superpowers/plans/2026-11-11-member-backups-slice1.md:115) includes `files`, defines optional fields per class, and checks the nested key set. |

Reviewed `ee211a5f0e2f824508840170db1aaa425720b422` on `design-member-backups`. Static review; no repository tests run or files changed. Existing working-tree changes were excluded.

**R1-9 remains unresolved: complete, deterministic group assignment.** Slice 2a, Task 2 requires every box to compute the same assignment map from `Edge.DutySnapshot`, including when one box advertises only a subset of hosts.

However, [`dutySnapshot`](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/internal/edge/wakeplacement.go:184) checks host advertisement and dialability only for peers. Its own box bypasses those checks and enters `Serving`. This behavior is intentional and already covered by [`TestWakeSnapshotSelfAdoptsBeforePublication`](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/internal/edge/wakeplacement_test.go:219).

Consequently, even with identical edges files:

- A and B advertise a host; C has its local route but has not advertised it.
- A and B compute over `{A, B}`; C computes over `{A, B, C}`.
- When C wins the larger set, C drills the host while the winner among A and B also drills it.

The timer fixes demand-driven freshness, but it does not establish the authoritative assignment source requested after round 2. [Task 2’s agreement test](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/docs/superpowers/plans/2026-11-11-member-backups-slice2a.md:78) cannot hold for this supported input under the specified algorithm.

**Concrete fix:** defer group drilling with an explicit operator-visible refusal, preserving fixed-box drilling. If group drilling remains required, its assignment source must apply identical eligibility rules to every candidate, including self; persisting `DutySnapshot` is insufficient. Keep the counterexample above as a required producer-to-drill test. This remains the repeated R1-9 family, not a new finding or a fresh review budget.

No new findings beyond that unresolved disposition. Round 3 is complete; no fourth round initiated.

Slice 1 — **READY**  
Slice 2a — **NOT READY**