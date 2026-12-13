# Astra round 1, fleet-maintenance (#1900), diff 0cbdc9b88..238315019

codex exec -m gpt-6-astra (high), brief CODEX-REVIEW-BRIEF-fleet-maintenance-1900.md. Final answer verbatim:

Round 1 of 3, reviewing `0cbdc9b88..238315019`. Findings below are source-verified. The targeted maintenance tests could not start because Go’s build directory is read-only; no full suites ran.

1. **P1 — Checks 1/5: draining a survivor can remove the last copy.**

   After maintenance removes A from a two-copy record on A/B, drain B while healthy spare C exists. The owed-record restriction allows only B ([fleetmaintenance.go:733](/home/paulca/amadan.net/carlos/fleet-maintenance/internal/console/fleetmaintenance.go:733)). Placement retires draining B, excludes C, and permits the empty result because its protection excludes draining boxes ([replicaplacement.go:146](/home/paulca/amadan.net/carlos/fleet-maintenance/internal/console/replicaplacement.go:146)). The ordinary drain skips replica records during its stranding check ([fleetrelabel.go:610](/home/paulca/amadan.net/carlos/fleet-maintenance/internal/console/fleetrelabel.go:610)). Assignment validation permits zero boxes.

   **Fix:** refuse a conflicting drain before marking it, and enforce the maintenance survivor floor at the assignment decision. **Missing test:** maintenance A, acknowledge its retirement, then drain B with C available; assert no last-copy retirement.

   **Fault family:** maintenance must remove at most one copy and never the last.

2. **P1 — Checks 5/7: “empty” does not prove single-copy instances have stopped.**

   Single-copy instances disappear from the progress count immediately after their `FleetBox` changes ([fleetmaintenance.go:803](/home/paulca/amadan.net/carlos/fleet-maintenance/internal/console/fleetmaintenance.go:803)); zero counts produce `empty` ([fleetmaintenance.go:820](/home/paulca/amadan.net/carlos/fleet-maintenance/internal/console/fleetmaintenance.go:820)). The CLI then tells the operator they can stop the machine ([fleets_maintenance.go:225](/home/paulca/amadan.net/carlos/fleet-maintenance/fleets_maintenance.go:225)).

   A delayed or partitioned source box can still run the instance and hold its lease after that label write. The existing two-box test explicitly demonstrates this, followed by stopping, final sync, and lease release only after the source reads the change ([fleettwobox_e2e_test.go:821](/home/paulca/amadan.net/carlos/fleet-maintenance/internal/host/fleettwobox_e2e_test.go:821)). Stopping the machine on the new CLI’s signal can therefore interrupt the instance before its final sync.

   **Fix:** require fresh evidence of source-side stop and sync completion before reporting `empty`. **Missing test:** delay the source’s reconciliation/final sync after a successful relabel; assert the API and CLI keep waiting. The new single-copy test currently expects immediate emptiness without running a source box.

   **Fault family:** a desired-placement change is not proof of completed shutdown.

3. **P1 — Check 4: a pending ending clears a later operator drain.**

   `continueMaintenanceEnding` passes the box’s *current* `DrainingSince` to the clear operation, ignoring `m.DrainingSince`, and ignores the returned boolean ([fleetmaintenance.go:516](/home/paulca/amadan.net/carlos/fleet-maintenance/internal/console/fleetmaintenance.go:516)). The registry’s protection depends on supplying the owned timestamp ([registry/fleets.go:874](/home/paulca/amadan.net/carlos/fleet-maintenance/internal/registry/fleets.go:874)).

   For example, `end` clears maintenance’s drain but remains pending while a copy is retiring. An operator subsequently drains that box. The next maintenance pass reads the new timestamp, clears that newer drain, and resumes placement onto a box the operator has taken out of service.

   **Fix:** clear only the recorded maintenance drain; preserve a different drain and stop rejoining. Handle an unsuccessful conditional clear before changing the view to non-draining. **Missing test:** pending `end`, a new ordinary drain, then a continuation pass; assert the newer drain survives and nothing returns.

   **Fault family:** drain ownership and preservation of later operator intent.

4. **P2 — Check 2: an empty owed assignment removes the placement restriction.**

   `maintenanceCandidates` returns `slices.Clone(current.Boxes)` for an owed record ([fleetmaintenance.go:733](/home/paulca/amadan.net/carlos/fleet-maintenance/internal/console/fleetmaintenance.go:733)). When `Boxes` is nil, that returns nil, which `replicaNext` interprets as unrestricted placement ([replicaplacement.go:125](/home/paulca/amadan.net/carlos/fleet-maintenance/internal/console/replicaplacement.go:125)).

   After maintenance removes A and the remaining B becomes stale, placement can retire B and produce a nil box list. On the following pass, an eligible spare C can receive a copy while maintenance remains started.

   **Fix:** represent “restricted to zero candidates” separately from “unrestricted.” **Missing test:** reconcile an owed record with nil `Boxes` and an eligible spare; assert no new box is assigned.

   **Fault family:** started maintenance must never place replacement copies elsewhere.

5. **P2 — Checks 1/2/7: the hold path mishandles accepted count changes.**

   `replicaNext` replaces `current.Desired` with the new count before returning `current` on hold ([replicaplacement.go:107](/home/paulca/amadan.net/carlos/fleet-maintenance/internal/console/replicaplacement.go:107)). Count admission checks ordinary eligible capacity, without the maintenance restriction ([appcopies.go:338](/home/paulca/amadan.net/carlos/fleet-maintenance/internal/console/appcopies.go:338)).

   While maintenance is waiting for health, raising two copies to three can be admitted if enough other boxes exist. The assignment remains on two boxes, but `maintenanceMayTake` now requires three, so the hold prevents both growth and maintenance retirement indefinitely—even after health recovers. Lowering three to two while held instead proposes three boxes with `Desired=2`, which the assignment writer rejects.

   **Fix:** refuse incompatible count changes during maintenance under the appropriate exclusion, or implement valid transitions that preserve the maintenance guarantees. A hold must preserve a valid assignment. **Missing tests:** raise and lower the count while maintenance is held, including subsequent health recovery.

   **Fault family:** admitted copy counts must have a valid, convergent placement transition.

**Census verdict — envelope `.`: APPROVE** for `238315019bc6f4d7ffc1496194c46bef100eff88`.

I read the command registration and list output in [fleets.go:179](/home/paulca/amadan.net/carlos/fleet-maintenance/fleets.go:179), the new argument validation, API calls and following logic in [fleets_maintenance.go:96](/home/paulca/amadan.net/carlos/fleet-maintenance/fleets_maintenance.go:96), the show output in [fleets_managed.go:85](/home/paulca/amadan.net/carlos/fleet-maintenance/fleets_managed.go:85), and the wire additions in [apimode.go:5347](/home/paulca/amadan.net/carlos/fleet-maintenance/apimode.go:5347) and [apimode_managedfleets.go:20](/home/paulca/amadan.net/carlos/fleet-maintenance/apimode_managedfleets.go:20). The calls use the existing authenticated console transport and escaped fleet paths. These changes introduce no new root access to tenant-, app-, or agent-controlled paths and weaken no root check. The console findings above do not change that envelope ruling.

NOT READY
