Reviewer: Astra (codex exec -m gpt-6-astra, effort high, read-only), brief CODEX-REVIEW-BRIEF-INTERACTIVE-PASSKEY-TASK1.md, code commit 941db89fd. Final answer verbatim below.

No P1 findings.

1. **P2 — Pruning depends on starting another step-up.** The cleanup in [stepup_attempts.go:139](/home/paulca/.cache/platform-passkey-gate/internal/console/stepup_attempts.go:139) runs only in `StartStepUpAttempt`. Sign-in adds gestures independently, while [PurgeExpired:3188](/home/paulca/.cache/platform-passkey-gate/internal/console/store.go:3188) omits both new tables. Repeated sign-ins without subsequent step-ups retain old gestures indefinitely.
   **Fix:** Add both tables to the existing housekeeping path and test pruning without starting another attempt.
   **Invariant:** §7.4.1 requires attempts and gestures older than a day to be pruned by the existing sweep.

2. **P2 — The replay-binding guard bypasses the callback and replay.** [stepup_attempts_test.go:655](/home/paulca/.cache/platform-passkey-gate/internal/console/stepup_attempts_test.go:655) constructs the context directly. Removing the binding attachment at [stepup.go:596](/home/paulca/.cache/platform-passkey-gate/internal/console/stepup.go:596) would leave this test passing; the other bound-attempt tests inspect stored metadata rather than the receiving handler’s context.
   **Fix:** Complete a bound attempt through the real callback into a test handler, asserting `stepUpReplay`, the state hash, and the approval/stage binding.
   **Invariant:** The replay must carry the identity and binding of exactly the redeemed attempt; the guard must exercise that path.

Targeted tests could not run: the sandbox blocked Go’s `go.mod` update and, with `-mod=readonly`, creation of its build directory. No files changed.

**READY AFTER FIXES**