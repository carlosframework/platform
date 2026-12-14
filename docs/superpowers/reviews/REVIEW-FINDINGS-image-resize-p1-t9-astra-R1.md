Review: Task 9, round 1  
Commit: `13b6b2dc99c6143a06160eb08284583ed35b5b7d`

Read-only review. No builds, tests, or edits performed.

1. **P1 — The drain can free a slot before its full poll interval has elapsed.**

   **Evidence:** `internal/edge/imageadmit.go:284` starts the timer before the uncertain-slot snapshot at line 288. Subsequent iterations likewise reset the timer at line 298 before taking the next snapshot. `drainedOnce` frees every covered slot at lines 322–325.

   **Failure scenario:** A starts draining. After creating the timer, the drain goroutine is delayed until nearly 500 ms have passed. Meanwhile, B releases unproven. The eventual snapshot includes B, although B became uncertain only moments before the timer expires. A zero count then frees B’s slot while its connection may still be awaiting worker activation—the exact case the full-interval rule protects against.

   **Fix:** Snapshot the covered slots before starting each interval, or record uncertainty timestamps and require each released slot to have aged a full interval before the count began. Add a deterministic witness for a delay between timer creation and snapshot acquisition.

   **Fault family:** Helper-exit proof and safe slot reuse.

2. **P2 — An expired waiter can receive a new grant.**

   **Evidence:** `internal/edge/imageadmit.go:68` stores no waiter deadline. `grantLocked` grants without checking expiry at lines 201–205. After the timeout fires, `acquire` still returns success if it discovers a grant at lines 131–137.

   **Failure scenario:** A request’s two-second timer expires, but its goroutine has not yet removed itself. A release or completed drain grants it a slot after that deadline. It returns success, contrary to Task 9’s maximum wait and its requirement that a surviving waiter be served within its original two seconds. `TestBusyAfterTwoSeconds` does not exercise this ordering.

   **Fix:** Record the waiter’s enqueue deadline and exclude expired waiters during grants. Preserve grants made before the deadline when resolving the timer race. Add a witness where timeout precedes a delayed grant.

   **Fault family:** Bounded queue residence.

3. **P2 — A successful count can reopen admission after `stop()` returns.**

   **Evidence:** `internal/edge/imageadmit.go:90` makes `stop` only a context cancellation. The loop checks cancellation before counting at lines 290–295, but `drainedOnce` does not check it before clearing `draining` and granting waiters at lines 329–330.

   **Failure scenario:** A count obtains zero and is delayed before acquiring the admission mutex. The arm is stopped. The count subsequently acquires the mutex, ends the drain, and grants queued requests. This contradicts the Built paragraph’s promise that stopping ends the loop without ending the drain.

   **Fix:** Serialize stopping with reconciliation under the admission mutex and prevent a stopped drain from applying a late result or granting waiters. Add a controlled count/stop race test.

   **Fault family:** Admission lifecycle and shutdown ordering.

4. **P2 — A backward clock movement creates extra bucket tokens.**

   **Evidence:** `internal/edge/imageadmit.go:249` clamps negative elapsed time, but line 250 nevertheless moves the bucket timestamp backward.

   **Failure scenario:** Empty an unsigned bucket at T. An attempt at T−1 s receives no token but resets its timestamp. Returning to T adds two tokens, despite no progress beyond the previously accounted time. The bucket tests cover only forward movement.

   **Fix:** Keep the bucket timestamp unchanged when the clock moves backward. Test backward movement followed by recovery to the previous timestamp.

   **Fault family:** Rate-limit accounting.

5. **P2 — Drain logging performs potentially blocking I/O under the admission mutex.**

   **Evidence:** `internal/edge/imageadmit.go:313–318` holds `a.mu` through `log.Printf`.

   **Failure scenario:** A blocked log writer or contention on the global logger holds up all acquisitions, releases, and waiter removals. Even requests that should immediately receive busy cannot finish. This violates the brief’s explicit prohibition on blocking work under the lock.

   **Fix:** Capture the diagnostic values and update the log-throttle timestamp under the mutex, then unlock before logging.

   **Fault family:** Admission-lock progress.

6. **P2 — The new tests omit required scheduling controls.**

   **Evidence:** The synctest tests beginning at `internal/edge/imageadmit_test.go:104` do not call `t.Parallel()`, despite the Global Constraints requiring it for these tests. `TestJobHandsExitProofToAdmission` waits for the real exit grace and additional drain polls at lines 540–550, but has no entry in `.amadan/test-weights.tsv`.

   **Failure scenario:** The fake-clock tests run serially unnecessarily, and the multi-second integration test reaches CI’s weighted shards without its required scheduling weight.

   **Fix:** Mark the eligible outer tests parallel and add the integration test’s weight using CI timing.

   **Fault family:** CI test scheduling.

**NOT READY**