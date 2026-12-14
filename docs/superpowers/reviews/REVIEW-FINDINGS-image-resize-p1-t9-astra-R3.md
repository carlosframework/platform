Review: Task 9, round 3 of 3  
Commit: `b0c24e64489fb8f89d57297b4067a3fd15336562`

No P1, P2 or P3 findings.

The round 2 admission-lifecycle finding is closed by Paul’s chosen cut. The admission no longer exposes `stop` or carries a cancellation context (`internal/edge/imageadmit.go:48`). The plan explicitly prohibits replacement and requires Task 10 to reject repeat arming before constructing another admission (`docs/superpowers/plans/2026-11-10-edge-image-resize-plan-1-edge.md:399`, `:430`). That enforcement remains future work, as the brief allows. No existing admission caller still requires `stop`.

The drain retains one counting loop: an unproven release starts it only when setting `draining` under the mutex (`internal/edge/imageadmit.go:174`). Counts run outside the mutex with a five-second context deadline. Zero frees only sufficiently old uncertain slots; remaining uncertainty keeps polling. Clearing `draining` and granting waiters happen under the same mutex, after which that loop returns (`internal/edge/imageadmit.go:300`, `:314`).

The revised test cleanup reports zero workers and clears count errors (`internal/edge/imageadmit_test.go:48`). The existing assertions still cover uncertainty arising during or immediately before a count, recovery after zero, and actual worker-exit proof reaching admission (`:494`, `:523`, `:613`). Removing the stop-specific test matches the removed capability.

Read-only review. No builds, tests or edits performed.

**READY**