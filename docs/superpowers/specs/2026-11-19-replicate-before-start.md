# Replicate before start

Discussion #1290. Round 3: the fixes from the review of f1fe437e.

## The invariant

A replica either continues, without a gap, the WAL its last clean close
left, or it restarts from an uploaded full image of the live file. A start
does not serve until one of the two holds.

Two mechanisms carry it, both in `internal/lease`:

1. **The clean record.** A close whose final sync and store close succeed
   writes a record of the newest local L0 TXID and the database and WAL
   sizes and mtimes. The record lives in the agent's own directory
   (`SetContinuityDir`, `<data>/.continuity`), named from the database
   path, never in the app's tree, so the app cannot forge it. It is written
   through `os.CreateTemp` and a rename, and trusted only if `Lstat` shows a
   regular file. Every start (`ProtectStart`, `Replicate`, `Checkpoint`)
   deletes it first. With no directory set, nothing is trusted.
2. **The pin.** A SQLite read transaction, taken *before* the record is
   compared with the files. While it is held, the WAL can restart at most
   once and nothing written after it can be backfilled, so a process's
   writes stay in the WAL until litestream reads them. The pin is held
   through litestream's first sync, which takes litestream's own lock. A
   database that cannot be pinned (no WAL or shm, not in WAL mode) is not
   continuous.

When continuity is not proven, `Replicate` returns only once a full image
is **uploaded**: either litestream's own first file, when it holds every
page (a first start, or a WAL that was truncated or removed), once the
replica's position shows the replica's own monitor has uploaded it, or
else a level-9 snapshot of the live file.

## Paths

- **Ordinary wake.** `ProtectStart` runs after restore and before the seed,
  release commands and the process. A hold swap's start is such a wake. An
  overlap successor starts while the incumbent's replicator runs.
- **Claim wake, and any `Replicate` with no `ProtectStart` before it.**
  `Replicate` pins first, decides under the pin, and holds the pin through
  its first sync. A process that is already running cannot slip a write
  between the decision and the pin. Anything it wrote earlier shows in the
  files and forces a full image; anything later stays in the WAL. Claims are
  off on every box, so the claim wake is not otherwise reordered.
- **HA leases and moves (`Held.Checkpoint`).** Same rule, no exemption.
- **Restore.** A replaced file never matches the record: a full image.
- **Unit tenants and demos.** The box-wide litestream unit runs all the
  time; a demo's lease is local. Neither pins.
- **First start.** The process starts first, then a full image is uploaded
  before the wake serves. No bootstrap file: creating the database ahead of
  the app would fix `page_size`, `auto_vacuum` and encoding before the app
  chooses them, and would break the "no file means fresh" rule that seeds
  rely on.

## Failure behaviour

- The first sync is bounded by `firstSyncTimeout` (30 s). On a pinned,
  continuous start, a failure is retried with backoff inside that bound: a
  replica listing that fails once does not fail a wake whose WAL the pin
  holds. An unproven start is not retried; it fails the wake.
- A full image gets 2 minutes plus the database's size at 1 MiB/s
  (`imageBudget`), so a large database stays wakeable. Every database
  takes one on its first wake after the upgrade.
- Any failure fails the start. `cleanupFailedWake` stops the process and
  gives the lease back. The person sees "replicate <host>: ..." in `carlos
  logs --stream platform`, and the edge answers as for any failed wake. No
  record was written, so the next wake tries the full image again.
- litestream's init reads the replica's position, so an unreachable replica
  fails wakes; before this change they served with replication lagging.
  Serving read-only is not a fallback: apps migrate on boot, so a
  "read-only" start would still write.
- A continuous wake costs one local sync (milliseconds), plus retries only
  while the replica is failing.

## A replica that is already broken

No earlier release wrote a record. So each database's first start after
the upgrade uploads a full image, and its newest restore starts from that
image. Poisoned L1-L3 files remain only on point-in-time paths before it,
and they age out with snapshot retention (7 days).
