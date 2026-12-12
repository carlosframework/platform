# Astra round 2, fleet-maintenance (#1900), fixes 238315019..c40ada61d

codex exec -m gpt-6-astra (high), brief CODEX-REVIEW-BRIEF-fleet-maintenance-1900-R2.md. Final answer verbatim:

Reviewed fixes `238315019..c40ada61d` against whole-branch context `0cbdc9b88..c40ada61d`. Source review only; no tests, edits, or subagents. `git diff --check` passed.

Round-1 resolutions:

- **Astra P1-1 — partly:** ordinary drains are refused and started-phase repair works at n≥2; ending and count-one cases still strand copies. Finding 1.
- **Astra P1-2 — partly:** a post-start heartbeat is required, but zero routes still does not prove completed shutdown. Finding 2.
- **Astra P1-3 — resolved:** clearing checks the recorded drain, handles conditional-clear failure, and records the cleared sentinel.
- **Astra P2-4 — resolved:** restriction is explicit; empty candidates no longer accidentally mean unrestricted placement.
- **Astra P2-5 — resolved:** held assignments now pass through placement, allowing count changes and valid assignment shapes.
- **Fable P1-1 — partly:** the repair exception does not cover every phase/count. Finding 1.
- **Fable P2-1 — resolved:** holding the maintenance copy no longer bypasses repair of other boxes.
- **Fable P2-2 — resolved:** lowering the count runs placement instead of returning an invalid oversized assignment.
- **Fable P2-3 — resolved:** later drain timestamps are preserved.
- **Fable P2-4 — resolved:** start during ending is refused.
- **Fable P2-5 — resolved:** the end door checks the pause, and continuation retains Moves without relabelling while paused.
- **Fable P2-6 — partly:** release exists, but the placement cache can prevent it from running indefinitely. Finding 3.
- **Fable P2-7 — partly:** the heartbeat check improves observation but does not establish stop/sync completion. Carried at P2 within finding 2.

Outstanding findings, including new failure paths identified in the fixes:

1. **P1 — Checks 1/2/4: maintenance still suppresses last-copy repair during ending and at count one.**  
   Carries Astra P1-1 and Fable P1-1.

   **Ending scenario:** maintenance removed M from `[A,M]`; M remains in `Retiring`. End clears its drain, but its stop proof is delayed. A then becomes stale while eligible spare C exists. The ending branch restricts placement to A and M ([fleetmaintenance.go:821](/home/paulca/amadan.net/carlos/fleet-maintenance/internal/console/fleetmaintenance.go:821)). `Place` retires stale A and cannot reuse retiring M ([placement.go:158](/home/paulca/amadan.net/carlos/fleet-maintenance/internal/replicas/placement.go:158), [placement.go:167](/home/paulca/amadan.net/carlos/fleet-maintenance/internal/replicas/placement.go:167)). C is excluded, producing zero assigned copies. The blocked-placement guard does not protect stale A ([replicaplacement.go:154](/home/paulca/amadan.net/carlos/fleet-maintenance/internal/console/replicaplacement.go:154)).

   **Count-one scenario:** while the record is owed and still has an assignment, lower its count to one and lose A. `serving >= n-1` is now always true, so the repair branch containing `max(n-1,1)` is unreachable ([fleetmaintenance.go:812](/home/paulca/amadan.net/carlos/fleet-maintenance/internal/console/fleetmaintenance.go:812)). The same restriction excludes C.

   **Fix:** enforce the minimum repair allowance consistently across phases and count transitions; account for `Retiring` when deciding whether M can supply that allowance.  
   **Missing tests:** survivor loss during ending with M awaiting stop proof; survivor loss after lowering an owed assignment to one.  
   **Fault family:** maintenance must remove at most one copy and never suppress last-copy repair.

2. **P1 — Checks 5/7: a zero-route heartbeat can precede stopping, final sync, and lease release.**  
   Carries Astra P1-2; Fable P2-7 remains P2.

   The new `empty` decision trusts zero resident-plus-hibernating routes ([fleetmaintenance.go:915](/home/paulca/amadan.net/carlos/fleet-maintenance/internal/console/fleetmaintenance.go:915)). However, the source’s relabel retirement calls `claimRetire`, which—on this supported claims-off path—immediately deletes the registry row ([reconcile.go:2827](/home/paulca/amadan.net/carlos/fleet-maintenance/internal/provision/reconcile.go:2827), [claimassembly.go:40](/home/paulca/amadan.net/carlos/fleet-maintenance/internal/provision/claimassembly.go:40)). This deletion does not stop the process.

   The heartbeat independently lists those registry rows ([managedhold.go:54](/home/paulca/amadan.net/carlos/fleet-maintenance/internal/host/managedhold.go:54)). The edge subsequently retires the activator entry ([activator.go:6550](/home/paulca/amadan.net/carlos/fleet-maintenance/internal/activator/activator.go:6550)), and an unproven final checkpoint can leave that stop pending while retaining the lease ([activator.go:5669](/home/paulca/amadan.net/carlos/fleet-maintenance/internal/activator/activator.go:5669)).

   Consequently, a heartbeat after row deletion can report zero while shutdown or checkpointing remains unfinished. The CLI then authorizes powering off the machine.

   **Fix:** require source-side completion evidence covering pending stops, final checkpoints, and lease release; registry-row absence cannot supply that proof.  
   **Missing test:** block final checkpoint after route deletion, publish a real heartbeat, and assert maintenance remains non-empty until completion. The new synthetic heartbeat tests do not exercise this ordering.  
   **Fault family:** desired placement or routing state is not proof of completed shutdown.

3. **P2 — Check 3/4: cached placement can bypass the new terminal release path.**  
   Carries Fable P2-6.

   Consider a settled owed record on A, with M’s retirement acknowledged and no spare box. During maintenance, placement caches the unchanged assignment. M returns after a resize too small for this record. At end, A remains eligible, M is ineligible, and no eligible spare exists.

   `replicaMayChange` then returns false ([replicaplacement.go:406](/home/paulca/amadan.net/carlos/fleet-maintenance/internal/console/replicaplacement.go:406)); reconciliation skips the record ([replicaplacement.go:681](/home/paulca/amadan.net/carlos/fleet-maintenance/internal/console/replicaplacement.go:681)). The new release decision ([fleetmaintenance.go:824](/home/paulca/amadan.net/carlos/fleet-maintenance/internal/console/fleetmaintenance.go:824)) never executes. Owed remains nonempty, preventing completion and subsequent maintenance.

   **Fix:** make ending debt require evaluation independently of ordinary placement-cache eligibility, or settle durable ineligibility outside that cache.  
   **Missing test:** warm the cache for a settled owed record, return M undersized with no spare, then end and verify debt release and row deletion.  
   **Fault family:** maintenance bookkeeping must have a reachable terminal path.

**Census verdict — envelope `.`: APPROVE** for `c40ada61db4075d7f2bbfc104488d1d0383303fc`.

I read registration/list changes in [fleets.go:179](/home/paulca/amadan.net/carlos/fleet-maintenance/fleets.go:179), argument validation, both calls and following logic in [fleets_maintenance.go:96](/home/paulca/amadan.net/carlos/fleet-maintenance/fleets_maintenance.go:96), show output in [fleets_managed.go:85](/home/paulca/amadan.net/carlos/fleet-maintenance/fleets_managed.go:85), and wire additions in [apimode.go:5354](/home/paulca/amadan.net/carlos/fleet-maintenance/apimode.go:5354) and [apimode_managedfleets.go:20](/home/paulca/amadan.net/carlos/fleet-maintenance/apimode_managedfleets.go:20). Calls retain escaped fleet paths and the existing authenticated transport. The usage-line reversion changes no authority. No new root access to tenant-, app-, or agent-controlled paths is introduced, and no root check is weakened.

Stopping rule 2 now applies to the repeated availability and shutdown-proof families. The choices are to gate unsupported cases up front, cut the affected behavior, or centralize each invariant with guard tests. I recommend the third; another symptom-level fix cycle would repeat the same problem.

NOT READY
