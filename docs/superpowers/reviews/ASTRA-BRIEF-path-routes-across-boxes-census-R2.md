# Review brief: census proposal, path routes across boxes (#186), round 2 of 3

Repo carlos/platform, branch `path-routes-across-boxes`, commit ba87593d93fc8c7cbe2a987d6220c5d1e1271454.
Under review: the census card `docs/superpowers/notes/census-proposal-path-routes-across-boxes.md`
and the branch's diff against main (merge base 40d86b44c2412c76348b106c680ed1e8fc5a6897).
Authority: AGENTS.md "The census: the reviewer decides" (read it whole), and the spec
`docs/superpowers/specs/2026-11-19-path-routes-across-boxes-design.md` (rev 5.2).

You are an independent census reviewer (the author is a Claude model). Read the card, then the
diff for every unit and envelope it lists, and give a verdict for each, citing the lines you read.

Reject a unit (as a finding the author fixes) if the change lets root open, run, query or follow
anything it did not before from a path or input a tenant, an app or a box agent can create, write
or name; if it weakens a check, refusal, validation, argument or environment root relies on; if a
new disposition is wrong for the unit's reads; if a removed or left unit moved rather than went;
or if the diff cannot settle any of these. Otherwise approve it.

Context you will need: every box now derives route_paths rows for every path-routed host from
the claims in the bucket (claims are written by owner-gated console doors); the edge selects a
path target across boxes and backhauls one signed hop; the registry gained a route_paths
generation counter (SQLite triggers, a per-file epoch); the edges file gained route_account,
route_app, path_front, path_target.

## Round 2

Earlier round: `docs/superpowers/reviews/ASTRA-FINDINGS-path-routes-across-boxes-census.md` (READY, 41 units).
A fix wave (5e4b79c3..ba87593d93fc8c7cbe2a987d6220c5d1e1271454) re-claimed 5 units (PathFront, PathTarget, PathEligibilityCases,
selectFromServedFront, haRouteName) and added 3 (selectUpstream, isFrontRoute, pathRouteKind);
the refreshed card is the same path. Give a verdict for each of these 8 units (and any envelope
re-pinned), citing the lines read; the other 41 stand approved unless the fix wave changed them.

## Severity
- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish.

## Output
One line per unit and envelope: APPROVE or REJECT, with the lines read. Then findings ranked P1,
P2, P3 (section, problem, evidence file:line, failure scenario, fix, invariant). End with exactly
one verdict: READY, READY AFTER FIXES, or NOT READY.

Do not edit files. Do not spawn reviewers or subagents. Do not run the full test suites. Leave
GOCACHE unset.
