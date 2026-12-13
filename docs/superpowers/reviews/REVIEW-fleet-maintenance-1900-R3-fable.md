# Fable 5.2 round 3, fleet-maintenance (#1900), round 3 change a24409b6c..75571bde1

claude -p --model claude-fable-5-2 --permission-mode plan, same brief (census skipped). Final answer verbatim:

**Verdict: READY AFTER FIXES.** No P1; one new P2 in the round 3 change, plus P3s. Census verdict skipped as instructed.

Tests run: `TestMaintenance*` (including the 3000-run simulation), `TestCopySincePathInventory`, the provision census tests and the root `Maintenance` tests all pass. I did not run the mutation check (no edits allowed), so that claim rests on reading.

## Round 2 resolution

**Astra R2**
- **1 (P1, last copy in ending and at count one):** resolved. The ending branch is gone (`fleetmaintenance.go:780`), the floor is `min(ordinary, max(n-1,1))` (`:808-810`), and both scenarios have passing tests. One residue is new P2-1 below.
- **2 (P1, empty proof):** closed by ruling B1, not fixed in code. The comment (`:58-64`, `:928-933`) and the docs paragraph claim no more than B1 says. `Service.Shutdown` does checkpoint and stop every child (`activator.go:6606-6680`), and the unit's `TimeoutStopSec=120` is labelled a backstop, not a guarantee.
- **3 (P2, cache bypasses release):** resolved. The release path is removed and the row is deleted in the one pass (`:579`).

**Fable R2**
- **P2-A (empty):** closed by B1, as above.
- **P2-B (n=1 owed record pinned to a lost box):** resolved; `TestMaintenanceOwedSingleCopyIsNotPinnedToALostBox` passes.
- **P3-1 (ending row waits without bound):** partly. Moves no longer hold the row; a not-fresh box still does. Carried as P3-2.
- **P3-2 (release on transient ineligibility):** resolved; release is gone.
- **P3-3 (start adopts an earlier operator drain, end clears it):** not resolved (`:546`). Carried at P3.
- **P3-4 (missing tests):** partly. Still missing: start during ending, a refused move staying put, `empty` withheld while the box reports routes.

## Round 3 claims

All hold on reading:
- `placeWithMaintenance` is the only place `mp` is applied (`replicaplacement.go:121-122`; the only other caller is the simulation).
- A pin can never fall below the floor, because it only widens eligibility.
- The capped path is reached only under a restriction, where it adds boxes and retires no eligible one.
- The box never gains a copy while in maintenance.
- `continueMaintenanceEnding` is one pass, and `pending` is true only on a lost clear race or a failed write.

## New findings

**P2-1. An ending row whose drain mark is still set places as an ordinary drain, so a waiting copy can be the last one retired.** Family A (reached through C).
- **Evidence:**
  - `maintenancePlacementFor` returns nothing unless the phase is started (`fleetmaintenance.go:780`).
  - The door writes phase ending (`:527`) before the drain clear (`:547`).
  - A clear error or a lost race returns with the row ending and the mark still set (`:549`, `:552`); a crash between the two does the same.
  - Ordinary placement retires a draining box's copy, and the blocked guard exempts draining boxes (`replicaplacement.go:142`).
- **Failure scenario:**
  1. Record `[A, M]`, n=2, with M pinned because A is stale or not serving. This is exactly the record that still has a copy on M at `end`.
  2. `end` writes ending, then the registry clear fails or the console dies.
  3. A copies-door kick, or a pass whose clear fails again, places with no pin: M retires. With A stale and no spare the assignment is `[]`; with A unhealthy the only serving copy stops.
- **Why it is new:** round 2's ending branch kept a restriction here; round 3 removed it. The simulation never models an ending row (`fleetmaintenance_sim_test.go:83` goes straight to no row).
- **Fix:** keep the pin until the drain is cleared. In `maintenancePlacementFor`, treat a row with `DrainingSince != maintenanceDrainCleared` as started for the pin cases only. Add an ending-with-mark phase to the simulation and one door test with a failing `ClearFleetBoxDraining`.
- **Severity:** P2, because it needs a fault inside a short window plus a waiting record.

**P3**
1. **Stale view on the paused branch.** `v.Boxes[i].Draining` is cleared only in the default branch (`:572-576`). On the paused branch the registry mark is cleared but the same pass's `reconcileReplicaFleet(*v)` at `:585` still sees M draining with no row. It looks harmless today because a fleet paused on the label floor is presumably fenced by `replicaViewReady` too; I did not compare the two floors. Fix: patch the view wherever `box.DrainingSince == 0`. Family C.
2. **Ending row and a silent box** (carried from Fable R2 P3-1). `continueFleetMaintenance` returns while the box is not fresh (`:706`). After a crashed end, a box that then dies leaves the row until detach, and `drainBox` refuses every drain in the fleet meanwhile (`fleetrelabel.go:523`). Family C.
3. **Start adopts a prior operator drain** (carried from Fable R2 P3-3). Other.
4. **Simulation gaps.** It exercises `placeWithMaintenance` alone, not `replicaNext`'s blocked guard or coordinator swap; `fits` never changes after setup; the "ordinary after the end" assertion is trivially true with no row. Family A, tests.
5. **Capped result and a lowered count.** When the restricted result comes back short while `n < len(current.Boxes)`, the blocked guard fires where ordinary placement would not (`replicaplacement.go:136`). The record keeps its copies, so it is safe, but that record waits until `end`. Family A.
6. **Missing tests** (carried from P3-4, list above).

**READY AFTER FIXES**

## Disposition (branch author)

- P2-1: fixed. An ending row whose drain mark is not cleared yet pins a copy on the box (maintenancePlacementFor); the simulation now models that window and fails without the pin.
- P3-1: fixed. The view drops the box's drain whenever the mark is clear, before either branch.
- P3-2 to P3-6, and Astra's carried P3s (start adopts an earlier drain; a refused-move-back test): follow-ups, posted on #1900.
