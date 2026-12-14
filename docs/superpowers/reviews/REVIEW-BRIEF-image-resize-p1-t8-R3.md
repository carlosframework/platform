# Review brief: edge image resize plan 1, Task 8, round 3 of 3 (the last)

Repo carlos/platform, branch `edge-image-resize-1`. Under review: the tip commit "edge: one judge of an image worker's exit (Task 8 round 2)" (`git show HEAD`).

Round history:
- Round 1, Astra NOT READY (one P1, five P2s).
- Round 2, Astra NOT READY (one P1, one P2, both in fault families round 1 had opened; round 1's findings 3 to 6 closed). Stopping rule 2 applied.
- Paul, 2026-12-14, chose its third option: **state the invariant, enforce it in one place, and check it with a guard test.** The cost he accepted: after any job whose worker's exit is not known, the box takes no new image job until systemd reports no helper running. Do not re-argue either.

Authorities, severity, output format and the rest of the "Fixed: do not re-argue" list are those of `REVIEW-BRIEF-image-resize-p1-t8-R1.md`. Read only: do not build, test or edit anything.

## The invariant, and where it is enforced

A job's slot is freed as proven only when no worker of that job can still be running. `imageWorker` (`internal/edge/imageworker.go`) holds the connection and is the only judge. `gone()` is true only when no dial was tried (`mayRun`, set before the dial) or the worker's end was seen in time (`sawEnd`, set only in `Read`, and never after the exit deadline). A failed dial is never proof, whatever its error. A reply counts as whole by the same observation, so a job cannot succeed with its exit unproven. `TestOneJudgeOfAWorkersExit` is the guard.

## What to check

1. Is the invariant true of the code? Any path on which `gone()` is true while a worker of that job may still run.
2. Does the guard hold: a way to free a slot as proven, or to set either fact, that it would not catch.
3. Is each round 2 finding closed, and did the rewrite reopen any round 1 finding (cancellation, panic settlement, trailing bytes, reservation order)?

A P1 must be a defect in the code as it stands. End with exactly one verdict: **READY**, **READY AFTER FIXES** or **NOT READY**.
