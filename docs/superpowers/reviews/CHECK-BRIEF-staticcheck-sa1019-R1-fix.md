# Scoped check: staticcheck-sa1019, after round 1 (not a review round)

Repo carlos/platform, branch `staticcheck-sa1019` (tip in the prompt).
Round 1 (`docs/superpowers/reviews/FINDINGS-staticcheck-sa1019-R1.md`) ended
READY AFTER FIXES with one P2 in `dbHandleSecret`. The fix is commit
20009722. Scope: `git show 20009722` only.

Check:
1. The P2: resolved, partly, not.
2. For every ECDSA key the old `D.FillBytes(make([]byte, 32))` accepted, is
   the derived secret byte-for-byte the same, on P-256, P-384 and P-521?
   Does every key it refused still refuse? Independently recompute the
   golden values if you can.
3. Do the fixtures fail under the mutations they claim?

Answer each: OK, or a finding with file:line, failure scenario and fix,
marked P1 or P2. End with exactly one line: CHECK PASSED, or CHECK FAILED
with the P1s. Do not edit files, spawn reviewers or run full suites.
