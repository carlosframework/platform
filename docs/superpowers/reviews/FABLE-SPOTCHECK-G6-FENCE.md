**Verdict up front: READY AFTER FIXES** — one P1 (start race), four P2 text/mechanism fixes, two P3. The `Replica.Stop(true)` mechanism and the slice kill are sound against the code. I did not trace every activator start path; finding 1's missing-role list rests on the role list and the stop's `startDone` wait.

**1. P1 — §3.2 step 3: an activator-side `e.fenced` flag cannot stop a start already in flight, and the list misses roles**
- Evidence: the slice holds roles `run`, `gvisor-run`, `seed`, `sidecar`, `cmd`, `worker`, `tty` (`internal/instancectl/names.go:33-48`, `gen.go:65-69`). The spec names only respawn, sidecar, generation and swap (spec `:149-151`).
- Spawns run outside `a.mu` (root RPC, then `systemctl start`), so one that passed the check before the latch can land after the slice is proven empty.
- The unchanged stop then waits for it (`activator.go:4852-4853`) and stops it gracefully on the 20 s budget (`carlos-instance-gen@.service:43-44`). That writer runs well past `K`.
- Fix: make the kill a root-side fence. The instance-control kill operation marks the host refused under the same lock `/start` takes, every role's start checks it, and it clears at the next acquire. Keep `e.fenced` as the fast path, list all seven roles, and add a test where a start is sent before the latch and lands after the kill.

**2. P2 — §3.1 obligation queue: a same-run "W changed and L advanced" can clear a commit early**
- Evidence: spec `:79-82` assigns `txid = L` to obligations appended in the same run. A write that lands after the capture but before the sample gets a TXID that does not contain it, and is removed when `R ≥ L`.
- It is re-added only by the next capture, via the empty-queue rule with `t = now`, or by the next write. If capture then stalls (`db.go:2696-2715` backoff) with no further writes, the commit's age is lost. This is the G6-2.1 family in a narrow window.
- Fix: assign a TXID only from an `L` advance seen in a strictly later run. To avoid a false trip when idle, resolve same-run obligations by WAL offset from the newest L0 header (`DB.Pos` already opens that file, `db.go:574-587`). Otherwise state the residual in the text. Add a witness for a write between capture and sample followed by a capture stall.

**3. P2 — §3.1/§4/§5: the bound is 32 s plus K, not 31 s**
- Evidence: `t` is stamped up to 1 s after the write (spec `:88-89`), and the trip needs `now − t > 30` on a 1 s tick, so it fires up to 31 s after `t`. A write at 0.01 s is sampled at 1.0 s and trips at 32.0 s.
- The exit test's "committed between 31 s before the fence line" (spec `:252`) can fail on a correct build.
- Fix: say 32 s in §3.1, §4 and the exit test, or trip at `≥ 29 s`.

**4. P2 — §3.2 `K`: the "slice empty" return includes `ExecStopPost`, and the fake-backed `K < 2 s` test proves nothing**
- Evidence: every unit in the slice runs `ExecStopPost=carlos instance-exit …` after the kill, in the same cgroup (`carlos-instance-gen@.service:38`, and the rootfs units likewise). The slice is populated again until those finish.
- Real `K` is `a.mu` wait, plus the root RPC, plus systemd, plus `ExecStopPost`. Only the drill measures it.
- Units are `Restart=no` (`:42`), so systemd does not respawn them; that part of the design holds.
- Fix: define `K` as latch to main processes dead (writers gone) and report slice-empty separately. Drop the unit-test bound or call it a wiring test. Treat a drill `K` over 2 s as a fail.

**5. P2 — §3.1: "uploads after the latch can only come from that bounded final attempt" is false, though nothing follows the marker**
- Evidence: `Replica.Stop` stops only the replica monitor (`replica.go:118-130`). The store's compaction and snapshot monitors keep uploading until `store.Close` (`internal/lease/lease.go:459-461`, `release.go:252`).
- `DB.Close` makes a second replica attempt through `syncReplicaWithRetry` (`db.go:786-790`).
- All of it is inside `finalize`, so the invariant holds.
- Fix: reword to "every upload after the latch runs inside the one finalization, before the marker", and name the three sources.

**6. P3 — §3.1: a late `DB.init` can restart the monitor after the fence stopped it**
- Evidence: `init` calls `Replica.Start(db.ctx)` (`db.go:1077`), and it can first succeed inside finalize's `SyncAndWait`. The restarted monitor can take `syncMu` on `db.ctx` and hang again.
- Fix: set `Replica.MonitorEnabled = false` at the latch before `Stop`; `Start` then returns without starting anything (`replica.go:96-98`).

**7. P3 — §3.1: no deadlock found in the stop path; record why**
- `Stop(true)` only cancels and joins: `r.f` is never assigned in v0.5.14 (the only reference is `replica.go:124-125`), so the hard flag closes nothing.
- The monitor exits on context at every wait and passes it to `Sync` (`replica.go:340-378`).
- The fence goroutine holds none of `rn.mu`, `finMu` or `syncMu` while waiting. `DB.Close` calling `Stop(true)` again is harmless (`db.go:791`).
- `DB.Pos` takes only its own cache lock (`db.go:559-561`), so a hung capture cannot block the check.
- One finalization owner holds (`release.go:225-231`).
- Fix: none to the mechanism. Add a line that the fence goroutine must be joined outside `finMu`, or not joined by `finalize` at all.

READY AFTER FIXES
