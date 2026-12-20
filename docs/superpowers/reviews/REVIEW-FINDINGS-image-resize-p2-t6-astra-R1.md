# Edge image resizing, plan 2 Task 6 — Astra R1

Reviewed `1042c54d375577664470ba01fbc91c57b93c32c4..d014f6ffef827e0677ae4a9da4575999917a3b85`. The checkout tip adds only the brief. Static review only. The live systemd checks remain at R3.

## P1

### P1-1 — Flat tenants can use the helper without edge admission

**Fault family — §§8–9, agent-only socket access.** `internal/host/units/carlos-image.socket:19-24` permits uid carlos. The edge has that uid and writable access to the parent tree (`internal/host/units/carlos-edge.service:63-72`, `internal/host/bootstrap.go:85`). Flat exec children inherit both. They still run for existing rows and move landings, among others (`internal/host/layoutleg.go:840-858`, `internal/activator/backend_exec.go:2581-2591,2807`). A flat tenant can consume all worker connections without a slot or app bucket. The separate claim-bound view (`internal/host/claimunit_definition.go:23-29`, `internal/host/claimunit_template.go:30`) and gVisor's empty /run (`internal/host/units/carlos-instance-gvisor@.service:43`) do not cover those children.

**Fix.** Put the listener behind an identity or namespace available only to the agent, with a root-controlled parent. Alternatively exclude flat execution for the whole time the socket is enabled, including later launches. Test a flat child and the agent against the same listener.

### P1-2 — The worker retains writable temporary storage and host IPC

**Fault family — §8, a decoder may transform bytes only.** `internal/host/units/carlos-image@.service:25-33` sets DynamicUser and ProtectSystem=strict. [systemd 257 enables private temporary storage implicitly](https://github.com/systemd/systemd/blob/v257/src/core/unit.c#L3954-L3955), leaving [writable temporary paths](https://man7.org/linux/man-pages/man5/systemd.exec.5.html). PrivateDevices also carries host shared memory into the unit. The platform already handles this and the message queues in `internal/host/units/carlos-instance@.service:112-124`. A faulty decoder can create files and access host IPC. The blacklist and dbread comparison at `internal/host/imageunits_test.go:69-80` pass with these defaults.

**Fix.** Mask /tmp, /var/tmp, /dev/shm and /dev/mqueue, isolate IPC, and test the extra restrictions independently of dbread. At R3 verify actual write refusals and that only the helper is visible under /var/lib.

### P1-3 — An in-flight installer can undo a rollback

**Fault family — Task 6, the running agent and installed engine must agree.** `internal/host/units/carlos-edge.service:23` only wants the oneshot. Restarting the edge during its 110-second fetch does not restart an already activating job. The installer is absent from the passes quiesced on rollback (`internal/host/systemapply.go:88-95,2282-2285`). Suppose B is downloading while A's file and socket remain. Roll back to A, let A arm on its matching reply, then let B finish the rename and start (`internal/host/imageensure.go:82-88,129-143`). A never checks again (`internal/host/imagearm.go:100-126`) and now stores B's results under A's key (`internal/edge/imageserve.go:168-172`). The same overlap can leave a newly disarmed box listening.

**Fix.** Couple the installer lifetime to the edge restart so the old job is stopped before the replacement runs, including host.env changes. Quiesce it across binary swaps and account for refused swaps. Test a delayed B fetch across rollback and disarm, with no stale publication after the new agent starts.

### P1-4 — System apply can install a socket above the configured limit

**Fault family — §§8–9, socket admission must match the edge.** `internal/host/systemapply.go:1472-1476` stages into an empty root. Bootstrap reads that root's absent host.env and renders the CPU default (`internal/host/bootstrap.go:526-532,712`, `internal/host/claimunit.go:130,179-187`). Only control and the demo slice are rendered again from live settings. The socket is copied verbatim (`internal/host/systemapply.go:1682-1699`). On eight CPUs with CARLOS_IMAGE_SLOTS=1 the socket admits four while the edge admits one. With six configured it admits too few. This affects current and older updaters. The staged line already says four, so adding the socket to the apply condition alone would miss the literal replacement.

**Fix.** Leave MaxConnections=1 intact in plan staging and render the socket from live settings in installUnits, including rollback. Test the complete staging and copy paths on eight CPUs with one and six configured, including an old copier.

### P1-5 — Group retries can mutate the box after the permit expires

**Fault family — Task 6, group maintenance authority.** `internal/host/systemapply.go:1798-1804` checks the permit for the edge restart. Its independent dependency retries every minute (`internal/host/units/carlos-edge.service:23`, `internal/host/units/carlos-image-ensure.service:21-26`). Neither path in `internal/host/imageensure.go:77-105` checks group membership or the permit. If the bucket recovers after the operator revokes the permit, a group box with both switches set can install and start the socket then. Even with both switches absent, cleanup can stop and remove state outside maintenance. The normal group parameter allowlist lacks these switches (`internal/hostenv/hostenv.go:56-81,81-126`), but the installer reads the file directly.

**Fix.** If groups are excluded, skip the oneshot on group members before StateDirectory creation and guard direct invocation too. Otherwise perform group mutations inside the authorized install/apply/repair path, rechecking before publication and start. Test a retry after permit removal.

### P1-6 — Two new sites fail the code-health gate

**Fault family — Task 6, CI ratchet.** `internal/host/imageensure.go:49` introduces context.Background in host and `internal/host/imagearm_test.go:270` introduces time.Sleep. Both count under `internal/codehealth/scan_test.go:488-494`. Neither function has an allowance in `.amadan/code-health.tsv`, so TestCodeHealth reports both over budget (`internal/codehealth/codehealth_test.go:117-130`).

**Fix.** Supply the command context from the CLI entry point and derive the timeout from it. Inject a wait function or timer into the retry test and check the requested delays directly.

## P2

### P2-1 — The ten-second limit begins graceful termination

**Fault family — §8, worker lifetime.** `internal/host/units/carlos-image@.service:57` sets RuntimeMaxSec alone. [systemd 257 enters the stop path at expiry](https://github.com/systemd/systemd/blob/v257/src/core/service.c#L3902-L3904). A process that ignores SIGTERM can keep its slot and memory through the [stop grace period](https://man7.org/linux/man-pages/man5/systemd.kill.5.html).

**Fix.** Use KillSignal=SIGKILL for this disposable worker with control-group killing. Assert the setting and include a TERM-ignoring worker in R3.

### P2-2 — A claim parsing error can widen an already correct socket

**Fault family — §§8–9, socket admission must match the edge.** A valid CARLOS_IMAGE_SLOTS=1 alongside an unrelated continued value can be read by systemd, but `internal/host/claimunit.go:105-109` returns empty settings before slot extraction. Adopt logs the non-demo error and continues (`internal/host/systemunits.go:154-160,272-284,322`). On eight CPUs `internal/host/claimunit.go:181-185` then changes a one-slot socket to four on every such box.

**Fix.** Extract slots independently from the raw EnvironmentFile before strict claim parsing. Preserve the installed count on read failure and use one for a fresh install with unknown settings. Test the unrelated continuation and unreadable-file paths.

### P2-3 — Cleanup and reuse skip root integrity checks

**Fault family — Task 6, root-owned helper state.** `internal/host/imageensure.go:94-105` removes through an unchecked parent. A symlinked state directory on direct invocation redirects removal to the same basename elsewhere. Conversely, `internal/host/imageensure.go:114-120,150-164` checks the directory and digest but accepts a matching regular file owned by another user or linked elsewhere. Chmod leaves the owner able to change the bytes after verification. Both cases require pre-existing bad state.

**Fix.** Check the parent before cleanup, treating absence as already clean. Reuse only a checked root-owned single-link inode, hashing and changing mode on the same descriptor. See `internal/execsandbox/file_linux.go:15-16,56-88`. Test cleanup refusal and replacement of a matching hard link.

### P2-4 — A burst can leave the socket failed indefinitely

**Fault family — Task 6, helper availability after arming.** `internal/host/units/carlos-image.socket:18-24` inherits [systemd's 200 activations per two seconds](https://man7.org/linux/man-pages/man5/systemd.socket.5.html). Across many apps, short jobs can exceed this even with bounded concurrency. [systemd checks the rate before the connection cap](https://github.com/systemd/systemd/blob/v257/src/core/socket.c#L2149-L2183) and stops the socket. The successful oneshot has exited and the agent stopped asking (`internal/host/imageensure.go:85-88`, `internal/host/imagearm.go:120-127`). Traffic dropping does not restore service.

**Fix.** Provide bounded recovery while still requested, or explicitly disable the fatal trigger limit once agent-only access and admission are enforced. Test that a burst followed by a normal job recovers without an edge restart.

## Reload check

The matching-file probe at `internal/host/systemunits.go:281-284` uses a definite yes and does not itself suggest a flap. [systemd 257 checks the current MaxConnections on each accept](https://github.com/systemd/systemd/blob/v257/src/core/socket.c#L2179-L2183). I found no reason to require an unconditional socket restart. Keep the R3 live check with an existing connection across reload.

**NOT READY**
