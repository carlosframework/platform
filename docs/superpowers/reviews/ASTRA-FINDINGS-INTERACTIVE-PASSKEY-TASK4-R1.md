Reviewer: Astra (codex exec -m gpt-6-astra, effort high, read-only), brief CODEX-REVIEW-BRIEF-INTERACTIVE-PASSKEY-TASK4.md, commits 571538cd7 f084dad68. Round 1. Final answer verbatim below.

1. **P1 — Existing approvals can prevent trash after enabling claim mode.**  
   [sessionapprovals.go:634](/home/paulca/.cache/platform-passkey-gate/internal/console/sessionapprovals.go:634) unconditionally cancels approvals inside the trash transaction, but [store_gate.go:273](/home/paulca/.cache/platform-passkey-gate/internal/console/store_gate.go:273) refuses every approval update. Reopening an existing database with claim mode enabled can retain unexpired approvals; startup cancellation explicitly skips gated stores at [sessionapprovals.go:596](/home/paulca/.cache/platform-passkey-gate/internal/console/sessionapprovals.go:596).

   **Failure:** create an approval, restart with claim mode enabled, then trash its app before expiry. Cancellation raises `claim: app write not permitted`, rolling back the trash. I reproduced this with the reviewed SQL and refusal trigger in SQLite memory; `deleted_at` remained zero.

   **Fix:** cancel pre-existing live approvals during trusted startup before arming the refusal gate, and test reopening a populated database followed by trash and purge. Preserve the required refusal of ordinary approval writes.  
   **Invariant:** persisted approvals must not obstruct app lifecycle operations after a console mode change.

2. **P2 — The sweep expiry assertion passes without sweep expiry working.**  
   [sessionapprovals_test.go:594](/home/paulca/.cache/platform-passkey-gate/internal/console/sessionapprovals_test.go:594) creates the lapsed row before creating current rows. Those later creations call `expireLapsedApprovalsTx`, so the lapsed row is already `expired` before `SweepInteractive` runs. Removing expiry from `sweepApprovalsTx` would leave this assertion passing; I confirmed the pre-sweep state in memory.

   **Fix:** create all fixtures before their expiry, advance the supplied clock for the sweep, and assert the lapsed row is still pending immediately beforehand.  
   **Invariant:** the sweep independently expires outstanding approvals.

3. **P2 — Required concurrency scenarios lack tests.**  
   [sessionapprovals_test.go:230](/home/paulca/.cache/platform-passkey-gate/internal/console/sessionapprovals_test.go:230) covers approve versus approve. The cap tests at [line 264](/home/paulca/.cache/platform-passkey-gate/internal/console/sessionapprovals_test.go:264) and settings uniqueness test at [line 298](/home/paulca/.cache/platform-passkey-gate/internal/console/sessionapprovals_test.go:298) are sequential. There are no concurrent consume, approve/cancel/expire, or creation-cap tests.

   **Fix:** add synchronized competing calls, checking committed states and exact winner counts. Include creation across different app-name locks for the requester-wide cap.  
   **Invariant:** concurrent operations cannot double-consume an approval, revive a terminal state, or exceed pending caps.

Reviewed Tasks 3–4 at the requested commit; no files changed. Targeted Go tests could not start because the toolchain attempted to update `go.mod` in the read-only sandbox. The SQLite reproductions do not replace those tests.

**NOT READY**