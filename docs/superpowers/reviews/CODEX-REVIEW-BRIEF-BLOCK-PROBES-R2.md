# Review brief: block-probes switch (branch), round 2 of 3

Repo carlos/platform, branch `block-probes-switch`. Under review: the diff
`amadan/main...HEAD`, which is now the whole change.
Authorities: `docs/superpowers/specs/2026-10-31-probe-burst-limit-design.md`
(§4, §5a, and §5b, which this branch adds) and discussion 2177.

You are an independent reviewer. Read the diff, then the code it reaches,
and check every claim against that code. Do not edit files, spawn reviewers
or subagents, or run the full test suites.

## Fixed: do not re-argue

- The words: the CLI help and answers, the Activity lines and the docs page
  are approved copy (deck rows PB-C10 and PB-C18 to PB-C24). Report one only
  if it is false.
- A control on the Protection tab is a later slice.

## Round 1 (commit 280abe2ce): one line each, resolved, partly or not

1. P1: the two switches were published separately, so a request during a
   change could see record only off with block probes on. Now one map of
   `edge.ProtectionSwitches`, stored once and loaded once per request.
2. P2: an explicit `"mode": null` sent with `probes` no longer cleared the
   mode. Now `switchValue` records that a key was named, and null reads as
   the empty string.

## What to check that is new

1. `protection_cmd.go`: the answer for every combination of flags and stored
   state; a failed read or write; a console from before this change, which
   ignores `probes` and reads the call as record only turned off.
2. The Activity lines, for one switch and for both in one call.
3. The docs page: is each sentence true of the code, the `carlos logs`
   command included?
4. `switchValue`: can any body that worked on main do something else?
5. Do the tests fail without the code they cover?

## Census

`docs/superpowers/notes/census-proposal-block-probes-switch.md` is the card.
Give a verdict, APPROVE or REJECT, for every unit on it (the removed one
included) and every re-pinned envelope, citing the lines you read. Reject if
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
