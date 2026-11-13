Reviewed `ccd35818..6b580cd6db9e7d4c2bc59e02a306d58332fee3fb`, within round 1’s fix-check budget. HEAD adds only the brief.

**P2-6 remains partly unresolved.** [docs/site/cli.md:3388](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/offline-move-stage-refusals-339/docs/site/cli.md:3388) still says the refused move “would fail.” A leftover link naming the sealed build passes [liveNotSealed:1250](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/offline-move-stage-refusals-339/internal/host/movesoffline_land.go:1250), but the name-only probe cannot distinguish it. MV-O200 now explains the conservative policy correctly; MV-O203 still predicts an unestablished failure. Update the CLI paragraph and its copy-table row to describe that policy. **Invariant:** refusal copy distinguishes observed facts from predicted failures. Fix without reopening review.

Round 1 dispositions:

- **P1-1 — resolved:** effective UID 0 returns before filesystem access.
- **P1-3, remaining half — resolved:** enumeration and reported names/bytes are bounded; overflow is explicit.
- **P2-4 — resolved:** staging status checks the same facts before offering start.
- **P2-5 — resolved by removal:** app-directory paths no longer reach refusal output; reported link names are compared, not printed.
- **P2-6 — partly resolved:** MV-O200 corrected; MV-O203 remains inaccurate.
- **P2-7 — resolved:** the runbook now limits the headline to status before finish.

The app-directory implementation is removed. `movesoffline_seal.go` has the identical Git blob on the reviewed commit and `origin/main`: `f98559c24d3d6e0231790e339fe798b1ceef0853`. P1-2 and the directory half of P1-3 are therefore removed, not fixed.

The probe opens only the live directory and enumerates names; it never stats, opens or follows an entry. Its precise bound is **4,096 retained names plus one overflow lookahead**, rather than literally 4,096 names read. It reports at most 128 names and 8 KiB of hostname bytes, plus JSON overhead. The added round-trip test covers `WriteBox` and `LoadBoxesComplete`.

Bootstrap creates the host live directory with mode 0755; root’s release paths create links through `PointLive`. Tenant units receive read-only executable mounts. I found no tenant filesystem path that can create entries there. Legitimate deployments can cause root to create hostname entries; the bounds cover their accumulation.

MV-O204 does not strand a move: it gates stage/start and staging status. [Abort:1241](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/offline-move-stage-refusals-339/internal/console/apiinstancemove_offline.go:1241) and reverting-to-finish checks do not consult these facts.

| Census unit or envelope | Verdict | Evidence |
|---|---|---|
| `CollectBox` | APPROVED | `snapshot.go:1251–1258,1315–1316`: supplied metrics only; no new external read. |
| `statusLoop` | APPROVED | `agent.go:5086`: calls the identity-gated probe. |
| `offlineMoveFactsProbe` | APPROVED | `movesoffline_facts.go:38–39`: passes actual effective UID. |
| `movesWorker.offlineMoveFacts` | APPROVED | `movesoffline_facts.go:56–91`: UID refusal first; bounded name-only collection. |
| `readNamesBounded` | APPROVED | `movesoffline_facts.go:97–120`: directory open and bounded enumeration, including one lookahead; no entry access. |
| Envelope `.` | APPROVED | `move.go:1501–1511,1614–1619`: display changes add no root authority. |
| Envelope `internal/host` | APPROVED | Gated probe above; seal restored byte-for-byte. |
| Envelope `internal/status` | APPROVED | `snapshot.go:243–263,814,1258,1316`: private schema and supplied-value projection. |

Targeted tests, including census checks, could not start: with `GOCACHE` unset, Go failed creating its work directory in the read-only sandbox. These are source-review approvals, not a claim that the tests passed. No files were edited; no subagents were used.

**READY AFTER FIXES**