# Review brief: quick region moves, slice 1, a check of two fixes (round 4, approved by Paul)

Repo carlos/platform, branch `region-move-simplify-ha`, commit e82d43de16b8ad4c297738e02722b093961154d6.
Three rounds on the whole branch are done, which is the limit. Paul approved one more on 2026-12-24 for the
fixes of round 3's two P1s, and nothing else. There will be no fifth.

Under review, and only these:
- `67f411b1338cbbd90174a7efd64c629eaf529c8e` (round 3, P1-1): the timer prune leaves a host that has a route now.
- `7d6e762c7` (round 3, P1-2): the runbook's 15.2 never wakes the instance, and stops when anything of a
  database is at the host's other path. It makes the same check in 15.1, 15.5 and section 7.
- the census re-pin of the first, `e82d43de1`: `Registry.PruneTimers`, `Runner.prune` and their envelopes.

You are an independent reviewer. Check every claim against the code. Round 3 is `branch-review-r3.md`, the
rulings are `branch-r3-rulings.md`, and the reports are the "Branch review round 3" parts of `task-3-report.md`
and `task-7-report.md`.

## Fixed: do not re-argue

Every ruling listed in `ASTRA-BRIEF-quick-moves-1-branch-R3.md`, and:
- The marked opening path neither compares the timers with the seal nor restores them again.
- Timers written before their host has a route can be pruned, as on main.
- Visitors and scheduled jobs can wake the instance until 15.7 has stopped it, and nothing stops only a flat
  one. That is a known limit.
- The check before the mark is a check at one moment. A change of layout after it isn't caught.

## What to check

1. **P1-1.** Is a host with a route never pruned as an orphan, through the converger, the runner's daily
   prune, the remote registry and an empty or older list? Is the retention of finished once-timers unchanged?
   Are real orphans still removed? Does the statement's cost matter on a box with many rows? Does each new test fail
   without the condition?
2. **P1-2.** Does round 3's sequence now stop before any wake? Can `facts` or `mark.box.sh` say `yes` while a
   database, or a part of one, is at the host's other path, for a flat, nested or long-hostname instance? Does
   any step in 15.1, 15.2, 15.5 or section 7 still start an instance whose newest database isn't settled?
3. **Whether either fix breaks something that worked.**
4. **The census units** of `e82d43de1`: decide each, and say so.

What was run: the whole registry and schedule packages, the host tests for offline moves, schedule and timers,
vet, code-health, the darwin and windows builds and the provision census pass, except for two host tests that
fail the same way on main on this machine. The runbook's scripts ran on scratch trees with a real second user,
not on a box.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without another review.
- **P3**: clarity or polish. Goes on a follow-up list.

Only what these two diffs cause, or fail to fix of round 3's P1s, counts for the verdict. Anything else you
notice goes under "Outside this check", with its severity and evidence, so that Paul can see it. A P1 states its
failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

One line for each of the two P1s: resolved, partly, or not. Then findings ranked P1, P2, P3, each with the
problem, the evidence (file:line, verified), the failure scenario and a concrete fix. Then the census units, then
"Outside this check". End with exactly one verdict: **READY**, **READY AFTER FIXES** (no P1), or **NOT READY**.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test
suites.
