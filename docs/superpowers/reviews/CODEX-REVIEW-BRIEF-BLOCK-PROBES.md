# Review brief: block-probes switch (branch), round 1 of 3

Repo carlos/platform, branch `block-probes-switch`. Under review: the diff
`amadan/main...HEAD`.
Authorities: `docs/superpowers/specs/2026-10-31-probe-burst-limit-design.md`
(§4, §5a, and §5b, which this branch adds) and discussion 2177.

You are an independent reviewer. Read the diff, then the code it reaches,
and check every claim against that code. Change nothing.

## Fixed: do not re-argue

- The CLI flag, its words, the docs page and the Activity line for the new
  switch are not written yet: their copy is with Paul. The census proposal
  is made last, over the final diff. Neither is a finding.
- A control on the Protection tab is a later slice.

## What to check

1. With the switch off, does any request anywhere get a different answer,
   record or count than on main?
2. With it on, can the edge refuse a real page: a static site's own file, an
   admin page, an image resize's source, a page of another account's or
   app's, an alias or preview host, a door call, a tunnelled or forwarded
   request checked twice?
3. Precedence in `decideVerdict`: burst, hard and probe together, cooling
   and not, fleet and not, record only on and off.
4. `setProtection` and `telemetryPutBody`: can any body that worked on main
   (including from an older CLI) now do something else? Null values, an
   empty protection half, unknown keys.
5. The host pass: a failed or skipped read, an app that leaves and returns,
   a far asset owner, armed and disarmed. Can one switch take the other's
   value?
6. The allocation and locking claims on the serving path.
7. Do the tests fail without the code they cover?

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list.

A P1 states its failure scenario and the evidence (file:line). Do not raise
a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3, each with file:line, the problem and the fix.
Say so plainly when there are none. End with one line: READY, READY AFTER
FIXES or NOT READY. The review stops at the first round with no P1.
