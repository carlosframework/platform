# Review brief: census proposal member-backups-1, round 1 of 3

Repo carlos/platform, branch `member-backups-1`, commit 5e345d463cbeba81fff6a2537d5b5594d9ebdf98.
Under review: the root-read census card
`docs/superpowers/notes/census-proposal-member-backups-1.md` (overlay
`internal/provision/testdata/plan14-root-reads-member-backups-1.tsv` and
its chain line) and the record-write census inventory added in 216773f5,
against the branch diff `01d6ca78..5e345d463cbeba81fff6a2537d5b5594d9ebdf98` (the branch's merge base with main).
Authorities: AGENTS.md "The census: the reviewer decides" on main.

You are the independent census reviewer (the author is Claude). Read the
card, then the branch diff, and give a verdict for every unit and
envelope the card lists, citing the lines you read.

## What to check

1. Reject, as a finding, if the change lets root open, run, query or
   follow anything it did not before from a path or input a tenant, an
   app or a box agent can create, write or name; if it weakens a check,
   refusal, validation, argument or environment root relies on; if a
   disposition is wrong for the unit's reads; or if the diff cannot
   settle any of these.
2. The card is envelope-only (re-pins `.`, `internal/dbdoor`,
   `internal/backupswords`). Read the `internal/dbdoor` change closely:
   `PositionAndHistory`, the per-call listing cache now also used by
   `PlanFrom` (called by the box agent's db reads), and the shared history
   boundary used by the CLI restore. Confirm none of it is reached by a
   root pass, or that it is safe if it is.
3. The record-write inventory (216773f5): each re-pinned site's reason is
   true to its diff (console linkedPolicies, routeDecls, handleAppInstance
   and any others it lists).

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review (the census
  still checks the fix).
- **P3**: clarity or polish. Follow-up list only.

A P1 states its failure scenario and the evidence (file:line).

## Output

Findings ranked P1, P2, P3, each with the unit, the problem, the evidence
(file:line, verified), the failure scenario, a concrete fix and the
invariant it breaks. Then a per-unit/envelope verdict table. End with
exactly one verdict: READY, READY AFTER FIXES, or NOT READY.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites. Leave GOCACHE unset.
