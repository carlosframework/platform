- **P1 — [continuity.go:448](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/replica-read-lock-1443/internal/lease/continuity.go:448): cancellation is not terminal.** After `syncOnce` cancels `life` and drains `done`, a scheduling delay can make both the retry timer and `sctx.Done()` ready. Selecting the timer retries with the cancelled `life`. Litestream’s already-initialized, no-new-pages sync can return nil without checking cancellation; selecting that result then returns success with the read transaction rolled back. Make cancellation terminal and check `sctx.Err()` before accepting success.
  **Invariant:** a successful start must never retain a read lock bound to an already-cancelled context.

- **P2, existing limitation — [continuity.go:427](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/replica-read-lock-1443/internal/lease/continuity.go:427): the timeout is cooperative, not a guaranteed return bound.** Joining `Sync` correctly prevents store closure racing it, but litestream’s `execMu.Lock()` and filesystem operations are not cancellable. A monitor holding that mutex uses its own context, which `abandon()` does not cancel. The previous synchronous implementation had this limitation too. Preserve the join; address bounded shutdown separately.
  **Invariant:** requesting cancellation does not establish a bounded completion time.

- **P2, planned upgrade follow-up — [lease.go:965](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/replica-read-lock-1443/internal/lease/lease.go:965): later caller-context syncs can replace the protected lock.** Both `SyncAndWait` implementations can enter litestream’s checkpoint, whose `execCheckpoint` reacquires `db.rtx` using the caller context. This reaches live replicators through `rootfs_service.go:352` and `seedplace.go:633`; subsequent cancellation can recreate the unpinned window. Include these in the 0.5.18 upgrade verification. `Held.Checkpoint` closes its temporary store before its deferred cancellation, so it does **not** leave a live replicator exposed after a successful return.
  **Invariant:** every replacement read lock must survive the operation that acquires it.

Outside the P1 edge case, first-attempt and retry success preserve `life` in both continuity modes. Failure cancellation introduces no additional close operation; every return waits for the explicit `Sync` call to finish. The retained context has no timer or parent cancellation registration, and transaction rollback releases its normal waiter. I found no material permanent context leak.

The test exercises the actual WAL-autocheckpoint/restore failure mechanism. However, the requested three-run command failed **before compilation** because Go could not create its temporary build directory in the read-only sandbox. Old-code failure, new-code success, and CI repeatability remain unverified here. It also does not cover the cancellation/retry edge above.

The envelope change introduces no new root-controlled path, input, read authority, or weakened path validation.

VERDICT: NOT READY  
CENSUS internal/lease: APPROVE