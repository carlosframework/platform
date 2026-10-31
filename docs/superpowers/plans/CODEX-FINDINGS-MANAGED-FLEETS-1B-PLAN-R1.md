Reviewed round 1 of 3 at `1ea7e8194e208da19c7b53eba34deafcd1457d4b`. No files changed, subagents spawned, or tests run.

1. **P1 — Task 4: Purging on a missing or changed marker can destroy the only surviving writes.**

   **Evidence:** The plan requires deletion before restore, including when no marker exists (`docs/superpowers/plans/2026-10-30-managed-fleets-1b-box-per-instance.md:138`, `:147`). `reconcileSeedMarker` instead preserves an unmarked database (`internal/activator/seedplace.go:231–244`). A failed final replication can still release the lease (`internal/lease/lease.go:549–574`), and an absent replica becomes a fresh boot (`internal/activator/backend_exec.go:916–969`).

   **Failure scenario:** An existing instance has a local database containing an unreplicated tail. The initial labelling pass assigns it to that same box. Its next wake finds no `.assigned` marker, deletes the database and WAL, and restores an older replica—or boots empty if none exists. An assignment mismatch establishes that the copy must not serve; it does not establish that its bytes are disposable.

   **Fix:** Preserve the displaced database and replication artifacts in quarantine before restoring into a separate target. Define recovery/refusal when the replica is absent or unreadable. Specify marker establishment for a genuinely fresh first boot as well as a successful restore. Test an unreplicated tail, absent replica, failed restore, and interrupted marker publication.

   **Fault family:** Assignment changes must prevent stale serving without destroying unrecovered data.

2. **P1 — Tasks 1, 2 and 6: The version floor does not cover all readers and writers, or remain enforced after activation.**

   **Evidence:** The gate checks active fleet boxes only (plan `:16`, `:76`), although the plan acknowledges that older console and platform-box writers drop the fields (`:58`). Record mutations decode and marshal the typed record (`internal/provision/provision.go:1093–1139`). The existing hub binding writer has no label guard (`internal/registry/forward.go:35–42`). Fleet authentication admits every active registration without a version condition (`internal/registry/fleets.go:625–636`).

   **Failure scenario:** Both fleet boxes upgrade, so the new console begins labelling, while the hub still runs its older binary. The hub ignores the assignment and continues applying bindings. An older record writer can also erase the assignment. Separately, adding or downgrading a box after labelling leaves existing labelled records visible to a binary that mints every fleet record and can reuse its stale local database after acquiring the lease.

   **Fix:** Specify an activation barrier covering the console, hub and every record-writing binary. Preserve that barrier through subsequent box admission and downgrade paths. Add mixed-version tests for an older hub, an older record writer, and an older box introduced after labels already exist.

   **Fault family:** Mixed-version preservation and enforcement of assignment authority.

3. **P1 — Task 6: Detach revokes access before the old box has drained.**

   **Evidence:** The plan calls `relabelOff` immediately before `SetFleetBoxStatus` (plan `:205`). Both detach doors currently perform that status write (`internal/console/fleets.go:569`, `:1479`). Detached boxes disappear from the authentication map (`internal/registry/fleets.go:636`); reload closes their channels (`internal/edge/tunnel.go:314–322`), and the store API refuses their subsequent reads (`internal/edge/storedoor.go:111–126`). Fleet boxes can obtain deployment records through this API (`internal/host/agent.go:75–85`).

   **Failure scenario:** The hub reloads the detach before the old box reads its relabelled records. That box can no longer observe the change that should retire its rows. If its data-bucket access still works, it can keep renewing the lease and block the destination indefinitely. Relabelling alone does not satisfy the spec’s drain requirement.

   **Fix:** Preflight destinations for all affected records, prevent new assignments to the draining box, and retain its control access until stopping, final replication and lease release are confirmed. Define the unavailable-box completion path separately. Test both detach doors with a live writer whose next record read is delayed until after the detach request.

   **Fault family:** Drain completion must precede credential revocation.

4. **P1 — Tasks 2 and 6: The chooser’s freshness requirement prevents the specified lost-box failover.**

   **Evidence:** `fleetLabelReady` requires two or more active boxes, “every one fresh” (plan `:76`). Lost-box migration uses `chooseFleetBox(..., exclude)` (`:205`), while its required test leaves `pi-1` active but silent for 21 minutes (`:196`). Freshness is explicitly determined from heartbeat age (`internal/status/fleet.go:138–139`).

   **Failure scenario:** In a two-box labelled fleet, `pi-1` becomes lost. The fleet fails the chooser’s readiness gate precisely when the worker needs to move its records to `pi-2`. Excluding `pi-1` before applying the same two-box requirement also fails: only one candidate remains.

   **Fix:** Separate initial activation eligibility from destination eligibility for an already-labelled fleet. A lost or draining source must not prevent selection of a compatible, fresh survivor. Keep the lease acquisition as the final writer exclusion. Test this distinction directly, including one surviving destination.

   **Fault family:** Failover eligibility must remain satisfiable when the source is unavailable.

5. **P1 — Task 5: Keeping `fleetChannelFor` unchanged contradicts the required labelled-route behavior.**

   **Evidence:** The plan says the fallback stays and a disconnected assigned box produces 503 (`:175`). The actual function falls through from an unavailable named box to the first connected fleet box (`internal/edge/edge.go:3223–3232`). Its signature receives no indication that the label is authoritative rather than a binding.

   **Failure scenario:** A forward row names `pi-2`; only `pi-1` is connected. The hub sends the request to `pi-1`, which no longer mints that host. The planned `TestLabelledForwardDoesNotFallBack` cannot pass with the prescribed implementation.

   **Fix:** Carry the authoritative-label distinction into proxy selection. For labelled rows, an unavailable assigned channel must return `errFleetDark`; retain fallback for unlabelled rows. Exercise the test with another box connected.

   **Fault family:** Traffic must follow the authoritative assignment.

6. **P1 — Tasks 1–3 and 6: The proposed record interfaces do not implement sidecar placement, and row deletion does not establish worker shutdown.**

   **Evidence:** Task 1 adds fields and a setter only for `provision.Record` (plan `:43`), while sidecars use a separate `SidecarRecord` (`internal/provision/sidecar.go:71–87`) and `sidecars/<name>.json` keys (`:125–129`). The sidecar create door constructs that separate type (`internal/console/apisidecars.go:305–318`). Task 2’s listing reads instance records (`internal/provision/lifetime_judge.go:165–177`). Task 3 claims removal stops the instance through `RetireExcept` (plan `:118`), but that method explicitly skips workers (`internal/activator/activator.go:5642–5652`).

   **Failure scenario:** Implementing the stated interfaces leaves sidecars unlabelled and absent from load counting and evacuation. Passing their records to `ownsRecord(Record)` does not compile. Even after adding their fields, deleting a sidecar row does not prove that its running worker released the lease.

   **Fix:** Specify sidecar fields, conditional mutation, complete listing, assignment convergence and inclusion in every placement/drain calculation. Name and verify the worker shutdown path. Add an always-on sidecar migration test that proves the old process stops and the destination acquires its lease.

   **Fault family:** Sidecar execution and lifetime must follow the same assignment authority as instances.

7. **P1 — Tasks 1 and 6: Comparing only the old label permits a stale decision to assign a record in another fleet.**

   **Evidence:** `SetRecordFleetBox` conditions only on `wantLabel` (plan `:43`). `SetRecordRegion` clears labels on a placement change (`:49`). Placement uses account/app locks (`internal/console/fleets.go:760–761`) and updates records through `SetRecordRegion` (`:859`); the new worker uses a separate fleet lock (plan `:205`). The update scaffold rereads the latest record and applies its mutation (`internal/provision/provision.go:1093–1139`).

   **Failure scenario:** The worker reads an unlabelled instance in `fleet/pi`. A concurrent placement moves it to `fleet/rho`, still with an empty label. The worker’s `wantLabel == ""` succeeds and assigns `pi-1` inside `fleet/rho`. If rho has no such box, no box mints the instance.

   **Fix:** Guard the mutation with the expected fleet/region and record lifetime, plus the expected assignment pair where present. Revalidate these conditions on every CAS retry. Add a race test that changes placement between listing and assignment.

   **Fault family:** A placement decision must apply only to the record state it examined.

8. **P2 — Task 5: Comparing `FleetBox` unconditionally prevents quiet reconciliation of unlabelled rows.**

   **Evidence:** The plan requires `forwardCurrent` to compare `FleetBox` while preserving binding-owned values for unlabelled records (`:166`, `:175`). Existing `PutForward` preserves the stored binding when the region is unchanged (`internal/registry/forward.go:269`).

   **Failure scenario:** An unlabelled record produces an empty desired `FleetBox`, while its stored row has a binding. Every pass detects a difference; `PutForward` preserves that difference, so every subsequent pass writes again.

   **Fix:** Compare the declared label separately, and compare `FleetBox` against it only when an authoritative label exists. Test repeated reconciliation of an unlabelled, bound row with a write counter.

   **Fault family:** Reconciliation must converge to a stable no-write state.

9. **P2 — Task 7: The proposed end-to-end recipe needs explicit harness extensions.**

   **Evidence:** `newE2EWorld` constructs two regions and two data buckets, not two boxes sharing one fleet bucket (`internal/host/movesoffline_e2e_test.go:225–229`, `:327–349`). Its clock setter changes only `offWorld.now` (`:437–440`). Lease acquisition and expiry use wall time (`internal/lease/lease.go:191–206`; `internal/lease/legacytake.go:65`), and lease identity is process-global (`internal/lease/self.go:11–24`). The fixture documents a fake activator wake backend (`internal/host/movesoffline_e2e_test.go:59–62`).

   **Failure scenario:** Advancing the fixture clock does not expire the real lease. Two in-process backends do not automatically acquire distinct box identities, and reusing the fixture does not itself exercise two real writers.

   **Fix:** Specify a fleet-specific fixture with a shared data bucket, real wake backends, controlled per-box identity, an accessible relabel-pass/clock seam, and deterministic lease expiry. Include a partitioned source that continues renewing, not only a stopped agent. Replace the plan’s `/tmp/k` test directories with disk-backed scratch paths.

   **Fault family:** Test evidence must exercise the production ownership and restore mechanisms.

10. **P2 — Tasks 2 and 6: The request budget and counting tests are missing.**

    **Evidence:** The spec requires numerical request budgets and store-call tests (`docs/superpowers/specs/2026-10-28-managed-fleets-design.md:437–446`). The plan specifies only a five-minute interval (`:20`). Load calculation walks records (`:89`); `ListRecordsCompleteJudged` lists each app’s prefix and observes each record (`internal/provision/lifetime_judge.go:172–194`).

    **Failure scenario:** Recomputing fleet load for every assignment repeats the full walk, making initial labelling or evacuation quadratic in record count. Steady-state scans also have an unspecified cost.

    **Fix:** State LIST/GET/PUT budgets for idle passes, creates, initial labelling and evacuation. Read one complete inventory per fleet pass, update its load counts after successful writes, and assert call counts. Treat truncated or skipped records as incomplete evidence for detach.

    **Fault family:** Placement work must have bounded store traffic and complete drain evidence.

11. **P2 — Tasks 1 and 8: The record-write census does not recognize the proposed setter automatically.**

    **Evidence:** The plan expects the census to name `SetRecordFleetBox` and proposes an overlay (plan `:63`). Typed writers are recognized through an explicit name table that lacks this setter (`internal/provision/plan9_b8_census_test.go:52–76`). The test explicitly selects `fleetPublicRoutesWriteCensusInventory()` (`:369`).

    **Failure scenario:** A setter implemented only through `updateRecord` is not automatically classified as the new typed API. Its callers can escape that recognition, and an overlay function added beside the existing inventory is unused unless the test selects it.

    **Fix:** Register the new instance and sidecar setter names, extend the census rejection witnesses, select the new overlay, and inventory subsequent callers. Include both route columns in the root census schema review; retain the required independent reviewer approval.

    **Fault family:** Census coverage must include every assignment-writing authority.

P3: None.

**NOT READY**