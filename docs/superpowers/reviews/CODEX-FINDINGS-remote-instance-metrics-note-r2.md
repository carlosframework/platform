Round 1 P1 — **resolved**: `CarryTags` checks the previous counter observation’s tenant before retaining the tag ([owner.go:85](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/metrics/owner.go:85)); mixed-host history provides the broader protection. Fault family: **tenant identity of samples**.

1. **P2 — Request budget omits sweeps newly triggered by remote-only views.**

   **Section:** [Request budget, line 179](/home/paulca/amadan.net/carlos/platform-remote-metrics/docs/superpowers/notes/remote-instance-metrics.md:179). “No new request anywhere” and “0 new console requests” are incorrect.

   **Evidence:** Today, `appResourceMetrics` skips remote rows ([server.go:3860](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/console/server.go:3860)). With no local hosts, `ownerAppMetricsFrom` returns before calling `LoadMetrics` ([metricsview.go:828](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/console/metricsview.go:828)). Including remote hosts crosses that guard. A cold cache triggers `sweepAll` ([metricsview.go:343](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/console/metricsview.go:343)), including 48 raw-chunk GETs per discovered box ([metricsview.go:520](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/console/metricsview.go:520)).

   **Failure scenario:** On a quiet console with a cold cache, opening an app whose instances are all remote previously made no metrics requests. Under the proposed design, that same visit triggers the fleet-wide sweep, including discovery and alert reads. Subsequent visits can trigger refreshes after cache expiry.

   **Fix:** State that idle background traffic and requests per sweep remain unchanged, but remote-only views can now initiate the existing sweep. Document its cost and add a request-budget test covering cold and fresh-cache visits.

   **Fault family:** request-budget accounting. The prohibition on new per-box polling remains satisfied.

No outstanding P1 or P3 findings. Reviewed commit `0a90c4c3e15203654e17aae773dc9ca623f19829`; no files edited. Targeted tests could not start because the read-only filesystem prevented Go from creating its build directory. Fix the P2 without another review round.

**READY AFTER FIXES**