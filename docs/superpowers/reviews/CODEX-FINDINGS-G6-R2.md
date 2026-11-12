| Prior finding | Disposition | Round 2 result |
|---|---|---|
| G6-1.1 | partly | WAL observation added, but continuous changes reset its timer; G6-2.1. |
| G6-1.2 | partly | Upload-completion timestamp removed, but capture can still erase outstanding-write age; G6-2.1. |
| G6-1.3 | partly | Cancellation covers a newly selected fenced finalization, not an ordinary finalization already blocked; G6-2.3. |
| G6-1.4 | fixed | Awake-state guard prevents duplicate stops; proposed `Done()` ends the watcher. |
| G6-1.5 | partly | Immediate kill proposed, but it targets the wrong cgroup and does not establish the claimed acknowledgement boundary; G6-2.2–2.4. |
| G6-1.6 | fixed | Numeric template pin and matching observation precede replacement. |
| G6-1.7 | fixed | Rollback drains and removes before reducing `box_count`. |
| G6-1.8 | fixed | HA app creation requires a person; manifest creation remains person-only. |
| G6-1.9 | fixed | App-row intent distinguishes HA creation from unrelated existing apps. |
| G6-1.10 | partly | Overlap included, but its concurrency and supported-size assumptions remain incorrect; G6-2.6–2.7. |
| G6-1.11 | partly | Running and maintenance promises corrected; the new idle-outage row remains inaccurate; G6-2.9. |
| G6-1.12 | fixed | App-create endpoint corrected to `/new`. |

Reviewed `design-g6` at `d4c4d8419aaf5437f6630550ab1c8dfc994ae142`, round 2, FINAL. Litestream citations refer to v0.5.14.

**G6-2.1 — P1 — Write fence §3.1: the revised timers still lose outstanding-write age**

- **Invariant:** An unreplicated commit’s age must survive further writes and local capture.
- **Claim:** `tW` and the sampled capture history bound lost commits to 33 seconds.
- **Evidence:** The spec defines `tW` as when the WAL **last** changed without `L` advancing (`write-fence-design.md:76-90`). With capture blocked and writes every second, `tW` resets every second while `L = R`; neither condition trips. Separately, a commit at t=0 captured at t=29 stops satisfying the capture-stall condition and starts the capture timer at t=29. A hung upload then permits fencing around t=60. A one-second capture interval is not a capture-duration bound: Litestream runs synchronous capture and backs off after errors (`db.go:2696-2715`).
- **Fix:** Preserve the earliest unresolved WAL observation through subsequent changes and its eventual capture, clearing it only when replication proves coverage. Add continuous-write capture-stall and delayed-capture-then-hung-upload witnesses.

**G6-2.2 — P1 — Write fence §3.2 step 3: `KillHost` does not kill HA instance processes**

- **Invariant:** Fence termination must cover the actual containment of every writer.
- **Claim:** Calling the existing `KillHost` immediately kills the HA host’s writers.
- **Evidence:** HA requires nested layout (`internal/activator/hawake.go:149-171`). Nested generations start through systemd (`genbackend.go:299-307`) in `instancectl.SliceName(host)` (`internal/instancectl/gen.go:65-72`). `KillHost` instead opens the agent’s `carlos-exec@<host>` cgroup and returns success when it is absent (`internal/activator/genbackend.go:666-707`). That can leave the HA instance running; `haHostEmpty` subsequently examines the different systemd slice (`harelease.go:50-72`).
- **Fix:** Specify a root-authorized kill of the actual host slice, covering all generations and roles and preventing racing starts. Keep the whole-slice emptiness proof. Test nested HA processes with the exec cgroup absent.

**G6-2.3 — P1 — Write fence §3.2 steps 2–4: an existing stop cannot switch while blocked**

- **Invariant:** Fence cancellation must interrupt shutdown already in progress without duplicating finalization.
- **Claim:** Reading `e.fenced` before each wait makes an ordinary stop switch promptly to killing and fenced release.
- **Evidence:** A fence can arrive after the check: the stop may already be receiving from `startDone` (`internal/activator/activator.go:4852-4853`), joining operations (`opset.go:152-159`), or draining the process (`activator.go:4953-4960`). It cannot reread the flag until that operation returns. Worse, ordinary `finalize` holds `finMu` while `SyncAndWait` waits behind the hung upload (`internal/lease/release.go:225-235`; Litestream `replica.go:134-136`). Selecting a new finalizer later does not cancel that existing wait.
- **Fix:** Define a fence signal that interrupts active waits and cancels replication independently of acquiring `finMu`. Preserve one finalization owner. Test fencing after each wait has begun, including after ordinary finalization enters `SyncAndWait`.

**G6-2.4 — P1 — Write fence §§3.2, 4–5: asynchronous killing cannot guarantee zero acknowledgements after the log line**

- **Invariant:** The acknowledgement boundary must match the enforcement boundary.
- **Claim:** Every request in flight at the fence fails without acknowledgement; no 2xx follows the fence line.
- **Evidence:** The proposed sequence logs at the lease latch, then schedules the watcher and stop before killing (`write-fence-design.md:90-92,117-140`). Already admitted requests execute `proxy.ServeHTTP` outside the admission lock (`internal/activator/activator.go:6565-6577`). They can commit and return success between the latch and kill. Killing also cannot retract a response already buffered downstream.
- **Fix:** Distinguish admission refusal, writer cessation and client receipt. Include the bounded cessation interval in the loss guarantee and revise the exit assertions accordingly, or specify an additional response-enforcement mechanism. Exercise the latch-to-kill interleaving explicitly.

**G6-2.5 — P1 — Pool path §§3.1–3.2: HA placement can change before enable**

- **Invariant:** A born-HA app’s chosen region and pool must remain coherent before and after manifest creation.
- **Claim:** Immutable `ha_pool` leaves nothing new to race, and the HA app cannot change region.
- **Evidence:** CLI app creation leaves the manifest absent. `appPolicy` treats absence as unpooled and unrestricted (`internal/console/regioncandidates.go:289-294,313-321`); `setAppRegion` therefore permits changing the row’s region (`appregionset.go:314-358`). The proposed refusal applies only when the manifest identifies an HA pool (`pool-path-design.md:131-135`). Enable subsequently copies the old pool into the new region. Instance creation also accepts an explicit region instead of the app default (`apiinstances.go:1871-1888`), while the proposed manifest sets no regional restriction.
- **Fix:** Enforce the born-HA region/pool binding from the app row at both region-change doors, including before enable. Validate it again during enable and constrain instance placement to that binding. Test sequential and concurrent create → region-change → enable.

**G6-2.6 — P1 — Capacity §3: one release agent does not bound tenant overlap concurrency**

- **Invariant:** Survivor capacity must include every permitted simultaneous generation.
- **Claim:** Counting one extra copy of the largest app bounds promote overlap.
- **Evidence:** Rollout scheduling is per account/app, not globally serialized (`internal/rollout/policy.go:14-15`). Each app’s configurable `SwapConcurrency` controls concurrent dispatch (`policy.go:42-43`; `scheduler.go:61-75`), and the API permits values above one (`internal/console/apiswap.go:67-76`). Three standard instances with concurrency three need `300 + 6 × 512 = 3372 MiB`, exceeding the medium’s 2840 MiB despite fitting the advertised three-standard envelope.
- **Fix:** Calculate overlap from permitted per-app concurrency across the pool, or enforce the stated single-overlap restriction. Include that maximum workload in the capacity witness.

**G6-2.7 — P2 — Capacity §§2–5: the size table and mixed-size arithmetic are incomplete**

- **Invariant:** Every advertised workload must satisfy the stated memory formula.
- **Claim:** A medium supports a first app of any size and one large plus one standard with overlap.
- **Evidence:** `xlarge` is a supported 2048 MiB size (`internal/cgroup/sizes.go:21`); one with overlap requires `300 + 2 × 2048 = 4396 MiB`. The mixed-size table entry requires `300 + 1024 + 512 + 1024 = 2860 MiB`, exceeding 2840.
- **Fix:** Include `xlarge`, qualify “any size,” and remove or correct the mixed-size recommendation. State the enforceable admission envelope before first-app selection.

**G6-2.8 — P2 — Pool path §3.1 step 2: unconditional pool equality breaks existing operator-managed apps**

- **Invariant:** Legacy manifests retain their existing update behavior.
- **Claim:** Any manifest whose pool differs from `apps.ha_pool` returns 409.
- **Evidence:** Existing operator-managed manifests have nonempty pools, including the canaries identified in pool-path §1, but their pre-existing app rows have no HA creation intent. The proposed comparison therefore rejects their enable updates. Today those updates preserve Pool and Regions (`internal/console/apiinstances.go:3592-3597`).
- **Fix:** Apply the intent-equality rule only to apps carrying born-HA intent. Preserve legacy operator-managed manifests and test updates to both HA and non-HA named pools.

**G6-2.9 — P2 — Pool path §4: the idle-storage-outage promise still overstates unavailability**

- **Invariant:** Published outage behavior must match the serving and recovery paths.
- **Claim:** An idle app becomes unavailable until its server is replaced when storage connectivity fails.
- **Evidence:** Without pending writes the proposed fence does not trip. Serving checks lease health, not storage reachability (`internal/console/../activator/haleaseloss.go:95-103`), so requests can still succeed before renewal failure. Write-fence §4 also explicitly permits recovery after storage returns through the owed marker and reacquire path, without replacing the server.
- **Fix:** Describe refusal after lease failure and recovery when storage returns; reserve operator termination for a holder that cannot recover.

The outstanding-write-age, writer-cessation and release-cancellation families remain unresolved across both rounds. The final-round budget is exhausted; no round 3.

Verdict: NOT READY