# Edge roll blip (#434 part B): design

Status: revision 4, 2026-10-28, branch `edge-roll-blip`. Cut to option 2 by Paul's ruling on
amadan #434 ("2 then 3"), after review rounds 1 and 2 (§9). Round 3, the last, was READY AFTER
FIXES; this revision applies its four P2s and the review is closed (AGENTS.md "Stopping rules" 1).
The brief is `.superpowers/sdd/2026-10-27-edge-roll-blip/BRIEF.md`; the ruling narrows it.

Goal: when a local upstream restarts (root's adopt restarting `console.service` once per roll,
or any loopback or unix upstream restarting), clients of routes through the edge wait for it
instead of getting 502 or 503. The edge's own listeners are not changed here: the edge still
binds :80 and :443 itself, so its own restart still refuses connections for its gap. That
part is option 3, a later slice (§8).

Scope: D10 (unprobed local upstream: dial retried instead of 502), D10b (probed route with a
local upstream: wait for readmission instead of 503), D8 (a startup log line) and the witness
(§6). Numbers are kept from the reviewed revisions so the findings still point at the right
decision; D1-D7 and D9 were the socket design (§8). No unit file, root, updater, install,
bootstrap or rollback change.

## 1. Evidence

### 1.1 Local upstream dials today

**Unix upstreams already hold.** Every unix dial the edge makes retries `ECONNREFUSED` and
`ENOENT` every 100 ms for 13 s: `unixProxy` (`internal/edge/edge.go:2708`, dial `:2720-2721`)
via `dialUnixWithRetry` (`:3509`); the generation transports (`genproxy.go:203,208`) via
`dialUnixRetrying` (`:39-40`) and `dialGen` (`:85-86`); and `waitServingGen` (`:311-312`).
The window is sized for "the instance drain (10s) plus rebind" (`edge.go:3502-3508`); the
predicate is `isRetryableDialErr` (`:3513-3515`); the 13 s is three literals
(`genproxy.go:40,86,312`). Unix upstreams need nothing new beyond naming the window.

**Addr (TCP) routes do not hold.** The route's `Health` column selects the proxy
(`edge.go:846-871`):
- Empty: `tcpProxy` (`:2736`), whose `http.Transport` has no `DialContext`. A refused dial
  goes to `defaultProxyError` (`:627`): a bare 502, cause `CauseRefused` (`:604`).
- Set: `multiProxy` (`:2817`). It dials only the prober's live set. An empty set returns
  `errNoLiveUpstream` at once (`:2836-2839`). A refused upstream is ejected (`:2876`). A
  pass with no connection answers 503 + `Retry-After: 2`, cause `CauseNoUpstream`
  (`:2889-2892`).

**The prober** (`internal/edge/prober.go`). `Sync` normalizes each spec with
`Health.WithDefaults` (`:265`; defaults `interval_ms` 2000, `rise_after` 2,
`internal/provision/provision.go:295-325`). `newHostProber` then clamps non-positive values
(`prober.go:188-232`, interval at `:216`, rise at `:222`). `run` ticks at the interval
(`:421`). `tick` probes the host's addrs **in turn**, each bounded by `probeTimeout` = 2 s
(`:50`, client at `:130,143`). So a tick can outlast the interval, and missed ticks collapse
into one back-to-back tick (`:441-446`; `time.Ticker` keeps a one-element buffer,
`$GOROOT/src/time/tick.go:40-42`). Readmission takes `rise_after` consecutive passes
(`:525`). `Eject` and every failed probe reset the pass count (`:356`, `:534`).

**Dial context.** Go 1.26 dials on a context detached from the request
(`$GOROOT/src/net/http/transport.go:1524-1529`). The request still returns on its own
context at once (`:1583`). A held dial keeps running after the client leaves, and ends at
its hold.

**The console** listens on `127.0.0.1:8090` (`cmd/console/main.go:758-759`). It exits on
SIGTERM without a drain (`:592-601`). Its route is **unprobed** if hand-added with `carlos add
--addr` and stamped with `carlos route --unit` (`cli.go:610-616`), **probed** if minted from a
record with `Health` (`internal/provision/reconcile.go:573,634-650`). D10 and D10b cover both,
so the design does not need to know which shape a box has.

### 1.2 Other holds and paths it meets

- **The wake hold.** Activator-owned requests wait on the startup latch (`awaitStartup`,
  `internal/activator/activator.go:1572`) and on wakes, then go to the edge's proxy
  (`:5874,5889`); the activator's own `socketClient` (`backend_exec.go:3430`) only
  health-checks a waking instance. An ordinary wake wait is bounded by `wakeWaitBound` = 30 s
  (`:1141`). A first wake extends that to its own budget (`awaitWake`, `:1780`): 55 s for a
  binary row (`wakeplan.go:231`), a rootfs row's health bound plus the kill reserve
  (`rootfs_service.go:44`). So 30 s is not a platform maximum. Activator routes are unix
  (`addr with hibernate` is refused at mint, `provision.go:747`), so D10/D10b never stack on
  the wake hold and an activator route's worst case (its wake wait, then 13 s unix hold) is
  unchanged.
- **The edge's servers** have no `WriteTimeout` (`edge.go:3811-3815`), so nothing cuts a held
  request. The update gate probes `http://127.0.0.1/` on :80, which redirects and never
  proxies (`internal/host/systemapply.go:214-226`): unaffected.
- **Cause notes.** Past `clientGoneGrace` (5 s) a client that leaves is `CauseAbandoned`
  and filed; before it, `client_gone` (`internal/edge/answered.go:58-65`, `edge.go:594-612`).

## 2. D10: unprobed local upstreams retry the dial

- **One window.** The const `localDialHold = 13 * time.Second` replaces the three literals
  (`genproxy.go:40,86,312`).
- **Settings per Edge, not globals.** `New` stores `localHold{dial: localDialHold, cap:
  localHoldCap, probe: probeTimeout, dialer: nil}` on the Edge and builds its prober set with
  `newProberSet(hold)`, which uses `probe` for its client and all three for `Hold` (§3).
  `tcpProxy` and `multiProxy` take them from their Edge at Reload; `dialer` is a test seam
  (nil means a `net.Dialer`); the consts are the defaults. Unix paths keep the const. A test
  sets its own Edge's values before its first Reload. No test changes a package global, so
  parallel witnesses cannot see each other's settings, and a detached dial that outlives its
  test touches only its own Edge.
- **One deadline.** `dialUnixRetrying`'s loop becomes `retryLocalDial(ctx, deadline, attempt)`.
  The caller fixes `deadline` once, on entry, before the first attempt. Each attempt runs on
  `context.WithDeadline(ctx, deadline)` and each wait is min(100 ms, time left), so no attempt
  or wait outlives the hold. It retries while `isRetryableDialErr`. Outcomes: connected; a
  non-retryable error, at once; the deadline passes after a retryable error, which is
  returned (502, `CauseRefused`); the deadline cuts an attempt that had not failed on its
  own, giving `errHoldExpired` wrapping `context.DeadlineExceeded` (502, `CauseTimeout`, by
  `proxyCause`'s existing rule, `edge.go:605`). A client cancel never reaches the dial (it is
  detached, §1.1); `proxyCause` checks the request's context first (`:595`), so a leaver
  stays `client_gone` or `CauseAbandoned`. `dialUnixRetrying` and the new TCP dial call it.
  `dialGen` keeps its own loop (each attempt also checks for a generation move) with the same
  deadline and per-attempt context.
- **Which TCP addrs.** `tcpProxy(addr, hold)` gets a `DialContext` (`retryLocalDial` over a
  plain `net.Dialer{}`, the zero transport's dialer) only when `isLocalUpstream(addr)`: the
  host is a loopback IP literal (`netip.Addr.IsLoopback`: 127/8, `::1`) or `localhost`. D10b shares the
  predicate. A non-local addr, including the box's own non-loopback IPs, keeps the instant 502:
  a refused remote box is an outage, not a restart.
- **After the hold**, still refused: 502, `CauseRefused`, as today but 13 s later.

## 3. D10b: probed routes with a local upstream wait for readmission

**The rule.** `newHostProber` records, from its clamped values, `local` (any addr in
`hp.order` passes `isLocalUpstream`) and `hold` (below); `proberSet.Hold(host)
(time.Duration, bool)` returns them, so `multiProxy` still never sees the addr list. Its
dialer works in passes: each reads `Live(host)` and walks it exactly as today (dial, eject on
failure, return the first connection). When a pass ends with no connection and the host is
`local`, it waits 100 ms and passes again until the hold ends, then returns
`errNoLiveUpstream` (503 + `Retry-After: 2`, `CauseNoUpstream`). A host with no local addr
answers at once, as today.

**One deadline.** For a local host the dialer fixes `deadline = entry + hold` once, before the
first pass. Each dial runs on `context.WithDeadline(ctx, deadline)` and keeps
`multiDialTimeout`, so an attempt ends at the earlier of 3 s and the deadline. Each wait
between passes is min(100 ms, time left). An attempt the deadline cuts (its own context done,
the dial context not) is budget exhaustion, not upstream failure: no `Eject`, and the dialer
returns `errNoLiveUpstream` (503, `CauseNoUpstream`). An attempt that fails on its own
(refused, or its 3 s timeout before the deadline) ejects as today. A non-local host gets no
deadline.

**Admission is unchanged.** Only the live set is dialed and only the prober readmits; an
ejected upstream is never dialed, and a held request only waits. A live upstream that answers
serves at once; the hold starts only when nothing live connects.

**The readmission allowance** comes from the schedule the prober actually runs: `N` =
`len(hp.order)`, `I` = `hp.interval`, `r` = `hp.riseAt` (the normalized, clamped values
`run` and `record` use), `T` = the set's `probe`. One probe of a given addr starts at most `G`
after the one before it:

    G = max(I, T) + (N − 1) × T

When a tick fits in the interval, the next one starts `I` after it, and in the worst case
the addrs probed before this one take `T` each. When a tick overruns, the next tick starts as
soon as it ends (`prober.go:441-446`), and at most `N` probes of `T` each separate two
probes of the same addr. Once the upstream answers again, its `r`-th pass completes within

    R = r × G + T

and the request's hold is `hold = min(dial + R, cap)` (defaults 13 s and `localHoldCap` =
30 s): the time the upstream may be gone, plus its readmission once back. The cap is D10b's own
policy, set equal to the ordinary wake wait (`wakeWaitBound`); first wakes can wait longer
(§1.2). The hold bounds the wait for a connection; the response then takes what it takes.

| Defaults (I 2 s, r 2, T 2 s), every other addr black-holed | G | R | hold |
|---|---|---|---|
| one local upstream | 2 s | 6 s | 19 s |
| local plus 1 | 4 s | 10 s | 23 s |
| local plus 2 | 6 s | 14 s | 27 s |
| local plus 3 or more | 8 s or more | 18 s or more | 30 s (capped) |

**When readmission can take longer than the cap.** Two cases. First, when probing is slow:
many addrs that time out rather than refuse, i.e. black-holed remote upstreams in a mixed
set (three of them with defaults are already over the cap). Second, when the operator
configured a long cadence (`I` 10 s and `r` 2 give `R` = 22 s). In both cases a request
whose local upstream comes back late gets **503 + `Retry-After: 2`** at 30 s, the same answer
as today, only later; a retry after readmission is served. The cap is not raised: a request
held longer than an ordinary wake wait is worse than an early 503 the client can retry. `G` and `R` are bounds; a refusing local upstream
is probed in milliseconds, so real readmission is near `r × I`. The bound only costs time when
the upstream stays down: the request then waits the full hold before its 503.

## 4. Safety (D10 and D10b)

- **Any method.** A failed dial sent nothing, and `RoundTrip` writes no request and reads no
  body before it has a connection, so a retried dial is safe for POST or any method and the
  body arrives intact. **Upgrades** take the same dial and are held the same way.
- **A client that leaves** is released at once (the request returns on its own context). The
  detached dial runs to its hold and never past it (§2, §3); a connection it makes then goes to `tcpProxy`'s idle pool
  or is closed (`multiProxy` has keep-alives off). A `multiProxy` pass whose context ends
  still returns without ejecting (`edge.go:2855-2870`).
- **Causes** are unchanged: refused after the hold is `CauseRefused` (502), no live upstream
  after the hold is `CauseNoUpstream` (503), and a leaver is `client_gone` or, past 5 s,
  `CauseAbandoned`, exactly as a unix route's hold is filed today. The comment at
  `answered.go:58-64` gains loopback TCP and probed routes.

## 5. D8: the startup log line, and D11: cross-compile

**D8.** At serve time the edge binds before it serves. `listenAddr(flag, def)` first maps an
empty flag to `:http` or `:https`, as `ListenAndServe` and `ListenAndServeTLS` do
(`$GOROOT/src/net/http/server.go:3372,3727`); then `net.Listen("tcp", ...)` for http, then
https (outside dev mode), with today's fatal messages on failure (`edge: http listener %s:
%v`, `edge: https listener %s: %v`, `edge.go:3820,3827`). Then it logs one line and calls
`Serve(ln)` and `ServeTLS(ln, "", "")`, which is what `ListenAndServe(TLS)` does after its own
normalization and bind, so the behaviour is unchanged. The line gives each listener's actual
address (`ln.Addr()`, so a `:0` flag shows the allocated port), then the flags (`edge.go:3549-3550`):

    edge: listeners: bound http [::]:80 and https [::]:443 itself (flags ":80" ":443")
    edge: listeners: bound http 127.0.0.1:8080 itself (dev mode; flag "127.0.0.1:8080")

Unlike today's `serving N route(s)`,
which prints before the bind, the line means both binds succeeded, so the journal gives the
edge's own refused window per roll: old process's `edge: draining and shutting down` to the
new one's `edge: listeners:`. The socket slice extends the prefix (`edge: listeners: inherited
2 from systemd (:80 fd 3, :443 fd 4)`, mixed forms). Operator log, not member copy. Morning
check: `journalctl -u carlos-edge -g 'edge: listeners:|draining and shutting down'`.

**D11.** No linux-only code: `syscall.ECONNREFUSED`/`ENOENT`, `net/netip` and `net.Listen`
already build on darwin and windows in this package. CI's cross-builds check it.

## 6. Witness (local, CI, 127.0.0.1 only)

`internal/edge/localhold_witness_test.go`, `TestLocalUpstreamRestartWitness`. It is skipped
under `-short`; its subtests run in parallel, each on its own Edge (§2), about 5 s in all. It runs the real proxy path
in-process: an `Edge` from `New(openReg(t), nil)` served by `httptest.NewServer(e)` on
127.0.0.1, routes Reloaded from the registry as in `edge_test.go:1684-1700`. No build, no
sudo, no systemd. Subtests: `tcp`, an unprobed `Addr` route to `127.0.0.1:P`; `unix`, a
`Socket` route under `shortSockDir` (`door_test.go:902`), skipped on windows; `probed`, an
`Addrs` route to `127.0.0.1:P` with `Health{Path: "/healthz", IntervalMS: 100, FailAfter: 1,
RiseAfter: 2}`.

Each subtest's one upstream is an `http.Server` on a fixed address answering `/` and
`/healthz` with 200. Eight workers send `GET /` (Host `shop.example.com`) through the edge on
keep-alive clients. After 1 s of steady load (the baseline) the upstream restarts:
`Shutdown` with a 5 s drain (as the instance drain does), a 1.5 s gap in which the port
refuses or the socket is absent, then a new `http.Server` on the same address. Load runs 1 s
more. Every response is counted by status, transport errors separately.

**Pass:** zero 502, zero 503 and zero other failures. Each request's added wait is its
latency minus the baseline p50. The max added wait must stay under gap + 1 s for `tcp` and
`unix`, and under gap + `R` for `probed`. Each subtest reports one line:

    t.Logf("local-hold witness: route=%s gap=%v requests=%d ok=%d 502=%d 503=%d other=%d added_wait p50=%v p99=%v max=%v", ...)

The #434 reply quotes these numbers. **Negative control:** the `tcp` case runs again on its own Edge with
a dial hold of 0, and its count of 502s must be above 0, so the witness can fail.
The console's undrained `os.Exit` is not modelled: those resets are a known limit (§7), not
the edge's.

## 7. Known limits

- **The edge's own restart** still refuses new connections from its `Shutdown` until the new
  process binds: option 3 (§8). D8 makes the gap measurable from the journal.
- **In-flight requests** on a local upstream that exits undrained (the console's `os.Exit`)
  are reset and still 502, as is a request with a body on a pooled `tcpProxy` connection that
  dies under it (the transport replays only replayable requests on a reused connection).
- **A local upstream that stays down** answers after the hold (13 s unprobed, 19-30 s
  probed), and each held request costs a goroutine and a loopback dial or live-set read every
  100 ms until then. Unix routes already make both trades.
- **WebSockets** on the edge drop when the edge restarts: part C.

## 8. Later: option 3 (not built here)

`carlos-edge.socket` holds :80 and :443 in PID 1, and the edge takes them through
`LISTEN_FDS`. It ships as its own slice, in a release that **refuses any rollback or apply to
a build older than the first socket-aware build**. That release refuses to install unless
both the installed binary and `carlos.prev` are at or above that build. It also refuses
`system update --file`, rollback and recovery targets below it. So no pre-socket rollback
code, recovery unit or binary ever runs on a box where the socket can be active.

The socket design reviewed in rounds 1 and 2 is at `dad8843b` (D1-D9, the §4 mix table, the
witnesses). The slice keeps its evidence and must answer these findings:
- **R1 P1-1** (rollback compatibility). Recovery can rename an old binary in
  (`systemapply.go:1892`) and return before socket removal (`:1927`, `:2061`). That leaves
  the old binary behind an active socket. Boot recovery runs `carlos.prev`'s code.
- **R2 P1** (rollback compatibility, the same family). A guard that reads a failed
  `systemctl` status query as "inactive" admits an incompatible binary. Every check must
  fail closed on an unknown state (cf. `systemunits.go:101-108`).
- **R1 P2 floor.** `release.LayoutFloor` (v0.25.0) is conditional (`systemapply.go:583`).
  The new floor must be unconditional, and enforced by the code that runs install,
  rollback and recovery.
- **R1 P2s** on listener compatibility (absent vs incompatible inherited listeners), fd-store
  evidence (`FileDescriptorStorePreserve=yes`) and witness binary identity: resolved in the
  round-2 text; keep those resolutions.
- The hand script (`scripts/update-platform-binary.sh`, platform-infrastructure) copies units
  and binaries outside the applier: the slice gates it or retires it.

The slice is designed, reviewed and built under its own round budget, after this merges.

## 9. Review history and dispositions

R1 (brief `e0b2877a`): NOT READY, 2 P1, 4 P2. R2 (brief `dad8843b`): NOT READY, 1 P1 in the
rollback-compatibility family again and 1 P2 in the restart-admission family again. Stopping
rule 2 triggered; the choice went to #434; Paul ruled on 2026-10-28: option 2 now, then 3.

| Finding | Family | Disposition |
|---|---|---|
| R1 P1-1: recovery leaves an old binary behind an active socket | rollback compatibility | Out of scope by ruling (socket slice, §8) |
| R1 P1-2: probed local upstreams still 503 | restart admission | Fixed here: D10b holds probed routes with a local addr, admission unchanged (§3) |
| R1 P2: closing an unmatched inherited listener | listener ownership | Out of scope by ruling (socket slice) |
| R1 P2: layout floor wrong and conditional | compatibility eligibility | Out of scope by ruling. §8 requires an unconditional floor |
| R1 P2: W2 did not select the built binary | verification identity | Out of scope (W2 went with the socket). The new witness runs this tree's code in-process (§6) |
| R1 P2: fd-store preservation setting | mechanism evidence | Out of scope by ruling (socket slice) |
| R2 P1: guard treats a failed status query as inactive | rollback compatibility | Out of scope by ruling. Listed for the slice (§8) |
| R2 P2: readmission allowance ignores probe timeout and sequential probing | restart admission | Fixed here: `R = r × G + T` with `G = max(I, T) + (N−1) × T`, from normalized and clamped settings. The 30 s cap is kept, and the cases past it are stated (§3). Tests for the delayed probe, the mixed set and past the cap are in §10 |

R3 (brief `70a10389`): READY AFTER FIXES, no P1, 4 P2, no P3. P2s fixed:
- Hold deadline (bounded dial lifetime): one absolute deadline from entry bounds every attempt
  and wait; budget exhaustion is its own outcome, never ejects (§2, §3; tests §10).
- Witness isolation (verification isolation): hold settings and probe timeout live on each
  Edge, injected by tests; no package global is mutated (§2, §6, §10).
- D8 binding (startup bind compatibility): empty flags normalized to `:http`/`:https` before
  binding; the line logs `ln.Addr()` beside the flags (§5).
- Wake-wait claim (timeout-contract accuracy): 30 s is the ordinary wake wait and D10b's own
  cap; first wakes extend beyond it (§1.2, §3).

## 10. Test plan

Locally, only `internal/edge`, with `-run`. CI runs the full set. For speed, tests shorten
their own Edge's dial hold, cap and probe timeout (§2); no test changes a package global.

- **`isLocalUpstream`:** `127.0.0.1:p`, `127.9.9.9:p`, `[::1]:p` and `localhost:p` are local.
  `10.0.0.5:p`, `example.com:p` and a malformed addr are not.
- **D10 (`tcp`):** refused then listening within the hold gives 200; past a shortened hold,
  502 with `CauseRefused`; a non-loopback addr gives 502 at once with one dial attempt
  (instrumented dialer); a client cancel returns at once; a POST body arrives intact after a
  held dial; a WebSocket upgrade works after a hold. **Blocking attempt:** an attempt that blocks until its
  context ends returns at the deadline (502, `CauseTimeout`), not after it.
- **D10 (unix):** the existing `dialUnixWithRetry` and `dialGen` tests pass unchanged on the
  shared constant and loop.
- **D10b:** a single local upstream refused before the probe notices, then back: 200 once
  readmitted, and no connection reaches it while ejected (the upstream counts them). The live
  set already empty on arrival: the same. Still down past the hold: 503 + `Retry-After: 2`.
  Remote-only route: 503 at once. Mixed set with a live upstream: served at once. **Deadline mid-pass:** a mixed set whose
  live remote addr's dial blocks (instrumented dialer) gives 503 `CauseNoUpstream` at the
  hold, and that addr is still live afterwards (not ejected).
  **Delayed probe:** three upstreams whose `/healthz` blocks past a shortened `probe`
  are probed before one restarting local upstream; the request is served at readmission,
  inside its computed hold, and the measured readmission is at most `R`. **Past the cap:**
  `dial + R` over a shortened `cap` gives 503 at the cap. `Hold` from raw
  `Health{}`, negative interval and negative rise matches the formula on clamped values.
- **D8:** `listenAddr` maps `""` to `:http`/`:https` and keeps an explicit addr; a
  `127.0.0.1:0` bind logs the allocated port; both log forms pinned. A bind failure keeps
  today's fatal message.
- **Witness:** §6, in CI.

## 11. Out of scope

Part C (apps surviving an edge restart; `BindsTo=`, #440 item 1). The socket slice (§8) and
any unit file, root, updater, install, bootstrap, recovery or rollback change.
Socket-activating `console.service`; a console drain; the relay's ports. Any AWS, DNS, infra
or box change, and the hand script. Release, roll and merge.
