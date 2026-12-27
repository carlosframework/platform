# Review brief: block-probes switch (branch), round 3 of 3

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

- The new switch's own PUT key, `protection_probes`: Paul chose it on
  2026-12-27, after rounds 1 and 2 both found `protection.mode` decoding
  differently from main (AGENTS.md, "Stopping rules", rule 2). The
  protection half is decoded as on main, unknown keys ignored included.
- The docs sentence about admin pages: Paul approved the corrected one.

## Earlier rounds: one line for each, resolved, partly or not

Round 1 (commit 280abe2ce, on this branch's earlier history):

1. P1: the two switches were published separately. Now one map of
   `edge.ProtectionSwitches`, stored once and loaded once per request.
2. P2: `"mode": null` sent with `probes` no longer cleared the mode.

Round 2 (commit 678c370ae):

1. P1: `--block-probes` against an older console turned record only off
   before the CLI reported a failure. Now the PUT holds only
   `protection_probes`, which such a console refuses with a 400 and no write.
2. P2: a null after a value for `mode` decoded differently from main.
   `switchValue` is gone; `mode` is a plain string again.
3. P2: the docs said it never blocks pages under `/admin`.

## What to check that is new

1. `telemetryPutBody` and its handler: does every body main accepts still do
   what it did on main, and is a body naming both switches one write?
2. `protection_cmd.go` against main's console handler (`git show
   amadan/main:internal/console/apierrors.go`): with block probes alone, with
   both flags, and on a 400 from a console that does know the switch.
3. The corrected docs sentence, against `internal/edgeguard/catalogue.txt`.
4. Do the tests fail without the code they cover?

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

The earlier rounds' lines, then findings ranked P1, P2, P3, each with file:line, the
problem and the fix, then the census verdicts. Say so plainly when there are
no findings. End with one line: READY, READY AFTER FIXES or NOT READY.
This is the last round: a NOT READY also says whether the P1s share one
cause, and whether refusing the case up front or cutting the feature would
remove them.
