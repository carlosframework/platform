# Review brief: whole branch, path routes across boxes (#186), round 3 of 3

Repo carlos/platform, branch `path-routes-across-boxes`, commit 09097e067f095e76543ccd94f4a29d6d97c7ef08.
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

## Round 3

Earlier rounds: `docs/superpowers/reviews/ASTRA-FINDINGS-path-routes-across-boxes-branch-R1.md` and `-R2.md`.
After round 2 (front import gate, second round), rule 2 applied and Paul chose to refuse up front
(2026-11-21): an import cannot start on a front with a cross-box prefix, and while a front's import
is open its path map cannot gain a cross-box prefix; both doors re-check after their own write so a
racing pair cannot leave an open import with a cross-box prefix. Spec §7.6 records it. The fix is
76c9cd2d..09097e067f095e76543ccd94f4a29d6d97c7ef08; packaged diff: /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/.superpowers/sdd/2026-11-19-path-routes-across-boxes/review-76c9cd2d..09097e06.diff; implementer
report with residual concerns (a begin left pending and recovered later skips the recheck; a target
app moved to another box during an open import is not caught; SetClaimPaths returns no etag so the
restore rereads): /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/.superpowers/sdd/2026-11-19-path-routes-across-boxes/import-refusal-report.md. The two error texts are pending Paul's copy review
and may change wording only.

This is round 3 of 3. First give one line per round 2 finding: resolved, partly, or not. Judge the
residual concerns: is each closed by the PathFront exclusion's propagation, acceptable, or a
blocker? New findings in the fix only, with fault family. A NOT READY also says whether the P1s
share one cause and whether refusing up front or cutting would remove them.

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
