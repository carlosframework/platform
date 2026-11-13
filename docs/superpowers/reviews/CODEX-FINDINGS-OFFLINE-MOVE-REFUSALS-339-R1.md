Reviewed `4c641678..b7aa5590792d1c05c12fa2af586b3badc91db327`, round 1 of 3. Found three P1s.

1. **P1 — The new periodic probe bypasses the census’s non-root condition.**  
   [agent.go:5086](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/offline-move-stage-refusals-339/internal/host/agent.go:5086) invokes the probe without an offline move in progress. [movesoffline_facts.go:51](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/offline-move-stage-refusals-339/internal/host/movesoffline_facts.go:51) checks capability but not effective UID; [agententry.go:61](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/offline-move-stage-refusals-339/internal/host/agententry.go:61) explicitly permits a root-run agent to continue. Such an agent now lists and opens tenant-controlled paths automatically, before an operator could perform the runbook’s `User=carlos` precheck. The existing census approval expressly depended on that precheck.  
   **Fix:** Refuse this probe under UID 0 before filesystem access; test that refusal.  
   **Invariant:** Tenant filesystem inspection accepted as agent-only must never execute as root.

2. **P1 — `emptyDir` can follow a replacement symlink or block on a FIFO.**  
   At [movesoffline_facts.go:105](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/offline-move-stage-refusals-339/internal/host/movesoffline_facts.go:105), `Lstat` and `Open` resolve the path separately. The running app can replace the checked directory between them. A symlink redirects the open; a FIFO with no writer blocks it indefinitely, stopping the box’s status publication. These paths use the raw `.instances` tree, bypassing the protected mount view.  
   **Fix:** Open directories atomically with no-follow and directory-only guarantees, anchored to a trusted directory; add replacement-race and special-file tests.  
   **Invariant:** A tenant-controlled entry must neither redirect nor block the status probe.

3. **P1 — Unbounded app entries can invalidate fleet evidence.**  
   [movesoffline_facts.go:83](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/offline-move-stage-refusals-339/internal/host/movesoffline_facts.go:83) collects every stray entry and appends every full path. A tenant creating 5,000 siblings with long names readily pushes the snapshot above the reader’s 1 MiB limit. [fleet.go:298](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/offline-move-stage-refusals-339/internal/status/fleet.go:298) then drops the whole box report and marks evidence incomplete. Consequently, unrelated moves cannot stage or start; a move already stopping cannot seal. Scanning and allocation are also unbounded.  
   **Fix:** Bound enumeration, per-host detail and total report bytes, retaining an explicit overflow/refusal indication without losing the heartbeat. Test through `WriteBox` and `LoadBoxesComplete`.  
   **Invariant:** One tenant’s directory contents cannot disable box reporting or deployment-wide move operations.

4. **P2 — Status recommends starting a move that the start door refuses.**  
   The staging branch of [apiinstancemove_offline.go:938](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/offline-move-stage-refusals-339/internal/console/apiinstancemove_offline.go:938) omits `offlineBoxFacts`. When a blocking link or directory appears after staging, status still returns `next: start`, despite having the same report that makes POST start return 409.  
   **Fix:** Apply the facts check when computing the staging view’s next action, and test both newly appearing blockers.  
   **Invariant:** Status must not recommend an action that its current evidence already disqualifies.

5. **P2 — Tenant filenames reach the operator’s terminal unescaped.**  
   [apiinstancemove_offline_facts.go:35](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/offline-move-stage-refusals-339/internal/console/apiinstancemove_offline_facts.go:35) inserts raw paths into the refusal. JSON escaping does not protect terminal output: the CLI decodes the string and [move.go:104](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/offline-move-stage-refusals-339/move.go:104) prints it verbatim. A filename containing newlines or terminal escape sequences can forge lines or obscure the refusal.  
   **Fix:** Escape control characters when rendering individual paths, with a malicious-filename test.  
   **Invariant:** Tenant-controlled names remain displayed data, never terminal instructions.

6. **P2 — MV-O200 and MV-O203 claim a failure the report does not establish.**  
   [apiinstancemove_offline_facts.go:26](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/offline-move-stage-refusals-339/internal/console/apiinstancemove_offline_facts.go:26) says the move “would fail at flip.” The probe reports every unrouted live-link name without reading its target, while [movesoffline_land.go:1250](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/offline-move-stage-refusals-339/internal/host/movesoffline_land.go:1250) accepts a link naming the sealed build. The runbook explicitly acknowledges this conservative refusal.  
   **Fix:** Describe the conservative policy accurately, or collect enough evidence to establish the claimed mismatch.  
   **Invariant:** Refusal copy distinguishes observed facts from predicted failures.

7. **P2 — The runbook promises the new headline after `finish`, when it is unavailable.**  
   [runbook:248](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/offline-move-stage-refusals-339/docs/superpowers/plans/2026-10-21-offline-move-runbook.md:248) says subsequent status prints “Nothing moved…” after describing abort and finish. Once finish clears the move, [move.go:1595](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/offline-move-stage-refusals-339/move.go:1595) prints the generic recorded outcome. MV-O202 applies only while the staged abort remains in `offline-reverting`.  
   **Fix:** Scope the documentation to status before finish, or preserve the necessary outcome information.  
   **Invariant:** Documented output matches the completed workflow.

The refusal checks precede record and lock writes, and start repeats them after staging. The extracted seal rule preserves its previous behavior. Missing facts from older boxes leave the existing seal and landing safeguards intact.

The new tests assert refusals and unchanged records. The E2E fixture reproduces collection and publication, but injects the worker’s facts directly; removing the production status-loop assignment would not fail it. Root execution, replacement races and report limits lack coverage.

Tests could not run: the targeted `go test -run` attempt, with `GOCACHE` unset, failed creating Go’s build directory in the read-only sandbox. Discussion #339 was inaccessible because networking was blocked. No files were edited.

Census verdicts for the requested commit:

| Changed unit or envelope | Verdict | Basis |
|---|---|---|
| `internal/status/snapshot.go:CollectBox` | APPROVED | Lines 1255–1256 and 1314 carry supplied private metrics; no new external read. |
| `internal/host/agent.go:statusLoop` | REFUSED | Line 5086 introduces the ungated periodic reads; findings 1–3. |
| `internal/host/movesoffline_seal.go:movesWorker.offlineFilesOf` | APPROVED | Lines 672–685 preserve registry enumeration and delegation semantics. |
| `internal/host/movesoffline_facts.go:emptyDir` | REFUSED | Lines 105–114 violate the no-follow basis; finding 2. |
| `internal/host/movesoffline_facts.go:movesWorker.offlineMoveFacts` | REFUSED | Lines 51–96 permit root execution, unsafe opens and unbounded reporting. |
| `internal/host/movesoffline_facts.go:offlineMoveFactsProbe` | REFUSED | Lines 31–32 expose those reads without the required identity restriction. |
| `internal/host/movesoffline_seal.go:offlineFilesAt` | APPROVED | Lines 692–716 preserve the former seal classification and refusal rule; the unsafe new calling path is refused above. |
| Envelope `.` | APPROVED | CLI changes add no root filesystem authority. |
| Envelope `internal/host` | REFUSED | Findings 1–3 invalidate the proposed read-safety basis. |
| Envelope `internal/status` | APPROVED | Additive private schema and supplied-value projection only. |

NOT READY