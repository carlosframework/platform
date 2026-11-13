# G6 write fence branch review, round 1 (Fable 5.2), tip 62e87bde

**Verdict: READY AFTER FIXES.** No P1. Four P2s, all in the fence algorithm's fit with litestream v0.5.14: release and storage safety, termination, admission, the rail and the merge all hold as specified.

Checked by reading code, not by running it, except:
- `go vet ./internal/lease ./internal/activator` is clean.
- `go test ./internal/lease -run 'TestFenceQueue|TestWalCovered|TestReadCoverage|TestFenceGate'` passes.
- I could **not** run the root package build, `TestPlan14RootReadCensus` or `TestReplicationHARail`: the sandbox's Go cache is read-only and the sandbox-off run was refused. CI must show those.

## P2

**P2-1. A store outage well under 30 s fences a writing instance.**
- **Where:** `internal/lease/fence.go:21` (`fenceLimit`), `fencerun.go:38-70`; spec §4 line 410, §5 line 552.
- **Problem:** the fence assumes litestream retries about every second. It does not.
- **Evidence:** `Replica.monitor` (litestream `replica.go:327-394`) waits one tick plus a doubling backoff (1, 2, 4, 8, 16 s) after each failed sync that is not a context error. The platform leaves `SyncInterval` at 1 s (`lease.go:480-482`). The fence never asks for a sync itself.
- **Failure scenario:** S3 answers 5xx (or refuses, or DNS fails) from t=0 to t=20 with a write at t=0. Attempts fall at about 0, 2, 5, 10 and 19 s, all failing; the next is at about 31-36 s. The fence trips at tick 31. Every writing HA stream instance goes 503 for at least 15 minutes after a 20 s blip. The drill's "20 s cut with writes (no fence)" control should fail under fast-failing faults.
- **Test gap:** `TestWriteFenceShortOutageNoTrip` (`fence_test.go:516-533`) calls `SyncAndWait` itself each step, with litestream's monitor parked at 1 h (`:161`), so it cannot see this.
- **Fix (recommended):** while the queue is non-empty and the oldest obligation is past about 5 s, have `runFence` start a non-overlapping `r.db.Replica.Sync` each tick under a gate-admitted, non-finalization context. Add a real-monitor test. This is new production-storage behaviour, so the fix needs its own check under the stopping rules.
- **Fix (cheaper):** state the real tolerance (about 15 s of failed requests) in §4, §6 and RHA §5.5, and cut the drill control to 10 s.
- **Fault family:** the outstanding-write age depends on a retry schedule the fence does not own.

**P2-2. An idle instance is fenced by litestream's own deferred checkpoint write.**
- **Where:** spec §3.1 line 246 ("an idle instance has an empty queue"), §4 line 409, §5 line 553.
- **Evidence:** `checkpointIfNeeded` (litestream `db.go:1318-1343`) runs a passive checkpoint once the database file is 1 minute old, if anything was synced since the last one. `checkpointWithExecutor` then writes `_litestream_seq` into the WAL (`db.go:2231`) and captures it. `newStore` leaves `CheckpointInterval` at its 1-minute default (`lease.go:460-469`).
- **Failure scenario:** the last tenant write is at T and is stored. The store goes out at T+20. At up to T+60 litestream writes its bookkeeping frame, the WAL changes and L advances. Thirty-one seconds later the fence trips with nothing of the tenant's unsynced. The drill's "2-minute cut with the fixture idle" control fails if the fixture was written in the minute before the cut.
- **Test gap:** `TestWriteFenceIdleNeverTrips` runs with the monitor at 1 h, so no checkpoint ever happens.
- **Fix:** state it as residual (d) in the spec and at `fence.go`, and make the drill's idle control idle for more than 90 s before the cut. Alternatively set `db.CheckpointInterval = 0` on armed replicators, which is also a storage change needing its own check.
- **Fault family:** idle never trips.

**P2-3. A write transaction that spills and runs longer than 30 s is fenced on a healthy store.**
- **Where:** `fence.go:169-173`; spec residual (b), line 255, covers only the rolled-back case.
- **Evidence:** spilled frames carry the current salts and sit past the captured end, so `walCovered` answers not covered. Litestream captures only committed frames (`db.go:1889-1896`), so L does not move until the commit.
- **Failure scenario:** a migration, bulk import or VACUUM in one transaction dirties more than the page cache and commits after 31 s or more. The fence trips mid-transaction, the instance stops and is out for 15 minutes, and every retry does the same.
- **Fix:** at minimum state it beside residual (b) and in §6. A real fix scans frame headers past the captured end for a commit frame (non-zero commit size at bytes 4..7) and counts the WAL as covered when there is none. That also removes residual (b).
- **Fault family:** spurious trip outside the stated residuals.

**P2-4. An obligation can be discharged at TXID 0 without proof.**
- **Where:** `fencerun.go:48-50` and `:74-76`, `fence.go:153-155`, `fence.go:120-122`.
- **Evidence:** when `db.Pos()` fails, `s.L` is 0 and `lOK` is false, but `readCoverage` is still handed `s.L`. A missing or frameless WAL then answers "covered at 0", and `q.r >= 0` drops every unknown obligation.
- **Failure scenario:** an unknown obligation is waiting, `DB.Pos` errors (an unreadable metadata directory or LTX file), and the WAL is frameless on the same tick. This is rare, but it is the proof rule the brief names.
- **Fix:** in `step`, do not call `covered` when `!s.lOK` (or have the closure answer `(0, false)`). Add a queue test.
- **Fault family:** discharge without proof.

## P3 (follow-up list)

- Spec §3.1 says `Done()` closes "after the marker". `finalize` closes it on return, before the marker PUT (`release.go:256`). This is harmless.
- Residual (c) is wider than worded: the `L > R` arm (`fence.go:123`) also trips a wake whose first sync fails for 30 s with no WAL frames, because `Replica.Pos` is zero until the first sync.
- `finishRecoveryProbe` (`recoveryprobe.go:227-238`) goes awake without reading `e.writeFenced`. An event between `doClaimWake` returning and that lock leaves the entry awake until the next request stops it. This is the claims path only.
- A trip that lands exactly as a clean finalization ends marks a stopping entry, and the next request latches an HA loss over a clean marker (`haleaseloss.go:107`). It heals itself and needs an unlikely race.
- `provision/reconcile.go:1068-1071` marks an existing row HA whatever its class. This is a third door beside the two accepted ones; add it to §3.3 or refuse it in slice 3.

## Deferred minors: none must be fixed before merge

- **Task 1:** folded in; both tests exist.
- **Task 2** (`markerPutHook` race): test-only, same pattern as `finalSyncHook`. Follow-up.
- **Task 3** (no HA loss latched after a fence-cancelled wake): same behaviour as main for a wake that fails with the store out. Latching there is not a one-liner, because `l.old.stopped` is nil for a waking entry. Follow-up.
- **Task 4** (`--dry-run` refused too): correct as built; note it in the spec.

## Checks that hold

- **Release and storage:**
  - The gate wraps the client before `DB.Open` hands it to the compactor (litestream `db.go:748`), and the replica monitor runs on `db.ctx`, not the finalization's (`db.go:1077`).
  - Tagged calls pass and are bounded only by their own context.
  - `DB.Close` and `Store.Close` join every monitor inside `finalize`, so nothing is sent after the marker.
  - `finishErr` joins `rn.Err()`, and `ReleaseMarker` forces `Settled` false and clears `Clean` and `Finalized` (`release.go:312-318`), so `MarkerOpensAt` waits the lease term.
- **Termination:** every `beginStopLocked` is under `a.mu` with a state check. The watcher only cancels a waking entry. `wake` reads `writeFenced` before `e.ready` closes (`activator.go:2382`). The seams have no production assignment.
- **Rail:** `cli.go:2063-2065` and `:2125-2130` only add a refusal.
- **Merge:** the diff against main deletes no line of main's unclean-marker or files-only logic.

## Census

I am the same model family as the author (Opus 5.5), so AGENTS.md needs Astra's verdict as the one of record; mine is a second read. I did not run the census test, so the seal is unverified here.

| Unit or envelope | Verdict | Lines read |
|---|---|---|
| `activator.go` `Service.doWakeOnce` | approve | 3419-3442 |
| `activator.go` `Service.installProcLocked` | approve | 3586-3599 |
| `activator.go` `Service.wake` | approve | 2150-2211, 2277-2296, 2372-2392 |
| `activator.go` `type Service` | approve | 1708-1727 |
| `haleaseloss.go` `Service.haLeaseRefusalLocked` | approve | 95-136 |
| `lease.go` `Held.Replicate` | approve | 421-456 |
| `cli.go` `runRouteReplication` | approve | 2060-2080 |
| new `cli.go` `replicationHARail` | approve | 2119-2132 |
| new `fencerun.go` `Replicator.fenceSample` | approve | 72-90 |
| new `fencerun.go` `Replicator.newestL0Header` | approve | 160-182 |
| new `fencerun.go` `readAtMost` | approve | 148-157 |
| new `fencerun.go` `readCoverage` | approve | 118-146 |
| envelope `.` | approve | the two `cli.go` hunks |
| envelope `internal/activator` | approve | `writefence.go` whole; `stateless.go` 260-275; `swapadmit.go` 89-104; the hunks above |
| envelope `internal/lease` | approve | `fence.go`, `fencerun.go`, `fencegate.go` whole; `lease.go` 431-456, 534-560, 620-650; `release.go` 84-109, 252-290 |

Basis for the approvals:
- Nothing new runs as root. The fence runs in the agent as `carlos` (`carlos-edge.service`, `User=carlos`).
- The new reads are the instance's own `-wal` and litestream's own L0 file, which litestream already opens in the same process. They are app-writable, but what is read only decides that instance's own fence.
- Every other change only refuses or stops more.
- `legacy`, `accepted-legacy` is what `census-propose` writes for a new unit, and it fits these reads.

No files were edited and no subagents were used.
