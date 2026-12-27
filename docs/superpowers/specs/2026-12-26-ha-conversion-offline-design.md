# Converting an instance to HA with the offline move's stop

Status: **approved by Paul, 2026-12-27.** Nothing is built. Reviewed three times by Astra, the limit.
§4 was changed the same day, on Paul's go, then cut further (see there). Discussion #2161. Replaces §5.2 of
`2026-12-26-ha-conversion-and-moves-design.md` (cited **HAC**) and slice 2 of its §8. The rest of
that design stands: which instances can convert (§5.1), no way back (§5.3), what customers'
instances wait for (§5.4), and the rollout (§5.5). **GEN** is
`2026-11-12-region-ha-storage-generations-design.md`. The in-place plan this replaces
(`plans/2026-12-26-ha-conversion.md`) failed three reviews and is not to be built.

## 1. The idea

The first plan changed the instance's format while the instance could still wake. Nearly every
serious finding came from that. The offline move already takes an instance offline on every box of
a region and holds it there with a lock no wake can take. It is live and rehearsed. So:

> **Stop the instance the way an offline move does. Copy its data to a fresh place. Prove the
> copy. Then switch to it as HA, in one step.**

The price is time. HAC §5.2 promised one restart. This takes the instance offline once, for about
one to three minutes (§6).

## 2. Goals

- An ordinary instance becomes HA on the box that serves it, with the same database, files,
  secrets, schedules and address.
- Until one named step, it can go back to what it was. From that step on, everything needed to
  finish is in the bucket.
- No confirmed write is lost, and two copies never run.

**Not goals:** converting without a pause, changing region or pool in the same step, going back.

## 3. Approaches

| | Trade-off |
|---|---|
| **A. The offline move's stop, then a fresh copy** (Paul, 2026-12-26) | One pause of minutes. The hard part, stopping it everywhere, is shipped. Needs one piece of work first (§4) |
| A2. The same, without a fresh copy | Less work. But a backup request sent before an old crash can still land later, and replace good data with older data. No check can rule that out |
| B. In place, under the ordinary lock | A pause of seconds. Failed three reviews |
| C. Wait, and convert as part of a move to another region | No work now, but most instances have no reason to change region |

## 4. First: storage generations on single boxes

*Changed on Paul's go, 2026-12-27. The first version let a box carry on in the same generation after
a clean stop. Its plan's review showed that a request sent before the stop can still land
afterwards, and change what a restore to an earlier moment returns. A second version made the copy
at sleep, so the wake wouldn't wait for it. Measuring real wakes showed it would save too little
for the risk it adds, so that is dropped too.*

HA already has fresh places. In a group region, each wake copies the database into a new numbered
folder, a **generation**, and one small file, `head.json`, says which one is current. Late writes
to an old one do no harm. Every reader already follows that file. But only group members use
generations. Single boxes refuse them.

So one change: **a single box takes generations the way a group member does,** a new one at every
wake, whoever held the last one. No two wakes ever write to the same folder.

**What it costs.** Seven days of wakes on our group boxes, where the box still had the database,
which is what a single box nearly always has:

| | Median | Slowest tenth from | Slowest |
|---|---|---|---|
| Dev, Ireland (44 wakes) | 0.4 s | 1.6 s | 1.8 s |
| Flagship, US (36 wakes) | 0.5 s | 4.5 s | 5.8 s |

The plain layout spends almost nothing there. The slow ones are databases with a long tail of small
backup files, which is #1781's to fix. Australia isn't measured. Its lock store is in Ireland, so
expect more there, and measure it before any instance there uses this.

- **#2176 is settled before customers' instances use it.** After a crash, a start in generations
  leaves out what only a snapshot has. The plain layout doesn't.
- **#2178 is fixed before customers' instances use it.** If the answer to a lock write is lost, a
  single box can be unable to wake an HA instance until its agent restarts. That's true of the plain
  layout today as well.
- **#2144 no longer holds this up.** A copy takes snapshots as they are, as every restore does today.
  The conversion makes its own from a stopped database and proves them.

This ships and is tested by itself, before any conversion. Instances without a `head.json` behave
as they do today. A box that serves a converted instance can't go back to an older release, so the
box enforces a lowest version, as GEN does for groups.

## 5. The steps

| # | Step | How |
|---|---|---|
| 1 | **Check** | HAC §5.1, asked again now. Exactly one box can run the instance, and it can run it as HA. Every box of the region has the new release |
| 2 | **Stop** | The record says "converting". Every box holds its row, blocks wakes and reports. Schedules are frozen: deliveries, changes from the app, and the regular pass all finish or are refused first. The serving box pauses the backup, **keeps the instance's lock**, and stops the app. For a sleeping instance it takes the lock. This is a stop of its own: the move's stop saves and lets the lock go |
| 3 | **Final save** | Under that same lock, the box proves its database continues the one in the bucket **before** it writes anything. Then it saves the last changes, and turns the lock it holds into `moved:<id>` in one conditional write. The lock is never free in between |
| 4 | **Copy** | The database, by exact version, into a new generation. Every file as an HA object. Secrets as in HAC §5.2 step 5: one that only the bucket has is put back first, and a conflicting or unexplained missing one is a refusal |
| 5 | **Prove** | Restore from the new generation and compare it with the stopped database. Read every file back and walk the folder again |
| 6 | **Fence** | Rewrite the ordinary files manifest with this conversion's mark and nothing else changed. An older request can no longer replace it |
| 7 | **Seal** | One write-once object with everything another box would need (§5.1) |
| 8 | **Convert** | One conditional write to the record: `ha: true`, state "landing". **The point of no return** |
| 9 | **Land** | One box is named on the record as the lander. It puts the schedules in its own registry, then makes three writes from the seal: the files manifest, `head.json`, and last the lock, straight from `moved:<id>` to a clean HA marker. The marker names the conversion and **the box that landed it**, which now looks after the schedules |
| 10 | **Let go** | First check that the box in the marker is still alive. If it has been terminated, another box takes over its duties, as after any lost box. Then state "releasing": every box releases its row, and the reservation is cleared. If the app was awake before, it starts |

**The box that landed it** keeps its local copy only if it's also the box that made the seal, and
only after comparing the two again. Any other box restores from the bucket at the first wake.

**Landing needs no running HA lease.** Each write is conditional on what the seal names, and
repeating it finds its own result. A second lander is named only once the first is confirmed
stopped or terminated (HAC R2). The last write is one new function in `internal/lease`, and nothing
else may call it.

### 5.1 The seal

- The conversion, the instance's lifetime, the box, the bucket and the place.
- The new generation, its files, its last position and a digest of the database. They're real
  copies, not references to old versions that expire.
- The complete new files manifest, and the mark of the one it replaces.
- The exact `head.json` to write, and everything in the marker but the landing box.
- The schedules, the next due time, the backup setting, any update result waiting to be reported,
  and whether the app was awake.

Before step 8, the box also checks that every other box that could take over has permission to
read all of it, and can open the secrets.

### 5.2 Going back, or going on

- **Both are decided on the record**, by a conditional write on the same state. An abort first
  writes "reverting", and only then touches the lock. So a conversion and an abort can't both win.
- **An abort** reopens the instance only on the box that stopped it, from its own copy.
- **If that box is gone,** a complete seal is finished, not aborted. Without one, the instance
  recovers as it would from that crash today, once the box is confirmed terminated.
- **After 10 minutes** without step 8, it aborts by itself, if the box that stopped it is there.
  Otherwise it pages.
- **After step 8** it only goes forward. If it isn't finished 10 minutes later, it pages. The lock
  is renewed until then.
- Nothing from an unfinished conversion is deleted while it could be the only copy. Seven days
  after an abort, its own generation is deleted. Uploaded files stay, since a later attempt may be
  using the same ones. Nothing collects unused ones today.
- Each attempt uses a generation number never used before, so a slow writer from an earlier
  attempt can't touch this one.

## 6. The pause

The rehearsal's stop and seal took 70 to 78 s, nearly all of it boxes waiting for their next pass.
This adds a copy inside the bucket, the restore check and the file uploads, which grow with the
instance. I estimate one to three minutes for a small one. Dev will measure it.

- **Visitors get an error page during the pause.** Requests aren't held.
- **Schedules carry over as recorded.** A one-off job that falls due during the pause runs
  afterwards. A repeating one may skip that turn, as in an offline move.
- **Sleeping instances go first,** so most will convert without anyone noticing. An awake one waits
  for its quietest hour.
- Uploading files before the stop would shorten it for large instances. That's for later.

## 7. When something fails

| When | What happens |
|---|---|
| A check fails before the stop | Refused, with the reason. Nothing went offline |
| Copying, uploading or proving fails | Abort. It starts as it was |
| The box's copy doesn't continue the bucket's (step 3) | Nothing is written. It stays offline, both copies are kept, and an operator is paged. This is the one case that doesn't come back by itself |
| The box dies before the seal | It recovers as from any crash, once the box is confirmed gone |
| The box dies after the seal | Another box that can serve it finishes from the seal. In a one-box region that's the replacement |
| A box joins, or comes back, halfway | It reads the record before it may start anything, so it holds the row too. If it comes back after the end, it finds the conversion done and releases its row |
| A box dies while the others let go | Confirmed termination counts as its answer |
| The lock is lost before step 8 | Step 8 isn't taken. It aborts |
| An answer is lost, or the console restarts | Every step reads before it writes. The record says where it was |
| Someone changes the instance meanwhile | A deploy, a move, a delete, an expiry, a sign-in gate and extra copies are refused where they write the record, not only in the console. Step 8 checks the instance still qualifies |

## 8. Reused and new

**Reused:** the source half of the offline move (hold, fence, process checks, reports, the `moved:`
lock), the restore proof, the copy into a generation, the HA file format, and `head.json`.

**Not reused:** its staging, target steps, parking, opening and finishing. They assume two regions,
and a target that starts empty. The conversion gets its own states on the same record.

**New:** §4, a stop that keeps the lock, the schedule freeze without the moves switch, the check in
step 3, the seal, the record write, and the landing.

Moves between HA regions (HAC §6) need the same seal, landing and fresh place, so slice 3 gets
smaller.

## 9. Order and proof

1. **Generations on single boxes** (§4). Its own plan, release and dev drill.
2. **A start after a crash that uses the last snapshot** (#2176). Its own short design. The snapshot
   fix (#2144) goes ahead by itself. The lost lock answer (#2178) is fixed alongside.
3. **Conversion**, in the seeded simulation: the agent, box and console killed at every step,
   answers lost at every write, boxes joining and returning, and late requests of every kind.
4. **Dev:** our own instances, in the Ireland group and in the one-box UK region with HA on. Compare
   everything before and after, then lose the box.
5. **The flagship:** one throwaway app of ours, on Paul's go.

Customers' instances still wait for HAC §5.4: moves, backups and copies must work for HA first.

## 10. My calls, easy to change

1. The extra piece of work in §4, instead of converting in the same place and living with a small
   risk of losing data. Each wake then takes about half a second longer, and keeps one more copy of
   the database for about a week, as for HA instances in a group today.
2. One conversion at a time for each deployment, sharing the offline move's limit.
3. The 10-minute limits in §5.2.
4. If the two copies differ, the instance stays offline until a person decides. The alternative
   is to start it and let its next save overwrite the bucket.

## 11. Left to the builder

Names, report shapes and state names. Keeping a generation's own number apart from the lock's
counter, which starts again when an ordinary lock is deleted. The exact way a frozen row is released once its conversion
has finished. Every reader of the record's move state, since "from" and "to" are now the same
region. The code fences in `AGENTS.md`.
