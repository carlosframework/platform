# Region HA for existing instances, and moves between HA regions

Status: **Approved by Paul, 2026-12-26.** Nothing is built. Checked against main at 6b8256f01.
Astra reviewed it twice. The second round's findings are answered here but not reviewed again.
Discussion #2161. This is the operator migration slice (N-HA7) and P4 of the region HA
design (`2026-10-26-region-ha-without-claims-design.md`, cited **RHA**). It also covers
moves of storage-generations hosts (#1253, `2026-11-12-region-ha-storage-generations-design.md`,
cited **GEN**) and changes the order of `2026-12-22-quick-region-moves-design.md` (cited **QM**).

## 1. Why

Paul, 2026-12-26: "surely we need to design HA moves. Don't we want all hosts to be HA
eventually?"

Today an instance is HA only if it was created in a region with HA on. Everything older stays
ordinary for good, and no move may touch an HA instance or a region with HA on. So each region
that gains HA loses moves, and no region can retire its old box (RHA gate G5).

**What HA means here.** Two things that are easy to mix up:

- **The HA format:** the bucket holds everything the instance needs (database, files, secrets,
  schedules), and a release marker says the last copy is complete. Any box of the region may
  then run it.
- **More than one box:** a region with a group and a load balancer.

A region with one box can run the HA format today. This design converts instances to the
format where they are. A second box is a separate, later choice for each region.

## 2. Goals

1. An operator converts an existing instance to HA in place. It stops once, for about as long
   as a restart, and loses nothing.
2. An HA instance moves from any HA region to any other and back, whether each has one box or
   several.
3. **No confirmed write is lost by a conversion or a move.** The usual limits for a box that
   dies stay as they are.
4. The pause of a move reaches the QM goal: a median of 10 s or less up to 1 GB, seen from
   outside. The first version may take up to 60 s.
5. One kind of move is developed from here on.

**Not goals:** seed import into HA regions (RHA P5, also needed for G5); switching a region
from one box to a group; whole-app moves; customer screens and wording; faster takeover after
a crash.

**Must not happen**

- Two copies running. The lease in the bucket stays the only authority. **No claims.**
- A conversion that drops a file, a secret or a schedule without saying so.
- A converted customer instance that can do less than before (§5.4).
- A move that converts between the two formats on the way.

## 3. Approaches considered

| | Trade-off |
|---|---|
| **A. Convert in place, then one HA-to-HA move** (Paul chose this, 2026-12-26) | Conversion comes first, but G5 needs it anyway. One move to build and keep |
| B. Teach today's move to convert in both directions | Mixed moves sooner. The conversion code goes away once everything is HA, and a move is the worst moment to change format |
| C. HA-to-HA only, mixed moves refused | Least work. Older instances in HA regions stay stuck |

## 4. The rules both parts rest on

Each is enforced in one place, in `internal/lease`, and checked by the simulation. A conversion
or a move is called an **operation** here.

| | Rule |
|---|---|
| **R1. The lock names the operation** | From the moment the app has stopped until the operation ends (and in B, from the moment it is prepared), the instance's lock carries the operation's id, its step, and the lock it replaced. No wake takes it, on any box. Only that operation's worker does. It is never deleted, so nobody ever sees "no lock" and starts fresh |
| **R2. Replacing a worker needs proof** | Another box takes over a step only once the first has confirmed it stopped, or EC2 has confirmed it terminated. Silence and expiry prove nothing. The same as RHA §9 |
| **R3. Nothing is let go until it is safe** | The box that stopped the app keeps the lease and its local copy until the database, files, secrets and schedules are in the bucket and read back. If that fails, it starts the app again from its own copy, under the same lease. **It never writes an unclean marker** |
| **R4. A late write can do no harm** | Storage can apply a request after its sender has died. So an operation writes to a place of its own, or only where nothing exists yet, or only over the exact version it read. A place is used again for a later stay only once every write from the earlier one has had time to land or fail (QM §5.8's rule) |
| **R5. The seal is a list, not a position** | It names each object with its exact version, the files manifest, and a digest of the stopped database. Two different sets of files can end at the same position |

Older boxes already refuse a lock with a field they don't know (GEN slice 0), which is the safe
answer. A new capability in the edges file, on every box concerned, is required before an
operation starts.

## 5. Part one: converting an instance

### 5.1 Which instances

A read-only report comes first: `carlos system ha-readiness [--region r]`. For each instance it
says ready, or names every reason it isn't. It changes nothing, and it is the first thing built.

**Can't convert yet**, each named in the report:

| Reason | What happens |
|---|---|
| Flat layout | The layout pass converts it to nested first. Then it is ready |
| Always-on, an outside address, a container runtime, its own systemd unit, a customer's own fleet, extra copies, a sign-in gate, a demo | Stays ordinary. HA doesn't support it today, and lifting each limit is separate work |
| A move or a run in progress, or a seed import not finished | Wait, then ask again |
| Created from a seed, even long ago | Stays ordinary. The record keeps the seed's source, and HA refuses to wake one. Letting go of the source safely is its own small piece of work |
| Batched or daily replication | Stays ordinary until HA rows accept those classes (N-HA6 says they should) |
| Files HA can't store completely | See below |

**Files are the main risk.** An HA wake that can't reuse the local copy rebuilds the files
folder from the bucket alone. Anything the bucket lacks is gone from the running app. Today
the publisher skips files over 64 MiB, symlinks, sockets and unreadable files, and it doesn't
record empty folders or app folders beside the files folder. So:

- The report walks the whole tree and names what wouldn't survive.
- An instance with any such entry is refused. There is no override.

### 5.2 The steps

One instance at a time per box. The console asks, and the instance's own box does the work.

1. **Check** §5.1 again, plus: the region has HA on, the box may serve the instance's pool, it
   has a files store and the same secrets key as the rest of the region, and it is the only box
   holding a local copy.
2. **Reserve** the instance on its shared record. From here the console refuses anything that
   would conflict: a deploy to it, a move, a sign-in gate, a delete.
3. **Stop** it, and put the operation in the lock (R1). Requests are held at the edge as for a
   planned HA handover, 30 s each. Jobs that are writing schedules finish first.
4. **Prove the database.** The local copy has to continue the bucket's history. A copy that is
   provably older is replaced from the bucket. If it is neither, it may hold a last write that
   never reached the bucket: the conversion is refused, both copies are kept, and an operator
   decides. Then sync, and check that a restore from the bucket gives the same database.
5. **Prove the secrets.** The secrets backup under `files/0/` and the local secrets must agree.
   If only the backup has them, they are put back first. A missing or differing one is refused.
6. **Publish the files, secrets and schedules** in the HA form. Walk the tree again, now that the
   app has stopped, and compare every entry with what the bucket gives back.
7. **Switch.** Write the local release record, then replace the lock with a clean HA release
   marker, still naming the operation. **This is the point of no return.**
8. **Stamp the record** `ha: true`, through a console door that accepts only this operation. The
   reservation stays.
9. **Let go:** take the operation out of the marker, then clear the reservation. The next wake
   finds its own marker and an unchanged copy, so it downloads nothing. If the instance was
   awake, it is started at once.

**Crashes.** Before step 7, the lock goes back to what it was and the instance is ordinary, as
before. From step 7 on, the same steps are repeated until they are done. Going back
is itself a conditional write over the exact lock the box last read, and the reservation is cleared
only once that write has won. So a step 7 write that arrives late loses, and if it arrived first,
the box carries on forward.

An instance that has never been opened has no database to prove. It is refused with "open it
once first".

**New code:** today a clean marker comes only from a running HA lease, and an HA lease can't be
taken where there is already data. So step 7 is one new function in `internal/lease`. It refuses
without the proofs from steps 4 to 6, and nothing else may call it.

### 5.3 Going back

There is none after step 7, as for instances born HA. As a safety net the box keeps its
pre-conversion files folder for 7 days if the disk has room for it, and says so if not. The
database can already be read back to any moment in the last 7 days.

### 5.4 Before any customer instance is converted

A conversion takes some things away today. These must work for HA instances first:

- moves (part two, shipped and rehearsed);
- the backup page, restore proof, the restore drill and plain copies;
- turning on a sign-in gate or batched replication: allowed, or refused with a clear sentence;
- **files HA can't store.** An app can create one long after its conversion, and today an HA
  instance then loses it at its next restore, without a word. This is true of every HA instance
  now. Either HA learns to store them, or the box keeps such an instance to itself and an
  operator is told.

Until then the tool runs only on dev and on our own instances.

### 5.5 Rolling it out

- New regions come first: `CONSOLE_HA_REGIONS` for a one-box region, so new instances there are
  born HA and the backlog stops growing. This too waits for §5.4.
- Then our own instances, then customers', a few a day, sleeping ones first. An awake one is
  converted in its quietest hour.
- Any failure stops the run for the whole region and pages an operator.

**Customers aren't asked one by one** (Paul, 2026-12-26). B10 (2026-11-05) says nobody is placed in the HA pool without
consent. Conversion places nobody: the instance stays on its box, in its pool, in its region.
Moving it to a group box stays a separate step under B10.

## 6. Part two: moving an HA instance

### 6.1 The idea

An HA instance that has stopped cleanly is complete in the bucket. So the move copies that, and
the new region starts it like any HA instance another box has released.

```
 A's region (serving)                    console            B's region (preparing)
 ────────────────────                    ───────            ──────────────────────
 one box copies the current state ─────────────────────▶    one box checks it, restores it,
 to B's bucket, repeating                                    keeps applying changes: "ready"
                                         ready? switch
 ┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄ pause starts ┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄
 holds requests, stops, publishes
 seals: exact list, digest
 lock: clean marker + "moving"
 copies the last changes ──────────────────────────────▶    proves the copy equals the seal
                                         open               puts it in place, starts the app
 passes held requests on to B ─────────────────────────▶    answers
 ┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄ pause ends ┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄
```

The console's states, the record, `carlos move offline` and `run` stay as they are.

### 6.2 What is copied

- **The database:** the exact files that restore it at the stop, from the current generation, or
  from the root where the region doesn't use generations. They include the last small change file,
  which B's first generation needs. In transit they always have one flat shape. History isn't
  copied, so restoring to an earlier moment starts again in B.
- **Files, secrets and schedules:** the manifest and the objects it lists. The manifest holds full
  object names, so both regions must use the same prefix.
- **The build state.** Settings and certificates are rebuilt in B, as today.

**The seal** is written by the box that stopped the app, while it still holds the lease (R3, R5).
Jobs that are writing schedules finish first, as in §5.2, so no job runs twice in B. For the fast
path it also holds the last write-ahead log and change file, a few MB. After it, the
copy needs nothing from any box in A. So there is no files archive to make or park.

It goes to `moves/@offline/<host>/<id>/`. Each copier writes under a number of its own there, so
an old copier's late write can't touch the copy that counts (R4).

The start door also keeps today's checks: both regions share the secrets key, and a box in B may
serve the instance's pool.

### 6.3 The lock in A

- The stop writes a clean marker that names the move (R1). Nobody starts the instance from it.
- **Abort** takes the move out of the marker. Any box in A then starts the instance
  normally. It needs a finished seal; §6.8 covers a box that dies before that.
- **Finish** turns it into a permanent "moved to B" lock. It stays when the old copy is deleted,
  so a box that comes back late never finds an empty place and starts fresh. Only a move back
  may replace it, and aborting that move puts it back.

### 6.4 Who does the work

- **The copier in A** is the box that holds the instance, or for a sleeping one the box that last
  released it. **The preparer in B** is chosen by the rule that places a cold wake. Both are named
  in the move's record, and R2 covers replacing them.
- **Nobody else has to answer.** Today every box in A must report. Here only the lock matters, so
  a box that joins, leaves or dies elsewhere in either region doesn't stop a move.
- **The instance is served as before while B prepares.** Today any move on the record removes the
  HA routing entry, which would cut it off for the whole preparation. It will stay listed until
  the stop, and then answers through the hold.

### 6.5 Landing in B

By the preparer:

1. **During preparation:** B's place must be empty, or hold a "moved" lock from an earlier stay
   whose old copy has been cleared (§6.7). The preparer puts the move into B's lock (R1), with the
   seal's identity once there is one. If that place had a lock, it is kept inside.
2. **Before open:** restore from the staged copy, or finish the warm one. Its digest must equal
   the seal's, on the fast path and the slow one. B's own place is still empty.
3. **After open:** copy the sealed files to B's place, writing only where nothing exists (R4).
   Every attempt copies the same sealed bytes, so a repeat or a late write changes nothing. Then
   check the whole place against the seal.
4. **Put the schedules** in the box's registry, and write the local release record. Only a box
   that has itself restored and checked this seal may write that record. A replacement either does
   so first, or writes none, and the first wake restores from the bucket.
5. **Turn the lock into an ordinary clean marker** naming this box, at the seal's position, in one
   conditional write. Only now can the instance start in B.
6. **Wake it once,** even if it was asleep. On a group box that starts its first generation from
   the landed copy, as for any host without one. On a single box it uses the copy as it is.

Before open, an abort puts B's lock back to what it held, or leaves an "aborted" lock that a later
move may replace. After open, a crash at any step repeats that step.

A half-filled place can't be started, because the lock still names the move. The staged copy never
authorises a start by itself (RHA §14, requirement 1).

### 6.6 The pause

What has to fit, for 1 GB: the stop, the last copy, putting it in place, and the first wake. The
QM test measured 1.0 to 2.7 s with a warm copy and no full upload. The rehearsal on 2026-12-26
took 70 to 78 s for the stop and seal alone, mostly boxes waiting for their next pass. So the
first version uses the 250 ms signals of QM §5.4 from the start, and restores after the stop.
The second adds the warm copy.

Requests are held in A and passed on to B, as QM §5.5 describes: 30 s each, 64 per instance,
1,024 per box. Today a hold hands over only inside one region. It is extended to the region
named in the move's record, and to nothing else.

### 6.7 There and back

A's old copy must never win over newer data. At the seal, A's box also records **everything** in
the instance's place, not only what was copied: earlier generations, their pointer file and older
versions of files. That inventory is what may be deleted.

- **For a move back,** a box in A checks the "moved" lock and the inventory, deletes exactly what
  is listed, and confirms that only the lock is left. Only then may the new copy be put in place.
  If anything doesn't match, the move is refused before anything stops.
- **With no return,** the same function does this 7 days after the move. The bucket keeps deleted
  files for 7 more, so the last trace leaves the old region after 14 days (QM §5.8).
- QM §5.8's protection against late deletes applies. The clean-up runs under R1.

Storage permissions are needed in both directions for each pair of regions, for single boxes and
groups. That is an infrastructure change, approved for each deployment.

### 6.8 When something fails

| When | What happens |
|---|---|
| Before the stop | The move ends. Nothing went offline |
| The stopped app's last writes can't be stored | The same box starts it again from its own copy. The move ends. Nothing is lost |
| That box dies after the stop, before the seal | The move is given up. Once the box is confirmed gone, another box in A removes the move from the lock and recovers the instance as after any crash, keeping GEN's lowest allowed position. It loses at most what that crash would have lost |
| After the seal, before open | Abort: any box in A starts it. Its files in A were never touched |
| The copier or the preparer dies | Another box in the same region carries on once the first is confirmed gone |
| After open | It goes forward only. B finishes from the sealed copy, on any of its boxes |
| A comes back believing it owns the instance | Its writes fail, and it can't take the lock. It stops the app |
| The console restarts | It resumes from the record |

Once A has sealed, no single box in either region is needed to finish or to go back. Today, losing
A's box at the wrong moment needs an operator.

## 7. What this changes in the quick moves plan

QM slices 2, 3 and 4 are written for ordinary instances on one-box regions. If every instance
becomes HA, they would be built for a format that is going away.

**Decided (Paul, 2026-12-26):** build them once, here, for HA instances only. Today's move stays as it is for
instances that can't convert yet. It works in one direction, with a pause of one to three
minutes.

- QM §5.1, §5.4 (signals, digest, skipping the full upload), §5.5, §5.7, §5.8 and §5.9 carry
  over, with their approved limits.
- QM §5.3's archive and §5.6 (landing layout) are no longer needed.
- QM §12's open questions still have to be answered before the fast slice.

**The cost:** quick moves reach customers only after their instances have been converted.

## 8. Order of work

Each slice has its own plan, review and merge. Nothing ships without a caller.

| Slice | What you can see when it lands |
|---|---|
| **1. Readiness report** (§5.1) | One command says how much of each region could convert, and what stops the rest |
| **2. Conversion** (§4, §5.2, §5.3) | Our own instances on dev convert, keep everything, and then survive losing their box |
| **3. HA move** (§6.1 to §6.5, §6.8) with the fast signals | An HA instance moves between two dev regions, and aborts cleanly. One direction, up to 60 s |
| **4. There and back** (§6.7) with the clean-up | A round trip on dev |
| **5. Seconds** (§6.6: warm copy, held requests across regions) | A median pause of 10 s or less |
| **6. Parity** (§5.4) | Backups, proofs and copies work for HA instances. Customers' conversions can start |

Slice 6 can run beside 3 to 5. Customers' conversions wait for slices 4 and 6. Slice 5 can come
after them.

**Where dev tests this.** Turn HA on in dev's UK region, which has one box. Then dev has both
kinds of region: Ireland with a group, the UK with one box. A move between two groups is tested
in the simulation until a second group region exists. Ordinary moves have nowhere to run on dev
already, so nothing is lost.

## 9. Done when

- **Conversion:** 100 instances in the simulation and every one of ours on dev convert, with the
  agent, the box and the console killed at every step. Database, files, secrets and schedules
  match before and after. A converted instance then comes back on another box.
- **Moves:** ten round trips between the group and the one-box region with a client writing
  throughout. No confirmed write lost, and never two copies serving.
- **Failures:** every row of §6.8, in the existing seeded simulation, with members joining,
  leaving and dying during the move.
- **Pause:** measured from outside, up to 1 GB.
- **A production rehearsal** with our own app, on Paul's go, before any customer's instance.

## 10. My calls, easy to change

1. The readiness report comes first, because it shows the real size of the job.
2. No override for files HA can't store.
3. No way back to ordinary after a conversion.
4. Restoring to an earlier moment starts again after a move. Copying 7 days of history would
   make every move larger.
5. The old region's copy is deleted after 7 days and unrecoverable after 14, as in QM.
6. A few customers' conversions a day, and stop at the first failure.

## 11. Left to the builder

- Command, field and state names, report shapes, and how the passes are scheduled.
- Lost answers at every conditional write, each with a test.
- Checking the two required secrets by opening the backup, and carrying the whole wake state:
  schedules, registrations, next due and replication.
- The lock's exact format for R1, so long as every older reader refuses it.
- The code fences in `AGENTS.md`: the root-read and record-write censuses.
