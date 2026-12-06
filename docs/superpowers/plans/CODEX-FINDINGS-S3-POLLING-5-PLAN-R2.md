Round 1 findings:

- **R1-1 P1 — Resolved:** Task 5 clones the planning slice and reloads registry rows before live replay.
- **R1-2 P1 — Resolved:** Task 4 preserves `instanceOverlayLoader` through a wrapper.
- **R1-3 P1 — Resolved:** The purge callback and `ImportJournals` signatures match the code.
- **R1-4 P1 — Resolved:** Tasks 1 and 7 explicitly update the conflicting assertions.
- **R1-5 P2 — Resolved:** Confirmation now re-resolves and acts in the same pass.
- **R1-6 P2 — Resolved:** The plan adds counting support, a `TopLister` adapter and a positive cold-build pin.
- **R1-7 P2 — Resolved:** Converged and purge-eligible fixtures are separate.
- **R1-8 P2 — Resolved:** The missing overlay and canary behavior cases are explicit.

New findings, ranked by severity:

1. **P1 — Task 2: complete the helper migration in existing tests.**

   [Plan:79](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/docs/superpowers/plans/2026-12-01-s3-polling-5-tier1.md:79) replaces `listEvidence` with `evidence`, but [jobs_test.go:49](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/console/jobs_test.go:49) still names `listEvidence`. The guard explicitly fails when a named function disappears at [jobs_test.go:522](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/console/jobs_test.go:522). Moving `isTrashMarkerKey` also leaves its existing test caller at [settle_test.go:85](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/console/settle_test.go:85).

   **Failure:** implementing the replacements as written breaks the job guard; removing the old marker helper without migrating its caller also prevents console tests from compiling.

   **Fix:** add both test files to Task 2. Update the inventory to `evidence`, include `settleSweep`’s new failure logging, and migrate the marker-helper assertion or retain a forwarding wrapper. Run `TestPassFailureLogsAlsoFailTheJob` alongside the evidence tests.

   **Fault family:** helper migration and guard-test integration.

2. **P1 — Tasks 2–3: the proposed aggregate request pins exclude required live reads.**

   [Plan:81](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/docs/superpowers/plans/2026-12-01-s3-polling-5-tier1.md:81) requires two marker GETs for three rows, including a restoring row that is settled. However, settlement calls `settleApp`, which reads that restoring row’s marker at [settle.go:100](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/console/settle.go:100). Two prechecks plus that settlement require at least three marker GETs.

   Similarly, [plan:98](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/docs/superpowers/plans/2026-12-01-s3-polling-5-tier1.md:98) specifies zero live GETs for the trash-sweep fixture. `recordWalkStore` refreshes the view at [recordview.go:41](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/console/recordview.go:41), and an expired nominee receives a live marker read at [lifetimes_purge.go:200](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/console/lifetimes_purge.go:200).

   **Failure:** whole-operation counters fail these assertions even when the implementation preserves every required safety read.

   **Fix:** distinguish precheck requests from settlement requests. Scope the trash nomination’s zero-request assertion to enumeration over the returned snapshot store; separately count refresh and live purge checks. Preserve the under-lock reads.

   **Fault family:** request-budget assertions crossing measurement boundaries.

3. **P2 — Tasks 1 and 4: correct the agent wiring file paths.**

   [Plan:41](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/docs/superpowers/plans/2026-12-01-s3-polling-5-tier1.md:41) places the agent’s meter startup in `agent.go`; it is actually at [logloops.go:25](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/host/logloops.go:25). [Plan:108](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/docs/superpowers/plans/2026-12-01-s3-polling-5-tier1.md:108) places `syncExecLocked` there too; its shared option assembly is at [configbeforewake.go:231](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/host/configbeforewake.go:231).

   **Failure scenario:** a worker restricted to the listed files cannot modify the named wiring points; wiring only the `agent.go` caller can omit wake passes.

   **Fix:** include `logloops.go` and `configbeforewake.go`, and attach the shared overlay index where both `SyncExec` variants receive their options.

   **Fault family:** implementation-location accuracy.

P3: none. Static review only; no files changed or tests run. The checkout differs from the brief’s named commit only by the added review brief.

**NOT READY**