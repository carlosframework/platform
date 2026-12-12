# Fable 5.2 round 2, fleet-maintenance (#1900), fixes 238315019..c40ada61d

claude -p --model claude-fable-5-2 --permission-mode plan, same brief (census skipped). Final answer verbatim:

**Verdict: READY AFTER FIXES** — no P1; two P2s, one of which is the residue of Astra's P1-2 (the "empty" proof does not hold as claimed). Review by code reading only; I ran no tests. Census verdict skipped as instructed.

## Round 1 resolution

| Finding | Status |
|---|---|
| Astra P1-1 / Fable P1-1, last copy | Resolved. `maintenancePlacementFor` lifts the restriction below n-1 (`fleetmaintenance.go:805-815`) and `drainBox` refuses while a row exists (`fleetrelabel.go:520-527`). One n=1 hole remains, see P2-B. |
| Astra P1-2 / Fable P2-7, empty | Partly. The window is narrowed, but the box-side claim is false, see P2-A. |
| Astra P1-3 / Fable P2-3, drain ownership | Resolved. The clear is conditional on the row's recorded start, runs once and records -1; a foreign mark stops put-backs (`fleetmaintenance.go:530-551`). |
| Astra P2-4, empty list means unrestricted | Resolved. `restrict` is an explicit flag (`replicaplacement.go:126`). |
| Astra P2-5 / Fable P2-1 / Fable P2-2, hold | Resolved. The box is pinned eligible and ordinary `Place` runs; there is no early return (`replicaplacement.go:121-137`). |
| Fable P2-4, start during ending | Resolved (`fleetmaintenance.go:399-403`). No test. |
| Fable P2-5, paused fleet | Resolved. The door refuses (`:503`) and the pass keeps the Moves (`:569-571`). |
| Fable P2-6, no terminal path | Mostly resolved. Refused moves are dropped (`:587-591`) and owed records are released (`:824-825`). The residue is P3-1. |

## New and carried findings

**P2-A. "Empty" can be reported while a moved instance is still stopping, syncing and holding its lease** (carried: Astra P1-2, Fable P2-7)
- **Evidence:**
  - `Hosting` is the heartbeat's count of registry rows (`fleetbox.go:157`, `status/snapshot.go:1371-1396`, `host/agent.go:5034`).
  - On a non-claim box, the pass deletes the row first (`provision/claimassembly.go:42`, reached from `provision/reconcile.go:2826`).
  - The stop follows from the edge reload (`edge/edge.go:1765`, `activator.go:6503`, `beginStopLocked`), and is asynchronous.
  - Final sync and lease release come last (`activator.go:5484-5487`) and are held pending while a stop is unproven (`:5444-5449`, `finishPendingStops` `:5277`).
  - The e2e harness shows the same order: reconcile, then stop every awake host with no row (`fleettwobox_e2e_test.go:354-361`).
- **Failure scenario:** the box reads the relabel and deletes all moved rows in one pass. A heartbeat generated before the slowest stop finishes reports 0 routes. Show says `empty`, and the CLI prints that the machine can be stopped. A hard power-off then cuts the final sync and leaves the lease to expire.
- **Never-reaches-zero check:** I found nothing that sticks. Static, platform and sidecar rows are not counted, and unlabelled live records strand the start. Sidecars being uncounted means a moved worker is not proven stopped either.
- **Fix:** publish a box-side count of activator entries (awake, waking, pending stop, owed lease releases) in the heartbeat and require it to be 0 as well. Treat a box that does not report the field as not empty.
- **Severity:** I rate it P2 because it needs a heartbeat inside a seconds-wide window plus an ungraceful power-off. If you hold it at Astra's original P1, the verdict becomes NOT READY.
- **Fault family:** desired-state evidence used as proof of completed shutdown.

**P2-B. At n=1 an owed record is still pinned to its current boxes when its only box is lost**
- **Evidence:** `fleetmaintenance.go:812` tests `serving >= n-1`, which is always true at n=1; line 815 already uses `max(n-1, 1)`.
- **Failure scenario:**
  1. A record at n=2 on [A, M] has M taken, leaving [A], owed.
  2. The owner lowers the count to 1.
  3. A goes stale before the clear pass, or while M's retiring proof is still pending (which blocks `replicaClear`, `replicaplacement.go:294`).
  4. Placement is restricted to [A], A is retired, and an eligible spare gets nothing until `end`.
- **Fix:** `if serving >= max(n-1, 1)`. Add a test.
- **Fault family:** never the last copy.

**P3**
1. An ending row can still wait without bound on a Moves key (manifest unverifiable, or the box below the rootfs or stateless floor, `:577-597`). The new drain refusal makes that row block every `fleets drain` in the fleet; the only way out is detaching the box.
2. Release fires on transient ineligibility. `end` does not check rootfs readiness for owed records, so a box that is fresh but not rootfs-ready yet releases them on the first pass (`:824`). Ordinary placement may then put the copy on another box.
3. `start` on a box the operator had already drained adopts that drain, and `end` clears it (`:531`).
4. Tests are missing for: start during ending, release of an owed record, a refused move being dropped, `empty` withheld while the box reports routes, and P2-B.
