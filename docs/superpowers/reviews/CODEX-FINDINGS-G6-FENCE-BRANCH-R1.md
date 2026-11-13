Reviewed tip `62e87bde8f3ea65c731f30dc41b8c3e6fb04c227`. The supplied diff matches the implementation diff exactly; the subsequent commit adds only the brief.

1. **P1 — A fence can race finalization and publish a clean or finalized marker.**

   **Evidence:** [fencerun.go:50](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-fence/internal/lease/fencerun.go:50) checks `Done()` separately from `tripFence`. The latter closes `Fenced()` before latching the renewer’s error, at lines 97–106. Meanwhile, [release.go:281](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-fence/internal/lease/release.go:281) caches `finishErr` from `rn.Err()` once. Subsequent finalizations return that cached answer; `ReleaseMarker` clears `Clean` and `Finalized` only when that answer is non-nil.

   **Failure scenario:** During an ordinary release, the fence samples an overdue obligation and passes its `Done()` check. Storage recovers and finalization caches a successful result. The fence then fires before finalization returns, or before the marker is written. Its later error cannot change the cached result. `releaseHAClean` can consequently supply `Clean: true` or `Finalized: true`, and [MarkerOpensAt:58](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-fence/internal/hafresh/lock.go:58) permits immediate takeover, bypassing the required lease-term wait.

   **Fix:** Serialize fence publication with finalization’s terminal decision using a short, separate state lock. A fence that wins must permanently poison finalization and clear both marker flags; completed finalization must prevent a later fence. Do not hold that lock across I/O or use `finMu` to block cancellation. Add deterministic tests for both orderings.

   **Fault family:** release classification and successor storage exclusion.

2. **P2 — Finalization’s deadline does not bound its wait behind a hung monitor upload.**

   **Evidence:** [release.go:264](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-fence/internal/lease/release.go:264) calls Litestream `SyncAndWait`. Litestream’s [Replica.Sync:134](/home/paulca/go/pkg/mod/github.com/benbjohnson/litestream@v0.5.14/replica.go:134) acquires `syncMu` without observing the caller’s context. The monitor upload’s gate context is cancelled by the fence, not by the waiting finalization’s deadline.

   **Failure scenario:** Start a five-second release immediately after an upload hangs. The release deadline expires while waiting for `syncMu`; it cannot reach a marker or owed release until the roughly 31-second fence trips. The new [test:580](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-fence/internal/lease/fence_test.go:580) advances 31 seconds of fence time rapidly and waits eight seconds **after the trip**, so it does not establish the claimed release budget.

   **Fix:** When finalization takes ownership, cancel outstanding non-finalization replica work independently of the fence timer, while preserving its own permitted sync and the join-before-marker ordering. Test an actual release deadline without advancing fence time past it.

   **Fault family:** release cancellation and bounded finalization.

3. **P2 — A cancelled wake forgets the fence’s refusal after cleanup.**

   **Evidence:** [haleaseloss.go:97](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-fence/internal/activator/haleaseloss.go:97) refuses a marked waking entry without latching HA loss. [activator.go:2286](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-fence/internal/activator/activator.go:2286) wraps the error for existing waiters, then deletes the entry at line 2299.

   **Failure scenario:** After fenced-wake cleanup finishes, another request starts an ordinary wake while storage remains unavailable. It can wait up to `wakeWaitBound` and receive the ordinary timeout response—`Retry-After: 5`, without the required holder header—instead of the immediate HA refusal. This confirms the deferred Task 3 minor.

   **Fix:** Preserve a host-level HA-loss refusal across failed-wake removal. Keep cleanup as the sole stop owner, and clear the refusal only through successful recovery. Add a request after cleanup to the blocked-publisher test.

   **Fault family:** persistent admission refusal during recovery.

No P3 findings. The other deferred minors need no merge fix: Task 1’s regression tests are present; I found no concrete concurrent `markerPutHook` access in the current serial test path; refusing an invalid dry run follows the existing rail ordering. The copy placeholder and accepted non-stream import paths remain outside these findings.

Census approvals concern root-read authority, separately from the functional defects above. The new filesystem reads remain on the agent’s existing database and Litestream paths; the changes add no root execution or input authority.

| Unit or envelope | Verdict | Lines read |
|---|---|---|
| `Service.doWakeOnce` | Approve | [activator.go:3421–3453](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-fence/internal/activator/activator.go:3421) |
| `Service.installProcLocked` | Approve | [activator.go:3586–3607](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-fence/internal/activator/activator.go:3586) |
| `Service.wake` | Approve | [activator.go:2206–2211](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-fence/internal/activator/activator.go:2206), 2277–2300, 2352–2403 |
| `type Service` | Approve | [activator.go:1715–1728](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-fence/internal/activator/activator.go:1715) |
| `Service.haLeaseRefusalLocked` | Approve | [haleaseloss.go:95–135](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-fence/internal/activator/haleaseloss.go:95) |
| `Held.Replicate` | Approve | [lease.go:417–456](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-fence/internal/lease/lease.go:417) |
| `runRouteReplication` | Approve | [cli.go:2060–2085](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-fence/cli.go:2060) |
| `replicationHARail` — new legacy disposition | Approve | [cli.go:2120–2133](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-fence/cli.go:2120) |
| `Replicator.fenceSample` — new legacy disposition | Approve | [fencerun.go:73–88](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-fence/internal/lease/fencerun.go:73) |
| `Replicator.newestL0Header` — new legacy disposition | Approve | [fencerun.go:163–182](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-fence/internal/lease/fencerun.go:163) |
| `readAtMost` — new legacy disposition | Approve | [fencerun.go:152–159](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-fence/internal/lease/fencerun.go:152) |
| `readCoverage` — new legacy disposition | Approve | [fencerun.go:124–149](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-fence/internal/lease/fencerun.go:124) |
| Envelope `.` | Approve | `cli.go` ranges above; [route_replication_test.go:336–425](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-fence/route_replication_test.go:336) |
| Envelope `internal/activator` | Approve | Ranges above; [writefence.go:1–105](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-fence/internal/activator/writefence.go:1), `stateless.go:259–274`, `swapadmit.go:80–105`, `writefence_test.go:1–802` |
| Envelope `internal/lease` | Approve | Ranges above; [fence.go:1–177](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/g6-fence/internal/lease/fence.go:1), `fencegate.go:1–168`, `fencerun.go:1–182`, `lease.go:539–570,620–666`, `release.go:88–109,252–339`; all added fence tests and test exports |

`git diff --check` and formatting checks passed. Targeted tests could not start because the read-only sandbox prevented Go from creating its build directory; no runtime or census-test pass is claimed. No files were changed, subagents spawned, or full suites run.

**NOT READY**