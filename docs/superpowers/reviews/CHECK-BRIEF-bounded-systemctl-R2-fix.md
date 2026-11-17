# Scoped check: bounded-systemctl, after round 2 (not a review round)

Repo carlos/platform, branch `bounded-systemctl` (tip in the prompt).
Round 2 (`docs/superpowers/reviews/FINDINGS-bounded-systemctl-R2.md`) ended
READY AFTER FIXES with two P2s in round-1 families; stopping rule 2
applied and Paul chose the centralized fix (2026-11-17). The fix is commit
0fa550f8, census 9b22c61f. AGENTS.md rule 1: the review does not reopen;
root behaviour and the census are checked. Scope: `git show 0fa550f8`
and the census card `docs/superpowers/notes/census-proposal-bounded-systemctl.md`
(only systemdUnits.Show's claim changed since round 2).

Check:
1. Each round-2 P2: resolved, partly, not.
2. Settle: a deadline reached through temporary observation failures
   returns one error that is both UnitNotUpError (errors.As) and
   Temporary(). Through adopt: rollback restart selected (process
   replaced), version not poisoned. An observed failure (failed state,
   wrong executable, not ready) is non-temporary as before. Any path where
   a genuinely broken build is now retried forever, or a plain start is
   used after a rollback?
3. Guard: one complete AST traversal (function literals, methods,
   package-level var initializers, init). Any remaining bypass form?
4. Census: verdict for systemdUnits.Show and the internal/host and
   internal/systemd envelopes at this tip, citing lines read.

Answer each: OK, or a finding with file:line, failure scenario and fix,
marked P1 or P2. End with exactly one line: CHECK PASSED, or CHECK FAILED
with the P1s. Do not edit files, spawn reviewers or run full suites.
