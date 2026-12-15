# Census and root check — hub-restart-1981

Reviewed `90f9e2d72..c22ac0ea9033f582598c461fcfc0695abf3812ce` against the census card and local `origin/main` at `a4ce5dadab169391abcc880c2530ae3ae2335d41`.

**1 P1, 1 P2, 1 P3.** This is the round-two fix check, within the existing review budget.

## P1 — Blocks merge

### 1. The fixes exceed four code-health allowances

**Invariant — The branch must pass the code-health ratchet.**

I independently counted the changed sites against `.amadan/code-health.tsv`.

| Metric | Allowed | Actual | Evidence |
|---|---:|---:|---|
| `runAdd` — `log.Fatalf` | 16 | 17 | `cli.go:352`, record line 153 |
| `runRoute` — `log.Fatalf` | 18 | 19 | `cli.go:986`, record line 380 |
| `runRoute` — code lines | 519 | 522 | `cli.go:985–987`, record line 2163 |
| `registry_test.go` — code lines | 3,261 | 3,275 | `internal/registry/registry_test.go:1786–1799`, record line 2212 |

All four counts matched their allowances before the fixes.

`internal/codehealth/codehealth_test.go:117–131` fails when any count exceeds its allowance. The branch CI runs this check (`.amadan/ci.d/20-checks@10:47,77`, `.amadan/checks/code-health:27`).

**Failure scenario:** The code-health shard fails even if the new functional tests pass.

**Fix:** Extract shared unit-name validation that returns an error, reuse the existing CLI failure sites, and move the registry regression test into a separate test file. Regenerate the affected census pins.

## P2 — Fix without another general review

### 2. Config sync has a separate named-unit restart path

**Item 3. Same fault family as R1-2 and R2-2 — Every route-selected restart must respect the reserved namespace.**

The claim at `internal/host/agent.go:5250–5254` that every named-unit restart goes through the three guarded helpers is incorrect.

The production config-sync path is:

- `internal/host/agent.go:5899–5900` supplies `productionUnitOps`.
- `internal/host/unitops.go:34–43` supplies `systemctlRestartUnit`.
- `internal/appconfig/unitsync.go:578–589` calls `ops.Restart(unit)`.
- `internal/host/unitops.go:375–382` executes `systemctl restart` directly.

**Important distinction:** `internal/appconfig/stamped.go:98–108` already rejects every name containing `@`. Consequently, this path cannot directly select one of the twelve instance templates. It does admit other reserved names such as `carlos-instance-control.service`, which the new registry regression test explicitly reserves (`internal/registry/registry_test.go:1791`).

A matching declaration remains necessary. The declaration validators accept that name (`internal/appconfig/declarations.go:153–163`, `internal/namedunits/namedunits.go:78–87`).

**Failure scenario:** An existing, declared, deliverable route with a reserved non-template name can receive a config-triggered restart despite the new refusal policy.

**Fix:** Apply `registry.ReservedUnitName` in the stamped-unit planning check before config mutation, and guard `systemctlRestartUnit` at dispatch. Add a regression witness for the config-sync path.

The original unmarked instance-template restart is closed on the paths reviewed.

## P3 — Follow-up

### 3. Two census claims misstate validation ordering

**Invariant — Census claims accurately describe when root accesses state.**

The census card at `docs/superpowers/notes/census-proposal-hub-restart-1981.md:7–8` says both CLI refusals occur before opening the registry.

- `runAdd` opens and reads the registry at `cli.go:311–319`, before the refusal at `351–353`.
- `runRoute` opens the registry and checks forward targets at `cli.go:878–899`, before the refusal at `985–987`.

The changes introduce no additional read. The discrepancy is documentary.

**Fix:** Describe both checks as preceding the unit write and preserving the existing forward-target precedence.

## Root behaviour

| Check | Result |
|---|---|
| Legacy named start | Refused before execution, `agent.go:5376–5381` |
| Named try-restart | Refused before execution, `agent.go:5237–5242` |
| Named restart | Refused before execution, `unitsettle.go:71–73,107–114` |
| Config-sync restart | Separate path, P2 above |
| `carlos-app@` | Unaffected, `internal/activator/backend_unit.go:74,157–167` |
| Bound claims | Unaffected. Already exclude this prefix, `internal/instancectl/claimunit_bound.go:28–31` |
| Ordinary claims | Marked through `claimlaunch_production.go:93–100` |
| `carlos-edge.service` | Unaffected |
| Tenant-named services | Unaffected outside the explicitly reserved prefix |
| `reset-failed` | Appropriate exception for the start-mark invariant. It cannot start a unit. The subsequent restart remains guarded (`legacyrestart.go:86–93`) |

The prefix reserves every name beginning with `carlos-instance`, including independently created services sharing that prefix. This matches the explicit decision in the brief.

The accepted mixed-version window is documented at `internal/host/systemapply.go:1632–1642`. The twelve template changes since round two are comments only. I found no additional termination behaviour change.

## Census verdicts

I independently recalculated all **26 declaration digests, five coverage fingerprints, both record-write pins and all 406 legacy chain seals**. They match.

The following approvals concern the census trust boundary. The functional findings above remain applicable.

### Changed Go units

| Unit | Evidence | Verdict |
|---|---|---|
| `cli.go:runAdd` | 311–319, 348–353 | APPROVE — retain accepted-legacy |
| `cli.go:runRoute` | 878–899, 973–988 | APPROVE — retain accepted-legacy |
| `internal/host/agent.go:systemctlStartUnit` | 5376–5387 | APPROVE — retain accepted-legacy |
| `internal/host/agent.go:systemctlTryRestartUnit` | 5237–5248 | APPROVE — retain accepted-legacy |
| `internal/host/unitsettle.go:systemctlVerb` | 107–119 | APPROVE — retain accepted-legacy |
| `internal/registry/registry.go:Registry.SetUnit` | 2455–2479 | APPROVE — retain accepted-legacy |
| `internal/host/systemapply.go:systemApplier.installUnits` | 1613–1648 | APPROVE — retain accepted-legacy |

The new predicates at `internal/registry/registry.go:588–598` and `internal/host/agent.go:5255–5261` add string checks and error reporting. They introduce no filesystem access, command selection or additional registry query.

### Remaining Go units on the card

| Unit | Evidence | Verdict |
|---|---|---|
| `systemapply.go:productionSysOps` | 214–221 | APPROVE — retain authority D,F,J4 |
| `claimlaunch_production.go:claimLaunchFor` | 87–115 | APPROVE — retain authority C,D,J4 |
| `claimlaunch_production.go:var#1` | 119–125 | APPROVE — frozen accepted-legacy |
| `instancectl/server.go:runWithClaim` | 430–462 | APPROVE — retain authority C,D,G |
| `instancectl/server.go:type Server` | 325–332 | APPROVE — retain accepted-legacy |
| `instancectl/startmarks.go:markStarts` | 72–97 | APPROVE — frozen accepted-legacy |

The marks remain under the fixed root-owned parent (`internal/host/bootstrap.go:121–124`). Directory creation uses mode 0700, and mark creation rejects slash-containing names (`internal/instancectl/startmarks.go:59–67,81–88`). No newly reachable tenant-controlled path was identified.

### External units

All paths are under `internal/host/units/`. Retain the existing accepted-legacy dispositions.

| Unit | Lines reviewed | Verdict |
|---|---:|---|
| `carlos-edge.service` | 12–18, 29–36 | APPROVE |
| `carlos-instance-cmd@.service` | 13–22 | APPROVE |
| `carlos-instance-gen@.service` | 14–23 | APPROVE |
| `carlos-instance-gvisor@.service` | 3–12 | APPROVE |
| `carlos-instance-rootfs-cmd@.service` | 14–23 | APPROVE |
| `carlos-instance-rootfs-gen@.service` | 16–25 | APPROVE |
| `carlos-instance-rootfs-tty@.service` | 12–21 | APPROVE |
| `carlos-instance-rootfs-worker@.service` | 16–25 | APPROVE |
| `carlos-instance-rootfs@.service` | 12–21 | APPROVE |
| `carlos-instance-seed@.service` | 10–19 | APPROVE |
| `carlos-instance-sidecar@.service` | 10–19 | APPROVE |
| `carlos-instance-tty@.service` | 12–21 | APPROVE |
| `carlos-instance@.service` | 10–19 | APPROVE |

I also independently verified byte equality between the shipped gVisor template and the updated measured skeleton plus hardening block.

### Re-pinned envelopes

| Envelope | Evidence | Verdict |
|---|---|---|
| `.` | `cli.go:348–353,973–988` | APPROVE |
| `internal/host` | `agent.go:5237–5261,5376–5387`, `unitsettle.go:107–119`, `systemapply.go:214–221,1613–1648`, `claimlaunch_production.go:87–125`, `layoutleg.go:432–465` | APPROVE |
| `internal/host/units` | All thirteen external units above | APPROVE |
| `internal/instancectl` | `edgefence.go:205–248`, `gen.go:204–225,243–264`, `server.go:325–332,430–462`, `startmarks.go:49–109` | APPROVE |
| `internal/registry` | `registry.go:588–598,2455–2479` | APPROVE |

### Record-write census

| Unit | Verdict | Reason |
|---|---|---|
| `claimLaunchFor` | APPROVE | The wrapper adds a local start mark. The existing `instances` data path remains unchanged. No new record write. |
| `runRoute` | APPROVE | The added refusal precedes mutation. No new record write. |

`internal/provision/hub_restart_1981_census_test.go:13–30` replaces only those two digests and preserves the existing classifications. `plan9_b8_census_test.go:369–372` retains the inventory comparison and policy checks.

## Verification limits

`git diff --check` and formatting checks passed. The checkout and local remote-tracking branch both match the requested commit.

The read-only sandbox prevented targeted Go tests, and network restrictions prevented live amadan verification and recording the verdict on #280. Escalation requests failed. The code-health finding is independently calculated from source and the pinned allowances.

No files were edited, no subagents were spawned and no full suites were run.

**Census — APPROVE**

**Root check — NOT READY**