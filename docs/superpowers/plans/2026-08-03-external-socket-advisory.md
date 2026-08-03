# External-Socket Advisory (#17) + Deferred Minors Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Warn operators when an exec-shaped route's socket is served by a process the activator does not manage (issue #17), and land the remaining PR #16 deferred minors (systemctl batching, `.config` namespace-collision guards, fetch-failure sweep-isolation test).

**Architecture:** A new hourly advisory loop in the agent process (`internal/host/socket_advice.go`) with a pure injectable predicate mirroring `adopt_advice.go`'s shape, backed by a new `activator.Service.Owns` method (entry present in any state) and a unix-dial probe. Minors are local reworks inside `internal/host/adopt_advice.go` and `internal/appconfig/syncexec.go`.

**Tech Stack:** Go stdlib only (`net`, `os/exec`, `math/rand/v2`).

**Spec:** `docs/superpowers/specs/2026-08-03-external-socket-advisory-design.md` — read it first.

## Global Constraints

- Advisory only: log lines, never a route mutation (adopt_advice.go's package doc states the rule).
- Addr-upstream exec routes (issue #18, `Socket == ""`, `Addr != ""`) are externally managed BY DESIGN — they must never trip the new advisory.
- `go build ./...`, `go vet ./...`, `go test ./... -count=1`, `gofmt -l` (files you touch) all clean. Sandbox: `GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off`; go commands may need the sandbox disabled ("read-only file system" is the tell).
- Do NOT commit — the orchestrator commits after review (parallel agents share this worktree).
- Match surrounding comment density and idiom; comments state constraints, not narration.

---

### Task 1: `Service.Owns` + external-socket advisory loop (model: Opus)

**Files:**
- Modify: `internal/activator/activator.go` (add `Owns` near `Bounce`, ~line 696)
- Create: `internal/host/socket_advice.go`
- Modify: `internal/host/agent.go` (one wiring line in `RunAgent`, beside `go configSyncLoop(reg, svc, dd)` at ~line 150)
- Test: `internal/activator/activator_test.go`, new `internal/host/socket_advice_test.go`

**Interfaces:**
- Consumes: `registry.Route` fields `Kind`, `App`, `Platform`, `Status`, `Backing`, `Socket`, `Host`, `Hibernate`; `registry.BackingUnit`; `activator.Service.entries` under `a.mu`.
- Produces: `func (a *Service) Owns(host string) bool`; `func warnExternalSockets(routes []registry.Route, serving func(socket string) bool, owns func(host string) bool) []registry.Route`; `func socketServing(socket string) bool`; `func socketAdvisoryLoop(reg *registry.Registry, svc *activator.Service)`.

- [ ] **Step 1: Failing tests for the pure predicate + probe** — create `internal/host/socket_advice_test.go`:

```go
package host

import (
	"net"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

func TestWarnExternalSocketsShapeAndConditions(t *testing.T) {
	alwaysServing := func(string) bool { return true }
	neverOwns := func(string) bool { return false }
	sock := func(h string) string { return "/run/carlos/" + h + ".sock" }
	cases := []struct {
		name string
		rt   registry.Route
		serving, owns bool
		warn bool
	}{
		{"hibernate=0 live socket warns", registry.Route{Kind: "instance", App: "a", Host: "x", Socket: sock("x")}, true, false, true},
		{"hibernate=0 dead socket quiet", registry.Route{Kind: "instance", App: "a", Host: "x", Socket: sock("x")}, false, false, false},
		{"hibernate=1 unowned live socket warns", registry.Route{Kind: "instance", App: "a", Host: "x", Socket: sock("x"), Hibernate: true}, true, false, true},
		{"hibernate=1 owned live socket quiet", registry.Route{Kind: "instance", App: "a", Host: "x", Socket: sock("x"), Hibernate: true}, true, true, false},
		{"addr route (issue #18) never warns", registry.Route{Kind: "instance", App: "a", Host: "x", Addr: "127.0.0.1:9000"}, true, false, false},
		{"unit backing belongs to #14 advisory", registry.Route{Kind: "instance", App: "a", Host: "x", Socket: sock("x"), Backing: registry.BackingUnit}, true, false, false},
		{"platform route out of scope", registry.Route{Kind: "instance", App: "a", Host: "x", Socket: sock("x"), Platform: true}, true, false, false},
		{"appless route out of scope", registry.Route{Kind: "instance", Host: "x", Socket: sock("x")}, true, false, false},
		{"non-ready status out of scope", registry.Route{Kind: "instance", App: "a", Host: "x", Socket: sock("x"), Status: "draining"}, true, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			serving := func(string) bool { return c.serving }
			owns := func(string) bool { return c.owns }
			got := warnExternalSockets([]registry.Route{c.rt}, serving, owns)
			if (len(got) == 1) != c.warn {
				t.Errorf("warn = %v, want %v", len(got) == 1, c.warn)
			}
		})
	}
	_ = alwaysServing
	_ = neverOwns
}

// The probe distinguishes a live LISTENER from a stale socket FILE and a
// missing path — only the first is "served".
func TestSocketServingProbe(t *testing.T) {
	dir := t.TempDir()
	live := filepath.Join(dir, "live.sock")
	l, err := net.Listen("unix", live)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	if !socketServing(live) {
		t.Error("live listener not reported as serving")
	}
	stale := filepath.Join(dir, "stale.sock")
	l2, err := net.Listen("unix", stale)
	if err != nil {
		t.Fatal(err)
	}
	l2.(*net.UnixListener).SetUnlinkOnClose(false)
	l2.Close()
	if socketServing(stale) {
		t.Error("stale socket file reported as serving")
	}
	if socketServing(filepath.Join(dir, "absent.sock")) {
		t.Error("missing path reported as serving")
	}
}
```

Check `registry.Route` field names against `internal/registry/registry.go` (~line 60-80) before assuming; adjust the literals if a field differs (e.g. `Addr`).

- [ ] **Step 2: Run to verify failure** — `go test ./internal/host/ -run 'ExternalSockets|SocketServing' -count=1` — expect compile failure (undefined `warnExternalSockets`).

- [ ] **Step 3: Implement `internal/host/socket_advice.go`:**

```go
// External-socket advisory (issue #17): an exec-shaped route whose socket
// is served by a process the activator does not manage. Advisory only,
// like adopt_advice.go — log lines for the operator, never a mutation.
// Lives in the AGENT, not the root adopt pass, because the only honest
// answer to "did the activator spawn the thing serving this socket" is
// the activator's in-memory entry table, which RunAdopt cannot see.
package host

import (
	"log"
	"math/rand/v2"
	"net"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/registry"
)

// warnExternalSockets returns the in-scope routes whose socket is being
// SERVED by something the activator does not manage. In scope is the
// spawnable-exec shape, mirroring appconfig's execSyncable: instance,
// has an app, non-platform, ready, non-unit backing, socket upstream.
// Addr-upstream routes (issue #18) are externally managed BY DESIGN and
// never warn; unit-backed routes belong to the #14 advisory. The dial
// runs before the owns check so a spawn racing the sweep reads as owned,
// not stray.
func warnExternalSockets(routes []registry.Route, serving func(socket string) bool, owns func(host string) bool) []registry.Route {
	var warned []registry.Route
	for _, rt := range routes {
		if rt.Kind != "instance" || rt.App == "" || rt.Platform ||
			(rt.Status != "" && rt.Status != "ready") ||
			rt.Backing == registry.BackingUnit || rt.Socket == "" {
			continue
		}
		if !serving(rt.Socket) {
			continue
		}
		if rt.Hibernate && owns(rt.Host) {
			continue // the activator's own child, in whatever state
		}
		warned = append(warned, rt)
	}
	return warned
}

// socketServing: the real probe. A live listener answers the dial; a
// stale socket file nobody listens on refuses it — only the former is
// "served". Same-box unix accept, so the timeout is generous.
func socketServing(socket string) bool {
	c, err := net.DialTimeout("unix", socket, 500*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// socketAdvisoryLoop runs the advisory hourly, first pass ~1min after
// boot, like its sibling loops. svc may be nil (activator unarmed):
// owns is then constantly false and every live socket on an exec route
// warns — correctly, nothing on this box manages them. Needs no env
// arming: it only reads the registry and dials sockets.
func socketAdvisoryLoop(reg *registry.Registry, svc *activator.Service) {
	owns := func(host string) bool { return svc != nil && svc.Owns(host) }
	delay := time.Minute
	for {
		time.Sleep(delay)
		delay = time.Hour + rand.N(10*time.Minute)
		routes, err := reg.List()
		if err != nil {
			log.Printf("agent: socket advisory: list routes: %v", err)
			continue
		}
		for _, rt := range warnExternalSockets(routes, socketServing, owns) {
			if rt.Hibernate {
				log.Printf("agent: route %s is activator-managed (hibernate=1) but its socket %s is served by a process the activator did not spawn — a stray supervisor is squatting the socket and will fight the wake path; find and retire it (see platform issue #17)", rt.Host, rt.Socket)
			} else {
				log.Printf("agent: route %s is exec-shaped with hibernate=0 and its socket %s is live — an external process serves it, the activator never engages, and spawn-time config delivery (/data/%s.config.env) never reaches it; retire the external supervisor and set hibernate=1 once the app speaks the activation contract (see platform issue #17)", rt.Host, rt.Socket, rt.Host)
			}
		}
	}
}
```

Verify `reg.List()` is the list method `configSyncLoop`'s callee `appconfig.SyncExec` uses (`internal/appconfig/syncexec.go:58` calls `reg.List()`); if the registry method is named differently, follow the code.

- [ ] **Step 4: Add `Owns` to `internal/activator/activator.go`** (place directly above `Bounce`, ~line 696):

```go
// Owns reports whether host has a live entry in ANY state — waking,
// awake, or stopping. This is the external-socket advisory's predicate
// (issue #17): while an entry exists, whatever is serving the host's
// socket is this activator's own child — possibly still binding its
// listener, or draining SIGTERM — so any-state presence, not awake-only,
// is what keeps the advisory from calling the activator's own children
// strays.
func (a *Service) Owns(host string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.entries[host] != nil
}
```

- [ ] **Step 5: Test `Owns` in `internal/activator/activator_test.go`** — reuse the package's existing fake-backend harness (see `TestActivatorDueTimeWakeCycle` at ~line 1225 and the `entryAwake` helper at ~line 1215). Assertions: before any request `Owns("h") == false`; after a request wakes the instance (however the neighboring tests do it) `Owns` is true while `entryAwake` is true; after the harness's stop/retire path completes, `Owns` returns false again; `Owns("never-seen")` is false throughout. Follow the naming and structure of the surrounding tests.

- [ ] **Step 6: Wire the loop in `RunAgent`** (`internal/host/agent.go`, with the sibling `go` lines at ~146-150):

```go
	go socketAdvisoryLoop(reg, svc)
```

- [ ] **Step 7: Run** — `go build ./... && go vet ./... && go test ./internal/host/ ./internal/activator/ -count=1` — expect PASS; then `gofmt -l` on touched files — expect empty. Do not commit.

---

### Task 2: Batch the backing-mismatch systemctl probe (model: Sonnet)

**Files:**
- Modify: `internal/host/adopt_advice.go`
- Test: `internal/host/adopt_advice_test.go`

**Interfaces:**
- Produces: `func warnBackingMismatch(routes []registry.Route, unitsActive func(hosts []string) map[string]bool) []string` (signature change); `func unitsAreActive(hosts []string) map[string]bool` replacing `unitIsActive`.

- [ ] **Step 1: Rework the tests** — read `internal/host/adopt_advice_test.go`, adapt every existing `warnBackingMismatch` call to the new batch seam, and ADD a test pinning single-invocation batching:

```go
// One probe call carries every candidate — the PR #16 deferred minor this
// rework exists for. A per-host seam would be called len(candidates) times.
func TestWarnBackingMismatchProbesAllCandidatesInOneCall(t *testing.T) {
	routes := []registry.Route{
		{Kind: "instance", Host: "a.example"},
		{Kind: "instance", Host: "b.example"},
		{Kind: "instance", Host: "unit.example", Backing: registry.BackingUnit},
		{Kind: "proxy", Host: "not-instance.example"},
	}
	var calls [][]string
	warnBackingMismatch(routes, func(hosts []string) map[string]bool {
		calls = append(calls, hosts)
		return map[string]bool{"b.example": true}
	})
	if len(calls) != 1 {
		t.Fatalf("probe called %d times, want 1", len(calls))
	}
	want := []string{"a.example", "b.example"}
	if !reflect.DeepEqual(calls[0], want) {
		t.Errorf("candidates = %v, want %v", calls[0], want)
	}
}

// Zero candidates must mean zero probe calls — no systemctl exec at all.
func TestWarnBackingMismatchSkipsProbeWithNoCandidates(t *testing.T) {
	routes := []registry.Route{{Kind: "instance", Host: "u", Backing: registry.BackingUnit}}
	warnBackingMismatch(routes, func(hosts []string) map[string]bool {
		t.Fatal("probe called with no candidates")
		return nil
	})
}
```

(Adjust route literals to whatever shapes the existing tests use — keep their conventions; check the actual field names in the existing file.)

- [ ] **Step 2: Run to verify failure** — `go test ./internal/host/ -run BackingMismatch -count=1` — expect compile failure (signature mismatch).

- [ ] **Step 3: Implement** — in `internal/host/adopt_advice.go` replace the per-host seam:

```go
// warnBackingMismatch reports hosts whose route claims exec backing
// ("") while a carlos-app@<host> unit is actively running — the state
// where release adoption still works but config sync silently skips the
// route. unitsActive answers for ALL candidates in one probe (one
// systemctl invocation, not one per route). Returns the warned hosts;
// the caller logs them.
func warnBackingMismatch(routes []registry.Route, unitsActive func(hosts []string) map[string]bool) []string {
	var candidates []string
	for _, rt := range routes {
		if rt.Kind != "instance" || rt.Platform || rt.Backing == registry.BackingUnit {
			continue
		}
		candidates = append(candidates, rt.Host)
	}
	if len(candidates) == 0 {
		return nil
	}
	active := unitsActive(candidates)
	var warned []string
	for _, h := range candidates {
		if active[h] {
			warned = append(warned, h)
		}
	}
	return warned
}

// unitsAreActive: the real batched systemd probe. `systemctl is-active`
// prints one state line per named unit, positionally, and exits non-zero
// when ANY unit is not active — the exit code is meaningless for a batch,
// so only stdout is read.
func unitsAreActive(hosts []string) map[string]bool {
	args := []string{"is-active"}
	for _, h := range hosts {
		args = append(args, "carlos-app@"+h+".service")
	}
	out, _ := exec.Command("systemctl", args...).Output()
	lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	active := make(map[string]bool, len(hosts))
	for i, h := range hosts {
		if i < len(lines) && strings.TrimSpace(lines[i]) == "active" {
			active[h] = true
		}
	}
	return active
}
```

Update `adviseBackingMismatches` to pass `unitsAreActive`. Add `"strings"` to imports; drop `unitIsActive`.

- [ ] **Step 4: Run** — `go build ./... && go vet ./... && go test ./internal/host/ -count=1` then `gofmt -l internal/host/adopt_advice.go internal/host/adopt_advice_test.go` — expect PASS / empty. Do not commit.

---

### Task 3: `.config` namespace-collision guards + fetch-failure sweep-isolation test (model: Sonnet)

**Files:**
- Modify: `internal/appconfig/syncexec.go`
- Test: `internal/appconfig/syncexec_test.go`

**Interfaces:**
- Consumes: `configEnvSuffix` (".config.env"), `reapConfigEnv`, `SyncExec`'s per-route convergence loop, the test file's existing store/registry fakes.
- Produces: no exported surface change.

**The hazard (from the PR #16 deferred list):** host `x`'s sync-owned file `x.config.env` is byte-identical in NAME to host `x.config`'s hand-staged instance-env file (`<host>.env`). Unguarded: (a) `reapConfigEnv` deletes live route `x.config`'s instance env whenever no route `x` exists; (b) `SyncExec` converging route `x` overwrites or removes route `x.config`'s instance env.

- [ ] **Step 1: Write failing tests** in `internal/appconfig/syncexec_test.go`, following the file's existing fixture conventions (read a neighboring test such as `TestSyncExecReapsOnlyItsOwnNamespace` at ~line 495 first and reuse its helpers):

  - `TestReapSparesLiveRoutesInstanceEnvWithConfigSuffix`: dataDir contains `x.config.env`; routes contain a live route with `Host: "x.config"` and NO route `x`. After the sweep the file must still exist.
  - `TestSyncExecRefusesConfigNamespaceCollision`: routes `x` (socket exec shape, manifest present in the store) and `x.config` both live; pre-stage `x.config.env` with sentinel content (it is `x.config`'s instance env). After `SyncExec`: the file's bytes are unchanged (route `x` was refused, loudly), and route `x.config`'s own config file `x.config.config.env` converged normally.

- [ ] **Step 2: Run to verify failure** — `go test ./internal/appconfig/ -run 'ConfigSuffix|NamespaceCollision' -count=1` — expect FAIL (file deleted / bytes clobbered).

- [ ] **Step 3: Implement both guards** in `internal/appconfig/syncexec.go`:

  (a) in `reapConfigEnv`, after the existing `if live[host] { continue }`:

```go
		if live[strings.TrimSuffix(e.Name(), ".env")] {
			// The name is ambiguous: <x>.config.env is host x's sync-owned
			// config file AND host x.config's hand-staged instance env
			// (<host>.env). With no route x but a live route x.config, the
			// bytes on disk may be the latter — another owner's file, never
			// deleted here.
			fmt.Printf("  %s: not reaped — live route %q claims this name as its instance env\n", e.Name(), strings.TrimSuffix(e.Name(), ".env"))
			continue
		}
```

  (b) in `SyncExec`, build a host set once (`hostSet := make(map[string]bool)` over `routes`) and, in the per-route convergence path(s), refuse before ANY `syncExecHost` call (both the socket and the addr shape reach `syncExecHost`; guard every path exactly once per route):

```go
		if hostSet[rt.Host+".config"] {
			fmt.Printf("  %s: not converging — route %q exists on this box and %s%s is its instance-env file (<host>.env); refusing to write into another owner's namespace\n", rt.Host, rt.Host+".config", rt.Host, configEnvSuffix)
			continue
		}
```

  Read `SyncExec`'s body first — the convergence loop and the addr-shape handling changed with issue #18; place the guard so every route that would reach `syncExecHost` passes through it once.

- [ ] **Step 4: Run to verify pass** — same command as Step 2, expect PASS.

- [ ] **Step 5: Fetch-failure sweep-isolation coverage (M4)** — first CHECK whether any existing test already has one group's store fetch erroring while ANOTHER app's group converges in the same `SyncExec` pass (`grep -n "errors.New\|fetchErr\|failStore" internal/appconfig/syncexec_test.go` and read the hits — `TestSyncExecOptedInAddrRouteFetchFailureLogsAndLeavesFileAsIs` covers only the failing route's leave-alone half). If the cross-group half is genuinely uncovered, add:

  - `TestSyncExecFetchFailureLeavesOtherGroupsConverging`: two socket-exec routes, apps `appa` and `appb`; the store fake errors on `appa`'s manifest key and serves `appb`'s. Pre-stage `hosta`'s config file with stale content. After one `SyncExec` pass: `hosta`'s file bytes unchanged (error ≠ absence — not removed), `hostb`'s file converged, and the pass returned without aborting the sweep.

  If it IS already covered, state where and skip the new test.

- [ ] **Step 6: Run** — `go build ./... && go vet ./... && go test ./internal/appconfig/ -count=1` then `gofmt -l internal/appconfig/syncexec.go internal/appconfig/syncexec_test.go` — expect PASS / empty. Do not commit.

---

## Orchestrator-only closing steps (not for subagents)

- [ ] Opus review of the full diff (spec conformance + the repo's paid-for rules), fixes applied
- [ ] `go build ./... && go vet ./... && go test ./... -count=1` full sweep, `gofmt -l` clean
- [ ] Commit per task, push `external-socket-advisory`, open draft PR referencing #17 and the PR #16 deferred list
- [ ] File platform issue: adoptLoop/configSyncLoop boot retry/backoff (PR #16 deferred item)
- [ ] File carlosframework/rastrillo issue: `--db` / activation contract, referencing platform #17
- [ ] Delete leftover ops/ artifacts from prod buckets (staged 079b085 binaries, fix/revert scripts)
