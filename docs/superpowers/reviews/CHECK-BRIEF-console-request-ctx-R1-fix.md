# Scoped check: console-request-ctx, after round 1 (not a review round)

Repo carlos/platform, branch `console-request-ctx` (tip in the prompt).
Round 1 (`docs/superpowers/reviews/FINDINGS-console-request-ctx-R1.md`)
ended READY AFTER FIXES with one P2 on the service-credential binding.
The fix is commit 9b8bd6be. AGENTS.md rule 1: the review does not reopen,
but the changed security gate is checked. Scope: `git show 9b8bd6be` only.

Check:
1. The P2: resolved, partly, not.
2. serviceBinding now takes the request context (callers handleAPIApps,
   apiPrincipalAccountSaying, teamInScope): does every refusal it made
   before still refuse, a cancelled read included? Can any path now admit
   a service credential it refused before, or bind it to a different
   account?
3. The new test cases: would they fail on the old code, any flake risk?

Answer each: OK, or a finding with file:line, failure scenario and fix,
marked P1 or P2. End with exactly one line: CHECK PASSED, or CHECK FAILED
with the P1s. Do not edit files, spawn reviewers or run full suites.
