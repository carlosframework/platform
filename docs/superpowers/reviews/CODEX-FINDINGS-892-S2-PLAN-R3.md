# Astra plan review, #892 S2, round 3

Reviewer: Astra (codex exec -m gpt-6-astra, effort high, read-only). Brief: ASTRA-PLAN-BRIEF-S2 (round 3 addendum). Final answer verbatim below.

**READY.** Round 3 is complete. No new P1 findings.

| Round-2 finding | Disposition |
|---|---|
| P1: destination checks used the moved instance’s size | **Fixed in the plan.** P7 requires the whole app policy, including stale overrides, at every destination gate. Tests cover an xlarge sibling and stale override through relabel/drain. [Plan:21](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/.superpowers/sdd/2026-11-22-892-s1-s2/2026-11-22-892-s2-fleet-sizes.md:21), [Plan:107](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/.superpowers/sdd/2026-11-22-892-s1-s2/2026-11-22-892-s2-fleet-sizes.md:107). |
| P2: spawn errors released reservations prematurely | **Fixed.** Tokens survive spawn errors until termination proof; the new test covers a missing process handle and failed proof. [Plan:156](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/.superpowers/sdd/2026-11-22-892-s1-s2/2026-11-22-892-s2-fleet-sizes.md:156), [Plan:163](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/.superpowers/sdd/2026-11-22-892-s1-s2/2026-11-22-892-s2-fleet-sizes.md:163). |
| P2: warning subtraction mixed accounting snapshots | **Resolved by P8.** The calculation uses a conservative upper bound without subtracting an unidentified heartbeat contribution. [Plan:22](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/.superpowers/sdd/2026-11-22-892-s1-s2/2026-11-22-892-s2-fleet-sizes.md:22). |
| P3: targeted command omitted tests | **Fixed.** The expression includes relabel tests. Correction to round 2: `Size` already matched the prefix of `SizedAppMoveRefused`. [Plan:108](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/.superpowers/sdd/2026-11-22-892-s1-s2/2026-11-22-892-s2-fleet-sizes.md:108). |
| Unmerged design authority | **Accepted for this review under the round-3 brief’s explicit direction.** The design remains unmerged; this is not represented as a completed merge. |

Root’s gate and P4 remain sound as specified: preserve the existing shared parent-limit set, validate generation limits separately, and require fleet authority, budget and sandbox checks for newly permitted limits.

The reservation lifecycle is implementable through the existing member cleanup: [opset.go:511](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/internal/activator/opset.go:511) retains unproven members, and [opset.go:660](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/internal/activator/opset.go:660) releases them through `leaveSet` after proof. Overlap results return directly without a hold-swap fallback at [swap.go:451](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/internal/activator/swap.go:451).

No further plan-review round is needed. Implementation verification belongs to the task reviews.

---

**FIRST PROMPT:**
Read the S2 round-3 brief and do what it says.

**WHAT:**
Review the revised fleet-size implementation plan.

**STATUS:**
Round 3 of 3 complete: READY; no new P1 findings.

**NEEDED:**
Nothing to complete this review.

**RECOMMENDED:**
Proceed with implementation and the planned task reviews.

**SESSION:**
Safe to close. No files changed, Go commands run, or background processes started.