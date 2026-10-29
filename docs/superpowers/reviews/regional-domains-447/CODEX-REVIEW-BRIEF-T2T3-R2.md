# Review brief: regional domains (#447) Tasks 2+3, round 2 of 3 (scoped re-review)

Repo carlos/platform, branch `regional-domains-447`, commit below (this brief's commit).
Under review: the fix diff `422a90bf..aeb93839` (fix round 1). Context: the
round 1 brief `docs/superpowers/reviews/regional-domains-447/CODEX-REVIEW-BRIEF-T2T3-R1.md`
and its findings `CODEX-FINDINGS-T2T3-R1.md` (NOT READY, 1 P1: team scope
checked on a predecessor claim revision). The implementer's fix report is the
"Fix round 1" section of `.superpowers/sdd/2026-10-28-regional-domains-447/task-3-report.md`.

Read AGENTS.md "Stopping rules" first. This is round 2 of at most 3.

First give one line for the round 1 P1: resolved, partly, or not. Then
report only new P1/P2 findings in the fix diff, or in existing behaviour the
fix diff changes (for example: detach for non-team callers, the first-route
branches the team path now skips, the conditional delete on both stores,
lock order). Do not re-review the rest of Tasks 2+3.

Fixed: Paul's rulings 1-6 (spec §2 of
`docs/superpowers/specs/2026-10-28-regional-domains-447-design.md`); census
tests red until Task 13 (not a finding).

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list only.

A P1 states its failure scenario and the evidence (file:line). Do not raise a
P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3, each with location, problem, evidence
(file:line, verified), failure scenario, fix, and fault family. End with
exactly one verdict: **READY**, **READY AFTER FIXES** (no P1; listed P2s fixed
without another round), or **NOT READY** (P1s listed).

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your
own. Do not run the full test suites (targeted `go test -run` is fine; leave
GOCACHE unset).
