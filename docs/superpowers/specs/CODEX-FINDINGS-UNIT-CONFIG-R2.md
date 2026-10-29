| Finding | Disposition | Evidence |
|---|---|---|
| R1-1 | Resolves it | §3.2 rejects templates, instance names and trailing-hyphen prefix names before writing. |
| R1-2 | Resolves it partly | §3.2 validates unit and hostname and checks the delivery directory; the new reaper does not explicitly apply that containment check. |
| R1-3 | Resolves it | §3.2 requires the ownership marker before replacing or deleting the drop-in and refuses unmarked collisions. |
| R1-4 | Resolves it partly | The pending marker recovers ordinary reload/restart failures, but incomplete preparation, overlapping passes and deletion have uncovered recovery gaps below. |
| R1-5 | Resolves it partly | The fixed location and `zz-` ordering address ordinary configurations. Deferring process readback holds; treating a check of configured file ordering as that same readback does not. |
| R1-6 | Resolves it | §3.1’s `stamped()` independently admits ready instance and service routes, including platform rows, across delivery and polling. |
| R1-7 | Resolves it partly | §3.2 refuses duplicate unit names, but distinct systemd aliases can bypass that check. |
| R1-8 | Resolves it | §3.4 restores stamped routes with missing or unreadable bound bundles to `Unresolved`. |
| R1-9 | Resolves it | §3.4 describes the current write accurately and states the supervisor prerequisite; §5 explicitly retains the remote-stamping product gap. |
| R1-10 | Resolves it partly | Both wire types and legacy unit rendering are covered, but the console’s conversion at [apiconfig.go:538](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/internal/console/apiconfig.go:538) still needs to copy `Undelivered`. |
| R1-11 | Resolves it | Superseding cleanup with preservation holds: [syncexec.go:428](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/internal/appconfig/syncexec.go:428) establishes the existing preservation rule. |
| R1-12 | Resolves it partly | Restarting the prepared unit fixes the target mismatch. Declining serialization because individual writes are atomic does not hold for the new shared pending state. |
| R1-13 | Resolves it | The declined reason holds for this checkout: its sole remote is `origin=https://amadan.net/carlos/platform`; the cited AGENTS topology is outdated. |
| R1-14 | Resolves it | The revised references correctly identify `unitRail`, `backingRail`, the provisioning refusal and the route documentation paragraph. A separate test-location error remains below. |

**R2-1 — P1 — §3.2: The reaper bypasses the new filesystem-containment check.**

The `Lstat` requirement applies before delivery to a stamped route. Reaping instead scans directories for units with **no** route. If `retired.service.d` is a symlink to another directory containing a marker-bearing `zz-carlos-env.conf`, following the specified scan and removal deletes the target directory’s file. The marker proves the chosen content ownership convention; it does not prove location.

Evidence: the [delivery rail](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/docs/superpowers/specs/2026-09-07-named-unit-config-delivery-design.md:201) and [reaping algorithm](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/docs/superpowers/specs/2026-09-07-named-unit-config-delivery-design.md:277) have different entry conditions.

**Correction:** Apply containment and non-symlink checks to every reaping candidate before reading ownership evidence or removing either file. Test an orphaned symlinked directory with a marked file outside the permitted directory.

**R2-2 — P2 — §3.2: A pending marker does not establish that preparation succeeded.**

The marker is written before the files, but its presence alone authorizes reload and restart. If an env-file write fails, or a pass dies before completing both files, that marker describes unfinished preparation. On a subsequent pass, bundle resolution can fail while the marker remains; the specified marker loop still restarts and can clear it.

The proposed `syncHost` result—whether it wrote—also cannot distinguish unchanged success from rendering failure or a key-loss refusal. Installing a new drop-in after either failure can restart against an absent or stale env file.

Evidence: [the proposed return value](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/docs/superpowers/specs/2026-09-07-named-unit-config-delivery-design.md:169), [marker steps 1–4](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/docs/superpowers/specs/2026-09-07-named-unit-config-delivery-design.md:245), and existing refusal/error returns at [sync.go:376](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/internal/appconfig/sync.go:376), [sync.go:396](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/internal/appconfig/sync.go:396) and [sync.go:425](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/internal/appconfig/sync.go:425).

**Correction:** Separate successful preparation from “bytes changed,” and distinguish preparation pending from application pending. Restart only after both files have been successfully prepared for a currently eligible, non-refused route. Test interruption between each write, failed rendering and a pending unit that subsequently becomes unresolved or duplicated.

**R2-3 — P2 — §§3.2, 4: One pass can erase another pass’s pending restart.**

A permitted interleaving is:

1. Pass A prepares version 1 and successfully restarts the unit, then pauses before clearing the marker.
2. Pass B writes the same marker, prepares version 2, and fails its daemon-reload.
3. Pass A removes the marker.

The process still runs version 1. Disk holds version 2. The next pass sees equal bytes and no pending work, so the change is permanently consumed.

Evidence: [unconditional marker removal on success](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/docs/superpowers/specs/2026-09-07-named-unit-config-delivery-design.md:255) and [explicitly permitted overlap](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/docs/superpowers/specs/2026-09-07-named-unit-config-delivery-design.md:429). Atomic rename does not make this sequence atomic.

**Correction:** Serialize the config transaction across processes, including preparation, reaping, reload, restart and acknowledgment; alternatively specify an equally complete concurrency protocol. A lock inside `Sync` need not change the service files. The repository already uses cross-process locking for restart state at [restart.go:602](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/internal/host/restart.go:602). Add the interleaving above as a regression test.

**R2-4 — P2 — §3.2: Reaping consumes the evidence needed to retry a failed reload.**

Reaping removes both the drop-in and its pending marker before daemon-reload. If reload fails or the pass stops before it runs, the next pass finds neither file and requests no reload. Systemd can retain the removed `EnvironmentFile=` setting, contrary to the stated post-unstamp behavior. An unstamped but still-present route also retains its root env file, allowing subsequent starts to read that stale file.

Evidence: [reaping and its promised result](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/docs/superpowers/specs/2026-09-07-named-unit-config-delivery-design.md:277), [env-file retention for live rows](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/internal/appconfig/sync.go:223), and systemd’s distinction between disk configuration and the manager’s loaded configuration. [systemctl documentation](https://raw.githubusercontent.com/systemd/systemd/main/man/systemctl.xml)

**Correction:** Persist reload-only work before deletion and clear it only after successful reload. It must survive removal of the per-unit files and must never authorize restarting the now-unowned unit.

**R2-5 — P2 — §3.2: Systemd aliases bypass the one-route-per-unit refusal.**

Two routes can name `relay.service` and `relay-alias.service`, where the latter aliases the former. Both names pass the new rail and are unequal, but identify one service. Systemd considers drop-ins under aliases as well as the canonical name; the design can therefore accept conflicting configurations and restart the same process twice.

Evidence: [the accepted name shape](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/docs/superpowers/specs/2026-09-07-named-unit-config-delivery-design.md:205), [duplicate refusal](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/docs/superpowers/specs/2026-09-07-named-unit-config-delivery-design.md:234), and [systemd’s alias and drop-in rules](https://raw.githubusercontent.com/systemd/systemd/main/man/systemd.unit.xml).

**Correction:** Resolve names to systemd unit identity before checking uniqueness and preparing files, or explicitly refuse aliases. Bind ownership, pending work and restart deduplication to that identity. Test two accepted names for one service.

**R2-6 — P2 — §§3.2, 3.4: New deterministic refusals still render as “all clear.”**

Two stamped routes naming the same unit, with readable bundles, are refused by the root pass. Yet §3.4 lists neither anywhere because their bundles load. A stamped template or instance name rejected by the new root rail has the same outcome. These failures are already knowable from the registry available to the console; they require no delivered-generation readback.

Evidence: [root refusals](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/docs/superpowers/specs/2026-09-07-named-unit-config-delivery-design.md:201), [healthy-bundle silence](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/docs/superpowers/specs/2026-09-07-named-unit-config-delivery-design.md:324), and [the renderer’s empty-result return](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/appconfig_cli.go:103).

**Correction:** Share deterministic delivery validation with the notice calculation and expose refused stamped routes with an accurate reason. Check conflicts against the full local route list, while disclosing only the requesting account’s routes. Bundle resolution alone must not qualify a stamped route for silence.

**R2-7 — P2 — §§3.1, 3.2: `stamped()` admits hibernating socket routes that the design assumes cannot exist.**

A stamped route is not addr-backed by construction. `carlos add` accepts `--socket`, `--hibernate` and `--unit` together; `unitRail` checks only the backing conflict. Such a route passes the new `stamped()` predicate. Its config moves out of exec delivery, while the pending-marker path can start its named unit unconditionally despite the route being hibernating.

Evidence: [the predicate](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/docs/superpowers/specs/2026-09-07-named-unit-config-delivery-design.md:137), [the false construction claim](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/docs/superpowers/specs/2026-09-07-named-unit-config-delivery-design.md:273), [CLI flags](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/cli.go:76), [route construction](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/cli.go:195), and [unitRail](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/cli.go:1524). The cited provisioning check applies to instance records, not every registry-writing door.

**Correction:** Define and enforce the supported upstream/lifecycle combinations at the root boundary and relevant CLI doors. Either refuse this combination visibly or specify its delivery and wake semantics. Test the CLI-constructible shape.

**R2-8 — P2 — §§3.2, 3.3: The retained legacy file can restore a secret after it is unset.**

Consider a stamped unit already reading `/data/<host>.config.env`, containing `TOKEN=old`. The revision freezes that file and appends the new root env file through its drop-in. Setting `TOKEN=new` works because the later assignment wins. Unsetting `TOKEN` then removes it from the new file, leaving `TOKEN=old` effective again after restart.

Evidence: [the additive EnvironmentFile directive](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/docs/superpowers/specs/2026-09-07-named-unit-config-delivery-design.md:180), [explicit preservation of a supervisor-read legacy file](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/docs/superpowers/specs/2026-09-07-named-unit-config-delivery-design.md:293), and [systemd’s environment-file merge semantics](https://raw.githubusercontent.com/systemd/systemd/main/man/systemd.exec.xml).

**Correction:** Preserve the legacy file as ruled, but define how the managed unit stops receiving frozen Carlos values from it. Specify removal semantics during ownership transfer without indiscriminately dropping unrelated operator configuration. Test set, rotate and unset across that transfer.

**R2-9 — P3 — §6: The claimed restart-arm test location is wrong.**

The spec says `restart_test.go` covers the stamped restart arm for release adoption. That file exercises restart requests. The named-unit dispatch and release-adoption tests are in `agent_test.go`.

Evidence: [the claim](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/docs/superpowers/specs/2026-09-07-named-unit-config-delivery-design.md:519), [TestMakeRestartRouteRestartsTheUnitARouteNames](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/internal/host/agent_test.go:636), and [TestAdoptPassRestartsANamedUnitOnAdoption](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/internal/host/agent_test.go:730).

**Correction:** Cite `internal/host/agent_test.go`. For an exact declaration reference, also change §1’s `execAddrCandidate` pinpoint from `syncexec.go:509` to [syncexec.go:512](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/internal/appconfig/syncexec.go:512).

**Verdict: request changes.**