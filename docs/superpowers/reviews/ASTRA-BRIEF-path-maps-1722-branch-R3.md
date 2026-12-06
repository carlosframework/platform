# Review brief: #1722 branch path-maps-1722 (whole branch), round 3 of 3

Repo carlos/platform, branch `path-maps-1722`, commit d63d5d838559c1077c1311ccf4129e99bfcd0e7b.
Under review: the diff `ada7f8d3a...d63d5d838559c1077c1311ccf4129e99bfcd0e7b` (the merge base; main has
moved since, so do not diff against origin/main's tip).
Plan: `docs/superpowers/plans/2026-12-06-path-maps-1722.md`.
Authorities, merged on main: `docs/superpowers/specs/2026-10-29-fleet-public-routes-design.md`,
`docs/superpowers/specs/2026-11-19-path-routes-across-boxes-design.md`,
`docs/superpowers/specs/2026-09-02-path-based-routing-design.md`.

You are an independent reviewer. This is the last round: a P1 here goes to
Paul with the options, not to another round of fixes.

## Fixed: do not re-argue

Paul's rulings, 2026-12-06:
- (#1722) The hub applies a fleet forward host's path map to hub-local
  targets; `carlos domains paths` writes the whole map; only an owner
  writes one (service credentials keep Publish/Instance). Passkey approval
  is a later branch.
- (round 2, gate family) **Refuse gated targets**: a fleet front's prefix
  selects only an UNGATED, hub-local route (`fleetFrontTarget`). A gated
  target stays the fleet's. Login handling for forward hosts is main's,
  byte for byte: every login on a fleet hostname goes down the tunnel
  whole, and the hub never puts up a form or issues a gate cookie for one.
  A prefix-selected ungated target served here has the gate cookie
  stripped (`admitGate`).
- (round 2, authority family) **Cut the owner change**: the edges file's
  published owner is main's (forward hosts' path rows ignored); the edge's
  door-scope check judges the final upstream, so a door call a prefix sends
  to another app is refused at the hub. **Purge authority shares dispatch's
  rule**: `pathRoutesTo` uses `sameBoxTarget`, the guard `pathMatch` uses.
  **.carlos is refused at publish** (`ErrReservedPathPrefix`, 422) and
  derives no row (`validPathPrefix`), instead of the edge ignoring it.
- Discussion #1733 (the response LRU after a remap) is out of scope.
- Round 1 P1-2 (stale hub login form) is moot under the gate ruling: the
  hub no longer renders a form for a fleet hostname.

## Round 3

Earlier rounds: `docs/superpowers/reviews/ASTRA-FINDINGS-path-maps-1722-task1-R1.md`
and `docs/superpowers/reviews/ASTRA-FINDINGS-path-maps-1722-branch-R2.md`.
First give one line per P1 and P2 from round 2: resolved, partly, not, or
moot under a ruling above. Carry forward what is unresolved at its
severity, then add new findings.

## What to check

1. That the gate ruling holds end to end: no path through which the hub
   judges a password, renders the gate form, or issues a gate cookie for a
   fleet forward hostname; logins on one reach the box byte for byte; a
   gated or tunnel-served target is never selected under a fleet front;
   replica-served fleet forward rows (ArmReplica) keep their map.
2. That `sameBoxTarget` is the one rule for dispatch and purge, and that
   pathRoutesTo only narrows purge authority for existing non-fleet fronts
   (or name the case it widens).
3. The `.carlos` refusal at the door and in the derive pass, and what an
   existing stored map with `.carlos` now does on every box.
4. The CLI: read-back limit, --file trailing-input check, errors returned to
   the command boundary, help text and the golden corpus.
5. The census card `docs/superpowers/notes/census-proposal-path-maps-1722.md`:
   a verdict for every unit and re-pinned envelope, using its review
   question. Cite the lines you read.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3, then the census verdicts. End with exactly
one verdict: **READY**, **READY AFTER FIXES** (no P1; the P2s are fixed
without another round), or **NOT READY** (P1s listed; say whether they
share one cause, and whether refusing the case up front or cutting the
feature would remove them).

Do not edit files. Do not spawn Anthropic-model reviewers or subagents.
Do not run the full test suites; targeted `go test -run` is fine (leave
GOCACHE unset).
