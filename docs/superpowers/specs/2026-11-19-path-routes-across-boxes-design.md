# Path routes across boxes: a prefix whose target lives on another box


> **Amended 2026-12-06 (#1722, Paul's ruling):** forward (fleet) hosts are no
> longer filtered out of the local fold. At the hub, a forward host's prefix
> selects a same-box target (case 1). A forward row is still never a front
> or a target across boxes (`PathFront`, `PathTarget`).

Rev 5.5, 2026-11-21 (§7.2 cut by Paul during the build; §7.3 clarified; §5.7 HA identity under a front route only; §7.6 imports gate same-box prefixes only, Paul's ruling). Rev 5 approved by Paul 2026-11-19. Discussion #186. Builds on the path-routing design
(`2026-09-02-path-based-routing-design.md`, "the 09-02 design" below) and
changes none of its rulings except the one it was written to lift: §6's
"a prefix's target route must be homed on the same box as the hostname's
own route".

Revs 1 and 2 were written without a live session with Paul. Every decision
he did not make is marked **my call** and listed in §11. Paul's rulings on
2026-11-19 (in session, after round 2): go on rule 2's options for round 2's
two P1s; **region HA from day one** for hub tenants, which brings HA fronts
and targets into this design (§5.7).

**Review history.** Round 1 (Astra,
`docs/superpowers/reviews/ASTRA-FINDINGS-path-routes-across-boxes-R1.md`):
7 P1, 2 P2. Rev 2 answers all nine: P1-1 by publishing a route owner
(§5.1), P1-2 by exact targets (§5.3), P1-3, P1-4 and P1-5 by narrowing who
may select across boxes (§5.3, §7.5), P1-6 by dialling exactly the checked
box (§5.4), P1-7 in §7.2, P2-8 in §7.3, P2-9 in §6. Round 2
(`ASTRA-FINDINGS-path-routes-across-boxes-R2.md`): 8 of 9 resolved, 2 P1.
R2 P1-1 repeated R1 P1-2's fault family (sender and receiver agreeing on
what a target is), so rule 2 applied; Paul chose its third option, one
invariant enforced in one place: the shared `PathTarget` and `PathFront`
predicates (§5.1). R2 P1-2 (door authorization across re-resolution) is
cut: door calls never select across boxes (§7.4). Rev 3 also lifts rev 2's
HA exclusion on Paul's ruling (§5.7); round 1's P1-5 and P1-6 are answered
there rather than by exclusion. Round 3
(`ASTRA-FINDINGS-path-routes-across-boxes-R3.md`): all 11 earlier findings
resolved, 1 P1 in R1 P1-6's family (an old lease holder discovered after
the first hop). Rev 4 refuses that case up front with a pool readiness gate
(§5.4); Paul approved a fourth round. Round 4
(`ASTRA-FINDINGS-path-routes-across-boxes-R4.md`): 1 P1 in the same family
(the gate cannot see every box that may hold T's lease). Rule 2 applied;
Paul chose to **cut** the mixed-version machinery: no capability, no gate,
and an ordering rule instead (§8). Rev 5 removes `path-hops-1` everywhere.

## 1. Intent

A path route (`PUT /api/cli/apps/{account}/{app}/domains/{host}/paths`)
today reaches a target only when the target's route lives on the same box as
the hostname's own route. A prefix whose target lives elsewhere derives no
row anywhere and silently serves the hostname's own route. A path-routed
product is therefore one box big.

**What a user gets:** a subdirectory-routed product (`example.com/acme`
served by acme's own instance) that can grow past one box. Tenants can be
placed wherever the platform puts instances, including other regions.

**Who is asking:** Paul, for Seamus (an events CMS) and Patrix (a blogging
platform). Both are Rastrillo "hub" products: the user-models design
(pegamento `design-user-models`, §3C, §7.4, approved 2026-09-28) recommends
the hub, and §7.4 names this as platform request 2.

**When it switches on:** in the first release that carries it, with no
switch of its own (§8). Its first user is Rastrillo's
`rastrillo new --scaffold hub`; `provision.PublishPaths` already publishes
the map and the scaffold already checks that each prefix answers with the
tenant's `X-Carlos-Version`.

## 2. Goals, non-goals, anti-goals

Goals:

- A prefix on a hub's own hostname whose target is homed on any box of the
  deployment reaches the target, whichever box the request arrives on.
- The target sees exactly what it sees today on the same box: the original
  `Host`, the original path bytes (no stripping), and its own route's
  attribution (metering, version header, activator, purge tenancy).
- At most one hop between edges, as today.

Non-goals (each keeps today's behaviour: the prefix serves the host's own
route):

- **Front names other than the claim's own exact route.** Aliases, attached
  hostnames, platform aliases, wildcard catch-alls, regional names and
  forward (fleet) rows do not select a target on another box. They keep
  selecting same-box targets exactly as today.
- **Door calls across boxes** (§7.4).
- **A password gate on a target selected across boxes** (§7.3).
- No change to the wire, the write door, the cap, or the matcher (the
  two-spelling first-segment rule, 09-02 §6). No multi-segment prefixes, no
  per-prefix settings, no path-aware certs, DNS or placement.

Anti-goals (would be a failure even if requests got through):

- **A second hop.** The edge's "one hop, ever" rule is its structural loop
  guard (`backhaul`, `backhaulTo`). Nothing here relaxes it.
- **The tenant seeing a different request depending on placement.** Same box
  and cross box must be indistinguishable to the app: same `Host`, same
  cache key, same purge vocabulary.
- **Another tenant's traffic reaching a backend**, or a wildcard's map
  answering for a hostname another account owns exactly. The 09-02 account
  rule holds on every box, including boxes that cannot see either route.
- **A change in what a live map does during the roll that ships this.** Held
  by ordering, not by code (§8): the release rolls out fully before any map
  names a target on another box.

## 3. How it works today

1. **Derivation** (`internal/domains/aliases.go`, `ReconcileAliasesReport`).
   Every box reads every claim. A claim's `Paths` become `route_paths` rows
   only on the box whose registry holds the claim's host route, and only for
   targets that are a **local ready route** in the claim's account.
   Anything else is counted as unresolved and logged.
2. **Fold** (`Edge.Reload`, edge.go ~1440). Each row is attached to the host's
   entry in the live map as `up.paths[prefix] = target`. Aliases and
   catch-alls inherit their primary's map; platform aliases keep their own.
   Forward hosts, demo routes and demo-reserved targets are filtered out.
3. **Lookup** (`lookupUpstreamPath`). Host first (exact, then one-label
   wildcard); for a host with a map, first segment (raw and cleaned); a hit
   returns `m[target]` wholesale; any miss returns the host's own entry.
   Regional entries never select by path. After the lookup, the ownership
   block (`!e.servesExactly(host)` or an alias) checks whether another box's
   exact claim outranks the local answer.
4. **Elsewhere.** A request for `example.com/acme` that arrives on a box not
   homing `example.com` is a host miss and is backhauled, signed for
   `example.com`, to the host's home box, which then runs step 3. The home
   box cannot hop again.

So the fix cannot live on the host's home box alone: by the time a
non-home ingress box has backhauled the request there, its one hop is spent.
**The path has to be selected on the box the request arrives on.**

## 4. Approaches

**A. The ingress box selects; one hop to the selected route's box
(chosen).** Every box knows every path-routed host's map. The box a request
arrives on selects the target as the home box does today, then serves it
locally or makes its one hop straight to the box that serves the target.
The receiving box re-runs the same selection from `Host` and path and
serves the target.

**B. Two hops: ingress → host's home → target's box.** Rejected: it relaxes
"one hop, ever", the loop guard; doubles cross-box latency; makes the hub's
box a relay for every tenant's traffic.

**C. Rewrite `Host` to the target and backhaul as an ordinary hop** (the
literal reading of "keyed on the target host" in #186). Rejected: the
tenant would see a different `Host` across boxes than on the same box; the
response cache would key tenant pages under the target's hostname; the hub
session cookie (`__Host-`, user-models §6.3) and every absolute URL depend
on the front host. It still needs ingress-side selection, so it saves
nothing.

**D. Keep co-location and enforce it.** Rejected: it is the ceiling #186
asks to remove.

## 5. Design

### 5.1 Facts every box needs

**Path rows for every path-routed host, on every box.** `route_paths` keeps
its schema and its "wholly pass-owned" rule; what changes is which box
derives which rows:

- **The host gate.** If the claim's host is a local route, today's check
  stands. If not, the rows are still derived; the host's route owner is
  checked at request time (§5.3). The sidecar-suffix refusals stand.
- **The target gate.** Prefix validity and the sidecar-target refusal stand.
  A local target keeps today's account and readiness checks. A non-local
  target's row is derived and checked at request time (§5.3).
- **Writes are diffed.** The pass writes only rows that changed (today it
  upserts every desired row every pass); this matters once every box holds
  every map (§6).
- **The unresolved log** loses its "must be homed on the SAME box" advice;
  the edge logs the reasons it can tell apart (§5.6).
- The cap and its deterministic sorted truncation are unchanged, and now
  matter more: every box must truncate identically.

**A route owner and two eligibility marks in the edges file.** Each box's
edges file gains, on the row for an exact route it serves (never an alias or
`*.` row), four additive fields: `route_account`, `route_app` (the route's
own account and app), `path_front` and `path_target`. Today's `account`/`app` stay
exactly as they are: they are the **door's** owner, folded over every
route and path target under the name, and blank when those disagree, which
a hub with prefixes to other apps always does (round 1 P1-1). The new
fields answer a different question, "whose route is this exact name", and
are what §5.3 checks. `homeMap` exposes them only through the exact lookup
(`ExactHome`'s rule: no wildcard fallback).

**One rule, one place (round 2 P1-1; rule 2's third option).** Whether a
route may be a front or a target is decided by two predicates over
`registry.Route`, `PathFront(rt)` and `PathTarget(rt)`, defined once and
called by both sides:

- the edges-file writer publishes `path_front`/`path_target` as their
  answers for the row's route, and a sender reads only those marks;
- the edge's local checks (§5.3) call the same functions on the local entry's
  route, plus the entry-shape checks only a local map has (alias, platform
  alias, regional).

`PathTarget` is true for a ready route of kind `instance` or `static` that is
not a forward, demo or sidecar route. `PathFront` is true for a route of
kind `instance` or `static` that is not a forward, demo or sidecar route.
An import gate does not change either answer (§7.6).
Region HA does not change either answer (§5.7). A guard test walks every
route kind and every flag the registry carries (forward, demo, sidecar, HA,
replica, hibernating, static, service) and fails if the published mark and
the local predicate ever disagree, or if a new kind appears that neither
names. A missing mark reads as false, so an old publisher's routes are
never targets.

Every `ListPaths` reader must then be checked against rows whose host is not
local (**the builder's audit**, a required plan task):

| Reader | Today's assumption | Needed |
|---|---|---|
| `Edge.Reload` fold | rows' hosts are in `m` | rows whose host is not in `m` go to the remote map (§5.2), not dropped |
| `servedOwners` (`internal/host/edgesfile.go`) | skips hosts it does not serve | unchanged; the door owner is untouched (§7.4) |
| `assetpolicy` `pathHosts` | marks local path hosts | harmless superset; confirm |
| `apiroutes` (`carlos routes`) | rows hang under listed hosts | rows only under hosts the listing has; no orphan rows |
| `Fingerprint` | hashes all rows | unchanged; must still move on every row change |
| purge ownership (`purgeOwns`, `ownsHost`) | front host in `m` | §7.2 |
| edges-file writer | — | publishes `route_account`, `route_app`, `path_front`, `path_target` from the shared predicates |

**My call:** one table, not a second "remote paths" table. The rows are the
same fact (a claim's prefix map); the reader decides what locality means.

### 5.2 The live map: a remote map beside `m`

`Reload` builds, from rows whose host has no entry in `m`, a
`remotePaths map[host]remoteMap` (prefix → target, plus the claim's account
and app from the row) in the same snapshot as `m`, so one `current()` read
sees both. The same filters as the local fold apply: no forward hosts,
demo-reserved hosts and targets dropped (`filterDemoRoutes`' rules), and no
map for any name the regional table holds on this box. Aliases and
catch-alls get **no** remote map: only a claim's own host is keyed.

Rows whose host **is** in `m` fold into `up.paths` exactly as today, with one
change: a row whose target is not in `m` is kept, so the host's own box can
send that prefix to a remote target (§5.3, case 2).

### 5.3 Selection

The result of selecting is one of:

- **local**: an upstream on this box (today's outcomes);
- **remote**: "this request belongs to route T, on box B" (new);
- **none**: a host miss with no path selection (today's backhaul to the
  host's home, unchanged).

The matcher (both spellings, cleaned wins, one segment, one hop of
indirection) is one function, shared by the local and remote maps.

**Who may select across boxes.** A remote selection, or a local selection
of a target for a front host this box does not serve, is allowed only when
the request's `Host` is a **front route** and the request is not a door call
(§7.4). A front route is the exact name of a route, matched exactly (never
through a wildcard key), whose route satisfies `PathFront`. On the host's
own box that is the exact entry with `!up.alias && !up.platformAlias &&
up.regional == regionalNone && PathFront(up.route)`; off it, the home map's
exact row for `Host` with `path_front` set and `route_account`/`route_app`
equal to the row's claim account and app. Any other front name keeps
today's selection: same-box targets only, and the ownership block after the
lookup runs exactly as today (round 1 P1-3, P1-4).

**What may be selected across boxes.** A **target route**: the exact name of
a route, resolved through the home map's exact lookup only (never
`Owner`'s wildcard fallback), with `path_target` set and `route_account`
equal to the row's account. Locally, `m[T]` must be a route's own entry (not an
alias, platform alias or regional entry) whose route satisfies
`PathTarget`. Both sides run the same predicate, so sender and receiver
agree on what a target is (round 1 P1-2, round 2 P1-1).

Cases, on the box the request arrives on, for a front route:

1. **The host is local, a prefix hits, the target is local.** Today's
   answer, unchanged.
2. **The host is local, a prefix hits, the target is not local.** If the
   target rule above holds, **remote**. Otherwise the host's own route, as
   today, and a log (§5.6).
3. **The host is not local and has a remote map.** The front route check
   above, against the home map. If it fails, ignore the remote map: backhaul
   to the host's home, as today. If it holds, match the path:
   - prefix misses → backhaul to the host's home, as today;
   - prefix hits, target local and a target route → serve it here;
   - prefix hits, target remote and the target rule holds → **remote**;
   - otherwise → backhaul to the host's home, as today.
4. **The host is not local and has no remote map.** Today's answer.

The account checks are the ones that matter most: no box may send a prefix
to a route in another account, whichever box it is and whatever it can see
locally.

**My call:** checks at request time against the home map, not at reload.
The home map refreshes on its own 30-second cycle; checking at request time
judges a moved or re-owned route against the freshest view, at the cost of
two map reads on a request for a remote path-routed front route.

### 5.4 The hop, and the box that receives it

A remote selection makes a signed backhaul through `hopTo`, with:

- **`Host` unchanged and the MAC over the request's `Host`**, as every hop is
  signed today (`signHop(key, host, now)`). SNI is the request's host; every
  edge serves every cert (`certsync`'s mirror).
- **Dialled as a backhaul for T.** The hop is an ordinary backhaul for the
  target in every respect but its wire `Host` and MAC: the first box is the
  home map's exact serving box for T, and the holder cache, suspect-box
  alternatives, the holder follow and the handover follow
  (`backhaulTarget`, `backhaulAttempt`) all run keyed on T with T's
  backhaul owner, under the existing two-attempt cap. §5.7 says why that is
  right for an HA target.
- **No capability check** (Paul, 2026-11-19, rule 2's cut after rounds 3
  and 4). A failed dial answers what a failed backhaul answers today (502);
  a holder refusal that is not followed answers as today (503); nothing
  falls back to the host's route after bytes have been sent. An old box
  receiving a path-selected hop answers `staleHopRefusal` (503). That is
  the cost of the cut, bounded by §8's ordering.

**No new hop header.** The receiving box runs the same selection itself,
from `Host` and path, against its own maps and home map, and on a verified
hop accepts only a **local** answer:

- local answer → serve it (the target's entry wholesale, as on the same box);
- remote or none → `staleHopRefusal` (503, `Retry-After: 2`), never onward.

Both boxes derive the same rows from the same claims within one fast-converge
tick and read the same edges files, so they agree outside a few seconds
after a republish. **My call:** re-resolution over a signed "selected
target" header: no new hop vocabulary, "a hop is a request for `Host`"
stays true, and the receiving box's own tenancy view is the last word.

**The host's home box receiving a hop that selects a remote target.** This
happens when the sender did not select the prefix: a sender a tick behind
after a republish. The home box cannot hop again. It serves the **host's
own route**, exactly today's answer, and logs. **My call**, over a 503: the
window is the same few seconds a republish has today.

### 5.5 ServeHTTP placement

Selection stays in `selectUpstream`. A remote selection is answered on the
miss arm's side, before the far asset catch, so a request that belongs to a
target is never answered from the host's declared assets. Every arm above
the lookup (`acceptHop`, the regional gate) is unchanged.

**The ownership block.** It runs unchanged for every selection except one:
case 3's "target local, served here", where this box does not serve the
front name at all. That upstream carries a mark naming the front route it
was checked against (host, route account and app, the home map row's stamp
and incarnation), not a bare "path selected" flag. The block skips only
when the mark names the request's own `Host` and the home map still
resolves that `Host` exactly to the same row. A wildcard or alias match
never carries the mark, so the block's exact-name precedence check runs as
today (round 1 P1-4).

**HA dispatch** runs on the selected route, not the request's `Host`
(§5.7).

Downstream of selection, nothing changes: the target's entry carries
metering, the version header, the activator, admission, rate limits and the
response cache. The cache keys on the requested host (09-02 §6), and the
target's entries live on the box that served them. The page cache's
exclusion of path-routed hosts (`pagecache.go`) must hold for case 3 too.

### 5.6 What the operator sees

- The reconcile log keeps its per-host "names no local ready route" count,
  reworded so it no longer tells anyone to co-locate.
- The edge logs, throttled per host, when a front route's prefix names a
  target that is not a target route anywhere or is in another account; and
  when a front name is not a front
  route (alias, wildcard, forward) but its map names a remote target. These are the "it still falls through" reasons an operator can
  act on.
- **My call:** no new CLI surface in this slice. `carlos domains paths`
  already lists the map; the hub scaffold's version check is the end-to-end
  test of reachability.

### 5.7 Region HA (Paul, 2026-11-19: HA from day one)

Hub tenants are region-HA from day one, and the hub may be too, so HA fronts
and HA targets are in. The rule that makes them safe is one split, applied
everywhere a request is dispatched:

- **The front name** (the request's `Host`, H) is used for: the front-route
  authority check (§5.3), the HTTP `Host` the app receives, the hop MAC and
  SNI, the response cache key, and the purge host.
- **The selected route** (T when a prefix selects, H otherwise) is used for
  everything route-shaped: `routeHAIngress`, `frontForwardHA`, `moveGate`
  and handover, admission, the activator, the holder cache and backhaul
  owner, and the capability check.

Concretely:

1. **A front route's prefix selects T on any box.** H's HA dispatch does not run for this
   request; T's does, exactly as it would for a request whose `Host` were T.
   Today `routeHAIngress` resolves HA metadata from the request's `Host` and
   compares it with the local upstream (`haingress.go`), which is round 1
   P1-5; it and `frontForwardHA` take the selected route instead of
   re-deriving it from `Host`.
2. **No prefix selects, or H is not a front route.** H's HA dispatch runs
   exactly as today. A front that is not a front route (§5.3: a catch-all,
   an attached alias inheriting a prefix map) keeps H's identity even when
   its prefix selects a same-box T, because HA dispatch runs before the
   ownership block, which may send H to another account's exact owner
   (whole-branch review R1 P1-2).
3. **Every hop a path-selected request makes** (the cross-box hop of §5.4,
   an HA front forward to T's lease holder, a holder or handover follow)
   carries wire `Host` H and is keyed on T on the sending side. The
   receiving box re-resolves (H, path) to T (§5.4) and then runs T's HA
   dispatch as for a hop to T: if it is not T's holder it answers the same
   503 with a holder hint, or the same handover answer, that it gives a
   hop for T today, and the sender follows under the two-attempt cap. It
   never forwards.
4. **An HA front H on a box that is not H's lease holder**, when no prefix
   selects: unchanged, H's own front forward. When a prefix selects a
   target that is local here: served here (case 1 or case 3), and T's HA
   dispatch decides as above.

Region HA's own invariants (one holder serves, the two-attempt cap, no
third hop, handover only on a marked first attempt) are untouched: this
design only changes which route's identity they are evaluated against.

**Rule 4 check for this section:** no region-HA design is in flight on an
unmerged branch (the open region-HA branches are build branches of merged
specs). If one starts before this merges, this section waits for it.

## 6. Latency and cost

- **Republishing a map:** about five seconds (09-02 §7), now on every box.
- **A brand-new target on another box** (a tenant just created): reachable
  from other boxes once its box republishes its edges file (seconds) and the
  sender's home map polls it (`homeMapInterval`, 30 s). Up to about 35
  seconds, during which the prefix serves the host's own route, the same
  delay any new hostname has today on a box that does not home it. The
  Rastrillo hub scaffold's step 6 version poll must allow at least a minute
  before marking a tenant `failed`.
- **Cost on every box (round 1 P2-9).** Every box now holds every map, so
  the fast-converge pass, `Fingerprint` (every 2 s) and `Reload` scale with
  the deployment's total prefixes, not one host's. The plan's first task
  measures all three at 1, 5 and 10 hosts of 10,000 prefixes. Budget: at 10
  capped hosts, the pass's path section, one `Fingerprint` and one `Reload`
  each stay under 100 ms on a dev box, and an unchanged republish writes no
  rows. Over budget, the builder brings it back under (diffed writes,
  hashing the path section from a per-claim digest) before anything else
  lands; if that cannot be done, it stops and reports with the numbers.

## 7. What changes for adjacent features

### 7.1 Regional names (#447)

Unchanged. A regional entry never selects by path; no remote map is built
for a name the regional table holds on the box; a regional name is never a
front route or a target route. A cross-box target may be in another region:
that hop is an ordinary cross-region backhaul.

### 7.2 Purge and the response cache (Paul, 2026-11-20)

Rev 5 let a target box cache the target's pages under the front host and let
the target purge them there. Building it (Task 10, Astra task rounds 1 and 2)
found one fault family twice: a front shadowed on the target box by a local
catch-all shares one cache namespace between two tenancies, and keeping
"what may be cached" equal to "what may be purged" across routing changes
needs host-level fencing in the cache path. Rule 2 applied and Paul chose to
cut it:

- **A request served by a case 3 local target (the front is not served on
  this box) never uses the response cache**: no lookup and no store. The page
  cache already excludes it (§5.5). Nothing is cached under the front on the
  target's box, so there is nothing to purge there, and no catch-all can
  serve or drop a tenant's page under the front.
- **Purge is unchanged from today.** A target's `Carlos-Purge-Host: <front>`
  on a box that does not serve the front is skipped, as before.
- **Same-box path routes keep caching**, exactly as today (case 1).

Cost: cacheable pages of a tenant reached across boxes always reach the app,
so a hibernating tenant wakes for them. Restoring it is a separate change
(owner-tagged cache entries).

### 7.3 The password gate (round 1 P2-8)

A login POST is re-resolved by its `next` path, but arrives at the front
route's box, so a cross-box target cannot be reached without reading the
body before the hop. **Out of scope** (**my call**). The login handling
keeps the matched prefix and its **intended** target separately from the
serving fallback: when `next` matches a prefix whose target is a target route
served on another box and the front is a front route that would select it
there (whether or not this request did: a hop, a tick-behind map), or is a
case 3 target served here for a
front this box does not serve, the POST is refused with a sentence, before
any password hash is chosen or any cookie issued. It is never judged by the
front route's gate. A prefix whose target is not a target route anywhere
(missing, another account's, an attached alias) keeps today's behaviour: the
front serves that page, so the front's gate judges its login. Door callers
keep today's behaviour (they never cross boxes). Clarified during the build
(Task 11 review, 2026-11-21). Hub tenants
authenticate with the hub session (user-models §6.3), so the hub model does
not need the gate.

### 7.4 Door callers (round 2 P1-2: cut)

A hop carries only a signed "this was a door call" bit, not which app made
it, so a receiving box that re-resolves to a different app could serve it
under the caller's exemption. Rather than carry caller identity across the
hop, door calls do not select across boxes in this slice (**Paul's go on
the cut**):

- a door call never takes a **remote** selection, and never takes case 3's
  "target local, front not local" answer: it goes down today's door branch
  (`Owner(host)` against the door's app, then a backhaul to the host's home);
- a received hop carrying the verified door mark (`hopDoorFrom`) never
  takes an answer from the **remote map**; it is served from this box's
  local map only, as today, or refused;
- same-box selection for a door caller is unchanged.

A tenant calls the hub on the hub's own hostname, and itself on its own.

### 7.5 Fleets

A target that is a fleet forward row is not a target route (`PathTarget`),
so it keeps today's behaviour everywhere.

### 7.6 Imports (Paul, 2026-11-21)

A front's import gate (seeded-instances spec §5.4) covers its own route and
its same-box prefixes (case 1), exactly as on main
(`TestImportGateCoversPathRoutes`). A prefix whose target is a tenant app on
another box (cases 2 and 3) is a separate app: it keeps serving, from every
box, while the front imports. After commit everything routes as normal.

Paul withdrew an earlier design that refused the state instead (no import
begins while the front's claim crosses boxes; no cross-box prefix is added
while one is open; and `PathFront` false for a gated front). Three review
rounds found each version bypassable: a box that has not refreshed keeps
the front's old mark, and the console's check and write race. Extending the
gate across boxes reliably needs a cross-box acknowledgement protocol, which
this design does not build.

## 8. Rollout: ordering instead of a capability

No feature switch (**my call**): publishing a map that names a remote target
is the opt-in, and the scaffold that does so has not shipped.

No capability and no mixed-version gate (**Paul, 2026-11-19**, rule 2's cut
after rounds 3 and 4 found the gate could not see every box that may hold
an HA target's lease). Mixed versions only matter on the one roll that
introduces this feature; every later release already carries it. So the
safety is an ordering rule:

1. Before the roll, list path maps on dev and flagship
   (`carlos domains paths` per path-routed host) and confirm none names a
   target homed on another box. If one does, record it and tell Paul; the
   roll waits for his go.
2. The release rolls to every box of the deployment.
3. Only then may anything publish a map with a cross-box target: the
   Rastrillo hub scaffold ships after the roll completes on that
   deployment, and its docs say so.

Until step 2 completes, an old box publishes no route-owner or eligibility
fields, so no new sender treats its routes as front or target routes:
`path_front`/`path_target` read as false when absent (§5.1). The residual
case is a new sender dialling a new box whose HA holder is still old; it
cannot arise while step 1's check holds, because no map names a cross-box
target until step 3.

**A box left on an old version afterwards** (a pinned or forgotten box) can
answer a path-selected hop for an HA target with a 503. Accepted with the
cut.

**Behaviour change on release:** any live map that already names a target on
another box starts reaching that target. Before the roll, list path maps on
dev and flagship and confirm nobody relies on today's fall-through. None is
expected: `ti.to` is not behind the edge and the hub scaffold has not
shipped.

## 9. Tests the plan must carry

- The cost measurement and budget of §6, first.
- Derivation: rows for a non-local host and non-local targets on every box;
  cross-account local targets still refused; identical sorted truncation;
  an unchanged republish writes nothing.
- Edges file: route-owner and eligibility fields on exact route rows only;
  the door owner unchanged for a mixed host (the existing mixed-owner test
  stays green).
- **The guard test of §5.1**: for every route kind and flag, the published
  `path_front`/`path_target` and the local predicates agree; a forward row
  is never a target on either side.
- Selection: all four cases of §5.3, each with each check failing; a
  wildcard-only owner of the target never selects; an alias, a catch-all
  and a forward front never select remotely.
- Door: a door call never selects remotely or via case 3; a door-marked hop
  never takes a remote-map answer, including when sender and receiver maps
  differ.
- HA (§5.7): an HA target reached from the front's box, from a third box and
  from a non-holder pool box; holder follow and handover follow keyed on T
  with wire `Host` H; an HA front whose prefix selects a target never runs
  H's front forward; an HA front with no prefix hit behaves as today.
- An old publisher: a route with no `path_front`/`path_target` fields is
  never a front or target route.
- **Tenancy:** a remote map whose target's route owner is another account
  never selects it, on the host's box and off it; a local wildcard's map
  never answers for another account's exact hostname on another box (the
  ownership block still refuses).
- One hop: a verified hop never leaves the receiving box; the dial goes to
  T's serving box, or a holder or handover box the follow names.
- The home box receiving a hop that selects a remote target serves the
  host's route.
- Two edges and a shared fake store: a request on the hub's box and one on
  the tenant's box both get the tenant's version header with the front
  `Host`; a removed prefix stops selecting within one fold.
- Purge eviction and refusal as in §7.2; gate refusal as in §7.3.
- **Witness on dev** (rule 6): a hub on one dev box, a tenant on another,
  `curl https://<hub>/<slug>/api/version` from outside answers with the
  tenant's version, through either box's ingress.

## 10. What is left to the builder

- The snapshot type for the remote map and the front-route mark (§5.5).
- How the shared matcher returns the selected target without changing what
  `TestSelectUpstreamIsTheOnlySite` holds.
- The copy for the gate refusal in §7.3 goes through copy review.

## 11. Calls I made (for Paul to confirm or overturn)

1. Approach A: the ingress box selects, one hop, receiver re-resolves (§4).
2. Only a claim's own exact route selects across boxes; aliases,
   catch-alls, regional and forward names keep same-box behaviour (§5.3).
3. One `route_paths` table derived on every box; four additive edges-file
   fields, the route owner and two eligibility marks (§5.1). Targets are
   `instance` or `static` routes.
4. Ownership and account checks at request time against the home map (§5.3).
5. No new hop header; the receiving box re-runs selection (§5.4).
6. The host's home box, receiving a hop that selects a remote target, serves
   the host's own route rather than 503 (§5.4).
7. No new CLI surface (§5.6).
8. A hub's whole-host purge stops reaching tenants on other boxes (§7.2).
9. Password-gated targets under a cross-box prefix are refused (§7.3).
10. No feature switch (§8). (No capability gate: Paul's cut, not my call.)
11. Region HA: the front name carries authority, `Host`, MAC, cache key
    and purge host; the selected route carries every HA decision (§5.7).

## 12. Questions for Paul

None open. Making region HA the default for every instance (Paul,
2026-11-19: "the new default across the board") is a platform decision of
its own, outside this design; this design only stops excluding HA.
