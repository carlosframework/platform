# Console database backup plan

**Goal:** the console copies its own database to the deployment bucket as it
runs, and `console restore` puts it back.
**Spec:** `docs/superpowers/specs/2026-12-23-console-db-backup-design.md`
**How:** one session builds it, with an Astra review of tasks 1-3 together
(production storage) and one of the whole branch.

## Constraints

- `CONSOLE_DB_BACKUP` unset or `off`: no file, no request, nothing changes.
  Any value but `on` or `off` stops the boot. `on` without
  `CARLOS_DEPLOYMENT_BUCKET` stops the boot.
- The console never waits for the copy, and no copy error stops it.
- Nothing deletes a database file. Restore moves the old one aside.
- Every new word people read goes through copy review before the merge.
- `cmd/console serve` and `server.go` are at their recorded sizes: new code
  goes in new files.

## How ownership works

`control/console-db/owner.json` holds `{"id": …}`; the `console_backup` table
in the database holds the same id (the marker). A runner copies only when they agree, checked
while it holds the lock.

| Copy in the bucket | Owner | Marker | Runner |
|---|---|---|---|
| none | none | any | make an id: marker first, then owner, create-only |
| any | id | same | copy |
| any | id | other or none | refuse, alert |
| some | none | any | refuse, alert |

A restore makes a **new** id. So a host that was replaced, and later comes
back to life, no longer matches and cannot copy over its successor.

Order in a restore: download, check, marker (new id, in the download), owner
(replace-only), then the database moves in. A crash part way leaves no database (the next
`-if-missing` starts again) or the old database, never a new copy.

## Review focus

1. Host dies without a stop, replacement restores, old host comes back.
2. Restore to an earlier time, run on, restore again: the second restore has
   the new history, and `-at` before the first restore still works.
3. The bucket is unreachable at boot, then returns.
4. `systemctl restart` right after a write: the write is in the copy, and the
   next console does not wait 15 minutes for the lock.
5. `console grant` run while the console serves, and while it is stopped.

## Tasks

- [x] 1. `internal/lease/restoreat.go`: `RestoreAt(ctx, dbPath, bucket,
      prefix, region, at) (bool, error)`; a zero time is `Restore`. Times are
      cut to the whole second, as `internal/dbdoor` does and for its reason.
- [x] 2. `internal/consolebackup`: `Config{DB, Bucket, Region, Store, Now,
      Logf}`, `Start(Config) *Runner`, `(*Runner).Status() Status`,
      `(*Runner).Stop(ctx)`. One goroutine: acquire, own, replicate (1 s
      poll), prove a sync each minute, and start over when the lock is lost.
      `Status{State, LastGood, Problem}`; states `starting`, `copying`,
      `waiting`, `refused`, `failing`.
- [x] 3. `internal/consolebackup/restore.go`: `Restore(ctx, RestoreOptions)`
      with `At`, `IfMissing`, `Check`, `Adopt`. Takes the bucket lock, waits
      for one left by a dead host and says so.
- [x] 4. `cmd/console/backup.go`: the setting, starting the runner just before
      the console says it is ready, a last sync and release after the workers
      stop, and the `console restore` verb under the serve lock.
- [x] 5. The `console_backup` alert (incident): refused, or no proven sync for
      20 minutes. A line on `/fleet/backups`, and in its JSON.
- [ ] 6. README: the setting, restoring, the alert's row. Copy review.
- [ ] 7. Reviews, CI, Paul's merge.
- [ ] 8. After the release, in `carlos/opentofu`: the setting, `restore
      -if-missing` on first boot, the bucket policy and its 7-day rule, a
      host-replacement step in `live-check`, and the guide's section 7.
