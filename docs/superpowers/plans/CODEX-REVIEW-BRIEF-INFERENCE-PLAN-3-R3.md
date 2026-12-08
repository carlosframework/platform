# Review brief: inference plan 3 (box), round 3 of 3

Repo carlos/platform, branch `design-platform-inference-2`, commit d06c07fd103cc2c54aabc085c9bc431c9340ed86.
Under review: `docs/superpowers/plans/2026-11-30-inference-plan-3-box.md`.
Note: most of round 3's diff of this plan is re-wrapping at 92 columns; the words outside the round 2 fixes are unchanged.
Authorities: the approved spec `docs/superpowers/specs/2026-09-21-platform-inference-design.md` (revision 8, Paul's rulings in §15-§16), the cross-plan interfaces `docs/superpowers/plans/2026-11-30-inference-plans-interfaces.md` (its Reconciliation section R1-R18 overrides the plans), AGENTS.md, and the code on this branch (origin/main f50cb04c3 plus docs). The sibling plans 1-4 are beside this one; check only that this plan's cross-plan calls match the interfaces document.

You are an independent reviewer. Read the plan, then the code and spec sections it names, and check every claim against them.

## Fixed: do not re-argue

- The spec's design and Paul's rulings (§15, §16). Report only plan mechanisms that fail to implement them, or that would not work against the code.
- The verification budget (targeted -run tests, -count=1 plus one -race run, about 10 mutation checks per risky task, CI runs the full suite).

## What to check

1. Unit files: user, key and database isolation, SupplementaryGroups=carlos with /etc/carlos narrowed, IMDS not denied, the UnsetEnvironment list, resources, TimeoutStopSec; that no carlos-group process can read the key or write the database.
2. The replicator and restore-on-start policy (R2): never overwriting a replica with an unconfirmed or empty database; restore confirm over a root-only socket.
3. serve wiring order, SIGTERM drain, the key-file watch.
4. Bootstrap, enabledUnits, restartInference on apply and rollback, cross-compile.
5. What really runs in CI versus on a box; no switch-on in this plan.
6. Every file:line the plan cites; every task's Interfaces block; that each task's tests would fail against a wrong implementation.

## Round 3

Earlier rounds of this plan: docs/superpowers/plans/CODEX-FINDINGS-INFERENCE-PLAN-3-R1.md, docs/superpowers/plans/CODEX-FINDINGS-INFERENCE-PLAN-3-R2.md.
First give one line per P1 and P2 from round 2: resolved, partly, or not. Carry every unresolved or partly resolved finding forward at its current severity, then add new findings. Hunt first for defects the previous round's fixes introduced.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the task, the problem, the evidence (file:line, verified), the failure scenario, a concrete fix and the invariant it breaks (its fault family). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: one or more P1s, listed.

In round 3, a NOT READY also says whether the P1s share one cause, and whether refusing the case up front or cutting the feature would remove them.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.
