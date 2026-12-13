# Fable 5.2 round 1, fleet-maintenance (#1900), diff 0cbdc9b88..238315019

claude -p --model claude-fable-5-2 --permission-mode plan, same brief (census skipped). Final answer verbatim:

# Review: fleet-maintenance (#1900), round 1 — whole-branch diff `0cbdc9b88..238315019`

Read-only review by code reading; I ran no tests. Census verdict (item 6) skipped as instructed.

## P1

**P1-1. An owed record can lose its last copy while an eligible box sits idle** (brief items 1 and 2)
- **Evidence:**
  - `internal/console/fleetmaintenance.go:733-735`: an owed record in phase started is limited to `current.Boxes`.
  - `internal/console/replicaplacement.go:125-131`: every other candidate is made ineligible.
  - `internal/console/appcopies.go:86` with `fleetbox.go:172`: a draining or stale box is ineligible, so `replicas.Place` (`internal/replicas/placement.go:158-163`) moves it to Retiring and adds nothing.
  - `replicaplacement.go:146-157`: the "placement blocked" check only protects a box that is fresh and not draining, so it does not fire.
  - `fleetrelabel.go:611`: the drain's stranding check skips records with an assignment, so `fleets drain` does not refuse.
  - `internal/host/replicaplacement.go:143`: a retiring box gives its stop proof once its route is gone, so Retiring is not "serve until replaced".
- **Failure scenario:** fleet A, B, M; record at n=2 on [A, M]. Maintenance start on M takes M's copy, leaving [A], owed. Then `carlos fleets drain <fleet> A` runs, or A goes stale. Placement writes `Boxes: []`, `Retiring: [A]`. B is eligible and forbidden. The record has no copy until `maintenance end`. At n=3 the same path leaves one copy (n-2).
- **Fix:** restrict an owed record to its current boxes only while n-1 of them are fresh and not draining. Below that, allow other boxes up to n-1 copies (place with a cap of n-1, keep Desired n). Add a test for drain-of-another-box and lost-box on an owed record.
- **Fault family:** availability invariant ("never the last copy") broken by a maintenance-only restriction on the repair path.

## P2

**P2-1. `hold` blocks all repair of a record with a copy on the box, so maintenance can wait forever**
- **Evidence:** `replicaplacement.go:121-124` returns before `Place`; `fleetmaintenance.go:696` (`len(current.Boxes) < n`) and `:705`.
- **Failure scenario:** record [A, B, M], B lost for good. `maintenanceMayTake` is false every pass, B is never retired or replaced, and show says "waiting" indefinitely. Lowering the count does not help, because B stays in Boxes. A count raise (len < n) is stuck the same way. The only way out is `end`.
- **Fix:** on hold, still run `Place` with M pinned (kept in Boxes), so lost boxes retire and missing copies land, then take M once the rule holds.
- **Fault family:** liveness; an early return skips existing repair.

**P2-2. `hold` returns an assignment that fails validation after a count decrease**
- **Evidence:** `replicaplacement.go:110` sets `current.Desired = n`; `:123` returns it; `provision/replicaassignment.go:78` rejects `len(Boxes) > Desired`.
- **Failure scenario:** [A, B, M] held (A unhealthy), owner lowers the count to 2. Every pass errors with ErrInvalid, the job fails and the app stays dirty until the hold lifts.
- **Fix:** on hold return the record's stored assignment unchanged (no action), or only raise Desired.
- **Fault family:** early return bypasses a shape invariant.

**P2-3. End clears a drain it does not own, on every pass**
- **Evidence:** `fleetmaintenance.go:517-521` clears with the registry's current `box.DrainingSince` and never compares it to `m.DrainingSince`. The relabel pass re-runs this (`:674`) while the row lives. The drain door has no maintenance check (`fleets.go:704`, `fleetrelabel.go:540-723`).
- **Failure scenario:** phase ending with Moves or Owed pending. The operator runs `fleets drain <fleet> M` to retire the box. The next pass clears that drain and relabels Moves back onto M. This repeats each pass.
- **Fix:** clear only when `box.DrainingSince == m.DrainingSince`, once, and record it cleared on the row. Run `ensureMaintenanceDrain` first if the row's value is 0.
- **Fault family:** ownership of a shared mark (`draining_since`).

**P2-4. `start` on a row in phase ending answers "already in maintenance" and does nothing**
- **Evidence:** `fleetmaintenance.go:398-401` goes to `ensureMaintenanceDrain`, which returns nil for any phase but started (`:441-443`). The CLI prints "already in maintenance. following it" (`fleets_maintenance.go:144-145`).
- **Failure scenario:** the operator ends, then needs the box out again before the refill finishes. Start reports success while the box is not draining and instances and copies are being put back on it.
- **Fix:** refuse with its own message, or flip ending back to started and re-drain under the lock. A new message needs copy review.
- **Fault family:** state-machine gap; an idempotent re-run conflated with another phase.

**P2-5. End's moves back ignore the rule 8 pause**
- **Evidence:** `fleetmaintenance.go:538-561` plans and writes relabels with no `labelsPausedBy` check. `relabelPlan` (`fleetrelabel.go:235`) and the drain (`:585`) both refuse on a paused fleet. End checks only M's own floor (`:494`, `:671`).
- **Failure scenario:** box A carries a Moves record and reports below the label floor. End relabels the record to M while A may not honour the label.
- **Fix:** skip the moves back (keep the keys) while `v.labelsPausedBy()` names a box; the door can answer the existing paused message.
- **Fault family:** an existing gate (rule 8) bypassed by a new writer.

**P2-6. An ending row has no terminal path when the box can never take a record back**
- **Evidence:** `fleetmaintenance.go:543-556` keeps a Moves key on a manifest error or `refused[m.Label]`, with no bound. An owed record stays limited to current boxes plus M (`:737-739`) while M is ineligible for it (size, `DestRefused`, swap frozen at `replicaplacement.go:275`). The row is deleted only when both lists are empty (`:579`).
- **Failure scenario:** the app's policy starts refusing M, or its size no longer fits. The record stays one copy short for good, and every later `maintenance start` on another box is refused with "end it first".
- **Fix:** drop a key once M is durably ineligible for that record (and lift the restriction), or bound the ending and log what was given up.
- **Fault family:** liveness; a row that never completes.

**P2-7. "Empty" is judged from labels, not from the box** (lower confidence: I did not read the box side)
- **Evidence:** `fleetmaintenance.go:804-806` counts single-copy instances by `rec.FleetBox` only. The start's label writes land inside the call (`fleetrelabel.go:718`), so the first follow poll can print "you can stop, resize or reboot its machine now" (`fleets_maintenance.go:225-227`). `fleetrelabel.go:467-470` says the console cannot tell from a box's reports that its last writes reached the bucket.
- **Failure scenario:** the operator powers off seconds after start, before the box has stopped the moved instances and uploaded. Copies are covered, because Retiring counts toward Copies.
- **Fix:** report empty only once the box's own heartbeat shows none of the moved hosts running, or prove on the box side that a relabelled instance is stopped and synced before the label write is visible.
- **Fault family:** console-side claim without box-side proof.

## P3

- `replicaMayChange` (`replicaplacement.go:413`) reports an owed record as changeable every pass on a fleet with a spare box, so it re-reads publication evidence each pass. No leak, since `replicaNext` restricts.
- End moves a Moves record back even if the owner relabelled it elsewhere during maintenance (`fleetmaintenance.go:540` only skips "already back").
- Instances that land on M between the row insert and a crashed start's drain mark are moved off by the worker but are not in Moves, so they never come back.
- `settleMaintenanceOwed` after `reconcileReplicaFleet` relies on `v.Records` sharing a backing array with the by-value copy (`fleetmaintenance.go:575-578`). It works, but deserves a comment.

## Claims that held

- **One copy at a time on the take path:** `maintenanceMayTake` plus the blocked check prevents retiring two serving copies.
- **No replacement leak:** placement is reached only through `reconcileReplicaFleet`, which reads the row under the fleet lock (`replicaplacement.go:439`).
- **Owed bookkeeping:** owed is written before the assignment, and a crash on either side is settled by `a.Contains(m.Label)`.
- **Refill:** it can only pick M, and waits while M is still in Retiring (`placement.go:167`).
- **Pass vs door:** the pass's ending gate matches the door's.

## Tests (item 7)

The six console tests cover the happy path, the health-gated take, singles and back, resume, host-claim and list. No test would fail on P1-1 or P2-1 to P2-6. Missing:
- drain or loss of another box with an owed record
- count lowered and raised while held
- `fleets drain` of the box during ending
- start during ending
- end on a paused fleet
- end when the box refuses a record

**Verdict: NOT READY** — P1-1.
