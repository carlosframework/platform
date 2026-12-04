Reviewed `afb3390c6..52236aa975c34fee0fe4a7db4573263031a77f81`, round 1. No files changed. Targeted tests could not start because the sandbox denied writes; `git diff --check` passed.

1. **P1 — The branch exceeds two code-health allowances, blocking CI.**  
   Verified code-line counts increased from **320 to 341** for `SyncExecWithCallbacks`, and **3,157 to 3,165** for `internal/host/agent.go`. Their allowances remain unchanged at [code-health.tsv:2175](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/.amadan/code-health.tsv:2175) and [code-health.tsv:2219](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/.amadan/code-health.tsv:2219). [TestCodeHealth:128](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/codehealth/codehealth_test.go:128) rejects these increases.  
   **Failure scenario:** CI’s `60-code-health` step rejects this tip.  
   **Fix:** Split the enlarged function and file by concern, then run `make code-health`.  
   **Fault family:** Required CI ratchet compliance.

2. **P2 — The process-wide overlay cache never evicts departed apps.**  
   [overlayindex.go:101](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/appconfig/overlayindex.go:101) retains each app’s host set and stamp; its `ReadGate` also retains the scope’s mark. There is no eviction path. The backstop refreshes requested entries but does not remove unused ones.  
   **Failure scenario:** A long-running agent serving successive apps retains every departed app’s last overlay host set indefinitely; memory grows with historical churn.  
   **Fix:** Prune entries and gate marks against the complete current route set, or implement bounded eviction. Filtered wake passes must not evict other active apps. Add a churn witness.  
   **Fault family:** Cache lifetime and bounded memory.

3. **P2 — Existing test teardown leaves the new overlay index armed.**  
   [changeindex.go:79](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/host/changeindex.go:79) now sets `armedOverlayIndex`, but [disarmView:203](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/host/changeindex_test.go:203) clears only the watch and record view. [g3StartupFixture:81](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/host/haingress_g3_test.go:81) likewise restores only those two globals.  
   **Failure scenario:** Subsequent config tests inherit an overlay index tied to an earlier fixture’s watch; supposedly disarmed tests can exercise cached reads, depending on test order or sharding.  
   **Fix:** Update all arming and teardown helpers to save, restore or clear the three related globals together.  
   **Fault family:** Test isolation of shared process state.

4. **P2 — The required operator note is missing.**  
   [Plan task 9, step 2](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/docs/superpowers/plans/2026-12-01-s3-polling-5-tier1.md:233) requires documentation of the new meter groups. The reviewed diff contains no operator documentation update.  
   **Failure scenario:** Operators receive the expanded line without guidance that labelled requests overlap the totals, or how to interpret the new classes during rollout verification.  
   **Fix:** Add the planned note, including an example and the relationship between totals, classes and labels.  
   **Fault family:** Rollout observability documentation.

No P3 findings.

**NOT READY**