# Scoped check: small-fixes-1246-1248, after round 1 (not a review round)

Repo carlos/platform, branch `small-fixes-1246-1248` (tip in the prompt).
Round 1 (`docs/superpowers/reviews/FINDINGS-small-fixes-1246-1248-R1.md`) ended
READY AFTER FIXES with two P2s. The fixes are commits 43b20c17 and 2209b04f.
Scope: `git show 43b20c17 2209b04f` and the census card
`docs/superpowers/notes/census-proposal-small-fixes-1246-1248.md`.

Check:
1. Each round-1 P2: resolved, partly, not.
2. replicaPlacementWorker.run: the new "read route" and Incarnation
   diagnostics change logging only? Retry timing, the Incarnation skip,
   retirement, acquisition and completion rules unchanged? Can a log line
   carry anything a tenant should not see in the journal?
3. The stalled-upload test: does it enforce exitLingerBound on all four
   cases, and is the 2 s tolerance sound on a loaded runner?
4. Census verdicts for replicaPlacementWorker.run and the internal/host
   envelope at this tip.

Answer each: OK, or a finding with file:line, failure scenario and fix,
marked P1 or P2. End with exactly one line: CHECK PASSED, or CHECK FAILED
with the P1s. Do not edit files, spawn reviewers or run full suites.
