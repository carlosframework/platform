No P1 found. Two findings:

1. **P2 — Bound the holder lookup’s duration.** Task 3, [haforward.go:120](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b2/internal/activator/haforward.go:120).

   `ForwardTarget` passes the visitor’s context directly to `ReadLock`, before entering the activator’s bounded wake path. If the store accepts the connection but stalls its headers or body, the initiating request can wait indefinitely. Concurrent requests for that host join the same unfinished flight ([hacache.go:150](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b2/internal/activator/hacache.go:150)). The production HTTP server supplies no request deadline.

   **Fix:** give holder discovery an explicit timeout, covering the complete read. On timeout, cache nothing and release the flight. Add a stalled-read witness proving that the initiator and waiters return, and a subsequent lookup can proceed.

   **Fault family:** bounded request waiting during holder discovery.

2. **P3 — Keep the dead-holder amplification as a follow-up.** Task 3, [haforward.go:155](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b2/internal/activator/haforward.go:155).

   After a failed dial, the entry is dropped. The next request reads the unchanged, unexpired lease and attempts the same dead holder again: one GET plus up to two seconds dialing per sequential request.

   **Disposition:** this need not block merge. It follows the agreed invalidation rules, preserves single-writer safety, and ends when the lease expires or the holder leaves view. A later bounded suspect/backoff state could reduce repeated work while preserving lease fencing.

   **Fault family:** request and storage amplification during holder failure.

Source inspection found no additional production wiring gap, onward-forward path, or duplicate per-request processing on the forwarding box. The tests contain meaningful witnesses for those claims, including `SplitBackend` discovery.

Targeted tests could not start: the read-only sandbox rejected creation of Go’s work directory. `git diff --check` passed. No files were edited; no subagents or full suites were run. Census remains the separately scheduled step.

READY AFTER FIXES