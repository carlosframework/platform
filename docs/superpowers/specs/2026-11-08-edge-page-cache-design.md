# Edge page cache: design

Status: rev 4, APPROVED by Paul 2026-11-08 ("Yes go ahead"), without a fourth review round. Branch `design-edge-page-cache`.
Builds on the edge asset cache (`2026-10-24-edge-asset-cache-design.md`,
merged and armed on dev and flagship) and on today's `Carlos-Purge`
channel (`internal/edge/purge_header.go`, `internal/edge/purge.go`).
Review history is in §16. Marks like **(astra R1-3)** point at the finding
a passage answers.

## 1. Why

Many apps build pages from data, the way WordPress does: posts in a
database, and a homepage, post pages, archives, tags and feeds drawn from
them. Those pages are effectively static until an author publishes,
edits or approves a comment. Today every visit renders the page again, a
sleeping app wakes for it, and a reader far from the app's home box waits
for the round trip.

This feature lets an app say, on a response, "keep this page at the edge
until I tell you it changed." The edge keeps it on disk, on the home box
and on far boxes near readers, and serves it without waking the app. When
content changes, the app clears one page, a list of pages, or all of its
pages, and every edge stops serving the old copy within a few seconds.

**Who is asking and when it switches on (AGENTS.md stopping rule 5).**
Paul, for Patrix (`amadan.net/patrix/patrix`), a WordPress-style blog app
built on Rastrillo whose public pages have no caching today. It switches
on with slice 1 on dev, and Patrix sends the header in the same week.
Later, an events app that uses today's 120-second `Carlos-Purge` caching
could switch to this and drop its own workarounds (§13).

**Paul's words that fix the shape:**
- "pass a header that caches a page at the edge until it updates"
- "Definitely don't want stale cached content to hang around."
- "the app implementer or agent would probably want the option of
  clearing one or all pages"
- On how fast a clear must reach a far reader: "Ideally low seconds if
  not instant."

**Words used here.** An *instance* is one deployed copy of an app, with
its own record, route and hosts (what `carlos assets purge --app` walks
over). The *home* is the box whose route table serves the instance
directly. Clear state, leases and switches are all per instance
**(astra R1 builder Q3)**.

## 2. What exists today

Facts the design leans on. File references are to `main` at 06bb3f7e.

- **The shared response cache** is one in-memory LRU per agent process
  (`internal/edge/cache.go`). It holds 4096 entries of up to 1 MiB each,
  and every lifetime is cut to `DefaultCacheMaxTTL`, 5 minutes
  (`edge.go:82-88`). Five minutes is there because a purge only reaches
  the box that saw it, so a lost purge must heal itself quickly.
  - **What it stores:** a response that is 2xx with a positive
    `s-maxage` or `max-age`, has no `Set-Cookie`, and does not vary on
    `Cookie` or `*` (`maybeStore`, `edge.go:2879-2970`).
  - **What it doesn't check:** the request's own `Cookie` header. It
    allows a request with `Authorization` when the response says
    `public`.
  - **Where the lookup sits:** after the password gate
    (`edge.go:2498-2505`) and the plan throttle, and before the rate
    limit and the activator (`edge.go:2673-2690`). A hit never wakes the
    app.
  - **Far edges** never use it: they backhaul before reaching it.
- **The purge channel.**
  - **Header.** The app sends `Carlos-Purge: <targets>` on any response:
    - `*` clears the host;
    - a path clears every query under it;
    - `path?query` clears one URL.
    `Carlos-Purge-Host` redirects the targets to other hosts of the same
    app and account. The limits are 64 targets, 8 KiB and 32 hosts; over
    the target or byte limit, the purge falls back to whole hosts.
  - **Control socket.** `POST /purge` on `CARLOS_CONTROL_SOCKET` with
    `{"path","query"}`. It exists only for exec-backed instances; a
    unit-backed (DynamicUser) instance has no socket (`purge.go:115-125`).
  - **Reach.** Both channels act on the local LRU only. Nothing forwards
    a purge to another box.
  - **A known race.** A response in flight while a purge runs can
    resurrect what the purge removed (`purge_header.go:266`).
- **The edge asset cache** keeps immutable, declared-prefix, non-HTML
  responses in a disk store (`internal/assetcache`). The store has a
  budget, a per-app share, eviction, reserved fills, and a gzip copy written with
  each entry.
  - **Fills.** Far edges catch a declared path and ask the home for it
    with a signed fill (`X-Carlos-Asset-Fill`, HMAC under the mesh key).
    They store only what the home acknowledges. The acknowledgement
    MACs the original assertion (`assetfill.go:120`).
  - **Which hosts may serve.** The home decides with one predicate,
    `assetPolicy.decide` (`internal/host/assetpolicy.go:291-320`). It
    refuses:
    - a row that isn't ready, or is a sidecar;
    - the record's opt-out;
    - a password gate or an import gate;
    - hostnames with path rows;
    - a throttled or lapsed account.
  - **Purge.** A per-instance generation in the key, written to the
    record. It reaches far edges through the 30-second home-map poll,
    "within a minute" (`homemap.go:124`, asset spec §6).
  - **HTML is refused** (`assetadmit.go:95`).
- **Box-to-box push exists once:** probe-burst notices,
  `POST /.carlos/burst-notice`, sealed with AES-GCM under an HKDF of the
  mesh key. Each one is receiver-bound and replay-checked, with bounded
  reads and acceptance limits (`burst_notice.go:444-520`). Everything
  else between boxes is pulled from the bucket.
- **Several boxes can serve one app.**
  - **Region HA.** A request that reaches a non-holder is forwarded to
    the holder before the cache, except for verified hops, door calls
    and tunnel deliveries (`forwardha.go:175-180`). A hibernating
    holder releases its serving lease (`activator.go:5253`).
  - **Stateless replicas and managed fleets** use forward rows, which
    the hub never caches (`edge.go:2663-2675`).

## 3. Goals, non-goals, anti-goals

**Goals**
- G1. An app opts a response in with one response header. Nothing else
  is needed to start.
- G2. A cached page lasts as long as the app's `Cache-Control` says, up
  to a year. No 5-minute ceiling for opted-in pages.
- G3. Clear one page, a list of pages, one host, or every host of the
  instance, from a response header, from the control socket, or from
  the CLI.
- G4. Once a clear reaches the home, no edge serves a page it covers
  more than L seconds later (§8.4, invariant I1). L is a few seconds. In
  the usual case the clear lands on every edge in well under a second.
- G5. Far boxes serve cached pages to readers near them, without waking
  the app and without new S3 requests.
- G6. Requests with a cookie the app hasn't declared harmless, or with
  `Authorization`, never read from or write to the page cache. A
  response marked for the page cache never enters the LRU (§5.3).
- G7. A new release of the instance clears its pages automatically.

**Non-goals (v1)**
- **Region HA routes** (`route.HA`): refused up front, so their pages
  are never page-cached **(astra R1-2)**. The serving authority moves
  between members, and a hibernating holder gives up its lease, so no
  box can vouch for an entry while the app sleeps. HA apps keep today's
  LRU. A follow-up can tie page authority to the HA lease once there is
  a use for it.
- **Forward rows:** stateless replicas, managed fleets and fleet public
  routes. The hub never caches these today, and this spec doesn't change
  that.
- **Hosts the asset policy refuses** (§2): password gates, import
  gates, path-routed hostnames, sidecars, and throttled or lapsed
  accounts **(astra R1-4)**.
- **Variants** other than `Accept-Encoding`: no geo country, no
  language headers. A response with any other `Vary` is not stored.
- **Statuses** other than 200: no 404s and no redirects.
- **A control socket for unit-backed instances.** Today they can clear
  only from a response header (§4.4).
- **Browser copies.** The edge can't clear them; §4.2 tells apps what to
  send.
- **Static sites and the asset cache** keep their own rules.
- **The LRU's cookie gap** (§2) is older than this feature. For apps
  that never opt in, it stays as it is, and it goes on a follow-up
  discussion for the LRU's own owner. Opted-in instances don't use the
  LRU at all (§5.3).
- **Paths under a declared asset prefix** stay with the asset cache
  (§5.2) **(astra R2-4)**.

**Anti-goals** (failures even if everything else works)
- A reader sees a page drawn for someone else: a signed-in view, a paid
  member's view, a page behind a password gate, or another account's
  page.
- An author publishes, a reader reloads a few seconds later and sees the
  old homepage, and nothing will ever fix it short of a manual clear.
- The edge keeps serving copies it can't vouch for while the home is
  unreachable.
- Adding per-box polling of the bucket (see the S3 cost rulings).

## 4. The app's side

### 4.1 Opting a response in

```
Carlos-Page-Cache: on
Cache-Control: public, s-maxage=31536000, max-age=0
```

- **The marker.** `Carlos-Page-Cache: on` is the opt-in. The edge
  strips it before the visitor sees it. Without it, today's rules apply
  unchanged: `s-maxage` alone still means the 5-minute home-box LRU, so
  apps already using it (§13) see no change.
  - **Why a marker, not `s-maxage` alone:** apps that send `s-maxage`
    today rely on the 5-minute ceiling to heal a lost purge. The marker
    is the app's promise that it clears when content changes.
- **Lifetime.** `s-maxage`, else `max-age`. It must be positive and is
  capped at 365 days. `private`, `no-store` and `no-cache` refuse.
- **Ignorable cookies.** An optional parameter names cookies that don't
  change this page, such as a consent cookie:
  `Carlos-Page-Cache: on; ignore-cookies="consent"`.
  - **Scope:** the list belongs to the stored entry only. It is not a
    host-wide policy, and no box learns or carries it from one entry to
    another **(astra R1 builder Q2)**.
  - **Effect:** it lets a request carrying only those cookies *hit*
    that entry (§5.1).
- **Exact syntax.** The plan settles the syntax, with copy review. The
  two parts, the marker and an ignore list, are fixed.

### 4.2 Lifetimes and browsers

**Guidance to apps (docs):**
- **Long edge lifetime, short browser lifetime.** Send `s-maxage` long
  and `max-age=0`. The edge can clear its own copy, but not a copy a
  browser holds, so a long `max-age` would let a reader's browser show
  an old homepage after a clear. With `max-age=0` the browser asks the
  edge each time, and the edge answers from the cache.
- **Pages that change on a schedule.** A post scheduled for 9:00 goes
  live with no write at 9:00, so nothing would trigger a clear. Set the
  lifetime to end at the page's next scheduled change: Patrix's front
  page, archives and feeds would use the time of the next scheduled
  post. An exec-backed app can instead schedule a clear through its
  control socket.

**Conditional requests (my call).** When the stored response has an
`ETag`, a hit answers a matching `If-None-Match` with 304. With
`max-age=0`, browsers revalidate on every view, so this saves the body
on repeat views.

### 4.3 Clearing

- **Targets** keep today's meaning: `*` for the host, a path for every
  query under it, `path?query` for one URL. `Carlos-Purge-Host` keeps
  today's rules.
- **New: an instance-wide clear.** One target clears every host the
  instance serves: its own host, aliases and custom domains. Today the
  socket's `*` can't reach aliases (`purge.go:38-41`). The plan names
  the token and the socket field. A bare word is unambiguous because
  path targets must start with `/`.
- **Channels:** the response header, the control socket, and a CLI and
  console door. The CLI is
  `carlos pages clear --app shop [--instance …] [--path /p]`, with names
  to copy review, for operators and agents working from outside the
  app.
- **What a clear touches:** on the home it clears the page store and the
  LRU (as today), then reaches far boxes (§8). A clear that arrives on a
  response applies before that response is considered for storing, as
  today.

### 4.4 What the app must still do

The app clears when content changes. The platform can't know that a
post went up. Background work on a unit-backed instance can't clear,
because it has no response to ride and no socket. Until unit-backed
instances get a socket, such writes rely on the lifetime. Documented,
with Patrix's case as the worked example: publish, edit and comment
approval all arrive as admin POSTs whose responses can carry the clear.

## 5. What is kept, and when

### 5.1 Which requests may use the page cache

**Host eligibility.** The host must pass the page predicate, which is the
asset policy's host predicate (`assetPolicy.decide`) with two changes:
- the page switch replaces the assets opt-out and generation;
- it adds: the route is not HA and not a forward row.

The home evaluates the predicate:
- for every home hit;
- for every fill it acknowledges;
- for every host it lists in a lease answer.

So a policy change takes effect on the home at once, and on far boxes at
their next renewal **(astra R1-4)**.

**Request eligibility.** A request may read from the page store only when
all of these hold:
- it is GET or HEAD, with no `Range`, not an upgrade, not a door call;
- it is not a request held for a stream (`carlos_hold`, as the LRU
  already excludes);
- it carries no `Authorization` header;
- it carries no `Cookie` header, or every cookie name in it is on the
  ignore list of the entry it would hit;
- the path is canonical (the asset cache's rule; anything else is
  `bypass`).

A request may be *stored* (or fill) only when it carries no `Cookie` and
no `Authorization` at all. A request with ignorable cookies can hit an
entry, but never creates one.

A HEAD is answered from a stored GET and is never stored itself.

### 5.2 Which responses are kept

A response goes into the page store only when all of these hold:
- the response carries the marker;
- the status is 200;
- the request was storable (§5.1);
- there is no `Set-Cookie`, as a header or as a trailer;
- the lifetime is valid (§4.1);
- `Vary` is absent or exactly `Accept-Encoding`;
- there is no `Content-Range` and no `Cache-Control: no-transform`;
- the body is at most 8 MiB (my call: above the LRU's 1 MiB, below the
  asset cache's 32 MiB);
- the content type is anything, HTML included. The marker is what makes
  HTML acceptable here, where the asset cache refuses it;
- the path is not under one of the release's declared asset prefixes.
  Those paths belong to the asset cache, whose catcher answers them
  before the page store is reached (`edge.go:2596`). A marker on such a
  response is ignored, and page clears don't reach asset copies:
  `carlos assets purge` does. The docs say so **(astra R2-4)**.

Pages are stored the way the asset store stores a fill: identity, plus a
gzip copy made once when the entry is written, and served by picking the
stored copy **(astra R2-5)**. The stored headers follow the asset
cache's list. The `Carlos-*` control headers are never stored or
replayed.

### 5.3 The two caches never mix (astra R1-3, R2-2; Paul's choice, rule 2)

- **A marked response never enters the LRU**, whether or not the page
  store kept it, whatever the request carried, and on any instance.
- **An opted-in instance doesn't use the LRU at all**, for lookups or
  for stores, on any of its hosts.
  - **What makes it opted in:** its home holds the durable opt-in mark
    (§6.2).
  - **Where it's checked:** in one place, the LRU lookup gate. So
    entries stored before the mark existed, and stores that finish
    after it, can never be served while the mark stands. Nothing needs
    purging, and no in-flight store can race it.
  - **The cost:** unmarked `s-maxage` pages of an opted-in instance lose
    the 5-minute cache. The docs tell such apps to mark them.
- **Instances that never opt in** keep today's LRU rules unchanged.

### 5.4 The key and the entry

- **Key:** account, app, instance, host, path and raw query exactly as
  sent. No query normalisation in v1.
- **Each entry also records:**
  - the home box and its clear epoch for the instance (§8);
  - the clear sequence the entry is valid at (§6.1);
  - the absolute expiry;
  - the ignore list;
  - the `ETag`, if any.

### 5.5 Where it lives

Pages live in the asset cache's disk store (`internal/assetcache`). They
use the same budget, and each app's share covers its assets and its
pages together. Eviction order inside a share is the builder's call. A
box serves pages only when page caching is armed on it
(`CARLOS_PAGE_CACHE=1`, which needs the asset store), and only for an
instance whose page switch is on (§10).

## 6. The page index, and serving on the home box

### 6.1 One index, one rule (astra R1-1, R2-1; Paul's choice, rule 2)

Every box, home or far, keeps its pages behind one **page index**. It is
the only code that makes a page servable, removes one, or answers a
lookup. Rounds 1 and 2 each found a path that applied the clear rule in
one place and not another. The index exists so there is only one place.

**Scopes.** The index holds one scope per (home box, instance). On the
home, the home box is itself. A scope holds:
- the epoch and the applied sequence;
- the clear log (§8.1);
- the entries;
- on a far box, the lease.

**One lock per scope.** All five operations below run under it, so they
are totally ordered within the scope.

- **Publish(entry, epoch, valid-at).** Writing the file (and its gzip
  copy, `assetcache/fill.go:474`) happens before, outside the lock.
  Under the lock, the entry is indexed only if all of these hold:
  - the scope's epoch equals `epoch`;
  - `valid-at` ≤ the scope's applied sequence;
  - the scope's clear log covers every sequence in
    (`valid-at`, applied];
  - no clear in that range matches the entry's key.
  Otherwise the file is discarded and nothing is indexed.
- **Clear(epoch, seq, targets).** Applies only as the next sequence on
  the scope's epoch. On the home it is always the next one, because
  the home assigns it. It records the clear in the log, removes the
  matching entries, and marks matching in-flight renders as fenced.
- **Reset(new epoch).** Drops every entry, empties the log and sets the
  new epoch and sequence. This covers a new epoch, a lease answer that
  says "reset", a switch turned off, and a route that left.
- **Lookup(request).** Returns an entry only when all of these hold:
  - the entry's epoch is the scope's epoch;
  - the host passes the predicate (on the home), or the lease is valid
    and lists the host (on a far box);
  - the request may read it under §5.1.
  Nothing else returns a stored page.
- **Join(request)** (astra R3-1). A request may join an in-flight render
  or fill for the same key only when two things hold:
  - the flight isn't fenced;
  - on a far box, the scope's lease is valid at the moment of joining,
    under the same lock.

  A waiter gets a stored page only through Lookup, after the flight's
  Publish succeeds. Whatever ends a flight without a successful Publish
  (fenced, refused, a 500, a redirect, no marker) sends every waiter
  to make its own request: on the home to the app, on a far box as a
  plain backhaul. Only the request that started the flight keeps the
  in-flight exception of I1 (§8.4) and gets that flight's own response.
  No waiter ever receives a response the index didn't admit.

**Where `valid-at` comes from:**
- **A home render:** the scope's sequence when the render started.
- **A far fill:** the acknowledgement's validated sequence (§7).

**What the rule gives.** An entry in the index is valid at the scope's
current sequence: any clear that matched it either removed it under the
lock, or came before its Publish and refused it.

**Checking it.** The randomized simulation (§12) drives the index
directly, with the operations interleaved at random. It also checks the
index's callers: no code path outside the index can make a page
servable. A guard test fails if a page-store write bypasses Publish.

### 6.2 Serving on the home box

**Where the lookup sits.** At the point where the LRU lookup happens
today: after the password gate and the plan throttle, before the rate
limit and the activator. An eligible request is looked up in the page
index. A hit is served with `Carlos-Cache: hit`. A miss goes to the app
as today, and a response kept under §5.2 is published with `valid-at` =
the sequence when the request started.

**The opt-in mark** (astra R2-2 and R2-3):
- **When it is written:** the first time the home admits a marked
  response for an instance, it writes a durable opt-in mark for that
  instance beside the page store. It is fsynced before that response is
  published.
- **What it does:**
  - turns the LRU off for the instance (§5.3);
  - lets the home advertise page caching for the instance's hosts to
    far boxes (§7.1).
- **What clears it:** only the operator's switch turned off, or the
  instance's route leaving this box. A restart or a new epoch keeps it.

**Single-flight per key** (my call) follows the index's Join (§6.1). A
render that isn't kept sends its waiters to the app for themselves,
never an error, an empty body, or the unkept response.

**Losing authority.** When the instance's route leaves this box, or the
page switch turns off, the box resets the scope **(astra R1-2)**. When
the route arrives again, a new epoch starts with nothing in it.

## 7. Serving on far boxes

### 7.1 Starting cold (astra R2-3)

A far box learns which hosts to try from the edges file, which the home
already publishes and every box already polls. No new polling is added.
- **The flag.** The home adds a `pages` flag to a host's entry when two
  things hold:
  - the instance holds the opt-in mark (§6.2);
  - the host passes the page predicate.
- **Without the flag,** the far box backhauls as today and sends no
  lease traffic. Hosts of apps that never opt in cost nothing.
- **The first lease.** For a flagged host with no scope yet, the far box
  sends a host-scoped first renewal: the host, the home box it dials, a
  nonce and a timestamp. The home answers from its own route table,
  with the same fields as any lease answer (§8.3): the instance, the
  epoch, the sequence and the eligible hosts. That opens the scope, and
  later renewals name the instance.
- **The cold request itself** goes as a plain backhaul, and the first
  renewal runs in the background (my call), so a cold reader never
  waits on it. Fills start with the next request.
- **The flag is a hint, not authority.** Only a lease answer authorizes
  serving. A flag that is up to 30 s stale costs at most a refused
  first renewal, or a late start.

### 7.2 Hits and fills

A far box today backhauls every request for a host homed elsewhere. With
page caching armed on the far box and the request eligible:

1. **A hit.** The far box serves the entry with `Carlos-Cache: hit` when
   all of these hold:
   - it has a live entry for the key;
   - its lease for that home and instance is valid (§8);
   - the home is still the home map's dial target for the host;
   - the host is in the lease's host list;
   - the home map's account and app for the host match the entry's.

   Neither the home nor the app is contacted, except for a background
   lease renewal (§8.3).
2. **A fill.** Otherwise, if the request is storable (no cookies, no
   `Authorization`), the far box sends it to the home as a signed page
   fill. This is a normal signed hop plus an assertion, modelled on
   `X-Carlos-Asset-Fill`, in its own MAC domain (`carlos-page-fill-v1`).
   The assertion binds:
   - the host, path and query;
   - the account, app and instance;
   - the far box's lease epoch;
   - a nonce.

   The home runs its ordinary pipeline: the predicate, the page store,
   the throttle, the wake and the app. A request with cookies goes as a
   plain backhaul.
3. **The home's acknowledgement.** The home acknowledges only an entry
   it holds valid under the scope lock (§6.1): a fresh render it just indexed, or
   a retained entry it still holds. The acknowledgement is signed in its
   own domain and MACs the assertion, as asset acks do. It carries:
   - the expiry and the epoch;
   - the **validated sequence**: the home's sequence when it read the
     entry under the lock;
   - the ignore list;
   - the account, app and instance from the home's own route table, not
     from the far box's claim.
4. **What the far box stores (astra R1-5, R2-1).** The far box calls the
   index's Publish (§6.1) with the acknowledgement's epoch and validated
   sequence as `valid-at`. The index's one rule decides:
   - a clear that matches the key and landed in between refuses it;
   - a different epoch refuses it;
   - a gap in the log refuses it;
   - a validated sequence newer than the far box's applied sequence
     refuses it.

   A refused fill's response goes only to the request that started the
   fill, and nothing is kept. Its waiters make their own requests
   (§6.1 Join). When the acknowledgement was newer,
   the far box also renews in the background. Account, app and instance
   come from the acknowledgement.

Fill limits (waiters, deadlines, concurrency per box and per instance)
follow the asset cache's. Fills the home acknowledged are unbilled at the
home, and the delivering edge meters them, as for assets.

## 8. Clearing across boxes

### 8.1 Epoch and sequence

For each instance it serves as home, a box keeps a clear epoch and a
clear sequence.
- **Epoch:** a random 64-bit value, drawn when the box starts serving
  the instance's route (process start or route arrival).
- **Sequence:** starts at 0 and goes up by one for every clear of that
  instance, whatever its target.
- **Clear log:** a bounded log of recent clears: the sequence, the
  hosts and the targets. The size is the builder's call. Something like
  the last 256 clears or 10 minutes, whichever holds less.
- **Far boxes** keep the same bounded log per (home, instance) for what
  they've applied (§6.1, §7.2 step 4).
- **Starting a new epoch:** the box holds no entries for the instance
  (§6.1 Reset).

### 8.2 Push

After applying a clear locally, the home pushes it to every far box with
a live or recent lease for the instance, renewed within L plus a small
margin. The push is modelled on burst notices:
- `POST /.carlos/page-clear` over `backhaulTransport`;
- sealed and signed under an HKDF of the mesh key in its own domain;
- a bounded queue per peer;
- dropped if not sent within about 2 s. The lease covers a lost push.

The body carries the destination box, the account, app and instance, the
home box, the epoch, the sequence, and the hosts and targets.

**On the far box:**
- **Next in order** (the next sequence on the same epoch): apply it.
- **Already applied:** ignore it. A replay is a no-op.
- **A gap or a different epoch:** stop serving hits for that home and
  instance until a lease renewal resolves it.

### 8.3 Leases

A far box may serve a hit for (home, instance) only while it holds a
lease. A lease is the home's answer to a signed renewal,
`GET /.carlos/page-lease`, sent on a hop, door-style.

**The answer carries:**
- the epoch and the sequence;
- the clears after the far box's sequence, when the log still covers
  them, or "reset" when it doesn't;
- the hosts of the instance that pass the page predicate right now. An
  instance with none is "not allowed".

**How the far box applies it:**
- a different epoch or "reset" drops every entry it holds for that home
  and instance;
- otherwise it applies the missing clears;
- a host missing from the list drops that host's entries.

**The lease lasts L seconds,** measured on the far box's monotonic clock
from when it **sent** the renewal, not when the answer arrived. It accepts
only an answer that matches its one outstanding renewal for that home
and instance (§8.5).
- **Default:** L = 5 s (my call). The builder may tune it between 2 and
  10, and the plan states the number.
- **Renewing:** a hit that finds the lease expired waits on a
  single-flight renewal, with a short timeout of about 1 s. If the
  renewal fails, the request goes as a plain backhaul and nothing is
  served from the cache. A hit that finds less than half the lease left
  renews in the background.
- **Cost:** about one renewal per far box per instance every L/2 seconds
  while readers are arriving, and nothing when the box is quiet. All of
  it is box-to-box, with no S3 requests. The app is never woken for a
  renewal.
- **Push targets:** the home records which far boxes renewed recently,
  in a table bounded by the boxes in the mesh. That record is the push
  list for §8.2.

### 8.4 The bound

**Invariant I1.** Let a clear be applied at the home at time t. No
request that arrives at any edge after t + L is answered with a page the
clear covers. The one exception is the request that started a render or
fill, which gets that flight's own response (§6.1 Join). A flight
started after t reaches the home after the clear and so carries
post-clear content. Only a flight started before t can carry the old
page, and its starter arrived before t.

**Why it holds:**
- **On the home:** the clear and every Publish and Lookup share the
  scope lock (§6.1). Nothing the clear covers is servable there after
  t.
- **On a far box, served from a lease:** any renewal sent before t
  either was answered after t, and so carries the clear, or expires by
  `sent + L < t + L`. Any renewal sent after t carries the clear. Once a
  far box has applied a clear, the index guarantees what follows for
  that box.
- **On a far box, from fills:** a fill validated before the clear can't
  be published after it (§6.1).
- **The push** makes the usual case far faster. The bound doesn't depend
  on it.

### 8.5 Message rules (astra R1-6)

Every new message inherits the asset fill's and burst notice's
protections and adds these:

- **Fill acknowledgement:** MACs the whole assertion (including its
  nonce), as `assetfill.go:120` does, so it authorizes storing exactly
  the URL the far box asked for.
- **Lease renewal:** carries the sender box, the home box, the account,
  app and instance (or only the host, for a first renewal, §7.1), a
  fresh nonce and a timestamp. The answer is MACed over the request and
  its nonce.
  - The far box keeps at most one outstanding renewal per (home,
    instance), and accepts only the answer to it.
  - The lease runs from that request's send time. An old answer, or one
    for another box, is refused.
- **Clear push:** receiver-bound (it names the destination box), and
  ordered by (epoch, sequence), which makes replays no-ops.
- **Receivers:** bound body size, reading time and acceptance rate, as
  burst notices do.
- **Home state:** the lease-holder table and the far boxes' clear logs
  are bounded by mesh membership, the number of instances and the log
  size.
- **Numbers:** left to the builder.

### 8.6 A new release

When the instance's build or its delivered configuration changes on the
home, the home performs an instance-wide clear as part of switching to
the new route. The plan names the exact signal; the config receipts work
(#522) may already provide one. A hibernation wake is not a change, and
must not clear.

## 9. More than one box serving the app

- **Region HA:** out of v1 (§3). The page predicate refuses HA routes,
  so neither home hits nor leases exist for them.
- **Moves:** the old home's route leaves, so its epoch ends and its
  entries go (§6.2). Its lease answers stop listing the hosts, and far
  boxes drop them. The new home starts a new epoch. A plain backhaul
  that still reaches the old box finds no entry to serve, because the
  entries are gone.
- **Forward rows** (stateless replicas, fleets) are not cached (§3).

## 10. Switches, tenancy and metering

- **Box arming.** `CARLOS_PAGE_CACHE=1` in host.env, armed home first,
  then far boxes, as for assets. A box that isn't armed treats the
  marker as absent and strips it (§5.3 still applies: a marked response
  never enters the LRU).
- **Instance switch.** An off switch on the instance record, on by
  default, the asset cache's R1 parity (`carlos pages off|on`, names to
  copy review). Off means:
  - the home resets the scope (§6.1) and clears the opt-in mark, so the
    LRU's ordinary rules return;
  - the edges-file flag drops;
  - lease answers list no hosts.
  It is per instance: other instances of the same app keep theirs. It is
  the operator's tool when an app caches something it shouldn't.
- **Tenancy.** Entries are keyed by the account, app and instance from
  the home's route table. A far hit also needs the home map's current
  account and app for the host to match. No field the far box asserts
  is trusted for ownership.
- **Plan throttle, lapse, password gate.** These are part of the page
  predicate (§5.1). Home hits come after the gate and the throttle, as
  LRU hits do today. Far hits pass the far edge's request protection
  the same way asset hits do; the builder confirms the order.
- **Metering.** Page bytes count as usage like any response (asset
  cache ruling R2). The delivering edge meters hits. Whatever the edge
  records for a request (usage, analytics, logs), it records for a page
  hit too. Page views matter more to apps than asset views, so the
  builder checks that edge analytics count hits.
- **Visibility.** `Carlos-Cache: hit|miss|bypass` on every eligible
  response, using the asset cache's header and words. A
  `carlos pages status --app` shows, per instance:
  - armed or not;
  - the switch;
  - the entry count and bytes;
  - the epoch and sequence.
  Its contents are the builder's call, and its copy goes to review.

## 11. Slices

Each slice changes something Paul can see (stopping rule 6).

1. **Home box.**
   - **Built:** the marker, the page predicate, the page index (§6.1)
     with its simulation, the opt-in mark, the epoch and sequence, the
     instance-wide clear, clear on a new release, the instance switch,
     the §5.3 rules and `Carlos-Cache` on pages.
   - **Rollout:** armed on dev.
   - **Patrix:** sends the header (in its own repo), and repeat views
     are served without waking it.
2. **Far boxes.**
   - **Built:** the edges-file flag and first renewal, page fills,
     leases, push and catch-up, the message rules, and the simulation
     extended to far boxes (§12).
   - **Rollout:** armed on dev far boxes.
   - **Check:** a reader through a far box gets hits, and a clear lands
     there within L.
3. **Operator surface.**
   - **Built:** the CLI and console clear, status, and the docs page.
   - **Rollout:** flagship arming, in the asset cache's order.

## 12. How we know it works

- **A randomized simulation** of homes, far boxes, clears, renders,
  fills, renewals and pushes, built on the real page index (§6.1), not
  a model of it. It runs with:
  - lost, delayed, duplicated and reordered pushes;
  - renders and fills that straddle clears, with Publish delayed after
    the file is written;
  - round 3's timeline: an acknowledgement just before the clear, a slow
    body, the lease expiring, a late request joining, and the push
    arriving after t + L;
  - box restarts and moves;
  - switch and predicate flips, and the opt-in mark appearing mid-run;
  - clock skew between boxes.

  It checks:
  - **I1:** no request arriving after t + L gets a page the clear
    covers;
  - **I2:** for an opted-in instance, nothing stored from a request that
    carried a cookie or an `Authorization` header is ever served, by
    either cache, including LRU entries stored before the mark;
  - **I3:** a hit is never served under a different account, app,
    instance or host than the home stored it for, nor for a host the
    predicate refuses at the last renewal.
  This follows the rule to check invariants with simulations rather than
  fix examples one at a time.
- **An end-to-end test through the real edge wiring:**
  - fill, hit, clear and miss on home and far;
  - a render that straddles a clear is never indexed;
  - HEAD from a stored GET;
  - a 500 never stored;
  - a cookie-bearing request never served from or stored into either
    cache;
  - enabling a password gate stops far hits by the next renewal;
  - a clear on the response that carried it;
  - a new release clearing.
- **Fences** (each watched failing under its own mutation):
  - a page without the marker still goes to the LRU with the 5-minute
    ceiling;
  - a marked response never enters the LRU;
  - an opted-in instance's host never reaches the LRU lookup;
  - a page-store write that bypasses the index's Publish is caught;
  - a path under a declared asset prefix is never page-cached;
  - the marker and the internal headers never reach a visitor;
  - a far box with an expired lease forwards;
  - an HA route is never page-cached.

## 13. Reference: what an existing app learned

An events app on the platform already caches its public pages with
today's machinery. It sends `s-maxage=120`, and every write purges just
the pages it changed:
- through the control socket on exec instances;
- through `Carlos-Purge` and `Carlos-Purge-Host` on unit instances,
  where admin and webhook writes arrive on a different host from the
  pages they change.

It also keeps a 15-second in-process page cache. Lessons this design
takes:

- **Per-page clears matter.** That app clears a single event page or
  its availability fragment far more often than whole hosts. Hence G3.
- **Visitor-shaped requests.** Language and currency cookies, query
  parameters and sessions must bypass. It enforces this with a test
  that every cookie the app reads bypasses its cache. Hence §5.1's
  default that any cookie bypasses unless declared ignorable.
- **Writes with no response to ride** are bounded only by the lifetime.
  Hence §4.4, and the socket as a follow-up for unit instances.
- **Pages that change on a schedule** expire at the next scheduled
  change. Hence §4.2.
- **Racing stores** use per-scope clear sequences to refuse stores that
  started before a clear. Hence §6.
- **HEAD and failed renders:** a HEAD is never stored, and a failed
  render never hands its waiters an error. Hence §6.

That app could adopt this feature by adding the marker and keeping its
existing purge calls.

## 14. Calls made in this draft

These are mine, not Paul's. They are listed so they can be checked.

- An explicit marker header rather than reading `s-maxage` alone (§4.1).
- **Cookies:** any cookie bypasses unless the entry declares it
  ignorable. The list belongs to each entry, and only cookieless
  requests create entries (§4.1, §5.1).
- **Responses:** 200 only; `Vary` only `Accept-Encoding`; an 8 MiB body
  cap (§5.2).
- **The opt-in mark:** written by the home on the first marked response,
  so opting in needs nothing beyond the header (§6.2).
- **Cold far boxes:** they learn which hosts to try from a flag in the
  edges file, and the first request goes as a plain backhaul (§7.1).
- **Asset paths:** declared asset prefixes win over the marker (§5.2).
- **Storage:** pages share the asset store and each app's share (§5.5).
- **Leases:** L = 5 s, measured from send, is what guarantees the bound;
  the push only makes the usual case fast. The far box fails closed
  when the home is unreachable (§8).
- **Clear state:** a per-home, per-instance epoch and sequence with a
  bounded log, not a generation in the record. The record route takes a
  30 s poll, too slow for G4 (§8.1).
- **Releases:** a new release clears the instance's pages; a wake does
  not (§8.6).
- **Region HA routes** are refused in v1 (§3, §9).
- **Also out of v1:** forward rows, other variants, non-200 statuses,
  and a socket for unit instances (§3).
- **Conditional requests:** an `If-None-Match` hit answers 304 (§4.2).

## 15. Left to the builder

- Exact header, token, socket-field and CLI names, through copy review.
- The clear log's size, the push margin, the message limits, and L
  within 2-10 s.
- Eviction order between pages and assets inside an app's share.
- How the console reaches the home box for a CLI clear: a door call is
  preferred. Whatever the route, the clear must reach the box within
  seconds.
- The signal for "new release" (§8.6).
- The contents of `carlos pages status`.

## 16. Review history

**Round 1** (Astra, `CODEX-FINDINGS-PAGE-CACHE-R1.md`, rev 1 at 82e62c09).
NOT READY: four P1s and two P2s, each in a different fault family. All
were accepted:

| Finding | Fault family | Resolution |
|---|---|---|
| **R1-1 (P1)** | I1, a clear must fence pending publications | §6: clears and publications share a per-instance lock, and joining a render after a clear is refused |
| **R1-2 (P1)** | I1, cached responses must not bypass ownership | §3, §9: HA routes refused in v1. §6: a home that loses the route or the switch ends the epoch |
| **R1-3 (P1)** | I2, no second shared-cache path | §5.3: marked responses never enter the LRU, and opted-in instances' LRU skips cookie and `Authorization` requests |
| **R1-4 (P1)** | Access control on far hits | §5.1: one page predicate built on the asset policy's, checked for home hits, acknowledgements and every lease answer |
| **R1-5 (P2)** | Refilling unaffected entries | §7 step 4: the validated sequence, plus the far box's own clear log |
| **R1-6 (P2)** | Mesh trust | §8.5 |

**Builder questions:**
- **Q1 (HA while sleeping):** settled by refusing HA routes in v1.
- **Q2 (cookie list scope):** settled as per entry, with no learning.
- **Q3 (switch scope):** settled as per instance throughout.

**Round 2** (Astra, `CODEX-FINDINGS-PAGE-CACHE-R2.md`, rev 2 at
5421a0f0). NOT READY.
- **Resolved:** R1-2, R1-4, R1-5 and R1-6.
- **Partly resolved:** R1-1, the far-box publication fence, came back as
  R2-1. R1-3, LRU entries stored before the switch, came back as R2-2.

Both families recurred two rounds running, which triggers stopping rule
2. Paul chose, 2026-11-08:

| Finding | Fault family | Paul's choice and resolution |
|---|---|---|
| **R2-1 (P1)** | I1, a clear must fence pending publications | "One rule, one place": the page index (§6.1) is the only code that publishes, clears, resets or looks up, on home and far alike, and the simulation drives it directly |
| **R2-2 (P1)** | I2, no second shared-cache path | "Opted-in skips old cache": an opted-in instance never uses the LRU, checked once at the lookup gate (§5.3, §6.2) |
| **R2-3 (P2)** | Protocol completeness | The edges-file `pages` flag and the host-scoped first renewal (§7.1) |
| **R2-4 (P2)** | Cache ownership | Declared asset prefixes win (§5.2) |
| **R2-5 (P3)** | Implementation accuracy | Corrected: the gzip copy is made at write time (§5.2) |

Round 3 is the last in the budget. A fourth needs Paul's go.

**Round 3** (Astra, `CODEX-FINDINGS-PAGE-CACHE-R3.md`, rev 3 at
4e634b3b). NOT READY, with one P1.
- **Resolved:** R2-2, R2-3, R2-4 and R2-5.
- **Partly resolved:** R2-1.
- **R3-1 (P1), same family (I1):** §6.1's Join handed a fenced flight's
  response to its waiters, and on a far box let a request join without a
  valid lease. That contradicted §6.2.
- **Resolution in rev 4:**
  - a far box joins only under a valid lease;
  - waiters get pages only through Lookup after a successful Publish;
  - only the request that started a flight keeps its response;
  - I1's exception is restated to match;
  - the timeline is added to the simulation.

The review budget is spent. Rev 4 has not been reviewed.
