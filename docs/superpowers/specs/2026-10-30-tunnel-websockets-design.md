# Tunnel WebSockets: upgraded connections through the fleet tunnel

Status: DRAFT rev 4, 2026-10-30. Discussion: amadan carlos/platform #471.
Branch `design-tunnel-websockets-471`, cut from main `65fd8060` (fleet
public routes, #457 Phase 1a). Every repo file:line below is on that
commit. Library lines are `golang.org/x/net v0.60.0` (`go.mod:28`) and the
Go 1.26.10 standard library.

Revisions:
- Rev 1 (92fb3af3): first draft.
- Rev 2: Astra round 1 (`docs/superpowers/reviews/CODEX-FINDINGS-tunnel-websockets-R1.md`,
  NOT READY, 1 P1 and 4 P2), every finding taken with the controller's
  rulings (platform-60). Changes are marked **(R1-n)**:
  an open socket cannot outlive the tenancy that admitted it, swept in
  one place after every Reload's map swap and synchronised with
  admission (R1-1, §4.6.1); one upgrade reservation with exactly-once
  release on every terminal path (R1-2, §4.6.2); the hub-restart witness
  kills established connections and brings the hub back (R1-3, §8.2
  case 9); the maximum-load guarantee proved at scale, and the
  production SETTINGS and connection WINDOW_UPDATE checked separately
  (R1-4, §4.8, §8.1.6, §8.2 case 13); the `bufferedConn` TLS finding
  withdrawn (R1-5, §10). The controller's calls on rev 1's open
  questions are recorded in §11.
- Rev 3: Astra round 2 (`CODEX-FINDINGS-tunnel-websockets-R2.md`, NOT
  READY, 1 P1 and 1 P2; R1-2 to R1-5 resolved, R1-1 partly). Changes
  are marked **(R2-n)**: one reload mutex held from the registry read
  through the map swap and the upgrade sweep, inside `Reload` itself so
  every caller takes it, with the lock order stated and the watcher's
  fingerprint recorded only after its own serialised Reload has swapped
  and swept (R2-1, §4.6.1, §4.6.3); a `ModifyResponse` failure releases
  through the body, and the backstop is witnessed on paths that really
  leave the body open (R2-2, §3.5, §4.6.2, §8.2 case 12). Also the
  author's sweep of every path that publishes or reads the routing map
  relative to the upgrade registry (§4.6.3).
- Rev 4: Astra round 3 (`CODEX-FINDINGS-tunnel-websockets-R3.md`, READY
  AFTER FIXES, no P1; R1-1 to R1-5 and R2-1 resolved, R2-2 partly). Its
  two P2s applied with no further round, marked **(R3-n)**: case 12's
  backstop witness uses a writer whose `Hijack` returns
  `http.ErrNotSupported`, and the §4.6.2 table tells that apart from
  other hijack errors (R3-1); case 18 is made deterministic with a
  `TryLock` contention check and explicit barriers around publication,
  the sweep and the fingerprint record (R3-2).

Review history: Astra R1 NOT READY (1 P1, 4 P2); R2 NOT READY (1 P1,
1 P2). R1-1 and R2-1 are one fault family (an open socket cannot outlive
its admitting tenancy), so stopping rule 2 has triggered; the
controller's ruling takes its third option: state the invariant, enforce
it in one place (the reload mutex), and check it with a deterministic
interleaving witness and a guard test (§8.2 cases 18 and 19). Astra R3
READY AFTER FIXES; its P2s are applied in rev 4 with no further round.

## 0. Status

rev 4. Astra R1 NOT READY, R2 NOT READY, R3 READY AFTER FIXES (P2s applied); awaiting Paul's approval.

## 1. Intent

A fleet app answers at its public URL through the hub since v0.32.0 on dev.
Plain HTTP works. A WebSocket does not: the hub answers every handshake for
a fleet-placed route with 502. Rails apps lose Action Cable, so the rootfs
sample `examples/rails-shop` (Solid Cable, live at
`https://shop.bab.dev.oncarlos.com`) gets no live updates.

After this change a WebSocket handshake to a fleet app gets the app's own
101, and the socket stays open across the tunnel with the same rules a
platform-hosted app has today: the hub limits it once, the fleet box's
password gate guards it, and a throttle closes it for real.

Checked on dev, read-only, 2026-10-30 20:29Z:

    curl -s -o /dev/null -w '%{http_code}\n' https://shop.bab.dev.oncarlos.com/up
    200
    curl -s --http1.1 -i -H 'Connection: Upgrade' -H 'Upgrade: websocket' \
      -H 'Sec-WebSocket-Version: 13' -H 'Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==' \
      -H 'Sec-WebSocket-Protocol: actioncable-v1-json' \
      -H 'Origin: https://shop.bab.dev.oncarlos.com' https://shop.bab.dev.oncarlos.com/cable
    HTTP/1.1 502 Bad Gateway

Acceptance is the same handshake answering `101 Switching Protocols`,
followed by Action Cable's `{"type":"welcome"}` frame and its 3-second
pings (§8.3).

## 2. Goals and non-goals

Goals:

1. Any HTTP/1.1 upgrade (WebSocket in practice) to a route the hub serves
   through `TunnelHub` crosses the tunnel and reaches the app on the box.
   That covers `ArmForward`, `ArmFleet` and `ArmTunnel` rows, since all
   three share one transport (§3.4).
2. The hub stays the one enforcement point: rate limit, plan throttle,
   upgrade tracking, and `CloseAccountUpgrades` closing a real open socket
   end to end, app side included.
3. The fleet box keeps the password gate, and the gate guards the
   handshake.
4. Tunnel loss, box restart, hub restart, re-registration, detach, swaps
   and overlap deploys all close or drain upgraded sockets, in bounded
   time, with no leaked state on either side.
5. Open WebSockets can never starve a box's plain HTTP traffic across the
   tunnel (stream slots and flow-control windows, §4.8), proved at the
   production cap (§8.2 case 13) **(R1-4)**.
6. An open socket never outlives the tenancy that admitted it: when a
   host stops being served for the same account, app and fleet (owner
   change, a move to another fleet, the row gone), its sockets close
   with the Reload that stopped serving it, whether or not plans track
   the account **(R1-1)**.
7. No bucket requests, no release floor, no switch.

Non-goals:

- WebSockets over HTTP/2 from browsers (RFC 8441 at the public listener).
  Browsers already fall back to HTTP/1.1 for WebSockets everywhere on the
  platform.
- Metering upgraded bytes. No edge meters them today (§3.7); this keeps
  parity.
- Idle timeouts on upgraded sockets. No edge has one today (§4.8).
- Plan 6 sessions (`carlos run -it`, `carlos console`). §9 says how they
  relate.
- #432 (edge-held SSE streams). SSE already crosses the tunnel as an
  ordinary streamed HTTP/2 response.
- The client address a fleet app sees (§10.1, filed as #476). Found while
  writing this; separate.

## 3. What happens today

### 3.1 How the tunnel is built

A fleet box dials out. `tunnelLoop` (`internal/host/tunnel_client.go:35-58`)
reads `CARLOS_TUNNEL_URL`, `_NAME` and `_TOKEN` and runs
`tunnelclient.Loop` with the box's whole edge as the handler
(`go tunnelLoop(e)`, `internal/host/agent.go:1026`).

`tunnelclient.Dial` (`internal/tunnelclient/tunnelclient.go:190-262`) opens
TLS to the hub's :443 with ALPN pinned to `http/1.1` (`:206-209`) and sends

    GET /register
    Authorization: Bearer <token>
    Carlos-Tunnel-Name: <fleet>/<label>
    Connection: Upgrade
    Upgrade: carlos-tunnel/1

(`:228-238`). The hub (`TunnelHub.ServeHTTP`, `internal/edge/tunnel.go:122-217`)
authenticates the name and token against its static map or the fleet
table (`:133-163`), checks the protocol token (`:172-176`), hijacks the
conn, writes its own 101 (`:197`), and then **inverts the roles**: the hub
becomes the HTTP/2 client (`http2.Transport{}.NewClientConn(conn)`,
`:202-203`) and the box serves HTTP/2 on the same conn
(`tunnelclient.Serve`, `tunnelclient.go:291-293`, a zero-value
`http2.Server`). The file's header records the choice: reverse h2 rather
than a WebSocket port of titogo's tunnel, because x/net already supplies
the mux, flow control and pings (`tunnel.go:1-8`).

So the tunnel's only multiplexer is HTTP/2. There is no mux of CARLOS's
own and no stream type besides an HTTP/2 request. Streams are opened by
the hub only: the box is the HTTP/2 server.

Liveness: the hub pings every 5 s with a 5 s deadline on fleet channels
(`tunnel.go:58-59`, `pingLoop` `:225-247`). A failed ping closes the raw
conn. A re-registration under the same name closes the old conn
(`:210-211`). Detach (`SetDynamicAuth`, `:314-324`) force-closes a channel
through `CloseChannel` (`:333-346`); rotation leaves it open.

### 3.2 Where the refusal happens

1. The hub's `ServeHTTP` sends a handshake down its upgrade branch
   (`internal/edge/edge.go:2117-2143`): `trackUpgrade`, `planUpgradeAdmit`,
   `rateAdmit` with a `slotWriter`, then `up.proxy.ServeHTTP`.
2. `up.proxy` for a fleet-placed row is `fleetProxy` (`edge.go:3243-3274`;
   bound at `:852-856` for `ArmForward` and `:922-926` for `ArmFleet`), or
   `tunnelProxy` for a `-tunnel` row (`:3187-3200`, bound at `:894-898`).
3. The stdlib reverse proxy strips hop-by-hop headers and adds back
   `Connection: Upgrade` and `Upgrade: websocket`
   (`net/http/httputil/reverseproxy.go:477-497`).
4. Its transport is `hub.transportFor(name)` (`tunnel.go:393-401`;
   `fleetProxy` reaches it at `edge.go:3258`), which calls
   `http2.ClientConn.RoundTrip`.
5. x/net refuses any request carrying `Upgrade`
   (`internal/httpcommon/request.go:299-301`, `checkConnHeaders`): "http2:
   invalid Upgrade request header".
6. `fleetProxy`'s ErrorHandler logs it, notes `CauseTunnel`
   (`tunnelCause`, `edge.go:642-647`) and answers a bare 502
   (`edge.go:3270-3272`).

The box never sees the request. This is true for every fleet-placed and
`-tunnel` route since the tunnel was written; 1a only made more of them.
`TestForwardUpgradeIsLimitedAtTheHub`
(`internal/edge/fleetforward_policy_test.go:175-197`) pins the 502.

### 3.3 Other users of the tunnel and its credential

| user | transport | direction |
|---|---|---|
| fleet and forward routes (`fleetProxy`) | HTTP/2 stream on the tunnel | hub to box |
| `-tunnel` routes (`tunnelProxy`, static channels such as an office box) | HTTP/2 stream on the tunnel | hub to box |
| the store door (`internal/edge/storedoor.go:1-20`, client `internal/fleetapi/fleetapi.go:46-126`) | ordinary HTTPS to the tunnel hostname, same bearer and `Carlos-Tunnel-Name` headers, `VerifyDynamic` (`storedoor.go:123`) | box to hub, separate connection |
| registration (`/register`) | HTTP/1.1, then the conn becomes the tunnel | box to hub |
| Plan 6 interactive sessions and fleet `carlos run` (not built) | a WebSocket the box dials to the console's box door, over ordinary HTTPS (`docs/superpowers/plans/2026-10-24-rootfs-apps-6-interactive.md:7`, `:54-59`) | box to console |

Nothing carries a bidirectional stream over the tunnel today. What
crosses is request and response: request bodies stream up, and response
bodies stream down with flushes (SSE works this way). No caller opens a
full-duplex stream.

### 3.4 One transport for three arms

`ArmForward`, `ArmFleet` and `ArmTunnel` all end in `transportFor`
(`tunnel.go:393-401`). A fix there serves all three, and nothing else in
the edge reaches a tunnel.

### 3.5 Request policy for an upgrade at the hub

From 1a's Task 5 (fleet public routes spec §4.8):

- `trackUpgrade` (`internal/edge/planthrottle.go:102-128`) wraps the
  request context in a cancel registered under the account, for an
  instance or a forward row on a plan-governed account.
- `planUpgradeAdmit` (`planthrottle.go:85-92`) refuses an awake-throttled
  account's upgrade with 429.
- `rateAdmit` (`internal/edge/ratelimit.go:124-131`) holds a slot until the
  101; `slotWriter.Hijack` gives it back (`ratelimit.go:231-240`).
- `CloseAccountUpgrades` (`planthrottle.go:132-141`) cancels those
  contexts. The agent calls it when an account becomes awake-throttled
  (`internal/host/agent.go:1054-1059`).
- The stdlib proxy closes the backend side of an upgraded connection when
  the request context is done (`reverseproxy.go:860-870`). That is the
  whole close mechanism: cancel the context, and the proxy closes
  `backConn`.
- That close is installed only once the proxy has hijacked the client.
  On a transport error the proxy returns at once (`reverseproxy.go:579-585`).
  A failing `ModifyResponse` closes the body before calling the error
  handler (`modifyResponse`, `:395-397`), on a 101 (`:590`) as on any
  response. On a 101 the proxy drops the response **without** closing
  its body when the upgrade types differ (`:842-845`), when the body is
  not writable (`:847-851`) or when the writer's hijack fails with
  `http.ErrNotSupported` (`:854-857`). Any other hijack error comes
  after the proxy has installed its body closer (`:860-870`, `:872-875`),
  so that body is closed. The edge's own wrappers turn a writer with no
  `Hijack` at all into a plain error (`countingWriter.Hijack`,
  `usagemeter.go:138-144`; `slotWriter.Hijack`, `ratelimit.go:235-242`),
  which takes the closing branch; they pass a real `Hijack`'s
  `ErrNotSupported` through unchanged. **(R3-1)** An ordinary response's body is closed by a defer
  (`:620`). **(R2-2)** What does always happen: `net/http` cancels
  the inbound request's context when `ServeHTTP` returns, hijacked or not
  (`net/http/server.go:2087-2089`). **(R1-2)**

Nothing ties an open upgrade to the tenancy that admitted it **(R1-1)**.
A forward row is refused once its account no longer owns its fleet
(`FleetServeEligible`, `internal/edge/fleetforward.go:69-76`), and the
next Reload swaps in a map without it (`edge.go:1208`, `:1234`). But
Reload cancels no request. `trackUpgrade` registers only plan-governed
accounts (`planthrottle.go:103-105`), and only the plans pass cancels
those. `FleetChannelAuth` lists active box credentials, not owners
(`internal/registry/fleets.go:636`), and `SetDynamicAuth` closes only
channel names that vanished (`tunnel.go:319-322`). Today this costs
nothing, because no upgrade crosses the tunnel. With rev 1's design, a
socket opened before an owner change would carry traffic for as long as
it stayed open.

The fleet edge exempts tunneled requests from the rate limit, plan
throttle, guard and request records (`fromTunnel`: `ratelimit.go:130`,
`planthrottle.go:60`, `edge.go:2027`, `reqrecords.go:64`).

Today `TestForwardPlanThrottleAndUpgradeClose`
(`fleetforward_policy_test.go:199-258`) can only show the close at the
instant of the handshake, because no socket stays open across the tunnel.

### 3.6 The gate on the fleet box

The hub does no gate work for a forward host (1a §4.8, R2-1). On the box,
`gate.Admit` runs before the upgrade branch (`edge.go:2083-2104`), so a
handshake without the cookie gets the gate's answer, and `Admit` strips
the cookie before the app.

### 3.7 What else an upgrade touches on a platform box

- Hijack passes through the usage meter (`countingWriter.Hijack`,
  `internal/edge/usagemeter.go:138-144`), the rate limit's `slotWriter`
  and the recorder. The meter counts the 101 and nothing after it.
- The activator counts an open socket as in flight, which keeps a
  hibernating instance awake (`internal/activator/activator.go:552-557`).
- A swap retires a generation: the edge closes the retiring pool's idle
  connections (`internal/edge/genproxy.go:185-188`), and the retiring
  process drains under its own SIGTERM, bounded by `actStopTimeout`
  (`internal/activator/swap.go:728-747`). A hijacked socket is not in a
  pool; it ends when the retiring process exits.
- The edge has no read or write timeouts, on purpose, so proxied
  WebSockets live (`edge.go:3940-3942`). On shutdown, hijacked
  connections are not drained; they die with the process and the client
  reconnects (`edge.go:4152-4161`).

### 3.8 Limits the tunnel already has

- Stream slots. The box's `http2.Server{}` advertises the x/net default of
  250 concurrent streams (`x/net/http2/server.go:62`, `config.go:101`).
  The hub has exactly one `ClientConn` per channel, and a request beyond
  the limit waits for a slot (`transport.go:1411-1413`). **250 open
  WebSockets on one box would freeze every other request to that box.**
- Flow control, hub to box. The box's receive windows are the server
  defaults: 1 MiB per stream and **1 MiB per connection**
  (`config.go:105-110`). Unread data on one stream holds connection
  window. **One upgraded socket whose app stops reading would pin the
  whole window and stall every request body on that tunnel.**
- Flow control, box to hub. The hub's receive windows are the transport
  defaults: 4 MiB per stream and 1 GiB per connection
  (`transport.go:42-47`). No head-of-line risk; memory at the hub is
  bounded per stream.

Neither of the first two bites today, because every stream is short. A
WebSocket is not.

### 3.9 Extended CONNECT in this x/net

x/net v0.60.0 has RFC 8441 on both sides, but turns it off by default for
the whole process (`http2/http2.go:42-49`, enabled only by
`GODEBUG=http2xconnect=1`, `:62-64`). The comment cites Go issue #71128:
with it on, browsers try WebSockets over HTTP/2 and break servers whose
WebSocket code cannot handle it. The box's public listener is such a
server.

## 4. Design

### 4.1 In one paragraph

An upgrade crosses the tunnel as **one ordinary HTTP/2 stream carrying the
HTTP/1.1 upgrade verbatim**. The hub sends the handshake as an HTTP/2
request with `Connection` and `Upgrade` replaced by one header,
`Carlos-Tunnel-Upgrade: <protocol>`, and a request body that stays open.
On the box, a small shim inside `tunnelclient.Mark` turns that back into
an HTTP/1.1 upgrade request and hands the box's edge a hijackable writer
built on the stream. The box's edge runs exactly the code it runs for a
platform client: gate, activator, reverse proxy to the app, 101, splice.
When the box's proxy hijacks, the shim answers the stream with HTTP/2
`200` plus `Carlos-Tunnel-Upgraded: 1`, and from then on the stream's
DATA frames are the raw bytes the box's proxy writes: first the app's
HTTP/1.1 101, then the WebSocket bytes. The hub reads that 101 off the
stream and hands its own reverse proxy a `101` response whose body is the
stream, so the hub's proxy hijacks the client and splices, as it does for
a local app. Both halves live in `internal/tunnelclient`, the leaf
package both sides already import. A box says it speaks this in its
registration, so an old box keeps today's 502 and no floor is needed.
Every stream is held by one reservation in the hub's open-upgrade
registry, which records the tenancy that admitted it, counts it against
the channel's cap, is released exactly once, and is closed by the first
Reload under which that tenancy no longer holds **(R1-1, R1-2)**.

### 4.2 Why this shape (options)

**Option A: RFC 8441 extended CONNECT over the existing tunnel.** The hub
sends `CONNECT` with `:protocol websocket`; the box answers 200; the
stream carries WebSocket frames.

- Needs `GODEBUG=http2xconnect=1` in the box's process, which is global
  (§3.9). That turns extended CONNECT on for the box's public listener
  too, the failure #71128 describes. The hub would need it as well.
- The handshake changes meaning. RFC 8441 drops `Sec-WebSocket-Key` and
  `Sec-WebSocket-Accept` and answers 200, not 101. The hub must
  synthesize a 101 and its own `Accept` for the browser, and the box must
  synthesize an HTTP/1.1 handshake with a fresh key for the app and check
  the app's `Accept`. Two translators, each a place to get the handshake
  subtly wrong.
- WebSocket only. Any other upgrade token still fails.
- Gains nothing over B: same stream, same flow control.

**Option B: the HTTP/1.1 upgrade carried verbatim in one HTTP/2 stream
(recommended).** As §4.1.

- No GODEBUG, no change to the box's public listener, no protocol
  version bump: the stream is an ordinary HTTP/2 request on the existing
  `carlos-tunnel/1` connection.
- The handshake is end to end. The browser's key reaches the app, the
  app's `Accept`, subprotocol (`actioncable-v1-json`) and extensions
  (`permessage-deflate`) reach the browser, and neither edge parses
  WebSocket frames.
- Both edges keep the stdlib proxy's own upgrade path unchanged: the hub
  sees a 101 with a read-write body, the box sees a hijackable writer.
  Gate, activator, swap and close behaviour on the box are the code
  platform boxes already run.
- Costs: one marker header pair with a trust rule (§4.4), and the flow
  control and slot work (§4.8), which any option needs.

**Option C: a dedicated upgrade channel.** For each upgrade, the hub asks
the box (over the tunnel) to dial a fresh TLS connection back to the hub
carrying a one-time ticket, and splices the client onto it. Or a second
long-lived raw mux (yamux) beside the HTTP/2 one.

- A TLS dial and a ticket round trip per socket, so slower handshakes
  and a new credential with its own replay and expiry rules.
- No head-of-line coupling with plain traffic, which is its one real
  advantage. §4.8 gets the same property inside one connection.
- The second-mux variant is a new protocol version on both ends and a
  second liveness story. That is the rewrite `tunnel.go:1-8` chose to
  avoid.

**Recommendation: B.** It is the smallest change that keeps the
handshake end to end and reuses, on both edges, the upgrade path every
platform app already runs.

### 4.3 The handshake, step by step

1. Browser to hub: HTTP/1.1 `GET /cable` with `Connection: Upgrade`,
   `Upgrade: websocket`, `Sec-WebSocket-*`, `Origin`, `Cookie`.
2. Hub `ServeHTTP`: guard, geo, forwarded key, lookup to the forward
   row, then the upgrade branch (§4.6): `trackUpgrade`,
   `planUpgradeAdmit`, `rateAdmit`, and (new) the **admission**: the
   request's host, path and the tenancy of the map entry it was
   dispatched on (`upstream.tenancy`, §4.6.1) go on the request context.
   Then `fleetProxy`.
3. Hub `fleetProxy.Rewrite` (unchanged, plus one scrub, §4.4): sets
   `X-Forwarded-*`, geo, `Host`, scrubs `Carlos-Purge`.
4. Hub `transportFor(name)` sees an upgrade (`Connection` carries the
   `Upgrade` token and `Upgrade` is set; the same predicate the stdlib
   proxy uses). It refuses one with no admission on its context (fails
   closed: an upgrade that did not come through step 2 never crosses),
   refuses a channel that did not advertise the capability (§4.9), and
   validates the `Upgrade` token (one RFC 7230 token, printable, at most
   64 bytes). None of these holds anything. Then it takes the
   **reservation** (§4.6.2): under the registry's lock, the tenancy is
   still current and the channel is under its cap, or it is refused.
   From here the reservation owns the stream, and `transportFor` calls
   `tunnelclient.RoundTripUpgrade(ctx, cc, req)` with the reservation's
   context.
5. `RoundTripUpgrade`:
   - clones the request; deletes `Connection` and `Upgrade`; sets
     `Carlos-Tunnel-Upgrade: <token>` (validated in step 4);
   - sets the body to the read end of a pipe (unknown length, so HTTP/2
     sends HEADERS without END_STREAM);
   - `cc.RoundTrip`.
6. Box: the HTTP/2 server hands the stream to `Mark`'s handler. The shim
   sees `Carlos-Tunnel-Upgrade`, deletes it, sets `Connection: Upgrade`
   and `Upgrade: <token>`, takes the request body for itself and gives
   the edge `http.NoBody` with `ContentLength` 0, and wraps the writer
   with `Hijack`.
7. Box `ServeHTTP` (unchanged): `fromTunnel` exemptions, gate (§4.5),
   upgrade branch, activator (a hibernating native instance wakes),
   reverse proxy to the app socket. The app answers 101.
8. Box proxy hijacks the shim's writer. The shim sets
   `Carlos-Tunnel-Upgraded: 1`, writes HTTP/2 `200`, flushes, and returns
   a `net.Conn` whose `Read` is the request body and whose `Write` is
   write-and-flush on the response. The proxy writes the app's 101 to it
   (`reverseproxy.go`, `res.Write(brw)`) and starts the splice.
9. Hub: `cc.RoundTrip` returns the `200` with the marker.
   `RoundTripUpgrade` reads one HTTP/1.1 response from the stream body
   (`http.ReadResponse`, header bytes capped at 64 KiB, 10 s deadline),
   requires `101` with the requested `Upgrade` token, and returns that
   response with `Body` set to an `io.ReadWriteCloser`: reads drain the
   buffered reader and then the stream, writes go to the pipe, `Close`
   releases the reservation (§4.6.2). It implements `CloseWrite` (ends
   the pipe, which sends END_STREAM) so the proxy's half-close reaches
   the box. A malformed, slow, oversized, non-101 or mismatched in-band
   response returns an error, and `transportFor` releases the reservation
   before returning it.
10. Hub proxy (unchanged): `ModifyResponse` runs on the 101
    (`reverseproxy.go:589`), the upgrade types match, it hijacks the
    browser's conn through `slotWriter` (the rate-limit slot goes back),
    writes the 101, and splices.

If the box answers without the marker (the gate's login page or 302, a
404, a 502 because the app is down, any refusal), step 9 returns that
response with its body wrapped so that `Close` releases the reservation,
and the hub's proxy copies it to the browser as an ordinary answer and
closes the body (`reverseproxy.go:620`). The browser's WebSocket fails
exactly as it would against a platform box.

### 4.4 Headers

Hub to box, on the HTTP/2 request:

| header | handling |
|---|---|
| `Connection`, `Upgrade` | removed by `RoundTripUpgrade`; the token travels as `Carlos-Tunnel-Upgrade` (HTTP/2 forbids both) |
| other hop-by-hop (`Keep-Alive`, `TE`, `Transfer-Encoding`, `Proxy-*`, `Trailer`) | already removed by the stdlib proxy (`reverseproxy.go:482`) |
| `Sec-WebSocket-Key`, `-Version`, `-Protocol`, `-Extensions`, `Origin` | passed unchanged: end to end between browser and app |
| `Cookie`, `Authorization` | passed unchanged; the box's gate reads and strips its cookie (§4.5) |
| `X-Forwarded-For`, `-Host`, `-Proto`, geo, the forwarded proof | as for any tunneled request today; the box's proxy recomputes `X-Forwarded-*` for the app (§4.4.1) |
| `Host` / `:authority` | the public name, as `fleetProxy` sets it (`edge.go:3249-3250`) |
| `Carlos-Tunnel-Upgrade`, `Carlos-Tunnel-Upgraded` arriving **from the client** | **deleted** in `fleetProxy` and `tunnelProxy` `Rewrite`, beside `scrubInboundPurgeHeader`, on every request |

Box to hub: HTTP/2 `200` with `Carlos-Tunnel-Upgraded: 1` and no other
meaning; everything the app said is in the in-band 101 (`Sec-WebSocket-Accept`,
`Sec-WebSocket-Protocol`, `Set-Cookie`, and so on). On a response the box
did not hijack, the shim deletes any `Carlos-Tunnel-Upgraded` the app set,
so an app cannot make the hub read its body as a 101.

**The trust rule, stated once.** A stream leaving the hub carries
`Carlos-Tunnel-Upgrade` if and only if the hub's upgrade branch admitted
the request. It holds because:

- `RoundTripUpgrade` is the only writer of the header, and `transportFor`
  calls it only for a request the stdlib proxy marked as an upgrade and
  that carries the upgrade branch's admission on its context (§4.3 step
  4), holding a reservation;
- the stdlib proxy marks a request as an upgrade on the same predicate
  as `isUpgradeRequest` (`Connection` token `Upgrade`, every line;
  `edge.go:2286-2293`, `reverseproxy.go:828-833`), so such a request
  went through the upgrade branch;
- the scrub above removes a client's copy before `Rewrite` returns, so a
  plain GET carrying the header reaches the box as a plain GET.

Without the scrub, a client could open a socket that skipped
`trackUpgrade`, `planUpgradeAdmit` and the cap. The marker grants nothing
on the box that a real `Upgrade` header would not: the box exempts
tunneled requests from limits either way. The shim honours the header
only on the tunnel's serving path (`Mark`); on the box's public listener
it is an ordinary header, and the box's edge deletes it from every
inbound request so no app ever sees it.

#### 4.4.1 What the app sees

The box's proxy deletes inbound `X-Forwarded-*` and recomputes them
(`setForwarded`, `homemap.go:1428-1446`): `X-Forwarded-Host` is the public
name and `X-Forwarded-Proto` comes from the tunnel conn's TLS state
(`x/net/http2/server.go:336-338`, `:2207-2209`): `https`, because the box
dialed TLS. Action Cable accepts a handshake when `Origin` equals the
request's scheme and host (`allow_same_origin_as_host`), so this is
load-bearing for any Rails app without `config.assume_ssl`. The shop sets
`assume_ssl` (`examples/rails-shop/config/environments/production.rb:28`);
the witness (§8.2) checks the general case. Upgrades get exactly the
headers plain tunneled requests get. §10.1 notes the pre-existing gap
in the client address (#476).

### 4.5 The gate cookie

Unchanged and end to end. The cookie is host-only and `Secure` for the
public name (1a §4.8). The browser sends it on the handshake; the hub
passes it; the box's `gate.Admit` runs before the box's upgrade branch
(`edge.go:2083-2104`) and strips it. A handshake without it gets the
gate's answer as an ordinary response (§4.3, last paragraph), never a
101. The witness logs in through the hub and then upgrades.
The tunnel arm now passes the login through too, but only when the login's target is the tunnel row itself: the hub resolves `next` as for any gated host, and a `POST /.carlos/gate` goes down the tunnel to the box only when `next` selects that ungated `-tunnel` row (`loginPassesThrough`, Task 6 fix rounds 1 and 2); a prefix target's gate judges its own login at the hub, an ungated non-tunnel target answers 404, and a `-tunnel` row gated at the hub judges its login itself.

### 4.6 One enforcement point, and `CloseAccountUpgrades` on a real socket

The hub's upgrade branch does not change: `trackUpgrade`,
`planUpgradeAdmit` and `rateAdmit` already apply to forward rows (1a
Task 5). What changes is that the proxied call no longer fails, so the
request context registered by `trackUpgrade` now lives as long as the
socket.

The close path for an awake-throttled account:

1. The agent calls `CloseAccountUpgrades(account)` (`agent.go:1054-1059`);
   it cancels every registered context (`planthrottle.go:132-141`).
2. The hub's proxy sees the context done and closes `backConn`
   (`reverseproxy.go:860-870`), which is `RoundTripUpgrade`'s body. The
   reservation's backstop (§4.6.2) fires on the same cancel, so the close
   does not depend on the proxy having reached its splice.
3. That `Close` releases the reservation, whose release cancels the
   stream's context, closes the pipe and closes the stream's response
   body, which resets the stream (`RST_STREAM CANCEL`). The hub's splice
   ends and its deferred `conn.Close()` closes the browser's socket.
4. On the box the reset cancels the stream's request context and fails
   the shim's `Read`. The box's proxy, in the same handler, closes the
   app's socket the same way (`reverseproxy.go:860-870`) and returns, and
   the handler's return ends the stream.

So one cancel at the hub closes the browser's socket, the stream and the
app's socket. The witness checks all three, the app side within 2 s.

The per-channel cap (§4.8) is checked when the reservation is taken,
after the upgrade branch has admitted the request. A refusal there is 503
(§4.8), and the rate-limit slot it held is released by the handler's
deferred release as for any refused request.

The box keeps exempting tunneled requests, unchanged. Nothing on the box
enforces anything new.

#### 4.6.1 Tenancy: a socket never outlives what admitted it **(R1-1)**

`trackUpgrade` covers only plan-governed accounts, and only the plans
pass ever cancels it (§3.5). Ownership needs its own rule, for every
account.

**What is recorded.** Reload already decides, per host, whether and
where a row goes through a tunnel (`FleetArmVerdict`, `DispatchArm`,
`edge.go:795`, `:840`). Each upstream it builds for `ArmForward`,
`ArmFleet` or `ArmTunnel` gains a `tenancy` value:

    tenancy{Arm, Account, App, Fleet, Tunnel}

`ArmForward` and `ArmFleet` take `Account`, `App` and `Fleet` from
`verdict.Arm[host]` (`FleetServed`, `fleetforward.go:205`), the same
value that picks the proxy's fleet; `ArmTunnel` takes the row's
`Account`, `App` and `Tunnel`. The alias and platform-alias folds copy
the source's upstream, so an alias carries its source's tenancy, which
is where it goes. Other arms carry none.

**The registry.** The hub's `Edge` owns one `openUpgrades`: a mutex,
reservations by host, and an open count per `tunnelConn`. A reservation
records the request's host and path, the tenancy it was admitted under
(from the admission, §4.3 step 2), and the channel connection it rides.

**The rule.** A reservation is current while
`e.lookupUpstreamPath(host, path)` on the current map (the same lookup
the request was dispatched by, `edge.go:1574`) finds an upstream whose
`tenancy` equals the recorded one. Owner change, a move to another fleet,
a different app or account at the host, the row gone, refused, or
re-pointed to another `Tunnel`: each makes the comparison fail. A Reload
that changes nothing about the host leaves it current, so the frequent
reloads of a busy registry close nothing.

**One place: the reload mutex (R2-1).** Rev 2 synchronised the sweep
with admission but left publication outside any lock. `Reload` has no
serialisation today and several callers (§4.6.3), so a slow Reload A
built from an older registry read could publish its map after a newer
Reload B had published a revoking one; both sweeps would then judge
against A's stale map, and the watcher, which ran B, would record the
new fingerprint as handled (`edge.go:2873`) and never reload again for
it.

Rev 3 adds `e.reloadMu`, a `sync.Mutex` taken as the first statement of
`Reload` and held until it returns: through every registry read
(`List`, `FleetChannelAuth`, `ListFleets`, `ListRegional`; `edge.go:730`,
`:781-785`, `:1202`), the build and the folds, `SetDynamicAuth`
(`:1212`), the prober sync, the map swap (`:1234`), the activator
reconcile that follows it, and the new `sweepUpgrades` call placed right
after the swap. Because the lock is inside `Reload`, every caller takes
it by construction: the startup reload in `New` (`:495`),
`EnableStatic`'s (`:4202`), `enableTunnelsFromEnv`'s (`:4247`), the
watcher (`:2865`), SIGHUP (`:3919`) and the layout pass through
`layoutReload` (`internal/host/agent.go:1038`). A guard test (§8.2 case
19) keeps `e.upstreams.Store` at exactly one call site, inside `Reload`,
after the lock.

What it buys: Reloads run one at a time, each reads the registry after
the previous one published, and the registry reads that decide tenancy
are fresh connections (`List`, `registry.go:1092-1115`;
`FleetChannelAuth` and `ListFleets` over `freshFleetsConn`,
`fleets.go:286`, `:631`). So maps are published in the order their snapshots
were read, the map current after any Reload is at least as new as that
Reload's own read, and the sweep that follows each swap judges every
open socket against it. The cost: Reloads wait for each other. Requests and
admission never take `reloadMu`, so serving does not wait on a Reload.

**Synchronised with admission.** The sweep takes the upgrade registry's
mutex (`openUpgrades.mu`), checks every reservation against the map now
current, and removes every one that is no longer current. Taking a
reservation (§4.3 step 4) does its tenancy check under the same mutex
against `e.current()`. For any admission racing a Reload: either the
reservation was inserted before that Reload's sweep took the lock (the
sweep judges it against the new map), or it is taken after the swap (its
own check reads the new map). No reservation can be admitted against a
map older than the latest swap once that swap's sweep has run, and no
older map can be swapped in afterwards, because the next swap belongs to
a later Reload with a later read. A request dispatched on the old map
and reserving after the swap is refused at reservation: 502, cause
`tunnel`, and the box sees nothing.

The sweep removes stale reservations under `openUpgrades.mu`, then
releases them after dropping it, each on its own goroutine: `release()`
closes streams, and network teardown must never run under a lock or
hold up a Reload. A removed reservation is no longer counted as current
by anything; its socket closes within the §4.6 bound.

**The watcher's bookkeeping.** `Watch` already records a fingerprint as
handled only when its own `Reload` returns nil (`edge.go:2856-2873`).
With the lock, that return means its Reload has swapped and swept. The
fingerprint is read before the Reload takes the lock and reads the
registry (`:2839`), so the state it names is never newer than the map
that Reload published. A newer write moves the fingerprint, and the next
tick reloads. A failed Reload records nothing and the next tick retries,
as today.

**Lock order.** `reloadMu` is outermost. Under it, `Reload` takes, one
at a time and never nested in each other, `TunnelHub.mu` (inside
`SetDynamicAuth` and `CloseChannel`; the raw close already runs outside
it, `tunnel.go:333-346`), the existing prober and activator locks it
already takes today, and `openUpgrades.mu` (the sweep). Admission
(`transportFor`) takes `TunnelHub.mu` to find the connection and read
its caps, drops it, then takes `openUpgrades.mu`; it never takes
`reloadMu`, and nothing is called under `openUpgrades.mu` but map
operations and `lookupUpstreamPath`, which is lock-free over the
atomically loaded map (`edge.go:1574-1576`). `release()` takes
`openUpgrades.mu` alone. The plan-tracking mutex `e.upgradesMu`
(`edge.go:360`) is separate: `CloseAccountUpgrades` cancels contexts
under it, and `context.AfterFunc` runs each reservation's `release` on
its own goroutine, so the two are never held together. No path holds
`openUpgrades.mu` or `TunnelHub.mu` while waiting for `reloadMu`, so the
new edge in the lock graph cannot close a cycle. The layout pass calls
`Reload` from inside its own serialisation (`internal/layout/pass.go:882-891`,
`:1270-1277`) as it does today; `Reload` takes no layout lock, so that
order is unchanged.

**Channel changes.** Reload applies `SetDynamicAuth` before the swap
(`edge.go:1212`), under the same lock, so the same sweep follows every
detach and rotation.
A detach also closes the channel itself (`tunnel.go:319-322`), which
ends every stream on it (§4.7). A rotation closes nothing by itself:
a socket on the old connection stays only while its host is still
served for the same tenancy, which is what the controller's ruling asks.

**Bound.** The registry change that ends a tenancy (the console writes
the fleets table, the record pass rewrites or deletes the row) moves the
fingerprint, the edge's 2 s watch reloads (`edge.go:2822-2850`), and the
sweep closes the socket in that Reload. The close itself is the §4.6
path from step 3, so both endpoints see it within one round trip. The
witness asserts both endpoints closed within 2 s of a direct Reload and
within 5 s of the registry write with the watch running.

#### 4.6.2 The reservation: one object, released exactly once **(R1-2)**

Rev 1 released the cap through the upgraded body's `Close`. The stdlib
proxy does not close that body on several paths (§3.5), and an ordinary
refusal has no upgraded body at all, so slots would leak to a permanent
503.

One object, `upgradeReservation`, created only by `transportFor` (§4.3
step 4) and owned by it:

- **taken** under the registry mutex: tenancy current, channel under
  its cap; inserted into the registry and counted against the channel;
  given its own cancelable context for the stream;
- **released** by `release()`, guarded by `sync.Once`: cancel the stream
  context, close the pipe and the stream's response body if any (which
  resets the stream), remove from the registry, decrement the channel's
  count. Every caller of `release()` may be redundant; only the first
  acts.

Who calls `release()`, by terminal path:

| path | released by |
|---|---|
| validation error, no admission, old box | nothing taken (refused before reserving) |
| tenancy stale or channel at cap | nothing taken (refused inside the mutex) |
| transport error (`cc.RoundTrip` fails, channel gone) | `transportFor`, before returning the error |
| malformed, oversized, slow, non-101 or mismatched in-band response | `transportFor`, before returning the error |
| ordinary refusal or any response without the marker | the wrapped body's `Close`, which the proxy defers (`reverseproxy.go:620`) |
| 101, then the socket closes | the upgraded body's `Close` (proxy, `reverseproxy.go:860-870`) |
| `ModifyResponse` fails, on a 101 or any other response **(R2-2)** | the body's `Close`: the proxy closes it before its error handler (`reverseproxy.go:395-397`) |
| 101 dropped by the proxy with its body open: the writer's `Hijack` returns `http.ErrNotSupported` (`reverseproxy.go:854-857`) **(R3-1)** | the backstop |
| 101 with any other hijack error, including the edge wrappers' error for a writer with no `Hijack` (`usagemeter.go:138-144`) | the body's `Close`: the proxy installed its closer first (`reverseproxy.go:860-870`, `:872-875`) |
| 101 dropped for an upgrade-type mismatch or a body that is not writable (`:842-851`) | not reachable from this transport: `RoundTripUpgrade` refuses a mismatched token itself (§4.3 step 9, released by `transportFor`) and always returns a writable body; the backstop would cover them if it were |
| the sweep (§4.6.1), `CloseAccountUpgrades`, client gone | the sweep calls it on its own goroutine after removing the reservation; the others through the backstop |

The **backstop**: when the reservation is taken, `transportFor` registers
`context.AfterFunc(req.Context(), r.release)` on the inbound request's
context, and stops it on release. `net/http` cancels that context when
the hub's `ServeHTTP` returns, hijacked or not
(`net/http/server.go:2087-2089`), and the hub's `ServeHTTP` for an
upgrade returns only when the socket is over. So every path ends in
`release()` no later than the end of the request, whatever the stdlib
proxy did with the response.

The channel's count is keyed by the `tunnelConn` pointer, so a replaced
connection's streams, which fail and release, decrement the old entry,
which is deleted at zero. Nothing is ever counted against a connection
that did not carry it.

Test (§8.2 case 12): 200 failed attempts on one channel, mixing every
terminal path above, then a successful upgrade on the same channel, with
the channel's count asserted 0 between them.

#### 4.6.3 Every path that publishes or reads the map, against the registry **(R2-1)**

The author's sweep of this fault family on `65fd8060`, so round 3 judges
the whole set rather than one interleaving.

| path | what it does to the map or the registry | how it stands |
|---|---|---|
| `New`'s startup `Reload` (`edge.go:495`) | builds and swaps the first map | under `reloadMu`; no listener yet, so no socket exists |
| `EnableStatic` (`:4202`) and `enableTunnelsFromEnv` (`:4247`) | rebuild at startup | under `reloadMu`, like every Reload |
| `Watch` (`:2822-2876`) | fingerprint, then `Reload`, then records it | under `reloadMu`; records only after its own Reload swapped and swept (§4.6.1) |
| SIGHUP (`:3915-3925`) | `Reload` | under `reloadMu` |
| the layout pass (`internal/host/agent.go:1038`, `layoutleg.go:291`, `layout/pass.go:891`, `:1277`) | `Reload` after a move commits | under `reloadMu`; its own lock is outside and `Reload` never takes it |
| `e.upstreams.Store` (`edge.go:1234`) | the only publication | one call site, inside `Reload`; guard test §8.2 case 19 |
| `SetDynamicAuth` (`edge.go:1212`, `tunnel.go:314-324`) and `CloseChannel` (`:333-346`) | detach closes a channel; rotation swaps hashes | called only from `Reload`, under `reloadMu`; the sweep after the swap judges every socket |
| tunnel registration (`TunnelHub.ServeHTTP`, `tunnel.go:209-216`) | replaces a channel's connection | touches no map; the old connection's streams end and release (§4.6.2); tenancy does not name a connection, so a re-registered box is judged as before |
| the fingerprint (`registry.go:3815-3960`) | decides whether the watcher reloads | covers the routes' account, app, region and tunnel columns, the fleets table's owner and the fleet boxes' tokens and status, so every tenancy change moves it |
| registry reads inside `Reload` | the snapshot | `List`, `FleetChannelAuth` and `ListFleets` open fresh connections (`registry.go:1092-1115`, `fleets.go:286`, `:631`). `ListRegional` reads the long-lived handle (`registry.go:3554`) and can be stale; that is pre-existing and cannot re-authorise a tenancy, because regional rows only copy or deny entries already in the map and `refusedHosts` removes every refused host after that fold (`edge.go:1208`) |
| request dispatch (`ServeHTTP`, `lookupUpstreamPath`) | reads the current map without a lock | may dispatch on a map about to be replaced; harmless, because the reservation re-checks under `openUpgrades.mu` (§4.6.1) |
| admission (`transportFor`) | re-checks tenancy | under `openUpgrades.mu`, never `reloadMu` |
| `CloseAccountUpgrades` (`planthrottle.go:132-141`) | cancels plan-tracked contexts | under `e.upgradesMu` only; releases run through the backstop on their own goroutines |
| the edges-file writer and the alias pass | compute `FleetArmVerdict` from their own listings | publish nothing that serves; no socket depends on them |
| hub restart | a new process | its registry of open upgrades starts empty, and every old socket died with the old process (§4.7) |

Found by the sweep and fixed above: the unserialised `Reload` (R2-1).
Found and left, as pre-existing and harmless to this invariant:
`ListRegional`'s long-lived handle. Nothing else publishes or reads the
map relative to the registry.

### 4.7 Lifetimes: what closes an upgraded socket

| event | what happens | bound |
|---|---|---|
| browser closes | hub splice reads EOF; `CloseWrite` on the stream sends END_STREAM; the box's proxy reads EOF and half-closes the app socket; the app closes; the box handler returns; the hub's other copy ends | the app's close handshake |
| app closes (including a retiring generation's process exiting after SIGTERM in a swap or overlap deploy) | the box's proxy reads EOF; the handler returns; the stream ends; the hub reads EOF and closes the browser's socket | `actStopTimeout` for a retiring generation, as on a platform box |
| `CloseAccountUpgrades` | §4.6 | one round trip |
| tunnel dies (ping failure, network, the box's agent restarts) | the hub's raw conn closes, every stream on it fails, each hub splice ends and closes its browser; on the box every handler's body read fails and each proxy closes its app socket (or the process is gone) | about 10 s for a silent death (fleet ping cadence, `tunnel.go:58-59`); immediate for a reset |
| re-registration under the same name (`tunnel.go:210-211`) | the old conn is closed: as tunnel death | immediate |
| detach (`SetDynamicAuth` to `CloseChannel`) | as tunnel death. Revocation reaches open sockets too | immediate |
| rotation | the Reload that applies it sweeps (§4.6.1); a socket whose host is still served for the same tenancy stays on the old conn until the box redials, as plain traffic does | the box's next redial |
| owner change, move to another fleet, row trashed or gone, row re-pointed **(R1-1)** | the Reload that stops serving the host for that tenancy sweeps its reservations (§4.6.1); each release resets its stream, the hub closes the browser and the box closes the app socket | 2 s watch plus one round trip |
| hub restart (edge roll) | hijacked browser sockets and the tunnel conn die with the process (`edge.go:4152-4161`: neither `Shutdown` nor `Close` touches hijacked conns, `net/http/server.go:3115-3116`, `:3162-3165`, so it is the process exit that ends them); boxes see the tunnel's TCP close, close their app sockets as above and redial | the hub's restart; boxes redial in 0.25 to 2 s (`tunnelclient.go:42-44`) |
| fleet dark | a new handshake gets 503 `Retry-After: 2` (`errFleetDark`), as plain requests do | |

Action Cable's client reconnects on its own with backoff, so every row
above recovers without a page reload.

Counters never leak: every row above ends in the reservation's
`release()`, at the latest through its backstop when the hub's request
ends (§4.6.2). **(R1-2)**

Hibernation on the box is unchanged: an open socket is in flight for the
activator (§3.7), as on a platform box. The hub never manages a forward
row.

### 4.8 Backpressure and limits

Three numbers, and the invariant they keep: **open upgraded sockets alone
can never take the stream slots or the connection window that the box's
plain requests need.**

1. **Stream slots.** `tunnelclient.Serve` sets `MaxConcurrentStreams`
   explicitly to 250 (today's default, pinned so a library change cannot
   move it). The hub caps open upgrade streams **per channel connection
   at 128**. Plain requests always have at least 122 slots. The 129th
   upgrade gets 503 with `Retry-After: 5`, cause `tunnel_busy` (§7). The
   cap is per box, so a fleet's ceiling is 128 times its connected boxes.
2. **Hub-to-box window (box receive).** `tunnelclient.Serve` keeps the
   per-stream window at today's 1 MiB and raises the per-connection
   window from 1 MiB to **160 MiB** (`>= 128 x 1 MiB + 32 MiB`). A stalled
   socket holds at most its own 1 MiB; 128 stalled sockets still leave
   32 MiB for everything else. Box memory is spent only for bytes
   actually buffered, and only an app that stops reading its own sockets
   can make the box buffer them.
3. **Box-to-hub window (hub receive).** Unchanged: 4 MiB per stream,
   1 GiB per connection. 128 sockets whose browsers stop reading cost the
   hub at most 512 MiB for that channel. That is no worse than today's
   250 slow plain downloads (1 GiB), so v1 leaves it (controller's call,
   §11).

Why 128 and not more: raising the slot count above 250 raises the hub's
worst case in point 3 for plain and upgraded traffic alike. 128 keeps
every existing worst case where it is (controller's call, §11).

**The constants and their invariant (R1-4).** Four named values, one
place each: `tunnelclient.MaxStreams` (250), `tunnelclient.StreamWindow`
(1 MiB), `tunnelclient.ConnWindow` (160 MiB) on the box, and the hub's
`tunnelUpgradeCap` (128). The guarantee holds exactly when

    tunnelUpgradeCap < MaxStreams
    ConnWindow >= tunnelUpgradeCap x StreamWindow + PlainHeadroom   (PlainHeadroom = 32 MiB)

A unit test asserts both over the production values, so a change to any
one that breaks them fails the gate. What the guarantee says, precisely:
with the cap's worth of upgraded streams open on one channel and every
one of their apps not reading, (a) at least `MaxStreams - cap` streams
remain for plain requests, (b) at least `PlainHeadroom` of connection
credit remains for plain request bodies, so a plain upload completes,
and (c) each stalled socket's client is pushed back by flow control,
with the bytes held by the hub and box processes per stalled socket
`<= StreamWindow + 4 MiB`, measured by subtracting the kernel's send and
receive queues, so nothing on either edge buffers without bound. §8.2
case 13 proves (a) to (c) at the production values, not only scaled
down.

Known limit: the kernel's own TCP queues are outside this bound, as for
any proxy. Linux autotuning grows a stalled client's send queue toward
`tcp_wmem` and the hub's receive queue toward `tcp_rmem`. On loopback
this was measured at about 10 MiB per stalled socket, and about 950 MB
across 128. These queues are capped system-wide by `tcp_mem`.

Idle timeouts: none, as on every edge today (`edge.go:3940-3942`). Dead
peers are covered by the tunnel's 5 s pings on the box side and TCP
keepalive on the hub's listener on the browser side, and Action Cable
pings every 3 s anyway.

The rate limit's slot is held only until the 101 (§3.5), so an open
socket does not count against the app's request concurrency, as on a
platform box.

### 4.9 Old boxes: a capability on registration

The box adds one header to `/register`:

    Carlos-Tunnel-Caps: upgrade/1

The hub records it on the `tunnelConn` (`tunnel.go:72-79`, set at `:213`).
`transportFor` sends an upgrade only to a conn that advertised it. Every
other combination behaves exactly as today:

| hub | box | an upgrade to that box |
|---|---|---|
| old | old | 502 |
| old | new | 502 (the old hub ignores the header and x/net refuses as today) |
| new | old | 502, cause `tunnel_upgrade_unsupported` (§7), logged per channel through the edge's `logThrottled` (the first occurrence, then every 300th; plan ruling P-1) |
| new | new | 101 |

The channel picked for an upgrade is the one `fleetChannelFor` picks for
any request (bound box, else the first connected box). An upgrade is
never steered to a different box because the bound one is old: a socket
should land where the page came from.

The `carlos-tunnel/1` token does not change. The header is additive in
both directions (AGENTS.md: wire-shape changes are additive), so no
release floor is needed.

### 4.10 Where the code goes

- `internal/tunnelclient` (leaf package, stdlib plus x/net only, as its
  header requires, `tunnelclient.go:1-14`):
  - `RoundTripUpgrade(ctx context.Context, cc *http2.ClientConn, req *http.Request) (*http.Response, error)`,
    the hub half (it opens and parses; it owns no slot);
  - the shim inside `Mark` (`tunnelclient.go:279-288`), the box half;
  - `Dial` sends `Carlos-Tunnel-Caps` (`:228-238`);
  - `Serve` builds its `http2.Server` from `MaxStreams`, `StreamWindow`
    and `ConnWindow` (§4.8, `:291-293`).
- `internal/edge/tunnel.go`: `tunnelConn` gains `caps`; `ServeHTTP`
  records them; `transportFor` branches on an upgrade, checks admission,
  caps and token, takes the reservation, calls `RoundTripUpgrade`, and
  releases on its own error paths.
- `internal/edge/upgrades.go` (new): `openUpgrades`, `upgradeReservation`
  (take, `release` once, backstop), `tenancy`, and `Edge.sweepUpgrades`
  **(R1-1, R1-2)**.
- `internal/edge/edge.go`: `Edge` gains `reloadMu`; Reload takes it
  first and holds it to the end **(R2-1)**, with nil-by-default test
  hooks at `enter`, `afterRead`, `beforePublish`, `afterPublish` and
  `afterSweep`, and `Watch` a test tick channel and record hooks
  (**R3-2**, §8.2 case 18); sets `upstream.tenancy` in
  the three tunnel arms and calls `sweepUpgrades` right after the map
  swap (`:1234`); the upgrade branch puts the admission on the context;
  `fleetProxy` and `tunnelProxy` scrub the two marker headers in
  `Rewrite`, and their error handlers answer the new sentinels (§7);
  `ServeHTTP` deletes `Carlos-Tunnel-Upgrade` from inbound requests.
- `internal/apperr/availability.go`: two causes (§7).
- No change in `internal/host`: `tunnelLoop` already passes the edge to
  `tunnelclient.Loop`, which applies `Mark`.

The edge's acceptance test can drive the real client loop because
`tunnelclient` is a leaf (`tunnelclient.go:8-14`), so both halves are
tested together through production wiring (§8.2).

## 5. Provider boundary

No cloud API. The tunnel, the hub and the box are provider-neutral
today, and this changes only bytes on an existing connection. A
self-hosted deployment with a MinIO bucket and no AWS gets the same
behaviour.

## 6. Request budget

Steady state, per box per day, nothing changing: **zero** added bucket
requests on every box, hub and fleet box alike. The capability travels in
the registration handshake, the counts live in memory, and no new object
is read or written. No reader, no poll, no change-index scope.

Test: the witness (§8.2) wires a counting store into both edges and
asserts that a full upgrade lifecycle (handshake, 100 messages each way,
a throttle close, a tunnel drop) adds zero store calls over a run with
plain requests only.

## 7. Census, copy and docs

Census. `internal/edge` and `internal/tunnelclient` are both in the root
binary's scope (`GOOS=linux go list -deps .` lists both, checked on
`65fd8060`), so `TestPlan14RootReadCensus` fails on this branch and needs
a card. Expected classes:

- `body`: `TunnelHub.ServeHTTP`, `TunnelHub.transportFor`, `fleetProxy`,
  `tunnelProxy`, `Edge.ServeHTTP` (one header delete, the admission),
  `Edge.Reload` (the reload mutex, tenancy on three arms, the sweep
  call), `tunnelclient.Dial`,
  `tunnelclient.Serve`, `markedHandler.ServeHTTP`;
- `new`: `tunnelclient.RoundTripUpgrade` and its conn type, the shim's
  writer and conn, the window and stream constants, `openUpgrades`,
  `upgradeReservation`, `tenancy`, `Edge.sweepUpgrades`, the error
  sentinels;
- `envelope`: `internal/edge`, `internal/tunnelclient`,
  `internal/apperr`;
- no `reads`: nothing reads a file or root-owned state. The edge runs as
  the agent, and the only new input is bytes on the tunnel, which the box
  already trusts the hub for and the hub already trusts the box for (1a).

What the card shows for `internal/tunnelclient` (Task 1, `make
census-card`): the envelope re-pinned, and one `new` unit,
`upgrade.go:upgradedConn.Read`, with `reads +file:Read ×2`. That is the
scanner matching the name `Read`: the method reads the stream's HTTP/2
request body (the hub's bytes, `c.body.Read`), not a file or root-owned
state, so "no `reads`" above stands. The `body` units listed above for
this package (`Dial`, `Serve`, `markedHandler.ServeHTTP`) and the other
new declarations (`ServeWith`, `ValidUpgradeToken`, `Limits`, the shim's
writer, the constants) have no census row because they read nothing;
their changes are covered by the envelope re-pin, which the reviewer
reads function by function.

Task 2 adds one more `new` unit for the same reason:
`upgrade.go:UpgradeConn.Read`, with `reads +file:Read ×2`. It reads the
bytes that came with the in-band 101 from memory, then the stream's
HTTP/2 response body (the box's bytes, `c.body.Read`): no file and no
root-owned state, so "no `reads`" still stands. `RoundTripUpgrade`, the
rest of `UpgradeConn` (`Write`, `CloseWrite`, `Close`),
`ErrUpgradeHandshake`, `MaxUpgradeHeaderBytes` and
`UpgradeHandshakeTimeout` read nothing and have no row; the envelope
re-pin covers them.

Task 3's card adds two units in `internal/edge` and re-pins its envelope:

- `body` `Edge.ServeHTTP`: one header delete
  (`r.Header.Del(tunnelclient.UpgradeHeader)`); read sites unchanged (29).
- `reads` `Edge.Reload`: `+registry:Account`, `+registry:App`,
  `+registry:Tunnel`. These are the `ArmTunnel` arm's tenancy, copied from
  the row `t` that `Reload` already lists (`t.Account`, `t.App`,
  `t.Tunnel`). They add no registry query and no file read. The
  `ArmForward` and `ArmFleet` tenancy comes from `FleetArmVerdict`'s
  `served`, which `Reload` already used to pick the fleet, so the card
  shows no read for it. So "no `reads`" above stands in substance: the
  class is the scanner naming three more fields of a row already in hand.
  The reload mutex and the sweep call are Task 4's and will show on its
  card.

`TunnelHub.ServeHTTP` (records `caps`), `TunnelHub.State` and
`transportFor` (now `channel`, which replaces `conn`), `NewTunnelHub`
(sets `upgradeCap`), `fleetProxy` and `tunnelProxy` (their `Rewrite` calls
the new `scrubTunnelMarkers`), and the new `upgrades.go` declarations
(`tenancy`, `upgradeAdmission` with `withUpgradeAdmission` and
`upgradeAdmissionFrom`, `openUpgrades`, `upgradeReservation` with
`attach`, `release`, `firstReleaser` and `openUpgrades.remove`,
`reserveUpgrade`, `tunnelUpgradeCap`, the four sentinels) read nothing.
They have no row, so the `internal/edge` envelope re-pin covers them. The
`internal/tunnelclient` envelope moves again for one condition in
`RoundTripUpgrade`: the marker counts only on a 200 (Task 2 review). The
seal is unchanged.

Task 4's card (`make census-card`) shows no new unit and no new class: the
same three rows as Task 3 (`body` `Edge.ServeHTTP`, read sites unchanged at
29; `reads` `Edge.Reload` with Task 3's `+registry:Account`, `App` and
`Tunnel`; the two `new` tunnelclient `Read` units) and the same two
envelopes re-pinned. What Task 4 changed, and why the card has no row
for it:

- `Edge.Reload`: the reload mutex (`e.reloadMu`, taken first, held to
  return), the five nil-in-production test hooks and the `sweepUpgrades`
  call right after the swap. No registry query, file or root-owned state
  is added: the hooks run only when a test sets `Edge.hooks`, and the
  sweep reads the map Reload has just built. The card's row for `Reload`
  stays Task 3's `reads`; the lock and the sweep call are the `body`
  change this section lists, which the scanner does not show separately
  for a unit already listed.
- `Edge.Watch`: a test tick channel in place of its ticker when
  `Edge.watchTick` is set, and the two record hooks around `last = fp`.
  It reads the same `Fingerprint` as before; no row.
- New, with no row because they read nothing: `Edge.sweepUpgrades` (map
  operations and `lookupUpstreamPath` under `openUpgrades.mu`, then one
  `release` goroutine per lost reservation), `reloadHooks`, the
  `reloadMu`, `hooks`, `reloadSeq` and `watchTick` fields, and the two
  `reserveUpgrade` seams (`openUpgrades.beforeReserve` and `afterInsert`).
  The `internal/edge` envelope re-pin covers them.
- Fix round 1 (Astra P1, pre-existing): `TunnelHub.ServeHTTP` checks a
  dynamic channel's credential again under `TunnelHub.mu` as it publishes
  the connection, and closes a refused one outside the lock;
  `VerifyDynamic` now does its lookup through `verifyDynamicLocked`, which
  that check shares; a test seam, `TunnelHub.afterAuth`, nil in
  production. They read only the in-memory credential set Reload already
  applies, so the card shows no row for them, and the envelope re-pin
  covers them.

The seal is unchanged. No overlay is proposed here (Task 9).

Task 5's card (`make census-card`) shows the same three rows as Task 4
(`body` `Edge.ServeHTTP`, read sites unchanged at 29; `reads`
`Edge.Reload`; the two `new` tunnelclient `Read` units) and re-pins one
more envelope, `internal/apperr`, as this section expected. What Task 5
changed, and why the card has no row for it:

- `Edge.ServeHTTP`: the upgrade branch puts the admission
  (`withUpgradeAdmission`, from the host, the path and `up.tenancy`, all
  already in hand) on a tunnel arm's request. The `body` row above; no
  read added.
- `Edge.EnableTunnels`: also sets `hub.edge = e` (P2-3). It reads
  nothing; the `internal/edge` envelope re-pin covers it.
- `TunnelHub.transportFor` and the new `roundTripUpgrade`,
  `channelRefusal`, `reservedConn`, `reservedBody` and `tunnelBusyBody`:
  an upgrade goes down a channel only with an admission, the box's
  capability and a valid token, under a reservation. They read the
  request, the in-memory channel and the registry of open upgrades; no
  file and no root-owned state, so no row.
- `tunnelProxy`, `fleetProxy` and the new `tunnelUpgradeError`: the
  error handlers answer the new sentinels (503 with TWS-C03, or 502) and
  note the cause. No read.
- `internal/apperr`: two cause constants and their descriptions
  (TWS-C01, TWS-C02). No read; the envelope re-pin covers them.

The seal is unchanged.

Task 6's card (fix rounds 1 and 2: the controller's rulings that a
login for an ungated `-tunnel` row passes through to its box, and only
when `next` selects that row itself, §4.5) changes two rows from Task
5's:

- `reads` `Edge.ServeHTTP`: `+file:ReadAll`, `+registry:Gate`,
  `+whole:Route`. For a login POST arriving on an ungated `ArmTunnel`
  row, the hub reads the request body itself (bounded by
  `gate.MaxFormBody`, the same bound the gated path applies, a 413 past
  it), parses it to resolve `next` exactly as for any gated host, and
  keeps the bytes. The `ReadAll` is of the visitor's request body, not a
  file; the `Gate` and `Route` reads are of the entry `Reload` already
  built. The kept bytes are handed on intact only when the pass-through
  below holds; otherwise the login goes on as before (a gated target's
  gate judges it here, an ungated non-forward target answers 404).
- `new` `loginPassesThrough(front, target)` (edge.go): `+registry:Gate`
  x2, `+registry:Host` x2, `+whole:Route` x4. True only when `front` is
  an ungated `ArmTunnel` row and `target`, the route `next` selected, is
  that same row (same host, same tenancy, still ungated). So a login
  reaches the route whose gate rendered its form: a prefix to another
  app is never sent down the front's tunnel (Astra Task 6 re-review 1,
  P1). Serving only: no file, no root-owned state, nothing opened or
  followed, no new channel or account selectable.

The other rows (`reads` `Edge.Reload`; the two `new` tunnelclient `Read`
units) and the seal are unchanged. No overlay is proposed here (Task 9).

The reviewer is Astra (Claude author), recorded on #280.

Copy. Two new cause descriptions in `internal/apperr/availability.go`
(shown where causes are shown today), and the 503 body for the cap:

| id | where | draft |
|---|---|---|
| TWS-C01 | `tunnel_busy` description | the fleet box has too many open connections |
| TWS-C02 | `tunnel_upgrade_unsupported` description | the fleet box runs a release that cannot carry WebSockets |
| TWS-C03 | 503 body on the cap | Too many open connections to this app's box. Try again shortly. |

They go through the copy review before they are written to any file.

Docs. None needed. The Rails guide already tells people to use Solid
Cable (`docs/site/rails.md:11`, `:45`); this makes that true for fleet
apps. `docs/site/plans.md:88` ("open live connections are closed") becomes
true for fleet apps too.

## 8. Tests

### 8.1 Unit, `internal/tunnelclient` (both halves over an in-memory h2 pair)

1. Round trip: the box shim sees `Connection: Upgrade` and
   `Upgrade: websocket`, no `Carlos-Tunnel-Upgrade`, `Body` empty; bytes
   flow both ways after a 101; `Sec-WebSocket-*` arrive unchanged.
2. No hijack: a 302, a 404 and a 502 from the box come back to the hub as
   ordinary responses with their bodies; an app-set
   `Carlos-Tunnel-Upgraded` is deleted.
3. Refusals before a stream opens: an `Upgrade` token that is not a
   token, or is over 64 bytes.
4. The in-band 101: over 64 KiB of headers, no 101 within 10 s, a non-101
   status, and a mismatched `Upgrade` token each end the stream and
   return an error (502 at the hub).
5. Close: `Close` on the hub's body resets the stream; the box's conn
   `Read` fails and its handler returns. `CloseWrite` delivers EOF to the
   box with the other direction still open.
6. Registration carries `Carlos-Tunnel-Caps: upgrade/1`. A raw x/net
   `Framer` client on `Serve`'s connection reads the server's first frames
   and checks two things separately **(R1-4)**: the SETTINGS frame carries
   `MAX_CONCURRENT_STREAMS` = `MaxStreams` (250) and `INITIAL_WINDOW_SIZE`
   = `StreamWindow` (1 MiB); and the connection-level WINDOW_UPDATE on
   stream 0 that follows raises the connection window by
   `ConnWindow - 65,535` (x/net sends the connection window this way, not
   in SETTINGS: `http2/server.go:798-801`).
7. The §4.8 invariant over the production constants.

### 8.2 The production-wired witness, `internal/edge`

One test, `TestTunnelWebSocketEndToEnd`, built like `forwardHubAndBox`
(`fleetforward_test.go:64`) but over TLS and with the real loop:

- **real hub**: `New` + `EnableTunnels` + `Reload`, the forward row minted
  through `PutForward`, served by an `http.Server` on a TLS listener (the
  production listener's shape, so hijack happens on a real TLS conn);
- **real tunnel**: `tunnelclient.Loop` (the loop the agent runs) dialing
  the hub over `https`, authenticated as a fleet box through the fleet
  table;
- **real fleet edge**: `New` with an instance row on a unix socket and a
  `Gate`, served by `Loop` exactly as `tunnelLoop` serves it;
- **a real WebSocket app**: an `x/net/websocket` server (already in the
  module) on that unix socket, speaking Action Cable's shape: it accepts
  only subprotocol `actioncable-v1-json`, accepts only when `Origin`
  equals `X-Forwarded-Proto + "://" + Host` (Action Cable's same-origin
  rule), sends `{"type":"welcome"}`, sends `{"type":"ping"}` on a short
  timer, answers `subscribe` with `confirm_subscription`, and broadcasts
  a message on a side channel the test triggers;
- **the client**: an `x/net/websocket` client against the hub's public
  name, with `Origin`.

Cases, each against the same scene:

1. Without the gate cookie: the handshake gets the gate's answer, not a
   101; the app saw nothing.
2. Log in through the hub (`POST /.carlos/gate`), then the handshake: 101
   with the app's `Sec-WebSocket-Accept` and `actioncable-v1-json`;
   welcome, pings, subscribe and confirm, a broadcast, and 100 echoes
   each way, byte for byte; the app never saw the gate cookie and saw
   `X-Forwarded-Proto: https`.
3. `CloseAccountUpgrades(owner)` returns 1 while the socket is open; the
   client sees the close and the app sees its socket closed within 2 s;
   a second call returns 0.
4. Plan throttle on: a new handshake gets 429 from the hub and the app
   sees nothing.
5. Rate limit: the hub's limit refuses the third handshake, and the box's
   lower limit never applies (the existing 1a scene, now with 101s).
6. The app closes the socket (a retiring generation's shape): the client
   sees the close.
7. Tunnel loss: cancel the box's `Loop` context; client and app both see
   their sockets close within the ping bound; after the loop restarts a
   new handshake succeeds.
8. Re-registration and detach close open sockets; rotation does not.
9. Hub restart **(R1-3)**. Closing the test server is not a restart:
   `Server.Close` and `Shutdown` leave hijacked connections open
   (`net/http/server.go:3115-3116`, `:3162-3165`), and both the tunnel
   (`tunnel.go:182`) and the public socket are hijacked. The witness
   serves the hub through a tracking listener that keeps every accepted
   `net.Conn`. "The hub dies" closes the listener and every accepted
   connection, hijacked ones included, which is what the kernel does at
   process exit. Asserted: the client's socket closes; the box's `Loop`
   sees its tunnel close and the app's socket closes within 2 s. Then a
   new hub (a fresh `New` over the same registry, `EnableTunnels`,
   `Reload`) listens on the same address; the box's real `Loop`
   re-registers within its backoff bound (`tunnelclient.go:42-44`), and a
   new handshake gets 101. A separate case keeps listener-only
   `Shutdown` and asserts that open sockets survive it, matching
   `edge.go:4152-4161`.
10. A plain GET carrying `Carlos-Tunnel-Upgrade: websocket` reaches the
    app as a plain GET with no `Upgrade` and no marker; the hub's upgrade
    branch counter did not move.
11. An old box (a `Loop` built without the caps header): 502 with cause
    `tunnel_upgrade_unsupported`; plain GETs unaffected.
12. Reservations never leak **(R1-2, R2-2)**: 200 failed attempts on
    one channel at the production cap of 128, mixing every terminal path
    of §4.6.2 (no gate cookie, a 404, a box handler that answers a
    malformed in-band 101, one that answers a 101 with the wrong
    `Upgrade`, a token over 64 bytes, a channel killed mid-handshake, a
    client that disconnects mid-handshake); the channel's count is 0
    after each; then a successful upgrade on the same channel. Each
    reservation records which caller released it first (a test hook), and
    two paths are asserted by that record, not only by the count:
    - `ModifyResponse` failing on the 101: released by the body's
      `Close`, observed from inside the proxy's error handler, before the
      request ends (`reverseproxy.go:395-397`);
    - the backstop, on a path that really leaves the body open
      **(R3-1)**: the hub served through its real `http.Server` behind a
      wrapper whose `ResponseWriter` implements `Hijack` and returns
      `http.ErrNotSupported`. The edge's `countingWriter` and
      `slotWriter` pass that error through unchanged, so the proxy takes
      `reverseproxy.go:854-857` and returns before installing its body
      closer. The wrapper's handler then blocks on a test barrier, so
      the request is still live: asserted, the 101's body has not been
      closed (the reservation's first-releaser record is empty and the
      count is 1). The test releases the barrier; `net/http` cancels the
      request context; asserted, the count is 0 and the first releaser
      is the `AfterFunc`. The box sees its stream reset and closes the
      app's socket. A second variant, a writer with no `Hijack` at all,
      asserts the other row: released through the body, not the
      backstop.
13. Maximum load **(R1-4)**, at the production values (`MaxStreams` 250,
    `StreamWindow` 1 MiB, `ConnWindow` 160 MiB, cap 128), on one tunnel:
    - 128 upgrades open, every app side not reading, and each client
      writing until its write blocks for 500 ms: each socket is pushed
      back (assert a write deadline trips), and the bytes held by the
      hub and box processes per stalled socket are `<= StreamWindow +
      4 MiB`, measured by subtracting the kernel's send and receive
      queues (the client's `SIOCOUTQ` and `SIOCINQ` on the hub's
      accepted connection). The kernel's queues are outside the bound
      (§4.8, known limit);
    - the 129th handshake gets 503 `Retry-After: 5`;
    - while all 128 stay stalled: 100 concurrent plain GETs, held open
      by the app until all 100 have arrived, all reach the app (stream
      slots, (a) in §4.8) and then complete; and a plain 16 MiB POST
      completes within 10 s with its bytes intact (connection credit,
      (b));
    - close the 128; the channel's count returns to 0; a new upgrade
      succeeds.
    The same case runs scaled down (cap 8, 16 streams, 64 KiB windows)
    under `-short`; the production-value run is in the full gate.
14. Request budget: the counting store sees zero calls (§6).
15. Owner change **(R1-1)**: with a socket open on a forward row of an
    account plans do not govern (`planGoverned` nil), the fleets table
    gives the fleet another owner. After a direct Reload, the client and
    the app both see their sockets close within 2 s; with the watch
    running instead, within 5 s of the registry write. A new handshake
    is refused. The same for the row moved to another fleet, for the row
    deleted, and for a `-tunnel` row re-pointed to another channel.
16. No false closes: a socket stays open across 20 Reloads that change
    other hosts, rotate this box's token, and re-mint the same forward
    row unchanged.
17. Admission races a Reload: a test hook pauses a handshake between
    dispatch and reservation; the owner changes and Reload runs; the
    handshake resumes and is refused at reservation (502), and the app
    sees nothing. With the hook pausing between reservation and the
    stream instead, the sweep closes it.
18. Two Reloads interleave **(R2-1, R3-2)**, with no sleeps and no
    timing assumptions. `Reload` has nil-by-default test hooks at five
    points: `enter` (before taking `reloadMu`), `afterRead` (after the
    registry reads), `beforePublish`, `afterPublish` (after the swap)
    and `afterSweep`; `Watch` has a test tick channel in place of its
    ticker and hooks `beforeRecord` and `afterRecord` around
    `last = fp`. Each hook appends its event to a shared log and, where
    the test installs one, blocks on a barrier until the test releases
    it. A socket is open on a forward row.
    1. Reload A (a direct call, standing in for SIGHUP) runs while the
       fleet's owner is the row's account and stops at its `afterRead`
       barrier.
    2. The owner changes in the registry.
    3. Contention: `e.reloadMu.TryLock()` returns false. This step alone
       decides the mutation check: with the `Lock` call removed,
       `TryLock` succeeds here and the case fails at once, before
       anything that depends on scheduling.
    4. The test ticks `Watch`. It reads the new fingerprint and calls
       Reload B, whose `enter` event appears in the log. `TryLock`
       still returns false, and the log holds no `afterRead` for B: B
       has not read the registry.
    5. The test releases A's barriers one at a time and checks the log
       after each: A `beforePublish`, A `afterPublish` (the current map
       is A's, authorising), A `afterSweep` (the socket's reservation is
       still current, which is right for A's map). A returns.
    6. B proceeds: the log shows B `afterRead`, `beforePublish`,
       `afterPublish` (the current map is B's: the host refused),
       `afterSweep` (the reservation is gone from the registry), then
       `Watch` `beforeRecord` with the new fingerprint, then
       `afterRecord`. The exact event sequence is asserted, so
       publication, the sweep and the record cannot be reordered.
    7. The socket is closed at both endpoints (each observed close is an
       event the test waits for, with a 2 s failure bound), and a new
       handshake is refused.
    8. Failure bookkeeping: the same schedule with B's `afterRead` hook
       returning a registry error. The log shows no `beforePublish` for
       B and no `beforeRecord`; the next test tick starts Reload C, which
       swaps, sweeps and closes the socket, and only then is the
       fingerprint recorded.
    9. Reversed order: B (revoking) runs to its `afterSweep` first, then
       A is started after the owner change; A's `afterRead` follows B's
       return in the log, A reads the newer registry, and the host stays
       refused.

19. Guard test: a go/ast check over `internal/edge` that
    `e.upstreams.Store` has exactly one call site, inside `Reload`, and
    that `Reload`'s first statement locks `e.reloadMu` with a deferred
    unlock; and that `SetDynamicAuth` is called only from `Reload`.

The 1a tests `TestForwardUpgradeIsLimitedAtTheHub` and
`TestForwardPlanThrottleAndUpgradeClose` change from "101 or 502" to 101,
and the second closes a socket that is really open. That also clears the
deferred minor on the vacuous `ups > 2` check
(`docs/superpowers/reviews/fleet-public-routes-deferred-minors.md:8`).

A `-tunnel` row (`ArmTunnel`) gets case 2 once, so the third arm is
covered.

### 8.3 Live check on dev

After the release reaches sophie (the hub) and r10r's box-1:

1. `curl -s -o /dev/null -w '%{http_code}\n' https://shop.bab.dev.oncarlos.com/up`:
   200, as before.
2. The §1 handshake with `curl --http1.1 -i -N --max-time 10`: `HTTP/1.1
   101 Switching Protocols`, `Sec-WebSocket-Protocol: actioncable-v1-json`,
   then the bytes of `{"type":"welcome"}` and a `{"type":"ping",...}` about
   every 3 s. Rails mounts Action Cable at `/cable` by default. The
   sample has no `app/channels` today; if its Rails falls back to the
   base connection class this step needs no app change, and if it does
   not, the step waits for the sample change (§11 item 4). The plan checks which before the
   roll, locally, with `carlos ship --check`'s image.
3. With the sample change (§11 item 4): open the shop's page in a browser, press
   "Enqueue a job", and see the count change without a reload.
4. `railsdemo.bab.dev.oncarlos.com` (a hand `ArmFleet` row) answers as
   before.

## 9. Interaction with Plan 6

Plan 6 does not use the tunnel. A box dials out to the console's box door
for each session, over ordinary HTTPS, because the console process has no
door into the hub's `TunnelHub`, the tunnel serves the box's edge rather
than its agent, and platform boxes have no tunnel at all
(`2026-10-24-rootfs-apps-6-interactive.md:54-59`). That WebSocket ends at
the console, a local route on the hub, and already works today.

So this design neither serves nor blocks Plan 6. Two notes for whoever
builds it:

- If Plan 6 ever wanted console-to-box sessions over the tunnel (for a
  fleet box whose firewall lets only the tunnel host through, its failure
  mode 4, `:92`), the stream shape here is that transport: a
  hub-initiated, full-duplex stream with end-to-end close and a capped
  slot count. It would need a door from the console into `TunnelHub`,
  which is Plan 6's call.
- Box-to-console traffic cannot use this. Streams on the tunnel are
  opened by the hub only.

## 10. Related findings (not fixed here)

1. **A fleet app sees the hub's address as the client.** On the box, a
   tunneled request's `RemoteAddr` is the hub, and the box's proxy
   replaces `X-Forwarded-For` with it (`homemap.go:1428-1446`; the hub's
   chain is trusted only on a verified hop, `:1441`). What the app sees
   (`request.remote_ip`, its logs, any rate limiting it does itself) is
   the hub for every fleet app. The platform's own analytics and rate
   limits are not affected: both run at the hub, which has the real
   client, and the box skips them for tunneled requests
   (`analytics.go:117`, `ratelimit.go:130`). Applies to plain and
   upgraded requests. Filed as #476.
2. **Withdrawn (R1-5).** Rev 1 said `bufferedConn`
   (`tunnelclient.go:173-178`) could hide the tunnel's TLS state on a
   timing race. It cannot, on the pinned versions. The hub flushes its
   101 before it builds the HTTP/2 client (`tunnel.go:197-203`), which
   flushes the preface separately (`x/net/http2/transport.go:539-543`).
   `crypto/tls` writes each flush as its own record (`conn.go:1254`) and
   returns application data from one record per `Read` (`conn.go:1392-1403`),
   so the box's `ReadResponse` buffers nothing past the 101, `Dial`
   returns the `*tls.Conn` itself, and x/net sees its TLS state
   (`http2/server.go:336-338`). No change. A defensive
   `ConnectionState` forward on `bufferedConn` would be wrong as rev 1
   sketched it: the same wrapper carries plaintext connections in tests,
   and a zero TLS state makes x/net reject the connection
   (`http2/server.go:336-351`).

## 11. Decisions (controller, platform-60)

Rev 1's five open questions, as ruled:

1. Cap of 128 open upgrades per fleet box in v1 (§4.8).
2. The hub's per-stream receive window stays at 4 MiB for now.
3. `-tunnel` hand rows get WebSockets too.
4. Add an Action Cable channel to `examples/rails-shop` (a
   `PingsChannel` and a page subscription) as the plan's last task, so
   "Enqueue a job" updates live (§8.3 step 3).
5. The client-address finding is its own discussion (#476).

Round 1's rulings: every open upgrade records the tenancy that admitted
it and is swept after every Reload's swap, synchronised with admission
(§4.6.1); one reservation released exactly once (§4.6.2); the restart
witness kills established connections (§8.2 case 9); the maximum-load
guarantee is proved at the production cap (§8.2 case 13); §10.2
re-verified and withdrawn.

Round 2's rulings: one reload mutex held from the registry read through
the swap and the sweep, taken by every Reload caller, with the watcher
recording a fingerprint only after its own serialised Reload swapped and
swept, the lock order stated and admission never taking the reload
mutex (§4.6.1, §4.6.3, §8.2 cases 18 and 19); the `ModifyResponse`
classification corrected and the backstop witnessed on a path that
really leaves the body open (§3.5, §4.6.2, §8.2 case 12).

## 12. Rollout

- **No switch, no dormancy.** It is on as soon as both ends run it, and
  the first thing it does is visible: the shop's `/cable` answers 101
  (rule 6).
- **No release floor.** §4.9: every mixed pair behaves as today.
- **Order:** the usual dev-first roll. The hub alone changes nothing
  until box-1 runs the release; box-1 alone changes nothing until the hub
  does. Then §8.3. Flagship has no fleets; it takes the release with the
  next flagship roll, no extra step.
- **Rollback:** roll back the release. No state, no object, no record to
  clean up.
