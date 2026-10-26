Round 1 of 3: no P1 findings; one P2.

1. **P2 — `sweepUsage`: subtract metric counts before selecting the unattributed remainder.**  
   At [economicspass.go:458](/home/paulca/amadan.net/carlos/platform-rollup-tags/internal/console/economicspass.go:458), the code subtracts independently selected instance counts. But [unitHourUsage:624](/home/paulca/amadan.net/carlos/platform-rollup-tags/internal/console/economicspass.go:624) selects CPU’s count when available, otherwise memory’s. Those counts can represent different samples.

   **Failure scenario:** one tagged sample carries only memory; a later untagged sample carries CPU and memory. The whole aggregate selects CPU N=1; the owned aggregate selects memory N=1. Subtraction yields zero, so the untagged sample disappears from the log. A first reading without a CPU delta is supported by [parse.go:168](/home/paulca/amadan.net/carlos/platform-rollup-tags/internal/metrics/parse.go:168). Tenant charges remain isolated.

   **Fix:** subtract accepted owners’ CPU and memory counts separately, then apply the CPU-else-memory rule to the residual counts. Add a regression test asserting the remaining `1/60` unattributed hour is logged.

   **Fault family:** unattributed usage accounting — tagged samples must not cancel unrelated untagged samples in the remainder.

Validation: reviewed both rollup production paths, replacement writes, statement reruns, live status, census and economics consumers, and fleet presence accounting. No new requests were introduced. `git diff --check` passed. Targeted Go tests could not start because the sandbox refused creation of Go’s build directory; the six reported mutation kills were not independently rerun.

**Census verdict: APPROVE `internal/metrics` envelope re-pin.** The independently calculated fingerprint matches the overlay. [RollupHour:138](/home/paulca/amadan.net/carlos/platform-rollup-tags/internal/metrics/rollup.go:138) and [rollupOwned:145](/home/paulca/amadan.net/carlos/platform-rollup-tags/internal/metrics/rollup.go:145) add in-memory grouping over existing samples, calling the existing aggregator and sorting owners. They add no root reads, path resolution, execution, or weakened validation. No unit dispositions change.

Fix the P2 without reopening the review, retaining the required checks on the resulting diff.

**READY AFTER FIXES**