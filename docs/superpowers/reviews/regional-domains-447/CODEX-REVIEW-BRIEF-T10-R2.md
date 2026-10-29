# Review brief: regional domains (#447) Task 10, round 2 of 3 (scoped re-review)

Repo carlos/platform, branch `regional-domains-447`, commit: this brief's commit.
Under review: the fix diff `4d469ff6..151d1acd` (fix round 1). Context: round 1
brief and findings `CODEX-REVIEW-BRIEF-T10-R1.md`, `CODEX-FINDINGS-T10-R1.md`
in `docs/superpowers/reviews/regional-domains-447/` (NOT READY: P1 a regional
claim created between the floor judgment and the pointer publication, or
between a failed rollback publish and its retry). Fix report: the last section
of `.superpowers/sdd/2026-10-28-regional-domains-447/task-10-report.md`.

The controller's ruling for the fix: the regional floor judgment and the
conditional pointer publication run together under `s.regionalMu` (one console
process per deployment); held reservations re-judge under it unless already
committed; and the placements PUT's barrier also refuses while a published
system channel pointer that fresh boxes follow is below the floor.

Read AGENTS.md "Stopping rules" first. This is round 2 of at most 3.

## Fixed: do not re-argue

Paul's rulings 1-9 (spec §2 and the ledger
`.superpowers/sdd/2026-10-28-regional-domains-447/progress.md`). Census tests
red until Task 13: not a finding.

## What to check

First one line for the round 1 P1: resolved, partly, or not. Then only new
P1/P2 findings in the fix diff or behaviour it changes:
1. Is every path that can publish a system pointer below the floor (update,
   rollback, host activation, held reservations, retries after a restart)
   judged and published inside one `regionalMu` critical section? Any path
   left out?
2. Lock order: `regionalMu` last; long work (downloads) outside it; no
   deadlock with the PUT, the capability doors or activation.
3. The PUT's channel check: does it read the channels boxes actually follow,
   fail closed on an unreadable pointer, and stay within the stated budget?
4. Idempotent answers for already-committed publications; the three
   deterministic tests and their mutation checks.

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
