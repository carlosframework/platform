# Edge image resizing, plan 2 Task 6 — Astra R2

Reviewed `d014f6ffe..cd8e663af` against R1 and the Task 6 dispositions, following the affected paths back to `1042c54d3`. Static review only. The live checks remain at R3.

## P1

### P1-1 — A stale installer can still replace the helper after rollback arms

**Fault family — Task 6, the running agent and installed engine must agree. Repeats R1 P1-3.**

The inode comparison at `internal/host/imageensure.go:74-93` detects a completed swap on a standard box. Apply renames the staged executable, and rollback renames a fresh copy of the previous one (`internal/host/systemapply.go:809-814,2288-2313`). Neither swap excludes the installer (`systemapply.go:88-95,2282-2285`). The check and the action are separate.

1. A's helper and socket remain available while B fetches. Pause B after `current` returns success at `internal/host/imageensure.go:200-202`, before line 203.
2. Roll back to A and restart the edge (`systemapply.go:2167-2186`). The edge's `Wants=` at `internal/host/units/carlos-edge.service:23` requests a [start even on restart](https://github.com/systemd/systemd/blob/v257/src/core/transaction.c#L937-L954). It can join B's activating oneshot. A gets a matching answer from the still-installed A and arms once (`internal/host/imagearm.go:97-127`).
3. Resume B. It publishes B, starts the socket and only then reports staleness (`imageensure.go:203-210,135-143`). Until the retry succeeds, A can commit B's output under A's key. Transforms check status, type and length without checking engine identity (`internal/edge/imagehelper.go:133-170`, `internal/edge/imageserve.go:170-171,235-258`). A later repair leaves those entries in cache.

There is a second window on disarm. Pause a successful run after its last host.env read and before exit. Remove the switch and restart the edge while that job is still activating. The joined job exits successfully, so there is no retry to stop the socket (`internal/host/units/carlos-image-ensure.service:18-25`). The test at `internal/host/imageensure_test.go:321-363` injects stale answers. Both checks can answer truthfully and still miss this ordering.

**Fix.** Make each edge restart stop and drain the prior installer before the new edge can arm, and schedule a fresh run after startup, including host.env restarts. Quiesce retries across executable swaps and restore them on refused swaps. Test with barriers after each successful check. Assert the published engine and listener state through the transition, including the interval before any retry.

## P2

### P2-1 — Bootstrap discards a valid slot count on a claim parsing error

**Fault family — §§8–9, socket admission must match the edge. Repeats R1 P2-2, shared with R1 P1-4.**

`internal/host/claimunit.go:86-95,118-120` now preserves the count on a strict parsing error. Live bootstrap clears the entire result at `internal/host/bootstrap.go:528-539` and passes it to the renderer at line 712. With `CARLOS_IMAGE_SLOTS=6` and an unrelated continued assignment, the agent admits six and bootstrap writes one (`claimunit.go:189-199`) until adopt repairs it. The parser test uses one and stops before bootstrap (`internal/host/imageunits_test.go:205-216`). The apply test stages an empty root (`imageunits_test.go:228-255`).

**Fix.** Preserve just `imageSlots` in bootstrap's fallback settings. Exercise bootstrap with the six-slot file above and assert both the socket count and the existing control fallback. Keep one for an unreadable or absent file.

### P2-2 — An older group updater installs the oneshot unmasked

**Fault family — Task 6, group maintenance authority. Repeats R1 P1-5.**

Staging always takes the non-group path (`internal/host/systemapply.go:1472-1476`, `internal/host/bootstrap.go:513-523,695-712`). The previous updater at `1042c54d3` recognizes only three automatic units (`internal/host/group_maintenance.go:289-311`) and copies the staged installer (`internal/host/systemapply.go:1675-1701` at that revision). The new repair pass needs a permit before masking it (`internal/host/systemunits.go:104-120`).

If the permit expires after the edge restart is requested but before its dependency runs, [systemd creates the state directory before executing the command](https://github.com/systemd/systemd/blob/v257/src/core/exec-invoke.c#L4398-L4403) (`internal/host/units/carlos-image-ensure.service:21-27`). The Go guard at `internal/host/imageensure.go:125-129` prevents helper and socket changes, but the box can still acquire `/var/lib/carlos-image` outside maintenance. The tests at `imageensure_test.go:367-402` start inside Go or use the new mask writer.

**Fix.** Move directory creation behind the group decision, with a checked root-owned parent and a narrowly scoped write allowance, or gate the unit before directory setup while preserving the managed-box exception at `group_maintenance.go:75-80`. Test the staged unit through the previous copier with no subsequent repair.

## P3

### P3-1 — The worker comment starts the ten-second clock too early

**Fault family — §8, worker lifetime. Same area as R1 P2-1, which fixed termination.**

`internal/host/units/carlos-image@.service:21-25` says the clock starts at connection. [systemd 257 measures from service activation](https://github.com/systemd/systemd/blob/v257/src/core/service.c#L600-L611). The edge sets its deadline before starting the worker (`internal/edge/imagehelper.go:69-93`). Queuing can separate the two deadlines.

**Fix.** Describe ten seconds of service runtime and measure R3's kill check from activation.

## Round 1 dispositions

- **Resolved P1-2, P2-1 and P2-4.** The unit assertions at `internal/host/imageunits_test.go:79-115` cover the added settings. In v257, DynamicUser selects [disconnected temporary storage](https://github.com/systemd/systemd/blob/v257/src/core/unit.c#L3951-L3955). The [implicit binds](https://github.com/systemd/systemd/blob/v257/src/core/namespace.c#L2257-L2296) retain the [read-only flag when duplicate mounts merge](https://github.com/systemd/systemd/blob/v257/src/core/namespace.c#L833-L838). Verify IPC isolation on the target too, since [unsupported or unprivileged namespace setup can be skipped](https://github.com/systemd/systemd/blob/v257/src/core/exec-invoke.c#L4573-L4589). At [runtime expiry](https://github.com/systemd/systemd/blob/v257/src/core/service.c#L3902-L3904) the [first stop signal](https://github.com/systemd/systemd/blob/v257/src/core/unit.c#L4358-L4368) is now SIGKILL. A [zero trigger interval disables the limit](https://github.com/systemd/systemd/blob/v257/src/basic/ratelimit.h#L19-L21). The [separate poll throttle remains](https://github.com/systemd/systemd/blob/v257/src/core/socket.c#L296-L306).
- **Resolved P1-4.** Empty staging leaves one for an older copier. Current apply and rollback share the live renderer (`internal/host/systemapply.go:828,1618,1682-1697,2345`). The adopt pass returns before rewriting matching units unless the probe reports a definite reload need or another repair is due (`internal/host/systemunits.go:272-284,301-303`). The fixture changes at `runsc_update_dirs_linux_test.go:60-71,162-173` and `systemunits_test.go:24-26,58-79` keep host.env and installed units consistent and retain the checks for a quiet pass.
- **Resolved P1-6 and P2-3.** The CLI supplies the context and the retry test checks delays directly (`system.go:68-72`, `internal/host/imagearm_test.go:262-280`). Cleanup checks the parent and reuse hashes and chmods the same checked descriptor (`internal/host/imageensure.go:61-62,157-166,216-229`, `internal/execsandbox/file_linux.go:56-88`). The hard-link and cleanup cases exercise both refusals (`imageensure_test.go:273-315`).
- **Partial P1-3, P1-5 and P2-2.** See the findings above. With the new updater the group mask works, [a masked Wants dependency is ignored](https://github.com/systemd/systemd/blob/v257/src/core/transaction.c#L946-L956), and neither enable list gains the installer (`internal/host/bootstrap.go:262-281,785-789`, `internal/host/systemunits.go:34,327-330`).
- **Declined P1-1** remains with #370 as directed.

The blocking invariant has now failed in two rounds. Under stopping rule 2, pause for Paul's choice. I recommend enforcing installer lifetime at the edge restart boundary with the ordering tests above.

**NOT READY**
