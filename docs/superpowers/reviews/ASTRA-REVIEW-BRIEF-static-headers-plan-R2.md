# Review brief: static-headers implementation plan, round 2 of 3

Repo carlos/platform, branch `static-headers`, commit named in the prompt.
Under review: `docs/superpowers/plans/2026-10-29-static-headers.md`.
Authority: the spec beside it, `docs/superpowers/specs/2026-10-29-static-headers-design.md`
rev 4, whose review is CLOSED (Astra R1 and R2 findings files in
`docs/superpowers/reviews/`). Paul approved the spec on 2026-10-29. Check
the plan against the spec and against the code on `main` (a8b52609) it
names: `internal/edge/static.go`, `redirects.go`, `redirects_test.go`,
`static_test.go`, `static_cache_test.go`, `compress.go`, `edge.go`,
`cache.go`, `internal/docsite`.

You are an independent reviewer. Do not re-review the spec's decisions.

## What to check

1. Does every spec requirement have a task, and does any task contradict
   the spec (sections 3.1-3.4, 4.1-4.4, 5, 7)?
2. Will the named tests compile and fail for the stated reason before the
   code, and pass after? Especially the golden in Task 2 (captured before
   the code change), the proxied static route in Task 3 (does a
   `Kind: "static"` row with `Addr` really take `Reload`'s address arm and
   reach the `cacheable` check?), and the cache-bypass test's way of
   proving a hit.
3. Are the interfaces between Tasks 1-3 consistent (names, signatures)?
4. Does the `pathPattern` factoring keep every existing `_redirects` error
   string and behaviour (`redirects_test.go`)?
5. Any step a builder could not execute as written.

## Round 2

Earlier rounds: `docs/superpowers/reviews/ASTRA-FINDINGS-static-headers-plan-R1.md`
(2 P1, 4 P2). The plan is now rev 2 and marks each fix *plan R1-n*; Tasks 2
and 3 were merged into Task 2, so Docs is Task 3 and Census/merge Task 4.

First give one line per P1 and P2 from round 1: resolved, partly, or not.
Carry every unresolved or partly resolved finding forward at its current
severity, then add new findings. The verdict covers everything
outstanding, earlier rounds included.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The
  census, and review of any newly changed security, root, termination
  or production-storage behaviour, still check the fix; see AGENTS.md,
  "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the task and step, the problem, the
evidence (file:line, verified), the failure scenario, a concrete fix and
the invariant or trust boundary it breaks (that is its fault family). End
with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
