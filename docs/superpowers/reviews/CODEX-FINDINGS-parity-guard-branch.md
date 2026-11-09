No P1 findings in this review’s scope. Two P2 findings:

1. **P2 — Task 3 / C8: `canary-list` claims parity between different operations.**  
   [parity/parity.tsv:37](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-parity-guard/parity/parity.tsv:37) marks `canary rm` and browser canary retirement as `both`. However, [canary.go:774](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-parity-guard/canary.go:774) deletes the canary’s instance and leaves its channel. The browser handler explicitly refuses retirement while a host follows that channel ([server.go:6630](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-parity-guard/internal/console/server.go:6630)).

   **Failure scenario:** A user can remove a running canary through the CLI but cannot perform that operation through the listed console counterpart.

   **Fix:** Mark the combined row `partial` and explain the difference, or split listing, instance removal, and channel retirement into separately classified capabilities. Regenerate the page.

   **Fault family:** Capability equivalence. `both` must describe the same capability on each side.

2. **P2 — Task 3 / C3: Two operator-only capabilities are counted as customer gaps.**  
   `apps-show` ([parity.tsv:16](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-parity-guard/parity/parity.tsv:16)) and `email-pause` ([parity.tsv:135](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-parity-guard/parity/parity.tsv:135)) are customer `gap` rows assigned to work packages. The policy-read handler requires `apiSystemRoller` ([apipolicy.go:411](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-parity-guard/internal/console/apipolicy.go:411)); email pause/resume requires operator status and the mail-operator allowlist ([apimail.go:1472](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-parity-guard/internal/console/apimail.go:1472)).

   **Failure scenario:** Ordinary customers receive refusals for capabilities presented as available through their CLI. The generated customer totals and backlog include two operator capabilities.

   **Fix:** Change both rows to `operator`, clear their package assignments, explain the restriction, and regenerate the page.

   **Fault family:** Customer-scope classification. Operator capabilities must remain outside customer parity counts.

I sampled 33 rows across the requested statuses. Static checks confirmed coverage of all 198 non-CLI declarations, no unknown console members or CLI doors in the table, and top-level CLI coverage in both directions. No additional parser/rule defect was identified. Root-package source and infrastructure files are unchanged; Task 2’s security scanners were excluded as instructed.

Targeted Go tests and `go list -deps .` were blocked by the read-only sandbox. Discussion #734 could not be read because network access was blocked. No files were edited.

**READY AFTER FIXES**