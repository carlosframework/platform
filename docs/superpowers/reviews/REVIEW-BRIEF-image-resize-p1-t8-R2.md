# Review brief: edge image resize plan 1, Task 8, round 2 of 3

Repo carlos/platform, branch `edge-image-resize-1`. Under review: the round 1 fixes, the tip commit "edge: fix the Task 8 round 1 review findings" (`git show HEAD`), over de6ee7b6f.

Round history: round 1, Astra NOT READY (one P1, five P2s, `REVIEW-FINDINGS-image-resize-p1-t8-astra-R1.md`). Authorities, severity, output format and the "Fixed: do not re-argue" list are those of `REVIEW-BRIEF-image-resize-p1-t8-R1.md`.

Read only: do not build, test or edit anything.

## How each round 1 finding was answered

1. (P1) `neverConnected`: only a dial whose `connect` failed, or that was refused before it, releases as proven. `TestHelperUncertainDialIsUnproven`.
2. One exit deadline per job (`imageConn.exitDeadline`); `requireImageEnd` checks the context after replacing a deadline and again after the end. `TestHelperCancelledBeforeTheEndIsNotResized`, `TestNoEOFReportsUnproven`.
3. One deferred settlement installed before anything is acquired, and a deferred abort of the reservation. `TestHelperPanicSettlesEverything`.
4. Bodyless replies go through `requireImageEnd` too. `TestHelperBytesAfterABodylessReplyAbort`.
5. The exit tests cancel from the worker, once it has read the request; only the stall test uses the job's timeout, at 2 s.
6. The reservation is sampled before each read of the connection; free-space samples count reservation attempts.

## What to check

Whether each finding is closed, and whether the fixes broke anything: above all the order of deadlines set by the hook, `requireImageEnd` and `awaitExit`; the deferred settlement's order against the source reader and the close; and whether any connect error that carries an errno can follow a connection that was made.

A P1 here must be a defect in the code as it stands, not a new preference. End with exactly one verdict: **READY**, **READY AFTER FIXES** or **NOT READY**.
