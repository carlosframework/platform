# Astra plan review, #892 S2, round 2

Reviewer: Astra (codex exec -m gpt-6-astra, effort high, read-only). Brief: ASTRA-PLAN-BRIEF-S2 (round 2 addendum). Final answer verbatim below.

| Round-1 finding | Disposition | Revised plan evidence |
|---|---|---|
| 1. `4g` versus `xlarge+xlarge` | **Fixed** | Lines 57–74 separate generation validation from the preserved shared parent-limit set. |
| 2. Live `/size` authority | **Fixed** | Lines 52, 75 and 77 add the gate and require zero writes on refusal. |
| 3. Destination-changing paths | **Partly** | Lines 21, 87 and 105–106 add placement/relabel checks, but the new selector still misses an app-wide compatibility case described below. |
| 4. Whole-policy reader inventory | **Fixed for policy admission** | Lines 29–31, 92–103 and 121–125 explicitly cover other instances and stale overrides. |
| 5. Reservation ownership | **Fixed structurally** | Lines 140 and 154 specify member ownership, promotion transfer and release through proven cleanup. One new test instruction conflicts with that contract. |
| 6. Validator plumbing and boundary test | **Fixed** | Lines 57–68 provide a shared gate and shared-only fallback; line 73 tests an exact root budget. |
| 7. Prospective committed warning | **Partly** | Line 104 supplies arithmetic and sleeping-instance handling, but its subtraction is not defined against the heartbeat’s actual accounting basis. |
| 8. S3 release dependency | **Fixed as a recorded dependency** | Lines 19 and 183 explicitly retain the same-release requirement. Shipping separately remains a proposed exception requiring Paul’s decision. |

Line references above are to the [revised plan](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/.superpowers/sdd/2026-11-22-892-s1-s2/2026-11-22-892-s2-fleet-sizes.md:13).

**New P1 — Destination eligibility still depends on the moved instance’s size, rather than its whole policy.**

Plan lines 21 and 106 make relabel/drain check the record’s fleet size and explicitly preserve an xlarge record’s old choice. Consider an app with A overridden to 4g and B using xlarge. After a below-`FleetSizesFloor` box joins the roster, B can be relabelled or drained onto it through [fleetrelabel.go:246](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/internal/console/fleetrelabel.go:246) or line 610. The destination may satisfy all older runtime floors.

That box validates A’s override too: [apppolicy.go:98](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/internal/apppolicy/apppolicy.go:98). It rejects the policy, clearing B’s policy columns, including egress allowances, through [apppolicy_reconcile.go:137](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/internal/provision/apppolicy_reconcile.go:137).

Use one app-policy-aware destination gate: the release floor follows `appFleetSize(policy)`, independently of the moved instance’s effective size. Specify the policy read too: `provision.Record` has no size field, and the existing `ReplicaSizes` population skips unassigned copies=1 records at [replicaplacement.go:629](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/internal/console/replicaplacement.go:629). Test through real relabel/drain paths with an xlarge sibling and a stale fleet-size override.

**Fault family:** every destination change preserves whole-policy compatibility. This repeats round 1’s findings 3–4.

**New P2 — “Spawn failure releases at once” contradicts termination-proof ownership.**

[Plan line 160](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/.superpowers/sdd/2026-11-22-892-s1-s2/2026-11-22-892-s2-fleet-sizes.md:160) groups spawn failure with failures before spawning. A spawn error can mean the process ran or may still run: [swap.go:768](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/internal/activator/swap.go:768) records that distinction, and [opset.go:194](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/internal/activator/opset.go:194) explicitly says a missing process handle proves nothing.

Restrict immediate release to proven no-execution failures. Add a spawn-error case with no process handle and an unsuccessful termination proof; its token must remain until the reaper succeeds.

**Fault family:** reservations remain owned until termination proof.

**New P2 — Warning arithmetic must subtract the contribution represented in the same heartbeat.**

[Plan line 104](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/.superpowers/sdd/2026-11-22-892-s1-s2/2026-11-22-892-s2-fleet-sizes.md:104) subtracts each awake instance’s “current size.” However, [sizestatus.go:152](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/internal/host/sizestatus.go:152) sums `SizeState.Want`, which uses the pending policy size at [size.go:145](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/internal/activator/size.go:145). It need not equal either applied memory or the console’s latest policy.

Specify how the console identifies each contribution from the same snapshot, including unknown/swap states. Test two policy changes before another heartbeat and a pending size change. Otherwise the reply can falsely report or miss crossing the budget.

**Fault family:** prospective accounting uses consistent observations.

**New P3 — Task 2’s targeted command omits two new tests.**

Plan line 107’s `TestFleet(Size|Placement)` does not match `TestFleetSizedAppMoveRefused` or `TestFleetRelabelSkipsUnfit`. Include both in the red/green command.

The revised root gate and P4 are sound as specified: preserve the old parent set, gate new generation limits separately, and bound newly permitted parent sums. Full-successor reservation is implementable as conservative admission accounting; the ownership scheme covers promotion and later reaping once the spawn-failure instruction is clarified. I found no additional scope to cut: the larger rows are required, and keeping claims shared-only avoids unnecessary work.

The previously reported merged-authority prerequisite remains unresolved. Plan line 22 acknowledges the unmerged design; locally, `2d7fcb29` is still not an ancestor of `origin/main`.

Under stopping rule 2, do not continue with another round of per-path fixes to the destination boundary. I recommend the centralized app-policy-aware gate with a regression test. Alternatives are refusing these moves upfront or cutting automatic moves for affected apps from S2.

---

**FIRST PROMPT:**  
Read the S2 round-2 review brief and do what it says.

**WHAT:**  
Review the revised fleet-size implementation plan against the code.

**STATUS:**  
Round 2 complete: one new P1, two P2s and one P3. Destination compatibility repeats a round-1 fault family.

**NEEDED:**  
Nothing to complete this review.

**RECOMMENDED:**  
Resolve the repeated boundary through one shared gate or an explicit scope cut; settle the merged design prerequisite before implementation.

**SESSION:**  
Safe to close. No files changed, Go commands run or background processes started.

**NOT READY**