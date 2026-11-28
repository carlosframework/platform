# S3 polling, part 3: the GETs that came back

Amadan discussion: carlos/platform #336. Branch `s3-polling-3`.
Status: rev 5, 2026-11-27, APPROVED by Paul for planning ("OK, go ahead.
We just want to make sure that it's optimised!"); built on s3-polling-3,
Tasks 1-7 complete. Rev 5 cuts S1 (the slot
cache) to its own spec after three Astra rounds and a Fable 5.2 second
opinion (§3.1); this spec is now S2-S4. Earlier revisions answered the
builder check (**(builder N)**) and Astra rounds 1-3
(`CODEX-FINDINGS-S3-POLLING-3-R1..R3.md`, **(codex N)**, **(codex R2-N)**,
**(codex R3-N)**). Builds on the change index
(`docs/superpowers/specs/2026-10-21-s3-change-index-design.md`, live on
carloku.com since 2026-10-22) and reuses part 2's relay work
(`docs/superpowers/specs/2026-10-25-s3-polling-2-design.md`, branch
`s3-polling-336-2`, never merged). Terms as there: scope, generation,
`RecordView`, snapshot, backstop.

## 0. Evidence

On 2026-10-23 the change index took carloku.com's S3 bill from ~$16 to ~$5
a day. By 2026-11-26 it was back to $19.29. The parts:

| Part (2026-11-26) | Requests or bytes | $/day | Status |
|---|---|---|---|
| Internet egress | 82 GB | 7.42 | Fixed separately: the amadan backup sweep re-uploaded every DB hourly and the offsite mirror re-copied them (amadannet/fleet `backup-gate-ignores-wake-churn`) |
| Tier 1 (LIST, PUT) | 1.13M LIST, 158k PUT | 6.54 | Not attributed yet; a full day of access logs is being collected. Out of scope here |
| **Tier 2 (GET, HEAD)** | **8.67M** | **3.47** | **This spec** |
| Storage | | 1.01 | Mostly amadan backup versions, fixed with egress |

A complete hour of server access logs (2026-11-27 11:00Z, 410k GETs on the
deployment bucket) splits the GETs like this:

| Source | GETs/hour | Share | Cause |
|---|---|---|---|
| `control/host-incarnations/<host>.json` | 211k | 52% | bulk readers judge every record and the judge reads every slot live, uncached (§1.1) |
| per-app state on the console's box (`config.json`, `channels/`, `relay.json`, `restart-*`, `config-gen.json`, `pipeline.json`, `schedules.json` ...) | ~95k | 23% | full passes triggered by the relay reconcile bumping `control/serial` every 5 minutes, changed or not (§1.2) |
| `metrics/boxes/<box>/raw/` and `days/` | 19k | 5% | the console's metrics sweep re-reads 48 hours per box per refresh (§1.3) |
| `control/serial`, `control/changes.json`, certs, edges, accounts and the rest | ~85k | 20% | ordinary polling; not addressed here |

Every one of the six armed boxes reads all 358 slots about 100 times an
hour (37-49k slot GETs per box per hour; the us-ha pair 70k between them).
The cost grows with hosts × boxes × passes, the shape the change index was
built to remove. It came back with self-serve offline moves (953b9fda,
2026-10-25), which put a lifetime judge in front of every record read on
claims-off deployments.

Pass cadence on flagship (12:00Z logs): `control/serial` moved 11 times, 10
of them the relay's 5-minute bump (xx:x4:43, xx:x9:43) and one a real
change; `control/changes.json` moved 41+ times, each starting a scoped pass;
`instancesLoop` adds ~11 Reconciles an hour. The comment in
internal/host/agent.go that the serial moves "about once a minute" no
longer matches flagship **(builder 3)**.

Paul's budget from part 2 (R5) stands: an idle app should cost pennies a
month, ≤1,500 GETs and ≤600 LISTs a day. Today it is ~30,000 GETs.

## 1. Causes

### 1.1 Slot reads (the judge)

`provision.LifetimeJudge.ObserveWith` (internal/provision/lifetime_judge.go)
takes a record (often prefetched from the `RecordView` snapshot) and then
always GETs `control/host-incarnations/<host>.json` live. The slot is the
fence: a record counts only while its slot vouches for it, so a retired or
re-created hostname cannot authorise work with stale bytes. The fence holds
even when the record view is stale, because the slot read is always fresh.
Route retention depends on exactly that: the removal phase keeps a route
while its own record is in the scan's `recs` (internal/provision/reconcile.go,
the `ownKey` case in the removal loop), and only a fresh slot read drops a
retired record from `recs` **(codex 1)**.

Bulk readers (the steady-state cost; full table in the appendix):

- Box: `scanInstanceRecords` (provision/reconcile.go) on every Reconcile
  (full, scoped, backstop, `instancesLoop`); `movesIdle` →
  `ListAllRecordsStrictJudged` (host/movespass.go) on every moves pass;
  steering (host/steering_loop.go, housekeeper, 5 min) **(codex 2)**;
  retention (host/retention.go, housekeeper, 5-6 min); alias
  reconciliation's judged label counts (domains/aliases.go →
  domains/claims.go `ObserveInstance`), per host behind shared labels, on
  full passes and `instancesLoop` **(codex R2-5)**.
- Console: the lifetime migration worker (console/lifetimes_migrate.go),
  which walks every record every 10 minutes even when nothing needs
  migrating **(codex R2-5)**; run sweep (console/runsweep.go, 30 s); seed sweep
  (console/seedsweep.go, 5 min, judges every record even with no snapshots)
  **(codex 2)**; `GET /api/cli/status/instances` via `appNames`
  (console/usageattrib.go), per request **(codex 2)**; fleet inventory
  (console/fleetbox.go), per load. The economics pass, listed here before
  the build, reads no slots (appendix).

Per-event readers (move steps, runs, root, HA wakes, seed callbacks,
console lifetime operations) read fresh and are not a steady-state cost.

Who writes slots: only the console (`lifetimes_create.go` allocation and
retirement, `lifetimes_migrate.go`), all through
`provision.WriteHostIncarnation` (provision/lifetime.go), a plain `Put`.
Record writes are fenced on their own: `updateRecordSeeding` and
`claimRawUpdateRecord` (provision/provision.go) re-observe live at write
time.

### 1.2 The relay's serial bump

`relayPublishAggregate` (internal/console/relayops.go) rewrites
`control/relay.json` (its `WrittenAt` makes every body new) and calls
`release.BumpSerial` on every 5-minute tick. Every box then runs a full pass
over every app. Part 2 §3.1-§3.2 fixed this on `s3-polling-336-2`
(06dd3fb1, f9c1e72d, e3a59e52, 5acbc3f3, plus `release.RetryBackoff`
6b1522ab). The branch stalled in Task 7 and is 279 commits behind main.
06dd3fb1 conflicts in four files, and main has since grown owned
environments: aggregate entries carry `Environment`
(internal/relay/authority.go), and `relayenv.go` publishes inline through the
function 06dd3fb1 replaces **(codex 3)**.

### 1.3 The metrics sweep

`Server.LoadMetrics` (internal/console/metricsview.go) caches for 60 s and
refreshes in the background whenever a page or the status endpoint asks.
Each sweep LISTs all of `metrics/boxes/` flat (`discoverBoxes`) and GETs 48
hourly raw chunks for every box ever seen (`sweepBox`). Most of those hours
have not changed since the last sweep, but they are not immutable: a box's
`metricsFlush` writes buffered samples from earlier hours into their chunks
(internal/host/metrics_loop.go), so an hour can change after it ends, and
for longer after failed flushes **(codex 4, builder minor)**.

## 2. Goals, non-goals, anti-goals

Goals:

- G2. The relay bumps `control/serial` only when the aggregate changed or a
  pass completed a mutation. Other `BumpSerial` callers are out of scope
  (they moved once in the measured hour) **(builder 3)**.
- G3. A metrics refresh GETs only chunks whose ETag moved since the last
  refresh, with no new requests: it reads ETags from the listing it already
  makes.
- G4. CI fails when a bulk reader's requests per call exceed pinned
  ceilings; each process reports its real S3 request counts by key class,
  so a caller the tests never drive still shows up after a roll, and part
  4 and the Tier 1 work start from measured numbers.
- G5. Deployment-bucket GETs on flagship fall from 8.7M/day to about
  5.5-6M/day at today's size (estimate: slot reads -1/6 as relay-driven
  passes go, the console's per-app full-pass reads ~-1.8M, metrics
  ~-0.45M), confirmed with the counter and access logs. Part 4 takes slot
  reads, the remaining ~4M, toward R5's budget.

(G1, the slot target, moved to part 4.)

Non-goals:

- The slot reads (S1): part 4,
  `docs/superpowers/specs/2026-11-27-s3-polling-4-design.md`.
- Tier 1 (LIST/PUT). Attribution is incomplete; it gets its own spec once a
  full day of logs is analysed. Nothing here adds LISTs.
- Part 2's Tasks 5-10. They stay parked; §6 says when to revisit.
- The per-account S3 meter (separate spec).

Anti-goals (failure even if the bill drops):

- A1. Nothing in this spec changes how a lifetime is judged or when a slot
  is read.
- A3. Metrics pages show staler numbers than they do now **(codex R2-4)**.
- A4. A relay change that a box needs (an environment added, changed or
  removed; a mutation completed) is published later than today.

## 3. Design

### 3.1 Relay writes only on change (S2)

Port part 2's relay commits onto main: `release.RetryBackoff` (6b1522ab),
then 06dd3fb1, f9c1e72d, e3a59e52 and 5acbc3f3. Behaviour is part 2
§3.1-§3.2 rev 7 as Astra accepted it, plus what main added since **(codex 3)**:

- Aggregate equality and canonical order include `Environment`: entries
  sort by account, app, environment, and compare on all of account, app,
  environment, incarnation and regions.
- The inline publisher in `relayenv.go` keeps forced publication: an
  environment change always writes and bumps, like part 2's "a tick
  completing a mutation always writes".
- New tests: an environment added, changed and removed each publish once;
  an unchanged aggregate with environments publishes nothing; a stalled
  publisher retries under `RetryBackoff`.

The port's reviewer checks it against part 2 §3.1-§3.2 and these additions.

### 3.2 Metrics sweep by ETag (S3)

- `discoverBoxes` already LISTs all of `metrics/boxes/` flat on every sweep.
  It switches to `ListETags`, which is the same request, and so returns
  every chunk's ETag at no extra cost.
- A sweep GETs a raw chunk only when its listed ETag differs from the cached
  one or it is not cached. Unchanged chunks come from the cache. Chunks that
  left the window, or vanished from the listing, are dropped.
- Late writes to a closed hour (§1.3) change its ETag and are read on the
  next refresh, as today; a box publishing again under an old name shows up
  in the same listing. Freshness is exactly today's **(codex R2-4, codex 5)**.
- A console start, or a box first seen, reads every chunk in its window
  once, as today.
- `sweepAlerts` keeps its LIST and GETs; S4 pins them separately
  **(codex R2-6)**.

### 3.3 Request witnesses and the process counter (S4)

**Per-reader witnesses (CI).** Each bulk reader is driven directly rather
than through a whole-agent harness **(codex 7, builder 2)**: the Reconcile
scan with the moves idle check, steering, alias label counting, and the
console's run sweep, seed sweep, migration worker idle walk, status request,
inventory load and metrics sweep. Slot reads are pinned as measured
today; part 4 lowers them. The counting fake store implements and
counts every optional interface production uses (`ETagLister`,
`ConditionalGetter` and the rest) instead of hiding them **(codex R2-7)**.
Fixture: 20 apps, 40 hosts, 2 boxes. Two states: cold (first call) and warm
idle (second call, nothing written in between).

Pins are per reader, per key class and operation, for the warm state:

| Reader | Pins (warm, idle) |
|---|---|
| Reconcile scan + moves idle | slot GETs as measured (one per record per judgment today); record view: 0 between backstops; per-app state as measured |
| each console sweep, load or request | its own reads, pinned as measured |
| relay reconcile tick (S2) | 0 PUTs to `control/relay.json` and `control/serial` with nothing changed |
| metrics sweep (S3) | 1 flat LIST (as today), 0 raw GETs; alerts LIST and GETs pinned as measured |

The backstop's own cost (three record-view GETs per app per rebuild,
provision/recordview.go) is pinned in its own test, not folded into an
hourly ceiling **(codex 6)**. Hourly cost is (warm pins) × (calls per hour
from §0); the spec states that product for flagship rather than pinning an
hourly number.

**Process counter (production).** Counts are taken where the requests are
made: an `smithy` middleware on the AWS S3 client that every store
constructor in the process shares, so pagination, SDK retries and the
change index's own requests are counted, and stores opened per loop
(e.g. host/agent.go's `instancesLoop` store) add to the same totals
**(codex R2-7)**. Each hour the process logs one line with GET, HEAD, LIST,
PUT and DELETE counts, and the top key classes (slots, apps, metrics,
control, other). The store interfaces are not wrapped, so optional
capabilities are untouched. A new bulk caller shows up in that line on the
first dev roll **(builder 2)**.

### 3.4 S1, the slot cache: cut to part 4

Rev 1-4 cached slot reads; every Astra round found a fence problem (rev 1:
a lost change-index bump kept a retired route serving; rev 2: three holes
in a mandatory journal; rev 3: retention misjudged a re-created lifetime
against a cached predecessor slot). After the round limit, Fable 5.2 found a
fourth in rev 4's "cache only confirms validity": alias label counting
counts valid hosts per label and drops the alias above one
(internal/domains/aliases.go:206, internal/domains/claims.go:438), so a
retired host judged valid from the cache beside its live successor removes
the alias until the next pass. Mixing listing-time and now-time evidence
inside one bulk read is the root problem. Part 4 starts from Fable's
alternative: keep every slot read live and in record-then-slot order, and
judge fewer records (a scoped pass judges every record key before its scope
test, provision/reconcile.go `scanInstanceRecords`). Rev 4's S1 text is kept
below for part 4's authors.

<details><summary>Rev 4 S1 (superseded)</summary>

#### Rev 4 S1: slot cache validated by listing (superseded)

**Invariant (the only one).** A bulk read may use a cached slot body only to
reach `LifetimeValid`, and only if its ETag equals the ETag that a
`ListETags("control/host-incarnations/")` page returned after that bulk read
began. Every other verdict (stale, corrupt, unreadable, absent slot beside a
present record) is re-judged with a live slot GET issued after the record
was read, exactly as today **(codex R3-1)**.

**Why that is enough.** S3 LIST is strongly consistent with PUT and DELETE:
a listing returns every write that completed before it started. A cached
body whose ETag equals the listed ETag is byte-for-byte the slot as of the
listing, because S3 changes an object's ETag whenever its body changes
(MD5 of the body for SSE-S3 single-part PUTs; opaque but still
content-tracking under SSE-KMS, where an identical rewrite may get a new
ETag and costs one extra GET, never a wrong answer). `S3Store.ListETags`
keeps ETags in the form `GetObject` returns them, so the comparison is
exact. So the bulk read judges every record against the slot as of the
listing, taken at the start of the read instead of during it. That keeps
A1's bound for every consumer of the read: route retention **(codex 1)**,
the activator's `LifetimeIndex` and wakes **(builder 1)**, the fleet gate
**(builder 4)**, steering and the console sweeps. It does not depend on the
change index or on what any writer does, old or new, so A2 holds by
construction and there is nothing to roll back **(codex R2-1, R2-3)**.

**Why only valid.** Cached evidence is older than the record read after it.
For a verdict that keeps or creates something (valid), that is the A1 bound
above: the bulk read behaves as if it had read the slot at listing time. For
a verdict that removes something (a route, a retention pin, a report row),
old slot evidence beside a newer record can be wrong in the dangerous
direction: a lifetime re-created after the listing reads as stale against
the predecessor's cached slot, and retention drops the new record's build
pin (host/retention.go) **(codex R3-1)**. Confirming every non-valid verdict
live keeps today's record-before-slot order
(provision/lifetime_judge.go, `Observe`) for all of them. In a steady state
almost every verdict is valid, so the cost stays at one LIST per bulk read;
a host whose record stays stale costs one live GET per bulk read, as today.

**Mechanics.**

- One `SlotCache` per process: slot key → {ETag, body}. No sequence
  numbers, no timestamps. Entries for keys missing from a listing are
  dropped (a deleted slot is read live, gets `ErrNotExist`, and judges as
  today).
- A bulk read starts with one listing (`SlotListing`, a key → ETag map) and
  hands it to `ObserveWith` through the judge. For each host: listed and
  cached with the same ETag → cached body; otherwise → live GET, and the
  result replaces the cache entry only if the GET's own returned ETag equals
  the listed ETag. A live GET that returns a different ETag (a write landed
  between list and get) is used for this judgment, which is fresher than
  the listing, and is not cached.
- Only bulk reads write the cache, and only through the rule above.
  Per-event readers read live and never touch it **(codex R2-2)**.
- Where the listing is taken: inside `readAllRecordsJudged`
  (provision/lifetime_judge.go), so every judged bulk walk through
  `ListAllRecordsStrictJudged` and its siblings gets one without its caller
  doing anything (that covers start-time walks such as the offline view,
  holds and the runs boot pass, too); and explicitly at the start of
  `scanInstanceRecords`, the retention loop (host/retention.go, which
  judges key by key), alias label counting and the fleet inventory load.
  Within one Reconcile, the scan and the moves idle check share one
  listing.
- A listing failure means no cache for that read: every slot is read live,
  as today. The listing is paged by the store (`S3Store.ListETags`), so 10k
  slots is 10 pages.
- Claims-on deployments have a nil judge and read no slots and no listing.
- `retiredConfirmations` (provision/lifetime_report_cache.go) keeps its
  rule. It keys on the pass's own slot ETag, which a cached slot shares with
  the live slot it stands for **(builder 5)**.
- The `Observation` type gains no source flag and the scan's consumers keep
  their meaning, because the cache answers "the slot as of this read's
  listing" for every host **(builder 1)**.

**Cost.** One LIST per bulk read instead of one GET per host. On flagship,
about 60 bulk reads per box per hour (§0 cadence) is ~1,440 LISTs per box
per day, ~10k across the fleet: about $0.05 a day, against ~5M slot GETs
(~$2 a day) today. One LIST costs as much as 12.5 GETs, so the cache pays
for itself above 13 hosts; below that the judge reads live (the builder
picks the switch-over from the listing size).

**Simulation (required).** A randomized test drives one or more writers
(retire, re-create, migrate, delete, identical rewrite) and bulk readers
interleaved at every store call against a fake store with S3's consistency
(each object linearizable; each listing page a separate request reflecting
every write completed before that page) **(codex R3-2)**. The oracle
distinguishes the two kinds of evidence:

- a `LifetimeValid` verdict from cached evidence must equal the verdict of
  a live slot read at the moment of the listing page that carried the
  host's ETag;
- every other verdict, and every verdict from a live GET, must equal the
  verdict of `Observe` with the slot read live after the record (today's
  rule), including the case where that GET is newer than the listing.

Consumer assertions run alongside: retention never drops a pin for a
record that a live judge would call valid; a route whose slot was retired
before the bulk read began is removed in that read. Seeds are printed and replayable. This
is the check the invariant is accepted on, rather than example cases
**(codex R2 closing note)**. Plus the example tests: retirement with a warm
cache removes the route on the next pass; a delayed per-event GET never
changes a cached entry; a write between list and get is judged on the
fresher body and not cached.

**Tests that change.** `TestInventoryJudgesEveryRecordEachLoad`
(console/fleetbox_test.go) becomes one LIST per warm load plus a GET per
moved slot; `TestForwardRequestBudget` (host/fleet_forward_budget_test.go)
and `slotReads` (host/lifetime_gating_test.go) are re-pinned likewise.


</details>

## 4. Approaches considered

For the serial bump: port part 2's relay change alone (chosen) versus
rebasing all of part 2. Part 2's remaining tasks are deep host changes that
took several review rounds each. Re-measure with the counter first (§6).

For the metrics sweep: ETags from the sweep's existing listing (chosen);
caching "closed" hours (rev 1, wrong: closed hours are rewritten,
**(codex 4)**); per-box listings every 10 minutes (rev 2, staler than today,
**(codex R2-4)**).

For the counter: a `smithy` middleware on the shared S3 client (chosen)
versus a `release.Store` wrapper, which hides optional interfaces and misses
pagination, retries and internal requests **(codex R2-7)**.

For the slot reads: see §3.4 and part 4.

## 5. Rollout

- One branch, slices in order: S4 counter and witnesses with today's counts
  pinned; S2 relay port (reviewed as new code against part 2 §3.1-§3.2 plus
  §3.1's additions); S3 metrics. Each slice is its own reviewed commit and
  lowers its pins.
- New persisted state: none. No new objects. No switch.
- Release, roll dev first, then flagship. Measure with the counter lines, a
  few hours of access logs, and Cost Explorer for the first full day.
- Review limit for this branch's plan and code: three cross-model rounds
  per plan and per branch review.

## 6. After rollout

Read the counter lines. Part 4 (slots) proceeds regardless. If the
console's per-app full-pass reads did not fall as G5 expects, the next
candidate is part 2's Task 5 (serial-triggered passes read only what moved);
the `control/serial` / `changes.json` poll rate (~20% today) comes after.

## 7. Decisions recorded

1. S1 cut to part 4 (Paul, 2026-11-27, on Fable 5.2's recommendation).
2. S2 ports only part 2's relay change; the rest of part 2 stays parked
   until the counter numbers are in (Paul, 2026-11-27).

## Appendix: judge call sites on main (2026-11-27)

Bulk (use the listing and cache under S1):

| Site | Cadence | Slot today |
|---|---|---|
| `scanInstanceRecords` (provision/reconcile.go) | every Reconcile: full, scoped, backstop, `instancesLoop` | live, per record |
| `movesIdle` → `ListAllRecordsStrictJudged` (host/movespass.go) | every moves pass | live, per record |
| steering (host/steering_loop.go) | housekeeper, 5 min | live, per record |
| alias label counts (domains/aliases.go, domains/claims.go) | full passes, `instancesLoop` | live, per host behind shared labels |
| retention (host/retention.go) | housekeeper, 5-6 min | live, per record key |
| console run sweep (console/runsweep.go) | 30 s | live, per record |
| console seed sweep (console/seedsweep.go) | 5 min | live, per record |
| console migration worker (console/lifetimes_migrate.go) | 10 min idle | live, per record |
| console status request, `appNames` (console/usageattrib.go) | per request | live, per record |
| console per-app instances API, `listRecordsComplete` (console/lifetimes_read.go, via console/apiinstances.go) | per request | live, per host of one app; keeps live reads (one app's hosts; a listing costs 12.5 GETs), budgeted in S4 **(codex R3-3)** |
| console fleet inventory (console/fleetbox.go) | per load | live, per record |
| console economics pass (console/economicspass.go) | 1 h | none: corrected after the build (Task 4 witness). It runs outside any lifetimes unit, so `censusRecords` walks records with a nil judge and reads no slot; a warm hourly pass returns before the walk because the day's census already exists |
| any other `ListAllRecordsStrictJudged` walk (offline view, holds, runs boot) | at start or when unbuilt | live, per record |

Per event (unchanged, live, never touch the cache): move steps
(`judgedRecord` in host/moves*.go), `movesoffline`, `moveshold`, runs and
`runexec`, `interactive`, `haRecordFacts`, `ScanHAIngress`, seed
callbacks, root proof, updates, history, restart and generation sources,
replica coordinator, console lifetime operations, `domainattach`,
`remoteinstances`, `apiinstanceimport`, `recordCtx`, the expiry pass, pool
withdrawal, the hold-lock re-read and the `freshStore`
re-scans in reconcile.
