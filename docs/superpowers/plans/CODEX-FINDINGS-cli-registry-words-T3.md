No P1 findings. Two P2 findings:

1. **P2 — Git discovery can escape the case directory.**  
   **Evidence:** [clireg_golden_test.go:353](clireg_golden_test.go:353) checks ancestors for `.carlos/config`, but not an enclosing Git repository. `canary.go:518–520` invokes Git before checking authentication.  
   **Failure scenario:** After Task 5 exposes canary’s branch cases, `canary zz-unknown` and `canary help` reach that Git lookup. With temporary directories inside a checkout without `.carlos/config`, they read its Git state and produce a different error from cases recorded outside a repository. Recording twice in the same environment does not detect this.  
   **Fix:** Reject or relocate case directories inside a Git repository, checking resolved paths. Add a focused isolation test.  
   **Fault family:** Corpus isolation from ancestor state.

2. **P2 — Default-leaf skips do not suppress invocations reaching that leaf.**  
   **Evidence:** [clireg_golden_test.go:191](clireg_golden_test.go:191) emits executable branch cases before inspecting `DefaultLeaf.Golden.Skip`; it then adds a separate skipped record without removing those cases. Named defaults’ skip annotations are likewise not consulted by `branchCases`.  
   **Failure scenario:** A skipped default admitting `OnAbsent|OnFlag|OnWord` still runs through the branch’s bare, help, and unknown-input cases. The corpus can therefore execute a handler explicitly marked unsafe to run. No current corpus row exercises this configuration.  
   **Fix:** Honor the selected default’s skip annotations when generating branch cases, or reject conflicting annotations before launching processes. Cover named and unnamed defaults with focused fixtures.  
   **Fault family:** Skip enforcement across default dispatch.

No P3 findings.

Validation: all 155 corpus rows are sorted and unique; all 146 runnable rows contain exit, stdout, and stderr expectations. `git diff --check` passed. Targeted generator and normalization tests could not start because the read-only sandbox prevented Go from creating its build directory. No files changed; no full suites ran.

READY AFTER FIXES (no P1)