# Review brief: video conversion, revision 7 (round 7, changes only)

Review the diff `git diff 63af7003 6bfbd8f9 -- docs/superpowers/specs/2026-11-16-video-conversion-design.md`
on branch `design-video-conversion`, reading surrounding text only as
needed. Report format as in `CODEX-REVIEW-BRIEF-VIDEO.md`. Round
history is in the findings files beside the spec (R6 is
`CODEX-FINDINGS-VIDEO-R6.md`).

Fixed by Paul: R-K, no long-lived key; the console assumes the
conversion role from its instance role, so every transfer and every
execution fits inside one hour. Not up for review as a choice.

Check only:
1. whether R6-1, R6-3, R6-4 and R6-5 are closed, and R6-2 is closed by
   R-K;
2. whether the R-K changes (the one-hour engine window, `grant_expired`,
   class-sized tasks and deadlines, the provisional maximums) or the
   fixes open a new hole against the stated invariants.

Do not review unchanged sections and do not raise P3s. Stopping rule 2
is active on the deadline invariant (R4-2, R5-1, R6-1); name the
invariant beside each finding. End with a verdict: accept, or revise.
