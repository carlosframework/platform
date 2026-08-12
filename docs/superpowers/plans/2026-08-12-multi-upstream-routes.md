# Multi-Upstream Health-Checked Addr Routes Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** #152 / Part II of the HA spec (`2026-08-12-ha-posture-and-multi-upstream-routes-design.md`): an addr route carries N upstreams with an HTTP health probe; the edge fails away/back, retries dial failures in-request, answers 503+Retry-After when all are down, and per-upstream state reaches dashboard/API/CLI.

**Architecture:** Additive `addrs`+`health` on #137's record shape → registry columns (comma-joined addrs TEXT, health JSON TEXT) → a new `internal/edge/prober.go` owning per-route probe goroutines and a live set with a `RetireExcept`-shaped lifecycle → a multi-addr `tcpProxy` whose `DialContext` picks a live upstream round-robin and retries other live upstreams on dial failure → probe state into the box status snapshot's `Metrics` → console API (create gains shape fields, new PATCH for addrs/health) → CLI.

**Tech Stack:** Go stdlib (`httputil.ReverseProxy`, custom `DialContext`), modernc sqlite, `httptest` harness in `internal/edge/edge_test.go`.

## Global Constraints

- **Branch composition (Task 0):** `multi-upstream-routes` off `origin/main`, then `git merge origin/worktree-route-records` (the #137 branch — it is BEHIND main; both sides are needed). The PR will contain #137's commits until #137 merges; the PR body must say "stacked on #137; diff collapses when it merges". NO merging of #137 itself into main — that is Paul's.
- Before every commit: `go build ./... && go vet ./... && go test ./... -count=1` clean, `GOOS=darwin go build ./...` compiles, `gofmt -l` clean on touched files. Sandbox: `GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off`; disable the sandbox if the toolchain reports "read-only file system".
- **Wire shapes are additive.** Every new record field is `omitempty` with a zero value reproducing today's behavior; every registry column addition follows the FOUR-place rule (`ALTER TABLE` list, `routeCols`, `scanRoute`, `Upsert` placeholders+args — `registry.go:482-492`'s comment; `TestUpsertRoundTripsAllColumns` catches miscounts).
- Addr routes never hibernate (`ValidateShape` already enforces; extend to addrs). This invariant is what makes probing wake-safe — do not relax it.
- NO merges to main, NO deploys. PR only.

---

### Task 0: branch composition

- [ ] **Step 1:** `git worktree add <scratch>/multi-upstream -b multi-upstream-routes origin/main`, then in it `git merge origin/worktree-route-records`.
- [ ] **Step 2:** Resolve conflicts. Expected hot spots: `internal/registry/registry.go` (main gained fleet columns — keep BOTH sides' columns/fields; `routeCols` count grows), `internal/provision/*` (fleet-api touched it), `internal/edge/edge.go` (main gained `fleetProxy`/tunnel changes; #137 changed none of the proxy builders — prefer main's edge, #137's provision/reconcile). Resolve by understanding, not by side-picking.
- [ ] **Step 3:** Full gate (build/vet/test/darwin). The merged tree must be green BEFORE any feature work — a red merge base poisons every later bisect.
- [ ] **Step 4:** Commit the merge; message `merge: compose main + route-records (#137) as the multi-upstream base`.

---

### Task 1: record shape — `Addrs`, `Health`, validation

**Files:**
- Modify: `internal/provision/provision.go`
- Test: `internal/provision/provision_test.go` (extend)

**Interfaces (produced):**

```go
// Health is the per-route probe config (HA spec Part II). Zero value = unset.
type Health struct {
	Path       string `json:"path,omitempty"`        // default "/"
	Status     int    `json:"status,omitempty"`      // default 200
	HostHeader string `json:"host_header,omitempty"` // default: the route host
	IntervalMS int    `json:"interval_ms,omitempty"` // default 2000
	FailAfter  int    `json:"fail_after,omitempty"`  // default 3
	RiseAfter  int    `json:"rise_after,omitempty"`  // default 2
}
func (h Health) WithDefaults() Health // fills the five defaults above (HostHeader stays "" — edge substitutes route host)

// On Record (both omitempty, beside Addr):
//   Addrs  []string `json:"addrs,omitempty"`
//   Health *Health  `json:"health,omitempty"`
func (r Record) AddrsOrDefault() []string // Addrs if set; else [Addr] if Addr != ""; else nil
func (r Record) HealthOrDefault() *Health // Health if set; else defaults if len(AddrsOrDefault()) > 1; else nil
```

- [ ] **Step 1: Failing tests** — in `provision_test.go` add:

```go
func TestAddrsOrDefaultFoldsLegacyAddr(t *testing.T) {
	one := Record{Addr: "10.0.0.1:3000"}
	if got := one.AddrsOrDefault(); len(got) != 1 || got[0] != "10.0.0.1:3000" {
		t.Fatalf("legacy fold = %v", got)
	}
	many := Record{Addrs: []string{"10.0.0.1:3000", "10.0.0.2:3000"}}
	if got := many.AddrsOrDefault(); len(got) != 2 {
		t.Fatalf("addrs = %v", got)
	}
	if got := (Record{}).AddrsOrDefault(); got != nil {
		t.Fatalf("empty = %v, want nil", got)
	}
}

func TestHealthDefaults(t *testing.T) {
	h := Health{}.WithDefaults()
	if h.Path != "/" || h.Status != 200 || h.IntervalMS != 2000 || h.FailAfter != 3 || h.RiseAfter != 2 {
		t.Fatalf("defaults = %+v", h)
	}
	// Multi-addr with no explicit health implies default probing.
	if (Record{Addrs: []string{"a:1", "b:1"}}).HealthOrDefault() == nil {
		t.Fatal("multi-addr record must default to probed")
	}
	// Single legacy addr with no health stays unprobed (today's behavior).
	if (Record{Addr: "a:1"}).HealthOrDefault() != nil {
		t.Fatal("legacy single-addr record must stay unprobed")
	}
}

func TestValidateShapeMultiAddr(t *testing.T) {
	base := Record{Host: "x", Kind: "service"}
	ok := base
	ok.Addrs = []string{"10.0.0.1:3000", "10.0.0.2:3000"}
	if err := ValidateShape(ok); err != nil {
		t.Fatalf("valid multi-addr rejected: %v", err)
	}
	bad := base
	bad.Addrs = []string{"10.0.0.1:3000", "not-an-addr"}
	if err := ValidateShape(bad); err == nil {
		t.Fatal("bad element accepted")
	}
	both := base
	both.Addr, both.Addrs = "10.0.0.1:3000", []string{"10.0.0.2:3000"}
	if err := ValidateShape(both); err == nil {
		t.Fatal("addr AND addrs together must be rejected — one shape per record")
	}
	hib := true
	sleepy := base
	sleepy.Addrs, sleepy.Hibernate = []string{"10.0.0.1:3000"}, &hib
	if err := ValidateShape(sleepy); err == nil {
		t.Fatal("addrs with hibernate must be rejected (wake-safety invariant)")
	}
	dup := base
	dup.Addrs = []string{"10.0.0.1:3000", "10.0.0.1:3000"}
	if err := ValidateShape(dup); err == nil {
		t.Fatal("duplicate upstream must be rejected")
	}
}

func TestLegacyRecordStillParses(t *testing.T) {
	// A record written before addrs/health existed — byte-for-byte old wire shape.
	raw := []byte(`{"schema":1,"host":"a.example.com","slug":"a","app":"web","account":"bab","channel":"stable","created_at":"2026-08-01T00:00:00Z","kind":"service","addr":"10.0.0.1:3000"}`)
	var rec Record
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Addrs != nil || rec.Health != nil {
		t.Fatalf("legacy record grew fields: %+v", rec)
	}
	if got := rec.AddrsOrDefault(); len(got) != 1 || got[0] != "10.0.0.1:3000" {
		t.Fatalf("legacy fold = %v", got)
	}
}
```

- [ ] **Step 2:** Run `go test ./internal/provision/ -run 'TestAddrs|TestHealth|TestValidateShapeMultiAddr|TestLegacyRecord' -count=1` — FAIL (undefined fields/methods).
- [ ] **Step 3:** Implement: add the two fields + `Health` type + the three helpers; extend `ValidateShape` (`provision.go:247-282`): factor the existing inline `host:port` check into `func validAddr(a string) error` and run it over every `AddrsOrDefault()` element; reject `Addr != "" && len(Addrs) > 0`; reject duplicates; extend the existing static-kind, service-kind-needs-upstream, and addr+hibernate cases to use `len(AddrsOrDefault()) > 0` instead of `Addr != ""` (keep error message wording style). Keep `DerivesPaths` coherent: its `r.Addr == ""` becomes `len(r.AddrsOrDefault()) == 0`.
- [ ] **Step 4:** Tests pass; run the whole package: `go test ./internal/provision/ -count=1`.
- [ ] **Step 5:** Commit: `provision: addrs + health on the record shape (additive, #152)`.

---

### Task 2: registry columns

**Files:**
- Modify: `internal/registry/registry.go`
- Test: `internal/registry/registry_test.go` (extend `TestUpsertRoundTripsAllColumns` and Fingerprint tests)

**Interfaces (produced):**
- `Route.Addrs string` — comma-joined `host:port` list, `""` = none (comma-join is safe: `validAddr` elements cannot contain commas). Doc comment must say the join rule and that `Addr` stays the legacy single-upstream field.
- `Route.Health string` — health JSON verbatim from the record (canonical `json.Marshal` of `provision.Health`), `""` = none.
- `func (t Route) AddrList() []string` — split `Addrs`; if empty, fold `Addr` into a one-element list; else nil.
- `func (r *Registry) SetUpstreams(host, addrs, health string) error` — narrow UPDATE, error on unmatched host (the `SetChannel`/`SetUnit` pattern at registry.go:649-668).

- [ ] **Step 1: Failing tests** — extend `TestUpsertRoundTripsAllColumns` with the two fields; add:

```go
func TestFingerprintSeesAddrsAndHealthChanges(t *testing.T) {
	reg := ... // the package's existing temp-registry helper
	reg.Upsert(Route{Host: "m.example.com", Kind: "service", Addrs: "10.0.0.1:3000,10.0.0.2:3000", Status: "ready"})
	fp1, _ := reg.Fingerprint()
	reg.SetUpstreams("m.example.com", "10.0.0.1:3000,10.0.0.3:3000", "")
	fp2, _ := reg.Fingerprint()
	if fp1 == fp2 {
		t.Fatal("addrs change invisible to Fingerprint — edge would serve a stale upstream set forever")
	}
	reg.SetUpstreams("m.example.com", "10.0.0.1:3000,10.0.0.3:3000", `{"path":"/up","status":200}`)
	fp3, _ := reg.Fingerprint()
	if fp2 == fp3 {
		t.Fatal("health change invisible to Fingerprint")
	}
}

func TestAddrListFoldsLegacyAddr(t *testing.T) {
	if got := (Route{Addr: "a:1"}).AddrList(); len(got) != 1 || got[0] != "a:1" {
		t.Fatalf("fold = %v", got)
	}
	if got := (Route{Addrs: "a:1,b:2"}).AddrList(); len(got) != 2 || got[1] != "b:2" {
		t.Fatalf("split = %v", got)
	}
	if got := (Route{}).AddrList(); got != nil {
		t.Fatalf("empty = %v", got)
	}
}
```

(Adapt the temp-registry helper name to what `registry_test.go` actually uses — read it first.)

- [ ] **Step 2:** FAIL as expected.
- [ ] **Step 3:** Implement, touching ALL FOUR column places for each of `addrs`, `health` (`ALTER TABLE ... TEXT NOT NULL DEFAULT ''`; `routeCols`; `scanRoute`; `Upsert` — plain overwrite like `addr=excluded.addr`, NOT the preserve-when-empty CASE), plus: `Fingerprint()`'s SELECT/Scan/Fprintf triple gains both columns (registry.go:1152-1207 — this is reload-relevant routing state), and `SetUpstreams` as a narrow UPDATE with rows-affected check.
- [ ] **Step 4:** `go test ./internal/registry/ -count=1` — pass, including the pre-existing round-trip test.
- [ ] **Step 5:** Commit: `registry: addrs + health columns, Fingerprint coverage, SetUpstreams`.

---

### Task 3: reconcile — `routeFor` + `shapeMismatch`

**Files:**
- Modify: `internal/provision/reconcile.go`
- Test: `internal/provision/reconcile_test.go` (extend)

**Interfaces:**
- Consumes: Task 1 helpers, Task 2 `Route.Addrs`/`Route.Health`.
- Produces: records with `addrs`/`health` mint and adopt routes carrying them.

- [ ] **Step 1: Failing tests:**

```go
func TestRouteForCarriesAddrsAndHealth(t *testing.T) {
	rec := Record{Host: "m.example.com", App: "web", Account: "bab", Channel: "stable",
		Kind: "service", Addrs: []string{"10.0.0.1:3000", "10.0.0.2:3000"}}
	rt := routeFor(rec, "/data", "seed")
	if rt.Addrs != "10.0.0.1:3000,10.0.0.2:3000" {
		t.Fatalf("Addrs = %q", rt.Addrs)
	}
	if rt.Health == "" {
		t.Fatal("multi-addr record must mint default health JSON")
	}
	var h Health
	if err := json.Unmarshal([]byte(rt.Health), &h); err != nil || h.Path != "/" || h.FailAfter != 3 {
		t.Fatalf("health JSON = %q (%v)", rt.Health, err)
	}
	// Legacy single-addr record: byte-identical route to before this change.
	old := Record{Host: "s.example.com", App: "web", Account: "bab", Channel: "stable", Kind: "service", Addr: "10.0.0.9:3000"}
	ort := routeFor(old, "/data", "seed")
	if ort.Addrs != "" || ort.Health != "" || ort.Addr != "10.0.0.9:3000" {
		t.Fatalf("legacy record's route changed shape: %+v", ort)
	}
}

func TestShapeMismatchComparesAddrsAndHealth(t *testing.T) {
	a := registry.Route{Kind: "service", Addrs: "x:1,y:2"}
	b := registry.Route{Kind: "service", Addrs: "x:1,z:3"}
	if shapeMismatch(a, b) == "" {
		t.Fatal("differing addrs adopted silently")
	}
	c := registry.Route{Kind: "service", Addrs: "x:1,y:2", Health: `{"path":"/up"}`}
	if shapeMismatch(a, c) == "" {
		t.Fatal("differing health adopted silently")
	}
	if shapeMismatch(a, registry.Route{Kind: "service", Addrs: "x:1,y:2"}) != "" {
		t.Fatal("equal shapes must match")
	}
}
```

- [ ] **Step 2:** FAIL.
- [ ] **Step 3:** Implement: in `routeFor` (reconcile.go:68-82) set `Addrs: strings.Join(rec.Addrs, ",")` (the RECORD's explicit Addrs only — a legacy `Addr` record keeps `Addr`, so its minted route is byte-identical) and `Health:` = marshaled `rec.HealthOrDefault()` when non-nil (multi-addr default probing materializes here, once, at mint — the edge then treats route JSON as authoritative). In `shapeMismatch` add `case existing.Addrs != want.Addrs` and `case existing.Health != want.Health` beside the `Addr` case (string compare is enough: `routeFor` is the single writer, so ordering/format are canonical by construction).
- [ ] **Step 4:** `go test ./internal/provision/ -count=1` — pass.
- [ ] **Step 5:** Commit: `provision: mint/adopt multi-upstream shapes through routeFor + shapeMismatch`.

---

### Task 4: the prober (`internal/edge/prober.go`)

**Files:**
- Create: `internal/edge/prober.go`
- Test: `internal/edge/prober_test.go`

**Interfaces (produced — Task 5 consumes all of it):**

```go
// probeSpec is one route's probing contract, parsed from registry JSON once
// per Reload.
type probeSpec struct {
	Host   string   // route host — the probe's Host header default
	Addrs  []string
	Health provision.Health // already WithDefaults()ed
}

// proberSet owns one goroutine per (host) probing its addrs, and the shared
// live-state table. Lifecycle mirrors Activator.RetireExcept: Reload computes
// the desired specs and calls Sync; goroutines for vanished/changed hosts stop.
type proberSet struct{ ... }
func newProberSet() *proberSet
func (p *proberSet) Sync(want map[string]probeSpec)      // start/stop/replace probers
func (p *proberSet) Live(host string) []string           // currently-live addrs (probe view)
func (p *proberSet) Eject(host, addr string)             // dial-failure fast path; probe pass rejoins it
func (p *proberSet) State() map[string][]UpstreamState   // for the status snapshot (Task 6)
func (p *proberSet) Stop()                                // stop everything (tests, shutdown)

// UpstreamState is the dashboard-facing view of one upstream.
type UpstreamState struct {
	Addr      string    `json:"addr"`
	Up        bool      `json:"up"`
	Since     time.Time `json:"since"`      // last transition
	Fails     int       `json:"fails"`      // consecutive probe failures
	LastError string    `json:"last_error,omitempty"` // dial vs status, for the log/dashboard
}
```

Probing rules (per spec): `GET http://<addr><path>`, `Host:` = `Health.HostHeader` or route host, client timeout 2 s, every `IntervalMS`; `FailAfter` consecutive failures → down; `RiseAfter` consecutive passes → up; transitions logged `edge: probe <host> <addr> down (dial: ...)` / `... up`. All upstreams START live (optimistic — a fresh Reload must not 503 a healthy fleet while first probes run). `Eject` marks down immediately with `Fails` set to `FailAfter`.

- [ ] **Step 1: Failing tests** — with `httptest` backends and a fast interval:

```go
func TestProberFailsAwayAndBack(t *testing.T) {
	healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	defer healthy.Close()
	flaky := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }))
	spec := probeSpec{Host: "m.example.com",
		Addrs:  []string{healthy.Listener.Addr().String(), flaky.Listener.Addr().String()},
		Health: provision.Health{Path: "/", Status: 200, IntervalMS: 20, FailAfter: 3, RiseAfter: 2}.WithDefaults()}
	p := newProberSet()
	defer p.Stop()
	p.Sync(map[string]probeSpec{"m.example.com": spec})

	waitFor(t, time.Second, func() bool { return len(p.Live("m.example.com")) == 1 })
	if live := p.Live("m.example.com"); live[0] != healthy.Listener.Addr().String() {
		t.Fatalf("live = %v", live)
	}
	// flaky recovers → rejoins after RiseAfter passes
	flaky.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	waitFor(t, time.Second, func() bool { return len(p.Live("m.example.com")) == 2 })
}

func TestProberSendsConfiguredHostHeader(t *testing.T) { ... assert r.Host == "m.example.com" inside the backend handler ... }

func TestSyncStopsVanishedHosts(t *testing.T) { ... Sync with the spec, then Sync(map...{}), assert goroutine stopped via State() empty and no further backend hits after a settle ... }

func TestEjectIsImmediateAndProbeRejoins(t *testing.T) { ... Eject a healthy addr, assert Live drops it instantly, then waitFor it to rejoin ... }
```

(`waitFor` = small poll helper with deadline; write it in the test file. Flesh the elided tests fully when writing — each is the assertion its name states, in the harness style of `edge_test.go`.)

- [ ] **Step 2:** FAIL. **Step 3:** Implement `prober.go` (~250 lines; one goroutine per host looping over its addrs each tick — sequential within a host is fine at these counts; mutex-guarded state map; `Sync` diffs by host + deep-equal spec, stopping via per-host `chan struct{}`). **Step 4:** `go test ./internal/edge/ -run TestProber -count=1 -race` — pass, race-clean. **Step 5:** Commit: `edge: upstream prober — live set, fail-away/fail-back, RetireExcept-shaped lifecycle`.

---

### Task 5: multi-addr proxy + Reload wiring

**Files:**
- Modify: `internal/edge/edge.go` (Reload switch `edge.go:219-362`, proxy builders near `tcpProxy` at 938)
- Test: `internal/edge/edge_test.go` (extend)

**Interfaces:**
- Consumes: `proberSet` (Task 4), `Route.AddrList()`/`Route.Health` (Task 2), `provision.Health`.
- Produces: `multiProxy(host string, addrs []string, p *proberSet) *httputil.ReverseProxy`; `Edge` gains a `probers *proberSet` field, created in `New`, synced in `Reload`, stopped nowhere in prod (edge lives for the process) but `Stop`ped in tests.

Mechanism (spec Part II): `Rewrite` sets a fixed sentinel `pr.Out.URL.Host = "multi.invalid"`; the Transport's `DialContext` ignores the sentinel and picks from `p.Live(host)` round-robin (atomic counter), dials with a 3 s per-attempt timeout, and on dial error calls `p.Eject(host, addr)` and tries the next live addr — up to `len(addrs)` attempts, all inside one request, all before any bytes flow. All dials failed (or live set empty) → return a sentinel error; the proxy's `ErrorHandler` maps it to `503` + `Retry-After: 2` (and any other proxy error to the current default 502 path). Wire in `Reload`: the `case t.Addr != ""` arm becomes `case len(t.AddrList()) > 0`, building `tcpProxy(t.Addr)` exactly as today when there is no health config, and `multiProxy` when `t.Health != ""` (single- or multi-addr — a single probed addr gets the 503 behavior and dashboard state per spec). Collect `probeSpecs[t.Host]` in the same loop (parse `t.Health` JSON once here; a parse failure logs and falls back to unprobed `tcpProxy` on `AddrList()[0]` — never a dead route) and call `e.probers.Sync(probeSpecs)` right after `e.upstreams.Store(&m)`, beside `e.act.RetireExcept(managed)`.

- [ ] **Step 1: Failing tests** (harness style of `TestRoutesHostToTCPUpstream` / `TestReloadPicksUpNewRoute`):

```go
func TestMultiUpstreamBalancesAcrossLiveBackends(t *testing.T) {
	// two counting backends, route with Addrs both + default health JSON,
	// 20 requests → both counters > 0
}

func TestDialFailureRetriesOtherUpstreamNoUserError(t *testing.T) {
	// backend A = real server; backend B = a LISTENER THAT IS CLOSED before
	// the test runs (reserve a port with net.Listen, note the addr, Close it).
	// Route carries both. 10 sequential requests → ALL 200, zero 5xx.
	// Then p.Live must show B ejected (the dial failure fast path).
}

func TestAllUpstreamsDownAnswers503WithRetryAfter(t *testing.T) {
	// both addrs closed listeners → request gets 503 AND Retry-After: 2,
	// not the stdlib bare 502.
}

func TestSingleAddrWithHealthGets503Semantics(t *testing.T) {
	// one closed addr + health JSON → 503+Retry-After (not 502).
}

func TestLegacySingleAddrRouteUnchanged(t *testing.T) {
	// Addr only, no health: dead upstream still produces the OLD behavior
	// (502) — proving the unprobed path is byte-compatible.
}

func TestReloadSwapsUpstreamSet(t *testing.T) {
	// route Addrs=[A], serve; SetUpstreams to [B] via second registry handle;
	// e.Reload(); next request hits B. Prober specs must follow (State() shows B).
}
```

Write each fully in the file — the comments above are the behavior contract; the harness helpers (`openReg`, `hostEchoBackend`, `getHost`) already exist at `edge_test.go:27-68`.

- [ ] **Step 2:** FAIL. **Step 3:** Implement. **Step 4:** `go test ./internal/edge/ -count=1 -race` — all pass including every pre-existing test (the dispatch-order comment at edge.go:260-278 must stay true: tunnel > socket > addrs > static > status). **Step 5:** Commit: `edge: multi-upstream addr proxy — round-robin live set, in-request dial retry, 503+Retry-After when dark`.

---

### Task 6: probe state into the box status snapshot

**Files:**
- Read FIRST: `internal/status/snapshot.go`, `internal/host/metrics_loop.go`, `internal/host/agent.go:309-321` (the `RunWithActivatorReady` callback — the usage-meter wiring precedent `e.EnableUsage(m)`).
- Modify: `internal/status` (Metrics struct), `internal/host/metrics_loop.go` or the snapshot writer, `internal/edge/edge.go` (export `func (e *Edge) UpstreamStates() map[string][]UpstreamState`).
- Test: alongside the existing metrics/snapshot tests (find and extend them; pattern-match, do not invent a new harness).

**Interfaces:**
- Produces: box snapshot `Metrics` gains `Upstreams map[string][]edge.UpstreamState \`json:"upstreams,omitempty"\`` — keyed by route host, ABSENT (omitempty) when the box has no probed routes, so every existing snapshot consumer parses unchanged.

- [ ] **Step 1:** Read the three files; write the failing test in the existing snapshot/metrics test style asserting a probed route's state round-trips into the written `status/boxes/<label>.json`.
- [ ] **Step 2:** FAIL. **Step 3:** Implement: `Edge.UpstreamStates()` delegates to `probers.State()`; plumb it into the snapshot the same way route versions already flow (`Metrics.RouteVersions` — `stagedVersions` at `internal/console/apiinstances.go:178-221` is the read side proving the pattern). Wire the edge handle via the `RunWithActivatorReady` callback exactly as the usage meter does. **Step 4:** full-package tests pass. **Step 5:** Commit: `status: per-upstream health in the box snapshot`.

---

### Task 7: console API — create gains shape fields; PATCH for addrs/health; list join

**Files:**
- Modify: `internal/console/apiinstances.go`, `internal/console/authcli.go:267-272` (route table), `internal/provision/provision.go` (one CAS update helper)
- Test: the package's existing API-handler tests (extend in their style)

**Interfaces (produced):**
- `POST .../instances` request body gains `Kind string`, `Addrs []string`, `Health *provision.Health` (all optional; `ValidateShape` gates; the handler copies them onto the `provision.Record` it builds at apiinstances.go:286-400). Response unchanged in shape (the record echoes new fields via omitempty).
- New: `PATCH /api/cli/apps/{account}/{app}/instances/{host}` — body `{"addrs": [...], "health": {...}}`, both optional but not both absent. Flow: `GetRecord` (returns record + etag — confirm signature by reading provision.go), apply fields, `ValidateShape`, `provision.UpdateRecord(ctx, store, rec, etag)` (new helper: `Put` with `ifMatch=etag`, `ErrCASConflict` → 409), then bump `control/serial` the same way the create handler does (read the create handler's serial-bump call and mirror it exactly). Gate order is the console's fixed one: session → CSRF → owner (byte-identical 404) — copy `instanceGate` usage from the create handler; never invent a new gate order.
- `GET .../instances` list records gain `"upstreams"` joined from box snapshots exactly as `staged_version` is (extend `instanceListRecord` at apiinstances.go:163-176 with `Upstreams []edge.UpstreamState \`json:"upstreams,omitempty"\`` — if importing `internal/edge` into console is unwanted (check existing imports), move `UpstreamState` to `internal/status` in Task 6 and have edge return status types; decide by following where `RouteVersions`' type lives).

- [ ] **Step 1:** Failing handler tests: create-with-addrs round-trips the record; create with bad addr → 400 with the ValidateShape message; PATCH happy path rewrites the record + bumps serial; PATCH by non-member → byte-identical 404; PATCH etag race → 409; list join shows upstreams when the snapshot has them.
- [ ] **Step 2:** FAIL. **Step 3:** Implement. **Step 4:** `go test ./internal/console/ ./internal/provision/ -count=1` — pass. **Step 5:** Commit: `console: instance create carries route shape; PATCH updates addrs/health; list joins upstream health`.

---

### Task 8: CLI

**Files:**
- Modify: `instances_cli.go` (repo root, package main), `apimode.go` (the `instanceCreate` body struct at apimode.go:1045-1061 + a new `instanceSetUpstreams`)
- Test: the CLI's existing test conventions (MUST build env through `carlosTestEnv` and set `cmd.Dir` to a scratch dir if any test shells out — see CLAUDE.md's minted-40-accounts incident).

**Interfaces (produced):**
- `carlos instances create` gains `-addr` (repeatable or comma-separated — match the repo's existing repeated-flag convention if one exists; else comma-separated single flag) and `-health-path`/`-health-status` (optional).
- New verb: `carlos instances set-upstreams -app X -host H -addrs a:1,b:2 [-health-path /up -health-status 200]` → the Task 7 PATCH.
- `carlos instances list` (`instances_cli.go:255-277`) gains an `UPSTREAMS` column rendering `2/3` (live/total) from the joined field, `-` when absent.

- [ ] **Step 1:** Failing tests in the existing CLI test style. **Step 2:** FAIL. **Step 3:** Implement. **Step 4:** package tests pass. **Step 5:** Commit: `cli: multi-upstream create/set-upstreams/list`.

---

### Task 9: full gate + PR

- [ ] **Step 1:** Full gate: `go build ./... && go vet ./... && go test ./... -count=1` + `GOOS=darwin go build ./...` + `gofmt -l` on every touched file. ALL packages, not just the touched ones.
- [ ] **Step 2:** Push `multi-upstream-routes`; open the PR with base `main`, body stating: implements #152 per the HA spec (PR #154); **stacked on #137** (`worktree-route-records` is merged in — the diff collapses to the feature once #137 lands); closes nothing until deployed; wake-safety invariant note; rolling-deploy semantics summary; the Rails staging boxes as first consumer replacing their NLB.

---

## Self-review notes (already applied)

- Spec coverage: record shape (T1), registry (T2), mint/adopt (T3), prober (T4), request path incl. 503/retry/round-robin + legacy-unchanged proof (T5), dashboard state (T6), API door incl. the PATCH the zero-downtime story needs (T7), CLI (T8). Rolling deploys need no code beyond T4/T5 (probe-driven fail-away) — the spec's drain verb stays unbuilt.
- Type consistency: `probeSpec`/`UpstreamState` (T4) consumed by T5/T6; `SetUpstreams(host, addrs, health string)` (T2) used by T5's reload test; `Health.WithDefaults()` (T1) used by T3-T5. T7 note resolves where `UpstreamState` finally lives — follow `RouteVersions`' home.
- Known softness, deliberate: T6/T7/T8 point at files whose exact current shape post-merge (Task 0) can't be quoted tonight — each such task's Step 1 is "read the named file first", with the precedent pattern named precisely.
