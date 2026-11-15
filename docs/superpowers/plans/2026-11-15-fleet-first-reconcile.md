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
