No P1 findings. Two P2 fixes and one P3 follow-up:

1. **P2 — The startup check can block usage requests beyond their deadline.**  
   [usagefrom.go:191](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/internal/console/usagefrom.go:191) passes the worker’s lifetime context into `usageFromCheck`, which holds `usageFromMu` during store operations at [usagefrom.go:99](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/internal/console/usagefrom.go:99). If the startup GET stalls, subsequent requests wait on that mutex even after their 15-second context expires. The AWS transport’s inactivity limits do not provide a whole-operation deadline.

   **Fix:** Bound each startup attempt with a timeout and make waiting for the shared check respect request cancellation. Test a blocked startup read and a request whose deadline expires while waiting.  
   **Fault family:** Bounded network operations and cancellation.

2. **P2 — Usage aggregation silently overflows `int64`.**  
   [apiusage.go:335](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/internal/console/apiusage.go:335) uses unchecked addition when combining a host’s counts across objects. [apiusage.go:244](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/internal/console/apiusage.go:244) also adds hosts into totals without checking overflow. Two valid counters of `4611686018427387904` bytes produce `-9223372036854775808`, returned as a successful, memoised answer. This can affect either one host across dates or the total across different hosts.

   **Fix:** Check additions for all counter fields and response totals. Return aggregation failures through `InstanceUsageRead` so they produce a failed job and 503. Add boundary tests for both aggregation levels.  
   **Fault family:** Numeric integrity of usage totals.

3. **P3 — The shared oversized-object log describes the wrong outcome.**  
   The new route reaches [usagedays.go:480](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/internal/console/usagedays.go:480), which says “sweep usage” and “skipped like an unreadable day.” For instance usage, the entire request fails with 503; nothing is skipped to produce a partial answer.

   **Fix:** Use wording that describes the object read failure without claiming a particular caller’s handling. Keep this on the follow-up list.  
   **Fault family:** Accurate operational diagnostics.

The five implementer concerns are ruled on as follows: declaring the job only while the switch is on is appropriate; F6 reasonably covers an `@from` store failure; the misleading log is P3 above; retaining an oversized settled object’s error for six hours follows the existing cache policy and continues to refuse the answer; and a client cancellation correctly records an unsuccessful request-driven read.

Static inspection found the tenant gate and history check before memo lookup, account/app/month isolation, real-body validation after prefetch, and the claim-worker reporting guard intact.

The targeted tests did **not run**: Go attempted to update `go.mod`, which the read-only workspace refused. No full suites ran and I edited no files. Apply the P2 fixes without reopening review, per the stopping rule.

**READY AFTER FIXES**