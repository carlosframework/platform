# Review brief: plan "Instance restore (#658)", round 2 of 3

Repo carlos/platform, branch `design-instance-restore-658`, commit d50195c6a39413e5706b3a19a80eefc2f565e860.
Under review: `docs/superpowers/plans/2026-11-08-instance-restore-658.md`.
Authorities: the approved spec `docs/superpowers/specs/2026-11-07-instance-restore-658-design.md` (rev 5, approved by Paul 2026-11-08 after three Astra rounds; its findings files sit beside it) and the code on main. Do not review against unmerged branches.

You are an independent reviewer. Read the plan and the spec, then the code the plan names, and check every interface, file and line reference against that code.

## Fixed: do not re-argue

- The spec's design and Paul's rulings in it. Report only places where the plan fails to implement the spec, or would not compile or work.

## What to check

1. Coverage: every requirement in spec §3-§8 has a task and a test that would fail without it.
2. Interfaces: names, signatures and types are consistent across tasks and fit the code (`Allocation`, `Retirement`, `markHost`, `markForCreate`, `createRecordWithLifetimeLocked`, `retirementStepsLocked`, `handleAPIInstanceCreate`).
3. Order: no task depends on a later one; the two `restoreProof` evaluations really run where the plan places them, under the create's locks.
4. Task 4's restorable rule: does the plan mark restorable exactly where the spec says, before any deletion of the tombstone, and nowhere else?
5. Task 7's simulation and fixed trace: would they catch the round 1 and round 2 P1 scenarios as written?

## Round 2

Earlier round: `docs/superpowers/plans/CODEX-FINDINGS-instance-restore-658-plan-R1.md` (NOT READY: P1 1-3, P2 4-8). The plan's "Plan round 1 dispositions" gives the author's answer to each.

First give one line per P1 and P2 from round 1: resolved, partly, or not. Carry every unresolved or partly resolved finding forward at its current severity, then add new findings. Name each finding's fault family; say when one repeats a round 1 family.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the task, the problem, the evidence (file:line, verified), the failure scenario, a concrete fix and the invariant it breaks. End with exactly one verdict: **READY**, **READY AFTER FIXES**, or **NOT READY**.

Write your findings to `docs/superpowers/plans/CODEX-FINDINGS-instance-restore-658-plan-R2.md` in this worktree and nothing else. Do not edit any other file. Do not spawn subagents. Do not run the full test suites.
