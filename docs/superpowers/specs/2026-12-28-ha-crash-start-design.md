# What an HA instance keeps after a crash

Status: **rev 3, 2026-12-28. Paul's answers are in (§7).** Two Astra reviews of the earlier drafts
(`reviews/ASTRA-FINDINGS-ha-crash-start-R1.md`, `-R2.md`); round 2's findings that still apply are worked in
here. Discussions #2176 (this design's centre), #2178, #2179, #2183, #2189, #2191, #2192, and the daily
snapshot cases on #2144. All of §3 comes before a customer's instance is converted to HA
(`2026-12-26-ha-conversion-offline-design.md`, **CONV**). **GEN** is
`2026-11-12-region-ha-storage-generations-design.md`.

## 1. The problem

After a crash, an ordinary instance starts from the database on its box's disk, if it is there. An
HA instance moves that database aside and starts from the newest upload in the store. Measured on dev
on 2026-12-28, at about five writes a second:

| What died | Ordinary instance | HA instance on one box, measured |
|---|---|---|
| The app | nothing lost | nothing lost |
| The agent | nothing lost (by design, not measured) | the last 0.75 s of confirmed writes |
| The whole box, which came back | what had reached the disk | the last 0.3 s of confirmed writes |

Starting from the store has a second gap (#2176). It begins at the newest upload. If a snapshot
reached further, the writes only the snapshot has are left out, and nothing says so.

## 2. Goals

- A start that leaves a newer copy behind on the box says so, so that a person can recover the writes.
- A start from the store uses everything there that is proven to be this instance's history. If it
  leaves something out, it says so.
- No start takes a copy that another box, or an operator's restore, has overtaken.

**Not goals:** losing nothing in an agent crash (§6), or when a box is lost for good. The last second
or so of uploads stays the limit, for instances that upload all the time. Those on a slower backup class can
lose more, as today.

## 3. The design

### 3.1 An agent crash: start from the store, and raise an incident

The start itself doesn't change. What the crash left on the box, the database with its WAL and the files,
is moved beside where it was, to names that no start uses.

*(Revised after two reviews of the code. The first design judged a crash by the lock and kept only the
newest copy, so any start wrongly taken for a crash could cost a real copy.)*

**The box's own note.** The agent keeps one file per instance in its own directory, `.ha-crash`, which the
app can't reach: the last run here (its generation, the instance's lifetime, the database as the run found
it) and the copies kept. The run is noted before `head.json` is switched to it. It is noted as over when a
stop has uploaded everything, or when the wake failed before the instance served.

**When.** A start that is about to set the local data aside takes it for a crash's if the last run noted
here is the one `head.json` names, is this instance's, isn't over, and wrote something. It doesn't try to
work out whether the copy is really ahead: the numbers that would say so are in a directory the app can
write. So some incidents will be about a copy with nothing extra in it. An instance whose next start is on
another box leaves its copy unreported, as do runs of an agent older than this.

**Copies.** A copy is noted before it is moved, under a name with a random part, its database last. A move
that was cut short is finished at the next start, and only while the same database is still there. Up to
three are kept for an instance. The code never removes one: an operator does. After three, a crash is
only logged.

**What it says:** the instance, the box and how many copies there are. The time, the generation, the
transaction the next start took and the paths are in the box's file. No row or file content.

**Where it goes:** the box's alerts, and from there the system incidents that operators and their agents
check, not the customer. The wake doesn't wait for it. The incident closes when the copies are gone.

**Recovery is by hand,** with a runbook section: copy the file away first, compare the copy with the
database the next start began from and with the live one, and give the customer the rows that differ. The
live database is never replaced with it.

### 3.2 From the store: use a snapshot that reached further

This is for a lost or restarted box. Our litestream already knows how to go on from a snapshot alone;
only our own planner stops short of it.

**Built on `ha-snapshot-ahead`, without rule 1.** A point's copy has no writer but the point itself, so nothing
in it reaches past the transaction the operator accepted. Its `head.json` carries the same capability number and
rule 2 ends it in the same place. An agent of a release before this one reads a generation as rule 3 does, and
refuses (`no_l0`) one that holds only a copied snapshot: the short window after a start and before its first upload.

A generation never ends below its own `start_txid` (review 1): its copy can hold an untrusted release's
snapshot, and the new writer's number doesn't vouch for that. A snapshot that ends exactly at `start_txid` counts only
if the take itself started from a snapshot it trusted (`start_snapshot`, review 2). Otherwise such a generation is
refused (`no_l0`). What a start
left out is kept in the predecessor's history entry (`left_out`), so `list` shows it even if the alert was
lost. An older release that takes over drops the new fields: its history says nothing of either.

`carlos db pull --at` still asks for the generation current at the whole second it reads files to. So its copy can
be up to a second older than asked, never newer (dbdoor `restoreAt`): review 2 asked for the exact time, and it
stays as it was.

**One rule for where a generation ends,** in one function that the wake, `list`, `verify` and `point` all use:

1. The generation is an operator's point (`created_by` names one, #2192): its newest upload. It is a
   copy that ends exactly at the transaction the operator accepted, nobody writes to it afterwards,
   and the lock's bound refuses anything that ends below that transaction.
2. Otherwise, if the generation's writer is trusted and its newest snapshot reaches past the newest
   upload: the snapshot's end. A generation with a snapshot and no upload at all counts.
3. Otherwise the newest upload, as now.

**A trusted writer** is a release with both snapshot fixes: the daily one (`19f32f5dc`) and the start's own (`5036e75ed`), both #2144. The take records it in `head.json` as a capability number in
`created_by`, not a version string, and the history keeps it, so `point` can judge an older
generation too. No number means not trusted.

**The next start after such a start** may find the copied snapshot and no upload yet. Rule 2 covers it,
because the new generation has its own trusted writer.

In every other case where something reached further (an untrusted writer, the old layout, a merged file) it starts
as now, logs what it left out and raises an incident.

**Restores to a time** must go by when the store received a file (GEN §6.2). Today's reader prefers the
time inside the file, so a late upload can appear in a restore to a time before it arrived. Reads of a
generation switch to the store's time, except for the take's own copy: that is part of the generation from the
moment it is current, whatever second the store gave the copied files.

### 3.3 Smaller fixes

| | Change | State, 2026-12-28 |
|---|---|---|
| **A lost answer on the lock** (#2178) | A lock that reads back byte for byte as sent was won. A take that may still land is owed its release | merged |
| **An operator's point** (#2192) | Copies the chosen generation, at the exact versions checked, into a new one and names the copy, so a late upload to the old one is never read | merged |
| **Files manifest** (#2179) | A kept wake uses only the manifest its release named | merged |
| **Daily snapshot after a slow start** (#2144) | A try refused by the start's hold doesn't count | merged |
| **Edge reload** (#2188, #2191) | A changed HA mark, pool or provisioned time reloads the edge | merged |
| **A full image later in a run** (#2183) | None: the 30 s limit stays, and the start after the stop follows §3.1 | nothing to build |

### 3.4 Regions with one box (#2189)

*Built with the conversion (CONV), which is its first user: until then no region with one box offers HA.*

The console counts a box for HA only with the admission state of a group, and a lone box has none. It
already recognises a fixed box by its pinned identity. So:

- The operator names the region's one box in the console's settings, by that fixed identity.
- For that region the console doesn't ask for admission state. It still asks for everything else:
  the pinned identity, a fresh report, storage, the pool, free room, **and that the box takes
  generations locks**. A fixed box can say it does region HA and still refuse those.
- Another box reporting HA from that region stops creates. This is checked on every report, before any
  is filtered out.
- Incomplete evidence stops creates in such a region, even if the count is positive.

**Who may create.** Only a conversion and an operator. A customer's request is refused, and the region
isn't offered as HA in the dashboard, until customers can see plainly that one box isn't highly
available. The check is on the server, not only in the dashboard.

The lock still decides who may run an instance, not the console.

## 4. Approaches considered

| | Trade-off |
|---|---|
| **A. Always the store, with its snapshots, and an incident for a copy left behind** (chosen) | Small, and the same as HA does today. An agent crash can lose up to about a second |
| B. Finish the old run on the same boot first | An agent crash loses nothing, but it is a project of its own (§6) |
| C. Take the lock first, then keep the local copy | A second crash or a failed upload loses the writes |
| D. Keep the local copy after a reboot too | Can go back further than the store after a power cut |

## 5. Tests

- **§3.1:** each condition broken alone keeps nothing; an agent killed under a writing app leaves a copy
  that holds the missing rows; later starts and crashes leave it alone; wakes that fail at every step, in
  any order, and moves cut before and after each rename end with that one copy.
- **§3.2:** the seeded simulation gets snapshots ahead of uploads, untrusted writers, late uploads and
  an operator's `point`. No start goes back past what the store held from a trusted writer, and a point's
  end always wins. A box lost right after a start stored its snapshot, before its first upload.
  Then a restore to a time on each side of the new start, with one deliberately late upload.
- **§3.4:** a second box appearing, a stale report, missing evidence and a box that refuses generations
  locks each stop a create. A customer's own request is refused.
- **On dev:** the drill's agent kill and box crash again, each with its incident, and the rows recovered
  by the runbook alone.

## 6. Order, and what is left for later

1. §3.3.
2. §3.1.
3. The start's own snapshot (#2144), then §3.2.
4. The conversion (CONV), with §3.4.

**Later, as its own project: finish the old run first.** The new agent would store the dead one's
database in the old generation before anything else starts, so that an agent crash loses nothing. The reviews
showed what it needs before it is safe:

- a recovery snapshot that covers everything from 1, not an upload above a gap;
- no release of any kind, written or owed, while that recovery is unfinished;
- numbers from outside the app's reach;
- a new files manifest revision every time, so a late one from the dead agent can't win;
- its own proof of authority after a write-fence stop.

## 7. Paul's decisions, 2026-12-28

1. **The conversion doesn't wait for "an agent crash loses nothing".** Such a crash can lose up to about
   a second, as for every HA instance today. Each one raises an incident, so that the last writes can be
   recovered by hand.
2. **In regions with one box, only conversions and operators create HA instances,** until customers can
   see plainly that one box isn't highly available.
