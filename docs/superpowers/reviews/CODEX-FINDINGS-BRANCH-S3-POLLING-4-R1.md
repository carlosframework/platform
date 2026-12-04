Round 1/3, commit `b63f48a7b5296ad256b855e165c04f94d44bedba`. No P1 findings.

- **P2 — Shared strict walk exceeds the request budget for unchanged readers.** [lifetime_judge.go:368](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/internal/provision/lifetime_judge.go:368) fetches every record body before judging any, including when the selector is nil. With 130 records and a slot failure in the first 64-record chunk, the previous walk fetched 64 bodies; this implementation fetches 130 before returning the same error. This affects unchanged callers such as steering and the full moves walk. The count witness at [judgeselect_test.go:288](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/internal/provision/judgeselect_test.go:288) uses seven records and cannot expose the regression.
  
  **Fix:** retain chunk-by-chunk reading and judging for nil selectors, as `scanInstanceRecords` does. Add a legacy-comparison witness with more than 64 records and an early slot failure, asserting exact body and slot GET counts.
  
  **Fault family:** request-budget preservation and §3.3 unchanged-reader behavior. This introduces additional bucket reads outside the approved retention exception.

The review package matches the pinned diff. All 48 changed Go files pass formatting/parsing checks; `git diff --check` passes. Targeted tests could not start because the read-only sandbox prevents Go from creating its build directory. Census, code-health, and cross-build execution remain unverified here. No files were edited.

Apply the P2 fix without reopening the whole-branch review; retain the required census and changed-behavior checks within this round.

**READY AFTER FIXES**