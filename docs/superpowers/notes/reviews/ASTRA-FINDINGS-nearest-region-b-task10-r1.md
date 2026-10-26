1. **P1 — Task 10, spec §2: deletion between the check and copy resurrects a record.**  
   [accounts_hostsused.go:117](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/accounts_hostsused.go:117) checks that the destination exists, then [accounts.go:439](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/accounts.go:439) calls `putMigrationObject`, which uses a create-only PUT with claims off. If a deletion completes between those operations, the PUT succeeds and recreates the deleted instance or sidecar over its retained data.  
   **Fix:** For data-kind records after the window opens, compare the existing destination bytes and return “already copied” or the existing different-content refusal without issuing a PUT. Add a test that deletes the destination immediately after its successful GET.  
   **Fault family:** Destination presence must remain authoritative through publication; no post-window resurrection.

2. **P1 — Task 10, spec §§2–3a: a running migration retains permission to create across activation.**  
   [accounts.go:368](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/accounts.go:368) reads history once for the entire migration. [accounts_hostsused.go:114](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/accounts_hostsused.go:114) subsequently relies on that cached mode. A migration can read `incomplete`, pause while copying other objects, and resume after `begin` and `complete`. It then marks and creates an absent destination, even if the inventory already marked that hostname because old data remains. Existing marks deliberately pass. This CLI is absent from the console’s drain counts.  
   **Fix:** Serialize pre-window record publication with the transition to `activating—for example, through a console operation holding the same transition lock through the mode check and publication. A fresh GET alone still leaves a check/write race. Test a paused migration spanning activation.  
   **Fault family:** The activation boundary must exclude every outstanding data-kind publication.

3. **P2 — Task 10, spec §4: the floor check follows registry writes.**  
   [accounts.go:341](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/accounts.go:341) opens the registry before checking the floor at line 368. [internal/registry/registry.go:610](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/registry/registry.go:610) runs schema migrations on open, including table creation and account initialization. A below-floor invocation against a missing or older registry can therefore modify it before refusing, including with `--dry-run`.  
   **Fix:** Read and enforce the floor before opening the registry. Test that a below-floor invocation leaves a missing registry absent and an existing registry unchanged.  
   **Fault family:** Floor refusal must precede every write.

4. **P2 — Task 10 tests: the witnesses do not protect the verb’s integration.**  
   [accounts_record_sequence_test.go:139](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/accounts_record_sequence_test.go:139) reconstructs the check/copy sequence in `migrateOne`; removing both new call sites from `runAccountsMigrate` would leave these tests intact. It also reloads history for each copy, unlike the verb. `TestMigrateIdenticalDestinationPasses` stops after `beforeRecord`, and `TestCLIRefusesBelowFloor` invokes only the reader, so neither verifies the complete promised behavior.  
   **Fix:** Exercise `runAccountsMigrate` through an isolated CLI subprocess, or extract its complete migration operation and test that shared implementation. Include identical-destination success, refusal before writes, and the two interleavings above.  
   **Fault family:** Regression witnesses must exercise the production enforcement path.

The targeted test command could not start: the read-only sandbox denied creation of Go’s work directory. Findings are based on verified source inspection. `GOCACHE` remained unset; no files were edited.

**NOT READY**