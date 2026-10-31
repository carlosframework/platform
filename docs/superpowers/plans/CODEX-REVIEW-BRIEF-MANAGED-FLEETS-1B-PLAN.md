# Review brief: managed fleets 1b plan, round 3 of 3

Repo carlos/platform, branch `design-managed-fleets-457`, tip: the commit that adds this brief.
Under review: `docs/superpowers/plans/2026-10-30-managed-fleets-1b-box-per-instance.md`.
Authorities: the spec `docs/superpowers/specs/2026-10-28-managed-fleets-design.md` §4 "1b addendum" rules 1-10 (approved by Paul 2026-10-30); main at 65fd8060 (merged into this branch), including fleet public routes (1a). Check every file:line and signature the plan names against the code here.

You are an independent reviewer. Read the plan, the spec section and the code it names.

## Fixed: do not re-argue

- Paul's rulings: rules 1-7, rule 6's mechanism (assignment time on the record, a marker beside the local copy; not the lock's last holder) and rule 8 "gate and alert" (the risk that a below-floor box added after labelling can serve its own stale copy until an operator acts is ACCEPTED; do not re-raise it, only report a mechanism that fails to gate or alert). Rules 5 (two-step drain) and 10 (sidecars cut to single-box fleets) are the author's calls; challenge them only with a failure scenario.
- After round 2, stopping rule 2 triggered on the restore and drain families. Paul chose "one rule each, enforced in one place, with fault-injection tests": the start rule (`startAllowed`, spec rule 6, plan Task 4) and the drain rule (`drainDone`, spec rule 5, plan Task 6). Review whether each rule, as specified, holds the invariant and is the only gate; do not propose a different mechanism unless the specified one cannot hold.
- Region HA, claims and managed provisioning (phase 2) are out of scope.

## What to check

1. Does any path let two boxes run one instance's writer, or a box boot a stale copy, given the lease, the relabel, the forward row, and a box that was partitioned rather than dead?
2. Mixed versions: older box, console or platform-box binaries that drop or ignore the new record fields, the new route columns, and the label floor's gate. Does the floor actually hold the invariant during a roll?
3. Task 3's removal-phase change: can it remove a row that should stay (lifetimes on and off, seeds, sidecars), or keep one that should go?
4. Task 4's purge: can it delete a database holding writes nothing else has (an unreplicated tail on the only copy)? Compare with `reconcileSeedMarker`.
5. Task 5: the forward row, bindings and `fleetChannelFor` fallback together: any request routed to a box that does not hold the host, or a fight between `PutForward` and `SetFleetBoxIf`?
6. Task 6: worker registration, the lost-box threshold against the lease, the conditional relabel, and the detach doors.
7. Are the tasks' tests sufficient to catch the failures above, and is Task 7 buildable on `newE2EWorld`?
8. Request budget and census implications the plan misses.

## Round 3 (the last)

Earlier rounds: `docs/superpowers/plans/CODEX-FINDINGS-MANAGED-FLEETS-1B-PLAN-R1.md` and `...-R2.md`. The plan's dispositions tables map each finding. First give one line per round-2 P1 and P2: resolved, partly, or not. Carry every unresolved or partly resolved finding forward at its current severity, then add new findings. The verdict covers everything outstanding.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks the plan.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list only.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3, each with the task, the problem, evidence (file:line, verified), the failure scenario, a concrete fix and its fault family (the invariant or trust boundary). End with exactly one verdict: **READY**, **READY AFTER FIXES** (no P1), or **NOT READY** (P1s listed).

In round 3, a NOT READY also says whether the P1s share one cause, and whether refusing the case up front or cutting the feature would remove them.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents. Do not run the full test suites.
