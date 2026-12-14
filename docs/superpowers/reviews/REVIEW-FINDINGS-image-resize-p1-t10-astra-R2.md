Astra review — Task 10, round 2
Commit: `919a8afdd4cd6cf52087c1d9dee317f4f508b6f1`

Read-only inspection. No builds, tests or edits performed.

No P1 findings. The round 1 implementation and cleanup findings are addressed.

1. **P2 — The deadline regression test races backend startup and the successful retry against 200 ms.**

   **Evidence:** `internal/edge/image_local_test.go:433` sets a real 200 ms fill deadline. The cancellation observer is installed only after the backend receives the request (`:438–443`), but the test unconditionally requires that observer to fire (`:455`). The subsequent request must succeed under the same short deadline (`:463`).

   **Failure scenario:** On a loaded CI worker, the deadline can expire before the request reaches the backend. The implementation correctly returns busy and releases its resources, but `left` never becomes true, so the test fails. The healthy retry can also exceed 200 ms and fail independently of the regression being tested.

   **Fix:** Use the existing `holdFillDeadlines` seam (`internal/edge/asset_e2e_test.go:896`). Signal when the backend has installed its cancellation observer, wait for that signal, then expire the fill explicitly. Leave the subsequent successful fill unexpired. Retain the outer timeout as a hang detector.

   **Fault family:** Deadline tests must establish the state under test before triggering cancellation; scheduler speed must not determine correctness.

READY AFTER FIXES