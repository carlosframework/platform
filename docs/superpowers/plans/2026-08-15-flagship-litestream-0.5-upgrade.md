# Flagship litestream 0.3.13 → 0.5.15 — upgrade plan

Status: plan only, nothing applied. Written 2026-08-15 after the corruption-
defence audit (`docs/superpowers/specs/2026-08-15-sqlite-corruption-defence-design.md`).

## Why

`carlos-flagship-ie` runs **litestream v0.3.13, dated October 2023**, while the
repo pins `litestreamVersion = "0.5.15"` and vendors the 0.5.14 library. Three
things follow:

1. The snapshot/retention policy `carlos ops litestream` now writes is a 0.5
   feature. 0.3.13 parses it, exits 0, and ignores it — verified on the box.
   The flagship's real recovery window stays at litestream's 24h default no
   matter what the config says. (`ops.SnapshotPolicySupported` now says so out
   loud, but saying it is not fixing it.)
2. `carlos ops restore-verify` shells out to whatever `litestream` is on PATH,
   so the daily drill proves the *0.3* replicas restore — with a *0.3* binary.
   The moment the binary is replaced, that drill is testing something new.
3. The box already runs **both formats**. The activator's embedded replication
   (hibernating instances → the instances bucket) is the vendored **0.5.14**
   library writing LTX; only the box-wide replicator is 0.3. So LTX is already
   proven in production on this box — the upgrade is not a leap into an
   untested format, it is making one replicator match the other.

## The one hard constraint

**0.5 cannot read a 0.3 replica.** The flagship's objects are the 0.3 layout:

    db/registry.db/generations/4e15a5dfb57c9e89/snapshots/00000661.snapshot.lz4
    db/registry.db/generations/4e15a5dfb57c9e89/wal/00000661_00001038.wal.lz4

0.5 writes LTX instead. So this is not a binary swap — it is **starting a new
replica lineage**, with a window during which the only restorable history of
anything written before the cutover lives in objects the new binary cannot
read. Every step below exists to keep that window honest.

Do **not** point 0.5 at the existing prefix. Mixing formats under one prefix is
how a replica set becomes unrestorable by either binary.

## Sizing (measured 2026-08-15)

| | flagship |
| --- | --- |
| disk | 20 G, 11 G free |
| RAM | 1858 MB total, 871 MB available |
| `/tmp` (tmpfs) | 930 M |
| databases in the config | 5, all small (kass instances total 324 K) |

The tito OOM (54 databases, 247 M, `MemoryMax=256M`) does **not** threaten this
box — its database set is tiny. The `MemoryMax=512M` and delete-as-you-go fix
still apply; they are just not urgent here.

## Steps

**0. Precondition.** PR #200 merged and rolled to the flagship, so the box has
the delete-as-you-go `restore-verify`, the version warning, and
`hibernate-verify`. Confirm `carlos version` on the box reports the new build
before starting.

**1. Keep the old binary and name it.** Copy the current binary aside as
`/usr/local/bin/litestream-0.3` before anything replaces `/usr/local/bin/litestream`.
It is the ONLY thing that can read the pre-cutover objects; losing it turns the
old lineage into landfill. Prove it still runs (`litestream-0.3 version`).

**2. Prove a restore from the OLD lineage, with the OLD binary, and keep it.**
Restore every configured database to a scratch path with `litestream-0.3` and
`ops.CheckRestoredDB`-equivalent checks (`carlos ops restore-verify
-litestream-bin /usr/local/bin/litestream-0.3` does exactly this). Green here
is the baseline the whole cutover is measured against — do not proceed on a red
or an unread result.

**3. Cut over under a NEW prefix.** Regenerate the config with a prefix that
has never held 0.3 objects (e.g. `-prefix db-ltx` beside today's `db`), install
0.5.15 as `/usr/local/bin/litestream`, then restart `carlos-litestream.service`.
The new lineage starts empty and fills from the live databases; the old prefix
is untouched and still readable by `litestream-0.3`.

**4. Prove the NEW lineage restores.** `carlos ops restore-verify` (now the 0.5
binary, new config). Not the same day's first pass — wait for at least one
snapshot interval so the drill is exercising a real snapshot rather than the
initial sync. The version warning from step 0 must have disappeared: its
absence is the evidence that the stated 7-day window is now enforced.

**5. Let both lineages run until the old one is past useful.** The old prefix
stops advancing at cutover, so its usable window closes on its own. Keep it —
and `litestream-0.3` — for at least as long as the retention you would want to
restore from (the new 7-day policy is the natural minimum; longer is cheap,
these objects are small). Only then delete the old prefix, and delete the
binary last.

## Verification

- `litestream version` reports 0.5.15 and `carlos ops litestream` no longer
  warns — the two together are what prove the recovery window is real rather
  than merely written down.
- `carlos ops restore-verify` green against the new lineage on two consecutive
  days (one pass can pass on the initial sync alone).
- `carlos ops hibernate-verify` unaffected throughout: it uses the embedded
  library and the instances bucket, neither of which this touches. Confirm it
  is still green after the cutover as a control.
- The edge keeps serving throughout: this changes replication only, and the
  restart in step 3 is the replicator, not the edge.

## Rollback

Any failure at or before step 4: reinstall `litestream-0.3` as
`/usr/local/bin/litestream`, regenerate the config with the original prefix,
restart `carlos-litestream.service`. The old lineage never stopped being valid,
which is the entire reason for the new-prefix rule.

## Related

- tito already runs 0.5.15 with a 0.5-format replica set, generated by the
  legacy `titogo ops litestream`. Bringing tito's config under `carlos ops
  litestream` is a separate piece of work with no binary change in it, and is
  what would deliver the retention policy and `console.db` there.
- **`console.db` is unreplicated on both boxes today** and neither this plan
  nor merging #200 changes that on its own — it lands when `carlos ops
  litestream` becomes the generator on each box.
