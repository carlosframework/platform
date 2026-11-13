# G6 slice 2: the minimal write fence (F-C) (design, rev 4.1 (fallback A), 2026-11-12)

Parent: region HA spec `2026-10-26-region-ha-without-claims-design.md`
(**RHA §n**). Evidence: `~/.cache/region-ha-next/G2-FINDINGS.md` (F-C, F-A)
and `~/.cache/region-ha-next/G2-RERUN-RESULTS.md` (drill 4 rerun, v0.34.14).
Plan: `docs/superpowers/plans/2026-11-12-g6-write-fence.md` (rev 3,
fallback A). Line citations: §1 and §2 are to `origin/main` at 01d6ca78 as
first written, re-pointed at 45421e61 where the line moved; §3 to §6 cite
45421e61 (main's code as this branch found it) for code main already had,
and name the file and function for code this branch adds.

**Rev 4 (fallback A), 2026-11-12.** This revision describes the fence as
built on branch `g6-fence` (Tasks 1 to 4). History:
- Spec rounds 1 and 2 (Astra, `CODEX-FINDINGS-G6-R1.md`,
  `CODEX-FINDINGS-G6-R2.md`): NOT READY both times. The same three families
  recurred: the age of the oldest outstanding write, writer cessation, and
  cancelling a release already under way. Fable 5.2 spot check of rev 3
  (`FABLE-SPOTCHECK-G6-FENCE.md`): READY AFTER FIXES, applied in rev 3.1.
  Paul approved the build (option 1 of §8).
- Plan round 1 (Astra, `CODEX-FINDINGS-G6-FENCE-PLAN-R1.md`): NOT READY,
  6 P1 and 2 P2. Under stopping rule 2 the agent manager (8a3d302) ruled
  **B**: freeze and kill the host's slice in the kernel, with a
  generation-ordered unfence. The plan's rev 2 built B.
- Plan round 2 (Astra, `CODEX-FINDINGS-G6-FENCE-PLAN-R2.md`, the last
  round): NOT READY, 3 P1, all writer cessation. A frozen slice can stall
  PID 1 without bound: instance control can die with the slice frozen,
  the unfence drops the reaper, and an absent slice or a missing freezer
  gives no barrier. Round 2 found no blocker in the lease side or the
  replica-client gate.
- **Fallback A**, per the agent manager's pre-agreed rule: the lease side
  stays; the root fence (freeze, slice kill, start mark, unfence) is
  dropped; writers end through the ordinary lease-lost stop. Root and
  instance control are unchanged. No further plan round; the per-task
  reviews and the whole-branch review are the gate.

**Rev 4.1, 2026-11-12: branch review round 1** (Astra
`CODEX-FINDINGS-G6-FENCE-BRANCH-R1.md`, NOT READY: 1 P1, 2 P2; Fable
`FABLE-FINDINGS-G6-FENCE-BRANCH-R1.md`, READY AFTER FIXES: 4 P2, 5 P3).
Fixed in the build and stated below:
- the fence's event and the finalization's terminal decision are ordered
  under one short lock: a fence that marks first poisons the release, and
  a fence after the decision does nothing (Astra P1, §3.1 "The trip
  against the finalization's decision");
- the finalization takes the replica from the monitor when it starts, so
  a release keeps its own deadline behind a hung upload without waiting
  for the fence (Astra P2, §3.1 "The finalization takes the replica");
- **new production-storage behaviour:** once the oldest obligation is
  more than 5 s old, the fence starts its own replica sync each second, so
  litestream's retry backoff cannot fence a sub-30 s outage (Fable P2-1,
  §3.1 "The fence's own sync", §6);
- frames past the captured end that commit nothing are covered: a long
  spilled transaction is not fenced, and residual (b) is gone (Fable
  P2-3);
- coverage is not consulted when `DB.Pos` could not be read (Fable P2-4);
- residual (d), litestream's deferred checkpoint write, is stated, and
  drill 4's idle control idles more than 90 s before its cut (Fable P2-2,
  ruled document-only);
- Fable's P3s: `Done()` timing, residual (c)'s wording, the third HA door
  in §3.3, and two follow-ups in §7. Astra P2-3 (a cancelled wake forgets
  its refusal) is deferred by ruling and listed in §7.

What rev 4 changes against rev 3.1: §3.1 describes the event, the gate on
the replica client (in place of `Replica.Stop`) and the coverage reader;
§3.2 drops the slice kill and the root start mark, and states how the
ordinary stop ends the writers; §4's bound is the ordinary stop's; §5
lists the tests as built and drill 4's new criteria; §8 records the
outcome.

Earlier revisions, kept as the record (their mechanism for stopping the
writers is superseded by §3.2):
- Rev 2 answered Astra round 1: the trip tracks the oldest outstanding
  capture and WAL changes litestream has not captured (G6-1.1, G6-1.2); a
  fenced holder killed its writers at once instead of draining (G6-1.5);
  the stop starts only from awake and the watcher ends with the replicator
  (G6-1.4); a fenced release cancels and joins replication before its
  marker (G6-1.3).
- Rev 3 (unreviewed) answered Astra round 2: the obligation queue
  (G6-2.1); a kill of the host's systemd slice through the root path
  (G6-2.2); replication stopped at the latch, outside `finMu` (G6-2.3);
  the bound including the latch-to-kill interval (G6-2.4).
- Rev 3.1 applied the Fable 5.2 spot check: a root-side start fence (F1),
  same-run obligations resolved by WAL offset (F2), the 32 s bound (F3),
  `K` defined as writers dead (F4), the upload wording (F5), the monitor
  kept off after the latch (F6), and the join rule (F7). Under A, F1's
  start fence, F6's monitor switch and the 2 s `K` are gone; §3.1 and §3.2
  say what replaced each.

**Paul's ruling (2026-11-11, via 8a3d302, approving Fable 5.2 §3 decision 2):**
a holder whose replica sync fails for about 30 s stops serving (503 with
`Retry-After`) and releases unclean. This spec builds exactly that and nothing
more. The late-flush redesign, storage fencing and the batched and daily
classes in a pool stay deferred.

## 1. The problem, measured

| Run | Class | Acknowledged and lost | Why it stopped |
|---|---|---|---|
| G2 drill 4 (v0.34.7) | batched | 341 of 1109, over 340 s | lease loss after a hung renewal (F-A) |
| G2 rerun drill 4 (v0.34.14), during the cut, before the latch | **stream** | **131 of 131** (20:35:04-20:37:14Z) | the next renewal failed its bounded attempt |
| same | batched | 129 of 129, plus 187 from before the cut | same |

The stream class is the class the pool will carry (§4). It lost every write it
acknowledged for 130 s, because nothing reads replica health. The holder stops
acknowledging only when a lease renewal fails, and renewals run every TTL/3,
5 minutes at the 15-minute TTL (`internal/lease/health.go`, `lease.go:40`).
So the stream loss window under an S3 cut is anywhere from 0 to about 5
minutes, set by where the cut falls against the renewal. RHA §5.3 promises
"about a second for the stream class".

## 2. What already exists (verified)

- **One trigger.** Every serving decision asks `servingError(e)`
  (`internal/activator/stateless.go:258`), which returns the replicator's
  `Err()` (`internal/lease/lease.go:563`, the renewer's latched error).
  A non-nil answer already gives most of what F-C asks for:
  - requests answer at once with `edge.HAUnavailableResponse`: 503,
    `Retry-After: 10`, `X-Carlos-Holder: none` (`internal/edge/haingress.go:15`,
    via `haLeaseRefusalLocked` in `haleaseloss.go` and `serveWakeError`);
  - the entry stops (`beginStopLocked(e, StopLeaseLost)`), and the final
    release joins `rn.Err()` into `finishErr` (`internal/lease/release.go:254`),
    so the marker is written `clean: false` (RHA §5.2);
  - a marker PUT that fails is kept as an owed release and retried until it
    lands or is answered 412 (RHA §5.2, `owed.go`).
- **The latch is permanent and keeps the first error.** `renewer.loseLocked`
  sets the error once and closes `lost` (`health.go:137-142`); `checkLocked`
  returns it forever, and the renewer's watch goroutine cancels renewals
  when it sees it (`health.go:193-214`). A renewal failure latched first
  (`health.go:278`) would hide any later error, which is why the fence has
  its own event (§3.1).
- **Litestream already tracks sync success.** `DB.LastSuccessfulSyncAt()`
  (litestream v0.5.14 `db.go:625`) is set at the end of every successful
  `Replica.Sync` (`replica.go:179`). `Replica.Pos()` and `DB.Pos()` give the
  replicated and local transaction ids. A failed sync resets the replica
  position to zero (`replica.go:139-145`). Nothing in the platform reads any of
  them. The fence does not use `LastSuccessfulSyncAt`: a sync reads its target
  position before uploading and stamps success after, so the timestamp can lag
  the oldest outstanding write (G6-1.2).
- **The stream case is known at wake.** For an HA lease with sync interval 0
  the activator sets the 1 s WAL monitor (`internal/activator/activator.go:3386-3388`),
  then starts replication (`retainDatabase`, `:3389`).

## 3. The change

### 3.1 The fence (internal/lease)

**Arming.** `Held.Replicate` (`internal/lease/lease.go`) arms the fence only
for an **HA lease in the stream class** (`h.ha && syncInterval == 0`). It
wraps the replica client in the fence's gate (`fencegate.go`) after
`newStore` and before `store.Open`, so the compactor and the monitors only
ever see the gated client, and starts the fence goroutine
(`Replicator.runFence`, `fencerun.go`) on the database's `-wal` path. Every
replicator gets `Done()`; an armed one also has `Fenced()` and
`FenceArmed() == true`. Batched, daily and non-HA replicators are not armed.

**Each run** (every second, `fenceTick`) samples:

1. `L` = `DB.Pos().TXID`, the newest transaction litestream has captured
   locally into an LTX file. On a cache miss `DB.Pos` reads the newest local
   LTX file (litestream `db.go:559-590`); no S3 request.
2. `R` = the highest `Replica.Pos().TXID` seen so far (kept by the queue,
   because a failed sync zeroes the position, `replica.go:139-145`).
3. `W` = one `stat` of the `-wal` file: exists, size, modification time. A
   missing `-wal` is a state (`exists: false`), not a failed `stat`; only a
   `stat` error other than "not exist" counts as a failure.

**The obligation queue** (`fenceQueue.step`, `fence.go`; G6-2.1). The queue
holds writes not yet proven stored, each `{t, txid, known}`:
- The first sample is a baseline. If its WAL exists with frames (larger
  than the 32-byte WAL header), those frames are unproven and the run
  appends `{t: now, unknown}` (plan P1-1). A missing or frameless WAL
  appends nothing, so an HA stream instance with no database, or with an
  empty WAL and no writes, is never fenced.
- A run that finds `W` changed, or whose `stat` failed, appends
  `{t: now, unknown}`.
- **Rule A.** A run that finds `L` advanced gives `txid = L` to every
  obligation still unknown from **earlier** runs (frames that changed the
  WAL before this capture are in transactions up to `L`). The run's own
  obligation is appended after this, so a write and its capture in the
  same run are left to rule C (Fable F2).
- **Rule C, the coverage reader.** On any run whose `stat` succeeded,
  whose `L` was read (`DB.Pos` did not fail: an unread `L` is 0, and
  "covered at 0" would discharge without proof; Fable branch P2-4) and
  that still has unknown obligations, `readCoverage` (`fencerun.go`) and
  `walCovered` (`fence.go`) decide whether the WAL as it is now is all
  captured, and by which TXID. They never compare file size alone: SQLite
  reuses the WAL without truncating it after litestream's PASSIVE
  checkpoints (`db.go:32-35`, `:1290-1335`), so the size can stay the same
  across a WAL restart. They read the newest L0 LTX header, which carries
  the captured WAL range and the WAL salts (`ltx` v0.5.1 `ltx.go:188-191`;
  litestream reads them, `db.go:1510-1525`), from litestream's local
  files:
  - WAL missing, or no larger than 32 bytes: covered at `L`, with no read;
  - no L0 LTX file yet: not covered (an absent file is not an error);
  - the WAL header's salts differ from the LTX header's (the WAL restarted
    since the capture): not covered;
  - the WAL ends at or before the captured end: covered at `MaxTXID`;
  - otherwise the frame headers past the captured end are read in order,
    one at a time, at the frame stride the WAL header's page size gives,
    never past the `stat`'s size. A page size SQLite does not write (not a
    power of two from 512 to 65536) gives no stride: not covered, with no
    frame read (Astra branch R2 P2). The first one that is short (end of
    file) or carries other salts (left from before a WAL restart) ends the
    scan. A frame of this generation whose commit size (bytes 4..7) is not
    zero is a transaction not yet captured: not covered. If the scan ends
    without one: covered at `MaxTXID`. Frames of this generation that
    commit nothing are a spilled transaction still running, or one rolled
    back; neither is a write anyone was told is stored (Fable branch
    P2-3). The decision is `walCovered`'s, over a sequence of headers;
    `readCoverage` only reads them.
  Any other open or read error, an unreadable LTX header, or a WAL header
  shorter than 32 bytes (the file was cut after the `stat`) answers not
  covered.
- Obligations leave from the front only when known and `R >= txid`.
- A run that finds the queue empty with `L > R` (captured, not yet
  stored, including before the first sample) appends `{t: now, txid: L}`.

The oldest obligation's `t` is never reset by later writes, by a late
capture, or by a slow upload: it goes only when replication proves its
transaction is in the store. A commit not in the store changed the WAL no
later than the run after it, so it is no older than `now − t_oldest + 1 s`.
With the 1 s tick the trip fires up to 31 s after `t_oldest`, so the oldest
lost write is at most **32 s** old at the fence line (Fable F3). Each run
appends at most one obligation and the goroutine ends at the trip, so the
queue stays near 32 entries.

**The fence's own sync** (Fable branch P2-1; new production-storage
behaviour in rev 4.1). Litestream's replica monitor waits one tick plus a
doubling backoff (1, 2, 4, 8, 16 s) after each failed sync
(`replica.go:327-394`), so after a 20 s outage of fast-failing requests its
next attempt can come 31 to 36 s after the write, past the fence. The
fence therefore does not leave the retries to litestream: while the
oldest obligation is more than 5 s old (`fenceNudgeAfter`) and `L > R`,
each run starts one `Replica.Sync` if none of its own is still running.
That sync is an ordinary replica call: admitted by the gate (cancelled at
the event or when the finalization takes the replica, refused after),
never the finalization's, and serialized with the monitor's by
litestream's `syncMu`. It adds at most one sync attempt a second per
instance while a write is unstored (§6), and nothing when the store is
healthy (the monitor stores within the first 5 s).

**Trip and the event.** When the queue is non-empty and
`now − t_oldest > 30 s` (`fenceLimit`), `tripFence` fires the write-fence
event once (`fenceOnce`), whatever the renewer has already latched (plan
P1-2), unless the finalization has already decided (below):
1. `Fenced()` closes;
2. the gate closes (below);
3. the renewer latches `lease.ErrReplicaStale` only if it has nothing
   latched and has not stopped. If a renewal failure latched first, the
   renewer keeps that error (`health.go:137-142`); the event still fires.
4. One journal line:
   `lease: <path>: a write has waited <age> to reach storage (local <L>, stored <R>); standing down (write fence)`.

The goroutine then returns. If the replicator ended (`Done()`) before a
trip it would have fired, nothing fires.

**The trip against the finalization's decision** (Astra branch P1). The
finalization caches one answer (`finishErr`), and the marker's `clean` and
`finalized` follow it. A trip racing it could otherwise land after that
answer was cached and before the marker, so a release would be clean with
the fence fired. The two are ordered under `stateMu`, a short lock held
only to read and set two flags (never across I/O, never `finMu`):
- a trip marks itself (`fenceFired`) before it closes anything or latches
  the renewer; a finalization whose decision (`decideFinal`, the last step
  before its answer is cached) finds the mark adds `ErrReplicaStale` to
  its answer, so that release is unclean and not finalized for good;
- a finalization that decided first (`finalDecided`) makes a later trip a
  no-op: no event, no gate, no latch. Its sync succeeded or failed on its
  own terms, and its marker stands as it decided.

**The gate on the replica client** (`fenceGate`, `fencegate.go`). Rev 3.1
stopped litestream's replica from the fence goroutine
(`Replica.MonitorEnabled = false`, `Replica.Stop(true)`). That is not safe:
`Replica.Start` reads `MonitorEnabled` and writes `r.cancel` inside
`DB.init` under `db.mu` (`replica.go:94-110`), and init holds that lock
while it calls the store (`db.go:1406-1446`, from `:1739-1746`). The
build gates the client instead. Every `ReplicaClient` call admits through
the gate:
- while the gate is open, the call runs under a child of its own context,
  cancelled when the gate closes (readers from `OpenLTXFile` and iterators
  from `LTXFiles` keep their registration until `Close`);
- once the gate is closed, every call is refused with `ErrReplicaStale`
  before it reaches the client, except a call whose context is the
  finalization's: `finalize` tags its context (`withFinalization`,
  `release.go`), so the release still makes its final sync, and the
  marker it writes is unclean if that sync fails.

The gate also closes when the finalization takes the replica (below).
This is stricter than rev 3.1's F5: after the event, compaction, snapshot
and retention calls outside the finalization are refused too. Litestream's
own monitor is left running; its calls fail at the gate, and `DB.Close`
inside `finalize` still stops and joins it (`db.go:791`).

**The finalization takes the replica** (G6-1.3, G6-2.3, Astra branch
P2). Litestream's `Replica.Sync` takes `syncMu` without looking at its
context (`replica.go:134-136`), so a `finalize` whose forced sync queued
behind a hung monitor upload would wait for the fence, about 31 s, not for
its own deadline. So the first `finalize`, as it takes ownership, closes
the gate: the monitor's call in flight is cancelled at once, its sync
returns, and every later call outside the finalization is refused.
`finalize` then gets `syncMu` and makes its own attempt under its own
release budget; its calls pass the gate. If the store is down that attempt
fails, and the marker is written `clean: false` because `finishErr` joins
the sync error (`release.go`, `finalize`). A failed marker PUT is kept as
an owed release (RHA §5.2). No second finalizer exists, so there is one
finalization owner, as today, and `DB.Close` still joins every monitor
before the marker.

For a healthy clean release (G5's held-request handovers depend on it
being fast) the effect is no wait and at most one repeated upload: a
monitor upload in flight is cancelled and the forced sync sends the same
file again, instead of the release waiting for the monitor's upload to
finish. In `TestWriteFenceCleanReleaseStaysCleanAndFast` a release with a
3 s monitor upload in flight took 1 ms and was clean and finalized; with
the gate left open it took 3 s. A cancelled request may still be applied
by S3 after the marker: the exposure `finalize`'s comment already states
for the store's monitor passes (no replicator's marker is settled).

**Ending and locks.** `Done()` closes at the **end** of `finalize`, when
it returns, before the release writes its marker, for an HA replicator, and after `store.Close` in a non-HA
`Close` or `Abandon`. The fence goroutine ends on `Done()`; `finalize`
never joins it. While it waits, the goroutine holds none of `rn.mu`,
`finMu` or `syncMu` (it takes `stateMu` and `rn.mu` only briefly, in
`tripFence`). Its own sync runs in a goroutine of its own that nothing
joins; at most one runs at a time, and the gate bounds it.
`DB.Pos` takes only its own cache lock (`db.go:559-561`), so a hung
capture cannot block a sample. Closing the gate only cancels contexts.

An idle instance has an empty queue, so it is never fenced; its lease
renewal handles an outage as today. The exception is residual (d)
below: litestream's own deferred checkpoint write in the minute after the
last write. A hung upload never raises `R`, so it trips like an error.

**Residuals** (stated in code comments, `fence.go` and `fencerun.go`):
- (a) A write that lands between a capture's WAL read and the next sample,
  when that capture finishes after the sample, is resolved by rule A to an
  `L` that does not contain it. If capture then stalls and no further
  write arrives, it is not fenced.
- (b) Removed in rev 4.1. A rolled-back or still-running spilled
  transaction leaves frames past the captured end that commit nothing;
  they now count as covered (rule C).
- (c) A wake whose first replica sync cannot reach the store within 30 s
  is fenced even with no new writes when its WAL holds frames no LTX file
  has proven (obligations from the first look), and also when it holds
  none but litestream has captured anything: `Replica.Pos` is 0 until the
  first sync, so `L > R` appends an obligation (Fable branch P3).
- (d) Litestream's deferred checkpoint (`checkpointIfNeeded`,
  `db.go:1318-1343`: a PASSIVE checkpoint once a minute,
  `CheckpointInterval`'s default, if anything was synced since the last)
  writes its `_litestream_seq` row into the WAL (`db.go:2231`) and
  captures it. If the store goes out within about a minute of an
  instance's last write, that bookkeeping write is an obligation like any
  other, and an instance idle since is fenced about 31 s after it, with
  nothing of the tenant's unsynced (Fable branch P2-2; ruled
  document-only, `CheckpointInterval` unchanged). Such an instance would
  lose its lease within about 5 minutes anyway.

`ErrReplicaStale` is a new sentinel, distinct from `ErrLost`, so the journal
and metrics tell a fence from a lost lease. No caller tests
`errors.Is(err, lease.ErrLost)` on this path (the one `ErrLost` match in
`internal/hostexec/rootbroker.go:795` is a different package's sentinel), so
every existing consumer treats the fence exactly as a lost lease.

The 30 s limit and the 1 s check are constants with a test seam
(`SetFenceTicksForTest`), not settings.

### 3.2 Stopping the writers (internal/activator)

From the fence line, admission refuses every new request at once. Requests
already admitted run `proxy.ServeHTTP` outside the admission lock
(`activator.go:6622`, `:6641`) and can still commit and answer until their
process dies (G6-2.4). Under fallback A nothing is killed by the fence and
nothing new runs as root: the activator marks the entry and starts the
**ordinary** stop, and that stop's own steps end the processes.

**The fast path** (`e.writeFenced`, under `a.mu`). Once set:
- `servingError` answers `lease.ErrReplicaStale` before it reads the
  replica, so it refuses even when the renewer latched nothing or latched
  an earlier error; requests get `edge.HAUnavailableResponse` (503,
  `Retry-After: 10`, `X-Carlos-Holder: none`) with no proxy;
- `ownedLocked` (`swapadmit.go`) answers `errSwapLeaseLost`, so no spawn is
  admitted, a waking entry's included;
- a request for a waking entry the fence has marked gets
  `ErrHALeaseUnavailable` at once (`haLeaseRefusalLocked`), and callers
  already waiting on a wake the fence cancelled get the same answer, not
  the cancellation's.

**The watcher** (`writefence.go`).
- It attaches as soon as the wake has a replicator: in `doWakeOnce` right
  after `retainDatabase` returns (`activator.go:3389-3394`), before the HA
  files publisher's open (`:3399-3405`, `hafiles.go:338`, a store GET that
  can block on a dead store) (plan P1-5). `installProcLocked` attaches
  again for replicas installed on other paths; a replica already watched
  is not watched twice (`e.fenceRep`).
- It attaches only to a replica whose fence is armed and that is HA.
- It waits on `Fenced()`, not on `Lost()` plus an error test, so it acts
  when the lease was already lost (plan P1-2). It ends on `Done()`, so a
  clean hibernation ends it; an event that landed before `Done()` still
  counts.
- At the event, under `a.mu`, it acts only while the entry is still the
  host's and the replica still the one it watches. It sets
  `e.writeFenced`, then:
  - **awake:** `beginStopLocked(e, StopLeaseLost)`;
  - **waking:** `e.wakeCancel()`. `doWake` fails and `cleanupFailedWake`
    (`maintenance.go:377`) is the one stop owner; the watcher begins no
    stop. A wake that had already returned when the event landed is
    stopped at its awake transition in `wake`, which reads
    `e.writeFenced` and begins `StopLeaseLost` before `e.ready` closes, so
    the entry never serves;
  - **stopping:** nothing more; its stop is under way (`beginStopLocked`
    has no state guard, so a second call would start a second stop).
- One journal line: `activator: <host>: write fence: standing down`, with
  `(stopping)`, `(wake cancelled)` or `(already stopping)`.

The reason is `StopLeaseLost`, not `StopFenced`: `StopFenced` already
exists for moves and layout changes (`cmd.go:26`).

**How the ordinary stop ends the writers.** From `Service.stop`
(`activator.go:4827`), started by `beginStopLocked` (`:3483`), in order:

1. **Sidecar start join** (`:4904-4925`): waits for a sidecar start already
   in flight. With generations on it waits for that start to finish,
   bounded by the supervisor's `instancectl.DeadlineControl`, **30 s**
   (`:3812`, `internal/instancectl/client.go:27`); with generations off, at
   most `sidecarStartJoinWait`, **5 s** (`:947`).
2. **Operation join** (`:4934`, `opset.go:127-162`): cancels and joins swap
   members, a restore and a live resize, at most `opJoinBound` =
   `DeadlineControl + actStopTimeout` = **50 s** (`opset.go:101`). With no
   operation it returns at once.
3. **Sidecar stop** (`:4942-4949`): `sidecarStopTimeout`, **5 s** (`:939`).
4. **Next-due probe** (`:4995-5006`), not for workers: **5 s**.
5. **Main process stop** (`:5012-5019`): `proc.Stop` within
   `actStopTimeout`, **20 s** (`:3472`). For a nested unit this is a
   `systemctl stop` (`unitproc.go:281-306`). The unit's `ExecStop` helper
   (`carlos instance-stop`, `carlos-instance-gen@.service:23-30`) sends one
   SIGTERM to the main process and SIGKILLs it at its 18 s budget; if the
   helper itself overruns, systemd SIGKILLs at `TimeoutStopSec=20`
   (`KillMode=mixed`, `TimeoutStopFailureMode=kill`, `:43-47`). systemd
   keeps that timer even when the agent's own 20 s budget ends first. The
   main process is the trampoline, the namespace's init (`:48-49`), so the
   app dies with it. Every `carlos-instance*@` unit has the same
   `TimeoutStopSec=20`.

The stop's two earlier waits do not apply to a stream app instance: the
supervised respawn join (`:4859-4873`) waits only on `e.respawnDone`,
which only `respawnWorkerLocked` sets (`:4400-4411`), and
`stopRootfsWorkers` (`rootfsworkers.go:973`) acts only on a rootfs row's
workers.

So every main process is dead at the latest:
- **Common case** (no swap and no sidecar start in flight at the fence
  line): 5 + 5 + 20 = **30 s** after the stop begins. A process that
  honours SIGTERM ends at its own drain, which the code expects to be about
  10 s (`:3470`).
- **Worst bounded case** (a sidecar start and a swap both in flight):
  30 + 50 + 5 + 5 + 20 = **110 s**.

A waking entry is cancelled instead; `cleanupFailedWake` stops what the
wake started on the same 20 s process budget. A rootfs resident's
generations are already killed at the lease loss by the existing watch
(`rootfs_service.go:904-1060`, on `Lost()`), because the event closes
`Lost()` whenever the renewer had nothing latched.

Units are `Restart=no` (`carlos-instance-gen@.service:42`), so systemd does
not respawn them, and from the fence line the activator admits no spawn
(`ownedLocked`). A start already past admission when the event lands is
not refused by root (rev 3.1's root-side start mark, F1, is dropped); the
ordinary stop's sidecar start join and operation join wait for it and then
stop what it started.

`K` is the time from the fence line to every main process of the instance
dead, through the ordinary stop (the writers gone, Fable F4). Only the
drill measures `K` (§5); the activator tests are wiring tests with fake
replicas and processes.

### 3.3 Only the stream class in an HA pool (cli.go, registry)

The fence covers the stream class only. The pool must therefore carry only
the stream class:
- `replicationHARail` (`cli.go`), called by `runRouteReplication` right
  after `replicationRail` and before the "already" check, refuses `batched`
  and `daily` on a route with `HA` set. Its text is the copy id
  `cli.route.replication_ha_refusal`, `COPY-PENDING` until Paul approves
  the wording (plan Task 6). `""` and `stream` are allowed on an HA route,
  and every class on a non-HA route.
- Every route born HA by the pool path (slice 3) has the default class, `""`,
  which is stream (`replicationSyncInterval`, `activator.go:458-466`).
- Existing HA routes with another class keep it and are not fenced; only
  setting `batched` or `daily` is refused. Today these are only dev's G2
  fixtures `g2-batched` and `g2-daily` in pool `hapair`. The flagship check
  reads the class of every pool `ha` route through `carlos routes` on a
  member and expects none.
- Moves into an HA region stay refused (N-HA4), so a move cannot land another
  class on an HA route. HA wake-state import (`hawake.go:838-839`) carries the
  class it was given, which by the rail above is stream for every new route.
- Provision's reconcile (`internal/provision/reconcile.go:1068-1076`)
  marks an existing row HA when its record says so, whatever the row's
  class. This is a third accepted door: an HA row reached this way with
  another class is unfenced, with lease-loss behaviour as today, and the
  flagship check above reads every pool `ha` route's class (Fable branch
  P3).

## 4. What changes for the pool, stated plainly

For a stream instance on an HA box:

| Event | Before | After |
|---|---|---|
| Box dies | about 1 s of writes lost (RHA §5.3) | unchanged |
| Box loses the store, with writes arriving | every write acknowledged until the next renewal fails: 0 to about 5 min | new requests get 503 with `Retry-After: 10` from the fence line. Lost acknowledged writes are those committed from 32 s before the fence line until the requests in flight at the line finish, and no later than the ordinary stop ends the processes: 30 s after the fence line in the common case, 110 s at the worst bounded case (a sidecar start and a swap in flight). Unacknowledged background writes in that window are discarded at the unclean restore |
| Box loses the store, idle | nothing lost; lease renewal handles it | unchanged, unless the outage starts within about a minute of the last write: litestream's deferred checkpoint write then fences it about 31 s later, with nothing of the tenant's lost (residual (d)) |
| Store outage shorter than 30 s | nothing lost | unchanged: the fence's own sync (§3.1) stores the write within about a second of the store's return, whatever litestream's backoff |
| Store outage longer than 30 s, with writes, no renewal inside it | nothing lost: the sync catches up when the store returns | **the instance refuses new requests and stops through its ordinary stop, and the unsynced tail is lost** when the unclean marker lands and the instance restores from the store: the writes committed from 32 s before the fence line, plus those of requests in flight at it, until the processes end (30 s common, 110 s worst bounded, as above). The local copy is set aside as `<db>.stale` (RHA §5.3), so an operator can still recover it by hand |

The last row is the price Paul's ruling accepts: a bounded loss in place of an
unbounded one. Without the late flush (deferred), a fenced holder cannot hand
its tail over cleanly.

A fenced release is always unclean, and never settled or finalized (RHA
§5.2, rev 6.7 and 6.8): its finalization fails, because `finishErr` joins
`rn.Err()`, which holds `ErrReplicaStale` or the loss latched before it,
and the trip's own mark (`decideFinal`, §3.1) if it came first
(`release.go`, `finalize`), so `ReleaseMarker` clears `Clean` and
`Finalized` and every replicator's marker has `Settled` false. A trip
after the finalization decided does nothing, and that release stands as
it decided. Under main's rule
(`hafresh.MarkerOpensAt`, `DecideAcquire`) no box, the old holder included,
takes the host until a lease term (`LeaseTTL`, 15 minutes) after the
marker's `at`. `at` is set when the release writes the marker, after the
finalization returns, so about the fence line plus the stop (§3.2) plus the
release budget. An owed marker keeps that first `at` when it is retried
(RHA §5.2). So after a fence the service comes back without a terminate, at
the later of two times: the owed marker landing once the store returns,
and 15 minutes after the release. Any eligible pool member then acquires
and restores. Requests get 503 with `Retry-After: 10` throughout. If the box
never gets the store back, RHA §9.5 is unchanged: the suspect-holder page at
L+10 and the runbook terminate.

RHA §5.5 gains: "On an HA box, a stream instance whose replication has
fallen more than 30 seconds behind its local writes refuses new requests at
once and stops through its ordinary stop, releasing unclean. A storage
outage then loses the writes acknowledged in about the last 32 seconds
before that, plus those of requests already running; the stop ends its
processes within 30 seconds, or within two minutes when a deploy or a
sidecar start is under way. An instance with nothing unsynced is not
affected."

## 5. Tests and the exit test

Unit tests (no AWS, run under `-run`), with the seam clock.

`internal/lease`, the queue (`fence_queue_test.go`, pure):
- `TestFenceQueueFailingUploadTrips` (false through 31 s, true at 32 s),
  `TestFenceQueueNoWritesNeverTrips`, `TestFenceQueueErrReplicaStaleIsNotLost`;
- `TestFenceQueueSlowThenHung` (G6-1.2): trips 30 s after the oldest write
  the slow upload did not cover, not before;
- `TestFenceQueueContinuousWritesCaptureBlocked` (G6-2.1): not reset by
  later writes;
- `TestFenceQueueDelayedCaptureThenHungUpload` (G6-2.1): trips at about
  30 s, not 59 s;
- `TestFenceQueueSameRunWrite` (Fable F2), uncovered and covered;
- `TestFenceQueueFailedStatIsAChange`, `TestFenceQueueMissingWALIsAState`,
  `TestFenceQueueCapturedBeforeFirstSample`,
  `TestFenceQueueUncapturedBeforeFirstSample` (plan P1-1),
  `TestFenceQueueOutageUnder30s`, `TestFenceQueueFallingRControl`,
  `TestFenceQueueMtimeOnlyChange`, `TestFenceQueueUnreadLNeverDischarges`
  (Fable branch P2-4);
- `TestWalCovered` (table: salts and the captured end, short headers,
  uncommitted spills, a commit after a spill, stale frames).

`internal/lease`, the replicator (`fence_test.go`, `fencegate_test.go`,
`fencerun_test.go`), with `SetReplicaClientForTest` and real files:
- `TestWriteFenceArmedOnlyForHAStream`: armed for HA at sync interval 0
  only; not for batched, daily or a non-HA lease;
- `TestWriteFenceTripsWithFailingUploads`: `Fenced()` closes,
  `ErrReplicaStale` (not `ErrLost`) latched, permanent;
- `TestWriteFenceFiresAfterAnEarlierLoss` (plan P1-2): with a renewal
  failure latched first, the event still fires, the first error is kept,
  the event alone cancels the hung upload, and a release after it
  returns unclean or owed within its budget;
- `TestWriteFenceIdleNeverTrips`, `TestWriteFenceNoDatabaseNeverTrips`
  (no file; frameless WAL), `TestWriteFenceUncapturedAtFirstLook`,
  `TestWriteFenceCheckpointRestartThenIdle` (WAL restarted with the same
  size, new salts), `TestWriteFenceShortOutageNoTrip`;
- `TestWriteFenceReleaseKeepsItsDeadlineBehindAHungUpload` (G6-1.3,
  G6-2.3, Astra branch P2): a release started behind a hung upload, with
  fence time held at step 0, returns within its real 3 s deadline (+1 s)
  with no event and an owed obligation; the hung upload was cancelled by
  the finalization; `Done()` closed; no replica write after the first
  marker attempt, nor after its retries; the finalization's own sync
  reached the client; when the store recovers, `RetryPending` lands the
  marker `clean: false` at the finalization's TXID;
- `TestWriteFenceCleanReleaseStaysCleanAndFast` (Astra branch P2): a
  release with a 3 s monitor upload in flight is clean and finalized at
  the local TXID, in well under a second;
- `TestWriteFenceFirstPoisonsTheFinalization` and
  `TestWriteFenceAfterTheFinalizationIsANoOp` (Astra branch P1, both
  orders, driven by trip hooks): a trip marked first makes a release on a
  recovered store unclean and not finalized; a trip after the decision
  fires nothing and the release stays clean and finalized;
- `TestWriteFenceRealMonitorShortOutage` (Fable branch P2-1, real 1 s
  capture, litestream's own backoff, the real ticker, about 40 s, skipped
  under `-short`): a 20 s outage with a write at its start does not fence;
  a 40 s one fences 30 to 35 s after the write;
- `TestWriteFenceLongSpillNeverTrips` (Fable branch P2-3): a transaction
  that spills into the WAL and stays open for 60 steps on a healthy store
  is not fenced, nor after it commits;
- `TestWriteFenceEndsWithTheReplicator`: `Close` ends the goroutine;
  `Fenced()` stays open;
- `TestFenceGateRefusesAndCancels`: in-flight calls cancelled at close,
  later calls refused without reaching the client, the finalization's
  calls pass, readers and iterators release on `Close`;
- `TestReadCoverage`: no read without frames; header and read errors;
  a WAL cut short (10, 24, 31 bytes) or removed after the `stat`; a long
  uncommitted spill, a spill then a commit, a spill then stale frames.

`internal/activator` (`writefence_test.go`, modelled on
`haleaseloss_test.go`: `lossTestRep`, `assertLostResponse`):
- `TestWriteFenceAnswersLikeALostLease`: with nothing latched on the
  renewer, 503, `Retry-After: 10`, `X-Carlos-Holder: none`, no proxy,
  through the fast path;
- `TestWriteFenceActsAfterAnEarlierLoss` (plan P1-2): an entry already
  stopping on `ErrLost` is marked; no second stop; `stopWhy` stays
  `StopLeaseLost`;
- `TestWriteFenceRequestAndWatcherStopOnce` (G6-1.4): a request and the
  watcher race; one stop, one marker write;
- `TestWriteFenceDuringABlockedStop` (G6-2.3), subtests `start-done`,
  `op-join`, `process-drain`: an ordinary stop blocked in each wait; the
  event starts no second stop, `stopWhy` stays, admission answers 503 at
  once; released, the stop completes and releases once;
- `TestWriteFenceDuringABlockedPublisherOpen` (plan P1-5): the event while
  the files publisher's GET is blocked cancels the wake;
  `cleanupFailedWake` runs once, `beginStopLocked` never runs, the entry
  ends asleep with an unclean marker;
- `TestWriteFenceBetweenWakeAndAwake` (F1): an event after `doWake`
  returns stops the entry at its awake transition on `StopLeaseLost`; an
  unfenced control goes awake;
- `TestWriteFenceWakingAnswersAtOnce`,
  `TestWriteFenceWaitingCallerGetsTheLossAnswer`: a marked waking entry
  answers the lost lease's 503, to new and waiting callers;
- `TestWriteFenceWatcherEndsOnCleanHibernation`,
  `TestWriteFenceRefusesSpawnsWhileWaking`, `TestWriteFenceAttachesOnce`.

`cli` (`route_replication_test.go`): `TestReplicationHARail` (HA refuses
`batched` and `daily`, allows `""` and `stream`; non-HA allows all four)
and `TestRouteReplicationRefusedOnAnHARoute` (the real command, as a
subprocess, on an HA route).

**Exit test: rerun dev drill 4** (`~/.cache/region-ha-next/G2-CARD.md`
drill 4, the fault harness with its 35-minute expiry timer; needs a #421
window and 8a3d302's go), on the dev IE group, pool `hapair`, fixture
`g2-stream` written to about once a second through both entries, with no
deploy or sidecar start in the window:
1. Cut outbound 443 on the holder for 10 minutes.
2. **Pass:**
   - the fence line appears between t0+30 s and t0+35 s;
   - from it, every request started after it gets 503 with
     `Retry-After: 10`, with no hangs;
   - acknowledged and lost writes (probe acks against `/ranges`) were all
     committed between 32 s before the fence line and the writers-dead
     line, and number **at most 36** (was 131). Acknowledged writes come
     only from requests admitted before the fence line: about 32 s of
     writes at the fixture's one a second, plus the requests in flight at
     the line (two entries, so up to 2), plus 2 margin;
   - `K` (fence line to every main process of the fixture dead, through the
     ordinary stop: systemd's `Main process exited` lines) is **under
     35 s**: the common-case stop bound of 30 s plus 5 s margin. The drill
     keeps swaps and sidecar starts out of the window and records any it
     finds; a run with one is judged against 110 s + 5 s;
   - after the fault ends the owed unclean marker lands (not settled, not
     finalized) and the fixture serves again at the later of that landing
     and 15 minutes after the marker's `at` (§4, RHA §9.8's row for an
     unclean release that replicated); no box, the old holder included,
     takes the lease before then, and none before the marker without a
     terminate;
   - the F-A, F-B and F-D rows of the rerun still pass.
3. Two controls in the same window: a 20 s cut with writes (no fence, 0 lost),
   and a 2-minute cut with the fixture idle (no fence) that starts after
   the fixture has been idle for more than 90 s, past litestream's
   deferred checkpoint (residual (d)).

## 6. Provider boundary and cost

Core only. Each second, per awake HA stream instance, the fence reads
litestream's in-memory positions and makes one `stat` of the WAL. On a run
with an unproven write it also reads local files litestream itself reads:
the WAL header, the frame headers past the captured end (24 bytes each,
until the first commit frame, a stale frame or the end of the file), and
the newest L0 LTX file's header. Its sampling makes no request. Its own
sync (§3.1, rev 4.1) does: while a captured write is unstored and more
than 5 s old, it runs one replica sync a second, at most one at a time.
On a healthy store this never happens (the monitor stores within a second
or two). During an outage each attempt is the requests litestream's own
sync makes (a LIST when the replica position is unknown, then one PUT per
missing L0 file), so about one more failed attempt a second per writing
instance, and nothing once the store is back and caught up. It behaves the
same on MinIO or any S3-compatible store. A store whose uploads fall more
than 30 s behind under load would fence spuriously; the drill's 20 s
control and the dev metrics show the margin on AWS, and a self-hoster's
store needs the same margin.

## 7. Out of scope

Late flush before release (the redesign F-C named), storage fencing (N-HA9),
batched and daily classes in a pool, automatic replacement of a box that lost
the store (RHA §9.5), and the W5 tolerance question.

Follow-ups from the branch review (round 1), not built here:
- **A cancelled wake forgets the fence's refusal** (Astra P2-3, deferred
  by ruling): after a fenced wake's cleanup deletes the entry, a new
  request starts an ordinary wake while the store is still out and can
  wait up to the wake bound for the ordinary timeout (`Retry-After: 5`,
  no `X-Carlos-Holder`) instead of the immediate HA refusal. Same as main
  for a wake that fails with the store out; no data risk. Fix: a
  host-level refusal that survives the failed wake's removal, cleared
  only by a successful recovery.
- **The claims path's recovery probe** (Fable P3): `finishRecoveryProbe`
  (`internal/activator/recoveryprobe.go:229`) goes awake without reading
  `e.writeFenced`, so an event between `doClaimWake` returning and that
  lock leaves the entry awake until the next request stops it.
- **A trip exactly as a clean finalization ends** (Fable P3): it can mark
  a stopping entry, and the next request latches an HA loss over a clean
  marker (`haleaseloss.go`). It heals itself and needs an unlikely race;
  since rev 4.1 a trip after the finalization's decision is a no-op in
  the lease, which narrows it further.
- **`markerPutHook`** is a test seam read without a lock, like
  `finalSyncHook`.

## 8. For Paul (stopping rule 2)

The outstanding-write age, writer cessation and release cancellation drew
findings in both Astra spec rounds. Rev 3 answered round 2 unreviewed. The
options put to Paul then (kept as the record):

1. **Approve rev 3 with a one-pass spot check of §3.1-§3.2 by Fable** before
   the build (the held-floor-capability precedent), then the drill decides.
   Recommended at the time: the mechanism was small (a queue, a stop call,
   a slice kill), and drill 4 measures the bound directly.
2. **Cut the precision:** keep §3 but state the bound only as measured by the
   drill, not derived, and drop the capture-stall half (a stalled capture is
   a local-disk fault, not the S3 loss F-C was about).

**2026-11-11 (8a3d302):** option 1 taken. Fable 5.2 spot check: READY AFTER
FIXES (1 P1, 4 P2, 2 P3); all applied in rev 3.1. Paul then approved the
build.

**2026-11-12 (rev 4):** the plan's two Astra rounds ended NOT READY on
writer cessation (ruling B after round 1; round 2 found that a frozen slice
can stall PID 1 without bound). The agent manager's pre-agreed fallback A
applies: the slice kill and the root start mark are dropped, and writers
end through the ordinary stop (§3.2), with the bound in §4. Nothing changes
in root or instance control. Drill 4 measures `K` against the ordinary
stop's 30 s.
