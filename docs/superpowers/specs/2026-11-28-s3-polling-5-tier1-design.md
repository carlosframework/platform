# S3 polling, part 5: Tier 1 (LIST and PUT)

Amadan discussion: carlos/platform #336. Branch `s3-polling-5`.
Status: rev 4, 2026-11-28, review closed (Astra round 2: READY AFTER
FIXES, P2s applied); for Paul's approval. Rev 2 answered the builder
check (**(builder N)**); rev 3 answers Astra round 1
(`CODEX-FINDINGS-S3-POLLING-5-R1.md`, **(codex N)**). Review budget: three cross-model rounds
(AGENTS.md stopping rules); round history in §9.

Builds on the change index
(`docs/superpowers/specs/2026-10-21-s3-change-index-design.md`, armed on
carloku.com since 2026-10-22), part 3's request meter and witnesses
(`2026-11-27-s3-polling-3-design.md` §3.3, merged e210550, not yet
released) and two designs from part 2 that Astra accepted but that never
merged (`2026-10-25-s3-polling-2-design.md` §3.5 and §3.7, branch
`s3-polling-336-2`). Part 4 (slot GETs, `2026-11-27-s3-polling-4-design.md`)
is not touched. Terms as in the change-index spec: scope, generation,
watch, `RecordView`, snapshot, backstop (30 minutes).

## 0. Evidence

Server access logs for every eu-west-1 bucket, a full 24 hours
(2026-11-27 13:00Z to 2026-11-28 13:00Z), match Cost Explorer: ~1.2M LIST
and ~165k PUT a day, about $6.5/day ($0.005 per 1,000 requests).

| Requests/day | Share | What | Who |
|---|---|---|---|
| 217k LIST | 18% | flat `apps/` (no delimiter), ~23 walks/hour × ~402 pages | IE role (console + annie) |
| 200k LIST | 17% | `carlos-data-ie` `instances/<host>/` | IE role: in-process Litestream, moves evidence |
| 150k LIST | 13% | `apps/<a>/<b>/instances/` | IE 70k, us-ha 31k, uk/us/au 16k each |
| 105k LIST | 9% | `apps/<a>/<b>/sidecars/` | every box |
| 82k LIST | 7% | `apps/<a>/<b>/instances-config/` | config sweeps |
| 65k LIST | 5% | `apps/<a>/` with delimiter | record walks |
| 24k LIST | 2% | `logs/` prune | every box |
| 22k LIST | 2% | `db-reads/queue/` | every capable box |
| 16k LIST | 1% | `keymail-blobs` `paul/` | out of scope (not the platform) |
| 165k PUT | | `carlos-data-ie` `instances/` 48k (Litestream), app logs 43k, `carlos-data-ie` `db/` 20k, `schedule-status` 6k, `control/relay-writer.json` 4k | |

Facts gathered for this spec (2026-11-28, read-only):

- `apps/` holds 401,507 keys: `logs/` 382,627 (95%), `releases/` 12,717,
  `errors/` 3,286, everything else ~2,900. 66 accounts, 302 app
  directories, 157 canary pointers, 34 trash markers, **zero**
  `instances-config/` objects.
- A delimiter walk of `apps/` (1 + 66 + 302 requests) costs about as much
  as the flat walk (402 pages), so "list with a delimiter" alone saves
  nothing. What saves is not repeating the walk.
- The housekeeper lease is held by annie (IE), so `domains.Reconcile` runs
  there.
- `control/changes.json` moved one app scope in five minutes
  (17:55-18:01Z); `control/edges` moved four times.

## 1. Causes

### 1.1 The flat `apps/` walkers (217k/day)

Every caller of `List(ctx, "apps/")` on main, with what it uses and how
often it runs on flagship:

| Caller | Runs | Uses from the listing | Walks/hour |
|---|---|---|---|
| console `expiryPass` → `listEvidence` (expirypass.go:77, settle.go:45) | every 5 min while any temporary row or due purge exists | tripwire evidence (any key that is not a trash marker); trash markers of the temporary rows (`settleSweep`) | 12 |
| console `trashSweep` → `release.ExpiredTrashApps` (lifetimes_purge.go:178, temporary.go:68) | hourly, inside the expiry pass | every `deleted.json`, then a GET of each | 1 |
| annie `domains.Reconcile` (domains/reconcile.go:109, via host/agent.go:4616) | 5 min + up to 1 min jitter, housekeeper only | app owners from key paths (§1b), trash markers (§1a), canary pointers (§3) | ~11 |
| console `doorEvidence` (settle.go:57) | a door reaching an absence branch | evidence only | rare |
| console `MaterializeApps` / `materializeAppsJudged` | once per console start | case (c) absence and the tripwire | start only |
| console `hostsTripwire` (hostsused_tripwire.go, its `apps/` listing) | console start, while hosts mode is active; retried with backoff until it passes (#1789) | record keys | start only |
| console `recordFacts` (hostsused_activate.go:244) | operator activation of hosts mode | record keys | operator only |
| `provision.listAppSubtree` flat fallback (reconcile.go:3428) | only on stores that are not bucket-shaped | | never on S3 |

12 + 1 + ~11 = ~24 walks an hour, matching the ~23 in the logs (the
expiry pass skips a pass when it has no rows). The fixes are the first
three rows; the start-only and operator rows stay as they are.

### 1.2 `instances-config/` (82k/day)

`appconfig.instanceOverlayLoader` (appconfig/instances.go:352) lists
`apps/<a>/<b>/instances-config/` once per app per config pass, in `Sync`
and `SyncExec`, on every box that serves the app. Flagship has no overlay
objects at all, so every one of these listings answers "none".

The passes that list are **(builder 3)**: the agent's `SyncExec` from the
fast-converge passes a serial move starts (host/changeindex.go, `keep ==
nil`), from `configGenTick` (agent.go:2856), from wakes, and from the
hourly config loop (agent.go:2004); and `Sync` in the hourly root `adopt`
one-shot (agent.go:6019/6238, units/carlos-adopt.timer). Part 3 removes
the relay's 5-minute serial bump, so the fast-converge share of the 82k
falls before this part lands; the baseline is re-measured after part 3.

### 1.3 Log prune and the db-reads queue (46k/day)

- `logs/` prune (host/logship.go, host/logretention.go `pruneLedger`,
  shared with `errship`): one `ListDirs` per app per hour per family, even
  when nothing can be dropped. Retention is 7 days **and** 50 MiB per app
  (`defaultLogRetention`), and the ledger already keeps each hour folder's
  size, re-walked daily (`pruneRewalk`).
- db-reads (dbreads/agent.go `Pass`): lists this hour's and last hour's
  queue every 30 s (`ListEvery`) and on every serial nudge, on every capable
  box. Last hour's queue can only hold an entry still inside its pickup
  window during the first two minutes of an hour (`PickupWindow` 60 s +
  `Skew` 60 s).

### 1.4 Not attributed precisely enough to fix yet

- Record-family listings (`instances/`, `sidecars/`, `apps/<a>/`
  delimiter, together ~320k/day): record-view backstops, scoped passes,
  and the walkers part 2 listed (scan drain, relay `ListRecords`, moves
  pass). Part 3 removes the relay's 5-minute serial bump, which started
  many of these passes, so they must be measured again after part 3 rolls.
- `carlos-data-ie` `instances/<host>/` (200k/day): Litestream's
  compaction and retention monitors and wake-time opens per awake
  instance (already slowed in lease/lease.go), plus moves evidence
  listings (host/movesevidence.go). The logs cannot tell these apart.
- PUTs (~$0.8/day): mostly inherent (Litestream L0 uploads, log chunks).

These get numbers from the meter (§3.7) after part 3 and this part roll,
and their own spec if the numbers justify one.

## 2. Goals, non-goals, anti-goals

Goals:

- G1. The flat `apps/` walk runs on flagship only at console start, at an
  operator's activation, and as the domains index's backstop (twice an
  hour on the housekeeper): from ~217k to ~20k LIST/day.
- G2. A config pass lists `instances-config/` for an app only when the
  app's scope moved or its last listing is older than the backstop.
- G3. Log prune and db-reads list only when something can be there.
- G4. The hourly `s3 requests` line reports LIST and PUT by key class
  and names Litestream's and the data buckets' requests separately, so
  §1.4 can be attributed without access logs.
- G5. Tier 1 on flagship falls by ~250-300k LIST/day (~$1.3-1.5/day,
  ~$40-45/month) from this part alone (§7), confirmed by the meter and
  Cost Explorer. The range is §3.2's and §3.5's, whose baselines move with
  part 3.

Non-goals: part 4's slot reads; the §1.4 rows beyond measuring them;
`keymail-blobs`; the box-wide Litestream config; PUT reduction.

Anti-goals (failure even if the bill drops):

- A1. A route is added, removed or stamped, a canary host minted or
  retired, an app purged, or a config file rewritten on the strength of a
  cached listing. **A cached listing certifies only "nothing to do".**
  Any pass that would change something redoes that work from live reads
  before it acts, the rule part 4 uses for filtered passes ("a filtered
  pass certifies nothing") **(codex 1-3)**.
- A2. A change is acted on later than today by more than the backstop
  (30 minutes), and only when a change-index bump was lost. With bumps
  working, every reader here sees a change no later than today.
- A3. A disarmed process (`CARLOS_CHANGE_INDEX` not `read`) reads
  differently from today, except §3.1 and §3.5, which change no decision.
- A4. The empty-bucket tripwire weakens: a wrong, empty bucket must still
  read as "no evidence".

## 3. Design

Ranked by dollars saved per unit of risk. Each item is its own reviewed
commit with its witness (§5).

### 3.1 Expiry pass: probe for evidence, read each row's marker (−~115k LIST/day)

Part 2 §3.5 (Astra-accepted), restated for main:

- **Evidence.** A new `release.ListEvidence(ctx, s, prefix)` pages
  `apps/` with `ListPage` (one request per 1,000 keys, store.go:1223) and
  stops at the first key that is not a trash marker. `isTrashMarkerKey`
  (console/settle.go:21) moves to `release` for this **(builder 9)**.
  Found: evidence. Exhausted with only markers, or empty: no evidence. A
  listing error: not listed, no evidence, exactly as today. On flagship
  the first page has a non-marker key, so evidence costs one LIST. A
  bucket of nothing but markers still pays the full walk and still reads
  "no evidence", so A4 holds for every bucket shape **(part 2 codex 6)**.
- **Markers.** `settleSweep` stops taking the listing. A restoring row
  settles whatever its marker says, so it needs no read. For every other
  temporary row the pass reads `apps/<sqid>/<app>/deleted.json` for
  existence only: a GET whose body is not parsed, so a malformed marker
  counts as present, exactly as a listing sees it **(builder 9)**.
  Not-found is as strong as absence from a listing (S3 is strongly
  consistent). A read error skips that row this pass, as a failed listing
  skips the sweep today. The read happens before the row's lock, as the
  listing does today; `settleApp` still re-reads under the lock.
- `doorEvidence` uses the same probe.
- Unconditional (no arming): it reads the same facts with fewer requests.

Budget, warm: 1 LIST plus one GET per non-restoring temporary row per
pass, 12 passes an hour. Today: 402 LIST per pass.

### 3.2 `SyncExec` caches the overlay listing by generation (−up to ~70k LIST/day)

`SyncExec` gains `appconfig.WithOverlayIndex(ix)`, a `SyncOption`
(syncexec.go:783) **(builder 3)**. `ix` is one process-wide
`*appconfig.OverlayIndex` on the agent: a `release.ReadGate` over
`armedChangeWatch` with the backstop as its max age
(changewatch.go:190-248), plus, per app scope, the hosts last listed,
under its own lock. The loader:

- asks the gate `Due("apps/<a>/<b>")`; not due: uses the stored hosts;
- due: keeps the generation `Due` returned (captured **before** the
  read, as `ReadGate` requires), lists, stores the hosts and `Mark`s the
  scope. A failed listing `Mark`s it failed, is not stored, and the pass
  treats it as today: leave the file, retry next pass.

The watch is read as the last shared poll left it, like every other
`ReadGate` user; the loader does not poll **(builder 12)**. That is safe
because a stale watch only makes a scope look unchanged when its write's
bump has not been polled yet, and the next poll moves it.

**The cache certifies only "unchanged" (codex 1).** A pass renders every
route from the cached host set as today, but before it writes a file or
restarts a unit for a route of an app whose host set came from the cache,
it lists that app's `instances-config/` live, re-resolves the app's
routes over the live set and acts on that result. The live listing is
then stored and the scope `Mark`ed with the generation `Due` returned
before it. So the cache never decides a write: it only lets a pass that
would change nothing skip the listing.

Why that is enough: a route whose rendered config equals its file is
left alone whatever the cache says, which is today's outcome for that
route only if the live listing would also have rendered it unchanged.
The cases where it would not:

- An overlay created after the cached listing, bump lost: the cached
  render equals the file (the group merge), so nothing is written and the
  overlay is delivered at the gate's max age. Later, never wrong; the
  delivery ack shows it as pending meanwhile.
- An overlay deleted, or replaced, after the cached listing: the per-host
  GET is live and unchanged, so a deleted overlay renders as the group
  merge, which differs from the file, which forces the live listing.
- An overlay deleted while the file write failed, then recreated with
  its bumps lost (the round 1 scenario): the cached render (group merge)
  differs from the file (the old overlay), so the live listing runs,
  finds the overlay, and the file keeps it.

The per-host GET stays live and unchanged.

Coverage: `Sync` in the hourly root `adopt` one-shot keeps listing per
run, since that process has no watch and nothing that survives between
runs (one LIST per app per hour per box). The hourly config loop's
`SyncExec` always finds the gate due (the max age is 30 minutes), so it
may or may not list: the gate is shared across every agent pass, so its
age counts from the latest successful listing by any of them
**(codex R2-2)**. The saving is in the fast-converge, `configGenTick` and
wake passes, which run many times an hour. Armed only; disarmed, no
option is passed and every pass lists as today.

Budget, warm idle, per app per box: the adopt run's own listing (24/day)
as today; for the agent, all passes together list at most once per max
age (≤ 48/day) plus once per scope move, failure retry or pre-write
confirmation **(codex R2-2)**.

### 3.3 Domains reconcile keeps an app index (−~85k LIST/day)

`domains.Reconcile` takes an optional `*domains.AppIndex` (one per
process, held by the domains loop) and the agent's change watch. With
both, and the watch usable, the pass's key set comes from the index, not
from `List("apps/")`. Everything after the listing (owners, trash
markers, canary pointers) runs over the index's keys as a plan, and
only a plan with nothing to do is trusted (Fence, below). The domains loop's store is a plain deployment `S3Store`
(agent.go:5840), so the new store capability needs no wrapper.

**What the index holds.** Per app directory `apps/<a>/<b>/`: its
top-level object keys, one marker key per child directory
(`apps/<a>/<b>/<child>/`), and every key under `channels/canary/`. That is
what the three consumers read: `appKeyOwner` needs one key per app (a
child-directory marker parses the same way, so an app with only `logs/`
still has its owner, as in the flat listing); trash needs `deleted.json`;
canary needs `channels/canary/<name>.json`. Nothing reads `releases/` or
the data prefixes' contents. Keys are kept for every account directory,
not only the accounts known now, because `appKeyOwner` filters by the
known set at use and an account can materialise later **(builder 6)**.

Separately from the keys, the index keeps the generation it last applied
for **every** app scope the watch has observed, including scopes whose
listing came back empty **(builder 1)**. The change index never removes
an entry, and an app-policy write bumps `apps/<a>/<b>` even when the app
has no keys (changeindex.go:84-87), so an empty answer must be recorded,
not treated as "unknown".

**Build (the backstop).** Poll the watch once and note every app scope's
observed generation, then one flat `List("apps/")` (today's request),
filtered into the shape above. Every noted scope is applied at its noted
generation, with or without keys. A build runs when the index is empty
(process start), when the last build is older than the backstop (which
also covers a box that wins the housekeeper lease after holding it long
ago: its index is old, so it builds) **(builder 8)**, or when a refresh
failed.

**Refresh (every other pass).** Poll the watch (one conditional GET of
`control/changes.json`; this reader polls because it acts on absence)
**(builder 12)**. For each app scope whose observed generation differs
from its applied one, or that the index has never applied (a new app's
first write creates its scope):

1. note the observed generation;
2. one delimiter listing of `apps/<a>/<b>/` (top-level objects and child
   directories, one request: a new `ListTop` on the S3 store, reported by
   a capability check like `release.HasBucketListDirs`; a store without
   it disables the index and the pass walks as today);
3. if the listing shows `channels/`, one flat listing of
   `apps/<a>/<b>/channels/canary/`;
4. replace the app's keys (none, if the listing was empty) and apply the
   noted generation.

A refresh failure marks the index for a build on the next pass, and this
pass walks flat. The accounts listing (`List("accounts/")`) stays per
pass, as today: it is one or two pages and it must be read first.

**Fence.** A generation is noted before its listing, and every write
under a non-data prefix bumps its app scope after the write lands. So a
listing that missed a write is followed by a bump the next poll sees,
and that app is listed again. A lost bump leaves the app stale until the
next build, at most the backstop. Writes under data prefixes never bump
(changeindex.go:45-48), so an app whose only keys are under `logs/` is
current only as of the last build **(builder 6)**.

Staleness is therefore real, so **the index certifies only "nothing to
do" (codex 2, codex 3).** Reconcile's apps-listing-dependent steps (1a
trash set, 1b account linkage, 2 platform-domain minting, 3 canary
minting and retirement, and the §1d auto-purge) first run as a plan over
the index: the same code, with every registry and bucket mutation
recorded instead of applied. If the plan holds no mutation, the pass is
done for those steps. If it holds any, the plan is discarded and the
pass runs those steps as today over a fresh flat `List("apps/")`, which
also rebuilds the index. The live pass decides everything afresh; the
plan only said that something might change.

This removes every case round 1 found and the ones it implies:

- a retired canary pointer the index still holds would plan a mint, so
  the pass goes live and mints nothing **(codex 3)**;
- an app that moved accounts with its bumps lost, where the cached owner
  equals the route's account: a plan that mints a platform domain or
  stamps any route goes live and resolves the new owner first
  **(codex 2)**;
- a plan with no mutation is exactly the case where the live pass, on the
  index's keys, would also change nothing. What a stale index can still
  do is **miss** a change (a new pointer, a new owner, a new marker with
  its bump lost). That is a delay bounded by the backstop, never a wrong
  effect: it is the same as today's pass running up to 30 minutes later.

`materializeAccounts` and the accounts listing stay live and are not
part of the plan. The per-box DNS and TLS stamps (`StampHealth`) read no
apps listing and are untouched.

Cost: a pass with something to do pays today's flat walk. On flagship
that is a deploy of a new app or channel, a trash, an account move: a
handful a day. A plan that keeps finding a mutation the live pass then
fails to apply (a registry write error) walks every pass, which is
today's cost, never more.

The plan mode needs two seams **(codex R2-1)**. `Reconcile`'s registry
is a concrete `*registry.Registry`: the steps get an interface over every
registry call they make (`List`, `Upsert`, `Delete`, `DeleteIfUnchanged`,
`SetAccount`, and the journal read `importJournalHosts` makes through
`ImportJournals`, reconcile.go:263, :1254), with a recording
implementation that applies nothing and answers reads from the real
registry. Bucket writes (the §1d auto-purge's purge request,
release/claim_purge_request.go:68) go through a recording store wrapper
in the plan the same way. A witness asserts that a plan makes zero
registry writes and zero bucket writes, over a fixture that exercises
every step.

These rails are fail-safe only; they are not a tenancy boundary
(bucket records are writable by any box role, #171).

Armed only. Disarmed, or no watch, or a store without `ListTop`: the
listing is today's flat walk every pass.

Budget on the housekeeper, warm idle: 1 conditional GET of the index,
the accounts listing, 0 `apps/` LIST per pass; per moved app 1-2 LIST;
one 402-page build per backstop (48/day, ~19.3k LIST); one 402-page live
pass per pass that has something to do.

### 3.4 Trash sweep from the console's record view (−~10k LIST/day)

The console's `RecordView` holds every app's trash marker body: `readApp`
reads the marker for every app directory the walk finds, and an app with
a marker is never "empty", so it is never dropped from the view
(provision/recordview.go:365-392, recordview_store.go:92-105).

The view-backed form lives in the console, since `provision` imports
`release` **(builder 4)**. When `recordWalkStore` (console/recordview.go:36)
answers with the snapshot (it refreshes first and requires `Complete`),
the sweep enumerates apps with the snapshot store's `ListDirs("apps/")`
and `ListDirs("apps/<a>/")`, and reads each marker with
`ReadAppTombstone` over the same store; all of it is answered from the
snapshot, with no requests. Otherwise the flat `ExpiredTrashApps`, as
today.

The view helpers warn that the snapshot's `ListDirs` must never reach an
app enumerator (console/recordview.go:31-33), because it lists only apps
with record-family state. This enumerator is the exception the warning
allows: it looks only for apps with a marker, and every app with a marker
is in the snapshot. The witness covers an app holding only a marker and
`logs/`.

It only nominates. `sweepTrashedApp` already re-reads the marker live
under the app lock (`ReadAppTombstone`, lifetimes_purge.go) and refuses on
any doubt; that stays. A stale snapshot can nominate an app whose marker
is gone (the live read refuses) or miss a new marker (the purge waits for
the next refresh or backstop, on top of the 30-day `TrashCooloff`,
release/trash.go, which the sweep still checks) **(codex R2-3)**.

`sweepDemoStrays` (a flat listing of the demo account's prefix, hourly) is
unchanged; the meter will say whether it matters.

### 3.5 Log prune and db-reads (−~20k LIST/day)

- **Log prune** **(builder 2)**. In `pruneLedger.prune`, which serves
  both `logs` and `errors`, the hourly `ListDirs` is skipped for an app
  when the ledger holds the app (walked within `pruneRewalk`), its oldest
  known hour is inside the age limit, and its known total is at or under
  the byte cap; and when the last listing found no hours and the ledger
  has recorded no write since. Otherwise it lists as today. An app that
  logs enough to hit the cap still lists hourly, as it should: an hour is
  droppable every hour. This box is the only writer of its own
  `logs/<box>/` subtree and records every write in the ledger (part 2
  §3.3); a folder deleted by another pass (an app's deletion sweep) only
  makes the ledger overestimate, which leads to a listing, never a missed
  drop. A `Put` that returns an error may still have committed, so both
  shippers (logship.go:138, errship.go:93) drop the app's ledger entry on
  any upload error: the next prune walks and sizes it **(codex 4)**. The daily re-walk covers retention settings changing.
- **db-reads.** `Pass` lists last hour's queue only while
  `now.Add(-PickupWindow - Skew)` still falls in the previous hour, the
  first two minutes of an hour; this hour's queue as today (part 2 §3.7,
  `InWindow` in dbreads/ids.go:112) **(builder 10)**.

Both unconditional: neither changes a decision.

### 3.6 What is never cached

The tripwire's "no evidence" result; start-up materialisation; the hosts
tripwire; hosts-mode activation; every marker, production-flag and
pointer read that precedes a destructive step; `sweepDemoStrays`; the
root adopt run's `Sync`.

### 3.7 The meter reports Tier 1 (G4)

Part 3's line counts all requests by kind but splits only GET+HEAD by
class. It gains:

- a `lists (...)` and a `puts (...)` group with the same classes, so the
  line shows where LISTs and PUTs go;
- finer `apps` classes for Tier 1: `apps-flat` (a `ListObjectsV2` with
  prefix exactly `apps/` and no delimiter), `apps-records`
  (`.../instances/`, `.../sidecars/`), `apps-config`
  (`.../instances-config/`), `apps-logs` (`.../logs/`, `.../errors/`),
  and `apps` for the rest; `dbreads` for `db-reads/`;
- a `data` class: requests whose input `Bucket` is not the deployment
  bucket. The process registers its deployment bucket name with the meter
  once at start (`s3meter.SetDeploymentBucket`), so the data-bucket stores
  built by `NewS3StoreIn` (hadepartures_wiring.go, seedwiring.go,
  relocatepass.go, cmd/console/main.go) need no change **(builder 7)**;
- a `litestream` label: `s3meter.Label("litestream")`, its own
  middleware (`addMeter` dedups on its count ID, so the label cannot ride
  it), on the lease's Litestream client only (lease/endpoint.go:149). The
  line reports labelled requests as their own group, so Litestream's
  `instances/<host>/` listings are told apart from the moves pass's.

The middleware reads `Bucket`, `Delimiter` and `Prefix` from the input it
already inspects; nothing new is wrapped. `TestEveryS3ClientIsMetered`
extends to the label on the Litestream client.

## 4. Approaches considered

- **Delimiter walks instead of flat walks.** As expensive as the flat walk
  on flagship (§0); rejected as a fix on its own. Used only per moved app
  (§3.3).
- **Part 2's domains rule: reuse the whole listing while no app scope
  moved.** Simple, but one app scope moving every few minutes (§0) would
  defeat it most passes. The per-app refresh keeps the same fence and
  survives a busy index.
- **A `ReadGate` with a per-scope max age for the domains index.** Every
  scope would come due every 30 minutes, ~300 apps × 1-2 LIST, more than
  one flat build. The index ages as a whole instead.
- **Putting the overlay listing or canary pointers in the record view.**
  Every box's view would pay for them at every backstop (302 apps × 48 ×
  7 boxes), more than they cost today. Only the readers that need them
  keep them.
- **Slowing the loops.** Lowers cost without lowering it per change, and
  delays mints and expiries. Rejected.

## 5. Testing

Per-item witnesses on part 3's counting store (`requestwitness`), in
`internal/console/request_witness_test.go`,
`internal/host/request_witness_test.go` or the package's own file, cold
and warm idle:

| Reader | Pin (warm, idle) |
|---|---|
| expiry pass | 1 LIST + 1 GET per non-restoring temporary row; a bucket of only markers walks fully and reports no evidence; an empty bucket reports no evidence |
| `SyncExec` with the index (armed) | 0 `instances-config/` LIST; after a write to the app scope and a poll, 1; at max age, 1 |
| domains reconcile (armed) | 0 `apps/` LIST with nothing to do; one moved app with nothing to do: ≤ 2; a purged app's scope still in the index: 0 after its first refresh; build or a pass with a mutation: the flat walk; disarmed: the flat walk every pass |
| trash sweep (complete view) | 0 LIST, 0 marker GET; an app with only a marker and `logs/` is nominated |
| log prune | 0 `ListDirs` for an app inside both limits; 1 for an app over the cap |
| db-reads pass at minute 5 | 1 LIST |

Behaviour tests:

- Domains: a canary pointer held by the index, deleted with its bump
  lost, then a static upstream becomes ready: no mint (the plan goes live)
  **(codex 3)**. An app moved to account B with its bumps lost while a
  route is stamped A: the platform domain is minted under B and no A host
  exists after the backstop **(codex 2)**. A pointer deleted with the bump
  delivered: retired. A trashed app's canary route retires as today. A
  new app's route with its bump lost: not stamped ops. A plan with no
  mutation: zero `apps/` LIST. A refresh failure: the next pass walks
  flat and rebuilds. An index older than the backstop builds before use.
  Every planned-mutation case is also run against today's flat pass and
  must give the same registry.
- Config: an overlay written with its bump lost is delivered at max age;
  an overlay deleted: the next pass renders the group merge after a live
  listing; delete, failed file write, recreate with bumps lost: the file
  keeps the overlay **(codex 1)**; a listing failure leaves the file and
  is not cached.
- Log prune: a store that commits an upload and returns an error, near
  the cap: the next prune lists and drops **(codex 4)**.
- Expiry: a row whose marker read fails is skipped this pass, not
  settled; a malformed marker counts as present.
- Meter: a flat `apps/` list counts as `apps-flat`; a data-bucket request
  counts as `data`; a Litestream request carries its label.

## 6. Rollout

- One branch, items in §3 order, §3.7 first so each later item's drop is
  visible in the line on dev. Each item a reviewed commit with its
  witness.
- No new objects, no new switch: §3.2 and §3.3 ride
  `CARLOS_CHANGE_INDEX=read`, already set on every flagship box and the
  console. §3.1, §3.4, §3.5 are unconditional (§3.4 needs the console's
  view, which is armed; without it the sweep lists as today).
- The census: every slice runs `make census-card` and gets a card for
  every changed unit and envelope it reports, approved by the
  cross-model reviewer. Expect changes in `domains`, `appconfig`,
  `release`, `host`, `dbreads`, `lease` and `s3meter`; the console
  binary's own packages are outside the census
  (provision/census_scope_test.go) **(codex R2-4)**.
- Release after part 3 (part 3 first, so its numbers are a baseline);
  roll dev, then flagship.

## 7. Expected effect and proof

| Item | LIST/day today | After | $/day saved |
|---|---|---|---|
| §3.1 expiry | ~115k | ~0.3k (+ ~288 GETs per temporary row) | 0.57 |
| §3.3 domains | ~105k | ~20k | 0.43 |
| §3.2 overlays | 82k (less after part 3) | ~15-40k | 0.2-0.35 |
| §3.5 log prune + db-reads | 46k | ~25k | ~0.1 |
| §3.4 trash sweep | ~10k | 0 | 0.05 |
| **Total** | **~358k** | **~60-85k** | **~1.35-1.5** |

Proof, in order:

1. Dev: the hourly `s3 requests` line on the console and on each box shows
   `apps-flat` LIST requests at about two walks' worth of pages an hour on
   the housekeeper (dev's page count × 2, plus retries and any live
   passes) and 0 elsewhere outside a start; the domains loop logs one line
   per build and per live pass, so walks are counted directly
   **(codex 5)**; `apps-config` at about one listing per app per hour per
   box from the adopt run, plus at most two per app per hour from the
   agent when idle **(codex R2-2)**.
2. Flagship, first full day after the roll: the IE console's and annie's
   lines summed over 24 hours against §0's rows.
3. Cost Explorer `ListBucket` by day against the 2026-11-27 baseline
   (~1.2M), allowing for part 3's own effect, which the part 3 lines
   measured first.
4. The `litestream`, `data` and `apps-records` groups give §1.4 its
   numbers; if they add up to more than ~$1/day, a part 6 spec takes them.

## 8. Decisions for Paul

None needed to build. Two defaults to confirm at review: the backstop for
the domains index stays 30 minutes (one 402-page build each time; an hour
would save another ~10k LIST/day), and `sweepDemoStrays` stays as it is
until measured.

## 9. Review log

- Builder check (Opus subagent, 4708e66d): 2 blockers, 6 gaps, 4 nits, all
  accepted in rev 2 and marked **(builder N)**.
- Round 1 (Astra, 7af4f03c): NOT READY, 3 P1 + 2 P2, all accepted.
  P1s: codex 1 (config: cached absence rewrote a delivered overlay),
  codex 2 (domains: cached no-op stamp authorised a mint), codex 3
  (domains: cached pointer minted a retired canary). Fault family for 2
  and 3: index-derived effects; for 1: cached absence deciding a write.
  One rule answers all three: a cache certifies only "nothing to do"
  (A1, §3.2, §3.3). P2s: codex 4 (ledger after an uncertain upload),
  codex 5 (meter proof in walks, not pages).
- Round 2 (Astra, 44ed01f2): READY AFTER FIXES. All five round 1
  findings resolved. Four P2s, applied in rev 4 without another round
  (AGENTS.md rule 1): codex R2-1 (plan seams: conditional delete,
  journal read, purge-request store writes, a zero-write witness), R2-2
  (overlay gate is shared; budget by cause, not by caller), R2-3 (trash
  sweep cooloff is the 30-day `TrashCooloff`), R2-4 (census covers every
  changed package, not the console's). Review closed at round 2.
