# Review brief: branch static-404-page, round 2 of 3 (census check of the round-1 fix)

Repo carlos/platform, branch `static-404-page`, commit named in the
reviewer's prompt. Under review: the diff
`44c1d96c4ec71c668388d39b804a3b6915d2f7d7..static-404-page` (the
round-1 fix commit, plus this brief). Read it against the whole-branch
diff `origin/main..static-404-page` where you need context.
Authorities: the code on main; `docs/superpowers/specs/2026-10-29-static-headers-design.md`
(4.3, 4.4); discussion #2050; AGENTS.md ("The census", "Stopping rules").

You are an independent reviewer from the other model family than the
author (Claude Opus 5.5).

## Why this round exists

Round 1 (`ASTRA-FINDINGS-R1.md`) found no P1, so the review is closed
and its P2 was fixed without reopening it. AGENTS.md "Stopping rules"
rule 1 still requires the census to check the diff the P2 fix produced,
inside the same budget, because the fix changes `staticSite.serveNotFound`
in `internal/edge/static.go`, which is in the root binary's scope. This
round is that check and nothing more: do not re-review the rest of the
branch.

## Fixed: do not re-argue

- Round 1's census approvals at tip 44c1d96c4ec7 (serveTree,
  serveNotFound, envelope `internal/edge`), recorded on #280.
- The rewrite-onto-a-missing-file behaviour (round 1 found it correct).

## What to check

1. P2-1 resolved: `serveNotFound` sets `Cache-Control: no-cache` after
   the guard permits the page and before `serveFile`, so devbox mode
   (`localstatic.go`, which calls `serveTree` directly) sends it too.
   Can any not-found page still go out without it, or with a `_headers`
   `Cache-Control`?
2. `TestStaticNotFoundPageLocalStatic` goes through an edge configured
   with `WithLocalStatic` (`e.ServeHTTP`), GET and HEAD, with a `_headers`
   immutable rule; the author saw it fail with the header line removed.
3. P3-1: the brief's coverage statement is corrected, and
   `TestStaticNotFoundPage` now runs the missing-rewrite case through
   `Edge.ServeHTTP` (the fixture gained a `_redirects` line). Check that
   line changes no other expectation in the tests sharing
   `notFoundTree()`.
4. Census: the overlay `internal/provision/testdata/plan14-root-reads-static-404-page.tsv`
   was re-proposed (seal `1b6b782c18d71fce1f41beb056bfcba0b2900d5bda054ba5ded487d31be03221`);
   card `docs/superpowers/notes/census-proposal-static-404-page.md`.
   Give a verdict for `staticSite.serveNotFound` (the claim says a header
   write, no read added), `staticSite.serveTree` (unchanged since round
   1) and the re-pinned `internal/edge` envelope, citing the lines read.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Round 2

Earlier rounds: `docs/superpowers/reviews/static-404-page-2050/ASTRA-FINDINGS-R1.md`.
First give one line per P1 and P2 from round 1: resolved, partly, or
not. Carry any unresolved one forward at its severity, then add new
findings, limited to the fix's diff.

## Output

Findings ranked P1, P2, P3, each with the problem, the evidence
(file:line, verified), the failure scenario, a concrete fix and the
invariant it breaks. Then the census verdicts (approve or reject) with
the tip, for recording on #280. End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
