No P1 findings. Three P2 findings:

1. **P2 — The horizon permits writes after 24 hours.**  
   [instance_usage.go:106](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/internal/host/instance_usage.go:106) truncates the cutoff to whole seconds; line 140 compares against that truncated value. At an age of **24 hours + 500 ms**, a bucket remains eligible and its bytes are not recorded as dropped. Compare the bucket’s start time against the full-precision cutoff. Add tests at exactly 24 hours and 24 hours + 1 ns; the simulation currently repeats the same truncation.  
   **Fault family:** write-start horizon enforcement.

2. **P2 — T5 does not exercise live overlapping writers or conditional-write conflicts.**  
   The simulation flushes only `sim.fl` at [instance_usage_test.go:573](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/internal/host/instance_usage_test.go:573). Restart replaces it at line 601; old flushers never run again. Held writes land between flush operations, so nothing changes the object between an active attempt’s Get and Put. The two-writer test likewise completes each flush sequentially. Consequently, incorrect conflict handling—such as acknowledging a conflicted batch without applying it—can escape these tests. Keep two active writers in T5 and inject a competing write between Get and Put, including lost-answer and delayed-write cases.  
   **Fault family:** required concurrency and retry regression coverage.

3. **P2 — Invalid-name logging repeats for every instance bucket.**  
   [instance_usage.go:83](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/internal/host/instance_usage.go:83) logs inside the bucket loop. One invalid account/app shared by thousands of instances generates thousands of substantially identical messages every drain, indefinitely. Keep counting every dropped byte, but deduplicate diagnostics by account/app or aggregate and rate-limit them. The existing `unshippable` helper provides a once-per-process precedent. Add a repeated-drain test that checks bounded logging and complete dropped-byte accounting.  
   **Fault family:** bounded operational logging.

Targeted host and status tests could not start because Go attempted to update `go.mod` in the read-only sandbox. `git diff --check` passed. No files were changed.

**READY AFTER FIXES**