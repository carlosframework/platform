# Review brief: plan "Instance restore (#658)", round 3 of 3

Repo carlos/platform, branch `design-instance-restore-658`, commit aede9e3389721f2244bea8f88c5fb04f9f793f04.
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

## Round 3

Earlier rounds: `docs/superpowers/plans/CODEX-FINDINGS-instance-restore-658-plan-R1.md` and `-plan-R2.md` (both NOT READY). Round 2 triggered stopping rule 2 in the refusal-precedence family; Paul chose the cut on #658 (2026-11-08): the admission rule stated once, as the plan's admission table, enforced in `restoreProof` alone, pinned by a generated precedence test and an independent simulation oracle. Report only mechanisms that fail to honour that table; do not re-argue the table's existence.

First give one line per P1 and P2 from round 2: resolved, partly, or not. Carry every unresolved or partly resolved finding forward, then add new findings with their fault family. This is the last plan round: a NOT READY also says whether the P1s share one cause, and whether refusing the case up front or cutting would remove them.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the task, the problem, the evidence (file:line, verified), the failure scenario, a concrete fix and the invariant it breaks. End with exactly one verdict: **READY**, **READY AFTER FIXES**, or **NOT READY**.

Write your findings to `docs/superpowers/plans/CODEX-FINDINGS-instance-restore-658-plan-R3.md` in this worktree and nothing else. Do not edit any other file. Do not spawn subagents. Do not run the full test suites.
