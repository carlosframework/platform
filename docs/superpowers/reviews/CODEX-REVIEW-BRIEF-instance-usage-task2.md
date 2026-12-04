# Review brief: instance usage Task 2 (the meter and its callers), round 1 of 3

Repo carlos/platform, branch `instance-usage`, commit d13762193.
Under review: the code in commit d13762193 (`git show d13762193`), Task 2
of `docs/superpowers/plans/2026-11-29-instance-usage.md`.
Authorities: `docs/superpowers/specs/2026-11-29-instance-usage-design.md`
(rev 5, merged on main as 96731431a) §4 and §5; the plan's Task 2 and
Global Constraints; AGENTS.md. Do not review against unmerged branches.

You are an independent reviewer. This is a per-task review because the
meter feeds billing (AGENTS.md stopping rule 3). Read the diff, then the
code around it, and check every claim against that code.

## Fixed: do not re-argue

- Paul's ruling (spec §2): counts are a lower bound; no completeness.
- The design (identity = the instance's own hostname; hour = the UTC hour
  the exchange completed; far catch attributes only its primary) is
  reviewed and closed.

## What to check

1. Record: one lock, both maps updated together; the old per-host row
   and its bytes exactly as before for every caller; the instance bucket
   only for `rt.Kind == "instance"`; hop subset inside the totals;
   `DisableInstances` and the clock.
2. Drain swaps both maps atomically; no exchange is lost or double
   counted across a concurrent Record and Drain.
3. The three callers (`internal/edge/edge.go` ~2771, `demo_traffic.go`
   ~217, `assetcatch.go` ~1159-1177): each passes the right instance host;
   the far catch passes the request host only when it equals the block's
   `Primary`, else "".
4. Ordering rules in AGENTS.md (usage counter below the compressor, wrap
   site after the upgrade branch) unchanged.
5. Tests: do they prove the spec's T6, T11, T13 cases, and would they fail
   if the attribution or hour were wrong? Race safety of the test itself.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the problem, the evidence
(file:line, verified), the failure scenario, a concrete fix and the
invariant or trust boundary it breaks (its fault family). End with
exactly one verdict: **READY**, **READY AFTER FIXES** (no P1), or
**NOT READY** (P1s listed).

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites (targeted `go test -run` on
internal/edge is fine).
