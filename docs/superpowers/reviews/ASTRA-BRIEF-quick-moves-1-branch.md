# Review brief: quick region moves, slice 1 (whole branch), round 1 of 3

Repo carlos/platform, branch `region-move-simplify-ha`, commit da7627980856608ab087c79fbe636fa0eb3c7491.
Under review: the diff `ff157bb61fb1f983cca00fedac39b6d1933fc08a..da7627980856608ab087c79fbe636fa0eb3c7491` (`git diff origin/main...HEAD`).
Requirements: `docs/superpowers/plans/2026-12-22-quick-moves-1-safe-copies.md` and
`docs/superpowers/specs/2026-12-22-quick-region-moves-design.md`, both on this branch and approved
by Paul. They aren't on main yet, which is expected.

You are an independent reviewer. Read the plan, then the code, and check every claim against the
code. Tasks 1 and 6 had no review of their own, and the last change to Task 3 (`c94546302`), Task 4
(`8871d3b2f`) and Task 5 (`7ab2fdc7e`) was not reviewed again. Give those the most care, and then the
seams between tasks.

## What it does

A planned offline move copies an instance to another region, stops it, seals it, lands it there and
opens it. Before this branch the second move of the same instance could pick up an old copy, and an
abort could lose its files. Now each move stages under its own prefix, which no wake reads. The
target's own location is filled once, at open, from a listing proved to restore. Anything that would
send the instance back is refused before it stops.

## Fixed: do not re-argue

Paul's rulings:
- The target's own location is filled only once the move is open.
- A target lost after its location is filled is an ordinary lost box. Its app files aren't put back.
- An abort never deletes the sealed archive. It stays until the clean-up slice, or until a person
  removes it. An import to that hostname is refused there meanwhile.
- A start needs a finished stage. A direct start is refused.
- New moves are refused between regions on different releases.
- The wording of every new sentence (`docs/superpowers/plans/2026-10-06-moves-phase1-copy.md`).

The controller's rulings, which you may question with a data-loss scenario only:
- The release is rolled with no offline move in flight. Never-staged moves therefore don't exist.
- A page may repeat or be lost if a box's disk is replaced.
- A leftover at `moves/<host>/` is removed by a person, never by a box.
- A row held again after open is refused for a person to look at.

## Round history

Each task had at most three rounds. This is the first round on the branch as a whole.
- Task 3 (land, open, finish): five P1s, then five, then one. Two rounds were one family, a target
  rebuilt after open, so Paul cut that recovery. The last P1, a crash between filling the location and
  placing the file with two backup formats, was fixed by judging the staged listing at landing.
- Task 4 (refusals before the stop): no P1. Five P2s fixed.
- Task 5 (abort): two P1s, then two, then one. Two families: a wrong "the files are still here"
  deleting the only copy, and the question holding up the abort. Paul cut the delete, and the question
  moved after the release and the lift.

If you find a P1 in one of these families, say so.

## What to check

1. **One writer.** At most one box can serve or write at any time, across every crash, retry, restart
   and lost box, in both directions. The tombstone and the Litestream lease are the only authority.
2. **No stale copy wins.** No wake, landing, open or restore can use a copy older than the last
   acknowledged write: one from this move, an earlier move, an aborted one, or the old region's own
   location on the way back.
3. **Nothing is deleted without proof.** Every delete the branch adds or changes: its bucket, its
   prefix, what proves the copy isn't needed, and what a late or repeated one can hit.
4. **No instance is left offline.** Every state has a way forward or back that ends, including when
   the other region is gone.
5. **Seams.** Stage to start to seal to landing to open to finish: what each step trusts from the
   one before, and whether a value can change in between (bucket, stage request, listing, record, box
   label, capability).
6. **The old door and the CLI (Task 1).** The old move door answers QM-1 on every console, and
   nothing still depends on it. `--account-id` works.
7. **The reported pause (Task 6)** runs to the app's first good answer and is never shorter than the
   real one.
8. **What didn't mean to change.** Ordinary wakes, creates, transfers, imports, HA instances, the
   demo and claims paths, and Phase 1 pages on boxes that never move anything.
9. **Tests.** Whether the simulation asserts what it says, and whether a guard could be removed with
   every test still passing.
10. **The runbook** (`docs/superpowers/plans/2026-10-21-offline-move-runbook.md`): follow each new
    procedure against the code. A step that would lose data is a P1.
11. **The census overlay** (`docs/superpowers/notes/census-proposal-quick-moves-1.md`, its claims file, `internal/provision/testdata/plan14-root-reads-quick-moves-1.tsv` and `internal/provision/quick_moves_1_census_test.go`): decide each unit, and say so per unit.

12. **Hand-kept inventories changed by the last task**: `344f4325b`, `a95e25b56` and `56319fa09`. Say
    whether each still protects what it did before.

What was run, on a busy shared machine: vet, staticcheck, code-health, the darwin and windows builds,
and the provision, moves, lease, activator, registry, console and root tests pass. In `internal/host`,
21 tests fail with "lifecycle provider unavailable", and the same 21 fail on main on this machine. CI
has not run yet.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

What exists on origin/main and isn't made worse goes under "Pre-existing", outside the verdict. A P1
states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review
open.

## Output

Findings ranked P1, P2, P3. Each gives the task or area, the problem, the evidence (file:line,
verified), the failure scenario, a concrete fix and the invariant or trust boundary it breaks (that is
its fault family). Then the census units, then "Pre-existing". End with exactly one verdict: **READY**
(no P1 and no P2), **READY AFTER FIXES** (no P1), or **NOT READY** (one or more P1s, listed).

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the
full test suites.
