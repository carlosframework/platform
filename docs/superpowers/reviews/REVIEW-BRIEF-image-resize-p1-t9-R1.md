# Review brief: edge image resize plan 1, Task 9 (admission and worker-exit accounting), round 1 of 3

Repo carlos/platform, branch `edge-image-resize-1`. Under review: the commit "edge: admit image jobs to the box's slots (image resize Task 9)" (the sha is in your prompt; `git show <sha>`).
Worktree: `/Users/paulcampbell/.paseo/worktrees/08xifxyk/edge-image-resize`.

Authorities: `docs/superpowers/specs/2026-11-10-edge-image-resize-design.md` revision 5 (§9) and `docs/superpowers/plans/2026-11-10-edge-image-resize-plan-1-edge.md` (Global Constraints, spec gaps 8 and 12, Task 9 including its "Built" paragraph, which wins over the text below it; Tasks 10 and 13 for how it will be called).

You are an independent reviewer. Read the diff, then the code it meets (`internal/edge/imagehelper.go` and `imageworker.go`, which call `release(proven)`), and check every claim against the code. **Do not build or run tests** (shared machine; CI runs them). Read only; write no file.

## Fixed: do not re-argue

- The numbers: 64 waiting, 2 s, the two buckets' rates and bursts, half the slots, 500 ms between counts.
- An unproven exit drains the whole box until systemd reports zero units; a matching count is never used (R2 P1-1). A new admission drains first.
- Signed requests go first within an app, and only within it.
- **Not built yet, by plan:** the request handler (Task 10), the function that counts units and the arming (Task 13), the real worker (plan 2). "Nothing calls it" is not a finding; a shape those tasks cannot use safely is.

## What to check

1. **More than `slots` workers can never run**, whatever the order of grants, timeouts, cancellations, releases and drains. Look for a slot freed while its worker may run, a slot freed twice, and a grant made while draining.
2. **No slot and no waiter is lost:** a grant that races a timeout or a cancellation, a waiter left in the queue after its request has gone, a free slot with an eligible waiter and nobody to wake it, a drain that never ends although the count is zero, two drain loops at once.
3. **The fairness rule** as the plan states it: the cap with and without other apps waiting, the oldest eligible waiter, one slot, signed before unsigned. Can one app's traffic shut another out for longer than the rule allows?
4. **The buckets:** rate, burst, independence, a clock that goes back, the memory they hold with many apps.
5. **The lock:** nothing slow or blocking under it; `units` outside it.
6. **Tests verify behaviour.** A test that would pass with a broken implementation, or be flaky under load on a 2-core CI box, is a finding.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the problem, the evidence (file:line, verified), the failure scenario, a concrete fix and the invariant or trust boundary it breaks (its fault family). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: at least one P1.
