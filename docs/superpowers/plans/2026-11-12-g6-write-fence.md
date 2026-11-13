# G6 Write Fence (F-C) Implementation Plan (rev 3, fallback A)

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** An HA stream-class holder whose oldest unreplicated write is more than 30 s old refuses every new request at once (503, `Retry-After: 10`), stops through its ordinary lease-lost stop, and releases unclean.

**Architecture:** `internal/lease` runs a 1 s fence goroutine per HA stream replicator. It keeps an obligation queue (the oldest WAL change not yet proven stored). At the 30 s limit it fires a write-fence event once, whatever the renewer has already latched: it closes `Fenced()`, latches `ErrReplicaStale` on the renewer if nothing is latched yet, and closes a gate on the replica client that cancels and refuses every replica call except the one finalization's. `internal/activator` attaches a watcher as soon as the wake has a replicator. On the event it sets `e.writeFenced` (admission answers 503 at once) and either cancels a wake in progress or begins the ordinary `StopLeaseLost` stop of an awake entry. It kills nothing itself; the existing stop ends the processes. `carlos route --replication` refuses `batched` and `daily` on an HA route. Root and instance control are unchanged.

**Tech Stack:** Go; litestream v0.5.14 (embedded); `github.com/superfly/ltx` v0.5.1.

**Spec:** `docs/superpowers/specs/2026-11-11-g6-write-fence-design.md` rev 3.1, rewritten to rev 4 (fallback A) by Task 5: §3.2 loses the root kill, §4's bound becomes the ordinary stop's. `§n` is the fence spec's; `RHA §n` is `docs/superpowers/specs/2026-10-26-region-ha-without-claims-design.md`. Findings answered: `CODEX-FINDINGS-G6-R1.md`, `CODEX-FINDINGS-G6-R2.md`, `FABLE-SPOTCHECK-G6-FENCE.md`, `CODEX-FINDINGS-G6-FENCE-PLAN-R1.md`, `CODEX-FINDINGS-G6-FENCE-PLAN-R2.md` (all under `docs/superpowers/reviews/`).

**Review history:**
- Spec rounds 1 and 2 (Astra): NOT READY; the outstanding-write-age, writer-cessation and release-cancellation families recurred. Fable spot check of rev 3: READY AFTER FIXES. Paul approved the build (option 1).
- Plan round 1 (Astra, 041a7317): NOT READY, 6 P1 + 2 P2. Under stopping rule 2 the agent manager ruled **B** (8a3d302, 2026-11-12): freeze and kill in the kernel, generation-ordered unfence. Rev 2 implemented B.
- Plan round 2 (Astra, 20c60191, the last round): NOT READY, 3 P1, all writer cessation. A frozen slice can stall PID 1 without bound: instance control dies with the slice frozen, unfence drops the reaper, and an absent slice or a missing freezer gives no barrier. Round 2 resolved P1-1, P1-2, P1-5, P1-6, P2-7 and P2-8 and found no blocker in the replica-client gate.
- **Fallback A**, per the agent manager's pre-agreed rule: the lease side stays; the root fence is dropped; writers end through the ordinary lease-lost stop. **No further plan round.** The per-task reviews (stopping rule 3: termination and production storage) and the whole-branch review are the gate.

**Findings mapped:** plan P1-1 → Task 1 (initial obligation). P1-2 → Task 2 (`Fenced()` independent of the renewer) and Task 3 (watcher on `Fenced()`). P1-3, P1-4 and round 2's P1s → gone with the root fence. P1-5 → Task 3 (attach at replicator start). P1-6 → gone (no root fence to go stale). P2-7 → Task 2 (filesystem coverage reader). P2-8 → Task 4 (subprocess test).

## How the ordinary stop ends the writers (the bound under A)

Read from `Service.stop` (`internal/activator/activator.go:4827`) at 45421e61. After `beginStopLocked` (`:3478-3515`), the stop goroutine runs in order:

1. **Sidecar start join** (`:4904-4925`): waits for a sidecar start already in flight. With generations on it waits for that start to finish, which is bounded by the supervisor's `instancectl.DeadlineControl`, **30 s** (`:3812`, `client.go:27`); with generations off, at most `sidecarStartJoinWait`, **5 s** (`:947`).
2. **Operation join** (`:4934`, `opset.go:127-162`): cancels and joins swap members, a restore and a live resize, at most `opJoinBound` = `DeadlineControl + actStopTimeout` = **50 s** (`opset.go:101`). Empty set: returns at once.
3. **Sidecar stop** (`:4942-4949`): `sidecarStopTimeout`, **5 s** (`:939`).
4. **Next-due probe** (`:4995-5006`), not for workers: **5 s**.
5. **Main process stop** (`:5012-5019`): `proc.Stop` within `actStopTimeout`, 20 s (`:3472`). For a nested unit this is a `systemctl stop` (`unitproc.go:281-306`): systemd sends SIGTERM to the main process and SIGKILLs the whole unit when **`TimeoutStopSec=20`** passes (`KillMode=mixed`, `TimeoutStopFailureMode=kill`, `carlos-instance-gen@.service:43-47`; the same 20 s in every `carlos-instance*@` unit). systemd keeps that timer even when the agent's own 20 s client budget ends first.

So every main process is dead at the latest:
- **Common case** (no swap and no sidecar start in flight at the fence): 5 + 5 + 20 = **30 s** after the stop begins. A process that honours SIGTERM ends at its own drain, which the code expects to be about 10 s (`:3470`).
- **Worst bounded case** (a sidecar start and a swap both in flight): 30 + 50 + 5 + 5 + 20 = **110 s**.

A waking entry is cancelled instead; `cleanupFailedWake` (`maintenance.go:377`) stops what the wake started on the same 20 s budget. A rootfs resident's generations are already killed at the lease loss by the existing watch (`rootfs_service.go:904-1060`), because the event closes `Lost()` whenever the renewer had nothing latched.

**The bound.** From the fence line, admission refuses every new request (`servingError`, `stateless.go:258`), so a client can be told "stored" only by a request admitted before the line. Lost acknowledged writes are therefore those committed from **32 s before the fence line** until the request in flight at the line finishes, and no later than its process's death: within **30 s** of the fence line in the common case, **110 s** at the worst bounded case. At the drill's rate of about one write a second, that is at most 32 writes plus the requests in flight at the line. Unacknowledged writes, by background work inside the process, can continue until the process dies, and are discarded with the local copy at the unclean restore.

## Spec corrections (verified against this tree, 45421e61)

1. **Line drift.** The spec cites 01d6ca78; re-verify each cite before editing. At 45421e61: `servingError` `stateless.go:258`; `Replicator.Err`/`Lost` `lease.go:563`/`:569`; `finishErr` `release.go:254`; HA stream's 1 s monitor and `retainDatabase` `activator.go:3386-3393`; the publisher open `activator.go:3399-3405` → `hafiles.go:338` (a store GET); `installProcLocked` after `doWake` returns `activator.go:2326`; `wake` stores `e.wakeCancel` `activator.go:2146-2150`.
2. **`StopFenced` already exists** (`cmd.go:26`, the moves/layout fence's member-facing text). The write fence stops with **`StopLeaseLost`**; the activator flag is `e.writeFenced`.
3. **The root kill (§3.2 steps 2-3) is dropped (fallback A).** Writers end through the ordinary stop above; nothing new runs as root.
4. **`Replica.MonitorEnabled = false` and `Replica.Stop(true)` are not safe from the fence goroutine**: `Replica.Start` reads the one and writes `r.cancel` inside `DB.init` under `db.mu` (`replica.go:94-110`), which init holds while it calls the store (`db.go:1406-1446` from `:1739-1746`). Replaced by a **gate on the replica client** (Task 2). `DB.Close` inside `finalize` still stops and joins the monitor (`db.go:791`). Stricter than F5: compaction and snapshot uploads after the event are refused.
5. **The newest L0 LTX header carries the WAL range and salts** (`ltx` v0.5.1 `ltx.go:188-191`; litestream reads them, `db.go:1510-1525`). A size-only comparison is wrong after a WAL restart (SQLite reuses the WAL without truncating it after litestream's PASSIVE checkpoints, `db.go:32-35`, `:1290-1335`). Coverage uses the salts and the frame at the captured end, on any run with unresolved obligations.
6. **A missing `-wal` is a state, not a failed `stat`**, and a WAL with no frames (≤ 32 bytes) is covered. Otherwise every HA stream instance with no database is fenced 30 s after it wakes.
7. **`DB.Pos` reads the newest LTX file on a cache miss** (`db.go:559-590`). Local, no S3 request.
8. **The fence event is not the renewer's error.** `loseLocked` keeps only the first error (`health.go:137-142`); a renewal failure first (`health.go:278`) would hide the fence. The event has its own channel; the renewer gets `ErrReplicaStale` only if nothing is latched yet.
9. **§3.2's watcher starts too late.** `installProcLocked` runs after `doWake` returns, while replication starts before the publisher open, which can block on the store. The watcher attaches right after `retainDatabase`.
10. **Residuals, stated in code comments and spec rev 4:** (a) a write that lands between a capture's WAL read and the next sample, when that capture finishes after the sample, then a capture stall and no further writes, is not fenced (rule A); (b) a rolled-back transaction that spilled frames, then idleness, fences spuriously; (c) a wake whose first replica sync cannot reach the store within 30 s and whose WAL has unproven frames is fenced even with no new writes.

## Global Constraints

- Paul's rulings 2026-11-12: US capacity 2 x t4g.medium; pool allowlist `CONSOLE_HA_POOL_ACCOUNTS` (unset/empty = nobody); the create checkbox names the 15-minute bound. Fence ~30 s. Fresh create, no migration. (Only the fence is this plan's.)
- Fallback A (agent manager, 2026-11-12): no root or instance-control change; writers end through the ordinary lease-lost stop.
- Fence values: check every **1 s**; trip when the queue is non-empty and `now - t_oldest > 30 s`; the oldest lost write is at most **32 s** old at the fence line. The 30 s and 1 s are constants with a test seam, not settings.
- Journal lines (not copy-gated): `lease: <path>: a write has waited <age> to reach storage (local <L>, stored <R>); standing down (write fence)`; `activator: <host>: write fence: standing down` (with `wake cancelled` or `stopping` as the case is).
- COPY: nothing user- or operator-facing goes into code or docs until Paul approves it. This plan's one string is `cli.route.replication_ha_refusal`: Task 4 uses `COPY-PENDING:cli.route.replication_ha_refusal host=%s`, tests assert on the constant, Task 6 swaps in the approved text from `/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-g6/copy-review/result.json` (do not commit that directory). No em dashes in copy; curly quotes in user-facing text.
- Tests: targeted only, `go test ./internal/<pkg>/ -run 'TestX|TestY' -count=1`; never `go test ./...`, never `-race` sweeps; CI on amadan runs everything. `internal/activator` and `internal/lease` (its lock fixture is an HTTP server) run with the sandbox OFF and `TMPDIR=$(mktemp -d /tmp/g/<task>.XXXX)`; remove that exact directory afterwards, never a glob in `/tmp/g`, `/tmp`, `$TMPDIR` or `~/.cache`. `GOCACHE` stays at its default. `GOFLAGS=-buildvcs=false` if VCS stamping errors appear.
- Cross-compile any task touching a package linked into the CLI: `GOOS=darwin go build . && GOOS=windows go build .`.
- Mutation checks only on refusal, termination and lifecycle paths, at most ~10 per task, each a targeted `-run`; revert each one.
- Commit subjects under 80 characters, body after a blank line. Implementers never create or remove worktrees, never `git worktree prune`, never `git stash`, never push, never touch amadan.
- Census: `internal/lease`, `internal/activator` and the root package are in the root binary's `go list -deps .`; Task 5 runs `make census-card` / `make census-propose NAME=g6-fence CLAIMS=<file>`. Astra decides.
- Wire shapes additive; no new sqlite columns; no AWS calls (the fence makes no request and adds no S3 cost).
- Do not touch `internal/hafresh/acquire.go` (`DecideAcquire`): branch `ha-unclean-marker-waits` owns it.

## Review Focus

1. **An HA stream instance with no database, or an empty WAL and no writes.** Never fenced. (Task 1 `TestFenceQueueMissingWALIsAState`; Task 2 `TestWriteFenceNoDatabaseNeverTrips`.)
2. **A WAL restarted after a checkpoint (length unchanged, new salts), one write, then idle, store healthy.** Never fenced. (Task 1 `TestWalCovered`; Task 2 `TestWriteFenceCheckpointRestartThenIdle`.)
3. **A store outage shorter than 30 s with writes.** No fence. (Task 1 `TestFenceQueueOutageUnder30s`; Task 2 `TestWriteFenceShortOutageNoTrip`.)
4. **The fence trips while the wake is still opening the files publisher against a dead store.** The wake is cancelled and cleaned up once; nobody starts a second stop. (Task 3 `TestWriteFenceDuringABlockedPublisherOpen`.)
5. **An operator sets `--replication stream` or `""` on an HA route, or `batched` on a non-HA route.** Allowed; only `batched`/`daily` on HA refused, through the real command. (Task 4.)

---

### Task 1: The obligation queue (internal/lease, pure)

Unchanged from rev 2 (round 2 resolved P1-1 here).

**Corrections for this task (read first):**
- A missing WAL is `walState{exists: false}`; only a `stat` error that is not `os.ErrNotExist` sets `statErr`.
- **Initial obligation (plan P1-1):** the first sample is a baseline for change detection, but if its WAL exists with frames (`size > 32`) and `covered()` is false, it appends `{t: now, unknown}`. Missing or frameless WALs append nothing.
- Rule C (`covered`) runs on any run with unknown obligations. Never compare file size alone.
- TXID 0 is a real resolved value; keep `known` separate.

**Files:** Create `internal/lease/fence.go`; test `internal/lease/fence_queue_test.go` (`package lease`).

**Interfaces (produces, used by Task 2):**
- `var ErrReplicaStale = errors.New("lease: a write has waited too long to reach storage (write fence)")` (distinct from `ErrLost`)
- `const fenceTick = time.Second`, `const fenceLimit = 30 * time.Second`, `const walHeaderSize = 32`
- `type walState struct { exists bool; size int64; mod time.Time }`
- `type fenceSample struct { L uint64; lOK bool; R uint64; W walState; statErr error }`
- `type fenceObligation struct { t time.Time; txid uint64; known bool }`
- `type fenceQueue struct { ob []fenceObligation; w walState; haveW bool; l, r uint64 }`
- `func (q *fenceQueue) step(now time.Time, s fenceSample, covered func() (uint64, bool)) (trip bool)`; `oldest() (time.Time, bool)`; `positions() (l, r uint64)`; `anyUnknown() bool`
- `func walCovered(w walState, walHdr, frameAtEnd []byte, h *ltx.Header, l uint64) (txid uint64, ok bool)`

- [ ] **Step 1: Write the failing tests.** Helper `run(q, t0, k, sample, covered)` calls `q.step(t0.Add(k*time.Second), ...)`; every scenario has a baseline at `k=0`; a write is a `W` change.
  - `TestFenceQueueFailingUploadTrips`: baseline `L=R=1`, frameless; `k>=1` W changes, `L=1+k`, `covered` `(L,true)`, `R=1`. False for `k<=31`, true at `k==32`.
  - `TestFenceQueueNoWritesNeverTrips`: `L=R=5`, W constant, `covered` `(5,true)`, 300 runs never true.
  - `TestFenceQueueSlowThenHung` (G6-1.2): baseline `L=R=1`, `covered` `(1,true)` at `k=0` only, false after; `k>=1` W changes, `L=1+k`; `R=1` until `k=29`, then `R=3`. False through `k=32`, true at `k==33`.
  - `TestFenceQueueContinuousWritesCaptureBlocked` (G6-2.1): `L=R=5`, W changes from `k=1`, `covered` false from `k=1`. True first at `k==32`.
  - `TestFenceQueueDelayedCaptureThenHungUpload` (G6-2.1): `L=R=5`; W changes at `k=1` only; `L=6` from `k=29` (`covered` false before, `(6,true)` from 29); `R=5`. True first at `k==32`.
  - `TestFenceQueueSameRunWrite` (Fable F2): `L=R=5`; at `k=1` W changes and `L=6`; `covered` false; `R=6` from `k=2`. True first at `k==32`. Variant `covered` `(6,true)` at `k=1`: never true through `k=120`.
  - `TestFenceQueueFailedStatIsAChange`: `L=R=5`; `statErr` every run from `k=1`; `covered` fails the test if called on a run with `statErr`. True first at `k==32`.
  - `TestFenceQueueMissingWALIsAState`: W `{exists:false}`, `L=R=0`, 120 runs never true. Variant: frameless at baseline, missing from `k=1`, `covered` `(0,true)`: never true.
  - `TestFenceQueueCapturedBeforeFirstSample`: baseline `L=7, R=5`, nothing changes. True first at `k==31`. Variant `R=7` from `k=3`: never true.
  - `TestFenceQueueUncapturedBeforeFirstSample` (plan P1-1): baseline `L=R=0`, WAL `size = 32 + 2*(4096+24)`, `covered` false every run, W never changes. True first at `k==31`. Never true through `k=120` when `covered` is `(0,true)`, the WAL is missing, or `size == 32`.
  - `TestFenceQueueOutageUnder30s`: `L` and W advance every run, `covered` `(L,true)`; `R` frozen for `k=1..20`, then `R=L`. Never true through `k=120`.
  - `TestWalCovered` (table; WAL header salts at bytes 16..23 big-endian, frame header salts at 8..15): WAL missing → `(l,true)`; `size <= 32` → `(l,true)`; frames and `h == nil` → false; WAL salts ≠ `h.WALSalt1/2` → false; `size <= h.WALOffset+h.WALSize` → `(h.MaxTXID,true)`; frame at end with current salts → false; frame at end with other salts → `(h.MaxTXID,true)`; `frameAtEnd` shorter than 24 bytes → no frame → `(h.MaxTXID,true)`.

- [ ] **Step 2: Run to see them fail.** `go test ./internal/lease/ -run 'TestFenceQueue|TestWalCovered' -count=1` → FAIL (undefined).

- [ ] **Step 3: Implement `fence.go`.** `step`, in this order:

```go
func (q *fenceQueue) step(now time.Time, s fenceSample, covered func() (uint64, bool)) bool {
	if s.R > q.r { // a failed sync zeroes Replica.Pos; keep the highest seen
		q.r = s.R
	}
	first := !q.haveW && s.statErr == nil
	changed := s.statErr != nil || (q.haveW && s.W != q.w)
	if s.statErr == nil {
		q.w, q.haveW = s.W, true
	}
	advanced := s.lOK && s.L > q.l
	if advanced { // rule A: obligations from EARLIER runs are in transactions up to L
		for i := range q.ob {
			if !q.ob[i].known {
				q.ob[i].txid, q.ob[i].known = s.L, true
			}
		}
		q.l = s.L
	}
	if changed || (first && s.W.exists && s.W.size > walHeaderSize) { // P1-1: frames at the first look are unproven
		q.ob = append(q.ob, fenceObligation{t: now})
	}
	if s.statErr == nil && q.anyUnknown() { // rule C: the WAL as it is now is all captured
		if txid, ok := covered(); ok {
			for i := range q.ob {
				if !q.ob[i].known {
					q.ob[i].txid, q.ob[i].known = txid, true
				}
			}
		}
	}
	for len(q.ob) > 0 && q.ob[0].known && q.r >= q.ob[0].txid {
		q.ob = q.ob[1:]
	}
	if len(q.ob) == 0 && q.l > q.r { // captured, not yet stored
		q.ob = append(q.ob, fenceObligation{t: now, txid: q.l, known: true})
	}
	return len(q.ob) > 0 && now.Sub(q.ob[0].t) > fenceLimit
}
```

`walCovered` implements the table. Comment residuals (a) and (b) on rules A and C. Each run appends at most one obligation and the goroutine exits at the trip, so the queue stays near 32 entries.

- [ ] **Step 4: Run to see them pass** (same command).
- [ ] **Step 5: Mutation checks** (revert each): drop rule A → `TestFenceQueueSlowThenHung` trips at 32; drop rule C → the covered variant of `TestFenceQueueSameRunWrite` fails; drop the first-sample obligation → `TestFenceQueueUncapturedBeforeFirstSample` fails; `>` to `>=` → `TestFenceQueueFailingUploadTrips` fails at 31; missing WAL as a stat error → `TestFenceQueueMissingWALIsAState` fails.
- [ ] **Step 6: Commit.** `git commit -m "lease: write fence obligation queue (G6 F-C)"`

---

### Task 2: The fence event on the replicator (lease wiring, gate, release)

Rev 2 minus the generation identity (nothing under A needs it).

**Corrections for this task (read first):**
- **The event is independent of the renewer (plan P1-2).** At the trip, once: close `r.fenced`, close the gate, and latch `ErrReplicaStale` on the renewer only when `rn.err == nil && !rn.stopped`. The trip fires even when renewal already failed, and it is what unblocks a `finalize` stuck behind `syncMu`.
- Do not write `Replica.MonitorEnabled` or call `Replica.Stop` (Spec corrections 4).
- `Done()` closes at the **end** of `finalize` (and in non-HA `Close`/`Abandon`), never at its start.
- `finalize` never joins the fence goroutine; the goroutine holds none of `rn.mu`, `finMu`, `syncMu` while waiting.
- Arm only in `Held.Replicate` when `h.ha && syncInterval == 0`. Install the gate on `db.Replica.Client` after `newStore`, before `store.Open`. Keep `newStore`'s signature.
- **Coverage reader (plan P2-7):** decide from the sample's `stat` first. WAL missing or `size <= 32`: answer without any read. No L0 LTX file (`MaxLTX` gives `min == 0`): `h = nil`, not an error. `io.EOF`/`io.ErrUnexpectedEOF` at the trailing frame: no frame (pass the short slice). Any other read or open error, or a WAL header shorter than 32 bytes, answers `(0, false)`.
- `release.go` is also edited by branch `ha-unclean-marker-waits` (the comment above `finalize`). Keep this task's `finalize` edits to two lines.
- No lease test asserts that the next acquire takes the unclean marker at once.

**Files:** Create `internal/lease/fencerun.go`, `internal/lease/fencegate.go`; modify `internal/lease/lease.go` (`Replicator` fields, `Replicate`, `Close`, `Abandon`, `Done`, `Fenced`, `FenceArmed`), `internal/lease/release.go` (`finalize`), `internal/lease/export_test.go`; tests `internal/lease/fence_test.go` (`package lease_test`), `internal/lease/fencegate_test.go`, `internal/lease/fencerun_test.go` (`package lease`).

**Interfaces:**
- Consumes: Task 1.
- Produces (used by Task 3): `func (r *Replicator) Done() <-chan struct{}`; `func (r *Replicator) Fenced() <-chan struct{}` (closed once, at the event; never for an unarmed replicator); `func (r *Replicator) FenceArmed() bool`; `lease.ErrReplicaStale` on `r.Err()` when nothing else was latched first.
- Internal: `type fenceGate` (`newFenceGate`, `close`); `withFinalization(ctx)`, `finalizing(ctx)`; `func (r *Replicator) runFence(walPath string, ticks <-chan time.Time, stop func(), sampled chan<- bool)`; `func readCoverage(walPath string, w walState, l uint64, header func() (*ltx.Header, error)) (uint64, bool)`; `func (r *Replicator) tripFence(q *fenceQueue, now time.Time)`.
- Seams (`export_test.go`): `SetFenceTicksForTest(ticks <-chan time.Time, sampled chan<- bool) (restore func())` (the tick value is `now`; after each sample the goroutine sends whether it tripped); `CaptureForTest(r) error` (`r.db.Sync`); `CheckpointForTest(r, mode) error` (`r.db.Checkpoint`).

- [ ] **Step 1: Write the failing tests.** Helper `fencedReplicator(t, fx, client)`: `haHeld`, `SetReplicaClientForTest`, `SetMonitorInterval(time.Hour)`, unbuffered `ticks`/`sampled`, `Replicate(ctx, tempDB(t), 0)`; `step(k)` sends `t0+k s` and returns the `sampled` answer; no step after a trip. Clients: `lsfile` (healthy), `failingReplica` (errors while `down`), `hangingReplica` (an untagged `WriteLTXFile` signals `entered` and blocks until its context ends; every call errors while `down`; records `"replica write"`).
  - `TestWriteFenceArmedOnlyForHAStream`: HA+0 true; HA+5m, HA+24h false; legacy `AcquireTTL`+0 false.
  - `TestWriteFenceTripsWithFailingUploads`: `failingReplica` down; `step(0)`; each `k>=1` `addRows(1)`, `CaptureForTest`, `step(k)`. False through 31, true at 32. `r.Fenced()` closed; `errors.Is(r.Err(), lease.ErrReplicaStale)`, not `ErrLost`; 2 s later unchanged.
  - `TestWriteFenceFiresAfterAnEarlierLoss` (plan P1-2): `hangingReplica`; writes and a capture; wait for `entered`; latch `ErrLost` first (`haHeldTTL` with a short TTL whose renewal the fixture fails, `fx.FailNth` on the lock PUT; wait for `r.Lost()`); start `r.ReleaseMarker(5 s budget)` and see it blocked after the final-sync hook fires; drive steps to the trip. `r.Fenced()` closes, `errors.Is(r.Err(), lease.ErrLost)` (first error kept), the hung call is cancelled, `ReleaseMarker` returns within 8 s with the marker unclean or owed.
  - `TestWriteFenceIdleNeverTrips`: healthy, no writes, 120 steps false.
  - `TestWriteFenceNoDatabaseNeverTrips`: no database file, 60 steps false. Variant: database in WAL mode, frameless WAL, no writes: 60 steps false.
  - `TestWriteFenceUncapturedAtFirstLook` (plan P1-1, real files): `failingReplica` down; `addRows(3)` before the first sample, no capture; true first at 31.
  - `TestWriteFenceCheckpointRestartThenIdle`: healthy; `addRows(50)`, `r.SyncAndWait`, `CheckpointForTest(r, litestream.CheckpointModeRestart)`; in one step interval `addRows(1)`, `CaptureForTest`, `r.SyncAndWait`; the WAL header salts changed while the file did not shrink (if the case is not reached, report it, do not weaken it); 60 further steps false.
  - `TestWriteFenceShortOutageNoTrip`: down for steps 1-20 with writes and captures; up from 21 with `r.SyncAndWait` each step; through 80 false.
  - `TestWriteFenceUnblocksAReleaseAlreadyWaiting` (G6-1.3, G6-2.3): `hangingReplica`; `addRows(5)`, `CaptureForTest`; wait for `entered`; `step(0)`; the final-sync hook signals; `fx.FailNextMatching("PUT", 503, isMarkerBody)`; set `down`; `ReleaseMarker(5 s budget, Clean: true)` blocked after 200 ms; steps 1 to 31 (trip at 31). It returns within 8 s with `*lease.ObligationError`; one pending obligation; `Done()` closed; no `"replica write"` after the marker attempt; the finalization's own sync reached the client once. Clear `down`; `RetryPending` nil; `Release.Clean == false`, `Release.TXID` the finalization's.
  - `TestWriteFenceEndsWithTheReplicator`: `r.Close`; `Done()` closed; a further tick is not received within 500 ms; `Fenced()` still open.
  - `TestFenceGateRefusesAndCancels` (`package lease`): untagged calls in flight are cancelled at `close` and refused after it with `ErrReplicaStale` without reaching the inner client; tagged calls pass; a reader from `OpenLTXFile` and an iterator from `LTXFiles` release their registration on `Close`.
  - `TestReadCoverage` (`package lease`, real files, `header` supplied by the test): WAL missing → `(l,true)`, `header` not called; WAL of 0 and of 32 bytes → `(l,true)`, `header` not called; frames and `header` nil → false; frames past the captured end with the current salts → false; stale-salt frame at the end → `(MaxTXID,true)`; file ending exactly at the captured end → `(MaxTXID,true)`; `header` error → false; WAL truncated to 10 bytes after the `stat` → false.

- [ ] **Step 2: Run to see them fail.** Sandbox off: `TMPDIR=$(mktemp -d /tmp/g/fence2.XXXX) go test ./internal/lease/ -run 'TestWriteFence|TestFenceGate|TestReadCoverage' -count=1` → FAIL.

- [ ] **Step 3: Implement.**
  - `fencegate.go`: every `ReplicaClient` method admits through the gate: a finalizing context passes; after `close`, `ErrReplicaStale`; otherwise a child context cancelled by `context.AfterFunc` on the gate, released when the call returns (or on `Close` of a returned reader or iterator). `Type`, `SetLogger` pass through.
  - `lease.go`: `Replicator` gains `gate *fenceGate`, `done`, `fenced chan struct{}`, `doneOnce`, `fenceOnce sync.Once`. `Replicate` builds `done` for every replicator; when armed, wraps the client before `store.Open` and starts `runFence(db.WALPath(), ...)`. `Close` and non-HA `Abandon` call `closeDone()` after `store.Close`.
  - `release.go` `finalize`: first line `ctx = withFinalization(ctx)`; after taking `finMu`, `defer r.closeDone()`.
  - `fencerun.go`: `runFence` loops on ticks and `r.done`; each tick samples (`r.db.Pos()`, `r.db.Replica.Pos()`, `os.Stat`), calls `q.step(tick, s, func() (uint64, bool) { return readCoverage(walPath, s.W, s.L, r.newestL0Header) })`, sends on `sampled` if set, and on a trip calls `tripFence` and returns. `tripFence`, under `r.fenceOnce`: close `r.fenced`, `r.gate.close()`, latch on the renewer as above, log the journal line. Comment residual (c).

- [ ] **Step 4: Run to see them pass**, then the neighbours: `go test ./internal/lease/ -run 'TestWriteFence|TestFenceGate|TestReadCoverage|TestFenceQueue|TestWalCovered|TestNoReplicaWriteAfterTheMarker|TestStreamCaptureOneSecond|TestHARelease|TestCleanReleaseMarker|TestEveryFailedHAReleaseIsPersisted|TestFailedMarkerIsAnObligation' -count=1` → PASS. Remove the TMPDIR.
- [ ] **Step 5: Cross-compile.**
- [ ] **Step 6: Mutation checks** (revert each): gate the event on `rn.err == nil` → `TestWriteFenceFiresAfterAnEarlierLoss` fails; skip `gate.close()` → `TestWriteFenceUnblocksAReleaseAlreadyWaiting` hangs; close `done` at the start of `finalize` → same test fails; drop the finalization tag → "reached the client once" fails; arm for batched → `TestWriteFenceArmedOnlyForHAStream` fails; EOF at the frame read as `(0,false)` → `TestReadCoverage` fails.
- [ ] **Step 7: Commit.** `git commit -m "lease: arm the write fence on HA stream replicators"` (body: G6-1.3, G6-2.3, F6, plan P1-1, P1-2, P2-7).

---

### Task 3: The activator stands down on the event (internal/activator)

**Corrections for this task (read first):**
- **No kill, no root call.** The watcher only marks, refuses and starts the existing stop; the stop's own steps end the processes (see "How the ordinary stop ends the writers"). Do not add a `KillHost`, a `Control` method or any instancectl change.
- Stop with `StopLeaseLost`, never `StopFenced`. Begin a stop only from `actAwake`.
- **Attach at replicator start (plan P1-5):** right after `retainDatabase` returns a replicator in `doWake` (`activator.go:3389-3393`), before the publisher open. A waking entry is not stopped by the watcher: it sets `e.writeFenced` and calls `e.wakeCancel()`; `doWake` fails and `cleanupFailedWake` stays the one stop owner. `installProcLocked` attaches idempotently for replicas installed on other paths.
- **Wait on `Fenced()` (plan P1-2)**, not on `Lost()` plus an error test, so it acts when the lease was already lost.
- **Fast path:** `servingError` (`stateless.go:258`) answers `lease.ErrReplicaStale` when `e.writeFenced` is set, before reading `e.rep`; `ownedLocked` (`swapadmit.go:88-102`) answers `errSwapLeaseLost` for it right after the identity case, so waking callers refuse spawns too.

**Files:** Create `internal/activator/writefence.go`, `internal/activator/writefence_test.go`; modify `internal/activator/activator.go` (`actEntry` gains `writeFenced bool`, `fenceRep Rep`; `Service` gains `fenceWatchers sync.WaitGroup`; `doWake` attaches after `retainDatabase`; `installProcLocked` attaches idempotently), `internal/activator/stateless.go` (`servingError`), `internal/activator/swapadmit.go` (`ownedLocked`).

**Interfaces:**
- Consumes: Task 2 `Done`, `Fenced`, `FenceArmed`, `ErrReplicaStale`.
- Produces:
  - `type writeFenceRep interface { Fenced() <-chan struct{}; Done() <-chan struct{}; FenceArmed() bool }`; `var _ writeFenceRep = (*lease.Replicator)(nil)`
  - `func (a *Service) watchWriteFenceLocked(e *actEntry, rep Rep)`: requires `rep.(writeFenceRep)` armed and an HA replica; returns if `e.fenceRep == rep`; sets `e.fenceRep = rep`, `a.fenceWatchers.Add(1)`, `go a.watchWriteFence(e, rep, w)`.
  - `func (a *Service) watchWriteFence(e *actEntry, rep Rep, w writeFenceRep)`: select `w.Done()` (return) or `w.Fenced()`. Under `a.mu`: if `a.entries[e.host] != e || e.fenceRep != rep`, return; `e.writeFenced = true`; `actAwake` → `a.beginStopLocked(e, StopLeaseLost)`; waking (the wake has not installed this entry yet and `e.wakeCancel != nil`) → `e.wakeCancel()`; stopping → nothing. Log the journal line with the case.

- [ ] **Step 1: Write the failing tests.** Fixture: `haServiceEntry` (`harelease_test.go:221`) with a `fenceTestRep` that embeds the entry's `Rep` and `haRep` (as `lossTestRep` does, `haleaseloss_test.go:21-42`) and adds test-controlled `fenced`, `done` channels, an `Err` the test sets and `FenceArmed() == true`; swap it in under `a.mu` and call `watchWriteFenceLocked(e, rep)`. "Trip" = close `fenced`.
  - `TestWriteFenceAnswersLikeALostLease`: trip with `Err` still nil (the renewer had latched nothing yet in this fake) → `assertLostResponse(t, s)` (503, `Retry-After: 10`, `X-Carlos-Holder: none`, no proxy, within 1 s), by the `writeFenced` fast path.
  - `TestWriteFenceActsAfterAnEarlierLoss` (plan P1-2): `Err` is `lease.ErrLost` and the entry already stopping on it; trip → `e.writeFenced` set, no second stop, `stopWhy` still `StopLeaseLost`.
  - `TestWriteFenceRequestAndWatcherStopOnce` (G6-1.4): trip and a request concurrently: exactly one stop (count `beginStopLocked` through the fake rep's `ReleaseMarker`/`Finish` calls == 1), one marker write to the lock.
  - `TestWriteFenceDuringABlockedStop` (G6-2.3), subtests `start-done`, `op-join`, `process-drain`: an ordinary `StopIdle` stop blocked in each wait (`a.joinWaiting` reports `"sidecar start"`; an operation member left running for `joinOps`; a process whose stop blocks until released). Trip: no second stop begins, `stopWhy` stays `StopIdle`, admission answers 503 at once; release the wait: the stop completes within 10 s and releases once.
  - `TestWriteFenceDuringABlockedPublisherOpen` (plan P1-5, Review Focus 4): a wake whose `FilesStore` GET blocks until its context ends (wrap the fixture's store); a `retainDatabase` test seam returns the `fenceTestRep`; while the GET is blocked, trip. The GET returns on the cancelled context, the wake fails, `cleanupFailedWake` runs once, `beginStopLocked` never ran, the entry ends asleep, the lock holds an unclean marker.
  - `TestWriteFenceWatcherEndsOnCleanHibernation`: `stopForTest(e)` (`StopIdle`); the fake's `Finish` closes `done`; `fenceWatchers.Wait()` returns within 5 s; one stop.
  - `TestWriteFenceRefusesSpawnsWhileWaking`: with `e.writeFenced`, `a.ownedLocked(e, true)` is `errSwapLeaseLost`.
  - `TestWriteFenceAttachesOnce`: `installProcLocked` after the `doWake` attach starts no second watcher (`fenceWatchers` count 1).

- [ ] **Step 2: Run to see them fail.** Sandbox off: `TMPDIR=$(mktemp -d /tmp/g/fence3.XXXX) go test ./internal/activator/ -run 'TestWriteFence' -count=1` → FAIL.
- [ ] **Step 3: Implement** `writefence.go` and the edits listed.
- [ ] **Step 4: Run to see them pass**, plus `go test ./internal/activator/ -run 'TestHALost|TestHARelease|TestRestoreHA|TestHAWake|TestDrain|TestStreamCapture|TestHAFiles' -count=1` → PASS. Remove the TMPDIR.
- [ ] **Step 5: Cross-compile.**
- [ ] **Step 6: Mutation checks** (revert each): wait on `Lost()` and test the error → `TestWriteFenceActsAfterAnEarlierLoss` and `TestWriteFenceAnswersLikeALostLease` fail; attach only in `installProcLocked` → `TestWriteFenceDuringABlockedPublisherOpen` fails; `beginStopLocked` on a waking entry → same test fails (two owners); drop the `actAwake` guard → `TestWriteFenceRequestAndWatcherStopOnce` fails; drop the `servingError` fast path → `TestWriteFenceAnswersLikeALostLease` fails; ignore `Done()` → `TestWriteFenceWatcherEndsOnCleanHibernation` fails.
- [ ] **Step 7: Commit.** `git commit -m "activator: stand down on the write fence from replicator start"` (body: plan P1-2, P1-5, G6-1.4, G6-2.3; fallback A).

---

### Task 4: The replication rail on HA routes (cli.go)

Unchanged from rev 2 (round 2 resolved P2-8).

**Corrections for this task (read first):**
- Keep `replicationRail`'s signature; add a separate rail.
- **The command must be proven to call it (plan P2-8):** a subprocess test on an HA route in `TestRouteReplicationSetsAndClearsTheRung`'s shape (`route_replication_test.go:116`: `buildCarlos`, `carlosTestEnv`, `cmd.Dir` scratch).
- Existing HA routes with another class keep it; only setting `batched`/`daily` is refused.

**Files:** Modify `cli.go` (`runRouteReplication` calls the new rail right after `replicationRail`, before the "already" check); test `route_replication_test.go`.

**Interfaces (produces):** `const routeReplicationHARefusalFmt = "COPY-PENDING:cli.route.replication_ha_refusal host=%s"`; `func replicationHARail(rt registry.Route, class string) error`.

- [ ] **Step 1: Write the failing tests.**
  - `TestReplicationHARail`: HA + `batched`/`daily` → error text `fmt.Sprintf(routeReplicationHARefusalFmt, host)`; HA + `""`/`stream` → nil; non-HA, all four → nil.
  - `TestRouteReplicationRefusedOnAnHARoute` (subprocess): `carlos add -registry ... -hibernate <host>`; `registry.Open(regPath)` + `SetHA(host)`; `route -replication batched` exits non-zero, output contains the formatted constant, the column stays `""`; the same for `daily`; `-replication stream` exits 0 and the column reads `stream`. If another door refuses the HA row's write first, report it; do not drop the test.
- [ ] **Step 2: Run to see them fail.** `go test . -run 'TestReplicationHARail|TestRouteReplicationRefusedOnAnHARoute' -count=1`.
- [ ] **Step 3: Implement** the rail and the call.
- [ ] **Step 4: Run to see them pass**, with `TestRouteReplication|TestReplicationRail|TestRootfsReplication`.
- [ ] **Step 5: Cross-compile.**
- [ ] **Step 6: Mutation checks:** drop the `rt.HA` condition → non-HA rows fail; remove the call from `runRouteReplication` → `TestRouteReplicationRefusedOnAnHARoute` fails.
- [ ] **Step 7: Commit.** `git commit -m "route: refuse batched and daily replication on HA routes (G6)"`

---

### Task 5: Spec rev 4 (fallback A), RHA §5.5 and the census card

**Corrections for this task (read first):**
- Branch `ha-unclean-marker-waits` also edits the region HA spec. Change only §5.5 there.
- Use the figures in "How the ordinary stop ends the writers" with their citations; do not round them into a promise the code does not keep.
- Re-run `census-propose` with the same NAME if a later commit touches a census file (Task 6 will).

**Files:** Modify `docs/superpowers/specs/2026-11-11-g6-write-fence-design.md`, `docs/superpowers/specs/2026-10-26-region-ha-without-claims-design.md` (§5.5); create (generated) `internal/provision/testdata/plan14-root-reads-g6-fence.tsv`, its chain line, `docs/superpowers/notes/census-proposal-g6-fence.md`.

- [ ] **Step 1: Rev 4 note** at the top of the fence spec, dated 2026-11-12: spec rounds 1-2 and the recurring families; plan round 1 and ruling B; plan round 2's finding that a frozen slice can stall PID 1 without bound (instance control dying with the slice frozen, unfence dropping the reaper, absent slice or missing freezer giving no barrier); fallback A per the agent manager's pre-agreed rule.

- [ ] **Step 2: Rewrite §3.1's trip paragraph** for the event, the gate and the coverage reader (Spec corrections 4 to 8, residuals 10). **Rewrite §3.2** for A: the watcher attaches at replicator start; on the event it sets the fast path, cancels a waking entry or begins the ordinary `StopLeaseLost` stop; no root kill; the stop's steps and figures. **Rewrite §4's table rows** "Box loses the store, with writes arriving" and "Store outage longer than 30 s": new requests get 503 from the fence line; lost acknowledged writes are those committed from 32 s before the fence line until the requests in flight at the line finish, no later than the ordinary stop ends the processes, 30 s after the fence line in the common case and 110 s at the worst bounded case (a sidecar start and a swap in flight); unacknowledged background writes in that window are discarded at the unclean restore.

- [ ] **Step 3: §5 tests and exit test.** Replace the activator kill tests with Task 3's list. Drill 4 pass criteria change: `K` is the fence line to every main process of the fixture dead, through the ordinary stop; pass when `K` is **under 35 s** (the common-case stop bound of 30 s, plus 5 s margin; the drill keeps swaps and sidecar starts out of the window, and records any it finds, judged then against 110 s + 5 s). The lost-acknowledged-write limit stays **at most 36**: acknowledged writes come only from requests admitted before the fence line, so about 32 s of writes at the fixture's one a second plus the requests in flight at the line (two entries, so up to 2), plus 2 margin. All acknowledged and lost writes were committed between 32 s before the fence line and the writers-dead line. The rest of the exit test stays.

- [ ] **Step 4: RHA §5.5.** Add exactly: "On an HA box, a stream instance whose replication has fallen more than 30 seconds behind its local writes refuses new requests at once and stops through its ordinary stop, releasing unclean. A storage outage then loses the writes acknowledged in about the last 32 seconds before that, plus those of requests already running; the stop ends its processes within 30 seconds, or within two minutes when a deploy or a sidecar start is under way. An instance with nothing unsynced is not affected."

- [ ] **Step 5: Census card.** `make census-card`; write `$TMPDIR/g6-fence-claims.tsv` (`<file>:<unit><TAB><claim>`) matched to the card's unit names. Scope: `internal/lease` and `internal/activator` units (agent-side code compiled into the root binary; no root read added; the fence reads the instance's own `-wal` and litestream's local LTX files, as litestream already does) and `cli.go` `runRouteReplication` (adds a refusal only). `make census-propose NAME=g6-fence CLAIMS=$TMPDIR/g6-fence-claims.tsv`; `go test ./internal/provision/ -run 'TestPlan14RootReadCensus|TestCensusScopeIsTheRootBinary' -count=1` → PASS. Delete the claims file.

- [ ] **Step 6: Commit.** `git commit -m "G6 fence: spec rev 4 (fallback A), RHA 5.5, census card"`

---

### Task 6: Wire the approved copy (waits on Paul's review)

Unchanged.

**Corrections for this task (read first):**
- Start only when `result.json` exists at `/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-g6/copy-review/result.json` with an approved entry for `cli.route.replication_ha_refusal`. Read it; never copy from the spec or `strings.json`.
- The approved text keeps exactly one `%s`. If not, stop and report.
- Touch no other G6 copy id and no shared copy record.

**Files:** Modify `cli.go`; create `approved_g6_fence_copy_test.go`; regenerate the census overlay and card.

- [ ] **Step 1: Failing tests.** `TestG6FenceRefusalCopyIsApproved` (the constant equals the approved text, pinned literally; one `%s`; no `COPY-PENDING`, no em dash); `TestG6FenceNoPendingCopy` (no non-test root-package `.go` file contains `COPY-PENDING:cli.route.replication_ha_refusal`).
- [ ] **Step 2: Run to see them fail.** `go test . -run 'TestG6Fence' -count=1`.
- [ ] **Step 3: Set the constant.**
- [ ] **Step 4: Run to see them pass**, with Task 4's tests.
- [ ] **Step 5: Re-propose the census** (same NAME and claims) and run the two census tests.
- [ ] **Step 6: Commit.** `git commit -m "route: approved copy for the HA replication refusal"`

---

## After merge (not plan tasks)

**Dev drill 4 rerun (the exit test; needs a #421 window and 8a3d302's GO).** `~/.cache/region-ha-next/G2-CARD.md` drill 4, the fault harness with its 35-minute expiry timer, on the dev IE group, pool `hapair`, fixture `g2-stream` written about once a second through both entries, with no deploy or sidecar start in the window:
1. Cut outbound 443 on the holder for 10 minutes.
2. **Pass:** the fence line appears between t0+30 s and t0+35 s; from it every request started after it gets 503 with `Retry-After: 10`, with no hangs; acknowledged and lost writes (probe acks against `/ranges`) were all committed between 32 s before the fence line and the writers-dead line, and number at most 36 (was 131); `K` (fence line to every main process dead, through the ordinary stop: systemd's `Main process exited` lines) is under 35 s; after the fault ends the unclean marker lands and the fixture serves again within the bound of RHA §9.8 (read with the wait below); no other box takes the lease before the marker or a terminate; the F-A, F-B and F-D rows of the rerun still pass.
3. Two controls in the same window: a 20 s cut with writes (no fence, 0 lost) and a 2-minute cut with the fixture idle (no fence).

**Flagship check (§3.3).** On a member, `carlos routes` shows the class of every pool `ha` route; expect none `batched` or `daily`.

**With branch `ha-unclean-marker-waits`.** A fence always ends in an unclean marker (`finishErr` carries the renewer's error, `release.go:254`; the gate makes the final sync fail while the store is down). At the event the renewer stops renewing if it latches (`health.go:193-214`), so the lock keeps its last renewal's expiry: about 9.4 to 15 minutes after the fence line. Today any marker is taken at once (`hafresh/acquire.go:87-89`). Once that branch lands, recovery after a fence is the later of the store's return (the owed marker lands) and that expiry, or 15 minutes after the marker lands if its rule counts from the marker's write. Requests get 503 with `Retry-After: 10` throughout. §4's "comes back without a terminate" still holds, later. Shared files: `internal/lease/release.go` (two lines in `finalize` here; the comment above it there) and the region HA spec (§5.5 here; takeover time there). No test here asserts an immediate take of an unclean marker.

**Rollout.** Rides the next release (dev first, then flagship). Agent-side only; no root or unit change.
