Reviewed `1262cb971bf2696be31c98fe46933e0c9b468dd5` against `1f8c8874a`. **Three P1 findings and two P2 findings.** No files edited, subagents spawned, or tests run. Diff whitespace and changed-file formatting checks pass.

Round-2 findings against rev 3:

- **Astra P1-1 / Fable P1-1:** No longer applies; the eligibility digest is gone.
- **Astra P1-2:** Shared dispatch fixes the bypass, but session ordering remains unsound; finding 1 below.
- **Astra P1-3 / Fable P2-2:** No longer applies; there is no cached cross-record eligibility.
- **Astra P2-4:** Partly fixed; remaining bounds and recovery problems are findings 3 and 5.
- **Astra P2-5:** No longer applies; the 512-host scan and latency claim are gone.
- **Astra P2-6:** No longer applies; joining dry runs have no eligibility set to mutate.
- **Fable P2-1:** No longer applies; the additional marker sweep is gone.
- **Fable P2-3:** No longer applies; there is no 512-host cutoff.
- **Fable P3, mismatch retry:** No longer applies; no digest or sweep cursor remains.
- **Fable P3, stale fall-through:** Fixed; dispatch returns before considering a rejected marker.
- **Fable P3, clock skew:** Still applies; included in finding 1.
- **Fable P3, whole-tick deadline:** No longer applies; the separate tick is gone.
- **Fable P3, unreadable-journal test:** No longer applies to eligibility publication, which was removed.

1. **P1 — `PickupBy` can reject the session the console currently holds.**

   **Evidence:** [dispatch rejects different IDs with an earlier or equal deadline](/home/paulca/.cache/p1682-m2/internal/host/interactive.go:215). The console [assigns that deadline before writing the grant](/home/paulca/.cache/p1682-m2/internal/console/apiinteractive.go:419), and only subsequently [attempts admission](/home/paulca/.cache/p1682-m2/internal/console/apiinteractive.go:435). Reservations are [per session ID](/home/paulca/.cache/p1682-m2/internal/console/interactivehub.go:214), not serialization of admissions per host.

   **Failure scenario:** On one console, request A receives its timestamp and stalls writing its grant. Request B receives a later timestamp, is admitted, is observed by the worker, then ends. A’s grant write finishes and A is admitted after B. Dispatch nevertheless rejects A until B’s deadline passes; A’s earlier deadline has already expired then. No clock skew is required. Across consoles, clock skew introduces another inversion, and [a foreign console’s marker is treated as non-live](/home/paulca/.cache/p1682-m2/internal/console/interactivehub.go:195).

   **Fix:** Order by an authoritative admission/record generation, or verify current marker identity when ordering is ambiguous. Add deterministic coverage for overlapping same-console admissions and cross-console replacement.

   **Fault family:** Session ordering must preserve current authoritative admission. Repeated family.

2. **P1 — Moving pickup ahead of plans weakens the disabled-host wake gate.**

   **Evidence:** [Runs now precede `plansPass`](/home/paulca/.cache/p1682-m2/internal/host/changeindex.go:506), as they do in [the floor](/home/paulca/.cache/p1682-m2/internal/host/instancesfloor.go:71). Plans [publish the disabled-host snapshot](/home/paulca/.cache/p1682-m2/internal/host/plans_pass.go:139); that snapshot is [wired into the activator](/home/paulca/.cache/p1682-m2/internal/host/agent.go:779) and [consulted before waking](/home/paulca/.cache/p1682-m2/internal/activator/activator.go:2200). Pickup can synchronously wake through [`WithDuty`](/home/paulca/.cache/p1682-m2/internal/activator/haduties.go:373).

   **Failure scenario:** The bucket now disables a sleeping host, while the previous plans snapshot permits it. The same pass observes a queued run. Previously, plans refreshed before pickup and refused the wake. Now pickup can wake and launch first. Subsequent publication does not promptly undo this: [the sweep deliberately preserves attached commands](/home/paulca/.cache/p1682-m2/internal/activator/activator.go:6068).

   **Fix:** Refresh the relevant plans admission state before dispatch, or keep the plans leg before starts. Add a test changing disabled state between passes. Correct the spec’s claim that these stages produce nothing pickup reads.

   **Fault family:** Reordering must preserve admission-gate freshness.

3. **P1 — Pickup’s timeout also expires its lost-response recovery.**

   **Evidence:** [`bucketRunSink.Pickup` gives the CAS and read-back the same timeout context](/home/paulca/.cache/p1682-m2/internal/host/runrelay.go:72). [`pickedAnyway` derives its read contexts from that parent](/home/paulca/.cache/p1682-m2/internal/host/runs.go:379). Failed pickup [forgets the active handle](/home/paulca/.cache/p1682-m2/internal/host/runs.go:304); subsequent same-boot cleanup [requires an existing result](/home/paulca/.cache/p1682-m2/internal/host/runs.go:218).

   **Failure scenario:** The queued-to-picked write lands, but its response stalls until the new 30-second deadline. Read-back immediately fails because its parent is already expired. The run is never launched, has no result, and remains picked until lost-run sweeping.

   **Fix:** Give recovery a usable, separately bounded context derived from the original caller, or reserve recovery time within an overall budget. Test a committed write whose response ends at the CAS deadline; the [existing immediate-error test](/home/paulca/.cache/p1682-m2/internal/host/runs_test.go:419) does not cover this.

   **Fault family:** Bounded mutation must retain uncertain-outcome recovery.

4. **P2 — The move/session exclusion claimed by the spec is not enforced.**

   **Evidence:** [`InteractiveAdmit` refuses an existing move](/home/paulca/.cache/p1682-m2/internal/provision/interactive.go:67), but the reverse direction is absent: [legacy move admission](/home/paulca/.cache/p1682-m2/internal/provision/provision.go:1569), [Phase 1 admission](/home/paulca/.cache/p1682-m2/internal/provision/provision.go:1609), and [offline admission](/home/paulca/.cache/p1682-m2/internal/provision/offline_move.go:191) check open runs, not interactive markers. Binary instances [support sessions](/home/paulca/.cache/p1682-m2/internal/activator/cmdunit.go:391), so the rootfs move prohibition does not establish mutual exclusion.

   **Failure scenario:** A session is admitted first, then a binary instance’s move advances to cutting before pickup. Both markers can coexist. Previously the [legacy cutting step installed its fence](/home/paulca/.cache/p1682-m2/internal/host/movespass.go:1583) before interactive dispatch. The reordered leg can start the session first. Existing fencing still protects the eventual cut, but the claimed unchanged outcome is false.

   **Fix:** Enforce the required move/session exclusion at admission or pickup, including already-coexisting markers, and test this ordering. Correct the safety argument.

   **Fault family:** Bidirectional exclusion between moves and sessions.

5. **P2 — Store reads outside the new timeout wrappers still hold `passMu`.**

   **Evidence:** Pickup [calls `WithDuty` with the pass context](/home/paulca/.cache/p1682-m2/internal/host/runs.go:244). Its classification can [fall back to `Config.Record`](/home/paulca/.cache/p1682-m2/internal/activator/hawake.go:154), whose production implementation [reads without adding a deadline](/home/paulca/.cache/p1682-m2/internal/host/agent.go:4266). The [replica recheck](/home/paulca/.cache/p1682-m2/internal/host/runs.go:294) also reaches an [unbounded record callback](/home/paulca/.cache/p1682-m2/internal/activator/wakeidentity.go:264). AWS transport bounds are explicitly [inactivity limits, not whole-call deadlines](/home/paulca/.cache/p1682-m2/internal/rootaws/stall.go:51).

   **Failure scenario:** A slow classification or replica read retains the worker-wide lock and blocks unrelated dispatches, despite the request, pickup and cleanup deadlines.

   **Fix:** Bound these admission reads too, preserving detached execution and relay lifetimes. Add deadline-propagation tests through the real callback paths.

   **Fault family:** Bounded progress while sharing worker locks. Repeated family.

No new P3 findings.

The lock order is consistently `passMu → mu`; I found no production re-entry or reverse acquisition. The new deadlines do not reach launched execution contexts, and relay pickup itself is unchanged. The source guards detect the current textual reorder and direct-call bypass; the lock probes exercise ordinary passes, not `bootPass`. The dispatch test verifies timestamp comparison but cannot establish admission chronology. The changed reader-replacement test preserves its original assertions and is faithful for that reader scenario.

Census verdicts:

- **`runsWorker.pickupOwned`: APPROVE.** The [changed request read](/home/paulca/.cache/p1682-m2/internal/host/runs.go:263) retains its key, store, validation, ownership checks and detached execution. No new input or read authority is introduced.
- **`internal/host` envelope: REJECT.** Findings 2 and 4 invalidate the reorder’s gate-preservation argument; finding 3 breaks pickup recovery. The unchanged-read-site count does not establish behavioral safety.

Round 3 exhausts the review budget. A fourth round requires Paul’s approval.

**NOT READY**
