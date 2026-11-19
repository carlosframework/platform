Reviewed commit `1e880e094aaed9b8915b1ad85af8a88bbccc2ede` against local `origin/main` (`365a79ca0e60561a38eb31348ea159d1643f7d3c`). No P1 findings. Two P2 findings follow; neither requires redesigning the production wrapper.

1. **P2 — The regression test can pass without the pipe-closing fix.**  
   [internal/lease/teardown_linux_test.go:200](/home/paulca/amadan.net/carlos/platform-flake-lease/internal/lease/teardown_linux_test.go:200)

   Receiving `context.Canceled` proves the uploader stopped, but does not prove the encoder reached its blocked body write. After the header is consumed, the encoder can be descheduled before entering `writeLTXFromDB`. The test then calls `Abandon`, which closes the database and cancels the store context. When the encoder resumes, its context check at Litestream v0.5.14 `db.go:2072`, or database read at `db.go:2099`, can fail and release the WAL without `pipeClosingClient`. The descriptor assertion then passes with the production fix removed.

   **Fault family:** regression-test causality—cleanup must demonstrate the wrapper’s effect.  
   **Fix:** Capture the original snapshot pipe and assert, with bounded synchronization and without draining it, that it is closed before calling `Abandon`; retain the teardown descriptor checks.

2. **P2 — The immediate database/SHM assertion assumes synchronous SQLite cleanup that the fixture does not guarantee.**  
   [internal/lease/teardown_linux_test.go:65](/home/paulca/amadan.net/carlos/platform-flake-lease/internal/lease/teardown_linux_test.go:65)

   If the DB monitor initializes the database before the explicit sync, Litestream’s long-running read transaction inherits `db.ctx` (`db.go:1039`, `1132`, `2706`). `DB.Close` cancels that context, allowing `database/sql.Tx.awaitDone` to start rollback asynchronously. That goroutine marks the transaction done before finishing rollback. Litestream’s explicit rollback can consequently receive the ignored `ErrTxDone` and continue to `sql.DB.Close`.

   Go’s `sql.DB.Close` closes idle connections; it does not join this checked-out transaction’s rollback (`database/sql/sql.go:926`, `2209`, `2326`). Its SQLite connection can therefore retain database and SHM descriptors briefly after teardown returns. This is another possible transient descriptor lifetime, beyond the snapshot WAL. I established this interleaving from source; I could not reproduce it in this read-only session.

   **Fault family:** teardown-test synchronization—an asynchronous close is treated as a permanent leak.  
   **Fix:** Use a bounded descriptor-drain check for all three paths, retaining the immediate second-call assertion, or explicitly synchronize transaction cleanup before the immediate check.

The remaining checks support the production change:

- **Root cause:** Both described WAL failure paths match the pinned v0.5.14 source. `Snapshot` leaves the reader unclosed, and the S3 uploader rejects an already-cancelled context before reading the body.
- **Wrapper safety:** S3 and `lsfile` finish consuming successful writes before returning. Closing afterward is safe. The generation client, fence gate, and compactor already tolerate repeated pipe closes.
- **Interfaces and restores:** I found no required optional interface or concrete-client assertion lost on the store path. Restore constructs a separate replica; hiding `ReplicaClientV3` here does not affect it.
- **v0.5.18 qualification:** Its cached source also adds a deferred reader close in `DB.Snapshot` (`db.go:3065`) and returns a `snapshotReadCloser`. This wrapper’s exact `*io.PipeReader` assertion no longer matches that snapshot reader, but upstream performs the cleanup. The wrapper remains harmless; the brief’s shutdown-order argument alone does not describe the full upgrade behavior.
- **Census:** **Approve the `internal/lease` envelope re-pin.** The wrapper adds no root read, path selection, or authority bypass. I independently recomputed the envelope as `1af3b69b91061e6f593bc4df2756308fb4befed1fba5b4b41adff42254426a81`, matching the overlay.

`git diff --check` passed. The targeted test command stopped before compilation because Go attempted to update `go.mod` on the read-only filesystem. No full suites ran and no files were edited.

**READY AFTER FIXES**