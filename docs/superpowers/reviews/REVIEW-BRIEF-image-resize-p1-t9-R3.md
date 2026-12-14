# Review brief: edge image resize plan 1, Task 9, round 3 of 3 (the last)

Repo carlos/platform, branch `edge-image-resize-1`. Under review: the commit "edge: one image admission per process (Task 9 round 2)" (the sha is in your prompt; `git show <sha>`), over 742ece772.

Round history: round 1, NOT READY (one P1, five P2s); round 2, NOT READY (round 1 all closed, one P1: replacing an admission while a granted job has not dialled). Round 2 was the second in the admission lifecycle family, so work stopped and Paul chose: **cut live replacement** (2026-12-14). Authorities, severity, output format and the "Fixed: do not re-argue" list are those of `REVIEW-BRIEF-image-resize-p1-t9-R1.md`, with Paul's choice added to that list.

Read only: do not build, test or edit anything.

## What changed

- `stop` and its context are gone: an admission lives as long as its process. The drain loop ends only when the drain does.
- The plan's Task 9 "Built" paragraph and Task 10 say a process makes one admission; `EnableImageResize` (Task 10, not built yet) refuses a second call before it makes one, tested by `TestImageResizeArmsOnce`.
- Tests end a drain by reporting no worker, not by stopping it.

## Known and bounded: not a finding

A restart hands over between two processes, and the old one may still start a worker for a job it had admitted after the new one's drain has ended. The helper socket's `MaxConnections` equals the slot count (spec §8, plan 2 Task 6), so systemd refuses the extra connection and that request is answered busy.

## What to check

Whether the round 2 finding is closed by the cut, whether anything still needs or assumes a stop, and whether the removal broke anything: the drain always ends once the count stays at zero, one loop at a time, and the tests still prove what they say.

A P1 here must be a defect in the code as it stands, not a new preference. End with exactly one verdict: **READY**, **READY AFTER FIXES** or **NOT READY**.
