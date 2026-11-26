R1 #1 — **Partly resolved, P1:** active recovery cleans up; adoption can still permanently refuse an untried promotion.
R1 #2 — **Partly resolved, P2:** the guard follows writing helpers, but still misses other helper-mediated repoints.
R1 #3 — **Resolved:** D1 and held-stage controls are present; held restoration reaches the failed second-bind path.

Reviewed `2cadcb43..5282e8b131e70a4320b940e9f3926fca83b18ea7`, round 2 of 3.

1. **P1 — Fix 1: Abandoning an unpublished adoption still depends on deployment storage recovering.**

   **Evidence:** [`RootHistoryPass.abandon`:154](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential-phase2-fixes/internal/release/roothistory_pass.go:154) calls `recheck` before clearing the attempt. Production resolution reads deployment records again: [`RecordIndex.Find`:61](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential-phase2-fixes/internal/provision/rootrecord.go:61). If that fails, [`adoptHost`:1875](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential-phase2-fixes/internal/release/adopt.go:1875) records the cleanup error and leaves the attempt pending.

   **Failure scenario:** The early floor check passes and production `Prepare` captures the rollback attempt. Storage becomes unavailable before the swap’s floor check and remains unavailable during `abandon`. Nothing moves or restarts. Storage then recovers before the rollback deadline. Resume observes the unchanged previous build, sets `Recovering` at [`roothistory_recovery.go`:211](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential-phase2-fixes/internal/host/roothistory_recovery.go:211), and records a `RefusalNotUp` for the untried target at [line 137](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential-phase2-fixes/internal/host/roothistory_recovery.go:137). The same promotion remains refused.

   The new adoption witness misses this: [`consolefloor_recovery_test.go`:359](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential-phase2-fixes/internal/host/consolefloor_recovery_test.go:359) never wires `linkRootHistory` or `c.history`, so its refusal captures no production rollback attempt. Its injected failure also affects only one floor listing.

   **Concrete fix:** Make unpublished-attempt cancellation durable using the already captured local binding and attempt ID, without requiring deployment reads. Preserve recovery for actual publication. Wire the production history callbacks in the witness, fail deployment reads from the second floor check through cleanup, restore storage, resume, and retry the identical promotion.

   **Fault family:** “Admission failures must remain retryable and must not poison unattempted releases”—the same family as R1 #1, distinct from the two deferred security families. Under stopping rule 2, the author must stop fixing and ask Paul to choose an upfront refusal, cutting the affected path, or one centrally enforced abort invariant. I recommend the last option.

2. **P2 — Fix 1, guard: Returned paths and package-level aliases still bypass the scan.**

   **Evidence:** [`tainted`:242](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential-phase2-fixes/internal/release/consolefloor_guard_test.go:242) propagates call results only through its fixed `pathCalls` list. The fixpoint at [line 366](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential-phase2-fixes/internal/release/consolefloor_guard_test.go:366) summarizes write parameters, not returned paths.

   Consequently, this second door produces no offence:

   ```go
   func destination(opt, host string) string {
       return release.LiveLink(opt, host)
   }
   func bypass(opt, host, target string) error {
       return os.Symlink(target, destination(opt, host))
   }
   ```

   Also, the scan examines function bodies for `pointLive` at [line 397](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential-phase2-fixes/internal/release/consolefloor_guard_test.go:397). A package-level `var repoint = pointLive`, followed by calls to `repoint`, escapes that check.

   **Failure scenario:** A future helper or alias introduces an unchecked live-link writer while the required regression guard remains green.

   **Concrete fix:** Scan all declarations for bare-swap references and propagate path-return summaries, or enforce an explicit inventory of primitive writers and their permitted callers. Add negative fixtures for both examples.

   **Fault family:** Version changes must preserve credential retirement and storage enforcement—the first deferred security family. This remains a P2 guard deficiency.

No additional finding in Fix 2. AWS receives the `NotAction` rendering; MinIO’s rendering stays separate. Phase 2 remains off.

Census source review:

| Proposed unit | Decision |
|---|---|
| [`namedUnitRecovery.repair`:41](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential-phase2-fixes/internal/host/namedrecovery.go:41) | Approve |
| [`namedUnitRecovery.recover`:20](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential-phase2-fixes/internal/host/namedrecovery_active.go:20) | Approve |
| [`resumeHistoryRestart`:141](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential-phase2-fixes/internal/host/roothistory_recovery.go:141) | Approve |
| [`productionRootRestartChecks`:68](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential-phase2-fixes/internal/host/rootrestart.go:68) | Approve |
| [`resumeRootRestart`:62](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential-phase2-fixes/internal/host/rootrollback_resume.go:62) | Approve |
| [`consoleFloorAdmits`:206](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential-phase2-fixes/internal/release/consolefloor.go:206) | Approve |
| [`materializeHeld`:317](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential-phase2-fixes/internal/release/materializeheld.go:317), [`publishHeld`:440](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential-phase2-fixes/internal/release/materializeheld.go:440), [`restoreLive`:487](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential-phase2-fixes/internal/release/materializeheld.go:487) | Approve each |
| [`rollbackGroup`:111](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential-phase2-fixes/internal/release/rollback.go:111) | Approve |
| [`PointLive`:301](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential-phase2-fixes/internal/release/versions.go:301), [`pointLive`:310](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential-phase2-fixes/internal/release/versions.go:310) | Approve current implementations |
| `adoptHost`, `RootHistoryPass.abandon` | Withhold integration approval: finding 1 |

Approve the `internal/host` and `internal/objstore` envelope changes; withhold `internal/release` pending finding 1. Nothing was posted externally.

`git diff --check` passed. Targeted Go tests could not start because the read-only sandbox refused Go’s work directory. No files changed, network services contacted, or subagents spawned.

NOT READY