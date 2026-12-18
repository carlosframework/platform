# Drain before reassigning a hostname (#1985)

Paul selected option 1 on 2026-12-18. Round 1 of the new budget
found no P1. Round 2 addresses the requested fixes.
The prior three rounds established that retirement can leave units running,
that root's start checks come after config delivery, and that systemd
cannot see a launch still inside instance-control.

**Invariant.** A fresh instance or sidecar row must wait until the previous
owner's launches have drained and its units have stopped, with admission
closed through the insert.

## Where the check belongs

With claims off, `claimRetire` deletes a row without a stop. A reload that
misses the gap keeps the hostname. `RetireExcept` skips standalone workers.
After the next mint, `passLegs.run` → `newConfigFirst` can write the new
bundle into the old unit's mounted directory before bounce
(`internal/host/changeindex.go:484–507`, `internal/appconfig/syncexec.go:1346–1368,1575–1576`).
Run and sidecar also share an executable source. A revoke can take
`restartRunning` through the JIT gate and rebind a repointed build.

A systemd snapshot alone misses a generation paused before submission
(`internal/instancectl/gen.go:519–533`) or a detached seed retry after
the agent disconnected (`server.go:1335–1355`). A seed stop can return
during that interval. The legacy stop fence covers only original run.
The startup sweep already counts in-flight handlers separately.

## One attempt

1. On instance-running boxes, guard the claims-off fresh write in
   `claimInstall` for both families, including held and seeded mints.
   Check the row is still absent. Take the activator's owned fence and
   recheck absence before requesting a stop, including for workers.
   Defer while the activator still holds work. Existing rows, same-owner
   replica replacements, dry runs and claims-on reconciliation keep
   their paths.
2. Open one peer-checked `POST /mint-barrier` for the validated host.
   Root derives its instance ID. Under the starts tracker lock, refuse
   a busy ID (`reason=starting`) or close admission until disconnect.
   Root ends the hold after 30 seconds even if the agent stalls, so
   a single request cannot block revokes indefinitely. Count
   `/start`, `/seed`, `/cmd` and `/tty` through handler return and
   egress restarts through submission and return. A paused revoke keeps
   the mint out. A revoke meeting the barrier stays due. No lock needed
   by a worker stop is held across the request.
3. Return a fixed 409 for a fenced start. Advance the accepted-connection
   watermark on release so even a delayed handler from before or during
   the barrier is refused. Treat the response as a retryable refusal
   before submission, skipping uncertain-start cleanup and generation
   kills. Other instances remain independent.
4. Only after root answers clear, the agent reads jobs then loaded units
   with the existing unprivileged systemd command wrapper. Match the
   escaped ID with `ParseUnitName` across the sweep's templates, including
   run zero, all generations, co-spawned sidecars, seed, cmd, tty, gVisor,
   rootfs and named workers. HA binary workers use run. The activator
   drains flat workers. A job, busy unit or unreadable state defers the
   write. Request stops for remaining units through existing verbs.
   Always check again next pass. Log
   `host_mint_deferred host=<h> unit=<u> reason=<r>` with fixed reasons.
5. Insert only if absent. `reconcileSerializedAuth` serializes both record
   families, but independent writers such as `carlos add` can win the
   race. Preserve their row. Bound the remote insert to ten seconds
   including queueing. Release the barrier and owned fence on every exit.
   If a reply is lost, the next pass reads the registry again because
   the insert may have committed. Without the row, successor config delivery
   and adoption cannot select it. Once the predecessor is gone, a late
   `try-restart` cannot revive it onto a moved live link.

## Operations

Each guarded mint costs one controller round trip and two systemd
listings under `reconcileMu`. If the startup sweep fails, the agent holds
fresh hosts back because old units may still be running. The recurring
`UNSWEPT` warning continues until an agent restart and a clean sweep.

An older agent behaves as today. An old controller returns an unknown
verb and the upgraded agent defers and retries. A controller-only
rollback after a bad artifact stalls fresh mints on that box until the
agent and controller match again. No fleet-wide hold is needed.

## Witnesses

Exercise parked generation submission, a disconnected seed retry, late
connections, a paused revoke and a 409 through the real request handlers.
Use the reconcile and config fixtures with an active sidecar, queued job,
read failure, competing insert, old controller and same-owner replacement.
Check the directory and row before and after the stop. The root binary
changes require a census proposal and independent branch and census review.
