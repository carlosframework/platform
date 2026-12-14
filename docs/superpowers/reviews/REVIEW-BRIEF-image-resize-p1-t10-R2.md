# Review brief: edge image resize plan 1, Task 10, round 2 of 3

Repo carlos/platform, branch `edge-image-resize-1`. Under review: the round 1 fixes, the commit "edge: fix the Task 10 round 1 review findings" (the sha is in your prompt; `git show <sha>`), over 7750e4834.

Round history: round 1, Astra NOT READY (four P1s, two P2s, `REVIEW-FINDINGS-image-resize-p1-t10-astra-R1.md`). Authorities, severity, output format and the "Fixed: do not re-argue" list are those of `REVIEW-BRIEF-image-resize-p1-t10-R1.md`.

Read only: do not build, test or edit anything.

## How each round 1 finding was answered

1. (P1) A source fill's request carries the fill's deadline as its client's end too, so at the deadline the upstream is cancelled even before its headers. Asset fills are unchanged. `TestStalledSourceEndsAtTheDeadline` (cancellation, both flights, the rate slot).
2. (P1) `ServeHTTP`'s guard sequence, the cool-down and the static site's case included, is now `guardServed` in `guard.go`, run for the URL's path and then for the source's. `guardImageSource` is gone. `TestCoolDownRefusesAResizeOfAProbePath`, cold and warm, in the default mode.
3. (P1) `imageSourcePath` gives the source inside any image URL, and the shared checks use it wherever they run, so the hub judges it for a tunnelled route: `guardServed` and `edgeRulesAdmit` (both paths), `rateAdmit` (the source's path alone). `TestTunnelledResizeMeetsTheHubsPathGates`. A search for other places that judge by path found one more, the demo traffic path's own copy of the guard sequence (`demo_traffic.go`); it now calls `guardServed` too. `TestDemoGuardSeesTheSourcePath`.
4. (P1) The hook moved to right after `admitGate`, ahead of the hold and upgrade branches. `TestImagePathsNeverReachTheAppWhenArmed`, `TestHeldImagePathsNeverReachTheAppWhenArmed`.
5. A 5xx or 429 is a failure, not an unstorable response (`assetPassingStatus`), and `ErrTooLarge` from Commit is unstorable, for the source and for the variant. `TestSourceFailureIsBusy`, `TestSourceNotCacheableTable`.
6. `newGatedImgScene` opens its gate and joins the requests in a cleanup that runs before the servers close.

Also: CI found the two 503 bodies built with `http.StatusText`, which `TestEvery503GoesThroughUnavailable` forbids. Both now say "temporarily busy", as the edge's other 503s do.

## What to check

Whether each finding is closed, and whether the fixes broke anything:

- any other place that judges a request by its path, on this box or one in front of it, that a resize still gets round;
- for a request that is **not** a resize, that the guard, the rate limit, the edge rules and the order of the branches in `ServeHTTP` behave exactly as before;
- what the hook's new position now runs ahead of, and whether any of it should still come first;
- that `imageSourcePath` and the handler's own parsing cannot disagree in a way that lets a path through;
- that no asset fill changed, except for which error it returns.

A P1 here must be a defect in the code as it stands, not a new preference. End with exactly one verdict: **READY**, **READY AFTER FIXES** or **NOT READY**.
