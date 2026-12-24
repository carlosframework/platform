# Review brief: quick region moves, slice 1 (whole branch), round 2 of 3

Repo carlos/platform, branch `region-move-simplify-ha`, commit 6640d78ae835e4d8af0d99e1e0df3bf5fe368374.
Under review: the fixes since round 1, `da7627980856608ab087c79fbe636fa0eb3c7491..6640d78ae835e4d8af0d99e1e0df3bf5fe368374`, in the
context of the whole branch, `6aa5db460b13b202ac107aed3dbf46ad010df14d..6640d78ae835e4d8af0d99e1e0df3bf5fe368374` (`git diff origin/main...HEAD`). `6640d78ae` merges
current main; what came from main is not under review, but how the branch fits it is.
Requirements: `docs/superpowers/plans/2026-12-22-quick-moves-1-safe-copies.md` and
`docs/superpowers/specs/2026-12-22-quick-region-moves-design.md`, both on this branch and approved
by Paul. They aren't on main yet, which is expected.

You are an independent reviewer. Check every claim against the code.

## Fixed: do not re-argue

Paul's rulings:
- The target's own location is filled only once the move is open.
- A target lost after its location is filled is an ordinary lost box. Its app files aren't put back.
- An abort never deletes the sealed archive. It stays until slice 4's clean-up. An import to that
  hostname is refused there meanwhile.
- A start needs a finished stage. A direct start is refused.
- New moves are refused between regions on different releases.
- Round 1's P1-1 and P1-2 are each fixed as one rule in one place, with a guard test, and nothing wider.
- The wording of every new sentence (`docs/superpowers/plans/2026-10-06-moves-phase1-copy.md`).

The controller's rulings, which you may question with a data-loss scenario only:
- The release is rolled with no offline move in flight.
- A page may repeat or be lost if a box's disk is replaced.
- Nobody removes a leftover at `moves/<host>/` or an aborted move's kept files before slice 4. The
  runbook says to leave both copies and tell Paul.
- A row held again after open is refused for a person to look at.
- Round 1's P2-1 (the checked file changing between passes) is declined: only a person editing the
  agent's own scratch directory could do it, and no step does. It is on the follow-up list.
- Nothing is added for a wake that comes before the first reconcile after an agent start. It serves the
  older database until the row is held; what it wrote is parked, and the move then opens with its rows.

## Round 2

Round 1: `branch-review-r1.md`, 4 P1, 5 P2, 2 P3. Rulings: `branch-r1-rulings.md`. The fix reports are
the "Branch review round 1" sections of `task-3-report.md` (Part A) and `task-7-report.md` (Part B).

First give one line per P1 and P2 from round 1: resolved, partly, or not. Carry forward what isn't
resolved at its severity, then add new findings. The verdict covers everything outstanding.

Two fault families have already had two rounds each at task level: a target that serves before or
instead of this move's database (Task 3), and a wrong "this copy isn't needed" (Task 5, then the
runbook). If you find another P1 in either, say so, and say whether refusing the case up front or
cutting the feature would remove it.

## What to check

1. **Rule A1** (`50ca8d9c5`): at `offline-open` the target's row is ready only once `promoted.json`
   names this box's location. Is there any other way for a row to be or become ready before that:
   another reconcile path, a layout pass, a restored registry, an operator command, a create, a
   transfer? Can the rule hold a row that is rightly serving, for this move, an earlier one, an HA
   instance or an instance that never moved?
2. **Rule A2** (`50ca8d9c5`): a disk marked `placed` is never landed on again. Is the marker always
   true when it is written? Can a marker of this move be on a disk that doesn't hold its database?
   Is the refusal for a database at another path complete for both layouts?
3. **A known limit of A2:** if the registry comes back from before the landing wrote its timers, the
   move opens without them and reports OK. The runbook has the operator compare timers with the
   baseline before `finish`. Say whether that is enough for this slice, and at what severity.
4. **Part B's code** (`a2995123b`, `d689f3442`): the own-staging exemption covers this move's replica
   and nothing else, on any page and after any listing error. The reported pause is never shorter than
   the real one, in the last line, in `status` and in the outcome, except for the limits the runbook names.
5. **The runbook** (`docs/superpowers/plans/2026-10-21-offline-move-runbook.md`): every step that still
   deletes or overwrites, and what proves the copy isn't needed. `c74defd21` changed this after the round 1
   fixes: `cleanup.sh` reads the record first, `rmshort.sh` replaces `rmkeys.sh`, and copies never replace
   a file.
   Follow 2.6, 10, 15.1 to 15.5 and Appendix A against the code. A step that would lose data is a P1.
6. **Seams with main** after the merge, `internal/console/server.go` and the edge's forwarded
   requests in particular.
7. **Tests**: could a guard added since round 1 be removed with every test still passing?
8. **The census units re-pinned in `8a5d8376c`** and at the merge: decide each, and say so per unit. The
   list is under "Census, for the reviewer" in `task-3-report.md`. Round 1 approved the rest.

What was run on `6640d78ae`, on a busy shared machine: vet, staticcheck, code-health and the darwin and
windows builds; all of provision, moves, lease and registry; and the tests of console, host and root that
touch moves, leftovers, transfers, imports, reconcile, the inventories and the copy. All pass except two
in `internal/host` that fail with "lifecycle provider unavailable", as on main on this machine. (Code-health
and one registry test first failed because a build cache file was cleaned up under them; both pass on a
rerun.) The whole host and console suites have not been run since round 1, CI has not run, and neither has
`-race`. None of the runbook's new steps has been run on a real box; its scripts were run against stubs.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

What exists on origin/main and isn't made worse goes under "Pre-existing", outside the verdict. A P1
states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review
open.

## Output

Round 1's findings, one line each. Then new findings ranked P1, P2, P3. Each gives the area, the
problem, the evidence (file:line, verified), the failure scenario, a concrete fix and its fault family.
Then the census units, then "Pre-existing". End with exactly one verdict: **READY** (no P1 and no P2),
**READY AFTER FIXES** (no P1), or **NOT READY** (one or more P1s, listed).

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the
full test suites.
