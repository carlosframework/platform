# Census check: never saved (#1969), after round 3

This is a root-read census verdict only. The code review rounds are used up;
do not open a new one.

You approved the root-read census of this branch at `c03389307` (recorded in
`CODE-FINDINGS-never-saved-1969-R3.md`, Part 2). Since then the branch fixed
your round 3 findings, moved two pieces of code to stay within the code-health
record, and merged main (image resizing). The overlay was proposed again.

Read the card, `docs/superpowers/notes/census-proposal-never-saved-start-1969.md`,
and the diff `git diff origin/main...HEAD` for the units and envelopes on it.
To see only what changed since your verdict, on this branch's own side:
`git diff c03389307 cdb5c070e -- internal/ '*.go'`, and the
merge commit's changes to `internal/host/agent.go` and
`internal/host/savedcopy.go` (`startCopyLoops`).

Give APPROVE or REJECT, with file and line evidence, for:

1. each unit that differs from your last verdict: `Service.doWakeOnce`,
   `Service.doWakeChangingMode` (moved to `stateless.go`),
   `Service.restoreFailed` (new), `Service.refusedStartRescue`,
   `Service.statelessFinalRecord`, `Service.SavedCopyFirstPass`, `runAgent`;
2. the units on the card that are unchanged since: say whether your verdict stands;
3. each re-pinned envelope, reading also `keptOnAnother` and `startCopyLoops`,
   which the census does not track as units.

If, while doing this, you see that one of the four round 3 fixes does not do
what the findings file says, say so in one line at the end, outside the
verdict. End with APPROVED or REJECTED. Read only; no network; change nothing.
