- Round 1 P1 — **Resolved:** cgroup identity tests are now Linux-only; the pure aggregation test remains cross-platform.
- Round 1 P2 — **Partly resolved:** nested-only readings track membership, but combining flat and nested readings loses it.

Reviewed commit `67934c7d9522a336a2eb3f3c8f0c902809e5c28d` against merge base `4dc5902d4f244a3de346b258660950472df9b07a`, round **2 of 3**.

1. **P2 — Section 2: merged readings still subtract counters from different cgroup sets.**  
   **Fault family: CPU counter continuity.**

   [mergeNested, metrics_loop.go:892](/home/paulca/amadan.net/carlos/platform-remote-metrics-nested/internal/host/metrics_loop.go:892) combines flat and nested readings using `sumUnitRaw`. That function leaves `members` empty ([metrics_nested.go:130](/home/paulca/amadan.net/carlos/platform-remote-metrics-nested/internal/host/metrics_nested.go:130)), discarding the nested identities. The sampler therefore accepts the previous counter when both membership strings are empty ([metrics_loop.go:108](/home/paulca/amadan.net/carlos/platform-remote-metrics-nested/internal/host/metrics_loop.go:108)).

   **Failure scenario:** during the explicitly supported layout overlap, one tick reads flat CPU at 100 seconds plus nested CPU at 20. Sixty seconds later, the nested cgroup is gone and flat CPU reads 130. Both readings have empty membership, so CPU reports `(130−120)/60 = 16.7%`, although the surviving flat cgroup consumed 50%.

   **Fix:** preserve the complete contributing set through aggregation, including flat participation, and rebaseline whenever it changes. Add an exact-value regression covering mixed-to-flat readings. The current regression supplies an empty exec root ([metrics_nested_linux_test.go:150](/home/paulca/amadan.net/carlos/platform-remote-metrics-nested/internal/host/metrics_nested_linux_test.go:150)), so it misses this path.

   This is the second consecutive round in this fault family. Stopping rule 2 applies: choose a gate refusing overlapping layouts, remove overlap aggregation, or enforce membership continuity centrally with a guard test. I recommend the third option.

Census verdicts concern authority and read boundaries; they do not clear the functional finding above.

| Unit or envelope | Verdict and evidence |
|---|---|
| `nestedUnitReadings` | **APPROVE.** [metrics_nested.go:95](/home/paulca/amadan.net/carlos/platform-remote-metrics-nested/internal/host/metrics_nested.go:95) retains the existing read-only identity lookup and leftover checks; the revision records and sorts those identities. `legacy/accepted-legacy` remains appropriate. |
| `sampler.tick` | **APPROVE.** [metrics_loop.go:108](/home/paulca/amadan.net/carlos/platform-remote-metrics-nested/internal/host/metrics_loop.go:108) compares in-memory membership before calculating CPU. Leftover tag removal still precedes `CarryTags`. No new privileged read or authority. |
| `internal/host` envelope | **APPROVE.** Reviewed the changed wiring, readers, aggregation and platform-specific tests. [metrics_loop.go:651](/home/paulca/amadan.net/carlos/platform-remote-metrics-nested/internal/host/metrics_loop.go:651) adds local sampling only; no new store request, root execution or write authority. |

Round-one census approvals for the other units stand. No additional P1 or P3 findings.

Changed Go files pass formatting and whitespace checks. Targeted tests could not start because the sandbox refused Go’s work-directory creation. Root-runner and mutation results were not independently rerun. No files changed.

No P1 remains: this review stops here; address the P2 under the stopping rules without reopening a whole-branch round.

**READY AFTER FIXES**