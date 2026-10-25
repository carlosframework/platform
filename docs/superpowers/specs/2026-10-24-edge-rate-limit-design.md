# Edge rate limit: fair share under pressure, set per instance

**Date:** 2026-10-24 · **Status:** approved (Paul, 2026-10-24: "Go.") · **Requested
by:** Paul, from amadan carlos/platform#358 ("Can we take
carlos/platform#358 and make sure it's configurable per instance?").

**Builds on:** the password gate's route-property path
(`docs/superpowers/specs/2026-09-07-password-gate-design.md` §2), the edge's
trusted client address (`clientIP`, `internal/edge/analytics.go:76`), the
plan limits box hook (`internal/host/plans_pass.go`, `SetIdleFor`), and the
usage meter (`internal/edge/usagemeter.go`, `usage.EdgeRow`).

Facts below about current code were checked on origin/main 9ccf6b4f.

## 1. What this is for

One client should never be able to monopolise an app instance. A busy
instance should share its capacity fairly between the clients hitting it,
and an outright flood from one address should be turned away at the edge
before it reaches the instance or wakes it.

It is **not** a cap on legitimate traffic. A real on-sale rush, where
thousands of buyers each load a page and some assets, must reach the instance
at full speed. So must many customers behind one shared address: a school, an
office, a mobile carrier's NAT, a partner's server calling an API on behalf
of its users.

Why now (from #358): Tito is raising per-instance throughput on event pages
(about 46 req/s today, target 160–320). As the instance gets faster, the gap
between what one client can push and what the instance can serve is the
thing protecting everyone else on it. That protection belongs in the
platform, not in each app.

## 2. Decisions Paul made (2026-10-23/24, in conversation)

1. **Configurable per instance.** Each instance (each route host) carries its
   own settings. One setting per instance, not per route rule in general.
2. **Different limits for some paths, e.g. API requests.** An instance's
   settings may carry a few path-prefix exceptions (such as `/api/`) with
   their own numbers. The reason: integrations and scripts legitimately call
   an API harder than a person browses.
3. **Both kinds of paid tier.** The app owner sets per-instance numbers to
   match its own tiers (Tito moving a customer to its top tier). Where the
   platform runs a plan catalog (carloku.com), the account's plan also
   bounds what the owner can set. "Tito runs its own platform, so it is in
   full control": a self-hosted platform has no plan layer and the owner
   sets any value.
4. **Never penalise many customers behind one IP pre-emptively.** The
   per-client limit only bites when the instance is actually under
   pressure. When the instance is quiet, a shared address sends as much as
   it likes. Under pressure, the heaviest clients are shed first. A very
   high fixed ceiling sits underneath as a backstop against outright floods.
5. **Not keyed by API key or any other request header.** The edge cannot
   verify an app's credentials, and a client could rotate fake ones. The
   key is the client address only (from the decision in 4, and #358).

From #358 itself, unchanged: over the limit the edge answers `429` with
`Retry-After` itself; IPv6 is keyed by its /64; the client address is the
one the edge already trusts, never a header a client can set; rejections are
counted per host somewhere readable.

## 3. Goals, non-goals, anti-goals

**Goals**

- Fair sharing of a busy instance between client addresses.
- A backstop that stops a single-address flood whether or not the instance
  is busy.
- Per-instance settings, with path-prefix exceptions, written through a
  carlos verb and the console API, the way `carlos gate` writes the gate.
- An optional plan ceiling that only exists where a plan catalog is loaded.
- Per-host counts of what was refused, split by why.

**Non-goals (v1)**

- Distributed floods from many addresses. Fair share per address cannot stop
  them and this design does not try. That is DDoS mitigation.
- State shared between boxes. Each instance has one home box and every
  request for it ends on that box's edge (§5.1), so local state is complete.
- Queueing requests instead of refusing them.
- An app-wide default that instances inherit (§9, ruling 2).
- Keying by credential, cookie or session.

**Anti-goals: it fails if any of these happen, however well it works
otherwise**

- A shared address is refused while the instance it is calling is idle or
  comfortably within capacity (outside the backstop, which is set far above
  anything a shared address does in practice).
- A refused request wakes a sleeping instance or reaches it at all.
- A client can choose its own key by setting a header.
- A self-hosted platform needs a plan catalog, an AWS service or any
  carloku.com-specific piece to use it (provider-neutral core).
- Tito, or any app, ends up building its own capacity limiter because this
  one could not be configured to fit.

## 4. How it behaves

### 4.1 The client key

`clientIP(r)` (`internal/edge/analytics.go:76-91`) is already the trusted
address: the last `X-Forwarded-For` element only on a signed cross-box hop
(`hopVerified`), otherwise `RemoteAddr`'s host. Without a verified hop,
`clientIP` ignores forwarding headers whether or not they were stripped
(they are stripped only when a presented hop fails verification,
`homemap.go:1070`, `1095`). The key is that address, truncated to /64 for
IPv6, /32 for IPv4.

Edge-door callers (`door.go:124`, whose address is the box itself) are never
limited, **including after a forward to another box**. *My call (builder
check 4):* today the door identity lives only in the local request context
(`door.go:28`) and a forwarded door request arrives as an ordinary signed
hop carrying the sending box's address (`edge.go:1548`). The signed hop
therefore carries the door mark, so moving an instance between boxes never
changes whether its internal callers are limited.

### 4.2 Busy

The edge counts, per host, the requests it currently has outstanding to the
instance: forwarded and not yet answered, including requests waiting on a
wake. Nothing counts that per instance today. The activator counts in-flight
requests privately and only for hibernating routes (`activator.go:518-525`,
`1541`, `1704-1718`), always-on routes go straight to the proxy uncounted,
and the edge's backhaul counter is per destination box, not per instance
(`edge.go:2795`). So the edge needs its own per-host counter on the path to
both the activator and the proxy.

An instance is **busy** while that count is at or above its `busy_at`
setting.

*My call (builder check 2):* a request holds its slot until the instance
sends response headers, not until the body finishes. The count measures
work the instance is doing, not how fast a client downloads. A server-sent
event stream or a long download therefore releases its slot once it starts,
so idle streams cannot make a comfortable instance read as busy. Upgraded
connections (WebSocket) follow the same rule: judged when the handshake
arrives, released once the upgrade is answered.

### 4.3 Fair share (only while busy)

While the instance is busy, a new request from a client that already holds
`client_share` or more of the instance's in-flight slots is refused with
`429` and `Retry-After: 1`. Clients holding fewer slots go through.

The effect: the heaviest clients are refused first, and only while the
instance is actually struggling. A shared address with real users is
refused only if it is itself one of the clients crowding the instance at
that moment.

*My call:* fair share counts concurrent requests, not a request rate.
Concurrency is what the instance actually runs out of. It also catches slow
requests that a rate counter would wave through, and it needs no window or
clock to tune. If the builder finds a reason concurrency cannot express what
§2 asks for, raise it before switching to a rate.

### 4.4 Backstop (always)

Each client key has a token bucket per host: `rate` requests per second
sustained, `burst` on top. A request with no token is refused with `429`
and a `Retry-After` of the seconds until the next token, at least 1. This
applies whether or not the instance is busy, and it applies to requests for
a sleeping instance, which are refused without a wake.

The defaults are set high enough that only a flood reaches them (§4.6).

### 4.5 Path exceptions

An instance's settings may carry up to 8 path rules, each a prefix starting
with `/` and its own `client_share`, `rate` and `burst`. The longest
matching prefix wins; no match uses the instance's own values. `busy_at` is
instance-wide, since the instance has one capacity whichever path is
called.

A request is counted against its rule's bucket and share only, so heavy API
use does not use up a client's page-browsing allowance.

*My call:* prefixes match on the URL path before any rewriting, compared
byte for byte, case-sensitive. A prefix of `/api/` does not match `/api`.

### 4.6 Defaults

*My call, all to be checked by the builder against a benchmark of a real
instance before they ship:*

| Setting | Default | Reasoning |
| --- | --- | --- |
| `busy_at` | 64 in-flight | well above what a healthy instance holds at Tito's target (300 req/s × ~50 ms ≈ 15) |
| `client_share` | 16 in-flight | a browser opens at most ~6 connections per origin; 16 leaves room for a NAT with several heavy users |
| `rate` | 300 req/s | only a flood sustains this from one address |
| `burst` | 1,000 | a busy office loading a page with assets all at once |

### 4.7 Where in the edge

The check runs after the cache lookup, immediately before the request would
go to the activator or the proxy: `edge.go` around 1784-1807, and on the
upgrade path at 1721-1729, which skips the cache. So:

- Cache hits are never limited. They cost the instance nothing, and #358 is
  about protecting the instance.
- The password gate's own pages are never limited by this. The gate keeps
  its own login limiter (`internal/gate/limiter.go`).
- The refusal is inside the meter wrapper (1665-1686), so it is counted in
  usage and seen by analytics. It is not an edge error (those are ≥ 500).
- Nothing before that point wakes the instance (the gate comment at 1703 and
  the activator call sites at 1722 and 1784 confirm this).

A `429` from this limiter is never stored in the cache.

### 4.8 What the client sees

A `429` with `Retry-After`, `Cache-Control: no-store`, and a short plain-text
body. The body is user-facing copy and goes through copy review before it is
written. No HTML page: callers may be scripts.

## 5. Where the settings live and how they travel

### 5.1 Home box only

One edge runs per box, inside the agent (`internal/host/agent.go:926`). Each
instance host has one home box (`homemap.go:700-705`). Requests that land on
another box, through the region load balancer or cross-region DNS, are
forwarded once to the home box over a signed hop that carries the client
address (`edge.go:1526-1530`, `1561`; `homemap.go:1196-1232`). The sending
edge has no route row for the host (`edge.go:1660-1661`).

So the limiter runs on the home box's edge only, keyed by the hop-carried
address. Its state is in memory and is lost on restart, which is acceptable:
both the busy count and the buckets refill within seconds anyway.

**The sending edge's backhaul slots.** Before a forwarded request reaches
the home box, the sending edge admits it against a cap of 64 outstanding
requests per destination box, shared by every host and client
(`edge.go:2761`, `2781`, `2903`). One client landing on the wrong box can
fill those slots and push everyone else forwarded through it to `503`, while
the instance itself is quiet. *My call (builder check 1):* the sending edge
gets the same fair share over its backhaul slots. When the slots for a
destination box are at or above half full, a client key already holding 8
or more of them is refused with `429` and `Retry-After: 1`. These are fixed
box-level numbers, not per-instance settings, because the sending edge has
no route row to read them from.

**Fleet tunnels are the open case.** A fleet-tunnelled request passes the hub
edge and then the fleet box's edge, and on the fleet side `clientIP` is the
tunnel peer (the hub), not the client (`FromTunnel`;
`internal/tunnelclient/tunnelclient.go:291-293`). The builder must establish
which edge has both the route row and the real client address, and limit
there. If neither does, v1 does not limit fleet-tunnelled routes, and the
spec says so in the docs, rather than keying every client as the hub.

### 5.2 The path, copying the password gate

    carlos ratelimit (CLI) / console API
      → PATCH /api/cli/apps/{account}/{app}/instances/{host} on the instance record
        → reconcile converges it into a registry column
          → the edge reads it at reload and enforces it per request

- **Record:** a new `RateLimit` field on `provision.Record`
  (`internal/provision/provision.go:38`), JSON `rate_limit`, `omitempty`.
  Empty means platform defaults. Shape checked in `ValidateShape`.
- **Console door:** `handleAPIInstanceUpdate`
  (`internal/console/apiinstances.go:1939`) takes it as a pointer field, the
  way it takes `Gate`, with a way to clear back to defaults. Who may set it:
  whoever may set the gate today.
- **Registry:** a new `routes` column holding the canonical JSON, with the
  gate column's full treatment: migration, select and scan, a narrow
  `SetRateLimit` setter plus its remote-dispatch twin, `RouteFor` copying it
  at mint, the owned-converge arm calling the setter on a difference, and
  **inclusion in `Fingerprint()`** so the edge reloads within its 2 s watch
  (`edge.go:2315-2369`).
- **Census:** editing `handleAPIInstanceUpdate` changes its pinned digest in
  `internal/provision/plan9_b8_census_test.go`, and a new record field is a
  record-write change, so the branch carries the usual census overlay and
  #280 ruling request.

### 5.3 The plan ceiling (carloku.com only)

`plans.Limits` (`internal/plans/catalog.go:26-40`) gains optional ceilings
for `client_share`, `rate` and `burst`. Missing means no ceiling. They are
**not** pack-additive, and a `rate` or `burst` ceiling below the platform
default is refused when the catalog loads (§9, ruling 1).

- **At the console door:** a value above the account's effective ceiling is
  refused with a message naming the ceiling. The message is copy and goes
  through review.
- **On the box:** the edge clamps each value to the ceiling at the moment it
  applies it, through a hook backed by `planLimitsFor`, the same pattern as
  `SetIdleFor` (`internal/host/plans_pass.go:52-59`, `124-131`;
  `agent.go:502`). That covers a plan that drops after the value was set.
- **With no catalog** (`control/plans.json` absent, or
  `CARLOS_PLAN_LIMITS=off`), there is no ceiling, and the owner's values
  apply as written. This is the self-hosted case, and it must not change
  behaviour or cost more than one marker read per pass, which `plansPass`
  already pays.

`busy_at` has no plan ceiling: it decides when the instance's own capacity
is shared, not how much the box gives it.

*My call:* a system operator (#176) gets no override past a plan in v1. A
sponsored account already gets generous limits through `generous()`.

### 5.4 The verb

A carlos verb shows and sets an instance's settings, and clears them back to
defaults. Shape it after `carlos gate` (`gate_cli.go`, `apimode.go:3604`),
including the "console too old" mapping for a 400 "nothing to update".
Showing an instance's settings also shows the effective values after the
plan ceiling, so an owner can tell their number from the one being applied.

*Name:* `carlos ratelimit` is a suggestion. The verb name, its flags and its
help text are user-facing copy, so they go through copy review.

The console web UI's instance settings page gets the same fields, following
the gate's writer there (`internal/console/appsettings.go:982`).

## 6. Observability

- **Usage counters:** `usage.EdgeRow` gains `RateShed` (refused by fair
  share) and `RateCeiling` (refused by the backstop), additive and
  `omitempty`, drained per host per day with the rest of the edge row
  (`internal/usage/edge.go:15-34`). Two counters, because they mean
  different things: shedding is the design working under load, while
  backstop refusals on a real customer's address mean the defaults are
  wrong.
- **Log:** one throttled line per host and reason through `logThrottled`
  (`edge.go:1046`), naming the host, the reason and the client key, so an
  operator can tell when a real customer is being limited.
- **Where an owner reads it:** the verb from §5.4 shows the last day's two
  counts for the instance, read from the usage files the console already
  reads.

## 7. Rollout

The limiter ships behind a box setting, `off | observe | enforce`.

- `observe` evaluates every request and counts and logs what it would
  refuse, without refusing anything.
- The first release ships with `observe` as the default. Paul switches a
  platform to `enforce` after reading the counts, dev first and then
  flagship (the usual roll order).

This is a kill switch and a rollout mode. It is not where the numbers live:
those stay on the instance record, as #358 asked.

## 8. What's left to the builder

- Where exactly the per-host in-flight counter sits so it covers the
  activator path and the proxy path without double-counting a woken request.
- The limiter's data structure and its memory bound. It must survive an
  address-spraying client without unbounded growth, the way the gate's
  limiter prunes at 10,000 keys and the CLI limiter caps at 8,192.
  Evicting idle keys first is fine; evicting a key that holds slots is not.
- Whether `golang.org/x/time/rate` is worth adding or the repo's existing
  token buckets (`internal/gate/limiter.go`, `certsync.go:1943`) cover it.
  It is not in go.mod today.
- The fleet-tunnel case (§5.1).
- Benchmarking the defaults (§4.6) on a real instance.
- Tests through real wiring: a request travelling the actual `ServeHTTP`
  path, a backhauled request keyed by its hop address, a sleeping instance
  that is not woken by a refused request, and a converge that changes a
  setting and is enforced after the reload.

## 9. Paul's rulings on the builder check (2026-10-24)

Astra's builder check (`CODEX-FINDINGS-EDGE-RATE-LIMIT-builder-check.md`)
raised four questions and two corrections. The corrections and questions 1,
2 and 4 are settled above as my calls. Paul ruled on the other two ("Yes" to
both recommendations):

1. **A plan can never push the backstop below the platform default.** A
   catalog ceiling for `rate` or `burst` below the platform default is
   refused when the catalog loads, so a plan only limits how far an owner
   raises the numbers. This keeps decision 4 true on every plan.
2. **No app-wide default in v1.** Settings are per instance only. An app
   default that instances inherit can be added later as a layer between the
   platform default and the instance's own values, without changing anything
   in this design.
