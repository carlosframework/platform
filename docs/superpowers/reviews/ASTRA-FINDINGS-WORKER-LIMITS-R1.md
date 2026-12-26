Reviewer: Astra (codex exec -m gpt-6-astra, effort high, read-only), brief CODEX-REVIEW-BRIEF-WORKER-LIMITS.md, tip 369f3a3a8. Round 1, with the census verdict. Final answer verbatim below.

P1: none.

**P2 — A stale always-on row can overwrite a replacement hibernating entry’s limits permanently.**

Evidence: `sweepOnce` reads rows before acquiring `a.mu` (`internal/activator/activator.go:5896–5915`). The new helper matches only host and `e.worker` (`internal/activator/workerlimits.go:37–47`), so it also updates hibernating entries.

Failure scenario:

1. The sweep reads an always-on row with a 24-hour ceiling.
2. Before it acquires `a.mu`, the host’s policy changes to hibernating with a one-hour ceiling, and an operator stops and re-wakes it. `wakeWorker` publishes the replacement entry with its new limits (`activator.go:4257–4259`).
3. The sweep overwrites that entry’s ceiling with 24 hours.
4. Subsequent queries exclude the hibernating row (`internal/registry/registry.go:3533–3534`). A worker kept active therefore retains the obsolete ceiling beyond one sweep.

**Fix:** exclude entries whose `e.route.Hibernate` is true. Add a deterministic regression test that supplies an old always-on snapshot after publishing a replacement hibernating entry, and verifies both limits remain unchanged.

**Fault family:** stale policy snapshots must not overwrite entries outside the population that subsequent refreshes cover.

P3: none.

Other checks:

- All `workerLimits` accesses are under `a.mu` or before publication; the wake path does not read it.
- Probe and recovery entries are constructed without `worker`, so the helper skips them (`probewake.go:204–206`, `recoveryprobe.go:86`). Existing fence, state and respawn guards still prevent the sweep from recycling those entries (`activator.go:5938–5958`).
- A lowered ceiling reaches the existing recycle path in the same sweep (`activator.go:6109–6116`). Simultaneous recycles retain the existing build-convergence budget and termination checks (`workerbuild.go:216–263`, `activator.go:4585–4618`).
- The query selects and scans both ceiling columns. Manifest reconciliation supplies defaults and updates both together; zero-valued unrelated Upserts preserve existing ceilings (`registry.go:1192–1215,1720–1721`; `sidecar_reconcile.go:149–150,649–657`).
- The lowered-ceiling test would fail without the refresh. Test helpers protect clock and backend observations with mutexes. I did not execute tests or `-race`; runtime race freedom is therefore unverified. `git diff --check` passed.

Census verdicts for `369f3a3a8fc0ba2f1af71fe815114ebd2a46abfb`:

| Unit or envelope | Verdict | Evidence |
|---|---|---|
| `Service.newWorkerEntry` | **APPROVE** | `activator.go:4125–4134`: same fields converted before publication. |
| `workerLimitsOf` | **APPROVE** | `workerlimits.go:16–21`: only the two existing registry fields; `legacy` disposition fits. |
| `Service.followWorkerLimitsLocked` | **REJECT** | `workerlimits.go:35–47`: P2 above allows obsolete policy to replace a hibernating entry’s limits. |
| `Service.sweepOnce` | **REJECT** | `activator.go:5896–5934,6063–6116`: consumes that incorrectly applied policy. |
| `internal/activator` envelope | **REJECT** | The changed production behavior includes the same unresolved P2. No additional I/O or execution authority was introduced. |

Apply the P2 without another review round; the corrected termination behavior and census still need their required checks. No files were edited.

**READY AFTER FIXES**

---

Check of the P2's fix (same round), tip 216c768b4, summarised by the author: the P2 is resolved, the new test pins it, and no defect was introduced. Census: APPROVE for `Service.newWorkerEntry`, `workerLimitsOf`, `Service.followWorkerLimitsLocked`, `Service.sweepOnce` and the `internal/activator` envelope. Tests assessed by reading, not run. Verdict: **READY**.
