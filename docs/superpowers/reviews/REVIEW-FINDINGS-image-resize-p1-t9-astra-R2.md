Review: Task 9, round 2 of 3  
Commit: `75a0ee4a942ae04b467d3d6757bc18c3fd4564e0`

Read-only review. No builds, tests, or edits performed.

Round 1 findings:

- **P1, uncertainty interval — resolved.** Timestamps are recorded under the admission mutex; reconciliation checks their age against the count’s start (`internal/edge/imageadmit.go:195`, `:332`, `:345`).
- **P2, expired waiter grants — resolved.** `grantLocked` removes expired waiters before eligibility and allocation (`internal/edge/imageadmit.go:215`).
- **P2, late count reopening a stopped admission — resolved.** Stop and reconciliation serialize under the mutex, and reconciliation checks cancellation (`internal/edge/imageadmit.go:107`, `:342`). A separate replacement defect remains below.
- **P2, backward bucket clock — resolved.** The bucket timestamp advances only when time advances (`internal/edge/imageadmit.go:274`).
- **P2, logging under the mutex — resolved.** Logging follows the unlock (`internal/edge/imageadmit.go:366`).
- **P2, test scheduling — resolved.** Fake-clock tests now call `t.Parallel()`, and the four slow tests have scheduling weights. Their measured durations were not independently verified.

1. **P1 — Stopping an admission does not make its replacement safe while an already granted job has not started its worker.**

   **Evidence:** `internal/edge/imageadmit.go:104` claims that stopping permits a new admission to count every worker that can still run. However, `stop` only sets `draining` and cancels the counting context (`:107–111`); it neither waits for outstanding grants nor prevents their later use. A replacement starts with independent, empty accounting and an immediate count (`:95–100`), and a zero count opens it (`:345–353`). An admitted job starts its worker later, through `internal/edge/imagehelper.go:83` and `internal/edge/imageworker.go:43`, without consulting the stopped admission. The revised Built paragraph explicitly directs callers to stop before creating the replacement (`docs/superpowers/plans/2026-11-10-edge-image-resize-plan-1-edge.md:399`).

   **Failure scenario:** With one slot, request A acquires the old admission’s slot and pauses before calling `runImageJob`. The arm calls `old.stop()` and creates a replacement, following the documented contract. Its initial count correctly returns zero because A has not dialled. Request B acquires the replacement’s slot and starts its worker. A resumes and starts another worker using its still-valid grant. Two independent admissions have authorized concurrent jobs against the box’s single-slot budget. The new stop test covers subsequent acquisitions and late counts, but not an outstanding grant before its dial (`internal/edge/imageadmit_test.go:557`).

   **Concrete fix:** Prevent replacement while the predecessor has outstanding grants, including uncertain slots, with the refusal checked atomically with stopping further grants. Alternatively, retain one admission ledger across arm changes. Add a deterministic witness that pauses A after acquisition and before its dial, attempts replacement, and verifies that B cannot obtain independent capacity.

   **Fault family:** Admission lifecycle and shutdown ordering; the box’s slot budget must include every grant that can still start a worker.

No P2 or P3 findings.

This is the second round with a finding in the admission lifecycle fault family. Under stopping rule 2, pause implementation for Paul’s choice: gate replacement while grants remain, remove live replacement, or enforce the budget in one shared admission ledger with a guard test. The recommended cut is the replacement gate.

**NOT READY**