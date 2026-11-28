# S3 polling, part 4: judge only what a reader can act on

Amadan discussion: carlos/platform #336. Branch `s3-polling-3` (spec only;
build on its own branch after part 3 lands). Status: rev 4, 2026-11-27. Rev 4 applies Astra round 3 (final,
`CODEX-FINDINGS-S3-POLLING-4-R3.md`, **(codex R3-1)**) and is NOT re-reviewed
(three-round limit); see §7. Rev 3 answered Astra round 2
(`CODEX-FINDINGS-S3-POLLING-4-R2.md`, marked **(codex R2-N)**; both accepted).
Rev 2 answered Astra round 1 (`CODEX-FINDINGS-S3-POLLING-4-R1.md`, marked
**(codex N)**; all seven accepted). Follows part 3
(`2026-11-27-s3-polling-3-design.md`), which cut its slot cache (S1) after
four fence flaws; read its §0 for the evidence and §3.4 for why caching was
dropped. Review limit: three cross-model rounds (this is the second).

## 0. The problem in one paragraph

On claims-off deployments every bulk reader judges every record: it reads
the record, then GETs `control/host-incarnations/<host>.json` live. On
flagship that is ~211k slot GETs an hour (~5M a day, half of all GETs), and
it grows with hosts × boxes × passes. Part 3 tried to cache slots and found,
four times, that mixing old and new slot evidence breaks some consumer.
This spec keeps every slot read exactly as it is (live, record then slot)
and changes only **which records are judged, and only on passes where no
whole-set decision is being made**.

## 1. The two findings that make this work

1. Every reader decides whether it could act on a record from the record
   body, read before the slot: Reconcile's scope test uses only
   `rec.Region`, `rec.Pool` and `everywhereClass(rec)`
   (internal/provision/reconcile.go); a box mints only its own region's,
   pools' and everywhere-class records, and reaches remote hosts by backhaul
   through `control/edges/<box>.json` (internal/edge/homemap.go); each
   console reader acts only on records carrying one body field.
2. The verdicts of records a reader cannot act on still matter in one way:
   whole-set gates. An unreadable slot on ANY record makes several readers
   refuse a whole-pass decision (HA ingress completeness, the seed sweep's
   strict walk, steering convergence, run housekeeping's orphan phase,
   fleet relabelling) **(codex 1)**. Those gates are consulted only on
   some passes, or only when there is something to decide. So the rule is:
   filter on passes where no gate is consulted; judge every record, exactly
   as today, on passes where one is.

## 2. Goals, non-goals, anti-goals

- G1. Slot GETs fall to the records each reader can act on, on the passes
  that make no whole-set decision. Every remaining slot read stays live and
  record-then-slot.
- G2. For a store state that does not change during the read, every
  reader's decisions, refusals and errors are identical to today's, with one
  stated exception (§3.1, the moves idle check). A write that races the
  read is seen by the next bulk read, the same bound as a write landing
  just after it; today a judge retry can sometimes pick it up within the
  same read (`ObserveWith` re-reads the record on a slot mismatch), and
  part 4 gives that up for records it does not select **(codex 5)**.
  Diagnostics are not decisions: log lines, `jobFailed` reports and the
  resulting job status (`JobFailed` versus `JobOK`, console/jobs.go) that
  arise only from reading a record a reader no longer reads disappear with
  the read. For example, the seed sweep with no seeds or snapshots and one
  unreadable slot reports `JobFailed` today and `JobOK` under part 4; the
  run sweep's non-housekeeping "some records could not be read" warning and
  retention's refusal log for an empty prunable set go the same way
  **(codex R2-2)**.
- G3. Measured with part 3's witnesses (lowered pins) and hourly counter.

Non-goals: caching slots (rejected in part 3); changing pass cadence;
Tier 1 requests; readers listed as unchanged in §3.3.

## 3. Design

### 3.1 Box: Reconcile scan and the moves idle check

`scanInstanceRecords` (internal/provision/reconcile.go) reads every record
body (from the record view when complete, as today), then judges a record
when any of these hold, each decided from bodies, keys and local state
before any slot read:

1. its body is in scope for this box (`cfg.inScope(rec.Region, rec.Pool,
   everywhereClass(rec))`);
2. its host has a row in this box's local registry (the removal phase reads
   verdicts only for local rows);
3. its host is named by two or more record keys in this listing (then every
   key at that host is judged, so the `hosts` counts, duplicate handling and
   the hub's dispute maps stay exact);
4. on the hub (`FleetOwners` set): its body is fleet-placed (forward phase);
5. its host is in a replica worker's pending map (local state);
6. its host is named by any seed import journal this box holds
   (provision/seedreconcile.go), including a journal whose route row is
   gone: `journalRecord` refuses a journal whose host is in `protect`, and
   the pre-scope shape and channel checks are what put it there
   **(codex R2-1)**;
7. its app has at least one record selected by 1-6 (so per-app reports and
   `assetAuthority` confirmations, which read `rep.Complete` per app, keep
   today's meaning).

And it judges EVERY record, exactly as today, when this pass consults a
whole-set gate **(codex 1)**:

8. HA ingress runs from the scan (the record view is disarmed; with it
   armed, ingress uses its own unjudged snapshot listing, provision/haingress.go);
9. a departure scan is in progress (hadepartures_scan.go);
10. the box has not yet observed startup admission's `Reconciled` fact
    (internal/host/agent.go, `armedFixedAdmission`), so the first passes
    after start are full until one certifies **(codex R3-1)**.

**A filtered pass certifies nothing about the whole set (codex R3-1).**
This is the central rule the earlier gate findings were instances of. Main
already applies it to scoped passes: `DepartureInventory.Begin` receives
`complete && cfg.PolicyScope == nil`, and admission's `Reconciled` fact is
observed only when `cfg.PolicyScope == nil` (internal/host/agent.go). A
filtered pass is treated the same way: `Begin` receives `complete &&
cfg.PolicyScope == nil && !filtered`, admission requires `!filtered`, and
HA ingress from the scan already forces a full pass (rule 8). Any future
consumer of whole-scan completeness reads it through these same flags, so a
filtered pass can never certify it. Rules 8-10 say when a full pass is
needed; every other pass may filter.

Rules 2-6 are, together, every consumer of the scan's `protect` and
`unread` sets on main (reconcile.go: removal of local rows, the hub's
forward dispute map, replica admission, the report; seedreconcile.go: import
journals; the departures and HA ingress completeness checks, which rules 8
and 9 cover by judging everything). The builder re-derives that list from
the code before building and adds a rule for any consumer it finds; the
sidecar scan (sidecar_reconcile.go) does not judge and is untouched.

An undecodable body is judged as today. Records not selected are neither
judged nor acted on; they are kept out of `recs`, `observed`, `stale` and
`protect`, as an out-of-scope record is today after the scope test.

The moves idle check (`movesIdle`, internal/host/movespass.go) judges only
records whose body has `Move != nil`, plus undecodable bodies. This is the
one exception to G2: today a slot read failure on any record makes the strict
walk fail, so the box reports non-idle and runs the full moves pass; under
part 4 a failure on a record with no `Move` cannot, because that slot is not
read. The only answer this can change is "idle" versus "run the full pass
anyway", and a record with no `Move` gives the full pass nothing to do. The
full moves walk (`liftFences`) is unchanged.

Scoped passes keep running the whole Reconcile; with the filter they cost
what a full pass costs.

### 3.2 Console and housekeeper readers that change

| Reader | Today | Under part 4 | Why decisions are unchanged |
|---|---|---|---|
| run sweep (console/runsweep.go, every 30 s) | judges every record every pass | non-housekeeping passes (19 of 20): judges only records with `ActiveRun` or `Interactive`. Housekeeping passes (`runSweepHousekeepingEvery`, every 20th, ~10 min): judges every record, as today | on non-housekeeping passes the app set and `complete` are not consulted (`complete` only logs; the orphan phase returns early), and only those two markers are acted on; the housekeeping pass, which builds the app set for orphan runs and grants, is untouched **(codex 2)** |
| seed sweep (console/seedsweep.go, 5 min) | strict walk of every record | if no snapshot is listed and no record body has `Seed`: no slot reads (nothing can be abandoned, finished or deleted). Otherwise: every record, as today | the strict walk's refusal and `held(host)` duplicate protection apply only when there is a seed or snapshot to act on, and then nothing changes **(codex 3)** |
| lifetime migration idle walk (console/lifetimes_migrate.go, 10 min) | tolerant walk of every record | judges only bodies with `Incarnation == 0 && !Retired` (pre-lifetime) | it acts only on those, and re-observes each candidate under lock (`classifyLocked`); the tolerant walk has no whole-set gate |
| retention (host/retention.go, housekeeper, 5-6 min) | judges every record of each handled app | per app, first computes `PruneEligible` without the extra protected versions; if empty, judges nothing for that app; otherwise as today | `alsoProtected` can only shrink the prunable set, so an empty set stays empty |

Before building each change, the builder confirms the "why" column against
the code and records the evidence in the plan; a reader whose argument does
not hold stays unchanged.

### 3.3 Readers that stay exactly as today

Retained live, and named so the witnesses budget them **(codex 6)**:
status `appNames` (console/usageattrib.go: it already excludes stale and
unreadable lifetimes, which a body cannot reproduce, **(codex 4)**); the
per-app instances API (console/lifetimes_read.go `listRecordsComplete`);
fleet inventory (console/fleetbox.go: off-placement records' failures gate
relabelling, console/fleetrelabel.go **(codex 1)**); steering
(host/steering_loop.go: a failure on any record holds convergence); the
economics census (once a day); alias label counting (domains/claims.go,
already judges only shared labels); and every per-event reader (move steps,
runs, root, HA wakes, seed callbacks, console lifetime operations,
`freshStore` re-scans, the hold-lock re-read).

Correction after part 3's build (its Task 4 witness): the economics census
reads no slots. `StartEconomicsPass` runs outside any lifetimes unit, so
`censusRecords` walks records with no judge, and a warm hourly pass returns
before the walk because the day's census already exists. It stays as it is
because it judges nothing, not because its live judging is retained.

## 4. Acceptance

**Differential tests (random).** For each reader in §3.1 and §3.2, a
randomized test builds a fixture (several boxes and regions, pools,
everywhere-class records, fleet placement on and off, HA records, record
view armed and disarmed, departures on and off, replica pending maps,
records with `Move`, `ActiveRun`, `Interactive`, `Seed`, pre-lifetime
records, prune-eligible builds, orphan runs and grants, snapshots, retired,
re-created and migrated lifetimes, duplicate hosts, undecodable bodies, and
slot read failures placed only on records the filter skips) and runs the
reader twice from independently reset copies of the store, registry, clock
and worker state: once with the filter forced off, once on. It compares
every output and outcome: routes minted, converged and removed; holds;
`LifetimeIndex`; HA ingress publications and completeness; replica
observations; departures result; report entries and completeness;
`assetAuthority` confirmations; the moves idle answer (pinned to the §3.1
exception); run sweep actions, orphan deletions and grant scans; seed
abandonments, finishes and deletions; migrations; retention protections and
deletions; import journal transitions, fences and cleanup calls **(codex
R2-1)**; and returned errors, refusals, log lines and job status for every
SELECTED record. For skipped records the oracle expects exactly the
diagnostic differences G2 lists, and fails on any other **(codex 7, R2-2)**. Seeds are
printed and replayable.

**Deterministic witnesses** for each round 1 finding: a slot failure on an
unrelated remote record with HA ingress from the scan (judged, gate held);
the seed, steering, run and fleet gates under failures on skipped records;
a marker-free app with orphan runs and grants, live and stale, on a
housekeeping pass; duplicate seed hosts with no snapshot; an `appNames`
fallback row (unchanged reader); an import journal whose route row is gone,
with a decodable, valid, empty-channel record in another region and an
aborted seed (journal refused, no rollback, no cleanup) **(codex R2-1)**; a
record re-created in scope between body
read and slot read (minted on the next bulk read, per G2) **(codex 7)**.

A deterministic startup witness: a starting box, record view armed, no
pending departure, and a slot failure only on a record the filter would
skip: `Reconciled`, admission and hosting state match today's (the first
pass is full, so the failure holds admission) **(codex R3-1)**.

**Counting:** on part 3's witness fixture, each changed reader's warm slot
GETs equal the records its filter selects.

## 5. Expected effect

Rough, to be replaced by part 3's counter lines:

- The regional and HA boxes (UK, US, AU, us-ha pair; ~173k of 211k slot
  GETs an hour) judge only their own region's, pools' and everywhere-class
  records, local rows and the apps those touch, with the record view armed
  (flagship's case) and no departure scan running.
- The IE box still judges its own (most) hosts every pass: removal needs a
  live verdict for every local row. Cutting that further would mean judging
  less often than every pass, which changes the fence bound; not proposed.
- The console's run sweep falls by ~95% (it judges everything one pass in
  20); the seed sweep to zero when there are no seeds or snapshots.

## 6. Rollout

No switch: each change is a narrowing proven by §4. One branch after part 3
merges (it needs part 3's witnesses and counter). Release, dev first, then
flagship; read the counter lines.

## 7. Questions for Paul

1. Round limit. Astra's round 3 (final) found one P1 in the same family as
   rounds 1-2 (a whole-set gate, here startup admission). Rev 4 answers it
   with one central rule, modelled on how main already treats scoped
   passes, but the answer is unreviewed. Options: (a) approve rev 4 and let
   its plan review (three rounds of its own) and the differential tests
   check it; (b) cut the Reconcile filter (§3.1) and ship only the console
   and housekeeper readers (§3.2), a much smaller saving; (c) one more
   Astra round on §3.1 only. Recommended: (a).
