| Round-1 finding | Disposition |
|---|---|
| 1 — P1, destructive purge | **Partly resolved; P1 remains.** Quarantine preserves bytes, but refusal does not persist across retries. Finding 1 below. |
| 2 — P1, mixed-version floor | **Partly resolved; remaining gap is P2.** Deployment-wide gating and Paul’s accepted alert policy are specified; the referenced listing loses completeness. Finding 3. |
| 3 — P1, premature detach | **Partly resolved; P1 remains.** Two-step drain retains access, but its completion check does not establish shutdown. Finding 2. |
| 4 — P1, lost-box destination eligibility | **Resolved.** Destination choice no longer requires every box to be fresh. |
| 5 — P1, labelled-route fallback | **Resolved.** The authoritative flag and competing-connected-box test address the failure. |
| 6 — P1, sidecars and worker shutdown | **Partly resolved; remaining gap is P2.** The sidecar cut removes assignment work, but its exclusion inventory is missing. Finding 4. |
| 7 — P1, cross-placement conditional write | **Resolved.** Region and creation-time checks address the reported race. |
| 8 — P2, perpetual forward-row writes | **Resolved.** The comparison now distinguishes labels from bindings. |
| 9 — P2, end-to-end fixture | **Partly resolved; P2 remains.** Fixture requirements improve substantially; access, expiry coverage and scratch paths remain incomplete. Finding 6. |
| 10 — P2, request budgets | **Partly resolved; P2 remains.** Numbers are stated but contradict the prescribed readers. Finding 5. |
| 11 — P2, census registration | **Resolved.** Setter recognition, selected inventory and schema review are explicitly required. |

Reviewed at `e5a1f614e3b402b3f6e20cfafc6d0909ef91404a`. No files changed, subagents spawned or tests run.

1. **P1 — Task 4: A second wake can boot empty after the first wake quarantines the database and refuses.**

   **Evidence:** The [plan’s restore tests and implementation](docs/superpowers/plans/2026-10-30-managed-fleets-1b-box-per-instance.md:91) distinguish “copy set aside” from “no local copy, nothing set aside,” and publish the assignment marker only after success. No persistent restore obligation is specified. Today, [absence of a database and replica produces a fresh boot](internal/activator/backend_exec.go:962).

   **Failure scenario:** Wake one moves the database into `.superseded`, finds no replica and refuses. Wake two—or a wake after restarting the agent—finds no database, no assignment marker and nothing newly moved. It meets the prescribed fresh-boot conditions, despite the quarantined database still containing the instance’s data. A destination that has never hosted a previously running instance has the same ambiguity when its replica is absent.

   **Fix:** Persist a restore-required obligation before moving files; retain it across failures and restarts. Permit fresh boot only with positive evidence that this is a new instance. Test two consecutive absent-replica wakes, process restart, interrupted quarantine and a previously used instance arriving on a clean destination.

   **Fault family:** Assignment changes must prevent stale serving without abandoning unrecovered data. Carries R1 finding 1.

2. **P1 — Tasks 6 and 7: “Empty heartbeat plus no assigned records” does not prove drain completion.**

   **Evidence:** That is the entire prescribed [`boxEmpty` condition](docs/superpowers/plans/2026-10-30-managed-fleets-1b-box-per-instance.md:113). Heartbeat [instance counts derive from registry routes](internal/status/snapshot.go:1035). Retirement [starts shutdown asynchronously](internal/activator/activator.go:3083); an unproven worker stop [retains the lease](internal/activator/activator.go:4388).

   **Failure scenario:** A box publishes an empty heartbeat, then starts an instance before its next heartbeat. Drain relabels that instance. The still-fresh, pre-drain heartbeat says empty and no record now names the source, so detach succeeds before the source reads the relabel. This recreates R1’s access-revocation failure. Even a newer heartbeat can report zero routes while asynchronous shutdown and final replication remain unfinished.

   **Fix:** Require an acknowledgement tied to the drain and observed assignments, published only after affected processes stop and lease/replication cleanup completes. Reject missing, pre-drain or incomplete evidence. Exercise both detach doors with delayed record reads, delayed shutdown and retained leases.

   **Fault family:** Drain completion must precede credential revocation. Carries R1 finding 3.

3. **P2 — Task 2: The referenced system-status listing does not preserve heartbeat completeness.**

   **Evidence:** The [activation gate](docs/superpowers/plans/2026-10-30-managed-fleets-1b-box-per-instance.md:16) relies on the complete deployment listing used by system status. However, [`systemBoxes` discards `loadBoxes`’ completeness result](internal/console/apisystemupdate.go:287). Its returned partial flag covers enumeration/read errors, not every skipped heartbeat.

   **Failure scenario:** Reusing that helper allows a corrupt or capped heartbeat listing to appear complete. The gate can evaluate only the surviving, sufficiently new boxes.

   **Fix:** Name and implement a completeness-preserving deployment reader, combining every prefix’s completeness flag. Test a skipped below-floor heartbeat and a capped listing through that actual reader.

   **Fault family:** Mixed-version preservation and enforcement of assignment authority. Remaining implementation gap from R1 finding 2; Paul’s accepted rollback risk is unchanged.

4. **P2 — Task 2: The specified inventory cannot determine `HasSidecars`.**

   **Evidence:** [`loadFleetView`](docs/superpowers/plans/2026-10-30-managed-fleets-1b-box-per-instance.md:60) derives both load and sidecar presence from `AppsPlacedOn` plus `ListRecordsCompleteJudged`. That reader [lists instance records only](internal/provision/lifetime_judge.go:172). Sidecars require their [separate prefix and reader](internal/provision/sidecar.go:404).

   **Failure scenario:** Following the stated inventory leaves existing sidecars invisible, so the “fleet has no sidecars” gate cannot be established.

   **Fix:** Specify the sidecar inventory explicitly, including unreadable-record handling and its request cost. Test an app containing only sidecars. The rootfs-worker shutdown mechanism exists at `activator.go:4388`; replace the plan’s misleading reference to `:5642`, which is the standalone-worker exclusion.

   **Fault family:** Sidecar exclusion must be established before activating instance assignments. Remaining gap from R1 finding 6.

5. **P2 — Tasks 2 and 6: The idle-pass request budget contradicts the required inventory.**

   **Evidence:** The [budget promises zero record GETs](docs/superpowers/plans/2026-10-30-managed-fleets-1b-box-per-instance.md:22), while Task 2 requires a complete record inventory. [`ListRecordsComplete`](internal/provision/provision.go:3068) reads every record; the judged variant [also fetches each record](internal/provision/lifetime_judge.go:47). Assignment mutations additionally reread records under CAS.

   **Failure scenario:** An idle fleet containing records exceeds the stated budget on every pass. The promised counting test cannot pass using the prescribed readers without an additional cache or change-detection mechanism.

   **Fix:** State the actual inventory, lifetime-observation, binding and mutation-read costs, including deployment-wide heartbeat and sidecar reads. Alternatively, specify the cache and its invalidation/completeness contract. Keep one inventory per pass and test cold and unchanged passes separately.

   **Fault family:** Placement work must have bounded store traffic and complete drain evidence. Carries R1 finding 10.

6. **P2 — Task 7: The fixture still needs a callable console seam and an actual lease-expiry case.**

   **Evidence:** The [fixture requirements](docs/superpowers/plans/2026-10-30-managed-fleets-1b-box-per-instance.md:127) directly call unexported `console.Server.fleetRelabelPass` from a fixture borrowing package-local [`host` test helpers](internal/host/movesoffline_e2e_test.go:3). The scripted scenario heals the source and releases its lease; it never demonstrates takeover after expiry. The [run command](docs/superpowers/plans/2026-10-30-managed-fleets-1b-box-per-instance.md:130) still uses `/tmp/k`.

   **Failure scenario:** The direct cross-package call does not compile without another interface. Cooperative release can pass while expiry takeover remains untested. The scratch recipe conflicts with the supplied machine instructions.

   **Fix:** Name an exported fixture seam with clock injection, add a stopped-renewal/expired-lease case alongside the renewing partition, and use an owned, short disk-backed scratch directory with cleanup.

   **Fault family:** Test evidence must exercise the production ownership and restore mechanisms. Carries R1 finding 9.

7. **P2 — Tasks 6 and 8: CLI documentation omits the new drain workflow and retains contradictory detach advice.**

   **Evidence:** The [task file list](docs/superpowers/plans/2026-10-30-managed-fleets-1b-box-per-instance.md:111) omits `docs/site/cli.md`. Its [existing fleet instructions](docs/site/cli.md:2168) tell operators to detach first when a key may have leaked.

   **Failure scenario:** The new detach refusal sends operators into a workflow the command reference neither documents nor reconciles with its existing advice.

   **Fix:** Document `fleets drain`, completion/refusal semantics, subsequent detach and `LABELS PAUSED`; revise the existing detach-first guidance.

   **Fault family:** The API/CLI workflow must explain how an operator completes the job.

P3: None.

The restore and drain families now recur across two rounds. Under stopping rule 2, pause further local fixes and choose among refusing unsupported cases, cutting automatic migration, or enforcing each invariant centrally with failure-injection tests. I recommend the centralized restore obligation and drain acknowledgement.

**NOT READY**