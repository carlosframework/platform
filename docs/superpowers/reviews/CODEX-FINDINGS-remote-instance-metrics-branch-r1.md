Reviewed `e1233c74eaade1b0c8f0829ad1bf2c1be9d9c07b` against merge base `563453808bdd4ff0ac7f7c47f5a6e4a3293987f0`. Branch round **1 of 3**; the note’s two completed rounds remain recorded separately.

1. **P1 — A failed startup sweep permits tagging cgroups whose previous tenant is unknown.**

   **Section:** Box ownership proof, `Manager.sweepStale` / `Leftover`.  
   **Fault family:** **tenant identity of samples**.

   **Evidence:** [`sweepStale` returns immediately when the root directory listing fails](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/cgroup/cgroup.go:367), without recording that the sweep was incomplete. The new [`Leftover` method](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/cgroup/cgroup.go:403) consequently returns false for every host. [`Vouched`](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/metrics/owner.go:52) accepts that answer as sufficient to tag the reading.

   **Failure scenario:** Tenant A leaves a per-host cgroup containing charged memory across an agent restart. The startup `ReadDir` fails temporarily, so the cgroup is neither removed nor marked leftover. Once filesystem access recovers, tenant B acquires that hostname and wakes. [`startIn` uses `MkdirAll`, which accepts the existing directory](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/cgroup/cgroup.go:585); the new agent’s tenancy history contains only B. Both ownership probes therefore agree on B, and B receives a tagged memory reading that includes A’s retained charges. `CarryTags` cannot protect this case: it concerns previous sampler observations, and this sampler started after the restart.

   **Fix:** Preserve an explicit “startup sweep incomplete” state and refuse all ownership tags while it holds. Do not interpret an unreadable inventory as an empty inventory. Add a regression test that fails the initial directory listing, restores access, and verifies that a reused host remains untagged.

No additional P2 or P3 findings.

The targeted tests could not start because the read-only filesystem prevented Go from creating its build directory. Test coverage and mutation sensitivity were inspected in source; mutations and full suites were not run. No files were edited.

**Census verdicts**

These approvals concern root-read authority and the recorded dispositions; they do not clear the P1 above.

| Changed unit | Verdict and evidence |
|---|---|
| `Service.WakeWorker` | **Approve.** Existing wake and shutdown gates remain; insertion adds only tenant bookkeeping. [activator.go:3282](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/activator/activator.go:3282) |
| `Service.begin` | **Approve.** Fence, shutdown and single-entry ordering remain. [activator.go:1527](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/activator/activator.go:1527) |
| `Service.sweepOnce` | **Approve.** Both insertions retain their existing eligibility checks. [activator.go:5042](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/activator/activator.go:5042), [activator.go:5103](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/activator/activator.go:5103) |
| `type Service` | **Approve.** Additional fields hold in-memory tenancy history under the existing mutex. [activator.go:1214](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/activator/activator.go:1214) |
| `Service.ProbeWake` | **Approve.** Claim, held-row, fence and existing-entry refusals remain. [probewake.go:185](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/activator/probewake.go:185) |
| `Service.RecoveryProbe` | **Approve.** Readiness, policy, shutdown and fence checks remain. [recoveryprobe.go:55](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/activator/recoveryprobe.go:55) |
| `Service.holdWakeLocked` | **Approve.** The pinned-wake check and deletion on refusal remain. [swaphold.go:323](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/activator/swaphold.go:323) |
| `Manager.sweepStale` | **Approve for census.** Directory reads and removal targets are unchanged; added bookkeeping grants no root authority. Its incomplete-sweep handling causes the separate P1. [cgroup.go:366](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/cgroup/cgroup.go:366) |
| `Server.healthByHost` | **Approve.** Passing a nil tenant filter preserves local-row behavior and existing registry reads. [apiinstances.go:457](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/console/apiinstances.go:457) |
| `Server.instanceHealth` | **Approve.** Remote metrics use each record’s account, app and creation time after the existing report checks. No registry authority is widened. [apiinstances.go:373](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/console/apiinstances.go:373) |
| `type UnitRow` | **Approve.** Additional diagnostic sample-index field only. [metricsview.go:54](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/console/metricsview.go:54) |
| `runAgent` | **Approve.** Wires the existing registry, activator and cgroup manager into the sampler; no new root-selected path. [agent.go:909](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/host/agent.go:909) |
| `sampler.tick` | **Approve.** Ownership probes and tag bookkeeping surround existing sampling; no new filesystem target or write authority. [metrics_loop.go:76](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/host/metrics_loop.go:76) |
| `type UnitSample` | **Approve.** Additive, optional diagnostic wire field. [sample.go:21](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/metrics/sample.go:21) |

| Re-pinned envelope | Verdict and evidence |
|---|---|
| `internal/activator` | **Approve.** Changed insertion sites and tenancy helpers add in-memory tracking; lifecycle authority remains unchanged. [tenancies.go:21](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/activator/tenancies.go:21) |
| `internal/cgroup` | **Approve for census.** Existing reads/removals remain; `Leftover` reads only the new map. P1 remains outstanding. [cgroup.go:366](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/cgroup/cgroup.go:366) |
| `internal/console` | **Approve.** Changes carry and filter diagnostic ownership data through the existing sweep and views. [metricsview.go:614](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/console/metricsview.go:614), [metricsview.go:916](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/console/metricsview.go:916), [server.go:3848](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/console/server.go:3848) |
| `internal/host` | **Approve.** Additional registry listings use the agent’s existing handle; sampling and flush destinations remain unchanged. [metrics_owner.go:25](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/host/metrics_owner.go:25), [metrics_loop.go:824](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/host/metrics_loop.go:824) |
| `internal/metrics` | **Approve.** Ownership helpers operate on supplied data; the additive field does not change raw-chunk or rollup storage authority. [owner.go:42](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/metrics/owner.go:42), [owner.go:65](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/metrics/owner.go:65), [owner.go:85](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/metrics/owner.go:85) |

The four decision-row bases are accurate regarding their read sources and execution identity:

- **`Service.Tenancies`: accurate.** Reads existing entry routes, excludes mixed hosts and claim mode, and updates only in-memory bookkeeping. [tenancies.go:60](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/activator/tenancies.go:60)
- **`Service.putEntryLocked`: accurate.** Replaces the seven existing insertions and records route identity in memory. [tenancies.go:21](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/activator/tenancies.go:21)
- **`metricsOwners`: accurate.** Reads activator tenancies and the agent’s existing registry; makes no store request or tenant-selected file open. [metrics_owner.go:25](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/host/metrics_owner.go:25)
- **`Vouched`: accurate.** Joins supplied rows, tenancies and the leftover predicate without opening resources. Its safety still depends on fixing P1’s predicate behavior. [owner.go:42](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/metrics/owner.go:42)

Acceptance of those four new dispositions remains the census owner’s decision.

**NOT READY**