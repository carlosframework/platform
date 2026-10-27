No P1 found in `42f9f091..7305110c`. One P2 needs fixing before merge.

1. **P2 — SDK retries exceed the describe budget.**  
   [hatakeover.go:39](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/internal/host/hatakeover.go:39) constructs the EC2 client with its default retry policy. [DescribeInstance:159](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/internal/termfence/fence.go:159) overrides only the region. The pinned SDK defaults to [three attempts](/home/paulca/go/pkg/mod/github.com/aws/aws-sdk-go-v2@v1.44.0/aws/retry/standard.go:27), including retries for HTTP 503 and `RequestLimitExceeded`.

   **Failure scenario:** a throttled describe can send three requests before the confirmer caches its error for ten seconds. Concurrent callers share that operation, but its internal retries bypass the stated request budget. The single log entry also understates requests made.

   **Fix:** disable SDK retries on this takeover client, preserving the method-value wrapper. Add a transport-level test returning a retryable error: assert one HTTP request, no additional request during the negative-cache interval, then one after expiry.

   **Fault family:** termination-confirmation request budget and observability.

2. **P3 — Existing timing prose contradicts N-HA9.**  
   [Spec:78](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/docs/superpowers/specs/2026-10-26-region-ha-without-claims-design.md:78) still promises immediate takeover; [spec:436](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/docs/superpowers/specs/2026-10-26-region-ha-without-claims-design.md:436) says expiry matters only for same-box recovery.

   **Failure scenario:** an operator reads those passages and expects recovery before expiry. **Fix:** mark N-HA3’s timing superseded and update §9.7 for cross-box expiry. **Fault family:** documented takeover contract. Remains a follow-up, as already classified in the ledger.

3. **P3 — Leader cancellation lacks its deferred regression test.**  
   [confirm_test.go:281](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/internal/termfence/confirm_test.go:281) tests cancellation of a waiting caller, not the caller performing the describe.

   **Failure scenario:** a future change could mishandle the leader’s cancellation without this test detecting it. I found no present implementation failure. **Fix:** deterministically cancel the leader, verify remaining waiters receive its error, and check cache suppression followed by retry after ten seconds. **Fault family:** concurrent confirmation and cancellation. Remains a follow-up.

The other review checks produced no additional findings:

- Conditional acquires, legacy refusal, same-box recovery and release obligations preserve the single-writer boundary under N-HA9’s accepted timing assumption.
- Task 3 retries partial identities until complete; HA acquisition refuses incomplete identity. Legacy acquisition does not gain that refusal.
- The simulation retains P1a’s paths, captures the dead writer’s PID, and bases termination liveness checks on world truth. The parked difference in even-seed random walks does not require a pre-merge fix.
- The EC2 method-value wrapper avoids retaining the whole client method set. The reported binary measurement leaves **112,286 bytes** of headroom; I did not independently rebuild it.

`git diff --check` passed. The targeted Go test could not start because the sandbox denied creation of its work directory. No files were edited, no subagents were spawned, and no full suites or simulation sweep ran. Census remains the separate next step.

Fix the P2 without reopening this review, retaining the required census and scoped termination-change checks.

READY AFTER FIXES