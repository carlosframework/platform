- R2 #1, P1 — **Resolved:** root mode is refused before any path lookup.
- R2 #2, P1 — **Resolved:** caller migrations, grep/vet gates and the HostClaim refusal probe are specified.
- R2 #3, P1 — **Resolved:** a never-created heartbeat fires after the startup grace period.
- R2 #4, P2 — **Resolved:** the complete five-pass request multiset is asserted.
- R2 #5, P2 — **Partly resolved:** durable storage exists, but the step’s input still cannot carry message details.
- R2 #6, P2 — **Resolved:** transactional cutover preserves per-recipient history and runs once.
- R2 #7, P2 — **Resolved:** ordinary delivery requires confirmation for every connector kind.
- R2 #8, P2 — **Resolved:** webhook content and scoped snooze links are included.

Reviewed commit `a5504c1c9c86694a940e022704a7882de6daf725` against base `c24e7a04`. No files changed, no subagents spawned, no test suites run. I used a read-only numerical calculation to check the forecast witness.

1. **P1 — Task 2: the prescribed forecast-clear test contradicts the estimator.**

   **Evidence:** [Plan:152](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/docs/superpowers/plans/2026-10-30-fleet-alerts-1-engine-connectors.md:152) requires a clear after growth followed by two hours flat. [Plan:128](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/docs/superpowers/plans/2026-10-30-fleet-alerts-1-engine-connectors.md:128) retains six hours of samples and clears only for nonpositive growth or ETA above 108 hours.

   **Failure:** On a 100 GiB disk, start at 46 GiB and grow 1 GiB/hour for four hours. The forecast fires after warm-up and hold. After two hours flat, the specified 360-point fit still has a positive slope of approximately 0.739 GiB/hour and ETA **66.47 hours**. No clear occurs; the required test fails.

   **Fix:** Make the named deletion test actually delete data. Dropping those 4 GiB after firing produces a negative fitted slope within the following two hours. Test sustained flat usage separately over a sufficiently long window.

   **Fault family:** Forecast clearing semantics—acceptance expectations must match the specified estimator.

2. **P2 — Tasks 4, 7 and 8: one-off details still cannot enter the pure step.** Carries R2 #5.

   **Evidence:** [Plan:243](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/docs/superpowers/plans/2026-10-30-fleet-alerts-1-engine-connectors.md:243) adds stored row identity, and line 245 adds incident details. However, [Plan:384](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/docs/superpowers/plans/2026-10-30-fleet-alerts-1-engine-connectors.md:384) defines `alertSignal` without title/body. The step accepts only those signals, existing incidents and fire history, while line 385 requires it to append the missing details.

   **Failure:** A newly raised egress event’s account, app and address cannot reach the incident through the declared interface. Those details originate at [egressfleet.go:448](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/egressfleet.go:448).

   **Fix:** Carry `alertDetail` in `alertSignal`, or pass `[]alertOneOffRow` explicitly into `stepIncidents`. Preserve details and consume row IDs in the same commit; retain the restart witness.

   **Fault family:** Durable signal identity.

3. **P2 — Task 8: cutover treats previously unseen incidents as already notified.**

   **Evidence:** [Plan:458](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/docs/superpowers/plans/2026-10-30-fleet-alerts-1-engine-connectors.md:458) sets `Notified = true` for every currently firing rule and queues immediate email to operators without a firing history. This includes a fresh database with no legacy history. It conflicts with the five-minute first-message rule at [Spec:283](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/docs/superpowers/specs/2026-10-30-fleet-alerts-and-traffic-design.md:283).

   **Failure:** A first-start forecast sends email immediately. If a confirmed Slack connector is already configured, its initial fire is suppressed because the incident is marked notified; cutover queued only seeded-email deliveries.

   **Fix:** Distinguish legacy delivery reconciliation from new incidents. Incidents without legacy notification history should enter the ordinary grouping and subscription path. Add a fresh-database witness alongside the mixed-recipient migration tests.

   **Fault family:** Restore and rollout continuity.

The sole P1 is a test/model contradiction. Refusing runtime cases would not fix it; cutting forecasting would remove it but lose the plan’s main purpose. Correct the witness.

For the repeatedly unresolved durable-signal-identity family, either defer one-off ingestion or enforce complete details at the single step-input boundary with the restart witness. No fourth review round was started.

**NOT READY**