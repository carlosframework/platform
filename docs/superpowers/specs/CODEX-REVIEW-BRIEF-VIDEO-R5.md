# Review brief: video conversion, revision 5 (round 5, diff only, approved by Paul)

Review only the diff `git diff 0d8eb009 0e7e991d -- docs/superpowers/specs/2026-11-16-video-conversion-design.md`
on branch `design-video-conversion`, reading the surrounding text only
as needed. It applies the four fixes from `CODEX-FINDINGS-VIDEO-R4.md`,
which Paul approved: endpoint policies (R4-1), a console-independent
reaper and the 17-minute charging bound (R4-2), recovery across running
and stopped tasks (R4-3), and a launch-rejected transition (R4-4).

Check that each R4 finding is closed and that the changed text opens no
new hole: the endpoint policies (can anything other than the task
execution role use them; is anything left unscoped beyond
ecr:GetAuthorizationToken); the reaper's authority and its bound
(could it stop anything but engine tasks; does the bound hold with the
console down); recovery and the launch-rejected transition against the
one-row invariants. Do not review unchanged sections, and do not raise
P3s. Report format as in `CODEX-REVIEW-BRIEF-VIDEO.md`. End with a
verdict: accept, or revise.
