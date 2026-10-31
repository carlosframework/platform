| Round-2 finding | Disposition |
|---|---|
| 1 — P1, persistent restore refusal | **Partly resolved; P1 remains.** Repeated wakes refuse correctly, but first labelling can still authorize an empty boot of an existing instance. Finding 1. |
| 2 — P1, drain completion | **Partly resolved; P1 remains.** Post-drain timestamps and lease counts improve the check; the lost-box exception and failed final replication remain unsafe. Findings 2–3. |
| 3 — P2, heartbeat-listing completeness | **Resolved.** The new reader preserves completeness, with tests through that reader. |
| 4 — P2, sidecar inventory and worker reference | **Resolved.** Explicit sidecar enumeration and the corrected worker-stop reference address the finding. |
| 5 — P2, request budget | **Partly resolved; P2 remains.** Record caching helps, but lifetime observations and mutation rereads remain unaccounted for. Finding 5. |
| 6 — P2, fixture seam, expiry and scratch | **Partly resolved; P2 remains.** The exported seam and expiry scenario are specified; the scratch instructions still conflict with machine rules. Finding 6. |
| 7 — P2, CLI documentation | **Partly resolved; P2 remains.** Documentation is included, but “rotate first, then drain” interrupts the access needed to drain. Finding 7. |

Reviewed commit `334992149f538c8053da1b87bbbbf57a7e52f0e5`. No files changed, subagents spawned or tests run.

1. **P1 — Tasks 1, 4 and 6: First labelling can boot an existing instance empty.**

   **Evidence:** [Plan:43](docs/superpowers/plans/2026-10-30-managed-fleets-1b-box-per-instance.md:43) leaves `FleetBoxMoved` false on every first label. [Plan:121](docs/superpowers/plans/2026-10-30-managed-fleets-1b-box-per-instance.md:121) falls back to `chooseDestination` when the binding does not identify an eligible box. [Plan:94](docs/superpowers/plans/2026-10-30-managed-fleets-1b-box-per-instance.md:94) permits an empty boot when `Moved` is false and that destination has no set-aside copy. Binding publication is asynchronous and failures only log: [fleetbind.go:306](internal/host/fleetbind.go:306).

   **Failure scenario:** An existing unlabelled instance has data on `pi-1`, no usable binding and no successful replica. First labelling chooses clean `pi-2`. After the old lease expires, `pi-2` has neither a local copy nor quarantine, and `Moved` remains false. `startAllowed` permits an empty database. The new retry tests do not cover this first-label transition.

   **Fix:** Refuse automatic first labelling of existing records when their serving box cannot be established; do not use the ordinary destination fallback to classify them as fresh. Test a previously used unlabelled instance, missing binding, absent replica and clean destination.

   **Fault family:** Assignment changes must prevent stale serving without abandoning unrecovered data. Carries R2 finding 1.

2. **P1 — Task 6: The lost-box exception bypasses the drain invariant.**

   **Evidence:** [Plan:119](docs/superpowers/plans/2026-10-30-managed-fleets-1b-box-per-instance.md:119) permits detach without `drainDone` after heartbeat silence and reassignment. Yet Task 7 explicitly models a partitioned source that keeps renewing its data-bucket lease. Detach removes its authentication entry at [fleets.go:636](internal/registry/fleets.go:636), and subsequent record reads fail authentication at [storedoor.go:123](internal/edge/storedoor.go:123).

   **Failure scenario:** `pi-1` loses control-store connectivity but continues writing and renewing its lease. After 20 minutes, records move to `pi-2` and detach succeeds. Healing the partition no longer lets `pi-1` read those assignments: its credential has been revoked. It can keep renewing indefinitely, blocking `pi-2`. Heartbeat silence did not make its access moot.

   **Fix:** Remove the heartbeat-only detach exception. Refuse detach until the source satisfies the centralized drain rule; reassignment may still proceed while the destination waits on the lease. Test both detach doors against the renewing partition.

   **Fault family:** Drain completion must precede credential revocation. Carries R2 finding 2.

3. **P1 — Tasks 6 and 9: Zero held leases does not establish successful final replication.**

   **Evidence:** [Plan:119](docs/superpowers/plans/2026-10-30-managed-fleets-1b-box-per-instance.md:119) checks timestamp, routes and leases only. Legacy replication releases its lease even when final synchronization fails: [lease.go:557](internal/lease/lease.go:557). The activator records the error and removes the entry anyway: [activator.go:4877](internal/activator/activator.go:4877). [Plan:152](docs/superpowers/plans/2026-10-30-managed-fleets-1b-box-per-instance.md:152) follows successful drain with detach and termination.

   **Failure scenario:** A draining instance stops with an unreplicated tail. Final upload fails, but lease deletion succeeds. Its next heartbeat reports no routes and no leases, so `drainDone` succeeds. The destination restores an older replica; terminating the source destroys the only remaining tail.

   **Fix:** Keep `drainDone` as the single gate, but give it durable evidence of unresolved replication failures and refuse completion while any remain. Its present inputs cannot distinguish successful replication from this failure. Add fault injection where final synchronization fails but lease release succeeds.

   **Fault family:** Drain completion must preserve the last recoverable writes. Continues R2 finding 2’s incomplete completion evidence.

4. **P1 — Tasks 2, 3 and 6: Assignment accepts processes that `RetireExcept` cannot stop or move.**

   **Evidence:** The chooser at [plan:65](docs/superpowers/plans/2026-10-30-managed-fleets-1b-box-per-instance.md:65) distinguishes rootfs readiness but imposes no lifecycle eligibility requirement. [Plan:84](docs/superpowers/plans/2026-10-30-managed-fleets-1b-box-per-instance.md:84) relies on `RetireExcept`. Existing records can describe non-hibernating binaries and externally managed upstreams; the edge explicitly proxies those outside activator management at [edge.go:1045](internal/edge/edge.go:1045). Claims-off retirement only deletes the registry row: [claimassembly.go:40](internal/provision/claimassembly.go:40).

   **Failure scenario:** A record points to a binary service running only on `pi-1`, with hibernation disabled. Drain assigns it to `pi-2`. Removing `pi-1`’s route does not stop that service; minting `pi-2`’s route does not install or start it. Traffic moves to a missing backend while the source process remains alive and outside the proposed lease count.

   **Fix:** Define assignment eligibility and refuse unsupported externally managed process shapes before labelling or draining. Add a non-hibernating, box-local service test proving refusal leaves its assignment unchanged.

   **Fault family:** Assignment authority must cover the process lifecycle it claims to transfer.

5. **P2 — Tasks 2 and 6: The cache contract omits lifetime freshness and understates reads.**

   **Evidence:** [Plan:23](docs/superpowers/plans/2026-10-30-managed-fleets-1b-box-per-instance.md:23) caches records by their ETags. The prescribed judged reader also reads each host’s incarnation slot, whose state can change independently: [lifetime_judge.go:77](internal/provision/lifetime_judge.go:77). Conditional updates reread through that judge at [provision.go:1099](internal/provision/provision.go:1099).

   **Failure scenario:** Reusing a cached lifetime verdict after only checking the record ETag can retain a retired record or overlook an unreadable slot. Rejudging correctly incurs reads absent from the budget. Cold first labelling also performs an inventory read and a conditional-update reread, beyond the stated one record GET.

   **Fix:** Cache record bytes separately from lifetime validity; specify fresh slot observations and failure handling. Count inventory, slot, binding and mutation reads separately, including retries. Test an unchanged record whose slot changes or becomes unreadable.

   **Fault family:** Placement decisions require complete evidence with bounded, accurately counted store traffic. Carries R2 finding 5.

6. **P2 — Tasks 4 and 7: Scratch remains on the prohibited RAM-backed filesystem.**

   **Evidence:** [Plan:98](docs/superpowers/plans/2026-10-30-managed-fleets-1b-box-per-instance.md:98) and [plan:136](docs/superpowers/plans/2026-10-30-managed-fleets-1b-box-per-instance.md:136) explicitly create `/tmp/k.XXXX`. The supplied machine instructions prohibit scratch directly under `/tmp`.

   **Failure scenario:** Following the recipe puts test databases and other temporary output on the shared RAM disk. Making the directory owned and removing it afterward does not resolve that conflict.

   **Fix:** Use a short disk-backed root, such as an owned directory under `/var/tmp`, verify the resulting socket-path length, and clean it up.

   **Fault family:** Test execution must respect shared-machine resource constraints. Carries R2 finding 6.

7. **P2 — Task 6: “Rotate its token first, then drain” prevents record reads needed for drain.**

   **Evidence:** That advice is prescribed at [plan:117](docs/superpowers/plans/2026-10-30-managed-fleets-1b-box-per-instance.md:117). Rotation replaces the stored hash at [fleets.go:485](internal/registry/fleets.go:485). Each store request checks its token against the current hash: [tunnel.go:266](internal/edge/tunnel.go:266). Keeping an established tunnel alive does not preserve that store authorization.

   **Failure scenario:** An operator follows the proposed instructions. The source still presents its old token, cannot read its relabelled records, and cannot complete a cooperative drain.

   **Fix:** Document a sequence that preserves authenticated control access through drain. If rotation must precede it, specify how the replacement credential reaches the source and is verified through the supported API/CLI workflow.

   **Fault family:** The documented operator workflow must complete the job. Carries R2 finding 7.

**P3 — Task 8:** [Plan:141](docs/superpowers/plans/2026-10-30-managed-fleets-1b-box-per-instance.md:141) still names “two new route columns” and only `fleet_boxes.draining`. Tasks 3, 5 and 6 actually add three route columns and both `draining` and `draining_since`. Correct this checklist so the reviewer receives the full schema scope; the census gate itself should expose the discrepancy. Fault family: complete review accounting.

The P1s do **not** share one cause: they concern fresh-boot eligibility, drain evidence and unsupported process lifecycles. Refusing ambiguous first labelling, unacknowledged lost-box detach, drains with unresolved replication failures, and unsupported process shapes would remove the reported cases while retaining a narrower feature. Cutting automatic migration alone would leave the first-labelling failure.

Round 3 is exhausted; a fourth review requires Paul’s approval under the stopping rules.

**NOT READY**