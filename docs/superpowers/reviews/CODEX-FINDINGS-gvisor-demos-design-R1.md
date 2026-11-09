Round 1 of 3, reviewed at `f4ba21704e2a8efdc016cd1f048e91bb8ab83d34`. No files changed; no tests run.

1. **P1 — §6.3: the executable mount rejects normal launches and loses generation pinning.**

   The proposed source, `/opt/carlos/live/<host>`, is a symlink, which the proposed writer must reject. Native units instead mount root’s prepared executable view. For a generation, that view can name a validated staged build different from the live link.

   Evidence: [hardening.go:45](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/instancectl/hardening.go:45), [stagedexe.go:105](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/instancectl/stagedexe.go:105), [gen.go:44](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/instancectl/gen.go:44). The trampoline validates the pathname in `argv[0]`; it does not independently pin the executable: [exec.go:158](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/instanceexec/exec.go:158).

   **Failure:** ordinary starts fail the symlink check. Relaxing that check and mounting the live target makes a staged generation run the wrong build.

   **Fix:** preserve `validateStagedExe` and the per-role/per-generation executable preparation. Define how the bundle mounts the verified regular executable while retaining the guest pathname `/opt/carlos/live/<host>`. Validate source resolution through the actual bind operation, including ancestor components.

   **Fault family:** executable identity and privileged mount-source authority.

2. **P1 — §§6.3, 7: the controller cannot write the proposed bundle directory.**

   The root controller runs with `ProtectSystem=strict`. Its base writable paths are `/run/carlos-control` and `/run/systemd/system`; the demo additions do not include `/var/lib/carlos-control` or `/run/carlos-runsc`.

   Evidence: [carlos-instance-control.service:41](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/host/units/carlos-instance-control.service:41), [claimunit.go:121](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/host/claimunit.go:121).

   **Failure:** the first bundle write fails with a read-only-filesystem error. Controller-side cleanup of the separate runtime-state tree is also outside its writable scope.

   **Fix:** specify creation, ownership and narrowly scoped writable access for the bundle and runtime-state directories, through bootstrap, unit rendering and system-update installation. Keep runsc execution and its resource charges in the workload unit.

   **Fault family:** controller filesystem authority.

3. **P1 — §5: runsc installation lacks a target-version and bootstrap handoff.**

   The updater continues executing the old binary while staging and installing the candidate. Candidate bootstrap runs against a newly emptied staging directory; bootstrap reads `host.env` beneath that directory. It therefore cannot discover the live box’s explicit gVisor setting there.

   Evidence: [systemapply.go:605](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/host/systemapply.go:605), [systemapply.go:1318](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/host/systemapply.go:1318), [bootstrap.go:408](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/host/bootstrap.go:408). Control restarts before the edge at [systemapply.go:697](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/host/systemapply.go:697).

   **Failure:** when a release changes the runsc pin, `ensureRunsc` in the old updater compares the new artifact against the old compiled pin. Moving it into candidate bootstrap without an explicit handoff instead resolves the absent setting to systemd and skips installation. The new controller then refuses readiness. A fresh box that receives its gVisor setting after bootstrap has the same missing-runtime problem.

   **Fix:** specify which verified binary checks the **target** pin, how it receives the authenticated artifact and live configuration, and when installation completes before control starts. Cover initial enablement, pin changes, fresh bootstrap and same-version retries.

   The pointer field itself can be additive: signature verification precedes ordinary `json.Unmarshal`, which tolerates unknown fields ([systempointer.go:227](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/release/systempointer.go:227)). Also specify console-first deployment and historical-release handling: unconditional fetching of runsc assets would make older releases fail `Feed.Asset` when their checksum lists contain none ([feed.go:111](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/publicrelease/feed.go:111)).

   **Fault family:** authenticated runtime installation across version transitions.

4. **P1 — §§7, 13: automatic rollback can silently restore native execution.**

   The mode-drain check exists only in the proposed new binary. Existing recovery can execute `carlos.prev`, restore its units and restart its controller and edge. A pre-gVisor binary does not interpret `CARLOS_EXEC_SANDBOX=gvisor`.

   Evidence: [carlos-system-recover.service:41](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/host/units/carlos-system-recover.service:41), [systemapply.go:1893](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/host/systemapply.go:1893), [server.go:835](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/instancectl/server.go:835).

   **Failure:** a failed roll or interrupted installation restores an older binary while host.env still requires gVisor. Subsequent demos start through native templates without executing the new refusal or drain checks.

   **Fix:** establish a rollback fence before enabling gVisor, including the unit-level choice to execute `carlos.prev`. Either require a sandbox-aware recovery baseline in both slots or refuse restoration to an unaware binary until an explicit drained switch to systemd.

   **Fault family:** no native fallback during recovery.

5. **P1 — §9: `RuntimeMaxSec=300` does not give builds 300 seconds.**

   `BuildWindow` remains 180 seconds. The console signs that deadline, the worker enforces it, and the control client/server impose their own bounds from the same constant.

   Evidence: [job.go:23](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/demobuild/job.go:23), [demo_jobs.go:356](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/console/demo_jobs.go:356), [worker.go:179](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/demobuild/worker.go:179), [worker.go:201](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/demobuild/worker.go:201), [demo_build.go:123](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/instancectl/demo_build.go:123).

   **Failure:** a valid build taking four minutes is cancelled after three minutes despite the new unit limit. Increasing only the signed deadline makes existing worker validation reject the job.

   **Fix:** define the complete gVisor build deadline contract across console grants, agent validation, control transport, worker initialization, execution and result acceptance. Preserve the flagship’s native behavior and define mixed-version handling.

   **Fault family:** bounded build authorization and deadline agreement.

6. **P2 — §§4, 7, 10–11: selected unit identity and the migration inventory are incomplete.**

   Adding the mode to JSON responses is insufficient: current clients return only `InvocationID`, and `newUnitProcFor` derives a native unit name from the route. Stops similarly reconstruct the target.

   Evidence: [client.go:161](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/instancectl/client.go:161), [unitproc.go:140](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/activator/unitproc.go:140), [unitproc.go:232](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/activator/unitproc.go:232).

   **Failure:** incomplete plumbing observes or stops the native sibling of a running gVisor unit; cleanup can examine the wrong cgroup or leave the actual unit running.

   **Fix:** carry root-selected family/unit identity through the client, start result and handle, including uncertain-start cleanup. Stops must remain usable while readiness is blocked by a mode change. Discovery must recognize both families independently of the current configured mode.

   The implementation inventory must include these existing paths:

   | Path | Verified selection or dispatch |
   |---|---|
   | Main/sidecar start | [server.go:835](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/instancectl/server.go:835) |
   | Generation start, drop-in and stop | [gen.go:85](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/instancectl/gen.go:85), [gen.go:316](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/instancectl/gen.go:316), [gen.go:488](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/instancectl/gen.go:488) |
   | Seed, including retry | [server.go:964](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/instancectl/server.go:964), [server.go:994](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/instancectl/server.go:994) |
   | Cmd/tty | [cmd.go:71](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/instancectl/cmd.go:71) |
   | Rootfs roles and probe | [rootfs.go:573](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/instancectl/rootfs.go:573), [rootfs.go:1271](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/instancectl/rootfs.go:1271) |
   | Native readiness probe | [server.go:1421](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/instancectl/server.go:1421) |
   | Host-claim start | [claimunit.go:200](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/instancectl/claimunit.go:200) |
   | Egress-triggered restart | [egress.go:496](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/instancectl/egress.go:496) |
   | Build naming and recovery | [unit.go:39](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/demobuild/unit.go:39), [unit.go:389](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/demobuild/unit.go:389) |
   | Claim-freeze/purge discovery | [demo_cleanup.go:177](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/instancectl/demo_cleanup.go:177) |
   | General sweep and generation leftovers | [server.go:1140](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/instancectl/server.go:1140), [gen.go:605](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/instancectl/gen.go:605) |

   Unsupported starts need explicit refusals at their dispatch boundaries; stop and discovery paths need recognition, not refusal.

   **Fault family:** unit identity throughout launch, observation and termination.

7. **P2 — §§6.2, 9: overhead must be separate from the platform tier and propagated through parent budgets.**

   The note updates three demo checks but omits other writers and readers. Demo starts and parent writes forcibly select the unadjusted small tier; generation readback compares against `req.tier`. Passing 288 MiB as a tier also fails tier validation, and `SharesOf` assigns standard shares to an unknown limit.

   Evidence: [server.go:718](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/instancectl/server.go:718), [server.go:774](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/instancectl/server.go:774), [gen.go:267](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/instancectl/gen.go:267), [gen.go:716](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/instancectl/gen.go:716), [cgroup.go:143](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/cgroup/cgroup.go:143).

   **Failure:** partial implementation either fails readback, restores the old cap, or changes CPU/IO shares. Leaving the aggregate build slice unchanged also caps each fully occupied slot at 1 GiB/128 tasks despite the larger child limits ([runner.go:29](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/demobuild/runner.go:29), [unit.go:401](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/demobuild/unit.go:401)).

   **Fix:** keep the logical small tier unchanged and derive physical sandbox limits separately. Use that derivation in all writers, verifiers and kernel readbacks. Explicitly define generation overlap/restoration budgeting and whether build-parent budgets increase with their children.

   **Fault family:** consistent hierarchical resource accounting.

8. **P2 — §§6.4–6.5: today’s trampoline does not write exit records.**

   `runInitChecked` exits with the supervised child’s status. A separate `instance-exit` invocation in native `ExecStopPost` writes the record using systemd’s invocation and exit environment.

   Evidence: [init_linux.go:123](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/instanceexec/init_linux.go:123), [carlos-instance@.service:28](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/host/units/carlos-instance@.service:28), [exit.go:79](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/instanceexec/exit.go:79).

   **Failure:** the proposed delete-only post-hook leaves no record. Merely calling the existing writer inside the guest supplies neither the systemd invocation ID nor its stop-result variables. A killed guest cannot write a final record.

   **Fix:** design invocation propagation and a guest-status writer explicitly. Specify runtime failure, guest exit and missing-record behavior, including changes to [unitMainExitOf](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/activator/unitproc.go:524). Records must remain advisory; termination still requires host evidence.

   **Fault family:** exit attribution across the runtime boundary.

9. **P2 — §§6.3–6.4, 8: the empty-rootfs guest contract is underspecified.**

   The probe requires `/proc/version` and process-security information, but the mount list does not specify a guest proc filesystem. The real trampoline additionally depends on `openat2` resolution restrictions, `PR_SET_CHILD_SUBREAPER`, fork/session creation and signal/reaping behavior.

   Evidence: [instancefs_linux.go:20](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/instancefs/instancefs_linux.go:20), [init_linux.go:99](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/instanceexec/init_linux.go:99). The spike explicitly mounted guest proc: [box.sh:255](/home/paulca/.cache/gvisor-spike/payload/box.sh:255).

   **Failure:** reproducing only the listed mounts cannot satisfy the specified proc checks; reproducing the spike’s direct app launch does not establish that the platform trampoline works.

   **Fix:** enumerate the virtual filesystems/devices and numeric guest identity, then require a witness using the actual trampoline, launch JSON, safe opens and child supervision. Unsupported calls must cause refusal, not weakened path validation.

   **Fault family:** guest runtime compatibility and filesystem isolation.

10. **P2 — §10: the snapshot description assigns host DB reads to the wrong process.**

    `wireDemoClaimSnapshot` runs in the agent. It opens the host-visible DB/WAL and streams them to `SnapshotDemo`; root’s freeze operation explicitly does not read database files.

    Evidence: [demo_claim_snapshot.go:30](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/host/demo_claim_snapshot.go:30), [demo_claim_snapshot.go:38](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/host/demo_claim_snapshot.go:38), [demo_claim.go:70](/home/paulca/amadan.net/carlos/platform-gvisor-demos/internal/instancectl/demo_claim.go:70).

    **Failure:** implementing “root snapshots the host DB” literally introduces a new privileged read of tenant-writable paths that the existing design avoids.

    **Fix:** retain the existing agent-read/streamed-snapshot boundary. Extend stop-and-prove to the gVisor family and runtime cleanup before those agent reads begin.

    **Fault family:** privileged access to tenant database files.

**NOT READY**