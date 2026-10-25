# Rootfs apps, Plan 3: Lifecycle Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A rootfs instance record mints a rootfs row with its hibernation fixed; the box runs it always-on (started at boot, restarted after a crash or an adoption, never idle-slept) or hibernating, with every rootfs process given the web environment; declared workers run beside `web`; the `release` process runs from the new image at each deploy and gates the switch; `carlos run` works on rootfs rows and gains `--version`; moves refuse rootfs rows.

**Architecture:** One immutable column, `routes.runtime` (Plan 2 Task 2), decides everything on the box. `registry.Route.ActivatorOwned()` replaces every `Kind == "instance" && Hibernate` test, so a non-hibernating rootfs row is the activator's, nested, lease-held and activator-replicated. A 2-second rootfs tick inside the activator's sweeper goroutine starts resident rows (four at a time, per-host backoff), notices crashes and supervises workers. Workers are `RoleWorker` units started after `web` is healthy and stopped first. The `release` process runs in the rootfs cmd unit from the new image, in three places: the overlap swap before the successor spawns, the pinned wake of a hold, and a wake onto a build the row has not served. A failure is the build's failure (`SwapFailed`), so the incumbent keeps serving. Every release runs gated on ownership and supervised by the lease it runs under; losing that lease stops it and proves it gone before the lease's safety deadline, and is never the build's failure.

**Tech Stack:** Go 1.26; `internal/registry`, `internal/provision`, `internal/activator` (state machine, `ExecBackend`, cmd unit), `internal/rollout`, `internal/edge`, `internal/ops`, `internal/layout`, `internal/host`, `internal/console`, `internal/runs`, `internal/rolloutwords`, `internal/status`; systemd through `instancectl`.

**Spec:** `docs/superpowers/specs/2026-10-24-rootfs-apps-design.md` rev 4: §5.0 (record half), §5.2 (environment and deploy half), §5.2.1, §5.4, §5.5, §5.6, §7 C5, C7, C8. Index and shared contract: `docs/superpowers/plans/2026-10-24-rootfs-apps-0-index.md`. Prior design used for residency semantics only: `implementation/always-awake-exec.md`. Run design for the cmd unit: `docs/superpowers/specs/2026-10-08-carlos-run-design.md`.

**Build target:** `main` with Plans 1 and 2 merged (index). Every name below that is not from Plans 1 or 2 was read at 64a002c8.

## Review dispositions (Astra R1)

Findings in `CODEX-FINDINGS-ROOTFS-PLANS-R1.md` that this plan owns, each checked against the code at 3dff2214 before it was accepted.

- **1. Accepted (Plan 3 side).** Verified: `cmdUnit.Poll` asks `Control.CmdStatus`, whose handler reads `UnitName(RoleCmd, host)` (`internal/instancectl/cmd.go:129`); `StopAndSettle` stops `RoleCmd` through the binary `Stop` and waits on `UnitName(role, host)`'s cgroup (`cmdunit.go:256`, `backend_exec.go:1656`), while `CmdRootfs` starts `RootfsUnitName(RoleCmd, host)`. A running release read as `gone` and its stop proved the wrong unit. Changed: A8 consumes Plan 2's runtime-aware cmd unit; Tasks 10 and 12 return it for every rootfs command; the backend tests of both tasks now go through the real `instancectl.Server` handler and client (Task 10's `rootfsCtlHarness`) with a running rootfs cmd unit and no binary one, in place of the scripted `CmdStatus` fake.
- **2. Accepted.** Verified: the sweep's lease check runs only for `actAwake` entries (`activator.go:4563`), a cold wake's entry is `actWaking`, and a failed renewal closes `Held.Lost()` (`internal/lease/health.go:51`) without cancelling the wake's context; during a swap the sweep sees the loss only at the safety deadline and then stops on a 2 min bound, past the lease's 5 s margin. Changed: `runRelease` takes the held lease (`leaseWatch`: the wake's `Lease`, or `e.rep` in a swap) and the site's ownership gate; the gate runs before the start and again immediately before `CmdRootfs`; a supervisor stops the release and proves it gone when the lease reports loss or comes within `releaseStopLead` of `SafeUntil`; the end is an ownership end (`errReleaseLeaseLost`), never the build's failure. New tests for lease loss during a cold-wake migration, during a swap's migration, and for stalled renewals (Tasks 10 and 11). New event RFS-3-C29.
- **8. Accepted.** Verified: litestream skips a database file that does not exist (`litestream@v0.5.14/db.go:966`), so an app that never opens `CARLOS_DB` leaves no file and no replica; its next wake's `restorePlain` reports fresh (`backend_exec.go:876`) and Task 7's `GoodVersion != ""` refusal stops it. Changed: D7 and Task 7 place an empty SQLite database at `CARLOS_DB` on a rootfs first boot, under the first-wake lease, before `release` and `web`, and sync it to the replica once replication starts. The refusal for a served row with no database and no replica is unchanged and now has its own negative test. New test: a healthy app that never opens `CARLOS_DB` restarts, on the same box and from the replica.

### Cross-plan changes

Names this plan now needs from Plan 2 (the orchestrator checks Plan 2 provides them; where Plan 2 names one differently, this plan uses Plan 2's name):

- **Runtime-aware cmd unit (finding 1).** For a rootfs row, the `cmdUnit` polls and stops the rootfs cmd unit and nothing else. Plan 2's fix round (its Tasks 5 and 9) names these, and this plan uses them as named there:
  - `RootfsControl.CmdStatusRootfs(ctx, host, invocation string) (instancectl.CmdStatus, error)`: the `runtime=rootfs` status read, whose handler reads `RootfsUnitName(RoleCmd, host)` and takes no `image`. Today's `handleCmdStatus` (`internal/instancectl/cmd.go:113`) reads only `UnitName(RoleCmd, host)`.
  - `cmdUnit.Poll` and `cmdUnit.StopAndSettle` dispatching on `rt.Runtime` themselves: `Poll` through `CmdStatusRootfs`; `StopAndSettle` through `RootfsControl.StopRootfs(ctx, host, instancectl.RoleCmd, 0, "")`, then `waitRoleCgroupEmpty(ctx, rt, RoleCmd)` made runtime-aware through `unitNameFor(rt, RoleCmd, 0)`. So this plan's `startCmdUnit` builds `&cmdUnit{b: b, rt: rt, inv: inv, out: out, errs: errs}` for a rootfs row exactly as for a binary one, including the invocation-less unit a failed start returns.
- **Lease seams (finding 2).** None from Plan 2. This plan adds `SafeUntil` and `Lost` to `execLease` (forwarding `*lease.Held`); `*lease.Replicator` already has both (`internal/lease/lease.go:466`, `:470`).
- **Placeholder database (finding 8).** None from Plan 2. Plan 2's `rootfsVars` already sets `CARLOS_DB` to the nested path this plan's placeholder sits at.

## Review dispositions (Astra R2)

Findings from `CODEX-FINDINGS-ROOTFS-PLANS-R2.md` that touch this plan, checked against the plans and the code first.

- **Finding 4: accepted (Plan 3 half).** Checked: Task 11's table runs `release` before `web` at every site, through `StartRelease` and `CmdRootfs`, and Plan 5's hook sat only in the binary `spawnUnitFrom`, so a migration could run before a fresh grant reached the slice and fail the build. `StartRelease` (Task 10 step 3), `StartRootfsWorker` and the rootfs `StartCmd` now carry an egress readiness slot before the pending record, the exec gate and root's call; Plan 5 Task 7 fills it and owns the ordering tests (`TestEveryRootfsLaunchWaitsForEgressReady`). Nothing else here changes: the release's timeout and lease supervision already cover the bounded wait.
- **Finding 5 (consumer): taken in.** RFS-3-C28 stays live (deck status `pending`) until Plan 6 Task 16 marks it struck under Plan 1 Task 1's rule.

String IDs added: none. Changed: RFS-3-C28 (deck status `struck` back to `pending`; text unchanged).

## Contract deviations

Each is decided here and proposed for the index's "Where the code differs from the spec" list.

- **D1. "The same environment as web" (index, Environment).** Every rootfs process gets the instance's file environment, `CARLOS_DB`, `CARLOS_HOST`, `CARLOS_REGION`, `CARLOS_ADMIN_TOKEN` and the instance key, exactly as `web` does. Two refinements, because a value cannot be the same for processes with different lives:
  - `CARLOS_SOCKET` is the generation's own socket for `web` (where it must bind; with generations on that is `g<n>/app.sock`, not the route's socket). Workers, `release` and `carlos run` get the route's canonical socket, `rt.Socket`, which the activator links to whichever generation is serving (`swapCanonicalLink`, `internal/activator/activator.go:1907`). A worker that calls `web` then reaches the serving one after a swap, and `release` never names a socket nothing will bind.
  - `release` and `carlos run` do not get `CARLOS_CONTROL_SOCKET` or `CARLOS_PURGE`, the rule the run design already set for the cmd unit (`cmdVars`, `internal/activator/cmdunit.go:124`): their life is not tied to a listener's. Workers keep both: they are handed over with the generation whose listener they name.
- **D2. Rootfs rows need the rollout scheduler.** C8 ("never stops the old one under overlap") only holds where the overlap scheduler runs (`internal/rollout/policy.go:23`). Without it the box "restarts instances the old way", which is stop-then-start, and a failing `release` would take the app down. So a rootfs row starts only where generations are on and the scheduler armed (`Service.ArmRootfs`, Task 7), and refuses elsewhere with a reason in `carlos logs`. Settled in the index (decision 4): Plan 2 carries the configured half (`RootfsBoxFacts.OverlapSwaps`, part of `host.RootfsBoxReady` and so of `rootfs_ready`), so the console never places a rootfs row where it would refuse; this plan's `ArmRootfs` is the runtime half (the scheduler has actually armed this boot).
- **D3. No "release done" column.** `release` is due when the build about to start is not the row's good build (`GoodVersion`/`GoodDigest`, written only by the scheduler once a build has served, `internal/registry/registry.go:2427`). With D2 the scheduler always runs, so the good build is always maintained. A restart or config attempt re-runs the serving build and never re-runs `release`. A build whose `release` passed but whose `web` then failed runs `release` again at its next attempt, which spec §5.2.1 ("the next deploy tries again") allows.
- **D4. `carlos run` on fleet boxes is refused until Plan 6 lands, then goes through Plan 6's door (Paul's ruling R7).** A fleet box reaches the bucket only through the fleet store door, which lets it write neither instance records nor `runs/` objects (`aclWrite`, `internal/edge/storedoor.go:530`). The run protocol needs both: the pickup is a CAS on the record, and output is chunks under `runs/<id>/out/`. Paul ruled (2026-10-24) that a run on a fleet box is carried over Plan 6's box-dials-the-console door: the box dials the console per run on a signed grant, and the console makes the record and `runs/` writes for it (Plan 6 Task 16). Until then this plan makes `carlos run` and `--version` work on rootfs rows on every box that is not a fleet box (a single-tenant deployment's boxes), and keeps today's fleet refusal message (`internal/console/apiruns.go:66`) for every record. Plan 6 Task 16 removes that refusal.
- **D5. Seeds and imports are not offered for rootfs records in v1** (spec §5.5 leaves seeds to the builder). `ValidateShape` refuses `Seed` on a rootfs record, and a rootfs row never carries the manifest's seed argv, which is a binary's `<argv> --db` (`seedArgv`, `internal/activator/backend_exec.go:943`).
- **D6. A rootfs record is never a replica, never pooled.** `ValidateShape` refuses `Role`, `Replicas` and `Pool` on it. Pools do not qualify in v1 (index, Box facts). A replica is a second copy of an account's data, which the stateless-replicas design owns (spec §12).
- **D7. The platform creates the empty SQLite file (spec §5.6, B1-4: "the platform replicates an empty file").** A binary app creates its database when it boots; a rootfs app whose data lives elsewhere never does, and litestream replicates nothing for a file that does not exist, so after its first serve the row would read as "served, no database, no replica" and Task 7's refusal would stop every restart (Astra R1 finding 8). So on a rootfs first boot (`Restore` fresh, `GoodVersion == ""`) the agent places an empty SQLite database at `CARLOS_DB` under the first-wake lease, before `release` and `web`, and the wake syncs it to the replica once replication starts. An app that does use SQLite opens an existing, empty database: WAL mode, default page size, no tables. To an ordinary SQLite client (Rails' adapter included) that is the same as a missing file, except for an app that sets a non-default `page_size` before its first table, which then keeps the default.

### What this plan assumes from Plans 1 and 2 beyond the contract

Each is a name this plan consumes. When Plan 1 or 2 merges, the implementer checks each against `main` and, where Plan 2 named it differently, uses Plan 2's name. Where a seam is missing, the task that needs it adds it with the signature given.

- **A1 (Plan 1).** The copy gate is `approved_rootfs_copy_test.go`, with an inventory and a built list (named there `rootfsCopyIDs`, `rootfsCopyBuilt`) that accept `RFS-3-C` ids.
- **A2 (this plan, on Plan 2's staging).** A staged rootfs version's process declaration is read from the root-written staged manifest beside its image (`release.ReadStagedManifest`, `internal/release/versions.go:261`; Plan 2 deviation 3 puts the image at `release.VersionPath`): `ExecBackend.Processes(id release.StagedIdentity) (map[string]release.Process, error)`, added by Task 9 in `backend_rootfs.go`. Plan 2 does not provide it. Plan 3 never reads a manifest from tenant-writable ground.
- **A3 (Plan 2).** The rootfs launch file carries the process to run by name and never an argv: `instancectl.Launch{Schema: LaunchSchemaRootfs, Runtime: registry.RuntimeRootfsV1, Process: <name>, Env}` with `Argv` empty (the trampoline refuses a tenant argv, Plan 2 Task 6). The control service resolves the command from the staged manifest (spec C4) into root's `RootfsLaunch`. A member's `carlos run -- <args>` reaches root as `instancectl.StagedImage.Argv` in the `/cmd` request body, and the tenant launch file then names `Process: "cmd"`; root resolves `Argv[0]` against the image's `PATH`.
- **A4 (Plan 2).** Worker units: `instancectl.WorkerUnitName(host, name)` (instance string `WorkerInstance(iid, name)`), a per-worker launch file `instancectl.WorkerLaunchFileName(name)`, a per-worker log socket `instancectl.WorkerLogSocket(host, name)`, exit records `WorkerExitRecordName(name, inv)`, and the control-client pair on Plan 2's `activator.RootfsControl`: `StartRootfsWorker(ctx, host, name string, memoryMax int64, img instancectl.StagedImage) (string, error)` and `StopRootfs(ctx, host, instancectl.RoleWorker, 0, name) error`.
- **A5 (Plan 2).** For a rootfs row, `ExecBackend.BuildIdentity` and `LiveIdentity` name the staged image (it sits at `VersionPath`), `Start` and `StartGenExe` dispatch to Plan 2's `startRootfs`, and a one-off command from an image goes through `RootfsControl.CmdRootfs(ctx, host, memoryMax, img instancectl.StagedImage) (string, error)`, never `CmdExe`. This plan adds `stagedImageOf(id release.StagedIdentity, process string, argv []string) instancectl.StagedImage` (`Path: id.StagedPath, Version: id.Version, Digest: id.Digest`) beside `stagedExeOf`.
- **A6 (Plan 2).** The rootfs `web` start is Plan 2's own function, `(*ExecBackend).startRootfs` in `internal/activator/rootfs.go`, not a branch of `spawnUnitFrom`; it composes the web environment with Plan 2's `rootfsVars(vars map[string]string, sock, dbPath string) map[string]string`. The 120 s health bound is Plan 2's `rootfsHealthTimeout` (from `release.RootfsHealthTimeout`); this plan adds `healthBoundFor(rt registry.Route) time.Duration` (Task 7: `rootfsHealthTimeout` for a rootfs row, `spawnHealthTimeout`, 30 s, otherwise). The tier is Plan 2's `rootfsTier`, `cgroup.TierChildren` (R9).
- **A7 (Plan 2).** The box-side placement refusal (`host.RootfsPlacementAllowed`) runs on every rootfs start. Plan 3 adds no placement check of its own.
- **A8 (Plan 2, Astra R1 finding 1).** The cmd unit of a rootfs row is polled, stopped and proven gone as `RootfsUnitName(RoleCmd, host)`, never as the binary `carlos-instance-cmd@`: Plan 2's runtime-aware `cmdUnit`: `Poll` through `RootfsControl.CmdStatusRootfs`, `StopAndSettle` through `StopRootfs(ctx, host, RoleCmd, 0, "")` and then that unit's cgroup proven empty (`waitRoleCgroupEmpty` through `unitNameFor`), both chosen from `rt.Runtime` (names under "Cross-plan changes"). Every `CmdUnit` this plan returns for a rootfs row (Task 10's release, Task 12's run) is that unit, and each task's backend tests go through the real control handler (Task 10's `rootfsCtlHarness`), not a scripted `CmdStatus`.

## Global Constraints

- Values from the spec and the index, verbatim: `release` timeout default 600 s, at most the `carlos run` maximum (`runs.MaxTimeout`, 6 h); at most 4 workers, names `^[a-z][a-z0-9-]{0,15}$` (`release.ValidWorkerName`); health bound for rootfs `web` 120 s; runtime values `""` and `"rootfs-v1"`, anything else refuses before materialization or start.
- Residency (always-awake design, adopted by spec §5.6): poll every 2 s; per-host backoff 1, 2, 4, 8, 16, 32, then 60 s, with 0 to 20% positive jitter; a run healthy for 60 s resets the count; at most 4 proactive starts in flight on a box; a request never bypasses the backoff. Never approximated with timers, dummy requests or a huge idle window.
- Worker restart pacing is the co-spawn sidecar's: `sidecarRestartBase` 2 s doubling to `sidecarRestartMax` 60 s, reset after `sidecarHealthyRun` 60 s (`internal/activator/activator.go:779`).
- C5: every rootfs process (web, workers, release, run) is a unit in the instance's slice and tier. C7: one box runs an instance, under its lease. C8: a failed or timed-out `release` never lets the new `web` serve and never stops the old one under overlap.
- The runtime and a rootfs record's hibernation are fixed at mint; no ordinary writer changes either (spec §5.0, B1-2).
- Copy: every user-facing string in this plan is a row of the string table below, written into code only after Paul has approved it in the series deck (`2026-10-24-rootfs-apps-copy.md`). A task that writes one adds its id to the gate's built list in the same commit. No em dashes; a full stop and a new sentence, lower case after it as the run deck does; neutral names (`shop`, `example.com`).
- Diagnostics (log lines, `ValidateShape` errors, test messages) are not copy and are not in the table.
- CI cross-compiles darwin and windows: linux-only code needs `//go:build linux` and a `!linux` stub. Nothing in this plan adds a syscall.
- Tests: locally only the touched packages, `go test ./internal/<pkg>/ -run 'TestX|TestY' -count=1`; CI runs the full suite. Leave `GOCACHE` at its default. Socket tests need a short `TMPDIR` (the repo's recipe: a short directory the runner creates and removes by name). Race-bearing tests are named in their task and run once with `-race` before the task's commit. New `internal/host` tests call `t.Parallel()` unless they set env, cwd, umask, log output or package vars.
- Census: Task 2 changes registry reads that root performs. If `TestPlan14RootReadCensus` (`internal/provision/plan14_root_reads_test.go`) fails, re-pin through the census overlay recipe and post the proposal on amadan #280; the branch waits for that ruling like every other.
- A box with host lifecycle claim control armed (`Config.HostWrites.Enabled`; instancectl answers 503 to every legacy route, `claimAwareLegacy`, `internal/instancectl/server.go:1066`) refuses every rootfs start, worker, `release` and run, with the reason in `carlos logs` (Task 7). Supporting it belongs to the claim's activation (#250), which must add `worker` and the rootfs cmd to the reservation protocol beside `main`, `seed`, `sidecar` and `cmd`.
- Commits end with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.

## Review Focus

1. **A console older than this series rewrites a rootfs record and drops `runtime`.** An old binary's `UpdateRecord` re-marshals its own struct. The new `WriteRecord` guard cannot stop an old binary, so the box must: the row keeps `runtime` and its hibernation, the pass logs the mismatch, and nothing is converged or retired. Test: Task 4, `TestStrippedRecordLeavesRootfsRowAlone`.
2. **The agent restarts while a `release` is running.** The cmd unit dies with the edge (`BindsTo`), the row's good build is unchanged, and the next start must run `release` again rather than start `web` on a half-migrated database. Test: Task 11, `TestReleaseRerunsAfterInterruptedWake`.
3. **A declared worker that exits 0 at once** (a one-shot mistaken for a worker) must be restarted with backoff and reach the crash-loop state, never parked as finished, and `web` must not notice. Test: Task 9, `TestCleanExitingWorkerIsRestartedNotParked`.
4. **A resident that has served loses its local database and its replica is missing.** It must refuse to start rather than boot an empty database a member would read as data loss. Test: Task 7, `TestServedRootfsNeverBootsEmpty`.
5. **A request storm against a crash-looping resident.** Requests must get 503 with `Retry-After` during the backoff, coalesce on one wake, and never start a second. Test: Task 8, `TestResidentRequestsCannotBypassBackoff` and `TestResidentRequestAndTickRaceOneWake` (race).
6. **The box loses the instance's lease while a migration runs (C7).** On a cold wake the entry is `actWaking`, which the sweep's lease check skips, so `runRelease`'s own supervisor must stop the release and prove its unit gone before the lease's safety deadline, and the wake must start nothing after it. Tests: Task 10, `TestReleaseStopsBeforeTheSafetyDeadline`; Task 11, `TestColdWakeReleaseStopsOnLeaseLoss` and `TestSwapReleaseStopsOnLeaseLoss`.
7. **A rootfs command's unit is the rootfs cmd template's (finding 1).** A running release or run must read as running, and its stop must prove the rootfs unit's cgroup empty, through the real control handler with no binary cmd unit present. Tests: Task 10, `TestReleasePollsTheRootfsCmdUnit` and `TestReleaseStopProvesTheRootfsCmdUnitGone`; Task 12, `TestRootfsRunPollsAndStopsTheRootfsUnit`.
8. **An app that never opens `CARLOS_DB` restarts (D7).** Test: Task 7, `TestRootfsAppWithoutSQLiteRestarts`; the refusal it must not weaken, `TestServedRootfsNeverBootsEmpty`.

---

## File structure

| path | responsibility |
|---|---|
| `internal/registry/runtime.go` (new) | `Route.Rootfs`, `ActivatorOwned`, `Resident`, `ErrRuntimeFixed` (Plan 2 owns `RuntimeRootfsV1`, `ValidRuntime` and the column) |
| `internal/registry/registry.go` | `Upsert`'s replication arm, `normalizeRoute`, `SetHibernate`'s refusal, `ResidentInstances` |
| `internal/registry/remote_dispatch.go` | `ResidentInstances` over the remote registry |
| `internal/provision/runtime.go` (new) | `RuntimeRootfsV1` alias, `RuntimeFromManifest`, `ErrRuntimeProtected`, `runtimeFixed`, `RootfsMoveError`, `rootfsMoveRefusal` |
| `internal/provision/provision.go`, `record_sequence.go`, `offline_move.go` | `Record.Runtime`, `ValidateShape`'s rails, `CreateRecord`, `WriteRecord`'s guard, the move refusals |
| `internal/provision/reconcile.go` | `RouteFor`, `everywhereClass`, `everywhereRoute`, `shapeMismatch`, the owned arm |
| `internal/activator/layout.go`, `wakeidentity.go`, `activator.go` | `ActivatorManaged` and the serve gates on the shared predicate; the idle exemption; the residency hooks; worker and release hooks in wake, stop and sweep |
| `internal/activator/rootfs_service.go` (new; Plan 2 owns `rootfs.go`) | start gates, `ArmRootfs`, `healthBoundFor`, wake ceiling, first-wake budget, residency state and `rootfsTick` |
| `internal/activator/rootfsenv.go` (new) | `rootfsWorkerVars`, `rootfsCmdVars` (on Plan 2's `rootfsVars`) |
| `internal/activator/rootfsworkers.go` (new) | worker lifecycle, supervision, handover, stop proof, `RootfsWorkers` |
| `internal/activator/backend_rootfs.go` (new) | `ExecBackend.Processes`, `StartRootfsWorker`, `RootfsWorkerGone`, `StartRelease`, `ReleaseEnv`, `stagedImageOf` |
| `internal/activator/rootfsrelease.go` (new) | `releaseDue`, `releaseTimeout`, `ReleaseError`, `leaseWatch`, `Service.runRelease` and its lease supervisor |
| `internal/activator/rootfsdb.go` (new) | `ExecBackend.PlaceRootfsDB`, the empty SQLite database of D7 |
| `internal/activator/backend_exec.go` | `execLease.SafeUntil`, `execLease.Lost` (forwarding `*lease.Held`) |
| `internal/activator/rootfs_ctl_harness_test.go` (new) | `rootfsCtlHarness`: the real `instancectl.Server` handler and client behind an `ExecBackend` (Tasks 10, 12) |
| `internal/activator/cmd.go`, `cmdunit.go`, `swap.go`, `swaphold.go`, `wakeplan.go`, `opset.go`, `generations_file.go`, `prepare.go` | release and run integration, the stop proof, the generations pins |
| `internal/edge/edge.go`, `internal/ops/litestream.go`, `internal/ops/hibernate_verify.go`, `internal/rollout/policy.go`, `internal/host/socket_advice.go`, `internal/host/probes.go`, `internal/host/schedule_wiring.go`, `internal/layout/pass.go` | the consumer inventory (Task 5) |
| `internal/rollout/events.go`, `status.go`, `manager.go`; `internal/rolloutwords/words.go`; `internal/status/snapshot.go` | reason words, events, `HostRollout.Workers` |
| `internal/host/rollout.go`, `runexec.go`, `runevents.go`, `systemapply.go` | `ArmRootfs` wiring, the run refusal, the rollback floor |
| `internal/runs/runs.go`, `internal/console/apiruns.go`, `run.go` | `--version` |
| `internal/console/seedmove.go`, `apiinstancemove.go`, `apiinstancemove_offline.go`, `fleets.go` | the move doors' rootfs refusal |
| `docs/site/cli.md` | `carlos run` on rootfs rows and `--version` |

---

### Task 1: Plan 3's rows in the copy deck, and Paul's review

No later task writes a string of this plan until this one has merged with the rows approved.

**Files:**
- Modify (only for rows the series deck lacks): `docs/superpowers/plans/2026-10-24-rootfs-apps-copy.md`, `approved_rootfs_copy_test.go` (`rootfsCopyIDs`)

**Interfaces:**
- Consumes: Plan 1 Task 1's gate (A1).
- Produces: approved rows `RFS-3-C01`..`RFS-3-C29`; every later task appends the ids it writes to the gate's built list. (`RFS-3-C29` was added in the Astra R1 fix round, after the series review, so Step 2 brings it to the deck and Step 3 to Paul.)

Plan 1 Task 1 assembles every plan's table into the series deck and gets Paul's review of the whole series in one pass (index, Copy). This task confirms this plan's rows came through it, the way Plan 6 Task 1 does.

- [ ] **Step 1:** `grep -c '^| RFS-3-' docs/superpowers/plans/2026-10-24-rootfs-apps-copy.md`. Expected: 29, every one `approved`. If so, skip to Step 4 with nothing to commit.
- [ ] **Step 2:** For each row of this plan's table the deck lacks (a row added after the series review), append it in the deck's format, status `pending`, add its id to `rootfsCopyIDs`, and run `go test . -run 'TestRootfsCopy' -count=1` (PASS).
- [ ] **Step 3:** (Note: the deck was approved by delegation on 2026-10-24 (Paul asked for a Luna copy pass instead of a string-by-string review; see the deck header), so the gate's approval step is satisfied; this step is for rows added after that date.) Invoke the `copy-review` skill on those rows only, wait for Paul's edits, apply them verbatim to the deck and to this plan's string table, and mark each row `approved`. Read `result.json` before any restart of the review server.
- [ ] **Step 4:** Run the gate again (PASS); commit the deck and the gate if Step 2 changed them.

```bash
git add docs/superpowers/plans/2026-10-24-rootfs-apps-copy.md approved_rootfs_copy_test.go
git commit -m "rootfs apps plan 3: copy rows RFS-3-C01..C29, approved"
```

---

### Task 2: The shared predicates over Plan 2's runtime column

**Files:**
- Create: `internal/registry/runtime.go`, `internal/registry/runtime_test.go`
- Modify: `internal/registry/registry.go`: `Upsert`'s `ON CONFLICT` replication arm (`:1179`); `normalizeRoute` (`:1228`); `SetHibernate` (`:2495`); `ResidentInstances` beside `AlwaysOnWorkers` (`:2559`). The column itself (`Route.Runtime`, the migration, `routeCols` at 56, `scanRoute`, `routeArgs`, Upsert's `runtime=routes.runtime` arm), `RuntimeRootfsV1` and `ValidRuntime` are Plan 2 Task 2's (index decision 1); this task consumes them.
- Modify: `internal/registry/remote_dispatch.go` (`:284`, the `ResidentInstances` case)
- Test: `internal/registry/registry_test.go` (`TestUpsertRoundTripsAllColumns`, `:64`)

**Interfaces:**
- Consumes: Plan 2's `registry.Route.Runtime`, `RuntimeRootfsV1`, `ValidRuntime`.
- Produces:
  ```go
  func (t Route) Rootfs() bool                // t.Runtime == RuntimeRootfsV1
  func (t Route) ActivatorOwned() bool        // t.Kind == "instance" && (t.Hibernate || t.Rootfs())
  func (t Route) Resident() bool              // t.Kind == "instance" && t.Rootfs() && !t.Hibernate
  var ErrRuntimeFixed = errors.New("registry: a rootfs row's hibernation is fixed when it is minted")
  func (r *Registry) ResidentInstances() ([]Route, error)
  ```

Rules the code must keep:
- `Upsert` keeps `routes.runtime` on conflict (Plan 2's rule, pinned there by `TestUpsertNeverChangesRuntime`). A row's runtime changes only by deletion and a new mint.
- The replication invariant becomes "a rung means the activator replicates": `normalizeRoute` clears `Replication` only when `!t.Hibernate && t.Runtime == ""`, and the conflict arm becomes `WHEN excluded.hibernate = 0 AND routes.runtime = '' THEN ''`. The always-awake design's `SetHibernate(false)` trap (it clears the rung) cannot reach a rootfs row because of the next rule.
- `SetHibernate` refuses a row whose runtime is not `""` with `ErrRuntimeFixed`, changing nothing (`UPDATE ... WHERE host = ? AND runtime = ''`, then a `Get` to tell "no row" from "rootfs row").
- `ResidentInstances` selects `kind = 'instance' AND runtime = 'rootfs-v1' AND hibernate = 0 AND (status = '' OR status = 'ready') AND hold_op = '' AND import_gate = '' AND socket != '' AND backing = '' AND tunnel = ''`, ordered by host.
- `runtime` is not in `Fingerprint()` (Plan 2's comment on the field). `SnapshotFingerprint` covers it through `routeCols`.

- [ ] **Step 1: Write the failing tests** in `runtime_test.go` (each opens a temp registry with `Open(filepath.Join(t.TempDir(), "r.db"))`):

```go
func TestRoutePredicates(t *testing.T) // table: binary hibernating (owned, not resident); binary awake (neither);
	// rootfs hibernate=true (owned, Rootfs, not resident); rootfs hibernate=false (owned, Rootfs, Resident);
	// rootfs kind static (not owned); Runtime "rootfs-v2" (Rootfs false, owned only if Hibernate)
func TestResidentKeepsItsReplicationRung(t *testing.T)
	// rootfs hibernate=false Replication "daily" -> kept on insert; a re-Upsert with Replication "" keeps "daily";
	// a binary hibernate=false row with "daily" is still cleared (today's rule)
func TestSetHibernateRefusesRootfsRows(t *testing.T)
	// errors.Is(err, ErrRuntimeFixed) for both directions; row byte-identical after; binary row still flips
func TestResidentInstancesSelects(t *testing.T)
	// in: resident ready, resident status ""; out: rootfs hibernating, binary awake, held (hold_op "move"),
	// status "failed", import gate set, sidecar, unit-backed
```

(`TestUpsertRoundTripsAllColumns`, `TestUpsertNeverChangesRuntime` and `TestMigrateAddsRuntimeToAnOldRegistry` are Plan 2's.) Extend the remote round-trip test that covers `AlwaysOnWorkers` (find it with `grep -n AlwaysOnWorkers internal/registry/*_test.go`) to call `ResidentInstances`.

- [ ] **Step 2:** Run `go test ./internal/registry/ -run 'TestRoutePredicates|TestResidentKeepsItsReplicationRung|TestSetHibernateRefusesRootfsRows|TestResidentInstancesSelects|TestUpsertNeverChangesRuntime' -count=1`. Expected: FAIL, `Rootfs` undefined (Plan 2's `TestUpsertNeverChangesRuntime` passes).
- [ ] **Step 3:** Add the predicates, the replication arm, `SetHibernate`'s refusal and `ResidentInstances` (with its remote-dispatch case) to the rules above.
- [ ] **Step 4:** Run Step 2's command. Expected: PASS. Run `go test ./internal/provision/ -run TestPlan14RootReadCensus -count=1`; on a digest change follow the Global Constraints' census line.
- [ ] **Step 5: Commit**

```bash
git add internal/registry/
git commit -m "registry: ActivatorOwned and Resident predicates over routes.runtime; ResidentInstances"
```

---

### Task 3: `Record.Runtime`: the rails, the mint helper, fixed against every writer

**Files:**
- Create: `internal/provision/runtime.go`, `internal/provision/runtime_test.go`
- Modify: `internal/provision/provision.go`: `Record` (field after `Hibernate`, `:107`); `ValidateShape` (`:559`); `CreateRecord` (`:882`)
- Modify: `internal/provision/record_sequence.go`: `WriteRecord` (`:117`) calls `runtimeFixed` before its `Put`

**Interfaces:**
- Consumes: `registry.RuntimeRootfsV1`, `registry.ValidRuntime` (Plan 2 Task 2); Plan 1's `release.Manifest.Kind == "rootfs"` and `Manifest.Hibernate`.
- Produces:
  ```go
  // Record.Runtime string `json:"runtime,omitempty"`
  const RuntimeRootfsV1 = registry.RuntimeRootfsV1 // Plan 4 writes provision.RuntimeRootfsV1
  func RuntimeFromManifest(m *release.Manifest) (runtime string, hibernate *bool)
  	// Kind "rootfs": RuntimeRootfsV1 and a pointer to a copy of m.Hibernate; anything else (nil included): "", nil
  var ErrRuntimeProtected = errors.New("provision: an instance's runtime, and a rootfs instance's hibernation, are fixed when it is created")
  func runtimeFixed(before, body []byte) error
  ```

`WriteRecord` is "the only record-key Put primitive" (`record_sequence.go:113`), so the guard there covers every writer: `UpdateRecord`, `updateRecordSeeding`, the move, run and seed transitions and every `hostops` writer. `runtimeFixed` decodes only `runtime` and `hibernate` from both bodies (a two-field struct, so unknown fields are irrelevant). A `before` of `{}` is a create and passes. Otherwise the runtime must be byte-equal, and when the stored runtime is `rootfs-v1` the stored and new `hibernate` must both be present and equal; anything else is `ErrRuntimeProtected`. A body that does not decode is `ErrRecordSequence`, as `RecordSequence` already answers it.

`ValidateShape` adds, as diagnostics: an unknown runtime; and for `rootfs-v1` each of: `Hibernate == nil`, `KindOrDefault() != "instance"`, any `AddrsOrDefault()`, `Unit`, `Role`, `Replicas`, `Pool`, `Seed` set (D5, D6). `CreateRecord` needs nothing new: it already calls no `ValidateShape`, and its callers do (Plan 4's create door). `everywhereClass` is Task 4's.

- [ ] **Step 1: Write the failing tests** in `runtime_test.go`, against the in-memory store the package's record tests use (`grep -n 'func newTestStore\|NewMemStore' internal/provision/*_test.go`):

```go
func TestValidateShapeRuntime(t *testing.T)   // table: "" ok; "rootfs-v1" with hibernate false ok; "rootfs-v2" refused;
	// rootfs-v1 refused with each of: nil hibernate, kind static, addr, addrs, unit, role replica, replicas, pool, seed
func TestRuntimeFromManifest(t *testing.T)    // rootfs hibernate false -> ("rootfs-v1", &false); rootfs hibernate true -> &true;
	// binary -> ("", nil); nil manifest -> ("", nil); the pointer is a copy (mutating the manifest after does not move it)
func TestOrdinaryWritersCannotChangeRuntime(t *testing.T)
	// CreateRecord a rootfs-v1 record with hibernate false, then through UpdateRecord with its etag:
	//  Runtime ""               -> errors.Is(err, ErrRuntimeProtected), stored body unchanged
	//  Hibernate &true          -> ErrRuntimeProtected
	//  Hibernate nil            -> ErrRuntimeProtected
	//  Environment "staging"    -> nil, stored runtime and hibernate unchanged
	// a binary record's Hibernate flip through UpdateRecord still succeeds (today's behaviour)
func TestRawWriteThatDropsRuntimeIsRefused(t *testing.T)
	// WriteRecord(key, storedRootfsBody, bodyWithoutRuntimeKey, etag) -> ErrRuntimeProtected (an old writer's shape)
func TestBinaryRecordBytesUnchanged(t *testing.T)
	// a binary record marshals with no "runtime" key (TestRecordWireShapeIsAdditive keeps passing too)
```

- [ ] **Step 2:** Run `go test ./internal/provision/ -run 'TestValidateShapeRuntime|TestRuntimeFromManifest|TestOrdinaryWritersCannotChangeRuntime|TestRawWriteThatDropsRuntime|TestBinaryRecordBytesUnchanged|TestRecordWireShapeIsAdditive' -count=1`. Expected: FAIL, `Runtime` undefined.
- [ ] **Step 3:** Implement to the rules above.
- [ ] **Step 4:** Run Step 2's command. Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add internal/provision/runtime.go internal/provision/runtime_test.go internal/provision/provision.go internal/provision/record_sequence.go
git commit -m "provision: Record.Runtime; rootfs rails; runtime and rootfs hibernation fixed in WriteRecord"
```

---

### Task 4: Reconcile materializes the runtime

**Files:**
- Modify: `internal/provision/reconcile.go`: `everywhereClass` (`:268`), `everywhereRoute` (`:334`), `RouteFor` (`:436`), `shapeMismatch` (`:614`), the owned arm (`:1323-1365`)
- Create: `internal/provision/reconcile_rootfs_test.go`

**Interfaces:**
- Consumes: Tasks 2 and 3.
- Produces: a rootfs record mints a row with `Runtime`, `Hibernate` from the record, nested paths, and no seed.

Rules:
- `RouteFor`: `rt.Runtime = rec.Runtime`. For `rootfs-v1` the paths are `NestedSocket(rec.Host)` and `NestedDBPath(dataDir, rec.Host)` whatever `nested` says (a rootfs row is never flat, anti-goal §2), and `Seed` and `SeedSource` are `""` (D5). On a box whose layout is not nested the row is minted anyway; Plan 2's start refusal (A7) says why it does not run, and Task 5 keeps the layout pass from moving it.
- `everywhereClass` and `everywhereRoute` answer false first for a rootfs record or row: it is home-boxed.
- `shapeMismatch` adds `existing.Runtime != want.Runtime` (named in its message as `runtime %q/%q`), so a hand-added row is never adopted across kinds.
- Owned arm: when `existing.Runtime != rec.Runtime`, log one line (`provision: %s: record runtime %q, row %q: the runtime is fixed at mint; leaving the row's runtime and hibernation alone`) and skip the hibernation converge. When `existing.Rootfs()`, never call `SetHibernate`; a record that disagrees about hibernation logs the same kind of line. Every other column converges as today. This is Review Focus 1: an old console's rewrite never changes what the box runs.
- Unknown runtime on a record: `ValidateShape` already protects the host (scan, `:914`): not minted, not converged, not retired.
- The domains pass's platform apex row (`mintedRoute`, `internal/domains/reconcile.go:881`) copies no runtime, by design: it is an alias with `Platform` set and no process, the edge proxies it to the source's canonical socket, and nothing in the activator owns it. Task 5's edge test pins that (found by Plan 4, its self-review).

- [ ] **Step 1: Write the failing tests** with the package's reconcile harness (memory store plus a temp registry, as `TestReconcileMints` does):

```go
func TestReconcileMintsRootfsNested(t *testing.T)        // flat-mode box (cfg.Layout nil): row Runtime rootfs-v1, Hibernate false,
	// Socket == NestedSocket(host), DBPath == NestedDBPath(dd, host), Seed "", SeedSource ""; the app's instances.json seed is ignored
func TestReconcileMintsHibernatingRootfs(t *testing.T)   // hibernate true record: row Hibernate true, Runtime rootfs-v1
func TestReconcileNeverConvergesRootfsHibernation(t *testing.T) // stored record flips hibernate (raw Put around WriteRecord):
	// row unchanged, SetHibernate never called (wrap the registry in the harness's call recorder), one log line
func TestStrippedRecordLeavesRootfsRowAlone(t *testing.T) // record body rewritten without "runtime" (raw Put): row keeps
	// rootfs-v1 and hibernate false across three passes; its channel still converges; the host is not retired
func TestReconcileRefusesUnknownRuntime(t *testing.T)    // "rootfs-v2": not minted; an existing row for the host is not removed
func TestAdoptionRefusesAcrossRuntimes(t *testing.T)     // a hand-added binary row at nested paths, rootfs record: left alone, log names runtime
func TestRootfsRecordIsHomeBoxed(t *testing.T)           // everywhereClass false, everywhereRoute false
```

- [ ] **Step 2:** Run `go test ./internal/provision/ -run 'TestReconcileMintsRootfs|TestReconcileMintsHibernatingRootfs|TestReconcileNeverConvergesRootfs|TestStrippedRecordLeavesRootfsRowAlone|TestReconcileRefusesUnknownRuntime|TestAdoptionRefusesAcrossRuntimes|TestRootfsRecordIsHomeBoxed|TestReconcileMints' -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement to the rules.
- [ ] **Step 4:** Run Step 2's command. Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add internal/provision/reconcile.go internal/provision/reconcile_rootfs_test.go
git commit -m "provision: reconcile mints rootfs rows nested and seedless; never converges their runtime or hibernation"
```

---

### Task 5: Every reader asks the shared predicate

The always-awake design's rule: no consumer reconstructs "the activator owns this" with its own `Hibernate` test. Each change below is one expression; each family has its own test, and each test fails if its expression is put back to `Hibernate`.

**Files and changes:**

| site | today | becomes |
|---|---|---|
| `internal/activator/layout.go:64` `ActivatorManaged` | `rt.Kind == "instance" && rt.Hibernate && ...` | `rt.ActivatorOwned() && rt.Socket != "" && rt.Backing == "" && rt.Tunnel == ""` |
| `internal/activator/wakeidentity.go:61-64` | runtime not compared | `began.Runtime != now.Runtime` is a changed route |
| `internal/activator/activator.go:5328` `ServeScheduled`, `:5336` and `:5369` `serve` | `rt.Hibernate` | `rt.ActivatorOwned()` |
| `internal/edge/edge.go:747` (generation proxy), `:868` (`hib`), `:901` (no-activator advice) | `t.Kind == "instance" && t.Hibernate` | `t.ActivatorOwned()` |
| `internal/ops/litestream.go:356` (`FleetDBsWithSkipped`) and `internal/ops/hibernate_verify.go:58` (`HibernatingHosts`) | `r.Hibernate && r.DBPath != ""` | `r.ActivatorOwned() && r.DBPath != ""` |
| `internal/rollout/policy.go:168` `Managed` | `release.Adoptable(rt) && rt.Hibernate` | `release.Adoptable(rt) && rt.ActivatorOwned()` |
| `internal/host/socket_advice.go:42`, `:83`; `internal/host/probes.go:310`; `internal/host/schedule_wiring.go:342` | `rt.Hibernate` | `rt.ActivatorOwned()` |
| `internal/layout/pass.go:264` | every `ActivatorManaged` row converges | a rootfs row is skipped with `Result{Host, "kept", "rootfs instances are always nested"}` in both modes; `restoreHold` (`:529`) and the fenced recheck (`:747`) refuse one the same way |

Deliberately unchanged, each for the reason given (the implementer adds a one-line comment at each):
- `internal/schedule/converge.go:479`: `!rt.Hibernate` zeroes the idle window, which is right for a resident (it never sleeps, so no timer holds it awake).
- `internal/release/adopt.go:1236`: a resident adopts in the awake group, whose restart callback is a no-op for an exec row (`internal/host/rootrestart.go:433`); the scheduler moves it (Task 11).
- `internal/host/restart.go:765`, `internal/host/agent.go:4317`: unit-only paths; exec rows are bounced by the agent.
- `internal/appconfig/sync.go:641`: a resident's config change is a bounce, and the rootfs tick restarts it (Task 8).
- `internal/host/movesphase1.go:679`: already refuses (nested); Task 13 refuses earlier, with a reason.
- `internal/caps/converge.go`: exec rows never materialize capabilities (`internal/host/caps_pass.go:180`).
- `internal/status/snapshot.go:958`, `internal/console/overview.go`, `instances.go`, `view.go`: display; a resident reads as running, which is true.
- `internal/provision/seedswap.go:50`: a rootfs record carries no seed (D5).
- `internal/activator/activator.go:4952` (due wakes): a resident is never due-woken; the rootfs tick starts it.

- [ ] **Step 1: Write the failing tests**, one file per package, each with a resident row (`Kind instance, Runtime rootfs-v1, Hibernate false`, nested socket and DB):

```go
// internal/activator/rootfs_predicates_test.go
func TestActivatorManagedIncludesResidentRootfs(t *testing.T)
func TestWakeRouteChangedOnRuntime(t *testing.T)        // wakeRouteChanged(began binary, now rootfs) != nil
// internal/edge/rootfs_reload_test.go
func TestReloadManagesResidentRootfs(t *testing.T)      // Reload with an activator stub: upstream.hibernating true, host in the
	// managed set handed to RetireExcept, generation proxy chosen when gens is set
func TestPlatformApexOfRootfsIsAnAlias(t *testing.T)    // mintedRoute(src rootfs) has Runtime "", is not ActivatorOwned,
	// and the edge proxies it to src.Socket
// internal/ops/rootfs_litestream_test.go
func TestFleetDBsExcludesResidentRootfs(t *testing.T)   // the resident's DB is skipped by FleetDBsWithSkipped and listed by
	// HibernatingHosts; a binary hibernate=false row's DB is still replicated box-wide (as TestFleetDBsDiscoversNestedDatabases sets up)
// internal/rollout/rootfs_managed_test.go
func TestManagedIncludesResidentRootfs(t *testing.T)
// internal/host/rootfs_advice_test.go
func TestSocketAdvisoryLeavesOwnedResident(t *testing.T) // warnExternalSockets(owns true) returns nothing for it
func TestCurrentSocketProbeFollowsResident(t *testing.T)
// internal/layout/rootfs_pass_test.go
func TestPassNeverMovesRootfsRows(t *testing.T)          // flat mode, nested rootfs row: Result "kept", files untouched, no journal
```

- [ ] **Step 2:** Run each package's tests with `-run` on the names above. Expected: FAIL.
- [ ] **Step 3:** Make the changes in the table.
- [ ] **Step 4:** Run Step 2's commands, then each touched package's existing tests on the families touched (`-run 'Reload|FleetDBs|Hibernating|Managed|Advisory|SocketProbe|Pass|ActivatorManaged|WakeRoute'`). Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add internal/activator internal/edge internal/ops internal/rollout internal/host internal/layout
git commit -m "rootfs: every activator-ownership reader asks Route.ActivatorOwned; the layout pass never moves a rootfs row"
```

---

### Task 6: The environment contract

**Files:**
- Create: `internal/activator/rootfsenv.go`, `internal/activator/rootfsenv_test.go`
- Test only: Plan 2's `startRootfs` (`internal/activator/rootfs.go`, A6) gets the generation's own socket from `StartGenExe` (D1); this task pins it
- Modify: `internal/activator/prepare.go:71-99`: `RoleWorker` reads no env file (its env is the generation's, Task 9), binds no control listener, and binds its own log listener at `instancectl.WorkerLogSocket(host, name)` (A4; the path Plan 2's `WorkerDropIn` points `StandardOutput=` at)

**Interfaces:**
- Consumes: Plan 2's `rootfsVars(vars map[string]string, sock, dbPath string) map[string]string` (web: `rootfsVars(b.agentOwnedVars(rt, sock+".control", fileEnv, haveControl), sock, dbPath)`, already in `startRootfs`); `agentOwnedVars` (`internal/activator/backend_exec.go:2310`), `cmdVars` (`cmdunit.go:124`), `withVar`.
- Produces:
  ```go
  // workers: Plan 2's rootfsVars with sock = rt.Socket (D1), over the generation's launch file env
  func (b *ExecBackend) rootfsWorkerVars(rt registry.Route, dbPath string, genEnv map[string]string) map[string]string
  // release and carlos run: cmdVars, then CARLOS_SOCKET=rt.Socket (D1); runID and runDir "" for release, which
  // then carries neither CARLOS_RUN_ID nor CARLOS_RUN_DIR
  func (b *ExecBackend) rootfsCmdVars(rt registry.Route, fileEnv map[string]string, dbPath, runID, runDir string) map[string]string
  ```

`CARLOS_SOCKET` and `CARLOS_DB` are set after the file environment, so a tenant's `.env` cannot point them elsewhere. Binary rows are untouched: their argv still carries `--socket` and `--db`, and no composer here runs for them. The environment is never logged.

- [ ] **Step 1: Write the failing tests.** Production-wired: `nestedBackend(t, ctl, unit)` (`internal/activator/unitproc_test.go:126`) with `fakeControl`, a rootfs route, generations on, a `.env` holding `SHOP_MODE=live`, `CARLOS_SOCKET=/tmp/x` and `CARLOS_DB=/x`.

```go
func TestRootfsWebLaunchCarriesTheContract(t *testing.T) {
	// StartGen(ctx, rt, 7, true); read launch.gen.7.json from the instance directory
	env := launchEnvMap(t, dir, instancectl.GenLaunchFileName(7))
	want := map[string]string{
		"CARLOS_SOCKET": genSocket(rt, 7), // the generation's own, not rt.Socket and not the .env's
		"CARLOS_DB":     provision.NestedDBPath(dd, rt.Host),
		"CARLOS_HOST":   rt.Host,
		"SHOP_MODE":     "live",
	}
	// plus CARLOS_CONTROL_SOCKET == genSocket+".control", CARLOS_ADMIN_TOKEN present
}
func TestRootfsCmdVarsFollowTheRunRule(t *testing.T) // CARLOS_SOCKET == rt.Socket; no CARLOS_CONTROL_SOCKET, no CARLOS_PURGE;
	// CARLOS_DB set; release (runID "") carries no CARLOS_RUN_ID or CARLOS_RUN_DIR
func TestRootfsWorkerVarsAreWebVars(t *testing.T)    // every key of the web env with CARLOS_SOCKET == rt.Socket
func TestBinaryLaunchUnchanged(t *testing.T)         // a binary row's launch.run.json argv has --socket and --db; no CARLOS_SOCKET key
func TestWorkerRoleReadsNoSidecarEnv(t *testing.T)   // a planted <host>-sidecar.env is not read by prepare for RoleWorker
```

- [ ] **Step 2:** Run `go test ./internal/activator/ -run 'TestRootfsWebLaunch|TestRootfsCmdVars|TestRootfsWorkerVars|TestBinaryLaunchUnchanged|TestWorkerRoleReadsNoSidecarEnv' -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement the two composers on Plan 2's `rootfsVars`. Plan 2's `StartGenExe` already passes the generation's socket to `startRootfs`; `TestRootfsWebLaunchCarriesTheContract` pins it.
- [ ] **Step 4:** Run Step 2's command. Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add internal/activator/rootfsenv.go internal/activator/rootfsenv_test.go internal/activator/prepare.go
git commit -m "activator: CARLOS_SOCKET and CARLOS_DB for every rootfs process"
```

---

### Task 7: Where a rootfs row may start, and how long its wake may take

**Files:**
- Create: `internal/activator/rootfs_service.go` (this task's half; `rootfs.go` is Plan 2's), `internal/activator/rootfs_gate_test.go`
- Create: `internal/activator/rootfsdb.go`, `internal/activator/rootfsdb_test.go` (D7, Astra R1 finding 8)
- Modify: `internal/activator/activator.go`: `wake` (`:1755`, the ceiling), `doWake` (`:2090`, the gate before step 0.5; after step 2 the served-never-empty check and the placeholder; after step 5 the placeholder's first sync), `begin` (`:1471`, the gate before an entry is made), `serveWakeError` (`:5423`)
- Modify: `internal/activator/backend_unit.go:313` (beside `SplitBackend.SeedPlaced`): `SplitBackend.PlaceRootfsDB` dispatches on `Backing` like it; a side without `rootfsDBPlacer` answers `errNoRootfsDB`
- Modify: `internal/activator/wakeplan.go:381` and `awaitWake` (`activator.go:1592`): `firstWakeBudgetFor(rt)`
- Modify: `internal/host/rollout.go:399`: `svc.ArmRootfs()` once the manager has armed (not in `refuseManaged`, `:210`)

**Interfaces:**
- Consumes: `a.cfg.HostWrites.Enabled`, `a.gens`, `runs.MaxTimeout`, `firstWakeKillReserve` (`wakeplan.go:232`), Plan 2's `rootfsHealthTimeout` (A6).
- Produces:
  ```go
  func (a *Service) ArmRootfs()                    // a.rootfsArmed.Store(true); only internal/host calls it
  func (a *Service) rootfsRefusal(rt registry.Route) error // nil for a binary row; for rootfs:
  	// !registry.ValidRuntime(rt.Runtime) -> errRuntimeUnknown; a.cfg.HostWrites.Enabled -> errRootfsClaim;
  	// !a.gens || !a.rootfsArmed.Load() -> errRootfsUnarmed
  var errRootfsClaim, errRootfsUnarmed, errRuntimeUnknown, errRootfsReplicaMissing error
  func healthBoundFor(rt registry.Route) time.Duration    // rootfsHealthTimeout (120 s) for a rootfs row; spawnHealthTimeout (30 s) otherwise
  func wakeCeilingFor(rt registry.Route) time.Duration    // 5 min; rootfs: 5 min + runs.MaxTimeout
  func firstWakeBudgetFor(rt registry.Route) time.Duration // firstWakeBudget; rootfs: healthBoundFor(rt) + firstWakeKillReserve

  // D7: the empty SQLite database of a rootfs first boot. ExecBackend has it; SplitBackend forwards it.
  type rootfsDBPlacer interface {
  	PlaceRootfsDB(ctx context.Context, rt registry.Route) error
  }
  var errNoRootfsDB = errors.New("activator: this backend cannot place a rootfs instance's database")
  func emptySQLiteDB() ([]byte, error) // built once per process (sync.Once), in a private temp dir the agent owns:
  	// sql.Open("sqlite", path), "PRAGMA busy_timeout=5000", "PRAGMA journal_mode=WAL" (writes page 1), Close, read, remove
  ```

Rules:
- `doWake` and `begin` refuse a rootfs row on `rootfsRefusal` before the lease, the restore or any entry state: `acquires == 0`. The wake's member event is `RFS-3-C12` with the fragment `RFS-3-C13` (claims) or `RFS-3-C14` (unarmed); an unknown runtime logs only (no member can cause it). `serveWakeError` answers these 503 "instance failed to wake" (today's text).
- `errRuntimeUnknown` is also returned for a binary-looking row whose `Runtime` is not valid, so no future value degrades to a binary launch.
- The wake ceiling: a rootfs wake may run its `release` (Task 11), which has its own timeout up to 6 h. The other steps keep their own bounds; the ceiling exists for wedged steps and must not cut a declared migration short.
- The first-wake budget: a planned first wake of a rootfs build gets the rootfs health bound plus the kill reserve, so a 120 s Rails boot is judged on its own bound, not the binary 55 s.
- Served never boots empty (Review Focus 4): after `Restore` reports `fresh` for a rootfs row whose `GoodVersion != ""`, the wake refuses with `errRootfsReplicaMissing` (member event `RFS-3-C15`), gives the lease back and starts nothing, and no placeholder is written. A first boot (`GoodVersion == ""`) proceeds. This check runs before the placeholder below and is not changed by it: the placeholder is only ever written for a row that has never served.
- The placeholder (D7, Review Focus 8): on a rootfs first boot (`fresh`, `GoodVersion == ""`), right after the check above and still under the wake's lease (step 1), before the planner's `release` (Task 11) and before `web`: `PlaceRootfsDB(ctx, rt)` through `rootfsDBPlacer`; a backend without it fails the wake with `errNoRootfsDB` and gives the lease back. A placement error fails the wake the same way (nothing has started). Then `ctx.Err() != nil || !a.wakeAllowed(host)` is checked again, as after `Restore`. A binary row never takes this path: it has its seed and creates its own file.
- `ExecBackend.PlaceRootfsDB`: the database path is the row's nested `DBPath` (Task 4), split with `splitDBPath`. The instance directory is the tenant uid's to write, so the file is written as `placeSeed` writes one (`seedplace.go:373`): `emptySQLiteDB()`'s bytes to `.carlos-db-placeholder.tmp` through `instancefs.OpenBeneath(dir, tmp, O_CREATE|O_EXCL|O_WRONLY, 0o600)`, fsync, pinned by identity (`openSameFile`, `sameFileAt`), `lease.CheckDB` through the descriptor, then `instancefs.RenameBetween` onto the base name, only when nothing is at the base name (an entry there, of any kind, is left alone and logged: `Restore` saw none, so something else made it, and it is never overwritten). The temp name is removed on every path. The SQLite driver never opens a tenant-writable path; it only ever opens the agent's private copy.
- First sync: after step 5's `Replicate`, a wake that placed the placeholder calls `SyncAndWait` on the replica once (the shape of step 5b, `SeedPlaced`), so the replica holds a database before the scheduler can record the build as good. A failed sync logs and does not fail the wake: the replicator keeps trying on its interval and the next sleep's checkpoint uploads it. If neither lands and the local file is later lost, the next wake reads "served, no database, no replica" and refuses (`RFS-3-C15`), which is the safe direction.

- [ ] **Step 1: Write the failing tests** with `fakeBackend` (`internal/activator/activator_test.go:353`):

```go
func TestRootfsWakeRefusedWithClaimsArmed(t *testing.T) // cfg.HostWrites.Enabled: ServeHTTP 503; fb.acquires == 0; event names C13
func TestRootfsWakeRefusedUnarmed(t *testing.T)         // gens on, ArmRootfs not called: same, C14; after ArmRootfs it wakes
func TestBinaryWakeNotGated(t *testing.T)               // a binary hibernating row wakes with neither armed
func TestUnknownRuntimeNeverWakes(t *testing.T)         // Runtime "rootfs-v2", Hibernate true: refused, acquires 0
func TestRootfsWakeCeiling(t *testing.T)                // the ctx fakeBackend.Acquire sees has Deadline >= now+5m+6h for rootfs,
	// and <= now+5m+1s for a binary row
func TestServedRootfsNeverBootsEmpty(t *testing.T)      // restoreFresh true, row GoodVersion "v1": wake error is errRootfsReplicaMissing,
	// fb.starts == 0, fb.releases == 1
func TestFirstRootfsWakeMayBootFresh(t *testing.T)      // restoreFresh true, GoodVersion "": fb.starts == 1, fb.seeds == 0 (no seed for rootfs),
	// fb.placeholders == 1, logged before the start; the rep's SyncAndWait called once after Replicate
func TestServedRootfsPlacesNoPlaceholder(t *testing.T)   // restoreFresh true, GoodVersion "v1": fb.placeholders == 0 (the refusal above, unweakened)
func TestBinaryFreshWakePlacesNothing(t *testing.T)      // binary hibernating row, restoreFresh true: fb.placeholders == 0, the seed runs as today
func TestRootfsPlaceholderFailureStartsNothing(t *testing.T) // PlaceRootfsDB errors: wake fails, fb.starts == 0, lease given back;
	// a backend without rootfsDBPlacer: errNoRootfsDB, same
// internal/activator/rootfsdb_test.go, production-wired: a real ExecBackend (nestedBackend, unitproc_test.go:126), the real
// Restore (restoreReplica, the package var, stubbed over a test bucket directory: a replica is a file copied there), and a
// lease fake whose Replicator.SyncAndWait copies the local database into that directory
func TestPlaceRootfsDBWritesAnEmptySQLiteDatabase(t *testing.T) // file at NestedDBPath, lease.CheckDB passes, journal mode wal,
	// no tables, mode 0600; a planted symlink or file at the base name is left as it was and nothing is written through it
func TestRootfsAppWithoutSQLiteRestarts(t *testing.T)   // Review Focus 8. A web fake that serves and never opens CARLOS_DB:
	// first wake places the placeholder, serves, and the test bucket holds it after the first sync; set GoodVersion "v1";
	// (a) stop and wake again on the same box: the warm file is used, no refusal, no new placeholder;
	// (b) remove the local database (a new box or a lost disk) and wake: Restore restores from the test bucket, not fresh,
	//     the wake serves, no errRootfsReplicaMissing;
	// (c) empty the test bucket too and wake: errRootfsReplicaMissing, nothing started, no placeholder written
```

- [ ] **Step 2:** Run `go test ./internal/activator/ -run 'TestRootfsWakeRefused|TestBinaryWakeNotGated|TestUnknownRuntimeNeverWakes|TestRootfsWakeCeiling|TestServedRootfsNeverBootsEmpty|TestFirstRootfsWakeMayBootFresh|TestServedRootfsPlacesNoPlaceholder|TestBinaryFreshWakePlacesNothing|TestRootfsPlaceholderFailureStartsNothing|TestPlaceRootfsDB|TestRootfsAppWithoutSQLiteRestarts' -count=1` (the production-wired ones need the short `TMPDIR` of the Global Constraints). Expected: FAIL.
- [ ] **Step 3:** Implement; write `RFS-3-C12` to `C15` from the deck and add their ids to the built list.
- [ ] **Step 4:** Run Step 2's command, the restore and seed families the new step sits beside (`go test ./internal/activator/ -run 'Restore|Seed|Fresh' -count=1`), and `go test ./internal/host/ -run 'TestRollout' -count=1`. Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add internal/activator internal/host/rollout.go approved_rootfs_copy_test.go
git commit -m "activator: rootfs rows start only with overlap swaps armed and claims off; first boot places an empty database; never boot empty after serving"
```

---

### Task 8: Residency: always-on nested instances

**Files:**
- Modify: `internal/activator/rootfs_service.go` (residency), `internal/activator/activator.go`: `actEntry` (`:469`, `resident bool`), `Service` (`:1134`, the residency fields), `Start` (`:4417`, the second ticker), `sweepOnce` (`:4644`, the idle exemption), `begin` (the backoff refusal), `wake` (the outcome hook in its final critical section), `finishStop` (`:4344`, the stop hook), `serveWakeError` (`errResidentBackoff`)
- Create: `internal/activator/rootfs_resident_test.go`

**Interfaces:**
- Consumes: `registry.Registry.ResidentInstances` (through `a.due`), Task 7's gate.
- Produces:
  ```go
  type ResidentLister interface{ ResidentInstances() ([]registry.Route, error) } // *registry.Registry satisfies it;
  	// New reads it as a.due.(ResidentLister): a DueStore without it (a test double) has no residents
  var residentPoll = 2 * time.Second       // a var so tests can shrink it
  const residentStartCeiling = 4
  const residentHealthyRun = 60 * time.Second
  func residentBackoff(failures int, jitter float64) time.Duration
  	// failures 1..6 -> 1s<<(failures-1); >=7 -> 60s; times (1 + jitter), jitter in [0, 0.2)
  type residentState struct {
  	failures int
  	retryAt  time.Time
  	starting bool // a proactive wake of this host is in flight
  	restarts int
  	refused  string // "claim" | "unarmed" | "" : logged once per change
  }
  type errResidentBackoff struct{ retryAfter time.Duration }
  func (a *Service) rootfsTick()
  func (a *Service) noteResidentWakeLocked(e *actEntry, err error)
  func (a *Service) noteResidentStopLocked(e *actEntry)
  // Service: residents map[string]*residentState; residentStarting int; residentJitter func() float64
  ```

`rootfsTick` runs on its own `residentPoll` ticker inside the sweeper goroutine `Start` launches, after `<-a.Startup`, so Shutdown's `close(sweepStop); <-sweepDone` (`:5156`) stops it with the sweep. Each tick:

1. Off `a.mu`: `routes, err := lister.ResidentInstances()`. An error logs and ends the tick. It is never read as "no residents": nothing is stopped and nothing forgotten (incomplete discovery is not retirement).
2. Under `a.mu`, return if `a.shuttingDown`. For every awake rootfs entry (resident or not) whose `e.proc.Exited()`: `e.unexpectedExit = true; a.beginStopLocked(e, StopExited)`, the sweep's own crash arm (`:4577`), so a crash is seen within 2 s rather than the sweep's 30. (Task 9 adds worker supervision here.)
3. Forget `a.residents[host]` for hosts no longer listed. For each listed route, in host order, skip when: `a.fences[host] != 0`; any live entry; `a.unprovenWakes[host]` or `a.straySidecars[host]` (the uncertainty latches); `st.starting`; `a.now().Before(st.retryAt)`; `a.residentStarting >= residentStartCeiling` (stop the loop). `rootfsRefusal(rt) != nil` sets `st.refused` and skips, with one log line and one `RFS-3-C12` event per change of `st.refused`. Otherwise make `e := &actEntry{host, route: rt, state: actWaking, ready: make(chan struct{}), resident: true}`, publish it, set `st.starting`, `a.residentStarting++`, and `go a.wake(e)`.

Outcome and stop accounting, both under `a.mu`:
- `noteResidentWakeLocked` (in `wake`'s final critical section, for any wake of a resident row, proactive or by request): a proactive wake clears `starting` and decrements `residentStarting`. A failed wake counts a failure unless the error is `ErrFenced`, `errShuttingDown` or a `rootfsRefusal` error: `failures++`, `retryAt = now + residentBackoff(failures, jitter())`.
- `noteResidentStopLocked` (in `finishStop`, as the entry is forgotten): when `e.stopWhy` is `StopExited` or `StopLeaseLost` it is a failure: if `now.Sub(e.spawnedAt) >= residentHealthyRun` reset `failures` to 0 first; then `failures++`, `restarts++`, `retryAt` as above, and the member event `RFS-3-C11` with the delay. Any other reason (a release cycle, a bounce, retirement, a fence, shutdown) sets `retryAt = now` and counts nothing: a resident is back on the next tick after an adoption or a `carlos restart`.

Requests: `begin`, before it makes an entry for a resident row, answers `&errResidentBackoff{retryAfter}` while `now < st.retryAt`. `serveWakeError` answers it 503 with `Retry-After` (whole seconds, rounded up) and the body `RFS-3-C16`. A request that finds a waking entry coalesces on it as today, so a request and the tick never make two wakes.

Idle: in `sweepOnce`, `hibernates := !e.worker || e.route.Hibernate` gains `if e.route.Resident() { hibernates = false }`. A resident is never stopped for idleness, and the plans idle hook cannot reach it.

What stops a resident, and nothing else does (spec §5.6): its row going away (`RetireExcept`), a fence (maintenance or a move's, which Task 13 makes unreachable), a lost lease (restarted under a fresh lease after the backoff), the agent's shutdown, and the stops it restarts from (crash, release cycle, bounce).

- [ ] **Step 1: Write the failing tests.** `fakeBackend` with a lister seam (`fakeDue` gains `ResidentInstances`), `a.now` faked, `residentPoll` shrunk to 10 ms, `residentJitter` returning 0, `ArmRootfs()` and generations on.

```go
func TestResidentStartsAtBootWithNoRequest(t *testing.T)  // Start, close Startup: fb.starts == 1 within 1 s; no ServeHTTP call made
func TestResidentNeverIdles(t *testing.T)                 // advance a.now by 10*cfg.Idle and sweepOnce: still awake; a hibernating
	// rootfs row in the same service sleeps
func TestResidentCrashBacksOff(t *testing.T)              // proc exits seven times within its first second each time: the next start
	// is held for 1, 2, 4, 8, 16, 32, 60 s of fake time (assert retryAt deltas), never earlier
func TestResidentHealthyRunResetsBackoff(t *testing.T)    // awake 61 s of fake time, then exits: next delay 1 s
func TestResidentRequestsCannotBypassBackoff(t *testing.T) // inside the backoff: ServeHTTP 503, Retry-After >= remaining seconds,
	// fb.starts unchanged
func TestResidentStartCeilingIsFour(t *testing.T)         // ten residents, fb.startGate held: exactly 4 wakes in flight; open the gate:
	// the rest start on later ticks, never more than 4 in flight (sample under a.mu each tick)
func TestResidentRestartsAfterAdoptionAtOnce(t *testing.T) // ConvergeAdopted(host, v2) stops it; the next tick starts it, no backoff
func TestResidentNotRestartedWhenRetiredFencedOrShutDown(t *testing.T) // row gone from the lister: no start; fence held: none until
	// released; Shutdown: none, and the tick has stopped (sweepDone closed)
func TestResidentListingFailureStopsNothing(t *testing.T) // lister errors for 20 ticks: the awake resident keeps its entry and rep
func TestResidentReplicationIsTheActivators(t *testing.T) // the awake resident's rep is the fakeLease's Replicate result
func TestResidentRequestAndTickRaceOneWake(t *testing.T)  // RACE: 50 goroutines ServeHTTP a cold resident while the tick runs every
	// 1 ms; fb.acquires == 1 and fb.starts == 1. Run with -race.
func TestResidentCrashDuringStopIsOneStop(t *testing.T)   // RACE: proc exits while a Bounce stops the entry: one stop, one restart
```

- [ ] **Step 2:** Run `go test ./internal/activator/ -run 'TestResident' -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement to the rules; write `RFS-3-C11` and `RFS-3-C16`, add their ids to the built list.
- [ ] **Step 4:** Run Step 2's command, then `go test -race ./internal/activator/ -run 'TestResidentRequestAndTickRaceOneWake|TestResidentCrashDuringStopIsOneStop' -count=3`, then the families the hooks touch: `-run 'Sweep|Idle|Converge|Bounce|Retire|Shutdown|Wake'`. Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add internal/activator approved_rootfs_copy_test.go
git commit -m "activator: always-on rootfs instances: boot start, crash restart with backoff, four starts at a time, no idle sleep"
```

---

### Task 9: Workers

**Files:**
- Create: `internal/activator/rootfsworkers.go`, `internal/activator/backend_rootfs.go` (worker half), `internal/activator/rootfsworkers_test.go`
- Modify: `internal/activator/activator.go`: `actEntry` (worker fields), `doWake` step 6 (`:2605`, start after the sidecar step), `stop` (`:3982`, workers stopped first), `rootfsTick` (supervision)
- Modify: `internal/activator/opset.go:681` `releasable` (the worker proof), `internal/activator/generations_file.go:177` `entryGenerationsLocked` (worker builds)
- No change to `internal/activator/control.go`: the worker verbs are Plan 2's `RootfsControl` (A4)

**Interfaces:**
- Consumes: A2 (`release.ReadStagedManifest`), A4 (Plan 2's `RootfsControl.StartRootfsWorker`, `StopRootfs`, `WorkerUnitName`, `WorkerLaunchFileName`, `WorkerLogSocket`), Plan 2's `writeRootfsLaunchFor`, `rootfsControl()`, `rootfsTier`; Task 6's `rootfsWorkerVars`, `launchEnvProc` (`unitProc.LaunchEnv`), `waitRoleCgroupEmpty` (`backend_exec.go:1646`).
- Produces:
  ```go
  // The control verbs are Plan 2's activator.RootfsControl (StartRootfsWorker, StopRootfs); no new control interface.
  type RootfsWorkerBackend interface {
  	Processes(id release.StagedIdentity) (map[string]release.Process, error) // A2
  	StartRootfsWorker(ctx context.Context, rt registry.Route, name string, g Gen, genEnv map[string]string) (Proc, error)
  	// (its first call is the egress readiness slot Plan 5 Task 7 fills, before rc.StartRootfsWorker; Astra R2 finding 4)
  	RootfsWorkerGone(ctx context.Context, rt registry.Route, name string) error // RootfsControl.StopRootfs(ctx, host, RoleWorker, 0, name), then the unit's cgroup proven empty
  }
  func workerNames(procs map[string]release.Process) []string // sorted; not web, release or console; ValidWorkerName; at most 4
  type rootfsWorker struct {
  	name                 string
  	proc                 Proc
  	gen                  uint64 // the generation whose build and env it runs
  	started, retryAt     time.Time
  	backoff              time.Duration
  	restarts             int
  	crashLoop, starting  bool
  	startDone            chan struct{}
  }
  type WorkerReport struct{ Name, State string; Restarts int } // State: running | restarting | crash-loop | stopped
  func (a *Service) startRootfsWorkers(ctx context.Context, e *actEntry, rt registry.Route, g Gen) // one StartRootfsWorker per name, off a.mu
  func (a *Service) stopRootfsWorkers(e *actEntry) bool // stop and prove each; false leaves strays
  func (a *Service) rootfsWorkersGone(e *actEntry) bool // re-stop and re-prove the strays; true when none is left
  func (a *Service) RootfsWorkers(host string) []WorkerReport
  // actEntry: rootfsWorkers map[string]*rootfsWorker; strayRootfsWorkers []*rootfsWorker
  ```

Rules:
- **Start after `web` is healthy** (spec §5.4): in `doWake` after step 6, for a rootfs row, on the wake's generation `w.gen`: one `StartRootfsWorker` per name, from that generation's staged image and its launch env (`launchEnvProc`), off `a.mu`, under the wake's context and after `a.wakeAllowed(host)`. A worker that fails to start is not a wake failure (members before bots, the co-spawn rule); it is installed as exited so the tick restarts it. The declaration is read from the build the generation runs, never from the live link. More than 4 names, or an invalid one, starts no worker and logs once; `web` serves.
- **Supervision** in `rootfsTick`, for each awake rootfs entry: a worker whose `proc.Exited()` and that is not `starting` is a crash whatever its exit status (Review Focus 3: a worker's record says it runs). Before a restart its unit is proven gone (`RootfsWorkerGone`); unproven, it moves to `strayRootfsWorkers` and no restart runs beside it. Backoff is the sidecar's (Global Constraints). A worker whose backoff has reached `sidecarRestartMax` is in crash loop: event `RFS-3-C10` once on entry, then `RFS-3-C09` at most once a minute. Every other exit emits `RFS-3-C09`. A start emits `RFS-3-C08`. The restart runs off `a.mu` and re-checks entry identity (`a.entries[host] == e0`) and `e0.state == actAwake` before it installs, the sidecar restart's shape (`activator.go:4823`); a start that lost its entry stops what it started and proves it gone before `startDone` closes.
- **Never takes `web` down:** no worker path calls `beginStopLocked`.
- **Stops first:** in `stop`, before the sidecar co-stop: `a.stopRootfsWorkers(e)` waits each `startDone`, then `proc.Stop` (bounded by `sidecarStopTimeout`) and `RootfsWorkerGone`; unproven ones go to `strayRootfsWorkers`. `releasable` (gens are on for every rootfs row, D2) adds `&& a.rootfsWorkersGone(e)`, which re-stops and re-proves strays, so a stop with an unproven worker stays pending with its lease and replication held, and the sweep retries.
- **Pins:** `entryGenerationsLocked` adds the build of every worker and stray (`genIdentity` of its generation), so root never sweeps an image a worker still runs.
- `RootfsWorkers(host)` reports `running` (proc alive), `restarting` (exited, inside its backoff, below the cap), `crash-loop`, or `stopped` (no awake entry, or not started).

- [ ] **Step 1: Write the failing tests.** Service tests use `fakeBackend` extended with `RootfsWorkerBackend` (a `fakeWorkerBackend` in the test file that records `start <name> gen<N>` and `gone <name>` into the same ordered log `fakeBackend` keeps); backend tests use `nestedBackend` with Plan 2's `fakeControl`, which already implements `RootfsControl`.

```go
func TestRootfsWorkersStartAfterWebHealthy(t *testing.T)  // log order: start(web) ok, then start(jobs), start(mailer); a failed web
	// start starts no worker
func TestRootfsWorkerCrashNeverStopsWeb(t *testing.T)     // jobs exits ten times: entry stays awake, rep not closed, delays 2,4,...,60 s
	// (fake clock), crash-loop event once
func TestCleanExitingWorkerIsRestartedNotParked(t *testing.T) // exit status 0 every time: same as above
func TestRootfsWorkersStopFirstAndProven(t *testing.T)    // Bounce: log order gone(jobs) before stop(web) before rep.Close;
	// with RootfsWorkerGone failing once: stop pending, rep open, lease held; next sweep proves it and finishes the stop
func TestRootfsWorkerStartRacesStop(t *testing.T)         // RACE: a restart blocked inside StartRootfsWorker while Shutdown runs: the
	// started worker is stopped and proven before the lease goes; no worker survives. Run with -race.
func TestTooManyWorkersStartNone(t *testing.T)            // five names: no worker starts, web serves, one log line
func TestRootfsWorkerLaunchIsTheGenerationsEnv(t *testing.T) // backend: StartRootfsWorker got the generation's image (StagedImage path, digest, Process "jobs"), memory_max the rootfs tier; the
	// worker's launch file (A4) has Process "jobs" and env == rootfsWorkerVars over the gen's launch env
func TestWorkerImagePinnedWhileItRuns(t *testing.T)       // generationsSnapshotLocked lists the worker's build while it runs and while stray
func TestRootfsWorkersReport(t *testing.T)                // the four states
```

- [ ] **Step 2:** Run `go test ./internal/activator/ -run 'TestRootfsWorker|TestCleanExitingWorker|TestTooManyWorkers|TestWorkerImagePinned' -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement; write `RFS-3-C08` to `C10`, add their ids to the built list.
- [ ] **Step 4:** Run Step 2's command, `go test -race ./internal/activator/ -run 'TestRootfsWorkerStartRacesStop|TestRootfsWorkersStopFirst' -count=3`, and `-run 'Stop|Sidecar|Releasable|Generations'`. Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add internal/activator approved_rootfs_copy_test.go
git commit -m "activator: rootfs workers start after web is healthy, restart with backoff, stop first and are proven gone"
```

---

### Task 10: The release runner

**Files:**
- Create: `internal/activator/rootfsrelease.go`, `internal/activator/rootfsrelease_test.go`, `internal/activator/rootfs_ctl_harness_test.go`
- Modify: `internal/activator/backend_rootfs.go` (release half), `internal/activator/cmdunit.go` (`StartCmd`'s body becomes `startCmdUnit`, shared; it builds Plan 2's runtime-aware `cmdUnit` for both runtimes, A8), `internal/activator/cmd.go:301` (`cmdHoldsLocked` includes `e.releaseHold`), `internal/activator/activator.go` (`actEntry.releaseHold *cmdHold`)
- Modify: `internal/activator/backend_exec.go:763` (`execLease.SafeUntil`, `execLease.Lost`, beside `Err`)
- Modify: `internal/rolloutwords/words.go` (events), `internal/status/snapshot.go:403` (reason words)

**Interfaces:**
- Consumes: `CmdUnit` (`cmdunit.go:95`), `cmdHold` (`cmd.go:140`), `listenCmdStream`, `runPendingRecord` (`beforeexec.go:319`), `recordBuild` (`beforeexec.go:45`), `withExecGate`/`runExecGate` (`swap.go:391`, `containment.go:57`), `leaseLost`'s shape (`activator.go:357`), `errSwapLeaseLost` (`swapadmit.go:12`), `cmdStopBound` (`cmd.go:68`), `instanceEnvLayer`, `EnsureAdminTokenBeneath`, `ensureInstanceKeyFor`, `replicaKeyGate`, A2, A3, A5, A8 (Plan 2's runtime-aware cmd unit), Task 6's `rootfsCmdVars`; `lease.Held.SafeUntil`/`Lost` and `lease.Replicator.SafeUntil`/`Lost` (`internal/lease/lease.go:227-231`, `:466-470`).
- Produces:
  ```go
  type ReleaseBackend interface {
  	Processes(id release.StagedIdentity) (map[string]release.Process, error)
  	ReleaseEnv(rt registry.Route) (map[string]string, error) // the delivered files a successor would launch with, composed by rootfsCmdVars
  	// StartRelease runs runExecGate(ctx) immediately before CmdRootfs; a refusal there is launchRefused and nothing reached root.
  	// Its first call is the egress readiness slot (Astra R2 finding 4): Plan 5 Task 7 puts b.EgressReady(ctx, rt.Host) there, before
  	// runPendingRecord and runExecGate, so a migration reaches a database granted with this deploy; nothing in this plan.
  	StartRelease(ctx context.Context, rt registry.Route, id release.StagedIdentity, env map[string]string, out io.Writer) (CmdUnit, error)
  }
  // leaseWatch is the held lease a release runs under: the wake's Lease on a cold wake (execLease, before it becomes a
  // replica), e.rep (*lease.Replicator) in an overlap swap. Both production types have it; a lease without it runs no release.
  type leaseWatch interface {
  	Err() error
  	SafeUntil() (time.Time, error)
  	Lost() <-chan struct{}
  }
  func (l *execLease) SafeUntil() (time.Time, error) // l.held.SafeUntil()
  func (l *execLease) Lost() <-chan struct{}         // l.held.Lost()
  func releaseDue(rt registry.Route, id release.StagedIdentity, procs map[string]release.Process) bool
  	// rt.Rootfs() && procs has release.ProcessRelease && !(id.Version == rt.GoodVersion && id.Digest == rt.GoodDigest)
  func releaseTimeout(p release.Process) time.Duration // 600 s when TimeoutSec <= 0; capped at runs.MaxTimeout
  // releaseStopLead is how far ahead of the lease's safety deadline a release is stopped. One StopAndSettle is at most
  // DeadlineControl (30 s) + actStopTimeout (20 s) + two drains (2 x 5 s) = 60 s, so cmdStopBound (2 min) leaves room for a
  // second attempt. A healthy lease never comes this close: LeaseTTL is 15 min, renewed every 5. Vars so tests shrink them.
  var releaseStopLead = cmdStopBound
  var releaseLeaseRecheck = 5 * time.Second // how often the supervisor re-reads SafeUntil
  type ReleaseError struct {
  	Build, Signal string
  	Exit          int
  	TimedOut      bool
  	Took          time.Duration
  }
  func (e *ReleaseError) Error() string // RFS-3-C05, C06 or C07 formatted: the member-facing reason a failed wake carries
  var errReleaseUnproven = errors.New("activator: a release command's unit is not proven stopped")
  var errReleaseNoLease = errors.New("activator: the lease a release would run under cannot report its safety deadline")
  var errReleaseLeaseLost = errors.New("activator: the instance's lease ended while its release command ran")
  	// returned as fmt.Errorf("%w: %w", errSwapLeaseLost, errReleaseLeaseLost): an ownership end (gateNoOwnership), never the build's failure
  func (a *Service) runRelease(ctx context.Context, e *actEntry, rt registry.Route, id release.StagedIdentity, held leaseWatch, gate func() error) error
  	// nil when not due; *ReleaseError; errReleaseUnproven; errReleaseNoLease; the gate's own refusal; the lease-loss error above;
  	// ctx's own error when ctx ended; errSwapBusy when a run holds the cmd unit
  const ( status.ReasonRelease = "release"; status.ReasonReleaseTimeout = "release-timeout" )
  ```

`gate` is the calling site's ownership gate, the one its own exec already passes (Task 11's table names each): it takes `a.mu` itself and answers whether this entry is still the host's, with no fence, no shutdown, the attempt or plan still current, and the site's lease held. `runRelease` adds the lease's deadline to it:

```go
own := func() error {
	if err := gate(); err != nil {
		return err
	}
	if err := held.Err(); err != nil {
		return fmt.Errorf("%w: %v", errSwapLeaseLost, err) // leaseLost's shape over the watch
	}
	until, err := held.SafeUntil()
	if err != nil || time.Until(until) <= releaseStopLead {
		return fmt.Errorf("%w: %w", errSwapLeaseLost, errReleaseLeaseLost)
	}
	return nil
}
```

`runRelease`, in order:
1. `procs := Processes(id)`; not due: return nil. `held == nil`: `errReleaseNoLease`, nothing started (a caller whose `Lease` or `Rep` is not a `leaseWatch` passes nil).
2. `own()`; a refusal returns it and starts nothing. Under `a.mu`: refuse with `errSwapBusy` when `cmdBusyLocked(e)` (a member's run holds the host's one cmd unit); else attach `e.releaseHold = newCmdHold("release", cancel, a.now)` with `starting` set, so every stop path settles it before replication closes (`settleCmds` through `cmdHoldsLocked`) and `RunCmd` starts nothing beside it.
3. `recordBuild(ctx, rt.Host, id.Version)`: the build state names the release's build before it touches the data (settings §4.2). `StartRelease` then runs its egress readiness slot (empty here; Plan 5 Task 7 fills it, Astra R2 finding 4), then `runPendingRecord(ctx)` and `runExecGate(ctx)` immediately before `CmdRootfs`, as the exec seam does, so a cold wake's pending record is written before `release` runs, not at `web`'s exec, and ownership is checked at the last moment before root is asked.
4. Event `RFS-3-C03`. `rctx, trip := context.WithCancelCause(ctx)` with `releaseTimeout(procs[release.ProcessRelease])` over it.
5. `StartRelease(withExecGate(rctx, own), rt, id, ReleaseEnv(rt), out)`: `startCmdUnit` with Plan 2's `writeRootfsLaunchFor(p, RoleCmd, 0, rt.Host, release.ProcessRelease, childEnv(env))` (A3: schema 2, no argv) and `RootfsControl.CmdRootfs(ctx, host, rootfsTier.MemoryMax, stagedImageOf(id, release.ProcessRelease, nil))` (A5); the unit it returns, with or without an error, is Plan 2's runtime-aware `cmdUnit` (A8): it polls `RootfsUnitName(RoleCmd, host)` and stops and proves that unit, never the binary `carlos-instance-cmd@`. `out` is a line writer into the app log sink (`b.logEmitter(rt)`), both streams, at most `runs.MaxOutputBytes`, after which lines are dropped and one diagnostic logged. A `launchRefused` start returns the gate's error with the hold detached: nothing ran.
6. **Lease supervision**, from the moment the unit may run until it is proven gone: a goroutine re-reads `held.SafeUntil()` every `releaseLeaseRecheck` and wakes at once on `held.Lost()`. It trips (`trip(errReleaseLeaseLost)`) when `Lost()` closes, when `SafeUntil` errors, or when `time.Until(until) <= releaseStopLead`, keeping the last `until` it read as the deadline. It uses the real clock, as the lease does (`SafeUntil` is monotonic), not `a.now`.
7. Poll (`unit.Poll`, the 30 s long-poll) until done or `rctx` ends. Then stop and settle whatever happened, through `e.releaseHold.stop` (so a stop path settling the same hold joins one attempt), with the reason `StopLeaseLost` after a trip. After a trip the settle is retried until it is proven or the deadline from step 6 passes; otherwise it is bounded by `cmdStopBound`. A failed settle is `errReleaseUnproven` (wrapped with `errSwapLeaseLost` after a trip), and the hold stays attached so the entry's next stop retries it.
8. Results, in this order: a trip is the lease-loss error, whatever the unit's exit (a release that exited 0 on a box that no longer holds the lease is not success), with event `RFS-3-C29` once the unit is proven gone, and never a `ReleaseError`; `ctx` itself ended (a fence, a stop, shutdown): `ctx.Err()`, no event, never a build failure; exit 0: event `RFS-3-C04`, nil; non-zero, a signal, or the timeout: `*ReleaseError` and its event.
9. Detach the hold once settled; stop the supervisor.

The callers (Task 11) treat the lease-loss error as they treat `errSwapLeaseLost` today: an overlap abandons (`stepResult`, `swap.go:229`); a wake fails and gives the lease back only when the unit was proven gone, and otherwise leaves it to its TTL (`w.stopOutcome.uncertain`, as `ErrSeedUnproven` does).

- [ ] **Step 1: Write the failing tests.** The backend half goes through the real control handler, not a scripted fake (Astra R1 finding 1): `rootfsCtlHarness` in `rootfs_ctl_harness_test.go` serves a real `instancectl.Server` (`Handler()`, `server.go:306`) on a unix socket under the short `TMPDIR`, with `PeerOK` returning nil; `Systemctl` a fake keyed by unit name (each unit's `show` answer, and `start`/`stop` recorded in order and changing that unit's state); `CgroupRoot` a fixture tree whose `cgroup.events` per unit the test sets; `OptDir` with build B staged at `release.VersionPath` and its root-written staged manifest (Plan 2's rootfs server fixture shape); `HostApp` answering the row's account and app; `ExeRoot` and `DropInDir` under `t.TempDir()`. The `ExecBackend` is `nestedBackend` with `Control: instancectl.NewClient(sock)` and `CgroupEvents` reading the same fixture tree. The binary `carlos-instance-cmd@<host>.service` exists in no answer: `show` reports it with no invocation and inactive, and its cgroup is absent, so a test passes only if every poll, stop and proof names the rootfs unit. The Service half uses `fakeBackend` implementing `ReleaseBackend`, with `fakeLease` and `fakeRep` implementing `leaseWatch` (a `lost` channel the test closes, an `until` the test sets or advances).

```go
func TestReleaseDue(t *testing.T)                        // table: rootfs, B != good: due; B == good (version and digest): not;
	// same version, other digest: due; no release process: not; binary row: not
func TestReleaseTimeoutBounds(t *testing.T)              // 0 -> 600 s; 120 -> 120 s; 7 h -> 6 h
// backend half, rootfsCtlHarness
func TestReleaseRunsInTheCmdUnitFromTheNewImage(t *testing.T) // systemctl log starts carlos-instance-rootfs-cmd@<host>; root's resolved
	// launch names B's path and digest and Process "release", never the live link's; launch.cmd.json has Process "release",
	// CARLOS_DB nested, CARLOS_SOCKET == rt.Socket, no CARLOS_CONTROL_SOCKET; the build state names B before the /cmd request
func TestReleasePollsTheRootfsCmdUnit(t *testing.T)      // the rootfs cmd unit active/running under the started invocation, no binary
	// cmd unit: three successive Polls answer CmdRunning, never CmdGone; flip it to inactive, Result exit-code, ExecMainStatus 3:
	// Poll answers CmdDone with Status "3"
func TestReleaseStopProvesTheRootfsCmdUnitGone(t *testing.T) // StopAndSettle: the log has "stop carlos-instance-rootfs-cmd@<host>.service"
	// and no "stop carlos-instance-cmd@"; with the rootfs unit's cgroup.events "populated 1" the settle fails although the binary
	// unit's cgroup is absent; after "populated 0" the next attempt proves it
func TestReleaseExitNonZero(t *testing.T)                // the rootfs unit exits with status 3: *ReleaseError{Exit: 3}; event C05;
	// one stop of the rootfs unit
func TestReleaseTimesOut(t *testing.T)                   // the rootfs unit stays running past a shrunk timeout: TimedOut, stop sent to
	// the rootfs unit and its cgroup proven empty, event C07
func TestReleaseUnprovenKeepsTheHold(t *testing.T)       // the rootfs unit's cgroup stays populated: errReleaseUnproven; e.releaseHold still set
func TestReleaseExecGateRefusesAtTheLastMoment(t *testing.T) // the gate flips to refusing after step 2: launchRefused, no /cmd request
	// in the log, the hold detached, the gate's error returned
func TestReleaseOutputReachesTheAppLog(t *testing.T)     // lines the unit writes to both streams reach the fake EventSink's App lines;
	// past the cap they stop
// Service half, fakeBackend
func TestReleaseRefusedWhileARunHoldsTheUnit(t *testing.T) // e.cmd set: errSwapBusy, StartRelease never called
func TestReleaseGatedOnOwnership(t *testing.T)           // table, StartRelease never called in each: the site gate refuses (entry
	// superseded, fence raised, shutdown); held.Err set; SafeUntil less than releaseStopLead ahead: errors.Is(err, errSwapLeaseLost); no event
func TestReleaseNeedsAWatchableLease(t *testing.T)       // held nil: errReleaseNoLease, nothing started
func TestReleaseStopsOnLostLease(t *testing.T)           // close fakeLease.lost while the release polls: the hold's stop runs with
	// StopLeaseLost and is proven before until; errors.Is(err, errSwapLeaseLost) and errors.Is(err, errReleaseLeaseLost); no
	// ReleaseError; event C29 after the proof
func TestReleaseStopsBeforeTheSafetyDeadline(t *testing.T) // renewals stall: lost never closes, until frozen at now+lead+300ms, with
	// releaseStopLead 200 ms and releaseLeaseRecheck 10 ms: the stop starts by until-lead+recheck and is proven before until
func TestReleaseKeepsRunningWhileTheLeaseRenews(t *testing.T) // until advanced by 1 s every 20 ms (lead 200 ms): the release runs to
	// exit 0 unstopped, event C04, nil
func TestReleaseLeaseLossUnprovenLeavesTheHold(t *testing.T) // lost closes, every settle fails until past until: errReleaseUnproven and
	// errSwapLeaseLost both match; the hold stays attached; no C29
func TestReleaseLeaseLossRacesExit(t *testing.T)         // RACE: lost closes as the unit reports done with status 0: one settle,
	// the result is the lease-loss error, never nil. Run with -race.
func TestStopSettlesARunningRelease(t *testing.T)        // RACE: Bounce while the release polls: the release unit is stopped and settled
	// before rep.Close (ordered log); RunCmd during the release starts no unit. Run with -race.
```

- [ ] **Step 2:** Run `go test ./internal/activator/ -run 'TestRelease|TestStopSettlesARunningRelease' -count=1` under the short `TMPDIR`. Expected: FAIL.
- [ ] **Step 3:** Implement; write `RFS-3-C03` to `C07` and `RFS-3-C29`, add their ids to the built list.
- [ ] **Step 4:** Run Step 2's command, `go test -race ./internal/activator/ -run 'TestStopSettlesARunningRelease|TestReleaseLeaseLossRacesExit|TestReleaseStopsOnLostLease' -count=3`, and the cmd families (`-run 'Cmd|RunCmd'`), which the `startCmdUnit` refactor touches. Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add internal/activator internal/rolloutwords internal/status approved_rootfs_copy_test.go
git commit -m "activator: the rootfs release command runs in the rootfs cmd unit from the new image, supervised by the instance's lease"
```

---

### Task 11: Release at deploy and at wake; workers handed over in an overlap

**Files:**
- Modify: `internal/activator/swap.go`: `swapOverlap` between step 3a's `admit` (`:546`) and step 3's `spawnSuccessor` (`:554`), so the release passes the same attempt gate (`:541`) the successor does, and the successor's own gate runs again after it; step 8 (`:683`)
- Modify: `internal/activator/swaphold.go:352` `startPinnedChecked`
- Modify: `internal/activator/wakeplan.go:370` `spawnPlanned`
- Modify: `internal/activator/activator.go` `doWake` step 4 (`:2391`, the identity branch) and its start-error switch
- Modify: `internal/rollout/events.go:36` `reasonWord`; `internal/rolloutwords/words.go` (`reasons`)
- Create: `internal/activator/rootfs_deploy_test.go`, `internal/rollout/rootfs_reason_test.go`

**Interfaces:**
- Consumes: Task 10's `runRelease`, `leaseWatch`, `ReleaseError`, `errReleaseUnproven`, `errReleaseLeaseLost`, `errReleaseNoLease`; Task 9's `stopRootfsWorkers`, `startRootfsWorkers`; each site's existing ownership gate: `swapOverlap`'s attempt gate (the `memberCurrentLocked` closure of step 3a, `swap.go:541`, which it hands `spawnSuccessor`), `startPinnedChecked`'s `gate` (`swaphold.go:353`), `planGate(ctx, e, lease, plan, plan.Boot)` (`wakeplan.go:144`), and for `doWake`'s pinned branch `leaseLost(lease)` then `a.wakeOwned(ctx, e)`.
- Produces:
  ```go
  func (a *Service) handOverRootfsWorkers(e *actEntry) // stop and prove the old set, then start the set of e.gen
  // SwapResult.Reason for a release failure: "release: " + err.Error(), or "release timed out: " + err.Error()
  ```

Where `release` runs, under which lease and gate, and what its failure means:

| path | where | lease (`held`) and `gate` | failure |
|---|---|---|---|
| overlap swap (awake row, a new build) | `swapOverlap`, after the member is registered, the build published and step 3a's checks passed, before step 3's spawn: `a.runRelease(mctx, e, rt, genIdentity(m.gen), watchOf(e.rep), gate)` | the incumbent's replica `e.rep` (a `*lease.Replicator`); the attempt gate the successor's spawn passes | `dropMember`; a cancelled or stale error, and the lease-loss error, abandon through `stepResult` (`errSwapLeaseLost` is already there, `swap.go:229`); otherwise `failSwap` with the reason above and `Executed` true. The incumbent was never touched (C8). `errSwapBusy` abandons, and the scheduler retries after its deferral |
| hold swap | `startPinnedChecked`, after its gate, before `startPinnedAt` | the wake's `lease`; its `gate` | the old build is already stopped; `markPinExec(e)` when the release ran, so the hold reports down, as a hold build that ran and failed does today. The lease-loss error is the gate's NoOwnership refusal, as `leaseLost(lease)` there already is |
| planned wake (asleep row, or a resident's restart, scheduler choosing B) | `spawnPlanned`, after `checkPlan` and before `healthBy` is computed, on `plan.Boot`; `healthBy` is then measured from the release's end | the wake's `lease`; `planGate(ctx, e, lease, plan, plan.Boot)` | treated as B failing at its start: `executed` and `crashed` include `*ReleaseError`, so a first wake with a fallback boots the good build and records B's failure (`w.failed`, `w.fellBack`). The lease-loss error is not B's failure: it is gateNoOwnership like every `planGate` refusal, nothing more is started, and no fallback runs |
| other wakes with a pinned identity | `doWake`, right before the `ib != nil` branch, on `id` | the wake's `lease`; `leaseLost(lease)` then `a.wakeOwned(ctx, e)` | the wake fails with the error |

`watchOf(x any) leaseWatch` is `x.(leaseWatch)` or nil (and `runRelease` then refuses with `errReleaseNoLease`); the cold-wake sites pass `watchOf(lease)`. On a cold wake the entry is `actWaking`, which the sweep's lease check never visits (`activator.go:4563`), so Task 10's supervisor is the only thing watching the lease while the migration runs; in a swap the sweep also sees a lost `e.rep` and begins a `StopLeaseLost` stop, whose `settleCmds` joins the same hold's settle.

In `doWake`'s start-error switch, `errReleaseUnproven` (with or without the lease-loss error) leaves the lease to its TTL (as `ErrSeedUnproven` does, `activator.go:2376`): the unit may still write the database. The lease-loss error with the unit proven gone gives the lease back (`giveBack`, which a lost lease answers harmlessly) and starts nothing after it: no `web`, no fallback, no worker. Restart and config attempts re-run the serving build, which is the good build, so `releaseDue` is false (D3). A rootfs row is never seeded (D5), so on a first boot `release` runs after the restore and the placeholder (Task 7) and before `web`. A release stopped by lease loss leaves `GoodVersion` unchanged, so the next attempt, on whichever box then holds the lease, runs it again.

Every site in the table reaches root through `StartRelease`, so each `release` waits for the bounded egress readiness pass first once Plan 5 lands (its slot, Task 10 step 3; Astra R2 finding 4): a release that migrates a database granted with this deploy finds it open, and is never failed for a connection the periodic pass had not opened yet. Workers (`StartRootfsWorker`, Task 9) and `carlos run` (the rootfs `StartCmd`, Task 12) carry the same slot before their root call.

`reasonWord` answers `status.ReasonReleaseTimeout` for a reason starting `release timed out` and `status.ReasonRelease` for one starting `release`, before its other arms (`exited` would otherwise match `ReasonExit`). `rolloutwords.Reason` renders them as `RFS-3-C01` and `C02`, so the existing `swap.failed` event and the REASON column say why without new code.

Worker handover (spec §5.2): at step 8, beside `replaceSidecar`, `a.handOverRootfsWorkers(e)`. By then the new `web` has passed its health check and is serving. It stops and proves every worker of the retiring generation, then starts the new generation's set. A worker it cannot prove stays stray and the new set waits; the tick starts it once every stray is proven. A config attempt with the same build hands over too, so workers pick up new config. Two worker sets never run at once.

- [ ] **Step 1: Write the failing tests** on the existing swap fixtures (`internal/activator/swap_fixture_test.go`), with `fakeBackend` implementing Tasks 9 and 10's interfaces and an ordered event log:

```go
func TestOverlapReleaseFailureKeepsTheIncumbent(t *testing.T) // incumbent gen 1 on A; attempt B, release exits 1: SwapFailed,
	// Reason has prefix "release", Executed true; StartStaged never called; e.gen.N == 1; the incumbent's proc not stopped;
	// AppSocket unchanged; workers of gen 1 untouched
func TestOverlapReleaseTimeoutKeepsTheIncumbent(t *testing.T) // same with a timeout; Reason prefix "release timed out"
func TestOverlapRunsReleaseBeforeTheSuccessor(t *testing.T)  // log: release(B) done, then StartStaged(B), then switch
func TestOverlapAbandonsWhileARunIsOpen(t *testing.T)        // e.cmd set: SwapAbandoned, no release, no spawn
func TestHoldReleaseFailureIsDown(t *testing.T)              // ModeHold: old stopped, release fails: SwapDown, pinExec true
func TestAsleepRowRunsReleaseBeforeServing(t *testing.T)     // hibernating rootfs row, plan boots B (not good): release then Start;
	// a request waiting on the wake is proxied only after Start
func TestFirstWakeReleaseFailureFallsBack(t *testing.T)      // planned first wake, fallback A: release(B) fails; A boots, w.fellBack,
	// B's failure is handed to OnGen
func TestRestartDoesNotRerunRelease(t *testing.T)            // CauseRestart onto the good build: no release
func TestReleaseRerunsAfterInterruptedWake(t *testing.T)     // the wake is cancelled while release polls (Shutdown): the unit settled,
	// GoodVersion unchanged; a new Service over the same registry runs release(B) again before Start
func TestColdWakeReleaseStopsOnLeaseLoss(t *testing.T)       // Review Focus 6. Hibernating rootfs row, plan boots B; fakeLease.lost
	// closed while release(B) polls (the entry is actWaking, so no sweep helps): the release unit is stopped and proven before
	// fakeLease's until; the wake fails with errSwapLeaseLost; fb.starts == 0 (no web, no fallback A), no worker started; no
	// ReleaseError and no OnGen failure for B; the ordered log has settle(release) before release-lease; GoodVersion unchanged
func TestColdWakeReleaseStallsBeforeTheDeadline(t *testing.T) // same row, renewals stall (until frozen, lost never closes, shrunk lead):
	// stopped and proven before until; same outcome
func TestColdWakeReleaseLeaseLossUnprovenKeepsTheLease(t *testing.T) // the settle never proves: the wake fails, the lease is not
	// released (w.stopOutcome.uncertain), the hold stays on the entry for the next stop
func TestSwapReleaseStopsOnLeaseLoss(t *testing.T)           // Review Focus 6. Incumbent gen 1 on A, attempt B; fakeRep.lost closed while
	// release(B) polls: release unit proven before until; SwapAbandoned (not SwapFailed), StartStaged never called, no C05..C07
	// event, C29 once; the next sweep stops the incumbent with StopLeaseLost (today's arm) and its settleCmds finds the hold proven
func TestSwapReleaseLeaseLossRacesTheSweep(t *testing.T)     // RACE: fakeRep.lost closed and sweepOnce run at once: one settle attempt
	// for the release hold (cmdHold.stop joins it), the incumbent stopped once, rep.Close after the proof. Run with -race.
func TestReleaseRefusedWhenOwnershipEndsBeforeItStarts(t *testing.T) // each site: a fence raised (overlap: the attempt superseded)
	// between admission and runRelease: no StartRelease, the site's NoOwnership outcome
func TestOverlapHandsOverWorkersNeverTwoSets(t *testing.T)   // RACE: timeline of worker starts/stops with generation: every gen-1 stop
	// precedes every gen-2 start, and gen-2 starts follow the successor's health; with one gen-1 worker unproven, no gen-2 worker
	// starts until a tick proves it. Run with -race.
// internal/rollout/rootfs_reason_test.go
func TestReasonWordRelease(t *testing.T)                     // "release: the release command of build v2 exited with status 1" ->
	// ReasonRelease; "release timed out: ..." -> ReasonReleaseTimeout; existing words unchanged
```

- [ ] **Step 2:** Run `go test ./internal/activator/ -run 'TestOverlapRelease|TestOverlapRunsRelease|TestOverlapAbandonsWhileARun|TestHoldReleaseFailure|TestAsleepRowRunsRelease|TestFirstWakeReleaseFailure|TestRestartDoesNotRerunRelease|TestReleaseRerunsAfterInterruptedWake|TestColdWakeRelease|TestSwapRelease|TestReleaseRefusedWhenOwnershipEnds|TestOverlapHandsOverWorkers' -count=1` and `go test ./internal/rollout/ -run TestReasonWordRelease -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement to the table; write `RFS-3-C01` and `C02`, add their ids to the built list.
- [ ] **Step 4:** Run Step 2's commands, `go test -race ./internal/activator/ -run 'TestOverlapHandsOverWorkers|TestSwapReleaseLeaseLossRacesTheSweep' -count=3`, and the swap and wake-plan families (`-run 'Swap|Hold|Planned|FirstWake|Overlap'`, and `go test ./internal/rollout/ -run 'Reason|Scheduler' -count=1`). Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add internal/activator internal/rollout internal/rolloutwords approved_rootfs_copy_test.go
git commit -m "rootfs: release gates every move onto a new build; a failure keeps the incumbent; workers handed over after the switch"
```

---

### Task 12: `carlos run` on rootfs rows, and `--version`

**Files:**
- Modify: `internal/activator/cmdunit.go` `StartCmd` (`:172`), `CmdSpec` (`:38`); `internal/activator/cmd.go` `RunCmd` (`:449`); `internal/activator/generations_file.go:177` (a run's build pinned)
- Modify: `internal/runs/runs.go` (`Meta`, `Request`, `RefusedVersion`); `internal/console/apiruns.go` (`runClassRefusal` `:55`, the version check beside `runMetaRefusal`); `internal/host/runexec.go:78` (`runResultForLaunch`, the spec's `Build`), `internal/host/runevents.go:65` (`runRefusedWords`); `run.go` (`:28` usage, `:64` the flag, `:697` `runExit`)
- Modify: `docs/site/cli.md` (the `carlos run` section, `:581`)
- Create: `internal/activator/rootfs_cmd_test.go`, `internal/console/apiruns_rootfs_test.go`; tests in `run_test.go`, `internal/host/runexec_test.go`

**Interfaces:**
- Consumes: Task 6's `rootfsCmdVars`, A3, A5, A8 (Plan 2's runtime-aware cmd unit), Task 10's `startCmdUnit` and `rootfsCtlHarness`, `ExecBackend.BuildIdentity` (`backend_exec.go:1809`), `release.GetManifest` (`internal/release/release.go:710`).
- Produces:
  ```go
  // activator.CmdSpec.Build string: "" runs the serving generation's build (today); a version runs that staged build
  var ErrCmdVersion = errors.New("activator: the build named for a run is not staged on this box")
  // runs.Meta.Version, runs.Request.Version string `json:"version,omitempty"`; const runs.RefusedVersion = "version"
  ```

Rules:
- `StartCmd` on a rootfs row (its first call is the egress readiness slot Plan 5 Task 7 fills, before `CmdRootfs`; Astra R2 finding 4): the tenant launch file is Plan 2's schema 2 with `Process: "cmd"` and no argv; the argv is `spec.Args` as given (no live-link prefix), sent to root as `StagedImage.Argv` through `RootfsControl.CmdRootfs(ctx, host, rootfsTier.MemoryMax, stagedImageOf(id, "", spec.Args))` (A3, A5); env `rootfsCmdVars(rt, spec.genEnv, p.dbPath, spec.RunID, spec.RunDir)`; the image identity is required (a rootfs command always names its image; none refuses with `errNoCmdExe`). The `CmdUnit` it returns, on success and on a failed start alike, is Plan 2's runtime-aware unit (A8, through Task 10's `startCmdUnit`): `RunCmd`'s `Poll`, its `Stop`, `interruptCmdsLocked`, `settleCmds` and the sweep's `retryCmdSettlesLocked` all reach `RootfsUnitName(RoleCmd, host)` and prove that unit's cgroup empty, never the binary cmd unit's (Astra R1 finding 1). A binary row is unchanged.
- `RunCmd` with `spec.Build != ""`, at the point it sets `spec.serving` (`cmd.go:600`): `id, err := b.BuildIdentity(rt, spec.Build)`; an error ends the run before anything starts with `ErrCmdVersion` (wrapped). Otherwise `spec.serving = stagedExeOf(id)` (a rootfs row's `StartCmd` turns that identity into `stagedImageOf`), `h.build = id`, and `recordBuild` names `spec.Build`, which is the build about to touch the data. The environment stays the serving generation's (merge ruling M3). `entryGenerationsLocked` adds `h.build` for every hold not proven settled, so the sweep keeps the image until the run ends. This works for binary rows too: `CmdExe` already mounts a staged binary.
- Console: `runClassRefusal` passes a rootfs record that does not hibernate (`rec.Runtime == provision.RuntimeRootfsV1`), and keeps the fleet refusal for every record (D4): a `carlos run` on a fleet box is refused with today's sentence until Plan 6 Task 16 carries it over the box-dials-the-console door (R7), and that task removes the fleet arm. The CLI page says so (RFS-3-C28). With `meta.Version != ""`: `release.ValidVersion` or 400 `RFS-3-C19`; `release.GetManifest(ctx, store, acct, app, version)` not found, 409 `RFS-3-C20`; written to `request.json`'s `Version` and the `run-start` audit row's version.
- Box: the runs worker sets `CmdSpec.Build = req.Version`. `runResultForLaunch` maps `ErrCmdVersion` to `Result{Refused: runs.RefusedVersion, Detail: req.Version}`; `runRefusedWords` says `RFS-3-C22`; the CLI's `runExit` prints `RFS-3-C21` with `r.Detail` and exits 3.
- CLI: `--version <build>` (help `RFS-3-C17`), sent as `meta.version`; the usage line becomes `RFS-3-C18`.
- With claim control armed `RunCmd` already refuses (`ErrCmdClaim`, `cmd.go:450`); nothing changes there.

- [ ] **Step 1: Write the failing tests:**

```go
// internal/activator/rootfs_cmd_test.go
func TestRootfsCmdRunsArgsInTheImage(t *testing.T)  // rootfsCtlHarness: the /cmd request carries StagedImage.Argv == spec.Args (no /opt/carlos/live
	// prefix) and the serving image, and the systemctl log starts carlos-instance-rootfs-cmd@<host>; launch.cmd.json is schema 2
	// with Process "cmd" and no Argv; env has CARLOS_SOCKET == rt.Socket and CARLOS_RUN_ID
func TestRootfsRunPollsAndStopsTheRootfsUnit(t *testing.T) // Review Focus 7. rootfsCtlHarness, the run started through Service.RunCmd
	// on an awake rootfs entry, no binary cmd unit: the handle's Poll answers CmdRunning while the rootfs unit runs and CmdDone
	// with its status after it exits; Stop sends "stop carlos-instance-rootfs-cmd@<host>.service" (never "stop carlos-instance-cmd@")
	// and is unproven while the rootfs unit's cgroup is populated; a Bounce during the run keeps the stop pending, lease and
	// replica held, until the rootfs cgroup empties
func TestRunVersionRunsTheNamedBuild(t *testing.T)  // RunCmd with Build "v2" staged: CmdRootfs (CmdExe for a binary row) got v2's path and digest, env the
	// serving generation's; generations snapshot lists v2 until settled
func TestRunVersionNotStagedIsRefused(t *testing.T) // Build "v9": errors.Is(err, ErrCmdVersion); no unit started
// internal/console/apiruns_rootfs_test.go
func TestRunDoorAdmitsRootfsResident(t *testing.T)  // rootfs record, hibernate false, platform region: 202
func TestRunDoorStillRefusesFleet(t *testing.T)     // rootfs record on fleet/pi: 409, today's message
func TestRunDoorVersionChecks(t *testing.T)         // "v 1": 400 C19; unknown build: 409 C20; known: 202 and request.json Version
// internal/host/runexec_test.go
func TestRunResultForVersionRefusal(t *testing.T)   // Refused "version", Detail the build
// run_test.go
func TestRunVersionFlag(t *testing.T)               // --version v2 reaches meta.Version; runExit for RefusedVersion: exit 3 and C21
```

- [ ] **Step 2:** Run the four packages' tests with `-run` on these names (the activator ones under the short `TMPDIR`: the harness binds a unix socket). Expected: FAIL.
- [ ] **Step 3:** Implement; write `RFS-3-C17` to `C22`, `C26`, `C27`, `C28` (the `docs/site/cli.md` paragraphs; C28 is the fleet sentence Plan 6 Task 16 strikes, after the section's existing paragraph on hibernating instances), and add their ids to the built list.
- [ ] **Step 4:** Run Step 2's commands, plus `go test . -run 'TestRun|TestDocsite' -count=1` and `go test ./internal/docsite/ -count=1`. Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add internal/activator internal/runs internal/console internal/host run.go run_test.go docs/site/cli.md approved_rootfs_copy_test.go
git commit -m "carlos run: rootfs rows run in their image; --version runs a staged build"
```

---

### Task 13: Moves refuse rootfs rows

**Files:**
- Modify: `internal/provision/runtime.go` (`RootfsMoveError`, `rootfsMoveRefusal`); `internal/provision/provision.go` (`SetRecordRegion` `:918`, `MoveRequest` `:1291`, `MoveStartTransition` `:1328`); `internal/provision/offline_move.go:157`
- Modify: `internal/console/seedmove.go` (`refuseRootfsMove`, `placeRootfsBlock`, `rootfsMoveConflict`); the callers `apiinstancemove.go:410`, `:566`, `apiinstancemove_offline.go:487`, `fleets.go:622`, `:713`
- Create: `internal/provision/rootfs_move_test.go`, `internal/console/rootfs_move_test.go`

**Interfaces:**
- Produces:
  ```go
  type RootfsMoveError struct{ Host string } // wraps ErrMoveConflict, as SeedMoveError does (seed.go:320)
  func rootfsMoveRefusal(rec *Record) error  // non-nil for a rootfs record; called beside each seedMoveRefusal
  func (s *Server) refuseRootfsMove(w http.ResponseWriter, rec *provision.Record) bool // 409 RFS-3-C23
  func placeRootfsBlock(ctx context.Context, st release.Store, acct, app string) (bool, error) // any rootfs record of the app
  func rootfsMoveConflict(err error) string  // RFS-3-C24 for a RootfsMoveError met under a CAS, "" otherwise
  ```

`SetRecordRegion` refuses only when the region changes, so a placement that leaves a rootfs instance where it is still succeeds. `carlos apps place` refuses before it writes the app's placement when any record of the app is rootfs (`placeRootfsBlock`, read as `placeSeedBlock` reads, `seedmove.go:43`), so no placement is left half-applied. The box already refuses a nested row (`routeRefusal`, `internal/host/movesphase1.go:675`); this makes the refusal early and says why.

- [ ] **Step 1: Write the failing tests:**

```go
func TestMoveTransitionsRefuseRootfs(t *testing.T)    // MoveRequest, MoveStartTransition, OfflineStage: errors.As(err, *RootfsMoveError),
	// errors.Is(err, ErrMoveConflict); record unchanged
func TestSetRecordRegionRefusesARootfsMove(t *testing.T) // other region: refused; same region: nil
func TestMoveDoorsRefuseRootfs(t *testing.T)          // POST .../move and the offline door: 409 with C23, no record write
func TestPlaceRefusesAnAppWithRootfsInstances(t *testing.T) // 409 C24 before the app placement is written (store read-back unchanged)
```

- [ ] **Step 2:** Run `go test ./internal/provision/ -run 'TestMoveTransitionsRefuseRootfs|TestSetRecordRegionRefusesARootfsMove' -count=1` and `go test ./internal/console/ -run 'TestMoveDoorsRefuseRootfs|TestPlaceRefusesAnAppWithRootfs' -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement; write `RFS-3-C23` and `C24`, add their ids to the built list.
- [ ] **Step 4:** Run Step 2's commands and the move families (`-run 'Move|Place|Offline'` in both packages). Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add internal/provision internal/console approved_rootfs_copy_test.go
git commit -m "moves: refuse rootfs instances at every move door and at carlos apps place"
```

---

### Task 14: Worker states in the rollout report

Plan 4 renders runtime and workers in the CLI and reads them from the rollout report (its D3). This task produces exactly the shape Plan 4 names; the release failure needs no field (Task 11's reason words).

**Files:**
- Modify: `internal/status/snapshot.go:322` (`HostRollout.Workers`, `WorkerState`)
- Modify: `internal/rollout/manager.go:30` (`Activator` gains `RootfsWorkers`), `internal/rollout/status.go:19` (filled per host), `internal/rollout/fake_test.go` (the fake gains the method)
- Create: `internal/rollout/rootfs_status_test.go`

**Interfaces:**
- Consumes: Task 9's `Service.RootfsWorkers`.
- Produces (Plan 4's D3, verbatim):
  ```go
  type WorkerState struct {
  	Name     string `json:"name"`
  	State    string `json:"state"` // running | restarting | crash-loop | stopped
  	Restarts int    `json:"restarts,omitempty"`
  }
  // HostRollout.Workers []WorkerState `json:"workers,omitempty"`
  // rollout.Activator: RootfsWorkers(host string) []activator.WorkerReport
  ```

`Manager.Status` asks the activator after it has released every scheduler lock, in the same pass that asks `Current` and `Owns` (`askActivator`, the lock order its doc states). A binary host reports no `workers` key.

- [ ] **Step 1: Write the failing test:**

```go
func TestRolloutReportCarriesWorkers(t *testing.T) // fake activator answers two workers for a rootfs host: Status().Hosts[host].Workers
	// has both, in name order; a binary host's JSON has no "workers" key
```

- [ ] **Step 2:** Run `go test ./internal/rollout/ -run TestRolloutReportCarriesWorkers -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run Step 2's command and `go test ./internal/rollout/ -run 'Status' -count=1`. Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add internal/status internal/rollout
git commit -m "rollout: the box reports each rootfs instance's worker states"
```

---

### Task 15: The rootfs rollback floor in `carlos system apply`

Spec §5.6's version floor has two halves: the console never places a rootfs row on a box that does not report `rootfs_ready` (Plans 2 and 4), and a box that has rootfs rows never installs a platform release that cannot run them. This is the second half, box side, in the shape of the layout floor (`internal/host/systemapply.go:525`).

**Files:**
- Modify: `internal/host/systemapply.go` `install` (`:493`, after the layout guard)
- Create: `internal/host/systemapply_rootfs_test.go`

**Interfaces:**
- Consumes: the candidate's staged unit set (`newUnits`, `:506`), `openSystemRegistry` (`:176`).
- Produces:
  ```go
  const rootfsInstanceUnit = "carlos-instance-rootfs@.service" // the contract's template name
  func rootfsRowsPresent(reg *registry.Registry) ([]string, error) // hosts whose row has Runtime != "", sorted
  const systemApplyRootfsRefusal = "<RFS-3-C25>"
  ```

When the candidate's units lack `rootfsInstanceUnit` and the registry has a rootfs row, the apply is refused before the journal (`errSystemRefused`, the layout guard's wrapping), naming the hosts. A registry that will not open or list is itself the reason, as `layoutReversalReasons` treats it (`:1241`). The console's refusal to move the platform channel below the first rootfs release is Plan 4's, beside `layoutDowngradeBlocked` (`internal/console/layoutguard.go:24`).

- [ ] **Step 1: Write the failing tests** (no `t.Parallel()`: the applier's seams are package vars where the layout floor's tests set them):

```go
func TestApplyRefusesACandidateWithoutRootfsUnits(t *testing.T) // a rootfs row present, candidate units lack it: refused, C25 names the host,
	// no journal written
func TestApplyAllowsWithoutRootfsRows(t *testing.T)            // same candidate, no rootfs rows: proceeds past the guard
func TestApplyAllowsACandidateWithRootfsUnits(t *testing.T)
```

- [ ] **Step 2:** Run `go test ./internal/host/ -run 'TestApplyRefusesACandidateWithoutRootfs|TestApplyAllowsWithoutRootfs|TestApplyAllowsACandidateWithRootfs' -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement; write `RFS-3-C25`, add its id to the built list.
- [ ] **Step 4:** Run Step 2's command and `go test ./internal/host/ -run 'TestSystemApply|Layout' -count=1`. Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add internal/host/systemapply.go internal/host/systemapply_rootfs_test.go approved_rootfs_copy_test.go
git commit -m "system apply: a box with rootfs instances refuses a platform release that cannot run them"
```

---

### Task 16: The plan's gate

- [ ] **Step 1:** `go build ./... && go vet ./...` and `gofmt -l .` (empty). Expected: clean.
- [ ] **Step 2:** `GOOS=darwin go build ./... && GOOS=windows go build ./... && GOOS=linux GOARCH=arm64 go build ./...`. Expected: clean.
- [ ] **Step 3:** Every touched package once, without `-run`: `go test ./internal/registry/ ./internal/provision/ ./internal/rollout/ ./internal/ops/ ./internal/layout/ ./internal/runs/ ./internal/rolloutwords/ -count=1`, then `go test ./internal/activator/ ./internal/edge/ ./internal/host/ ./internal/console/ -count=1` under `nice`, one package at a time, then the root package's `TestRun|TestRootfsCopy|TestDocsite` group. Expected: PASS.
- [ ] **Step 4:** `go test -race ./internal/activator/ -run 'TestResidentRequestAndTickRaceOneWake|TestResidentCrashDuringStopIsOneStop|TestRootfsWorkerStartRacesStop|TestStopSettlesARunningRelease|TestReleaseLeaseLossRacesExit|TestSwapReleaseLeaseLossRacesTheSweep|TestOverlapHandsOverWorkersNeverTwoSets' -count=1`. Expected: PASS.
- [ ] **Step 5:** Every `RFS-3-C` id is in the gate's built list: `go test . -run TestRootfsCopy -count=1`. Expected: PASS. Push the branch to amadan; CI runs the full suite. Post on #250 that the claim's activation now owes `worker` and the rootfs cmd in the reservation protocol.

---

## String table

Every row goes to the deck in Task 1 and reaches code only once approved. `%s` and `%d` are the placeholders the code formats.

| id | file | text |
|---|---|---|
| RFS-3-C01 | `internal/rolloutwords/words.go` (`reasons["release"]`, read after "because") | its release command failed |
| RFS-3-C02 | `internal/rolloutwords/words.go` (`reasons["release-timeout"]`) | its release command did not finish in time |
| RFS-3-C03 | `internal/rolloutwords/words.go` (`EventReleaseStarted`) | running the release command of build %s |
| RFS-3-C04 | `internal/rolloutwords/words.go` (`EventReleaseDone`) | the release command of build %s finished in %s |
| RFS-3-C05 | `internal/rolloutwords/words.go` (`EventReleaseFailed`; also `ReleaseError.Error`) | the release command of build %s exited with status %d |
| RFS-3-C06 | `internal/rolloutwords/words.go` (`EventReleaseSignal`; also `ReleaseError.Error`) | the release command of build %s was ended by signal %s |
| RFS-3-C07 | `internal/rolloutwords/words.go` (`EventReleaseTimedOut`; also `ReleaseError.Error`) | the release command of build %s did not finish within %s, so it was stopped |
| RFS-3-C08 | `internal/rolloutwords/words.go` (`EventWorkerStarted`) | worker %s started |
| RFS-3-C09 | `internal/rolloutwords/words.go` (`EventWorkerExited`) | worker %s exited with status %d. starting it again in %s |
| RFS-3-C10 | `internal/rolloutwords/words.go` (`EventWorkerCrashLoop`) | worker %s keeps exiting. it is started again once a minute |
| RFS-3-C11 | `internal/rolloutwords/words.go` (`EventResidentExited`) | instance exited. starting it again in %s |
| RFS-3-C12 | `internal/rolloutwords/words.go` (`EventRootfsRefused`) | this box cannot run the instance: %s |
| RFS-3-C13 | `internal/rolloutwords/words.go` (`RootfsRefusedClaims`, fills C12) | host claims are armed here |
| RFS-3-C14 | `internal/rolloutwords/words.go` (`RootfsRefusedUnarmed`, fills C12) | overlap swaps are not armed here |
| RFS-3-C15 | `internal/activator/rootfs_service.go` (`errRootfsReplicaMissing`, the member's wake reason) | the instance has served before and its database replica is missing, so it was not started with an empty database |
| RFS-3-C16 | `internal/activator/activator.go` (`serveWakeError`, the 503 body for `errResidentBackoff`) | instance is restarting; retry shortly |
| RFS-3-C17 | `run.go` (the `--version` flag's help) | a build of the app to run instead of the one the instance serves |
| RFS-3-C18 | `run.go` (`runUsageRun`, replacing today's approved line at `:28`) | usage: carlos run --app <app> --instance <host> [--file <path>]... [--timeout 30m] [--version <build>] -- <arg>... |
| RFS-3-C19 | `internal/console/apiruns.go` (400) | %s is not a build name |
| RFS-3-C20 | `internal/console/apiruns.go` (409) | %s has no build %s |
| RFS-3-C21 | `run.go` (`runExit`, refused version) | %s: build %s is not on the instance's box, so the run did not start |
| RFS-3-C22 | `internal/host/runevents.go` (`runRefusedWords`, version) | the build is not on the box |
| RFS-3-C23 | `internal/console/seedmove.go` (`refuseRootfsMove`, 409) | %s is a rootfs instance, and a rootfs instance does not move. create a new instance where you want it |
| RFS-3-C24 | `internal/console/seedmove.go` (`rootfsMoveConflict`, `carlos apps place`) | this app's instances are rootfs instances, which do not move. create new instances where you want them |
| RFS-3-C25 | `internal/host/systemapply.go` (`systemApplyRootfsRefusal`) | %s cannot run rootfs instances, and this box still has: %s. delete those instances before installing it |
| RFS-3-C26 | `docs/site/cli.md` (`carlos run`, a paragraph) | --version runs another build of the app against the instance, for example the build a deploy is about to bring in. The build must already be on the instance's box. The command still gets the environment the instance serves with. |
| RFS-3-C27 | `docs/site/cli.md` (`carlos run`, a paragraph) | For a rootfs app the command after -- runs inside the instance's image and is found on the image's PATH. |
| RFS-3-C28 | `docs/site/cli.md` (`carlos run`, the same paragraph) | carlos run does not reach instances on a customer fleet yet. |
| RFS-3-C29 | `internal/rolloutwords/words.go` (`EventReleaseLeaseLost`) | the release command of build %s was stopped because this box no longer holds the instance. it runs again on the next attempt |

Count: 29 (RFS-3-C29 added in the Astra R1 fix round; Task 1 Step 2 takes it to the deck and Paul). (RFS-3-C28 is live until Plan 6 Task 16 marks it struck when runs reach fleet boxes, R7.)

## Hand-offs to other plans

- **Plan 4.** The create door calls `provision.RuntimeFromManifest` on the creating release and writes `Runtime` and `Hibernate` before `ValidateShape` (Plan 4 Task 3 already does this inline; the helper gives both the same answer). The member door that refuses a never-sleeping instance (`internal/console/apiinstances.go:~1026`) must pass a rootfs record. The console refusal to move the platform channel below the first rootfs release sits beside `layoutDowngradeBlocked`. The CLI's runtime and workers cells read Task 14's `HostRollout.Workers`. A console must not be rolled back below this plan's release once rootfs records exist: an older console strips `runtime` on rewrite (Task 4 keeps the box safe, but the record then reads as binary in the console's own views).
- **Plans-caps Plan 3b** (never-sleep refusals): never refuse a rootfs record on the customer's own boxes (spec §5.6); a resident has no idle clock, so the box's plans idle hook never reaches it (Task 8).
- **#250 (claim activation):** add `worker` and the rootfs cmd unit to the reservation protocol; until then every rootfs launch refuses on a claim-armed box (Task 7).
- **Plan 6:** an interactive session runs in a unit of its own role (`RoleTTY`, Plan 6 D1), not the cmd unit, so it never shares the host's cmd unit with `release` or a run; Plan 6 Task 9 decides what a swap does to an open session (a deploy ends it with the stop's reason). Plan 6 Task 16 carries `carlos run` to fleet boxes over its door (R7) and removes the fleet arm of `runClassRefusal`, striking RFS-3-C28.

## Questions only Paul can answer

None open. The one this plan raised, `carlos run` on fleet boxes (D4), Paul answered on 2026-10-24 (index ruling R7): it is carried over Plan 6's box-dials-the-console door, Plan 6 Task 16; until then it is refused there, and the spec §6 step 1 sample does not depend on it.

## Self-review notes

- Spec coverage. §5.0 record half: Tasks 2 to 4 (and the mint helper for Plan 4). §5.2 environment: Task 6; deploy overlap and worker handover: Task 11. §5.2.1: Tasks 10 and 11 (overlap, hold, hibernating wake, first boot, rollback leaves the schema, distinct from seeds by D5). §5.4: Task 9 (start after healthy, stop first, cap 4, crash restart, crash loop in logs and status, Task 14). §5.5 `carlos run` and `--version`: Task 12; moves: Task 13; seeds: D5. §5.6: Tasks 7 and 8 (boot, crash, adoption, ceiling, no idle, replication with the activator, Task 5's ops change), the version floor (Task 15 and Plans 2 and 4), no local database (every rootfs row keeps its SQLite path, Task 4), plans-caps (hand-off). §7 C5: every process is a unit (Tasks 9, 10, 12); C7: release and workers run under the incumbent's or the wake's lease, and a release is gated on ownership and stopped and proven gone before the lease's safety deadline (Tasks 10 and 11, Astra R1 finding 2); C8: Task 11's overlap tests. B1-4's empty SQLite file: D7, Task 7.
- What the claim-armed box does: Global Constraints and Task 7 (residency, wake, workers and release refuse; `RunCmd` already refuses).
- Names used across tasks: `ActivatorOwned`, `Resident`, `Rootfs` (Task 2) in Tasks 4, 5, 7, 8; `RuntimeRootfsV1` in `registry` and `provision`; Plan 2's `rootfsVars` with Task 6's `rootfsWorkerVars`, `rootfsCmdVars` in Tasks 9, 10, 12; Plan 2's `RootfsControl` verbs (A4, A5) and Task 9's `stagedImageOf` in Tasks 9, 10, 12; `runRelease`, `leaseWatch`, `ReleaseError`, `errReleaseUnproven`, `errReleaseLeaseLost`, `errReleaseNoLease` (Task 10) in Task 11; Task 10's `startCmdUnit` and `rootfsCtlHarness` in Task 12; `rootfsDBPlacer`, `PlaceRootfsDB` (Task 7) in Task 11's first-boot order; `RootfsWorkers`, `WorkerReport` (Task 9) in Task 14; `stopRootfsWorkers`, `rootfsWorkersGone`, `handOverRootfsWorkers` in Tasks 9 and 11.
- Proportion: decisions, signatures and test assertions; bodies only where the order of steps is the decision (`rootfsTick`, `runRelease`).
