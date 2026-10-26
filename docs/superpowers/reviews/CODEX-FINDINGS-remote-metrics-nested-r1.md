Reviewed round **1 of 3**, commit `139e04ca70384a6bb637278415d723f69b063284`, against merge base `4dc5902d4f244a3de346b258660950472df9b07a`.

1. **P1 — Section 4: the new tests fail on non-Linux platforms.**  
   **Fault family: platform-specific test expectations.**  
   [metrics_nested_test.go:197](/home/paulca/amadan.net/carlos/platform-remote-metrics-nested/internal/host/metrics_nested_test.go:197) has no Linux build constraint or platform skip, but requires a tagged reading at line 207. On Darwin, [metrics_nested_other.go:7](/home/paulca/amadan.net/carlos/platform-remote-metrics-nested/internal/host/metrics_nested_other.go:7) always returns `ok=false`; `nestedUnitReadings` consequently marks every reading leftover, and the sampler removes its owner. `TestNestedReusedHostname` fails for the same reason; the clean-start assertion in `TestNestedSnapshotUnreadable` also contradicts the non-Linux implementation.

   **Failure scenario:** running these tests on a Mac fails despite the production stub behaving as intended. **Fix:** restrict the cgroup-identity integration tests to Linux, retaining the pure `sumUnitRaw` test across platforms.

2. **P2 — Section 2: CPU deltas subtract counters from different sets of cgroups.**  
   **Fault family: CPU counter continuity.**  
   [metrics_nested.go:101](/home/paulca/amadan.net/carlos/platform-remote-metrics-nested/internal/host/metrics_nested.go:101) collapses currently present units into one cumulative counter; [metrics_loop.go:109](/home/paulca/amadan.net/carlos/platform-remote-metrics-nested/internal/host/metrics_loop.go:109) subtracts the previous host total without retaining the contributing cgroup identities.

   **Failure scenario:** one tick reads a run unit at 100 CPU-seconds and a command unit at 20. Sixty seconds later, the command’s cgroup has disappeared and the run unit reads 130. The sampler reports `(130−120)/60 = 16.7%`, although the surviving run unit alone consumed 50%. The aggregate remains increasing, so the existing counter-reset check does not catch it. Generation retirement and unit recreation have the same problem.

   **Fix:** retain the contributing cgroup IDs and invalidate/rebaseline CPU whenever that set changes, or calculate deltas per cgroup lifetime before aggregation. Add an exact-value test where a disappearing unit’s counter is smaller than the surviving unit’s increase. Memory can remain an instantaneous sum.

Census verdicts below concern the recorded authority and read boundaries; they do not clear the functional findings above.

| Unit or envelope | Verdict and evidence |
|---|---|
| `runAgent` | **APPROVE.** [agent.go:282](/home/paulca/amadan.net/carlos/platform-remote-metrics-nested/internal/host/agent.go:282) snapshots the fixed cgroup root before activator construction; the metrics wiring preserves its existing authority disposition. |
| `sampler.tick` | **APPROVE.** [metrics_loop.go:117](/home/paulca/amadan.net/carlos/platform-remote-metrics-nested/internal/host/metrics_loop.go:117) removes leftover tags before `CarryTags`; no new privileged read or authority. |
| `routeHostNames` | **APPROVE.** [agent.go:3939](/home/paulca/amadan.net/carlos/platform-remote-metrics-nested/internal/host/agent.go:3939) reads the agent’s registry and returns hostnames. `legacy/accepted-legacy` fits. |
| `nestedUnitReadings` | **APPROVE.** [metrics_nested.go:78](/home/paulca/amadan.net/carlos/platform-remote-metrics-nested/internal/host/metrics_nested.go:78) reads host-derived paths beneath the fixed cgroup root through the agent’s sampler. No root authority is added. |
| `snapshotNestedUnits` | **APPROVE.** [metrics_nested.go:36](/home/paulca/amadan.net/carlos/platform-remote-metrics-nested/internal/host/metrics_nested.go:36) performs read-only enumeration and refuses vouching after enumeration or identity failures. |
| `cgroupID` | **APPROVE.** [metrics_nested_linux.go:13](/home/paulca/amadan.net/carlos/platform-remote-metrics-nested/internal/host/metrics_nested_linux.go:13) performs a read-only stat; failures return no identity. |
| `internal/host` envelope | **APPROVE.** Reviewed the changed wiring, readers, aggregation and non-Linux stub, including [metrics_loop.go:878](/home/paulca/amadan.net/carlos/platform-remote-metrics-nested/internal/host/metrics_loop.go:878). No added root execution, write authority or store request. |

`git diff --check` passed. Targeted Go tests could not start because the sandbox refused creation of Go’s work directory. The non-Linux failure is established by source inspection, not execution. Root-runner and mutation results were not independently rerun. No files changed.

**NOT READY**