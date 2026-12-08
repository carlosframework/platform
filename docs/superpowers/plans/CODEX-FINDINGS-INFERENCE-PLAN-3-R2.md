- R1 P1-1 — resolved: R13, sidecar removal and post-confirmation snapshot tests cover the supported restore paths.
- R1 P1-2 — resolved: explicit owner classifications preserve inference’s access.
- R1 P1-3 — resolved: the witness now starts the replicator while pending.
- R1 P2-4 — resolved: box-label resolution precedes evidence capture.
- R1 P2-5 — partly resolved: capability wiring is complete, but D6 contradicts R18’s JSON field names; carried below.
- R1 P2-6 — resolved: scratch uses disk-backed locations.

1. **P1 — Tasks 5, 9 and 10: stopping both units can lose final settlements before restore.**

   **Evidence:** [Plan:675](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-3-box.md:675) orders the replicator after the gateway. Systemd reverses that order when stopping both: [https://www.freedesktop.org/software/systemd/man/latest/systemd.unit](https://www.freedesktop.org/software/systemd/man/latest/systemd.unit). The new procedure then deletes the database and WAL ([plan:63](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-3-box.md:63)), whereas [spec:1101](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:1101) requires stopping the gateway, shipping its final WAL, then stopping replication.

   **Failure scenario:** A combined stop finishes replication first. The gateway subsequently settles an active stream during its drain. Following the prescribed deletion and restore loses that settlement and restores an older balance. Task 10 checks already-replicated credits, not a settlement committed during shutdown.

   **Fix:** Specify the ordered gateway-stop, final-replication verification, replicator-stop procedure before deleting local state. Align unit shutdown ordering with it, and add a witness that restores a settlement committed during drain.

   **Invariant / fault family:** Final ledger writes must survive a planned move or restore.

2. **P1 — Tasks 5 and 6: the prescribed changes leave existing tests failing.**

   **Evidence and failure scenarios:**
   - Task 5 adds `restart-inference` to the maintenance test ([plan:734](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-3-box.md:734)), mirroring the void `restartRelay`. But [group_maintenance_test.go:713](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/host/group_maintenance_test.go:713) exempts only `restart-relay` and `rearm-pending` from returning `errGroupMaintenance`. The new entry returns nil and fails even when it correctly performs no action.
   - Adding the sysusers entry breaks the whole-file equality at [bootstrap_test.go:48](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/host/bootstrap_test.go:48).
   - Extending the instance’s `InaccessiblePaths` breaks the exact dropped-directive table at [units_rootfs_test.go:71](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/host/units_rootfs_test.go:71), checked in both directions at lines 84–97.

   **Fix:** Explicitly include these test changes: classify `restart-inference` as a void refusal while retaining the no-mutation assertions; update the sysusers expectation and rootfs restatement. Include these tests in the targeted runs.

   **Invariant / fault family:** Existing integration guards must remain valid after the planned structural changes.

3. **P2 — Task 1 / D6: capability JSON names still contradict R18.**

   **Evidence:** [Plan:157](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-3-box.md:157) and its sibling request specify Go field names. [Interfaces:320](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plans-interfaces.md:320) explicitly requires snake_case JSON tags.

   **Failure scenario:** A key file written using D6’s `DeveloperRole` spelling is rejected by the tagged type under `DisallowUnknownFields`. A marshal/unmarshal round-trip alone misses the documentation mismatch.

   **Fix:** Update D6 and the sibling request to R18’s names; test a literal key-file fixture using those names.

   **Invariant / fault family:** Cross-plan capability configuration remains complete and consistent. Carries R1 P2-5.

4. **P2 — Task 2: confirmation’s failure guarantee exceeds the consumed server contract.**

   **Evidence:** [Plan:365](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-3-box.md:365) promises every confirmation error leaves the database pending. Plan 1 specifies `Server.ConfirmRestore` as durable store confirmation **followed by recovery** ([plan 1:1332](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-1-core.md:1332)).

   **Failure scenario:** Store confirmation succeeds, then recovery fails. The control endpoint can return 503 although the durable flag is clear and replication is permitted. A fake that fails before changing state does not test this case.

   **Fix:** Reconcile the error contract explicitly: distinguish failed confirmation from successful confirmation awaiting recovery. Test a recovery failure after durable confirmation using the real store.

   **Invariant / fault family:** Confirmation responses must accurately describe durable restore-gate state.

**NOT READY**