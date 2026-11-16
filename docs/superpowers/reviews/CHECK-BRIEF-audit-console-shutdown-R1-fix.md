# Scoped check: audit-console-shutdown, after round 1 (not a review round)

Repo carlos/platform, branch `audit-console-shutdown` (tip in the prompt).

Round 1 (`docs/superpowers/reviews/FINDINGS-audit-console-shutdown-R1.md`)
ended READY AFTER FIXES with four P2s and one P3. The fix is commit
a2e41dfe. AGENTS.md "Stopping rules" rule 1: the review does not reopen,
but newly changed termination behaviour is checked. This is that check.

Scope: `git show a2e41dfe` only.

Check:
1. Each round-1 finding: resolved, partly, not (one line each).
2. Does the fix introduce a path where the process never exits, exits 0
   after a second signal, releases the policy lease while the capacity
   observer runs, or releases it twice?
3. Worker admission closes before cancel and join; startup steps on the
   worker context; a failing startup step during an early stop waits for
   the stop. Any deadlock between those?
4. StartRelay now joins its writer-lease loop before returning; the
   verify reader and the GeoIP loops are joined workers. Could any of
   these now block startup or shutdown forever (a join on a loop that
   never sees cancellation)?
5. New tests: deterministic enough for a loaded runner (one waits 200 ms;
   one pins GOMAXPROCS=1)?

Answer each item: OK, or a finding with file:line, failure scenario and
fix, marked P1 (unsafe or broken) or P2. End with exactly one line:
CHECK PASSED, or CHECK FAILED with the P1s. Do not edit files, do not
spawn reviewers or agents, do not run full test suites.
