# Review brief: quick region moves, slice 1 (whole branch), round 3 of 3 (the last)

Repo carlos/platform, branch `region-move-simplify-ha`, commit 8d47a88a02ebf50fe55f14390a1780711a333d93.
Under review: the fixes since round 2, `6640d78ae835e4d8af0d99e1e0df3bf5fe368374..8d47a88a02ebf50fe55f14390a1780711a333d93`, in the
context of the whole branch, `6aa5db460b13b202ac107aed3dbf46ad010df14d..8d47a88a02ebf50fe55f14390a1780711a333d93` (`git diff origin/main...HEAD`). `6640d78ae` merges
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
- **From `stage` until `finish` is accepted, nobody changes the target box by hand** (2026-12-24, after
  round 2): its hibernate bucket or prefix, an older registry put back, or the instance's route added by
  hand. The runbook rules this out and says what to do if it has happened. The box doesn't detect it.
  Paul was offered a refusal in the box and did not choose it. So round 2's P1-1, P1-2 and P1-3, and the
  part of P1-4 where a registry is put back by hand, are settled by that rule. Report one again only if it
  can happen with no such change: through a crash, a restart, a power cut, a lost box or disk, a
  store that doesn't answer, or a step the runbook itself gives.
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

## Round 3

Round 1: `branch-review-r1.md`, 4 P1, 5 P2, 2 P3; rulings `branch-r1-rulings.md`. Round 2:
`branch-review-r2.md`, 5 P1, 4 P2, 1 P3; rulings `branch-r2-rulings.md`. The fix reports are the "Branch
review round 2" sections of `task-3-report.md` (Part A) and `task-7-report.md` (Part B).

First give one line per P1 and P2 from round 2: resolved, settled by Paul's rule, partly, or not. Carry
forward what isn't resolved at its severity, then add new findings. The verdict covers everything
outstanding. This is the last round. If the verdict is NOT READY, say whether the P1s share one cause, and
whether refusing the case up front or cutting the feature would remove them.

## What to check

1. **The commit before the marker** (`bd720955c`, `syncRegistryForMarker`): one synchronous=FULL registry
   commit comes after everything the landing wrote and before `placed`. Does it really put every earlier
   commit on disk? Can the marker be written on any path without it?
2. **Whether Paul's rule is enough.** Look for a way to round 2's P1-1, P1-2 or P1-4 that needs no change by
   hand on the target box. Restarts, power cuts, a disk lost at any point, and what the platform does by
   itself (updates, reconcile, the layout pass, the scheduler) all count.
3. **The runbook** since `6640d78ae` (`e1633a802` and `8d47a88a0`): the rule, what to do if it was broken, 15.1's
   safety copy, 15.2's proof before the mark, 15.3 and 15.4, and the box scripts that take the
   database's path from the row. Follow each against the code. A step that would lose data, or start the
   instance on older data, is a P1.
4. **The reported pause** (`07435b275`): an answer with an `Age` header doesn't end it.
5. **Tests** added since round 2: does each fail without its guard?
6. **The census units re-pinned in `6b9d22772`:** decide each, and say so. Rounds 1 and 2 approved the rest.

What was run on the final code (`6b9d22772`; the later commits change documents only): vet, staticcheck,
code-health, the darwin and windows builds, moves, registry, the reconcile, hold, inventory and census
tests of provision, and the tests of host and root that touch moves. All pass except three in
`internal/host` that fail the same way on main on this machine (`TestRootInventoryRefusesContradictoryTarget`,
`TestClaimServingAssemblyWithoutMoves`, `TestProductionClaimAssemblySetsTheSourceHoldOnlyWithRegionHA`).
No power cut was simulated: the tests prove the order of the writes and that the commit is at FULL.

What was run on `6640d78ae`, in round 2, on a busy shared machine: vet, staticcheck, code-health and the darwin and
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

Round 2's findings, one line each. Then new findings ranked P1, P2, P3. Each gives the area, the
problem, the evidence (file:line, verified), the failure scenario, a concrete fix and its fault family.
Then the census units, then "Pre-existing". End with exactly one verdict: **READY** (no P1 and no P2),
**READY AFTER FIXES** (no P1), or **NOT READY** (one or more P1s, listed).

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the
full test suites.
