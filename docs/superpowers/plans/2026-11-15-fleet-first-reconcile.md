# Fleet box first reconcile: from ~17 s to a few seconds

Source: `.superpowers/sdd/2026-11-15-fleet-first-reconcile/HANDOFF.md` (release
manager 8a3d302, 2026-11-15) and the two witness reports beside it. No design
spec: this is a latency fix under existing rules. Binding rules the fix must
keep: the R1 stale-wake fence, R2 restore-required, lease and serving rules,
region HA (spec §25 and §7.5 of the region HA design; CI must run the
grouproll tests and the region_ha boundary test), moves spec §9.4 (an unbuilt
moves hold view freezes every host), the offline keep view rule
(movesoffline.go), and S3 cost (no new per-box polling).

Review round limit: at most three cross-model rounds per task and for the
branch.

## Measured (dev r10r box-2, v0.36.2)

Agent start → tunnel +0.2 s → "fast converge loop armed" +9.4 s → first fast
tick ~2.3 s later → first pass reconcile stage ~9 s (the mint lands ~5 s into
it, +17 s) → moves stage ~4 s. Nothing logged between tunnel and armed.

## Global constraints

- Fleet boxes read the deployment store through the store door
  (`internal/fleetapi` client, `internal/edge/storedoor.go` server): every
  Get/List/ListDirs is one HTTPS round trip over the tunnel.
- Timing logs must stay quiet in steady state: first pass and startup only,
  no flag, no per-tick lines after the first full pass.
- No new periodic store reads. Reordering or parallelizing existing reads is
  fine; adding reads is not, unless they replace more than they add.
- Targeted tests only (`go test ./internal/host -run 'X|Y'`), never the full
  suite locally. Socket-binding packages need `TMPDIR=/tmp/g` with the
  sandbox off.

## Phase 1: measure

### Task 1: startup timing instrumentation

Goal: one journal line per step from agent start to the end of the first
full pass, each with its duration, its offset from agent start, and (where
the step reads the deployment store) the store op counts and summed latency.

1. A process-start instant for the agent (set at the top of `RunAgent`, or the
   earliest point the agent's own code runs) and a small helper, new file
   `internal/host/startuptiming.go`:
   - `countingStore`: a `release.Store` wrapper with atomic counters per op
     (Get, Put, List, ListDirs, Delete) and summed wall time per op, and a
     cheap snapshot/diff so a step can report only its own ops. It must pass
     through any optional interfaces the wrapped store implements that
     callers type-assert on (check `release` and `internal/host` for
     type assertions on a Store, e.g. ETag listing, indexed stores); if a
     pass-through is impractical, do not wrap that call site and log time
     only.
   - a step logger: `agent: startup: <step> took <d> at +<since start>
     (store: get N/<t>, list N/<t>, dirs N/<t>)`, op part omitted when zero
     or not counted.
2. In `fastConvergeLoop` (internal/host/agent.go, around lines 3740-3855):
   log the loop's entry offset, then time each pre-arm step: `heldHolds`
   setup, `restartSeed`, `armRestartLegs`, `sidecarWakeSeed`,
   `refreshMovesHolds`, `refreshOfflineView`, `runRunsBootPass`,
   `sd.converge`, `systemLeg.observe`, and anything else between them that
   can block on I/O. Pass the counting wrapper as the store argument for the
   steps that take one. Also log what RunAgent does between "tunnel
   connected" and starting `fastConvergeLoop` if any of it is synchronous
   and could block (find out; report it).
3. The first fast tick: log the sleep before it and time each part of the
   first `fastTick` that reads the store (observeIndex, moved reader, box
   role reader, restartGain, ReadSerial, the full pass).
4. The first full pass (`passLegs.run`, internal/host/changeindex.go): log
   every stage unconditionally with store op counts for the first run only
   (later runs keep today's `logSlow` behaviour). Use a counting wrapper on
   the store for that run only.
5. Inside reconcile, on the first pass only: an optional trace hook (nil by
   default, e.g. a `Trace func(stage string)` on `provision.ReconcileConfig`
   or on reconcileSerialized's path) that the first pass sets, so the journal
   shows reconcile's own sub-stages (record listing, record reads, policy
   reads, mint, whatever the code's real phases are) with offsets. Keep the
   hook's call sites few and coarse.
6. Tests: the counting store counts and diffs correctly (unit test); the
   first-pass-only rule holds (a second `run` logs nothing when fast). Use a
   captured logger, no sleeps.

### Task 2: local measurement with a slow door

Goal: the per-step op counts and a latency model, without a dev box.

1. A test in `internal/host`, skipped unless `CARLOS_MEASURE_STARTUP=1`, that
   builds a realistic fleet store using the two-box harness
   (`internal/host/fleettwobox_e2e_test.go`, `newFleetWorld`) or the lighter
   fixtures it uses: one fleet, two boxes, ~20 instances placed on the box
   under test, with policies, moves and the rest a drill fleet carries.
2. Wrap the box's store in a fake door: each op sleeps a fixed latency
   (default 60 ms, env-overridable) then counts. Run the same startup steps
   Task 1 instruments, in production order, through the same helpers, then
   one full pass, and write a table (step, ops by kind, wall time) to the
   report file.
3. Report which steps' op counts grow with the number of instances or
   records (run at 5 and 20 instances), and which reads are serial and
   independent (candidates to parallelize).

## Phase 2: fix (tasks written after Phase 1's numbers)

Levers named by the handoff, to be chosen from the numbers: arm the loop
and run the first pass before seeds that do not gate it; run the first pass
on arming rather than after a tick's sleep; parallelize or batch the store
door reads inside reconcile and the moves pass, with S3 cost flat; mint
already-owned records before the moves stage. Deterministic witnesses:
barrier or fake-clock tests showing the first reconcile is not gated by the
seeds or the moves pass.

## Phase 2 tasks (from Task 2's report, task-2-report.md in the SDD workspace)

Local numbers (60 ms/op fake door): ~2 s of reads before the first mint, so
the dev 17 s is mostly costs a fixed-latency door cannot show. The prime
suspects: (a) on the door, `provision.listAppSubtree` cannot use ListDirs
(`release.HasBucketListDirs` is false for the fleetapi store) and falls back
to `List("apps/")`, which the door maps to the account's whole `apps/<sqid>/`
subtree (every artifact and log chunk, paged from S3 at the hub; #231
measured 60 pages for apps/ on the flagship), and `List("accounts/")`, which
the door pages across every account and filters. Each runs about 4 times
before the first pass ends (offline view at arming, reconcile, moves, ...).
(b) the activator startup latch (sweep + Recover) before the duties start
(cannot be measured locally; dev numbers after the next release).

### Task 3: door-shaped record walk

Goal: on a fleet box, every record walk lists only what it needs over the
door: the account's app directories, then each app's `instances/` (or the
`sub` the caller asks for), never the whole `apps/<sqid>/` subtree, and never
an unscoped `accounts/` listing that the door pages across the platform.

1. Read `provision.listAppSubtree`, `readAllRecordsJudged` and every caller of
   `List("apps/")` / `List("accounts/")` on the paths a fleet box runs in its
   first pass and at arming (offline view, reconcile record scan, moves pass,
   snapshot build in recordview_store.go). Read the door's `serveListing`,
   `aclListScope` and `aclDir` (internal/edge/storedoor.go) to learn exactly
   what `/store/dirs` answers for `apps/`, `apps/<acct>/`,
   `apps/<acct>/<app>/` and `accounts/` from a fleet box.
2. Make the walk use the door's delimiter listing in the shape the door
   really answers. Preferred: a capability the fleetapi store declares (an
   optional interface in `release`, like `BucketListDirs`) that says "ListDirs
   works per known account", and a walk branch that lists
   `apps/<acct>/` for each known account, then `<app>/<sub>` per app, with
   the existing bounded concurrency (`forEach`). Same for the `accounts/`
   listing if it is on the path: list only the known accounts' prefixes.
   Keep the fallback for stores that declare nothing. Do not change the
   door server unless step 1 shows it cannot answer a needed shape; if it
   must change, it must stay compatible with old boxes, and a NEW box must
   work against an OLD hub (the walk runs before any hub upgrade in a roll):
   prove the old hub already answers what the new box asks.
3. Results must be identical: the same set of keys/records as the full
   listing, for records, partial-walk reporting and errors (a failed listing
   still marks the pass partial, never "no records"). Test with the real
   fleetapi client against the real door handler (there are door tests in
   internal/edge and internal/host fleetbind_door_test.go to copy setup
   from), over a fixture with artifacts and log chunks under the app: assert
   the key set equals the full listing's and that no listing is made of a
   whole app subtree (count requests by path and prefix at the handler).
4. S3 cost: count the hub's S3 listings before and after for the same
   fixture; the new walk must not cost more S3 list calls than the old one
   for an account with at least one artifact (report the numbers).
5. The census (root-read and record-write) will fail for changed units:
   run `make census-card`, write a CLAIMS file, `make census-propose
   NAME=fleet-first-reconcile-speed-2 CLAIMS=<file>`; the controller gets
   it approved.

### Task 4: the first pass runs when the loop arms, seeds off its path

Goal: the first full pass starts as soon as `fastConvergeLoop` has built
what that pass needs, not after every seed and a tick's sleep.

1. Keep before the first pass, in order: `refreshMovesHolds` (moves spec
   §9.4: an unbuilt view freezes every host) and `refreshOfflineView`
   (movesoffline.go: keep answers false only once read), and whatever else
   the pass's legs read (d.restart, d.passOpts, legs). Every other pre-arm
   step (`restartSeed`, `armRestartLegs`, `sidecarWakeSeed`,
   `runRunsBootPass`, `sd.converge`, `systemLeg.observe`, heldHolds'
   pointer loop) moves after the first pass or runs concurrently, ONLY if
   its own doc comment's guarantee still holds. In particular restartSeed
   and sidecarWakeSeed must establish their baseline before the first serial
   MOVE is acted on (the serial is seeded by the first tick, and the restart
   and wake legs ride only a serial move), and restartGain must not treat a
   route minted by the first pass as a request. Read each seed's doc comment
   and say in the report, per seed, why its guarantee holds in the new order.
2. Run the boot full pass immediately on arming (the requested boot pass,
   `requestBootFullPass`, today waits for the first tick's sleep), then
   enter the tick loop. The pass runs on the loop goroutine as today; no new
   goroutine may run a pass concurrently with the tick.
3. Witness tests (deterministic, barriers or a fake clock, no sleeps): (a)
   the first reconcile starts before restartSeed, sidecarWakeSeed,
   sd.converge and systemLeg.observe finish (block each on a barrier; the
   reconcile must still run); (b) the first reconcile does not start before
   refreshMovesHolds and refreshOfflineView have returned; (c) a restart
   request already in the store at boot is still not replayed, and one
   written after the seed is acted on at the next serial move. Use test
   seams that already exist where possible; a new seam is a package-level
   func var defaulting to production.
4. Census as Task 3 (NAME=fleet-first-reconcile-speed-4).

### Parked

- Offline view built from reconcile's own scan (saves one walk, ~0.8 s at
  39 records locally): revisit after Task 3, whose fix makes each walk cheap.
- The activator startup latch: needs the dev numbers from the next release
  (Task 1's "duties: wait for the activator startup" line). The latch is a
  safety order (sweep before wakes and before reconcile acts on seeded
  records); any change gets its own task and review.

### Task 3 request budget

Steady state on a fleet box, nothing changing. A fleet box has no change
index, so its record walks ride the existing instances loop (every 5 to 6
minutes, mean 5.5: about 262 passes a day). Each pass walks the records
three times: reconcile at `instances/`, the sidecar pass at `sidecars/`, the
moves pass at `instances/`. That is about 785 walks a day, the same before
and after; no timer is added. Each walk also lists `accounts/` and reads
every record (two GETs per record); both are unchanged and left out below.

Per walk at the hub: the whole-tree listing costs W = ceil(N/1000) S3 LIST
requests (N = objects under the account's `apps/<sqid>/`) and 1 door
request. The per-app walk costs P = ceil((F + A)/1000) for the delimiter
listing of `apps/<sqid>/` (S3 pages it over the F objects directly under
it and the A app directories together), plus, per app, ceil(K/1000) for
its K keys at the sub (one page for none), and 1 + A door requests. Both
are priced exactly from the last whole-tree key set the box received.
The walk takes per app only when P < W. It lists the whole tree when it
has no memory (no memory file, an unusable one, or a root process) and
every 12th walk. So with nothing changing a 12-walk cycle costs W + 11P
if P < W, else 12W: never more than 12W.

| account | N, A | W, P | S3 LISTs a day before | after | door requests a day before | after |
|---|---|---|---|---|---|---|
| small | 500, 2 | 1, 3 | 785 | 785 | 785 | 785 |
| mid | 5,000, 20 | 5, 21 | 3,925 | 3,925 | 785 | 785 |
| big (r10r estimate) | ~40,000, ~5 | ~40, 6 | ~31,400 | ~6,940 | 785 | ~4,380 |

The r10r row is an estimate from timing (dev v0.37.0 startup lines): one
whole `apps/` listing through the door took 3.8 to 4.6 s against about
20 ms on a small account, which at 60 to 120 ms per S3 page plus the key
list sent over the tunnel is roughly 30 to 60 pages (30,000 to 60,000
objects). A is assumed. Door requests are tunnel HTTP to the hub, not S3
requests; they go up only where S3 LISTs go down more. S3 LIST at
$0.005 per 1000: big account about $0.16 a day before, $0.035 after.

Witness: `TestScopedWalkNeverCostsTheHubMoreS3Lists` (internal/provision)
counts the hub's S3 requests behind the real door for 24 steady-state
walks per size. The bucket fake pages as S3 does (a delimiter page holds
Contents and CommonPrefixes together), at a 10-key page so the fixtures
stay small: small 24 = 24, mid 192 = 192, big 744 -> 150, and the review's
case (20 apps, one record each, objects directly under the account
outnumbering the apps ten to one) 816 = 816, per app never chosen.

Changes are transients, not steady state:

- **Shrink** (log retention empties the tree): per-app walks keep their
  price until the recheck, at most 11 walks (about 20 minutes at 3 walks
  per 5.5-minute pass). Worst case per shrink event: 11 x (P - 1) extra
  S3 LISTs, since the shrunk tree costs at least 1. For the r10r estimate
  (P = 6) that is at most 55 LISTs once, against about 31,400 a day saved.
  A restart in the window only brings the recheck sooner.
  `TestScopedWalkReturnsToTheWholeTreeAfterAShrink` (with and without a
  restart) shows the walk back on the whole tree within the cycle, and
  staying there.
- **Growth**: whole-tree walks see it on the next walk; per-app walks see
  new apps and new keys at their sub on the next walk, and new objects
  directly under the account at the recheck.
  `TestScopedWalkGoesPerAppAfterAGrowth`.

Restarts (walk memory file): the agent keeps the walk's cost inputs
(whole-tree pages, objects directly under the account, app count, per-app
pages per subdirectory, the walk count, the account and the box identity)
in `<data dir>/record-walk-cost.json`. A restart's first walk on a big
account is therefore per app instead of a whole-tree listing (r10r: about
6 S3 LISTs instead of about 40, and 1 + A small door listings instead of
a 4 s one). The file is local, so it adds no S3 request. A restart takes
the walk count as the last checkpoint plus 3 and writes that back, so
restarts only bring the recheck sooner, and a box restarted after every
walk still rechecks within 3 restarts
(`TestScopedWalkRecheckSurvivesRepeatedRestarts`). Each recheck costs what
every walk cost before, so the table holds with any number of restarts.
Local writes: the whole-tree listing, every 4th walk, a change in per-app
cost, and one per restart: about 200 a day against 785 walks. A missing,
special, oversized, linked, corrupt, old-format, other-version or
other-box file is no memory: the whole tree, as before.

## Task 3 outcome: parked (2026-11-16)

The adaptive door-shaped walk (d941a849, then branch fleet-door-record-walk,
tip 2e350661) reached AGENTS.md stopping rule 2: two review rounds in the S3
request budget family (Astra: page pricing assumes full S3 pages). Release
manager 8a3d302 chose option C below. The branch stays unmerged; see #964.

### Task 5: share one record walk across the legs of a pass

Goal: fewer record walks per pass for every account size, so the steady-state
request budget goes down or stays equal by construction (no pricing logic, no
hub change). Dev v0.37.0 on r10r box-1: each walk lists the account's whole
apps subtree over the door (~2.3 s per list on a big account) and a fleet
box's first pass makes about 4 walks (offline view at arming, reconcile's
record scan, the moves pass, and any others); the goal is 1-2.

1. Inventory every record walk a pass and the arming path make (who calls
   `readAllRecordsJudged`, `listAppSubtree`, the record snapshot in
   recordview*.go, `refreshOfflineView`, the moves pass's own snapshot, the
   instances loop, the backstop). For each, cite the rule that says how fresh
   its read must be. In particular: moves spec §4.3 says the moves pass takes
   its own snapshot and is never handed reconcile's snapshot; moves spec §9.4
   and movesoffline.go say the offline keep view must be read before any
   reconcile; R1 (stale-wake fence) and R2 (restore-required) and the region
   HA rules (§25, §7.5) may require fresh reads at decision points. Write the
   result as an explicit table in this plan ("Fresh-read rules"): leg, may
   reuse the pass's walk (yes/no), why, rule cited.
2. Build one shared walk per pass (and at arming, the offline view's walk
   reused by the boot pass's reconcile if the rules allow), scoped to one
   pass, never cached across passes, never a timer. Legs marked "no" keep
   their own fresh walk. A spec rule that forbids reuse wins over speed; do
   not change any spec.
3. Tests: a test that counts store calls per pass (whole-tree lists and record
   GETs) before and after, for a first pass and a steady-state pass, asserting
   after <= before; and witnesses that each "no" leg still reads fresh (a
   record changed between the shared walk and that leg is seen by it).
4. Request budget: state per box per day with nothing changing, before and
   after, for small (1-3 apps), mid (~20) and big (r10r-sized) accounts. It
   must not go up for any size.
5. Census as before (NAME=fleet-first-reconcile-speed-5).

#### Fresh-read rules (Task 5, step 1)

A record walk has two halves. The **listing**: `List(accounts/)`, one GET
per account manifest, then `List(apps/)` (on the fleet door that is the
account's whole apps subtree whatever the sub, ~2.3 s each on r10r; on a
bucket-shaped store, `ListDirs` and one list per app at the sub). The
**reads**: one GET per record and, under a judge, one per incarnation slot.
Only the listing is ever shared. Every leg still GETs every record and slot
it acts on itself, so a body or slot that changed after the shared listing
is seen by every leg (the R1 and R2 decision points read the record in the
activator at wake and start, outside any walk, and are untouched).

The shared walk (`provision.WalkShare`) lives for one reconcile hold
(`reconcileSerializedAuth`, one `reconcileMu` hold), or, at arming, from the
offline keep view's walk to the end of the first tick and the runs boot
pass. It holds only a clean listing (no unreadable manifest, no partial
list, no error): anything less is listed again by the next leg. No timer,
no cache across passes.

| leg | where | may reuse the pass's listing | why | rule cited |
|---|---|---|---|---|
| moves hold view at arming (Phase 1 switch on only; off on fleet boxes) | `refreshMovesHolds` | no | a moves view, built from its own walk; not built here | moves spec §9.4 (unbuilt hold view freezes every host); S3 change-index §4.3 (moves act only on live data) |
| offline keep view at arming | `fastBoot.start` -> `refreshOfflineView` | no: it is the boot walk (produces it, never takes one) | the keep view is always read from the bucket, before any reconcile | S3 change-index §4.3 ("the offline keep view is always read from the bucket"); movesoffline.go (keep fails closed until a listing reads); fastboot.go step 2 |
| offline keep view inside the hold (only when unbuilt or failed) | `reconcileSerializedAuth` | no: it produces the pass's walk when it runs | as above; it runs first in the hold | as above |
| runs boot pass (seeds goroutine, after the views) | `runsWorker.bootPass` | yes, the boot walk's listing | pickup is a CAS on the record, whose body it GETs itself; a record created after the boot listing is not seen by it; if its write bumped the serial, the first tick's reconcile lists for itself (serial check, next row), notes it (`RunSeen`) and `ready`'s runs pass acts on it; a write with no bump waits for the next pass that lists, as an unbumped write always has | run spec §5.2 (pickup from reconcile's record reads; CAS from queued to picked) |
| reconcile instance scan | `scanInstanceRecords` via `Reconcile` | yes: the boot walk on the boot pass, if no reconcile began or was running since that walk began (epoch guard) and the serial the first tick seeds equals the serial read just before the boot walk began (one GET per boot; a held, unread or moved serial burns the boot walk, so a bump the seed puts behind the box never hides a record the boot listing missed); else the offline re-read in the same hold; else it lists and produces | bodies and slots are GET in the hold, so a release made under `reconcileMu` is seen; the shared listing is a live bucket listing, never a snapshot; the pass's walk time (departure inventory, edge asset authority) is the shared listing's start, never later | S3 change-index §4.3 ("a pass's snapshot is never older than the previous pass's": epoch guard), §4.4 ("removals are decided by the bucket's walk": a live listing, bodies read in the hold); movesoffline.go `offlineSourceRevert` (a pass must not mint from a listing read before a release: bodies are read after it); region HA departure inventory `FreshAfter` and edge asset cache §4.2 (the walk's start is the earliest read) |
| reconcile's live re-walk over a record view snapshot | `Reconcile` / `ReconcileSidecars` `scan(freshStore(s))` | no | it exists to be the bucket's own word after a snapshot; never on a fleet box (no view) | S3 change-index §4.4 |
| reconcile over a record view snapshot (index armed) | `Reconcile` with `onSnapshot(s)` | no (the snapshot is the read) | unchanged | S3 change-index §4.3 |
| sidecar scan | `ReconcileSidecars` | yes, same hold, right after the instance scan | same as the instance scan; under the index both families already read one snapshot | S3 change-index §4.1, §4.3; reconcileSerialized (both families under one hold) |
| moves pass | `movesPass` | no | acts only on its own walk; never handed reconcile's copy | S3 change-index §4.3 ("the pass never takes a copy handed over from the Reconcile leg"; final review R1 finding 1) |
| runs pass, interactive pass | `runRunsPass`, `runInteractivePass` | no walk | notes from reconcile's reads | run spec §5.2 |
| HA ingress | `wireHAIngressScan` rides the instance scan; startup scan skipped on fleet boxes | rides reconcile (unchanged) | | region HA §25, §7.5 (no change to leases, departures or forwarding) |
| strict absence readers: `IndexRecords` (proof gate), `RecordHostDeclared`, seed rollback, steering, console sweeps | various | no | each proves an absence on its own walk; not part of a pass | seeded instances spec, S3 change-index §4.6 |
| instances loop, serial and backstop full passes | `instancesLoop`, `passLegs.run` | one share per `reconcileSerialized` call | no reuse across iterations | this task's lifetime rule |

R1 (stale-wake fence) and R2 (restore-required) read the record at the
activator's start gate (fleet record labels design §3), not from a walk, so
no row above changes them. Region HA §25 (held requests) and §7.5 (unserved
pools) decide on leases, edges files and the departure inventory; the only
walk-derived input is the inventory's walk time, which the share reports as
its earliest read.

Walks per pass on a fleet box (whole `apps/` listings; each also lists
`accounts/` and GETs the manifest):

| pass | before | after |
|---|---|---|
| first (arming + boot pass) | 5: offline view, runs boot pass, reconcile, sidecars, moves (2 before the first mint) | 2: offline view, moves (1 before the first mint) |
| steady state (instances loop, serial full pass) | 3: reconcile, sidecars, moves | 2: reconcile, moves |

Measured by `TestSharedWalkStoreCallsPerPass` (internal/host): first pass
apps/ listings 5 to 2, accounts/ listings 5 to 2, record GETs 20 = 20,
slot GETs 20 = 20; steady pass apps/ 3 to 2, accounts/ 3 to 2, record GETs
10 = 10, slot GETs 10 = 10.

#### Task 5 request budget (per fleet box per day, nothing changing)

Same assumptions as Task 3's budget: no change index on a fleet box, so
the steady state is the instances loop, about 262 passes a day. Before,
each pass made 3 walks (reconcile, sidecars, moves): 785 a day. After, 2
(reconcile and sidecars share one listing; moves lists itself): 524 a
day. Each walk is one door request for `apps/` (W S3 LIST pages behind
it), one for `accounts/` (one page) and one GET per account manifest.
Record and slot GETs are unchanged (every leg still reads them).

| account | objects under apps/, W | S3 LIST pages a day before | after | door listing requests a day before | after | manifest GETs a day (1 account) before | after |
|---|---|---|---|---|---|---|---|
| small (1-3 apps) | ~500, 1 | 1,570 | 1,048 | 1,570 | 1,048 | 785 | 524 |
| mid (~20 apps) | ~5,000, 5 | 4,710 | 3,144 | 1,570 | 1,048 | 785 | 524 |
| big (r10r estimate) | ~40,000, 40 | 32,185 | 21,484 | 1,570 | 1,048 | 785 | 524 |

S3 LIST pages are (W + 1) per walk. Every row goes down by a third; none
goes up for any size. Each box start saves 3 more whole listings (5 to 2),
for one more GET: the serial, read before the boot walk (review round 1,
Fable P2-1).
