# Review brief: fleet policy admission spec (#1717), round 3 of 3

Repo carlos/platform, branch `fleet-policy-admission-1717`, commit named in
the reviewer's prompt.
Under review: `docs/superpowers/specs/2026-12-06-fleet-policy-admission-design.md`.
Authorities (merged on main): `docs/superpowers/specs/2026-10-21-instance-sizes-and-egress-design.md`,
AGENTS.md. Background (unmerged, for context only, do not review it): branch
`process-formation-1743`, `docs/superpowers/reviews/*-process-formation-R3.md`
(where earlier versions of this fix were found wanting).

You are an independent reviewer. Read the document, then the code it
names, and check every claim against that code.

## Fixed: do not re-argue

- Paul's choice (spec §4, 2026-12-06): adoption-time refresh, swap size from
  the fresh route read with expiry, one ordered write path, no stamp.
- The sizes spec's rulings 11 and 12.

## What to check

Rev 3 is a new, smaller design Paul chose under stopping rule 2 after round 2
(spec §4): adoption-time refresh on fleet boxes, the swap's size from the
fresh route read with expiry in `SizedLimit`, one ordered per-app write path
for the policy columns with a guard test, no stamp. Review the mechanism,
not the choice.

1. §5.1: is the refresh placed before anything that starts a swap for the
   new build, on every adoption path in the agent; does the `Swap` fallback
   close root adoption without reading per retry?
2. §5.2: does one per-app sequence and writer stop every stale write of the
   three columns (including clears, mints and `Upsert`), with nothing
   bypassing it?
3. §5.3: does `RefreshApp` keep the cache's backstop and listing semantics?
4. §5.4: does every tier decision (overlap, hold, wake) see the fresh,
   expiry-projected size?
5. Ruling 11: is the read budget (§2 goal 2) true?

## Round 3

Earlier rounds: round 1 at 9ca5b9bf2 and round 2 at 370bbe983 (both
reviewers' findings files beside this brief). Rev 3 replaces that design; for
each round 2 P1 and P2, say whether rev 3 removes it, resolves it, or still
has it. This is the last round without Paul's go; a NOT READY also says
whether the P1s share one cause and whether refusing the case or cutting the
feature would remove them.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The
  census, and review of any newly changed security, root, termination
  or production-storage behaviour, still check the fix; see AGENTS.md,
  "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section or task, the problem,
the evidence (file:line, verified), the failure scenario, a concrete
fix and the invariant or trust boundary it breaks (that is its fault
family). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
