# Edge PROXY protocol v2 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The edge parses PROXY protocol v2 from its region NLB's private addresses, so client IP preservation can go off on the HA target groups without losing client addresses; plus the trust barrier, the trust metric and alarm, the activation guard, the tofu inputs and the cutover tooling.

**Architecture:** A new dependency-free package `internal/proxyproto` owns the v2 parser and a listener wrapper whose connections resolve a parse state lazily on their own goroutine and rewrite `RemoteAddr`. The edge wraps `:80`/`:443` only when `CARLOS_INGRESS_PROXY_SOURCES` is set, adds a health-only gate for connections without a client, and owns a persistent trust barrier. The agent exposes the barrier through the existing drain socket, publishes one metric, and refuses to activate a binary without the `ingress-proxy-v2` feature on an armed box. Tofu and two Python scripts cover the NLB side.

**Tech Stack:** Go 1.26 (net/http, crypto/tls, net/netip), OpenTofu modules with `tofu test` mocks, Python 3 scripts with `unittest`.

**Spec:** `docs/superpowers/specs/2026-11-12-edge-proxy-protocol-design.md` (rev 5, approved 2026-11-12). Every task reads the sections it names.

**Plan review:** one Astra round (`docs/superpowers/plans/ASTRA-FINDINGS-edge-ppv2-plan-R1.md`, NOT READY: 4 P1, 4 P2), all applied in this revision without a second round, as 8a3d302 set one round: recovery now refused, not permitted (Task 6); the step tool's predecessor map, convergence record and real collector (`carlos-edge`, `trust-status`) (Tasks 5, 8); the provider's string type for `preserve_client_ip` (Task 7); census, parity, projection and CLI docs (Task 10); rollback refused before any drain or journal (Task 6); `version --json` as the spec says (Task 6); the race tests synchronised mid-header and checked through the handler stack (Tasks 2, 4); the step tool's root input and the probe's expected client (Task 8).

## Global Constraints

- Branch `edge-ppv2` from `origin/main`; one commit per task; commit subjects under 80 characters, body after a blank line, ending with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.
- No new Go module dependency. `go vet ./...` clean; the new and changed packages cross-build for `GOOS=darwin` and `GOOS=windows` (`GOOS=darwin go build ./...`, `GOOS=windows go build ./...`).
- Local tests are targeted only: `go test ./internal/<pkg>/ -run <Name>`; never the full suite locally (CI runs it). Leave `GOCACHE` at its default. Use `TMPDIR=$TMPDIR` scratch only; never `/tmp` directly.
- Dormant by default: a box without `CARLOS_INGRESS_PROXY_SOURCES` behaves byte for byte as today (no wrapper, no peek, no new route served, no metric, no guard).
- Exact values from the spec: PPv2 signature `\r\n\r\n\x00\r\nQUIT\n` (12 bytes); version nibble 2; commands LOCAL (0x0) and PROXY (0x1); families UNSPEC (0x00), INET/STREAM (0x11), INET6/STREAM (0x21); header total at most 512 bytes; header read deadline 10 s from accept; key holds 1 to 16 private (RFC 1918) IPv4 addresses, no duplicates; marker source range `192.0.2.0/24`; feature name `ingress-proxy-v2`; metric `IngressProxyTrustViolations` in `Carlos/Host` with dimensions `Deployment` and `Region`.
- Never run `git worktree prune`, never create or remove worktrees (the controller owns them). No infra apply, no AWS write, no SSM command: this branch is code, tests and docs only.
- No user-facing copy beyond operator journal lines and CLI error text, written plainly; curly quotes are not needed in operator logs.

## Review Focus

1. **A trusted connection that sends nothing** (an NLB preconnect or a stalled client): the accept loop must keep accepting, `Shutdown`/`CloseIngress` must end it within their bounds, and the barrier sweep must close it. Pinned in Task 2 (`TestSilentTrustedDoesNotBlockAccept`, `TestCloseDuringPendingParse`) and Task 4 (`TestShutdownEndsPendingHeader`).
2. **A health check from a trusted peer with a demo or unknown `Host`**: it must reach `lbHealthAnswer` and nothing else. Pinned in Task 4 (`TestNoClientHealthDispatchIgnoresHost`).
3. **A hairpinned connection on a member** after wrapping: it must keep its public-address normalisation. Pinned in Task 4 (`TestHairpinSurvivesProxyWrap`).
4. **An old binary reaching an armed box by rollback** (`carlos.prev` older than vN): refused, the running binary kept. Pinned in Task 6 (`TestRollbackRefusedBeforeDisruption`, `TestRecoveryRefusesPrevWithoutFeature`).
5. **A key that misses one NLB node** (zone added later): that node's headers are ignored and counted `ignored_private`, never trusted. Pinned in Task 2 (`TestUntrustedPrivateHeaderCounted`).

---

### Task 1: The PPv2 parser

**Files:**
- Create: `internal/proxyproto/header.go`
- Test: `internal/proxyproto/header_test.go`

**Interfaces:**
- Produces:
  - `const Signature = "\r\n\r\n\x00\r\nQUIT\n"`
  - `type Command uint8` with `CommandLocal Command = 0`, `CommandProxy Command = 1`
  - `type Header struct { Command Command; Source netip.AddrPort; Destination netip.AddrPort; HasAddresses bool }` (`HasAddresses` false for LOCAL and UNSPEC)
  - `var ErrMalformed = errors.New("proxyproto: malformed header")`
  - `func ReadHeader(r io.Reader) (Header, error)`: reads exactly one header whose 12-byte signature the caller has already confirmed is next in `r` (it re-reads and checks the signature), the 4-byte fixed part, then the declared length; returns `ErrMalformed` (wrapped with detail) for any violation; never reads past the declared length.
  - `func UsableSource(a netip.Addr) bool`: unicast and not loopback, unspecified, link-local or multicast.

- [ ] **Step 1: Write the failing tests** in `header_test.go`, table-driven, building headers with a test helper `build(cmd, fam byte, src, dst string, tlv []byte) []byte`:
  - `TestReadHeaderProxyV4`: PROXY INET `203.0.113.7:51000 -> 54.77.110.223:443` gives `Command==CommandProxy`, `Source==203.0.113.7:51000`, `HasAddresses`.
  - `TestReadHeaderProxyV6`: same for `[2001:db8::1]:51000`.
  - `TestReadHeaderLocal`: LOCAL with family UNSPEC and length 0 gives `HasAddresses==false`.
  - `TestReadHeaderUnspecProxy`: PROXY with UNSPEC gives `HasAddresses==false`.
  - `TestReadHeaderSkipsTLVs`: INET plus an `0xEA` TLV of 10 bytes parses; the reader is left exactly at the end of the declared length (assert the next byte read is the payload's first byte).
  - `TestReadHeaderRefuses` (table, each `errors.Is(err, ErrMalformed)`): version nibble 1; command 2; family 0x12 (INET/DGRAM); family 0x31 (UNIX); INET length 11; INET6 length 35; total length 513 (16 + 497); truncated after the fixed part; truncated inside the addresses.
  - `TestUsableSource`: true for `203.0.113.7`, `2001:db8::1`, `10.1.2.3`; false for `127.0.0.1`, `0.0.0.0`, `169.254.1.1`, `224.0.0.1`, `::1`, `fe80::1`.
- [ ] **Step 2: Run** `go test ./internal/proxyproto/ -run 'TestReadHeader|TestUsableSource'`. Expected: build failure (package empty).
- [ ] **Step 3: Implement** `header.go` to the interface above. Use `io.ReadFull` for each part; check `total = 16 + length <= 512` before reading the body.
- [ ] **Step 4: Run** the same command. Expected: PASS.
- [ ] **Step 5: Commit** `proxyproto: PPv2 header parser`.

### Task 2: The listener wrapper, parse state and barrier hook

**Files:**
- Create: `internal/proxyproto/listener.go`, `internal/proxyproto/conn.go`, `internal/proxyproto/counters.go`
- Test: `internal/proxyproto/listener_test.go`

**Interfaces:**
- Consumes: Task 1's `ReadHeader`, `UsableSource`, `Signature`.
- Produces:
  - `type State int` with `StatePending, StateProxied, StateNoClient, StatePlain, StateFailed`
  - `type Config struct { Trusted []netip.Addr; HeaderTimeout time.Duration; Marker netip.Prefix; Barrier func() bool; Now func() time.Time }` (`Barrier` nil means never up; `Now` nil means `time.Now`)
  - `func NewListener(inner net.Listener, cfg Config) *Listener`; `(*Listener).Accept() (net.Conn, error)` returns at once with a `*Conn`; `Close`, `Addr` delegate.
  - `type Conn struct` implementing `net.Conn` plus:
    - `func (c *Conn) NetConn() net.Conn` (the wrapped connection)
    - `func (c *Conn) Peer() netip.AddrPort` (kernel peer, never blocks)
    - `func (c *Conn) Trusted() bool` (peer in `Trusted`, never blocks)
    - `func (c *Conn) State() State` (resolves the parse if pending; safe on the serving goroutine)
  - `func (l *Listener) CloseTrusted() int`: closes every live trusted `*Conn` (pending included), returns the count. Trusted conns are registered at `Accept` and removed on `Close`.
  - `type Counters struct { Proxied, NoClient, NoClientRefused, Ignored, IgnoredPrivate, MarkerTrusted, Malformed, Timeout uint64; ProxiedByNode map[netip.Addr]uint64 }`; `func (l *Listener) Counters() Counters` (a copy); `func (l *Listener) NoteRefused()` increments `NoClientRefused`.
- Behaviour fixed by spec §4.3, §4.4, §4.7, §6.4:
  - `RemoteAddr()` on an untrusted conn returns the kernel peer at once; on a trusted conn it resolves the parse first, then returns the header source for `StateProxied`, else the kernel peer.
  - The first `Read` or `RemoteAddr` resolves once (`sync.Once`-style, but `Close` must not wait on the resolve lock: close the inner conn directly, which fails a pending read).
  - Signature detection reads byte by byte up to 12 bytes, stopping at the first mismatch; mismatched bytes are replayed to `Read`.
  - Trusted: deadline `HeaderTimeout` from accept, set before the first read and cleared after; timeout closes, `StateFailed`, `Timeout++`.
  - Trusted, PROXY with usable source: `StateProxied`, `Proxied++`, `ProxiedByNode[peer]++`. If `Marker` contains the source: close, `StateFailed`, `MarkerTrusted++`. If `Source` is not usable: close, `StateFailed`, `Malformed++`.
  - Trusted, LOCAL/UNSPEC, or no signature: `StateNoClient`, `NoClient++`.
  - **Barrier:** if `cfg.Barrier()` is true when a trusted conn's state resolves, a would-be `StateProxied` becomes `StateNoClient` (and is not counted `Proxied`). This one check at resolution is the whole barrier rule.
  - Untrusted with a valid header: header consumed, `StatePlain`, `Ignored++`, and `IgnoredPrivate++` when the peer is RFC 1918. Untrusted malformed: close, `Malformed++`. Untrusted, no signature: `StatePlain`.

- [ ] **Step 1: Write the failing tests** in `listener_test.go`, over a real `net.Listen("tcp", "127.0.0.1:0")`. Trust is exercised by listing `127.0.0.1` in `Trusted` for the trusted cases and `127.0.0.2`-free configs for untrusted ones:
  - `TestTrustedProxyRewritesRemoteAddr`: header src `203.0.113.7:51000` then `GET`; `RemoteAddr()` is `203.0.113.7:51000`; the next `Read` returns `GET`.
  - `TestUntrustedHeaderIgnored`: untrusted config; the same bytes; `RemoteAddr()` is the loopback peer; `Read` returns `GET`; `Counters().Ignored==1`.
  - `TestUntrustedPrivateHeaderCounted`: wrap with a test-only peer override (`withPeer` option in an `export_test.go`) giving peer `172.31.99.9`; `IgnoredPrivate==1`.
  - `TestNoSignaturePassthrough`: TLS-like first byte `0x16` then data; untrusted and trusted both read the bytes unchanged; trusted state `StateNoClient`.
  - `TestLocalHeaderNoClient`: LOCAL header; `State()==StateNoClient`; `RemoteAddr()` is the kernel peer.
  - `TestSecondHeaderIsPayload`: two headers back to back; only one consumed; `Read` returns the second header's bytes.
  - `TestMarkerSourceClosed`: header src `192.0.2.1`; conn closed; `MarkerTrusted==1`.
  - `TestTrustedHeaderTimeout`: `HeaderTimeout: 50ms`, client sends nothing; `State()` is `StateFailed` within 1 s; `Timeout==1`.
  - `TestSilentTrustedDoesNotBlockAccept`: one silent trusted client, then a second client sends a valid header; the second is accepted and resolved within 1 s while the first is still pending.
  - `TestCloseDuringPendingParse`: a goroutine blocks in `State()` on a silent trusted conn; `Close()` returns within 100 ms and `State()` returns `StateFailed`.
  - **Mandatory race test (a)** `TestBarrierPendingHeaderCompletesAsNoClient`: a test hook in `export_test.go` (`setParseHook(func(stage string))`, called by the parser with `"signature-read"` after it has consumed the 12-byte signature and before it reads the fixed part) blocks on a channel. The trusted client sends the signature only; the test waits until the hook reports `"signature-read"` (proving the parse is pending mid-header), flips the barrier to true without calling `CloseTrusted()`, sends the rest of a valid PROXY header, releases the hook; `State()==StateNoClient`, `RemoteAddr()` is the kernel peer, `Proxied==0`.
  - **Mandatory race test (b)** `TestBarrierLaterAcceptIsNoClient`: barrier true; a new trusted client sends a full valid PROXY header; `State()==StateNoClient`.
  - `TestCloseTrustedClosesPendingAndOpen`: one pending and one resolved trusted conn plus one untrusted; `CloseTrusted()==2`; the untrusted conn still reads.
- [ ] **Step 2: Run** `go test ./internal/proxyproto/ -run 'Test(Trusted|Untrusted|NoSignature|Local|Second|Marker|Silent|Close|Barrier)' -race`. Expected: build failure.
- [ ] **Step 3: Implement** `listener.go`, `conn.go`, `counters.go` to the interfaces above (counters as atomics plus a mutex-guarded map).
- [ ] **Step 4: Run** the same command. Expected: PASS, no race reports.
- [ ] **Step 5: Commit** `proxyproto: listener with lazy parse state and barrier hook`.

### Task 3: The host-env key

**Files:**
- Modify: `internal/hostenv/hostenv.go` (Optional list at :75-110, new validator beside `validateIngressTargetGroups` :253-285, calls in `Assemble` :231-237 and `Seed` :465)
- Modify: `internal/hostenv/group.go` (`AssembleGroup` :135-138)
- Test: `internal/hostenv/hostenv_test.go`

**Interfaces:**
- Produces: `func ParseProxySources(value string) ([]netip.Addr, error)` in `internal/hostenv` (exported: Task 4 uses it). Empty or whitespace gives `nil, nil`. Each comma-separated entry must parse as IPv4, be in 10/8, 172.16/12 or 192.168/16, with no duplicates and 1 to 16 entries; anything else is `ErrValue` naming `CARLOS_INGRESS_PROXY_SOURCES` only.

- [ ] **Step 1: Write the failing tests**, copying the shape of `TestIngressTargetGroupsHostEnv` (:537), `TestIngressTargetGroupsRefusedWhenNotTargetGroupARNs` (:568) and `TestIngressTargetGroupsInAGroupBoxHostEnv` (:611):
  - `TestProxySourcesHostEnv`: `""`, `"172.31.29.110"`, `"172.31.29.110,172.31.11.189"` seed and fetch unchanged.
  - `TestProxySourcesRefused` (table): `"54.77.110.223"` (public), `"172.31.1.1,172.31.1.1"`, `"fe80::1"`, `"172.31.1.1,"`, 17 entries, `"172.31.1.1/32"`; each `errors.Is(err, ErrValue)` and the message names the key, never the value.
  - `TestProxySourcesInAGroupBoxHostEnv`: the key passes `AssembleGroup` with a valid value and is refused with a public address.
- [ ] **Step 2: Run** `go test ./internal/hostenv/ -run TestProxySources`. Expected: FAIL.
- [ ] **Step 3: Implement**: add `"CARLOS_INGRESS_PROXY_SOURCES"` to `Optional` in sort order; `ParseProxySources`; `validateProxySources(env map[string]string) error` called from `Assemble`, `Seed` and `AssembleGroup` next to `validateIngressTargetGroups`.
- [ ] **Step 4: Run** the same command, then `go test ./internal/hostenv/`. Expected: PASS.
- [ ] **Step 5: Commit** `hostenv: CARLOS_INGRESS_PROXY_SOURCES with validation`.

### Task 4: Edge wiring, health-only gate, barrier, counters

**Files:**
- Create: `internal/edge/proxyingress.go`
- Modify: `internal/edge/edge.go` (the `Serve` listener block at :5290-5312), `internal/edge/hairpin.go` (`hairpinConnContext` :84-92), `internal/edge/ingressdrain.go` (`publicServers` :91-95)
- Test: `internal/edge/proxyingress_test.go`

**Interfaces:**
- Consumes: Task 2's `proxyproto.NewListener`, `Config`, `*Conn`, `State`, `CloseTrusted`, `Counters`, `NoteRefused`; Task 3's `hostenv.ParseProxySources`.
- Produces (methods on `*Edge`, used by Task 5):
  - `func (e *Edge) RaiseTrustBarrier() (closed int, err error)`: write the barrier file (fsync file and directory), set the flag, then `CloseTrusted()` on both listeners; returns the total closed. Idempotent.
  - `func (e *Edge) ResumeTrust() error`: remove the file (fsync directory), then clear the flag.
  - `func (e *Edge) TrustBarrierUp() bool`
  - `func (e *Edge) ProxyCounters() (proxyproto.Counters, bool)`: summed over both listeners; `false` when unarmed.
- Fixed values: barrier file `filepath.Join(dataDir, "edge", "trust-barrier")` (`dataDir` as at `edge.go:5026`); read once before either listener binds; a present file means the barrier is up at start. Header timeout 10 s. Marker `192.0.2.0/24`.
- Behaviour (spec §4.1, §4.5, §4.6):
  - Armed only when `CARLOS_INGRESS_PROXY_SOURCES` parses non-empty; a parse error is fatal at start (`log.Fatal`, naming the key). Unarmed: no other change in this task applies.
  - Wrap order: `listen` -> `ConfigureGroupHairpin` -> `proxyproto.NewListener`, for both listeners.
  - `hairpinConnContext` unwraps `interface{ NetConn() net.Conn }` before its type assertion (loop: TLS conn, then proxy conn).
  - A `ConnContext` on both servers stores the `*proxyproto.Conn` (found by the same unwrapping) in the context without calling `RemoteAddr` or `State`.
  - Handler gate, outermost on both servers: if the conn's `State()` is `StateNoClient`: on `:80` a `GET`/`HEAD` of `lbhealth.Path` calls `e.lbHealthAnswer(w, r)` directly and returns (503 if it declines); every other request gets `503` with `Connection: close`, and `NoteRefused()`. No other state is touched.
  - Journal: at start `edge: proxy protocol: armed on :80 and :443, trusting <sorted list>, barrier <up|down>`; every minute while armed one line with all counters, `proxied` per node address (`proxied_by_node=172.31.29.110:N,172.31.11.189:M`) and the barrier state; `NoClientRefused` or `IgnoredPrivate` moving also logs one warning line a minute (use `e.logThrottled`).
- [ ] **Step 1: Write the failing tests** in `proxyingress_test.go`. Build servers with the production helpers (`publicServers`, `ConfigureGroupHairpin` where a hairpin config fixture exists, and the new wrap) over loopback listeners with `127.0.0.1` trusted:
  - `TestProxiedRequestReachesLimiterAndXFF` (production-wired): a PROXY header from `203.0.113.7` then a request to an instance route whose upstream echoes `X-Forwarded-For`; the upstream sees `203.0.113.7`, and the rate limiter's client key (via the existing test seam used by `ratelimit` tests in `internal/edge`) is `203.0.113.7/32`.
  - `TestNoClientHealthDispatchIgnoresHost`: LOCAL header then `GET /.carlos/lb-health` with `Host` set to an ordinary route, a demo host, and an unknown host; each answer comes from `lbHealthAnswer` (assert its body or status as the existing lbhealth tests do), never a redirect or demo page.
  - `TestNoClientAppRequestRefused`: LOCAL header then `GET /` on `:443` and on `:80`; `503`, `Connection: close`; `NoClientRefused==2`; no upstream call.
  - `TestHairpinSurvivesProxyWrap`: with the hairpin fixture, a hairpin connection's request has `RemoteAddr` equal to the box's public address, as without the wrap.
  - `TestShutdownEndsPendingHeader`: a silent trusted conn; `httpsSrv.Shutdown` with a 6 s context returns before it expires, and `CloseIngress` (W6) likewise.
  - `TestBarrierRacesThroughHandler` (the two mandatory races end to end, through the production handler stack of this task): schedule (a) as in Task 2's test (a), using the same parse hook, and schedule (b) a trusted connection opened after `RaiseTrustBarrier`; on each connection `GET /.carlos/lb-health` on `:80` gets `lbHealthAnswer`'s answer and `GET /` (on `:80` and on `:443` for TLS) gets 503 with `Connection: close`, and no upstream is called.
  - `TestTrustBarrierPersistsAndResumes`: `RaiseTrustBarrier` writes the file and closes trusted conns; a new `Edge` built over the same `dataDir` starts with `TrustBarrierUp()==true`; `ResumeTrust` removes it.
  - `TestUnarmedEdgeUnchanged`: without the key, `ProxyCounters` returns `false` and a request carrying a PPv2 header gets today's response (400 on `:80`).
- [ ] **Step 2: Run** `go test ./internal/edge/ -run 'TestProxied|TestNoClient|TestHairpinSurvives|TestShutdownEnds|TestTrustBarrier|TestBarrierRaces|TestUnarmed' -race`. Expected: FAIL.
- [ ] **Step 3: Implement** `proxyingress.go` and the edits to the interfaces above.
- [ ] **Step 4: Run** the same command, then `go test ./internal/edge/ -run 'Hairpin|LBHealth|IngressDrain|PublicServers'`. Expected: PASS.
- [ ] **Step 5: Commit** `edge: parse PPv2 from the NLB, health-only gate, trust barrier`.

### Task 5: Agent: barrier verbs, socket routes, trust metric

**Files:**
- Modify: `internal/host/hadrain_socket.go` (`handler` :79-95, `drainClient` :~189), `internal/host/hadrain_call.go` (`drainCallOp` :141, `drainCallTxnless` :147, `socketDrainCall` :153, `drainCallResult` :~110), `internal/host/hadrain_call_linux.go`, `internal/host/hadrain_call_other.go`, `internal/host/agent.go` (socket serving condition :1300, metric wiring near :1087), `internal/host/memwatch.go`, `system.go` (verbs beside `group-maintenance` :60-92)
- Create: `internal/host/edgetrust.go` (route handler and metric datum), `internal/host/edgetrust_test.go`

**Interfaces:**
- Consumes: Task 4's `RaiseTrustBarrier`, `ResumeTrust`, `TrustBarrierUp`, `ProxyCounters` (through the `demoEdge` atomic pointer, `agent.go:323`).
- Produces:
  - Routes on the drain socket under a new prefix branch `/v1/edge/`: `POST /v1/edge/trust-barrier` -> `{"barrier":true,"closed":N}`; `POST /v1/edge/trust-resume` -> `{"barrier":false}`; `GET /v1/edge/trust` -> `{"armed":bool,"barrier":bool,"counters":{...},"proxied_by_node":{...}}`. Query strings refused like the ingress handler.
  - Drain-call ops `trust-barrier`, `trust-resume` (txnless), a `drainCallResult.Trust *trustResult` field.
  - Root verbs `carlos system edge trust-barrier`, `carlos system edge trust-resume` and `carlos system edge trust-status` (op role, as `group-maintenance`), each printing one JSON result line; `trust-status` prints `{"armed":bool,"barrier":bool,"counters":{...},"proxied_by_node":{"<ip>":N}}` from `GET /v1/edge/trust` (which carries the same fields); a non-armed box answers "this box is not armed for PROXY protocol" with exit 2. Task 8's collector uses `trust-status`.
  - Socket served when `driver.group != nil || ingressDrainServed(...) || proxySourcesSet(os.Getenv)`.
  - `func trustViolationDatum(dims []types.Dimension, delta uint64, now time.Time) types.MetricDatum` -> `IngressProxyTrustViolations`, unit Count, value `delta` (increase of `NoClientRefused + MarkerTrusted` since the last tick). Published in `memwatch.tick` on armed boxes with `CARLOS_HOST_METRICS=cloudwatch`, dimensions `Deployment` = `CARLOS_DEPLOYMENT_BUCKET` and `Region` = `readRoleRegionConfig(roleRegionConfigPath, CARLOS_REGION).RegionCode` (`group_metrics.go:40-64` pattern), on fixed boxes and members alike, independent of `CARLOS_GROUP_ADMISSION`.
- [ ] **Step 1: Write the failing tests** in `edgetrust_test.go`:
  - `TestEdgeTrustRoutes`: with a fake edge, the three routes answer as above; a query string is 404.
  - `TestDrainSocketServedWhenArmed`: the serving predicate is true for a fixed box with only `CARLOS_INGRESS_PROXY_SOURCES` set, false with nothing set.
  - `TestTrustViolationDatum`: name, unit, dimensions and value for `delta=3`.
  - `TestMemwatchPublishesTrustDelta`: two ticks with counters 0 then 5 put one datum with value 5; an unarmed edge puts none.
  - `TestDrainCallTrustRoundTrip`: `parseDrainCall` accepts the new result field (it uses `DisallowUnknownFields`).
- [ ] **Step 2: Run** `go test ./internal/host/ -run 'TestEdgeTrust|TestDrainSocketServed|TestTrustViolation|TestMemwatchPublishesTrust|TestDrainCallTrust'`. Expected: FAIL.
- [ ] **Step 3: Implement** to the interfaces above, copying the ingress drain op's path end to end.
- [ ] **Step 4: Run** the same command, then `go test ./internal/host/ -run 'Drain|Memwatch|GroupMetric'` and `GOOS=darwin go build ./... && GOOS=windows go build ./...`. Expected: PASS and clean builds.
- [ ] **Step 5: Commit** `host: trust barrier verbs and the trust-violation metric`.

### Task 6: The activation guard

**Files:**
- Modify: `commands.go` (`versionCommand` :210-228), `internal/host/systemapply.go` (`stageCandidate` :2532, `rollback` :2042, `restoreFiles` :2124, the `--recover` path), `internal/host/group_maintenance_prepare.go` (operator rollback, before `beginExecutableChange` :333), `internal/host/units/carlos-system-recover.service` (ExecStart :51), `system.go` (box verbs :60-92)
- Create: `internal/version/features.go`, `internal/host/proxyfeature.go`
- Test: `internal/host/proxyfeature_test.go`, the existing version command test file at the repo root

**Interfaces:**
- Produces:
  - `var Features = []string{"ingress-proxy-v2"}` in `internal/version`.
  - `carlos version --json` prints one line `{"version":"<Build>","features":["ingress-proxy-v2"]}` (spec §7.3). Bare `carlos version` stays byte-identical (install scripts parse it). An older binary given `--json` prints its bare line (`DefaultOn` includes `OnFlag`), which has no `features`, so it is refused.
  - `func binaryHasFeature(ctx context.Context, run func(ctx context.Context, binary string, args ...string) ([]byte, error), binary, feature string) bool` in `proxyfeature.go`: runs `<binary> version --json`, true only when the output parses as JSON and `features` contains `feature`.
  - `func proxyArmed(getenv func(string) string) bool`: `CARLOS_INGRESS_PROXY_SOURCES` non-empty in the box's host.env (read the way `systemapply.go` reads other host.env keys).
  - `func (a *systemApplier) requireFeatures(ctx context.Context, binary string) error`: nil when not armed; otherwise `binaryHasFeature(ctx, a.guardRun-with-systemVersionWait, binary, "ingress-proxy-v2")` or this error: "this box parses PROXY protocol from its load balancer (CARLOS_INGRESS_PROXY_SOURCES is set); <binary> does not, so it cannot run here. Roll forward, or to a build at or above the first one with ingress-proxy-v2."
  - Box verb `carlos system proxy-allows-prev <path>`: exit 0 when not armed or `<path>` has the feature, exit 1 otherwise. It is the recovery unit's gate, the same shape as `exec-sandbox-allows-prev` (`system.go:61`).
- Every activation path checks **before** it disrupts anything:
  - `stageCandidate`, after the existing version check: covers `apply`, system-update adoption and `install-channel` (and so member boot).
  - Operator rollback: `requireFeatures(systemPrevPath(a.optDir))` before `beginExecutableChange` and before the journal is written (`group_maintenance_prepare.go:333-341`). `a.rollback` checks the same at entry, before any ingress drain or quiesce. A refusal leaves no journal and drains nothing.
  - `restoreFiles` keeps a final check on the restore copy before its rename, as defence in depth.
  - Boot recovery: the unit's ExecStart condition chain gains `&& /opt/carlos/carlos system proxy-allows-prev /opt/carlos/carlos.prev` beside `exec-sandbox-allows-prev`. If it fails, the unit falls through to `/opt/carlos/carlos system apply --recover`, whose restore path calls `requireFeatures` on `carlos.prev` and, when refused, leaves the current binary and the recovery journal in place, logs the error at error level and exits non-zero, so the operator sees it.
- [ ] **Step 1: Write the failing tests**:
  - `TestVersionJSONHasFeatures`: `carlos version --json` prints the JSON line with `ingress-proxy-v2`; bare `carlos version` output unchanged.
  - `TestBinaryHasFeature` (table): JSON with the feature: true; JSON without: false; `carlos v0.34.49` (old binary's bare line): false; run error: false.
  - `TestStageRefusesBinaryWithoutFeature`: armed; a fake staged binary printing `carlos v0.34.49` is refused with the message; the running binary path is untouched.
  - `TestStageAllowsWithoutKey`: same fake binary, not armed: allowed.
  - `TestRollbackRefusedBeforeDisruption`: armed; `carlos.prev` lacks the feature; operator rollback fails with the message, no journal file is written, the ingress drain seam and quiesce seam are not called, `/opt/carlos/carlos` unchanged.
  - `TestRecoveryRefusesPrevWithoutFeature`: armed; a recovery journal present; `carlos.prev` lacks the feature; `apply --recover` exits non-zero, the current binary and the journal stay.
  - `TestProxyAllowsPrevVerb`: exit codes 0 (not armed), 0 (armed, feature), 1 (armed, no feature).
  - `TestRecoverUnitGatesPrev`: the recovery unit's ExecStart contains `system proxy-allows-prev /opt/carlos/carlos.prev` inside the `.prev` condition chain (string test, as existing unit tests do).
  Use the fake-binary and `guardRun` seams the existing `systemapply` tests use.
- [ ] **Step 2: Run** `go test ./internal/host/ -run 'TestBinaryHasFeature|TestStage(Refuses|Allows)|TestRollbackRefusedBefore|TestRecoveryRefusesPrev|TestProxyAllowsPrev|TestRecoverUnitGates' && go test . -run TestVersionJSON`. Expected: FAIL.
- [ ] **Step 3: Implement** to the interfaces above.
- [ ] **Step 4: Run** the same commands, then `go test ./internal/host/ -run 'SystemApply|InstallChannel|Rollback|Recover'`. Expected: PASS.
- [ ] **Step 5: Commit** `system: refuse binaries without ingress-proxy-v2 on armed boxes`.

### Task 7: Tofu: target group attributes, sources output, alarms, group precondition

**Files:**
- Modify: `infra/modules/region-host/ingress/main.tf` (`aws_lb_target_group.target` :97-126), `variables.tf`, `outputs.tf`, `alarms.tf`
- Modify: `infra/modules/region-host/group.tf` (precondition :182-187)
- Test: `infra/modules/region-host/ingress/tests/group_ingress.tftest.hcl`, `infra/modules/region-host/tests/group.tftest.hcl`

**Interfaces:**
- Produces (module inputs and outputs the roots use):
  - `variable "preserve_client_ip"`: `map(bool)`, default `{ "80" = true, "443" = true }`, keys exactly `80` and `443`.
  - `variable "proxy_protocol_v2"`: `map(bool)`, default `{ "80" = false, "443" = false }`, keys exactly `80` and `443`; validation refuses any port where `preserve_client_ip[p] == false && proxy_protocol_v2[p] == false` (cross-variable validation, OpenTofu 1.9+; if the module's `required_version` is lower, put it as a precondition on `aws_lb_target_group.target` instead).
  - `variable "proxy_trust_alarm"`: `object({ deployment = string, region = string, topic_arn = string })`, default `null`. A precondition on `aws_lb_target_group.target` refuses `proxy_protocol_v2[each.key] == true` while it is null.
  - `aws_cloudwatch_metric_alarm.proxy_trust` (`count = var.proxy_trust_alarm == null ? 0 : 1`): name `${var.name}-proxy-trust`, `Carlos/Host`, `IngressProxyTrustViolations`, `Maximum`, period 60, 1 of 1, threshold 0, `GreaterThanThreshold`, `treat_missing_data = "notBreaching"`, dimensions `Deployment`/`Region` from the input, `alarm_actions` and `ok_actions` `[topic_arn]`.
  - `aws_cloudwatch_metric_alarm.port_allocation` (same count): `${var.name}-port-allocation`, `AWS/NetworkELB`, `PortAllocationErrorCount`, `Sum`, period 300, threshold 0, `GreaterThanThreshold`, `notBreaching`, dimension `LoadBalancer = aws_lb.nlb.arn_suffix`, same topic.
  - `data "aws_network_interface" "node"` (`for_each = var.zones`), filters `description = "ELB ${aws_lb.nlb.arn_suffix}"` and `subnet-id = each.value.subnet_id`; output `proxy_protocol_sources = sort([for n in data.aws_network_interface.node : n.private_ip])`.
  - `group.tf` precondition: `(tg.preserve_client_ip == "true" || tg.proxy_protocol_v2)` replaces `tg.preserve_client_ip == "true"`; error message: "existing target groups must preserve client IPs or send PROXY protocol v2, and serve TCP 80 and 443 in the group VPC through the selected NLB".
- [ ] **Step 1: Write the failing runs** (`command = plan`, mock provider as in the files today):
  - ingress: `defaults_keep_today` (both TGs `preserve_client_ip == "true"`: the provider exposes it as a string, as `group_ingress.tftest.hcl:79` already asserts; `proxy_protocol_v2 == false`, a bool; no alarms); `ppv2_on_80_with_alarm` (alarm input set, `proxy_protocol_v2 = {"80"=true,"443"=false}` plans); `ppv2_without_alarm_refused` (`expect_failures = [aws_lb_target_group.target]`); `s3_refused` (`preserve_client_ip = {"80"=false,...}` with PPv2 false, `expect_failures = [var.proxy_protocol_v2]` or the TG precondition); `sources_output` (mock two interfaces with `override_data` per zone; output equals the sorted two addresses); `alarms_shape` (asserts names, namespace, metric, statistic, dimensions and actions).
  - group: `existing_tg_s1_accepted`, `existing_tg_s2_accepted`, `existing_tg_s3_refused` via `override_data` on `data.aws_lb_target_group.group_http`/`group_https`.
- [ ] **Step 2: Run** from `infra/modules/region-host/ingress`: `tofu init -backend=false && tofu test -filter=tests/group_ingress.tftest.hcl`; from `infra/modules/region-host`: `tofu test -filter=tests/group.tftest.hcl`. Expected: the new runs fail.
- [ ] **Step 3: Implement** to the interfaces above.
- [ ] **Step 4: Run** the same commands. Expected: all runs pass, the existing ones included.
- [ ] **Step 5: Commit** `infra: PPv2 attributes, NLB sources output, trust alarms`.

### Task 8: Cutover tooling: step gate, probe, convergence record

**Files:**
- Create: `scripts/ppv2-step.py`, `scripts/ppv2_step_test.py`, `scripts/ppv2-probe.py`, `scripts/ppv2_probe_test.py`, `scripts/testdata/ppv2/` (recorded JSON)

**Interfaces:**
- **How a step reaches the root.** Each root passes two maps to the ingress module from one file the script owns, `ppv2.auto.tfvars.json` in the root directory: `{"ppv2_preserve_client_ip":{"80":true,"443":true},"ppv2_proxy_protocol_v2":{"80":false,"443":false}}` (the roots' variable declarations are an infra card's job; the script only reads and writes this file). The script changes exactly one key, plans, and restores the file byte for byte on any refusal.
- **Which resource.** `--tg-address` is the tofu address of the TG (for example `module.ingress_ie.aws_lb_target_group.target["443"]`); the script checks `tofu state show -json` for that address has `arn == --tg-arn` and `port == --port` before anything else.
- **Steps and predecessors** (spec §6.2): `A80` (PPv2 on, `:80`), `A443`, `B80` (preservation off, `:80`), `B443`; reverse `R443` and `R80` (preservation on). Predecessor map: `A80` needs the prerequisites record `prereq.json` (all targets armed with the module's addresses, barrier down, alarm OK, both TGs in S0); `A443` needs `A80.json` passed; `B80` needs `A443.json`; `B443` needs `B80.json`; `R443` and `R80` need nothing. Any other move, any move from S3, and anything that would turn PPv2 off is refused (there is no step for it).
- **`ppv2-step.py apply`**: `--root <dir> --profile <p> --region <r> --nlb-arn <arn> --tg-arn <arn> --tg-address <addr> --port {80,443} --step {A80,A443,B80,B443,R443,R80} --targets <instance-id,...> --record-dir <dir>`. It reads live attributes (`aws elbv2 describe-target-group-attributes`), classifies S0 to S3, checks the move and the predecessor record (whose `nlb_arn` must match), collects every target's `carlos system edge trust-status` over SSM (`aws ssm send-command` with `AWS-RunShellScript`) and refuses if any barrier is up or any target is unarmed, edits the tfvars key, runs `tofu plan -target=<tg-address> -out`, refuses unless `tofu show -json` has exactly one resource change, at that address, with exactly that one attribute differing, then applies the saved plan and writes `<step>-applied.json` (`nlb_arn`, `port`, `step`, `applied_at`, baseline `trust-status` of every target).
- **`ppv2-step.py converge`**: `--step <s> --record-dir <dir> --probe-records <a.json>,<b.json> --targets ... --profile --region --tg-arn`. Runs after `apply`: polls `describe-target-health` every 10 s and every target's `trust-status` every 30 s until the probe records arrive, then writes `<step>.json` with `"passed": true` only when all of: both probe records (one per NLB address, each started after `applied_at`, same port) passed; every target healthy at every poll; on every target, `malformed`, `timeout`, `ignored_private`, `marker_trusted` and `no_client_refused` did not move from the baseline; and for `B80`/`B443`, every target's `proxied_by_node` rose for **both** node addresses.
- **`ppv2-probe.py`** (spec §6.4, §10), on the probe host: `--nlb-ip <addr> --port {80,443} --host <echo host> --path <echo path> --expect-client <public ip> --source-ports <lo>-<hi> --expect {s0,s1,s2} --out <record.json>`. Every 2 s, on fresh connections bound to its port range: a plain request (`:443` must answer 200 with `X-Forwarded-For` last entry equal to `--expect-client`; `:80` must answer 302, not followed) and a marker request (PPv2 header with source `192.0.2.1`, then the same request; S0 expects the plain answer, S1/S2 expect a failure: an answer of 400, a TLS alert, or a close). Pass after 30 consecutive matching attempts; fail at once on a plain answer that differs, or an echo containing `192.0.2.1`. The record carries `nlb_ip`, `port`, `started_at`, `passed` and every attempt.
- [ ] **Step 1: Write the failing tests** (`unittest`, recorded JSON and fake `aws`/`tofu` executables on `PATH`, no network):
  - `ppv2_step_test.py`: `test_allowed_moves`; `test_refused_moves` (S0->S2, S2->S0, S1->S0, from S3); `test_predecessor_map` (each step's required record, and a record for another NLB refused); `test_address_must_match_state`; `test_plan_must_change_one_attribute` (two attributes, two resources, or another address refused; the tfvars file restored byte for byte); `test_barrier_up_refuses`; `test_unarmed_target_refuses`; `test_converge_needs_both_probe_records`; `test_converge_fails_on_counter_move`; `test_converge_fails_on_unhealthy_poll`; `test_b_convergence_needs_both_nodes`.
  - `ppv2_probe_test.py`: `test_expectations_table` (each state x port x plain/marker, from recorded responses); `test_wrong_client_echo_fails` (an echo of another address fails even when consistent); `test_forgery_echo_fails_fast`; `test_thirty_consecutive_needed`.
- [ ] **Step 2: Run** `python3 -m unittest scripts/ppv2_step_test.py scripts/ppv2_probe_test.py`. Expected: FAIL.
- [ ] **Step 3: Implement** both scripts with `argparse`, `subprocess` for `aws`/`tofu`, `socket`/`ssl` for the probe.
- [ ] **Step 4: Run** the same command. Expected: PASS.
- [ ] **Step 5: Commit** `scripts: PPv2 step gate, convergence record and probe`.

### Task 9: Runbook: the vN floor and the cutover card

**Files:**
- Modify: `docs/region-ha-runbook.md` (new section "PROXY protocol v2 on the region NLBs")

**Content (spec §6, §7.3), plain prose, one screen:** the prerequisites in order (§6.1, with the bootstrap object before the key); the steps through `scripts/ppv2-step.py apply` and `converge` with the probe on both NLB addresses; rollback ends at S1; the S3 incident (barrier, preservation on, verify, resume); and **the floor**: once A80 is done on a region's NLB, no build below vN on its targets; the release recipe reads `proxy_protocol_v2.enabled` on every region NLB target group before promoting a build to a channel, changing a bootstrap object or re-pinning a launch template, and refuses builds below vN; the roll card names the exact rollback build (vN or later) or a forward fix, and checks the armed lines and the trust alarm after the roll.

- [ ] **Step 1: Write the section.**
- [ ] **Step 2: Check** every command and flag named exists in Tasks 5, 6 and 8 (`grep` the script and the CLI help).
- [ ] **Step 3: Commit** `docs: region HA runbook, PPv2 cutover and the vN floor`.

### Task 10: Integration artifacts: CLI projection, parity, docs, census

**Files:**
- Modify: `parity/cli.tsv` (regenerated), `parity/parity.tsv`, `docs/site/cli.md`, the parity page `make parity-doc` writes
- Create: `testdata/plan14-root-reads-edge-ppv2.tsv`, its line in `testdata/plan14-root-reads-chain.tsv`, `docs/superpowers/notes/census-proposal-edge-ppv2.md` (all written by `make census-propose`), `docs/superpowers/notes/census-claims-edge-ppv2.tsv`

**Interfaces:** none new; this task makes the enforced repository checks pass for Tasks 3 to 7 (AGENTS.md "The census", and the CLI and parity rules).

- [ ] **Step 1: CLI projection and parity.** Run `go test . -run TestCLIProjection -update`; add `parity/parity.tsv` rows for `system edge trust-barrier`, `system edge trust-resume`, `system edge trust-status` and `system proxy-allows-prev` (box/op audience, as the neighbouring `system` rows), and for the `version --json` flag if the projection lists flags; add the `docs/site/cli.md` headings the docsite test asks for; run `make parity-doc`.
- [ ] **Step 2: Verify:** `go test . -run 'TestCLIProjection|TestParity'` and `go test ./internal/parity/ ./internal/docsite/`. Expected: PASS.
- [ ] **Step 3: Census.** `make census-card`; write `docs/superpowers/notes/census-claims-edge-ppv2.tsv` with one line per changed unit (`<file>:<unit><TAB><what changed, and the read added if any>`), naming in particular: the edge's new read of `<dataDir>/edge/trust-barrier` (written only by the agent's own verb through the drain socket); the recovery unit's new `proxy-allows-prev` gate; `requireFeatures` running the staged or previous binary (already run by `stageCandidate` today); the new host-env key; the infra changes. Then `make census-propose NAME=edge-ppv2 CLAIMS=docs/superpowers/notes/census-claims-edge-ppv2.tsv`.
- [ ] **Step 4: Verify:** `go test ./internal/provision/ -run 'TestPlan14RootReadCensus|TestCensusScopeIsTheRootBinary'`. Expected: PASS.
- [ ] **Step 5: Commit** `census, parity and CLI docs for edge PPv2`. The census card goes to the whole-branch Astra review, whose brief asks for a verdict per unit and envelope; the verdict is recorded on #280.

