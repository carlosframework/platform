# Review brief: edge image resize plan 1, Task 9, round 2 of 3

Repo carlos/platform, branch `edge-image-resize-1`. Under review: the round 1 fixes, the commit "edge: fix the Task 9 round 1 review findings" (the sha is in your prompt; `git show <sha>`), over 13b6b2dc9.

Round history: round 1, Astra NOT READY (one P1, five P2s, `REVIEW-FINDINGS-image-resize-p1-t9-astra-R1.md`). Authorities, severity, output format and the "Fixed: do not re-argue" list are those of `REVIEW-BRIEF-image-resize-p1-t9-R1.md`.

Read only: do not build, test or edit anything.

## How each round 1 finding was answered

1. (P1) Each uncertain slot records when it became uncertain, and a count of zero frees only those uncertain a whole `imageDrainPoll` before the count began, read before `units` is called. Nothing depends on when the loop or its timer ran. `TestACountThatBeganTooSoonFreesNothing`, `TestAnExitLostJustBeforeACountWaitsForTheNext`, `TestAnExitLostDuringACountWaitsForTheNext`.
2. A waiter records its deadline; `grantLocked` drops the expired ones first, so they get no slot and do not count as waiting. `TestAnExpiredWaiterGetsNoSlot`.
3. `stop` runs under the lock and leaves the admission draining for good; a count that ends after it changes nothing. `TestStopAdmitsNothingMore`.
4. A bucket's time never goes back. `TestBucketClockGoingBackAddsNothing`.
5. `logDraining` logs outside the lock.
6. The fake-clock tests are parallel, and the four slow image tests have weights (measured locally).

## What to check

Whether each finding is closed, and whether the fixes broke anything: above all that the uncertain slots stay in time order, that a drain always ends once the count stays at zero, that dropping expired waiters cannot drop a live one or leave `acquire` wrong about its own, and that no slot is freed twice.

A P1 here must be a defect in the code as it stands, not a new preference. End with exactly one verdict: **READY**, **READY AFTER FIXES** or **NOT READY**.
