# Review brief: whole branch, path routes across boxes (#186), round 2 of 3

Repo carlos/platform, branch `path-routes-across-boxes`, commit ba87593d93fc8c7cbe2a987d6220c5d1e1271454.
Under review: the diff 40d86b44c2412c76348b106c680ed1e8fc5a6897..96d20217 (code and tests; docs and review files are context).
A packaged diff is at /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/.superpowers/sdd/2026-11-19-path-routes-across-boxes/review-40d86b44..96d20217.diff (one read).
Authorities: the spec `docs/superpowers/specs/2026-11-19-path-routes-across-boxes-design.md`
(rev 5.2, approved by Paul with build-time rulings recorded in it), the plan
`docs/superpowers/plans/2026-11-19-path-routes-across-boxes.md` (rev 4, Task 10 revised), and
main. Do not review against unmerged branches.

You are an independent reviewer of the whole branch before merge. Every task already had a task
review (Opus) and Tasks 7-10 had Astra reviews; their findings files are in
docs/superpowers/reviews/ASTRA-FINDINGS-path-routes-across-boxes-task*.md. Your job is what
task-scoped reviews miss: interactions between tasks, regressions for traffic with no path maps,
and anything that would hurt a person using the platform.

## Fixed: do not re-argue
- Paul's rulings in the spec and the ledger: approach A (ingress selects, one hop, receiver
  re-selects); region HA in scope; door calls never cross boxes; one selection entry point; a
  platform-alias target is its instance; no response caching for cross-box selections (§7.2 rev
  5.1); no roll gate, an ordering rule instead (§8); login refusal per §7.3 rev 5.2.
- Deferred minors and parked items are listed in the ledger:
  /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/.superpowers/sdd/2026-11-19-path-routes-across-boxes/progress.md (lines containing "Minor (deferred)", "Follow-up", "Ruling:"). Triage them: say
  which, if any, must be fixed before merge.

## What to check
1. Requests and upgrades for hosts with NO path maps behave exactly as on main (the largest
   regression surface): selection, ownership, HA dispatch, cache, purge, login, upgrades.
2. Tenancy end to end: no path from any box sends a request, a cache entry, a purge or a login to
   another account's route; exact names beat wildcards; door and pinned requests stay confined.
3. One hop, ever, across all new code paths, including HA follows.
4. Consistency between selection, dispatch, upgrades, page cache, response cache and login on the
   same request.
5. Cost and churn: the reconcile memo, the generation counter and Reload reuse under failure
   (unreadable claims, missing triggers, replaced files).
6. Tests: race safety under the package's rules (CI runs internal/edge under -race), no sleeps,
   real topology in the e2e tests.

## Round 2

Earlier round: round 1, `docs/superpowers/reviews/ASTRA-FINDINGS-path-routes-across-boxes-branch-R1.md` (2 P1, 1 P2).
Paul ruled the P2 (rule 2, 2026-11-21): connect the upgrade re-check triggers (home map, mesh keys)
with a guard test. Controller rulings for the P1s: an import-gated route is not a front route (in
the shared PathFront rule); routeHAIngress uses the target's identity only under a front route.
The fix wave is 5e4b79c3..ba87593d93fc8c7cbe2a987d6220c5d1e1271454; a packaged diff is at /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/.superpowers/sdd/2026-11-19-path-routes-across-boxes/review-5e4b79c3..ba87593d.diff,
and the implementer's report (with three stated residual concerns: a ~35 s window after an import
gate opens while other boxes' home maps are stale; a hibernating HA target ineligible on the box
under a catch-all front still answers 503 before ownership, as on main; demo expiry has no sweep
trigger, as on main) is /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/.superpowers/sdd/2026-11-19-path-routes-across-boxes/final-fix-report.md.

First give one line per round 1 finding: resolved, partly, or not. Judge the three residual
concerns. Then new findings in the fix wave only, each with its fault family and whether it
repeats a round 1 family. Do not re-review unchanged code beyond what the fixes touch.

## Severity
- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish; follow-up list.

## Output
Findings ranked P1, P2, P3. Each: section or task, problem, evidence (file:line, verified),
failure scenario, concrete fix, and its fault family. Then the triage of the ledger's deferred
items. End with exactly one verdict: READY, READY AFTER FIXES, or NOT READY.

Do not edit files. Do not spawn reviewers or subagents. Do not run the full test suites. Leave
GOCACHE unset.
