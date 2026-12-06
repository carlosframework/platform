# Review brief: #1733 (response LRU keyed to the selected route), round 1 of 3, with its census

Repo carlos/platform, branch `path-maps-followups-1733`, commit 8d21292552c61dcfbe05c15feea20e4a92823be4.
Under review: the diff `origin/main...8d21292552c61dcfbe05c15feea20e4a92823be4`. Discussion #1733 describes the fault:
the response LRU keys on host and URL, so after an owner points a path
prefix from app A to app B, B's visitors got A's cached page (a gated A's
included, since the gate runs before the lookup and B has none).

The change: `CachedResponse.Served` carries the selected route's identity
(`servedIdentity`: host, account, app), stamped by the recorder from the
route the request was dispatched to; `Cache.GetForRoute` counts a hit only
when it equals the identity of the route the current request selected.
Also two comment fixes (#1722 P3).

## What to check

1. Does every production lookup use the request's selected route, and every
   store the producing route (including a response still in flight across a
   reload that remaps the prefix)? Any other path that serves from the LRU
   without the check (activator cache-before-wake, HEAD, Vary variants,
   assets, pages cache)?
2. Is host + account + app the right identity: can two different routes
   share it (an alias, a platform alias, a wildcard key, an HA or replica
   entry, a generation switch), or can one route's identity change while
   its cached pages stay valid (so the change merely costs hit rate)? Name
   any case where a stale page is still served, or a valid one is lost on
   every request.
3. Purge: does any purge path depend on the tag?
4. Tests: `TestCacheHitFollowsTheSelectedRoute` and the three seeded
   tests updated (`TestServeHTTPCacheHitNeverInvokesActivator`,
   `TestGenerationsOffCachesUntagged`, `TestGuardBeforeGateAndCache`).
5. The census card `docs/superpowers/notes/census-proposal-path-maps-followups-1733.md`
   and the record-write layer `internal/provision/path_maps_followups_1733_census_test.go`:
   a verdict for every unit and envelope, by the card's review question.

## Severity and output

P1 (unsafe, broken, test fails; blocks merge), P2 (fixed without another
round), P3 (follow-up). Findings with file:line evidence, then census
verdicts, then **READY**, **READY AFTER FIXES** or **NOT READY**, and
CENSUS APPROVED or CENSUS REJECTED (units). Do not edit files. Do not spawn
subagents. Targeted `go test -run` is fine (leave GOCACHE unset).
