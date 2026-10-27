# Whole-branch review rootfs-apps-3, round 2 (Astra, at 46cd42f2)

- R1 P1-1, database continuity: **partly resolved** — the bucket marker covers replacement boxes, but crash recovery can bypass its creation.
- R1 P1-2, mixed versions: **resolved within the accepted scope** — fresh candidates require v0.29.0, and stripped runtime records are refused.
- R1 P1-3, promotion snapshot race: **resolved** — preparation and publication carry the judged pointer’s ETag.
- R1 P2-4, rollback override audit: **resolved** — the unreserved rollback forwards the complete options.

1. **P1 — First-boot recovery can still serve without a bucket marker.**

   [rootfsmarker.go:186](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-3/internal/activator/rootfsmarker.go:186) creates the pending directory without syncing its parent. The subsequent directory sync silently discards errors ([line 239](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-3/internal/activator/rootfsmarker.go:239)). Consequently, returning success does not establish durable pending evidence before database placement.

   **Failure scenario:** power fails after placeholder placement but before bucket-marker confirmation. The database survives, but the pending directory or entry does not. The warm wake calls settlement, which returns success on a missing pending file ([line 213](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-3/internal/activator/rootfsmarker.go:213)); it starts without reading or writing the bucket marker. If this box subsequently disappears without a usable replica, a replacement can initialize the served lifetime empty.

   **Fix:** confirm the bucket marker before placing the database, accepting operator repair after an interrupted initialization; alternatively, make pending-record creation durably ordered, propagate sync failures, and test crash recovery between every persistence step.

   **Fault family:** database continuity—“never boot empty after serving.” Carried forward from R1 P1-1.

2. **P1 — The mixed-version guard suppresses valid static and upstream-backed routes.**

   [reconcile.go:1412](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-3/internal/provision/reconcile.go:1412) treats every runtime-less record of a rootfs app as stripped by an older console. It never checks whether the record starts a process.

   The create door deliberately permits static and upstream-backed records without runtime ([apiinstances.go:1640](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-3/internal/console/apiinstances.go:1640)); the static case is explicitly tested ([rootfs_test.go:628](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-3/internal/console/rootfs_test.go:628)).

   **Failure scenario:** create an upstream-backed route for a rootfs app. Creation succeeds, but every reconciliation skips its missing row at [reconcile.go:1538](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-3/internal/provision/reconcile.go:1538). The route never becomes available.

   **Fix:** restrict the stripped-runtime check to socket-backed instance records (`DerivesPaths()`), and cover both permitted record classes through creation and reconciliation.

   **Fault family:** INV-6—preserving non-rootfs route behavior.

3. **P2 — Mixed-version refusal gives the wrong diagnosis and remedy.**

   [rootfs.go:193](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-3/internal/console/rootfs.go:193) rejects a placement containing any fresh below-floor box, but [line 226](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-3/internal/console/rootfs.go:226) reports that none of its boxes can run rootfs.

   **Failure scenario:** one ready v0.29.0 box and one fresh v0.28.x box. The message incorrectly describes the ready box and omits the requirement to upgrade every fresh candidate. The region path has the same problem.

   **Fix:** distinguish insufficient lifecycle versions from absence of a ready box; identify the blocking versions and required floor.

   **Fault family:** accurate operator diagnosis of compatibility refusals.

The database-continuity family recurs in rounds 1 and 2, triggering stopping rule 2. Before another patch, choose: refuse interrupted initialization, cut automatic initialization, or enforce one durable initialization protocol with crash tests. I recommend the first option.

Reviewed through `46cd42f2`. No files changed or subagents spawned. Targeted tests could not start because the sandbox denied Go’s build-directory creation; no full suites ran.

NOT READY