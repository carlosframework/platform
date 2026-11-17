# Census review brief: mail submission follow-ups, round 1 of 3

Repo carlos/platform on amadan.net, branch `feat/mail-submission-followups`,
commit 99c49f86a5e1a11d37ee6b1a31c72e33f293a15f. The checkout is at
`/Users/paulcampbell/amadan.net/carlos/platform-mail-followups` (read-only
for you). Under review: the diff `c855db56dbd7aa553c872f2c11cc0845f290dbb6..99c49f86a5e1a11d37ee6b1a31c72e33f293a15f`
(`git diff c855db56dbd7aa553c872f2c11cc0845f290dbb6 99c49f86a5e1a11d37ee6b1a31c72e33f293a15f`; `origin` is the amadan.net remote).
Authorities: `AGENTS.md`, section "The census: the reviewer decides", and
the card `docs/superpowers/notes/census-proposal-mail-submission-followups.md`.

You are the independent census reviewer (a Codex model reviewing a Claude
author's change). The change, approved by Paul on 2026-11-17:
`carlos deploy` and `carlos canary deploy` take `--mail submit` (the
build's mail transport declaration, which only `carlos ship` had), reusing
ship's validation (`validShipMail`) and request field
(`apiSession.shipMail`, sent in the existing ship request and checked by
`checkMailEcho`); and the console treats `<stem>_MAIL_FROM` and
`CARLOS_MAIL` as platform-managed (`internal/console`, outside the census
scope).

## What to check

The card names one unit and one envelope:

1. `deploy.go` `runDeploy` (body change; recorded disposition legacy,
   accepted-legacy; the card quotes its basis). Read the diff of
   `runDeploy` and the new `deployUsage` const. Give a verdict.
2. The re-pinned envelope `.` (the root package). Read every changed
   function in the root package in the diff (deploy.go, canary.go
   `runCanaryDeploy`, ship_mail.go, apimode.go comment, and the new
   test files) and what they reach. Give a verdict.

Reject if the change lets root open, run, query or follow anything it did
not before from a path or input a tenant, an app or a box agent can
create, write or name; if it weakens a check, refusal, validation,
argument or environment root relies on; if a disposition is wrong for the
unit's reads; or if the diff cannot settle any of these. Otherwise
approve. Cite the lines you read.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list only.

## Output

A verdict for the unit and for the envelope (APPROVE or REJECT, with the
lines read), then findings ranked P1, P2, P3, each with evidence
(file:line), failure scenario, fix and the invariant it breaks. End with
exactly one verdict: **READY**, **READY AFTER FIXES** or **NOT READY**.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
