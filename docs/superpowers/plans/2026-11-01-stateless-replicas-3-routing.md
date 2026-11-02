# Stateless replicas: hub routing Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Spread requests over healthy assigned copies and retry only requests that are safe to repeat.

**Architecture:** Maintain a live hub health table from authenticated tunnel probes. Select a healthy box per request and keep the existing single-writer forwarding arm unchanged for legacy/stateful routes.

**Tech Stack:** Go, existing release.Store compare-and-swap, console API, reverse HTTP/2 tunnels, systemd and cgroups on Linux.

**Spec:** `docs/superpowers/specs/2026-11-01-stateless-replicas-design.md` (rev 2, approved 2026-11-01).

## Global Constraints

- Copy: use the series copy deck, ids `SR-<plan>-C<nn>`, pending until Paul's copy review; apply edits verbatim before building strings. No em dashes; neutral shop/example.com names.
- Census in every root-scope task: `make census-card`, CLAIMS, `make census-propose NAME=<branch> CLAIMS=<file>`, independent reviewer on amadan #280. Maintain the separate record-write census.
- Verification: at most 10 mutations per task, only refusal/security/termination/lifecycle paths, each with targeted `-run`. Local tests once with `-count=1`, one touched-package `-race` run per plan; CI runs the full suite. Smoke real dev as soon as end-to-end behavior works.
- Cross-compile: `GOOS=darwin go build ./...`, `GOOS=windows go build ./...`, `GOOS=linux GOARCH=arm64 go build ./...`. Linux code in `_linux.go`; default Go cache, disk scratch, cleanup.
- Requests: no new per-box/per-copy bucket polling. Use the index's existing reads/reports; one coordinator renewal per instance, zero bucket calls on requests/probes.
- Provider-neutral core: no AWS assumptions outside adapters.
- Floors: copies default 1; above 1 requires every fleet box and console at StatelessReplicasFloor. Unreadable evidence refuses. Do not release that floor before Plan 4 passes. Stateless launches require StatelessRuntimeFloor.
- Dev first: two-box dev fleet; the first user's fleet is outside scope. AGENTS.md scoped approval precedes shared-account infrastructure/machine changes, including the drill and cleanup.
- Read the index/spec rev 2. Additive wire fields; one host record, one copy per box; web/workers independent of coordination. Carry review history and stopping rules from AGENTS.md; land each plan only through reviewed, green amadan CI. This session commits plans without pushing.

## Review Focus

1. App failure without tunnel failure must eject the copy: Task 1 `TestReplicaProbeFailureWithoutTunnelLoss`.
2. Replacing an assignment or reconnecting must not reuse a healthy answer from the old lifetime: Task 1 `TestReplicaProbeRejectsOldIdentity`.
3. A POST may have reached the app even if no headers returned: Task 2 `TestReplicaPostIsNotReplayedAfterDispatch`.
4. A streaming response and a websocket cannot be replayed after output starts: Task 2 `TestReplicaStreamingAndUpgradeLoss`.
5. Reload, aliases and stale bindings must retain the same owner/set gates: Task 3 `TestReplicaAliasesPreserveSetAuthority`.

---

### Task 1: Measure copy health through the tunnel without waking it

**Files:** Create `internal/edge/replicaprober.go`, `internal/edge/replicaprobe.go`, `internal/replicas/health.go`; modify `internal/edge/edge.go`, `internal/edge/tunnel.go`, `internal/activator/activator.go`, `internal/host/agent.go`, `internal/tunnelclient/tunnelclient.go`; create `internal/host/replicahealth_linux.go`, `internal/host/replicahealth_other.go`; tests `internal/edge/replicaprober_test.go`, `internal/activator/replicaprobe_test.go`.

**Interfaces:** Produces index Copy and Snapshot; `edge.ReplicaHealth` interface with `Snapshot(host string) replicas.Snapshot`; private `replicaProber.Sync(routes []registry.Route)`, `.Live(host string) []replicas.Copy`, `.Eject(host,box string)`, `.Stop()`; `(*activator.Service).ProbeCopy(ctx context.Context,host string) (replicas.Copy,error)`; `replicas.HealthyStatus(code int) bool`. `(*Edge).ReplicaSnapshots() map[string]replicas.Snapshot` supplies the local snapshot server. Edge's injectable `ReplicaProbe func(context.Context,string,string) (replicas.Copy,error)` takes channel and host; production adapter uses the existing tunnel transport.

- [ ] Write `TestReplicaProbeFailureWithoutTunnelLoss`: GET / returns 500 with channel connected; two failures eject, then two consecutive below-500 responses rejoin. `TestReplicaProbeNeverWakes` asserts zero Begin/Acquire/Spawn on asleep/down/hibernating rows. `TestReplicaProbeRejectsOldIdentity` rejects wrong lifetime, box, boot, revision/build evidence and late results from retired jobs; reconnect starts unknown. `TestReplicaProbeConcurrentBound` uses fake clock/blocked transports, 64 copies, and asserts one probe in flight per copy, 1-second cadence, 1-second timeout, ejection within 3 seconds independent of N, rise within 3 seconds; a closed tunnel removes immediately. `TestReplicaProbeStatusRange` accepts 200/302/404/499, refuses 500/503/invalid; redirects are not followed. Client cancellation or job replacement must not eject a healthy copy.
  Assertion contract over fixture outputs for `TestReplicaProbeFailureWithoutTunnelLoss`:
  ```go
  // TestReplicaProbeFailureWithoutTunnelLoss
  if !tunnelConnected || healthyAfterTwoFailures || !healthyAfterTwoPasses { t.Fatal("probe state did not follow app health") }
  ```
- [ ] Run `go test ./internal/edge ./internal/activator -run 'TestReplicaProbe.*' -count=1`; expect FAIL.
- [ ] Implement the listed methods with one cancellable job per assigned copy, bounded independently; do not modify fixed-address routes' default status/initial health. Start copies unknown and exclude them until two passes. Preserve unchanged jobs across Reload, cancel replaced jobs, and check tunnel connection generation before accepting a result. Fresh assignment alone never implies healthy. Use the actual serving generation's socket and platform build/worker state, perform GET / with a one-second bound, drain at most 4 KiB, close body, never follow redirects and never invoke activator Begin. Return running only for an already-awake current assigned copy. A healthy response is not inferred from the console login/gate page or a cached app response.
- [ ] Add a private landing path `/__carlos/replica-probe` handled before normal host gates/cache/metering only with `tunnelclient.FromTunnel` and the private `X-Carlos-Replica-Probe: 1` marker. Refuse this reserved path on public/door/backhaul ingress and strip the marker from every public request before forwarding; the tunnel mark alone also marks ordinary visitor requests and is insufficient. Verify local box/fleet/account/lifetime and assignment. Test valid-looking forged headers and the reserved URL through the public hub, not only direct box ingress. Keep tokens/env out of responses. Add a new read-only Unix snapshot service at `/run/carlos/.replicas/health.sock`, GET `/replica-health`, mode 0600 in an agent-owned 0700 directory outside tenant mounts. Implement `serveReplicaHealth(ctx context.Context,path string,read func() map[string]replicas.Snapshot) error` in host Linux code, wire Edge.ReplicaSnapshots in agent startup, cancel/join/remove it at shutdown; other systems return unsupported. Console uses that fixed socket with a one-second timeout. No existing edge administration socket is assumed. Test tenant namespace denial and that public/app-door requests cannot reach the snapshot. Probe interval/fail/rise constants are 1s/2/2, timeout 1s; these are builder decisions under spec §8.
- [ ] Re-run targeted tests; expect PASS.
- [ ] Mutation-check private landing authentication, assigned lifetime check and no-wake gate (3 checks).
- [ ] Complete census-card/CLAIMS/proposal and independent #280 review; commit `feat: probe assigned copies over fleet tunnels` with a body.

### Task 2: Balance traffic and bound retry at the dispatch boundary

**Files:** Create `internal/edge/replicaproxy.go`; modify `internal/edge/edge.go`, `internal/edge/tunnel.go`, `internal/edge/reqrecords.go`; tests `internal/edge/replicaproxy_test.go`, `internal/edge/replica_retry_test.go`.

**Interfaces:** Consumes ReplicaHealth and the prober Live/Eject table. Produces `replicaProxy(host,fleet string,p *replicaProber,hub *TunnelHub) *httputil.ReverseProxy`; `replicas.RetryAllowed(method string,dispatched,responseStarted bool) bool`; `(*TunnelHub).replicaRoundTrip(channel string,req *http.Request) (*http.Response,bool,error)` returning whether dispatch may have occurred. Unknown transport errors return dispatched=true. Keep transportFor and legacy fleetChannelFor signatures.

- [ ] Write `TestReplicaRoundRobinAndEjection`: 1,000 requests across A/B differ by at most one with persistent client connections; A ejects, all later requests reach B, cursor and integer wrap do not panic. `TestReplicaGetRetryBeforeHeaders` kills selected transport after dispatch but before headers: GET/HEAD retry once per untried healthy copy, at most size of captured live set, no body replay without GetBody; context cancellation stops. `TestReplicaPostIsNotReplayedAfterDispatch`: app increments then transport dies, `increments==1` and response is error. Pre-dispatch disconnected channel retries POST without consuming body. Idempotency-Key does not make POST retryable. `TestReplicaStreamingAndUpgradeLoss` asserts after first response byte or 101 there is zero replay and connection closes; reconnect chooses a healthy copy. An HTTP 500 response is returned once, not retried as a transport failure. `TestReplicaNoHealthyCopies` gives reviewed 503 plus Retry-After: 2.
  Assertion contract over fixture outputs for `TestReplicaPostIsNotReplayedAfterDispatch`:
  ```go
  // TestReplicaPostIsNotReplayedAfterDispatch
  if increments != 1 || attempts != 1 || proxyErr == nil { t.Fatal("ambiguous POST was repeated") }
  ```
- [ ] Run `go test ./internal/edge ./internal/replicas -run 'TestReplica(RoundRobin.*|GetRetry.*|Post.*|Streaming.*|NoHealthy.*)$' -count=1`; expect FAIL.
- [ ] Implement round-robin per host over assigned live boxes only. Reuse tunnel header/geo/purge/upgrade discipline; channel transports retain per-box connection pools, so client or h2 keepalive cannot pin selection. Do not use Route.Addrs, hibernation/provision.Health, or fleetChannelFor fallback as a replica list. A typed pre-dispatch failure is emitted only before touching a body or invoking h2 RoundTrip. Once h2 owns a request, assume dispatch occurred; audit stdlib internal retry behavior and wrap one-shot bodies so it cannot replay a POST based on Idempotency-Key or a stale stream. GET/HEAD retries need a reproducible body (normally none); cap at one pass through untried copies, each attempt at most 3 seconds before headers, with request cancellation respected.
- [ ] Do not buffer responses for failover. The ReverseProxy must receive the final response once; headers/output/101 transfer end retry authority. Close failed bodies and reservations, keep existing websocket admission/caps on every newly selected channel, and use the current healthy copy on reconnect. Tag request records with selected box and attempt count; meter the client response once and retain existing hub-versus-box billing rules. Probe traffic is excluded. New visitor/log/error strings use SR-3 rows.
- [ ] Re-run targeted tests; expect PASS.
- [ ] Mutation-check dispatched-default, POST retry refusal, response-started refusal and upgrade reservation cleanup (4 checks).
- [ ] Census-card/CLAIMS/proposal and independent #280 verdict; commit `feat: balance replica requests with safe failover` with a body.

### Task 3: Integrate replica routing with every hub gate and reload path

**Files:** Modify `internal/edge/fleetforward.go`, `internal/edge/edge.go`, `internal/host/fleetbind.go`, `internal/provision/forward.go`, `internal/status/snapshot.go`, `internal/console/apiinstances.go`; tests `internal/edge/replicaforward_test.go`, `internal/host/replica_tunnel_e2e_test.go`, `internal/host/replica_request_budget_test.go`.

**Interfaces:** Consumes Plan 2 set rows and Task 1 Snapshot/Task 2 replicaProxy. Produces replica-aware selection inside existing `FleetArmVerdict`, `DispatchArm` and Reload signatures, and `BoxMetrics.ReplicaCopies map[string][]replicas.Copy` / `replica_copies` for historical snapshots. Hub live snapshot remains authoritative for current health.

- [ ] Write `TestReplicaAliasesPreserveSetAuthority`: custom domains, platform aliases and wildcard parents resolve to the source's same set and account; wrong fleet owner, non-hub forward row, sidecar, conflicting platform row or forbidden forward column serves nothing, with no fallback into socket/static arms. `TestReplicaReloadAndBindingRace` races set shrink, stale single binding, tunnel reconnect and Reload; no removed box is dialled and no probe job leaks. `TestReplicaTwoBoxTunnelFailover` uses real reverse h2 tunnels and two app handlers: balanced reads, hard connection cut, healthy survivor, return/re-admission and worker metadata, all with zero bucket requests during probes or forwarding. Keep labelled stateful 503/no-fallback and unlabelled legacy fallback assertions in `TestLegacyFleetRoutingUnchanged`.
  Assertion contract over fixture outputs for `TestReplicaAliasesPreserveSetAuthority`:
  ```go
  // TestReplicaAliasesPreserveSetAuthority
  if sourceSet != aliasSet || wrongOwnerDials != 0 || sidecarDials != 0 { t.Fatal("alias or dispatch escaped set authority") }
  ```
- [ ] Run `go test ./internal/edge ./internal/host ./internal/provision ./internal/console ./internal/status -run 'Test(Replica(Aliases.*|Reload.*|TwoBox.*|RequestBudget)|LegacyFleetRoutingUnchanged)$' -count=1`; expect FAIL.
- [ ] Wire the new path only for validated stateless set rows. Keep FleetArmVerdict the authority shared by routing, edges files and alias folds; never bypass its owner, kind or inert-row checks. Distinguish same host across lifetimes when replacing health jobs. ReconcileFleetBindings consumes the set only for a current validated assignment and cannot overwrite it from legacy Box. Add historical copy data to the existing five-minute status report, with a fresh copy of maps under locks, and console's live local snapshot join for one-copy state. Do not speed up the bucket heartbeat.
- [ ] Re-run targeted tests; expect PASS.
- [ ] Run `go test -race ./internal/edge ./internal/activator ./internal/host ./internal/provision ./internal/console ./internal/status ./internal/reqrec ./internal/replicas ./internal/tunnelclient -run 'Test(Replica.*|LegacyFleetRoutingUnchanged)$' -count=1`; expect PASS.
- [ ] Cross-compile all three targets; expect clean builds.
- [ ] Complete task census and independent root/forwarding review on #280.
- [ ] Commit `feat: integrate replica routing across hub views` with a body, describe/review/land on green amadan CI.
- [ ] Smoke the branch's exact binary on an authorized dev hub and one assigned stateless app: live health, public GET/version header, hard app stop with tunnel still connected, automatic restart/re-admission and run/worker readback. Keep copies=1 in live records until Plan 4's floor release. The two-copy spread claim at this stage is a local integration result, not a completed live drill.
