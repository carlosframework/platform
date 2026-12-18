# One-platform P15: door traffic and the edge's shared caches

The rule (Paul, 2026-12-17): door-originated traffic never reads or
populates any shared edge cache. That covers the response LRU, the page
cache, the asset catch (local, far, and the home side of a far fill) and
the image variants and sources.

## Why

Tito's router sends a root-domain page for `go.tito.io/<slug>` to the edge
door as `Host: <slug>.go.tito.io`, `GET /<slug>`. That is the same cache key
as the account's own public `/<slug>` page. If they shared an entry, the
account's themed page could be served on the root origin, or the root
render could be served to the account's public visitors.

## How the edge knows

`doorOriginated` in `internal/edge/edge.go` answers for every cache. A
request counts as door traffic when any of these is true:

- it came through this edge's door;
- a verified hop vouched that it came through another edge's door;
- it arrived carrying `X-Carlos-Cache-Bypass` or `X-Carlos-Hop-Door`, in
  any value, signed or not.

Every edge that hands a request on (a tunnel, a link, a replica forward or
a backhaul) sets `X-Carlos-Cache-Bypass` for door traffic. The receiving
edge deletes the header. A `carlos share` deletes it before its app. The
mark only keeps the request out of the caches; it grants nothing else.

`TestEverySharedCacheAsksDoorOriginated` lists every cache read and fill
site in `internal/edge`, together with the function that refuses door
traffic before it.

## Rollout: upgrade every edge before the door serves root-domain pages

An edge older than this change ignores `X-Carlos-Cache-Bypass`. If such an
edge receives a door call through a tunnel, or through a backhaul whose
signature it cannot verify, it treats the call as ordinary traffic and its
caches can serve or store the call's page.

So the guarantee holds only once every edge, on every box that can receive
forwarded traffic, runs this release. This is a precondition of Tito U3's
"Before the edge door is turned on" gate: no door may send root-domain pages
until every edge runs this release or later.

## Image requests through the door

An armed serving edge answers an eligible door `GET` or `HEAD` resize
request (`/.carlos/img/...`) with a no-store 404, as it already does for a
held-stream request. Every image variant and source lives in the shared
store, and the image prefix never reaches the app, so the edge has no other
way to answer it. Everything else behaves as before: an unarmed edge, a
tunnel or forward route at the sending edge, a pinned (linked) request,
and any other method. No titogo page uses `/.carlos/img/` today, so this
only limits a future feature. Root-domain pages should link images on the
account's own host.

## Held-stream requests

A held-stream request (`carlos_hold=1`) still never uses a shared cache on
any edge. One thing changed: a hub that strips the marker before it sends
the request down a tunnel now also sends the bypass mark. So the receiving
edge skips its caches for that request, which is what held-stream spec
§3.8 asks for.

## Follow-up tests

- A held-stream request whose marker the hub stripped before a tunnel: the
  receiving edge skips its caches because of the bypass mark.
