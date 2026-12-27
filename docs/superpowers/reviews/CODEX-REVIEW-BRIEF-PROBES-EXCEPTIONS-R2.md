# Review brief: exceptions to block probes (branch), round 2 of 3

Repo carlos/platform, branch `block-probes-exceptions`. Under review: the
diff `amadan/main...HEAD` (amadan/main is a812f1712's successor 770ea353f, or
later: use `git merge-base HEAD FETCH_HEAD` if the ref is stale).
Authorities: `docs/superpowers/specs/2026-10-31-probe-burst-limit-design.md`
(§4, §5a, §5b, and §5c, which this branch adds) and discussion 2177.

You are an independent reviewer. Read the diff, then the code it reaches,
and check every claim against that code. Do not edit files, spawn reviewers
or subagents, or run the full test suites.

## Fixed: do not re-argue

- The words: the CLI help and answers, the Activity lines and the docs page
  are approved copy (deck rows PB-C10, PB-C24 and PB-C25 to PB-C31). Report
  one only if it is false. Error fragments are not deck rows.
- Block probes itself (§5b, merged as a812f1712 after three rounds), and its
  own PUT key, which Paul chose.
- Exceptions are the owner's word: one lets probes under it through, scanners
  included. A control on the Protection tab is a later slice.

## Round 1 (commit 073e5c814): one line each, resolved, partly or not

1. P1: `--record-only on --block-probes on --except none` cleared the
   exceptions before record only was on. Now `protectionSteps` sends what
   blocks less, then the exceptions, then what blocks more.
2. P1: a v0.73.0 console dropped the list and then wrote a plain `block`.
   Now the stored value says there were exceptions while the switch is off
   too (`off-except`), that console keeps it, and the CLI and the new console
   refuse to turn the switch on or off while the list is missing. A v0.73.0
   CLI against a v0.73.0 console, after a rollback, is not covered: §5c says
   why. A separate object would not help, since a v0.73.0 box acts on `block`
   whatever else is stored.

## What to check

1. With no exceptions stored, does any request, record, count, stored object
   or CLI answer differ from main?
2. `edgeguard.Excepted` and `ParseExceptions`: can a path outside an excepted
   address be let through, or a real page inside one be refused? Case,
   encoding, `..`, `;params`, backslashes, repeated slashes, image resizes,
   far assets, static sites, tunnelled and forwarded requests checked twice.
3. Can an exception weaken a hard rule, the burst cool-down, a box set to
   `block`, or another app's protection?
4. Mixed versions. v0.73.0 has block probes and no exceptions (`git show
   v0.73.0:<file>`). Take a v0.73.0 box, console or CLI against the new
   others, in every combination: can an excepted page be refused, or record
   only or block probes change unasked?
5. `protection_cmd.go`: the order of the two PUTs for every combination of
   flags and stored state, a failure of either, and the answers.
6. The handler: one write per PUT, validation before the write, the audit.
7. Do the tests fail without the code they cover?

## Census

`docs/superpowers/notes/census-proposal-block-probes-exceptions.md` is the card.
It has no units, only re-pinned envelopes: give a verdict, APPROVE or REJECT,
for each, citing the lines you read. Reject if
the change lets root open, run, query or follow anything it did not before
from a path or input a tenant, an app or a box agent can create, write or
name; if it weakens a check root relies on; if a disposition is wrong for
the unit's reads; if the removed unit moved rather than went; or if the diff
cannot settle it.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list.

A P1 states its failure scenario and the evidence (file:line). Do not raise
a P2 to P1 to keep the review open.

## Output

The round 1 lines, then findings ranked P1, P2, P3, each with file:line, the
problem and the fix, then the census verdicts. Say so plainly when there are
no findings. End with one line: READY, READY AFTER FIXES or NOT READY.
