R2 #1 — **Resolved:** adoption cancellation now uses local state, without deployment reads.
R2 #2 — **Partly resolved:** the original examples are caught; return-type aliases still bypass the guard.

Reviewed `7d18acd6..a41cfd3df68de93e2654039085075c7c6f3ed7cd`, round 3 of 3. No P1 found.

1. **P2 — The guard loses returned live-link paths through type aliases.**

   **Evidence:** [`pathType`:484](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential-phase2-fixes/internal/release/consolefloor_guard_test.go:484) recognizes only the literal identifier `string` and spelling `*os.File`. Return summaries require that recognition at [line 459](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential-phase2-fixes/internal/release/consolefloor_guard_test.go:459).

   This direct-call example therefore escapes the scan, verified by tracing those branches:

   ```go
   type linkPath = string

   func destination(opt, host string) linkPath {
       return release.LiveLink(opt, host)
   }

   func bypass(opt, host, target string) error {
       return os.Rename(target, destination(opt, host))
   }
   ```

   **Failure scenario:** a helper returns the live-link destination using a string alias. The helper contains no writer, and its caller receives no live-path summary. An unchecked replacement passes the guard. Likewise, an aliased import spelling such as `*fs.File` loses directory-descriptor return tracking. Neither case needs function values, interfaces, reflection, or access to `pointLive`.

   **Fix:** resolve return-type aliases and import identities, or summarize path returns conservatively without depending on their spelling. Add negative fixtures. Correct §14’s claim that the unexported swap makes bypass impossible: independently calling `os.Rename` never references that swap.

   **Fault family:** Version changes must preserve credential retirement and storage enforcement.

The cancellation paths now use captured bindings and attempt IDs. Adoption checks the current journal ID under the host lock; active recovery and resumes retain their existing locks. The no-undo paths create no new attempt record for the refused swap. The four witnesses exercise the intended cleanup and retry paths, including production adoption callbacks. Their assertions would detect disabled undo; I could not independently run the mutation checks.

Census source decisions follow. Unchanged approvals from round 2 carry forward; session policies remain outside this round’s scope.

| Unit or envelope | Decision |
|---|---|
| [`namedUnitRecovery.repair`:41](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential-phase2-fixes/internal/host/namedrecovery.go:41) | Approve |
| [`namedUnitRecovery.recover`:20](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential-phase2-fixes/internal/host/namedrecovery_active.go:20) | Approve |
| [`linkRootHistory`:29](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential-phase2-fixes/internal/host/roothistory_recovery.go:29) | Approve |
| [`resumeHistoryRestart`:195](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential-phase2-fixes/internal/host/roothistory_recovery.go:195) | Approve |
| [`productionRootRestartChecks`:68](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential-phase2-fixes/internal/host/rootrestart.go:68) | Approve; unchanged |
| [`resumeRootRestart`:62](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential-phase2-fixes/internal/host/rootrollback_resume.go:62) | Approve |
| [`consoleFloorAdmits`:240](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential-phase2-fixes/internal/release/consolefloor.go:240) | Approve |
| [`materializeHeld`:317](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential-phase2-fixes/internal/release/materializeheld.go:317) | Approve |
| [`publishHeld`:440](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential-phase2-fixes/internal/release/materializeheld.go:440) | Approve |
| [`restoreLive`:487](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential-phase2-fixes/internal/release/materializeheld.go:487) | Approve |
| [`rollbackGroup`:111](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential-phase2-fixes/internal/release/rollback.go:111) | Approve |
| [`type RootHistoryPass`:16](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential-phase2-fixes/internal/release/roothistory_pass.go:16) | Approve |
| [`passConfig.repointFailed`:160](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential-phase2-fixes/internal/release/roothistory_pass.go:160) | Approve |
| [`adoptHost`:1402](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential-phase2-fixes/internal/release/adopt.go:1402) | Approve |
| [`PointLive`:301 and `pointLive`:310](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/store-write-credential-phase2-fixes/internal/release/versions.go:301) | Approve each |
| `RootHistoryPass.abandon` | Approve removal; replacement cleanup reviewed |
| `internal/host` envelope | Approve |
| `internal/objstore` envelope | Approve; unchanged from round 2 |
| `internal/release` envelope | Approve current production source; guard P2 remains required |

`git diff --check` passed. Targeted tests could not start because the read-only sandbox refused Go’s work directory. Phase 2 remains off. No files changed, network services contacted, or subagents spawned. Apply the P2 within this final round; no further review round is requested.

READY AFTER FIXES