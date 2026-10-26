1. **P1 — An initial mode-read failure permanently skips the startup tripwire.** Task 8, spec §4.  
   [hostsused.go:139](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/console/hostsused.go:139) schedules the tripwire only when the initial read returns `active`. If that read fails, a later request reloads the mode through [hostsused.go:361](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/console/hostsused.go:361), but never runs the scan.

   **Failure scenario:** a restore leaves an uncovered record; the startup mode GET fails transiently; the next request reads `active` successfully and creates resume without any tripwire or retry.  
   **Fix:** retry the complete startup check, including failed mode reads, until it finishes. Add a failure-injection witness through `LoadHostsMode` and a real create request.  
   **Fault family:** startup verification must finish before the console trusts an active history.

2. **P1 — Creates remain enabled while an incomplete tripwire retries.** Task 8, brief check 4.  
   [hostsused.go:147](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/console/hostsused.go:147) starts a background retry after a scan error but retains cached `active`. Admission at [hostsused.go:365](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/console/hostsused.go:365) has no pending-check gate. Startup itself has a 20-second deadline at [main.go:563](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/cmd/console/main.go:563).

   **Failure scenario:** listing or reading restored records times out before reaching an uncovered data record. The console serves creates and enables nearest-region while the retry remains unfinished, although completing the scan would invalidate the history and refuse those creates.  
   **Fix:** track startup verification separately from persisted mode; temporarily refuse data-kind creates and disable nearest-region until verification finishes. Store errors should remain retryable without themselves invalidating history. Test requests while a retry is blocked.  
   **Fault family:** startup verification must finish before the console trusts an active history.

3. **P1 — Operator invalidation acknowledges success before it is durable.** Task 8, spec §4 restores and brief check 2.  
   On a failed mode write, [hostsused.go:217](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/console/hostsused.go:217) latches invalidation only in memory, schedules persistence, and returns nil. The operator handler consequently returns HTTP 200 at [hostsused_tripwire.go:150](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/console/hostsused_tripwire.go:150).

   **Failure scenario:** after a restore drops marks for deleted records whose data remains, the operator invalidates successfully, but the PUT failed. A restart before persistence reloads `active`. No surviving uncovered record exists for the tripwire to detect, so creates resume without re-inventory.  
   **Fix:** preserve the immediate refusal latch, but acknowledge operator success only after invalidation is durable. Return a retryable failure otherwise and permit retrying persistence. Test with a failed PUT and a genuinely new server instance.  
   **Fault family:** acknowledged invalidation must survive restart until re-inventory completes.

No files changed; GOCACHE remained unset. Targeted tests were attempted but could not start because the read-only sandbox prevented Go from creating its temporary build directory.

**NOT READY**