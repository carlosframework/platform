# Rootfs apps, Plan 3: Lifecycle Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A rootfs instance record mints a rootfs row with its hibernation fixed; the box runs it always-on (started at boot, restarted after a crash or an adoption, never idle-slept) or hibernating, with every rootfs process given the web environment; a rootfs row swaps, holds and takes a planned wake like any generation; `carlos run` works on rootfs rows and gains `--version`; moves refuse rootfs rows (Group A). The `release` process runs from the new image at each deploy and gates the switch once Group R lands, and declared workers run beside `web` once Group W lands; Plan 3 merges with Group A alone, and R and W follow it.

**Architecture:** One immutable column, `routes.runtime` (Plan 2 Task 2), decides everything on the box. `registry.Route.ActivatorOwned()` replaces every `Kind == "instance" && Hibernate` test, so a non-hibernating rootfs row is the activator's, nested, lease-held and activator-replicated. Every start of a rootfs row, the overlap successor, the hold pin and the planned wake included, goes through Plan 2's rootfs start (Task N1), and every refusal comes before the lease (Task 7). A 2-second rootfs tick inside the activator's sweeper goroutine starts resident rows (four at a time, per-host backoff) and notices crashes. The `release` process (Group R, after A) is one service-owned operation in the rootfs cmd unit from the new image: before an overlap swap is admitted, under the incumbent's lease, the swap then running only on a proven pass; and inside a wake (planned, hold, or onto a build the row has not served), under the wake's lease. A failure is the build's failure, so the incumbent keeps serving; losing the lease stops it and proves it gone before the lease's safety deadline, and is never the build's failure. Until Group R lands, an app migrates in its own web command (`db:prepare` before the server, as Rails 8's Docker entrypoint does). Workers (Group W, after A) are `RoleWorker` units started after `web` is healthy and stopped first.

**Tech Stack:** Go 1.26; `internal/registry`, `internal/provision`, `internal/activator` (state machine, `ExecBackend`, cmd unit), `internal/rollout`, `internal/edge`, `internal/ops`, `internal/layout`, `internal/host`, `internal/console`, `internal/runs`, `internal/rolloutwords`, `internal/status`, `internal/release`; systemd through `instancectl` (Plan 3 changes only `internal/instancectl/client.go` there).

**Spec:** `docs/superpowers/specs/2026-10-24-rootfs-apps-design.md` rev 5: §5.0 (record half), §5.2 (environment and deploy half), §5.2.1, §5.4, §5.5, §5.6, §7 C5, C7, C8. Index and shared contract: `docs/superpowers/plans/2026-10-24-rootfs-apps-0-index.md`. Prior design used for residency semantics only: `implementation/always-awake-exec.md`. Run design for the cmd unit: `docs/superpowers/specs/2026-10-08-carlos-run-design.md`.

**Build target:** `main` with Plans 1 and 2 merged (Plan 2 is d34c0a72). Every file:line below was read on main at a912a342 (claims cleanup R1 and R2 landed), unless a section says otherwise.

**Amended 2026-10-26** from the pre-flight against as-built Plan 2 (`.superpowers/sdd/2026-10-24-rootfs-apps-3-lifecycle/preflight.md`, every proposed ruling adopted). A bracketed `[pf 1.1]` names the pre-flight row behind a requirement. Where this text and a pre-flight ruling differ, the ruling wins; this amendment means them to agree.

## Invariants

They come from where Plan 2 spun. Plan 2's Task 11 rounds 1 to 5 and its final waves kept finding the same families: E1 (a staged identity not byte-equal to its manifest); E2, E6 and K2 (removal or a kill proof through the wrong unit, or without the proof); I1 (a refusal recorded as a build failure); I3 (a proof bypassing the reported group); N1 (binary behaviour changed by a rootfs fix). Each invariant is enforced from Task 1, like Plan 2's G1 guard: a guard that passes on main and fails on a violation, plus a behavioural test that turns green in the task named. Every task keeps every guard green; a task that cannot keep one green stops and reports.

- **INV-1. Runtime first, rootfs proof.** Every agent start, stop, kill, poll and proof of a rootfs row (generation, worker, release, run) goes to the rootfs unit and is proven through `unitEvents` (`waitUnitCgroupEmpty`). Never the binary unit, `Control.Stop`/`StopGen`/`Cmd`/`CmdExe`/`CmdStatus`, `KillHost`, `EmptyHost` or a binary cgroup read.
  - *Guard (Task 1):* `TestRootfsFilesNameNoBinaryVerb`, a go/ast check over the non-test `rootfs*.go` and `backend_rootfs.go` in `internal/activator` that refuses those identifiers and `childEnv`, resolved through selectors and method values.
  - *Behaviour (Task 1, then N1, Task 12, R1 and W1):* `TestEveryRootfsProofNamesTheRootfsUnit`, a table over each handle's Stop, Poll and Kill. Its fakes have no binary unit and a populated reported group, so each handle must stay unproven, and `KillHost`/`EmptyHost` refuse a rootfs row. Task 1 lands it with the handles main already has (a rootfs generation's `unitProc`, the rootfs `cmdUnit`), so the runtime dispatch in the shared files the guard does not scan (`cmdunit.go:260-293`, `unitproc.go:146-171`) is covered from the first commit: Task 1's mutation evidence flips each dispatch and shows this test fail [Astra R1 11].
- **INV-2. No rootfs file goes before the proof.** Agent side: a worker's launch file, exit records and stray entry, a run's hold, and (Group R) a release's record, go only after `RootfsWorkerGone`, or after the cmd unit's `StopAndSettle`, returned nil. Root side: Plan 3 adds no removal owner, and `TestRootfsRemovalGuard`'s allowlist is unchanged.
  - *Guard (Task 1):* `TestRootfsRemovalOwnersUnchanged` pins `rawRemovalOwners` and `rootfsRemovalOwners` unchanged.
  - *Behaviour (Task 12, W1, Group R):* an unproven stop keeps the obligation that owns it: a run's hold stays in `e.cmdLeft` with its pin until `retryCmdSettlesLocked` proves it (Task 12, `TestRootfsRunPollsAndStopsTheRootfsUnit`); a worker's stray keeps `launch.worker.<name>.json`, its exit records and its pin (W1); a release's record keeps its lease, pin and wake latch (Group R's INV-R1 and INV-R2). Each test's mutation (drop the hold, the stray or the record on the failure path) makes it fail [Astra R1 11].
- **INV-3. Refuse before the lease.** A rootfs row on a box that refuses rootfs is refused before `Acquire`, `Restore`, `LiveIdentity`, `recordBuild` or any entry state. That covers each of Plan 2's gate reasons, unarmed, an unknown runtime, and a startup sweep not yet proven (Task 7).
  - *Behaviour (Task 7, with Task 8's rows):* `TestRootfsRefusalPrecedesTheLease`, a table over every reason through `doWake`, `begin` and `rootfsTick`, asserting `acquires == restores == materialized == 0`. No guard passes on main here: the gap this invariant closes is the pre-flight's finding [pf 2.1].
- **INV-4. A refusal is never a build failure.** Every pre-start refusal is classified gateNoOwnership or stale, and never reaches `OnGen`, `SwapFailed`, the failure book or the resident failure count. That covers `errRootfsRefused`, `ErrStagedImage` and `ErrStartRefused` on `/start` and `/cmd`, unarmed, and `errSwapBusy`; Group R's INV-R3 classifies every release result on top of it.
  - *Guard (Task 1):* `TestRootfsRefusalsAreNotBuildFailures`, a `verdictOf`/`classifyStep` table pinning today's rootfs sentinels.
  - *Behaviour (N1, Tasks 8 and 12; R1 and R2 for release):* client through activator, root answers 503 on `/cmd` (Task 12's run; R2's swap release). Resident accounting reads the same classification: `residentFailure(err)` (Task 8) is false for every INV-4 case (a refusal, a lease loss, `errSwapBusy`, `errWakeUnproven`), and the INV-4 table asserts it row by row [Astra R1 11].
- **INV-5. Rootfs launch files carry only the composed environment.** Schema 2, no argv, and `env == rootfsLaunchEnv(vars)`: nothing from the agent's process, so no `PATH` or `HOME` unless the tenant's files set them. `CARLOS_SOCKET` and `CARLOS_DB` are agent-owned.
  - *Behaviour (Task 1 for web, then Tasks 6 and 12, R1 and W1):* `TestRootfsLaunchFilesCarryOnlyComposedEnv`, with `t.Setenv("PATH", "/agent/bin")`, over web, run, release and worker. Task 1 lands it with the web row, which holds on main (Plan 2's `rootfsLaunchEnv`); each later task adds its row.
- **INV-6. Binary rows unchanged.** Golden tests for the binary `StartCmd` launch, `StartStaged`, the `genHealthy` bound, `KillHost` and `HasSidecar` land in Task 1 and must stay byte-identical (the N1 lesson). Every Task 5 predicate change only widens a site by residents: binary instances and binary sidecars keep today's answer at every site, and each site's test has a binary-sidecar row [Astra R1 1].
- **Group R's own invariants** (INV-R1 to INV-R5: one owner for a running release, one retry path whatever the entry's state, every release result classified, an open release blocking every transition, the swap only on a proven pass) are written at the head of Group R, with their tests. No Group A task contains, calls, waits on or tests release machinery.

## Task order and review

| group | tasks, in order | merge |
|---|---|---|
| A | 1, 2, 3, 4, 5, 6, N1, 7, 8, D, 12, 13, 15, 16 (gate A) | Plan 3 merges after gate A |
| R | R1, R2, R3, R gate | after A; a later merge; Plan 4 does not depend on it (Paul, 2026-10-26) |
| W | W1, W2, W3, W gate | after A; a later merge; Plan 4 depends on it (index) |

R and W each depend on A only, not on each other, and may be built in either order; both edit Task D's hook sites (`doWake` after step 6, `swapOverlap` step 8), so whichever lands second merges the other's edits there. The numbers of the first draft are kept so the pre-flight's row ids still read: Task 9 (workers) is now W1, Task 14 (worker states in the rollout report) is W3, Task 11's worker handover is W2, Task 10 (the release runner) is R1, and Task 11's release sites are R2 (overlap) and R3 (wakes). Task D is new: the declared-processes read both later groups share. No Group A task consumes anything from Group R or Group W [pf 6.1; Paul, 2026-10-26].

Before each task: merge `origin/main` (claims cleanup R3 to R9 land in any order), and resolve any conflict by keeping the cleanup's deletion. Plan 3 depends on none of the code the cleanup deletes and edits only its own lines beside it [pf 3.3]. Code tasks check amadan #404 before Task 1.

Each task's header says whether it gets a cross-model security or termination review (pre-flight §7). Reviewed: N1, 2, 3, 4, 5, 7, 8, 12, 15, R1, R2, R3, W1, W2. Not reviewed cross-model: 1 and 6 (pure composers, behind INV-5), D (a manifest read and a log line), 13 (console doors over provision checks), W3, 16.

## Review dispositions (Astra R1)

Findings in `CODEX-FINDINGS-ROOTFS-PLANS-R1.md` that this plan owns, each checked against the code at 3dff2214 before it was accepted. The citations in this section are as read then; the task text carries main's.

- **1. Accepted (Plan 3 side).** Verified: `cmdUnit.Poll` asks `Control.CmdStatus`, whose handler reads `UnitName(RoleCmd, host)` (`internal/instancectl/cmd.go:129`); `StopAndSettle` stops `RoleCmd` through the binary `Stop` and waits on `UnitName(role, host)`'s cgroup (`cmdunit.go:256`, `backend_exec.go:1656`), while `CmdRootfs` starts `RootfsUnitName(RoleCmd, host)`. A running release read as `gone` and its stop proved the wrong unit. Changed: A8 consumes Plan 2's runtime-aware cmd unit; Tasks 10 and 12 return it for every rootfs command; the backend tests of both tasks now go through the real `instancectl.Server` handler and client (Task 10's `rootfsCtlHarness`) with a running rootfs cmd unit and no binary one, in place of the scripted `CmdStatus` fake.
- **2. Accepted.** Verified: the sweep's lease check runs only for `actAwake` entries (`activator.go:4563`), a cold wake's entry is `actWaking`, and a failed renewal closes `Held.Lost()` (`internal/lease/health.go:51`) without cancelling the wake's context; during a swap the sweep sees the loss only at the safety deadline and then stops on a 2 min bound, past the lease's 5 s margin. Changed: `runRelease` takes the held lease (`leaseWatch`: the wake's `Lease`, or `e.rep` in a swap) and the site's ownership gate; the gate runs before the start and again immediately before `CmdRootfs`; a supervisor stops the release and proves it gone when the lease reports loss or comes within `releaseStopLead` of `SafeUntil`; the end is an ownership end (`errReleaseLeaseLost`), never the build's failure. New tests for lease loss during a cold-wake migration, during a swap's migration, and for stalled renewals (Tasks 10 and 11). New event RFS-3-C29.
- **8. Accepted.** Verified: litestream skips a database file that does not exist (`litestream@v0.5.14/db.go:966`), so an app that never opens `CARLOS_DB` leaves no file and no replica; its next wake's `restorePlain` reports fresh (`backend_exec.go:876`) and Task 7's `GoodVersion != ""` refusal stops it. Changed: D7 and Task 7 place an empty SQLite database at `CARLOS_DB` on a rootfs first boot, under the first-wake lease, before `release` and `web`, and sync it to the replica once replication starts. The refusal for a served row with no database and no replica is unchanged and now has its own negative test. New test: a healthy app that never opens `CARLOS_DB` restarts, on the same box and from the replica.

### Cross-plan changes

Plan 2 has merged, and provides every name below as built; this plan uses main's forms.

- **Runtime-aware cmd unit (finding 1).** For a rootfs row, the `cmdUnit` polls and stops the rootfs cmd unit and nothing else:
  - `RootfsControl.CmdStatusRootfs(ctx, host, invocation string) (instancectl.CmdStatus, error)` (`internal/activator/control.go:62`): the `runtime=rootfs` status read, whose handler reads `RootfsUnitName(RoleCmd, host)` (`internal/instancectl/cmd.go:148-150`).
  - `cmdUnit.Poll` (`cmdunit.go:260`) and `cmdUnit.StopAndSettle` (`cmdunit.go:276`) dispatch on `rt.Runtime` themselves: `Poll` through `CmdStatusRootfs`; `StopAndSettle` through `stopRole` (`unitproc.go:165`, which asks `StopRootfs` for a rootfs row) and `waitRoleCgroupEmpty(ctx, rt, RoleCmd)` (`backend_exec.go:1670`, runtime-aware through `unitNameFor`, `unitproc.go:146`). So this plan's `startCmdUnit` builds `&cmdUnit{b: b, rt: rt, inv: inv, out: out, errs: errs}` for a rootfs row exactly as for a binary one, including the invocation-less unit a failed start returns.
- **Lease seams (finding 2, Group R).** None from Plan 2. R1 adds `SafeUntil` and `Lost` to `execLease` (forwarding `*lease.Held`, `internal/lease/lease.go:237-241`); `*lease.Replicator` already has both (`lease.go:476`, `:480`).
- **Placeholder database (finding 8).** None from Plan 2. Plan 2's `rootfsVars` (`rootfs.go:83`) already sets `CARLOS_DB` to the nested path this plan's placeholder sits at.

## Review dispositions (Astra R2)

Findings from `CODEX-FINDINGS-ROOTFS-PLANS-R2.md` that touch this plan, checked against the plans and the code first.

- **Finding 4: covered by #328's root-side Assert [pf 2.5].** The first disposition gave `StartRelease`, the worker start and the rootfs `StartCmd` an agent-side egress readiness slot for Plan 5 Task 7 to fill. Plan 5 is withdrawn (index, "Coordination with #328/#329"), and #328's check lives on root's side: in `startRootfs` (`internal/instancectl/rootfs.go:762`, covering `/start` for web and workers) and in `startRootfsCmd` (`:1093`, covering release and run). So every agent-side egress slot and `TestEveryRootfsLaunchWaitsForEgressReady` are struck; nothing here waits for egress.
- **Finding 5 (consumer): taken in.** RFS-3-C28 stays live (deck status `approved`) until Plan 6 Task 16 marks it struck under Plan 1 Task 1's rule.

String IDs added: none. Changed: RFS-3-C28 (deck status `struck` back to live; text unchanged).

## Contract deviations

Each is decided here and proposed for the index's "Where the code differs from the spec" list.

- **D1. "The same environment as web" (index, Environment).** Every rootfs process gets the instance's file environment, `CARLOS_DB`, `CARLOS_HOST`, `CARLOS_REGION`, `CARLOS_ADMIN_TOKEN` and the instance key, exactly as `web` does. Two refinements, because a value cannot be the same for processes with different lives:
  - `CARLOS_SOCKET` is the generation's own socket for `web` (where it must bind; with generations on that is `g<n>/app.sock`, not the route's socket). Workers, `release` and `carlos run` get the route's canonical socket, `rt.Socket`, which the activator links to whichever generation is serving (`swapCanonicalLink`, `internal/activator/canonlink.go:35`, called at `activator.go:1929`). A worker that calls `web` then reaches the serving one after a swap, and `release` never names a socket nothing will bind.
  - `release` and `carlos run` do not get `CARLOS_CONTROL_SOCKET` or `CARLOS_PURGE`, the rule the run design already set for the cmd unit (`cmdVars`, `internal/activator/cmdunit.go:124`): their life is not tied to a listener's. Workers keep both: they are handed over with the generation whose listener they name.
- **D2. Rootfs rows need the rollout scheduler.** C8 ("never stops the old one under overlap") only holds where the overlap scheduler runs (`internal/rollout/policy.go:23`). Without it the box "restarts instances the old way", which is stop-then-start, and a failing `release` would take the app down. So a rootfs row starts only where generations are on and the scheduler armed (`Service.ArmRootfs`, Task 7), and refuses elsewhere with a reason in `carlos logs`. Settled in the index (decision 4): Plan 2 carries the configured half (`RootfsBoxFacts.OverlapSwaps`, part of `host.RootfsBoxReady` and so of `rootfs_ready`), so the console never places a rootfs row where it would refuse; this plan's `ArmRootfs` is the runtime half (the scheduler has actually armed this boot).
- **D3. No "release done" column (Group R).** `release` is due when the build about to start is not the row's good build (`GoodVersion`/`GoodDigest`, written only by the scheduler once a build has served, `registry.SetGoodBuild`, `internal/registry/registry.go:2657`). With D2 the scheduler always runs, so the good build is always maintained. A restart or config attempt re-runs the serving build and never re-runs `release`. A build whose `release` passed but whose `web` then failed runs `release` again at its next attempt, which spec §5.2.1 ("the next deploy tries again") allows. The overlap swap's pass (R2) is in memory and scoped to one attempt, so an agent restart between a passed release and its swap runs the release again, as this deviation already allows.
- **D4. `carlos run` on fleet boxes is refused until Plan 6 lands, then goes through Plan 6's door (Paul's ruling R7).** A fleet box reaches the bucket only through the fleet store door, which lets it write neither instance records nor `runs/` objects (`aclWrite`, `internal/edge/storedoor.go:530`). The run protocol needs both: the pickup is a CAS on the record, and output is chunks under `runs/<id>/out/`. Paul ruled (2026-10-24) that a run on a fleet box is carried over Plan 6's box-dials-the-console door: the box dials the console per run on a signed grant, and the console makes the record and `runs/` writes for it (Plan 6 Task 16). Until then this plan makes `carlos run` and `--version` work on rootfs rows on every box that is not a fleet box (a single-tenant deployment's boxes), and keeps today's fleet refusal message (`internal/console/apiruns.go:280`) for every record. Plan 6 Task 16 removes that refusal.
- **D5. Seeds and imports are not offered for rootfs records in v1** (spec §5.5 leaves seeds to the builder). `ValidateShape` refuses `Seed` on a rootfs record, and a rootfs row never carries the manifest's seed argv, which is a binary's `<argv> --db` (`seedArgv`, `internal/activator/backend_exec.go:967`).
- **D6. A rootfs record is never a replica, never pooled.** `ValidateShape` refuses `Role`, `Replicas` and `Pool` on it. Pools do not qualify in v1 (index, Box facts). A replica is a second copy of an account's data, which the stateless-replicas design owns (spec §12).
- **D7. The platform creates the empty SQLite file (spec §5.6, B1-4: "the platform replicates an empty file").** A binary app creates its database when it boots; a rootfs app whose data lives elsewhere never does, and litestream replicates nothing for a file that does not exist, so after its first serve the row would read as "served, no database, no replica" and Task 7's refusal would stop every restart (Astra R1 finding 8). So on a rootfs first boot (`Restore` fresh, `GoodVersion == ""`) the agent places an empty SQLite database at `CARLOS_DB` under the first-wake lease, before `web` (and before `release`, once Group R lands), and the wake syncs it to the replica once replication starts. An app that does use SQLite opens an existing, empty database: WAL mode, default page size, no tables. To an ordinary SQLite client (Rails' adapter included) that is the same as a missing file, except for an app that sets a non-default `page_size` before its first table, which then keeps the default.
- **D8. Workers and `release` land after the rest [pf 6.1; Paul, 2026-10-26].** Group A runs `web` and `carlos run`. Until Group W lands, a build that declares workers serves `web`; until Group R lands, a build that declares `release` serves `web` without running it. Task D logs both once per wake or swap (diagnostics). An app therefore migrates in its own web command until Group R lands, as Rails 8's Docker entrypoint does (`bin/rails db:prepare` before the server). Plan 4 depends on Group W, because its sample app may declare workers, and not on Group R: its sample migrates in its web command (index).

### What this plan assumes from Plans 1 and 2 beyond the contract

Each is a name this plan consumes, checked against main at the amendment (a912a342). Where a seam is missing, the task that needs it adds it with the signature given.

- **A1 (Plan 1).** The copy gate is `approved_rootfs_copy_test.go`, with an inventory, a struck list and a built list (`rootfsCopyIDs`, `rootfsCopyStruck`, `rootfsCopyBuilt`) that accept `RFS-3-C` ids.
- **A2 (this plan, on Plan 2's staging).** A staged rootfs version's process declaration is read from the root-written staged manifest beside its image (`release.ReadStagedManifest(optDir, acct, ver, app)`, `internal/release/versions.go:264`; Plan 2 deviation 3 puts the image at `release.VersionPath`): `ExecBackend.Processes(rt registry.Route, id release.StagedIdentity) (map[string]release.Process, error)`, added by Task D in `backend_rootfs.go` (with `SplitBackend` forwarding). `StagedIdentity` names no account or app (`internal/release/staged.go:20-25`), so it takes the row [pf 1.9]. It refuses unless the sibling exists, `m.IsRootfs()`, `m.BoxArtifact(platform)` exists and its `SHA256` equals `id.Digest` (Plan 2's E1 lesson: a manifest read must belong to the image it names). Plan 3 never reads a manifest from tenant-writable ground.
- **A3 (Plan 2).** The rootfs launch file carries the process to run by name and never an argv: `instancectl.Launch{Schema: LaunchSchemaRootfs, Runtime: registry.RuntimeRootfsV1, Process: <name>, Env}` with `Argv` empty (the trampoline refuses a tenant argv), written by `writeRootfsLaunchFor(p, role, gen, host, process, env []string)` (`prepare.go:283`), its env always `rootfsLaunchEnv(vars)` (`rootfs.go:93`), never `childEnv` [pf 1.6]. The control service resolves the command from the staged manifest (spec C4) into root's `RootfsLaunch`. A member's `carlos run -- <args>` reaches root as `instancectl.StagedImage.Argv` in the `/cmd` request body, and the tenant launch file then names `Process: "cmd"`; root resolves `Argv[0]` against the image's `PATH`.
- **A4 (Plan 2, consumed by Group W only).** Worker units: `instancectl.WorkerUnitName(host, name)` (instance string `WorkerInstance(iid, name)`), a per-worker launch file `instancectl.WorkerLaunchFileName(name)` (the trampoline reads it, `internal/instanceexec/exec.go:174`), a per-worker log socket `instancectl.WorkerLogSocket(host, name)`, exit records `WorkerExitRecordName(name, inv)`, and the control-client pair on `activator.RootfsControl` (`control.go:55`, `:58`): `StartRootfsWorker(ctx, host, name string, memoryMax int64, img instancectl.StagedImage) (string, error)` and `StopRootfs(ctx, host string, role instancectl.Role, gen uint64, worker string, kill bool) error` [pf 1.3]. The agent side of a worker is unbuilt on main [pf 1.4]; W1 builds it.
- **A5 (Plan 2).** For a rootfs row, `ExecBackend.BuildIdentity` (`backend_exec.go:1842`) and `LiveIdentity` (`:1793`) name the staged image (it sits at `VersionPath`), `Start` and `StartGenExe` dispatch to Plan 2's `startRootfsGen` (`rootfs.go:189`), and a one-off command from an image goes through `RootfsControl.CmdRootfs(ctx, host, memoryMax, img instancectl.StagedImage) (string, error)` (`control.go:59`), never `CmdExe`. `StartStaged` has no rootfs arm on main; Task N1 adds it [pf 1.1]. `CmdRootfs` types only a 403 (`internal/instancectl/client.go:484-506`); Task N1 types the rest [pf 1.7]. Task 12 adds `stagedImageOf(id release.StagedIdentity, process string, argv []string) instancectl.StagedImage` (`Path: id.StagedPath, Version: id.Version, Digest: id.Digest`) beside `stagedExeOf` (`identity.go:98`).
- **A6 (Plan 2).** The rootfs `web` start is Plan 2's own function, `(*ExecBackend).startRootfs` in `internal/activator/rootfs.go:227`, not a branch of `spawnUnitFrom`; it composes the web environment with Plan 2's `rootfsVars(vars map[string]string, sock, dbPath string) map[string]string` (`rootfs.go:83`). The 120 s health bound is Plan 2's `rootfsHealthTimeout` (`rootfs.go:40`, from `release.RootfsHealthTimeout`); Task N1 adds `healthBoundFor(rt registry.Route) time.Duration` (`rootfsHealthTimeout` for a rootfs row, `spawnHealthTimeout`, 30 s, otherwise) and uses it wherever a successor's health is bounded [pf 1.2]. The tier is answered by `b.tier(rt)` (`backend_exec.go:434`) and `GenTier` (`genbackend.go:283`), whose base for a rootfs row is Plan 2's `rootfsTier` (`cgroup.TierChildren`, R9) and which #328 wraps with `SizedLimit` (`rootfs.go:42-47`). Plan 3 code never reads `rootfsTier` directly [pf 1.8].
- **A7 (Plan 2).** The box-side placement refusal (`host.RootfsPlacementAllowed`) runs on every rootfs start, inside Plan 2's `rootfsGates` (`rootfs.go:128-162`). Plan 3 adds no placement check of its own; Task 7 asks the same gates earlier, before the lease [pf 2.1].
- **A8 (Plan 2, Astra R1 finding 1).** The cmd unit of a rootfs row is polled, stopped and proven gone as `RootfsUnitName(RoleCmd, host)`, never as the binary `carlos-instance-cmd@`: Plan 2's runtime-aware `cmdUnit` (names under "Cross-plan changes"). Every `CmdUnit` this plan returns for a rootfs row (Task 12's run, R1's release) is that unit, and each task's backend tests go through the real control handler (Task 7's `rootfsCtlHarness`), not a scripted `CmdStatus`.

## Global Constraints

- Values from the spec and the index, verbatim: `release` timeout (Group R) default 600 s, at most the `carlos run` maximum (`runs.MaxTimeout`, 6 h); at most 4 workers, names `^[a-z][a-z0-9-]{0,15}$` (`release.ValidWorkerName`); health bound for rootfs `web` 120 s; runtime values `""` and `"rootfs-v1"`, anything else refuses before materialization or start.
- Residency (always-awake design, adopted by spec §5.6): poll every 2 s; per-host backoff 1, 2, 4, 8, 16, 32, then 60 s, with 0 to 20% positive jitter; a run healthy for 60 s resets the count; at most 4 proactive starts in flight on a box; a request never bypasses the backoff. Never approximated with timers, dummy requests or a huge idle window.
- Worker restart pacing (Group W) is the co-spawn sidecar's: `sidecarRestartBase` 2 s doubling to `sidecarRestartMax` 60 s, reset after `sidecarHealthyRun` 60 s (`internal/activator/activator.go:779-781`).
- C5: every rootfs process (web, workers, release, run) is a unit in the instance's slice and tier. C7: one box runs an instance, under its lease. C8: a failed or timed-out `release` never lets the new `web` serve and never stops the old one under overlap (Group R; in Group A no release runs, and an overlap swap is N1's).
- The runtime and a rootfs record's hibernation are fixed at mint; no ordinary writer changes either (spec §5.0, B1-2). A re-tenanted host is a new life and takes the incoming runtime and hibernation (Plan 2's rule) [pf 1.10].
- Every rootfs launch file carries `rootfsLaunchEnv(composed vars)` and nothing of the agent's environment (INV-5) [pf 1.6].
- Every backend interface this plan adds (`rootfsStartable`, `rootfsDBPlacer`, `ProcessReader`, `ReleaseBackend`, `RootfsWorkerBackend`) is implemented on `SplitBackend` too, forwarding to `Exec` for an exec-backed row and refusing a unit-backed one, because production builds the service over a `SplitBackend` (`internal/host/agent.go:524`) whose fields promote nothing. Each is covered by `TestProductionBackendImplementsRootfsSeams` and by at least one integration test run through `productionBackend` [Astra R1 4].
- Nothing slow runs under `a.mu`: no control-service request, store read or file hash. The shape is reserve under the lock, do the I/O off it, retake the lock and re-check ownership before publishing or launching [Astra R1 8].
- Every exec of a rootfs process names a full staged identity (`stagedIdentityOf`: version, path, digest, demand), and that identity is in the generations file on disk before the exec (`publishBeforeExec`); a failed write starts nothing [Astra R1 3, 9]. Every rootfs memory limit comes from `b.tier(rt)` or the generation's `g.Tier` (A6) [pf 1.8].
- Copy: every user-facing string in this plan is a row of the string table below, written into code only after Paul has approved it in the series deck (`2026-10-24-rootfs-apps-copy.md`). A task that writes one adds its id to the gate's built list in the same commit. No em dashes; a full stop and a new sentence, lower case after it as the run deck does; neutral names (`shop`, `example.com`).
- Diagnostics (log lines, `ValidateShape` errors, test messages) are not copy and are not in the table.
- CI cross-compiles darwin and windows: linux-only code needs `//go:build linux` and a `!linux` stub. Nothing in this plan adds a syscall.
- Tests: locally only the touched packages, `go test ./internal/<pkg>/ -run 'TestX|TestY' -count=1`; CI runs the full suite. Leave `GOCACHE` at its default. Socket tests need a short `TMPDIR` (the repo's recipe: a short directory the runner creates and removes by name). Race-bearing tests are named in their task and run once with `-race` before the task's commit. New `internal/host` tests call `t.Parallel()` unless they set env, cwd, umask, log output or package vars.
- No census task: main's census runs at merge (Paul, 2026-10-25) [pf 4.1]. The two invariants the census stood in for are tests: root reads SQLite only through the service-user child (Task 15), and Plan 3's diff touches no `internal/instancectl` file except `client.go` (gate A) [pf 4.2].
- Claims: host lifecycle claims are shelved. Plan 3 adds no reader of `Config.HostWrites` [pf 3.1]. While the switch exists, Plan 2's `rootfsGates` still refuses under it (`rootfs.go:155`), and Task 7's early gate inherits that, so nothing goes unrefused.
- Commits end with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.

## Review Focus

1. **A console older than this series rewrites a rootfs record and drops `runtime`.** An old binary's `UpdateRecord` re-marshals its own struct. The new `WriteRecord` guard cannot stop an old binary, so the box must: the row keeps `runtime` and its hibernation, the pass logs the mismatch, and nothing is converged or retired. Tests: Task 4, `TestStrippedRecordLeavesRootfsRowAlone`; Task 2, `TestUpsertKeepsRootfsHibernation` (a full-row `Upsert`, such as `carlos add`'s, keeps it too).
2. **(Group R) The agent restarts while a `release` is running.** The cmd unit dies with the edge (`BindsTo`), the row's good build is unchanged, and the next start must run `release` again rather than start `web` on a half-migrated database. Test: R3, `TestReleaseRerunsAfterInterruptedWake`; R2, `TestReleaseRerunsAfterAnAgentRestart`.
3. **A declared worker that exits 0 at once** (a one-shot mistaken for a worker) must be restarted with backoff and reach the crash-loop state, never parked as finished, and `web` must not notice. Test: W1, `TestCleanExitingWorkerIsRestartedNotParked`.
4. **A resident that has served loses its local database and its replica is missing.** It must refuse to start rather than boot an empty database a member would read as data loss. Test: Task 7, `TestServedRootfsNeverBootsEmpty`.
5. **A request storm against a crash-looping resident.** Requests must get 503 with `Retry-After` during the backoff, coalesce on one wake, and never start a second. Test: Task 8, `TestResidentRequestsCannotBypassBackoff` and `TestResidentRequestAndTickRaceOneWake` (race).
6. **(Group R) The box loses the instance's lease while a migration runs (C7).** On a cold wake the entry is `actWaking`, which the sweep's lease check skips, so `runRelease`'s own supervisor must stop the release and prove its unit gone before the lease's safety deadline, and the wake must start nothing after it. Tests: R1, `TestReleaseStopsBeforeTheSafetyDeadline`; R3, `TestColdWakeReleaseStopsOnLeaseLoss`; R2, `TestSwapReleaseStopsOnLeaseLoss`.
7. **A rootfs command's unit is the rootfs cmd template's (finding 1).** A running release or run must read as running, and its stop must prove the rootfs unit's cgroup empty, through the real control handler with no binary cmd unit present. Tests: Task 12, `TestRootfsRunPollsAndStopsTheRootfsUnit`; R1, `TestReleasePollsTheRootfsCmdUnit` and `TestReleaseStopProvesTheRootfsCmdUnitGone`.
8. **An app that never opens `CARLOS_DB` restarts (D7).** Test: Task 7, `TestRootfsAppWithoutSQLiteRestarts`; the refusal it must not weaken, `TestServedRootfsNeverBootsEmpty`.
9. **A rootfs row swaps, holds and takes a planned wake [pf 1.1].** On main every one of those starts is refused as gateNoOwnership, so under D2 every deploy would be abandoned while `fakeBackend` tests pass. Tests: N1, `TestOverlapSwapStartsTheRootfsGeneration`, `TestHoldSwapStartsTheRootfsGeneration`, `TestPlannedWakeStartsTheRootfsGeneration`, through `fakeControl`, not `fakeBackend`.
10. **A refused rootfs row costs nothing per retry [pf 2.1].** A resident on a box that refuses rootfs must not take the lease, restore, or materialize the live link on every backoff step. Test: Task 7, `TestRootfsRefusalPrecedesTheLease` (INV-3).
11. **(Group R) An unproven release outlives whatever started it [Astra R1 5, 6; Astra R2 N1, N2, N4].** The wake fails and its entry is deleted, or the swap is abandoned and the incumbent stays awake, or the agent shuts down, but the release's unit may still write the database. The record must keep the lease, the pin and the host's transitions blocked, and its one reaper, in the pass the sweep and Shutdown share, must prove the rootfs cmd unit before anything else runs on the host. Tests: R3, `TestReleaseObligationOutlivesTheWake`, `TestReleaseObligationRetriedUntilProven`; R1, `TestReleaseOpConsumersReadTheRecord`, `TestUnprovenReleaseOnAnAwakeIncumbentIsRetried`, `TestShutdownDrainsReleaseOps`; R2, `TestOpenReleaseBlocksEveryTransition`.

---

## File structure

| path | responsibility | task |
|---|---|---|
| `internal/activator/rootfs_invariants_test.go` (new) | the INV-1, INV-2, INV-4 guards and INV-5's launch-env table | 1, rows added by N1, 6, 12, R1, W1 |
| `internal/activator/binary_golden_test.go`, `testdata/binary_golden/` (new) | INV-6's binary goldens | 1 |
| `plan3_groups_test.go` (new, root package) | per-group copy sets, the started and landed lists, the release and worker machinery inventory | 1, gates |
| `internal/host/retention.go` | resident records need a box report before retention deletes | 5 |
| `internal/host/agent.go`, `rootfsplacement.go` | `MarkRootfsSwept` after a clean startup sweep (never otherwise); ctx-bounded gate I/O | 7 |
| `internal/registry/runtime.go` (new) | `Route.Rootfs`, `ActivatorOwned`, `Resident`, `ErrRuntimeFixed` (Plan 2 owns `RuntimeRootfsV1`, `ValidRuntime` and the column) | 2 |
| `internal/registry/registry.go`, `remote.go`, `remote_dispatch.go` | `Upsert`'s hibernate and replication arms, `normalizeRoute`, `SetHibernate`'s refusal, `ResidentInstances`; `ErrRuntimeFixed` over the remote registry | 2 |
| `cli.go` | `carlos add` refuses an existing rootfs host (a diagnostic) | 2 |
| `internal/provision/runtime.go` (new) | `RuntimeRootfsV1` alias, `RuntimeFromManifest`, `ErrRuntimeProtected`, `runtimeFixed`, `RootfsMoveError`, `rootfsMoveRefusal` | 3, 13 |
| `internal/provision/provision.go`, `record_sequence.go`, `offline_move.go` | `Record.Runtime`, `ValidateShape`'s rails, `WriteRecord`'s guard, the move refusals | 3, 13 |
| `internal/provision/reconcile.go` | `RouteFor`, `everywhereClass`, `everywhereRoute`, `shapeMismatch`, the owned arm | 4 |
| `internal/activator/layout.go`, `wakeidentity.go`, `activator.go` | `ActivatorManaged` and the serve gates on the shared predicate; the idle exemption; the residency hooks; Task D's hook; Group R's release consumers in wake, stop, sweep and Shutdown | 5, 7, 8, D, R1, R3 |
| `internal/release/pins.go` | `BuildStateKept` on `ActivatorOwned` | 5 |
| `internal/activator/rootfsenv.go` (new) | `rootfsCmdVars` (Task 6), `rootfsWorkerVars` (W1), on Plan 2's `rootfsVars` | 6, W1 |
| `internal/activator/genbackend.go`, `swap.go`, `wakeplan.go`, `backend_exec.go` | `StartStaged`'s rootfs arm; `KillHost`/`EmptyHost` refuse rootfs; the health bound in `genHealthy` and the verdict floor; `HasSidecar` false for rootfs | N1 |
| `internal/instancectl/client.go` | `CmdRootfs` types root's pre-start refusals (the only `instancectl` file Plan 3 changes) | N1 |
| `internal/activator/rootfs_service.go` (new; Plan 2 owns `rootfs.go`) | `healthBoundFor` (N1); start gates, `ArmRootfs`, first-wake budget (7); residency state and `rootfsTick` (8); the wake ceiling (R3) | N1, 7, 8, R3 |
| `internal/activator/rootfsdb.go` (new) | `ExecBackend.PlaceRootfsDB`, the empty SQLite database of D7 | 7 |
| `internal/activator/backend_rootfs.go` (new) | `Processes` (D); `stagedImageOf` (12); `StartRelease`, `ReleaseEnv` (R1); `LaunchRootfsWorker`, `RootfsWorkerGone` (W1) | D, 12, R1, W1 |
| `internal/activator/rootfsrelease.go` (new) | `releaseDue`, `releaseTimeout`, `ReleaseError`, `leaseWatch`, `releaseOp` and `reapReleaseOpsLocked`, `classifyRelease`, `Service.runRelease` and its lease supervisor (R1); `releaseBeforeSwap`, `releasePassed` (R2) | R1, R2 |
| `internal/activator/maintenance.go`, `opset.go` | the failed wake hands an unproven release's lease to its record; `releasable` waits on the record | R1, R3 |
| `internal/activator/backend_unit.go`, `production_backend_test.go` (new) | `SplitBackend` forwarding of every new interface; the production composition and its test | 7, D, R1, W1 |
| `internal/release/layoutintent.go` | `RootfsLifecycleFloor` | 15 |
| `internal/activator/rootfs_ctl_harness_test.go` (new) | `rootfsCtlHarness`: the real `instancectl.Server` handler and client behind an `ExecBackend` | 7, used by 12 and R1 |
| `internal/activator/cmd.go`, `cmdunit.go`, `swaphold.go`, `generations_file.go` | run integration (12), release integration (R1 to R3), the stop proof, the generations pins | 12, R1, R2, R3 |
| `internal/activator/rootfsworkers.go` (new), `prepare.go`, `unitproc.go`, `opset.go` | worker identity, lifecycle, supervision, handover, stop proof, `RootfsWorkers` | W1, W2 |
| `internal/edge/edge.go`, `internal/ops/litestream.go`, `internal/ops/hibernate_verify.go`, `internal/rollout/policy.go`, `internal/host/socket_advice.go`, `internal/host/probes.go`, `internal/host/schedule_wiring.go`, `internal/layout/pass.go` | the consumer inventory | 5 |
| `internal/rollout/events.go`; `internal/rolloutwords/words.go`; `internal/status/snapshot.go` | reason words, events | R1, R2 |
| `internal/rollout/status.go`, `manager.go`; `internal/status/snapshot.go` | `HostRollout.Workers` | W3 |
| `internal/host/rollout.go`, `runexec.go`, `runevents.go`, `systemapply.go` | `ArmRootfs` wiring, the run refusal, the rollback floor | 7, 12, 15 |
| `internal/runs/runs.go`, `internal/console/apiruns.go`, `run.go`, `approved_run_copy_test.go` | `--version`; RUN-C47 superseded | 12 |
| `internal/console/seedmove.go`, `apiinstancemove.go`, `apiinstancemove_offline.go`, `fleets.go` | the move doors' rootfs words | 13 |
| `docs/site/cli.md` | `carlos run` on rootfs rows and `--version` | 12 |

---

## Group A (Plan 3 merges after gate A)

### Task 1: Plan 3's copy rows, and the invariant guards

**Review:** not cross-model (pre-flight §7). Its guards are what later reviews lean on, so the controller checks each guard's mutation evidence (Step 4).

No later task writes a string of this plan until this one has merged with the rows approved, and no later task starts until the guards are green on its base.

**Files:**
- Verify only: `docs/superpowers/plans/2026-10-24-rootfs-apps-copy.md`, `approved_rootfs_copy_test.go` (the amendment already rewrote the RFS-3 file cells and struck RFS-3-C13 there, with `rootfsCopyStruck` [pf 8.3, 3.1])
- Create: `plan3_groups_test.go` (root package), `internal/activator/rootfs_invariants_test.go`, `internal/activator/binary_golden_test.go`, `internal/activator/testdata/binary_golden/` (golden files), `internal/activator/testdata/rootfs_verb_guard/` (guard fixtures)

**Interfaces:**
- Consumes: Plan 1 Task 1's gate (A1); main's activator as Plan 2 left it.
- Produces: approved rows `RFS-3-C01`..`RFS-3-C29` less the struck C13; every later task appends the ids it writes to the gate's built list. The guards below, green on main.

Plan 1 Task 1 assembled every plan's table into the series deck and Paul's review of the whole series came through it (approved 2026-10-24 by delegation, a Luna copy pass; see the deck header). The amendment of 2026-10-26 changed no text: it set each RFS-3 file cell to the bare path with the old cell as its note, because `copyRow.Path()` keeps backticks (`approved_moves_copy_test.go:122-127`) and the applied check would fail the first time a task built an RFS-3 id [pf 8.3]; and it struck C13 [pf 3.1].

The guards (each passes on main and fails on a violation; fixtures prove each rejection, Plan 2's guard shape):

- **`TestRootfsFilesNameNoBinaryVerb` (INV-1).** Loads `internal/activator` with types (`golang.org/x/tools/go/packages`, already in `go.mod`) and walks the non-test files matching `rootfs*.go` and `backend_rootfs.go`. Fails on any call or method value that resolves to a method of the binary `Control` interface named `Stop`, `StopGen`, `Cmd`, `CmdExe` or `CmdStatus` (and `cmdExeStarter.CmdExe`); on any reference to `KillHost`, `EmptyHost`, `hostKiller`, `hostEmptier`, `childEnv`, `openHostCleanup` or a `Cgroups` field's `OpenCleanup`. Resolution is by type, so `up.Stop` on a `*unitProc` (`rootfs.go:243`) passes and `ctl := b.Control; f := ctl.Stop` fails. Fixtures under `testdata/rootfs_verb_guard/`: a direct call, a method value, an alias through a local variable, `childEnv` in a launch, `KillHost` on a `SplitBackend`.
- **`TestRootfsRemovalOwnersUnchanged` (INV-2).** Parses `internal/instancectl/rootfs_removal_guard_test.go` with `go/parser` (no file there changes) and checks the keys of `rawRemovalOwners` and `rootfsRemovalOwners` are a subset of the sets pinned in this test at Task 1. The claims cleanup may shrink them (a merge of `origin/main` that removes an entry stays green); Plan 3 never adds one.
- **`TestRootfsRefusalsAreNotBuildFailures` (INV-4).** A table over today's rootfs sentinels, each wrapped as the code wraps it: `refuseRootfs(errors.New("x"))`, `errRootfsRefused`, `errRootfsBinaryLaunch`, `errNoRootfsControl`, `fmt.Errorf("%w: x", instancectl.ErrStagedImage)`, `refuseRootfs(fmt.Errorf("%w: x", instancectl.ErrStartRefused))` (the marking `rootfs.go:322` does), `errBuildStateUnwritten`. Each: `verdictOf(err) == gateNoOwnership` (`swap.go:228`) and `classifyStep(nil, err) == stepStale` (`swap.go:134`), never a failure outcome. Later tasks add their sentinels to this table (Task 7's and Task 12's; R1's release sentinels, through `classifyRelease`).
- **`TestRootfsLaunchFilesCarryOnlyComposedEnv` (INV-5), web row.** `t.Setenv("PATH", "/agent/bin")` and `t.Setenv("HOME", "/agent")`; production-wired (`nestedBackend`, `unitproc_test.go:225`, with `fakeControl`), a rootfs row with a `.env` holding `SHOP_MODE=live`: `StartGenExe` for generation 7; the launch file `GenLaunchFileName(7)` decodes to schema 2, no argv, `Env == rootfsLaunchEnv(<the vars startRootfs composed>)`, and neither `PATH` nor `HOME` is in it. A table keyed by process, so Tasks 6, 10 and 12 and W1 add `release`, `run` and `worker` rows.
- **`TestEveryRootfsProofNamesTheRootfsUnit` (INV-1 behaviour), main's rows.** Production-wired (`nestedBackend` with `fakeControl` and a cgroup fixture whose `cgroup.events` the test sets; no binary unit in any answer, every rootfs unit's group `populated 1`): a rootfs generation's `unitProc` (Stop asks `StopRootfs` for that generation, never `Stop`/`StopGen`, and stays unproven), and the rootfs `cmdUnit` (`Poll` asks `CmdStatusRootfs`; `StopAndSettle` asks `StopRootfs` with `RoleCmd` and fails while `RootfsUnitName(RoleCmd, host)`'s group is populated). A table keyed by handle, so N1, Tasks 10 and 12 and W1 add rows.
- **The group inventory** (`plan3_groups_test.go`, root package) [Astra R3 6]. Three pinned copy sets, `plan3CopyA` (C11, C12, C14 to C28), `plan3CopyR` (C01 to C07, C29) and `plan3CopyW` (C08 to C10), and two pinned lists, `plan3GroupsStarted` and `plan3GroupsLanded`, both empty at Task 1. `TestPlan3CopyGroups`: the three sets are disjoint and their union is exactly the deck's live RFS-3 rows (C13 struck); each landed group's set is in `rootfsCopyBuilt`; no id of a group not started is. `TestPlan3MachineryInventory`: parses `internal/activator`'s non-test files and collects every declared name (functions, methods, types, vars, consts, struct fields and interface methods). Names matching the release inventory (`(?i)release(Op|Due|Timeout|Passed|BeforeSwap|Env|Backend)|runRelease|classifyRelease|leaseWatch|ReleaseError|errRelease|wakeCeiling|StartRelease`) are refused unless `"R"` is started, and names matching the worker inventory (`(?i)rootfsWorker|RootfsWorker|LaunchRootfsWorker|workerGate|workerWakeGate|startRootfsWorkers|stopRootfsWorkers|handOverRootfsWorkers|WorkerReport|prepareWorker|writeRootfsWorkerLaunch|rootfsUnitFor`) unless `"W"` is started. Two pinned allowances: main's baseline matches at a912a342, read once at Task 1 (for example `RootfsControl.StartRootfsWorker`, `control.go:55`, and Plan 2's worker drop-in names), and A's shared seams, which look related but belong to A (`Processes`, `ProcessReader`, `rootfsProcessesHook`, `superviseRootfsLocked`, `startCmdUnit`, `stagedImageOf`, `stagedIdentityOf`, `rootfsCmdVars`, `residentFailure`). A fixture with one added release name and one added worker name proves each refusal. The first task of Group R adds `"R"` to `plan3GroupsStarted` and the R gate adds it to `plan3GroupsLanded`; Group W does the same with `"W"`.
- **INV-6 goldens** (`binary_golden_test.go`, each byte-compared with a file under `testdata/binary_golden/`, written once from main at Task 1; a later change to a golden file needs its own reason in review):
  - `TestBinaryStartCmdLaunchGolden`: a binary nested row's `StartCmd` (`cmdunit.go:172`): `launch.cmd.json`'s bytes, and the `Control.Cmd` or `CmdExe` call `fakeControl` records (host, `b.tier(rt).MemoryMax`, the staged exe).
  - `TestBinaryStartStagedGolden`: `StartStaged` (`genbackend.go:230`) on a binary nested row and a binary flat row: the returned `Gen` and the start request `fakeControl` records.
  - `TestGenHealthyBoundBinary`: `genHealthy` (`swap.go:358`) and `verdictFloorGate` (`wakeplan.go:478`) on a binary row bound the wait by `spawnHealthTimeout` (`backend_exec.go:43`): with it shrunk, a socket that answers after the bound fails and one that answers before passes.
  - `TestKillHostBinaryGolden`: `KillHost` (`genbackend.go:583`) and `EmptyHost` (`:623`) on a binary row: an absent cgroup answers nil, a populated one is killed and emptied (the cgroup fake's call log).
  - `TestHasSidecarBinaryGolden`: `HasSidecar` (`backend_exec.go:2985`) on a binary row: a planted `<host>-sidecar.env` answers true, none false.

- [ ] **Step 1:** `grep -c '^| RFS-3-' docs/superpowers/plans/2026-10-24-rootfs-apps-copy.md` is 29: 28 `approved`, RFS-3-C13 `struck`; every RFS-3 file cell is a bare path with an optional note in parentheses; `rootfsCopyStruck` is `{"RFS-3-C13"}`. Run `go test . -run 'TestRootfsCopy|TestRootfsBuilt' -count=1` (PASS). If a row was added after 2026-10-24 and is `pending`, invoke the `copy-review` skill on those rows only, apply Paul's edits verbatim to the deck and to this plan's string table, and mark them `approved` (read `result.json` before any restart of the review server).
- [ ] **Step 2:** Write the guards and goldens above. Run `go test ./internal/activator/ -run 'TestRootfsFilesNameNoBinaryVerb|TestRootfsRemovalOwnersUnchanged|TestRootfsRefusalsAreNotBuildFailures|TestRootfsLaunchFilesCarryOnlyComposedEnv|TestEveryRootfsProofNamesTheRootfsUnit|TestBinary.*Golden|TestGenHealthyBoundBinary' -count=1` under the short `TMPDIR`, and `go test . -run 'TestPlan3' -count=1`. Expected: PASS on main.
- [ ] **Step 3:** Mutation evidence, in scratch edits reverted by hand before the commit (never `git checkout`): add `_ = b.Control.Stop` to `rootfs.go` (INV-1 guard FAILS); add `"x": true` to a copy of `rawRemovalOwners` in a fixture (INV-2 FAILS); swap `rootfsLaunchEnv` for `childEnv` in `startRootfs`'s launch (INV-1 and INV-5 FAIL); in the shared dispatch files the guard does not scan, make `cmdUnit.Poll`'s rootfs test (`cmdunit.go:261`) false, and make `stopRole` (`unitproc.go:165`) take its binary arm for a rootfs row (INV-1 behaviour FAILS for each); change `spawnHealthTimeout` to 31 s (INV-6 FAILS). Record each in the report.
- [ ] **Step 4:** Commit.

```bash
git add plan3_groups_test.go internal/activator/rootfs_invariants_test.go internal/activator/binary_golden_test.go internal/activator/testdata/
git commit -m "rootfs apps plan 3: invariant guards INV-1, 2, 4, 5 and the binary goldens (INV-6)"
```

---

### Task 2: The shared predicates over Plan 2's runtime column

**Review:** cross-model (pre-flight §7): registry semantics that root reads (runtime, hibernation, replication).

**Files:**
- Create: `internal/registry/runtime.go`, `internal/registry/runtime_test.go`
- Modify: `internal/registry/registry.go`: `Upsert`'s `ON CONFLICT` hibernate arm (`:1273`) and replication arm (`:1280`) (`Upsert` is `:1256`; `tenantChangedSQL` `:1253`); `normalizeRoute` (`:1321`); `SetHibernate` (`:2725`); `ResidentInstances` beside `AlwaysOnWorkers` (`:2789`). The column itself (`Route.Runtime`, the migration, `routeColCount` 61 at `:972`, `scanRoute`, `routeArgs`, Upsert's `runtime=CASE WHEN tenantChanged ...` arm at `:1299`), `RuntimeRootfsV1` and `ValidRuntime` are Plan 2 Task 2's (index decision 1); this task consumes them.
- Modify: `internal/registry/remote.go:17` (`ErrRuntimeFixed` joins `remoteErrors`); `internal/registry/remote_dispatch.go` (the `ResidentInstances` case beside `AlwaysOnWorkers`, `:299`)
- Modify: `cli.go` (`carlos add`, before its `Upsert` at `:333`): an existing rootfs host is refused with a diagnostic
- Test: `internal/registry/registry_test.go` (`TestUpsertRoundTripsAllColumns`, `:65`); `internal/registry/remote_test.go`; `cli_add_rootfs_test.go` (new)

**Interfaces:**
- Consumes: Plan 2's `registry.Route.Runtime`, `RuntimeRootfsV1`, `ValidRuntime`.
- Produces:
  ```go
  func (t Route) Rootfs() bool                // t.Runtime == RuntimeRootfsV1
  func (t Route) ActivatorOwned() bool        // t.Kind == "instance" && (t.Hibernate || t.Rootfs())
  func (t Route) Resident() bool              // t.Kind == "instance" && t.Rootfs() && !t.Hibernate
  func (t Route) ActivatorLeased() bool       // t.Hibernate || t.Resident(): every row whose lease and replication the
  	// activator holds, binary sidecars included (they hibernate: sidecarRouteFor, provision/sidecar_reconcile.go:131)
  var ErrRuntimeFixed = errors.New("registry: a rootfs row's hibernation is fixed when it is minted")
  func (r *Registry) ResidentInstances() ([]Route, error)
  ```

Rules the code must keep:
- `Upsert` keeps `routes.runtime` on conflict unless the tenant changed (Plan 2's rule, pinned by `TestUpsertNeverChangesRuntime`, `registry_test.go:2958`). A row's runtime changes only by deletion and a new mint, or by a re-tenant, which is a new life (Plan 2, ledger 17) [pf 1.10].
- Hibernation of a rootfs row is fixed the same way [pf 1.10]. The conflict arm becomes `hibernate=CASE WHEN routes.runtime != '' AND NOT (<tenantChangedSQL>) THEN routes.hibernate ELSE excluded.hibernate END`. So a full-row `Upsert` of an existing rootfs host, such as `carlos add`'s (`cli.go:333`), never flips a hibernating row or a resident, and a re-tenanted host takes the incoming value.
- The replication invariant becomes "a rung means the activator replicates": `normalizeRoute` clears `Replication` only when `!t.Hibernate && t.Runtime == ""`, and the conflict arm becomes `WHEN excluded.hibernate = 0 AND (CASE WHEN <tenantChangedSQL> THEN excluded.runtime ELSE routes.runtime END) = '' THEN ''`, keyed on the effective runtime, not `routes.runtime` [pf 1.10]. The always-awake design's `SetHibernate(false)` trap (it clears the rung) cannot reach a rootfs row because of the next rule.
- `SetHibernate` refuses a row whose runtime is not `""` with `ErrRuntimeFixed`, changing nothing (`UPDATE ... WHERE host = ? AND runtime = ''`, then a `Get` to tell "no row" from "rootfs row").
- `ErrRuntimeFixed` joins `remoteErrors` (`remote.go:17`), so `errors.Is` holds across the service-user child that root's `carlos route hibernate` uses (`cli.go:1575`) [pf 1.11]. The mixed-version carry of Plan 2 (ledger 18) is closed for this sentinel: the child runs the same binary, the pinned `/proc/self/exe` (`internal/host/registrychild_exec_linux.go:17-23`).
- `carlos add` refuses a host whose existing row is rootfs, with a diagnostic naming the host and saying a rootfs row comes from its record (log, not copy), before its `Upsert`.
- `ResidentInstances` selects `kind = 'instance' AND runtime = 'rootfs-v1' AND hibernate = 0 AND (status = '' OR status = 'ready') AND hold_op = '' AND import_gate = '' AND socket != '' AND backing = '' AND tunnel = ''`, ordered by host.
- `runtime` is not in `Fingerprint()` (Plan 2's comment on the field). `SnapshotFingerprint` covers it through `routeCols`.

- [ ] **Step 1: Write the failing tests** in `runtime_test.go` (each opens a temp registry with `Open(filepath.Join(t.TempDir(), "r.db"))`):

```go
func TestRoutePredicates(t *testing.T) // table: binary hibernating (owned, leased, not resident); binary awake (none);
	// binary hibernating sidecar (not owned, leased); binary awake sidecar (none);
	// rootfs hibernate=true (owned, leased, Rootfs, not resident); rootfs hibernate=false (owned, leased, Rootfs, Resident);
	// rootfs kind static (not owned, not leased); Runtime "rootfs-v2" (Rootfs false, owned and leased only if Hibernate)
func TestResidentKeepsItsReplicationRung(t *testing.T)
	// rootfs hibernate=false Replication "daily" -> kept on insert; a re-Upsert with Replication "" keeps "daily";
	// a binary hibernate=false row with "daily" is still cleared (today's rule)
func TestUpsertKeepsRootfsHibernation(t *testing.T)
	// a resident and a hibernating rootfs row, each re-Upserted with Hibernate flipped: stored value unchanged;
	// a binary row's flip through Upsert still lands (today's behaviour)
func TestRetenantedHostTakesRuntimeAndHibernation(t *testing.T)
	// a rootfs resident re-Upserted under another account (tenantChangedSQL true) with Runtime "" and Hibernate true:
	// the row takes both, and its replication follows the binary rule
func TestSetHibernateRefusesRootfsRows(t *testing.T)
	// errors.Is(err, ErrRuntimeFixed) for both directions; row byte-identical after; binary row still flips
func TestRemoteSetHibernateRefusesRootfsRows(t *testing.T)
	// the same refusal through OpenRemote: errors.Is(err, ErrRuntimeFixed) on the parent's side
func TestResidentInstancesSelects(t *testing.T)
	// in: resident ready, resident status ""; out: rootfs hibernating, binary awake, held (hold_op "move"),
	// status "failed", import gate set, sidecar, unit-backed
// cli_add_rootfs_test.go (root package)
func TestAddRefusesAnExistingRootfsHost(t *testing.T) // carlos add over a rootfs row: refused, row unchanged; a binary row re-adds as today
```

(`TestUpsertRoundTripsAllColumns`, `TestUpsertNeverChangesRuntime` and `TestMigrateAddsRuntimeToAnOldRegistry` are Plan 2's.) Extend `TestRemoteRegistryRoundTrip` (`remote_test.go:38`) to call `ResidentInstances` through `OpenRemote` (no remote test covers `AlwaysOnWorkers` today, so this is the first of its kind).

- [ ] **Step 2:** Run `go test ./internal/registry/ -run 'TestRoutePredicates|TestResidentKeepsItsReplicationRung|TestUpsertKeepsRootfsHibernation|TestRetenantedHostTakes|TestSetHibernateRefusesRootfsRows|TestRemoteSetHibernateRefuses|TestResidentInstancesSelects|TestUpsertNeverChangesRuntime|TestRemoteRegistryRoundTrip' -count=1` and `go test . -run TestAddRefusesAnExistingRootfsHost -count=1`. Expected: FAIL, `Rootfs` undefined (Plan 2's `TestUpsertNeverChangesRuntime` passes).
- [ ] **Step 3:** Add the predicates, the two conflict arms, `normalizeRoute`'s rule, `SetHibernate`'s refusal, the remote sentinel, `ResidentInstances` (with its remote-dispatch case) and `carlos add`'s refusal, to the rules above.
- [ ] **Step 4:** Run Step 2's commands and `go test ./internal/registry/ -run 'Upsert|Remote|Hibernate|Replication' -count=1`. Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add internal/registry/ cli.go cli_add_rootfs_test.go
git commit -m "registry: ActivatorOwned and Resident predicates over routes.runtime; rootfs hibernation fixed in Upsert and SetHibernate; ResidentInstances"
```

---

### Task 3: `Record.Runtime`: the rails, the mint helper, fixed against every writer

**Review:** cross-model (pre-flight §7): the record decides root's admission.

**Files:**
- Create: `internal/provision/runtime.go`, `internal/provision/runtime_test.go`
- Modify: `internal/provision/provision.go`: `Record` (field after `Hibernate`, `:119`); `ValidateShape` (`:639`); `CreateRecord` (`:967`, unchanged; see below)
- Modify: `internal/provision/record_sequence.go`: `WriteRecord` (`:120`) calls `runtimeFixed` before its `Put`

**Interfaces:**
- Consumes: `registry.RuntimeRootfsV1`, `registry.ValidRuntime` (Plan 2 Task 2); Plan 1's `release.Manifest.Kind == "rootfs"` (`IsRootfs`, `internal/release/release.go:153`) and `Manifest.Hibernate`.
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
	// a binary record marshals with no "runtime" key (TestRecordWireShapeIsAdditive, provision_test.go:24, keeps passing too)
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

**Review:** cross-model (pre-flight §7): the record decides root's admission.

**Files:**
- Modify: `internal/provision/reconcile.go`: `everywhereClass` (`:310`), `everywhereRoute` (`:376`), `RouteFor` (`:478`), `shapeMismatch` (`:666`), the owned arm's hibernation converge (`:1540-1575`, the `SetHibernate` call at `:1570`)
- Create: `internal/provision/reconcile_rootfs_test.go`

**Interfaces:**
- Consumes: Tasks 2 and 3.
- Produces: a rootfs record mints a row with `Runtime`, `Hibernate` from the record, nested paths, and no seed.

Rules:
- `RouteFor`: `rt.Runtime = rec.Runtime`. For `rootfs-v1` the paths are `NestedSocket(rec.Host)` and `NestedDBPath(dataDir, rec.Host)` whatever `nested` says (a rootfs row is never flat, anti-goal §2), and `Seed` and `SeedSource` are `""` (D5). On a box whose layout is not nested the row is minted anyway; Plan 2's start refusal (A7) says why it does not run, and Task 5 keeps the layout pass from moving it.
- `everywhereClass` and `everywhereRoute` answer false first for a rootfs record or row: it is home-boxed.
- `shapeMismatch` adds `existing.Runtime != want.Runtime` (named in its message as `runtime %q/%q`), so a hand-added row is never adopted across kinds.
- Owned arm: when `existing.Runtime != rec.Runtime`, log one line (`provision: %s: record runtime %q, row %q: the runtime is fixed at mint; leaving the row's runtime and hibernation alone`) and skip the hibernation converge. When `existing.Rootfs()`, never call `SetHibernate`; a record that disagrees about hibernation logs the same kind of line. Every other column converges as today. This is Review Focus 1: an old console's rewrite never changes what the box runs.
- Unknown runtime on a record: `ValidateShape` already protects the host (the scan, `:1083`): not minted, not converged, not retired.
- Held staging passes no runtime: only the held (move) mint reaches it (`mintHeld`, `:2046`, its `RouteFor` at `:2062`). Task 13 refuses every move transition of a rootfs record, so no held rootfs row is ever minted, and `TestMoveTransitionsRefuseRootfs` asserts it. Plan 2's carry of this to claim activation is closed: claims are shelved. No code here [pf 2.3].
- The domains pass's platform apex row (`mintedRoute`, `internal/domains/reconcile.go:875`) copies no runtime, by design: it is an alias with `Platform` set and no process, the edge proxies it to the source's canonical socket, and nothing in the activator owns it. Task 5's edge test pins that (found by Plan 4, its self-review).
- Edit only these lines. The cleanup is deleting `claimInstall` and `cfg.ClaimEnabled` beside them (`:1503-1515`); on a merge conflict keep its deletion [pf 3.3].

- [ ] **Step 1: Write the failing tests** with the package's reconcile harness (memory store plus a temp registry, as `TestReconcileMints`, `reconcile_test.go:145`, does):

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

**Review:** cross-model (pre-flight §7): who replicates a resident's database. A wrong `FleetDBsWithSkipped` puts two litestream writers on one replica.

The always-awake design's rule: no consumer reconstructs "the activator owns this" with its own `Hibernate` test. Each change below is one expression; each family has its own test, and each test fails if its expression is put back to `Hibernate`.

The rule for every row: a change only widens a site by residents (INV-6). A site that already tests `Kind == "instance" && Hibernate` takes `ActivatorOwned()`, which is that plus residents. A site that tests `Hibernate` with no kind check also covers hibernating binary sidecars today, so it takes `ActivatorLeased()` (`Hibernate || Resident()`), never `ActivatorOwned()`, which would drop the sidecars [Astra R1 1]. Each family's test has a binary hibernating sidecar row that answers as on main.

**Files and changes:**

| site | today | becomes |
|---|---|---|
| `internal/activator/layout.go:63` `ActivatorManaged` | `rt.Kind == "instance" && rt.Hibernate && ...` | `rt.ActivatorOwned() && rt.Socket != "" && rt.Backing == "" && rt.Tunnel == ""` |
| `internal/activator/wakeidentity.go:61-66` (`stillWoken`; `wakeRouteChanged` is `:36`) | runtime not compared | `began.Runtime != now.Runtime` is a changed route |
| `internal/activator/activator.go:5395` `ServeScheduled`, `:5407` and `:5440` `serve` | `rt.Hibernate` | `rt.ActivatorOwned()` |
| `internal/edge/edge.go:805` (generation proxy), `:926` (`hib`), `:959` (no-activator advice) | `t.Kind == "instance" && t.Hibernate` | `t.ActivatorOwned()` |
| `internal/ops/litestream.go:356` (`FleetDBsWithSkipped`) and `internal/ops/hibernate_verify.go:58` (`HibernatingHosts`) | `r.Hibernate && r.DBPath != ""` (no kind check: a hibernating binary sidecar, which `sidecarRouteFor` mints with a database path, `provision/sidecar_reconcile.go:131`, is the activator's to replicate) | `r.ActivatorLeased() && r.DBPath != ""`, never `ActivatorOwned`, which is instance-only and would put every hibernating sidecar's database into box-wide replication beside the activator's [Astra R1 1] |
| `internal/rollout/policy.go:168` `Managed` | `release.Adoptable(rt) && rt.Hibernate` | `release.Adoptable(rt) && rt.ActivatorOwned()` |
| `internal/host/socket_advice.go:83`; `internal/host/probes.go:310`; `internal/host/schedule_wiring.go:342` | `r.Kind == "instance" && r.Hibernate` | `r.ActivatorOwned()` (the same answer for every binary row) |
| `internal/host/socket_advice.go:42`, `:121` | `rt.Hibernate` (no kind check) | `rt.ActivatorLeased()`. At `:121` it picks the diagnostic: a resident is activator-managed, so it gets the stray-supervisor line, never the "set hibernate=1" advice [pf 1.13, Astra R1 1] |
| `internal/release/pins.go:236` `BuildStateKept` | `rt.Hibernate && rt.Socket != "" && ...` | `rt.ActivatorOwned() && rt.Socket != "" && ...` (a registry predicate, so the package can import it). It must agree with the host's `keepsBuildState` (`internal/host/buildstate.go:367-376`), which reads `ActivatorManaged` and so widens with the first row [pf 1.13] |
| `internal/host/retention.go:396` (`settingsProtected`, `:346`, the record-side completeness check) | `r.KindOrDefault() != "instance" \|\| r.Unit != "" \|\| !r.HibernateOrDefault()` skips every non-hibernating record, so a resident whose box report is absent protects nothing and refuses nothing, and `retentionPass` (`:36`) can reach `release.DeleteVersion` (`:102`) for a build only its unreported build state names [Astra R3 2] | `... \|\| (!r.HibernateOrDefault() && r.Runtime != provision.RuntimeRootfsV1)`: a resident record needs a fresh, complete report like a hibernating one, and retention refuses (deletes nothing) when any is absent, stale or incomplete. The unit, kind and binary exclusions stay as on main |
| `internal/layout/pass.go:264` | every `ActivatorManaged` row converges | a rootfs row is skipped with `Result{Host, "kept", "rootfs instances are always nested"}` in both modes; `restoreHold` (`:529`) and the recheck it runs (`recheck`, `:559`) refuse one the same way |

Deliberately unchanged, each for the reason given (the implementer adds a one-line comment at each):
- `internal/schedule/converge.go:479`: `!rt.Hibernate` zeroes the idle window, which is right for a resident (it never sleeps, so no timer holds it awake).
- `internal/release/adopt.go:1241`: a resident adopts in the awake group, whose restart callback is a no-op for an exec row (`internal/host/rootrestart.go:433`); the scheduler moves it (a swap, through N1's staged start).
- `internal/host/restartscope.go:496`: a narrowed restart skips only a hibernating host; a resident is not asleep, so it goes to the same restart callback, the no-op above, and the scheduler moves it [pf 1.13].
- `internal/host/restart.go:765`, `internal/host/agent.go:4474` (`makeStartRoute`): unit-only paths; exec rows are bounced by the agent.
- `internal/appconfig/sync.go:641`: a resident's config change is a bounce, and the rootfs tick restarts it (Task 8).
- `internal/caps/converge.go`: exec rows never materialize capabilities (`internal/host/caps_pass.go:181`).
- `internal/status/snapshot.go:967-975`, `internal/console/overview.go`, `instances.go`, `view.go`: display; a resident reads as running, which is true.
- `internal/provision/seedswap.go:50`: a rootfs record carries no seed (D5).
- `internal/activator/activator.go:5013` (due wakes, in `sweepOnce`): a resident is never due-woken; the rootfs tick starts it.

(The first draft listed `internal/host/movesphase1.go:679` here. R4a of the claims cleanup deletes it, and Task 13 refuses every move earlier; the line is dropped [pf 1.13, 3.4].)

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
func TestFleetDBsStillExcludesHibernatingSidecars(t *testing.T) // [Astra R1 1] a hibernating binary sidecar with a DB path (as
	// sidecarRouteFor mints it): skipped by FleetDBsWithSkipped and listed by HibernatingHosts (the restore drill), as on main;
	// an always-on sidecar's DB is replicated box-wide as on main
// internal/rollout/rootfs_managed_test.go
func TestManagedIncludesResidentRootfs(t *testing.T)
// internal/release/rootfs_pins_test.go
func TestBuildStateKeptCoversResident(t *testing.T)     // BuildStateKept(resident) true; a binary awake row false; a binary hibernating row true
// internal/host/rootfs_advice_test.go
func TestSocketAdvisoryLeavesOwnedResident(t *testing.T) // warnExternalSockets(owns true) returns nothing for it; not owned, the
	// activator-managed diagnostic is the one logged; a hibernating sidecar with a socket answers as on main
func TestCurrentSocketProbeFollowsResident(t *testing.T)
func TestRetentionRefusesWithoutAResidentReport(t *testing.T) // [Astra R3 2] an app with a resident rootfs record and an otherwise
	// eligible build named only by its build state: the resident's report absent, older than buildStateReportMaxAge, and not
	// Complete each make settingsProtected refuse; through retentionPass with a recording store, zero DeleteVersion calls;
	// a binary always-on record and a unit record are still not required (as on main)
func TestResidentSettingsRefsWaitForBuildState(t *testing.T) // a resident's held settings refs refuse while its build state is unread:
	// the sweep never reads them as complete before keepsBuildState's read, so a pinned build is not swept
// internal/layout/rootfs_pass_test.go
func TestPassNeverMovesRootfsRows(t *testing.T)          // flat mode, nested rootfs row: Result "kept", files untouched, no journal
```

- [ ] **Step 2:** Run each package's tests with `-run` on the names above. Expected: FAIL.
- [ ] **Step 3:** Make the changes in the table. Do not touch `keepsBuildState`'s `claims` parameter; the cleanup removes it [pf 3.3].
- [ ] **Step 4:** Run Step 2's commands, then each touched package's existing tests on the families touched (`-run 'Reload|FleetDBs|Hibernating|Managed|Advisory|SocketProbe|Pass|ActivatorManaged|WakeRoute|BuildState|Pins|Sidecar|Drill|Retention|SettingsProtected'`). Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add internal/activator internal/edge internal/ops internal/rollout internal/release internal/host internal/layout
git commit -m "rootfs: every activator-ownership reader asks Route.ActivatorOwned; the layout pass never moves a rootfs row"
```

---

### Task 6: The environment contract (the cmd half)

**Review:** not cross-model (pre-flight §7): a pure composer, behind INV-5.

The worker half of the first draft (`rootfsWorkerVars` and the `prepare.go` worker branch) is W1's [pf 6.1].

**Files:**
- Create: `internal/activator/rootfsenv.go`, `internal/activator/rootfsenv_test.go`
- Test only: Plan 2's `startRootfsGen` (`internal/activator/rootfs.go:189`, A6) gets the generation's own socket from `StartGenExe` (D1); this task pins it
- Modify: `internal/activator/rootfs_invariants_test.go` (INV-5's composer row)

**Interfaces:**
- Consumes: Plan 2's `rootfsVars(vars map[string]string, sock, dbPath string) map[string]string` (web: `rootfsVars(b.agentOwnedVars(rt, sock+".control", fileEnv, haveControl), sock, dbPath)`, already in `startRootfs`, `rootfs.go:227`); `agentOwnedVars` (`internal/activator/backend_exec.go:2359`), `cmdVars` (`cmdunit.go:124`), `withVar`, `rootfsLaunchEnv` (`rootfs.go:93`).
- Produces:
  ```go
  // carlos run: rootfsVars(b.cmdVars(rt, fileEnv, dbPath, runID, runDir), rt.Socket, dbPath) (D1)
  func (b *ExecBackend) rootfsCmdVars(rt registry.Route, fileEnv map[string]string, dbPath, runID, runDir string) map[string]string
  ```

`CARLOS_SOCKET` and `CARLOS_DB` are set after the file environment, so a tenant's `.env` cannot point them elsewhere. Binary rows are untouched: their argv still carries `--socket` and `--db`, and no composer here runs for them. The environment is never logged. A launch file built from these vars always goes through `rootfsLaunchEnv`, never `childEnv`, which starts from `os.Environ()` (`backend_exec.go:2880`) [pf 1.6].

- [ ] **Step 1: Write the failing tests.** Production-wired: `nestedBackend(t, ctl, unit)` (`internal/activator/unitproc_test.go:225`) with `fakeControl`, a rootfs route, generations on, a `.env` holding `SHOP_MODE=live`, `CARLOS_SOCKET=/tmp/x` and `CARLOS_DB=/x`.

```go
func TestRootfsWebLaunchCarriesTheContract(t *testing.T) {
	// StartGenExe(ctx, rt, 7, true, id); read launch.gen.7.json from the instance directory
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
	// CARLOS_DB, CARLOS_RUN_ID and CARLOS_RUN_DIR set; the .env's CARLOS_SOCKET and CARLOS_DB lose
func TestBinaryLaunchUnchanged(t *testing.T)         // a binary row's launch.run.json argv has --socket and --db; no CARLOS_SOCKET key
```

INV-5 gains its composer row: with `t.Setenv("PATH", "/agent/bin")`, `rootfsLaunchEnv(b.rootfsCmdVars(...))` holds no `PATH` and no `HOME`, and adding `PATH=/app/bin` to the tenant's `.env` puts exactly that value there.

- [ ] **Step 2:** Run `go test ./internal/activator/ -run 'TestRootfsWebLaunch|TestRootfsCmdVars|TestBinaryLaunchUnchanged|TestRootfsLaunchFilesCarryOnlyComposedEnv' -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement the composer on Plan 2's `rootfsVars`. Plan 2's `StartGenExe` already passes the generation's socket to `startRootfs`; `TestRootfsWebLaunchCarriesTheContract` pins it.
- [ ] **Step 4:** Run Step 2's command and Task 1's guards. Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add internal/activator/rootfsenv.go internal/activator/rootfsenv_test.go internal/activator/rootfs_invariants_test.go
git commit -m "activator: CARLOS_SOCKET and CARLOS_DB for rootfs commands; the web contract pinned"
```

---

### Task N1: A rootfs row swaps, holds and takes a planned wake

**Review:** cross-model (pre-flight §7): the generation start in swaps, holds and planned wakes; a kill-proof refusal; a refusal classification.

On main a rootfs row can never swap, hold or take a planned wake. The overlap successor (`spawnSuccessor`, `swap.go:398`), the hold pin and every planned wake (`spawnPlanned`, `wakeplan.go:388`, through `startPinnedAt`, `swaphold.go:467`) call `ExecBackend.StartStaged` (`genbackend.go:230`). Its nested arm calls `spawnUnitFrom` (`backend_exec.go:2445`), whose `nestedGate` (`:2740`) refuses a rootfs row with `errRootfsBinaryLaunch`, and `verdictOf` reads that as gateNoOwnership (`swap.go:248`). Under D2 that is every deploy and every resident restart the scheduler plans [pf 1.1]. Tasks 7, 8, 10 and 11 build on this task.

**Files:**
- Modify: `internal/activator/genbackend.go`: `StartStaged` (`:230`, the rootfs arm); `KillHost` (`:583`) and `EmptyHost` (`:623`) refuse a rootfs row; the `SplitBackend` forms (below each) forward the refusal
- Modify: `internal/activator/swap.go`: `genHealthy` (`:358`) takes the row and waits `healthBoundFor(rt)`; `internal/activator/wakeplan.go`: `verdictFloorGate` (`:478`) takes the bound, and `spawnPlanned` (`:370`) passes `healthBoundFor(rt)`
- Modify: `internal/activator/backend_exec.go`: `HasSidecar` (`:2985`) answers false for a rootfs row; `StartSidecar` (`:2991`) keeps refusing rootfs
- Modify: `internal/activator/rootfs.go`: `startRootfsFromLive` (`:168`) returns the identity it resolved and `startRootfsGen` (`:189`) puts it on the `Gen`; `internal/activator/identity.go` (`stagedIdentityOf`, beside `stagedExeOf` at `:98`)
- Modify: `internal/instancectl/client.go`: `CmdRootfs` (`:484-506`) types root's pre-start answers
- Create: `internal/activator/rootfs_service.go` (this task's part: `healthBoundFor`), `internal/activator/rootfs_staged_test.go`
- Modify: `internal/activator/rootfs_invariants_test.go` (INV-1's behaviour table, INV-4 rows)

**Interfaces:**
- Consumes: Plan 2's `rootfsGates` (`rootfs.go:128`), `spawnRootfs(ctx, rt, sock, n, id) (*unitProc, string, error)` (`rootfs.go:269`, which returns once the unit runs, before any health wait), `startRootfsGen` (`rootfs.go:189`), `startRootfsFromLive` (`rootfs.go:168`), `refuseRootfs` (`rootfs.go:65`), `rootfsHealthTimeout`, `spawnHealthTimeout` (`backend_exec.go:43`), `instancectl.startRefused` (`client.go:438`), `ErrStartRefused` (`client.go:434`).
- Produces:
  ```go
  func healthBoundFor(rt registry.Route) time.Duration // rootfsHealthTimeout (120 s) for a rootfs row; spawnHealthTimeout (30 s) otherwise
  // stagedIdentityOf is g's full staged identity [Astra R1 3]: genIdentity (generations_file.go:220) answers two values and
  // only Version and StagedPath, which the manifest digest check and /cmd cannot use. It refuses a Gen with no StagedPath
  // or no Digest, so nothing downstream runs on a partial identity.
  func stagedIdentityOf(g Gen) (release.StagedIdentity, error) // {g.Build, g.StagedPath, g.Digest, g.Demand}
  func (a *Service) genHealthy(ctx context.Context, rt registry.Route, g Gen) error // waits healthBoundFor(rt)
  func verdictFloorGate(gate func() error, healthBy time.Time, bound time.Duration, left *time.Duration) func() error
  var errRootfsKillHost = errors.New("activator: a rootfs row has no host cgroup to kill or prove empty")
  // CmdRootfs: 403 -> ErrStagedImage (today); startRefused(status) -> ErrStartRefused; 502 and transport stay plain
  ```

Rules:
- **`StartStaged`'s rootfs arm** keeps `StartStaged`'s contract, which every caller relies on: it returns the process as soon as it runs, and the caller does the one bounded health check (`startPinnedAt`, `swaphold.go:481`, under its `healthBy`; `swapOverlap`, `swap.go:582`) [Astra R1 2]. So it must not call `startRootfsGen`, whose `startRootfs` waits for health itself (`rootfs.go:234`) and, after stopping an unhealthy unit, answers a nil process and an ordinary error (`rootfs.go:252`): `spawnPlanned` reads that as nothing ran (`wakeplan.go:419-424`), records no failure of B and does not fall back, and a hold loses its execution evidence. The arm checks the runtime first, before `genLayout`: for `rt.Runtime == registry.RuntimeRootfsV1`, `id, err := stagedIdentityOf(g)` (an empty `StagedPath` or `Digest` is refused with `refuseRootfs`: a swap never starts the live link); `b.rootfsGates(rt)`; `release.VerifyStaged(id)`; then `up, ver, err := b.spawnRootfs(ctx, rt, sock, g.N, id)` with `sock = nestedGenSocketIn(runDir, g.N)`. It returns `(g', up, err)` with `g'` carrying `N`, `Socket`, `Control`, `Build = ver` and the full identity, and `g.Tier` kept from `GenTier`, as the binary arms do. Errors follow `spawnRootfs`'s contract (spawnUnitFrom's): a handle comes back whenever the unit may have run, so `startMayHaveRun` and `genStartUnproven` see it. The exec gate rides in on `ctx` (`withExecGate`) and `rootfsGates` runs first, so a refused start asks root nothing. The binary arms are unchanged (INV-6).
- **Every rootfs `Gen` carries its full identity** [Astra R1 3]: `startRootfsGen`'s live-link branch (`id == nil`, `rootfs.go:202-203`; the fill at `:219-221` runs only when `id != nil`) today leaves `g.StagedPath` and `g.Digest` empty, because `startRootfsFromLive` drops the identity it resolved. It returns that identity, and `startRootfsGen` fills `g.StagedPath`, `g.Digest`, `g.Demand` and `g.Tier` from it in both branches, so `stagedIdentityOf(e.gen)` never refuses a rootfs generation that is running.
- **The health bound** [pf 1.2]: `genHealthy` and `verdictFloorGate` use `healthBoundFor(rt)` where they used `spawnHealthTimeout`. With the staged arm above, the caller's check is the only health wait a staged rootfs generation gets, so it must be the rootfs bound, or a 40 to 120 s boot fails health on every swap and loses its verdict window on every first wake. A binary row stays at 30 s (INV-6).
- **`CmdRootfs`'s typed refusal** [pf 1.7]: as `startRootfsQuery` does for `/start` (`client.go:446-458`, final review I1): `status == 403` is `ErrStagedImage`; `startRefused(status)` (400, 409, 501, 503, 507) is `ErrStartRefused`; anything else, 502 and transport included, stays plain. Root's pre-start `/cmd` answers are 501 (`instancectl/rootfs.go:1017`), 409 (`:1022`, `:1045`), 503 (the probe, through `rootfsPreflight`) and 400. The callers mark both with `refuseRootfs` (Tasks 10 and 12), which `verdictOf` already reads as a refusal (`swap.go:247`).
- **`KillHost` and `EmptyHost`** [pf 2.2] return `errRootfsKillHost` for a rootfs row, never nil, before any cgroup is opened: they read `carlos-exec@<host>`, where an absent cgroup counts as proven, and a rootfs process never lives there. Today only binary sidecar-worker generations (`opset.go:295`) and flat rows (`opset.go:363`, `:406`, `:451`) reach them; this makes a later path that reaches them with a rootfs row fail closed. INV-1's guard already keeps `hostKiller` and `hostEmptier` out of rootfs files.
- **`HasSidecar`** [pf 1.14] answers false for a rootfs row: it stats `<host>-sidecar.env` in the tenant-writable instance directory, and for a rootfs row the co-spawn would be refused by `nestedGate` and retried by `sidecarWanted` every sweep. This closes Plan 2's "seed/sidecar/cmd refuse until Plan 3" carry (ledger 76): seeds by D5 and `RouteFor`, cmd by Task 12's rootfs arm, sidecar here.

- [ ] **Step 1: Write the failing tests** in `rootfs_staged_test.go`, production-wired where root is asked: `nestedBackend` (`unitproc_test.go:225`) with Plan 2's `fakeControl` (it implements `RootfsControl`), a rootfs row, generations on, build B staged with its root-written manifest; the Service tests drive the real `Service.Swap` and `spawnPlanned`, not `fakeBackend`.

```go
func TestOverlapSwapStartsTheRootfsGeneration(t *testing.T) // Service.Swap overlap, incumbent gen 1, attempt B: fakeControl's log has
	// StartRootfs for generation 2 with B's path and digest (never a binary start); SwapOK; e.gen.N == 2
func TestHoldSwapStartsTheRootfsGeneration(t *testing.T)    // ModeHold: the pinned start is StartRootfs with the pin's image; SwapOK
func TestPlannedWakeStartsTheRootfsGeneration(t *testing.T) // spawnPlanned booting B: StartRootfs for the planned generation with B's image
func TestStartStagedRefusesARootfsLiveLink(t *testing.T)    // g.StagedPath "": errors.Is(err, errRootfsRefused); fakeControl asked nothing
func TestStartStagedKeepsTheGenerationsTier(t *testing.T)   // the returned Gen's Tier is GenTier(rt, B); the StartRootfs memory_max is its MemoryMax
func TestStagedRootfsStartReturnsBeforeHealth(t *testing.T) // [Astra R1 2] StartStaged on a rootfs row whose web never answers returns
	// a non-nil handle at once, with the full identity on the Gen; it waits no health itself
func TestUnhealthyRootfsPlannedWakeFailsB(t *testing.T)     // real spawnPlanned wiring, fakeControl, web never answers: B's failure is
	// recorded (w.failed), the planned fallback to the good build runs, the unhealthy unit is stopped and proven
func TestUnhealthyRootfsHoldReportsDown(t *testing.T)       // ModeHold, web never answers: SwapDown with execution evidence (pinExec),
	// never a cancelled no-run
func TestEveryRootfsGenCarriesItsIdentity(t *testing.T)     // StartGen (live link) and StartGenExe on a rootfs row: the Gen has
	// StagedPath, Digest and Demand of the image root was asked for; stagedIdentityOf(g) succeeds; a Gen without Digest refuses
func TestRootfsHealthWindowIsTheRootfsBound(t *testing.T)   // [Astra R1 11] spawnHealthTimeout 300 ms, rootfsHealthTimeout 2 s, a web that
	// first answers at 900 ms; through the real planned-wake and overlap wiring: the rootfs generation is healthy and serves; the
	// same timing on a binary row fails health. healthBy is set far enough out that verdictFloorGate's floor is not what decides
	// (today's 30 s window and 20 s floor would pass a 100 s-ahead healthBy without proving the change)
func TestCmdRootfsRefusalsAreTyped(t *testing.T)            // a unix-socket HTTP stub behind instancectl.NewClient answering /cmd with
	// 400, 409, 501, 503: errors.Is(err, ErrStartRefused); 403: ErrStagedImage; 502: neither
func TestKillHostAndEmptyHostRefuseRootfs(t *testing.T)     // ExecBackend and SplitBackend, rootfs row, cgroup absent: both return
	// errRootfsKillHost, OpenCleanup never called
func TestHasSidecarFalseForRootfs(t *testing.T)             // a planted <host>-sidecar.env: false for a rootfs row; StartSidecar still refuses it
```

INV-1's behaviour test lands here: `TestEveryRootfsProofNamesTheRootfsUnit`, a table over each rootfs handle's Stop, Poll and Kill (this task: a rootfs generation's `unitProc` and `KillHost`/`EmptyHost`), whose fakes have no binary unit and a populated reported group (`unitEvents` answers populated), so every handle stays unproven and both host verbs refuse. Tasks 10 and 12 and W1 add their handles. INV-4's table gains `fmt.Errorf("%w: x", instancectl.ErrStartRefused)` from `/cmd`, marked by `refuseRootfs`.

- [ ] **Step 2:** Run `go test ./internal/activator/ -run 'TestOverlapSwapStartsTheRootfs|TestHoldSwapStartsTheRootfs|TestPlannedWakeStartsTheRootfs|TestStartStaged|TestStagedRootfsStartReturnsBeforeHealth|TestUnhealthyRootfs|TestEveryRootfsGenCarriesItsIdentity|TestRootfsHealthWindow|TestCmdRootfsRefusalsAreTyped|TestKillHostAndEmptyHost|TestHasSidecarFalse|TestEveryRootfsProofNamesTheRootfsUnit' -count=1` under the short `TMPDIR`. Expected: FAIL.
- [ ] **Step 3:** Implement to the rules.
- [ ] **Step 4:** Run Step 2's command, Task 1's guards and goldens, and the families the edits touch: `-run 'Swap|Hold|Planned|FirstWake|Overlap|KillHost|EmptyHost|Sidecar|StartStaged|Verdict'`. Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add internal/activator internal/instancectl/client.go
git commit -m "activator: StartStaged starts rootfs generations; the rootfs health bound in swaps and planned wakes; CmdRootfs types root's refusals; KillHost, EmptyHost and HasSidecar refuse rootfs rows"
```

---

### Task 7: Where a rootfs row may start, and how long its wake may take

**Review:** cross-model (pre-flight §7): gates before the lease; D7 writes a file into the tenant-writable directory.

**Files:**
- Modify: `internal/activator/rootfs_service.go` (this task's half), create `internal/activator/rootfs_gate_test.go`
- Create: `internal/activator/rootfsdb.go`, `internal/activator/rootfsdb_test.go` (D7, Astra R1 finding 8)
- Modify: `internal/activator/activator.go`: `doWake` (`:2114`: the gate after step 0's refresh and before step 0.5 at `:2161`; after step 2 at `:2302` the served-never-empty check and the placeholder; after step 5 at `:2616` the placeholder's first sync, in step 5b's shape at `:2628`), `begin` (`:1484`, the gate before an entry is made), `serveWakeError` (`:5494`)
- Modify: `internal/activator/backend_unit.go` (beside `SplitBackend.SeedPlaced`, `:316`): `SplitBackend.PlaceRootfsDB` and `SplitBackend.rootfsStartable`, each forwarding to `b.Exec` for an exec-backed row whose `Exec` implements the interface and refusing otherwise (`errNoRootfsDB`; `refuseRootfs(errNoRootfsControl)`). Production builds the service over a `SplitBackend` (`internal/host/agent.go:524`), whose fields promote nothing, so an interface only `ExecBackend` implements is invisible in production [Astra R1 4]
- Create: `internal/activator/rootfs_ctl_harness_test.go` (`rootfsCtlHarness`, below)
- Create: `internal/activator/production_backend_test.go`: `productionBackend(t, eb *ExecBackend) *SplitBackend`, the composition `agent.go:524` builds (`&SplitBackend{Exec: eb, Unit: &UnitBackend{OptDir: ...}}`), and `TestProductionBackendImplementsRootfsSeams`, which asserts the production composition satisfies every interface Plan 3 adds (this task: `rootfsStartable`, `rootfsDBPlacer`; Task D: `ProcessReader`; R1: `ReleaseBackend`; W1: `RootfsWorkerBackend`) and that a unit-backed row is refused by each
- Modify: `internal/activator/wakeplan.go:381` and `awaitWake` (`activator.go:1606`, its deadline at `:1621`): `firstWakeBudgetFor(rt)`
- Modify: `internal/host/rollout.go:406`: `svc.ArmRootfs()` once the manager has armed (not in `refuseManaged`, `:210`)
- Modify: `internal/activator/rootfs.go` (Plan 2's `rootfsGates` and `rootfsGateCheck`, `:128-162`, take a `ctx`) and the two `ExecBackend` hooks they call, `RootfsOK` and `RootfsPlacement` (`backend_exec.go:218-219`, wired at `host/rootfsplacement.go:360-361`), which become `func(context.Context) error` and `func(context.Context, registry.Route) error`; `internal/host/rootfsplacement.go`: the readiness ask (`ready`, `:345-353`) and the fleet owner read (`read`, `:228-231`) derive their deadlines from that `ctx` instead of `context.Background()` [Astra R3 1]
- Modify (the startup proof, Astra R3 3; controller ruling): `internal/host/agent.go` (the `Sweep` wrapper, `:660-668`, calls `svc.MarkRootfsSwept()` on a clean sweep and never otherwise). No `instancectl` file changes for it [pf 4.2]

**Interfaces:**
- Consumes: `a.gens`, `runs.MaxTimeout`, `firstWakeKillReserve` (`wakeplan.go:232`), N1's `healthBoundFor`, Plan 2's `rootfsGates` (`rootfs.go:128`) and `refuseRootfs`.
- Produces:
  ```go
  func (a *Service) ArmRootfs()                    // a.rootfsArmed.Store(true); only internal/host calls it
  // rootfsStartable is the backend's own rootfs gates, asked before the lease. ExecBackend answers rootfsGates(rt);
  // SplitBackend forwards to its exec side and refuses a unit-backed row. A backend without it refuses a rootfs row
  // (refuseRootfs(errNoRootfsControl)): there is no unchecked path. It may do I/O (the control service's readiness,
  // a cached owner read), so it is never called with a.mu held [Astra R1 8].
  type rootfsStartable interface{ rootfsStartable(ctx context.Context, rt registry.Route) error } // ctx bounds every I/O it does
  // Two halves, so nothing slow runs under a.mu [Astra R1 8]:
  func (a *Service) rootfsRefusalLocked(rt registry.Route) error // cheap, under a.mu: nil for a binary row with a valid
  	// runtime; !registry.ValidRuntime(rt.Runtime) -> errRuntimeUnknown; !a.gens || !a.rootfsArmed.Load() -> errRootfsUnarmed;
  	// !a.rootfsSwept.Load() -> errRootfsUnswept (the startup proof below)
  func (a *Service) MarkRootfsSwept() // a.rootfsSwept.Store(true); only internal/host calls it, once, when the startup sweep
  	// answered with no error; never cleared, and never set later in the Service's life
  var errRootfsUnswept = errors.New("activator: rootfs instances stay off until the agent restarts: the startup sweep did not prove every leftover unit gone")
  func (a *Service) rootfsStartRefusal(ctx context.Context, rt registry.Route) error // never with a.mu held: the locked half
  	// (taking a.mu briefly), then the backend's rootfsStartable(rt), shared per host (a singleflight, so a request storm on a
  	// cold host asks the gates once). Every non-nil answer of either half is marked with refuseRootfs (errRootfsRefused).
  var errRootfsUnarmed, errRuntimeUnknown, errRootfsReplicaMissing error
  func firstWakeBudgetFor(rt registry.Route) time.Duration // firstWakeBudget; rootfs: healthBoundFor(rt) + firstWakeKillReserve

  // D7: the empty SQLite database of a rootfs first boot. ExecBackend has it; SplitBackend forwards it.
  type rootfsDBPlacer interface {
  	PlaceRootfsDB(ctx context.Context, rt registry.Route) error
  }
  var errNoRootfsDB = errors.New("activator: this backend cannot place a rootfs instance's database")
  func emptySQLiteDB() ([]byte, error) // built once per process (sync.Once), in a private temp dir the agent owns:
  	// sql.Open("sqlite", path), "PRAGMA busy_timeout=5000", "PRAGMA journal_mode=WAL" (writes page 1), Close, read, remove
  ```

`rootfsCtlHarness` (`rootfs_ctl_harness_test.go`, created here; Task 12 and Group R reuse it) is the real control handler behind an `ExecBackend` (Astra R1 finding 1): a real `instancectl.Server` (`Handler()`, `internal/instancectl/server.go:380`) on a unix socket under the short `TMPDIR`, with `PeerOK` returning nil; `Systemctl` a fake keyed by unit name (each unit's `show` answer, and `start`/`stop` recorded in order and changing that unit's state); `CgroupRoot` a fixture tree whose `cgroup.events` per unit the test sets; `OptDir` with build B staged at `release.VersionPath` and its root-written staged manifest (Plan 2's rootfs server fixture shape); `HostApp` answering the row's account and app; `ExeRoot` and `DropInDir` under `t.TempDir()`; a switch that makes the handler answer `/cmd` with a chosen pre-start status. The `ExecBackend` is `nestedBackend` with `Control: instancectl.NewClient(sock)` and `CgroupEvents` reading the same fixture tree. The binary `carlos-instance-cmd@<host>.service` exists in no answer: `show` reports it with no invocation and inactive, and its cgroup is absent, so a test passes only if every poll, stop and proof names the rootfs unit. It also answers `/sweep` from the same systemctl fake, with a switch for a unit that will not stop.

The method is `rootfsStartRefusal`, not `rootfsRefusal`, because Plan 2's `rootfsRefusal` is the wrapper type `refuseRootfs` builds (`rootfs.go:58`). The first draft's `errRootfsClaim` and its claim reason are struck: Plan 3 reads no claim switch, and Plan 2's gates still refuse under it (`rootfs.go:155`), which this gate inherits [pf 3.1].

Rules:
- **Refuse before the lease (INV-3)** [pf 2.1]: `doWake` and `begin` refuse a rootfs row before `Acquire`, `Restore`, `LiveIdentity`, `recordBuild` or any entry state: `acquires == restores == materialized == 0`. Where each half runs [Astra R1 8]: `begin` asks `rootfsRefusalLocked` under its lock; on the path that would make a new entry (no live entry for the host) it drops `a.mu`, asks `rootfsStartRefusal`, retakes `a.mu` and re-checks from the top of its loop (an entry made meanwhile is coalesced on, as today), so an awake instance's requests never pay the gates and a cold one's pay them once per wake attempt; `doWake` asks `rootfsStartRefusal` off `a.mu` before step 0.5, for wakes that did not come through `begin` (due wakes, planned wakes, the tick); Task 8's tick asks it off `a.mu` for each candidate before it takes the lock to start one. Plan 2's `rootfsGates` still runs inside `Backend.Start`, after `Acquire`, `Restore` and `LiveIdentity` (which materializes the live link); asking it here first means a refused row pays none of that. The wake's member event is `RFS-3-C12` with the fragment `RFS-3-C14` for unarmed. An unknown runtime and a backend gate refusal log only (no member can cause the first; the second carries Plan 2's reason in the log). `serveWakeError` answers these 503 "instance failed to wake" (today's text). Task 8 asks the same gate in `rootfsTick`.
- `errRuntimeUnknown` is also returned for a binary-looking row whose `Runtime` is not valid, so no future value degrades to a binary launch.
- **The startup proof** [Astra R3 3]. After an agent restart the old Service's obligations (a run's hold, Group R's release record, a worker's stray) are gone from memory, and `BindsTo` asks systemd to stop the old units but supplies no proof. On main `startActivator` (`internal/host/layoutleg.go:354`) calls `start()` whether or not the startup sweep succeeded, root keeps a unit's files when it cannot prove termination (`instancectl/server.go:986-995`), and `ReadyRootfs` (`instancectl/rootfs.go:1303`) reports only the probes, not that result. So rootfs admission opens only on a proven startup sweep: `rootfsRefusalLocked` answers `errRootfsUnswept` until `MarkRootfsSwept`, which the `Sweep` wrapper (`agent.go:660`) calls when the startup sweep answers with no error (`instancectl.Client.Sweep` already joins "some instance units would not stop" on a 502, `client.go:339-345`). After a failed sweep, a transport error included, rootfs admission stays closed for the Service's life, with one log line naming the reason, and opens only when the agent restarts and its next startup sweep is clean (controller ruling, 2026-10-26). There is no retry: a second full sweep after `Start` would stop this agent's own units (`handleSweep` stops every instance unit, `server.go:937-939`), and a rootfs-only sweep would change `instancectl` beyond `client.go` [pf 4.2]. Binary rows are unaffected (INV-6). This is the shape main already uses for seeds, which trust an unproven stop only after a successful startup sweep, for the agent's life (`seedSweptAtStart`, `agent.go:636-640`). It covers Group A's runs and residents and Groups R and W alike, since every rootfs start passes `rootfsRefusalLocked`.
- **Request budget** [pf 2.1]: the early gate's placement read is Plan 2's coalesced owner cache (at most 12 GET an hour per account with a record, 120 without). Residency adds no S3 read beyond a cache miss, and D7 adds one sync per first boot. A refused resident costs no lease cycle.
- The first-wake budget: a planned first wake of a rootfs build gets the rootfs health bound plus the kill reserve, so a 120 s Rails boot is judged on its own bound, not the binary 55 s. N1 already sizes the verdict floor to the same bound.
- Served never boots empty (Review Focus 4): after `Restore` reports `fresh` for a rootfs row whose `GoodVersion != ""`, the wake refuses with `errRootfsReplicaMissing` (member event `RFS-3-C15`), gives the lease back and starts nothing, and no placeholder is written. A first boot (`GoodVersion == ""`) proceeds. This check runs before the placeholder below and is not changed by it: the placeholder is only ever written for a row that has never served.
- The placeholder (D7, Review Focus 8): on a rootfs first boot (`fresh`, `GoodVersion == ""`), right after the check above and still under the wake's lease (step 1), before `web` (Group R's release, when it lands, runs between the two): `PlaceRootfsDB(ctx, rt)` through `rootfsDBPlacer`; a backend without it fails the wake with `errNoRootfsDB` and gives the lease back. A placement error fails the wake the same way (nothing has started). Then `ctx.Err() != nil || !a.wakeAllowed(host)` is checked again, as after `Restore`. A binary row never takes this path: it has its seed and creates its own file.
- `ExecBackend.PlaceRootfsDB`: the database path is the row's nested `DBPath` (Task 4), split with `splitDBPath` (`seedplace.go:327`). The instance directory is the tenant uid's to write, so the file is written as `placeSeed` writes one (`seedplace.go:373`): `emptySQLiteDB()`'s bytes to `.carlos-db-placeholder.tmp` through `instancefs.OpenBeneath(dir, tmp, O_CREATE|O_EXCL|O_WRONLY, 0o600)`, fsync, pinned by identity (`openSameFile`, `sameFileAt`, `seedplace.go:415`, `:433`), `lease.CheckDB` through the descriptor, then `instancefs.RenameBetweenNoReplace` (`instancefs/dirs_linux.go:137`) onto the base name [pf 8.6]. EEXIST means something is at the base name: `Restore` saw none, so something else made it; the file there, of any kind, is left alone and the refusal logged, and it is never overwritten. There is no check-then-rename window. The temp name is removed on every path. The SQLite driver never opens a tenant-writable path; it only ever opens the agent's private copy.
- First sync: after step 5's `Replicate`, a wake that placed the placeholder calls `SyncAndWait` on the replica once (the shape of step 5b, `SeedPlaced`), so the replica holds a database before the scheduler can record the build as good. A failed sync logs and does not fail the wake: the replicator keeps trying on its interval and the next sleep's checkpoint uploads it. If neither lands and the local file is later lost, the next wake reads "served, no database, no replica" and refuses (`RFS-3-C15`), which is the safe direction.

- [ ] **Step 1: Write the failing tests** with `fakeBackend` (`internal/activator/activator_test.go:353`, gaining `restores` and `materialized` counters and an optional `rootfsStartable` answer):

```go
func TestRootfsRefusalPrecedesTheLease(t *testing.T)    // INV-3. table over every reason: unknown runtime; gens off; ArmRootfs not
	// called; and each of Plan 2's gate reasons through rootfsStartable (not nested-ready, layout flat, layout fenced, probe not
	// passed, no probe, placement refused, no placement check, claim switch on, no rootfs control half); the startup sweep not yet proven (`MarkRootfsSwept` not called). Through doWake and
	// begin: acquires == restores == materialized == 0, no recordBuild, no entry left; ServeHTTP 503. Task 8 adds rootfsTick rows.
func TestRootfsAdmissionWaitsForTheStartupProof(t *testing.T) // [Astra R3 3] a replaced Service over a rootfsCtlHarness whose sweep
	// answers Failed for a leftover rootfs cmd unit (its cgroup populated): the readiness probes pass, yet a request, the tick and a
	// RunCmd cause no Acquire, no Restore and no launch (errRootfsUnswept); and admission stays closed for the Service's life: after
	// the leftover's cgroup empties, an hour of fake time and many ticks later, still no Acquire and no second sweep; a new Service
	// whose startup sweep is clean (MarkRootfsSwept) wakes the instance on the next request
func TestStartupSweepMarksOnlyWhenClean(t *testing.T)   // internal/host: the Sweep wrapper calls MarkRootfsSwept on a nil answer and not
	// on a 502 (some units would not stop) or a transport error; it never sweeps twice
func TestRootfsGatesRunOffTheLock(t *testing.T)         // [Astra R1 8] rootfsStartable blocks on a channel for host A: a request to
	// binary host B and to awake host C completes meanwhile, and Shutdown is not held up by A beyond its ctx; awake host C's
	// requests never call rootfsStartable; 20 concurrent cold requests to A call it once
func TestRootfsGatesThroughTheProductionBackend(t *testing.T) // productionBackend over a nestedBackend with RootfsOK failing: a wake
	// is refused before Acquire; a unit-backed rootfs row is refused by SplitBackend.rootfsStartable
func TestRootfsWakeRefusedUnarmed(t *testing.T)         // gens on, ArmRootfs not called: refused, event C12 with C14; after ArmRootfs it wakes
func TestBinaryWakeNotGated(t *testing.T)               // a binary hibernating row wakes with neither armed
func TestUnknownRuntimeNeverWakes(t *testing.T)         // Runtime "rootfs-v2", Hibernate true: refused, acquires 0
func TestServedRootfsNeverBootsEmpty(t *testing.T)      // restoreFresh true, row GoodVersion "v1": wake error is errRootfsReplicaMissing,
	// fb.starts == 0, fb.releases == 1
func TestFirstRootfsWakeMayBootFresh(t *testing.T)      // restoreFresh true, GoodVersion "": fb.starts == 1, fb.seeds == 0 (no seed for rootfs),
	// fb.placeholders == 1, logged before the start; the rep's SyncAndWait called once after Replicate
func TestServedRootfsPlacesNoPlaceholder(t *testing.T)   // restoreFresh true, GoodVersion "v1": fb.placeholders == 0 (the refusal above, unweakened)
func TestBinaryFreshWakePlacesNothing(t *testing.T)      // binary hibernating row, restoreFresh true: fb.placeholders == 0, the seed runs as today
func TestRootfsPlaceholderFailureStartsNothing(t *testing.T) // PlaceRootfsDB errors: wake fails, fb.starts == 0, lease given back;
	// a backend without rootfsDBPlacer: errNoRootfsDB, same
// internal/activator/rootfsdb_test.go, production-wired: a real ExecBackend (nestedBackend, unitproc_test.go:225), the real
// Restore (restoreReplica, the package var, stubbed over a test bucket directory: a replica is a file copied there), and a
// lease fake whose Replicator.SyncAndWait copies the local database into that directory
func TestPlaceRootfsDBWritesAnEmptySQLiteDatabase(t *testing.T) // file at NestedDBPath, lease.CheckDB passes, journal mode wal,
	// no tables, mode 0600; a planted symlink or file at the base name is left as it was, nothing is written through it, and
	// the temp name is gone
func TestRootfsAppWithoutSQLiteRestarts(t *testing.T)   // Review Focus 8. A web fake that serves and never opens CARLOS_DB:
	// first wake places the placeholder, serves, and the test bucket holds it after the first sync; set GoodVersion "v1";
	// (a) stop and wake again on the same box: the warm file is used, no refusal, no new placeholder;
	// (b) remove the local database (a new box or a lost disk) and wake: Restore restores from the test bucket, not fresh,
	//     the wake serves, no errRootfsReplicaMissing;
	// (c) empty the test bucket too and wake: errRootfsReplicaMissing, nothing started, no placeholder written
```

INV-4's table gains `errRootfsUnarmed` and `errRuntimeUnknown`, each marked by `refuseRootfs`.

- [ ] **Step 2:** Run `go test ./internal/activator/ -run 'TestRootfsRefusalPrecedesTheLease|TestRootfsAdmissionWaitsForTheStartupProof|TestRootfsGatesRunOffTheLock|TestRootfsGatesThroughTheProductionBackend|TestProductionBackendImplementsRootfsSeams|TestRootfsWakeRefused|TestBinaryWakeNotGated|TestUnknownRuntimeNeverWakes|TestServedRootfsNeverBootsEmpty|TestFirstRootfsWakeMayBootFresh|TestServedRootfsPlacesNoPlaceholder|TestBinaryFreshWakePlacesNothing|TestRootfsPlaceholderFailureStartsNothing|TestPlaceRootfsDB|TestRootfsAppWithoutSQLiteRestarts' -count=1` (the production-wired ones need the short `TMPDIR` of the Global Constraints). Expected: FAIL.
- [ ] **Step 3:** Implement; write `RFS-3-C12`, `C14` and `C15` from the deck and add their ids to the built list.
- [ ] **Step 4:** Run Step 2's command, Task 1's guards, the restore and seed families the new step sits beside (`go test ./internal/activator/ -run 'Restore|Seed|Fresh' -count=1`), and `go test ./internal/host/ -run 'TestRollout|TestStartupSweepMarksOnlyWhenClean|Placement|Sweep' -count=1`. Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add internal/activator internal/host approved_rootfs_copy_test.go
git commit -m "activator: rootfs rows refused before the lease, and, for the agent's life, after a startup sweep that did not prove every leftover gone; unless overlap swaps are armed and the box's rootfs gates pass; first boot places an empty database; never boot empty after serving"
```

---

### Task 8: Residency: always-on nested instances

**Review:** cross-model (pre-flight §7): crash detection, stop accounting, restarts under a lease.

**Files:**
- Modify: `internal/activator/rootfs_service.go` (residency), `internal/activator/activator.go`: `actEntry` (`:469`, `resident bool`), `Service` (`:1134`, the residency fields), `Start` (`:4451`, the second ticker), `sweepOnce` (`:4533`; the idle exemption at `hibernates :=`, `:4693`), `begin` (`:1484`, the backoff refusal), `wake` (`:1760`, the outcome hook in its final critical section), `finishStop` (`:4378`, the stop hook), `serveWakeError` (`:5494`, `errResidentBackoff`)
- Create: `internal/activator/rootfs_resident_test.go`

**Interfaces:**
- Consumes: `registry.Registry.ResidentInstances` (through `a.due`), Task 7's `rootfsStartRefusal`.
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
  	starting bool   // a proactive wake of this host is in flight
  	restarts int
  	refused  string // the current refusal's text, "" when none: logged once per change
  }
  type errResidentBackoff struct{ retryAfter time.Duration }
  func (a *Service) rootfsTick()                                   // reserves; never does I/O
  func (a *Service) residentJob(ctx context.Context, rt registry.Route) // the gates off the sweeper, then the re-checked start
  // Service.lifeCtx: cancelled as Shutdown begins
  func (a *Service) superviseRootfsLocked(e *actEntry) // a no-op in group A; W1 fills it with worker supervision
  func (a *Service) noteResidentWakeLocked(e *actEntry, err error)
  func (a *Service) noteResidentStopLocked(e *actEntry)
  // Service: residents map[string]*residentState; residentStarting int; residentJitter func() float64
  ```

`rootfsTick` runs on its own `residentPoll` ticker inside the sweeper goroutine `Start` launches, after `<-a.Startup`, so Shutdown's `close(sweepStop); <-sweepDone` (`:5223`) stops it with the sweep. Each tick:

1. Off `a.mu`: `routes, err := lister.ResidentInstances()`. An error logs and ends the tick. It is never read as "no residents": nothing is stopped and nothing forgotten (incomplete discovery is not retirement).
2. Under `a.mu`, return if `a.shuttingDown`. For every awake rootfs entry (resident or not) whose `e.proc.Exited()`: `e.unexpectedExit = true; a.beginStopLocked(e, StopExited)`, the sweep's own crash arm (`:4614`), so a crash is seen within 2 s rather than the sweep's 30. Then `a.superviseRootfsLocked(e)` for every awake rootfs entry: one hook, a no-op until W1 [pf 6.1].
3. Forget `a.residents[host]` for hosts no longer listed. For each listed route, in host order, skip when: `a.fences[host] != 0`; any live entry; `a.unprovenWakes[host]` or `a.straySidecars[host]` (the uncertainty latches; Group R adds its release record); `st.starting`; `a.now().Before(st.retryAt)`; `a.residentStarting >= residentStartCeiling` (stop the loop). A route that passes every skip and `rootfsRefusalLocked` is a candidate. The tick reserves it under `a.mu` (`st.starting = true`, `a.residentStarting++`, so the four-job ceiling bounds gate checks and starts together) and hands it to `go a.residentJob(a.lifeCtx, rt)`. The tick never does a gate's I/O: it runs inside the sweeper goroutine, whose lease check (`activator.go:4606`) every awake entry depends on, and which Shutdown waits for before stopping anything (`:5222-5224`) [Astra R3 1]. `residentJob`, off the sweeper: `rootfsStartRefusal(ctx, rt)` with `ctx` the Service's lifetime context (cancelled when Shutdown begins), so a blocked readiness ask or owner read ends with it; then under `a.mu` it re-checks admission from the top (no fence, no live entry, no latch, not shutting down, still reserved by this job, `rootfsRefusalLocked`) before it publishes anything. A refusal clears the reservation, sets `st.refused` and counts no failure, with one log line per change of `st.refused` and, for unarmed, one `RFS-3-C12` event (fragment `RFS-3-C14`) per change [pf 2.1]. Otherwise it makes `e := &actEntry{host, route: rt, state: actWaking, ready: make(chan struct{}), resident: true}`, publishes it and runs `a.wake(e)`. Shutdown does not wait for a job that is still in its gates: a job whose re-check finds `a.shuttingDown` starts nothing.

Outcome and stop accounting, both under `a.mu`:
- `noteResidentWakeLocked` (in `wake`'s final critical section, for any wake of a resident row, proactive or by request): a proactive wake clears `starting` and decrements `residentStarting`. A failed wake counts a failure only when `residentFailure(err)`: `failures++`, `retryAt = now + residentBackoff(failures, jitter())`. Otherwise `retryAt = now` and nothing is counted [Astra R1 11].
- `residentFailure(err error) bool` is false for every ownership end and refusal, the INV-4 set: `ErrFenced`, `errShuttingDown`, `context.Canceled`, anything `verdictOf` answers gateNoOwnership or superseded for (so `errRootfsRefused` and `errSwapLeaseLost`), `errSwapBusy` and `errWakeUnproven` (it latches the host until its record is proven, so a backoff would only add to it). It is true for the build's own failures (a health failure, a crash at start) and for anything unclassified, such as an `Acquire` that fails on a store outage, which must back off rather than retry every 2 s. Group R extends it through `classifyRelease`: only a failed release counts.
- `noteResidentStopLocked` (in `finishStop`, as the entry is forgotten): when `e.stopWhy` is `StopExited` or `StopLeaseLost` it is a failure: if `now.Sub(e.spawnedAt) >= residentHealthyRun` reset `failures` to 0 first; then `failures++`, `restarts++`, `retryAt` as above, and the member event `RFS-3-C11` with the delay. Any other reason (a release cycle, a bounce, retirement, a fence, shutdown) sets `retryAt = now` and counts nothing: a resident is back on the next tick after an adoption or a `carlos restart`.

Requests: `begin`, before it makes an entry for a resident row, answers `&errResidentBackoff{retryAfter}` while `now < st.retryAt`. `serveWakeError` answers it 503 with `Retry-After` (whole seconds, rounded up) and the body `RFS-3-C16`. A request that finds a waking entry coalesces on it as today, so a request and the tick never make two wakes.

Idle: in `sweepOnce`, `hibernates := !e.worker || e.route.Hibernate` gains `if e.route.Resident() { hibernates = false }`. A resident is never stopped for idleness, and the plans idle hook cannot reach it.

What stops a resident, and nothing else does (spec §5.6): its row going away (`RetireExcept`), a fence (maintenance or a move's, which Task 13 makes unreachable), a lost lease (restarted under a fresh lease after the backoff), the agent's shutdown, and the stops it restarts from (crash, release cycle, bounce).

- [ ] **Step 1: Write the failing tests.** `fakeBackend` with a lister seam (`fakeDue` gains `ResidentInstances`), `a.now` faked, `residentPoll` shrunk to 10 ms, `residentJitter` returning 0, `ArmRootfs()`, `MarkRootfsSwept()` and generations on.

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
func TestResidentRefusalCountsNoFailure(t *testing.T)     // rootfsStartable refusing for 20 ticks: failures == 0, acquires == 0,
	// one log line; after it clears, the next tick starts the resident with no backoff
func TestResidentFailureClassification(t *testing.T)     // [Astra R1 11] table over residentFailure: each INV-4 case false (a refusal,
	// errSwapLeaseLost, errSwapBusy, errWakeUnproven, ErrFenced, shutdown); a health failure and an Acquire store error true; and through the tick: a wake failing with each false case
	// leaves failures == 0
func TestSlowResidentGateNeverStallsTheSweeper(t *testing.T) // [Astra R3 1] through the real Start: rootfsStartable blocks for one
	// resident; another awake entry's replica reports lease loss and is stopped StopLeaseLost on the next sweep, on time; ten
	// blocked residents never put more than four jobs in flight; Shutdown with a 200 ms deadline returns within it, the blocked
	// job's ctx is cancelled, and nothing starts after
func TestResidentRequestAndTickRaceOneWake(t *testing.T)  // RACE: 50 goroutines ServeHTTP a cold resident while the tick runs every
	// 1 ms; fb.acquires == 1 and fb.starts == 1. Run with -race.
func TestResidentCrashDuringStopIsOneStop(t *testing.T)   // RACE: proc exits while a Bounce stops the entry: one stop, one restart
```

INV-3's table gains its `rootfsTick` rows: every reason, `acquires == restores == materialized == 0`.

- [ ] **Step 2:** Run `go test ./internal/activator/ -run 'TestResident|TestSlowResidentGate|TestRootfsRefusalPrecedesTheLease' -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement to the rules; write `RFS-3-C11` and `RFS-3-C16`, add their ids to the built list.
- [ ] **Step 4:** Run Step 2's command, then `go test -race ./internal/activator/ -run 'TestResidentRequestAndTickRaceOneWake|TestResidentCrashDuringStopIsOneStop' -count=3`, then the families the hooks touch: `-run 'Sweep|Idle|Converge|Bounce|Retire|Shutdown|Wake'`, and Task 1's guards. Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add internal/activator approved_rootfs_copy_test.go
git commit -m "activator: always-on rootfs instances: boot start, crash restart with backoff, four starts at a time, no idle sleep"
```

---

### Task D: Declared processes this box does not run yet

**Review:** not cross-model (pre-flight §7 lists no such task; it reads a root-written manifest and only logs).

Group A runs `web` and `carlos run`. A rootfs build may also declare workers (Group W) and a `release` process (Group R). This task gives both later groups the one manifest read they share, and makes a box without them say so (D8) [Paul, 2026-10-26].

**Files:**
- Create: `internal/activator/backend_rootfs.go` (`Processes`), `internal/activator/rootfs_processes_test.go`
- Modify: `internal/activator/backend_unit.go` (`SplitBackend.Processes`, forwarding to `b.Exec` for an exec-backed row and refusing a unit-backed one, `refuseRootfs(errNoRootfsControl)`); `internal/activator/production_backend_test.go` (the `ProcessReader` row)
- Modify: `internal/activator/activator.go`: `doWake` after step 6 (`:2638`), the declared-processes hook; `internal/activator/swap.go`: step 8 (`:690`, beside `replaceSidecar`), the same hook

**Interfaces:**
- Consumes: `release.ReadStagedManifest` (`internal/release/versions.go:264`), `Manifest.IsRootfs`/`BoxArtifact` (`release.go:153`, `:169`), N1's `stagedIdentityOf`.
- Produces:
  ```go
  type ProcessReader interface {
  	// Processes reads the root-written staged manifest of id for rt's account and app [pf 1.9], with root's own check
  	// (instancectl/rootfs.go:226-231): ReadStagedManifest(optDir, RouteAccount(rt), id.Version, rt.App); its documented
  	// (nil, nil) for an absent sibling (versions.go:236-240, :267-269) is a refusal, never "no processes"; !m.IsRootfs()
  	// refuses; art, ok := m.BoxArtifact(platform) with !ok refuses; !strings.EqualFold(art.SHA256, id.Digest) refuses.
  	// An id with no Digest refuses before any read [Astra R1 3]. Every refusal is marked refuseRootfs.
  	Processes(rt registry.Route, id release.StagedIdentity) (map[string]release.Process, error)
  }
  func (a *Service) rootfsProcessesHook(ctx context.Context, e *actEntry, rt registry.Route, g Gen)
  	// group A: reads Processes(rt, stagedIdentityOf(g)) off a.mu and logs once per wake or swap, as diagnostics:
  	// "activator: %s: build %s declares workers (%s); this box does not run workers yet" and
  	// "activator: %s: build %s declares a release process; this box does not run it yet, so the app's web command must
  	// prepare its own database" ; a refused read logs once. It starts nothing and never fails a wake or a swap.
  	// W1 makes the doWake call start workers and W2 the step 8 call hand them over; R1 drops the release line.
  ```

Until Group R lands, an app migrates in its own web command, as Rails 8's Docker entrypoint does (`bin/rails db:prepare` before the server starts). Plan 4's sample app does exactly that (Hand-offs), so nothing in spec §6 step 1 waits for Group R.

- [ ] **Step 1: Write the failing tests:**

```go
func TestProcessesBelongToTheImage(t *testing.T)         // [pf 1.9] B's manifest: B's processes; a manifest whose rootfs artifact digest
	// differs from id.Digest, or a binary manifest: refused
func TestProcessesRefusesAPartialOrAbsentManifest(t *testing.T) // [Astra R1 3] no sibling (ReadStagedManifest nil, nil), no box artifact,
	// an id with no Digest: each refused
func TestDeclaredProcessesAreLoggedNotRun(t *testing.T)  // D8. a build declaring jobs and release: one log line each per wake and per
	// swap; nothing asked of root beyond web; the wake and the swap succeed; a refused read logs once and the wake still serves
func TestProcessesThroughTheProductionBackend(t *testing.T) // [Astra R1 4] productionBackend: the type assertion finds ProcessReader;
	// a unit-backed row is refused
```

- [ ] **Step 2:** Run `go test ./internal/activator/ -run 'TestProcesses|TestDeclaredProcesses|TestProductionBackendImplementsRootfsSeams' -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run Step 2's command, the swap and wake families (`-run 'Swap|Overlap|Wake'`) and Task 1's guards. Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add internal/activator
git commit -m "activator: read a rootfs build's declared processes from its own image's manifest; log what this box does not run yet"
```

---

### Task 12: `carlos run` on rootfs rows, and `--version`

**Review:** cross-model (pre-flight §7): the rootfs run's cmd unit proof.

**Files:**
- Modify: `internal/activator/backend_rootfs.go` (`stagedImageOf`, beside Task D's `Processes`)
- Modify: `internal/activator/cmdunit.go`: `StartCmd`'s body (`:172`) becomes `startCmdUnit`, shared by both runtimes, which builds Plan 2's runtime-aware `cmdUnit` (A8; Group R's release reuses it); its rootfs arm replaces the `nestedGate` refusal at `:179` for rootfs rows only [pf 8.7]; `CmdSpec` (`:38`); `internal/activator/cmd.go` `RunCmd` (`:449`, `spec.serving` at `:600-602`); `internal/activator/generations_file.go:177` (a run's build pinned)
- Modify: `internal/runs/runs.go` (`Meta` `:146`, `Request` `:174`, `RefusedVersion` beside `RefusedFlat` `:47`); `internal/console/apiruns.go` (`runClassRefusal` `:268`, the version check beside `runMetaRefusal` `:286`); `internal/host/runexec.go:77` (`runResultForLaunch`, the spec's `Build`), `internal/host/runevents.go:70` (`runRefusedWords`); `run.go` (`:30` usage, the flag beside `--timeout` at `:71`, `:740` `runExit`)
- Modify: `approved_run_copy_test.go`: `runCopySuperseded` [pf 8.4]
- Modify: `docs/site/cli.md` (the `### carlos run` section, `:587`)
- Create: `internal/activator/rootfs_cmd_test.go`, `internal/console/apiruns_rootfs_test.go`; tests in `run_test.go`, `internal/host/runexec_test.go`
- Modify: `internal/activator/rootfs_invariants_test.go` (INV-1 and INV-5 run rows)

**Interfaces:**
- Consumes: Task 6's `rootfsCmdVars`, A3, A5, A8 (Plan 2's runtime-aware cmd unit), N1's typed `CmdRootfs` and `stagedIdentityOf`, `ExecBackend.BuildIdentity` (`backend_exec.go:1842`), `release.GetManifest` (`internal/release/release.go:804`).
- Produces:
  ```go
  func stagedImageOf(id release.StagedIdentity, process string, argv []string) instancectl.StagedImage // beside stagedExeOf
  	// (identity.go:98): Path id.StagedPath, Version id.Version, Digest id.Digest, Process, Argv
  func (b *ExecBackend) startCmdUnit(ctx context.Context, rt registry.Route, spec CmdSpec, launch cmdLaunch) (CmdUnit, error)
  	// StartCmd's body with the launch (argv for a binary row; Process and StagedImage for a rootfs row) as its one variable
  // activator.CmdSpec.Build string: "" runs the serving generation's build (today); a version runs that staged build
  var ErrCmdVersion = errors.New("activator: the build named for a run is not staged on this box")
  // runs.Meta.Version, runs.Request.Version string `json:"version,omitempty"`; const runs.RefusedVersion = "version"
  // approved_run_copy_test.go: a pinned, test-only map of run-deck ids a later deck's built row replaces
  var runCopySuperseded = map[string]string{"RUN-C47": "RFS-3-C18"}
  ```

`rootfsCtlHarness` is Task 7's (the real control handler behind an `ExecBackend`, no binary cmd unit in any answer).

Rules:
- `StartCmd` on a rootfs row: the tenant launch file is Plan 2's schema 2 with `Process: "cmd"` and no argv, its env `rootfsLaunchEnv(rootfsCmdVars(rt, spec.genEnv, p.dbPath, spec.RunID, spec.RunDir))` [pf 1.6]; the argv is `spec.Args` as given (no live-link prefix), sent to root as `StagedImage.Argv` through `RootfsControl.CmdRootfs(ctx, host, b.tier(rt).MemoryMax, stagedImageOf(id, "", spec.Args))` (A3, A5, the sized tier [pf 1.8]); the image identity is required (a rootfs command always names its image; none refuses with `errNoCmdExe`). An `ErrStagedImage` or `ErrStartRefused` answer is marked with `refuseRootfs` [pf 1.7]. The `CmdUnit` it returns, on success and on a failed start alike, is Plan 2's runtime-aware unit (A8, through this task's `startCmdUnit`): `RunCmd`'s `Poll`, its `Stop`, `interruptCmdsLocked` (`cmd.go:377`; removed by #2090, a swap no longer stops commands), `settleCmds` (`:415`) and the sweep's `retryCmdSettlesLocked` (`:399`) all reach `RootfsUnitName(RoleCmd, host)` and prove that unit's cgroup empty, never the binary cmd unit's (Astra R1 finding 1). A binary row is unchanged (INV-6). No egress step: #328 checks in root's `startRootfsCmd` [pf 2.5].
- `RunCmd` with `spec.Build != ""` resolves the build before it takes its admission lock, never under `a.mu` [Astra R1 8]: `BuildIdentity` (`backend_exec.go:1842`) hashes the whole image (`release.FileSHA256`, `:1857`), and `RunCmd` holds `a.mu` from its admission loop until `:615`, where it sets `spec.serving` (`cmd.go:600`). So `id, err := b.BuildIdentity(rt, spec.Build)` runs once, off the lock, after `Prepare` and before the loop; an error ends the run before anything starts with `ErrCmdVersion` (wrapped). Under the lock, at `:600`, `spec.serving = stagedExeOf(id)` (a rootfs row's `StartCmd` turns that identity into `stagedImageOf`) and `h.build = id`, the full identity, digest included. Root checks the digest again at the start, so a file replaced between the hash and the start is refused as `ErrStagedImage` (a refusal). `recordBuild` names `spec.Build`, which is the build about to touch the data. The environment stays the serving generation's (merge ruling M3). Pins [Astra R1 9]: `entryGenerationsLocked` adds `h.build` for every hold not proven settled, and `RunCmd` calls `a.publishBeforeExec()` off the lock after `recordBuild` and before `StartCmd`, so the generations file on disk names the run's build before it execs; a failed write abandons the run (`errStagedBuildNotPublished`), nothing started. This works for binary rows too: `CmdExe` already mounts a staged binary.
- Console: `runClassRefusal` passes a rootfs record that does not hibernate (`rec.Runtime == provision.RuntimeRootfsV1`; today's `!rec.HibernateOrDefault()` arm, `apiruns.go:274`, refuses it), and keeps the fleet refusal for every record (D4, `:279-281`): a `carlos run` on a fleet box is refused with today's sentence until Plan 6 Task 16 carries it over the box-dials-the-console door (R7), and that task removes the fleet arm. The CLI page says so (RFS-3-C28). With `meta.Version != ""`: `release.ValidVersion` or 400 `RFS-3-C19`; `release.GetManifest(ctx, store, acct, app, version)` not found, 409 `RFS-3-C20`; written to `request.json`'s `Version` and the `run-start` audit row's version.
- Box: the runs worker sets `CmdSpec.Build = req.Version`. `runResultForLaunch` maps `ErrCmdVersion` to `Result{Refused: runs.RefusedVersion, Detail: req.Version}`; `runRefusedWords` says `RFS-3-C22`; the CLI's `runExit` prints `RFS-3-C21` with `r.Detail` and exits 3.
- CLI: `--version <build>` (help `RFS-3-C17`), sent as `meta.version`; the usage line becomes `RFS-3-C18`.
- The run gate [pf 8.4]: RFS-3-C18 replaces `runUsageRun` (`run.go:30`), which is the run deck's built and approved RUN-C47 (`docs/superpowers/plans/2026-10-08-carlos-run-copy.md:96`), and the run deck has no struck status. In the same commit, `runCopySuperseded` (pinned, test-only) is honoured by `TestRunBuiltCopyIsApplied` (`approved_run_copy_test.go:138`) and `TestRunCopyIsFullyBuilt` (`:192`): a superseded id is not checked as applied, and counts as built while its replacing id is in `rootfsCopyBuilt` and applied. A test pins the map's one entry.
- (The first draft's line on `ErrCmdClaim`, `cmd.go:31`, is struck: claims are shelved and the cleanup removes it [pf 3.2].)

- [ ] **Step 1: Write the failing tests:**

```go
// internal/activator/rootfs_cmd_test.go
func TestRootfsCmdRunsArgsInTheImage(t *testing.T)  // rootfsCtlHarness: the /cmd request carries StagedImage.Argv == spec.Args (no /opt/carlos/live
	// prefix) and the serving image, and the systemctl log starts carlos-instance-rootfs-cmd@<host>; launch.cmd.json is schema 2
	// with Process "cmd" and no Argv; env has CARLOS_SOCKET == rt.Socket and CARLOS_RUN_ID, and no PATH from the agent
func TestRootfsRunPollsAndStopsTheRootfsUnit(t *testing.T) // Review Focus 7. rootfsCtlHarness, the run started through Service.RunCmd
	// on an awake rootfs entry, no binary cmd unit: the handle's Poll answers CmdRunning while the rootfs unit runs and CmdDone
	// with its status after it exits; Stop sends "stop carlos-instance-rootfs-cmd@<host>.service" (never "stop carlos-instance-cmd@")
	// and is unproven while the rootfs unit's cgroup is populated; a Bounce during the run keeps the stop pending, lease and
	// replica held, until the rootfs cgroup empties
func TestRootfsRunRefusedByRootIsARefusal(t *testing.T) // the harness answers /cmd 503: errors.Is(err, errRootfsRefused), nothing started
func TestRunVersionRunsTheNamedBuild(t *testing.T)  // RunCmd with Build "v2" staged: CmdRootfs (CmdExe for a binary row) got v2's path and digest, env the
	// serving generation's; generations snapshot lists v2 until settled
func TestRunVersionNotStagedIsRefused(t *testing.T) // Build "v9": errors.Is(err, ErrCmdVersion); no unit started
func TestRunVersionHashesOffTheLock(t *testing.T)   // [Astra R1 8] a BuildIdentity stub that blocks: a request to another host and a
	// sweepOnce complete meanwhile
func TestRunVersionPinPublishedBeforeExec(t *testing.T) // [Astra R1 9] the persisted generations file names v2 before the /cmd
	// request, and still after the serving generation retires, until the run is proven settled; a failed write starts nothing
// internal/console/apiruns_rootfs_test.go
func TestRunDoorAdmitsRootfsResident(t *testing.T)  // rootfs record, hibernate false, platform region: 202
func TestRunDoorStillRefusesFleet(t *testing.T)     // rootfs record on fleet/pi: 409, today's message
func TestRunDoorVersionChecks(t *testing.T)         // "v 1": 400 C19; unknown build: 409 C20; known: 202 and request.json Version
// internal/host/runexec_test.go
func TestRunResultForVersionRefusal(t *testing.T)   // Refused "version", Detail the build
// run_test.go
func TestRunVersionFlag(t *testing.T)               // --version v2 reaches meta.Version; runExit for RefusedVersion: exit 3 and C21
// approved_run_copy_test.go
func TestRunCopySupersededIsPinned(t *testing.T)    // runCopySuperseded == {"RUN-C47": "RFS-3-C18"}; RFS-3-C18 is built and applied
```

The invariant tables gain the run rows: INV-1, the run's `cmdUnit` through the harness; INV-5, the run launch file under `t.Setenv("PATH", "/agent/bin")`.

- [ ] **Step 2:** Run the four packages' tests and the root package's with `-run` on these names (the activator ones under the short `TMPDIR`: the harness binds a unix socket). Expected: FAIL.
- [ ] **Step 3:** Implement; write `RFS-3-C17` to `C22`, `C26`, `C27`, `C28` (the `docs/site/cli.md` paragraphs; C28 is the fleet sentence Plan 6 Task 16 strikes, after the section's existing paragraph on hibernating instances, `cli.md:601`), and add their ids to the built list.
- [ ] **Step 4:** Run Step 2's commands, the cmd families the `startCmdUnit` refactor touches (`go test ./internal/activator/ -run 'Cmd|RunCmd' -count=1`), plus `go test . -run 'TestRun|TestDocsite|TestRootfsCopy|TestRootfsBuilt' -count=1` and `go test ./internal/docsite/ -count=1`, and Task 1's guards and goldens (`TestBinaryStartCmdLaunchGolden` must stay byte-identical). Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add internal/activator internal/runs internal/console internal/host run.go run_test.go docs/site/cli.md approved_rootfs_copy_test.go approved_run_copy_test.go
git commit -m "carlos run: rootfs rows run in their image; --version runs a staged build"
```

---

### Task 13: Moves refuse rootfs rows

**Review:** not cross-model (pre-flight §7): console doors over provision checks. The control is in `provision`; the doors only give the words.

**Files:**
- Modify: `internal/provision/runtime.go` (`RootfsMoveError`, `rootfsMoveRefusal`); `internal/provision/provision.go` (`SetRecordRegion` `:1000`, `MoveRequest` `:1444`, `MoveStartTransition` `:1481`); `internal/provision/offline_move.go` (`OfflineStage`, `:166`)
- Modify: `internal/console/seedmove.go` (`refuseRootfsMove`, `placeRootfsBlock`, `rootfsMoveConflict`); the callers `apiinstancemove.go:411`, `apiinstancemove_offline.go:490`, `fleets.go:622`, `:713`
- Create: `internal/provision/rootfs_move_test.go`, `internal/console/rootfs_move_test.go`

**Interfaces:**
- Produces:
  ```go
  type RootfsMoveError struct{ Host string } // wraps ErrMoveConflict, as SeedMoveError does (seed.go:320)
  func rootfsMoveRefusal(rec *Record) error  // non-nil for a rootfs record; called at every seedMoveRefusal call site
  func (s *Server) refuseRootfsMove(w http.ResponseWriter, rec *provision.Record) bool // 409 RFS-3-C23
  func placeRootfsBlock(ctx context.Context, st release.Store, acct, app string) (bool, error) // any rootfs record of the app
  func rootfsMoveConflict(err error) string  // RFS-3-C24 for a RootfsMoveError met under a CAS, "" otherwise
  ```

The control is the provision transitions: `MoveRequest`, `MoveStartTransition`, `OfflineStage` and `SetRecordRegion` [pf 3.4]. `rootfsMoveRefusal` is called beside `seedMoveRefusal` (`seed.go:330`) at every one of its call sites (`provision.go:1003`, `:1446`, `:1483`, `offline_move.go:182`), so a door added later, such as self-serve member moves, inherits it. The console doors (`apiinstancemove.go:411`, `apiinstancemove_offline.go:490`, `fleets.go:622` and `:713`) only give the words, C23 and C24, before the transition would refuse anyway.

`SetRecordRegion` refuses only when the region changes, so a placement that leaves a rootfs instance where it is still succeeds. `carlos apps place` refuses before it writes the app's placement when any record of the app is rootfs (`placeRootfsBlock`, read as `placeSeedBlock` reads, `seedmove.go:44`, which now takes a `*provision.LifetimeJudge`), so no placement is left half-applied. (The first draft cited the box's nested-row refusal in `movesphase1.go` and the Phase 1 half of the move door, `apiinstancemove.go:557-567`; R4a of the claims cleanup deletes both, so neither is cited or edited [pf 3.4].)

- [ ] **Step 1: Write the failing tests:**

```go
func TestMoveTransitionsRefuseRootfs(t *testing.T)    // MoveRequest, MoveStartTransition, OfflineStage: errors.As(err, *RootfsMoveError),
	// errors.Is(err, ErrMoveConflict); record unchanged; and a rootfs record never reaches the held mint (mintHeld) [pf 2.3]
func TestSetRecordRegionRefusesARootfsMove(t *testing.T) // other region: refused; same region: nil
func TestEverySeedMoveRefusalSiteRefusesRootfs(t *testing.T) // go/ast over internal/provision's non-test files: every function that
	// calls seedMoveRefusal also calls rootfsMoveRefusal on the same record, and the set of such functions is pinned
func TestMoveDoorsRefuseRootfs(t *testing.T)          // POST .../move and the offline door: 409 with C23, no record write
func TestPlaceRefusesAnAppWithRootfsInstances(t *testing.T) // 409 C24 before the app placement is written (store read-back unchanged)
```

- [ ] **Step 2:** Run `go test ./internal/provision/ -run 'TestMoveTransitionsRefuseRootfs|TestSetRecordRegionRefusesARootfsMove|TestEverySeedMoveRefusalSite' -count=1` and `go test ./internal/console/ -run 'TestMoveDoorsRefuseRootfs|TestPlaceRefusesAnAppWithRootfs' -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement; write `RFS-3-C23` and `C24`, add their ids to the built list.
- [ ] **Step 4:** Run Step 2's commands and the move families (`-run 'Move|Place|Offline'` in both packages). Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add internal/provision internal/console approved_rootfs_copy_test.go
git commit -m "moves: refuse rootfs instances in every move transition and at carlos apps place"
```

---

### Task 15: The rootfs rollback floor in `carlos system apply`

**Review:** cross-model (pre-flight §7): root-run (`carlos system apply`).

Spec §5.6's version floor has two halves: the console never places a rootfs row on a box that does not report `rootfs_ready` (Plans 2 and 4), and a box that has rootfs rows never installs a platform release that cannot run them. This is the second half, box side, in the shape of the layout floor (`internal/host/systemapply.go:525-526`).

**Files:**
- Modify: `internal/host/systemapply.go` `install` (`:493`, after the layout guard at `:525`); `internal/release/layoutintent.go` (`RootfsLifecycleFloor` beside `LayoutFloor`, `:211`)
- Create: `internal/host/systemapply_rootfs_test.go`

**Interfaces:**
- Consumes: the candidate's staged unit set (`newUnits`, `:506`), the applier's `openRegistry` seam (`:251`), which defaults to `openSystemRegistry` (`:176`), as `layoutReversalReasons` (`:1241`) uses it.
- Produces:
  ```go
  const rootfsInstanceUnit = "carlos-instance-rootfs@.service" // the contract's template name
  func rootfsRowsPresent(reg *registry.Registry) ([]string, error) // hosts whose row has Runtime != "", sorted;
  	// reg is the *Registry openSystemRegistry returns (the service-user child), never one root opens itself
  const systemApplyRootfsRefusal = "<RFS-3-C25>"
  ```

The unit set alone cannot tell this plan's lifecycle from Plan 2's [Astra R1 10]: main already ships `rootfsInstanceUnit`, and main's `ActivatorManaged` (`activator/layout.go:63`) excludes residents and has no release integration, which is exactly the distinction the layout floor draws between shipping units and supporting their lifecycle (`systemapply.go:517-524`). So the guard is the layout floor's shape with a release floor: `!slices.Contains(newUnits, rootfsInstanceUnit) || release.BelowFloor(target, release.RootfsLifecycleFloor)`, where `release.RootfsLifecycleFloor` (a `SemVer` beside `LayoutFloor`, `internal/release/layoutintent.go:211`) is the first release that carries group A. Task 15 sets it to the version the release recipe cuts next after group A merges (read from the changelog at the time), with a test pinning it as `LayoutFloor`'s test does (`layoutintent_test.go:112`). A candidate whose version does not parse (a local build named by a sha) is refused while rootfs rows exist: unlike the layout floor, its unit set says nothing here, so refusing up front is the only safe reading (C25's text covers it, `%s` the candidate).

When the guard trips and the registry has a rootfs row, the apply is refused before the journal (`errSystemRefused`, `:89`, the layout guard's wrapping), naming the hosts. A registry that will not open or list is itself the reason, as `layoutReversalReasons` treats it. The console's refusal to move the platform channel below the first rootfs release is Plan 4's, beside `layoutDowngradeBlocked` (`internal/console/layoutguard.go:24`).

Root reads SQLite only through the service-user child [pf 4.2]: the census used to stand in for that rule, and now a test does. `systemapply.go` opens the registry only through `openSystemRegistry` (or the `openRegistry` seam that defaults to it), and never calls `registry.Open`.

- [ ] **Step 1: Write the failing tests** (no `t.Parallel()`: the applier's seams are package vars where the layout floor's tests set them):

```go
func TestApplyRefusesACandidateWithoutRootfsUnits(t *testing.T) // a rootfs row present, candidate units lack it: refused, C25 names the host,
	// no journal written
func TestApplyAllowsWithoutRootfsRows(t *testing.T)            // same candidate, no rootfs rows: proceeds past the guard
func TestApplyAllowsACandidateWithRootfsUnits(t *testing.T)    // units present, version at or above RootfsLifecycleFloor
func TestApplyRefusesPlan2WithRootfsUnits(t *testing.T)        // [Astra R1 10] a candidate with the rootfs units and a version below
	// RootfsLifecycleFloor (Plan 2's release): refused, C25 names the host; an unparseable version: refused
func TestRootfsLifecycleFloorIsPinned(t *testing.T)            // internal/release: the floor's value
func TestApplyRefusesWhenTheRegistryWillNotOpen(t *testing.T)  // openRegistry errors: refused with that reason, no journal
func TestSystemApplyOpensNoRegistryItself(t *testing.T)        // go/ast over systemapply.go: no call to registry.Open (or OpenReadOnly);
	// rootfsRowsPresent's only caller passes the openRegistry seam's *Registry
```

- [ ] **Step 2:** Run `go test ./internal/release/ -run TestRootfsLifecycleFloorIsPinned -count=1` and `go test ./internal/host/ -run 'TestApplyRefusesPlan2WithRootfsUnits|TestApplyRefusesACandidateWithoutRootfs|TestApplyAllowsWithoutRootfs|TestApplyAllowsACandidateWithRootfs|TestApplyRefusesWhenTheRegistryWillNotOpen|TestSystemApplyOpensNoRegistryItself' -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement; write `RFS-3-C25`, add its id to the built list.
- [ ] **Step 4:** Run Step 2's command and `go test ./internal/host/ -run 'TestSystemApply|Layout' -count=1`. Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add internal/host/systemapply.go internal/host/systemapply_rootfs_test.go internal/release/layoutintent.go internal/release/layoutintent_test.go approved_rootfs_copy_test.go
git commit -m "system apply: a box with rootfs instances refuses a platform release that cannot run them"
```

---

### Task 16: Gate A (Plan 3 is mergeable)

**Review:** not cross-model (pre-flight §7).

- [ ] **Step 1:** Merge `origin/main`, keeping the claims cleanup's deletions on conflict [pf 3.3]. `go build ./... && go vet ./...` and `gofmt -l .` (empty). Expected: clean.
- [ ] **Step 2:** `GOOS=darwin go build ./... && GOOS=windows go build ./... && GOOS=linux GOARCH=arm64 go build ./...`. Expected: clean.
- [ ] **Step 3:** Every touched package once, without `-run`: `go test ./internal/registry/ ./internal/provision/ ./internal/rollout/ ./internal/ops/ ./internal/layout/ ./internal/runs/ ./internal/rolloutwords/ ./internal/release/ -count=1`, then `go test ./internal/activator/ ./internal/edge/ ./internal/host/ ./internal/console/ -count=1` under `nice`, one package at a time, then the root package's `TestRun|TestRootfsCopy|TestRootfsBuilt|TestDocsite|TestAddRefuses` group. Expected: PASS.
- [ ] **Step 4:** `go test -race ./internal/activator/ -run 'TestResidentRequestAndTickRaceOneWake|TestResidentCrashDuringStopIsOneStop' -count=1`. Expected: PASS.
- [ ] **Step 5:** The invariants hold: `go test ./internal/activator/ -run 'TestRootfsFilesNameNoBinaryVerb|TestRootfsRemovalOwnersUnchanged|TestRootfsRefusalsAreNotBuildFailures|TestRootfsLaunchFilesCarryOnlyComposedEnv|TestEveryRootfsProofNamesTheRootfsUnit|TestRootfsRefusalPrecedesTheLease|TestResidentFailureClassification|TestProductionBackendImplementsRootfsSeams|TestRootfsHealthWindowIsTheRootfsBound|TestBinary.*Golden|TestGenHealthyBoundBinary' -count=1` and `go test ./internal/ops/ -run 'TestFleetDBsStillExcludesHibernatingSidecars' -count=1` (PASS). Plan 3's diff touches no `internal/instancectl` file but `client.go` (N1's typed refusal) [pf 4.2]: `git diff --name-only origin/main...HEAD -- internal/instancectl | grep -vx internal/instancectl/client.go` prints nothing (an empty diff passes too).
- [ ] **Step 6:** Add `"A"` to `plan3GroupsLanded` (Task 1's `plan3_groups_test.go`). Then `go test . -run 'TestPlan3|TestRootfsCopy|TestRootfsBuilt' -count=1`: Group A's copy set is built, Group R's and W's sets are not, and Task 1's inventory finds no release or worker machinery in `internal/activator` beyond main's baseline and A's allowed shared seams [Astra R3 6]. Expected: PASS. The controller pushes the branch to amadan; CI runs the full suite; main's census runs at merge [pf 4.1].

---

## Group R: the release process (built after Group A)

Group A and Group W merge without this group (Paul, 2026-10-26). Until it lands, a build that declares `release` serves `web` and Task D logs that this box does not run it, and an app migrates in its own web command, as Rails 8's Docker entrypoint does (`bin/rails db:prepare` before the server). Plan 4's sample app migrates that way, and Plan 4 does not depend on this group (index).

Group R depends on Group A only. Group W does not depend on it, and it does not depend on Group W: they may be built in either order after A. Both edit `doWake` after step 6 and `swapOverlap` step 8 (Task D's hook); whichever lands second merges the other's edits there, and R adds one line to W's two worker gates if W landed first (R1's consumer table, last row).

The design is the decoupled one Astra proposed in its round-2 review and Paul chose:
- **Overlap swap (R2).** `release` is one service-owned operation that runs under the incumbent's lease before the swap is admitted. The swap is admitted only after the release succeeded and its unit is proven stopped, and it receives that as an attempt-scoped, in-memory result (`releasePassed`), against which it rechecks the attempt, the target build and ownership. No release runs inside `swapOverlap`. After an agent restart nothing is remembered, so the release runs again, which D3 allows.
- **Cold wake, planned wake, hold (R3).** `release` stays inside the wake's restored-data and lease lifetime: it needs the restored database and the wake's lease, and runs between the restore (and Task 7's placeholder) and `web`.
- **One owner (R1).** Both run through the same operation and the same record, `a.releaseOps[host]`, from admission to proof, with one retry path in the shared pending-proof pass and one classification of every result.

### Group R invariants

Each has its enforcing test; R1 lands the tests and R2 and R3 add their rows. Group A's INV-1, INV-4 and INV-5 tables gain release rows in R1 (the release `cmdUnit`, the release sentinels, the release launch file).

- **INV-R1. One owner for a running release.** From admission to proof a release is owned by exactly one record, `a.releaseOps[host]`, whatever happens to the entry, wake or swap that started it [Astra R1 5, 6]. Every consumer reads that record and nothing else. *Test:* `TestReleaseOpConsumersReadTheRecord` (R1), a table over every row of R1's consumer table, each refusing or waiting while the record exists and proceeding once it is removed.
- **INV-R2. One retry path, whatever the entry's state.** A record whose operation has finished with its proof outstanding is retried by `reapReleaseOpsLocked`, in `finishPendingStops` (`activator.go:4228`), the pass the sweep (`:4577`) and Shutdown (`:5232`, `:5273`, `:5329`) both run, regardless of whether its owner entry is awake, stopping or gone [Astra R2 N1, N2]. *Tests:* `TestUnprovenReleaseOnAnAwakeIncumbentIsRetried`, `TestShutdownDrainsReleaseOps` (R1).
- **INV-R3. Every release result has one classification.** `classifyRelease` (R1) maps every result to exactly one of passed, failed, unproven, refused or cancelled, from the record's state and the typed result; nothing reaches `classifyStep`'s default of `stepFailed` (`swap.go:162`) [Astra R2 N6]. A release is the build's failure only as a `*ReleaseError` with its unit proven gone. *Test:* `TestEveryReleaseResultIsClassified` (R1), through the overlap, planned-wake, hold and resident-accounting outcomes.
- **INV-R4. An open release blocks every transition of the host, checked first.** Every swap admission (any mode, any cause), every wake and every run of a host with a record is refused before anything decides whether the selected build needs a release, and again at the final exec gate [Astra R2 N4]. *Test:* `TestOpenReleaseBlocksEveryTransition` (R2), with an unproven B release followed by a config attempt onto good build A and by a build that declares no release.
- **INV-R5. The swap runs only on a proven pass.** An overlap swap of a build that needs a release is admitted only with a `releasePassed` for this attempt and this build's full identity, with no record open, and with ownership rechecked at admission and at the exec. *Test:* `TestSwapAdmittedOnlyOnAProvenPass` (R2).

### Task R1: The release operation

**Review:** cross-model (pre-flight §7): release lease supervision, the cmd unit proof, the one owner and its drain.

**Files:**
- Create: `internal/activator/rootfsrelease.go`, `internal/activator/rootfsrelease_test.go`
- Modify: `internal/activator/backend_rootfs.go` (`StartRelease`, `ReleaseEnv`); `internal/activator/backend_unit.go` (`SplitBackend.StartRelease`, `ReleaseEnv`, forwarding to `b.Exec` for an exec-backed row and refusing a unit-backed one, `refuseRootfs(errNoRootfsControl)`) [Astra R1 4]; `production_backend_test.go` (the `ReleaseBackend` row)
- Modify: `internal/activator/backend_exec.go:787` (`execLease.SafeUntil`, `execLease.Lost`, beside `Err`)
- Modify: the consumers of the record (the table below): `internal/activator/cmd.go` (`RunCmd`'s admission, beside `cmdBusyLocked`, `:284`); `internal/activator/activator.go` (the plan-disabled arm, `:4688`; the idle arm, `:4709`; the instance awake ceiling, `:4758`; `beginStopLocked`, `:2687`; doWake's wake latch, `:2183`; `finishPendingStops`, `:4228`; Shutdown's drain count, `:5327`, and `logUnresolvedAtExit`, `:5347`); `internal/activator/opset.go` (`releasable`, `:681`); `internal/activator/maintenance.go` (`cleanupFailedWake`, `:360`); `internal/activator/generations_file.go` (the snapshot lists every record's build); `internal/activator/rootfs_service.go` (the tick skips a host with a record; `residentFailure` gains the release sentinels); `internal/activator/swap.go` (`Service.Swap`'s admission, `:297`, R2)
- Modify: `internal/rolloutwords/words.go` (events), `internal/status/snapshot.go:410` (reason words, beside `ReasonHealth`)
- Modify: `internal/activator/rootfs_invariants_test.go` (INV-1, INV-4 and INV-5 release rows); `internal/activator/rootfs_processes_test.go` (Task D's release log line goes)

**Interfaces:**
- Consumes: Task D's `Processes`; Task 12's `startCmdUnit` and `stagedImageOf`, Task 7's `rootfsCtlHarness`; N1's `stagedIdentityOf` and typed `CmdRootfs`; Task 6's `rootfsCmdVars`; `CmdUnit` (`cmdunit.go:95`), `cmdHold` (`cmd.go:91`, `newCmdHold` `:140`), `cmdBusyLocked` (`cmd.go:284`), `runPendingRecord` (`beforeexec.go:319`), `recordBuild` (`beforeexec.go:45`), `withExecGate`/`runExecGate` (`genbackend.go:80`, `:96`), `leaseLost`'s shape (`activator.go:357`), `errSwapLeaseLost` (`swapadmit.go:12`), `cmdStopBound` (`cmd.go:68`), `publishBeforeExec` (`generations_file.go:250`), `lease.Held.SafeUntil`/`Lost` and `lease.Replicator.SafeUntil`/`Lost` (`internal/lease/lease.go:237-241`, `:476-480`).
- Produces:
  ```go
  type ReleaseBackend interface {
  	ReleaseEnv(rt registry.Route) (map[string]string, error) // the delivered files a successor would launch with, composed by rootfsCmdVars
  	// StartRelease runs runPendingRecord(ctx) and runExecGate(ctx) immediately before CmdRootfs; a refusal there is
  	// launchRefused and nothing reached root.
  	StartRelease(ctx context.Context, rt registry.Route, id release.StagedIdentity, env map[string]string, out io.Writer) (CmdUnit, error)
  }
  // leaseWatch is the held lease a release runs under: the wake's Lease (execLease, before it becomes a replica) in R3,
  // the incumbent's e.rep (*lease.Replicator) in R2. Both production types have it; a lease without it runs no release.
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
  // releaseOp is the one owner of a release (INV-R1), from admission until its unit is proven gone.
  // Service.releaseOps map[string]*releaseOp, by host.
  type releaseOp struct {
  	build   release.StagedIdentity // full identity (stagedIdentityOf); pinned in the generations file while the record lives
  	hold    *cmdHold               // the cmd unit's stop and settle
  	cancel  context.CancelCauseFunc
  	owner   *actEntry  // the entry it runs beside (R2's incumbent, R3's waking entry); nil once that entry is gone
  	owed    Lease      // R3: a failed wake's lease, kept while the unit is unproven; given back after the proof
  	state   opState    // opRunning (runRelease owns the settle) | opUnproven (finished, proof outstanding: the reaper owns it)
  	retryAt time.Time
  	busy    bool       // one settle attempt at a time
  }
  var errReleaseOpen = fmt.Errorf("%w: a release command of this instance is still running or not proven stopped", errSwapBusy)
  var errReleaseUnproven = errors.New("activator: a release command's unit is not proven stopped")
  var errReleaseNoLease = errors.New("activator: the lease a release would run under cannot report its safety deadline")
  var errReleaseLeaseLost = errors.New("activator: the instance's lease ended while its release command ran")
  	// returned as fmt.Errorf("%w: %w", errSwapLeaseLost, errReleaseLeaseLost): an ownership end, never the build's failure
  type releaseOutcome int // releasePassed | releaseFailed | releaseUnproven | releaseRefused | releaseCancelled
  func classifyRelease(host string, err error) releaseOutcome // INV-R3, the table below
  func (a *Service) runRelease(ctx context.Context, e *actEntry, rt registry.Route, id release.StagedIdentity, held leaseWatch, gate func() error) error
  func (a *Service) reapReleaseOpsLocked() // in finishPendingStops: each record in opUnproven, not busy, past retryAt, whatever
  	// its owner's state, gets one settle off a.mu (actStopTimeout); proven: the record goes, its owed lease is given back
  	// (or a.oweRelease), the generations file is rewritten
  const ( status.ReasonRelease = "release"; status.ReasonReleaseTimeout = "release-timeout" )
  ```

`gate` is the calling site's ownership gate (R2 and R3 name each): it takes `a.mu` itself and answers whether this entry is still the host's, with no fence, no shutdown, the attempt or plan still current, and the site's lease held. `runRelease` adds the lease's deadline to it:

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
1. Under `a.mu`, before anything else, the open-release check (INV-R4) [Astra R2 N4]: a record for `rt.Host` in any state refuses with `errReleaseOpen`. Then `procs, err := Processes(rt, id)` off the lock. Any error is a refusal to start, marked with `refuseRootfs`, never "no release process, not due": nothing starts, `web` included [pf 1.9]. Not due: return nil. `held == nil`: `errReleaseNoLease`, marked with `refuseRootfs`, nothing started (a caller whose `Lease` or `Rep` is not a `leaseWatch` passes nil).
2. `own()`; a refusal returns it and starts nothing. Under `a.mu`, in the same critical section that creates the record: refuse with `errSwapBusy` when `cmdBusyLocked(e)` (a member's run holds the host's one cmd unit); for an awake owner (R2), also with `errSwapBusy` when swap admission would refuse (`swap.go:476-486`): an operation-set member is outstanding or the parent is still raised (`len(e.ops.members) > 0 || e.ops.raised`, which a `SwapDone` with its retiring generation unproven leaves behind, `swap.go:685-689`), or a run's start is in flight (`cmdStartInFlightLocked(e)`), so no migration runs for a swap that could not then be admitted [Astra R3 5]; and with `errReleaseOpen` when a record appeared meanwhile. The reciprocal holds: swap admission refuses while a record exists (R2); else create the record (`build: id`, `hold: newCmdHold("release", cancel, a.now)` with `starting` set, `owner: e`, `state: opRunning`, `busy: true`). Then, off `a.mu`, `a.publishBeforeExec()`: the record's build is in the generations file before anything runs, and a failed write removes the record and returns `errStagedBuildNotPublished` (a refusal) [Astra R1 9].
3. `recordBuild(ctx, rt.Host, id.Version)`: the build state names the release's build before it touches the data (settings §4.2). `StartRelease` then runs `runPendingRecord(ctx)` and `runExecGate(ctx)` immediately before `CmdRootfs`, as the exec seam does, so a cold wake's pending record is written before `release` runs, not at `web`'s exec, and ownership is checked at the last moment before root is asked. (No egress step: #328 checks on root's side, in `startRootfsCmd` [pf 2.5].)
4. Event `RFS-3-C03`. `rctx, trip := context.WithCancelCause(ctx)` with `releaseTimeout(procs[release.ProcessRelease])` over it.
5. `StartRelease(withExecGate(rctx, own), rt, id, ReleaseEnv(rt), out)`: Task 12's `startCmdUnit` with Plan 2's `writeRootfsLaunchFor(p, RoleCmd, 0, rt.Host, release.ProcessRelease, rootfsLaunchEnv(env))` (A3: schema 2, no argv, nothing of the agent's environment [pf 1.6]) and `RootfsControl.CmdRootfs(ctx, host, b.tier(rt).MemoryMax, stagedImageOf(id, release.ProcessRelease, nil))` (A5, the sized tier [pf 1.8]). An `ErrStagedImage` or `ErrStartRefused` answer is marked with `refuseRootfs`: root refused before anything ran, so it is a refusal, never the build's failure (INV-4) [pf 1.7]. The unit it returns, with or without an error, is Plan 2's runtime-aware `cmdUnit` (A8): it polls `RootfsUnitName(RoleCmd, host)` and stops and proves that unit, never the binary `carlos-instance-cmd@`. `out` is a line writer into the app log sink (`b.logEmitter(rt)`, `prepare.go:259`), both streams, at most `runs.MaxOutputBytes`, after which lines are dropped and one diagnostic logged. A `launchRefused` start returns the gate's error and the record is removed: nothing ran.
6. **Lease supervision**, from the moment the unit may run until it is proven gone: a goroutine re-reads `held.SafeUntil()` every `releaseLeaseRecheck` and wakes at once on `held.Lost()`. It trips (`trip(errReleaseLeaseLost)`) when `Lost()` closes, when `SafeUntil` errors, or when `time.Until(until) <= releaseStopLead`, keeping the last `until` it read as the deadline. It uses the real clock, as the lease does (`SafeUntil` is monotonic), not `a.now`.
7. Poll (`unit.Poll`, the 30 s long-poll) until done or `rctx` ends. Then stop and settle whatever happened, through the record's `hold.stop`, with the reason `StopLeaseLost` after a trip. After a trip the settle is retried until it is proven or the deadline from step 6 passes; otherwise it is bounded by `cmdStopBound`. A failed settle leaves the record in `opUnproven` with `busy` cleared and `retryAt` set, and returns `errReleaseUnproven` (wrapped with `errSwapLeaseLost` after a trip). From then on `reapReleaseOpsLocked` is its only retrier, whatever its owner's state (INV-R2) [Astra R2 N1].
8. Results, in this order: a trip is the lease-loss error, whatever the unit's exit (a release that exited 0 on a box that no longer holds the lease is not success), with event `RFS-3-C29` once the unit is proven gone, and never a `ReleaseError`; `ctx` itself ended (a fence, a stop, shutdown): `ctx.Err()`, no event; exit 0: event `RFS-3-C04`, nil; non-zero, a signal, or the timeout: `*ReleaseError` and its event (C05, C06, C07), which is returned only once the unit is proven gone (otherwise step 7's `errReleaseUnproven` is the result).
9. Once proven: remove the record under `a.mu`, rewrite the generations file off it, stop the supervisor.

**Every result, classified (INV-R3)** [Astra R2 N6]. `classifyRelease(host, err)` reads the record first, so "the unit may still run" is never confused with "this build failed":

`executed` below means the release's unit may have started: `StartRelease` reached root and did not come back with a pre-start refusal. The scheduler reads `SwapDown` as a failure, always: it builds a failure record and holds a hold attempt down (`internal/rollout/scheduler.go:237`, the cohort failure at `:331`), so no row below that is not the build's failure may answer `SwapDown` [Astra R3 4]. An abandoned hold that may have run answers `SwapAbandoned` with `Executed` true, which for an adoption sets the hold-ran marker (`scheduler.go:310-321`), so no later wake boots the good build over a database B's release may have migrated.

| result | record after the call | outcome | R2 (overlap) | R3 planned first wake | R3 hold | R3 other pinned wake | resident accounting |
|---|---|---|---|---|---|---|---|
| any error | still there (`opUnproven`) | unproven | `SwapAbandoned`, `Executed` true; nothing more runs; the record blocks the host (INV-R4) | the wake fails; its lease goes to the record (`owed`); no fallback, B not failed | `SwapAbandoned`, `Executed` true (the hold-ran marker, no failure record); lease to the record | the wake fails; lease to the record | no failure counted (the record latches the host) |
| nil | gone | passed | the swap may be admitted with `releasePassed` | `web` starts | the pinned start runs | `web` starts | n/a |
| `*ReleaseError` | gone | failed | `SwapFailed`, `Executed` true, reason "release: ..." or "release timed out: ..." | B's failure: fallback to the good build, `w.failed` | `SwapDown`, `markPinExec`: the build's failure and its hold-down, as a hold build that ran and failed is today | the wake fails with B's failure | counts |
| lease loss (`errSwapLeaseLost`) | gone | cancelled | `SwapAbandoned`, `Executed` = executed | the wake fails, no fallback, B not failed | `SwapAbandoned`, `Executed` = executed (the hold-ran marker when true) | the wake fails | no failure |
| `ctx.Err()`, a fence, shutdown | gone | cancelled | `SwapAbandoned`, `Executed` = executed | as lease loss | as lease loss | as lease loss | no failure |
| `errReleaseOpen`, `errSwapBusy` | (another's, or none) | refused | `SwapAbandoned`, `Executed` false; the scheduler retries after its deferral | refused before anything ran (the wake latch, INV-R4) | `SwapAbandoned`, `Executed` false (Swap's admission) | refused | no failure |
| `errRootfsRefused` (a `Processes` refusal, `errReleaseNoLease`, root's `ErrStagedImage`/`ErrStartRefused`), `errStagedBuildNotPublished`, a gate refusal | gone | refused | `SwapAbandoned`, `Executed` false | the wake fails, B not failed, no fallback | `SwapAbandoned`, `Executed` false | the wake fails | no failure |

This table is a contract on both sides: R2 and R3 return exactly these `SwapResult`s (`TestReleaseSwapResultsAreTheContract`), and the rollout scheduler handles each one as stated (`TestReleaseOutcomesThroughTheScheduler`, R3), with no change to `scheduler.go`.

R2 and R3 map the outcome with this table and never pass a release error to `classifyStep`, whose default is `stepFailed` (`swap.go:162`). `residentFailure` (Task 8) is true for a release result only when the outcome is failed.

**Who reads the record (INV-R1).** Every consumer of "is a release running or unproven for this host" reads `a.releaseOps[host]`, never an entry field, so an entry's deletion cannot drop the obligation [Astra R1 5, 6; Astra R2 N1 to N4]:

| consumer | main's code | with a record for the host |
|---|---|---|
| a member's run | `RunCmd`'s admission, beside `cmdBusyLocked` (`cmd.go:284`) | refused as busy (the run's existing busy answer); no run beside a release |
| another release | `runRelease` step 1, before the due decision | `errReleaseOpen` |
| any swap of the host | `Service.Swap` (`swap.go:297`), before the mode switch and before any due decision (R2) | `abandon(errReleaseOpen)` for every mode and cause: a config or restart attempt onto the good build and a build with no release are refused too [Astra R2 N4] |
| the plan-disabled stop | `!activeProbe(e) && e.cmd == nil && a.disabled(e.route)` (`activator.go:4688`) | deferred while the owner has a record, as "never mid-command" already defers it for a run; R2 also refuses to start a release for a disabled route, so at most the one in flight defers the stop [Astra R2 N3] |
| idle sleep | `hibernates && e.inflight == 0 && e.cmd == nil` (`activator.go:4709`) | the owner is never idle-stopped, so a hibernating incumbent keeps serving through an overlap migration (C8) |
| the instance awake ceiling | `maxRunFor` arm, `!e.worker && hibernates && e.cmd == nil` (`activator.go:4758`) | deferred while the owner has a record; it fires on the first sweep after the record goes [Astra R2 N3] |
| a stop of the owner | `beginStopLocked` (`:2687`) | cancels the record (`cancel(cause)`), so `runRelease` settles it at once; `releasable(e)` (`opset.go:681`) is false until the record is gone, so replication and the lease are held |
| a wake of the host | doWake's latch (`activator.go:2183`), the tick's skip | refused with `errWakeUnproven` while the record exists and its owner is not this wake |
| the failed wake's cleanup | `cleanupFailedWake` (`maintenance.go:360`), then the entry's deletion (`activator.go:1860`) | the wake's lease moves to `owed` (never released, never left to TTL alone), `owner = nil`; the record outlives the entry |
| the one retry path | `finishPendingStops` (`activator.go:4228`), run by the sweep (`:4577`) and by Shutdown (`:5232`, `:5273`, `:5329`) | `reapReleaseOpsLocked`, for every record in `opUnproven`, whatever its owner's state [Astra R2 N1] |
| Shutdown's drain | `left := len(a.unprovenWakes) + len(a.owedReleases)` (`activator.go:5327`), `logUnresolvedAtExit` (`:5347`) | `+ len(a.releaseOps)`: Shutdown keeps running the pass until every record is proven or its budget ends, and names each one left at exit [Astra R2 N2] |
| pins | `entryGenerationsLocked` and the snapshot | every record's `build` is listed, whatever its owner; published before the release execs (step 2) |
| a member run's retries | `retryCmdSettlesLocked` (`cmd.go:399`) | untouched: a release is not a run and never sits in `e.cmd` or `e.cmdLeft` |
| a worker start (if Group W has landed) | W1's `workerGate` and `workerWakeGate` | refused while a record exists (whichever of R and W lands second adds this line) |

- [ ] **Step 1: Write the failing tests.** The backend half goes through Task 7's `rootfsCtlHarness`, not a scripted fake (Astra R1 finding 1). The Service half uses `fakeBackend` implementing `ReleaseBackend`, with `fakeLease` and `fakeRep` implementing `leaseWatch` (a `lost` channel the test closes, an `until` the test sets or advances).

```go
func TestReleaseDue(t *testing.T)                        // table: rootfs, B != good: due; B == good (version and digest): not;
	// same version, other digest: due; no release process: not; binary row: not
func TestReleaseTimeoutBounds(t *testing.T)              // 0 -> 600 s; 120 -> 120 s; 7 h -> 6 h
// backend half, rootfsCtlHarness
func TestReleaseRunsInTheCmdUnitFromTheNewImage(t *testing.T) // systemctl log starts carlos-instance-rootfs-cmd@<host>; root's resolved
	// launch names B's path and digest and Process "release", never the live link's; launch.cmd.json has Process "release",
	// CARLOS_DB nested, CARLOS_SOCKET == rt.Socket, no CARLOS_CONTROL_SOCKET; the build state names B before the /cmd request;
	// the /cmd memory_max is b.tier(rt).MemoryMax
func TestReleasePollsTheRootfsCmdUnit(t *testing.T)      // the rootfs cmd unit active/running under the started invocation, no binary
	// cmd unit: three successive Polls answer CmdRunning, never CmdGone; flip it to inactive, Result exit-code, ExecMainStatus 3:
	// Poll answers CmdDone with Status "3"
func TestReleaseStopProvesTheRootfsCmdUnitGone(t *testing.T) // StopAndSettle: the log has "stop carlos-instance-rootfs-cmd@<host>.service"
	// and no "stop carlos-instance-cmd@"; with the rootfs unit's cgroup.events "populated 1" the settle fails although the binary
	// unit's cgroup is absent; after "populated 0" the next attempt proves it
func TestReleaseRefusedByRootIsNotABuildFailure(t *testing.T) // [pf 1.7] the handler answers /cmd 503, then 403: each is marked
	// errRootfsRefused, no ReleaseError, no C05..C07 event, the record removed, nothing started
func TestReleaseExitNonZero(t *testing.T)                // the rootfs unit exits with status 3: *ReleaseError{Exit: 3}; event C05;
	// one stop of the rootfs unit
func TestReleaseTimesOut(t *testing.T)                   // the rootfs unit stays running past a shrunk timeout: TimedOut, stop sent to
	// the rootfs unit and its cgroup proven empty, event C07
func TestReleaseUnprovenKeepsTheRecord(t *testing.T)     // the rootfs unit's cgroup stays populated: errReleaseUnproven; a.releaseOps[host]
	// still set, its build in the persisted generations file; the next sweep's reaper proves it once the group empties, then
	// the record and the pin go
func TestReleaseExecGateRefusesAtTheLastMoment(t *testing.T) // the gate flips to refusing after step 2: launchRefused, no /cmd request
	// in the log, the record removed, the gate's error returned
func TestReleaseOutputReachesTheAppLog(t *testing.T)     // lines the unit writes to both streams reach the fake EventSink's App lines;
	// past the cap they stop
// Service half, fakeBackend
func TestReleaseOpConsumersReadTheRecord(t *testing.T)  // INV-R1. with a record for the host, each consumer row: RunCmd refused; a
	// second runRelease errReleaseOpen; Swap of any mode and cause abandoned; sweepOnce past the idle window, past a maxRunFor
	// ceiling (installed) and with the route plan-disabled does not stop the owner; a Bounce stop stays pending (releasable
	// false) with rep open; with the owner gone, a ServeHTTP to the cold host and a resident tick are refused errWakeUnproven;
	// the persisted generations file lists the build. Remove the record (proven): each consumer proceeds
func TestUnprovenReleaseOnAnAwakeIncumbentIsRetried(t *testing.T) // INV-R2 [Astra R2 N1]. the owner stays awake; the first settle fails:
	// opUnproven; a later finishPendingStops proves it once the group empties; the pin leaves the file on disk; a new release
	// and a run are admitted again
func TestShutdownDrainsReleaseOps(t *testing.T)         // INV-R2 [Astra R2 N2]. (a) an ownerless record (a failed wake's, owed lease
	// held): Shutdown does not return while it is unproven within its budget, retries it in its poll, proves it, gives the
	// lease back; (b) a stopping incumbent whose release's first settle fails and a later one succeeds: Shutdown waits and
	// proves it; (c) still unproven at the deadline: logUnresolvedAtExit names the host and the record
func TestEveryReleaseResultIsClassified(t *testing.T)   // INV-R3 [Astra R2 N6]. a table over every row of the classification table:
	// classifyRelease's outcome; and for errReleaseOpen, errReleaseNoLease and a plain errReleaseUnproven, through the overlap,
	// planned-wake and resident paths: never SwapFailed, never OnGen failure, never a failure-book entry, never a resident failure
func TestReleaseBuildPublishedBeforeExec(t *testing.T)   // [Astra R1 9] the generations file on disk names the release's build before
	// the /cmd request; a failed write: errStagedBuildNotPublished, no /cmd request, no record left
func TestReleaseThroughTheProductionBackend(t *testing.T) // [Astra R1 4] productionBackend over the rootfsCtlHarness ExecBackend: the
	// service's type assertion finds ReleaseBackend and the release runs in the rootfs cmd unit; a unit-backed row is refused
func TestReleaseRefusedWhenTheManifestIsNotTheImage(t *testing.T) // [pf 1.9] Processes errors: errRootfsRefused, StartRelease never called
func TestReleaseRefusedWhileARunHoldsTheUnit(t *testing.T) // e.cmd set: errSwapBusy, StartRelease never called
func TestReleaseGatedOnOwnership(t *testing.T)           // table, StartRelease never called in each: the site gate refuses (entry
	// superseded, fence raised, shutdown); held.Err set; SafeUntil less than releaseStopLead ahead: errors.Is(err, errSwapLeaseLost); no event
func TestReleaseNeedsAWatchableLease(t *testing.T)       // held nil: errReleaseNoLease, nothing started
func TestReleaseStopsOnLostLease(t *testing.T)           // close fakeLease.lost while the release polls: the record's stop runs with
	// StopLeaseLost and is proven before until; errors.Is(err, errSwapLeaseLost) and errors.Is(err, errReleaseLeaseLost); no
	// ReleaseError; event C29 after the proof
func TestReleaseStopsBeforeTheSafetyDeadline(t *testing.T) // renewals stall: lost never closes, until frozen at now+lead+300ms, with
	// releaseStopLead 200 ms and releaseLeaseRecheck 10 ms: the stop starts by until-lead+recheck and is proven before until
func TestReleaseKeepsRunningWhileTheLeaseRenews(t *testing.T) // until advanced by 1 s every 20 ms (lead 200 ms): the release runs to
	// exit 0 unstopped, event C04, nil
func TestReleaseLeaseLossUnprovenLeavesTheHold(t *testing.T) // lost closes, every settle fails until past until: errReleaseUnproven and
	// errSwapLeaseLost both match; the record stays, finished with proof outstanding, and the reaper owns it; no C29
func TestReleaseLeaseLossRacesExit(t *testing.T)         // RACE: lost closes as the unit reports done with status 0: one settle,
	// the result is the lease-loss error, never nil. Run with -race.
func TestStopSettlesARunningRelease(t *testing.T)        // RACE: Bounce while the release polls: the release unit is stopped and settled
	// before rep.Close (ordered log); RunCmd during the release starts no unit. Run with -race.
```

The invariant tables gain this task's rows: INV-1, the release `cmdUnit` (Stop and Poll through the harness, no binary unit, populated reported group: unproven); INV-4, the release sentinels with `classifyRelease`'s outcome; INV-5, the release launch file under `t.Setenv("PATH", "/agent/bin")`; `TestRootfsCmdVarsFollowTheRunRule` gains the release case (runID "" carries no `CARLOS_RUN_ID` or `CARLOS_RUN_DIR`).

- [ ] **Step 2:** Run `go test ./internal/activator/ -run 'TestReleaseDue|TestReleaseTimeout|TestRelease|TestUnprovenReleaseOnAnAwakeIncumbent|TestShutdownDrainsReleaseOps|TestEveryReleaseResult|TestStopSettlesARunningRelease|TestProductionBackend|TestEveryRootfsProof|TestRootfsRefusalsAreNot|TestRootfsLaunchFilesCarry|TestRootfsCmdVars' -count=1` under the short `TMPDIR`. Expected: FAIL.
- [ ] **Step 3:** Implement; write `RFS-3-C03` to `C07` and `RFS-3-C29`, add their ids to the built list, and add `"R"` to `plan3GroupsStarted`.
- [ ] **Step 4:** Run Step 2's command, `go test -race ./internal/activator/ -run 'TestStopSettlesARunningRelease|TestReleaseLeaseLossRacesExit|TestReleaseStopsOnLostLease|TestShutdownDrainsReleaseOps' -count=3`, the families the consumers touch (`-run 'Cmd|RunCmd|Sweep|Idle|Shutdown|Releasable|Disabled|MaxRun'`), and Task 1's guards and goldens. Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add internal/activator internal/rolloutwords internal/status approved_rootfs_copy_test.go
git commit -m "activator: the rootfs release operation: one owner from admission to proof, in the rootfs cmd unit, supervised by its lease, drained at shutdown"
```

---

### Task R2: Release before an overlap swap

**Review:** cross-model (pre-flight §7): C8 and the swap's admission.

**Files:**
- Modify: `internal/activator/swap.go`: `Service.Swap` (`:297`, the open-release check and the release step before the mode switch); `swapOverlap` (`:415`): its admission closure (`:455-490`) and step 3a's gate (`:549-553`) recheck the pass; `internal/activator/rootfsrelease.go` (`releaseBeforeSwap`, `releasePassed`)
- Modify: `internal/rollout/events.go:36` `reasonWord`; `internal/rolloutwords/words.go` (`reasons`)
- Create: `internal/activator/rootfs_swap_release_test.go`, `internal/rollout/rootfs_reason_test.go`

**Interfaces:**
- Consumes: R1's `runRelease`, `classifyRelease`, `releaseDue`, the record; Task D's `Processes`; `ownedLocked` (`swapadmit.go:88`); the attempt's full identity (`Attempt.Build`, `StagedPath`, `Digest`, `Demand`, `swap.go:42-48`).
- Produces:
  ```go
  // releasePassed is an attempt-scoped, in-memory result: B's release succeeded and its unit is proven stopped.
  type releasePassed struct {
  	host     string
  	schedRev uint64                 // the attempt's SchedRev
  	build    release.StagedIdentity // the attempt's full identity
  }
  func (a *Service) releaseBeforeSwap(ctx context.Context, at Attempt, newest func(string) uint64) (*releasePassed, SwapResult, bool)
  	// (nil, _, true): no release is due, the swap proceeds without a pass; (pass, _, true): proceed with it;
  	// (nil, res, false): the release's outcome as a SwapResult (R1's table), and the swap is never admitted
  // SwapResult.Reason for a release failure: "release: " + err.Error(), or "release timed out: " + err.Error()
  ```

`Service.Swap`, for every mode and cause, first asks under `a.mu` whether `a.releaseOps[at.Host]` exists, and abandons with `errReleaseOpen` if it does, before the mode switch and before any due decision (INV-R4) [Astra R2 N4]. Then, for `ModeOverlap` on a rootfs row (the foreign-row hold fallback, `swap.go:309-321`, goes to R3's hold path), `releaseBeforeSwap`:

1. Under `a.mu`: the incumbent `e` must pass `ownedLocked(e, false)` (awake, its replica's lease held, no fence, no shutdown) and `!a.disabled(e.route)`, and the attempt must be the newest (`newest(at.Host) == at.SchedRev`); otherwise the swap's ordinary abandonment.
2. `id := release.StagedIdentity{Version: at.Build, StagedPath: at.StagedPath, Digest: at.Digest, Demand: at.Demand}`, `release.VerifyStaged(id)`; `runRelease(ctx, e, rt, id, watchOf(e.rep), gate)` where `gate` is step 1 again under `a.mu`. `watchOf(x any) leaseWatch` is `x.(leaseWatch)` or nil.
3. Not due (nil with no record ever made): proceed without a pass. Otherwise `classifyRelease`: passed gives `&releasePassed{at.Host, at.SchedRev, id}`; every other outcome is mapped by R1's table to a `SwapResult` and returned (never through `classifyStep`).

`swapOverlap` then runs as on main with no release inside it, except that its admission closure (`:455-490`, beside `errSwapBusy`) and step 3a's gate (`:549-553`) both refuse unless: no record is open for the host, and, when a release was due, the pass names this host, this `SchedRev` and the member's full identity (`m.gen`'s `stagedIdentityOf` equal to `pass.build`) (INV-R5). Ownership is rechecked by those gates as today (`memberCurrentLocked`). A pass is held only in this call's stack: an agent restart forgets it, and the next attempt runs the release again (D3).

Between the pass and the swap's admission no record exists, so the incumbent may idle or be stopped meanwhile; the swap's admission then finds it not awake and abandons, which is the ordinary outcome.

`reasonWord` answers `status.ReasonReleaseTimeout` for a reason starting `release timed out` and `status.ReasonRelease` for one starting `release`, before its other arms (`exited` would otherwise match `ReasonExit`). `rolloutwords.Reason` renders them as `RFS-3-C01` and `C02`, so the existing `swap.failed` event and the REASON column say why without new code.

- [ ] **Step 1: Write the failing tests** on the existing swap fixtures (`internal/activator/swap_fixture_test.go`), with `fakeBackend` implementing R1's interface and an ordered event log:

```go
func TestOverlapReleaseFailureKeepsTheIncumbent(t *testing.T) // incumbent gen 1 on A; attempt B, release exits 1: SwapFailed,
	// Reason has prefix "release", Executed true; no member admitted, StartStaged never called; e.gen.N == 1; the incumbent's
	// proc not stopped; AppSocket unchanged
func TestOverlapReleaseTimeoutKeepsTheIncumbent(t *testing.T) // same with a timeout; Reason prefix "release timed out"
func TestOverlapRunsReleaseBeforeTheSwapIsAdmitted(t *testing.T) // log: release(B) start, release(B) proven, then the member's admission,
	// then StartStaged(B), then switch
func TestSwapAdmittedOnlyOnAProvenPass(t *testing.T)   // INV-R5. a pass for another SchedRev, another digest of B, or none while B's
	// release is due: the admission refuses (SwapAbandoned); a pass whose release unit is still unproven is never issued
func TestOpenReleaseBlocksEveryTransition(t *testing.T) // INV-R4 [Astra R2 N4]. B's release unproven (record open): a config attempt
	// onto good build A, a restart attempt, a hold attempt and an overlap of build C that declares no release: each SwapAbandoned
	// with errReleaseOpen before any due decision or member; once the reaper proves the record, the next attempt proceeds
func TestOverlapAbandonsWhileARunIsOpen(t *testing.T)        // e.cmd set: SwapAbandoned, no release, no member
func TestSwapReleaseRefusedByRootAbandons(t *testing.T)      // INV-4 [pf 1.7]. rootfsCtlHarness behind the real client: root answers
	// 503 on /cmd: SwapAbandoned, no OnGen failure, no failure-book entry, the incumbent serving
func TestSwapReleaseStopsOnLeaseLoss(t *testing.T)           // Review Focus 6. fakeRep.lost closed while release(B) polls: release unit
	// proven before until; SwapAbandoned (not SwapFailed), no member, no C05..C07 event, C29 once
func TestSwapReleaseLeaseLossRacesTheSweep(t *testing.T)     // RACE: fakeRep.lost closed and sweepOnce run at once: one settle attempt
	// at a time on the record (busy), the incumbent stopped once, rep.Close after the record is gone. Run with -race.
func TestUnprovenSwapReleaseIsNotABuildFailure(t *testing.T) // INV-R3. release exits 1 and its settle fails: SwapAbandoned (unproven),
	// not SwapFailed; once proven, the next attempt reruns the release
func TestIncumbentNeverIdlesThroughAMigration(t *testing.T) // [Astra R1 6, Astra R2 N3] hibernating rootfs incumbent, release(B) running
	// past cfg.Idle of fake time and past an installed maxRunFor ceiling: sweepOnce stops it for neither (C8); after the
	// release ends the ceiling fires on the next sweep
func TestNoReleaseForADisabledRoute(t *testing.T)           // the route plan-disabled: no release starts, SwapAbandoned
func TestNoReleaseBesideAnUnfinishedOperation(t *testing.T) // [Astra R3 5] a swap to B returns SwapDone with its retiring generation
	// unproven (members outstanding, parent raised); an attempt for C: no release starts (errSwapBusy, Executed false) until the
	// retiring generation is proven and the parent restored; then C's release runs and its swap is admitted
func TestReleaseRerunsAfterAnAgentRestart(t *testing.T)     // the release passed, then the Service is replaced before the swap: a new
	// Service over the same registry runs release(B) again before admitting B (D3)
// internal/rollout/rootfs_reason_test.go
func TestReasonWordRelease(t *testing.T)                     // "release: the release command of build v2 exited with status 1" ->
	// ReasonRelease; "release timed out: ..." -> ReasonReleaseTimeout; existing words unchanged
```

- [ ] **Step 2:** Run `go test ./internal/activator/ -run 'TestOverlapRelease|TestOverlapRunsReleaseBefore|TestSwapAdmittedOnlyOnAProvenPass|TestOpenReleaseBlocksEveryTransition|TestOverlapAbandonsWhileARun|TestSwapRelease|TestUnprovenSwapRelease|TestIncumbentNeverIdles|TestNoReleaseForADisabledRoute|TestReleaseRerunsAfterAnAgentRestart' -count=1` (under the short `TMPDIR`) and `go test ./internal/rollout/ -run TestReasonWordRelease -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement; write `RFS-3-C01` and `C02`, add their ids to the built list.
- [ ] **Step 4:** Run Step 2's commands, `go test -race ./internal/activator/ -run 'TestSwapReleaseLeaseLossRacesTheSweep' -count=3`, the swap families (`-run 'Swap|Overlap|Hold'`, and `go test ./internal/rollout/ -run 'Reason|Scheduler' -count=1`), and Task 1's guards. Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add internal/activator internal/rollout internal/rolloutwords approved_rootfs_copy_test.go
git commit -m "rootfs: release runs before an overlap swap is admitted; the swap runs only on a proven pass; a failure keeps the incumbent"
```

---

### Task R3: Release inside a wake

**Review:** cross-model (pre-flight §7): C7 under the wake's lease; the failed wake's obligation.

**Files:**
- Modify: `internal/activator/swaphold.go:352` `startPinnedChecked`; `internal/activator/wakeplan.go:370` `spawnPlanned`; `internal/activator/activator.go`: `wake` (`:1760`, the ceiling), `doWake` step 4 (`:2421`; the planned and pinned branches at `:2540`, `:2544`, the identity branch `ib != nil` at `:2546`) and its start-error switch (`:2571`); `internal/activator/maintenance.go` (`cleanupFailedWake`, `:360`); `internal/activator/rootfs_service.go` (`wakeCeilingFor`)
- Create: `internal/activator/rootfs_wake_release_test.go`, `internal/rollout/rootfs_release_outcomes_test.go`

**Interfaces:**
- Consumes: R1's operation, record and `classifyRelease`; N1's `healthBoundFor` and `stagedIdentityOf`; Task 7's placeholder order; each site's existing ownership gate: `startPinnedChecked`'s `gate` (`swaphold.go:353`), `planGate(ctx, e, lease, plan, build string)` (`wakeplan.go:145`, called with `plan.Boot.Version`), and for `doWake`'s pinned branch `leaseLost(lease)` then `a.wakeOwned(ctx, e)`.
- Produces:
  ```go
  func wakeCeilingFor(rt registry.Route) time.Duration // 5 min; rootfs: 5 min + runs.MaxTimeout
  ```

Where `release` runs inside a wake, under the wake's own lease (`held` is `watchOf(lease)`) and the site's gate, and what each outcome means is R1's classification table:

| path | where | lease (`held`) and `gate` | failure |
|---|---|---|---|
| hold swap | `startPinnedChecked`, after its gate, before `startPinnedAt`, on `stagedIdentityOf(pin)` | the wake's `lease`; its `gate` | the old build is already stopped. A failed release (`*ReleaseError`, proven): `markPinExec(e)` (`swaphold.go:378`) and `SwapDown`, as a hold build that ran and failed does today. Every other outcome is `SwapAbandoned`, never `SwapDown`, with `Executed` as R1's table says [Astra R3 4] |
| planned wake (asleep row, or a resident's restart, scheduler choosing B) | `spawnPlanned`, after `checkPlan` and before `healthBy` is computed, on `plan.Boot`, already a full `StagedIdentity` with its digest (`wakeplan.go:25`); `healthBy` is then measured from the release's end, and the verdict floor uses `healthBoundFor(rt)` (N1) | the wake's `lease`; `planGate(ctx, e, lease, plan, plan.Boot.Version)` | treated as B failing at its start: `executed` and `crashed` include `*ReleaseError`, so a first wake with a fallback boots the good build and records B's failure (`w.failed`, `w.fellBack`). The lease-loss error and a refusal are not B's failure: they are gateNoOwnership like every `planGate` refusal, nothing more is started, and no fallback runs |
| other wakes with a pinned identity | `doWake`, right before the `ib != nil` branch, on `id` | the wake's `lease`; `leaseLost(lease)` then `a.wakeOwned(ctx, e)` | the wake fails with the error |

The wake ceiling (`wakeCeilingFor`, in `wake`, `:1760`): a rootfs wake may run its `release`, which has its own timeout up to 6 h. The other steps keep their own bounds; the ceiling exists for wedged steps and must not cut a declared migration short.

On a cold wake the entry is `actWaking`, which the sweep's lease check never visits (it runs for awake entries, `activator.go:4606`), so R1's supervisor is the only thing watching the lease while the migration runs.

When the wake's release ends unproven, the unit may still write the database, and leaving the lease to its TTL is not enough [Astra R1 5]: `wake()` deletes the failed entry (`activator.go:1860`), and `unprovenWake` (`opset.go:741`) carries generation and legacy-run evidence but no command hold. So `cleanupFailedWake` (`maintenance.go:360`) finds `a.releaseOps[host]` owned by this wake, moves the wake's lease into its `owed` field instead of giving it back or closing it, and clears `owner`; the entry then goes as today, and the record keeps the pin, the wake latch and the lease until `reapReleaseOpsLocked` proves the unit and gives the lease back (INV-R1, INV-R2). The lease-loss error with the unit proven gone gives the lease back (`giveBack`, which a lost lease answers harmlessly) and starts nothing after it: no `web`, no fallback. Restart and config attempts re-run the serving build, which is the good build, so `releaseDue` is false (D3). A rootfs row is never seeded (D5), so on a first boot `release` runs after the restore and Task 7's placeholder and before `web`. A release stopped by lease loss leaves `GoodVersion` unchanged, so the next attempt, on whichever box then holds the lease, runs it again.

- [ ] **Step 1: Write the failing tests** with `fakeBackend` implementing R1's interface and an ordered event log:

```go
func TestHoldReleaseFailureIsDown(t *testing.T)              // ModeHold: old stopped, release fails: SwapDown, pinExec true
func TestAsleepRowRunsReleaseBeforeServing(t *testing.T)     // hibernating rootfs row, plan boots B (not good): release then Start;
	// a request waiting on the wake is proxied only after Start
func TestFirstWakeReleaseFailureFallsBack(t *testing.T)      // planned first wake, fallback A: release(B) fails; A boots, w.fellBack,
	// B's failure is handed to OnGen
func TestRestartDoesNotRerunRelease(t *testing.T)            // CauseRestart onto the good build: no release
func TestReleaseRerunsAfterInterruptedWake(t *testing.T)     // the wake is cancelled while release polls (Shutdown): the unit settled,
	// GoodVersion unchanged; a new Service over the same registry runs release(B) again before Start
func TestRootfsWakeCeiling(t *testing.T)                // the ctx fakeBackend.Acquire sees has Deadline >= now+5m+6h for rootfs,
	// and <= now+5m+1s for a binary row
func TestColdWakeReleaseStopsOnLeaseLoss(t *testing.T)       // Review Focus 6. Hibernating rootfs row, plan boots B; fakeLease.lost
	// closed while release(B) polls (the entry is actWaking, so no sweep helps): the release unit is stopped and proven before
	// fakeLease's until; the wake fails with errSwapLeaseLost; fb.starts == 0 (no web, no fallback A); no ReleaseError and no
	// OnGen failure for B; the ordered log has settle(release) before release-lease; GoodVersion unchanged
func TestColdWakeReleaseStallsBeforeTheDeadline(t *testing.T) // same row, renewals stall (until frozen, lost never closes, shrunk lead):
	// stopped and proven before until; same outcome
func TestReleaseRefusedWhenOwnershipEndsBeforeItStarts(t *testing.T) // each wake site: a fence raised between admission and runRelease:
	// no StartRelease, the site's NoOwnership outcome
func TestReleaseObligationOutlivesTheWake(t *testing.T)   // INV-R1 [Astra R1 5]. cold wake, release(B) unproven (its cgroup stays
	// populated): the complete wake() fails and its entry is deleted; a.releaseOps[host] keeps B's pin (the persisted
	// generations file names it), the lease is the record's owed lease and is not released; a second ServeHTTP and a resident
	// tick are both refused errWakeUnproven with acquires unchanged; RunCmd is refused
func TestReleaseObligationRetriedUntilProven(t *testing.T) // the same, then the group empties: the next finishPendingStops proves the
	// rootfs cmd unit (never the binary one), gives the owed lease back, drops the pin from the file on disk, and the next
	// request wakes
func TestNoWorkerAfterAFailedRelease(t *testing.T)      // only when Group W has landed: a cold wake whose release ends in lease loss,
	// refusal or failure, and an overlap whose release fails, start no worker of B and leave gen 1's workers untouched
func TestReleaseSwapResultsAreTheContract(t *testing.T) // [Astra R3 4] for R2 and the R3 hold path, each classification row returns
	// exactly its SwapResult (Outcome and Executed); no row but failed answers SwapDown or SwapFailed
// internal/rollout/rootfs_release_outcomes_test.go
func TestReleaseOutcomesThroughTheScheduler(t *testing.T) // [Astra R3 4] the real scheduler and failure book, a fake activator
	// answering each row's SwapResult for an overlap and a hold adoption: failed writes a failure record (a hold is held down);
	// cancelled, unproven and refused write none; an executed hold abandonment sets the hold-ran marker and a non-executed one
	// does not; a non-executed abandonment does not spend a retried host's allowance
func TestUnprovenWakeReleaseIsNotABuildFailure(t *testing.T) // INV-R3. planned first wake, release(B) exits 1 and its settle fails: the
	// wake fails, B is not recorded failed, no fallback to A runs beside the unproven unit
```

- [ ] **Step 2:** Run `go test ./internal/rollout/ -run TestReleaseOutcomesThroughTheScheduler -count=1` and `go test ./internal/activator/ -run 'TestReleaseSwapResultsAreTheContract|TestHoldReleaseFailure|TestAsleepRowRunsRelease|TestFirstWakeReleaseFailure|TestRestartDoesNotRerunRelease|TestReleaseRerunsAfterInterruptedWake|TestRootfsWakeCeiling|TestColdWakeRelease|TestReleaseRefusedWhenOwnershipEnds|TestReleaseObligation|TestUnprovenWakeRelease' -count=1` (under the short `TMPDIR`). Expected: FAIL.
- [ ] **Step 3:** Implement to the table.
- [ ] **Step 4:** Run Step 2's command, the wake-plan families (`-run 'Hold|Planned|FirstWake|Wake|Restore|Seed'`), and Task 1's guards. Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add internal/activator internal/rollout
git commit -m "rootfs: release runs inside the wake's lease before web; an unproven release keeps the lease, the pin and the host latched"
```

---

### Task R gate

- [ ] **Step 1:** Merge `origin/main` (Group A merged, and Group W if it has), keeping the claims cleanup's deletions on conflict. Gate A's Steps 1 and 2. Expected: clean.
- [ ] **Step 2:** `go test ./internal/activator/ ./internal/rollout/ ./internal/rolloutwords/ ./internal/status/ -count=1` under `nice`, one package at a time. Expected: PASS.
- [ ] **Step 3:** `go test -race ./internal/activator/ -run 'TestStopSettlesARunningRelease|TestReleaseLeaseLossRacesExit|TestReleaseStopsOnLostLease|TestSwapReleaseLeaseLossRacesTheSweep|TestShutdownDrainsReleaseOps' -count=1`. Expected: PASS.
- [ ] **Step 4:** Gate A's Step 5, plus Group R's invariants: `-run 'TestReleaseOpConsumersReadTheRecord|TestUnprovenReleaseOnAnAwakeIncumbentIsRetried|TestShutdownDrainsReleaseOps|TestEveryReleaseResultIsClassified|TestOpenReleaseBlocksEveryTransition|TestSwapAdmittedOnlyOnAProvenPass'`. Add `"R"` to `plan3GroupsLanded` (R1 added it to `plan3GroupsStarted`); `go test . -run 'TestPlan3|TestRootfsCopy|TestRootfsBuilt' -count=1`: Group R's copy set (`C01` to `C07`, `C29`) is built, and W's is built only if W has landed. Group R changes no `instancectl` file: `git diff --name-only origin/main...HEAD -- internal/instancectl` prints nothing. Expected: PASS. The controller pushes; CI runs the full suite.

---

## Group W: workers (may merge after Plan 3)

Plan 3 may merge without this group, and this group does not depend on Group R. Until it lands, a build that declares workers serves `web`, and Task D's hook logs once per wake that this box does not run workers yet (D8). Plan 4 depends on this group (index), because its sample app may declare workers. The dependency cannot be cut further [pf 6.1].

The agent side of a worker is unbuilt on main [pf 1.4]: `prepareKeyedAt` (`prepare.go:59`) takes no worker name and its default arm reads the sidecar env (`:102-109`); `logSocketFor` (`:239`) keys by role, giving `<iid>.worker.sock`, not `WorkerLogSocket(host, name)`; `exitPrefix` (`:188`) and `recordName` (`unitproc.go:455`) use role and gen; `writeRootfsLaunchFor` (`:283`) writes `launch.worker.json`, but the trampoline reads `WorkerLaunchFileName(name)` (`internal/instanceexec/exec.go:174`); `newUnitProcFor` (`unitproc.go:106`) refuses `RoleWorker`, because `unitNameFor` (`:146`) answers `""`; `stopRole` (`:165-171`) passes worker `""`, which root answers with 400 (`internal/instancectl/rootfs.go:1130-1133`). W1 builds that identity end to end. If a worker fault family reaches fix round 3, the group stops and the controller decides whether to simplify or refuse up front; group A is unaffected.

### Task W1: Workers

**Review:** cross-model (pre-flight §7): worker proofs, strays, `releasable`.

This is the first draft's Task 9, with the worker identity, Task 6's worker half and the pre-flight's worker rows [pf 6.1, 1.3, 1.4, 1.5, 2.4, 8.1, 8.2].

**Files:**
- Create: `internal/activator/rootfsworkers.go`, `internal/activator/rootfsworkers_test.go`
- Modify: `internal/activator/backend_rootfs.go` (worker half: `LaunchRootfsWorker`, `RootfsWorkerGone`); `internal/activator/rootfsenv.go` (`rootfsWorkerVars`)
- Modify: `internal/activator/prepare.go` (`prepareWorker`, `writeRootfsWorkerLaunch`, the worker forms of `removeLaunch`), `internal/activator/unitproc.go` (`unitProc.worker`, `rootfsUnitFor`, `stopRole` with the worker name, the worker form of `recordName`)
- Modify: `internal/activator/activator.go`: `actEntry` (worker fields), Task D's `rootfsProcessesHook` in `doWake` after step 6 (`:2638`), `stop` (`:3916`, workers stopped first), Task 8's `superviseRootfsLocked` (supervision)
- Modify: `internal/activator/opset.go:681` `releasable` (the worker proof), `internal/activator/generations_file.go:177` `entryGenerationsLocked` (worker builds)
- Modify: `internal/activator/rootfs_invariants_test.go` (INV-1 and INV-5 worker rows)
- No change to `internal/activator/control.go`: the worker verbs are Plan 2's `RootfsControl` (A4)

**Interfaces:**
- Consumes: Task D's `Processes(rt, id)` and Task 12's `stagedImageOf`; A4 (`RootfsControl.StartRootfsWorker`, `StopRootfs` with its `kill` argument, `WorkerUnitName`, `WorkerLaunchFileName`, `WorkerLogSocket`, `WorkerExitPrefix`, `WorkerExitRecordName`); Plan 2's `writeRootfsLaunchFor`, `rootfsControl()` (`rootfs.go:107`), `rootfsLaunchEnv`, `unitEvents` (`rootfs.go:423`); `agentOwnedVars` (`backend_exec.go:2359`); `launchEnvProc` (`unitProc.LaunchEnv`); `waitUnitCgroupEmpty` (`backend_exec.go:1685`).
- Produces:
  ```go
  // The control verbs are Plan 2's activator.RootfsControl (StartRootfsWorker, StopRootfs); no new control interface.
  type RootfsWorkerBackend interface {
  	// LaunchRootfsWorker: not StartRootfsWorker, the client's name (RootfsControl.StartRootfsWorker, control.go:55) [pf 8.2],
  	// and not the pre-flight's StartWorker either, which ExecBackend (backend_exec.go:3084) and SplitBackend
  	// (backend_unit.go:407) already have for binary sidecar workers with another signature. Its first act is
  	// runExecGate(ctx), immediately before root is asked (the worker exec gate below).
  	LaunchRootfsWorker(ctx context.Context, rt registry.Route, name string, g Gen, genEnv map[string]string) (Proc, error)
  	// RootfsControl.StopRootfs(ctx, host, RoleWorker, 0, name, false), then waitUnitCgroupEmpty(ctx, rt, WorkerUnitName(host, name))
  	RootfsWorkerGone(ctx context.Context, rt registry.Route, name string) error
  }
  // workers: rootfsVars over the generation's agent-owned vars, with sock = rt.Socket (D1) [pf 8.1]
  func (b *ExecBackend) rootfsWorkerVars(rt registry.Route, g Gen, dbPath string, genEnv map[string]string) map[string]string
  	// = rootfsVars(b.agentOwnedVars(rt, g.Control, genEnv, haveControl), rt.Socket, dbPath)
  func (b *ExecBackend) prepareWorker(rt registry.Route, name string) (instancePaths, *logListener, error)
  	// directories, no env file, no control listener, the log listener at WorkerLogSocket(host, name), WorkerExitPrefix(name) cleared
  func (b *ExecBackend) writeRootfsWorkerLaunch(p instancePaths, host, name string, env []string) error // WorkerLaunchFileName(name)
  func rootfsUnitFor(rt registry.Route, role instancectl.Role, gen uint64, worker string) string
  	// WorkerUnitName(host, worker) for RoleWorker; RootfsUnitName otherwise. unitNameFor is not widened (Plan 2 fix F4)
  func workerNames(procs map[string]release.Process) []string // sorted; not web, release or console; ValidWorkerName; at most 4
  type rootfsWorker struct {
  	name                 string
  	proc                 Proc
  	gen                  uint64                 // the generation whose env it runs
  	build                release.StagedIdentity // that generation's full identity (stagedIdentityOf), kept through a stray,
  	                                            // pinned in the generations file until the worker is proven gone [Astra R1 9]
  	started, retryAt     time.Time
  	backoff              time.Duration
  	restarts             int
  	crashLoop, starting  bool
  	startDone            chan struct{}
  }
  type WorkerReport struct{ Name, State string; Restarts int } // State: running | restarting | crash-loop | stopped
  func (a *Service) startRootfsWorkers(ctx context.Context, e *actEntry, rt registry.Route, g Gen) // one LaunchRootfsWorker per name, off a.mu
  func (a *Service) stopRootfsWorkers(e *actEntry) bool // stop and prove each; false leaves strays
  func (a *Service) rootfsWorkersGone(e *actEntry) bool // re-stop and re-prove the strays; true when none is left
  func (a *Service) RootfsWorkers(host string) []WorkerReport
  // actEntry: rootfsWorkers map[string]*rootfsWorker; strayRootfsWorkers []*rootfsWorker; unitProc: worker string
  ```

Rules:
- **The worker identity** [pf 1.4]: a `unitProc.worker` field; `rootfsUnitFor` answers `WorkerUnitName` for a worker; `prepareWorker` makes the directories, reads no env file (a worker's env is its generation's), binds no control listener, binds its log listener at `WorkerLogSocket(host, name)` (the path Plan 2's `WorkerDropIn` points `StandardOutput=` at) and clears `WorkerExitPrefix(name)`; `writeRootfsWorkerLaunch` writes `WorkerLaunchFileName(name)`, schema 2, `Process: <name>`, no argv; `stopRole` passes the worker name; `recordName` and `removeLaunch` have worker forms. Each is tested through `fakeControl` and the real file names.
- **The launch environment** [pf 1.6, 8.1]: `env == rootfsLaunchEnv(rootfsWorkerVars(rt, g, dbPath, genEnv))`, where `genEnv` is the generation's launch file environment (`launchEnvProc`) before the agent-owned variables, and `g.Control` is the generation's control socket, which a worker keeps (D1). The test compares it with web's launch file, less `CARLOS_SOCKET`. Never `childEnv` (INV-1, INV-5).
- **The tier** [pf 1.8]: `memoryMax` is the worker's generation's `g.Tier.MemoryMax`, never `rootfsTier`.
- **The stop** [pf 1.3, 1.5]: `RootfsWorkerGone` is `StopRootfs(ctx, host, RoleWorker, 0, name, false)` then `waitUnitCgroupEmpty(ctx, rt, WorkerUnitName(host, name))` (`unitEvents`, the reported group, R-b). `kill` is always false: a worker whose stop cannot be proven stays a stray, with no kill escalation in v1; root has no tested worker kill (`killGen`, `internal/instancectl/rootfs.go:1144`, is a generation's). Any `StopRootfs` error is unproven: `ErrGenUnproven`, a 409 in-flight answer (`rootfs_unitlock.go:162`) or transport.
- **Start after `web` is healthy** (spec §5.4): Task D's hook in `doWake` after step 6 starts the workers (`startRootfsWorkers`) for a rootfs row, on the wake's generation `w.gen`: one `LaunchRootfsWorker` per name, from that generation's staged image and its launch env, off `a.mu`, under the wake's context, each through `workerWakeGate(e, w.gen, w.rep)` (below). A worker that fails to start is not a wake failure (members before bots, the co-spawn rule); it is installed as exited so the tick restarts it. The declaration is read through `Processes(rt, stagedIdentityOf(w.gen))`, from the build the generation runs, never from the live link. A `Processes` refusal starts no worker and logs once; `web` serves. More than 4 names, or an invalid one, starts no worker and logs once; `web` serves.
- **Supervision** in Task 8's `superviseRootfsLocked`, for each awake rootfs entry: a worker whose `proc.Exited()` and that is not `starting` is a crash whatever its exit status (Review Focus 3: a worker's record says it runs). Before a restart its unit is proven gone (`RootfsWorkerGone`); unproven, it moves to `strayRootfsWorkers` and no restart runs beside it. Backoff is the sidecar's (Global Constraints). A worker whose backoff has reached `sidecarRestartMax` is in crash loop: event `RFS-3-C10` once on entry, then `RFS-3-C09` at most once a minute. Every other exit emits `RFS-3-C09`. A start emits `RFS-3-C08`. The restart runs off `a.mu` and re-checks entry identity (`a.entries[host] == e0`) and `e0.state == actAwake` before it installs, the sidecar restart's shape (`activator.go:4873-4920`); a start that lost its entry stops what it started and proves it gone before `startDone` closes.
- **The worker exec gates** [Astra R1 7; Astra R2 N5]: every worker start passes a gate immediately before root is asked, riding in on the context (`withExecGate`) as a generation's gate does, and `LaunchRootfsWorker` asks `runExecGate(ctx)` after its preparation and before `StartRootfsWorker`. There are two gates, because a cold wake's first start and a later start see different state:
  - `workerWakeGate(e, g Gen, rep Rep)`, for the first start inside `doWake` after step 6. On main the waking entry has neither its generation nor its replica yet: `wake()` installs `e.gen` (`activator.go:1895`) and `e.rep` (`:1863`) only after `doWake` returns, and `ownedLocked(e, true)` skips the lease check for a waking entry by design (`swapadmit.go:94`). So the gate receives the wake's own generation (`w.gen`) and its replica (`w.rep`, which step 5 made, `activator.go:2621-2622`) and refuses unless, under `a.mu`: `ownedLocked(e, true)` (the entry is the host's, no fence, no shutdown); `a.rootfsSwept` (Task 7's startup proof) [Astra R3 3]; `e.state == actWaking`; `rep != nil && rep.Err() == nil` (the wake's lease is still held); the worker's `gen` is `g.N`; and no stray of that worker's name is unproven.
  - `workerGate(e, w)`, for every later start (a restart, W2's handover): `a.rootfsSwept`; `ownedLocked(e, false)` (`swapadmit.go:88`: awake, its replica's lease held, no fence, no shutdown); `e.gen.N == w.gen` (the generation the worker belongs to is still the serving one, so a swap that switched meanwhile starts none of the old set); no stray of that worker's name is unproven.
  - Group R, if it lands, adds "no release record open for the host" to both (its consumer table). The backend's own rootfs gates run in `LaunchRootfsWorker` before its preparation, as `rootfsGates` does for web. This is `startSidecar`'s shape (`activator.go:2828`), which checks ownership before and after its preparation. A refused start starts nothing and is not a crash; the post-start identity check (below) stays, for a start that raced a stop after the gate.
- **Pins** [Astra R1 9]: a worker's `build` is set before its start, `entryGenerationsLocked` adds every worker's and every stray's `build`, and the start calls `a.publishBeforeExec()` off `a.mu` before `LaunchRootfsWorker`; a failed write starts nothing (`errStagedBuildNotPublished`) and retries on the next tick. The pin is the worker's own identity, not its generation's member entry, so it survives `dropMember` of the retiring generation (`swap.go:685`), which W2's handover runs after.
- **Through the production backend** [Astra R1 4]: `SplitBackend.LaunchRootfsWorker` and `SplitBackend.RootfsWorkerGone` forward to `b.Exec` for an exec-backed row and refuse a unit-backed one; `production_backend_test.go` gains the `RootfsWorkerBackend` row, and the worker tests below run once through `productionBackend`.
- **Never takes `web` down:** no worker path calls `beginStopLocked`.
- **Stops first:** in `stop`, before the sidecar co-stop: `a.stopRootfsWorkers(e)` waits each `startDone`, then `proc.Stop` (bounded by `sidecarStopTimeout`, `activator.go:791`) and `RootfsWorkerGone`; unproven ones go to `strayRootfsWorkers`. Every non-nil `StopRootfs` answer is a stray, which the sweep retries [pf 2.4]: a failed non-kill worker stop answers 502, and a `/stop` during a start of the same unit answers `statusGenUnproven` at once (`errRootfsUnitInFlight`). `releasable` (gens are on for every rootfs row, D2) adds `&& a.rootfsWorkersGone(e)`, which re-stops and re-proves strays, so a stop with an unproven worker stays pending with its lease and replication held, and the sweep retries.
- **Files only after the proof (INV-2):** a worker's launch file, exit records and stray entry are removed only after `RootfsWorkerGone` returned nil.
- **Never `KillHost` or `EmptyHost`** [pf 2.2]: workers are built on `unitProc` and are not activator `e.worker` entries (`activator.go:673` is a sidecar row), so they never reach those verbs, which refuse a rootfs row anyway (N1).
- `RootfsWorkers(host)` reports `running` (proc alive), `restarting` (exited, inside its backoff, below the cap), `crash-loop`, or `stopped` (no awake entry, or not started).

- [ ] **Step 1: Write the failing tests.** Service tests use `fakeBackend` extended with `RootfsWorkerBackend` (a `fakeWorkerBackend` in the test file that records `start <name> gen<N>` and `gone <name>` into the same ordered log `fakeBackend` keeps); backend tests use `nestedBackend` with Plan 2's `fakeControl`, which already implements `RootfsControl`, and the real file names.

```go
func TestRootfsWorkersStartAfterWebHealthy(t *testing.T)  // log order: start(web) ok, then start(jobs), start(mailer); a failed web
	// start starts no worker
func TestRootfsWorkerCrashNeverStopsWeb(t *testing.T)     // jobs exits ten times: entry stays awake, rep not closed, delays 2,4,...,60 s
	// (fake clock), crash-loop event once
func TestCleanExitingWorkerIsRestartedNotParked(t *testing.T) // exit status 0 every time: same as above
func TestRootfsWorkersStopFirstAndProven(t *testing.T)    // Bounce: log order gone(jobs) before stop(web) before rep.Close;
	// with RootfsWorkerGone failing once: stop pending, rep open, lease held; next sweep proves it and finishes the stop
func TestRootfsWorkerStopAnswers(t *testing.T)            // [pf 2.4] fakeControl answers the worker /stop 409, then 204: a stray after
	// the first, proven after the second; a 502 is a stray too
func TestRootfsWorkerUnprovenKeepsItsFiles(t *testing.T)  // INV-2. RootfsWorkerGone unproven: the stray entry, launch.worker.jobs.json
	// and its exit records all stay; after the proof they go
func TestRootfsWorkerStartRacesStop(t *testing.T)         // RACE: a restart blocked inside LaunchRootfsWorker while Shutdown runs: the
	// started worker is stopped and proven before the lease goes; no worker survives. Run with -race.
func TestTooManyWorkersStartNone(t *testing.T)            // five names: no worker starts, web serves, one log line
func TestWorkerProcessesRefusalStartsNone(t *testing.T)   // Processes refuses (digest mismatch): no worker starts, web serves, one log line
// backend half
func TestRootfsWorkerLaunchIsTheGenerationsEnv(t *testing.T) // LaunchRootfsWorker: root got the generation's image (StagedImage path, digest,
	// Process "jobs") and memory_max g.Tier.MemoryMax; launch.worker.jobs.json (WorkerLaunchFileName) has Process "jobs" and
	// env == rootfsLaunchEnv(rootfsWorkerVars(...)): web's launch env less CARLOS_SOCKET, with CARLOS_SOCKET == rt.Socket and
	// CARLOS_CONTROL_SOCKET == g.Control
func TestRootfsWorkerIdentity(t *testing.T)               // prepareWorker reads no <host>-sidecar.env, binds no control listener, binds
	// WorkerLogSocket(host, "jobs"), clears WorkerExitPrefix("jobs"); the unitProc's unit is WorkerUnitName; its Stop asks
	// StopRootfs with worker "jobs" and kill false; unitNameFor(rt, RoleWorker, 0) is still ""
func TestWorkerImagePinnedWhileItRuns(t *testing.T)       // the persisted generations file (read from disk) names the worker's build
	// before root is asked, while it runs, while it is stray after a failed proof, and after its generation is dropped
func TestWorkerGateRefusesAtTheLastMoment(t *testing.T)   // [Astra R1 7] a restart: during LaunchRootfsWorker's preparation the lease is
	// lost, a fence is raised, or a swap switches to a new generation: each time root is asked nothing and no worker runs
func TestColdWakeWorkerGate(t *testing.T)                 // [Astra R2 N5] through the real wake(): (a) a declared worker starts inside
	// doWake after step 6 while the entry is still actWaking, root is asked once with the wake's generation, and after wake()
	// installs e.gen the worker is supervised under it; (b) the wake's replica reports lease loss during the worker's
	// preparation: root is asked nothing, no worker runs, and the wake's own outcome is today's for a lost lease
func TestWorkersThroughTheProductionBackend(t *testing.T) // productionBackend: the workers start and are proven gone through it; a
	// unit-backed row is refused
func TestRootfsWorkersReport(t *testing.T)                // the four states
```

The invariant tables gain the worker rows: INV-1, the worker handle's Stop and Poll (no binary unit, populated reported group: unproven); INV-5, the worker launch file under `t.Setenv("PATH", "/agent/bin")`.

- [ ] **Step 2:** Run `go test ./internal/activator/ -run 'TestRootfsWorker|TestCleanExitingWorker|TestTooManyWorkers|TestWorkerProcessesRefusal|TestWorkerImagePinned|TestWorkerGate|TestColdWakeWorkerGate|TestWorkersThroughTheProductionBackend|TestProductionBackend|TestEveryRootfsProof|TestRootfsLaunchFilesCarry' -count=1` under the short `TMPDIR`. Expected: FAIL.
- [ ] **Step 3:** Implement; write `RFS-3-C08` to `C10`, add their ids to the built list, and add `"W"` to `plan3GroupsStarted`.
- [ ] **Step 4:** Run Step 2's command, `go test -race ./internal/activator/ -run 'TestRootfsWorkerStartRacesStop|TestRootfsWorkersStopFirst' -count=3`, `-run 'Stop|Sidecar|Releasable|Generations|Prepare|UnitProc'`, and Task 1's guards and goldens. Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add internal/activator approved_rootfs_copy_test.go
git commit -m "activator: rootfs workers start after web is healthy, restart with backoff, stop first and are proven gone"
```

---

### Task W2: Workers handed over in an overlap

**Review:** cross-model (pre-flight §7): never two worker sets.

This is the first draft's Task 11 step 8 and its `TestOverlapHandsOverWorkersNeverTwoSets` [pf 6.1]. The release-and-worker assertions (no worker after a failed release) are Group R's, added by whichever of R and W lands second.

**Files:**
- Modify: `internal/activator/swap.go` (step 8, `:690`: Task D's `rootfsProcessesHook` becomes the handover), `internal/activator/rootfsworkers.go`
- Modify: `internal/activator/rootfs_deploy_test.go`

**Interfaces:**
- Consumes: W1's `stopRootfsWorkers`, `startRootfsWorkers`, `rootfsWorkersGone`, `workerGate`; Task D's hook.
- Produces:
  ```go
  func (a *Service) handOverRootfsWorkers(e *actEntry) // stop and prove the old set, then start the set of e.gen
  ```

Worker handover (spec §5.2): at step 8, beside `replaceSidecar`, `a.handOverRootfsWorkers(e)`. By then the new `web` has passed its health check and is serving. It stops and proves every worker of the retiring generation, then starts the new generation's set. A worker it cannot prove stays stray and the new set waits; the tick starts it once every stray is proven. A config attempt with the same build hands over too, so workers pick up new config. Two worker sets never run at once. The retiring set's pins are the workers' own (`rootfsWorker.build`, W1), so `dropMember` of the retiring generation (`swap.go:685`) before the handover leaves them listed until each is proven gone [Astra R1 9].

- [ ] **Step 1: Write the failing tests:**

```go
func TestOverlapHandsOverWorkersNeverTwoSets(t *testing.T)   // RACE: timeline of worker starts/stops with generation: every gen-1 stop
	// precedes every gen-2 start, and gen-2 starts follow the successor's health; with one gen-1 worker unproven, no gen-2 worker
	// starts until a tick proves it. Run with -race.
func TestConfigAttemptHandsOverWorkers(t *testing.T)         // same build, new config: the workers restart on the new generation's env
func TestRetiringWorkersStayPinnedAfterDropMember(t *testing.T) // the persisted generations file names gen 1's build after dropMember,
	// while a gen-1 worker is stray, and drops it once the stray is proven
```

- [ ] **Step 2:** Run `go test ./internal/activator/ -run 'TestOverlapHandsOverWorkers|TestOverlapReleaseFailureLeavesWorkers|TestColdWakeReleaseLeaseLossStartsNoWorker|TestConfigAttemptHandsOverWorkers' -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run Step 2's command, `go test -race ./internal/activator/ -run 'TestOverlapHandsOverWorkers' -count=3`, and `-run 'Swap|Overlap|ColdWake|Worker'`. Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add internal/activator
git commit -m "activator: rootfs workers handed over after the switch; never two worker sets"
```

---

### Task W3: Worker states in the rollout report

**Review:** not cross-model (pre-flight §7).

This is the first draft's Task 14. Plan 4 renders runtime and workers in the CLI and reads them from the rollout report (its D3). This task produces exactly the shape Plan 4 names; the release failure needs no field (Task 11's reason words).

**Files:**
- Modify: `internal/status/snapshot.go:328` (`HostRollout.Workers`, `WorkerState`)
- Modify: `internal/rollout/manager.go:30` (`Activator` gains `RootfsWorkers`), `internal/rollout/status.go:19` (filled per host, in `askActivator`, `:142`), `internal/rollout/fake_test.go` (the fake gains the method)
- Create: `internal/rollout/rootfs_status_test.go`

**Interfaces:**
- Consumes: W1's `Service.RootfsWorkers`.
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

### Task W gate

- [ ] **Step 1:** Merge `origin/main` as gate A did; Steps 1 and 2 of gate A. Expected: clean.
- [ ] **Step 2:** `go test ./internal/activator/ ./internal/rollout/ ./internal/status/ -count=1` under `nice`, one package at a time. Expected: PASS.
- [ ] **Step 3:** `go test -race ./internal/activator/ -run 'TestRootfsWorkerStartRacesStop|TestOverlapHandsOverWorkersNeverTwoSets' -count=1`. Expected: PASS.
- [ ] **Step 4:** Gate A's Step 5's tests. Add `"W"` to `plan3GroupsLanded` (W1 added it to `plan3GroupsStarted`); `go test . -run 'TestPlan3|TestRootfsCopy|TestRootfsBuilt' -count=1`: Group W's copy set (`C08` to `C10`) is built, and R's is built only if R has landed [Astra R3 6]. Group W changes no `instancectl` file: `git diff --name-only origin/main...HEAD -- internal/instancectl` prints nothing. Expected: PASS. The controller pushes; CI runs the full suite.

---

## String table

Every row goes to the deck in Task 1 and reaches code only once approved. `%s` and `%d` are the placeholders the code formats. Each file cell is the one file that holds the literal, with the where-it-appears note in parentheses (pre-flight 8.3; the texts did not change).

| id | file | text |
|---|---|---|
| RFS-3-C01 | internal/rolloutwords/words.go (reasons["release"], read after "because") | its release command failed |
| RFS-3-C02 | internal/rolloutwords/words.go (reasons["release-timeout"]) | its release command did not finish in time |
| RFS-3-C03 | internal/rolloutwords/words.go (EventReleaseStarted) | running the release command of build %s |
| RFS-3-C04 | internal/rolloutwords/words.go (EventReleaseDone) | the release command of build %s finished in %s |
| RFS-3-C05 | internal/rolloutwords/words.go (EventReleaseFailed; also ReleaseError.Error) | the release command of build %s exited with status %d |
| RFS-3-C06 | internal/rolloutwords/words.go (EventReleaseSignal; also ReleaseError.Error) | the release command of build %s was ended by signal %s |
| RFS-3-C07 | internal/rolloutwords/words.go (EventReleaseTimedOut; also ReleaseError.Error) | the release command of build %s did not finish within %s, so it was stopped |
| RFS-3-C08 | internal/rolloutwords/words.go (EventWorkerStarted) | worker %s started |
| RFS-3-C09 | internal/rolloutwords/words.go (EventWorkerExited) | worker %s exited with status %d. starting it again in %s |
| RFS-3-C10 | internal/rolloutwords/words.go (EventWorkerCrashLoop) | worker %s keeps exiting. it is started again once a minute |
| RFS-3-C11 | internal/rolloutwords/words.go (EventResidentExited) | instance exited. starting it again in %s |
| RFS-3-C12 | internal/rolloutwords/words.go (EventRootfsRefused) | this box cannot run the instance: %s |
| RFS-3-C13 | internal/rolloutwords/words.go (RootfsRefusedClaims, fills C12; struck 2026-10-26 by the Plan 3 pre-flight, row 3.1: host lifecycle claims are shelved and Plan 3 reads no claim switch) | host claims are armed here |
| RFS-3-C14 | internal/rolloutwords/words.go (RootfsRefusedUnarmed, fills C12) | overlap swaps are not armed here |
| RFS-3-C15 | internal/activator/rootfs_service.go (errRootfsReplicaMissing, the member's wake reason) | the instance has served before and its database replica is missing, so it was not started with an empty database |
| RFS-3-C16 | internal/activator/activator.go (serveWakeError, the 503 body for errResidentBackoff) | instance is restarting; retry shortly |
| RFS-3-C17 | run.go (the --version flag's help) | a build of the app to run instead of the one the instance serves |
| RFS-3-C18 | run.go (runUsageRun, replacing today's approved line at :30, RUN-C47, which Plan 3 Task 12 marks superseded in the run gate) | usage: carlos run --app <app> --instance <host> [--file <path>]... [--timeout 30m] [--version <build>] -- <arg>... |
| RFS-3-C19 | internal/console/apiruns.go (400) | %s is not a build name |
| RFS-3-C20 | internal/console/apiruns.go (409) | %s has no build %s |
| RFS-3-C21 | run.go (runExit, refused version) | %s: build %s is not on the instance's box, so the run did not start |
| RFS-3-C22 | internal/host/runevents.go (runRefusedWords, version) | the build is not on the box |
| RFS-3-C23 | internal/console/seedmove.go (refuseRootfsMove, 409) | %s is a rootfs instance, and a rootfs instance does not move. create a new instance where you want it |
| RFS-3-C24 | internal/console/seedmove.go (rootfsMoveConflict, carlos apps place) | this app's instances are rootfs instances, which do not move. create new instances where you want them |
| RFS-3-C25 | internal/host/systemapply.go (systemApplyRootfsRefusal) | %s cannot run rootfs instances, and this box still has: %s. delete those instances before installing it |
| RFS-3-C26 | docs/site/cli.md (carlos run, a paragraph) | --version runs another build of the app against the instance, for example the build a deploy is about to bring in. The build must already be on the instance's box. The command still gets the environment the instance serves with. |
| RFS-3-C27 | docs/site/cli.md (carlos run, a paragraph) | For a rootfs app the command after -- runs inside the instance's image and is found on the image's PATH. |
| RFS-3-C28 | docs/site/cli.md (carlos run, the same paragraph) | carlos run does not reach instances on a customer fleet yet. |
| RFS-3-C29 | internal/rolloutwords/words.go (EventReleaseLeaseLost) | the release command of build %s was stopped because this box no longer holds the instance. it runs again on the next attempt |

Count: 29 rows, 28 live, 1 struck (RFS-3-C13). (RFS-3-C28 is live until Plan 6 Task 16 marks it struck when runs reach fleet boxes, R7.) Built by: C12, C14, C15 Task 7; C11, C16 Task 8; C17 to C22 and C26 to C28 Task 12; C23, C24 Task 13; C25 Task 15 (Group A); C03 to C07 and C29 R1; C01, C02 R2 (Group R); C08 to C10 W1 (Group W).

## Hand-offs to other plans

- **Plan 4.** Plan 4 depends on Groups A and W, not on Group R (Paul, 2026-10-26). Its sample Rails app migrates in its web command, as Rails 8's own Docker entrypoint does: `bin/rails db:prepare` runs before Puma starts, and the sample declares no `release` process until Group R lands (a declared one would be logged and not run, D8). Once Group R lands, the sample may move the migration into `release`. The create door calls `provision.RuntimeFromManifest` on the creating release and writes `Runtime` and `Hibernate` before `ValidateShape` (Plan 4 Task 3 already does this inline; the helper gives both the same answer). The member door that refuses a never-sleeping instance (`internal/console/apiinstances.go`) must pass a rootfs record. The console refusal to move the platform channel below the first rootfs release sits beside `layoutDowngradeBlocked`. The CLI's runtime and workers cells read W3's `HostRollout.Workers`, so Plan 4 depends on Group W (index). A console must not be rolled back below this plan's release once rootfs records exist: an older console strips `runtime` on rewrite (Task 4 keeps the box safe, but the record then reads as binary in the console's own views).
- **Plans-caps Plan 3b** (never-sleep refusals): never refuse a rootfs record on the customer's own boxes (spec §5.6); a resident has no idle clock, so the box's plans idle hook never reaches it (Task 8).
- **Claims cleanup (#404, design-live-moves-ha).** Plan 3 adds no reader of the claim switch and depends on none of the code R3 to R9 delete. Each Plan 3 task merges `origin/main` first and keeps the cleanup's deletions on conflict. The first draft's hand-off to #250 (adding `worker` and the rootfs cmd to the claim reservation protocol) is struck: claims are shelved [pf 3.2].
- **Plan 6:** an interactive session runs in a unit of its own role (`RoleTTY`, Plan 6 D1), not the cmd unit, so it never shares the host's cmd unit with `release` or a run; Plan 6 Task 9 decides what a swap does to an open session (a deploy ends it with the stop's reason). Plan 6 Task 16 carries `carlos run` to fleet boxes over its door (R7) and removes the fleet arm of `runClassRefusal`, striking RFS-3-C28.

## Questions only Paul can answer

None open. The one this plan raised, `carlos run` on fleet boxes (D4), Paul answered on 2026-10-24 (index ruling R7): it is carried over Plan 6's box-dials-the-console door, Plan 6 Task 16; until then it is refused there, and the spec §6 step 1 sample does not depend on it. Paul's 2026-10-25 rulings (no census task; claims shelved) are applied above.

## Self-review notes

- Spec coverage. §5.0 record half: Tasks 2 to 4 (and the mint helper for Plan 4). §5.2 environment: Task 6, W1 and R1; deploy overlap: N1, with R2's release before it; worker handover: W2. §5.2.1: Group R (R2 overlap, R3 hold, hibernating wake and first boot; rollback leaves the schema; distinct from seeds by D5); until it lands, the app's web command migrates (D8). §5.4: W1 (start after healthy, stop first, cap 4, crash restart, crash loop in logs and status, W3). §5.5 `carlos run` and `--version`: Task 12; moves: Task 13; seeds: D5. §5.6: Tasks 7 and 8 (boot, crash, adoption, no idle, replication with the activator, Task 5's ops change), R3's wake ceiling, the version floor (Task 15 and Plans 2 and 4), no local database (every rootfs row keeps its SQLite path, Task 4), plans-caps (hand-off). §7 C5: every process is a unit (Tasks 12, R1, W1); C7: release and workers run under the incumbent's or the wake's lease, and a release is gated on ownership and stopped and proven gone before the lease's safety deadline (R1); C8: N1's swap tests and R2's (the incumbent is never touched by a release, and never idle-stopped or ceiling-stopped during one). B1-4's empty SQLite file: D7, Task 7.
- What a claim-armed box does: Plan 3 reads no claim switch; Plan 2's `rootfsGates` refuses every rootfs start under it, and Task 7 asks those gates before the lease, so residency, wake, release and run all refuse there with the reason in `carlos logs`.
- Names used across tasks: `ActivatorOwned`, `ActivatorLeased`, `Resident`, `Rootfs` (Task 2) in Tasks 4, 5, 7, 8; `RuntimeRootfsV1` in `registry` and `provision`; Plan 2's `rootfsVars` with Task 6's `rootfsCmdVars` in Task 12 and R1 and W1's `rootfsWorkerVars`; `healthBoundFor` and `stagedIdentityOf` (N1) in Tasks 7, 12, D, R1 to R3, W1; `rootfsStartRefusal`, `rootfsStartable` and `productionBackend` (Task 7) in Tasks 8, D, R1, W1; Task D's `Processes` and `rootfsProcessesHook` in R1 and W1, W2; Task 12's `startCmdUnit` and `stagedImageOf`, Task 7's `rootfsCtlHarness` in R1 and W1; Task 8's `superviseRootfsLocked` and `residentFailure` filled by W1 and extended by R1; R1's `releaseOp`, `runRelease`, `classifyRelease`, `leaseWatch`, `ReleaseError` in R2 and R3; R2's `releasePassed` in `swapOverlap`; `rootfsDBPlacer`, `PlaceRootfsDB` (Task 7) in R3's first-boot order; `RootfsWorkers`, `WorkerReport` (W1) in W3; `stopRootfsWorkers`, `rootfsWorkersGone`, `workerGate`, `workerWakeGate`, `handOverRootfsWorkers` in W1 and W2.
- Proportion: decisions, signatures and test assertions; bodies only where the order of steps is the decision (`rootfsTick`, `runRelease`).
- **Who owns a running `release`, admission to proof (Group R, round 3).** One owner: the Service, through one operation record per host, `a.releaseOps[host]` (R1). One obligation record: it holds the build's full identity (the pin), the cmd unit's hold (the stop and settle), the cancel, the entry it runs beside while that entry lives, the lease it must give back if a wake's entry went, and its state (running, or finished with proof outstanding). One retry path: `runRelease` settles while it runs; once it returns unproven, only `reapReleaseOpsLocked` retries, in `finishPendingStops`, the pass the sweep and Shutdown share, whatever the owner's state, and Shutdown counts the records in its drain and names any left at exit. Admission refuses while a record exists, before any decision about whether a release is due, and publishes the pin before root is asked; the proof is the only thing that removes the record. Every consumer reads that record and nothing else (R1's table: runs, other releases, every swap admission, the plan-disabled stop, idle, the instance awake ceiling, the owner's stop and `releasable`, wakes, the failed wake's lease, pins, worker starts). Every result has one classification (R1's table), and only a `*ReleaseError` with its unit proven gone is the build's failure.
- **Release is decoupled from the overlap swap (Paul, 2026-10-26; Astra round-2 review).** The round-2 view was that decoupling would be simpler for the swap and not for the cold wake, at the cost of a durable "release passed" marker. Astra's review showed the marker is unnecessary: an attempt-scoped, in-memory pass handed straight to the swap, with attempt, target and ownership rechecked, is enough, and an agent restart reruns the release, which D3 already allows. Paul chose that design and moved `release` out of Group A into its own Group R, built after A: R2 runs the release as its own operation before the swap is admitted, and `swapOverlap` contains no release step; R3 keeps the cold-wake, planned-wake and hold release inside the wake's restored-data and lease lifetime, where the hand-off cost is real. Group A contains, calls, waits on and tests no release machinery (gate A Step 6 greps for it).
- **The 2026-10-26 amendment** (the pre-flight against as-built Plan 2 and main a912a342; every proposed ruling adopted; per-row map in `.superpowers/sdd/2026-10-24-rootfs-apps-3-lifecycle/amend-report.md`):
  - An Invariants section (INV-1 to INV-6), each naming its enforcing test; Task 1 now lands the INV-1, INV-2 and INV-4 guards, INV-5's web row and the INV-6 goldens, green on main, with mutation evidence.
  - New Task N1 before Task 7: `StartStaged`'s rootfs arm (on main a rootfs row could never swap, hold or take a planned wake), `healthBoundFor` in `genHealthy` and the verdict floor, `CmdRootfs`'s typed refusal, `KillHost`/`EmptyHost` refusing rootfs, `HasSidecar` false.
  - Group W at the end: W1 (the first draft's Task 9, plus the worker identity the agent lacks on main, Task 6's worker half, `StopRootfs` with `kill=false`, `waitUnitCgroupEmpty` on `WorkerUnitName`, the stop answers, `rootfsWorkerVars` over the generation's agent-owned vars, the worker start renamed `LaunchRootfsWorker`), W2 (Task 11's handover), W3 (Task 14). No group A task needs them: `Processes(rt, id)` and `stagedImageOf` moved to Task 10, Task 8 leaves a no-op supervision hook, Task 11 a declared-workers log (D8). Plan 3 may merge without Group W; the index makes Plan 4 depend on it.
  - Refusal before the lease (Task 7, INV-3) through the backend's own gates, with a request budget; the claim reason, `errRootfsClaim`, RFS-3-C13 (struck in the deck and the gate's struck list) and its test removed; the census line and run removed, replaced by Task 15's no-`registry.Open` test and gate A's `instancectl` diff check; dead claim references (`claimAwareLegacy`, `ErrCmdClaim`, the #250 post and hand-off) struck.
  - Task 2: `Upsert` keeps a rootfs row's hibernation unless re-tenanted, the replication arm keys on the effective runtime, `carlos add` refuses an existing rootfs host, `ErrRuntimeFixed` crosses the remote registry. Task 5: `BuildStateKept`, `socket_advice.go:121` and `restartscope.go:496` added, `movesphase1.go` dropped. Task 7: `RenameBetweenNoReplace`. Task 10: `Processes` checks the image's digest, root's refusals are refusals, launch env `rootfsLaunchEnv`, the sized tier. Task 12: the same, plus `runCopySuperseded` for RUN-C47. Task 13: the provision transitions are the control, a test enumerates the `seedMoveRefusal` sites, the Phase 1 citations dropped. Every agent-side egress slot struck (#328 checks on root's side).
  - **Round 2 (Astra plan review R1 of b3a40781, 7 P1 and 4 P2; map in amend-report.md "Round 2"):** Task 5 widens only (`ActivatorLeased` keeps hibernating binary sidecars where today's no-kind sites have them); N1's staged arm launches without a health wait and every rootfs `Gen` carries its full identity (`stagedIdentityOf`), with the manifest read's (nil, nil) and `BoxArtifact` cases refused; every new interface goes through `SplitBackend` with a production-composition test; one `releaseRun` record owns a release from admission to proof (INV-7), outliving a failed wake with its lease, pin and latch, read by every consumer; a final worker exec gate (`workerGate`) and `LaunchRootfsWorker` (the pre-flight's `StartWorker` collides with the binary worker start); gates, `BuildIdentity` and pins off `a.mu` and published before exec; the rollback floor is a release floor (`RootfsLifecycleFloor`), not the unit set; INV tests cover the shared dispatch files, the agent-held obligations, a real health response between the bounds and resident accounting (`residentFailure`).
  - **Round 3 (Astra plan review R2 of bbac6804: 8 of 11 fixed, N1 to N6 new; Paul's decision of 2026-10-26; map in amend-report.md "Round 3"):** `release` leaves Group A for its own Group R (R1 the operation, R2 before an overlap swap, R3 inside a wake, R gate), with INV-R1 to INV-R5. N1: retries keyed on the operation's state, not the entry's. N2: the reaper in `finishPendingStops` and the records in Shutdown's drain and exit report. N3: the instance awake ceiling and the plan-disabled stop in the consumer table. N4: the open-release check at every swap admission and wake, before the due decision. N6: one classification for every release result. N5 (Group W): `workerWakeGate` takes the wake's generation and replica. New Task D in Group A holds the declared-processes read both later groups share and logs what the box does not run yet; Task 12 holds the shared `startCmdUnit`, `stagedImageOf` and the control harness. Plan 4 depends on A and W, not R: its sample migrates with `db:prepare` before Puma.
  - **Round 4 (Astra plan review R3 of 39dfc0dc; map in amend-report.md "Round 4"):** Task 8's tick only reserves, and each resident's gate I/O and start run in a job off the sweeper, cancelled with the Service; Plan 2's gate hooks take a `ctx`. Task 5 makes retention require a box report for resident records. Task 7 opens rootfs admission only on a clean startup sweep; after a failed one it stays closed until the agent restarts (controller ruling: no retry, `instancectl` stays at `client.go`), inherited by W's gates. Group R's hold outcomes never answer `SwapDown` except for a failed release, tested through the real scheduler, and release admission refuses beside an unfinished generation operation. The gates use pinned per-group copy sets and a declared-name inventory (`plan3_groups_test.go`) in place of the grep, and the later `instancectl` checks pass on an empty diff.
  - Every file:line refreshed against main a912a342, spec rev 5; the RFS-3 file cells set to bare paths in the deck and here (texts unchanged); each task's header says whether it gets a cross-model review. `Service.rootfsRefusal` is now `rootfsStartRefusal`, because Plan 2's `rootfsRefusal` is a type in the same package.
