# SQLite corruption defence — design

Status: built 2026-08-15. Origin: "would Turso be a good fit for CARLOS?",
reframed by Paul as "how are we defending against corrupted SQLite?".

## 1. What "corrupted" means here

Three failure modes, and they want different defences:

1. **Physical corruption** — torn pages, a bad disk, two writers on one WAL, a
   kill -9 mid-checkpoint. `PRAGMA integrity_check` sees it.
2. **Logical corruption** — a bad migration, an app writing nonsense, an
   errant DELETE. `integrity_check` says `ok`; the data is simply wrong. Only
   an OLDER COPY helps.
3. **Loss** — the box dies, the file is gone. Replication helps.

Replication alone defends against (3) and, faithfully, replicates (2).

## 2. Posture before this branch

| Database | Defence |
| --- | --- |
| `registry.db` | WAL + `busy_timeout` + `synchronous=NORMAL`; `VACUUM INTO` snapshot to the deployment bucket on every fingerprint change, 8 generations (`internal/host/snapshot_loop.go`); box-wide litestream |
| Tenant/box DBs under `<data>/*.db`, and `BackingUnit` routes' `-db` paths | box-wide litestream + **`carlos ops restore-verify`** daily: a real restore from S3, then `integrity_check` and a non-empty-schema check |
| Hibernating exec tenants | embedded litestream under the **S3 lease** — single-writer lock, typed `*HeldError` on a second claimant; deterministic checkpoint at sleep; stale `-wal`/`-shm`/meta dirs cleared before restore |

The strongest part of that is the daily drill: not "we have backups" but "we
prove they restore". The lease is the strongest part of the *prevention* side
— the classic two-writers-one-WAL corruption cannot happen while it holds.

### The three holes it left

1. **The activator-owned replicas were never drilled.** `FleetDBs` excludes
   hibernating exec routes from `/etc/litestream.yml` — correctly, since a
   second replicator on the same WAL corrupts the replica (Eleven's lesson).
   The consequence was that the fleet's LARGEST set of app databases belonged
   to neither pass, and `ExecBackend.Restore` never integrity-checked what it
   pulled back. The first thing to learn whether a hibernating tenant's
   replica restores clean was a real user's wake — and a corrupt restored file
   was then left on disk, where the next wake's warm-cache branch would boot
   it with no check at all.
2. **`console.db` was outside the glob.** It lives at
   `/data/console/console.db`, one directory below `FleetDBs`' flat
   `<data>/*.db` glob, so the deployment's identity database — every account,
   ownership row, session, and the Keymail credentials — was replicated only
   if its route happened to be a `BackingUnit` row carrying `-db`.
3. **The recovery window was a library default.** litestream 0.5's
   `DefaultSnapshotRetention` is **24h**, and neither the generated config nor
   the activator's embedded store overrode it. Against failure mode (2) that
   is close to no defence: a bad migration noticed on Tuesday is unrecoverable
   if it landed on Sunday.

## 3. What this branch changed

- **`lease.CheckDB`** — the integrity check moved beside `Restore` so both the
  wake path and the drill run one definition of "restores clean".
  `ops.CheckRestoredDB` delegates to it.
- **Wake-path check** — `ExecBackend.Restore` proves a restored replica before
  anything serves it. A failure returns `fresh == false` (a fresh verdict would
  run the route's seed OVER recoverable data), quarantines the file at
  `<db>.corrupt` so the warm-cache branch cannot boot it next time, and fails
  the wake loudly. A down route beats a corrupt one.
- **`carlos ops hibernate-verify`** — the drill for the set the config omits.
  It restores each replica into a throwaway file and integrity-checks it. It
  takes NO lease and needs none: what the lease forbids is a second *writer*,
  and the box-wide drill has always restored databases its own replicator was
  actively streaming. Capped (`-max`, default 25) and ordered stalest-first, so
  a large fleet is covered over days rather than in one unbounded nightly bill.
- **`control/restore-verify.json`** (`internal/dbverify`) — the verdicts,
  published to the deployment bucket so the result is readable without a
  session on the box. Three-valued, following `usage.AppStorage.StoreUnswept`:
  `ok`, failed, or **`unverified`** — never a silent absence, never a 0 that
  reads as fine. Unvisited hosts keep their old verdict AND its old timestamp
  (staleness must stay visible); retired hosts are dropped (a dead instance's
  last "ok" must not pad coverage).
- **Exit status carries corruption only.** A damaged replica fails the unit; a
  replica the pass could not reach is `unverified` and does not. Conflating
  them would either cry wolf on every S3 blip or train an operator to ignore a
  red run.
- **`console.db` joins the replication set**, via `CONSOLE_DB` or
  `<data>/console/console.db`.
- **Snapshot policy is stated, not inherited**: `SnapshotInterval` 24h,
  `SnapshotRetention` **7 days**, written into the generated config. Seven
  daily snapshots of megabyte-scale files against S3 storage at ~$0.023/GB-mo
  is noise next to the request bill this fleet watches; the week is the
  deliberate answer to "we noticed the bad migration on Thursday".

## 4. Why not Turso

Turso is a good product aimed at a different shape. Its answer to corruption
is page-level sync to its cloud (the production engine is still the libSQL C
fork; the Rust rewrite was beta as of mid-2026). It is no better than
litestream generations against logical corruption, and it cannot fix
verification coverage — that was ours to fix, and it is what actually
mattered.

Against that it would have cost:

- a third-party dependency in every tenant's **wake path**;
- "databases never sleep" against hibernation economics — €5/yr spaces versus
  $4.99–$24.92/mo org tiers with per-GB sync overage, and no per-tenant
  metering to bill through;
- customer data off the customer's own box and account, which is the Carloku
  ladder's proposition;
- a second control plane with its own tokens and DB-creation API to converge,
  against bucket-is-the-control-plane;
- the embedded Go path (`tursogo`: purego + prebuilt native libraries)
  displacing a pure-Go `modernc` binary that CI cross-compiles to darwin.

Self-hosted `sqld` keeps the data local but puts a beta daemon in front of
files that today need no process, and gains nothing on corruption.

Revisit only if the shape changes: multi-region reads of one tenant database,
or multi-writer becoming a real constraint rather than a deliberate one.

## 5. What the fleet actually looks like (verified 2026-08-15)

Read-only inspection of both platform boxes, before any of this is deployed:

| | flagship (`carlos-flagship-ie`) | tito (`carlos-tito-ie`) |
| --- | --- | --- |
| litestream binary | **v0.3.13** (dated Oct 2023) | v0.5.15 |
| `/etc/litestream.yml` generator | hand-rolled, "GENERATED for the kass tenant" | legacy **`titogo ops litestream`** |
| databases configured | 5 | 54 |
| `console.db` on disk | yes, 188 KB | yes, 188 KB |
| `console.db` replicated | **NO** | **NO** |
| snapshot policy | none → 24h default | none → 24h default |
| `carlos-litestream.service` | running but **not enabled** (a reboot ends replication silently) | enabled |
| `carlos-restore-verify.timer` | enabled | **disabled** — 54 replicas, drilled by nothing |
| hibernating routes | 6 of 31 | 4 of 47 |
| carlos binary | c42ec0c | c42ec0c |

Three consequences worth stating plainly:

1. **`carlos ops litestream` is not the generator on either box.** The config
   fixes in this branch — `console.db` and the snapshot policy — are correct
   code that changes nothing on the fleet until the verb takes that job over.
   The `console.db` hole is live on both boxes TODAY and merging this does not
   close it.
2. **`hibernate-verify` is independent of all of that.** It reads the registry
   and `CARLOS_HIBERNATE_*` and uses the embedded litestream library — no
   generated config, no box binary. Both boxes have the env set and 6 + 4
   hibernating routes, so that half works the moment it ships.
3. **A stated policy is not an enforced one.** The flagship's v0.3.13 parses
   the snapshot stanza, exits 0, lists the databases — and ignores the
   retention. 0.5.15 does the same with a misspelled key. Parsing proves
   nothing, so `carlos ops litestream` now checks the BINARY VERSION and warns
   loudly when the window it just wrote will not be honoured
   (`SnapshotPolicySupported`). Loud, not fatal: an old box still wants its
   database set kept current, and that is what carries `console.db`.

## 5a. What the first live runs taught (2026-08-15/16, rolled at 104e261)

Both boxes rolled; both drills run. The first results:

- **flagship `hibernate-verify`**: 4 of 6 proven, 2 `unverified` ("no replica
  yet" — registered but never woken). The first time those replicas had ever
  been shown to restore.
- **tito `hibernate-verify`**: 4 of 4 proven, 0 unverified.
- **tito `restore-verify`** (re-enabled after the fix): "all 27 replicas
  restore clean", 194.9M peak — where the same drill was OOM-killed at 256.2M
  before copies were deleted as they were checked.
- `control/restore-verify.json` published to both deployment buckets and read
  back from S3 with no session on either box.

And one thing the fix had only half-solved. The flagship's
`hibernate-verify` peaked at **485.6M against the 512M ceiling**, because its
largest hibernating tenant (`seapointish.bag.oncarlos.com.db`) is **412M** and
`PrivateTmp=yes` puts the restored copy on a tmpfs, where it is charged to the
cgroup as memory. Deleting copies as they are checked bounded the peak at the
largest single database — but on tmpfs that still means **the ceiling has to
exceed the biggest tenant**, so the drill would begin failing on exactly the
databases it exists to vouch for, about 30M of growth away.

Both drill units now carry `CacheDirectory=carlos-verify` and
`Environment=TMPDIR=%C/carlos-verify`, so restores land on disk. Pinned by
`TestVerifyDrillsRestoreToDiskNotTmpfs`, because it is a one-line property
that regresses silently — the drill keeps passing right up until a tenant
grows.

**What that actually buys, stated correctly.** The first framing of this fix
(in PR #204) claimed the ceiling would then bound litestream's working set
rather than tenant size. That is WRONG, and the box said so: page cache is
charged to the cgroup just as tmpfs is, so the reported peak barely moved
(485.6M on tmpfs → 494.4M on disk, same 412M tenant; tito's box-wide drill did
fall, 194.9M → 141.3M). What changes is not the number but **what the ceiling
does when the restore does not fit**:

| | hitting `MemoryMax` |
| --- | --- |
| tmpfs (unevictable) | **kills** the drill |
| page cache (reclaimable) | **throttles** it |

Measured on the flagship, same 412M database, `MemoryMax=128M`: on tmpfs,
oom-killed after 8.3s; on disk, still running after ten minutes under reclaim,
stopped by hand. So a tenant outgrowing the ceiling now degrades instead of
failing — but size is not irrelevant, because a badly undersized ceiling makes
the drill crawl. `MemoryMax` must still sit comfortably above the largest
single database. (Watch item: `seapointish.bag.oncarlos.com.db` was 412M
against a 512M ceiling on 2026-08-16.)

The general lesson, worth carrying: **files a unit stages are charged to its
cgroup — tmpfs fatally, page cache survivably.** The fix for a drill that OOMs
is to get the bytes onto disk; the fix for one that crawls is a bigger ceiling.

## 5b. The second question: is the replica CURRENT? (2026-08-16)

Everything above answers "does this replica restore?". Working the follow-ups
turned up a second question the drills had never asked, with a blind spot
shaped exactly like the failure it exists to catch.

**A replicator that dies leaves a replica that passes every check.** It is
valid SQLite, it restores, `integrity_check` says ok — forever, while the
database it mirrors moves on without it. The drill stays green and the backup
quietly becomes a snapshot of the day replication stopped.

This is not hypothetical. On 2026-08-11 the flagship's litestream exited with
`permission denied` writing its shadow WAL into a DynamicUser tenant's state
directory. A root drop-in fixed it the same minute and today's replicas are
current (S3 timestamps checked) — but nothing in the platform would have said
a word if it had not been fixed. A human reading a journal was the detection.

The signal is SQLite's own **file-change counter** (header bytes 24–27), which
advances on every write transaction reaching the main database file. Compare
the source's counter with the restored copy's: a replica that stopped tracking
is a number that stopped moving. No S3 layout knowledge, no litestream version
dependency, no cross-machine clock — two files, read moments apart, by the
same process.

Two deliberately **one-sided** choices, because a durability check should
under-claim rather than cry wolf:

- WAL mode advances the main file's counter only at a checkpoint, so a source
  with a hot WAL reads *lower* than reality. That can hide a stale replica (a
  missed alarm); it can never invent one (a false alarm).
- A source written within `staleGrace` (15m) is never called stale however far
  behind its replica is. That is ordinary lag, and calling it a fault would put
  the drill permanently red on the busiest — most valuable — databases on the
  box, which is how a check stops being read.

Both drills ask it now, and a stale replica FAILS: what comes back is not the
database. "Source is not on disk" fails too — a config naming a database that
no longer exists has a replica that can never advance again.

## 5c. Why the generator has not taken over the boxes yet

`carlos ops litestream` now has everything it needs — unit-tenant DB trees, a
refusal to shrink the replication set, per-path replica keys, and a filter that
replicates only what a route claims. The remaining blocker is **data, not
code**, and it is recorded in issue #216.

A read-only preview on the flagship (a build staged in /tmp, generating to a
temp path, nothing touched) shows the whole problem in one table:

| hand-written config today (5) | what the generator produces (2) |
| --- | --- |
| 4 × the kass tree | — |
| `/data/registry.db` | `/data/registry.db` |
| — | `/data/console/console.db` ✅ |

The kass route's `db_path` names `/data/home.kass.training.db`, which does not
exist: it is the pre-migration path from the app-capabilities design §5, and
the §5 migration was never performed (#58). `stampDBPaths` is deliberately
conservative about overwriting an operator's `-db`, which is the right rule —
it simply assumes the pre-migration file exists, and here neither file does.

Two things follow, and both are decisions rather than work:

1. A tenant whose data is a TREE needs more than one `db_path` column. The
   manifest already carries `data.dbs` as a list; only the stamp is
   single-valued (`d.DBs[0]`).
2. **The litestream 0.3 → 0.5 upgrade and the generator takeover want to be
   ONE cutover.** Each starts a fresh replica lineage on its own, and the
   upgrade's whole payoff — the 7-day window in §3 — only arrives with the
   generated config, because that is what states the `snapshot:` stanza.
   Upgrading the binary alone just swaps litestream's 24h default for its own.

Until then the guard is what keeps the status quo safe: an accidental cutover
is refused, by name, rather than silently dropping four databases.

## 6. Known follow-ups

- **Console surface.** `control/restore-verify.json` is read from the bucket
  today, like `control/registry-snapshot.json`. A console/API view of "last
  proven restorable" per instance is the obvious next step — and now wants a
  second column, "last proven CURRENT", since §5b made those different facts.
- **Fleet-box publication.** `hibernate-verify` resolves the deployment store
  from `CARLOS_DEPLOYMENT_BUCKET`/`_DIR` only. A fleet box that reaches its
  deployment through the console door publishes nothing — and says so loudly
  rather than quietly.
- **The `replicas:` key is deprecated** in litestream 0.5 (`replica:` is the
  singular successor; both parse today). Deliberately not changed here — a
  config-shape change to live replication does not belong in the same branch
  as a durability fix.
- **Unit tenants without `-db`** remain invisible to every pass, by design
  (the platform enforces no filename convention inside a unit tenant's state
  dir). `cli.go` requires `-db` for hibernating unit routes for this reason.
