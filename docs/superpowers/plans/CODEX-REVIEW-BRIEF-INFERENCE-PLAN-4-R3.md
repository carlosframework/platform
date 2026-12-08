# Review brief: inference plan 4 (console), round 3 of 3

Repo carlos/platform, branch `design-platform-inference-2`, commit d06c07fd103cc2c54aabc085c9bc431c9340ed86.
Under review: `docs/superpowers/plans/2026-11-30-inference-plan-4-console.md`.
Authorities: the approved spec `docs/superpowers/specs/2026-09-21-platform-inference-design.md` (revision 8, Paul's rulings in §15-§16), the cross-plan interfaces `docs/superpowers/plans/2026-11-30-inference-plans-interfaces.md` (its Reconciliation section R1-R18 overrides the plans), AGENTS.md, and the code on this branch (origin/main f50cb04c3 plus docs). The sibling plans 1-4 are beside this one; check only that this plan's cross-plan calls match the interfaces document.

You are an independent reviewer. Read the plan, then the code and spec sections it names, and check every claim against them.

## Fixed: do not re-argue

- The spec's design and Paul's rulings (§15, §16). Report only plan mechanisms that fail to implement them, or that would not work against the code.
- The verification budget (targeted -run tests, -count=1 plus one -race run, about 10 mutation checks per risky task, CI runs the full suite).

## What to check

1. Nothing the console signs is read from the bucket first except the console's own verified object (§6, §6.3); the projection joins live app lifetime and live account.
2. Fenced publish under the policy writer lease with ETag CAS, the behind gate, the 15-minute re-sign, and `authority recover` exactly per §6.3 and decision 11.
3. Identity removal in forgetAppTx and ReapAccount, and refusal of rename/move while enabled; every app-row delete path accounted for.
4. Doors: person-only enable/disable (R5), operator doors with empty role sets pinned by closedDoors, status filtered to the caller's account.
5. The e2e test genuinely drives the real loop.
6. Every file:line the plan cites; every task's Interfaces block; that each task's tests would fail against a wrong implementation.

## Round 3

Earlier rounds of this plan: docs/superpowers/plans/CODEX-FINDINGS-INFERENCE-PLAN-4-R1.md, docs/superpowers/plans/CODEX-FINDINGS-INFERENCE-PLAN-4-R2.md.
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
