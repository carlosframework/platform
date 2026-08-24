# Multi-region ingress, plan 2 of 3: backhaul (spec Part 3)

> **For agentic workers:** REQUIRED SUB-SKILL: Use
> superpowers:subagent-driven-development (recommended) or
> superpowers:executing-plans to implement this plan task-by-task. Steps
> use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Ship spec Part 3 — home resolution, the mesh key, edge-to-edge
backhaul with a structural one-hop guard, and the serving-class rules —
dormant on single-box deployments.

**Architecture:** Each box publishes `control/edges/<box>.json` (its EIP
and homed hosts); every edge folds these into a host→home map on a 30s
poll (spec amended: NOT serial-bumped — boxes never write
`control/serial`). A remote edge answers a hello for a host homed
elsewhere by dialing the home EIP:443 with ordinary SNI plus two trust
headers (mesh-key HMAC + `X-Carlos-Hop: 1`); the receiving edge serves
locally and never forwards again. The housekeeper mints the mesh key
create-only. Static/bake routes become adopt-everywhere; public-addr
routes probe-everywhere; exec/unit/socket/tunnel stay home-boxed and
backhaul. Steering (Part 4) is plan 3 — nothing here touches DNS.

**Tech Stack:** Go; `release.Store` (create-only Put with empty ifMatch =
the CAS); stage 1-2's mirror/poll patterns in `internal/edge/certsync.go`
as the house idiom for bucket-fed edge state.

## Global Constraints

- Spec: `docs/superpowers/specs/2026-08-20-multi-region-ingress-design.md`
  Part 3. Key shapes verbatim: `control/edges/<box>.json`,
  `control/edge-mesh-key`. Hop headers verbatim: `X-Carlos-Hop: 1` and
  `X-Carlos-Hop-Auth: <unix>:<hex>` (**amendment, 2026-08-22, T7**: this
  line originally read `<hex hmac>`, omitting the leading unix timestamp
  `signHop` actually prepends — File Structure's own Task 2 Interfaces
  section below had the right shape all along; ledgered as a Task 2 minor
  finding, fixed here rather than left to drift from the code).
- **Nothing writes `control/serial`.** Task 1 amends the spec's Part 3
  line that said the edges file is serial-bumped (same correction the
  certs took in stage 1-2): edges files ride their own 30s poll.
- **Wire-shape changes are additive.** The edges-file schema starts
  versioned (`"v":1`) and its `hosts` values are objects
  (`{"role":"home"}`) per the spec's read-local anticipation — the role
  field ships now, only `"home"` is ever written.
- **One hop, ever.** A received hop is NEVER re-forwarded; stale-map
  refusal is `503` + `Retry-After: 2`.
- **The door ACL never serves `control/edge-mesh-key`** — already
  tripwired in `internal/edge/storedoor_test.go` (Task 6 of plan 1);
  Task 3 must not weaken that test.
- Mesh-key HMAC: SHA-256, over `host + "\n" + unix-timestamp`, ±30s skew
  bound, hex-encoded. Rotation is dual-accept and the READ side ships in
  v1 (spec Part 3): the mirror reads both `control/edge-mesh-key` and
  `control/edge-mesh-key.next`; `verifyHop` accepts either; `signHop`
  always signs with `.next` when present. Promotion (operator copies
  `.next` over the key and deletes `.next`) is a documented runbook
  step, not code — but a fleet mid-rotation must interoperate, which the
  dual-accept reader guarantees. Task 2's tests cover the both-keys
  case.
- Gate before every commit: `go build ./... && go vet ./... &&
  go test ./... -count=1`, `GOOS=darwin go build ./...`, `gofmt -l` clean
  on touched files, `-race` on `internal/edge` and `internal/host`, env
  `GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off`.
- Production channel names in `internal/release/laddercheck_test.go`
  untouched. Tests shelling out to the carlos binary use `carlosTestEnv`
  + scratch `cmd.Dir`.
- Dormancy: with one box, the home map contains only that box, every
  route is local, no hop is ever dialed, and the mesh key mints once and
  sits unused. Every task states its single-box inertness.

## File Structure

- `internal/host/edgesfile.go` + `_test.go` — the per-box publisher (T1)
- `internal/host/housekeeper.go` — mesh-key mint duty (T2, additive)
- `internal/edge/mesh.go` + `_test.go` — key mirror, HMAC sign/verify,
  hop-header vocabulary (T2/T3)
- `internal/edge/homemap.go` + `_test.go` — edges-prefix mirror + lookup
  (T3)
- `internal/edge/edge.go` — hop acceptance in the request path (T3),
  backhaul dial in the miss path (T4)
- `internal/provision/reconcile.go` — everywhere-class adoption (T5)
- `internal/edge/backhaul_e2e_test.go` — two-edge proof (T6)

---

### Task 1: The edges file — each box publishes what it homes

**Files:**
- Create: `internal/host/edgesfile.go`
- Test: `internal/host/edgesfile_test.go`
- Modify: `internal/host/agent.go` (arm the loop where
  `registrySnapshotLoop` is armed — find it with
  `grep -n registrySnapshotLoop internal/host/agent.go`)
- Modify: `docs/superpowers/specs/2026-08-20-multi-region-ingress-design.md`
  (the Part 3 "serial-bumped on change" sentence → 30s-poll amendment,
  dated, same style as the certs amendment)

**Interfaces:**
- Consumes: `readPublicIP()` (`internal/host/agent.go:1421-1426`, IMDSv2
  best-effort — reuse, don't duplicate; empty string means "no public
  IP", publish the file anyway with `"eip":""` so the DR runbook still
  gets the hosts list); the box label the snapshot pass uses (same
  derivation — find `registrySnapshotLoop`'s label source and share it);
  `reg.List()` for the routes this box serves.
- Produces: key `control/edges/<box>.json`, schema (exact):

```json
{"v":1,"box":"annie-welding","eip":"99.81.104.219","generation":"2026-08-22T09:00:00Z","hosts":{"app.example.com":{"role":"home"}}}
```

  and `edgesFileKey(box string) string` returning
  `"control/edges/" + box + ".json"` — Task 3's mirror parses this
  schema; the `role` object form is load-bearing (read-local
  anticipation).

- [ ] **Step 1: Failing tests.** In `edgesfile_test.go` (reuse the
  package's existing fake store + scratch registry helpers — the
  snapshot tests show the idiom):

```go
func TestEdgesFilePublishesHomedHosts(t *testing.T) {
	s, reg := edgesTestStore(t), edgesTestRegistry(t) // adapt to real helpers
	seedRoute(t, reg, "app.example.com")              // any served kind
	var lastBody []byte
	if err := edgesFilePass(context.Background(), s, reg, "annie", "1.2.3.4", &lastBody); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(context.Background(), "control/edges/annie.json")
	if err != nil {
		t.Fatal(err)
	}
	var f edgesFile
	if err := json.Unmarshal(got, &f); err != nil {
		t.Fatal(err)
	}
	if f.V != 1 || f.Box != "annie" || f.EIP != "1.2.3.4" {
		t.Fatalf("file = %+v", f)
	}
	if r, ok := f.Hosts["app.example.com"]; !ok || r.Role != "home" {
		t.Fatalf("hosts = %+v", f.Hosts)
	}
}

func TestEdgesFileSkipsWriteWhenUnchanged(t *testing.T) {
	// Second pass with identical registry state writes nothing:
	// compare the store's put-count across two passes (fake store
	// exposes writes; adapt). The change-gate is the marshaled body,
	// EXCLUDING generation (a timestamp-only refresh is not a change).
}
```

- [ ] **Step 2: Verify failure** —
  `go test ./internal/host/ -run EdgesFile -count=1` → undefined.

- [ ] **Step 3: Implement.** `edgesFile` struct mirroring the schema;
  `edgesFilePass(ctx, s, reg, box, eip string, last *[]byte) error`
  building hosts from `reg.List()` (every route row this box serves —
  ALL kinds; the serving-class split is the READER's business, Task 3),
  marshaling with `generation` = `time.Now().UTC().Format(time.RFC3339)`,
  change-gated on the body-minus-generation (marshal a copy with
  `Generation: ""` for comparison), written with the package's
  `putReplacing`. Loop `edgesFileLoop(reg)` at the snapshot loop's
  cadence and arming site (5min + jitter is fine — home moves are
  placement events, not per-request events; the hop's stale-map 503 +
  converge heals faster paths). Single-box inertness: the file exists
  and nobody reads it until Task 3 ships.
- [ ] **Step 4:** `go test ./internal/host/ -count=1` → PASS.
- [ ] **Step 5: Spec amendment** — replace the Part 3 sentence claiming
  the edges file is "serial-bumped on change" with: written by each box's
  own loop, change-gated; edges MIRROR the prefix on a 30-second poll
  (`control/serial` stays console-written; dated amendment note).
- [ ] **Step 6: Commit**

```bash
git add internal/host/edgesfile.go internal/host/edgesfile_test.go internal/host/agent.go docs/superpowers/specs/2026-08-20-multi-region-ingress-design.md
git commit -m "host: per-box edges file — what this box homes, for the fleet's home map"
```

---

### Task 2: The mesh key — housekeeper mints, edges mirror, HMAC vocabulary

**Files:**
- Create: `internal/edge/mesh.go`
- Test: `internal/edge/mesh_test.go`
- Modify: `internal/host/housekeeper.go` (a standalone `mintMeshKeyLoop`,
  armed beside `edgesFileLoop` in `RunAgent` — **Amendment (2026-08-22,
  review):** the line above originally read "the `runHousekeeperDuties`
  call at ~:1632 gains the mint duty beside `prune`", i.e. folded into
  `retentionLoop`'s tick; that is wrong and this File Structure section's
  own `internal/host/housekeeper.go` entry ("mesh-key mint duty, T2,
  additive") was the plan's real intent all along. `retentionLoop` returns
  early — never arming at all — on a box without `CARLOS_RELEASE_PUBKEY`,
  and such a box still wins the housekeeper election, so a mint duty living
  only inside it would silently never run fleet-wide. The mint needs its
  own loop, gated on nothing but deployment-store presence, mirroring
  `edgesFileLoop`'s shape.)
- Modify: `internal/host/housekeeper_test.go` (duty-count expectations,
  if any assert exact duty sets)

**Interfaces:**
- Consumes: `runHousekeeperDuties(gate, duties...)` shape from
  `internal/host/housekeeper.go` (read it first — add the mint as a
  second duty callback, same quiet-when-not-held contract);
  `release.Store.Put` with empty `ifMatch` (create-only — this IS the
  CAS; a lost race is success-by-other).
- Produces (in `internal/edge/mesh.go`, exported within the package):
  - `const meshKeyKey = "control/edge-mesh-key"`
  - `mintMeshKey(ctx, s) error` — 32 random bytes hex-encoded,
    create-only Put; `os.ErrExist`-shaped refusal = already minted =
    success (log at debug, not error). Called from host via a tiny
    exported wrapper (`edge.MintMeshKey`) so the duty lives beside the
    housekeeper.
  - `signHop(key []byte, host string, now time.Time) string` — hex HMAC
    SHA-256 over `host + "\n" + strconv.FormatInt(now.Unix(), 10)`,
    returned as `"<unix>:<hex>"` so the verifier gets the timestamp.
  - `verifyHop(key []byte, host, header string, now time.Time) bool` —
    parse, ±30s skew bound, `hmac.Equal`.
- Header names (Task 3/4 use verbatim): `X-Carlos-Hop: 1`,
  `X-Carlos-Hop-Auth: <unix>:<hex>`.

- [ ] **Step 1: Failing tests:**

```go
func TestMintMeshKeyIsCreateOnly(t *testing.T) {
	s := meshTestStore(t)
	if err := mintMeshKey(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	first, _ := s.Get(context.Background(), meshKeyKey)
	if err := mintMeshKey(context.Background(), s); err != nil {
		t.Fatalf("second mint must be success-by-other: %v", err)
	}
	second, _ := s.Get(context.Background(), meshKeyKey)
	if !bytes.Equal(first, second) {
		t.Fatal("second mint replaced the key")
	}
}

func TestHopSignatureRoundTripsAndBoundsSkew(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	now := time.Unix(1_766_000_000, 0)
	h := signHop(key, "app.example.com", now)
	if !verifyHop(key, "app.example.com", h, now.Add(29*time.Second)) {
		t.Fatal("within skew must verify")
	}
	if verifyHop(key, "app.example.com", h, now.Add(31*time.Second)) {
		t.Fatal("past skew must refuse")
	}
	if verifyHop(key, "other.example.com", h, now) {
		t.Fatal("host is bound into the mac")
	}
	if verifyHop([]byte("wrong-key-wrong-key-wrong-key-00"), "app.example.com", h, now) {
		t.Fatal("wrong key must refuse")
	}
}
```

- [ ] **Step 2: verify failure. Step 3: implement** per the interfaces
  above; wire the host-side duty as its own loop (**Amendment
  (2026-08-22, review):** NOT folded into `retentionLoop`'s
  `runHousekeeperDuties(housekeeperGate, prune, mintMesh)` call as this
  step originally showed — see the Files section above for why):

```go
runHousekeeperDuties(housekeeperGate, mint)
```

  called from `mintMeshKeyLoop`'s own `for { sleep; ... }`, armed
  unconditionally on store presence (mirroring `edgesFileLoop`) rather
  than riding `retentionLoop`'s `CARLOS_RELEASE_PUBKEY` gate.

  `mint` closes over the deployment store and calls `edge.MintMeshKey`;
  a mint error logs and does not fail the tick (idempotent next tick).
  Single-box inertness: key mints once, nothing
  reads it until Tasks 3-4.
- [ ] **Step 4:** package gates both packages. **Step 5: Commit**
  `edge+host: mesh key — housekeeper mints create-only, HMAC hop vocabulary`.

---

### Task 3: Hop acceptance + the home map mirror

**Files:**
- Create: `internal/edge/homemap.go`
- Test: `internal/edge/homemap_test.go`, additions to `mesh_test.go`
- Modify: `internal/edge/edge.go` (request path — where the edge has
  resolved `lookupUpstream(host)` successfully, BEFORE proxying: the
  hop-header handling; find the request entry with
  `grep -n "func (e \*Edge) ServeHTTP\|lookupUpstream(host)" internal/edge/edge.go`)

**Interfaces:**
- Consumes: Task 1's `edgesFile` schema + `control/edges/` prefix; Task
  2's `verifyHop` + mesh-key mirror (a `meshKey()` accessor on the same
  30s poll — fold the key read into the home-map mirror's refresh, one
  loop for both).
- Produces:
  - `homeMap` mirror: `Refresh(ctx) error` (list `control/edges/`, get
    each, last-good on partial failure — copy `certMirror`'s
    carry-forward idiom from `certsync.go`), `Home(host string) (eip
    string, box string, ok bool)` — hosts map folded across files;
    OWN-BOX entries excluded from backhaul candidacy (a host homed here
    is served here).
  - Hop acceptance in the request path (exact behavior, Task 6 proves
    it): if `X-Carlos-Hop` present AND `verifyHop` passes → serve the
    route locally; append client IP to `X-Forwarded-For` (trust the
    inbound XFF only on a verified hop); if the host is NOT locally
    served (stale map on the sender) → `503` + `Retry-After: 2`, NEVER
    a re-forward. If the header is present but verification fails →
    strip `X-Forwarded-*`, treat as an ordinary client.
- Single-box inertness: the home map holds only this box → `Home()`
  never offers a remote target; hop headers never arrive (nothing sends
  them).

- [ ] **Step 1: Failing tests** — homemap fold/exclude-own/last-good
  (mirror `certsync_test.go`'s fake-store patterns):

```go
func TestHomeMapFoldsAndExcludesOwnBox(t *testing.T) {
	s := meshTestStore(t)
	putJSON(t, s, "control/edges/annie.json", `{"v":1,"box":"annie","eip":"1.1.1.1","hosts":{"a.test":{"role":"home"}}}`)
	putJSON(t, s, "control/edges/betty.json", `{"v":1,"box":"betty","eip":"2.2.2.2","hosts":{"b.test":{"role":"home"}}}`)
	m := newHomeMap(s, "annie")
	if err := m.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if eip, box, ok := m.Home("b.test"); !ok || eip != "2.2.2.2" || box != "betty" {
		t.Fatalf("b.test home = %s/%s/%v", eip, box, ok)
	}
	if _, _, ok := m.Home("a.test"); ok {
		t.Fatal("own-box hosts must not offer a backhaul target")
	}
}
```

  plus hop-acceptance handler tests: verified hop on a served host →
  200 + XFF honored; verified hop on an unserved host → 503 with
  `Retry-After: 2` and NO outbound dial (fake dialer asserts zero
  calls); unverified hop header → served as ordinary client with
  forwarded headers stripped.
- [ ] **Step 2: verify failure. Step 3: implement**; the mirror loop
  runs beside the cert mirror's (same 30s cadence, same
  start-after-boot-refresh ordering, same stop-channel shape — fix the
  discarded-literal lifecycle the cert mirror still has ONLY if you
  touch that line anyway; otherwise leave it, it's ledgered).
- [ ] **Step 4:** `go test ./internal/edge/ -count=1 -race`.
- [ ] **Step 5: Commit** `edge: home map mirror + one-hop acceptance`.

---

### Task 4: Backhaul dialing — the miss path reaches the home edge

**Files:**
- Modify: `internal/edge/edge.go` (the point where a hello/request for a
  KNOWN-remote host currently dead-ends — after `lookupUpstream` misses
  locally; and the proxy construction for the hop)
- Test: `internal/edge/homemap_test.go` additions

**Interfaces:**
- Consumes: `homeMap.Home(host)`, `signHop`, the mesh key accessor;
  Go's `httputil.ReverseProxy` per the file's existing proxy idioms
  (`multiProxy`/`tcpProxy` show the house style — read them first).
- Produces: `backhaulProxy(host, eip string)` — an HTTP proxy dialing
  `eip:443` with TLS `ServerName: host` and standard verification
  (the home edge presents a real cert — the mirror distributed it),
  setting `X-Carlos-Hop: 1` + `X-Carlos-Hop-Auth: signHop(...)`,
  appending XFF. Timeouts: dial 5s, response-header 30s, no whole-body
  deadline (streaming; matches the fleetapi client ruling). WebSockets:
  the existing proxy layer's upgrade handling applies unchanged —
  verify, don't reinvent.
- Routing precedence (exact): local `lookupUpstream` hit → serve
  locally (unchanged, always). Miss + `Home(host)` hit → backhaul. Miss
  + no home → today's 404/refusal path unchanged. A request that
  ARRIVED as a verified hop never consults `Home` (Task 3's guard).
- Single-box inertness: `Home` never offers a target → the new branch
  is dead code until a second box publishes.

- [ ] **Step 1: failing tests** — precedence table driven: local-hit
  ignores home map (fake home map poisoned to prove it); miss+home
  dials the fake home edge (httptest TLS server asserting SNI, hop
  headers present and verifying, XFF appended); miss+no-home = 404
  path unchanged; hop-arrived request never dials (zero-call fake).
- [ ] **Step 2: verify failure. Step 3: implement. Step 4:**
  `-race` package run. **Step 5: Commit**
  `edge: backhaul — remote-homed hosts dial the home edge, one hop, real TLS`.

---

### Task 5: Serving classes — static/bake adopt everywhere

**Files:**
- Modify: `internal/provision/reconcile.go` (the box-side gate deciding
  which records this box materializes — find it via `routeFor` /
  the tenancy gate; the change: records whose kind is `static` or
  bake-served are adopted by EVERY platform box, not only their home)
- Test: `internal/provision/reconcile_test.go`

**Interfaces:**
- Consumes: the record kind vocabulary already in
  `internal/provision/provision.go` (read the Kind constants — do NOT
  invent names); the reconciler's existing region/pool/home gates.
- Produces: the class rule, stated in one place with the spec's table
  cited: static/bake = everywhere; addr with public IPs = everywhere
  (this is ALREADY true if addr records pass the tenancy gate on all
  boxes — VERIFY and add the pinning test rather than assuming;
  loopback/link-local addrs are home-boxed — the #177 validAddr rules
  already refuse link-local in Addrs, and loopback single-Addr rows are
  legacy: they stay wherever they are, gate unchanged);
  exec/unit/socket/tunnel = home-boxed (unchanged — the pinning test
  proves the gate still refuses them off-home).
- Single-box inertness: "every box" = the one box; adoption outcomes
  identical.

- [ ] **Step 1: failing tests** — a static record with a fleet_box/home
  naming ANOTHER box still materializes here; an exec record homed
  elsewhere still does NOT; an addr record with public upstreams
  materializes here regardless of home (or, if the current gate already
  admits it, the test pins that fact).
- [ ] **Step 2: verify failure (or document already-green as a pin).
  Step 3: implement the gate change with the class table as the comment.
  Step 4:** full `go test ./internal/provision/ ./internal/host/ -count=1`
  (host consumes reconcile). **Step 5: Commit**
  `provision: serving classes — static and bake adopt on every edge`.

---

### Task 6: Two-edge backhaul e2e

**Files:**
- Create: `internal/edge/backhaul_e2e_test.go`

**Interfaces:** consumes everything above; harness pattern =
`certsync_e2e_test.go` (in-process edges, one fake store).

- [ ] **Step 1: the test.** One fake store. Edge A homes
  `app.backhaul.test` (a local upstream serving a marker body); both
  boxes publish edges files (write them directly into the store per Task
  1's schema — the host loop isn't in-process here); mesh key minted;
  both edges' mirrors refreshed. Drive a request for `app.backhaul.test`
  into edge B:
  - B backhauls to A (assert the marker body served through B, XFF
    carries the client, exactly ONE dial on A's counter).
  - Poison the map (point the host at a third, dead EIP) → B answers
    502/504-class from the dial failure path, never loops.
  - Stale-map case: B's map says A homes a host A no longer serves →
    A answers 503 + `Retry-After: 2`, and B does NOT re-dial (one hop).
  - Tampered hop: flip a byte in the auth header → A treats it as an
    ordinary client (serves its 404 path for an unserved host, no hop
    semantics), forwarded headers stripped.
  - Single-box regression pin: an edge with only its OWN edges file
    serves local routes exactly as before and never dials (zero-call
    fake dialer).
- [ ] **Step 2:** `-race -count=3` on the new test; full gate.
- [ ] **Step 3: Commit** `edge: e2e — one-hop backhaul across two edges`.

---

### Task 7: Rollout bookkeeping

**Files:**
- Modify: the spec (Part 3 rows → implemented-dormant with commits);
  this plan (rollout notes below).

- [x] Fill the rollout notes: stage-5 arming now needs — per-box edges
  files verified present for every armed box BEFORE steering (plan 3)
  ever points DNS at a second edge; mesh-key presence check; the
  backhaul path exercised on the dev/Kass deployment before flagship AU
  (first two-real-boxes deployment); #244's bare-edge note extends to
  the mesh key (a bare edge with a bucket can read it — same trust
  envelope as certs, record it).
- [x] Full gate; commit `docs: backhaul rollout notes`.

## Rollout notes (filled by Task 7 at execution)

Synthesized from the SDD ledger (`progress.md`) across all six
implementation tasks and their reviews. This plan ships stages 1–3 (the
spec's Part 3 rows) dormant on single-box deployments; nothing below is
armed by merging this branch — it is the checklist and the open-questions
list for the rollout that follows, including the stage-5/6 arming this
plan's own spec Part 4 describes.

### Gates from the whole-branch final review (2026-08-22)

The whole-branch final review (2026-08-22) marked two items
MUST-FIX-BEFORE-STAGE-5. Recorded here as gates on the checklist below,
not left to stand alone in the review record:

a. **Seed the edges-file change-gate (`*last`) from the bucket at loop
   arm.** `edgesFilePass`'s change-gate (`internal/host/edgesfile.go`,
   Task 1) compares each pass's body against `*last`, but `*last` starts
   nil at process start, in memory only. Two consequences follow from
   that until it is seeded: a box that restarts during a transient
   `readPublicIP()` miss (an IMDS blip) publishes `"eip":""` over its own
   last-good file instead of falling back to it — the `eip == "" && *last
   != nil` carry-forward this file already has only helps once `*last`
   is populated, and right after a restart it never is — and separately,
   every restart forces one gate-crossing write regardless of whether
   anything about the box's routes actually changed, churning the
   object's ETag on every box bounce. Seeding `*last` from the bucket's
   current `control/edges/<box>.json` at loop arm (read-old-then-loop,
   the same shape the loop already uses for its steady-state reads)
   closes both. Land this as the FIRST commit of the stage-5 arming
   branch, before anything else in the checklist below runs against a
   real second box.
b. **Visibility for the two stuck-state paths before steering sends
   sustained traffic.** Both are silent today. `staleHopRefusal`
   (`internal/edge/homemap.go:551`) answers a sender stuck dialing a home
   box whose map has moved on with a correct 503, but nothing is LOGGED
   on either end, so a sender looping into it during a stuck map
   propagation produces zero signal. The backhaul 502 `ErrorHandler` is
   unthrottled the other direction — one log line per failed dial, not a
   throttled cadence (detail and cross-ref: item 14 below). Neither is a
   correctness bug, but both need eyes before Part 4 (steering) can
   legitimately point real, sustained traffic at this path — the
   dormant/low-volume window this plan ships into is where to add the
   logging, not after a stuck-move incident goes unseen in production.

### Stage-5 arming checklist (before flagship AU, before any real second box)

1. **Per-box edges files verified present for every armed box, BEFORE
   plan 3 (steering) ever points DNS at a second edge.** The home map is
   built by folding `control/edges/<box>.json` for every box the mirror
   can list (`internal/edge/homemap.go`, Task 3); a box that never
   published one is invisible to every other edge's map, so a route
   homed there is neither served locally by strangers' hellos (fine) nor
   backhaul-reachable (NOT fine, once steering can legitimately land
   traffic on a box that has nothing to route it with). No CLI/console
   surface exists for this today — same box-local-only shape as the
   registry-snapshot check plan 1's rollout notes carry — so it is a
   direct-bucket list, consistent with CLAUDE.md's operate-via-API-and-CLI
   carve-out for platform-internal work:

   ```bash
   aws --profile <profile> s3 ls s3://<control-bucket>/control/edges/
   ```

   Expect exactly one `<box>.json` per box that is supposed to be armed.
   A missing entry means that box's `edgesFileLoop` has not ticked yet
   (5min + jitter cadence) or is not running — resolve before arming
   steering, not after.
2. **Mesh-key presence check.** `control/edge-mesh-key` must exist and
   every armed box's mirror must have it loaded before any hop can verify
   (`internal/edge/mesh.go`, Task 2). Same direct-bucket check:
   `aws s3 ls s3://<control-bucket>/control/edge-mesh-key`. Absence means
   no box has yet won the housekeeper election with `mintMeshKeyLoop`
   armed — check the housekeeper's acquisition log line
   (`internal/host/housekeeper.go`) on whichever box should hold it.
   **Rotation runbook pointer:** there is no standalone rotation runbook
   document yet — the only written procedure is this plan's own Task 2
   Global Constraints section above (`control/edge-mesh-key.next`,
   dual-accept read on both `verifyHop` callers, promotion = operator
   copies `.next` over the key and deletes `.next`). File a real runbook
   doc before the first live rotation rather than pointing operators at a
   plan file; until then, this paragraph IS the pointer. **Propagation
   window is ≤1 poll** (30s, the home-map/mesh-key mirror's shared
   cadence) per Task 2's ledgered honest-header fix (`0c07490`) — during
   that window some edges verify hops under the old key, some under
   `.next`; dual-accept on both is what makes that safe, not a race to
   avoid. **A corrupt key is operator-delete only.** `mintMeshKey` is
   create-only (Task 2) — it never overwrites an existing
   `control/edge-mesh-key`, so a key that gets corrupted in the bucket
   (a bad manual edit, a truncated write) is never self-repaired by any
   box's `mintMeshKeyLoop`. Recovery is manual: delete the object; the
   next box to hold the housekeeper lease re-mints on its next tick.
   Worth knowing before touching that key by hand during an arming
   window, not just at a real rotation.
3. **Exercise the backhaul path on dev/Kass before flagship AU.**
   Flagship AU is the spec's designated first target because a steering
   mistake there "burns nobody's ticket sales" (spec Part 1 decisions) —
   but nothing in this branch has run across two REAL boxes; Task 6's
   e2e (`67de75f`) is in-process with edges files written directly into a
   fake store (see the spec's Part 3 residual note, and Task 6's report
   §4.1). The dev/Kass deployment is the first two-real-boxes proving
   ground: arm a second box there, verify items 1–2 above hold live (not
   just in a fake store), drive one real cross-box hop with `curl
   --resolve` against the far box's EIP for a host homed on the near box,
   and confirm the marker/XFF/one-hop behaviour Task 6 pinned in-process
   also holds over a real network hop — before repeating any of this on
   flagship.
4. **#244's bare-edge note extends to the mesh key.** Plan 1's rollout
   notes (item 5) ruled that a standalone `carlos edge` run outside the
   agent on a bucket-backed box is ungated and publishes to
   `control/certs/**` unconditionally — "don't run a bare `carlos edge`
   against a deployment bucket on a multi-edge deployment," tracked as
   issue #244. The same box, run the same way, also mirrors
   `control/edges/` and `control/edge-mesh-key` (Task 3's home-map mirror
   has no issuer gate — it is read-only bucket state, not the issuance
   path) — so a bare edge can read the mesh key and the whole
   deployment's home map exactly as it can read certs. This is not a new
   hole: it is the same trust statement Part 2 already makes explicit
   ("any box with deployment-bucket read already serves this deployment's
   traffic... holding TLS keys does not extend what a compromised box can
   do") extended to the one new key type Part 3 adds. Recorded here so
   #244's operational rule ("don't run a bare `carlos edge` against a
   deployment bucket on a multi-edge deployment") is read as covering the
   mesh key too, not just certs.

### Open ruling requested for Paul

5. **T7 egress ruling — under-metering of backhauled egress, including
   an abuse case.** By Task 3's hard constraint (T3 review) the ONLY
   usage meter (`edge.go:840`) sits below a successful local
   `lookupUpstream`; a backhauling edge misses it by construction, so a
   route's cross-region backhaul traffic is billed (AWS egress) on the
   SENDING box's account but never metered (CARLOS usage/billing) on
   either box — the bytes leave the sending box's NIC twice as expensive
   as a locally-served request and the platform's own metering sees none
   of it. Task 4 (`bdcf6f6`..`0193912`) confirmed this is not merely a
   missed-revenue gap: it is an **abuse surface**. Backhaul dials any
   host the home map names, on an unverified hello, before any hop trust
   check applies to the INBOUND request that triggered the dial — so a
   scanner sending forged `Host:` headers at a non-home edge for hosts
   that happen to be real elsewhere in the deployment generates real
   cross-region egress cost on the sending box's AWS bill, with no
   member, no account, and no CARLOS usage row to attribute it to.
   **Containment option on the table, not yet decided:** a per-home-box
   in-flight semaphore bounding concurrent backhaul dials toward any one
   home box — cheap (one counter, no new storage), does not fix
   attribution, but bounds the blast radius of a scanning flood to a
   fixed number of concurrent cross-region dials rather than unbounded.
   This needs a ruling before Part 4 (steering) sends real, sustained
   traffic through this path — today it is dormant/low-volume by
   construction (no steering, no DNS pointing anywhere but the home
   region), which is the window in which to decide, not after. Cross-refs
   unit-economics (the meter placement is `internal/usage`'s territory,
   not `internal/edge`'s to relocate unilaterally) and the object of this
   ruling should be recorded as a numbered issue once Paul rules on the
   containment approach.

   **Resolved (2026-08-24) — the ruling landed; this item is closed.**
   Both halves are implemented and dormant on a single box; the
   authoritative statement is the spec's **Amendment (2026-08-24)** in
   Part 3 of `docs/superpowers/specs/2026-08-20-multi-region-ingress-design.md`.
   *Containment:* the semaphore option above was taken — a per-home-box
   in-flight cap on the SENDING edge (`CARLOS_BACKHAUL_MAX_INFLIGHT`,
   default 64), answering 503 + `Retry-After: 2` at the limit with no
   dial, logged on the throttled per-box key `"backhaul-saturated "+box`.
   A slot is held for the life of the hop's response, streams and
   upgrades included. *Attribution:* the missing half above is closed
   too, on the HOME box rather than by relocating the meter — the one
   meter site keeps counting each hop-served exchange exactly once and
   additionally annotates it into two additive, `omitempty`, SUBSET
   fields on `usage.EdgeRow` (`hop_requests`/`hop_bytes_out`), so every
   backhauled byte is attributed to the route, account and app that
   caused it. The territorial cross-ref is honored: the shapes live in
   `internal/usage`, `internal/edge` only gained a flag parameter.
   *Pricing stays Paul's*: `backhaul_gb` is reserved in the meter
   vocabulary and wired into nothing — bills are byte-identical to
   before, absorbed by default. The numbered issue this item asks for is
   still owed, to be filed carrying the ruling's text when the PR opens.
   Rollout: must be on every box of a deployment before that deployment
   arms a second edge (ahead of the steering plan's arming checklist
   step 0).

### Constraint for Part 4 / plan 3 (steering) to honor

6. **Pool narrowing: steered non-shared-pool routes must not get
   out-of-pool latency records.** Task 5 (`15c3673`..`af006be`) confirmed
   `inScope` tests `poolServed` FIRST and unchanged — the everywhere-class
   widening in this plan only ever widens the REGION axis, never the pool
   axis, so a `tito`-pool static record is still refused by a box serving
   a different pool. Part 4's Route53 record generation must respect the
   same boundary: a steered route in a non-shared pool must only get
   latency records for the armed edges that actually serve its pool, not
   every armed edge in the deployment — otherwise DNS would advertise a
   path to a box that has never adopted the route and cannot serve it
   (the everywhere-class widening's pool refusal would make that box 404
   or refuse the hop, not backhaul it, since the route never landed
   there). Stated as a plan-3 design constraint, not implemented here.

### Operator/dashboard notes at second-region arming

7. **`DNSStatus: "elsewhere"` false-alarm risk at second-region arming.**
   `dnsStatus` (`internal/domains/reconcile.go:465`) classifies a route's
   resolved IPs against `cfg.EdgeIPs` — the deployment's edge address list,
   sourced from `PLATFORM_EDGE_IPS` per box (`internal/host/agent.go:1371`).
   Each box runs its OWN `domains.Reconcile` pass and stamps its OWN
   registry. Once Task 5's everywhere-class adoption puts the SAME static
   routes on every box (not just the home box), every armed box now
   independently DNS-checks those hosts — and any box whose own
   `PLATFORM_EDGE_IPS` has not been updated to include the new region's
   EIP will read a real, correctly-resolving DNS answer (still pointing
   only at the original region, since Part 4 steering has not run yet) as
   `"elsewhere"`, because the resolved IP is not in that box's edge set.
   **Rollout action:** update `PLATFORM_EDGE_IPS` on every box to the
   full deployment-wide edge IP list at the same time a new region is
   armed, not after — otherwise the fleet dashboard (which aggregates
   per-box readings) shows real DNS noise for every everywhere-class host
   the instant the second box starts reconciling them, indistinguishable
   at a glance from an actual DNS problem.
8. **Legacy public-IP single-`Addr` rows: enumerate before regions
   apply.** Task 5's `publiclyDialable` gate reclassifies any addr record
   whose upstreams are ALL public IP literals as everywhere-class the
   moment a second box exists — no code deploy required, just another
   box appearing. Loopback and RFC1918/ULA private addrs are excluded by
   design (home-boxed, unchanged), but a legacy single-`Addr` row that
   happens to carry a real public IP literal would silently start being
   probed and served from every armed box the day regions apply. Expected
   empty in both production deployments today, but unverified — enumerate
   before the first regions-apply:
   ```sql
   -- against each deployment's registry (read-only)
   SELECT host, addr FROM routes WHERE addr <> '' AND kind = '';
   ```
   then eyeball each `addr` against `publiclyDialable`'s rule
   (`net.ParseIP` non-nil, `IsGlobalUnicast()`, not private/loopback/
   link-local) — any hit is a route to look at BEFORE arming, not after.

   The same before-first-regions-apply window wants a second, adjacent
   scan that the SQL above cannot reach: bucket **records**
   (`apps/<sqid>/<app>/instances/<host>.json`, `Region` field —
   `internal/provision/provision.go:40`) whose region does not match the
   deployment's own single region. That mismatch is the only shape that
   would make Task 5's widened everywhere-class adoption gate fire on the
   very first roll, on a record no one has looked at since it was
   written, since adoption reads the ROW's region, not the box's
   assumption of it. Expect empty, same as the addr scan above, but
   unverified — enumerate with a bucket-wide key scan in the spirit of
   the bucket-writer audit's own enumeration method
   (`docs/superpowers/specs/2026-08-20-bucket-writer-audit.md`):

   ```bash
   aws --profile <profile> s3 sync s3://<control-bucket>/apps/ /tmp/apps-scan/ \
     --exclude "*" --include "*/instances/*.json"
   grep -rl '"region"' /tmp/apps-scan | xargs -r grep -L '"region":"<deployment-region>"'
   ```

   Any file the second `grep` prints carries a region other than the
   deployment's own — a record to look at BEFORE arming, not after.
9. **Edges-file `role: "home"` over-claims for static hosts — wants a
   `"replica"` role before Part 4 leans on the map.** Task 5's own
   concern (report §4.1): once static routes are everywhere-class, EVERY
   box that adopts one publishes it with `role: "home"` in its edges
   file (Task 1's schema has only ever written `"home"`), so the home map
   folds multiple boxes all claiming to home the same static host. The
   fold's duplicate rule (first box in sorted order wins) makes this
   harmless TODAY, because static routes never backhaul (Part 3's table:
   Everywhere class is "adopt and serve locally... zero backhaul") — the
   role is never consulted for a routing decision on this class. It stops
   being harmless the moment Part 4's read-local anticipation (spec
   "Anticipated, not built" §1) starts reading the `role` field for
   real — a reader that cannot distinguish "the box that actually homes
   this process" from "a box that adopted a static copy" cannot implement
   read-local correctly. The role vocabulary already has the room (spec:
   `{"role":"home"}` object form, not a bool) — this is a note for
   whoever designs Part 4's writer change, not a code change here.
10. **Domains: a static app's apex row appears on far boxes — operator-
    surprise note, not a DNS-writer change.** Task 5 confirmed (report
    §4.1, item 3) that `domains.Reconcile` mints the platform apex on a
    far box too, since Task 5 makes its source route exist there. DNS
    itself still points only at the home region until Part 4 steering —
    **this is NOT a new DNS writer and does not change what answers a
    real client sees**, disproving any read of it as a DNS-authority
    change. It is purely a local-registry/console-visibility surprise: an
    operator inspecting a far box's own domain rows will now see an apex
    entry for an app they may not expect that box to know about at all.
    Worth a line in the fleet dashboard / `carlos apps` docs before
    stage 5, not a blocker.

### Cross-referenced issues

11. **#250 — everywhere-class rows with operator-touched
    Backing/Tunnel/Caps survive record deletion on far boxes ("far-box
    survivors").** Filed during Task 5's review round 1 (fix commit
    `af006be`). Since `15c3673`, a static or public-addr record is
    materialized on every platform box, and the removal phase reads the
    class off the ROW (`everywhereRoute`), which deliberately answers
    "home-boxed" for any row carrying `Backing`, `Tunnel` or `Caps` — a
    conservative choice, but it means such a row is never retired once
    touched. **Corrected reproduction** (the plain `-grant`/`-backing`
    phrasing this note originally carried does not hold: both rails
    refuse non-instance rows — `grantRail`, `cli.go:1197`, refuses
    anything but a unit-backed instance route; `backingRail`, `cli.go:1370`,
    refuses any non-instance kind outright — so neither reaches a static
    row directly):
    - a public-addr **instance** route (the Everywhere-probed class) on a
      far box: `carlos route -backing unit` succeeds (kind `instance`,
      not Platform), then `-grant <token>` succeeds (kind `instance`,
      `Backing == unit`) — both rails clear because the row really is an
      instance row, just a far-box copy of one;
    - **or any everywhere-class row at all, static included**, touched
      with `-tunnel <name>`: there is no `tunnelRail` — the tunnel axis
      (`cli.go:951-974`) checks only `platformCanaryOwnedRow`, no kind
      check exists, so a far box's static copy takes a tunnel stamp as
      readily as an instance row.
    Either path leaves `Backing`/`Tunnel` non-empty on the far copy, and
    deleting the record then retires the home box's route while the far
    box keeps serving the retired site forever, grants intact, with no
    record left anywhere to explain why. The gate stays conservative on
    purpose (the alternative hands an unattended bucket-record deletion
    the capability-grant purge's human-gated contract), so the fix is
    visibility + a supported cleanup verb, not a gate change. Relevant to
    this rollout because everywhere-class adoption (this plan) is what
    makes far-box copies routine for the first time — #250 was inert
    before this branch.
12. **#179 — deployment-wide secrets key, tracked as a mesh blocker.**
    Task 5's concern (report §4.1, item 2): `appconfig.Sync` now renders
    an everywhere-class app's `<host>.env` on every box that adopts it,
    which is more copies of a tenant's rendered config at rest — not a
    new READ capability, since every box already holds the
    deployment-wide secrets key and could always read the whole store,
    the exact coupling #179 tracks. #179 is a pre-existing blocker (also
    surfaced on the trust-placement branch's mesh design work), not
    something this branch introduces; recorded here as the cross-ref
    Task 5's review asked for, not as new scope for this plan.

### Deferred code-quality items worth a rollout-time watch

13. **`backhaulTransports` is keyed by EIP and never evicts.** Task 4's
    review flagged this as a minor, deferred item, and it turns real once
    boxes actually get replaced: an EIP re-association (box replacement,
    which the fleet already does routinely — see the IMDS-blip EIP-hold
    logic Task 1 built) leaves the OLD EIP's cached `*http.Transport`
    (`internal/edge/edge.go:184`, `backhaulTransports sync.Map`) stranded
    in the map forever rather than pruned — bounded by the number of
    distinct EIPs a deployment's boxes have ever held over its lifetime,
    not by anything that self-cleans. Not a correctness bug (a new EIP
    gets its own entry; the stale one is just dead weight), but worth
    revisiting once box replacement during multi-region operation is a
    routine event rather than a hypothetical.
14. **The backhaul 502 `ErrorHandler` is unthrottled**
    (`logThrottled` key `"backhaul-error "+box`, per-box but every dial
    failure still logs). During the dev/Kass and flagship-AU rollout
    exercises (item 3 above), a misconfigured home map or a genuinely
    dead box will produce one line per failed request rather than a
    throttled cadence — expected noise during the arming window, not a
    defect, but flagged so it isn't mistaken for something worse the
    first time it's seen live. **`staleHopRefusal` (`internal/edge/homemap.go:551`)
    is silent in the same neighbourhood, the other direction** — a
    sender stuck dialing a home box whose map has moved on gets its 503
    answered correctly but nothing is LOGGED on either end, so a sender
    looping into that refusal (map propagation stuck, a box that never
    converged the move) produces zero signal that anything is wrong.
    Task 3's review named this the "converge is not healing this" case
    and wanted the same first-and-every-tenth cadence the mirror's
    partial-poll logging already uses elsewhere in this branch — not
    fixed here, but worth doing the next time anyone is in that file
    rather than left to be rediscovered blind during a real stuck-move
    incident.

**Full gate** (env `GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod
GOPROXY=off`): `go build ./...`, `go vet ./...`, `GOOS=darwin go build
./...`, `go test ./... -count=1`, `gofmt -l` on touched files — all
clean; this task's changes are docs-only (spec + this plan file), so
the gate is trivially green (no `.go` file in the diff).
