# Review brief: branch agent-login-link build, round 3 of 3 (scoped, final)

Repo carlos/platform, branch `design-agent-login-link`, commit: the commit
that adds this file. Earlier rounds beside this file:
`CODEX-FINDINGS-agent-login-link-branch.md` (round 1) and `-R2.md` (round 2).

Paul's ruling after round 2 (stopping rule 2), recorded in the spec §2: a
process NEVER deletes another unexpired attempt's pending file. A file is
removed only by its own `--wait` (approved, denied, unknown, expired,
approved-but-unsavable) by exact path, or by anyone once it has expired.
`--wait` picks the newest unexpired attempt. Several live attempts may
coexist up to the 10-minute lifetime (accepted cost). Do not re-argue it.

Scope: 47eefded..HEAD (commit 1201ebcc "never delete another attempt's
pending file", the spec update, and the re-proposed census overlay).

1. One line for round 2's P1: resolved, partly, or not. Check that no
   interleaving of concurrent `--no-wait` and `--wait` processes can delete
   an unexpired attempt that is not the deleter's own (including the expiry
   sweep racing a writer that is saving a fresh file), and that `--wait`
   still finds the newest unexpired attempt.
2. New breakage in the fix range only.
3. CENSUS: `docs/superpowers/notes/census-proposal-agent-login-link.md`
   re-proposed (new readPendingLogins; savePendingLogin changed;
   loadPendingLogin now reads through readPendingLogins). Verdict per unit
   and for the envelope.

This is the last round: a NOT READY also says whether the P1s share one
cause and whether refusing the case up front or cutting the feature would
remove them. Severity as before. End with exactly one verdict: READY, READY
AFTER FIXES, or NOT READY. Do not edit files. No subagents. Targeted go test
-run only.
