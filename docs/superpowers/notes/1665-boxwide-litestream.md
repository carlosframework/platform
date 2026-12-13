# #1665: the box-wide litestream

Investigation only; nothing here is built. Upstream line numbers are from
the module cache (`~/go/pkg/mod/github.com/benbjohnson/litestream@v0.5.15`,
`@v0.3.13`); ours are from this branch. "Live box only" marks what code
cannot settle.

## 1. What it replicates, where, and with what

**What.** `carlos ops litestream` writes `/etc/litestream.yml` from
`FleetDBsWithSkipped` (internal/ops/litestream.go:431-566):

- `<data>/registry.db` and the console's database (`CONSOLE_DB`, else
  `<data>/console/console.db`) when the file exists (:504-507, :542);
- every `<data>/*.db` and `<data>/instances/*/*.db` that a non-stateless
  route names as its DBPath (:476-523), except a row the activator
  leases: every hibernating row and every instance with a runtime
  (:461-463, registry/runtime.go:45-47). So the route-claimed set is the
  always-on exec children and non-hibernating sidecars;
- every unit-backed route's DBPath, a single file or every non-empty
  `*.db` under a directory (:446-454, :528-535).

**Where.** Code arms it nowhere. Bootstrap installs the unit everywhere
but does not enable it (`enabledUnits`, internal/host/bootstrap.go:245-269;
"inert until an operator stages /data/litestream.env and generates
/etc/litestream.yml", :215-218). Nothing installs `/usr/local/bin/litestream`:
`litestreamVersion = "0.5.15"` (litestream.go:43) only labels flags and the
old-binary warning (ops.go:131, :222, :256), and no unit, user_data or tofu
file downloads it. So the binary and the config are whatever an operator
put there. Region boxes, fleet members, devboxes and self-host boxes are
alike in code: off until armed by hand.

**Last seen live (live box only to confirm today):** the flagship's Irish
box runs 0.3.13 with a hand-written config (2026-10-22 audit: 9 paths;
console.db and 3 more appended by hand 2026-10-23; the generator would
refuse to replace it, shrink guard). The flagship's other regions run no
box-wide litestream. The other operator's Irish box ran 0.5.15 with 128
generated paths (read-only look, 2026-12-01). Dev: unknown.

**Formats.** 0.3.13 writes the v0.3 generations format (snapshots plus
lz4 WAL segments), no LTX. 0.5.15 writes LTX through `superfly/ltx v0.5.1`
(its go.mod:30), the same LTX version 3 our fork reads and writes; 0.5.18
moves to ltx 0.5.2. A 0.5.15 replica and a fork replica are one format; a
0.3.13 replica is not, so moving that box is a new lineage whatever we pick.

Side finding (live box only): the unit runs `User=carlos` with
`ProtectSystem=strict` and `ReadWritePaths=/data`
(carlos-litestream.service:24-30), while `FleetDBs` says "running as
root" (litestream.go:308). A unit tenant's database under `/var/lib`
(DynamicUser, 0700) is then neither readable nor writable for litestream's
meta directory. Its stanza probably fails on every armed box.

## 2. Can a restart lose frames? Yes, in one ordering, on 0.5.15

Upstream 0.5.15 does not snapshot on every start. Its first sync runs
`verifyWithExecutor` (db.go:1658-1793) and snapshots only when a check
sees the gap. One ordering slips past all of them:

1. The daemon syncs to WAL offset X and stops. `Close` syncs, then
   releases the read lock (db.go:816-851). A crash or OOM kill skips the
   final sync, which only moves X earlier.
2. The app keeps writing past X. Its own autocheckpoint (SQLite's default
   1,000 pages; litestream turns it off only on its own connection,
   db.go:1044) backfills the whole WAL, since no reader is left.
3. The app's next write restarts the WAL with new salts.
4. The daemon is back before the new WAL reaches X. `verify` sees the salt
   mismatch; `lastPageMatch` reads the frame at X minus one frame, which is
   still the stale old frame and matches the last LTX (db.go:1796-1830);
   `detectFullCheckpoint` finds only the two known salts (db.go:1836-1866);
   so `snapshotting = false` and it resumes from the WAL header
   (db.go:1769-1787).

The step 2 frames never reach the replica. Pages past the replica's old
size are refilled from the database file (`writeLTXFromWAL`,
db.go:2306-2318), so appends survive and in-place updates are lost.

0.5.15 does snapshot when the WAL file is shorter than X (fresh process
state, db.go:1686-1715), when the new WAL has passed X (`lastPageMatch`
false), or when a second restart left frames with an unknown salt.

**Reproduced locally** with the upstream 0.5.15 library (`Open`, `Sync`,
`Close`, as `litestream replicate` runs each database), a file replica, no
network, scratch under `$TMPDIR` and removed: 300 rows, stop at X of about
900 frames, 96 in-place updates during the stop (WAL restarted on the
96th), 5 more writes, start, sync, restore.

| case | rows differing from live | integrity_check |
|---|---|---|
| new WAL short of X | 95 of 305 | ok |
| new WAL past X (400 writes) | 0 | ok (snapshot taken) |
| two restarts during the stop | 0 | ok (snapshot taken) |

The loss is silent. `integrity_check` passes, and restore-verify's
freshness signal (the change counter, internal/ops/freshness.go:19-26)
keeps moving with later writes, so the daily drill reports it clean.

The same harness on 0.3.13 lost nothing in all three cases: its stop left
the WAL fully backfilled, so the first write after the stop restarted it.
That does not show 0.3.13 is safe; its verify has the same stale-frame
check (db.go:907-918). Live box only.

What restarts the unit: `Restart=always` after an OOM or crash (#284),
`try-restart` when an update changes the unit file
(internal/host/systemapply.go:1782-1794), a restart after
`carlos ops litestream` prints "changed", and reboots (the unit has no
ordering against tenant units, so apps can write after it stops).

## 3. Does the #1443 read-lock bug reach the daemon? No

0.5.15 still opens the read lock with `BeginTx(ctx)` (db.go:1188), the
bug. But in the daemon every context that reaches it lives as long as the
database: the monitor's `Sync(db.ctx)` (db.go:3136), the checkpoint
re-takes under that context (db.go:2619, :2636), and `Close` under
`context.Background()` (cmd/litestream/main.go:83). The one short-lived
context comes from the control socket's `SyncDB` (store.go:410-432),
which is off by default (server.go:25-30, replicate.go:301), not enabled
in our config, and blocked by the unit's
`RestrictAddressFamilies=AF_INET AF_INET6`. The only cancel is
`db.cancel()` at the top of `Close` (db.go:817), which drops the lock a
moment before `Close` would, inside a stop that already ends protection.
0.3.13 takes the lock with `Begin()` and no context (db.go:617).

Its loss shape does reach the daemon (section 2), and so do the ltx
decoder bugs: restore-verify runs `litestream restore` with the box
binary (litestream.go:678-681), whose ltx 0.5.1 has neither the
truncation fix nor #1685's.

## 4. Options

| option | closes | blast radius | S3 requests | rollout | needs from Paul |
|---|---|---|---|---|---|
| A. Build the box binary from our fork | ltx fixes only | binary swap on every armed box | none new | dev, then the other operator, then the Irish box | go; the fork has no `cmd/litestream`, so we would vendor it and its deps |
| B. A full snapshot on every start | the gap | every armed box | one full image per database per start; an OOM loop multiplies it | dev first | go; a cap on images per hour |
| C. Move these databases onto the embedded writer (agent's lease replicator) | gap, read lock, ltx | new owner and bucket path for registry.db and console.db: new lineages | full image only on an unproven start | dev, then one box at a time | spec and plan; production approval per box |
| D. Swap the unit's ExecStart for a `carlos` replicator on the pinned fork with lease's start protection | gap, read lock, ltx | every armed box; same config, keys and format for 0.5.15 boxes | full image only on an unproven start; no polling | dev, then the other operator, then the Irish box | spec and plan; census review; Irish box cutover go |
| E. Do nothing | nothing | none | none | none | accept a silent loss after a restart under load |

A alone does not close the gap: the fork's start protection is opt-in
(`ForceFullSync`, third_party/litestream/db.go), driven by lease's clean
record (internal/lease/continuity.go, lease.go:471-476), and upstream's
CLI never calls it. B's image at start still leaves a short stop window
between the one-shot run and the daemon. The Irish box changes format
under A, C or D, so its move is a cutover through the generator either way.

**Recommendation: D.** It reuses what #1786 already proved for leased
databases: a clean stop writes a record, an unproven start uploads one
full image, and the start pin keeps the WAL from restarting until
litestream has read it. It keeps the unit, the generated config, the
replica keys and the LTX format, so the 0.5.15 box keeps its lineage and
only the Irish 0.3.13 box needs a cutover. It adds no polling. Order: dev
first with a scratch prefix, then the other operator's box on their go,
then the flagship Irish box on Paul's go, folding in its hand-written
config through `carlos ops litestream`. Fix the unit's user and paths for
unit tenants in the same slice, or drop that claim from `FleetDBs`.
