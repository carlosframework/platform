Reviewed `948b9df6766736d97ec0f4f2ac1c284cc9553dea`. These are plan-level findings; no files were changed or implementation tests run. The later copy-deck commit is excluded.

| R1 finding | Disposition | Evidence |
|---|---|---|
| 1. Binary polling/stopping of rootfs commands | Fixed | Runtime-aware polling, stopping and cgroup proof are assigned together. [Plan 2:2851](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-rootfs-apps/docs/superpowers/plans/2026-10-24-rootfs-apps-2-box-isolation.md:2851) |
| 2. Cold release outlives its lease | Fixed | Ownership gates, deadline supervision and stop/proof retries cover cold wakes and swaps. [Plan 3:726](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-rootfs-apps/docs/superpowers/plans/2026-10-24-rootfs-apps-3-lifecycle.md:726) |
| 3. Box public/global addresses reachable | Fixed | Local-address denies precede readiness, refresh periodically and have behavioural probes. [Plan 2:2120](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-rootfs-apps/docs/superpowers/plans/2026-10-24-rootfs-apps-2-box-isolation.md:2120) |
| 4. Failed revocation leaves access open | Fixed | Root persists pending changes; the agent retries unsettled requests, including empty ones. [Plan 5:613](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-rootfs-apps/docs/superpowers/plans/2026-10-24-rootfs-apps-5-egress-allow.md:613), [Plan 5:831](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-rootfs-apps/docs/superpowers/plans/2026-10-24-rootfs-apps-5-egress-allow.md:831) |
| 5. Successor lowers overlap memory limit | Fixed | Generation, worker and command starts preserve populated parent limits. [Plan 2:1036](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-rootfs-apps/docs/superpowers/plans/2026-10-24-rootfs-apps-2-box-isolation.md:1036) |
| 6. Parser rejects stop/reset | Fixed | Launch and termination shapes are distinct. [Plan 2:1586](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-rootfs-apps/docs/superpowers/plans/2026-10-24-rootfs-apps-2-box-isolation.md:1586) |
| 7. Explicit argv loses working directory/PATH | Fixed | Explicit commands inherit the selected image’s web environment and working directory. [Plan 2:1044](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-rootfs-apps/docs/superpowers/plans/2026-10-24-rootfs-apps-2-box-isolation.md:1044) |
| 8. Unused SQLite database prevents restart | Fixed | First wake creates the placeholder under its lease and subsequently replicates it. [Plan 3:452](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-rootfs-apps/docs/superpowers/plans/2026-10-24-rootfs-apps-3-lifecycle.md:452) |
| 9. Concurrent first ships establish different kinds | Fixed | Create-only kind establishment precedes artifact publication on both ship paths. The ship/create race below is separate. [Plan 1:599](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-rootfs-apps/docs/superpowers/plans/2026-10-24-rootfs-apps-1-ship.md:599) |
| 10. Concurrent interactive admissions succeed | Fixed | Hub reservation precedes admission; reserved IDs count as live. [Plan 6:793](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-rootfs-apps/docs/superpowers/plans/2026-10-24-rootfs-apps-6-interactive.md:793) |
| 11. Run chunks exceed frame limit | Fixed | Run-specific framing accommodates a full chunk and header at both ends. [Plan 6:163](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-rootfs-apps/docs/superpowers/plans/2026-10-24-rootfs-apps-6-interactive.md:163), [Plan 6:1229](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-rootfs-apps/docs/superpowers/plans/2026-10-24-rootfs-apps-6-interactive.md:1229) |
| 12. Fleet pickup lacks boot identity | Fixed | Defined hello, pickup acknowledgement and record readback distinguish boot identity from incarnation. [Plan 6:1271](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-rootfs-apps/docs/superpowers/plans/2026-10-24-rootfs-apps-6-interactive.md:1271) |
| 13. Fleet-owner publication cannot be retried | Fixed | Same-owner creation retries repair publication before responding. [Plan 4:592](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-rootfs-apps/docs/superpowers/plans/2026-10-24-rootfs-apps-4-console-and-docs.md:592) |
| 14. Slice assertion contradicts composite templates | Fixed | Ordinary templates, composite drop-ins and effective slice checks are tested separately. [Plan 5:573](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-rootfs-apps/docs/superpowers/plans/2026-10-24-rootfs-apps-5-egress-allow.md:573) |

New findings:

1. **P2 — JIT cleanup can leave the next command using cached JIT settings. Plan 2 Task 5; consumed by Plan 6.**  
   Cleanup deletes the JIT drop-in without assigning a daemon reload. The next non-JIT command finds no file to remove, so `writeJITDropIn` reports no change and startup skips reload. If systemd retains that unit in memory—for example, through an IPC reference—it still has `MemoryDenyWriteExecute=no`. The command starts with that setting, then the post-start check kills it. Loaded unit configuration requires an explicit reload: [https://www.freedesktop.org/software/systemd/man/257/systemd.unit.html](https://www.freedesktop.org/software/systemd/man/257/systemd.unit.html).

   Evidence: the reload condition at [Plan 2:1013](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-rootfs-apps/docs/superpowers/plans/2026-10-24-rootfs-apps-2-box-isolation.md:1013), cleanup at [Plan 2:1040](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-rootfs-apps/docs/superpowers/plans/2026-10-24-rootfs-apps-2-box-isolation.md:1040). The test plants an existing file, which misses this already-deleted-file case.

   **Smallest fix:** require a successful reload after removal or before reuse. Test JIT start → cleanup → non-JIT start while retaining the loaded unit.

2. **P2 — Instance creation can race first-kind establishment. Plan 1 Task 3; Plan 4 Tasks 2/3/5.**  
   Even after correcting finding 3 below, pause the first rootfs ship after its zero-instance check and kind-marker publication, before its manifest publication. Instance creation reads no release, classifies the app as binary and writes an immutable binary record. The rootfs ship then finishes successfully, leaving an instance that cannot serve the app. The new marker protects competing ships but is invisible to `AppKind` and instance minting.

   Evidence: manifest-only `AppKind` and marker publication at [Plan 1:597](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-rootfs-apps/docs/superpowers/plans/2026-10-24-rootfs-apps-1-ship.md:597); no-release classification at [Plan 4:216](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-rootfs-apps/docs/superpowers/plans/2026-10-24-rootfs-apps-4-console-and-docs.md:216); record stamping at [Plan 4:376](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-rootfs-apps/docs/superpowers/plans/2026-10-24-rootfs-apps-4-console-and-docs.md:376).

   **Smallest fix:** coordinate first-kind establishment and instance creation through a common mutation boundary, rechecking under that coordination. Creation must honour the marker while publication is incomplete. Test both interleavings.

3. **P2 — The first-rootfs-ship refusal is wired into an unreachable path. Plan 4 Task 5.**  
   Task 5 places its check beside `CheckShipProgram`, before the existing `release.Ship` call. Plan 1’s rootfs branch calls `shipRootfsParts` and returns before reaching that code. Consequently, shipping rootfs over existing binary instances bypasses the new refusal.

   Evidence: placement at [Plan 4:515](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-rootfs-apps/docs/superpowers/plans/2026-10-24-rootfs-apps-4-console-and-docs.md:515), early return at [Plan 1:1021](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-rootfs-apps/docs/superpowers/plans/2026-10-24-rootfs-apps-1-ship.md:1021).

   **Smallest fix:** put the refusal in `shipRootfsParts`, after its identical-reship short circuit and before `ShipSpooled`. Retain the specified real-door test.

4. **P2 — Rootfs startup bypasses the egress readiness hook. Plan 5 Task 7; Plan 3 Tasks 10/11.**  
   The hook is assigned only to binary `spawnUnitFrom` and seed execution. Rootfs web startup uses a separate function, and release commands execute before web startup. A deployment introducing a granted private database can therefore run its migration before the next egress pass opens access. A fast connection failure is recorded as a failed release build despite valid configuration.

   Evidence: hook sites at [Plan 5:747](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-rootfs-apps/docs/superpowers/plans/2026-10-24-rootfs-apps-5-egress-allow.md:747), separate rootfs launch sequence at [Plan 2:2585](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-rootfs-apps/docs/superpowers/plans/2026-10-24-rootfs-apps-2-box-isolation.md:2585), release-before-web ordering and failure treatment at [Plan 3:818](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-rootfs-apps/docs/superpowers/plans/2026-10-24-rootfs-apps-3-lifecycle.md:818).

   **Smallest fix:** invoke the bounded readiness pass before rootfs launches, including release commands. Test ordering with the periodic pass deliberately delayed.

5. **P2 — The first copy gate cannot parse its supplied deck. Plan 1 Task 1.**  
   The proposed regular expression accepts exactly two digits after `C`; the requested commit’s deck contains 36 three-digit IDs, `RFS-4-C100` through `C135`. It also contains `struck` rows, while the reused parser accepts only `pending` and `approved`. The required initial passing gate therefore fails before copy review.

   Evidence: regex and parser wiring at [Plan 1:243](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-rootfs-apps/docs/superpowers/plans/2026-10-24-rootfs-apps-1-ship.md:243), three-digit inventory at [Plan 4:1263](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-rootfs-apps/docs/superpowers/plans/2026-10-24-rootfs-apps-4-console-and-docs.md:1263), parser restrictions at [approved_moves_copy_test.go:192](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-rootfs-apps/approved_moves_copy_test.go:192).

   **Smallest fix:** accept canonical two- and three-digit IDs, and reconcile struck rows before the first parser invocation. Exercise the actual deck.

6. **P2 — Plan 1’s compatibility test contradicts Plan 2’s staging change. Plan 1 Task 2; Plan 2 Task 3.**  
   `TestAdoptStagesNothingFromARootfsOnlyManifest` calls the current `ensureStaged` and requires no artifact to be staged. Plan 2 changes that same path to select and stage the rootfs artifact on ARM64. The helper receives no route runtime with which to distinguish the test’s alleged binary row. On other architectures, the newly required missing-artifact key also contradicts the test’s expected error string.

   Evidence: retained test at [Plan 1:466](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-rootfs-apps/docs/superpowers/plans/2026-10-24-rootfs-apps-1-ship.md:466), staging changes at [Plan 2:671](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-rootfs-apps/docs/superpowers/plans/2026-10-24-rootfs-apps-2-box-isolation.md:671), actual helper at [adopt.go:2315](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-rootfs-apps/internal/release/adopt.go:2315).

   **Smallest fix:** test old-adopter compatibility against frozen old behaviour. Test current binary-row rejection at the adoption layer that actually receives the row.

**Verdict: accept with fixes.**