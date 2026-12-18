# Census-only verdict: rollout-status, final tip

Repo carlos/platform, branch `rollout-status`, commit named in your prompt. This is
NOT a review round (the four rounds are done: `ASTRA-FINDINGS-rollout-status-R1..R4.md`,
R4 READY AFTER FIXES, fixed at 0307141e6). Since then the branch merged main
(a6b8fc739, which brought in the sign-in gate, #852) and added the census overlay.
AGENTS.md's census needs an independent reviewer's verdict on every unit and envelope of
`docs/superpowers/notes/census-proposal-rollout-status.md` before merge.

**Paul's rulings, fixed (2026-12-14, recorded on #1974):**
- `carlos rollout status` says no succeeded or failed outcome unless every instance was
  seen (refused up front).
- The command is named `carlos rollout status`.
- `carlos deploy --json` has no `follow` field and resolves no account; that part was cut.

Judge each unit and envelope under the AGENTS.md census criteria (does the change let root
open, run, query or follow anything new from tenant/app/agent-controlled input; does it
weaken a check root relies on; is the disposition right for the reads; does the diff
settle it), with the rulings above as given. Read the branch's diff against main
(`git diff origin/main...<tip>`), including `deploy.go`, `deploy_announce.go`,
`deploywatch.go` and `rollout_status.go`. Cite lines read. Output a table of verdicts
(Approve / Reject with the reason), and one line: CENSUS APPROVED or CENSUS REJECTED.

**Separately, not part of the census verdict:** main's sign-in gate (`signin_sink.go`,
rulings R21 to R23 cited in `deploy.go`, `deploywatch.go` and `canary.go`) limits what a
deploy, canary or rollout watch prints when a target has a sign-in gate. Read that code
and `rollout_status.go`, and say in a short paragraph whether `carlos rollout status` or
`carlos deploy --json` as merged prints anything those rules would withhold, and if so
whether it matters, with the lines you read.

Do not edit files, spawn agents, or run the full suite.
