No P1 or P2 findings in the requested scope at `128c09e356ae5f5d066aec7f524ef7f95df8e351`. This check stays within round 2’s existing budget.

- **Revert verified:** `e18f4f3c` restores the entire `internal/host` tree, including tests, exactly to the state before `e2e54f66`. Differences from `d024c46d` are confined to merged #339 changes.
- **Accepted limitation documented:** changing the target’s pools can suppress rollback cleanup. The [runbook](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/offline-move-pool-target-413/docs/superpowers/plans/2026-10-21-offline-move-runbook.md:111) prohibits that change and requires restoring the pools and restarting the edge before aborting.
- **Merge semantics preserved:** `offlineBoxFacts` and `offlineMoveEvidence` both select targets through `boxesAt(to)`. A named-pool-only box’s stale link does not trigger #339’s refusal. `reportStatus()` covers every box, including the pool box; both E2E cases remain.
- **Copy records preserved:** MV-O194, MV-O200, MV-O202, MV-O203 and MV-O204 each appear once in the ID list and have approved deck rows.

| Census unit or envelope | Verdict | Evidence |
|---|---|---|
| `internal/host/movespass.go:armOffline` | **APPROVED** | [Lines 367–421](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/offline-move-pool-target-413/internal/host/movespass.go:367): existing pool parser; unchanged read sites and hooks. Source digest matches the overlay. |
| `internal/host` envelope | **APPROVED** | [Dispatch and eligibility, lines 416–460](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/offline-move-pool-target-413/internal/host/movesoffline.go:416): restored pool gate removes the broadened rollback dispatch. Static recomputation matches the 482-file envelope. |

The chain retains main’s overlays before #413. All 212 overlay fingerprints and seals verify, ending at `f79b455e32eb0f63e19ba8b5c67129e1af9315b8650c9e0807e83ec630a82182`.

**P3 follow-up — approval wording:** the [deck introduction](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/offline-move-pool-target-413/docs/superpowers/plans/2026-10-06-moves-phase1-copy.md:722) still says “Pending until reviewed,” although MV-O194 is approved. Remove that stale sentence to keep the approval record consistent. No further review round is needed.

`git diff --check` passed. Targeted Go tests could not start: the read-only sandbox blocked work-directory creation, with `GOCACHE` unset. No files changed. Actual HEAD is `313d9083`; its only addition beyond the reviewed commit is this review’s brief.

**READY**