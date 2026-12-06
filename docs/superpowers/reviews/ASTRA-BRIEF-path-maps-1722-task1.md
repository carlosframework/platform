# Review brief: #1722 Task 1 (the hub applies a forward host's path map), round 1 of 3

Repo carlos/platform, branch `path-maps-1722`, commit ac545bffcafd2203f7850d92750b8585f21e202a.
Under review: the diff `8436a83d8..ac545bffc` (Task 1 of
`docs/superpowers/plans/2026-12-06-path-maps-1722.md`).
Authorities, merged on main: `docs/superpowers/specs/2026-10-29-fleet-public-routes-design.md`,
`docs/superpowers/specs/2026-11-19-path-routes-across-boxes-design.md`,
`docs/superpowers/specs/2026-09-02-path-based-routing-design.md`.

You are an independent reviewer. Read the plan's Task 1, then the diff, then
the code it touches, and check every claim against that code.

## Fixed: do not re-argue

- Paul's ruling, 2026-12-06 (#1722): the hub applies a forward (fleet) host's
  path map to hub-local targets. This deliberately lifts the fleet public
  routes spec's non-goal (§2, §4.4, §4.8). Report only mechanisms that fail
  to honour the rule in the plan's Task 1.
- A forward row stays ineligible as a cross-box front or target
  (`registry.PathFront`/`PathTarget` unchanged).
- The passkey approval and the CLI writer are other tasks.

## What to check

1. Tenancy: can a forward host's prefix now select a route of another
   account, an attached alias, a demo, a sidecar, a regional entry, or a
   route the fleet arm refused, at the hub? (`pathMatch` case 1 guard,
   `filterDemoRoutes`, `refusedHosts`, `FleetArmVerdict` ordering in
   `Edge.Reload`.)
2. Login POST (`internal/edge/edge.go`, `loginPost` block,
   `loginPassesThrough`, `loginMayPassThrough`): with a map, is the body
   always handed to the fleet whole (length, type, bytes) when `next` stays
   on the forward row? Is a forward host with no map byte-for-byte
   unchanged? Can a password meant for the fleet's gate be judged, logged or
   leaked at the hub, or one meant for a hub target reach the fleet?
3. Everything downstream of selection that branches on
   `up.route.IsForward()` or `viaTunnel` (cache, asset catch, metering,
   activator, region HA `frontForwardHA`, purge `pathRoutesTo` and
   `purgeOwns`, door scope `doorOwnsRoute`, import gate, edge rules): is
   each right when a forward host's request selected a hub-local target, and
   when it did not?
4. Edges file owners (`internal/host/edgesfile.go`, `servedOwners`): does
   counting forward hosts' rows publish an owner that matches what the edge
   now serves, for the host and its aliases? Any reader of the published
   owner (door callers, `carlos routes`, `assetpolicy`) that assumed a
   forward host is single-owner?
5. Fleet boxes: anything on a fleet box that changes because the hub now
   selects some paths? (It should see fewer requests, never different ones.)
6. Tests: would `TestForwardHostPathMap`, `TestForwardLoginBodyReachesTheFleetEdge`
   and `TestEdgesFileForwardHostOwnerCountsItsPathRows` catch a broken
   implementation? Missing cases?

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the problem, the evidence (file:line,
verified), the failure scenario, a concrete fix and the invariant or trust
boundary it breaks. End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites; targeted `go test -run` on
`./internal/edge/` or `./internal/host/` is fine (leave GOCACHE unset).
