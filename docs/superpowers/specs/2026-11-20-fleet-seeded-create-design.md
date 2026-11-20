# Seeded instances on a customer fleet (#1139)

Status: rulings given (Paul, 2026-11-20: yes to all five in §2). Revision 2, after review round 1 (findings: `CODEX-FINDINGS-fleet-seeded-create-R1.md`; dispositions §8). Builds on the seeded-instances design
(`2026-10-08-seeded-instances-design.md`, "the seeds spec" below) and the
fleet designs (`2026-10-29-fleet-public-routes-design.md`,
`2026-11-14-fleet-record-labels-design.md`).

## 1. The problem

An account that brings its own fleet usually brings existing data with it.
Today it cannot start an instance on its fleet from that data:

- `carlos instances import` refuses any app placed on a fleet or in a pool
  (`internal/console/apiinstanceimport.go:114`, `apiinstanceseed.go:118`).
- Even without that refusal, import is the wrong shape. It takes over a
  route that already points at an address on one platform box
  (`--replaces host:port`, the swap and the verify gate of the seeds spec
  §5.4). A fleet app has no such route. What the account wants is a new
  instance that starts from a database file.

The first user is Eleven (account `bdr`, fleet `eleven`). Its 17 chat
spaces are already on its fleet: they were hibernating, so their replicas
were already in the fleet's bucket and a fleet box restored them. What is
left is four shared services (a push relay, an OAuth broker, a passkey
backup server and a provisioner). Each has a small SQLite database (tens of
MB at most) on a machine the platform never ran.

## 2. Rulings (Paul, 2026-11-20: all five accepted)

1. **A fresh seeded create, not import.** `carlos instances create --app A
   --host H --seed-file <db>` creates a new instance whose database starts
   as the file. It follows `--from`'s state path, not import's: no
   `--replaces`, no swap, no gate, no commit.
2. **Where the snapshot lives on a fleet.** The seeds spec keeps snapshots
   in the home region's data bucket (§3.1). A fleet has no home region, and
   its own bucket is one the console cannot write. So for a fleet app the
   console writes the snapshot to the deployment bucket at
   `apps/<sqid>/<app>/seeds/<host>/<id>/snapshot.db`. The fleet box can
   already read anything under `apps/<sqid>/` through the store door
   (`internal/edge/storedoor.go:688`, `aclRead`). The platform holds a
   copy of the account's database until placement, then deletes it. It
   already holds one for every import upload; this only moves where.
3. **Flat layout is refused for fleet file seeds** (Paul, 2026-11-20,
   after Task 10 review round 3; this replaces the ruling first accepted,
   "flat layout is allowed on a customer fleet"). A fleet file seed is
   created, minted and placed only on a box that runs its instances
   nested. The first ruling reasoned that a customer fleet has one tenant,
   so the seeds spec's objection to flat boxes ("one uid among every
   tenant", §6.3) did not apply. That holds for confidentiality. It does
   not hold for the cleanup proof of §3.6: on a flat box every app writes
   to one shared data directory as one uid, so another of the fleet
   owner's apps can replace what a cleanup is working on, and the proof
   cannot be made (§11). Nested-only narrows that exposure; it does not
   remove it, and what is left is an accepted limit (§3.6, "What the proof
   assumes"). Boxes with claim control armed are still refused,
   as in §3.4.
4. **A fleet box records seed progress through the console.** The store
   door refuses a fleet box's writes to `apps/<sqid>/<app>/instances/*`
   (`storedoor.go:807-832`), and the box's seed transitions write exactly
   there today. A fleet box reports them to a new console door instead
   (§3.5).
5. **`create --from <sibling>` on a fleet stays out of scope.** It needs a
   box to copy a replica inside the fleet's own bucket, which is a
   different piece of work. It keeps refusing, with its current message.

## 3. Design

### 3.1 The command

```sh
carlos instances create --app push --host push.bdr.example.com --seed-file push.db [--environment push]
```

- `--seed-file` is mutually exclusive with `--from`, and accepted only
  with the instance kind.
- The CLI reads the file, hashes it, and uses the import door's two calls:
  begin, then a streamed upload. Begin carries the seed's sha256 and
  length. Nothing in the request names a bucket or a key (the seeds spec,
  ruling 2).
- It waits for `ready`, then prints the instance as `create` does. It does
  not wait for `placed`: placement happens on first wake, as for `--from`.
- Every other check of `create` runs first (manifest, domain, quota,
  environment rules of the seeds spec ruling 4).

### 3.2 The record

`SeedSource.Kind` gains `"file"`. Its path is `reserving` → `ready` →
`placed`, with `aborted` → `rolled-back` for an abandoned seed, exactly as
`--from` (the seeds spec §3.2). `Replaces` and `VerifyHash` stay empty.

The begin door writes the record as `reserving` before any snapshot byte is
stored, as every door does (§3.1's ordering, codex R3-2). The upload checks
length, sha256 and `lease.CheckDBContext` (integrity, at least one table),
writes the snapshot, and moves the seed to `ready` by CAS.

**Every consumer of a seed kind learns `file`** (R1-5). Each gets a
table-driven test row beside the existing kinds:

- `provision.SeedReady` accepts `file` from `reserving` (today it is
  replica-only, `seed.go:166`).
- `SeedSource.Unfinished` treats a `placed` file seed as finished, as it
  does a `placed` replica (`seed.go:72`).
- The kind-specific retirement and purge checks that today name
  `KindReplica` (`provision/reconcile.go:1963`,
  `provision/seedreconcile.go:240`) name `KindFile` too.
- A new `provision.SeedFail(id, reason)` moves a `file` seed from `ready`
  to `aborted`, setting `Reason` (§3.6). It never applies to an import,
  whose `SeedRefuse` is unchanged.

### 3.3 Where it is stored

| App placement | Snapshot key | Bucket |
|---|---|---|
| a region | `seeds/<host>/<id>/snapshot.db` | the region's data bucket, as today |
| a customer fleet | `apps/<sqid>/<app>/seeds/<host>/<id>/snapshot.db` | the deployment bucket |

The console's finish (`seedfinish.go`) and deadline sweep (`seedsweep.go`)
learn the second key. The sweep's three cases (§3.1) apply, with one
difference: a `file` seed stuck in `reserving` is aborted after its own
deadline, `seedFileReserveTTL` (`internal/console/seedfile.go`), not
`--from`'s hour. Its upload door's budget (an hour to read the body, 30
minutes to check it, 20 to put it) is past that hour, so the deadline is
derived from those three plus a margin, 2h10m today, and cannot drift
from them (amended at the Task 5 review, 2026-11-20).

### 3.4 Readiness and the floor

Before writing any seed state, the console checks, for the app's placement:

- **a region:** the existing `seedRegionReady`;
- **a customer fleet:** every active box registered to the fleet reports,
  in a fresh heartbeat, the seeds floor armed at the file-seed protocol or
  above, and `carlos.prev` either excluded or at that protocol or above.

Fleet boxes skip the edges file (`host/edgesfile.go:1263`), and their
heartbeat (`status/snapshot.go:651`) carries release information but not
the floor (R1-4). So:

- **The heartbeat gains three additive fields**, filled by the same code
  that fills the edges file's floor fields today
  (`host/edgesfile.go:478`): the armed floor's protocol, whether
  `carlos.prev` is excluded, and `carlos.prev`'s protocol. Absent fields
  read as "not ready".
- **The console reads them** through the fleet-prefixed store it already
  uses for fleet heartbeats (`console/teamfloor.go:82`). Any active
  registered box with a missing, stale or short heartbeat makes the door
  answer 503 (unconfirmed) or 409 (below the floor), naming the boxes, as
  `seedRegionReady` does.
- **The store door grants a fleet box a read of
  `control/seeds-protocol.json`**, so it can arm the floor at all. It is a
  deployment-wide control object with no account data in it.
- **A new seeds protocol.** File seeds read a different key and report
  through a different door, so a binary that only knows the replica and
  import protocols must never place one. `seeds.RequiredProtocol` for a
  file seed is one above today's, and the door requires it. Rollout
  advances existing floors to it (§6).

The one-box rule of the seeds spec applies: the record must be ownable by a
single box (a `FleetBox` label, or the fleet's sole active box).

### 3.5 The box

The fleet box handles a `file` seed as a region box handles a `--from`
seed (§3.4's plain path), with these changes.

0. **Layout (ruling 3 as changed, R1-1, §11).** The two flat refusals
   (`provision/seedreconcile.go:151`, `activator/seedplace.go:160`) stay as
   they are for a fleet file seed: nested only, as for every other seed.
   A flat fleet box mints no row for one (the pass logs "this box does not
   mint nested") and a wake of one fails with the seeds spec's sentence
   ("… this box does not run instances nested."). Neither is reported to
   the console: the seed stays `ready`, and the console refuses a fleet
   with a flat box before it creates anything (§3.4). Claim control and
   any layout other than nested still refuse.

   The rest of this item was written for the flat admission and is kept.
   It is harmless on a nested box, and it guards a box whose layout
   changed between placement and rollback. On a flat box instances share
   one data directory (`activator/paths.go:41`), so:
   - **Seed temp files carry their instance's database name**:
     `.seed-<base>-<id>.tmp…`, where `<base>` is the database's file name.
   - **`purgeSeedTarget` removes only its own instance's temp files**
     (`.seed-<base>-` prefix, any seed id, so an earlier aborted seed's
     leftover still goes). Today it removes every `.seed-sd_*.tmp*` in the
     directory (`activator/seedplace.go:395`), which on a flat box would
     delete another instance's placement in progress.
   - **Rollback uses the row's own database path**, not `NestedDBPath`
     (`provision/seedreconcile.go:291`).
   - ~~A test places two seeds at once on one flat directory.~~ Replaced:
     a test that a flat fleet box refuses a file seed and mints nothing.

1. **Reading the snapshot.** `SeedObjects.Open` takes the account and app
   as well as host and id, and a fleet box's implementation streams the key
   of §3.3 through the store door (`fleetapi.Open`). The checks of §3.4
   step 2 are unchanged.
2. **Recording progress.** On a fleet box, the seed transitions the box
   makes go to a new console door instead of a store write:

   `POST /api/fleet/seeds/{account}/{app}/{host}/{placed|failed|rolledback}`
   with the seed `id`, and for `failed` the reason (§3.6).

   It is authenticated like `replicaFleetRecord`
   (`internal/console/replicacoordinator.go:22`): the tunnel name and
   token must belong to the fleet the record is placed on, and the calling
   box must own the record: the record's `FleetBox` label names it, or
   the record has no label and the caller is the fleet's sole active box
   (`provision.SoleFleetBox`, which `replicaFleetRecord` already
   resolves). The console applies the transition by CAS:
   - `placed`: `SeedPlaced`, then deletes the snapshot;
   - `failed`: `SeedFail` (§3.6);
   - `rolledback`: `SeedRolledBack`, then deletes the snapshot if any,
     then finishes the record as `seedfinish.go` does today.

   A call naming another seed `id`, or a state the CAS does not accept,
   changes nothing and answers 409. A repeated call is a no-op.
   The hub routes the path to the console as it does `/api/fleet/replicas`
   (`edge.go:2412`).

Deleting the snapshot moves to the console on fleets because the store
door does not let a fleet box delete under `apps/<sqid>/`.

### 3.6 Failure and abandonment on a fleet (R1-2, R1-3)

**Retryable failures stay in `ready`.** A store-door read that fails, a
disk or I/O error, a wake that dies: the wake fails and logs, as §3.4 of
the seeds spec says, and the next wake retries from the snapshot. Nothing
is reported.

**Terminal failures go to `aborted`.** The snapshot's length or sha256
does not match the record, or `lease.CheckDBContext` rejects it. Retrying
cannot fix either. The box reports `failed` with the reason; the console
moves the seed `ready` → `aborted` with `Reason` set (`SeedFail`). The
member sees the reason in `instances list`, as for a refused import.

**The invariant (cut (a), Paul 2026-11-20, after round 2).** On a fleet,
a `file` seed's hostname is released only when its owning box has proved
that nothing of the seed is left: no local file and no replica. Nothing
else releases it: no console shortcut, no sweep, no timeout. When cleanup
cannot be proved, the record stays `aborted` and holds the hostname until
the proof can be made. It is enforced in one place, the box's rollback of
an aborted file seed, and the door's `rolledback` operation is the only
way it is reported.

**What the proof assumes (threat model), and its accepted limit (Paul,
2026-11-20, after Task 10 review round 4).** What separates a seed's data
from the rest of the box is not a uid. Every instance on a box runs as the
same user, nested ones too (`carlos-instance@.service`, `User=carlos`). A
nested instance is kept to its own directory by its unit's mount namespace,
and the rollback's fence is for one host: it stops that host and nothing
else. So during the cleanup other processes of that uid can be running on
the box and able to reach the seed's storage:

- a flat app still awake on a box that is partly migrated
  (`internal/layout/pass.go:390` defers moving an awake host), which runs
  in no such namespace;
- the layout pass itself, which with a flat intent moves a host's files, an
  interrupted placement's database included, back into the shared flat
  directory (`internal/layout/plan.go:186`, `pass.go:397`).

Nested-only placement (§2 ruling 3) and the descriptor-holding purge
(`instancefs.PurgeProven`) narrow this. They do not close it. The limit:

- The cleanup proof trusts every process on the fleet's own boxes not to
  move seed data aside while the cleanup runs.
- On a customer fleet all such processes are the fleet owner's own: their
  apps, on their boxes. Root and the box agent are trusted, and are the
  ones making the proof.
- If one does, the hostname can be freed while the abandoned bytes stay
  orphaned on that box. They are never restored: a later placement purges
  only its own names and reads only its own snapshot, and the replica side
  still requires the marker. They are never visible to another account.

The rollback still purges and proves both local locations, and its purge
holds its directories open and checks their identity. Those are defence in
depth and guard a layout change. The invariant of this section is as
strong as the trust above, and no stronger.

**Abandonment.** A seed is `aborted` by `SeedFail`, by the console's
deadline sweep (a `file` seed in `reserving` past `seedFileReserveTTL`,
§3.3), or by the member (`instances delete` before placement). For an
`aborted` file seed on a fleet, the owning box's reconcile:

1. fences and stops the host, as the existing rollback does
   (`provision/seedreconcile.go:315`);
2. purges the marker, temp files and any local database (§3.5 item 0);
3. lists, still under the fence, every object beneath the host's
   restore-capable prefixes in the fleet's bucket: its own replica prefix
   (`hibernatePrefix(host)` with a trailing slash) and its staging prefix
   (`MovesPrefix(host)`, which `promoteStagedReplica` restores from,
   `activator/backend_exec.go:4315`). The listing is exhaustive and
   paginated, not `lease.HasReplica`, which only answers whether a head or
   root-layout LTX files exist (`lease/check.go:412`) and so misses a
   generation left behind after its head was removed (R3-1). Any listing
   error, or any object found, proves nothing;
4. reports `rolledback` only if step 2 completed and step 3 found no
   object under either prefix. Otherwise it reports nothing, logs why, and the seed
   stays `aborted`. The next reconcile pass tries again.

The console then deletes the snapshot and finishes the record, freeing the
hostname.

**A replica that is left holds the hostname.** This is the case round 2
found: a box uploads the seed's replica, its `placed` report is lost, and
the seed is aborted before a later wake records it. The box does not
delete the replica. The hostname stays held, and `instances list` shows
the seed as aborted with the reason "a copy of its data is still in the
fleet's storage". The fleet owner removes the host's replica prefix from
their own bucket (they own it; the platform cannot write it). The next
reconcile pass finds no replica and reports `rolledback`. Building a fenced
fleet-side delete was option (c) and is not part of this design.

**No box owns it.** With no active box (or several and no label), nothing
places or rolls back, and the seed stays where it is. A `reserving` seed
is aborted by the sweep after `seedFileReserveTTL` (§3.3); a `ready` seed has no
deadline. Either way the hostname is held until a box owns the record and
proves cleanup. There is no console-side finish for a fleet `file` seed.

**Admission: a fresh seed never takes over a replica it did not make.**
Placement today reads any replica under the host's prefix as this host's
own and restores it without fetching (`activator/seedplace.go:173`). For a
`file` seed on a fleet that is accepted only with proof that this seed
made it: the seed marker beside the database names this seed's `id`. The
marker is written before the database is renamed into place
(`seedplace.go:443`), so it is there before any replica upload. A replica
without that proof (another seed's leftover, a lost local disk, a replica
made out of band) refuses placement: the box reports `failed` with the
reason "a copy of data already exists for this hostname", the seed goes to
`aborted`, and the rule above holds the hostname until the fleet owner
removes the copy. Uncertainty refuses; it never restores.

**Staging is never read for an unplaced fleet file seed (R3-2).** The
retry restore (`restoreOwn` → `restorePlain`) promotes staged data over
the host's replica before restoring it (`activator/backend_exec.go:1131`),
so a matching marker alone would not bound what is restored. For a `file`
seed on a fleet that is not yet `placed`, admission also lists
`MovesPrefix(host)` exhaustively and refuses (reports `failed`, as above)
if any object is there or the listing fails, and the retry restore runs
with staging promotion off. Once the seed is `placed`, its wakes are
ordinary restores and staging behaves as it does today.

### 3.7 What does not change

- Import, `--replaces`, the swap, the gate and commit, everywhere.
- `--from`, everywhere (it keeps refusing on fleets).
- Region placement of `file` seeds uses today's keys and checks.
- Placement itself (§3.4 steps 1 to 4), the marker, the purge rules and
  failure handling.

## 4. Security

- Bytes pass through the console only; nothing a request supplies picks a
  bucket or key (the seeds spec ruling 2).
- The deployment bucket holds the account's database for the time between
  upload and placement. The snapshot is deleted on `placed`, and the sweep
  deletes an abandoned seed's snapshot as it does today
  (`console/seedsweep.go:299`, `Abandoned()`), whether or not cleanup has
  been proved. A held hostname keeps the record, never the snapshot: the
  platform holds as little of the account's data as it can (R3-3). This matches what import already does for
  region apps.
- The new door trusts only an authenticated fleet identity for the fleet
  the record is placed on, and acts only on the seed `id` the record
  names.
- Flat layout on a customer fleet: one tenant per box (ruling 3).
- Root: the box changes touch the seed path the agent runs. Each changed
  unit gets a census claim (AGENTS.md, the census).

## 5. Testing

- Console: begin and upload for a fleet app write the record and the
  snapshot under §3.3's key; a region app is unchanged; `--from` on a
  fleet still refuses; readiness refuses a fleet with a box below the
  floor.
- Door: a call from another fleet, another box, or with a stale seed id
  changes nothing; `placed` deletes the snapshot once.
- Box: a fleet box reads the snapshot through a fake store door, places
  it, and reports `placed` to a fake console door; a failed check reports
  `failed`, the seed goes to `aborted`, and no empty database is ever
  started.
- Flat: two seeds placing at once in one shared directory both succeed;
  an earlier seed's leftover temp file is purged.
- Failure: a corrupted snapshot reports `failed`, the seed goes to
  `aborted`, the box rolls back and reports `rolledback`, the record is
  finished, the hostname is free.
- Abandonment: an upload that never finishes is aborted by the sweep and
  finished; a member's delete before placement does the same.
- Interrupted placement, then recreate (deterministic): the replica
  uploads, the `placed` report fails, the member deletes. Rollback purges
  locally, finds the replica, does not report, and the hostname stays held.
  Once the fake fleet bucket's prefix is emptied, the next pass reports
  `rolledback` and the record finishes. A second seed at that hostname then
  places its own snapshot, never the first seed's data.
- Admission: a fleet `file` seed whose host already has a replica and no
  marker naming its `id` reports `failed` and restores nothing; with the
  marker it restores and reports `placed`.
- Listing failure: a rollback whose listing fails, under either prefix,
  reports nothing.
- Orphaned generation (R3-1): `head.json` removed, generation objects left
  under the replica prefix. Rollback reports nothing; the hostname stays
  held.
- Staging (R3-2): a matching-marker retry for an unplaced fleet file seed
  with objects under `MovesPrefix(host)` reports `failed`, never promotes
  or restores them; a rollback with staged objects reports nothing.
- Sweep (R3-3): an aborted fleet file seed's snapshot is deleted by the
  sweep while its record stays aborted and its hostname held.
- No owner: an aborted fleet `file` seed with no owning box is never
  finished by the console or the sweep.
- Readiness: a fleet with one box missing the new heartbeat fields, or
  below the protocol, refuses with the box named.
- Lifecycle: table rows for `file` in `SeedReady`, `Unfinished`,
  `SeedFail` and the retirement checks.
- End to end on dev: a fleet-placed app, `create --seed-file`, first wake,
  the replica in the fleet's bucket, the snapshot gone.

## 6. Rollout

1. Box release first. Then publish or advance the seeds floor to the
   file-seed protocol on every deployment, once every box (rollback
   binaries included) runs that release. Then the console. Dev before
   flagship (README, rollout).
2. Eleven's fleet arms the floor, then Eleven seeds its four services.

## 7. Docs, parity and copy (R1-6)

- `docs/site/cli.md`: `--seed-file` under the existing `instances create`
  heading, with the fleet and region cases.
- `parity/parity.tsv`: rows for `POST /api/fleet/seeds/...` (box-only, no
  CLI) and for the create flag; `make parity-doc`.
- New CLI output (the waiting line, the refusal sentences) goes through a
  UX pass in the mockup kit, then copy review, before implementation
  (AGENTS.md:378-419). Strings are pinned in `approved_*_copy_test.go`.
- Region apps get `--seed-file` too: the region path is the import door's
  storage with `--from`'s states, and keeping one command for both
  placements is simpler to explain.

## 8. Round 1 dispositions

Findings: `CODEX-FINDINGS-fleet-seeded-create-R1.md`.

| Finding | Disposition |
|---|---|
| R1-1 P1 flat placement and purge | Accepted: §3.5 item 0 (layout gates, per-instance temp names and purge, rollback path, concurrent test) |
| R1-2 P1 no route to `rolled-back` | Accepted: `rolledback` door operation, §3.6 |
| R1-3 P1 `refused` undefined for `file` | Accepted: `failed` → `SeedFail` → `aborted` → rollback, retryable vs terminal defined, §3.6 |
| R1-4 P2 readiness evidence, protocol | Accepted: heartbeat fields, fleet readiness, store-door read of the floor, new protocol, floor advance, §3.4 and §6 |
| R1-5 P2 lifecycle consumers | Accepted: §3.2 list and table tests |
| R1-6 P2 docs, parity, UX | Accepted: §7 |

## 9. Round 2 dispositions

Findings: `CODEX-FINDINGS-fleet-seeded-create-R2.md`. Both P1s are in the
abandonment family (round 1's R1-2 was the first), so stopping rule 2
applied. Paul chose cut (a) on 2026-11-20: hold the hostname when cleanup
cannot be proved.

| Finding | Disposition |
|---|---|
| R2-1 P1 no-owner shortcut | Cut (a): shortcut removed; no console-side finish; seven-day claim corrected (a `ready` seed has no deadline), §3.6 |
| R2-2 P1 leftover replica replaces a new seed | Cut (a): `rolledback` only after a strict empty listing; a left replica holds the hostname for the fleet owner to remove; admission requires the marker naming this seed, §3.6; deterministic interrupt-and-recreate test, §5 |
| R2-3 P3 `refused` in §5 | Fixed |

## 10. Round 3 dispositions

Findings: `CODEX-FINDINGS-fleet-seeded-create-R3.md`. Round 3 was the last
round without Paul's go. Paul chose (2026-11-20) to apply these fixes and
go to implementation without a fourth round. The task that changes
placement and rollback touches production storage, so it gets its own
review (stopping rule 3), and its brief names R3-1 and R3-2.

| Finding | Disposition |
|---|---|
| R3-1 P1 `HasReplica` is not an emptiness proof | Fixed: exhaustive paginated listing of both restore-capable prefixes, fail closed, §3.6 step 3; orphaned-generation test, §5 |
| R3-2 P1 staging can restore unrelated data | Fixed: staging refused and promotion off for an unplaced fleet file seed; staging in the rollback listing, §3.6; staging tests, §5 |
| R3-3 P2 snapshot retention vs the sweep | Fixed by matching the sweep: the snapshot goes on abandonment, the record holds the hostname, §4; sweep test, §5 |

## 11. Task 10 review dispositions

Task 10 (placement and rollback on a fleet box) had its own review, by
Codex, as §10 required. Four rounds, each NOT READY; the fourth ended in
an accepted limit.

| Round | Finding | Disposition |
|---|---|---|
| 1 | P1 a transient integrity-check failure aborts a valid seed | Fixed: `not-a-database` is reported only for a verdict on the contents (`lease.CheckSaysDamaged`); a check that could not run is retried |
| 1 | P1 the cleanup proof follows symlinked directory components | Fixed: the scan opens with no symlink followed, from descriptors |
| 2 | P1 the cleanup does not keep directory identity across list, remove and proof | Stopping rule 2 (same family twice). Paul chose "state the invariant, enforce it in one place, guard test": one function owns each location and holds its directories (`instancefs.PurgeProven`) |
| 3 | P1 a failed purge forgets the original storage, so the next pass proves an empty replacement | Not fixed in code: covered by the limit accepted in round 4, below |
| 3 | P1 recursive removal stats a child and then opens it separately, so a swapped child is removed in place of the original | Not fixed in code: covered by the limit accepted in round 4, below |

Round 3's two findings and round 2's share one cause: a writer with the
same uid as the data, active during the cleanup. On a flat box that
writer exists by design, since every app shares one data directory and
one uid. **Paul chose (2026-11-20) to refuse flat boxes** for fleet file
seeds (§2 ruling 3, §3.5 item 0) instead of chasing each interleaving.

**Round 4** (on the nested-only change): NOT READY, one P1. Nested-only
does not establish exclusive access, and the threat model written for
round 3 was wrong to claim distinct uids. Nested instances also run as
`User=carlos`, separated only by mount namespaces. Two paths were named:
the **mixed-layout** path, where a flat app still awake on a partly
migrated box (`internal/layout/pass.go:390`) shares the uid and can reach
the seed's storage; and the **reversion** path, where the layout pass moves
an interrupted placement's database back into the shared flat directory
(`internal/layout/plan.go:186`, `pass.go:397`).

| Round | Finding | Disposition |
|---|---|---|
| 4 | P1 nested-only does not give the cleanup exclusive access (mixed layout, reversion) | **Accepted as a known limit (Paul, 2026-11-20). No further code.** Nested-only and `PurgeProven` stay. The threat model is rewritten around namespace isolation and the host-specific fence, with the limit stated: §3.6, "What the proof assumes" |

The work rounds 1 and 2 added stays: the per-instance temp names, the
descriptor-holding purge and the both-locations proof.
