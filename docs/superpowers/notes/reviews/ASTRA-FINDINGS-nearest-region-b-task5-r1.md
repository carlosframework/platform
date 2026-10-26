Reviewed `cfe8573a5d48a2733c44055aa5c7e6ccd398d451`, Task 5, round 1 of 3.

1. **P1 — Detached seed/import work escapes the drain (§3a.2).**  
   The create admission ends at handler return in [apiinstances.go:1713](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/console/apiinstances.go:1713), but `createFrom` launches a detached copy at [apiinstanceseed.go:244](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/console/apiinstanceseed.go:244). That copy subsequently uploads data and publishes the seed. Import uploads also continue asynchronously at [apiinstanceimport.go:460](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/console/apiinstanceimport.go:460). Status reads only `Move`, ignoring `Seed`, at [hostsused_window.go:110](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/console/hostsused_window.go:110).

   **Failure:** pause a seed copy after its 202 response, then open the window. With its allocation committed and no move present, every drain count can be zero while the copy can still upload a snapshot and publish it. The operator can start scanning before admitted work finishes.

   **Fix:** retain accounting through detached workers’ last writes and include unfinished seed/import state across requests and restarts. Add blocked-copy and blocked-upload witnesses through the real doors. **Fault family:** drain completeness—zero must mean no admitted creation or movement remains.

2. **P1 — An ambiguous mode write preserves a permissive cache (§3a, mode transitions).**  
   [hostsused.go:125](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/console/hostsused.go:125) clears cached state only for `ErrCASConflict`. Other errors retain the previous mode. The S3 adapter propagates transport errors without establishing whether the write landed at [store.go:992](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/release/store.go:992).

   **Failure:** `begin` successfully stores `activating`, but its response is lost or the request times out. The console retains `incomplete`, continues admitting creates and moves, and reports the cached mode until another transition or restart.

   **Fix:** invalidate the cached state and ETag on every uncertain write failure; refuse admissions until a successful reread resolves the mode. Test a store that commits the write and then returns a timeout. **Fault family:** persisted/process mode agreement under ambiguous writes.

3. **P2 — `begin` performs the status-only record scan (Task 5 request budget).**  
   After committing `activating`, [hostsused_window.go:187](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/console/hostsused_window.go:187) calls `writeHostsStatus`, which invokes `unfinishedMoves` at [hostsused_window.go:80](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/console/hostsused_window.go:80).

   **Failure:** opening maintenance performs an `apps/` listing and a GET per record. A failed record read returns 502 even though the window opened successfully; retrying then returns C2.

   **Fix:** return the transition result directly from `begin`/`cancel`; reserve the drain scan for `status`. **Fault family:** transition response reliability and status-only scan budget.

No files changed. Formatting and diff checks passed. Targeted tests could not start because the read-only sandbox blocked Go’s work-directory creation. `GOCACHE` remained unset; no full suites ran.

**NOT READY**