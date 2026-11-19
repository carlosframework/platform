# Review brief: video conversion, revision 6 (round 6, changes only)

Review the diff `git diff 0e7e991d 63af7003 -- docs/superpowers/specs/2026-11-16-video-conversion-design.md`
on branch `design-video-conversion`, reading surrounding text only as
needed. Report format as in `CODEX-REVIEW-BRIEF-VIDEO.md`. Round
history and rulings are in the findings files beside the spec and in
amadan discussion 1120.

Fixed by Paul, not up for review as choices: on-demand audio is in
scope (R-A); per-file limits are generous and the plan allowance is the
real limit (R-X); one Fargate task per execution (R-F); the one-row
lifecycle with no cancel or delete (R-C).

Check:
1. **R5-1:** does the essential `deadline` container enforce the bound
   (deadline plus stop grace) independently of the console and of a
   compromised codec container? Name anything it still rests on.
2. **The new authority:** the console caller user with a long-lived
   access key, used to assume the conversion role for sessions of up to
   12 hours. What a leak of that key gives an attacker, and the smallest
   restriction that contains it.
3. **The allowance-derived deadline,** the probe's `allowance_exceeded`
   refusal, and charging failed executions their engine time, against
   the lifecycle invariants (charged exactly once, never undercharged).
4. **Long jobs:** fairness (the dispatch cap of 8, at most 4 long and 1
   per account), multipart sources over 5 GB, streamed resumable GET,
   outputs under 5 GB, and presigned transfers outliving their session.
5. **The audio preset's** admission and codec surface.

Do not review unchanged sections and do not raise P3s. Stopping rule 2
applies per invariant: name the invariant beside each finding. End with
a verdict: accept, or revise.
