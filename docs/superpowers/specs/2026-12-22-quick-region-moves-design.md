# Quick region moves, step 1: there and back, with a pause of seconds

Status: **Approved by Paul, 2026-12-22.** Checked against main at
4885615f3. A builder check found nine gaps, all answered here. Nothing is built.

## 1. Why

Customers of a platform built on CARLOS, and CARLOS customers themselves, should be able
to move an instance to another region with very little downtime. Today an operator can do
it by hand. It is one way only, and the two production moves measured on 2026-10-21 were
offline for 148 s (1.6 GB) and 190 s (3.7 GB).

Paul approved this order on 2026-12-22. **This document covers step 1 only.**

| Step | What |
|---|---|
| **1** | **An instance moves A → B → A safely, and pauses for seconds** |
| 2 | Moves in a customer platform's own screens: staff first, then account owners, with a "please wait" page and an estimate |
| 3 | A Move button on CARLOS for an instance, then for a whole app |
| 4 | Any region and any app: region HA, always-on, sidecars, more than 256 MB of files |

## 2. Goals

1. **There and back.** A → B → A works through supported commands, with no manual bucket
   or server work and no second stop.
2. **Seconds.** For a database up to 1 GB, files up to 16 MB and an app that starts in 2 s
   or less, the median pause is **10 s or less**. It is measured by an outside visitor,
   from the last good answer before the stop to the first good answer after it.
3. **A move never loses a confirmed write.** A box that dies can still lose its last few
   seconds of writes (about 10 s while awake), as it can at any time today. A move doesn't
   make that worse.
4. **The old region is cleaned up** 7 days after a move.
5. **No region ever holds a stale copy that can win** over newer data (#2055).

**Not in step 1:** customer-facing screens, wording and tokens; whole-app moves; several
moves at once; everything the start door refuses today (region HA, always-on, sidecars,
own fleets, more than one box in the target region, a region with its own secrets key).

**Must not happen**
- Two copies running at once. The tombstone and the lease stay the only authority.
  **No claims.**
- A move that works today being refused. The one exception is a move between boxes on
  different releases (§8).
- A new protocol. Where a fast step can't prove itself, the move takes the slow step that
  exists today.

## 3. How a move works after step 1

```
 A (serving)                        console                 B (preparing)
 ───────────                        ───────                 ─────────────
 copies the replica to B, repeating ───────────────────▶    restores it, keeps applying changes
 sends the files archive            ───────────────────▶    puts files, settings and build in place
                                                            reports "ready"
                                    ready? switch
 ┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄ pause starts ┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄
 holds requests, stops the app
 last sync, tombstone, last changes ───────────────────▶
 seal (position, digest)                                    applies them, proves it matches the seal
                                    landed? open            starts the app
 passes held requests on to B       ───────────────────▶    answers
 ┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄ pause ends ┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄
 parks its copy; deletes it after 7 days
```

The states on the record stay as they are (`offline-staging` to `offline-finishing`), and
so do the checks between them. Most of the work moves from after the stop to before it.

## 4. What the test on 2026-12-22 showed

A throwaway test with simulated storage, simulated distance and a tiny app. Four clients
wrote throughout. No confirmed write was lost in any run.

| Database | Round trip | Pause |
|---|---|---|
| 30 MB | 12 ms | 1.0 to 1.2 s |
| 30 MB | 80 ms | 1.4 s |
| 320 MB | 12 ms | 1.6 s |
| 320 MB | 80 ms | 2.7 s |
| 320 MB, uploading a full image before serving, as today | 12 ms | 8.0 s |

It left out real storage, real app start time, polling between the console and the boxes,
the files archive and the digest in §5.4. So 10 s is a target to measure on dev, not a
result.

## 5. The parts

### 5.1 Each move copies into its own place

An offline move copies into `moves/@offline/<host>/<id>/replica/` in B's bucket, not
`moves/<host>/`.

This closes #2055 for offline moves by construction. A wake reads only `moves/<host>/`, so
nothing left behind by a move can ever be restored over newer data. The existing storage
permission (`moves/*`) already covers the new prefix.

- **B restores from the staged copy, and promotes at open** (changed by Paul, 2026-12-22).
  B's box restores and checks the database once from the staged replica. It copies that
  replica into `instances/<host>/` in its own bucket only once the move is open and can't go
  back, before the app may start. A wake no longer promotes anything for an offline move. An
  abort therefore leaves nothing of the move in B's own location. A durable record says the
  copy is in place, so the staged replica can never go over newer data.
- **Delete last.** The staged replica and the archive are deleted at finish, not at open.
- **A source with an unpromoted copy is refused** at stage and again at seal. Today the seal
  reads only `instances/<host>/`, so an instance that never woke after its last move could
  be sealed from an older stay's data (from reading the code, not reproduced).
- **Old leftovers.** Before the first return on a deployment, list every `moves/<host>/`
  with objects and no legacy move in flight. Removing them is a separate, approved step.

### 5.2 The old door and the CLI

- **#1093:** `--account-id` builds the path before the query string, for every verb.
- **#1094:** the old `POST …/move` door refuses a new move when Phase 1 is off. Status, cut
  and abort stay, so a move in flight can end. A customer platform's router is the one
  named caller. Confirm with its owners that it no longer starts moves there before this
  merges.
- **#1095:** a 2xx that is not an offline view is unreadable, not accepted.

### 5.3 B gets everything ready while A serves

During `offline-staging`, B's box takes a new `prepare` role. It reports each item, and
"ready" only when all are done.

| Item | How |
|---|---|
| Is B clear? | Checks what the console can't see: its own disk and bucket. An old copy of this instance is accepted under §5.7. Anything else refuses, with nothing yet offline |
| Row | Minted held, in the box's own layout (§5.6) |
| Build | The build A runs, staged by root through the existing held-stage path. Its authority becomes the offline record and A's reported release, because that path needs a host claim today |
| Files, env, timers | From an archive A sends while serving. The seal sends a new one only if the files' digest changed |
| Settings | Rendered and compared with A's, as the landing does today |
| Database | Restored once into the move's own directory, checked with `integrity_check`, then kept up to date by applying new change files as they arrive |

**The build is A's build, even if a new one ships mid-move.** Today a promote during a move
makes the landing fail. After this, B opens on the sealed build, and the ordinary update
path takes it to the newer one.

**A repeats its copy** every 2 s in the minute before the switch, and every 60 s while a
ready move waits.

**If B can't get ready,** the move ends with nothing having gone offline.

### 5.4 The switch

1. **Fast signals.** A box with a role in a move reads that move's record every 250 ms from
   "ready" until it finishes. Today it hears through a 2 s poll, a 5 s limit on full passes
   and a 15 to 20 s report refresh. This adds no listener and no new permission, only
   storage reads during the move.
2. **A stops.** Held streams are ended first, as the HA drain does, so one open stream
   can't stretch the stop. Then SIGTERM, with today's 20 s limit.
3. **A seals.** Final sync, tombstone, last copy round. The seal gains a **digest** of the
   stopped database: SHA-256 over its pages, with the WAL applied. A also sends its `-wal`
   and newest local change file (a few MB).
4. **B proves its copy.** It applies the last changes. The position and the digest must
   both equal the seal's. This replaces the restore and integrity check that run after the
   stop today. **B never opens a database whose digest differs from the seal's.**
5. **B puts the database in place** and reports landed. The replica is promoted at open
   (§5.1), so slice 3 has to keep that copy quick.
6. **Open starts the app at once,** without waiting for a visitor, the way a due timer does.

**Skipping the full upload.** Any restored database must upload a full image before it
serves (`2026-11-19-replicate-before-start.md`), because nothing proves its backup
continues from it. Here three facts prove it: the digest matches, the promoted replica
ends at the sealed position, and A's own WAL and change file are in place. Only then may
the landing write the clean record that `ProtectStart` reads. This needs a new, separately
reviewed function in `internal/lease`. The landing must not write that record directly.

Then, **as soon as the app is serving, B uploads a full image in the background**. If the
proof were ever wrong, the backup would be whole again within minutes.

**When a proof fails,** or the fast path takes over 60 s, B takes today's slower path:
throw the warm copy away, restore from the promoted replica, and upload a full image before
serving. The restored copy must match the digest too. If it doesn't, the replica itself is
wrong, so the move goes back to A and an operator is paged. The outcome says which path ran
and why.

### 5.5 Visitors during and after the switch

Today nothing is held. Visitors get a 503 page saying the address is being set up, or a
404 on a custom domain, and other regions can take about 30 s to find B.

- **A holds requests** from the stop until B opens, with the limits region HA uses: 30 s
  for each request, 64 per instance, 1,024 per box. Then it passes them to B. A request
  past a limit gets today's answer.
- **A stays listed** in its edges file, marked `moving`, so requests through other regions
  still reach it and are held. Today it drops out, and they would have nowhere to go. The
  seal door's check becomes "not listed as ready". A drops the listing once it sees B's, and
  keeps giving the answer below for 2 min more.
- **A tells other regions where the instance went.** An edge that still sends to A gets
  the existing signed handover answer naming B, retries there if the request can be
  repeated, and remembers. Today that answer works only inside one region, so this extends
  it to the region the move's record names, and to nothing else.
- **Streams and WebSockets are cut** at the stop. Their reconnects are held.
- **Uploads:** a request body stays unread while held at the edge the visitor reached. One
  that arrives through another region is held only up to 64 KiB, as today.
- **Certificate:** B being able to serve the name is checked during preparation. Today the
  runbook leaves it to a person.

The "please wait" page and its wording are step 2.

### 5.6 Landing in the final layout (#2004)

`mintHeld` always makes the old flat layout, so a moved instance is stopped a second time
to be converted. For an offline move it follows the box's own layout, normally nested. The
landing's flat-only paths follow the row instead: files, env, settings, warm files, key
adoption, parking and revert. Parking goes through the raw instance directory, because a
rename out of the bind mount fails. Phase 1 landings stay flat.

### 5.7 The way back

What refuses a return to A today, and the change:

| Refusal | Change |
|---|---|
| A's bucket still holds the old replica | No database files left counts as clear, as today. Otherwise accept it only if A's lock is a lifted tombstone `moved:<id>`, that move's seal exists and is for this host, and the replica still matches the seal's list by name and size. Otherwise refuse, as now |
| A's box still has the live link | Not refused when the box has no row and no process for the host. Preparation points the link at the sealed build |
| B may not write to A's bucket | Infrastructure: add A to B's `sibling_staging_arns`. Needs approval for each deployment |

- **Evidence first.** The check runs, and its result goes into the target's report, before anything
  is promoted over the old copy, because promoting destroys the evidence.
- The tombstone's id is used rather than `last_move`, which an aborted move overwrites.
- This also covers a longer trip (A → B → C → A), because each region's lock names the
  move that left it.

### 5.8 Cleaning up a region's copy

One function, "remove this region's copy", with one caller: the clean-up 7 days after a
move. It runs on that region's own box, which already has permission. (A second caller, for
an abort after an early promotion, went when Paul moved promotion to open, 2026-12-22.
Reviews of that code found that a late delete can meet a newer copy, so every delete here
must be signed at one fixed time and outlasted before the location is used again.)

**A durable note first.** The note names the move, the evidence and the exact list of keys,
so a crash part way can be picked up again.
- A writes it after checking that its lock is that move's lifted
  tombstone and that the replica matches the seal's list by name and size.

**Then the delete.** It takes an ordinary lease as the clean-up's owner, so nothing can
start there and a move back waits. Before each batch it checks that the lease is still its
own, the record names another region, and the box has no row and no process for the host.
It deletes only the listed keys, then the parked files and, through root, the live link.
Last, it releases the lease and marks the note done.

- **An abort doesn't wait for B,** as today, so a dead B can't block other moves.
- **An abort never deletes the sealed files** (Paul, 2026-12-23). Reviews found ways for a
  check of the old box to be wrong, and the archive may be the only copy. It stays under the
  move's own prefix in the other region, and an operator is paged when the old box no longer
  has the files. This clean-up removes it too, on that region's box, on the same schedule.
- **An aborted return leaves A's old copy as it was,** so the next attempt starts from the
  same evidence.
- If a check fails, nothing more is deleted, and it shows in system incidents.

**What "deleted" means.** The bucket keeps deleted objects for 7 more days as a safety net.
So the last trace leaves the old region **14 days** after the move. Anyone who moves for
data residency has to be told that.

### 5.9 The console runs it

`carlos move offline run` asks the console to run the move, then watches it. Closing the
terminal no longer matters. The console uses the existing decision code (`offlinerun`),
which already resumes from the record.

- One table holds the runs. A pass advances each by one decision, every 250 ms during the
  switch and every 5 s otherwise.
- After a restart the console picks up from the record and the reports.
- One move at a time for each deployment, as today.
- The hand-run doors refuse while the console is running the move, except abort.
- Each finished move stores the time of every phase and the true pause, up to the app's
  first good answer. Today's `offline_s` stops at open and reads 50 to 75 s low. Step 2's
  estimate is built from these.

## 6. When something fails

| When | What happens |
|---|---|
| Before the stop | The move ends. Nothing went offline |
| After the stop, before the seal | Back to A, by itself (Paul, 2026-12-20). If A's box died, it comes back from its backup, as after any crash |
| After the seal, before open: B fails | Back to A, by itself |
| After the seal, before open: A's box dies | **The move goes on to B.** The sealed copy is complete, and the doors accept A's last report for 2 min, as today |
| The same, but over 2 min have passed | It stops and pages an operator. It never aborts by itself, because that needs A's box and could lose the app's files. Silence never proves that a box is dead |
| Going back finds A's files missing | The archive is kept, and an operator is paged |
| After open | No automatic return. An operator is paged. A second move takes it back |
| After open: B's box is lost | It is an ordinary lost box: the app comes back from its replicated database, without its own files, as today (Paul, 2026-12-23). The archive is kept until finish. If B's location wasn't filled yet, the move lands again first |
| Between stage and finish: someone changes B's box by hand (its bucket or prefix, an older registry, a route added by hand) | Ruled out by the runbook, not detected (Paul, 2026-12-24). The instance could carry on from an older database or without some timers. If it happens: stop the instance, change nothing else, and work out by hand which copy is newest |
| A's box is gone at finish | The app is already serving from B. The move stays open, and holds up other moves, until A's box is rebuilt under its name. An operator is paged |
| The console restarts | It resumes |

Today's time limits stay as the outer limits: 10 min to seal and 15 min in all. So a large
database that can move today still can.

## 7. Approaches considered

**How the move runs** (Paul chose A, 2026-12-22)

| | Trade-off |
|---|---|
| **A. Build on today's offline move, run by the console** | Proven in production and needs no claims. It has a pause, which this design makes short |
| B. Finish the self-serve branches from October | About 45,000 lines and 900 commits behind. It keeps the long pause |
| C. Live moves with claims | Shortest pause. Shelved on 2026-10-25 after months of review rounds |

**How the pause gets short** (Paul agreed on 2026-12-22 to include it in step 1)

| | Trade-off |
|---|---|
| **A warm copy in B before the stop** | Seconds, and it barely grows with size. More work on the box, and one new safety proof |
| Restore once instead of twice, after the stop | Much smaller. By the October figures it would still pause for a minute or more, and it grows with size |
| Run on B at once and fetch data on demand | No wait for data. Needs a new storage layer |

## 8. Order of work

Each slice is its own plan and merges on its own.

| Slice | What you can see when it lands |
|---|---|
| **1. Safe copies.** §5.1 and §5.2, plus "restore once, before open" (approved 2026-10-25) and the true pause time from §5.9 | A move no longer leaves a copy that can come back. The pause gets shorter |
| **2. There and back.** §5.6, §5.7 | A → B → A on dev, with no second stop |
| **3. Seconds.** §5.3, §5.4, §5.5, §5.9 | A move that pauses for seconds, started with one command |
| **4. Clean-up.** §5.8 | The old region's copy goes by itself |

Slice 4 is switched on only after a return has worked on dev (Paul, 2026-12-20).

**Mixed releases.** Each slice that changes what boxes say to each other adds a capability.
The start door refuses a move, before anything goes offline, unless both boxes have it. So
roll both regions, and finish any move in flight first. There is no second code path for
old boxes. Nothing ships dormant: each slice is used by the next operator move.

## 9. Done when

- **Dev round trip:** ten moves each way, with a client writing throughout. No confirmed
  write lost, the live database and a fresh restore agree, and the median pause is 10 s or
  less.
- **Failure runs:** the agent, the app, the box and the console are each killed at every
  step. Each run ends as §6 says, with never more than one copy serving. No confirmed write
  is lost, except the last seconds before a box is killed. These run in the existing
  two-box simulation.
- **Proof runs:** a changed page, a missing change file and a wrong position each fall back
  to the slow path. None opens on the fast one. A damaged replica opens on neither.
- **A production round trip** with an account the platform's owner holds, on their go.

## 10. For Paul to check

**My calls, easy to change**
1. If A's box dies after the seal, the move goes on to B. After 2 min of silence a person
   decides.
2. Held visitors wait up to 30 s, the limit region HA uses.
3. A new build shipped during a move doesn't stop it.
4. "Deleted after 7 days" leaves recoverable copies for 7 more.
5. While two regions run different releases, new moves between them are refused.

**Needs approval later, not now**
- **Dev:** dev's Ireland is a region HA region, which refuses moves. Timing on dev needs a
  second ordinary region. I'll bring the exact resources and cost before slice 2.
- **Production:** the return permission in §5.7.
- **Copy:** every new message goes through copy review first.

## 11. Left to the builder

- Table and field names, report shapes, and how the pass is scheduled.
- Whether some door writes are merged to save a hop. No check may be dropped.
- Whether the digest is one stream or parallel ranges. Measure it: at an assumed 1 GB/s it
  adds about 1 s for each GB.
- How a box follows changes. The vendored follower rewrites header bytes on page 1, so it
  can't be used as it is if the digest is to match.
- Every existing reader of `instances/<host>/` must cope with B holding a promoted copy
  before the flip: the backup checks, create refusals, hostname history and import checks.
- The code fences in `AGENTS.md`: the root-read census, the record-write census, and the
  rule that every fresh-start path consults the start rule.

## 12. To settle before the slice 3 plan

From the first customer platform to read this design (2026-12-22). None of it changes
slice 1.

- **`served_by` must not list a `moving` row.** `loadEdgesJoin` lists every host in an edges
  file, so keeping A listed (§5.5) would show it there. Callers use `served_by` to tell when
  a move is over. Slice 3 leaves `moving` rows out.
- **The hold is in the edge.** A platform's own router that dials an instance's socket
  directly goes round it, and those requests fail during the switch. Such a router has to
  use the edge from staging until the move is finished. It also has to notice the move
  before the stop, which a one-minute poll may not do for a small instance.
  Proposed for slice 3: at least 30 s between the record first showing a move and the stop.
  The instance serves throughout, so the pause doesn't grow.
- **Open, for Paul: settings that differ by region.** §5.3 needs both regions' settings to
  match. An app that needs another value in B, such as its uploads bucket, would open on
  A's value and need a second stop.
- **Open, for Paul: data the platform doesn't hold,** such as uploads in an app's own S3
  bucket. The app would need to know a move is ready, copy the rest, and then let the switch
  go ahead.
