# Backing up the console's own database: design

Discussion 2130. Draft for Paul, 2026-12-23. It replaces the hourly copies in
the outline he approved, after he asked "Should the console database not use
litestream?" It should.

## Why

`console.db` holds a deployment's accounts, members, app records, placements
and sign-in keys. CARLOS replicates every app's database to the bucket, but on
a self-hosted install the console's own has only the daily disk snapshot, so
losing the host can lose a day of changes. (The flagship is covered by a
hand-made setup. It is not part of a normal install.)

## What people get

- With `CONSOLE_DB_BACKUP=on`, the console copies every change to the
  deployment bucket as it runs. Losing the host loses about a second or two.
- The database can be put back as it was at a time in the last 7 days, or a
  little before that time: hourly files replace the ones by the second, so it
  is usually less than an hour. The command says up to when it holds every
  change. Times are by the clock of the server that made the copy.
- A replaced console host gets its database back by itself, on first boot.
- One command does the same by hand:

      console restore                          # the newest copy
      console restore -at 2026-12-23T14:00:00Z # as it was then
      console restore -check                   # test the copy, change nothing

- If copying stops, operators get an alert, and the backups page says how old
  the copy is.

## How

- **The copier is the one that already backs up sleeping apps**
  (`internal/lease`, our patched litestream), running inside the console's own
  process. The console binary already links it.
- **Where:** `control/console-db/` in the deployment bucket, each database's
  copy in a directory of its own, and `owner.json` beside them (below).
- **Starting never waits for it.** The console opens its database and serves;
  copying starts beside it. Every start sends one full image, so nothing has
  to be proved about what happened while the console was stopped (an operator
  running `console grant`, a crash). A console's database is a few megabytes.
- **The lock** apps use is held on each copy, and whoever takes over, a start
  or a restore, holds the lock of the copy it takes over from until it has. A
  console that stops gives its lock back. One that crashed leaves it for up to
  15 minutes: until then its next start serves and does not copy. (Until
  Astra's fifth review a start did not wait. The copy it took over from could
  go on under it.)
- **It polls each second** rather than the 10 s apps use. An app is copied
  once more as it goes to sleep; a console never sleeps, so the poll is the
  whole loss.
- **Stopping:** after the workers are joined (`stop.go`), one last sync and
  the lock's release, for up to 10 s. That fits in systemd's 90.

### A new, empty console must not bury a good copy

A host that is replaced comes up with an empty database. If it simply started
copying, the newest copy would be an empty console. So:

- **Nothing is ever copied over anything.** Every start of the copying, and
  every restore, makes a new id and writes under it, a whole image first.
  Nothing else ever writes there. (Until Astra's third review all starts of
  one database wrote to one place, and before the second all databases did,
  each guarded from the others. The guards kept having gaps.)
- `owner.json` names every id: the current one, the ones before it, and the
  one being made, which it names before anything is written there. So nothing
  is left in the bucket that nobody deletes, and copies without an
  `owner.json` always mean that it was lost. No console copies then until a
  person puts back its newest version, or adopts a database. The newest version
  is always right: it was there when the file was deleted. An older one is not
  looked for, and can lose the copies made since. What nothing names, the
  running console finds and deletes after 7 days.
- An id becomes the current one once its image is whole, and only if
  `owner.json` is as it was when the id was named. Any other write in between
  ends it. So of two that would take the copy over one fails.
- The database holds the id it is copied under, in a table of its own
  (`console_backup`). (The draft had a file beside the database. A file
  outlives a deleted database, and the empty one made next to it would have
  passed.) A console takes over only from the id its database names. Otherwise
  it serves, logs what to do, and alerts.
- A start that is cut off leaves in the database where the copy it was to
  replace ended. The next start takes over only if it still ends there.
- A server's disk put back from an old snapshot names the right id and has old
  data. The copier records every change on disk before it sends it, so records
  that end before the copy does show it, and the console refuses. An older
  file of the same database put back by hand, beside newer records, is caught
  by a count that goes up every 10 minutes in the database and then in the
  bucket. A file younger than that, or a database that lost its last moments
  to a power cut, takes over; what it lacks is in the copy before it (`-at`).
- `console restore -adopt` takes the copy over for a database moved by hand,
  once it is known to be whole and a console's.
- The copies before the current one stay readable for 7 days after they ended.
  The console then deletes them. What a start that was cut off left goes after
  an hour.
- A copy that takes over counts as the current one from two seconds later, so
  that `-at`, which goes by whole seconds, can reach the last change of the one
  before it.
- A restore keeps every other console command that opens the database out until
  it is done, so none can make a database it would have to replace.
- The template runs `console restore -if-missing` on first boot, before it
  makes the first operator. With no copy in the bucket it does nothing.

### Restore

The console must be stopped (`restore` takes the serve lock). It downloads to
a file beside the database, runs SQLite's integrity check, moves the current
database to `console.db.before-restore-<time>`, and puts the copy in place.
Nothing is deleted. It then prints what a restore does not bring back:
`alert-connectors.key`, and the follow-up the docs already require
(`carlos inference authority recover`).

### Who can read the copies

They hold sign-in keys, and today every host's role can read the whole
deployment bucket. The template's bucket policy refuses
`control/console-db/*` to everything but the console's own role and the
operator roles. Old versions are removed after 7 days, so nothing deleted
lasts more than 15 days, which is what our data policy allows.

On a single-host install the console shares its host and role with apps'
platform services, as the database file itself already does.

## Turning it on

- Off unless set. **The flagship stays off**: its hand-made copier already
  replicates the same file, and two on one database corrupt each other's
  records. Moving it over is a separate change that needs Paul's go.
- The console refuses to start copying if it finds litestream's own directory
  (`.console.db-litestream`) freshly written beside the database.
- The self-host template turns it on for new installs in the release this
  ships in. The guide tells existing installs which lines to add.

## Approaches

1. **CARLOS's own copier inside the console (picked).** Seconds of loss, any
   moment in 7 days, and code we already run for every app.
2. Hourly snapshots. Simpler, but loses up to an hour, and is a second backup
   system to look after.
3. The separate litestream daemon, as on the flagship. A trial on 0.5.15 lost
   writes without an error when the daemon restarted (95 of 305 rows). That
   was the objection to litestream, and it does not apply to approach 1.

## Checked before writing this

A throwaway test ran approach 1 against a console database under constant
writes, and read the copy back without a clean stop. With the apps' 10 s poll
it had 451 of 1,706 writes three seconds after the last one. With a 1 s poll
it had all 1,588. The slowest write took 0.13 s.

## Tests that must exist

- Kill the console mid-write: the copy has everything older than a few seconds.
- Changes made while the console was stopped are in the copy after a restart.
- A restore refuses while a console is running, and a restarted one copies at
  once.
- An empty database never replaces an existing copy.
- `-at` returns the state at that time. A damaged copy is refused and the
  current database left alone.
- The bucket unreachable at start, and for an hour: the console serves, the
  alert fires, and copying resumes.
- The template's live check: replace the host, and the operator can still
  sign in to the same accounts.

## Not doing

Copies in a second region, moving the flagship, or backing up each host's
`registry.db`.
