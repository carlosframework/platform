# Host & process monitoring — design

Operator-grade monitoring for CARLOS boxes: real CPU, memory, and disk
numbers per host and per process, with history, alerting, and a console
dashboard. This is a new capability, distinct from the fleet status page
(`2026-08-01-fleet-status-page-design.md`): that page publishes band words
and aggregates for a public audience; this publishes needles for operators.
The two share probes but never a pipeline — the status page's "no needles
ever" contract stays structurally intact because its writer never reads
anything this spec introduces.

Approach: CARLOS-native. Extend the existing box agent, store in the
bucket, render in the console. No Prometheus/Grafana fleet to host, no
CloudWatch coupling — the fleet is a handful of boxes and the platform's
control plane is already the bucket.

## 1. Collection — a metrics sampler in the box agent

A new sampler loop in `internal/host`, ticking every **60 seconds**,
independent of the 5-minute status snapshot tick (which is untouched).

Host-level, each tick:

- **CPU busy fraction** — delta between successive `/proc/stat` readings
  (busy = non-idle, non-iowait jiffies over total). The delta is why this
  is a stateful sampler rather than a stateless probe like the existing
  ones; the first tick after start has no delta and reports nil.
- **Load averages** — 1/5/15 from `/proc/loadavg`.
- **Memory fraction** — reuse `readMemFrac` (MemAvailable-based).
- **Disk fraction** — reuse `readDiskFrac` (Statfs on the data dir).

Per-process, each tick — where "process" means **systemd unit**, read from
cgroup v2 files, never `ps` scraping:

- Covered units: every cgroup under `system.slice` matching
  `carlos-*.service` — which is exactly `carlos-app@<host>.service`
  tenant instances (the noisy-neighbour attribution; the console and
  keymail are themselves `carlos-app@` instances) plus the platform's
  fixed units: `carlos-edge.service` (the agent), `carlos-litestream`,
  `carlos-adopt`, `carlos-restore-verify`.
  **Implementation note:** those two kinds do not sit at the same depth.
  The fixed units are directly under `system.slice`, but an instantiated
  unit that declares no `Slice=` (which `carlos-app@.service` does not)
  is placed by systemd in the implicit per-template slice —
  `system.slice/system-carlos\x2dapp.slice/carlos-app@<host>.service`.
  Discovery therefore scans the top level of `system.slice` **and** one
  level down inside each `system-*.slice` child; a top-level-only scan
  finds every platform unit and no tenant at all.
  **Amended 2026-08-08 (exec-child accounting,
  `2026-08-07-exec-child-accounting-design.md`):** a third scan root was
  added — the subtree systemd delegates to `carlos-edge.service`, where
  exec-backed instances (children of the agent, no unit of their own) are
  accounted in per-host `carlos-exec@<host>` cgroups. Those keys are
  deliberately not `.service` names: no such units exist. Member-less
  dirs are skipped (absence is the data), and a box without delegation
  simply has no third root.
- Per unit: CPU fraction (`cpu.stat` usage_usec delta over wall clock),
  `memory.current`, `memory.peak`, and cumulative read/write bytes from
  `io.stat`.
- A hibernating app has no live cgroup and is simply **absent** from that
  tick's sample — absence is the data; nothing is invented for it.

Every reading keeps the probe convention already documented in
`internal/host/probes.go`: **fail toward nil, never a guessed zero.** A
box that can't answer is not a box that is fine.

Samples accumulate in memory and flush to the bucket every 5 minutes.

## 2. Storage — bucket, additive only

All-new objects under a new prefix; no existing artifact changes shape
(wire-shape rule: everything already in production buckets still parses).

- **Raw**: `metrics/boxes/<box>/raw/<YYYY-MM-DD-HH>.json` — the current
  hour's minute-samples (host + per-unit), rewritten in full at each
  5-minute flush (12 PUTs/hour/box). `<box>` is the same label the status
  snapshot uses. Retained **48 hours**; the agent prunes expired hours on
  its hourly boundary. Pruning needs deletion, which `release.Store`
  doesn't have today — an additive `Delete(ctx, key)` method lands on the
  interface and both implementations as part of this work.
- **Rollups**: `metrics/boxes/<box>/days/<YYYY-MM-DD>.json` — hourly
  min/avg/max per metric, host and per-unit, appended once an hour by
  rewriting the current day object. Retained **indefinitely** (they are
  tiny); this is the capacity/trend history.
- Object bodies carry a `"v": 1` field so later shape changes can be
  additive and detectable.

Privacy boundary: these are operator-plane needles, private by
construction — readable only with bucket access or through the console's
operator role. The public status page writer takes no input from the
`metrics/` or `alerts/` prefixes.

## 3. Alerting — evaluated on-box

The box judges itself, so alerting works even when the console is down.

**v1 rules**, defaults baked in, overridable via host env vars in
`/etc/carlos/host.env` — the platform-level config surface every agent
loop already reads (app-config is app-scoped and doesn't fit host
thresholds):

| Rule | Threshold | Sustain |
|---|---|---|
| Disk fraction | > 90% | immediate — disk doesn't spike back down |
| Memory fraction | > 90% | 10 minutes |
| Host CPU | > 95% | 15 minutes |
| Litestream lag | > 15 minutes | immediate |

The lag rule is defined but **inert in v1**: nothing on the box surfaces
litestream's replication progress yet (`Probes.LagSecs` is always nil
today), and a nil reading never fires a rule — no data is never treated
as bad data. Wiring a lag source arms it with no rule change.

Per-unit alerts are deliberately out of v1: the host-level alert points at
the box, the dashboard's per-unit table answers "which app did it."

**Hysteresis and state**: fire at threshold, clear at threshold minus 5
percentage points (lag: minus 5 minutes). Alert state persists on-box
(under the data dir) so an agent restart neither re-fires nor forgets an
active alert, and is published to `alerts/boxes/<box>.json`.

**Delivery**, on fire and on clear — split by who holds the credential:

- **Webhook** — the agent POSTs the alert JSON to `CARLOS_ALERT_WEBHOOK`
  if set. No credential needed, so the box delivers this itself.
- **Keymail** — sent by the **console**, not the agent: the only keymail
  send path that exists is the console's per-user OAuth grant
  (`Keymail.SendApp`), and the agent has no keymail identity. A console
  watcher polls `alerts/boxes/*.json` on a minute cadence, diffs against
  the last state it has seen (persisted in the console DB), and on each
  fire/clear sends a keymail to every operator using that operator's own
  stored grant token. Operators are exactly the people who granted the
  console send access by signing in — no new credential plane.
- **Console UI** — the same `alerts/` read shows red state on the
  operator dashboard; this channel needs no configuration.

Implementation note: keymail delivery is retried **per recipient**, not
all-or-nothing. The console watcher keys its `alert_seen` state by (box,
rule, recipient address); a failed send to one operator leaves only that
operator's row unrecorded and retried next minute — healthy operators are
not re-mailed. When no operator has a mailable address, a sentinel row
(empty address) records the transition so operators granted later are not
retroactively paged for an alert that fired before they joined.

Delivery failure never blocks sampling or state transitions; it is logged
and retried on the next tick while the alert remains active.

## 4. Console — operator dashboard and owner metrics

Two audiences, two views, one data source.

**Operator dashboard** — a new console page behind the **existing
operator role**, with the existing security gate ordering (session →
CSRF → role; byte-identical 404 for non-operators, `requireFreshAuth`
last if used). Strictly more detail than the public fleet page: needles
where it has band words, per-unit where it has aggregates.

- Per-box: current CPU / memory / disk as real numbers, 48-hour
  sparklines from the raw chunks, longer trends from the daily rollups.
- Per-box, per-unit table sortable by CPU and memory — the
  noisy-neighbour view. Hibernating (absent) units render as absent, not
  as zero.
- Active alerts render red at the top; a cleared alert disappears rather
  than lingering.

Implementation note: the metrics sweep behind this dashboard treats a raw
chunk that exists but fails to parse as skippable — never fatal to the
sweep. A transient store read error, by contrast, does fail the sweep, and
a failed sweep is never cached (the last good cache keeps serving). A
persistently corrupt chunk must not blank the dashboard for 48 hours.

**Owner metrics** — app owners see their own apps' metrics on the app
pages they already have (owner gate unchanged): per app, per instance
(each `carlos-app@<host>` unit, on whichever box runs it), current CPU /
memory / io plus the same 48-hour sparklines and daily trends. The
ownership mapping comes from the registry the console already uses for
the owner gate. The boundary is strict: an owner sees **only their own
units' cgroup readings** — never host-level totals, other tenants'
units, box labels beyond what their app pages already show, or anything
from `alerts/`. Host needles would leak cross-tenant information; they
are operator-only.

Implementation note: app names are unique per account, not globally, so
this view derives an app's units starting from its routes, filtered to
routes whose stamped account matches the viewing account (fails closed)
before deriving each instance's `carlos-app@<host>.service` unit name — a
route stamped for a different account is invisible here even if the app
name matches.

Implementation note: a box whose newest sample is older than
`metricsFreshWindow` is treated as not-reporting in this view — its
instances render "asleep — no recent readings" rather than presenting
stale numbers as current. (Originally 5 minutes; re-derived 2026-08-07 as
8 minutes — flush-cadence floor + the stale-while-revalidate serve
ceiling + slack; the constant's doc comment in
`internal/console/metricsview.go` carries the full derivation.) The operator dashboard, by contrast, shows the
sample's own timestamp and applies no such cutoff.

House rendering rules for both views: vendored assets only (Lucide-style
in-code SVG, no CDN); sparklines drawn from inline data.

Implementation note: v1 renders the 48-hour raw sweep only, on both views.
The `days/` rollups are written from the first flush onward, but nothing
reads them yet — the "longer trends from the daily rollups" above and the
owner "daily trends" are a later task's view, not what ships. Two smaller
narrowings in the same spirit: the per-unit table is server-sorted by CPU
descending with no sort control in the page, and owner instance rows carry
CPU and memory (io is collected and stored per unit, but not rendered on
the owner view).

Implementation note: a series longer than the sparkline's 240px viewBox is
downsampled inside `sparkPoints` to at most 240 points via bucket means of
non-nil values; a bucket with no non-nil samples produces a gap, never a
zero.

## 5. Testing

- Samplers and cgroup readers are injectable fixtures at the same seam
  the existing `statusTick` tests use — tests never touch `/proc`,
  cgroups, or a live syscall.
- CPU-delta computation, banding, rule evaluation, and hysteresis are
  pure functions with direct unit tests (including: first-tick nil,
  sustain windows, fire/clear boundaries, restart-with-persisted-state).
- A contract test asserts the public status page output contains no
  numeric needles — guarding the privacy boundary against regression.
- Bucket object shapes get round-trip tests, and a
  parses-yesterday's-shape test once `v` ever bumps.

## Out of scope (v1)

- Per-unit alert rules.
- Network and per-request metrics (edge/router latency, request rates).
- Public exposure of any of this — the public page keeps band words only.
- Cross-box aggregate alerting ("the fleet is degraded") — each box
  alerts for itself.
