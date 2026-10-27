# Census review rootfs-apps-3, round 2 (Astra, at 46cd42f2)

Round 1 census **P1-1: resolved in source**—the supplied generation tier now reaches root unchanged; the regression checks both the request and returned generation. Round 1 had no P2s.

The **160 unchanged approvals from round 1 stand**: 137 units, 14 envelopes and nine record-write re-pins. The remaining rows are below. `legacy` means `accepted-legacy`; line numbers refer to code commit `46cd42f2`.

| Unit | Class/disposition | Verdict | Lines read |
|---|---|---|---|
| `internal/activator/rootfs.go:ExecBackend.spawnRootfs` | body / legacy | APPROVE | 331–431 |
| `internal/activator/rootfs.go:ExecBackend.startRootfs` | body / legacy | APPROVE | 286–317 |
| `internal/activator/rootfs.go:ExecBackend.startStagedRootfs` | new / legacy | APPROVE | 253–279; `rootfs_staged_test.go` 376–395 |
| `internal/activator/genbackend.go:ExecBackend.StartStaged` | reads / legacy | APPROVE | 236–275; `rootfs.go` 253–279 |
| `internal/activator/activator.go:Service.doWake` | reads / legacy | **REJECT — P1-1, P1-2** | 2480–2666; marker paths below |
| `internal/activator/rootfsmarker.go:Config.rootfsMarkerKey` | new / legacy | APPROVE | 52–61 |
| `internal/activator/rootfsmarker.go:ExecBackend.RootfsInitialized` | new / legacy | APPROVE | 146–160 |
| `internal/activator/rootfsmarker.go:ExecBackend.rootfsPendingPath` | new / legacy | APPROVE | 162–173 |
| `internal/activator/rootfsmarker.go:ExecBackend.BeginRootfsFirstBoot` | new / legacy | **REJECT — P1-2** | 175–201 |
| `internal/activator/rootfsmarker.go:ExecBackend.SettleRootfsFirstBoot` | new / legacy | **REJECT — P1-1** | 203–235 |
| `internal/activator/rootfsmarker.go:syncDirBestEffort` | new / legacy | **REJECT — P1-2** | 237–244 |
| `internal/activator/rootfsmarker.go:SplitBackend.RootfsInitialized` | new / legacy | APPROVE | 246–254 |
| `internal/activator/rootfsmarker.go:SplitBackend.BeginRootfsFirstBoot` | new / legacy | APPROVE | 256–261 |
| `internal/activator/rootfsmarker.go:SplitBackend.SettleRootfsFirstBoot` | new / legacy | APPROVE | 263–268 |
| `internal/activator/rootfsmarker.go:SplitBackend.execMarker` | new / legacy | APPROVE | 270–276 |
| `internal/activator/rootfsmarker.go:Service.rootfsFirstBoot` | new / legacy | **REJECT — P1-1, P1-2** | 97–129 |
| `internal/activator/rootfsmarker.go:Service.settleRootfsFirstBoot` | new / legacy | **REJECT — P1-1, P1-2** | 131–144; 208–244 |
| `internal/provision/reconcile.go:Reconcile` | reads / legacy | APPROVE | 1396–1433, 1522–1620 |
| `internal/activator` | envelope / re-pin | **REJECT — P1-1, P1-2** | Changed units above; `rootfs_service.go` 323–335; changed tests |
| `internal/provision` | envelope / re-pin | APPROVE | `reconcile.go` above; `reconcile_rootfs_backstop_test.go` 16–150; `rootfs_apps_4_census_test.go` 41–90 |
| `internal/release` | envelope / re-pin | APPROVE | `rootfs_ship.go` 184–225; `systempointer.go` 256–374; `systempublication.go` 32–48; changed callers and tests |
| `internal/provision/reconcile.go:Reconcile` | record-write re-pin / key-site | APPROVE | 1396–1433, 1536–1599 |
| `internal/activator/rootfsmarker.go:ExecBackend.SettleRootfsFirstBoot` | new record-write entry / nonrecord, `sel:Put` | **REJECT — P1-1** | 208–235 |

The forwarding helpers’ dispositions are correct; the rejected behavior resides in the delegated implementation. The marker write is correctly classified as `nonrecord`.

**P1-1 — A conditional-write conflict does not prove the first-boot marker exists.**

- **Evidence:** [rootfsmarker.go:226](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-3/internal/activator/rootfsmarker.go:226) accepts every `release.ErrCASConflict` as confirmation, then removes the pending record. The production store maps both HTTP 412 and HTTP 409 to that error: [store.go:891](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-3/internal/release/store.go:891), [store.go:1004](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-3/internal/release/store.go:1004). A 409 conditional-request conflict requires retry; it does not establish that an object exists.
- **Failure scenario:** A marker PUT returns a 409 without a committed marker. The pending record is deleted and the instance starts. Subsequent warm wakes have nothing pending, so they never repair the missing marker. If the database and replica are subsequently lost, a replacement box treats this served lifetime as uninitialized and boots it empty.
- **Fix:** On a CAS conflict, read the exact marker key and require a successful read before clearing pending state or permitting a start. An absent or unreadable marker must retain the obligation and refuse. Cover conflict-with-object, conflict-without-object and failed confirmation reads.
- **Fault family:** Database continuity—“never boot empty after serving”; bucket confirmation must establish durable evidence for the lifetime.

**P1-2 — The pending first-boot record is not reliably durable before database placement.**

- **Evidence:** [rootfsmarker.go:186](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-3/internal/activator/rootfsmarker.go:186) creates the pending directory. After syncing the file, `BeginRootfsFirstBoot` calls `syncDirBestEffort`, which ignores directory-open and sync errors at [rootfsmarker.go:239](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-3/internal/activator/rootfsmarker.go:239). It also never syncs `DataDir` to persist a newly created pending directory. Nevertheless, [rootfsmarker.go:122](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-3/internal/activator/rootfsmarker.go:122) proceeds to place the database.
- **Failure scenario:** Pending-state directory persistence fails, database placement succeeds, and the machine crashes before the bucket marker is confirmed. After reboot, the database can survive while the pending entry does not. `Restore` treats that database as warm at [backend_exec.go:862](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-3/internal/activator/backend_exec.go:862); settlement returns success for the absent pending file at [rootfsmarker.go:213](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-3/internal/activator/rootfsmarker.go:213). The instance can then serve without the cross-box marker.
- **Fix:** Require successful persistence of the pending file, its directory entry and any newly created parent-directory entry before placing the database. Propagate persistence failures. Alternatively, make warm starts independently establish marker confirmation. Add failure-injection and restart tests covering lost pending state.
- **Fault family:** Database continuity—“never boot empty after serving”; the local obligation must survive every crash boundary before bucket confirmation.

**P2:** None.

**P3 — The card understates its inventory by two units.**

[The count at line 25](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-3/docs/superpowers/notes/census-proposal-rootfs-apps-3.md:25) says 153, but its enumerated classes total **155**: 31 body, 41 sites, 65 new, 17 reads and one quiet. With 17 envelopes and 11 record-write entries, this review covers 183 rows. Correct the summary as follow-up; this does not require another round. Fault family: review-inventory bookkeeping.

The fleet-owner classifier remains approved: it admits only the exact validated account/fleet key, create-only `Put`, and a strictly decoded body naming that account and fleet (`fleetowner_classifier.go:28–48`; `mutation_classifier.go:101–155`). The ten original record-write re-pins retain their targets, kinds and classes. Reconcile’s additional marker read only adds refusals before minting.

Both new P1s continue the whole-branch round-1 database-continuity finding. **Stopping rule 2 applies across those reviews.** The choices are to gate initialization on pre-established durable evidence, cut automatic empty-database initialization, or enforce the invariant in one place with crash and conflict tests. I recommend the third; the author should obtain that choice before another fix cycle.

Validation was source inspection and `git diff --check`. Targeted census tests could not start because the sandbox refused Go’s work-directory creation. No files were edited, no subagents were spawned, no full suites ran, and no verdict was posted to #280.

**NOT READY**