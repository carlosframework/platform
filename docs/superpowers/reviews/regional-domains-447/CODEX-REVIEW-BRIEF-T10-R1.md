# Review brief: regional domains (#447) Task 10 (the promotion floor and its override), round 1 of 3

Repo carlos/platform, branch `regional-domains-447`, commit: this brief's commit.
Under review: the diff `f7f3a00c..962d3193` (Task 10).
Authorities: `docs/superpowers/specs/2026-10-28-regional-domains-447-design.md`
(§2 ruling 2, §10.1-§10.4, §11, §13 W7); the rootfs floor it mirrors
(`internal/console/rootfsfloor.go`, `rootfsReadyRefusal` in
`internal/console/rootfs.go`, and their tests); the task text in
`docs/superpowers/plans/2026-10-28-regional-domains-447.md` Task 10. The
implementer's report: `.superpowers/sdd/2026-10-28-regional-domains-447/task-10-report.md`
(it lists deviations and concerns; judge them).

You are an independent reviewer. This change gates system release promotion
and rollback (what binary every box runs), and adds a signed field to the
system pointer, so it gets its own review. Read AGENTS.md "Stopping rules"
first.

## Fixed: do not re-argue

Paul's ruling 2: while any regional claim exists, a system channel at or above
the floor never moves below it without an explicit override; the floor is the
first release carrying the feature (assigned later; v0.31.0 for now). Rulings
1-9 otherwise. Census tests red until Task 13: not a finding.

## What to check

1. Does the regional judge sit at every door the rootfs floor sits on (system
   update, rollback, host activation), run on the same pointer read so the
   returned ETag covers what was judged, and refuse on a claims listing error
   with unread claims counted as regional?
2. The override: part of the signed request, the reservation digest and the
   rollback comparison exactly as the rootfs override is; can a request be
   replayed or a held reservation be resumed to bypass the judge? (The
   implementer flags that a resumed rollback reservation publishes without
   re-judging, as rootfs does, and that the claims read is not ETag-bound:
   is either a real hole beyond the rootfs floor's accepted shape?)
3. `omitempty` on the digest field: does it keep old reservations valid
   without letting an override be dropped from a digest it was part of?
4. Does anything a box reads change (boxes must not read the new field)?
5. Request counts against §11; tests mirror the rootfs floor's and would fail
   with each guard removed.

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
