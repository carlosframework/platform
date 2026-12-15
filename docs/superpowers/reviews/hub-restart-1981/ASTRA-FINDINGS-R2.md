# Round 2 review — hub-restart-1981

Reviewed `origin/main..HEAD` at `90f9e2d72e658d15a1044a491733259a75ff37c0`, against `a4ce5dadab169391abcc880c2530ae3ae2335d41`.

**0 P1, 3 P2, 1 P3.** All three round-one P1 findings are resolved.

## P1 — Blocks merge

None.

## P2 — Fix without another review round

### 1. Automatic rollback can still leave the marks requirement enabled

**Item 4. Same fault family as R1-4.** The marks requirement must follow the running control service's capabilities.

The cleanup at `internal/host/systemapply.go:1623–1635` works when the installer itself contains this change. The first upgrade from an older release runs the older installer.

The relevant sequence is:

1. The installed binary runs `system apply` (`internal/host/units/carlos-system-update.service:61`). The candidate supplies staged files through `bootstrap` (`systemapply.go:1465–1482`).
2. The old installer replaces the binary, installs the new units and restarts control (`origin/main:internal/host/systemapply.go:814–840`). New control creates the directory (`internal/instancectl/server.go:458–462`).
3. The health gate fails. The old installer restores the previous units and restarts the previous control (`origin/main:internal/host/systemapply.go:849–850,2167–2185,2345`). It has no `clearStartMarks`.
4. A subsequent upgrade during the same boot again runs the old installer. It loads the new conditions while old control still serves requests.

An unmarked start in that window can be skipped. The legacy handler can return success with an empty invocation ID (`origin/main:internal/instancectl/server.go:1130–1151`).

The new ordering test (`internal/host/systemapply_test.go:499–525`) exercises only the new installer.

**Fix:** Tie activation of the marks requirement to the lifetime of a mark-capable control service, independently of the installing binary. Add a regression test covering an old installer, failed first upgrade, automatic rollback and subsequent upgrade without reboot.

### 2. Legacy named-unit restart paths can still select instance templates

**Item 2. Same fault family as R1-2.** Every authorised start of an edge-bound instance unit must receive a mark.

The ordinary claim launch is fixed. A separate path remains through operator-stamped route units.

- `internal/registry/registry.go:571–585,2443–2452` accepts names such as `carlos-instance@shop.example.com.service`.
- `internal/host/claimunit_policy.go:159–170` bypasses the claim shape check on legacy boxes.
- `internal/host/rootrestart.go:466–478,548–550` passes the stamped name to the legacy rollback start or restart.
- `internal/host/agent.go:5360–5367` and `internal/host/unitsettle.go:71–73,107–114` invoke raw systemctl.

With the directory present and the mark absent, a rollback that attempts to restore such a stopped unit can receive a successful systemctl response while the unit remains inactive.

This requires an operator-stamped instance name. Ordinary exec-backed routes do not take this path.

**Fix:** Reserve the instance-template namespace at the named-unit dispatch boundary, including existing registry entries. Reject these bindings explicitly and test the refusal. `internal/instancectl/claimunit_bound.go:28–31` already establishes that distinction for bound claims.

### 3. Worker recovery remains untested

**Item 6. Same fault family as R1-6.** Regression tests must detect a broken restart-to-recovery sequence.

`internal/instancectl/startmarks_linux_test.go:19–49` still manually issues both starts, deletes the marks and manually issues both starts again.

The test establishes marking and Linux build isolation. It would remain green if the new agent stopped scheduling workers after a successful startup sweep.

The reminder wiring and egress witnesses are now present (`internal/host/agent_layout_test.go:347–390`, `internal/instancectl/startmarks_test.go:209–219`).

**Fix:** Extend the worker fixture through a successful startup sweep and the activator's resident scheduling. Observe the worker start without issuing the second `/start` request from the test.

## P3 — Follow-up

### 4. Eleven templates retain contradictory restart comments

**Item 7. Same fault family as R1-7.** Unit comments must accurately explain the restart mechanism.

`internal/host/units/carlos-instance@.service:10–19` and `carlos-instance-rootfs-worker@.service:16–25` still describe stop-only coupling immediately before explaining that `BindsTo=` propagates a restart. The same wording remains in nine other templates.

An operator reading the original explanation could incorrectly conclude that the conditions are unnecessary.

**Fix:** Remove the obsolete explanation and retain the new account of restart propagation and marking.

## Other round-one dispositions

| Item | Result |
|---|---|
| GVisor measured skeleton | Resolved. Independently verified byte equality with the shipped template. |
| Ordinary claim launch | Resolved. The production wrapper survives dispatch and precedes systemctl. |
| Linux-only worker fixture | Resolved. The test and its fixture have matching Linux build constraints. |
| Generation cleanup | Resolved. Both cleanup paths remove the mark without requesting a reload solely for that removal. |
| Reminder and egress wiring | Resolved. Both production wrappers have witnesses. |
| New-agent startup ordering | No additional skipped-start ordering found for requests served by newly started control. |

The repeated findings engage the repository's two-round stopping rule. I recommend enforcing the marking invariant at a single boundary and rejecting reserved instance names in generic named-unit dispatch. No further general review round is needed.

## Census verdicts

I independently recalculated all 20 declaration digests, all three coverage fingerprints and the legacy seal chain. They match the proposal.

The parent directory is root-owned (`internal/host/bootstrap.go:124`). The marks directory is created with mode 0700. Mark creation rejects slash-containing names, generation removal requires parsed unit names, and the egress restart names come from kernel cgroups (`internal/instancectl/egress_cgroup_linux.go:54–89`).

The following approvals concern the census trust boundary. The functional findings above remain applicable.

### Go units

| Unit | Lines reviewed | Verdict |
|---|---|---|
| `internal/host/systemapply.go:productionSysOps` | 214–221 | APPROVE — retain authority D,F,J4 |
| `internal/host/systemapply.go:systemApplier.installUnits` | 1613–1655, 1772–1784 | APPROVE — retain accepted-legacy |
| `internal/host/claimlaunch_production.go:claimLaunchFor` | 87–115 | APPROVE — retain authority C,D,J4 |
| `internal/host/claimlaunch_production.go:var#1` | 117–125 | APPROVE — new frozen accepted-legacy |
| `internal/instancectl/server.go:runWithClaim` | 360–385, 430–462, 510–516 | APPROVE — retain authority C,D,G |
| `internal/instancectl/server.go:type Server` | 324–332 | APPROVE — retain accepted-legacy |
| `internal/instancectl/startmarks.go:markStarts` | 69–97 | APPROVE — new frozen accepted-legacy |

The relocated systemctl closure preserves the existing command and context. `RemoveAll` operates on a fixed root-controlled path. I found no new route allowing a tenant or agent to plant a link or select an arbitrary filesystem path.

### External units

All paths below are under `internal/host/units/`. Retain the existing accepted-legacy dispositions.

| Unit | Lines reviewed | Verdict |
|---|---:|---|
| `carlos-edge.service` | 12–16, 29–36, 60–75 | APPROVE |
| `carlos-instance-cmd@.service` | 10–22 | APPROVE |
| `carlos-instance-gen@.service` | 14–24 | APPROVE |
| `carlos-instance-gvisor@.service` | 3–12 | APPROVE |
| `carlos-instance-rootfs-cmd@.service` | 11–23 | APPROVE |
| `carlos-instance-rootfs-gen@.service` | 16–26 | APPROVE |
| `carlos-instance-rootfs-tty@.service` | 11–22 | APPROVE |
| `carlos-instance-rootfs-worker@.service` | 16–29 | APPROVE |
| `carlos-instance-rootfs@.service` | 12–25 | APPROVE |
| `carlos-instance-seed@.service` | 10–23 | APPROVE |
| `carlos-instance-sidecar@.service` | 10–23 | APPROVE |
| `carlos-instance-tty@.service` | 11–22 | APPROVE |
| `carlos-instance@.service` | 10–23 | APPROVE |

### Re-pinned envelopes

| Envelope | Evidence | Verdict |
|---|---|---|
| `internal/host` | `claimlaunch_production.go:87–125`, `layoutleg.go:414–465`, `systemapply.go:114–121,214–221,1613–1635` | APPROVE |
| `internal/host/units` | All thirteen external units above | APPROVE |
| `internal/instancectl` | `edgefence.go:205–248`, `gen.go:204–237,243–274`, `server.go:324–332,430–462`, `startmarks.go:49–109` | APPROVE |

**Verification limits:** `git diff --check` and formatting checks passed. The sandbox prevented targeted Go tests and access to amadan. Escalation requests failed, so I could not independently execute the tests, read discussion #1981 or record the verdicts on #280. No files were edited, no subagents were spawned and no full suites were run.

**READY AFTER FIXES**