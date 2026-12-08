# App alerts: addendum to the fleet alerts spec (Plan 3, #1790)

Status: rev 4, SETTLED for slice 1 (2026-12-07). Spec review ended at
round 3; its P1s were ruled on by 8a3d302 (§11, rulings R3-1 to R3-4).
Slice 1b's counting point and its other open items go to 1b's own spec
pass (§4.4).
Branch `app-alerts-1790`. Parent spec:
`docs/superpowers/specs/2026-10-30-fleet-alerts-and-traffic-design.md`
(APPROVED 2026-10-30), which this addendum amends only where it says so.
Request: amadan discussion #1790 (Tito, on Paul's go, 2026-12-07).

## 1. What this adds, and what it does not

The parent spec's Plan 3 names four ready-made app alerts (§7.3): App is
down, Errors, Too busy, Slow. #1790 asks for them plus:

1. **Copy unhealthy**: a copy of a replicated instance has been failed or
   down for N minutes. It must never fire in the normal minute or so after
   a box restart or a deploy swap.
2. **Per-app thresholds**: the parent spec fixes thresholds in v1
   (§7.3, last paragraph). #1790 wants them set per app.
3. **Optionally, the replica re-send rate** (#1777).

This addendum settles the three questions those raise: where copy health
comes from (§3), how thresholds are modelled (§5), and what an app with
no traffic does (§6). It also corrects the parent spec's Plan 3 data path
(§4), because the fleet traffic plan it leaned on never merged.

**Errors is narrowed** (scope cut, 2026-12-07, §11): it is judged per
box, on the requests the box served, not on a fleet-wide total counted at
ingress. That removes two failure families the reviews kept finding, and
has two blind spots, stated in §4.1 and in the console's own words.

**Out of scope here**, left in the parent spec's Plan 3 and unscheduled:
SMS, quiet hours, "also send to", plan caps re-routed onto the engine.
**Cut:** the re-send rate (item 3). No counter exists today (the edge
records `Attempts` per request only, `internal/edge/replicaproxy.go`), it
is optional in #1790, and a rate alert on it needs its own threshold
thinking. It goes on the follow-up list.

## 2. Ground truth on main (2026-12-07)

- **Plan 1 is live** (27173ed, rolled from v0.33.x): the engine, fleet
  connectors, `/fleet/alerts`. Account-scoped connectors exist in the
  schema (`alert_connectors.scope`, `alertScopeOwners` in
  `alertnotify.go`) but nothing creates them, and `alertEmitRows` drops
  every non-fleet emit (`alertengine_pass.go`, "account connectors are a
  later plan").
- **Plan 2 never merged.** Branch `fleet-alerts-2-traffic` stopped after
  plan review R3 on 2026-11-01 (discussion #497). Its spec edits (Paul's
  rulings 9 and 10) are on that branch, not on main. There are no fleet
  traffic counters in the heartbeat. Stopping rule 4: this addendum does
  not depend on that branch; it adopts the two rulings for app rules in
  its own words (§4.3, §4.1), because they answer the same fault families
  Plan 2's review found.
- **No per-app counter rides a per-box write the engine reads.** reqrec
  minute counts go to log chunks (`applog/chunk.go`); usage edge rows are
  hourly and keyed by host with no status class (`usage/edge.go`); nobody
  times requests (`edge/answered.go` keeps a start time for the
  client-gone grace only).
- **Copy health exists twice**: live on the hub's agent socket
  (`/run/carlos/.replicas/health.sock`, 1 s probes, read by the console
  only when it runs on the hub box), and as `BoxMetrics.ReplicaCopies` in
  the hub box's 5-minute heartbeat (`internal/host/agent.go`
  `replicaCopies()`), which the console calls history and never reads
  (`replicaview.go`).

## 3. Copy unhealthy (slice 1)

**Source: the hub's heartbeat, `BoxMetrics.ReplicaCopies`.** The engine
already reads every root heartbeat conditionally every fifth pass
(`alertHeartbeatEvery`), so this is no new request. The live socket is
not used: it answers only on the console's own box, and the hub need not
be that box (`edge.HubArmed` is any root box with the tunnel host set).

**Only root boxes' heartbeats count** (`status/boxes/`). Managed-fleet
boxes are never hubs (`CARLOS_FLEET` set disarms the hub), and their
heartbeats, written by boxes a customer runs, are not read for this rule.

### 3.1 What the hub adds (additive fields)

- **`not_running_for`** on each `replicas.Copy`, in whole seconds: how
  long the copy has not been `running`, measured by the hub on Go's
  monotonic clock (`time.Since` of a time the prober took with
  `time.Now`), under the prober lock, in the same read that copies the
  table. Thresholds are judged on this alone, so a step of the hub's wall
  clock cannot make a short outage look long (ruling R3-2). The start of
  the run lives on the prober's job, not the sample (`record` replaces
  the whole sample). It is set when the job starts and when the copy
  leaves `running`, cleared when the copy becomes `running`, and left
  alone by every change between non-running states (`down`, `unknown`,
  `failed`, an `Eject`, a reconnect, stale evidence).
- **`not_running_since`** on each `replicas.Copy`: the same start as a
  wall time, for display only.
- **`replica_copies_sampled_at`** on `BoxMetrics`: the hub's wall time of
  that read, for display and for ordering a listing (§3.3 rule 3), never
  for a threshold.
- **`replica_copies_complete`** on `BoxMetrics`: the hub's prober has
  completed a sync of its route rows in this process and is not stopped,
  and answered for this heartbeat. A prober not yet synced (agent start)
  or stopping (agent shutdown, while the status loop still runs) writes
  `false`, so its empty table never removes a copy (ruling R3-4, Fable R3
  P2-1). A root box that probes nothing answers complete and empty; that
  is harmless, because only the hub that listed a copy can remove it.

A hub that writes none of these is not judged, and the rule page says the
hub needs a newer release (§8).

**What the hub probes.** Copies of replicated instances the prober
tracks: it skips region HA rows, hibernating rows and duplicate hosts
(`replicaprober.go`), so those are never judged here.

### 3.2 Incidents and members

**One incident per box** (ruling R3-4): `copy_unhealthy@<box>` (with the
fleet, `copy_unhealthy@<fleet>/<box>`), the box being where the copies
run. Its members are the app copies on that box, named
`<account>/<app> (<host>)`. A box that dies with copies of 60 apps is one
message, not 60. The cost, accepted: a second app failing on a box whose
incident is already open joins it under the parent spec's update rules
(§6.2: silent for the incident's first 30 minutes, then at most one
"now also" an hour).

The copy key is account, app, instance host, fleet and box (R1, R2); the
incarnation is recorded with it. The console keeps, per copy, in
console.db: the key, the hub box that last listed it, the incarnation and
the hub's sample time (`alert_copy_listings`), written in the heartbeat
pass's own transaction and only when one of them changes, and deleted
when the copy is gone (R2: Fable P2-3; Fable R3 P3).

Per-app settings (§5) still apply per member: each member's threshold
and on/off are its app's.

### 3.3 The transition: one function

**Invariant.** A copy becomes a firing member only after it has been not
running for N minutes, continuously, as one hub job measured it, and
only while exactly one fresh root heartbeat reports it. A firing member
stops firing only when a reading shows the copy running. It leaves only
when the hub that last listed it omits it from a fresh, complete
snapshot sampled after the listing, or that hub has gone from the
listing. Silence, an unread heartbeat, a stale or incomplete one, a hub
restart, `starting`, a missing field and a second hub change nothing.

"Fresh" is `status.BoxStale` false at the pass (the 15-minute status
horizon).

It is enforced in one function, `copySignal`, which every copy signal
goes through. Its inputs are the copy's listing row, whether it is a
firing member now, the pass's readings of it from fresh complete root
heartbeats, and the root listing. It answers one of firing, not firing,
gone, or nothing (kept as it is):

0. More than one fresh root heartbeat reports the copy: **nothing**, and
   the copy is named on the rule page as seen by more than one hub
   (ruling R3-1: a box armed as a hub without the copy's tunnel reads it
   `down`, so a second reading is not evidence).
1. The reading shows the copy `running` and healthy: **not firing**.
2. The reading is `down`, `failed` or `unknown` with a `not_running_for`
   of at least N: **firing**.
3. No fresh root heartbeat reports it, and the hub that last listed it
   wrote a fresh complete heartbeat without it whose
   `replica_copies_sampled_at` is after the listing's, or that hub has
   left the status listing (its object past the listing's 24-hour
   horizon, the existing rule): **gone**, "no further reports"
   (R2: Astra P1-3).
4. A reading exists and the copy is a firing member: **nothing**. A fresh
   job after a hub restart reading `down` under N, a `starting` copy and a
   reading without the new fields all keep the member (R2: Astra P1-2).
5. A reading exists: **not firing**.
6. Otherwise: **nothing**.

A randomized simulation drives `copySignal` through the engine step with
hub restarts, reconnects, swaps, unread, stale, incomplete and oversize
heartbeats, a hub shutting down, a second hub, wall-clock steps, console
restarts and copies leaving, and checks the invariant against the
simulated ground truth.

**Why the normal restart and swap never fire.** A box restart drops the
tunnel: the copy reads `down`, then waiting, then `running`; its run
starts at the disconnect and ends at `running`, and N cannot be set below
3. A deploy swap keeps the old generation serving; the copy reads waiting
for a probe or two, or `failed` after two failed probes on a slow start,
and it fires only if it is still not `running` N minutes later, which is
a real failure to switch.

**Other cases, said plainly:**
- A copy that never comes up reads `starting` until the hub's 15-minute
  cap, then `failed`; its run started with the job, so it can fire at
  the first heartbeat after `max(15 minutes, N)` (R3 P3).
- A new copy whose box's tunnel is not connected reads `down` from the
  job's start and fires N minutes after assignment. That is a copy that
  is not serving.
- A draining copy is judged as it reads until it is unassigned.
- A row the hub stops routing (refused, or no longer ready) has its jobs
  stopped while the hub's table still reads complete, so its copies
  leave as "no further reports". When the row comes back, a new job
  starts the N-minute run again (Fable branch R1 P3-4).

**Latency.** Typically N to N + 11 minutes after a copy stops running
(the hub writes every 5 minutes plus up to a minute of jitter, and the
engine reads every 5), then the 5-minute grouping (parent §6.2).

### 3.4 Heartbeats stay readable

**Invariant.** New fields never make a heartbeat that would be readable
without them unreadable. The writer tries, in order, and writes the first
that serializes under 768 KiB: the heartbeat with every new field; with
the copy fields but without `app_windows` (slice 1b); without any new
field but with a one-line `copy_fields_dropped` marker; without any new
field at all, which is today's heartbeat byte for byte. So slice 1b's traffic
windows can never push out slice 1's copy evidence (R3: Astra P2-6). This
is the only place the bound is enforced.

A hub whose heartbeat dropped the copy fields reads as incomplete (§3.3:
nothing changes), and the rule page names it as over the size bound by
its marker, apart from a hub on an older release (Fable R3 P3). The last
tier has no marker: a hub on this release or later that lists copies
with no sample time is named as over the bound too (Fable branch R1
P3-1), as it writes the sample time whenever it lists copies.

## 4. Errors, per box (slice 1b)

### 4.1 Counting where the app is served

Each edge counts, per app, in fixed 5-minute windows aligned to UTC, in
memory: `requests` and `s5xx` (final status 500 to 599). They are counted
at the point the edge already counts its per-app minute summaries:
`observeRecords` in `internal/edge/reqrecords.go`, which runs from the
defer of the box whose route row served the visitor. The counter sits
above that function's `ref == nil` and demo returns, so it counts whether
or not request records are on, and it takes the status the function
already settles (a hijacked upgrade is no 2xx there; a 103 is never the
final status it reads). A request relayed over the tunnel to a copy is
counted by the hub that relayed it, never by the copy's box
(`fromTunnel`).

This counts each request the box served once, for the app whose route
row served it. Nothing needs to be attributed across boxes.

**Blind spots**, stated here and on the rule's console page in the words
copy review approves:
1. **Low-traffic apps spread across boxes.** Each box is judged on its
   own requests, and needs at least 50 in 10 minutes. An app serving 30
   requests on each of three boxes is never judged.
2. **Errors a sending edge makes itself.** When a box forwards a request
   for an app it does not serve (backhaul, a region HA front forward)
   and the hop fails, the 502 or 503 it answers is counted nowhere. Far
   asset hits served from another box's cache are not counted either.

### 4.2 Carrying (heartbeat)

A new additive field on `BoxMetrics`, `app_windows`: the last 3 completed
windows, each `{start, complete, truncated, apps}`:
- `apps` lists `[account, app, requests, s5xx]` for each app with
  requests, most 5xx first, then most requests, at most 300;
- `complete` is false for a window the counting process did not see from
  its start;
- `truncated` counts the apps left out.

A window with no requests is listed with `apps` empty. The size rule is
§3.4's.

### 4.3 Judging, per box

A box's complete windows are the whole truth about what that box served,
so no other box's report can change its share: there is no fleet
denominator to establish.

1. **Ingest, idempotent.** On each heartbeat pass, each fresh root
   heartbeat's windows are checked and written to
   `alert_app_windows (box, window_start, account, app, requests, s5xx)`
   and `alert_app_coverage (box, window_start, complete, truncated)`,
   unique on their keys. The first write of a key wins; a repeat (the
   same window in the next two heartbeats, or a cached body) changes
   nothing. A window is dropped, and counted in the job status, unless
   its start is aligned to 5 minutes, it ended before the heartbeat's
   `GeneratedAt`, it is less than 2 hours old, and `0 <= s5xx <=
   requests <= 10^9` (R2: Astra P2-5).
2. **Interval.** Two adjacent windows of one box, both with coverage
   `complete`. An app absent from a window counts as zero requests only
   when that window's `truncated` is 0; otherwise the interval is not
   judged for it.
3. **Judgement, once.** An interval is judged in the first pass that
   finds both windows, and marked judged. For each scope where the rule
   is on for the app (§5.1), with that scope's threshold at that moment,
   an interval with at least 50 requests and a 5xx share at or above the
   threshold writes `alert_app_crossings (scope, rule, account, app, box,
   interval_end)`. Ingest and judgement share one transaction. A later
   repeat cannot re-judge it, so a threshold change applies to intervals
   judged after it.
4. **Signal, every pass.** Each app is its own incident,
   `app_errors@<account>/<app>`, with boxes as members (§3.2's shape). The
   signal builder walks both the crossings and the incidents' open
   members. A box fires while it has a crossing for the app whose
   `interval_end` is within the last hour. An open member with none gets
   an **expired** signal: it leaves, and an incident whose last member
   leaves that way closes with the new close reason `expired`, worded
   "no further reports" (parent §6.8). Expiry is not held by the flap
   rule. A crossing established later opens a new incident (R2: Astra
   P2-2).
5. **App lifetime.** The app removal path (purge and unlink) deletes the
   app's windows, crossings and per-app settings, and ingest drops a
   window that starts before the app's record was made, so an app made
   again under the same name inherits nothing (R2: Astra P2-4).

Retention: windows, coverage, judged marks and crossings are kept 2
hours. A failed commit is retried from the next heartbeat read while the
window is still in the box's ring (15 minutes); past that the interval
is never judged. Missing data can only miss a crossing.

A root box on an older release writes no `app_windows`: it judges
nothing and affects no other box. The rule page names such boxes.

### 4.4 Settled now, and open for slice 1b's spec pass

Settled by ruling R3-4: demo traffic is not counted (the counter sits
below `observeRecords`' demo return, `edge/analytics.go`
`demoUnrecorded`), and ingest drops any row whose app has no live record
at ingest, counting it in the job status.

Open, for slice 1b's own spec pass before its plan (ruling R3-3), with
the round-3 findings that raised them:
- the counting point: count once at the serving route's final answer,
  including its early local refusals (pending edge-rules 503s,
  private-path 404s), and not for the observer's other callers
  (far-edge guard matches) (Astra R3 P1-3; Fable R3 P3);
- durable expiry deadlines across a console restart (Astra R3 P2-1);
- one immutable claim per box window (Astra R3 P2-4);
- the app lifetime for judged intervals, snoozes and tokens, and rename
  or move (Astra R3 P2-3);
- the slice 3 memory arm's sustained measurement (Astra R3 P2-5).
- per-app settings when an app moves account (`MoveApp`), for both
  rules (Fable plan R3 P3).

## 5. Thresholds

**Model.** A rule has a default threshold. A setting can override it for
one app, or switch the rule off for one app. Stored in one new table:

```
alert_app_rules (scope, account, app, rule, enabled, threshold,
                 PRIMARY KEY (scope, account, app, rule))
```

No row: the rule's scope-wide setting applies (`alert_rules`, which
already holds `enabled` and `threshold` per scope and rule). A row with
`threshold` NULL keeps the scope-wide threshold and only sets `enabled`.
Rows are deleted on the app removal path (§4.3 step 5).

| Rule | Threshold | Default | Allowed | Fixed |
|---|---|---|---|---|
| Copy unhealthy | minutes not running | 5 | 3 to 60, whole numbers | |
| Errors | 5xx share of one box's requests, % | 5 | 1 to 50, whole numbers | at least 50 requests on the box in the 10 minutes |
| App is down (slice 3) | none | | | at least 5 requests in 5 min, all failed |
| Slow (slice 3) | p95 seconds | 3 | 0.5 to 30, in tenths | at least 50 requests in the 10 minutes |
| Too busy (slice 3) | refused share, % | 2 | 1 to 50, whole numbers | refusal arm: at least 50 requests in the 10 minutes; memory arm: 90% of the limit with at least 1 request in the 10 minutes |

The minimum request counts are not settable: they keep a low-traffic app
from firing on two bad requests (parent §6.6). Slow's histogram has a
bucket bound at every allowed threshold step, and the form and the
server accept a decimal where a rule takes one (today's rule form parses
whole numbers, `alertpages.go`).

Values outside the range are refused with the range named, never
clamped. A change applies from the next judgement; nothing already
judged moves.

### 5.1 Off, before the step

Today an off rule still opens incidents and only its messages are
skipped (`alertEmitRows`), and no `alert_rules` row means on. App rules
instead resolve **one effective setting per member** (the per-app row,
else the scope's row, else the rule's default) and apply it where
signals are made, in one admission check:
- `copy_unhealthy` and `app_errors` default to off in the fleet scope;
- a per-app row with `enabled` on switches that app on even while the
  scope's rule row is off;
- no health signal is made for a copy whose app is off, or no longer
  exists (purged, unlinked or trashed);
- a member whose app is off or gone gets a **gone** signal at the next
  pass, explicitly. Its removal is administrative: it bypasses the flap
  hold, and the incident's clear follows the ordinary rule (sent if a
  fire was queued);
- switching the whole rule off does the same for every member.

**A switch-off takes effect from the next pass** (ruling P2-C,
8a3d302, 2026-12-07, superseding Astra spec R3 P2-2): from then on
nothing new is said about the app. A message already queued goes out as
written, as every other alert does today; the drain does not filter
queued messages by which apps are still on.

### 5.2 Engine changes this needs

- `alertConsoleRules`, levels, threshold bounds, the Rules page and its
  save door look rules up by kind (`alertRuleKind`), so
  `copy_unhealthy@<box>` is a console rule and is covered (today they key
  on the full rule name);
- `copySignal` (§3.3), with `alert_copy_listings`, and `keepMissing` for
  every `copy_unhealthy@` rule, so `withGone` never removes a copy member:
  only `copySignal`'s gone does;
- a display mapping for members, so messages and pages show
  `<account>/<app> (<host>)` and not the internal key;
- one admission check (effective setting and live app) before any copy
  signal, and the administrative gone that bypasses the flap hold
  (§5.1);
- **slice 1b:** the `expired` close reason and signal, and the expiry walk
  over open members (§4.3 step 4);
- **slice 2:** settings, connectors and gone handling for account scopes
  (`withGone` and the step read the fleet scope only today), and each
  connector's message lists only the members its subscription selects,
  chosen before the message is formatted.

## 6. An app with no traffic

- **Errors, Slow, Too busy, Down** need a minimum of requests (§5), so an
  app with none raises nothing. Too busy's memory arm needs at least one
  request in the 10 minutes, so an idle app near its memory limit is not
  "too busy". An open Errors incident closes an hour after its last
  crossing ("no further reports"), whether the app went quiet or got
  better.
- **Copy unhealthy** does not depend on traffic. Replicated instances are
  always on (stateless replicas spec: more than one copy requires an
  always-on release), and the hub probes them with or without visitors.
- A hibernating app is never "down" (parent §7.3), and has no copies above
  one to judge.

## 7. Audiences and slices

The parent spec sends app alerts to the app's account (§5.2). #1790's
asker runs its own deployment and operates the apps on it, so it needs
them first in the operators' scope. My call: both, in that order.

**Fleet scope (operators).** `copy_unhealthy` and `app_errors` are fleet
rules over every app on the deployment, delivered through the fleet
connectors. Unlike every other fleet rule they **start off** (§5.1),
because on a deployment hosting other people's apps an operator does not
want every tenant's 500s (parent §6, noise). An operator switches each
on, sets its fleet-wide threshold, and adds per-app overrides or per-app
off on `/fleet/alerts`.

**Account scope (owners).** The parent spec's §5.2 and §7.3 as written,
with §5's per-app thresholds: account connectors, an Alerts tab on the
account and on each app. Both scopes judge the same readings and
windows; each has its own settings, crossings, incidents and
connectors.

**Slices** (each merges on its own; the plan details them):
1. **Copy unhealthy for operators.** The hub's three fields, the
   readability rule (§3.4), `copySignal` and `alert_copy_listings`,
   per-subject incidents, the rule and its per-app settings on
   `/fleet/alerts`, messages.
1b. **Errors per box for operators.** The served-point counter,
   `app_windows`, the console tables, judgement, expiry, the rule with
   its blind spots on the page.
2. **Account and app Alerts tabs.** Account connectors (the Plan 1 kinds
   and §5.3 guards at account scope), owners' switches and thresholds per
   app for both rules, member self-serve email, emits for account scopes
   (§5.2's slice 2 items). New apps start with Errors on, to the owner's
   email.
3. **Down, Too busy, Slow**, per box on the same windows: failed proxies
   and wakes, enforced-only refusals, the timing histogram (parent
   §10.2). Too busy's memory arm is judged on the box that runs the app,
   from that box's own memory samples, so it is available only where that
   box's heartbeat is read (root boxes); for an app served from a managed
   fleet the page says the memory arm is unavailable (R2: Astra P2-6).
   New apps also start with Down on from here.

## 8. Words people see

Every string (rule names, rule page lines including §4.1's blind spots
and the "needs a newer release" notes, messages, email) goes through copy
review before it is written into a file. Messages keep the parent spec's
three parts: what is wrong, how long, what to do (§6.5).

## 9. Request budget

- **New bucket objects: none. New requests: none.** Both rules ride the
  5-minute root heartbeats (`status/boxes/`), which boxes already write
  and the engine already lists and reads conditionally every fifth pass
  (parent §9). Managed-fleet heartbeats are not read for these rules.
- **Heartbeat size:** bounded by §3.4. The plan states the measured size
  of the largest live hub heartbeat today and the worst case of each
  slice's fields.
- **console.db writes:** a heartbeat pass now writes coverage rows and
  copy listings, about one row per box per window and one per copy every
  5 minutes, replicated like every console.db write. An idle deployment's
  pass writes these rows where today it writes none.
- The parent spec's `metrics/boxes/<box>/apps-window.json` object
  (§7.2, §9) is dropped: 288 PUTs and 288 GETs per box a day.
- The store-call count test for an idle engine pass (parent §13) covers a
  pass that ingests, judges and runs `copySignal`, with a managed fleet
  present that has no mail-switched app: no call beyond today's.

## 10. Testing

- `copySignal`, as a randomized simulation through the engine step
  (§3.3), checking the invariant against ground truth, plus named cases:
  a restart inside N; a swap inside N; a permanent disconnect across two
  heartbeats; a copy cycling `failed`, `down`, `unknown` faster than N; a
  hub restart while a member is open; a wall-clock step on the hub
  during a short restart; a heartbeat written before the prober's first
  sync and one written while it stops; two root boxes reporting one copy
  (never judged, named on the page); two instances' copies on one box;
  the same box name in two fleets; a non-hub's empty complete snapshot;
  a console restart; a dead box with many apps' copies (one incident).
- Settings: a per-app on under a scope off fires; switching off closes
  at the next pass despite a flap hold; a purged app's copy never rejoins.
- Readability: a base heartbeat of 800 KiB, and one just under 1 MiB with
  many copies, are written exactly as today; a heartbeat that fits with
  the copy fields but not with `app_windows` keeps the copy fields.
- Errors, as a randomized simulation over box windows with repeats, late
  and cached reads, restarts, truncation and failed commits: every
  crossing matches the simulated box's true share; nothing is counted
  twice; nothing closes before an hour after the last crossing's
  interval; expiry fires across a console restart; two scopes with
  different thresholds get their own crossings; a re-made app inherits
  nothing.
- Counting: a request relayed to a copy is counted once, on the hub; an
  upgrade and a 103 before a 503 are counted as the served point settles
  them; the counter runs with records off.
- Thresholds: an out-of-range value is refused with its range; a decimal
  is accepted where the rule takes one.

## 11. Round history

- **Round 1** (rev 1, 3bc2a7f05): Astra NOT READY, 9 P1 and 5 P2; Fable
  READY AFTER FIXES, 8 P2. Findings: `docs/superpowers/reviews/CODEX-FINDINGS-app-alerts-addendum-R1.md`,
  `FABLE-FINDINGS-app-alerts-addendum-R1.md`.
- **Round 2** (rev 2, c8c7cdd6b): Astra NOT READY, 5 P1 and 6 P2; Fable
  READY AFTER FIXES, 5 P2. Findings: `CODEX-FINDINGS-app-alerts-addendum-R2.md`,
  `FABLE-FINDINGS-app-alerts-addendum-R2.md`. Astra's P1s repeated four
  round-1 families, so stopping rule 2 applied (discussion #1790).
- **Scope cut** (8a3d302, coordinator, 2026-12-07, option (a); Paul told
  and may override): slice 1 is Copy unhealthy alone, each invariant
  stated once and enforced in one place; Errors comes back as slice 1b,
  judged per box where the app is served, with its blind spots stated in
  the spec and the console text. The families and how rev 3 ends them:
  - Errors denominator: refused up front. No fleet sum (§4.3).
  - Ingress attribution: refused up front. Counted where served, the two
    blind spots stated (§4.1).
  - Copy evidence: one invariant, one function, a simulation (§3.3).
  - Heartbeat readability: one invariant, one place (§3.4).
  Round 2's P2s are taken where they still apply (marked "R2"); the
  ingress-only ones lapse with the cut. P3s are taken or folded.
- **Round 3** (rev 3, fc99cd4c3), the last: Astra NOT READY, 3 P1 and 6
  P2, three separate causes; Fable READY AFTER FIXES, 4 P2. Findings:
  `CODEX-FINDINGS-app-alerts-addendum-R3.md`,
  `FABLE-FINDINGS-app-alerts-addendum-R3.md`. Work stopped and went to
  8a3d302, who ruled (2026-12-07, discussion #1790):
  - **R3-1** refuse up front: a copy is judged only while exactly one
    fresh root heartbeat reports it; copies seen by more than one hub are
    named on the rule page (§3.3 rule 0).
  - **R3-2** the hub sends a monotonic duration taken under the prober
    lock; wall times are for display only (§3.1).
  - **R3-3** slice 1b's counting point goes to 1b's own spec pass (§4.4).
  - **R3-4** Fable's P2s as proposed: an unsynced or stopping prober's
    table is incomplete, so it closes nothing (§3.1); demo traffic is
    not counted and a removed app's late windows are dropped (§4.4); one
    incident per box (§3.2).
  The remaining P2s are taken (§3.4 tiers, §5.1 one effective setting)
  or listed for slice 1b (§4.4). P3s are taken in §3.1 to §3.4.
- **Plan review ruling P2-C** (8a3d302, 2026-12-07, after plan round 2
  hit stopping rule 2): a switch-off takes effect from the next pass and
  queued messages go out as written (§5.1). Rulings P2-A and P2-B (one
  reporter builder, one admission check) are plan mechanics and live in
  the plan.
- **Rev 4** records the rulings. No further spec round: the plan for
  slice 1 goes to its own review (three rounds at most).
