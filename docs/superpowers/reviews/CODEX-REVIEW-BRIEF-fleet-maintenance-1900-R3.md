# Review brief: branch fleet-maintenance (fleet box maintenance, #1900), round 3 of 3

Repo carlos/platform, branch `fleet-maintenance`, commit 75571bde15d9048dfaebb62cfedc63226a59d19e.
Under review: the round 3 change `a24409b6c..75571bde15d9048dfaebb62cfedc63226a59d19e`, against the whole
branch `0cbdc9b88..75571bde15d9048dfaebb62cfedc63226a59d19e` for context. The round 1 brief
(`CODEX-REVIEW-BRIEF-fleet-maintenance-1900.md`) still holds: its
authorities, its fixed rulings, its seven checks and its severity.

## Why there is a round 3

Round 2 (`REVIEW-fleet-maintenance-1900-R2-astra.md`, NOT READY;
`REVIEW-fleet-maintenance-1900-R2-fable.md`, READY AFTER FIXES) found the
same three fault families a second time, so stopping rule 2 applied and
Paul chose, on #1900, "A1 B1 C1":

- **A1, last copy.** One invariant, enforced in one place: maintenance
  never leaves an assignment below min(ordinary placement, n-1), backed by
  a randomized simulation. "Refill only on the returned box" is dropped.
- **B1, empty proof.** Not fixed in code. The docs say the machine must be
  stopped, resized or rebooted with a graceful OS shutdown (the agent's
  graceful Shutdown checkpoints and releases every lease). The box-side
  proof is the follow-up, filed as #1930. The code comment states the limit.
- **C1, terminal path.** `end` is one pass: clear the drain, try once to
  move single instances back, delete the row, hand copies to ordinary
  placement.

These rulings are fixed. Do not re-raise B as a finding unless the code
or docs claim more than B1 says. Do not ask for the box to be the only
refill target.

## What round 3 claims (check each against the code)

- `placeWithMaintenance` (internal/console/fleetmaintenance.go) is the only
  place maintenance changes a placement. It places as usual (ordinary),
  then with `maintenancePlacementFor`'s restriction or pin, and answers the
  second unless it has fewer boxes than `maintenanceFloor(len(ordinary.Boxes), n)`
  = min(ordinary, max(n-1, 1)). In that case it answers ordinary placement
  capped at the floor. `replicaNext` calls it; nothing else applies `mp`.
- `maintenancePlacementFor` acts in phase started only. The ending branch,
  `capDesired`, `release` and `MaintenanceReleased` are gone. At n=1, a copy
  on the box is pinned only when no other box can take it.
- `TestMaintenanceFloorSimulation` (fleetmaintenance_sim_test.go): 3000
  seeded runs of 40 steps. Boxes go silent and come back, copies stop
  serving, counts change and retirements are proved. It asserts the floor,
  that the box never gains a copy while in maintenance, that placement is
  exactly ordinary after the end, and that it converges to the count. A
  mutation that skips the floor fails it, along with
  `TestMaintenanceKeepsAnOwedRecordAtNMinusOne` and the round 2 P2-B test
  `TestMaintenanceOwedSingleCopyIsNotPinnedToALostBox`.
- `continueMaintenanceEnding` is the one pass. It clears the drain
  conditionally and once, as in round 2. With no foreign drain and no
  pause, `moveMaintenanceBack` tries each Moves record once; one that
  cannot go stays where it is. Then the row is deleted and
  `reconcileReplicaFleet` runs with no row. pending is true only when the
  drain clear lost a race or a write failed. A pass finishing a crashed
  end waits, as the end door does, for the box to be fresh and at the
  label floor. Test: `TestMaintenanceEndHandsCopiesToOrdinaryPlacement`
  (Astra round 2 finding 1's ending scenario).
- Docs (docs/site/cli.md): a graceful-shutdown paragraph under
  `maintenance start`, and a revised first paragraph for `maintenance end`.
  Paul approved both in copy review.
- Inventories: the 9B8 record-write census (`fleet_maintenance_1900_census_test.go`)
  and the copy-since pins follow the moved code.

## Output

First give one line per round 2 finding from BOTH files: resolved, partly,
or not. Carry every finding that is unresolved or partly resolved forward
at its current severity. Then add new findings, against the round 3 change
only. For each, name its fault family, and say whether it is family A
(last copy), B (empty proof) or C (terminal path). The verdict covers
everything outstanding: READY, READY AFTER FIXES or NOT READY.

Census: the root package did not change in round 3 (docs only outside
internal/). Astra: confirm the envelope `.` verdict still holds.

Do not edit files. Do not spawn reviewers or subagents of your own. Do not
run the full test suites; targeted `go test -run` is fine.
