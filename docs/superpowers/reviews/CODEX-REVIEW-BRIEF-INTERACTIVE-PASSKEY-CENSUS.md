# Review brief: census card for the interactive passkey gate, round 1 of 3

Repo carlos/platform, branch `feat/interactive-approve`, on the amadan.net
remote (`origin`). Under review: the census card
`docs/superpowers/notes/census-proposal-interactive-passkey.md` and the
branch's diff against main for every file in root-binary scope:
`git diff 991bbe8000a078d41237b44931581dd87f86f983 HEAD -- . ':!internal/console' ':!cmd/console' ':!docs' ':!scripts'`
(the console binary's own packages are out of census scope; see AGENTS.md
"The census: the reviewer decides").

Authorities: AGENTS.md "The census: the reviewer decides" (what is in
scope, the reject criteria, step 4); the card itself (units, recorded
dispositions, re-pinned envelopes `.` and `internal/interactive`); the spec
`docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md` for
what the CLI changes are for.

## What to do

Give a verdict for every unit and every re-pinned envelope on the card,
citing the lines you read. For an envelope, read every changed function
in that package and what it reaches. Reject (a finding the author fixes)
if a change lets root open, run, query or follow anything it did not
before from a path or input a tenant, an app or a box agent can create,
write or name; if it weakens a check, refusal, validation, argument or
environment root relies on; if a new disposition is wrong for the unit's
reads; or if the diff cannot settle any of these. Otherwise approve.

Context: the root-package changes are CLI code run by a person (new
`carlos apps set` flags, `carlos apps interactive`, approval prompts and
polling in `carlos console` / `carlos run -it`, copy strings); the
`internal/interactive` change adds optional wire fields and constants.
Nothing in `internal/host` changed. Confirm that claim too.

## Severity

- **P1**: rejects a unit or envelope (root-safety per the criteria above).
- **P2**: wrong or missing on the card, fixed without another round.
- **P3**: polish.

## Output

One line per unit and envelope: APPROVE or REJECT, with the lines read.
Then findings, if any. End with exactly one verdict: **READY**, **READY
AFTER FIXES**, or **NOT READY**.

Do not edit files. Do not spawn subagents. Do not run the full suites.
