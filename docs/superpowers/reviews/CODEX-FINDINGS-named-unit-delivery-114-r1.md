Reviewed `17c0b24c5711e03f4737a6436296b4c415759f8f` against `origin/main` at `9bcbab0f`, following the brief at `bec654da`. Round 1 of 3. No files changed or subagents used.

1. **P1 — Brief §2: an agent-writable registry row authorizes root config delivery to an unrelated unit.**

   [planStamped, unitsync.go:118](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/named-unit-delivery-114/internal/appconfig/unitsync.go:118) checks that the unit is loaded and canonical, but never verifies that it belongs to the route’s account, app or host. The registry belongs to the service user ([registryowner.go:42](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/named-unit-delivery-114/internal/host/registryowner.go:42)), and [SetUnit, registry.go:2247](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/named-unit-delivery-114/internal/registry/registry.go:2247) checks only name syntax.

   A box agent can create or alter a ready, addr-backed row to name another loaded service. With no duplicate stamp or unmanaged environment file, root writes that app’s bundle into the service’s environment and restarts it. Main’s release path independently resolves the binding; this new path bypasses that protection.

   **Fix:** verify the complete route-to-unit binding against trusted provisioning evidence or root-owned named-unit declarations before preparing files or restarting. Add a witness that changes only the registry and proves refusal. **Fault family:** agent-controlled registry data granting root authority over systemd units.

2. **P1 — §4.1: carriage returns bypass the base-variable overlap rail.**

   [overlappingNames, baseenv.go:84](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/named-unit-delivery-114/internal/appconfig/baseenv.go:84) splits rendered bytes only on `\n`. Existing [ValidVarValue, materialize.go:23](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/named-unit-delivery-114/internal/appconfig/materialize.go:23) permits `\r`, and rendering writes it verbatim.

   With `CONSOLE_DB` in the base file, a bundle variable `EXTRA` whose value is `ok\rCONSOLE_DB=/data/other.db` passes the new overlap check. Systemd reads a second assignment and lets the bundle override the base-owned setting. I verified this using the installed systemd 257 parser entirely in memory; its parsing logic is also visible at [https://github.com/systemd/systemd/blob/main/src/basic/env-file.c](https://github.com/systemd/systemd/blob/main/src/basic/env-file.c).

   **Fix:** reject carriage returns at input and rendering boundaries, and parse base-file names with systemd-compatible handling of quoted multiline values. The current base parser also mistakes assignment-shaped text inside a multiline value for a name. Add real `SyncUnits` witnesses for both cases. **Fault family:** one owner per variable, with identical assignment interpretation by the guard and systemd.

3. **P1 — Census gate: the target changes root-source fingerprints without a census overlay.**

   The effective appconfig envelope remains `bc5c8fa09ab9…` in [plan14-root-reads-team-scoped-credentials.tsv:12](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/named-unit-delivery-114/internal/provision/testdata/plan14-root-reads-team-scoped-credentials.tsv:12). Recomputing the envelope using the census algorithm reproduces that hash on main, but gives `6b901d4c9efd…` for the target. The chain is unchanged, and the new root-read units have no entries.

   Consequently, [TestPlan14RootReadCensus, plan14_root_reads_test.go:700](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/named-unit-delivery-114/internal/provision/plan14_root_reads_test.go:700) cannot pass this commit. This is a verified source/inventory mismatch, not a reported test execution.

   **Fix:** prepare the claims, proposal overlay and card for the final diff, obtain the required independent verdicts, and run the census checks. **Fault family:** independently approved root-source inventory.

4. **P2 — Brief §6: blocked notices disagree with the unit-backed compatibility path.**

   [stampedForDelivery, stamped.go:48](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/named-unit-delivery-114/internal/appconfig/stamped.go:48) deliberately excludes `Backing=unit` rows, preserving main’s delivery path. [BlockedStamps, syncexec.go:1103](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/named-unit-delivery-114/internal/appconfig/syncexec.go:1103) instead uses `Stamped`.

   A unit-backed socket route carrying its derived unit stamp is therefore reported as blocked by the socket/name rails even though `SyncUnits` delivers through the existing path. Such rows can also affect duplicate-unit notices despite being excluded from `planStamped`.

   **Fix:** use one shared classification for actual stamped delivery and its notices; test both unit backing plus stamp and duplicate combinations. **Fault family:** delivery eligibility and reporting must agree.

5. **P2 — Merge correctness / #449: blocked notices ignore owned-environment isolation.**

   [AwaitingRestart, syncexec.go:1159](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/named-unit-delivery-114/internal/appconfig/syncexec.go:1159) populates `Blocked` before checking bundle ownership. Blocked rows then skip the loop, so they never reach the owned-environment exclusion at line 1233.

   A default-bundle write reports a blocked stamped route bound to a standalone team environment, although that write cannot reach it. The revised #449 test remains valid, but exercises an unstamped route and misses this regression.

   **Fix:** apply owned-environment reachability before emitting blocked notices, while retaining full-box duplicate detection. **Fault family:** a write’s notice must respect standalone environment boundaries.

6. **P2 — Merge correctness / instance overlays: stamped routes hide known resolution failures.**

   The stamped-route return at [syncexec.go:1249](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/named-unit-delivery-114/internal/appconfig/syncexec.go:1249) precedes the instance-overlay load at line 1274. The root pass does load that overlay and refuses delivery on failure ([sync.go:263](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/named-unit-delivery-114/internal/appconfig/sync.go:263)).

   With readable default/environment bundles and an unreadable or corrupt instance overlay, the set-time notice is empty while root cannot deliver.

   **Fix:** resolve the stamped route’s instance layer before treating it as healthy, reporting failures in `Unresolved`. This needs no deferred config-ack change. **Fault family:** notices must account for every config layer the delivery pass requires.

7. **P2 — §3.3 / §4.1: the stale-file warning claims migration succeeded without evidence.**

   [syncexec.go:743](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/named-unit-delivery-114/internal/appconfig/syncexec.go:743) says nothing reads the old file once a stamp exists. But a unit still loading `/data/<host>.config.env` is precisely a case the unmanaged-file guard blocks at [unitsync.go:143](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/named-unit-delivery-114/internal/appconfig/unitsync.go:143).

   The warning can therefore recommend deleting a file the unit still needs on its next restart.

   **Fix:** report that exec delivery has stopped updating the file and require verification that its consumers have migrated before deletion; do not infer successful migration from the stamp. **Fault family:** cleanup advice must reflect established ownership and consumption.

The §4.1 tests use real `SyncUnits` filesystem operations with fake `UnitOps`; they do not exercise the production probe parser. The normal production path already takes the whole-adopt-pass lock, so I found no separate concurrency blocker warranting reversal of the stated deferral.

The change-index polling gate remains intact. Root sweeps now load instance overlays for stamped routes—one listing per app and a read per present overlay—even on unchanged sweeps; newly eligible service/platform apps also join generation polling.

Targeted Go tests could not start because the sandbox refused Go’s work-directory creation. `GOCACHE` remained unset; no full suites ran.

**NOT READY**