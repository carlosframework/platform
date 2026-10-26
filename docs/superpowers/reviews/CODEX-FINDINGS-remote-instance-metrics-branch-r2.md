Round 1 P1 — **resolved**. Fault family: **tenant identity of samples**. Failed root listings permanently set `unswept`; `Leftover` consequently rejects every host, including after access recovers ([cgroup.go:370](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/cgroup/cgroup.go:370), [cgroup.go:411](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/cgroup/cgroup.go:411)). The regression test covers recovery and retaining setups ([cgroup_test.go:607](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/cgroup/cgroup_test.go:607)).

Reviewed `887822573655f294e0a5eccad8c94798cdb0ea5a` against merge base `563453808bdd4ff0ac7f7c47f5a6e4a3293987f0`, branch round **2 of 3**. No outstanding P1 or P2 findings.

- **P3 — Stale test comment describes retaining setups incorrectly.**  
  **Section:** cgroup regression tests. **Evidence:** [cgroup_test.go:575](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/cgroup/cgroup_test.go:575) says retaining setups report no leftovers; they now report every host as a leftover. **Failure scenario:** a maintainer following this comment gets the opposite ownership contract; runtime behavior is correct. **Fix:** update the comment on the follow-up list. **Fault family:** documentation accuracy.

**Census verdicts**

| Unit or envelope | Verdict |
|---|---|
| `Manager.sweepStale` | **Approve.** Existing directory reads, removal targets and checks remain unchanged. The fix adds logging and an in-memory refusal flag. [cgroup.go:370](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/cgroup/cgroup.go:370) |
| `setupAt` | **Approve.** Delegation probes, process placement and controller writes remain unchanged. Retaining setup additionally disables ownership vouching. [cgroup.go:324](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/cgroup/cgroup.go:324) |
| `internal/cgroup` envelope | **Approve.** Reviewed the changed setup, sweep, manager fields and `Leftover`. No new filesystem authority or weakened validation; the added state only restricts tags. [cgroup.go:226](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/cgroup/cgroup.go:226), [cgroup.go:411](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/cgroup/cgroup.go:411) |

Round one’s remaining census verdicts and decision-row basis assessments stand.

Targeted tests could not start: Go could not create its build directory on the read-only filesystem. Coverage and mutation sensitivity were inspected in source; no full suites or mutations were run. No files were edited. Unrelated concurrent workspace changes were excluded from this commit-specific review.

**READY**