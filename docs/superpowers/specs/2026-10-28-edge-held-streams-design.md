# Edge-held event streams — design

Discussion: carlos/platform #432 (feature request from Rastrillo, with the
amendment in post 835). Status: rev 4, 2026-11-20 (rev 3, 2026-10-28, shipped
as #432; rev 4 raises the caps in §3.6, branch `edge-held-cap`).

Review history: round 1 (Astra, `CODEX-FINDINGS-edge-held-streams.md`):
NOT READY, 4 P1 and 6 P2. All ten are accepted in rev 2 and marked
**(r1 P1-n / P2-n)** where they land. None declined. Round 2 (Astra,
`CODEX-FINDINGS-edge-held-streams-R2.md`): READY AFTER FIXES, no P1, five
P2 (P2-1 and P2-5 carried, P2-7 to P2-9 new). All five are fixed in rev 3,
marked **(r2 P2-n)**, without another round (AGENTS.md stopping rule 1).

## 1. Intent

A browser that leaves a page with a live stream open (`EventSource`) must not
keep a hibernating instance awake. Today it does: the proxied stream is one
request in flight for its whole life (`activator.begin` holds an in-flight
count, and the idle sweep only sleeps an entry with `inflight == 0`), so an
editor who leaves `/admin` open overnight keeps the instance awake and billed
all night, ended only by the plan's awake ceiling.

Paul's ruling (#432): the stream lets the instance sleep, and resumes when the
instance wakes for any other reason. The edge does the holding, not the
browser: it works for every CARLOS app with a stream, it resumes at once, and a
sleeping site gets no retry traffic.

The first user is Rastrillo's live fragments (Patrix's `/admin` dashboard).
Rastrillo puts an `id:` on every event and honours `Last-Event-ID` on connect,
so a resumed upstream sends only what was missed.

## 2. Goals, non-goals, anti-goals

Goals:

- G1. An opted-in stream is **activity-invisible** in every outcome: held,
  relayed, refused or closed. It earns no in-flight count and no `lastActive`
  stamp. The instance sleeps after its normal idle window as if the stream
  were not there.
- G2. An opted-in stream **never wakes** an instance.
- G3. While the instance sleeps, the browser's connection stays open and alive
  (edge heartbeats). When the instance wakes, the edge reopens the upstream
  with `Last-Event-ID` and the browser sees one unbroken stream.
- G4. **No silent stream**: while the host is *admissible* (§3.5), a held
  downstream has an upstream leg, or is inside a bounded reopen delay
  (§3.6), or is closed. Its quiet time is bounded by one tick (§3.7).
- G5. **No stream holds up a stop.** Every upstream leg is cancelled before
  the process (or generation) it is connected to is signalled to stop.
- G6. Works for every app with no app change beyond the opt-in marker, and
  costs no bucket reads and no S3 requests.

Non-goals:

- Buffering or replaying events. The edge relays events as they arrive.
  Missed events are the app's to resend from `Last-Event-ID`.
- Knowing whether the page applied an event. `Last-Event-ID` at the edge says
  delivered, not applied; Rastrillo tracks fetches owed in the browser.
- WebSockets, long-poll, or any non-SSE stream.
- Redirects on a held stream (§3.3).
- Cross-origin streams (§5.8).
- Fanning events out between replicas or boxes. An app's `Notify` reaches the
  streams its own process holds; that is the app's design, not the edge's.
- Surviving an edge restart. A held stream lives in the edge process; a
  restart closes it and the browser's own reconnect is held again (§5.6).

Anti-goals (a failure even if it works):

- Any path by which an opted-in stream keeps an instance awake, including a
  fallback to a plain proxied stream when a bound is hit or a capability is
  missing.
- Any path by which an outsider's request wakes an instance it would not have
  woken without the marker.
- A per-request bucket or registry read on the hold path.

## 3. Decided

### 3.1 Opt-in: a URL marker (Paul, 2026-10-28)

An app opts a stream in by putting `carlos_hold=1` in the stream's query
string: `new EventSource("/live?carlos_hold=1")`. Paul accepted this over a
list of stream paths in the app's config.

**Classification** happens once, on the edge whose activator manages the
host, immediately after the upstream lookup and before anything else can
answer the request, the login POST handling and the password gate included
(§3.8). A request is **marked**
when its query has the parameter `carlos_hold` with the exact value `1`. On
a route whose upstream is `hibernating` (`ActivatorOwned() && !viaTunnel`)
and whose row has `Hibernate` set, a marked request is one of:

- a **held-stream request**: GET, `Accept` includes `text/event-stream`
  (every `EventSource` sends it), not an upgrade. It goes to the hold
  branch;
- anything else marked (another method, no SSE `Accept`, an upgrade):
  answered `400` by the edge at the classification point, before login
  handling or the gate can answer or redirect it **(r1 P2-1, r2 P2-1)**.

Either way, **a marked request to a hibernating route never reaches
`act.ServeHTTP`, the asset catch, the shared cache, or an upgrade dispatch.**
That is the invariant G1/G2 rest on, and it is enforced in one place: the
classification sits ahead of every one of those dispatches, and nothing
after it re-reads the marker.

On any other route (always-on, resident, a service, a static site) the
marker is stripped and the request proxied exactly as today: there is no
sleep there to protect.

The holding edge strips `carlos_hold` from the query before any upstream
leg, leaving the rest of the raw query byte for byte (no re-encoding, no
reordering). The app never sees the marker. An edge that forwards the
request elsewhere (a backhaul hop, a fleet tunnel) does **not** strip it and
does not classify: the marker has to reach the edge that will hold the
stream (§3.4).

Why the marker is safe to accept from anyone: like `X-Carlos-Sidecar`, it
only weakens the sender's own request (no activity credit, no wake). It
cannot suppress another client's activity and cannot wake anything. The one
thing an outsider can do with it is take up held-stream slots (§3.6), which
is equally true of any opt-in.

### 3.2 The activator owns leg admission and cancellation (r1 P1-1, P1-2, P1-4, P2-5)

Every upstream leg (first open and every reopen) is admitted by the
activator, which registers it against the entry and the generation it was
admitted on, under `a.mu`, in the same step that decides it may run. The
Activator seam (`edge.Activator`) gains these methods. They are part of the
required interface, not an optional one: the edge and activator ship in one
binary, test fakes get them too, and a nil activator already means no route
is `hibernating`. There is no "holding unsupported" fallback to proxy through
**(r1 P1-4)**.

- `AdmitHeldLeg(ctx, rt) (HeldLeg, error)`. Same decisions as
  `BeginSidecarRequest` (awake: admit; waking: join, then decide; asleep,
  stopping, fenced, probe-held, shutting down, child dead: refuse with no
  wake), plus: on admit, under `a.mu`, it records the leg on the entry with
  the current generation number and a cancel function. It never calls
  `begin`, never touches `inflight` or `lastActive`.
- `HeldLeg` carries `Context()` (derived from `ctx`, cancelled by the
  activator as below), and `Done()` to deregister when the leg ends.
- `HeldAdmissible(host) bool`: in-memory, under `a.mu`; true exactly when
  `AdmitHeldLeg` would admit without waiting. It is the same predicate,
  written once and used by both **(r1 P2-5, r2 P2-5)**: the predicate
  function is what `AdmitHeldLeg` evaluates, and its stop-initiating side
  effects (a lost lease or a dead child starts a stop, as
  `BeginSidecarRequest` does today) stay in `AdmitHeldLeg`, outside the
  predicate.
- `SetHeldWakeHook(func(host string))`: called, outside `a.mu`, when a host
  becomes admissible: a wake completes, a recovery probe releases its hold,
  a fence lifts. The edge side is a non-blocking per-host channel send; the
  hook may drop a signal and nothing depends on it except latency (§3.7).

**Cancellation is synchronous and lives with the stop, not with a
notification.** One helper, `cancelHeldLegsLocked(e, gen)`, cancels every
registered leg on the entry (or on one generation of it). It only calls
context cancel functions, so it is safe under `a.mu` and never blocks. It
is called:

- from `beginStopLocked`, before the stop goroutine is started, for every
  generation of the entry. Every stop reason that goes through it (idle,
  lease lost, exited, fenced, restart, release, retired, shutdown) is
  covered;
- in the swap's switch critical section (`swap.go`, beside
  `interruptCmdsLocked(e, retiring.gen.N, …)`; since #2090
  `supersedeCmdsLocked`, which stops no command), for the retiring
  generation, before `genRetired` and before the retiring generation's
  drain **(r1 P1-1)**.

The plan enumerates the remaining direct process-stop calls that do not pass
through `beginStopLocked` (for example `maintenance.go`'s and the restart
path's `proc.Stop` calls) and routes each through the helper. A guard test,
in the style of the swap simulation's markers, fails when a process-stop call
site exists without it.

Why this closes the races **(r1 P1-2)**: admission and registration are one
step under `a.mu`, and so are the state change to stopping (or the
generation switch) and cancellation. A leg is either registered before the
stop, and cancelled by it, or admitted after it, and refused. A leg that
was admitted and then cancelled before it dialled fails its dial at once.
Through the generation proxy, a leg registered on generation N can only
reach N: the switch that makes N+1 current cancels N's legs in the same
critical section, so a leg whose dial happens after the switch already has
a cancelled context. The process's SIGTERM drain therefore never has a held
stream handler to wait for.

When a leg's context is cancelled, the edge treats it exactly as "upstream
ended" (§3.3 step 6): if the host is admissible (a swap: the successor is
current), it reopens at once; if not (a stop), it holds.

### 3.3 Hold, relay, resume: the per-stream loop

Each held stream is owned by one **stream task** on the holding edge. It is
the only writer of the browser's connection. Leg readers and timers feed it
over channels, so no blocking read or admission can stall heartbeats,
cancellation or the maximum hold (§3.6) **(r1 P2-3)**.

1. **Register** the stream in the host's held set before anything else, so a
   wake signal that lands during the next step still finds it.
2. **Admit** a leg (§3.2). Admission can wait up to `wakeWaitBound` when it
   joins another request's wake. The first response is never kept waiting
   for that: if the browser has had no response 2 seconds after the stream
   task started, the edge commits its own held response (step 4) and the
   admission carries on behind it.
3. **First leg, browser has no response yet.** The leg's response becomes
   the browser's:
   - `200` with `Content-Type: text/event-stream` and identity encoding:
     the edge writes the leg's headers through the shared response hooks
     (§3.3a), minus `Content-Length`, `Content-Encoding`,
     `Transfer-Encoding` and hop-by-hop headers **(r1 P2-2)**, with
     `Cache-Control: no-store` in place of the app's **(r2 P2-7)**, and
     starts relaying;
   - a `3xx`: **not followed and not passed through.** The browser's Fetch
     would follow it and the request it then makes carries no marker, so it
     would be counted and could wake the host **(r1 P1-3)**. The edge
     answers `204 No Content` instead, which a native `EventSource` treats
     as final (it stops and does not reconnect). Apps that want the page to
     react to an expired session answer 401 or 403;
   - any other status (401, 403, 404, 5xx…): passed through as is, through
     the shared response hooks. The browser's `EventSource` stops with the
     app's real answer;
   - `200` that is not identity-encoded `text/event-stream`: `502`, logged
     throttled per host.
4. **Not admitted, or the 2-second commit.** If the browser has had no
   response yet, the edge writes `200`, `Content-Type: text/event-stream`,
   `Cache-Control: no-store`, and flushes. These are the edge's own headers;
   none of the app's are sent. If the edge holds a cursor (the browser's
   `Last-Event-ID`), it then writes the ID-only block `id: <cursor>` and a
   blank line, so the browser's parser holds the same cursor as the edge
   **(r2 P2-9)**. The stream is now held: heartbeats run
   (§3.7) and the task waits for a wake signal, a tick, or its admission
   finishing.
5. **Reopen** (any leg after the browser has a response): the leg must
   answer `200` identity `text/event-stream`. Its response headers are
   discarded (the browser's headers went out with the first response; a
   `Set-Cookie` on a later leg is lost, which the app docs say). Anything
   else, including a `3xx` (not followed), closes the browser's stream. The
   browser reconnects to the same marked URL; that is a fresh held-stream
   request, so step 3 gives it the app's real answer and it stops (#432
   item 6 as corrected in post 835).
6. **Leg ends** (upstream EOF, transport error, or its context cancelled):
   if `HeldAdmissible(host)`, reopen through the reopen rule (§3.6);
   otherwise hold.
7. **Browser ends** (disconnect, write deadline, context done): cancel the
   open leg, call its `Done()`, deregister.

**Opening a leg.** Each leg is a GET built from the original request: same
path and raw query (marker stripped), same headers minus hop-by-hop
headers and minus `X-Carlos-Sidecar` (the edge-only marker the activator
path strips today, `activator.go`'s `serve`) **(r2 P2-8)**,
`Accept-Encoding: identity` in place of the browser's
**(r1 P2-2)**, and `Last-Event-ID` set to the last id the edge has relayed
(or the browser's own `Last-Event-ID` before the first one). Its context is
the `HeldLeg`'s. Response headers must arrive within 10 seconds, or the leg
counts as failed.

**3.3a The leg goes through the route's own proxy (r1 P2-6).** A leg is
served by running the route's existing `up.proxy` (the same handler chain
`act.ServeHTTP` would have been handed) into an edge-internal response
writer that hands status, headers and body to the stream task. So every leg
gets exactly what a proxied request gets today: forwarded-header
reconstruction and edge signing, purge-header removal, generation
selection and stamping, response cookie scoping and the other response
hooks. The relay never opens its own transport. Two consequences for the
builder: the reverse proxy aborts a failed body copy with
`panic(http.ErrAbortHandler)` when it sees a server context, so the leg runs
in its own goroutine and recovers that panic as "leg ended"; and terminal
first-leg answers (step 3) are written from what that writer captured, so
they too have been through the response hooks.

**Relaying is per event.** The edge reads the leg line by line and hands the
stream task one complete event at a time, on its terminating blank line.
That is the only buffering: one event in progress, capped at 64 KiB (an
event over the cap closes the stream). Event framing makes the rest safe: a
heartbeat is only ever written between events, and a leg that dies
mid-event leaves nothing half-written for the next leg's first event to
merge into (a partial event is dropped). The edge tracks the last event ID
exactly as the SSE spec defines it (an `id` field containing NUL is ignored;
an empty `id` resets it). `retry:` and comment lines are relayed as part of
the event they arrive in, or on their own if they arrive alone. A BOM at the
start of a leg is stripped before parsing.

**Downstream writes** have a 10-second write deadline
(`http.ResponseController.SetWriteDeadline`). A browser that cannot take a
heartbeat in 10 seconds is closed.

### 3.4 Which edge holds

The edge whose activator manages the host holds the stream: the same edge
that would otherwise call `act.ServeHTTP` for it. Edges that only forward
(backhaul hop to the home box, fleet tunnel) proxy the marked request as an
ordinary long request, unchanged, and see the home edge's heartbeats like
any other bytes. The home edge answers within 2 seconds (§3.3 step 2), well
inside the hop's 30-second header budget. A backhaul hop keeps its slot for
the stream's life, by the existing rule (`backhaulAcquire`: a long-lived
stream is sustained cross-region egress, which is what the cap bounds).
That is unchanged.

When a reload means this edge no longer manages the host (route removed,
moved, repointed to a tunnel or fleet box), its held streams for that host
are closed. Each browser reconnects and is routed afresh.

### 3.5 Admissible

A host is **admissible** when `HeldAdmissible(host)` is true: startup
recovery has finished (`awaitStartup` would return at once without error),
an entry exists, is `actAwake`, its child is alive, its lease replica
reports no error (`e.rep.Err() == nil`), it is not fenced, not
`probeHeld`, and the service is not shutting down **(r2 P2-5)**. A test
pins that `HeldAdmissible` is never true in a state where `AdmitHeldLeg`
would wait or refuse. G4 and the simulation in
§7 are stated against admissibility, not against `actAwake` **(r1 P2-5)**:
a recovery probe that is awake but held is not admissible, and a held stream
waits through it.

### 3.6 Bounds

- **Per host:** 1,000 held streams (rev 4; 64 before). A live event with
  more than 64 viewers on one app left the rest on a page that never
  updated. 1,000 is what Rastrillo's live hub serves per process
  (`live.Config.MaxStreams`), and an app left at systemd's default soft
  limit of 1,024 open files cannot take many more, so holding more would
  only queue legs the app refuses.
- **Per box:** sized from the box when the edge starts (rev 4; 4,096
  before, fixed). Measured 2026-11-20 over TLS and HTTP/2, one connection
  per browser, a held stream costs the edge about 95 KiB and one open file
  while its host sleeps, and 232 KiB and two open files (the leg's
  socket) with its leg open: three goroutines asleep, seven awake. The
  cap is as many streams as fit in an eighth of the box's memory at
  256 KiB each, never fewer than the per-host cap (so every box can hold
  one full host), and never more than the open-file limit allows at two
  each after a reserve of 8,192 for everything else the edge does. By the
  memory the kernel reports (a little under the instance size) that is
  1,000 on a 1 or 2 GiB box, about 2,000 at 4 GiB and about 8,000 at
  16 GiB. The edge's unit sets no `LimitNOFILE`, so it runs near systemd's
  hard limit (524,288 on current boxes; Go raises the soft limit to just
  under it),
  and memory is the bound that matters. The old fixed 4,096 could take
  930 MiB with every leg open, nearly half a 2 GiB box.
- **Per channel:** 64 held streams, all hosts together, for requests a
  tunnel or link channel delivered (fleet boxes, linked deployments;
  rev 4). Each keeps one HTTP/2 stream of its channel open for its life,
  and a channel serves 250 streams at once for every request the hub
  sends (`tunnelclient.DefaultLimits`). With the hub's 128 upgrades
  (`tunnelUpgradeCap`) that leaves 58 for plain requests; a plain request
  that finds none waits for one, so without this cap one busy page could
  stall every app on the box. Past it, the same retry answer as any cap.
- **Not proxied past a cap (rev 4, weighed and kept).** Proxying a stream
  as an ordinary request when the host is awake and the cap is full was
  considered for busy events. It is not done: a proxied stream is
  activity, so after the event every tab left open past the cap keeps the
  instance awake until the plan's awake ceiling, which is the bill this
  design exists to stop; it costs the edge the same memory and files as a
  held stream while counting against no cap, so the box bound would no
  longer bound anything; and it holds up a stop (G5). The anti-goal stands.
  Raising the caps to what the box can afford gives the same viewers the
  same stream without any of that.
- **Hops are not raised (rev 4).** A held stream that reaches its holder
  through another box's edge (in-region HA forward, cross-region
  backhaul) still takes one of the hop's 64 slots toward that box for its
  life (`backhaulMaxInflight`), shared by every app there, and past it gets
  a 503. In a region HA pool that is the binding limit for viewers who
  land on a box other than the holder. See the follow-ups note.
- **Maximum hold:** 1 hour per browser connection, then the edge closes it
  (at an event boundary). The browser reconnects and is held again; the
  bound is a recycle, not a cut-off, and it limits how stale a held
  stream's cookies can get.
- **Over a cap:** the edge answers `200 text/event-stream` with the single
  event `retry: 30000` and closes. A native `EventSource` treats a 503 as
  fatal and never reconnects, so a 503 would silently end live updates for
  that page; `retry:` makes it come back in 30 seconds instead. The request
  never reaches the activator, so it neither wakes nor counts (post 835's
  amendment to item 7: no proxied fallback, ever).
- **Reopen rule (r1 P2-4).** A stream never opens two legs less than 1
  second apart, whatever they relayed. A leg that ends less than 30 seconds
  after it opened is a **short leg**, with or without events; after a short
  leg the next reopen waits 1s, 2s, 4s … capped at 30s, and five short legs
  in a row close the browser's stream. A leg that lasted 30 seconds or more
  resets the count. A reopen because the host became admissible after a
  sleep, or because a swap cancelled the leg, is not a short leg. Per host,
  reopens are therefore bounded by the held-stream cap at one per second
  each, and in practice by the backoff.
- The browser's original request passes the edge's admission once, in the
  usual way: the plan throttle and the rate limit's `rateAdmit`, exactly
  once, in the hold branch (§3.8). Legs are edge-internal and are bounded by
  the reopen rule, not by those.

The constants are the builder's to tune; the shapes are not.

### 3.7 Heartbeats and the tick

Every held stream has one timer. When 25 seconds pass with nothing written
downstream, the edge writes the comment line `: ping`, between events, and
flushes. This runs whether or not a leg is open, so an app that is silent
while awake is covered too.

**No blank line after a heartbeat (r2 P2-9).** In the SSE parser a blank
line dispatches, and dispatch copies the parser's last-event-ID buffer to
the `EventSource`'s cursor even when the block had no data. A browser's
buffer starts empty on every new connection, so a comment-and-blank-line
heartbeat on a fresh connection would erase the cursor the browser
reconnected with. A bare comment line dispatches nothing. For the same
reason the edge drops comment-only blocks that arrive from a leg (the edge
does its own heartbeats) and relays every other block whole, so the
browser's cursor only ever changes with a block that carries the app's own
`id:` field, or the edge's seed in §3.3 step 4. A witness covers two
reconnects with a sleep and heartbeats between them, and checks the second
reconnect still sends the right `Last-Event-ID`.

The same tick is the backstop for G4: on each tick a stream with no open
leg and no pending reopen delay calls `HeldAdmissible(host)`, and starts a
reopen if true. A lost or dropped wake signal therefore costs at most one
tick (25s) of quiet. The wake hook only makes a resume faster; correctness
never depends on it. Cancellation never depends on a signal at all (§3.2).

### 3.8 Where it sits in the edge (r1 P2-1)

In `Edge.ServeHTTP` on the holding edge, the order is:

1. host lookup, as today;
2. **classification (§3.1)**, immediately after it: a marked request that
   is not a held-stream request is answered `400` here, before the login
   POST handling (whose successful answer is a redirect to an unmarked
   `next`) or anything else can answer it **(r2 P2-1)**. A held-stream
   request is flagged and continues;
3. the existing order, unchanged: login POST handling, door scope, import
   gate, plan-disabled, the observing writer (usage meter and analytics),
   the edge guard, the hop asset-fill answer (which passes a flagged
   request through), and the password gate;
4. **the hold branch**, immediately after the password gate and before the
   upgrade branch, the local asset catch, compression, the plan throttle,
   the shared cache, the rate limit and the activator call. A flagged
   request never goes past it. The hold branch runs `planThrottleAdmit`
   and `rateAdmit` itself, once each; the rate limit's slot comes back when
   the edge writes the response headers (`slotWriter`'s existing rule);
5. everything else, unchanged, for unmarked requests.

On a forwarding edge, the far asset answer and the backhaul run before
lookup, as today. A marked request is not an asset request: the asset catch
(local, far and the hop fill) passes any request carrying the marker
through untouched, so it reaches the backhaul or the home edge's
classification. **Every** edge, forwarding ones included, skips the shared
cache, lookup and storage both, for any request carrying the marker, on
any route **(r2 P2-7)**: a tunnel hub or a hop that recorded a held stream
when it ended would replay a finished stream to the next browser instead of
connecting it to the holding edge. Held responses also carry
`Cache-Control: no-store` (§3.3).

The hold branch is handed the observing writer directly. It must support
`Flush` and `http.ResponseController` write deadlines (`Unwrap`), which the
plan verifies for every wrapper in that chain. No compression wrapper is
involved: the hold branch sits before it, and it writes identity bytes.

Usage metering counts the downstream bytes as it counts any response's;
heartbeats are a few bytes a minute. Analytics records one request per
browser connection.

### 3.9 Counters

A resume is not a wake reason: it never causes a wake, so counting it as one
would be wrong. The edge keeps its own counters, published in the box status
snapshot beside the edge's other counters: streams held now (per host and
total), resumes, refusals over a cap, closes by reason (upstream refused,
redirect refused, maximum hold, short legs, host no longer managed, write
deadline).

## 4. Constraints

- The marker parameter name `carlos_hold` and value `1` are wire contract
  once Rastrillo ships against them; changes are additive only.
- The hold path makes no bucket read, no registry read, and no S3 request.
  Admission, admissibility and cancellation are in-memory.
- Linux-only facilities are not needed; the code must cross-compile
  (darwin, windows) like the rest of `internal/edge`.
- Witnesses go through production wiring: the edge with a real activator and
  a real child process, not a fake activator (production-wired witnesses
  rule).

## 5. Cases the design has to be right about

1. **Asleep, browser connects:** 200 from the edge, heartbeats, no wake, no
   activity.
2. **Awake, browser connects:** app's response passed through; the leg is
   activity-invisible, so the instance still sleeps after its idle window.
3. **Instance sleeps under an open stream:** `beginStopLocked` cancels the
   leg before SIGTERM; the stream is held; heartbeats continue.
4. **Another request wakes it:** the wake hook (or the next tick) reopens
   every held stream on the host with `Last-Event-ID`; the browser sees the
   missed events and carries on.
5. **App ends the stream while awake:** reopen under the reopen rule,
   non-waking.
6. **Edge restart or platform roll:** held streams close; browsers reconnect;
   each is held (asleep) or relayed (awake). No wake from the reconnects.
7. **Deploy:** a convergence cycle is a sleep then a wake (cases 3 and 4). A
   zero-downtime overlap swap cancels the retiring generation's legs in the
   switch's critical section; they reopen on the successor at once.
8. **Cross-origin `EventSource`:** while admissible the app's own CORS
   headers pass through on the first leg; while asleep the edge's own 200
   carries none and the browser refuses it. Held streams are same-origin
   only, and the docs say so.
9. **Wake race:** register-then-admit (§3.3 step 1) plus the tick (§3.7).
10. **Stop race:** a leg admitted just before a stop is registered and
    cancelled by it; one asked for just after is refused (§3.2).
11. **Region HA failover or a move:** the host leaves this edge's managed
    set at reload; its held streams close and reconnect to the new owner.
12. **Recovery probe:** awake but held, so not admissible; streams stay held
    until the probe releases (wake hook) or the next tick.
13. **Session expired while asleep:** held; on wake the reopen gets 401 (or
    a redirect) and the stream closes; the reconnect, now admissible, gets
    the 401 (or the 204) and the page stops.

## 6. Left to the builder

- The exact shape of the held set, the stream task and its channels, and
  the wake hook's buffer.
- Where the counters attach in the status snapshot.
- Tuning the constants in §3.3 and §3.6, and the heartbeat interval.
- Docs: a short section for app authors (the marker, same-origin only,
  `Last-Event-ID`, no redirects, later-leg cookies lost, the 30-second
  over-cap retry), through the copy review.

## 7. Testing

- A randomized simulation of one host's lifecycle (waking, awake, stopping,
  asleep, failed wake, overlap swap, fence, probe held and released,
  shutdown) against N held streams, with wake signals dropped and delayed
  at random, checking three invariants: no held stream ever contributes to
  `inflight` or `lastActive` or starts a wake; no process or generation is
  signalled to stop while a leg registered on it is uncancelled; and no
  stream goes more than one tick without a leg while its host is
  admissible, outside a reopen delay.
- The guard test for process-stop call sites (§3.2).
- Production-wired witnesses for cases 1–7, 10 and 13 against a real child
  app that serves SSE with ids and honours `Last-Event-ID`, including a
  witness that the app's SIGTERM drain finishes without waiting on a held
  stream.
- Witnesses that a leg carries the edge's forwarded headers and signing and
  not the client's forged ones, never carries `X-Carlos-Sidecar`, and that a first-leg `Set-Cookie` is scoped
  as a proxied response's is.
- A tunnel-hub witness: a marked stream whose app sends a cacheable
  `Cache-Control` is never stored by the forwarding edge's shared cache.
- A marked login POST on a gated route gets `400`, never the gate's
  redirect.
- The marker-strip test pins byte-for-byte query preservation; a test pins
  that a marked request to a hibernating route never reaches
  `act.ServeHTTP`, whatever its method or headers.
