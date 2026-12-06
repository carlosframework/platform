# Review brief: S3 polling part 5 plan, round 3 of 3

Repo carlos/platform, branch `s3-polling-5`, commit f382663fb799d28cbc43f363247c4a1563ef2837.
Under review: `docs/superpowers/plans/2026-12-01-s3-polling-5-tier1.md` (rev 3).
Authority: the spec `docs/superpowers/specs/2026-11-28-s3-polling-5-tier1-design.md` rev 4
on this branch (Astra review closed at round 2, Paul approved 2026-12-01), and the code here
(main merged at afb3390c).

You are an independent reviewer. Read the plan and the spec, then the code each task names,
and check that the plan implements the spec and is buildable against the code.

## Fixed: do not re-argue

- The spec's design (rev 4) and Paul's two confirmed defaults (domains backstop 30 minutes;
  sweepDemoStrays unchanged). Report only where the plan fails to implement the spec, or where
  the code makes a task unbuildable as written.

## What to check

1. Does each task's interface match the real code (signatures, types, call sites, file paths)?
   In particular: the domains registry seam (every registry and store mutation in Reconcile's
   steps 1b-3, importJournalHosts' real return type), SyncExec's write/restart path where Task 4
   hooks Confirm, ReadGate use, recordWalkStore, the log prune ledger, dbreads Pass, the meter.
2. Does every spec safety rule (A1: a cached listing certifies only "nothing to do"; A3 disarmed
   behaves as today; A4 tripwire) have a task and a test that would fail if it were broken?
3. Is anything in spec §3 or §5 missing from the plan?
4. Any task that would break existing tests or behaviour outside its scope?

## Round 2

Earlier rounds: `CODEX-FINDINGS-S3-POLLING-5-PLAN-R1.md` (4 P1, 4 P2, all resolved in R2) and `-R2.md` (2 P1, 1 P2).
First give one line per P1 and P2 from round 2: resolved, partly, or not. Carry every
unresolved or partly resolved finding forward at its severity, then add new findings. This is
round 3 of 3: a P1 in round 3 ends the review and goes to Paul.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks the build.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1.

## Output

Findings ranked P1, P2, P3, each with the task, the problem, evidence (file:line, verified),
the failure scenario, a concrete fix and its fault family. End with exactly one verdict:
**READY**, **READY AFTER FIXES** (no P1), or **NOT READY** (P1s listed).

Do not edit files. Do not spawn Anthropic-model reviewers or subagents. Do not run full test suites.
