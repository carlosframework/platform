# Census check: hub-drain-1388 R2 P2 fixes

Repo carlos/platform, branch `hub-drain-1388`. Round 2
(`ASTRA-FINDINGS-R2.md`) was READY AFTER FIXES and approved the census at
c2d784956. The P2 fixes since then (the diff `c2d784956..HEAD`) change the
`internal/edge` envelope again: a retry never starts after the shutdown
began (`retryLocalDial`, `dialGenUntil`, the `retrying` test hook), and
new tests. The census card is
`docs/superpowers/notes/census-proposal-hub-drain-1388.md`.

This is not another review round. Per AGENTS.md "Stopping rules" (the
census still checks a P2 fix's diff), give the census verdict for every
unit and envelope on the card at HEAD, reading `c2d784956..HEAD`, per
AGENTS.md "The census". Say in one line whether the delta resolves R2-1,
R2-2 and R2-3; raise only a P1 (unsafe, does not compile, a test fails)
if you find one. End with APPROVE or REJECT for the census.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
