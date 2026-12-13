# Review brief: edge image resizing plans 1 and 2, round 3 of 3

Repo carlos/platform, branch `design-edge-image-resize`, commit a924c2a9.
Under review: `docs/superpowers/plans/2026-11-10-edge-image-resize-plan-1-edge.md`
and `docs/superpowers/plans/2026-11-10-edge-image-resize-plan-2-engine.md`.
Authorities: the spec `docs/superpowers/specs/2026-11-10-edge-image-resize-design.md`
revision 4 on this same branch (Paul approved it 2026-11-10; it lands on
main with these plans, so it is the authority here, not an unmerged
dependency), and on main `docs/superpowers/specs/2026-10-24-edge-asset-cache-design.md`
with its code (`internal/edge/asset*.go`, `internal/assetcache`,
`internal/host/assetpolicy.go`, `internal/edgesfile`).

You are an independent reviewer. Read the plans, then the code they name,
and check every claim against that code.

## Fixed: do not re-argue

- Paul's rulings R1 and R2 in spec §0, and every spec decision. Report
  only plan mechanisms that fail to implement the spec, or spec text the
  code makes impossible.
- The spec's three Astra rounds are closed (`docs/superpowers/specs/CODEX-FINDINGS-IMAGE-RESIZE*.md`).

## What to check

1. Does each spec requirement have a task, and does each risky task's
   test actually prove the spec's invariant: signature and canonical form
   (§3, §5), key state, lock, fan-out and edge key cache (§5), admission
   before any helper (§6 step 5, §9), the internal source fill and
   exactly-once metering (§6, §10), bounded helper output with reservation
   (§8), the rollback fence (§6), `Accept` negotiation (§7)?
2. Will it compile and run: do named files, functions, types and line
   references exist at 3791cfaf; do later tasks use the names earlier
   tasks define; are census units and overlays named correctly per AGENTS.md?
3. The plan writer's settled gaps (listed in each plan): any that break
   the spec or the asset cache's invariants.
4. Can a task be built and reviewed on its own, with its own tests, in the
   stated order?

## Round 3 (the last)

Earlier rounds: `docs/superpowers/plans/CODEX-FINDINGS-IMAGE-RESIZE-PLANS.md`
(round 1, NOT READY) and `CODEX-FINDINGS-IMAGE-RESIZE-PLANS-R2.md` (round 2,
NOT READY). Each plan's "Review log" section gives the author's
disposition. First give one line per round-2 P1 and P2: resolved, partly,
or not. Carry every unresolved or partly resolved finding forward at its
current severity, then add new findings. The verdict covers everything
outstanding.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list only; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

A NOT READY in this round also says whether the P1s share one cause, and
whether refusing the case up front or cutting the feature would remove them.


Findings ranked P1, P2, P3. Each gives the plan and task, the problem,
the evidence (file:line, verified), the failure scenario, a concrete fix
and the invariant it breaks. End with exactly one verdict: READY, READY
AFTER FIXES (no P1), or NOT READY (P1s listed).

Do not edit files. Do not spawn subagents. Do not run the full test suites.
