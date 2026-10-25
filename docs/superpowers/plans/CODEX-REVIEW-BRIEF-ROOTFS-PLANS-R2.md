# Review brief: rootfs apps plan series (round 2)

Same task and priorities as `CODEX-REVIEW-BRIEF-ROOTFS-PLANS.md` (round 1);
read it first. Round 1's findings are `CODEX-FINDINGS-ROOTFS-PLANS-R1.md`.
Each plan now opens with a "Review dispositions (Astra R1)" section saying
how it answered them. Since round 1, Paul added ruling R11 (the JIT opt-in;
spec rev 5 §5.11 and C10, index R11) and R8 became owners-only.

Report, in this order:
1. A disposition table for round 1's 14 findings: fixed, partly fixed (what
   remains), or not fixed, with evidence.
2. New findings only, introduced by the fixes or missed in round 1, in the
   round-1 format (severity, plan and task, failure scenario, evidence,
   smallest fix). Include R11's implementation.

Do not re-argue R1-R11. End with a verdict: accept, accept with fixes, or
reject.
