# External-socket advisory (issue #17) + exec-delivery deferred minors — design

Date: 2026-08-03. Follows from issue #17 (dev live-proof finding) and the
deferred-minors comment on PR #16. Autonomous-session design: approaches were
weighed inline; the user directive was "go ahead with #17 and any other loose
ends, dispatched to appropriate capability agents."

## Problem

An exec-shaped route (`kind=instance`, `backing≠unit`, socket upstream) can
have its socket served by a process the platform does not manage — dev's
`helloworld.service` incident. Consequences: spawn-time config delivery
(`/data/<host>.config.env` merge) never runs for the route; kills get
resurrected by the stray supervisor and read as a misbehaving app; and with
`hibernate=1` a squatter would fight the activator's wake path. The existing
`adviseBackingMismatches` (#14) checks only `carlos-app@<host>.service`, so
this shape is invisible to it.

## Why the detector lives in the agent, not the adopt pass

`adviseBackingMismatches` runs in `RunAdopt` — a separate root process that
cannot see the activator's in-memory entry table, which is the only honest
answer to "did the activator spawn the thing serving this socket". The agent
process (`RunAgent`) holds both the registry and the `*activator.Service`, and
already runs sibling hourly loops. The detector is therefore a new agent loop.

## Design

### Predicate (pure, injectable — mirrors `warnBackingMismatch`'s shape)

New file `internal/host/socket_advice.go`:

```go
// warnExternalSockets returns routes whose socket is being SERVED by a
// process the activator does not manage.
func warnExternalSockets(routes []registry.Route,
    serving func(socket string) bool,
    owns func(host string) bool) []registry.Route
```

Route shape in scope: mirrors `appconfig.execSyncable` — `Kind=="instance"`,
`App != ""`, `!Platform`, `Status` empty or `"ready"`, `Backing !=
registry.BackingUnit`, `Socket != ""`. Addr-upstream routes (issue #18) are
externally managed **by design** and must never warn. Unit-backed routes
belong to the #14 advisory.

Warn condition per in-scope route: `serving(rt.Socket) && !(rt.Hibernate &&
owns(rt.Host))`.

- `hibernate=0` + live socket → externally managed, always: the edge's
  activator gate (`internal/edge/edge.go`, `hib := …`) only engages the
  activator for hibernate-flagged instances, so nothing the platform manages
  can be serving that socket.
- `hibernate=1` + live socket + no activator entry → a stray supervisor is
  squatting a socket the activator believes it owns.
- `svc == nil` (activator unarmed) → `owns` is constantly false; live sockets
  on exec routes still warn, correctly.

### `Service.Owns`

New exported method on `activator.Service`: entry present for host in **any**
state (waking/awake/stopping), under `a.mu`. Any-state, not awake-only, is
what makes the advisory false-positive-safe: a child that is still binding its
listener (waking) or draining SIGTERM (stopping) is activator-owned the whole
time its entry exists, and the entry is forgotten only after the child is
stopped. The residual race (probe lands in the instant between entry
forgetting and listener close) is tolerated: the advisory is hourly and log-only.

### Probe

`net.DialTimeout("unix", socket, 500*time.Millisecond)`; on success close and
report true. Connection refused / no such file → false (a stale socket *file*
nobody listens on is not "served"). The agent can reach `/run/carlos` (it is
in the unit's ReadWritePaths) and the sockets are its own children's when
healthy.

### Loop and log lines

`socketAdvisoryLoop(reg *registry.Registry, svc *activator.Service)` started
from `RunAgent` beside the other loops: first pass ~1 minute after boot, then
hourly plus jitter (same cadence family as `configSyncLoop`). Needs no env
arming — it reads the registry and dials sockets, nothing more.

Two log variants (the caller formats on `rt.Hibernate`):

- hibernate=0: socket live, activator structurally never engages — name the
  consequence (spawn-time config delivery never runs; `Bounce` on config
  change is a no-op) and the remediation (retire the external supervisor and
  set `hibernate=1` once the app speaks the activation contract — see
  platform issue #17; rastrillo v1 apps do not yet).
- hibernate=1: socket live but no activator entry — a stray process is
  squatting the socket and will fight the wake path; find and retire it.

Dev's helloworld route (deliberately external until rastrillo can hibernate)
WILL warn hourly. That is correct and accepted — same operator-facing posture
as #14's advisory, which fired until the row was stamped.

## Deferred minors from PR #16 (this branch)

- **M1 — batch `systemctl is-active`**: `warnBackingMismatch` probes one unit
  per candidate route. Rework the injectable seam to a batch probe:
  `unitsActive(hosts []string) map[string]bool` implemented by ONE
  `systemctl is-active` invocation naming every `carlos-app@<host>.service`
  (output is one state line per unit, positional; exit code is non-zero when
  any unit is inactive, so the implementation reads stdout, not the exit
  code). Zero candidates → no exec at all. Behavior otherwise unchanged.
- **M3 — `.config` host-collision guard**: host `x`'s sync-owned file
  `x.config.env` is byte-identical in name to host `x.config`'s hand-staged
  instance-env file `<host>.env`. Two protective guards, both loud:
  (a) `reapConfigEnv` skips deleting `<name>.config.env` when
  `live[<name>.config.env minus ".env">]` — i.e. the file is a live route's
  instance env, not an orphaned config file; (b) `SyncExec` refuses (prints,
  skips) converging a route `x` when a route named `x.config` exists on the
  box, in either direction of existing file state — never write into another
  owner's namespace. Tests pin both.
- **M4 — fetch-failure sweep-isolation test**: verify (add only if truly
  missing) a test where the store fails for one app's group mid-sweep while a
  second app's group still converges in the same pass — the die-free-per-group
  contract. Existing `TestSyncExecOptedInAddrRouteFetchFailureLogsAndLeavesFileAsIs`
  covers leave-alone for the failing route; the cross-group half is the gap.

## Out of scope (recorded elsewhere)

- rastrillo `--db` support (or an activator no-db spawn shape) — framework
  repo issue, filed against carlosframework/rastrillo referencing #17.
- Boot retry/backoff for `adoptLoop`/`configSyncLoop` registry-open failure —
  platform issue, per the PR #16 comment ("shared ticket if it ever bites").
- `CARLOS_CONTROL_SOCKET` comment minor — already superseded on main by the
  purge-channel work's fuller spoofing rationale in `backend_exec.go`.

## Testing

Pure-function table tests for `warnExternalSockets` (fake `serving`/`owns`);
one real-unix-socket test pinning the dial probe against a live listener, a
refused socket file, and a missing path; `Service.Owns` covered via the
activator package's existing test harness; M1/M3/M4 as above. `go build`,
`go vet`, `gofmt -l`, `go test ./... -count=1` all clean before commit.
