# Remote instance metrics: samples tagged with their tenant

Branch `remote-instance-metrics`, 2026-10-26. Box and console change: the
console part does nothing until boxes run a release that tags samples.

Fault family: **tenant identity of samples**. Every finding against this
note or its branch names that family when it is about whose process a
sample measured.

## The problem

Main 93425891 (console-remote-instances) cut CPU and memory for instances
on other boxes. The console joined box metrics samples to a row by unit
name, and a unit name is the hostname (`carlos-exec@<host>`,
`carlos-app@<host>.service`). Hostnames change hands, so a predecessor's
samples, or a successor's, could reach the wrong account. Six Astra rounds
bounded the join by time and by box and each round found the next
interleaving; round 6 found a predecessor's sample taken after the new
record was created but before the box had reconciled. So an app whose
instances all run on another box shows RESOURCES "no data right now".

The agreed fix: the box says whose process each sample measured, and the
console shows a sample on a remote row only when that matches the record
it is showing.

## Which identity

What main has:

- A record carries `account`, `app`, `created_at` and, under the lifetimes
  cutover, `incarnation` (`provision.Record`). The incarnation is the
  hostname's lifetime counter from `control/host-incarnations/<host>.json`.
  It is 0 on every record on a deployment that has not run the cutover.
- A registry row carries `Account`, `App` and its own `Incarnation`. The
  row's incarnation is not a process identity: when the same account and
  app recreate a hostname, reconcile installs the new lifetime on the
  existing row in place (`installRowLifetime`, `ownsRowLifetime`), while
  the old process may still be running.
- A hostname moves to another tenant on a box only by its row being
  deleted and a new row minted (`TestCrossOwnerRecreationWithdrawsThePredecessorRow`),
  or by a full-row `Upsert` that names another account or app.

So the identity is the **tenant: account and app**. It changes every time a
hostname changes hands, on every deployment, cut over or not. Account sqids
are never reused (accounts are never deleted). The incarnation adds nothing
across tenants and would blank readings for a running process whenever a
lifetime is installed in place, so it is not part of the tag.

A hostname recreated by the same account and app is the same tenant's data.
The console keeps today's lower bound for it: no sample older than the
record's `created_at` is shown.

## The box: tag only what the agent started for that tenant

The tag lives on each unit's reading, additive and omitted when unset:

```go
type Owner struct {
	Account string `json:"account"`
	App     string `json:"app"`
}
// metrics.UnitSample gains:
Owner *Owner `json:"owner,omitempty"`
```

**Invariant.** The box tags `carlos-exec@<host>` with tenant T only when
everything that reading measured was T's: every process that can be in
the cgroup during the reading, and everything the cgroup's counters and
charged memory carry over from before it. The per-host cgroup outlives
its processes for the agent's whole life (`Manager.hostDir`: only
generation and seed children are removed, and a killed cgroup is
remade before its next spawn), so its CPU counter and the
page cache charged to it can carry an earlier occupant's use. The rule is
therefore about the cgroup, not the current process: **in this agent's
life, the host's cgroup has only ever held tenant T**. It is enforced in
one place, `metricsOwners` and the sampler's tick
(`internal/host/metrics_loop.go`), from `metrics.Vouched`,
`metrics.TagUnits` and `metrics.CarryTags`.

Where the cgroup's contents come from, and how each is covered:

1. **This agent's activator.** Every spawn into `carlos-exec@<host>` is an
   activator entry's (instance, legacy sidecar, seed, generations). A
   `carlos run` command runs in its own systemd unit, not in this cgroup.
   Every entry enters `a.entries` through one helper, `putEntryLocked`,
   which records the tenant its route names (a guard test parses the
   package and fails on any other insertion). A host whose entries have
   named two tenants is **mixed** and never vouched again in this agent's
   life. A wake re-reads the row before it spawns and refuses one that now
   names another account or app (`wakeRouteChanged`), so an entry's
   processes are its route's tenant's; an entry inserted for a stale row
   whose wake is refused still marks the host, which errs toward vouching
   less. An entry whose route later names another tenant in place marks
   the host mixed too. A new method, `activator.Service.Tenancies()`,
   returns the tenant of each live entry on an unmixed host and a number
   that is new for every new entry.
2. **A previous agent.** In ordinary mode the agent's shutdown stops every
   child, and a restart kills the delegated subtree. The cgroup setup
   removes the per-host directories left behind (with their charges); one
   it cannot remove may still hold a process or a child, so that host is
   recorded as a leftover (`Manager.Leftover`) and never tagged in this
   agent's life. A setup that could not list the root at all swept
   nothing, so every host is a leftover for this agent's life (branch
   review round 1).
3. **Claim mode** retains processes and cgroups across restarts
   (`SetupRetaining`). `Tenancies` returns nothing in claim mode, and a
   retaining setup reports every host as a leftover, so nothing is tagged
   there.

The tick:

```
before := owners()      // activator tenancies joined to registry rows
units  := read cgroups  // as today
after  := owners()
tag unit u with T  iff  before[u] and after[u] both exist and are equal
                        (same tenant, same entry number)          TagUnits
untag u            iff  the previous tick read u and did not
                        tag it T                                  CarryTags
```

`owners()` maps `cgroup.ExecName(host)` to the tenant only when the
activator vouches for the host, the registry row names the same non-empty
account and app, and the host is not a leftover. The read after the
cgroup read catches a host that became mixed, or got a new entry, during
the reading. The CPU fraction is a delta from the previous tick's counter
of the same cgroup, so the previous tick must also have tagged the unit
for T, or not read it at all (then there is no previous counter and no
delta). The row check keeps a stopping entry from being vouched once its
host's row names someone else.

Consequence: a hostname that changes tenant on a box shows no remote
readings for the new tenant until that box's agent restarts (a release
roll restarts it). The console's local rows are unaffected.

Not tagged at all: `carlos-app@<host>.service` units (systemd runs them,
and they can outlive the agent), nested (isolated exec) instances and
`carlos run` units, stamped units, platform units, instances that never
sleep, and anything on a box without a delegated subtree. Those remote
rows keep showing no readings.

## The console: show a remote sample only with its tenant's tag

One place: `ownerAppMetricsFrom` (`internal/console/metricsview.go`).
Callers pass, for each remote row, the tenant the record names
(`metrics.Owner{rec.Account, rec.App}`) and the record's `created_at`.
For such a host:

- a box's reading counts only when the unit's **latest** sample carries
  that tenant and is no older than `created_at`;
- its graphs are drawn only from samples that carry that tenant and are no
  older than `created_at` (the memory graph scaled to the peak of those);
- no tag, another tenant's tag, or no `created_at` means nothing from that
  box. When two boxes qualify (a move in flight), the fresher wins.

The sweep keeps each unit's tag per sample (an index into a small
per-box table), beside the CPU and memory series it already keeps.

Callers:

- `appResourceMetrics` (Overview, Running tab, instance page) stops
  skipping remote rows and passes the record's tenant and `created_at`.
  Remote rows carry them from `remoteRoute`.
- `instanceHealth` (`carlos instances list`): a remote record with an
  accepted rollout entry reads Running when the entry says awake **or** it
  has a tagged reading, the same rule the Running tab applies. Unknown,
  transient and held-down records are unchanged.

Local rows keep today's behaviour exactly: the tag is ignored for them, and
their history is bounded by the record's `created_at` as now.

## Mixed fleet

- **Old box, new console:** samples carry no tag, so remote rows show no
  readings, as on main today. Local rows are unaffected.
- **New box, old console:** the field is additive and ignored.
- Day rollups are unchanged and carry no tag; the owner views read raw
  chunks only.

## Request budget

Boxes: no new request. They write the same chunk keys on the same
five-minute flush; bodies grow by about 40 bytes per tagged unit per
sample, about 2.4 KB per awake instance-hour in the raw chunk. Steady
state, nothing changing: 0 new requests per box per day.

Console: no new kind of read and no new loop. The sweep's cost per run is
unchanged (a LIST of `metrics/boxes/`, 48 hourly GETs per box, a LIST
and the GETs of `alerts/boxes/`), and it still runs only when a page asks
and its 60-second cache is stale, shared by every page and account. What
changes is who can ask: an app whose instances all live on other boxes
used to skip the sweep (`ownerAppMetricsFrom` returns before
`LoadMetrics` with no hosts), and now its views read it like any app
with a local instance. On a quiet console, one such view can start a
sweep that would not otherwise have run; every view within the cache's
minute pays nothing. Idle, with nobody browsing: 0 requests.
`TestRemoteMetricsRequestBudget` pins it (Astra round 2, P2).

## Tests

Production-wired where the code allows:

- **activator:** `Tenancies` over real wakes with the package's test
  backend: an awake entry is vouched; a new wake gets a new number; a host
  woken for one tenant and then another is never vouched again, nor is
  one whose wake for another tenant was refused; a route changed in place
  marks its host; claim mode returns nothing; every insertion into
  `a.entries` goes through `putEntryLocked` (a parse of the package).
- **cgroup:** a per-host dir setup could not remove is a leftover.
- **host:** the sampler's tick and flush over a real registry and a
  tenancy source: an agreeing row tags; a disagreeing or missing row does
  not; an entry replaced between the two reads does not; a leftover host
  does not; a unit-backed tenant never is; the flushed chunk carries the
  tag; a delta whose previous counter was another tenant's is untagged
  (round 1's scenario, two ticks).
- **console, two boxes** (the `remoteinstances_test.go` fixture: real
  create door, real reconcile on each box, real reports). Box B's chunk is
  built by the box's own tagging code over B's real registry and written
  with `metrics.WriteRaw`:
  - reused hostname: another account held the hostname on B; its samples,
    including ones timestamped after the new record's creation, are tagged
    with it and never show on the new owner's pages, graphs or
    `instances list`;
  - successor: the old owner's view never shows samples tagged with the
    account that holds the hostname now;
  - untagged samples never show on a remote row
    (`TestRemoteRowsNeverCarrySamples`, kept);
  - another account's samples of the same hostname on another box never
    show;
  - the owner's own tagged samples show: reading, graphs, Running, the
    Overview's Resources tile.
- **Mutations** on the console filter (accept untagged, check only the
  account, test any sample's tag instead of the latest, graph without the
  per-sample check, drop the `created_at` bound) and on the box rule (one
  read instead of two, skip the row check, vouch a leftover, vouch a mixed
  host, skip `CarryTags`).

## Not in this change

- Same-owner recreation: a sample of the earlier instance taken after the
  new record's `created_at` can show on the new record. Same account and
  app, so not a tenant leak.
- Readings for unit-backed, stamped and never-sleeping instances on other
  boxes, and for a hostname that changed tenant on its box until that
  box's agent restarts.
- Local rows could adopt the tag once every box writes it; that would
  close round 6's interleaving for the console's own box too. Follow-up.

## Review rounds

Round 1 (Astra, 98caa5f4): NOT READY, one P1 in the fault family.

- P1: the CPU fraction is a delta from the previous tick's counter, read
  by unit name; a successor's fresh cgroup whose counter exceeded the
  predecessor's would be tagged with a delta that includes the
  predecessor's. Fixed by `CarryTags` (the previous tick must have tagged
  the unit for the same tenant). Looking at the same cause found a wider
  one: the per-host cgroup itself outlives its processes, so counters and
  charged memory can carry an earlier tenant's use without any two-tick
  race. Round 2's rule is therefore about the cgroup's whole history in
  this agent's life (a host is vouched only if it has only ever had one
  tenant), which also replaced round 1's per-process checks (unproven
  wakes, stray sidecars, incomplete stops): with one tenant ever, those
  leftovers are the same tenant's.

Round 2 (Astra, 0a90c4c3): READY AFTER FIXES. Round 1's P1 resolved.
One P2 (request-budget accounting): remote-only views can now start the
existing sweep. Fixed above, with `TestRemoteMetricsRequestBudget`. The
note's review stops here (AGENTS.md stopping rule 1).

## Branch review rounds

Round 1 (Astra, e1233c74): NOT READY, one P1 in the fault family.

- P1: `sweepStale` returned quietly when it could not list the delegated
  root, so `Leftover` reported every host clean and a reused host's
  retained charges could be tagged with its new tenant. Fixed as a gate
  up front: a setup that cannot list the root, or a retaining one, makes
  every host a leftover for the agent's life
  (`TestLeftoverAfterAnUnreadableSweep`; three mutants killed).
- Census: Astra approved all fourteen changed units and five envelopes,
  and found the four decision rows' bases accurate.

Round 2 (Astra, 88782257): READY. Round 1's P1 resolved; census
verdicts for `Manager.sweepStale`, `setupAt` and `internal/cgroup`
approved. One P3 (a stale test comment), fixed. The branch review stops
here (AGENTS.md stopping rule 1).

Merge of origin/main (C2 census re-base, label-case-running-tile): the
console left the census's scope, and under C2 `census-propose` writes the
four new units itself, so the hand-written decisions overlay was dropped
and the overlay re-proposed. Main's `TestRunningTileCountsInstancesOnOtherBoxes`
asserted the Resources tile's "no data right now" for an app whose
instances are all on other boxes, because remote readings were cut; with
untagged samples it now reads the existing "no recent data" (the sweep
was read and nothing in it is this tenant's), and the test says so.
`ResourcesUnavailable` means a failed sweep or no instance at all.

## Follow-up: nested instances (branch remote-metrics-nested)

The release agent found that 4dc5902d gave no readings to nested
(isolated exec) instances, and a box running only nested instances
(every instance on it) showed only its platform services in its chunks.

**Root cause.** The sampler read `carlos-*.service` cgroups directly under
`system.slice` and `carlos.slice`, plus the children of `system-*.slice`.
A nested host's units (`carlos-instance@`, `-gen@`, `-sidecar@`, `-seed@`,
`-cmd@`, the rootfs templates) run two slices deeper, at
`carlos.slice/carlos-instances.slice/carlos-instances-<id>.slice/<unit>`
(`instancectl.SliceName`). Nothing read there, so nested instances had no
readings on any box, the console's own box (local rows) included.

**Now.** Each tick reads, for every host the registry has a route for,
the unit cgroups in its nested slice (`nestedUnitReadings`), sums them
(a field only when every unit has it; peaks are not summed) and
publishes the sum as `carlos-exec@<host>`, the name a flat host reports
under, so the console's per-host match and tenant filter need no change.
A host read in both layouts in one tick (a layout change in flight) has
no reading that tick. The reading names the cgroups it summed (unit and cgroup id), and
the sampler takes no CPU delta between two readings of different sets: a
unit that went or came makes the difference of two sums wrong. Unit
cgroups, never the slice: systemd makes a unit's cgroup new
at each start, while the slice keeps the charges of units that stopped,
an earlier tenant's included.

Tags follow the rule above unchanged: the activator's entries
(`putEntryLocked`, `Tenancies`: one tenant ever for the host in this
agent's life), the registry row agreeing, the reads before and after the
cgroup read, and the previous tick (`CarryTags`). The nested layout's
leftover is per unit: before the activator can start anything, the agent
records the cgroup ids (inodes, never reused while the box is up) of
every unit then in the layout (`snapshotNestedUnits`). Nested units are
`BindsTo=carlos-edge.service`, so a previous agent's units stop with it,
but a stop can still be in flight; a reading that includes one of those
units, or a unit whose id cannot be read, or any reading after a layout
that could not be listed, is never vouched. Once that unit goes, the
first reading is still untagged (its CPU delta starts from the leftover's
counter) and the next is tagged.

**Request budget.** No new request: the same chunk, one more entry per
nested instance. On the box, two more registry listings and one directory
listing per route host per minute, all local.

**Tests.** `internal/host/metrics_nested_test.go`: a real activator waking
and stopping through a stand-in backend, a real registry, the nested
cgroup tree laid out as systemd does, the sampler's tick and flush: a
nested instance is sampled, summed and tagged; a reused hostname under the
nested layout is never tagged; an agent restart with a unit still there
is untagged until it goes; an unlistable layout vouches nothing.
`TestRootRunnerNestedUnitsAreSampled` (root runner, real systemd units in
the real slice tree via systemd-run): readings have CPU and memory, a unit
the snapshot held is a leftover, and the same unit started again is a new
id. Passed in run 20261026T194200-02064e. Mutations: 8, all killed.

**Still not sampled.** Unit-backed `carlos-app@` tenants (systemd starts
them, including by socket activation, and they can outlive the agent) and
instances that never sleep (no activator entry vouches for them).

### Nested branch review rounds

Round 1 (Astra, 139e04ca): NOT READY.

- P1 (platform-specific test expectations, not the tenant family): the
  nested tests needed Linux cgroup ids and would fail on a Mac. They are
  now `metrics_nested_linux_test.go`; the pure sum test stays everywhere.
- P2 (CPU counter continuity): a CPU delta between two sums over
  different unit sets was wrong (a command unit that went made the run
  unit's 50% read 17%). Fixed: readings name their cgroups and no delta is
  taken across a change (`TestNestedCPUDeltaOverTheSameUnits`, exact
  values; mutant killed).
- Census: the reviewer approved all six units and the `internal/host`
  envelope.

Round 2 (Astra, 67934c7d): READY AFTER FIXES. Round 1's P1 resolved; its
P2 partly: summing a host's flat and nested readings during a layout
overlap still mixed cgroup sets. That is the second round in the CPU
continuity family, so under stopping rule 2 the overlap summing was cut
rather than patched again: a host read in both layouts in one tick has no
reading that tick (`TestMergeNestedCutsAnOverlap`). Census: the changed
units and envelope approved. The branch review stops here.

## Follow-up: tags in the hourly rollups (branch rollup-tenant-tags)

Usage attribution (#390, 70930b64) counts a reading for an account by
the box's tag (live readings) or by a host in that account's namespace.
The statements read hourly rollups, which carried no tag, so instances
on custom domains counted against no account.

Each rolled-up hour now carries, per unit, `owned`: one entry per tenant
the box tagged any of that unit's samples with, holding the same `cpu`
and `mem_bytes` aggregates over exactly those samples
(`metrics.HourAgg.Owned`, `rollupOwned`). Untagged samples join no
owner and stay only in the whole-unit aggregate. The tag rule is the
sample's, unchanged: the rollup only groups what the box already
vouched, sample by sample. Additive and omitted when empty.

The usage sweep (`sweepUsage`, so the statements) charges a unit whose
hostname names its account, or a platform unit, as before. A unit no
hostname attributes is charged to each owner for its owned aggregate
only (through the same `attribute` rule as a live tagged reading), and
the rest of its hour is counted against no account and logged.

No new request: the same day objects, a little larger. Old boxes'
rollups have no `owned`; their custom-domain hours count nowhere, as
now. Rides the next box release.

Tests (`internal/console/usageattrib_tags_test.go`, samples tagged by the
box's rule over box B's real registry, rolled up and stored by the box's
own functions, the real sweep and statements pass): a custom-domain
instance on box B counted for its owner for exactly its tagged samples
(whole, part and untagged hours); a reused custom hostname charged to
the predecessor for the hours its tag is on and never to the new owner,
and to no one while B's row and activator disagree. `TestRollupHourOwned`
in `internal/metrics`. Mutations: 6, all killed.

Review (Astra, billing, 5fe6b58b): READY AFTER FIXES. One P2: the
uncounted remainder subtracted CPU-else-memory counts, so a tagged
memory-only sample could cancel an untagged CPU one in the log. Fixed:
`unchargedSamples` subtracts CPU and memory counts separately and then
applies the CPU-else-memory rule. Census: `internal/metrics` envelope
approved. The review stops here.
