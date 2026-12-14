Review: Task 8, round 3 of 3  
Commit: `0ccaa267de66e05804fddd7e59d989990669f6d7`  
Read-only review. No builds, tests, or edits performed.

1. **P2 — The guard permits bypassing the worker’s facts and release authority.**

   **Evidence:** `internal/edge/imageworker_test.go:58` permits empty `imageWorker` literals anywhere. Line 63 counts only assignments whose left side is a field selector. Line 71 counts only direct calls spelled `release` inside `runImageJob`; line 84 checks their argument spelling, not ownership.

   **Failure scenario:** Inserting `*w = imageWorker{}` immediately before the existing `release(w.gone())` passes every guard rule: the literal has no elements, the assignment is not a selector, and the release still spells `w.gone()`. This clears `mayRun`, so an unproven worker becomes proven. Independently, adding `r := release; r(true)` also escapes the guard while retaining the existing approved call. These are guard-coverage defects established by inspection, not paths present in the production implementation.

   **Concrete fix:** Guard the worker’s identity and the release callback’s uses: reject whole-worker replacement, rebinding or shadowing after construction, and callback aliasing or forwarding outside the approved release site. Add negative fixtures for whole-value reset and an aliased release.

   **Fault family:** Admission slots require affirmative worker-exit proof; the guard must preserve ownership of that proof.

Both round-two findings are closed in the current production code. `imageworker.go:44` records the dial attempt before calling the helper, with no error-based exemption. Lines 60–62 accept EOF/reset only within the established exit deadline, and `imagehelper.go:205` uses that same proof for reply completion.

The rewrite does not reopen the round-one cancellation, panic-settlement, trailing-byte or reservation-ordering findings. No P1 or P3 findings. Apply the P2 fix without another review round.

**READY AFTER FIXES**