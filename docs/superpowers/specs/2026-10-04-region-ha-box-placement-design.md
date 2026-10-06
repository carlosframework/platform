# Region HA, spec 1: placing an instance on a box

Design, 2026-10-04, **rev 4.2**. DRAFT. Nothing here is built.

Rev 4.2 answers Astra round 5 (`CODEX-FINDINGS-REGION-HA-5.md`, A5-1).
Rev 4.1 answers Astra round 4 (`CODEX-FINDINGS-REGION-HA-4.md`,
**A4-n**). Rev 4 answers Astra round 3 (`CODEX-FINDINGS-REGION-HA-3.md`, **A3-n**,
plus the A2-5, A2-7 and A1-1 residuals). Rev 3 answered Astra round 2 (`CODEX-FINDINGS-REGION-HA-2.md`, cited
**A2-n**, plus the round 1 findings it marked partly resolved). Rev 2
answered round 1 (`CODEX-FINDINGS-REGION-HA-1.md`, **A1-n**). Every
finding is accepted; §13 maps each to its section.

This is the first of four specs that give each region high availability
and autoscaling:

1. **Box placement** (this spec). With several boxes in a region, the
   host lifecycle claim names the one box that runs each instance, and
   every box, edge and activator follows the claim.
2. **Placement policy.** Which eligible box a new or displaced instance
   goes to.
3. **Failover.** A dead box's instances are re-placed onto the region's
   survivors.
4. **Autoscaling.** A region's boxes are an Auto Scaling group that grows
   on demand and shrinks by draining.

It builds on two specs still in review, and asks them for changes (§9):

- the host lifecycle claim, rev 6.3 (`design-replica-ownership`,
  8faa89a4), cited as **claim §n**;
- move-any-app (`design-moves-any-region`), cited as **moves §n**. Rev
  7.5 (cdc98845) is the last committed revision. **Rev 7.6**, which adds
  the level-0 anchor that relocation's install relies on (A2-1), is an
  uncommitted draft in the moves worktree as of 2026-10-04; its model
  half is committed at 29245f69. Citations of rev 7.6 are to that draft
  until it is committed, and the plan pins the commit (A4-3).

It also builds on nearest-region (on main since 3f4a9bfd), whose box
evidence in the edges file is how a console knows which boxes a region
has.

## 0. Rulings (Paul, 2026-10-04)

| # | Ruling |
|---|---|
| H1 | **The proof that a box is dead is that AWS terminated it.** Each region's boxes run in an Auto Scaling group with health checks. When the group terminates an unhealthy box, a region placer that has only read-only AWS rights sees `terminated` and re-places the box's instances. The console still holds no EC2 rights. This replaces M16 / claim §7.2's operator-only declare-lost **for terminated boxes only**; a `stopped` box stays manual. It also replaces fleets D7's "no automatic reaper" for platform boxes. Lease expiry is still never proof (CC5). |
| H2 | **Shape the claim now.** The HA specs cite the claim rather than invent a second primitive, and send the claim and moves sessions the exact changes they need (§9) before those specs are finalised on a one-box-per-region assumption. |
| H3 | **About one second of data loss, written down.** Litestream keeps shipping asynchronously. Writes that had not reached S3 when a box died are lost, and the docs and console say so. |
| H4 | **Placement policy: capacity plus soft spread.** Among eligible boxes, choose the one with the most headroom. Prefer a box that runs no other instance of the same app, but never refuse placement for that reason. If no box is eligible, the instance waits as `unplaced` and an operator is alerted. (Spec 2.) |
| H5 | **Each region's minimum is configurable: 1 by default, 2 where HA is sold.** Scale-out is automatic on low headroom. Scale-in is automatic too, but only after the box has been drained into the region's other boxes. (Spec 4.) |
| H6 | **File durability follows the paid plan.** Continuous sync on the top plan, periodic snapshots on the bottom one. The platform exposes this as a per-app setting (§5.6) and Carloku maps its plans to it. Platform-managed files (`instance.key`, `report.token`, `<host>.env`) sync continuously on every plan. |
| H7 | **Ticks are at-least-once.** A delivery that ran on a dead box but whose bookkeeping did not reach S3 may run again. Documented; apps that need exactly-once guard it themselves. |
| H8 | **`files_durability` defaults to `snapshot`** for apps with no setting. |
| H9 | **The reconcile sweep is 10 minutes** (§5.3). |

Standing rulings this spec keeps:

- One writer: a home-run instance runs on exactly one box (claim C4,
  multi-region ingress, sidecar members).
- Placement targets a region and pool, never a named box (fleets D5).
  An operator or a customer still cannot pin an instance to a box; only
  the placer chooses.
- The console is the single control-plane writer and holds no EC2 rights
  (claim §7.2).
- A box must hold the deployment's secrets key to receive instances (R9),
  and every box reconcile would admit in a region must qualify
  (nearest-region F2).
- Unreplicated state on a dead box is lost, and we say so.

## 1. Why

Today a region is one box. Placement is per region: a bucket record has
`Region` and `Pool` and no box (`internal/provision/provision.go:39`).
Every box whose `CARLOS_REGION` matches mints the route
(`internal/provision/reconcile.go:335`, called at `:799`). Nothing
enforces "exactly one box": `reconcile.go:179` states it as intent only.

A second box in a region would break three things:

1. **Both boxes run the instance's route.** The S3 lease (`lock.json`,
   15-minute TTL, `internal/lease/lease.go:37`) stops them running at
   once, but whichever box a request reaches wins.
2. **Both boxes claim the host to the edges.** The home map breaks the
   tie by sorted box name, with no liveness (`foldHomes`,
   `internal/edge/homemap.go:538`, collision at `:582`),
   so a dead box that sorts first keeps winning.
3. **A box can serve a stale local copy.** The activator trusts a local
   database as the warm cache because "on one box … the local copy can
   only be what we ourselves checkpointed" (`internal/activator/activator.go:1127`).
   With two boxes taking turns, that is false.

And when a box dies, its instances stay down. EC2 auto-recover brings
back the same machine, if it can (`infra/modules/region-host/main.tf:497`).

## 2. Words

- **Box**: one platform host machine. Not a customer fleet box; fleets
  keep their own mechanism and are out of scope.
- **Box id**: the name the claim uses for a box. For a box launched by
  an Auto Scaling group it is its EC2 instance id
  (`status.InstanceID()`, `internal/status/instanceid.go:37`), which AWS
  never reuses. A box that predates this spec keeps its label
  (`status.Label(machine-id)`). Either way the id is bound to one AWS
  instance by a **box record** (§5.1), never by an edges file.
- **Executor**: the one box the claim's `op.exec` names for a host.
- **Relocatable host**: an exec-backed instance or a sidecar, whose whole
  start state is in S3 or rendered from its record (HA5). Unit- and
  socket-backed routes (the console, platform services) are **not**
  relocatable: their unit definitions live outside the record. They stay
  on their box, as today (A1-8).
- **Eligible box**: a box with a verified box record (§5.1) that is fresh
  (nearest-region F1), reachable, hosting, serves the instance's pool,
  accepts inbound, holds the secrets key (R9), publishes the HA
  capability (§8), is not draining, and is not on the claim's `lost` list.
- **Region placer**: one box per region, chosen by the existing lease
  election, that runs relocation recovery, failover (spec 3) and drain
  (spec 4). Its election lease only decides who acts, never what is true.
- **Relocation**: changing a host's executor to another box **in the
  same region** (§5.8). A move changes region; relocation does not.

## 3. Invariants

**HA1. The claim names the executor.** A relocatable host runs only on
the box its claim's `op.exec` names. This is claim C4 unchanged. What
changes is that `op.exec` may now name any eligible box in the record's
region, not "the region's box".

**HA2. Region equality never admits.** The activator, config sync,
release adoption and timers act for a host only on its executor, or on a
participant in the phase that permits it (§5.8). Being in the right
region is necessary, never sufficient (claim C4 says this already;
today's code does not do it).

**HA3. A local copy is trusted only if it is the current installation,
completely installed.** Authority (`active_stamp`, claim §6.4) and
evidence (an installation-complete marker, §5.5) are separate. A box
skips restore only when both match the claim's `holder.stamp` and
`holder.generation`.

**HA4. Edges follow the newest installation.** When two edges files claim
one host, the edge believes the one carrying the higher `holder.stamp`.
Stamps only increase (claim `gen`), so a dead box's stale file always
loses to its successor's, with no liveness rule.

**HA5. Everything a relocatable host needs to start is in S3.** The
database, files directory, env files and timer state are under the
incarnation's `holder.location` in the current generation, or are
rendered from the record (config, release). Nothing needed to start it
lives only on the box running it.

**HA6. The executor changes only by a claim operation.** Create, a move,
or a relocation (§5.8). Each changes `op.exec` in a CAS that cites stop
evidence (claim §6.1) or a termination fence (§5.9), and makes a fully
populated new generation current with a new stamp.

**HA7. Termination evidence is bound to the executor.** A fence counts
only if the terminated instance is the one the executor's box record
names, in the deployment's own account and the region's own AWS region
(A1-1).

## 4. What stays the same

- A region with one box behaves exactly as today, and every new rule
  holds trivially there.
- Static sites and public addr routes still run on every box
  (`everywhereClass`, `reconcile.go:202`). Only relocatable hosts gain an
  executor that can change; unit- and socket-backed routes keep theirs.
- Customer fleets keep their binding stamps (`internal/host/fleetbind.go`)
  and per-request fallback (`internal/edge/edge.go:2432`).
- The ingress model: any edge serves any app and backhauls home-run
  hosts to their box (multi-region ingress). This spec changes which box
  is "home", not how backhaul works.
- Latency steering and ingress for boxes that come and go are spec 4.

## 5. Design

### 5.1 Box identity, box records and evidence

**The box record (A1-1).** Before a box may be named by any claim in a
multi-box region, it writes, create-only:

    control/boxes/<box id>.json

```json
{
  "v": 1,
  "box": "i-0abc…",
  "identity_document": "<base64 IMDS instance identity document>",
  "identity_signature": "<base64 PKCS7 signature from IMDS>",
  "written_at": "<RFC3339>"
}
```

- The identity document is AWS-signed and names `accountId`, `region`
  and `instanceId`. Every reader verifies the signature against AWS's
  published certificate for the region, and checks that `accountId` is
  the deployment's account and `region` is the box's region. A record
  that fails is ignored and alerts.
- For an Auto Scaling box, `box id == instanceId`, checked. Nothing
  else is needed: the signed document authenticates the whole id.
- **A legacy box's label is not authenticated by AWS (A1-1 residual).**
  The signed document proves which instance wrote the record, not that
  the writer is entitled to the label. So a legacy record is admitted
  only with an operator's binding, `carlos ops box bind <label>`, run
  with the operator's own AWS credentials. It checks that:
  - the record's signed `instanceId` equals the instance id that the
    region's tofu state records for its `region-host` module (the
    module's `instance_id` output);
  - the label is the one already named in that region's claims
    (`touched.boxes`, `inventory`) and edges file.

  The command writes a second object, `control/boxes/<label>.bind.json`:
  `{"record_version_id": "…", "record_sha256": "…", "instance_id": "…",
  "tofu_instance_id": "…", "operator": "…", "at": "…"}`. It names the
  exact box record version it vouches for, so it can't be reused for a
  different record.
- **Who may write what is enforced by S3, not by convention (A3-3).**
  The control bucket's policy (§6):
  - denies `PutObject` on `control/boxes/*.bind.json` to every principal
    except the deployment's operator roles;
  - denies `PutObject` on `control/boxes/*` without
    `s3:if-none-match: *`, so neither a record nor a bind can be
    replaced;
  - denies `DeleteObject` and `DeleteObjectVersion` on
    `control/boxes/*` to every principal, so neither can be removed to
    make room for a rebinding.

  A box can therefore write its own record once, and never a bind. A
  legacy record without a bind that names its exact version is not
  verified. All of this happens before any second box joins its region
  (§8).
- The record is never rewritten. A box id whose record does not verify
  is never eligible, and a claim naming one is never relocated
  automatically: an operator resolves it.

**Edges file fields.** Each box's edges file
(`internal/host/edgesfile.go:157`) gains:

```json
{
  "box_id": "i-0abc…",
  "capabilities": ["region-ha-1"],
  "draining": false,
  "headroom": { "mem_free_mib": 2210, "disk_free_mib": 31200, "awake": 14 }
}
```

- `box_id` must equal the box record's id; a mismatch makes the box
  ineligible. The edges file is evidence of liveness and configuration,
  never of identity.
- `capabilities` gates multi-box admission (§8).
- `draining` is set through the box by the placer (spec 4).
- `headroom` is the input to spec 2's choice. Spec 1 publishes it only.

The console already reads these files with freshness
(`internal/console/instancesplacement.go:93`). Nearest-region's
`regioncandidates.go` keeps deciding which **regions** are eligible.
This spec adds `eligibleBoxes(snapshot, boxRecords, region, pool)`,
which returns the boxes, applying the predicate one box at a time
(nearest-region `TestEligibilityNeverCombinesBoxes`).

### 5.2 Create names a box

Claim §5.1 step 4 becomes: CAS `op` to `serving` and set `exec` to
`choose(eligibleBoxes(region, pool), app)` (K1).

- Until spec 2 lands, `choose` is: the eligible box running the fewest
  claimed hosts, preferring one that runs no other instance of the app,
  ties broken by box id. It is a pure function over the snapshot and the
  claims the console already holds, and it is unit-tested alone.
- No eligible box: the create fails with today's "region has no box
  that can take this" refusal (nearest-region). Spec 2 adds the
  `unplaced` state for re-placement, where refusing is not possible.
- The choice is recorded only in the claim. The record keeps `Region`
  and gains no box field, so a record still describes residency, not
  placement.
- A move into a multi-box region chooses its target box the same way,
  in its start CAS (K10).

### 5.3 Reconcile: executing rows, held rows, former rows

Reconcile distinguishes three cases for a relocatable host in its region
(A1-6). Each is decided by a fresh claim read.

| The claim names this box as | Row |
|---|---|
| `op.exec`, op `serving` | mint or keep `ready` |
| a participant whose phase's row column (§5.8 table; moves §9.6) says `ready` | keep `ready`. This is the relocating source in `starting`, and in `releasing` until its admission fence closes (A2-3) |
| a participant whose phase's row column says held | mint or keep held, never `ready` |
| neither, and no open obligation of its own for the host | **drop the registry row**, and nothing else |

A box that still owes the host a `park-local` obligation keeps its row
held until that obligation is done, so the guard and inventory it needs
stay addressable.

- Dropping a former executor's row is a registry change only. It never
  touches local files: that is the operation's `park-local` obligation
  (§5.8 step 6) under the host guard. This is a new rule (K11), separate
  from the stale-hold rule (claim §8, CC10), which only reopens a hold on
  the current executor.
- **When reconcile reads claims.** The safety gate is the activator's
  fresh claim read at every spawn (claim C4), not reconcile. So
  reconcile reads a host's claim when it would mint a row, and re-checks
  the rows it keeps on a slow sweep, every 10 minutes. This is a stated
  exception to C4's "reconcile's decision to keep a row" (K11): a kept
  row that is stale for up to 10 minutes can route a request to this box,
  where the activator refuses to spawn. Reading every claim on every
  pass would cost about $2.30 a day per box at 2,000 hosts on 30-second
  passes.
- **Prompt changes.** The placer bumps the region's control serial after
  each executor CAS, so both boxes reconcile at once and re-read the
  claims of the hosts they hold or would mint.
- A claim read error keeps an existing row and mints none (claim C6).

### 5.4 Edges and the home map

- The edges-file pass (`edgesFilePass`, `edgesfile.go:272`) publishes a
  host as `home` (`:326`) only when this box is its executor, and adds
  the installation's stamp:
  `"hosts": {"shop.bab.oncarlos.com": {"role": "home", "stamp": 41}}`.
- The home map (`foldHomes`, `homemap.go:538`) resolves a host claimed by two files to
  the higher stamp (HA4).
- **Unstamped entries.** Before §8's gate opens, every region has one
  box, so there is no conflict to resolve. After it opens, every box
  publishes stamps, and an unstamped entry for a host that some file
  carries stamped is ignored. Two unstamped entries keep today's sorted
  rule and alert, because they mean the gate was bypassed (A1-9).
- The edge never reads claims on the request path.

### 5.5 The activator's local copy

**The installation-complete marker (A1-5).** After a box has made an
installation's data durable (database restored and fsynced, files
applied to the manifest's sequence, timers imported), and only then, it
writes and fsyncs:

    <DataDir>/.installed/<host>.json
    {"incarnation": "…", "generation": "…", "stamp": 41,
     "db_marker": "<the moves generation marker>", "files_seq": 1882}

The warm-cache path (`activator.go:1127`, `backend_exec.go:265`) skips
restore only when, under the host guard and against a fresh claim read:

- the local stamp record's `active_stamp == holder.stamp` (authority);
- the marker's `incarnation`, `generation` and `stamp` match the claim,
  and its `db_marker` matches the database's generation marker
  (evidence).

Anything else, including a missing marker, restores from S3. A box that
crashes mid-install therefore has authority and no evidence, and
restores. Retirement (claim §6.3) parks the marker with the rest of the
host's local state. The comment's one-box argument is replaced with HA3.

### 5.6 Host files reach S3, in order

Moves carry the files directory (F4) and `<host>.env` (F6) as a sealed
archive taken from the live source (moves §6.1, §8). A dead source can't
produce one, so HA5 needs them in S3 already.

**The setting.** An app's manifest gains `files_durability`:

- `continuous`: a changed file is published within about one second
  of its **first** unpublished modification, whether or not the app has
  closed it (A2-5):
  - **Watches.** inotify `IN_MODIFY`, `IN_CLOSE_WRITE`, `IN_MOVED_*`,
    `IN_CREATE` and `IN_DELETE` on every directory of the tree, added
    recursively as directories appear.
  - **Deadline.** The first modification of a file arms a one-second
    deadline. Later writes do not push it back. A file still being
    written is published at the deadline, then again at the next one.
  - **Overflow.** `IN_Q_OVERFLOW`, or any watch that can't be added,
    triggers an immediate full scan, comparing size, mtime and inode with
    the last published state.
  - **A consistent image.** The uploader reads the file, then checks that
    size, mtime and inode are unchanged. If they changed, it retries
    within the deadline. A file that never holds still for a read is
    still published **at every deadline**, as the last image read, and
    flagged as possibly torn. It never waits for a scan (A2-5 residual).
  - **Missing coverage.** While any directory has no working watch
    (overflow, a watch that can't be added, the watch limit reached), the
    publisher **polls** that subtree once a second, comparing size, mtime
    and inode, until the watch is restored. Polling is reported as a
    box metric, and alerts if it lasts an hour. The files directory is
    not a database: apps that update a file in place must expect a torn
    image after a failover, and the docs say so. The instance database is
    Litestream's.
  - **Repair.** A full scan every 10 minutes catches anything a watch
    missed. It is repair, never the path a change waits on;
- `snapshot`: the whole directory is published every
  `files_snapshot_interval`, default 15 minutes.

Carloku maps its plans to this (H6). Apps with no setting get
`snapshot` (H8).

**Always continuous, whatever the setting:** `instance.key`,
`report.token`, `<host>.env`, `<host>-sidecar.env`, and the host's wake
state (§5.7: timer rows, the route's `NextDue` and `Replication`). They are small, and losing them is what kept kpmg down for
1h54m (moves §1.2).

**Ordering (A1-4).** Object versions do not say which update wins, so
nothing is ever overwritten and one manifest decides.

- **Objects are immutable.** Each upload goes to a new key,
  `<holder.location>/files/<generation>/objects/<seq>-<sha256>`, written
  create-only. A stalled upload that completes late creates an object no
  manifest names.
- **One sequence per host.** The executor numbers every local mutation
  (write, rename, delete) with a monotonically increasing `seq`, kept
  under the host guard and recovered from the manifest on restart.
- **The manifest** is one object,
  `<holder.location>/files/<generation>/manifest.json`, replaced only
  with `If-Match`:
  `{"seq": 1882, "base": "snapshots/0004.tar", "base_seq": 1700,
  "entries": {"<path>": {"object": "objects/1881-…", "seq": 1881} |
  {"deleted": true, "seq": 1874}}}`.
  A delete is a tombstone entry, never an S3 delete. The manifest is
  published only after every object it names is durable, and its `seq`
  only increases, so a late manifest write fails its `If-Match`.
- **Snapshots** are sealed archives taken at a mutation boundary: the
  executor records `base_seq` before reading the directory, and
  mutations after `base_seq` go in `entries`. A snapshot becomes the
  base only through a manifest CAS. Older snapshots and unnamed objects
  are reaped after a day.
- **Restore** reads the manifest once, then fetches its base and entries
  by the exact versions it lists (claim C3). Nothing else in the prefix
  is read.
- **Release flush.** A box giving up a host publishes every pending
  mutation, **whatever the app's setting**, before its stop evidence
  (§5.8's release sequence).

A `snapshot` app's files can be up to the interval older than its
database after a failover, and the console says so on the app's
Overview.

**Moves.** A move keeps its sealed archive at the cut (moves §8), and
installs a fresh manifest in its new generation (K8).

### 5.7 What a new executor rebuilds

| State | How the new box gets it |
|---|---|
| Database | restored from the pinned recovery set (§5.8) into the new generation |
| Files directory, env files | the manifest (§5.6), pinned |
| Wake state | the host's timer rows, as `Registry.ReplaceTimers` rows (moves §9.4), and the route's `NextDue` and `Replication` (moves §6.2), published continuously as one entry under the manifest (A1-7) |
| `<host>.config.env` | rendered for the held row (moves §9.1), needs the secrets key (R9) |
| Release | materialized for the held row (moves §9.2) |
| Certificates | the cert mirror's boot refresh (on main) |
| Registry row | reconcile, once the claim names this box (§5.3) |
| Inventory | written by the new box before it first materializes state (claim §6.3) |

**Wake state (A1-7).** The executor publishes the host's wake state as
an always-continuous entry in the manifest whenever any of it changes:
- its timer rows (active rows and their bookkeeping, moves §9.4's
  canonical digest), on a registration, a delivery or a rearm;
- the route's `NextDue`, the app's own next wake
  (`activator.go:2019-2030`), whenever the activator sets it;
- the route's `Replication` mode.

The new executor sets `NextDue` and `Replication` from it, as a move's
landing does (moves §7.6). A once-timer the app registered is
therefore in S3 within about a second of the app being told it
succeeded. On install the new box imports the timer rows with
`ReplaceTimers`, preserving `next_at`, `due_at`, `attempts` and
`registration`.

- An occurrence that fell due while the host had no executor fires once
  when the new executor imports it: the converger catches up from the
  imported `next_at`, not from `Next(now)`.
- A delivery that ran on the dead box but whose bookkeeping did not reach
  S3 runs again. Ticks are documented as **at-least-once** (H7).

### 5.8 Relocation

A new claim op kind, `relocating` (K2), from `serving` only, for a
relocatable host, within one region. Its intent names
`{from, to, reason, generation_from}`, where reason is `drain`,
`rebalance` or `failover`.

**Phases (A1-3).** Each is a claim CAS, conditional on `op.id` and the
ETag. The recovery owner for every phase is the region placer, which
replays from the claim alone (claim C2).

| Phase | Who acts | `op.exec` | Rows (§5.3) | May spawn |
|---|---|---|---|---|
| `starting` | placer writes intent; `from` (if alive) and `to` write execution leases | `from` | `from` ready; `to` held | `from` only |
| `releasing` | `from` runs the **release sequence** (below). Or, for failover, the placer writes the termination fence (§5.9) | `from` until evidence | `from` ready until its admission fence closes, then held; `to` held | `from`, until its admission fence closes |
| `pinning` | placer lists the recovery set in `generation_from` and journals exact versions (below) | `none` | `from` held (if alive); `to` held | nobody |
| `installing` | `to` restores the pinned set into a new generation `G'`, applies the pinned manifest, imports wake state, and writes `G'`'s replication baseline (below) | `none` | `from` held (if alive); `to` held | nobody |
| `installed` | placer CAS: `exec: to`, `holder.generation: G'`, `holder.stamp`: this CAS's `gen` | `to` | `from` held until its obligation; `to` held | `to` (probe only) |
| `probing` | `to` probes (moves §7.7, same region), within the probe deadline | `to` | as `installed` | `to` (probe only) |
| `probe-failed` | `to` runs the release sequence for `G'` (below) | `none` | as `installed` | nobody |
| `serving` | placer CAS back to `serving`; `from` gets a `park-local` obligation unless terminated | `to` | `to` ready; `from` held until its obligation is done, then dropped | `to` |

**The release sequence (A3-2).** Whenever a live box gives up a host,
the source in `releasing` or a failed target in `probe-failed`, it does
these in order, journaling each:

1. **Stop every writer (A4-1).** Close admission, drain spawn attempts,
   drain in-flight timer deliveries (moves §9.4), then stop the host's
   process tree and wait for it to be empty: the per-host cgroup's
   `populated 0` and no member processes. The database, WAL and SHM
   files may still be held, but **only** by the box's own replicator for
   this host, identified by the agent's pid and the replicator's own
   descriptors (A5-1). Any other holder fails the step. From here nothing
   but the replicator can touch the database, and nothing at all can
   change files or wake state.
2. **Flush the database:** final checkpoint and `SyncAndWait`, then
   record the **final TXID** `N`, the `MaxTXID` of the newest level-0
   file (moves rev 7.6 §5.1 step 1).
3. **Publish every pending file and wake-state mutation**, whatever the
   app's `files_durability`, and record the manifest's final `seq`.
4. **Finish stop evidence:** close the replicator (`DB.Close`) and the
   file publisher, then run claim §6.1's **unrestricted** check: no
   holder at all of the database, WAL or SHM files in `/proc/*/fd`, and
   every other condition. Only now is the release complete.

Because step 1 empties the process tree first, the positions recorded in
steps 2 and 3 really are final.

The journal entry is `{"released_by": "<box>", "generation": "<G>",
"final_txid": N, "manifest_seq": S}`, and `pinning` refuses to pin less
than it.

**The pinned recovery set (A1-2).** In `pinning`, the placer lists
`generation_from` and journals the exact object versions that make up the
database (latest snapshot and the LTX files after it) and the manifest
version, files and timers included.

- **After a release sequence** (drain, rebalance, probe failure): the set
  must reach the journaled `final_txid` and `manifest_seq`. If the listing
  has not caught up, `pinning` waits; it never pins less than what the
  releasing box flushed.
- **Failover:** the placer pins after the fence plus 30 seconds, so
  requests S3 had already accepted from the terminated box have
  completed. Whatever did not land is the H3 loss window.

**Populating the new generation (A1-2, A2-1).** `installing` restores
from the pinned versions, never from "the current generation", and
writes `G'`'s **replication baseline** before `installed`, exactly as a
move's install does (moves rev 7.6 §5.1 steps 2 and 7):

- a full snapshot of the restored database at its final TXID `N`;
- the **level-0 anchor**, one level-0 LTX file `[N, N]`. The pinned
  Litestream derives a box's replication position from the newest remote
  level-0 file. A generation holding a snapshot and nothing at level 0
  restarts at TXID 1, and a cold restore from the snapshot then skips
  every later write (moves rev 7.6 R5-1);
- a manifest naming the files, env and wake state;
- verification of all three by a fresh read before the `installed` CAS.

The test is the moves one, run for relocation: relocate, write,
replicate, terminate the new executor, cold-restore, and check that every
replicated write is present (`internal/sim/litestreamfacts`). Moves §5.1 forbids restoring another
generation **as** the installed one; relocation instead builds `G'` from
a pinned set and only then makes `G'` installed, which is the move
landing's shape (moves §7.6) within one bucket. Late writes from the old
installation land in `generation_from`, which nothing admitted reads
again (claim C3a within one incarnation, moves §5.1).

**The no-reinstall boundary (A1-3).** Once the `installed` CAS succeeds:

- nobody restores `G'` again: replay from `installed` or `probing` goes
  forward (probe, then `serving`), never back to `installing`;
- `to` writes its installation-complete marker (§5.5) before its probe
  spawns;
- a worker that paused before `installed` and resumes revalidates the
  phase under the host guard and stops.

Replay from `installing` (before `installed`) discards `to`'s partial
local state (retire-artifacts, claim §6.4) and installs again from the
same pinned set. Nothing has served from `G'` yet, so nothing is lost.

**Exclusion.** Only `to` installs, holding the replica lease on `G'`;
the placer is the only claim writer for this op, under its election
lease, and every CAS is conditional on `op.id` and the phase.

**Replacing a participant (A2-2, A2-7).** The claim allows a new
operation only from `serving`, so relocation defines its own exits
(K2). Each is one CAS, conditional on `op.id` and the phase, that cites
its evidence and names the replacement `to'`. Every rule that applied to
the phase still applies, and `to'` writes its execution lease before
the op leaves that phase.

| `to` stops being usable | Evidence | The op resumes at |
|---|---|---|
| terminated in `starting` or `releasing` | `to`'s termination fence | the **same** phase. The source's release requirements are unchanged: a drain still needs `from`'s stop evidence |
| terminated in `pinning` before the pin is journaled | `to`'s termination fence | `pinning` |
| terminated after the pin is journaled, before `installed` | `to`'s termination fence | `installing` from the journaled pin, into a fresh generation `G''`. The old `to`'s partial `G'` objects are abandoned |
| terminated at or after `installed` | `to`'s termination fence | a nested failover: `generation_from` becomes `G'` (which holds `to`'s baseline and anything it replicated), from `pinning` |
| alive, but its probe fails or misses the **probe deadline** (10 minutes) | `to`'s release sequence, in `probe-failed` | a nested relocation from `G'`, from `pinning`, pinned to at least `to`'s journaled `final_txid` and `manifest_seq`, so writes made during the probe are kept. `to` is excluded from the choice for this host |

- `from` terminated during a drain's `releasing` turns it into a
  failover, with the termination fence as evidence.
- **The bound.** After two replacements of `to` in one op, the placer
  stops at the current phase's safe point (never between `installed`
  and a probe) and marks the op `stuck`. It alerts, and the op waits for
  `carlos ops host resolve <host>`. The host stays down, and the console
  says why.
- A `probe-failed` target that cannot finish its release sequence (its
  cgroup won't drain, claim §6.1, or its flush fails) also goes to
  `stuck`. Nothing moves away from
  a live box without its stop evidence.

**Cost of a drain:** one cut of a few seconds, like a move's (M2), with
no cross-region copy. Failover's gap is detection plus restore (spec 3).

### 5.9 The termination fence

A termination fence is written into the operation's journal:

```json
{"box": "i-0abc…", "instance_id": "i-0abc…", "account": "123…",
 "aws_region": "eu-west-1", "state": "terminated",
 "observed_at": "<RFC3339>", "via": "describe" | "event",
 "event_id": "<EventBridge event id, when via=event>"}
```

**What counts (A1-1, A1-11).**

- `instance_id`, `account` and `aws_region` must equal the executor's
  verified box record (§5.1, HA7).
- Only `terminated`. `stopped` and `stopping` do not, because a stopped
  box can start again with its disk; those need the operator's
  `carlos ops host resolve --declare-lost` (claim §7.2).
- A missing instance, `InvalidInstanceID.NotFound`, an API error, or a
  lookup in another account or region is **never** evidence. AWS keeps a
  terminated instance visible in `DescribeInstances` for typically under
  an hour, so absence proves nothing.

**Three ways to observe it.**

1. **The durable event.** An EventBridge rule in each region sends EC2
   "Instance State-change Notification" events with `state: terminated`
   for the deployment's account to an SQS queue (14-day retention). The
   queue's policy accepts messages only from that rule's ARN. The placer
   reads the queue; an event whose `account`, `region` and instance id
   match a box record is evidence, `via: "event"`.
2. **A direct read.** `DescribeInstances` for the instance id, in the
   region, returning `terminated` with the deployment's `OwnerId`,
   `via: "describe"`.
3. **The group's own history.** For a box launched by an Auto Scaling
   group, `DescribeScalingActivities` for the region's group: an
   activity terminating that instance id with status `Successful`,
   `via: "activity"`. AWS keeps activity history for six weeks. Spec 4
   verifies on dev that `Successful` is recorded only once the instance
   has reached `terminated`; until it is verified, this method is off.

**What is not guaranteed (A2-4).** EC2 delivers state-change events to
EventBridge on a best-effort basis, so the queue holds only events that
arrived. When all three methods come back empty, there is **no
automatic recovery**. The placer marks the box's hosts
`awaiting-evidence`, alerts at once, and keeps retrying the three reads.
The only way out is claim §7.2 unchanged: an operator's
`carlos ops host resolve --declare-lost`, which needs the instance's
terminal state (`stopped` or `terminated`) read through the cloud API
with the operator's own credentials. A CloudTrail `TerminateInstances`
record is **not** evidence (A3-1): it proves a request was made, and an
instance can stay `shutting-down` after a successful one. The console
may show it to help an operator find the instance, nothing more. If no
terminal state can be read, the hosts stay `awaiting-evidence`. That is
a liveness gap, accepted: it needs a lost event, a gap of more than an
hour before anyone looks, and a group whose history doesn't show the
termination. Absence is never evidence, at any point. Spec 3 sets how long the placer retries
before alerting, and owns the loop that reads the queue and history.

- The placer reads the state itself. It never trusts a box's own
  report, an edges file, or a box record's claims about liveness.
- A terminated instance cannot run again, so a terminated box needs no
  quarantine or `--readmit`. Its id still goes on `lost`, so any later
  file naming it is refused.
- The root volume must have `DeleteOnTermination`, so no disk outlives the
  box (§6).

## 6. Infrastructure and IAM (A1-12)

- **Box role** gains `ec2:DescribeInstances` with a condition on
  `ec2:Region`, and `autoscaling:DescribeScalingActivities` with a
  condition on `aws:RequestedRegion`, both equal to the box's region, plus
  SQS `ReceiveMessage`/`DeleteMessage` on its region's termination
  queue. Describe actions do not support resource-tag conditions, so
  deployment membership is **not** an IAM property: the verifier checks
  `OwnerId`, the region and the box record (§5.9). No `ec2:Stop*`,
  `Terminate*` or `Modify*`, and no Auto Scaling write rights.
- **Console role:** unchanged, no EC2 rights.
- **S3 (A2-6).** Two kinds of write, kept apart:
  - **Create-only** (`If-None-Match: *`): content objects and snapshots,
    `instances/<host>/*/files/*/objects/` and `…/snapshots/`, in the
    region's data bucket; box records and binds, `control/boxes/`, in the
    control bucket.
  - **Conditional replace** (`If-Match`, or `If-None-Match: *` for the
    first write): `instances/<host>/*/files/*/manifest.json` only.

  S3 enforces both in policy (A3-3): the data bucket denies `PutObject`
  on `…/objects/*` and `…/snapshots/*` without `s3:if-none-match: *`, and
  on `…/manifest.json` without either `s3:if-match` or
  `s3:if-none-match: *`. Each Deny carries
  `s3:ObjectCreationOperation: true`, so it applies to `PutObject`,
  `CopyObject` and `CompleteMultipartUpload`, never to
  `CreateMultipartUpload` or `UploadPart`, which can't carry the headers
  (A4-2). A large snapshot is uploaded in parts and completed with
  `If-None-Match: *`; the `control/boxes/` rules in §5.1 carry the same
  qualifier. The one writer, `hostfiles.Publish`, sends the
  headers and is tested against both refusals, and for a multipart
  snapshot that completes with the header and one refused without it. The control bucket's
  `control/boxes/` rules are in §5.1. Each Deny is scoped to its prefix
  only: a broad Deny on this bucket once broke every lease release. Plus
  `s3:GetObjectVersion` on the files prefix, and the claim CAS rights the
  claim spec lists.
- **Tofu:** the `region-host` module gains `delete_on_termination = true`
  on the root volume, the EventBridge rule and the queue. Moving to an
  Auto Scaling group is spec 4; spec 1 runs on today's fixed boxes and on
  a second fixed box added by hand.

## 7. Failure modes

| What happens | Result |
|---|---|
| Executor box dies, region has another box | spec 3 relocates its hosts after the termination fence. Until then: requests 503 with Retry-After. |
| Executor dies, region had one box | the Auto Scaling group launches a replacement; it wins the placer election, reads the termination event from the queue, and relocates every host to itself. |
| Box partitioned from the control bucket | it keeps serving what it serves (no execution lease while `serving`, claim §7.1). It can't take new work. The group's health check decides whether it is terminated. |
| Box alive but failing its health check | the group terminates it, then as above. Instances that were healthy lose up to H3's window. |
| A forged or confused edges file names a terminated instance | ignored: identity comes only from the AWS-signed box record (HA7). |
| Placer dies mid-relocation | the next elected placer replays from the claim (§5.8). |
| Target dies after installing | a nested failover from `G'` (§5.8). |
| Target alive but its probe keeps failing | stop evidence, then a nested relocation to another box; after two replacements, `stuck` and an alert (§5.8). |
| No termination evidence can be found | `awaiting-evidence`, an alert, and the operator's `--declare-lost` (§5.9). |
| Two files claim a host | the higher stamp wins (HA4). Two unstamped entries alert. |
| Claim read fails on reconcile | keep existing rows, mint none (C6). |
| `snapshot` app fails over | files lose up to the interval; the database loses about a second. Stated on Overview. |
| A unit- or socket-backed route's box dies | not relocated (A1-8). It comes back with its box, or by the HA ladder's restore runbook, as today. |

## 8. Rollout (A1-9)

1. **Prerequisite:** the claim and its floor are live (claim §10), and
   every host in the region has a claim (adopted under claim §9).
2. Ship §5 dormant behind `CARLOS_REGION_HA`, with capability
   `region-ha-1` published in each box's edges file once enabled. With one
   box per region, every rule is a no-op; ship it to all four regions and
   watch.
3. **The multi-box gate.** A second box may join a region only when:
   - every relocatable host there has a claim (K5);
   - every box in the region, and every edge in the deployment, publishes
     `region-ha-1` and runs at or above the HA floor;
   - every box in the region has a verified box record;
   - the region's termination queue exists.

   The HA floor joins the protocol floor (claim §10): every path that
   restores an executable (system apply, rollback, boot recovery from
   `carlos.prev`) refuses a binary below it once a region has two boxes.
   The gate is checked in `carlos system`, in the console's box list, and
   by each box at start: a box that finds a second box in its region
   without the gate satisfied refuses to mint relocatable rows and
   alerts.
4. Rehearse on dev with two fixed boxes: create spreads across both;
   drain one (§5.8) with `moveprobe` shaped like ips (moves §14.4),
   including timers and a `continuous` files app; terminate one by hand
   and run the spec 3 placer manually.
5. Then specs 2, 3, 4.

## 9. Changes requested of the claim and moves specs

For platform-1e (claim) and platform-d8 (moves). Each is needed before
those specs finalise a one-box-per-region assumption.

| # | Spec | Change |
|---|---|---|
| K1 | claim §5.1 step 4 | `exec` is the box `choose()` picks among the region's eligible boxes, not "the record region's box". |
| K2 | claim §4, §8 | New op kind `relocating` (§5.8): same region, from `serving`, with its phase table, admission and rows per phase, the `installed` no-reinstall boundary, the phase-specific replacement table (termination and probe failure), the two-replacement bound and `stuck`, and the release sequence (stop every application writer first, allowing only the box's own replicator handles; then journal the final TXID and manifest `seq`; then close the replicator and run the unrestricted holder check; for the source and for a failed target). Recovery owner: the region placer. Excludes moves and placements, as `placing` does. |
| K3 | claim §7.2, CC5 | A **termination fence** (§5.9), bound to a verified box record, is a lost-box fence, written automatically by the region placer. `terminated` only; `stopped` stays operator-only. No `--readmit` for a terminated box; it still goes on `lost`. The operator path keeps §7.2's terminal-state rule: a CloudTrail request record never substitutes for it. |
| K4 | claim §8 | Region placers (boxes) need claim CAS rights for `relocating` and for removing a terminated box's obligations. |
| K5 | claim §9 | Adoption names "the record region's serving box". With several boxes that is ambiguous, so adoption must finish while the region has one box (§8 step 3). |
| K6 | claim §2 | Box names in `op.exec`, `participants`, `touched.boxes`, `inventory` and `lost` are box ids bound by `control/boxes/<id>.json` (§5.1). A legacy label is valid only with a verified record. |
| K7 | moves §7.10 | A move whose participant is terminated mid-move takes the termination fence as M16's evidence automatically, under the same before-commit rules. Moves decides what the placer may do there; the placer only supplies the fence. |
| K8 | moves §5.1, §6.1, §6.2, §9.4 | Relocation's install uses moves rev 7.6's replication baseline (snapshot plus level-0 anchor). A box releasing a host flushes all file mutations whatever the plan. The restore contract includes the files manifest and wake state (§5.6, §5.7). Every installation, a move's landing included, publishes a manifest in its new generation so unchanged files stay recoverable after the next failure. The archive at the cut stays. |
| K9 | joint model | `internal/sim/hostlife` extends to two boxes per region: create spread, relocation by drain, termination mid-serve and in every relocation phase, nested failover, a stale edges file, a forged box id, a stale warm copy, a crash mid-install, late file uploads and late PUTs after termination. |
| K10 | moves §7.1, §7.3 | A move into a multi-box region names its target **box** in the start CAS, chosen by `choose()`. Readiness, evidence, installation and recovery are bound to that box; replacing it is an explicit fenced transition (A1-10). |
| K11 | claim C4, §8 | Reconcile's three row cases (§5.3): held participant rows, dropping a former executor's registry row without touching local state, and the 10-minute sweep as a stated exception to C4 for kept rows. |

## 10. Testing

- **Unit:** box record verification (signature, account, region,
  `box id == instanceId`, legacy binding); `eligibleBoxes` (one box at a
  time, staleness, draining, `lost`, capability); `choose` (spread,
  ties); home-map stamp resolution and unstamped entries; HA3's two
  checks; the files manifest (immutable objects, tombstones, late
  uploads, snapshot boundary, `If-Match` races); timer catch-up;
  termination-fence acceptance (NotFound, wrong account, wrong region,
  stopped, event, describe, activity, all three empty); the legacy bind
  (tofu id mismatch, label not in claims); continuous files with a file
  held open (published at the deadline), inotify overflow, a file that
  changes during its read; the create-only and replace split in
  `hostfiles.Publish`.
- **Relocation:** every row of the replacement table, the
  two-replacement bound, `probe-failed` without stop evidence, the
  source's rows through every phase, and relocate → write → replicate →
  terminate → cold restore with the level-0 anchor; a release with a
  live embedded replicator (step 1 passes with only its descriptors,
  step 4 passes only after `DB.Close`, any other holder fails step 1).
- **Integration:** two agents against one fake region, one control
  bucket: create lands on the chosen box only; the other box mints no
  row; the edge backhauls to the executor; relocate by drain through
  every phase with a crash injected at each; a stale local copy on the
  old box is not served after it becomes executor again.
- **Joint model (K9)** decides readiness, as it does for the claim and
  moves.
- **Rehearsal** (§8 step 4).

## 11. Open questions

None. Rev 4.2's three were ruled as H7, H8 and H9 (2026-10-04).

## 12. Out of scope, for the later specs

- **Spec 2:** `headroom` thresholds, soft spread across an app's
  instances, the `unplaced` state and its alert, rebalancing.
- **Spec 3:** the placer loop: election, reading the termination queue,
  relocating every host off a terminated box in bounded parallel, waking
  always-on and scheduled instances, the failover gap target.
- **Spec 4:** the Auto Scaling group per region, launch template and
  join without SSM hand steps, ingress for boxes that come and go (a
  per-region NLB with fixed EIPs, or an EIP pool claimed at boot),
  HTTP-01 certificates, steering, scale-out on headroom, scale-in by
  drain (§5.8), per-region minimum (H5).
- **Not planned:** relocating unit- and socket-backed routes (the
  console and platform services). Their HA is the HA ladder's, separately.

## 13. Astra round 1 dispositions (rev 2)

| Finding | Disposition |
|---|---|
| A1-1 P1 termination evidence not bound to identity | accepted: AWS-signed box records (§5.1), HA7, fence fields (§5.9), K6 |
| A1-2 P1 new generation never populated | accepted: pinned recovery set and `installing` builds `G'` (§5.8), K8 |
| A1-3 P1 replay overwrites an installation that has written | accepted: phase table, `installed` boundary, participant-terminated exits (§5.8), K2 |
| A1-4 P1 file update and tombstone order | accepted: immutable objects, per-host `seq`, `If-Match` manifest, snapshot boundary (§5.6) |
| A1-5 P2 `active_stamp` is not install evidence | accepted: installation-complete marker (§5.5), HA3 |
| A1-6 P2 participant rows and former executors | accepted: three row cases (§5.3), K11 |
| A1-7 P2 timers not reconstructible | accepted: timer state replicated continuously, imported with `ReplaceTimers`, catch-up (§5.7) |
| A1-8 P2 unit and socket hosts | accepted: not relocatable (§2, §7, §12) |
| A1-9 P2 adoption alone does not admit a second box | accepted: capability, HA floor and multi-box gate (§8), unstamped entries (§5.4) |
| A1-10 P2 moves target box | accepted: K10 |
| A1-11 P2 termination evidence can vanish | accepted: EventBridge to SQS with 14-day retention, NotFound never evidence (§5.9) |
| A1-12 P2 Describe permissions by tag | accepted: `ec2:Region` condition, membership checked by the verifier (§6) |
| A1-13 P3 citations | accepted: `lease.go:37`, `reconcile.go:202`, `edgesfile.go:272`/`:326` |

## 14. Astra round 2 dispositions

| Finding | Disposition |
|---|---|
| A1-1 residual: a legacy label's first registration | accepted: an operator's bind checked against the region's tofu `instance_id` output and the claims' existing label (§5.1) |
| A1-7 residual: `routes.next_due` | accepted: wake state carries `NextDue` and `Replication` with the timer rows (§5.6, §5.7) |
| A2-1 P1 snapshot-only baseline loses the replication position | accepted: moves rev 7.6's replication baseline with the level-0 anchor, verified before `installed`, and its test (§5.8), K8 |
| A2-2 P1 early target replacement skips release and pinning | accepted: phase-specific replacement table (§5.8), K2 |
| A2-3 P2 reconcile drops the relocating source | accepted: per-phase rows for both participants (§5.3, §5.8 table) |
| A2-4 P2 event delivery is best-effort | accepted: a third method (Auto Scaling activity history, verified in spec 4 first), `awaiting-evidence` with an immediate alert, and operator resolution via CloudTrail when all are empty (§5.9) |
| A2-5 P2 close and rename don't bound continuous sync | accepted: `IN_MODIFY` with a fixed one-second deadline from the first modification, recursive watches, overflow scans, a stable-read check (§5.6) |
| A2-6 P2 create-only conflicts with manifest replacement | accepted: create-only and conditional-replace writes separated, enforced in one writer (§6) |
| A2-7 P2 a live target whose probe never passes | accepted: a probe deadline, `probe-failed` with stop evidence, a nested relocation that keeps probe writes, and `stuck` after two replacements (§5.8), K2 |

## 15. Astra round 3 dispositions

| Finding | Disposition |
|---|---|
| A2-5 residual: an unstable file waits for the scan; a failed watch | accepted: published at every deadline as the last image, flagged; per-second polling while coverage is missing (§5.6) |
| A2-7 residual and A3-2 P1: probe failure skips the target's durability barrier | accepted: one release sequence for the source and a failed target, journaling `final_txid` and `manifest_seq` before stop evidence, all files flushed whatever the plan; pinning must reach them (§5.8), K2, K8 |
| A1-1 residual and A3-3 P1: the bind isn't operator-authenticated | accepted: binds name the exact record version; the control bucket's policy limits binds to operator roles and denies replace and delete under `control/boxes/` (§5.1) |
| A3-1 P1: a CloudTrail request is not compute fencing | accepted: claim §7.2's terminal-state rule unchanged; CloudTrail is a finding aid only; otherwise `awaiting-evidence` (§5.9), K3 |
| A3-3 (part): S3 can enforce conditional headers | accepted: `s3:if-none-match` and `s3:if-match` policy conditions, scoped per prefix (§6) |
| A3-4 P3: citations | accepted: `internal/host/fleetbind.go`, `edge.go:2432`, `homemap.go:538`/`:582`, `reconcile.go:335`/`:799` |

## 16. Astra round 4 dispositions

| Finding | Disposition |
|---|---|
| A4-1 P1: the release sequence flushes before stopping writers | accepted: stop and empty the process tree and timer deliveries first, then flush and journal, then finish stop evidence (§5.8), K2 |
| A4-2 P2: the conditional Deny blocks multipart preparation | accepted: `s3:ObjectCreationOperation: true` on every header Deny; multipart completion carries the header; tested (§6) |
| A4-3 P3: 29245f69 is not moves rev 7.6 | accepted: rev 7.6 named as an uncommitted draft, rev 7.5 at cdc98845 as the last committed; the plan pins the commit (header) |

## 17. Astra round 5 dispositions

| Finding | Disposition |
|---|---|
| A5-1 P1: step 1 waits for the replicator's handle, closed only in step 4 | accepted: step 1 allows only the box's own replicator descriptors; step 4 closes it and runs the unrestricted check; tested with a live replicator (§5.8), K2 |

## 18. Notes from plan 1a (2026-10-05)

Plan `docs/superpowers/plans/2026-10-05-region-ha-1a-foundations.md` builds
the parts of this spec that need no claim. It keeps every property above
and changes three mechanisms:

1. **Exact content by hash, not by S3 version id (§5.6, §5.1).** The store
   abstraction has no version-id read and the box role has no
   `s3:GetObjectVersion`. Objects are immutable, their key contains their
   SHA-256, the manifest records it, and a reader verifies it. A bind
   names its record by `record_sha256` in place of `record_version_id`.
2. **The identity signature (§5.1).** The record carries IMDS's
   base64 RSA-SHA256 signature (`/latest/dynamic/instance-identity/signature`),
   verified with the regional certificate, in place of the PKCS7 form.
   Same document, same signer, no new dependency.
3. **`snapshot` is a periodic full publish, not a sealed archive (§5.6).**
   `hostfiles.SyncDir` stages every difference between the directory and
   the manifest. Run on the snapshot interval it gives the `snapshot`
   setting; run every ten minutes it is the continuous setting's repair
   scan; run before stop evidence it is the release flush. The manifest
   therefore has no `base` or `base_seq`, and restore reads one manifest
   and the objects it names.

Two corrections to the spec, found while planning:

- **§5.4's alert for two unstamped entries is dropped.** Static sites and
  public address routes run on every box, so every box publishes them as
  `home`, unstamped: that is normal, and the edge cannot tell them from
  relocatable hosts. The edge reports only two boxes at the same positive
  stamp. Plan 1b decides whether the publisher marks relocatable entries
  so the edge can alert on those alone.
- **§5.1's region check has two halves.** `boxid.Verify` proves which
  region a box is in. Whoever uses that compares it with the region it
  expects: `eligibleBoxes` takes the placement's AWS region and refuses a
  box whose signed region differs, and `termfence.Verify` compares the
  observation's region with the signed one. Plan 1b must supply the
  expected region from something better than a majority vote of the
  unsigned edges files.
- Build tags (Task 6): the descriptor-based directory code is `//go:build unix`, not `linux`, so the CLI's macOS build uses it too; Windows gets a stub that publishes nothing.

Two limits to lift in plan 1b: a file over 64 MiB is recorded in the
manifest as skipped and is not published (the store takes a whole body in
memory), and the third termination-evidence source (Auto Scaling activity
history) is not built until spec 4 verifies it.
