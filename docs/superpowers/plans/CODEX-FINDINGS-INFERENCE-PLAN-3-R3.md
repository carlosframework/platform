- R2 P1-1 — **partly resolved**: shutdown ordering is corrected, but the new flush check can accept a replica missing the final settlements.
- R2 P1-2 — **partly resolved**: the cited test expectations are updated; two managed-workload guards remain incompatible.
- R2 P2-3 — **resolved**: D6 and the literal fixture use R18’s JSON names.
- R2 P2-4 — **resolved**: confirmation distinguishes durable success from subsequent recovery failure.

1. **P1 — Tasks 3, 5 and 10: the flush check accepts a different database history.**

   **Evidence:** [Plan:507](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-3-box.md:507) accepts a restored replica when its `write_seq` is at least the local value. It never compares the home marker. Confirmation rotates that marker ([plan 1:478](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-1-core.md:478)). The supported test scenarios include confirming an older same-box snapshot ([plan:1026](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-3-box.md:1026)).

   **Failure scenario:** The bucket contains the previous history at sequence 100. An operator restores an older snapshot, confirms it, and commits new settlements through sequence 60. Before the waiting replicator’s next tick, both units stop. `Flush` restores the old sequence-100 replica, declares “final WAL shipped,” and returns success. Following the prescribed deletion loses the new settlements. The proposed flush tests exercise lower counters, but never a different marker with an equal or higher counter.

   **Concrete fix:** Capture the stopped database’s marker and sequence together. Require the restored replica to have that same marker and a sufficient sequence before authorizing deletion. Add a witness where a previously confirmed history has a higher counter but lacks the new settlement.

   **Invariant / fault family:** Final ledger writes must survive a planned move or restore. Carries R2 P1-1.

2. **P1 — Task 5: managed-workload classification still breaks existing tests.**

   **Evidence:** [Plan:753](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-3-box.md:753) requires both inference services to be classified as gated workloads. However:
   
   - [managedboot_linux_test.go:1002](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/host/managedboot_linux_test.go:1002) requires every workload to end in `@.service` or `@.socket`. Neither inference service does.
   - [managedunits_test.go:269](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/host/managedunits_test.go:269) expects every workload’s conditions to pass after creating the admission marker. Its fixture never stages `vendor-key`, which both new units require.

   **Failure scenario:** Implementing the required classification fails `TestManagedUnitClassification` and `TestManagedUnitConditionTree`, even with correct production behavior. Task 5’s targeted host-test expression includes neither test.

   **Concrete fix:** Extend the classification guard explicitly for these two named workloads. Update the condition-tree fixture to verify both prerequisites: admission alone remains insufficient; admission plus the staged key permits startup. Include both tests in Task 5’s targeted run.

   **Invariant / fault family:** Existing integration guards must remain valid after the planned structural changes. Carries R2 P1-2.

These P1s have different causes. Refusing destructive restore/move operations until matching-marker replication is demonstrated removes the data-loss case; cutting rollback support would narrow that case but would not repair the classification tests. Both fault families recur from round two, so the stopping rule applies; a fourth review requires Paul’s approval.

**NOT READY**