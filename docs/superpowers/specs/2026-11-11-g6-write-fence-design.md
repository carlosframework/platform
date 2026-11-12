# G6 slice 2: the minimal write fence (F-C) (design, rev 3.1, 2026-11-11)

Design only. Paul approves before any build. Parent: region HA spec
`2026-10-26-region-ha-without-claims-design.md` (**RHA §n**). Evidence:
`~/.cache/region-ha-next/G2-FINDINGS.md` (F-C, F-A) and
`~/.cache/region-ha-next/G2-RERUN-RESULTS.md` (drill 4 rerun, v0.34.14).
Line citations are to `origin/main` at 01d6ca78.

Rev 2 answers Astra round 1 (`docs/superpowers/reviews/CODEX-FINDINGS-G6-R1.md`): the trip condition now tracks the oldest outstanding capture and WAL changes litestream has not captured (G6-1.1, G6-1.2); a fenced holder kills its writers at once instead of draining (G6-1.5); the stop is started only from awake and the watcher ends with the replicator (G6-1.4); a fenced release cancels and joins replication before its marker (G6-1.3).

**Rev 3.1** applies the Fable 5.2 spot check of §3.1-3.2 (`docs/superpowers/reviews/FABLE-SPOTCHECK-G6-FENCE.md`, READY AFTER FIXES): a root-side start fence (F1), same-run obligations resolved by WAL offset (F2), the 32 s bound (F3), `K` defined as writers dead (F4), the upload wording (F5), the monitor kept off after the latch (F6), and the join rule (F7).

**Rev 3 (not reviewed; the two-round budget is spent)** answers Astra round 2 (`CODEX-FINDINGS-G6-R2.md`): an obligation queue keeps the oldest unresolved write's age through later writes and captures (G6-2.1); the fence kills the host's systemd slice through the root path, not the exec cgroup (G6-2.2); replication is stopped at the latch, outside `finMu`, and the kill runs from the watcher, so no blocked stop has to notice anything (G6-2.3); the bound now includes the latch-to-kill interval and makes no zero-acknowledgement claim (G6-2.4). The same three families drew findings in both rounds (stopping rule 2); §8 puts the choice to Paul.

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
  (`internal/activator/stateless.go:226`), which returns the replicator's
  `Err()` (`internal/lease/lease.go:539`, the renewer's latched error).
  A non-nil answer already gives everything F-C asks for:
  - requests answer at once with `edge.HAUnavailableResponse`: 503,
    `Retry-After: 10`, `X-Carlos-Holder: none` (`internal/edge/haingress.go:15`,
    via `haLeaseRefusalLocked` in `haleaseloss.go` and `serveWakeError`);
  - the entry stops (`beginStopLocked(e, StopLeaseLost)`), and the final
    release joins `rn.Err()` into `finishErr` (`internal/lease/release.go:254`),
    so the marker is written `clean: false` (RHA §5.2);
  - a marker PUT that fails is kept as an owed release and retried until it
    lands or is answered 412 (RHA §5.2, `owed.go`).
- **The latch is permanent.** `renewer.loseLocked` sets the error once and
  closes `lost` (`health.go:137-142`); `checkLocked` returns it forever, and
  the renewer's watch goroutine cancels renewals when it sees it.
- **Litestream already tracks sync success.** `DB.LastSuccessfulSyncAt()`
  (litestream v0.5.14 `db.go:625`) is set at the end of every successful
  `Replica.Sync` (`replica.go:179`). `Replica.Pos()` and `DB.Pos()` give the
  replicated and local transaction ids. A failed sync resets the replica
  position to zero (`replica.go:139-145`). Nothing in the platform reads any of
  them. The fence does not use `LastSuccessfulSyncAt`: a sync reads its target
  position before uploading and stamps success after, so the timestamp can lag
  the oldest outstanding write (G6-1.2).
- **The stream case is known at wake.** For an HA lease with sync interval 0
  the activator sets the 1 s WAL monitor (`internal/activator/activator.go:3335`).

## 3. The change

### 3.1 The fence (internal/lease)

When `Held.Replicate` starts a replicator for an **HA lease in the stream
class** (sync interval 0), it also starts a fence check that runs **every
second** until the replicator closes. Each run reads only memory and one
`stat`:

1. `L` = `DB.Pos().TXID`, the newest transaction litestream has captured
   locally into an LTX file (litestream `db.go:559-587`);
2. `R` = the highest non-zero `Replica.Pos().TXID` seen so far (kept by the
   check, because a failed sync zeroes the position, `replica.go:139-145`);
3. `W` = the `-wal` file's size and modification time.

**The obligation queue** (G6-2.1). Each run that finds `W` changed since the
previous run appends an obligation `{t: now, txid: unknown}`. Each run that
finds `L` advanced assigns `txid = L` to every obligation still unknown from
**earlier** runs (frames that changed the WAL before this capture are in
transactions up to `L`). An obligation appended in the **same** run as an `L`
advance may hold a write made after that capture (Fable F2), so it gets
`txid = L` only if the WAL size the `stat` saw is within the WAL range the
newest L0 LTX file records (litestream reads that file's header for
`DB.Pos`, `db.go:574-587`; the build confirms the header's WAL offset and
size fields). Otherwise it waits for a later `L` advance. If the header does
not carry the range, the build states the residual instead: a write in that
same-run window followed by a capture stall with no further writes is not
fenced. Obligations are removed from the front only when `R ≥ txid`. A run that
finds `L > R` with the queue empty (captured before the first sample) appends
`{t: now, txid: L}`. A failed `stat` appends an obligation as if `W` changed.

The oldest obligation's `t` is therefore never reset by later writes, by a
late capture, or by a slow upload: it goes only when replication proves its
transaction is in the store. A commit not in the store changed the WAL no
later than the run after it, so it is no older than `now − t_oldest + 1 s`. With the 1 s tick the trip fires up
to 31 s after `t_oldest`, so the oldest lost write is at most **32 s** old at
the fence line (Fable F3).

**Trip:** if the queue is non-empty and `now − t_oldest > 30 s`: under
`rn.mu`, `loseLocked(ErrReplicaStale)`, then (outside `rn.mu` and outside
`finMu`) set `Replica.MonitorEnabled = false`, so a late `DB.init` cannot
restart the monitor (`db.go:1077`, `replica.go:96-98`; Fable F6), and call
`Replica.Stop(true)` (litestream `replica.go:118-130`), which cancels
the monitor's context, aborts an in-flight upload and joins the monitor
goroutine. Log once:
`lease: <path>: a write has waited <age> to reach storage (local <L>, stored <R>); standing down (write fence)`.

Stopping replication at the latch, in the lease package, is what makes a
release that is already running unblock (G6-2.3): an ordinary `finalize`
waiting in `SyncAndWait` behind the hung monitor sync (`release.go:225-235`,
litestream `replica.go:134-136`) gets `syncMu` once the monitor's sync
returns, makes its own attempt under its own release budget, fails while the
store is down, and writes `clean: false` because `finishErr` includes
`rn.Err()` (`release.go:254`). No second finalizer exists, so there is one
finalization owner, as today. Every upload after the latch runs inside that one finalization, before the
marker (Fable F5): the final `SyncAndWait` attempt, the store's compaction
and snapshot monitors until `store.Close` (`lease.go:459-461`,
`release.go:252`), and `DB.Close`'s `syncReplicaWithRetry`
(`db.go:786-790`). None follows the marker.

No deadlock (Fable F7): `Stop(true)` only cancels and joins (`r.f` is never
assigned in v0.5.14); the monitor exits on its context at every wait
(`replica.go:340-378`); the fence goroutine holds none of `rn.mu`, `finMu`
or `syncMu` while waiting, and `finalize` never joins it (it ends with the
replicator's `Done()`); `DB.Pos` takes only its own cache lock
(`db.go:559-561`), so a hung capture cannot block the check.

An idle instance has an empty queue, so it is never fenced; its lease renewal
handles an outage as today. A hung upload never raises `R`, so it trips like
an error.

`ErrReplicaStale` is a new sentinel, distinct from `ErrLost`, so the journal
and metrics tell a fence from a lost lease. No caller tests
`errors.Is(err, lease.ErrLost)` on this path (the one `ErrLost` match in
`internal/hostexec/rootbroker.go:795` is a different package's sentinel), so
every existing consumer treats the fence exactly as a lost lease.

The 30 s and the 1 s check are constants with a test seam, not settings.

### 3.2 Stopping the writers (internal/activator)

From the latch, admission refuses every new request at once through
`servingError` (503, `Retry-After: 10`). Requests already admitted run
`proxy.ServeHTTP` outside the admission lock (`activator.go:6565-6577`) and
can still commit and answer until their process dies (G6-2.4). So the fence
ends writers by killing them, from a goroutine that does not depend on the
stop's progress:

1. **The watcher.** For each awake HA stream entry the activator starts one
   goroutine that selects on `rep.Lost()` (`lease.go:545`) and on the
   replicator's end (a new `Done()`, closed when the replicator is finalized
   or abandoned, so a clean hibernation ends the watcher). On `Lost()` with
   `errors.Is(rep.Err(), ErrReplicaStale)`:
   - under `a.mu`: if `e.rep != rep`, return; set `e.fenced = true`; if
     `e.state == actAwake`, `beginStopLocked(e, StopFenced)`; if already
     stopping, start nothing (`beginStopLocked` has no state guard,
     `activator.go:3453-3467`);
   - then, without `a.mu`, **kill the host's slice**.
2. **The kill** (G6-2.2). HA hosts run nested (`hawake.go:149-171`): their
   generations start through systemd in `instancectl.SliceName(host)`
   (`genbackend.go:299-307`, `internal/instancectl/gen.go:65-72`), not in the
   agent's `carlos-exec@<host>` cgroup that `KillHost` targets
   (`genbackend.go:666-707`). The fence therefore asks instance control
   (root) to SIGKILL every unit in that slice (`systemctl kill
   --signal=SIGKILL <slice>`), all generations and roles, and returns when the
   slice's cgroup is empty, the same proof `haHostEmpty` already reads
   (`harelease.go:50-72`). The build adds this as one instance-control
   operation beside the existing slice reads (`instancectl/size.go`).
3. **No restarts, enforced by root** (Fable F1). Spawns run outside `a.mu`
   (a root RPC, then `systemctl start`), so an activator flag cannot stop a
   start already in flight. The instance-control kill operation therefore
   first marks the host **fenced** under the same lock its `/start` takes,
   then kills. Every role's start in the slice refuses while the mark is set:
   `run`, `gvisor-run`, `seed`, `sidecar`, `cmd`, `worker`, `tty`
   (`internal/instancectl/names.go:33-48`, `gen.go:65-69`). The mark clears at
   the host's next lease acquire. `e.fenced` in the activator stays as the
   fast path. Units are `Restart=no` (`carlos-instance-gen@.service:42`), so
   systemd does not respawn them. The stop goroutine itself is unchanged: its
   waits end because the processes are gone and replication is stopped, and
   it then releases through the normal path (§3.1).

`K` is the time from the fence line to every main process in the slice being
dead, that is, writers gone (Fable F4). Slice-empty comes later, after each
unit's `ExecStopPost=carlos instance-exit` (`carlos-instance-gen@.service:38`),
and is reported separately. Only the drill measures `K`; a drill `K` over 2 s
is a fail. The unit test with a fake instance control is a wiring test.

### 3.3 Only the stream class in an HA pool (cli.go, registry)

The fence covers the stream class only. The pool must therefore carry only
the stream class:
- `replicationRail` (`cli.go:2086`), the door for `carlos route --replication`,
  refuses `batched` and `daily` on a route with `HA` set:
  `route <host> has high availability on: only the stream class is allowed`
  (operator text; copy review with the build's other strings).
- Every route born HA by the pool path (slice 3) has the default class, `""`,
  which is stream (`activator.go:459-467`).
- Existing HA routes with another class keep it and are not fenced. Today these
  are only dev's G2 fixtures `g2-batched` and `g2-daily` in pool `hapair`. The
  build's flagship check reads the class of every pool `ha` route through
  `carlos routes` on a member and expects none.
- Moves into an HA region stay refused (N-HA4), so a move cannot land another
  class on an HA route. HA wake-state import (`hawake.go:832`) carries the
  class it was given, which by the rail above is stream for every new route.

## 4. What changes for the pool, stated plainly

For a stream instance on an HA box:

| Event | Before | After |
|---|---|---|
| Box dies | about 1 s of writes lost (RHA §5.3) | unchanged |
| Box loses the store, with writes arriving | every write acknowledged until the next renewal fails: 0 to about 5 min | at most the writes committed from 32 s before the fence line to the moment the slice is empty (`K`, about 2 s); new requests get 503 with `Retry-After: 10` from the fence line; a request admitted before it may still be acknowledged until its process dies |
| Box loses the store, idle | nothing lost; lease renewal handles it | unchanged |
| Store outage shorter than 30 s | nothing lost | unchanged |
| Store outage longer than 30 s, with writes, no renewal inside it | nothing lost: the sync catches up when the store returns | **the instance is killed, and the unsynced tail (32 s + `K`) is lost** when the unclean marker lands and the instance restores from the store; the local copy is set aside as `<db>.stale` (RHA §5.3), so an operator can still recover it by hand |

The last row is the price Paul's ruling accepts: a bounded loss in place of an
unbounded one. Without the late flush (deferred), a fenced holder cannot hand
its tail over cleanly.

After the store returns, the owed unclean marker lands, and any eligible pool
member (the old holder included) acquires and restores. The service comes back
without a terminate, which is the drill 4 rerun's behaviour after its fault
ended. If the box never gets the store back, RHA §9.5 is unchanged: the
suspect-holder page at L+10 and the runbook terminate.

RHA §5.5 gains one sentence: "On an HA box, a stream instance whose
replication has fallen more than 30 seconds behind its local writes stops at
once and releases unclean, so a storage outage loses at most about the last
35 seconds of acknowledged writes. An instance with nothing unsynced is not
affected."

## 5. Tests and the exit test

Unit (no AWS, run under `-run`), with the seam clock:
- `internal/lease`, with `SetReplicaClientForTest` (`export_test.go:34`):
  - a failing upload with writes trips `ErrReplicaStale` 30 s after the first
    unreplicated capture; no writes never trips;
  - **slow-then-hung** (G6-1.2): an upload that succeeds at 29 s for a target
    captured at 0 s, then a hung upload while writes continue, trips 30 s after
    the oldest write the slow upload did not cover;
  - **continuous writes with capture blocked** (G6-2.1): SQLite commits every
    second while capture is blocked (`L = R`); trips 30 s after the first
    blocked write, not reset by later writes;
  - **delayed capture then hung upload** (G6-2.1): a write at 0 s captured at
    29 s, then the upload hangs; trips at about 30 s, not 59 s;
  - a failed `stat` counts as a change; the latch is permanent; the fence is
    off for batched, daily and non-HA leases;
  - **release already blocked** (G6-2.3): an ordinary `finalize` waiting in
    `SyncAndWait` behind a hung upload completes within its release budget
    after the latch; the marker is `clean: false`; no upload starts after the
    marker PUT; a failing marker PUT is queued as owed and lands when the
    fake store recovers; the next acquire restores and sets the local copy aside.
- `internal/activator`, modelled on `haleaseloss_test.go` (`lossTestRep`,
  `assertLostResponse`, `TestHALostLeaseAnswersImmediately`):
  - `ErrReplicaStale` answers 503, `Retry-After: 10`, `X-Carlos-Holder: none`
    with no proxy;
  - **request versus watcher** (G6-1.4): both see the fence for one entry;
    exactly one stop runs and one release is written;
  - an ordinary stop already blocked in each of its waits (start-done, op
    join, process drain) when the fence trips: the kill still runs, the stop
    completes, no second stop starts (G6-2.3);
  - the kill targets `SliceName(host)` with the exec cgroup absent (G6-2.2);
  - **start in flight** (Fable F1): a start sent before the latch that
    reaches instance control after the fence mark is refused, for each of the
    seven roles; the mark clears at the next acquire;
  - **same-run write** (Fable F2): a write between a capture and the sample,
    then a capture stall with no further writes, still trips;
  - a clean hibernation ends the watcher (no goroutine left, no stop);
  - **latch-to-kill** (G6-2.4, wiring only): an in-flight write request and a
    worker writing every 100 ms are killed after the latch; new requests after
    the latch get 503.
- `cli`: the rail refuses `batched` and `daily` on an HA route and allows them
  on a non-HA route.

**Exit test: rerun dev drill 4** (`~/.cache/region-ha-next/G2-CARD.md` drill 4,
the fault harness with its 35-minute expiry timer), on the dev IE group, pool
`hapair`, fixture `g2-stream` written to about once a second through both
entries:
1. Cut outbound 443 on the holder for 10 minutes.
2. **Pass:** the fence line appears between t0+30 s and t0+35 s; from it every
   request started after it gets 503 with `Retry-After: 10`, with no hangs;
   acknowledged and lost writes (probe acks against `/ranges`) were all
   committed between 32 s before the fence line and the writers-dead line, and
   number at most 36 (was 131); `K` (fence line to writers dead) is under 2 s;
   slice-empty is recorded; after the fault ends the unclean marker lands and the fixture serves
   again within the bound of RHA §9.8; no other box takes the lease before the
   marker or a terminate; the F-A, F-B and F-D rows of the rerun still pass.
3. Two controls in the same window: a 20 s cut with writes (no fence, 0 lost)
   and a 2-minute cut with the fixture idle (no fence).

## 6. Provider boundary and cost

Core only. The fence reads litestream's in-memory positions and one `stat`
of the WAL per second per awake HA stream instance; it makes no request and
adds no S3 cost. It behaves the same on MinIO or any
S3-compatible store. A store whose uploads fall more than 30 s behind under load
would fence spuriously; the drill's 20 s control and the dev metrics show the margin on
AWS, and a self-hoster's store needs the same margin.

## 7. Out of scope

Late flush before release (the redesign F-C named), storage fencing (N-HA9),
batched and daily classes in a pool, automatic replacement of a box that lost
the store (RHA §9.5), and the W5 tolerance question.

## 8. For Paul (stopping rule 2)

The outstanding-write age, writer cessation and release cancellation drew
findings in both Astra rounds. Rev 3 answers round 2 but is unreviewed. Options:

1. **Approve rev 3 with a one-pass spot check of §3.1-§3.2 by Fable** before
   the build (the held-floor-capability precedent), then the drill decides.
   Recommended: the mechanism is now small (a queue, a stop call, a slice
   kill), and drill 4 measures the bound directly.
2. **Cut the precision:** keep §3 but state the bound only as measured by the
   drill, not derived, and drop the capture-stall half (a stalled capture is
   a local-disk fault, not the S3 loss F-C was about).

**2026-11-11 (8a3d302):** option 1 taken. Fable 5.2 spot check: READY AFTER FIXES (1 P1, 4 P2, 2 P3); all applied in rev 3.1. The build still waits for Paul's rulings.
