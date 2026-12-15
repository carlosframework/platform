# Round 1 review — hub-restart-1981

Reviewed `origin/main..HEAD` at `e6d261548ad7e7217292a00469cce44b95f6d337`, against `4c0dcc2ef22e6dab8743f03a1d05e7ae86880ad6`.

**Three P1 findings, three P2 findings and one P3.**

## P1 — Blocks merge

### 1. The shipped gVisor template fails two existing tests

**Section 8 — Tests. Invariant: shipped gVisor units match the measured configuration.**

`internal/host/units/carlos-instance-gvisor@.service:4–8` adds five lines. The measured skeleton at `internal/host/gvisor_units_test.go:84–109` remains unchanged.

`checkGVisorMeasuredTemplates` compares the entire embedded file byte for byte against that skeleton plus the hardening block (`gvisor_units_test.go:43–51`). Both `TestGVisorMeasuredTemplates` and `TestTerminationProofCredentials` (`internal/host/hadeparture_credentials_test.go:29–30`) perform that comparison.

I independently reproduced the comparison using the repository files. It passes on `origin/main` and fails on HEAD.

**Fix:** Update the measured skeleton and retain the exact comparison. Verify the changed template against the gVisor fixture.

### 2. Ordinary claim launches bypass start marking

**Sections 1 and 3 — Start coverage. Invariant: every authorised start of an edge-bound unit receives a mark.**

Claim launches have their own production systemctl closure at `internal/host/claimlaunch_production.go:93–97`. The dispatch retains it (`internal/host/claimunit_production.go:115–127`).

For an ordinary claim without a named-unit binding, `internal/instancectl/claimunit_bound.go:15–21` selects the regular `carlos-instance@` template. `internal/instancectl/claimunit.go:214` starts it directly through `u.Systemctl`. Neither new wrapper sees this call. The existing comment at `internal/instancectl/edgefence.go:87–92` explicitly identifies this separate path.

After control creates the directory, an ordinary claim launch with no existing mark is skipped. Its subsequent invocation check refuses the launch (`claimunit.go:220–226`).

Claims are shelved, so this does not affect the current claims-off fleet. It breaks the claims-enabled execution path explicitly included in the brief.

**Fix:** Apply the same marking helper to the production `ClaimUnits` systemctl closure. Add a test covering an ordinary reserved launch with an empty marks directory, while leaving separately named claim units unaffected.

### 3. The new test package does not compile outside Linux

**Section 8 — Tests. Invariant: platform-independent tests compile on supported platforms.**

`internal/instancectl/startmarks_test.go:147–148` calls `processSizeBox` from an unrestricted test file. Its only definition is in `internal/instancectl/workerslice_test.go:32`, which carries `//go:build linux` at line 1. The underlying rootfs fixture is Linux-only too (`internal/instancectl/rootfs_test.go:1`).

Consequently, compiling the instancectl tests on Darwin or Windows produces an undefined identifier. The cross-build gate uses `go build ./...` (`.amadan/checks/cross:75`), so it will miss this.

**Fix:** Move the fleet worker test into `startmarks_linux_test.go`, including its Linux-specific imports. Keep the portable marking tests unrestricted.

## P2 — Fix without another review round if no P1 remains

### 4. A rollback leaves the directory switch enabled

**Section 3 — Mixed versions. Invariant: marking requirements follow the running control service's capabilities.**

`internal/instancectl/startmarks.go:52–59` creates the directory. The edge clears its contents but preserves the directory (`internal/host/units/carlos-edge.service:35`). Nothing removes it when returning to an older release.

A complete downgrade restores the old templates, which ignore the directory. A subsequent upgrade in the same boot installs the new conditions before restarting control (`internal/host/systemapply.go:828–840,1757–1765`). The old control process then encounters an already-enabled marks requirement.

An in-flight start for an unmarked unit during that window can be skipped. The legacy handler can even report HTTP 200 with an empty invocation ID (`internal/instancectl/server.go:1141–1162`). The binary readiness check limits the exposure, but it does not guard the actual start handler.

**Fix:** Tie activation of the marks requirement to the lifetime or verified capability of the mark-writing control service. Cover upgrade → downgrade → upgrade without reboot and a failed control restart.

### 5. Generation marks accumulate until the edge restarts

**Sections 1 and 6 — Mark lifecycle. Invariant: temporary root-owned state remains bounded by the workloads it represents.**

Generation numbers are never reused during an agent's lifetime (`internal/activator/generations.go:37–46`). Each produces a distinct filename (`internal/instancectl/names.go:228–229,298–299`).

`internal/instancectl/startmarks.go:38–40,74–88` deliberately retains marks after stops. Generation cleanup removes drop-ins and executable layouts but leaves the marks (`internal/instancectl/gen.go:211–231,237–261`).

On an overlap-enabled box, repeated wakes and deployments therefore consume `/run` inodes indefinitely between edge restarts. Eventually a mark creation can fail and refuse a legitimate start.

**Fix:** Retire generation marks alongside proven generation cleanup, under the existing start/removal exclusion. Add a churn test that demonstrates bounded retained marks.

### 6. The new tests do not establish worker recovery or reminder wiring

**Sections 4 and 8 — Regression coverage. Invariant: the tests detect a broken restart-to-recovery sequence.**

`TestFleetWorkerComesBackAfterAnEdgeRestart` manually issues both starts, deletes the marks itself and manually issues both starts again (`internal/instancectl/startmarks_test.go:147–176,234–245`). It establishes that those requests create marks. It never exercises the new agent's worker scheduling, the startup sweep, peer authentication or systemd's condition evaluation.

Likewise, `TestUnsweptAgentKeepsSayingSo` invokes `remindUnswept` directly (`internal/host/agent_layout_test.go:1196–1218`). Removing its production invocation at `internal/host/layoutleg.go:437–439` leaves the test green. The production invocation also excludes a missing control socket, despite that failure leaving the agent unswept.

**Fix:** Exercise the production startup wiring with a controllable reminder interval and verify the success, exhausted-retry and missing-socket cases. Extend restart coverage to observe the activator scheduling a worker after a clean sweep. Add a mark witness to the actual egress wrapper.

## P3 — Follow-up

### 7. The templates retain the incorrect explanation of `BindsTo=`

**Section 2 — Ordering. Invariant: unit comments describe the mechanism operators rely on.**

`internal/host/units/carlos-instance@.service:10–14` and `carlos-instance-rootfs-worker@.service:16–20`, among others, still describe `BindsTo=` as stop-only coupling. The new adjacent comments explain that systemd propagates a start.

**Fix:** Explain that the binding propagates the restart and the conditions suppress the unsolicited start.

## Other checks

| Check | Result |
|---|---|
| Legacy, seed, sidecar, cmd, tty, generations, rootfs and gVisor | Covered through `s.Systemctl` and `guardStarts`. |
| Egress restarts | Covered by `edgefence.go:235–242`, including `egress.go:830`. |
| Restart ordering | All twelve templates retain `After=carlos-edge.service`. The new agent cannot issue a request before its own `ExecStartPre` completes. |
| Cold boot | An absent directory permits starts. New control creates it before serving requests (`server.go:458–463,510–513`). |
| Workers | The existing resident tick and worker supervision remain intact (`internal/activator/rootfs_service.go:724–804`, `rootfsworkers.go:219–227`). No new scheduling delay found. The timing claim still needs an end-to-end witness. |
| Stop budget | Unchanged. `internal/instanceexec/stop.go:12` retains 18 seconds. The rootfs worker retains its existing 20-second systemd timeout. |
| Old edge identity | No new identity check. The existing peer check forces a fresh MainPID lookup on mismatch, subject to its existing 100 ms rate limit (`peer_edge.go:39–43,93–114`). |
| Escaped names | `%n` uses the full unit name. The existing escaping preserves `\x2d` and worker separators (`names.go:71–86,338–345`). |
| Listener preservation | `FileDescriptorStoreMax=2`, `NotifyAccess=main` and the restart operation remain unchanged (`carlos-edge.service:40–61`, `systemapply.go:1798–1804`). |

## Census verdicts

I independently recalculated the sixteen changed declaration digests, all three coverage fingerprints and both legacy seals. They match the proposal.

The parent directory is root-owned, mode 0750 (`internal/host/bootstrap.go:124`). The marks directory is 0700. The agent can request a validated workload start, but cannot supply an arbitrary filesystem path or directly modify the marks. Host, worker and generation validation remain in `internal/instancectl/server.go:759–765,832–841,896–909`. The egress path derives its names from kernel cgroups (`egress_cgroup_linux.go:54–89`).

`OpenFile` would follow a pre-existing symlink, but I found no tenant or agent route for planting one in this directory. The fixed, one-level `find -delete` introduces no such route.

The following verdicts concern the census trust boundary. The functional findings above still apply.

### External units

All paths below are under `internal/host/units/`.

| Unit | Lines reviewed | Verdict |
|---|---:|---|
| `carlos-edge.service` | 28–36, 60–75 | APPROVE |
| `carlos-instance-cmd@.service` | 13–20 | APPROVE |
| `carlos-instance-gen@.service` | 15–22 | APPROVE |
| `carlos-instance-gvisor@.service` | 3–10 | APPROVE |
| `carlos-instance-rootfs-cmd@.service` | 14–21 | APPROVE |
| `carlos-instance-rootfs-gen@.service` | 17–24 | APPROVE |
| `carlos-instance-rootfs-tty@.service` | 13–20 | APPROVE |
| `carlos-instance-rootfs-worker@.service` | 20–29 | APPROVE |
| `carlos-instance-rootfs@.service` | 16–23 | APPROVE |
| `carlos-instance-seed@.service` | 14–21 | APPROVE |
| `carlos-instance-sidecar@.service` | 14–21 | APPROVE |
| `carlos-instance-tty@.service` | 13–20 | APPROVE |
| `carlos-instance@.service` | 14–23 | APPROVE |

The existing legacy dispositions remain appropriate. The conditions consult root-controlled state and preserve the ordinary managed admission requirements.

### Go units

| Unit | Evidence | Verdict |
|---|---|---|
| `server.go:runWithClaim` | `internal/instancectl/server.go:360–385,430–461,510–513` | APPROVE — retain authority C,D,G |
| `server.go:type Server` | `internal/instancectl/server.go:324–332` | APPROVE — retain accepted-legacy |
| `startmarks.go:markStarts` | `internal/instancectl/startmarks.go:65–90` | APPROVE — new frozen accepted-legacy disposition |

### Re-pinned envelopes

| Envelope | Evidence | Verdict |
|---|---|---|
| `internal/host` | `layoutleg.go:414–462` — reminder lifecycle and logging only | APPROVE |
| `internal/host/units` | All thirteen external units above | APPROVE |
| `internal/instancectl` | `edgefence.go:205–253`, `server.go:324–332,430–461`, `startmarks.go:42–90` | APPROVE |

**Verification limits:** `git diff --check` and formatting checks passed. The sandbox prevented targeted Go tests from creating their work directory and blocked access to discussion #1981. Both escalation requests failed. I could not independently reproduce the reported timing measurements or post the census record to #280. No files were edited and no full suites were run.

**NOT READY**