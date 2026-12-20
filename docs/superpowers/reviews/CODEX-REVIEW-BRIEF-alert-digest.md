# Review brief: branch alert-digest, round 2 of 3

Repo carlos/platform, branch `alert-digest`. Under review: the diff
`origin/main...HEAD`, less the two review files.
Authorities: `docs/superpowers/specs/2026-10-30-fleet-alerts-and-traffic-design.md`
§5 and §6 as amended by this branch, and
`docs/superpowers/specs/2026-12-07-app-alerts-addendum.md`.

You are an independent reviewer. Read the code and check every claim in
its comments against it. Change nothing.

## Fixed: do not re-argue

- Paul, 2026-12-20: email only what is urgent as it happens, put the rest
  in one daily digest, and send no "Still open" emails.
- Urgent is level `incident`, plus the `disk_eta` and `copy_unhealthy`
  rules. `mailer_unarmed` and `cert_expiring` wait for the digest.
- Slack and webhook connectors are unchanged. The hour is fixed at 07:00 UTC.
- A warning that opens and closes between two digests is not emailed. It
  is in History.
- The words are in a separate copy review with Paul.

- A digest whose pass could not read the copy rule's admission leaves the
  copies out rather than waiting: a read that kept failing would otherwise
  stop every digest, and the copies were emailed as they happened.
- A clock set ahead and put right costs at most that day's digest.

## Round 1

Its findings are in `REVIEW-alert-digest-R1-astra.md`. All were accepted
and fixed in the second commit (`git diff HEAD~1`). Check that each fix is
complete and adds no new fault:

- P1-1: `incidentStep.advance` gives email its own update clock
  (`LastEmailUpdateAt`), with `EmailOnly` and `NoEmail` on an emit.
- P1-2: `alertOutboxRow.Tells` marks a digest's incidents told.
- P2-1: the digest reads the held pass's inputs.
- P2-2, P2-4, P2-5: `alertRowOwed`, checked as each row is sent.
- P2-3: `alertDigest`'s switch on the recorded day.
- P2-6, P2-7, P3-1: the item's `HowLong` and age, and the tests.

## Round 2

Its findings are in `REVIEW-alert-digest-R2-astra.md`: no P1, so there is no
round 3. Its P2s and P3 are fixed in the third commit.

## What to check

1. No urgent fire, update or clear is lost to an email connector.
2. The day marker, the replacement of unsent digests and the new rows are
   one transaction: no crash, restart, failed step or clock step loses a
   day silently or sends one twice (beyond the outbox's known
   at-least-once repeat).
3. The digest honours snoozes, rules that are off, per-rule connectors,
   unconfirmed, suspended and unsubscribed connectors, the flap hold, the
   5-minute grouping and the copy rule's admission and labels.
4. A copy incident's `told` flag and its owed clear still hold when its
   only connector is an email one.
5. Links: each snooze token is bound to its own alert, and the token,
   outbox and incident doors accept nothing new.
6. Tests: would each fail without the behaviour it names?

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3, each with file:line, the problem and the fix.
Then one line: READY, READY AFTER FIXES or NOT READY.
