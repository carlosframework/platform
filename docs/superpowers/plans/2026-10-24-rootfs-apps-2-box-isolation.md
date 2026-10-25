# Rootfs Apps, Plan 2 of 6: Box Isolation Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A box stages a rootfs release's squashfs image, proves from inside an image that the nested isolation still holds, and starts a rootfs row's `web` process from a root-resolved command inside its own image, refusing everywhere the spec says it must (flat, unready, shared, claim-armed, another account's fleet).

**Architecture:** Five new unit templates restate the nested namespace block for an image root (`RootImage=`), and share that restated block byte for byte with a rootfs probe, so what the probe proves is what a tenant gets. The root instance-control service validates the image against the registry row and the root-written staged manifest, resolves the process command from that manifest, and lays it out beside the image under its own `/run/carlos-control/exe/<key>/rootfs/<role>/` so the trampoline execs only what root resolved (C4). The staged image sits at `release.VersionPath` like a binary, so every pin, sweep, live link and identity check already covers it (C2 with no new tree). The agent's `Start` dispatches on `Route.Runtime`, composes `CARLOS_SOCKET` and `CARLOS_DB` as agent-owned variables, and refuses before it asks root unless `host.RootfsPlacementAllowed` and the rootfs probe say yes (C1).

**Tech Stack:** Go 1.26, systemd 257 on Debian 13 arm64 (kernel 6.12), squashfs via `RootImage=`, `golang.org/x/sys/unix`, the repo's test style (`testing`, no assertion library), fake `systemctl` runners as in `internal/instancectl/server_test.go`.

**Spec:** `docs/superpowers/specs/2026-10-24-rootfs-apps-design.md` rev 5, §5.1 (staging half), §5.3, §5.7 (box half), §5.9 (the box's own addresses; the egress allow itself is #328's), §5.11 (the JIT opt-in, R11), §7 C1 to C6 and C10, §8. The series map and shared contract: `docs/superpowers/plans/2026-10-24-rootfs-apps-0-index.md` (read its "Coordination with #328/#329" section). The nested isolation design this restates: `docs/superpowers/specs/2026-09-11-isolated-exec-design.md` (§13's rulings are not reopened by anything here).

## Pre-flight amendments (2026-10-25)

The pre-flight scan (`.superpowers/sdd/2026-10-24-rootfs-apps-2-box-isolation/preflight.md`, this plan against main 15a85ddf plus the index commit 51302418) proposed about 120 rulings. The controller adopted every one. Each is now written into the task it belongs to, so a task brief plus the common rules is enough; the row ids below say where each came from. Task numbers are unchanged. **Task 11 (the census) is new** and runs last. **Task 7a is no longer held**: the index's #328 agreement fixes who writes which slice property, so 7a is built in order after Task 7 [6.14, 7.17].

**Order:** 1, 2, 3, 4, 5, 6, 7, 7a, 8, 9, 10, 11; then the Luna pass on strings added during the build, then the final review.

**Every task**
- [3.2, 6.15] The local gate is targeted package tests: `-run` over the task's own tests and the neighbours its step names, under `nice -n 19`. Never `make test`, never a whole package without `-run`. CI runs the full suite.
- [3.4] A mutation check is reverted by hand edit and confirmed with `git diff`. Never `git checkout -- <file>`, never `git stash` (shared worktree).
- [3.3] A test the plan gives as a signature carries every assertion its comment names. A body that checks only `err == nil` is a review defect.
- [3.7, 6.16] Plan 1's build-strings ruling binds here. A human-readable string found during the build with no deck row gets one (RFS-2-C13 onward) in house voice, added by the implementer, and one Luna pass over every such row runs after Task 11, before the final review.
- [3.6, 4.6] The RFS-2 rows' file cells (here and in the copy deck) are now the one Go file holding each literal. C01, C02 and C07 appear in two places and name one. A task that writes a row adds its id to `rootfsCopyBuilt` (`approved_rootfs_copy_test.go:151`) in the same commit: Task 5 adds C07, C08, C10; Task 8 adds C01 to C06, C11, C12; Task 9 adds C09. The texts are unchanged, so no copy pass is needed for the file cells.
- [3.11, 7.6, 7.8] Plan 5 is withdrawn. Every reference to it, to `PUT /egress` and to an activator egress slot is replaced by the #328 agreement (next section) or struck.
- [3.9] Review Focus 2 and "Open items" lose their agent half: main 236753a7 caches `FileSHA256` by file identity, so `LiveIdentity` no longer re-hashes an unchanged image. Root's cache (Task 5) stays.
- [3.10] The drop-in constraint now names the per-start runtime drop-ins instance-control writes for gen, worker and jit units.
- [4.9, 6.6] Deviation 6 now relies on Plan 1's ship-time normalisation instead of asking images to keep their files readable.
- [table 5] Every stale file:line citation is replaced with its current location in place.
- [3.5] Not in this file: `common.md` names the wrong branch and preflight path. The controller fixes it before the first dispatch.

**Per task**
- Task 1: [1.1] `prefixFor(RoleWorker)` returns `""`, so `UnitName(RoleWorker, h)` is `""`, never the run unit. The `instanceexec` usage and role edits move to Task 6, where `--rootfs` exists. [5.6]
- Task 2: [2.1] the nil guard in `TestUpsertNeverChangesRuntime`; [2.2] a re-tenanted host takes the incoming runtime; [2.3] `runtime` joins `snapshotWhenSetCols`; [2.4, 5.8] the migration goes after `import_gate` (:611); [3.3] `TestMigrateAddsRuntimeToAnOldRegistry` has a body; [7.1] the column count note.
- Task 3: [1.7, 2.5] retained-copy recovery (`staged.go:155`) and the proof gate (`proofgate.go:326`) learn the rootfs artifact key, each with a test that fails today; `signedhead.go:23` stays binary-only and the grep excludes it. [1.6] For a rootfs manifest, a failed staged-manifest write fails the stage. [2.6] The retained-copy case and its mutation now work. [2.7] Mutation 1 accepts either key in its expected text. [2.8] The sweep test is a pin and the report says so. [4.8] The frozen old stage pick is Plan 1's (done). [4.10] `rootfsArtifactKeyFor` (manifest key) is commented apart from Plan 1's `IsRootfsArtifactKey` (bucket key). [5.7, 5.21]
- Task 4: [1.3, 2.9] the binary probe's `box-addrs` bind, the `opt-own-build` listing and `TestOnlyTheProbesBindTheBoxAddressList` move to Task 7a. [1.1] Every rootfs `ExecStopPost=` passes `--rootfs`. [1.9] The `systemd-analyze verify` result goes in the task report (DOCS-T1 is Debian 13, so it runs locally); Task 10 copies it into the checklist. [2.10] The table cites `ipc-private`.
- Task 5: [1.1] binary verbs answer 400 to `role=worker` (`TestBinaryVerbsRefuseTheWorkerRole`); [1.2] `genUnitOfExeKey` names the rootfs gen unit for a rootfs exe dir; [1.8] the client verbs wrap `ErrStagedImage` on 403; [2.11, 6.11, 7.13] no per-start daemon-reload: one `show` view, reload only when it does not apply or the jit drop-in changed or a reload is owed, and the `tierSet` skip; [2.12] `fakeCtl` picks the longest matching key; [2.13] the jit test makes one start before the start under test; [2.14] only paths under `/run/systemd/mount-rootfs/` map to RFS-2-C10; [7.3, 7.4, 7.5, 7.12] the #328 interfaces; [5.1 to 5.5, 5.9, 5.10].
- Task 6: [2.15, 4.4, 6.1] candidates are never cleaned and the kernel resolves them (Plan 1's path rule), and the lexical `..` case flips to an error; [2.16, 6.3] `pathSet` tells PATH unset from `PATH=""`; [6.5] `chdir(WorkingDir)` first; [2.17] one test runs the real ownership check; [1.1] `instance-exec` and `instance-exit` take `worker` only with `--rootfs`; [4.5] the box keeps refusing a missing `WorkingDir`.
- Task 7: [1.4] Task 7 owns `mdwe` in both probes and `realMmapWX`, and owns `BoxAddrsPath`, `ProbeBoxAddrsName`, `probeBoxAddrs`, `writeProbeBoxAddrs` and the `box-addr` check in the rootfs probe only; [1.10] both probe-image constants; [2.18] the Files list; [2.19] `selfCgroupFile`; [2.20] the sibling match is by path component; [4.3] `BuildProbeImage` never calls `Normalise`.
- Task 7a: [6.14, 7.17] not held; [1.3, 1.4] the binary probe's bind, `opt-own-build` and `box-addr` arrive here, with the deny; [2.21] two `set-property` calls; [2.22] `box-addr-deny` asserted alone; [2.23, 5.13] the inline `&Server{}` fixture; [2.24] the deny loop counts ticks, not wall time; [7.7, 7.8, 7.9, 7.10] #328; [5.11, 5.12].
- Task 8: [1.5] Task 8 declares `ExecBackend.RootfsOK` and `RootfsPlacement`; [2.25] the fleet-owner cache test is reordered so it can pass; [2.26] `t.Parallel()`; [2.27] the overlap fact is `swapArming`'s result (`swapOn`); [5.14]; the open check (below).
- Task 9: [2.28] every gate runs before `LiveIdentity`; [2.29, 5.17] the current `prepareKeyedAt` signature and its step timing; [7.6] the egress slot is struck; [7.11] the tier is the base #328 sizes wrap; [5.15, 5.16, 5.18 to 5.20].
- Task 10: [3.8] the implementer writes the program, its test and the checklist only; [6.6 to 6.10] the Plan 1 carry-forwards (unsquashfs comparison, kernel mount, 4 KiB padding, a 01777 OCI root forced to 0755, ship-time normalisation seen on the box); [2.30] 7a is built, so its box steps run; [7.8] step 5.5 demonstrates #328's box-address drop.
- Task 11 (new): [3.1, 7.14] the census, by AGENTS.md's #369 procedure.

**Rows with nothing to change** (the scan found the two sides agree): 1.11, 1.12, 1.13, 4.1, 4.2, 4.7, 6.2, 6.4, 6.12, 6.17, 6.18, 7.15; 6.13 is handled by 7.11; 7.2 and 7.16 are in the next section's mechanical overlaps.

**Found while applying the rulings** (no preflight row; each follows from one):
- Task 5: `fakeCtl` returned `""` as the output of any scripted failure, so `TestRootfsStartMapsAMissingMountPointToItsPath` could never see systemd's text. It now returns the longest-matching scripted output with the error (with 2.12).
- Task 5: a worker's drop-in and a jit drop-in are rewritten only when their bytes change. Rewriting identical bytes on a reused, loaded unit makes systemd report `NeedDaemonReload=yes` and would bring back the per-start reload (with 2.11).
- Task 4 and Task 6: every rootfs `ExecStopPost=` passes `--rootfs`, because `instance-exit` takes `worker` only with it (with 1.1).
- Task 9: `rootfsGates` also checks that the control channel can name images (`rootfsControl()`), so a `Control` without the rootfs verbs is refused before `LiveIdentity` too (with 2.28). `keyLayer` from `prepareKeyedAt` goes on the handle, as `spawnUnitFrom` keeps it (with 2.29).

**The open check, resolved: what the release store answers for a missing key.** Every `release.Store` answers a missing key with an `os.ErrNotExist`-wrapped error (the interface contract, `internal/release/store.go:39`): `S3Store.Get` on `NoSuchKey`/`NotFound`/`404` (`store.go:907-912`, `s3NotFound` :874), `DirStore.Get` (:450), and the fleet door's client on a 404 (`internal/fleetapi/fleetapi.go:150`). The fleet door answers a key outside the box's scope with the same 404 as a missing one (`internal/edge/storedoor.go:155-163`, "byte-identical"), so on a door-backed fleet box another account's record and an absent one both read as `os.ErrNotExist`. An S3 `AccessDenied` (403, for example a grandfathered fleet box whose IAM user lacks `s3:ListBucket`) is not `os.ErrNotExist` and comes back as a plain error. Task 8 now reads `body, _, err := store.Get(ctx, key)` (three results), treats only `os.ErrNotExist` as "not the owner" (cached 30 s), returns every other error uncached (RFS-2-C04 with the error), and tests both.

## Coordination with #328/#329 (replaces Plan 5)

Agreed on amadan #328 and recorded in the index (51302418). #328 is branch `instance-egress-sizes-328-329`: documents only at 87a580be, spec rev 9 approved, plans rejected at Astra R8 with R9 pending. It will almost certainly merge after this plan.

- **Plan 5 is withdrawn.** #328's signed operator policy object (`control/app-policy/<sqid>/<app>.json`) is the only egress mechanism. There is no build declaration and no `PUT /egress`. RFS-1-C15 (no `capabilities` on a rootfs release) stays.
- **Who writes what.** Plan 2 writes only `IPAddressDeny=` (the box's own addresses, #367) and only on `carlos-instances.slice` (Task 7a). #328 writes only `IPAddressAllow=`, only on per-host slices `carlos-instances-<iid>.slice` (`SliceName(host)`), and drops every allow that is a box address on each Assert and on its 30 s sweep (#328 P2 T2's `isLocal` drop). The two properties are separate runtime drop-ins on different units, so neither clobbers the other, and C6 holds because no allow can contain a box address. The resolver allow stays where it is.
- **Slices.** Every rootfs unit sits in its instance's per-host slice: the run and cmd templates carry `Slice=carlos-instances-%i.slice`; the gen and worker templates carry none and get exactly one `Slice=<SliceName(host)>` line from their drop-in; the rootfs probe sits in `carlos-instances.slice`.
- **Rootfs rows are ordinary nested exec instance rows**: `Kind == "instance"`, no `Backing` override. #328's `boxWhollyNested` counts them and must not key on `Runtime == ""` (preflight 7.15: #328 P2 T5 uses `ActivatorManaged` and `Classify`, so it already agrees).
- **`host.OwnBoxAllowed` stays exported** for Plan 4's console and for the R8 follow-up owner door (fleet owners granting for their own apps, pending Paul). #328 v1 is operator-only and does not call it.
- **Sizes.** Until #329 plan 3 lands, a rootfs row's tier is `cgroup.TierChildren` (R9). After, a rootfs build's build tier is `large`, which equals `TierChildren`.

**Three gaps, left as interfaces #328 calls.** Plan 2 does not build #328's side of any of them.
1. **The egress check in the rootfs start functions.** `startRootfs` and `startRootfsCmd` (Task 5) carry the marked slot `// #328: s.Egress.Assert(ctx, host) here` after the tier step and before `systemctl start`. #328 fills it and adds `TestEgressAssertedBeforeStart/rootfs-<role>`.
2. **The operator size over the rootfs default tier.** `ExecBackend.tier` and `GenTier` (Task 9) answer `rootfsTier` for a rootfs row in the base position, before `TierOf`. #328 P3 T3 wraps the base as `SizedLimit(rt, base)`, so an operator's size wins and rootfs is the default under it (`Size: "small"` gives 256 MiB, `Size: ""` gives 1 GiB). Whichever branch lands second writes the composition and that test.
3. **Live resize.** #328's `/size` knows only the binary `GenUnitName`. In v1 a size change on a rootfs row applies at the next start only: `RootfsGenDropIn`'s memory lines come from each start's `memory_max`, and a run start sets the slice tier by Task 5 step 6's rule. #328 pins that with a test; live resize of rootfs generations is a follow-up.

**Mechanical overlaps; the second to land merges them** (preflight 7.1 to 7.3, 7.9, 7.10, 7.14, 7.16). Registry columns (Task 2: 56 columns here; 59 with #328's `egress_allow`, `size`, `policy_expires_at`). `Server` fields, `Handler` and status `Probes` (Tasks 5, 7, 7a, 8). `RunWithRegistry` (Task 5: if #328 is in, `RunWithRegistryView(args, view, egress *EgressAsserter)` with a one-line wrapper; `Egress` is not a registry read and stays out of `RegistryView`). `parseRequest`'s `v.tier` (Task 5 routes rootfs `memory_max` through it, so #329's sizes reach rootfs verbs). `denyLoop` (Task 7a leaves the marked slot `// #328: s.Egress.Sweep(ctx) here (nil-safe)` on an address change; #328 adds the call). `RunProbe` fixtures (if Plan 2 lands first, #328's root-runner fixtures set `LocalAddrs`, write `_probe/box-addrs` and remove the slice's `IPAddressDeny` runtime drop-in in cleanup; #328 owns that). The census chain (the second re-seals over the other's moved units: `scanRoute`, `routeArgs`, `RunProbe`). Optionally #328's `TestInstanceFenceIsEgressaddrFenceDeny` extends to the five rootfs templates [7.16].

## Review dispositions (Astra R1)

Each finding was checked against the code at 64a002c8 before it was accepted. Findings 2, 4 and 8 to 14 belong to other plans.

| Finding | Disposition | What changed |
|---|---|---|
| 1 | accepted | `cmdUnit.Poll` reads `Control.CmdStatus`, whose handler polls `UnitName(RoleCmd, host)` (`internal/instancectl/cmd.go:129`); `StopAndSettle` stops `RoleCmd` through `Control.Stop` and waits on `instancectl.UnitName(role, rt.Host)` (`cmdunit.go:264-280`, `backend_exec.go:1656`). A rootfs command started by `CmdRootfs` is never looked at. Task 5 adds the rootfs branch of `handleCmd` and `handleCmdStatus` (`runtime=rootfs` on `GET /cmd/{host}`), the client verb `CmdStatusRootfs`, and a test through the real handler with the rootfs cmd unit running and the binary one not. Task 9 makes `cmdUnit.Poll`, `StopAndSettle` and `waitRoleCgroupEmpty` dispatch on `rt.Runtime` through `unitNameFor`, with a test. Names are in the Interfaces blocks and under "What later plans call". |
| 3 | accepted | The templates' `IPAddressDeny=` (`carlos-instance@.service:142`) names no address of the box's own; `localPrefixes` (`localaddrs.go:39`) is read only to refuse a resolver allow. Amadan #367 is this finding. New Task 7a: the control service renders every local prefix as `IPAddressDeny=` on `carlos-instances.slice` in its own `set-property` call, after the resolver allow's (two calls; amended 2026-10-25, preflight 2.21), before every probe run and within 10 s of an address change, for every nested unit, binary and rootfs; the probe gains `box-addr` (each interface address of the box answers EPERM from inside), in both probes; `rootfs_ready` depends on it. Allow beats deny in systemd's merged lists, so #328 drops every box address from its allows (P2 T2's `isLocal` drop; Plan 5 is withdrawn); Task 10 demonstrates the hazard by hand. |
| 5 | accepted | `startGen` sets the tier only on a cold slice (`gen.go:223`, now `!slicePopulated && !tierSet`); the plan's Task 5 step 6 said "a run start sets it", which for a rootfs generation start would overwrite the swap's raised parent (`swap.go:517`). Now only a gen-0 run start sets the tier; gen, worker and cmd starts leave a populated slice alone. Test `TestRootfsGenStartLeavesAPopulatedSliceAlone`. |
| 6 | accepted | The plan's own `/stop` and `/reset` shapes carry `runtime=rootfs` with no image, and its parser rule was "`runtime=rootfs` iff `image`". The rule now holds for the launch verbs only (`verbShape.rootfs`); the termination verbs take `runtime=rootfs` alone (`verbShape.rootfsStop`) and refuse image fields. `TestRootfsStopPicksTheRootfsUnit` covers `/reset`; `TestClientRootfsVerbsReachTheRealParser` drives every client verb through `Handler()`. |
| 7 | accepted | The argv branch of `resolveRootfsLaunch` selected no process, so `Env` and `WorkingDir` were empty and a relative `bin/rails` resolved from `/`. An explicit argv now inherits `web`'s `env` and `working_dir` (the manifest's `PATH` included) and keeps its argv; tested with a relative command and a custom image `PATH`. |
| copy RFS-2-C08 | accepted | Task 5's test asserted "is not a process the release declares"; it now asserts the table's "is not a process this release declares". |
| R11 (Paul, spec rev 5 §5.11, C10) | added | Task 5 reads `jit` from the root-staged manifest, writes a per-start `50-carlos-jit.conf` drop-in (`MemoryDenyWriteExecute=no`) for every rootfs role by unit name, checks the effective `MemoryDenyWriteExecute` after start and stops on mismatch (as the C5 `ControlGroup` check does). The shared block and both probes keep the line by default (`mdwe` probe check, Task 7). Three tests: jit units lack it and non-jit units have it; a mismatch stops the unit; the value comes only from the staged manifest. |

No new user-facing string: every text these fixes add is a 502 body, a probe check word or a log line (copy review covers human text only, as the string table's note says).

**Cross-plan changes** (for the orchestrator to propagate):

- **Plan 3 (Tasks 10, 12):** polling and stopping a rootfs command goes through `RootfsControl.CmdStatusRootfs(ctx, host, invocation)` and `StopRootfs(ctx, host, RoleCmd, 0, "")`; `cmdUnit` does this itself from `rt.Runtime`, so Plan 3 builds `&cmdUnit{b, rt, inv, out, errs}` for a rootfs row exactly as for a binary one and its fakes script `CmdStatusRootfs`, never `CmdStatus`, for a rootfs row. `waitRoleCgroupEmpty(ctx, rt, role)` is runtime-aware (through `unitNameFor`). An explicit argv (`carlos run`) inherits `web`'s `env` and `working_dir` from the manifest (finding 7); Plan 3's `rootfsCmdVars` stays the tenant half. A release's `jit` is applied by root on `/cmd` too; Plan 3 adds nothing for it.
- **#328 (replaces the withdrawn Plan 5; see "Coordination with #328/#329"):** the box-address deny is Plan 2 Task 7a: `(*Server).denyLocalAddrs(ctx) error` sets only `IPAddressDeny=` on `carlos-instances.slice` (never `IPAddressAllow=`, which `allowResolvers` and #328 own) to the `localPrefixes` set, the same set #328's `EgressAsserter.LocalAddrs` reads, before the first nested start, refreshed on the probe's cadence (and within 10 s of a change), keeping the last deny when the addresses cannot be read; both probes check it (`box-addr`). #328's drop of box addresses from every allow stays mandatory: an allow on `carlos-instances-<iid>.slice` is merged with the parent's deny and wins. #328's dev check can run the probe's `box-addr` line (or Task 10's `/facts?try=` form) under a policy that contains a box address and show the address still refused. Confirmed for #328: `RootfsGenDropIn(host, n, tier)` and `WorkerDropIn(host, name, tier)` each carry exactly one `Slice=<SliceName(host)>` line and their start paths check the unit's `Slice` before `start` (Task 5 step 5); `carlos-instance-rootfs@` and `-rootfs-cmd@` carry `Slice=carlos-instances-%i.slice`, `-rootfs-gen@` and `-rootfs-worker@` carry no `Slice=`, the rootfs probe carries `Slice=carlos-instances.slice` (Task 4's table).
- **Plan 6 (Tasks 10, 16):** `RoleTTY` gets the `RoleCmd` rule including `web`'s `env` and `working_dir` for an explicit argv; the jit drop-in is written by unit name (`writeJITDropIn(unit, jit)`), so the tty templates get it with no new code; a tty status poll follows `CmdStatusRootfs`'s `runtime=rootfs` shape.
- **Index, "Environment the processes get":** add "an explicit argv (`carlos run`, `carlos run -it`) inherits `web`'s `env` and `working_dir`". **Index, "Box facts":** `rootfs_ready` also requires the probe's `box-addr` and `mdwe` lines, which are in the binary probe too.
- **Plan 1:** `Manifest.JIT` is read here as `m.JIT` (R11); nothing else.

## Review dispositions (Astra R2)

Findings from `CODEX-FINDINGS-ROOTFS-PLANS-R2.md` that touch this plan, each checked against the plan and the code first. Findings 2, 3 and 5 belong to other plans.

| Finding | Disposition | What changed |
|---|---|---|
| 1 | accepted | Checked: step 5 reloaded only when `writeJITDropIn` changed a file, and every cleanup path (stop, sweep, `cleanCmdExe`, the mismatch path) deletes the jit drop-in without a reload; the run, worker, cmd and tty unit names are reused (only generation names are not, `gen.go:338-340`), so a non-jit start after a jit one could start on systemd's cached `MemoryDenyWriteExecute=no` and be killed by the post-start check. Fixed "before reuse", not "after removal", so stop paths stay reload-free: removals bump `jitRemovals`, a start reloads when its drop-in changed or `jitReloadOwed()`, the owed state clears only on a reload that succeeded, and a restarted service owes one. Task 5; tests `TestRootfsNonJITStartAfterJITCleanupReloads` (JIT start, cleanup, non-JIT start with the unit kept loaded, modelled by `loadedJIT`) and `TestRootfsJITReloadStaysOwedUntilItSucceeds`; mutation check 9. Plan 6's tty start inherits it. |
| 4 | superseded (2026-10-25, preflight 7.6) | Plan 5 is withdrawn and #328 has no activator hook: root asserts egress itself. The activator slot is struck from Task 9. Its replacement is the marked slot in root's own rootfs start functions (Task 5, `// #328: s.Egress.Assert(ctx, host) here`), which #328 fills. |
| 6 | accepted (Plan 2 half) | Checked: `adoptHost` (`adopt.go:1394`) is where the row meets the manifest; staging picked the artifact by the manifest's kind alone, so a binary row whose channel moved to a rootfs release would stage the image and point it live. Task 3: `stageCheck.runtime`, `runtimeMatches` in `stageFrom` before any download, and a re-check in `adoptHost` for the retained-copy path. Tests `TestStageFromRefusesAReleaseOfTheOtherRuntime`, `TestAdoptPassRefusesARootfsReleaseForABinaryRow`, `TestAdoptPassStagesARootfsReleaseForARootfsRow`. Plan 1 already froze the old pick (`legacyStagePick64a002c8`, `TestTheOldStageRuleFindsNoBuildInARootfsManifest`, `rootfs_test.go:277`), so Task 3 adds nothing there (preflight 4.8). |

No new user-facing string: the reload failure is a 502 body and the runtime refusal an adopt-pass log line.

## Contract deviations

Each is decided here, once, and should be copied into the index's "Where the code differs from the spec" list.

1. **`registry.Route.Runtime` and its column land in this plan, not Plan 3.** The index gives Plan 3 "`Record.Runtime` and the route column", but this plan's start path (`ExecBackend.Start` dispatches on `rt.Runtime`), the control service's row check (a rootfs launch only for a rootfs row, C4) and `host.RootfsPlacementAllowed(f, rt)` all read it. So Task 2 adds the field, the `runtime TEXT NOT NULL DEFAULT ''` migration, `registry.RuntimeRootfsV1`, `registry.ValidRuntime`, and the column's one rule: a row's runtime is fixed when the row is inserted, and `Upsert` never changes it (index decision 1). There is no `SetRuntime`, now or in Plan 3. Plan 3 keeps `provision.Record.Runtime`, the reconciler's materialization in the same transaction as `hibernate`, and the predicates over the column (`Route.Rootfs`, `ActivatorOwned`, `Resident`, `ResidentInstances` and its remote dispatch, `SetHibernate`'s refusal, the replication arm). Until Plan 3, the only writer is a test or `carlos add`-style Upsert.

2. **How a fleet box learns its fleet's owning account.** It cannot today. `CARLOS_FLEET` gives the fleet name (`internal/host/fleetidentity.go:54`); the `fleets` table with its `Account` column lives in the platform registry (`internal/registry/fleets.go:29`), which a fleet box never reads; the store door scopes a fleet box's reads to `apps/<owner sqid>/**` and `accounts/<owner sqid>/**` server-side (`internal/edge/storedoor.go:440`) without telling the box who the owner is. The fact must be delivered. This plan fixes the key and the reader; **Plan 4 (console) must write it** (Plan 4 Task 5a, index decision 2): `release.FleetOwnerKey(acct, fleet) = "accounts/<acct>/fleets/<fleet>.json"`, body `release.FleetOwner{Fleet, Account, CreatedAt}`, written at `carlos fleets create`, deleted at fleet removal, backfilled once for existing fleets, and given a `hostops` mutation-classifier family (AGENTS.md rule). The key sits under the owning account's prefix, which a fleet box can read only when that account is its owner (the door) and can never write (`aclWrite` grants `fleets/<fleet>/**` only). The box reads `FleetOwnerKey(release.RouteAccount(rt), CARLOS_FLEET)`: present and matching is proof; absent, unreadable or mismatched refuses. Until Plan 4 ships the writer, every fleet box refuses rootfs placement with RFS-2-C04, which is the fail-closed direction.

3. **The staged image lives at `release.VersionPath(optDir, acct, ver, app)`, mode 0644.** The index names the bucket artifact file `rootfs.squashfs`; on the box the image takes the slot the binary takes today, so `LivePins`, `sweepStagedVersions`, `BoxPins`, `LiveLink`, `ResolveLive`, `BuildIdentity` and `validateStagedExe`'s path rule all cover it with no new code path. Not a deviation from the index, a decision the index left open; recorded so Plan 3 and Plan 4 key on it.

4. **Additions for Plan 1 (index "Image" section), now in Plan 1.** The rootfs unit binds `/etc/resolv.conf` (a file bind needs its target in the read-only image) and mounts a tmpfs on `/tmp`. `carlos ship` ensures `/etc` and an empty `/etc/resolv.conf` (Plan 1 deviation 8, `rootfsimage.MountFiles`); `/var/tmp` is not required (this plan does not use `PrivateTmp=`). `carlos ship` fills a process's `working_dir` and its whole `env`, `PATH` included, from the OCI config (Plan 1 deviation 2, `rootfsimage.ApplyImageConfig`): this plan resolves a bare command name against the manifest's `PATH` or a fixed default (C4 forbids the tenant's), so a Ruby image whose `bundle` lives in `/usr/local/bundle/bin` gets that `PATH` in the manifest. The fixed default, `instanceexec.DefaultImagePath`, is pinned equal to `rootfsimage.DefaultPath` (Task 6), so ship and box resolve a command the same way.

5. **The squashfs writer's name (index decision 7).** Plan 1 exports `rootfsimage.NewTree(spool string) *Tree`, `(*Tree).ApplyLayer(r io.Reader) error`, `rootfsimage.AddMountPoints(t *Tree) error` and `rootfsimage.WriteSquashfs(t *Tree, out *os.File) (Stats, error)`. The probe image builder (Task 7) uses exactly those: it writes its dozen entries as one in-memory tar layer, applies it to a tree spooled under a temporary directory beside `dst`, adds the mount points, and writes the squashfs to a temporary file it renames onto `dst`.

6. **The uid a rootfs process runs as (index decision 10).** Every rootfs template carries `User=carlos`, as the binary templates do: the box's own unprivileged service uid. It is not root, not the image's `USER` (Plan 1 drops `USER` with the rest of the OCI config's run fields) and not in the image's `/etc/passwd`. That works because Plan 1 normalises every image at ship (amended 2026-10-25, preflight 4.9, 6.6): every entry is owned 0:0, others can read every file and traverse every directory (o+r, and o+x on directories and on any file with an x bit), setuid and setgid bits are cleared, and the root is 0755. Nothing is narrowed, and the image is read-only and mounted only in its own instance's namespace. Plan 1's `--check` stands in with 65534 on the same normalised tree. Task 10 shows the normalisation on the box.

7. **`rootfs_ready` is every box-local rule, not just the probe (index decisions 3 and 4).** `RootfsPlacementAllowed` is split in two exported halves: `host.RootfsBoxReady(f RootfsBoxFacts) error` (claim control not armed; nested-ready; the rootfs probe passed on this boot; the overlap scheduler configured, `CARLOS_SWAP=overlap` with generations on, Plan 3 D2) and `host.OwnBoxAllowed(f RootfsBoxFacts, rt registry.Route) error` (single-tenant, or a fleet box whose fleet's owner record names the row's account; it holds for binary and rootfs rows alike and stays exported for Plan 4 and the R8 follow-up owner door, pending Paul; #328 v1 is operator-only and does not call it). `RootfsPlacementAllowed` is nil for a non-rootfs row, else `RootfsBoxReady` then `OwnBoxAllowed`. The status snapshot's `rootfs_ready` is `RootfsBoxReady(facts) == nil`, and `rootfs_blocked` names its first failing rule, so the console (Plan 4) places a rootfs row only where the box-local half holds and checks the ownership half itself from the same fleet row the owner record is written from.

8. **`/dev/pts` is hidden in the rootfs block from the start (index decision 5).** `PrivateDevices=yes` gives the namespace the host's `/dev/pts` and `/dev/ptmx`; Plan 6 makes that matter (an interactive session's terminal) and adds `TemporaryFileSystem=/dev/pts:ro` to the binary block. The rootfs block carries the same line now, after `TemporaryFileSystem=/dev/mqueue:ro`, so Plan 6 never edits a security block it did not review, and the rootfs probe proves it with the check `pts-private` (`/dev/pts` lists nothing and opening `/dev/ptmx` fails). The check's helper lives in `probeEnv`, where Plan 6's binary probe reuses it.

9. **Rootfs rows default to the 1 GiB tier (Paul's ruling R9).** `ExecBackend.GenTier` and `tier` answer `cgroup.TierChildren` (1 GiB) for a row whose `Runtime` is `RuntimeRootfsV1`. A rootfs manifest declares no capability at all (Plan 1 deviation 3, RFS-1-C15), so nothing in the build overrides it. Task 9 owns this; Plan 1's `--check` and Plan 4's docs use the same figure. An operator size from #329 wraps it as the base (`SizedLimit(rt, base)`, gap 2 of "Coordination with #328/#329"); once #329 plan 3 lands, `large` equals `TierChildren`.

## Global Constraints

- `go build ./...`, `go vet ./...`, `gofmt -l .` clean before every commit. The local gate is targeted package tests: only touched packages, always with `-run` over the task's tests and the neighbours its step names, under `nice -n 19`. Never `make test`, never a whole package without `-run`; CI runs the full suite (Paul's standing rule). Leave `GOCACHE` at its default; use `GOFLAGS=-mod=mod GOPROXY=off`.
- Mutation checks are reverted by hand edit and confirmed with `git diff`; never `git checkout -- <file>` or `git stash` (shared worktree). A mutation that does not make its named test fail is reported, not skipped.
- Strings found during the build: a human-readable string with no deck row gets one (RFS-2-C13 onward, house voice) from the implementer; one Luna pass over every such row runs after Task 11, before the final review (Plan 1's ruling). Diagnostics, 502 bodies, log lines and probe check words are not copy.
- CI cross-compiles darwin, windows and linux-arm64: every Linux-only syscall or `/proc` reader goes in a `_linux.go` file with `//go:build linux` and a `!linux` stub returning `errors.ErrUnsupported`.
- New `internal/host` tests call `t.Parallel()` unless they set env, cwd, umask, log output or package vars.
- Spec rulings (§2.1): own boxes only (R1), the box never builds (R2), language-neutral (R6). Correctness rules C1 to C5 each have a test in this plan that fails when the property breaks.
- Isolated-exec §13 rulings stand: no polkit, the control service authenticates the edge's `MainPID`, no `reset-failed` inside `/start`, termination is unit state plus an empty cgroup, exit records are advisory, nothing in an instance directory is an instruction.
- The index's names, exactly: `Kind == "rootfs"`, artifact key `"rootfs-linux-arm64"`, `release.ProcessWeb`, `ProcessRelease`, `ProcessConsole`, `release.ValidWorkerName`, `Manifest.Processes map[string]Process`, `Process{Command, Env, WorkingDir, TimeoutSec}`, `instancectl.RoleWorker`, `WorkerInstance`, `ParseWorkerInstance`, `host.RootfsPlacementAllowed(f RootfsBoxFacts, rt registry.Route) error` with its two halves `host.RootfsBoxReady(f RootfsBoxFacts) error` and `host.OwnBoxAllowed(f RootfsBoxFacts, rt registry.Route) error` (deviation 7), `rootfs_ready`, `CARLOS_DEPLOYMENT_SINGLE_TENANT`, templates `carlos-instance-rootfs@.service`, `carlos-instance-rootfs-gen@.service`, `carlos-instance-rootfs-worker@.service`, `carlos-instance-rootfs-cmd@.service`, `carlos-instance-rootfs-probe.service`.
- Health bound for a rootfs `web`: 120 s (`rootfsHealthTimeout`, Task 9, initialised from Plan 1's `release.RootfsHealthTimeout`). Memory tier for a rootfs row: `cgroup.TierChildren`, 1 GiB (R9, deviation 9). `MemoryDenyWriteExecute=yes` stays in the shared block and in both probes; only a release whose root-staged manifest says `"jit": true` runs without it, through a per-start drop-in root writes and checks (R11, spec §5.11, C10; Task 5).
- The box's own addresses are denied for every nested unit, binary and rootfs: `IPAddressDeny=` on `carlos-instances.slice` from `localPrefixes`, in place before the first start and before `rootfs_ready` (Task 7a, spec §5.9, C6, amadan #367). Systemd merges a unit's lists with its slices' and an allow wins, so nothing in this plan renders an allow at all except the resolver allow (which refuses local addresses), and #328's allows drop every box address.
- Copy: every human-readable string this plan introduces is in the string table at the end (IDs `RFS-2-C01` onward); no em dashes; neutral names only (`shop`, `shop.example.com`, `blog.example.com`); nothing is written into a file until the copy deck `2026-10-24-rootfs-apps-copy.md` has Paul's review (Plan 1 Task 1's gate; the deck was approved by delegation on 2026-10-24 (Paul asked for a Luna copy pass instead of a string-by-string review; see the deck header), so the gate's approval step is satisfied). Each row's file cell names the one Go file that holds its literal; the task that writes it adds the id to `rootfsCopyBuilt` (`approved_rootfs_copy_test.go:151`) in the same commit, so `TestRootfsBuiltCopyIsApproved` and `TestRootfsBuiltCopyIsApplied` cover it.
- Unit files are the source of truth in `internal/host/units/`, embedded by `bootstrap.go:36`'s glob; nothing is applied by drop-in except the per-start runtime drop-ins instance-control writes: the generation drop-in (`internal/instancectl/gen.go:41`) and this plan's rootfs gen, worker and jit drop-ins (Task 5).
- Production-wired witnesses: refusal and launch tests go through `ExecBackend.Start`, the control service's HTTP handlers and the trampoline's `execLaunch`, never through a fixture that re-implements the rule.
- Commit after every task with the session's attribution trailer. Never push to `main`; land through amadan (AGENTS.md).

## Review Focus

Inputs the spec implies but no spec test names, most likely to bite first. Each has its test in the owning task.

1. **An image missing a mount point the unit needs** (`/etc/resolv.conf`, `/opt/carlos`, `/data`): systemd fails at namespace setup with `Failed to set up mount namespacing` and the unit never runs. A person expects `carlos logs` to say which path the image lacks, not a systemd code. Task 5's `startRootfs` maps that `systemctl start` failure to RFS-2-C10 naming the path (`rootfsMountFailure`), tested with a fake systemctl.
2. **A 1 GiB image hashed on every start** (root's validation hashes the staged file; the agent's `LiveIdentity` already caches `FileSHA256` by file identity since main 236753a7). A person expects a wake to take seconds, not tens of seconds. Task 5 caches root's digest by `(dev, ino, size, mtime)`; the test proves a second validation of an unchanged file reads no bytes and a touched file is re-hashed.
3. **A resolver change on the box** (`/run/systemd/resolve/resolv.conf` rewritten): a running rootfs instance keeps root's copy until its next start, as the binary templates keep their bind. A person expects the next start, not a reboot, to pick it up. Task 5's `ensureRootfsExe` rewrites the copy on every start; the test changes the source and asserts the copy follows.
4. **A worker name that looks like a generation or a host directory**: `<iid>:<name>` and `<iid>@<name>` share separators with `GenInstance` and `GenKey`. A person expects `sweepGenLeftovers` never to remove a worker's exe directory and `ParseGenKey` never to read a worker key. Task 1 pins the two domains disjoint (a worker name starts with a letter, a generation is canonical digits); Task 5's sweep test plants both kinds and asserts each is removed only by its own rule.
5. **glibc's `getaddrinfo` under `RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX`**: glibc opens an `AF_NETLINK` socket to enumerate interfaces and must tolerate `EAFNOSUPPORT`. The binary templates never met it (Go's resolver does not use netlink); a Rails image will. Task 10's dev-box witness resolves a public name from inside the image and records the answer; if it fails, the rootfs block gains `AF_NETLINK` with a probe line proving it opens nothing else, as its own small follow-up.

---

## File Structure

| File | Responsibility |
|---|---|
| `internal/instancectl/names.go` (modify) | `RoleWorker`, the four rootfs unit prefixes, `WorkerInstance`/`ParseWorkerInstance`, worker keys, log socket, launch and exit record names, `LaunchSchemaRootfs`, `RootfsLaunch`, `StagedImage`, exe layout names |
| `internal/instancectl/names_test.go` (modify) | tests for the above, disjointness with generations |
| `internal/registry/registry.go` (modify) | `Route.Runtime`, `RuntimeRootfsV1`, `ValidRuntime`, the column in six places, `snapshotWhenSetCols` |
| `internal/registry/registry_test.go` (modify) | round trip, preservation, re-tenanting, validity, migration |
| `internal/release/release.go`, `adopt.go`, `versions.go`, `staged.go`, `proofgate.go` (modify) | `rootfsArtifactKeyFor` (Plan 1's `RootfsArtifactKey` constant on linux-arm64), `BoxPlatform`, `Manifest.BoxArtifact`, `IsRootfs`, mode-aware `stageArtifactFrom`, the fatal rootfs sibling write, `RetainedStaged` and `manifestSHA` by `BoxArtifact`, `FleetOwnerKey`, `FleetOwner` |
| `internal/release/adopt_rootfs_test.go` (create) | C2, staging, retained-copy and proof-gate tests |
| `internal/host/versionsweep_test.go` (modify) | the rootfs sweep test |
| `internal/host/units/carlos-instance-rootfs@.service` and four siblings (create) | the rootfs templates and probe |
| `internal/host/units/carlos-instance-probe.service` (modify, Task 7a) | the `box-addrs` bind for the binary probe |
| `internal/instancectl/hardening.go` (modify) | `probeBoxAddrs`, `writeProbeBoxAddrs` (Task 7); `denyLocalAddrs`, `denyLoop` (Task 7a) |
| `internal/instanceexec/probe_hardening.go`, `probe_hardening_linux.go`, `probe_hardening_other.go` (modify, create) | `mdwe` and `realMmapWX` (Task 7, both probes); `box-addr` (Task 7 in the rootfs probe, Task 7a in both) |
| `internal/activator/cmdunit.go` (modify) | runtime-aware `cmdUnit.Poll` and `StopAndSettle` (Task 9) |
| `internal/host/units_rootfs_test.go` (create) | shared-block, restatement, bind-source allowlist and per-template pins |
| `internal/host/bootstrap.go` (modify) | tmpfiles line for the rootfs probe output; nothing enabled |
| `internal/instancectl/rootfs.go` (create) | `validateStagedImage`, `resolveRootfsLaunch`, `ensureRootfsExe`, `removeRootfsExe`, the digest cache, `startRootfs`, worker and rootfs-gen drop-ins, `/ready/rootfs` |
| `internal/instancectl/rootfs_test.go` (create) | control-service tests with a fake systemctl |
| `internal/instancectl/server.go`, `gen.go`, `cmd.go`, `client.go` (modify) | request parsing, dispatch, sweep coverage, `RegistryView`, client verbs |
| `internal/instancectl/probeimage.go` (create) | `BuildProbeImage` on Plan 1's `rootfsimage.NewTree`, `ApplyLayer`, `AddMountPoints`, `WriteSquashfs` |
| `internal/instanceexec/exec.go`, `exec_rootfs.go` (modify, create) | `--rootfs`, `execRootfsLaunch`, `ResolveRootfsCommand`, `MergeRootfsEnv` |
| `internal/instanceexec/exec_rootfs_test.go` (create) | trampoline refusals and the exec shape |
| `internal/instanceexec/probe_rootfs.go`, `probe_rootfs_linux.go`, `probe_rootfs_other.go`, `probe_rootfs_test.go` (create) | the rootfs probe |
| `internal/instanceexec/probe.go`, `exec.go`, `exit.go` (modify) | `--rootfs` flags (probe, exec, exit), `RoleWorker` only with `--rootfs` (Task 6) |
| `internal/hostenv/hostenv.go` (modify) | `CARLOS_DEPLOYMENT_SINGLE_TENANT` in `Optional` |
| `internal/host/rootfsplacement.go` (create) | `RootfsBoxFacts`, `RootfsBoxReady`, `OwnBoxAllowed`, `RootfsPlacementAllowed`, `fleetOwnerCheck`, `singleTenant` |
| `internal/host/rootfsplacement_test.go` (create) | the refusal table |
| `internal/status/snapshot.go` (modify) | `Probes.RootfsReady`, `RootfsBlocked`; `BoxMetrics.rootfs_ready`, `rootfs_blocked` |
| `internal/host/agent.go` (modify) | wiring: `RootfsOK`, `RootfsPlacement`, the status probe |
| `internal/activator/backend_exec.go` (modify, Task 8) | the `RootfsOK` and `RootfsPlacement` fields only (nil = no rootfs row starts; Task 9 reads them) |
| `internal/activator/control.go`, `backend_exec.go`, `rootfs.go`, `unitproc.go`, `prepare.go`, `cmdunit.go`, `genbackend.go` (modify, create; Task 9) | `RootfsControl`, `rootfsGates`, `startRootfs`, `rootfsVars`, `writeRootfsLaunchFor`, runtime-aware unit names, stops and tiers |
| `internal/activator/rootfs_test.go` (create) | the start path with a fake control |
| `cmd/rootfswitness/main.go`, `oci.go` (create) | the dev-box witness app and its OCI-layout helper |
| `docs/superpowers/plans/2026-10-24-rootfs-apps-2-verify.md` (create, Task 10) | the operator's dev-box checklist and results |
| `approved_rootfs_copy_test.go` (modify, Tasks 5, 8, 9) | RFS-2 ids added to `rootfsCopyBuilt` as each is written |
| `internal/provision/testdata/plan14-root-reads-rootfs-apps-2.tsv`, `testdata/plan14-root-reads-chain.tsv`, the `*_census_test.go` inventories, `docs/superpowers/notes/census-proposal-rootfs-apps-2.md` (create, modify; Task 11) | the census overlay, chain line, record-write entries and approval card |

---

## The rootfs namespace block, line by line (spec §5.3)

The binary templates' block runs from `# --- the namespace` to `# --- per-service resources` (`internal/host/units/carlos-instance@.service:71-167`). With `RootImage=` the root is the image, so some lines protect the image instead of the host, some would fail on a path the image lacks, and some hid host trees that are no longer there to hide. Every line is restated here; Task 4 writes the block from this table and Task 7's probe proves each replacement from inside.

| Binary block line | In an image root | Rootfs block | Property proven by |
|---|---|---|---|
| `ProtectSystem=strict` | makes the image root read-only (squashfs already is) and `/etc` of the image read-only; `/proc`, `/dev`, `/run` writable-implicit | keep | probe `root-read-only` (create at `/` and `/etc` answers EROFS) |
| `TemporaryFileSystem=/data:ro` | the image's `/data` mount point (ship adds it) gets an empty ro tmpfs; the bind below reveals one directory | keep | probe `data-tree` |
| `TemporaryFileSystem=/run/carlos:ro` | `/run` is a fresh tmpfs (`MountAPIVFS`), so this is created, never missing | keep | probe `run-tree` |
| `TemporaryFileSystem=/var/cache:ro`, `/var/lib:ro` | hid HOST trees other carlos-uid units write; the host's `/var` is not in an image root at all, and the image's own `/var/lib` is the app's (Debian's `/var/lib/gems`) | **drop** | probe `root-image` (the root is a squashfs on a loop device carrying the probe marker) and `mounts-allowlisted` (no mount in the namespace comes from the host's `/var`, `/opt/carlos/versions`, `/opt/carlos/live` or another instance's directory) |
| `TemporaryFileSystem=/opt/carlos:ro`, `BindReadOnlyPaths=/opt/carlos/carlos` | the image's `/opt/carlos` (ship adds it) becomes an empty tmpfs with the platform binary; nothing of the image's own `/opt/carlos` is visible either | keep | probe `opt-own-image` (lists exactly `carlos`, `launch.json`) |
| `InaccessiblePaths=/etc/carlos /run/carlos-control` | neither path exists in the image root; systemd fails a unit on a missing `InaccessiblePaths=` target, and `-` would make the line a silent no-op | **drop** | probe `etc-carlos` and `control-unreachable` (both answer ENOENT from inside) |
| `ProtectHome=yes` | hides the image's `/home`, `/root`, `/run/user`; systemd ignores a missing one | keep | unit-file pin only (the property is the image's, not the host's) |
| `PrivateTmp=yes` | would bind host directories under `/var/tmp/systemd-private-*` and need `/var/tmp` in the image | **replace** with `TemporaryFileSystem=/tmp:mode=1777,nosuid,nodev` (spec: a private tmpfs) | probe `tmp-private` (empty, writable, and the host's fixture `/tmp/carlos-probe` absent) |
| `PrivateDevices=yes` | private `/dev` on the image's mount point (ship adds it) | keep | probe `shm-private` and the mount allowlist |
| `TemporaryFileSystem=/dev/shm:mode=1777,nosuid,nodev` | under the private `/dev` | keep | probe `shm-private` |
| `PrivateIPC=yes`, `TemporaryFileSystem=/dev/mqueue:ro` | same | keep | probe `ipc-private` (it covers the mqueue property; there is no separate `mqueue-private` check) |
| (new, deviation 8; Plan 6 adds it to the binary block) | `PrivateDevices=yes` exposes the host's `/dev/pts` and `/dev/ptmx` | `TemporaryFileSystem=/dev/pts:ro`, after `/dev/mqueue:ro` | probe `pts-private` (`/dev/pts` empty, `open(/dev/ptmx)` fails) |
| `ProtectControlGroups=yes` | with a fresh API `/sys`, whether cgroup2 is mounted and read-only under it is not something the binary probe's check (a write to the edge's delegated `cgroup.procs`) can see from an image | **replace** with `ProtectControlGroups=strict` (systemd 257: a cgroup namespace with a private read-only `/sys/fs/cgroup` showing only the unit's own subtree) | probe `cgroup-strict` (`/proc/self/cgroup` is `0::/`, the mount carries `ro`, `access(W_OK)` on its own `cgroup.procs` answers EROFS, and the listing names no `carlos.slice` or `system.slice`); a systemd that ignores the value leaves the listing populated and fails the line |
| `ProtectProc=invisible`, `ProcSubset=pid`, `PrivatePIDs=yes` | apply to the fresh `/proc` | keep | probe `pid1` |
| `RestrictNamespaces=yes`, `NoNewPrivileges=yes`, `CapabilityBoundingSet=` | unchanged meaning | keep | unit-file pin; `NoNewPrivileges` also voids any set-id file in the image |
| `RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX` | unchanged | keep | unit-file pin; Review Focus 5 |
| `IPAddressDeny=...` (the full list) | a cgroup filter, unchanged; the box's own addresses are not in it (#367), so Task 7a adds them on `carlos-instances.slice`, which every nested unit's list is merged with | keep, byte-identical | probe `imds-*`, `loopback-*`, `private-v4/v6`, `box-addr` (Task 7 in the rootfs probe, Task 7a in the binary one, with the deny); Task 4 pins the line equal to the binary block's |
| `BindReadOnlyPaths=-/run/systemd/resolve/resolv.conf:/etc/resolv.conf` | the `-` skips a box without resolved and then the image's own (empty) `resolv.conf` would be used: no DNS | **replace**, outside the block (per instance), with `BindReadOnlyPaths=/run/carlos-control/exe/%I/rootfs/<role>/resolv.conf:/etc/resolv.conf`: root's copy of exactly the file the control service opened on the slice (`resolverFile()`, `internal/instancectl/hardening.go:226`) | probe `dns` and `resolver-ports` read `/etc/resolv.conf` from inside and compare with the allow |
| `ProtectKernelTunables/Modules/Logs=yes`, `ProtectClock=yes`, `ProtectHostname=yes`, `RemoveIPC=yes`, `LockPersonality=yes`, `RestrictRealtime=yes`, `SystemCallArchitectures=native` | unchanged | keep | unit-file pin |
| `MemoryDenyWriteExecute=yes` | unchanged in the block; a release whose root-staged manifest declares `jit` runs without it through a per-start drop-in root writes and checks (R11, Task 5) | keep | probe `mdwe` (an `mmap(PROT_WRITE|PROT_EXEC)` answers EPERM inside the probe, which never gets the drop-in; Task 7); the control service's post-start check of the effective property (C10) |
| (new) | the root itself | `RootImageOptions=ro,nosuid,nodev` and `MountAPIVFS=yes` in the block; `RootImage=/run/carlos-control/exe/%I/rootfs/<role>/image` outside it (per instance; a drop-in for the gen and worker templates) | probe `root-image`; the control service checks `systemctl show -p RootImage` after a drop-in applies (Task 5) |
| (new) | the root-resolved command | `BindReadOnlyPaths=/run/carlos-control/exe/%I/rootfs/<role>/launch.json:/opt/carlos/launch.json` outside the block | probe `launch-root-owned` (root-owned, read-only, parses, names `_probe`) |

Lines outside the block that stay as in the binary templates: `BindPaths=/data/instances/%I /run/carlos/instances/%I`, `ReadWritePaths=` the same, `WorkingDirectory=/data/instances/%I` (a process with no `working_dir` starts where a binary starts; the trampoline `chdir`s to the manifest's `working_dir` when there is one), `StandardOutput=file:/run/carlos/logs/...`, `Slice=carlos-instances-%i.slice`, `BindsTo=`, `Requires=`, `After=`, `Restart=no`, `KillMode=mixed`, `TimeoutStopSec=20`, `SuccessExitStatus=129 130 141 143`, `TasksMax=256`, `OOMScoreAdjust=500`, `OOMPolicy=kill`. The rootfs templates bind no `app` and no `live`: the image is the app.

---

### Task 1: Names, roles, the worker encoding and the launch schemas

**Files:**
- Modify: `internal/instancectl/names.go` (`prefixFor` `:89-100`, `ParseUnitName` `:223`)
- Modify: `internal/instancectl/names_test.go`

(Amended 2026-10-25, preflight 1.1: the `instanceexec` usage and role edits moved to Task 6, where `--rootfs` exists, because `worker` is accepted there only with it.)

**Interfaces:**
- Consumes: `provision.InstanceID`, `release.ValidWorkerName` (Plan 1), `Escape`, `Unescape`, `ParseGenInstance` (`names.go:127`).
- Produces:
  ```go
  const RoleWorker Role = "worker"                       // ParseRole accepts it

  const (
      UnitPrefixRootfs       = "carlos-instance-rootfs@"
      UnitPrefixRootfsGen    = "carlos-instance-rootfs-gen@"
      UnitPrefixRootfsWorker = "carlos-instance-rootfs-worker@"
      UnitPrefixRootfsCmd    = "carlos-instance-rootfs-cmd@"
      RootfsProbeUnit        = "carlos-instance-rootfs-probe.service"
  )
  // RootfsUnitName is the rootfs template instance for RoleRun or RoleCmd; "" for any other role.
  func RootfsUnitName(role Role, host string) string
  func RootfsGenUnitName(host string, n uint64) string
  func RootfsGenUnitNameOf(iid string, n uint64) string
  func ParseRootfsGenUnitName(unit string) (esc string, n uint64, ok bool)
  // WorkerInstance is the worker template's unescaped instance string, "<iid>:<name>" (%I).
  func WorkerInstance(iid, name string) string
  func ParseWorkerInstance(s string) (iid, name string, ok bool)
  func WorkerUnitName(host, name string) string
  func WorkerUnitNameOf(iid, name string) string
  func ParseWorkerUnitName(unit string) (esc, name string, ok bool)   // esc is the ESCAPED iid
  // WorkerKey keys a worker's exe directory and log socket: "<iid>@<name>".
  func WorkerKey(host, name string) string
  func WorkerKeyOf(iid, name string) string
  func ParseWorkerKey(key string) (iid, name string, ok bool)
  func WorkerLogSocket(host, name string) string                      // /run/carlos/logs/<WorkerKey>.worker.sock
  func WorkerLaunchFileName(name string) string                       // "launch.worker.<name>.json"
  func WorkerExitRecordName(name, invocation string) string           // "exit.worker.<name>.<inv>.json"
  func WorkerExitPrefix(name string) string                           // "exit.worker.<name>."
  // IsRootfsUnit reports whether unit is an instance of any rootfs template.
  func IsRootfsUnit(unit string) bool

  // LaunchSchemaRootfs is the tenant-side launch file of a rootfs launch: env only, no argv.
  const LaunchSchemaRootfs = 2
  type Launch struct {
      Schema  int      `json:"schema"`
      Host    string   `json:"host"`
      Argv    []string `json:"argv"`                // empty under LaunchSchemaRootfs
      Env     []string `json:"env"`
      Runtime string   `json:"runtime,omitempty"`   // registry.RuntimeRootfsV1 under LaunchSchemaRootfs
      Process string   `json:"process,omitempty"`   // the manifest process this launch is
  }

  // RootfsLaunch is the ROOT-resolved half (C4): written by the control service under its exe root, bound read-only at RootfsLaunchPath.
  const RootfsLaunchSchema = 1
  const RootfsLaunchPath = "/opt/carlos/launch.json"
  type RootfsLaunch struct {
      Schema     int               `json:"schema"`
      Host       string            `json:"host"`
      Process    string            `json:"process"`
      Argv       []string          `json:"argv"`
      Env        map[string]string `json:"env,omitempty"`
      WorkingDir string            `json:"working_dir,omitempty"`
      Version    string            `json:"version"`
      Digest     string            `json:"digest"`
      JIT        bool              `json:"jit,omitempty"`   // the manifest's jit (R11): root's record of why the unit lacks MemoryDenyWriteExecute
  }

  // StagedImage is what the agent names on a rootfs start: the staged image and the process to run from its manifest, or an operator argv for a cmd.
  type StagedImage struct {
      Path, Version, Digest string
      Process               string
      Argv                  []string
  }
  var ErrStagedImage = errors.New("instancectl: staged image refused")

  // The exe layout of one rootfs start: <ExeRoot>/<key>/rootfs/<role>/{image, launch.json, resolv.conf}.
  const (
      RootfsExeDirName = "rootfs"
      RootfsExeImage   = "image"
      RootfsExeLaunch  = "launch.json"
      RootfsExeResolv  = "resolv.conf"
  )
  func RootfsExeDir(root, key string, role Role) string
  const RootfsReadyPath = "/ready/rootfs"
  ```
  `ParseUnitName` (`names.go:223`) learns the four prefixes: rootfs@ and rootfs-gen@ answer `(RoleRun, escIid)`, worker answers `(RoleWorker, escIid)`, rootfs-cmd@ answers `(RoleCmd, esc)`. `prefixFor` stays binary-only, and `prefixFor(RoleWorker)` returns `""` instead of falling to its default arm (`UnitPrefixRun`), so `UnitName(RoleWorker, host)` is `""`: a worker has no binary unit, and every caller of `UnitName` that receives `""` refuses (preflight 1.1; Task 5's parser refuses `role=worker` on the binary verbs before any caller is reached).

- [ ] **Step 1: Write the failing tests**

Append to `internal/instancectl/names_test.go`:

```go
func TestWorkerInstanceRoundTripsAndNeverParsesAsAGeneration(t *testing.T) {
	iid := provision.InstanceID("shop.example.com")
	s := WorkerInstance(iid, "jobs")
	if s != "shop.example.com:jobs" {
		t.Fatalf("WorkerInstance = %q", s)
	}
	gotIID, name, ok := ParseWorkerInstance(s)
	if !ok || gotIID != iid || name != "jobs" {
		t.Fatalf("ParseWorkerInstance(%q) = %q %q %v", s, gotIID, name, ok)
	}
	// Review Focus 4: the two domains never meet. A worker name starts with
	// a letter (release.ValidWorkerName); a generation is canonical digits.
	if _, _, ok := ParseGenInstance(s); ok {
		t.Errorf("%q parses as a generation", s)
	}
	if _, _, ok := ParseWorkerInstance(GenInstance("shop.example.com", 7)); ok {
		t.Errorf("a generation parses as a worker")
	}
	for _, bad := range []string{"shop.example.com:", ":jobs", "shop.example.com:7", "shop.example.com:Jobs", "shop.example.com:a/b", "shop.example.com:" + strings.Repeat("a", 17), "..:jobs"} {
		if _, _, ok := ParseWorkerInstance(bad); ok {
			t.Errorf("ParseWorkerInstance(%q) accepted", bad)
		}
	}
}

func TestWorkerKeyIsNeverAGenerationKeyOrAHostDirectory(t *testing.T) {
	key := WorkerKey("shop.example.com", "jobs")
	if key != "shop.example.com@jobs" {
		t.Fatalf("WorkerKey = %q", key)
	}
	if _, _, ok := ParseGenKey(key); ok {
		t.Errorf("%q parses as a generation key", key)
	}
	if _, _, ok := ParseWorkerKey(GenKey("shop.example.com", 3)); ok {
		t.Errorf("a generation key parses as a worker key")
	}
	if _, _, ok := ParseWorkerKey("shop.example.com"); ok {
		t.Errorf("a host's own exe directory parses as a worker key")
	}
	iid, name, ok := ParseWorkerKey(key)
	if !ok || iid != "shop.example.com" || name != "jobs" {
		t.Errorf("ParseWorkerKey = %q %q %v", iid, name, ok)
	}
}

func TestRootfsUnitNamesAndParse(t *testing.T) {
	host := "shop.example.com"
	esc := Escape(provision.InstanceID(host))
	cases := map[string]struct {
		role Role
		esc  string
	}{
		RootfsUnitName(RoleRun, host):       {RoleRun, esc},
		RootfsUnitName(RoleCmd, host):       {RoleCmd, esc},
		RootfsGenUnitName(host, 4):          {RoleRun, esc},
		WorkerUnitName(host, "jobs"):        {RoleWorker, esc},
	}
	for unit, want := range cases {
		role, got, ok := ParseUnitName(unit)
		if !ok || role != want.role || got != want.esc {
			t.Errorf("ParseUnitName(%q) = %s %q %v, want %s %q", unit, role, got, ok, want.role, want.esc)
		}
		if !IsRootfsUnit(unit) {
			t.Errorf("IsRootfsUnit(%q) = false", unit)
		}
	}
	if RootfsUnitName(RoleRun, host) != "carlos-instance-rootfs@shop.example.com.service" {
		t.Errorf("rootfs run unit = %q", RootfsUnitName(RoleRun, host))
	}
	if WorkerUnitName(host, "jobs") != `carlos-instance-rootfs-worker@shop.example.com:jobs.service` {
		t.Errorf("worker unit = %q", WorkerUnitName(host, "jobs"))
	}
	if RootfsUnitName(RoleSeed, host) != "" || RootfsUnitName(RoleSidecar, host) != "" {
		t.Error("seed and sidecar have no rootfs template")
	}
	if IsRootfsUnit(UnitName(RoleRun, host)) || IsRootfsUnit(GenUnitName(host, 1)) {
		t.Error("a binary unit reports as rootfs")
	}
	e, name, ok := ParseWorkerUnitName(WorkerUnitName(host, "jobs"))
	if !ok || e != esc || name != "jobs" {
		t.Errorf("ParseWorkerUnitName = %q %q %v", e, name, ok)
	}
	e, n, ok := ParseRootfsGenUnitName(RootfsGenUnitName(host, 4))
	if !ok || e != esc || n != 4 {
		t.Errorf("ParseRootfsGenUnitName = %q %d %v", e, n, ok)
	}
}

func TestWorkerFileNamesFitAndAreKeyed(t *testing.T) {
	long := strings.Repeat("a", 60) + ".example.com"
	name := strings.Repeat("w", 16)
	if p := WorkerLogSocket(long, name); len(p) > provision.MaxUnixPath {
		t.Errorf("worker log socket %q is %d bytes", p, len(p))
	}
	if got := WorkerLogSocket("shop.example.com", "jobs"); got != "/run/carlos/logs/shop.example.com@jobs.worker.sock" {
		t.Errorf("WorkerLogSocket = %q", got)
	}
	if got := WorkerLaunchFileName("jobs"); got != "launch.worker.jobs.json" {
		t.Errorf("WorkerLaunchFileName = %q", got)
	}
	inv := strings.Repeat("ab", 16)
	if got := WorkerExitRecordName("jobs", inv); got != "exit.worker.jobs."+inv+".json" || !strings.HasPrefix(got, WorkerExitPrefix("jobs")) {
		t.Errorf("WorkerExitRecordName = %q", got)
	}
	// A worker's record is never under the run role's sweep prefix.
	if strings.HasPrefix(WorkerExitRecordName("jobs", inv), "exit.run.") {
		t.Error("worker exit record collides with the run role's")
	}
}

func TestRootfsExeDirAndRoles(t *testing.T) {
	if got := RootfsExeDir("/run/carlos-control/exe", "shop.example.com", RoleRun); got != "/run/carlos-control/exe/shop.example.com/rootfs/run" {
		t.Errorf("RootfsExeDir = %q", got)
	}
	if r, ok := ParseRole("worker"); !ok || r != RoleWorker {
		t.Error("ParseRole does not accept worker")
	}
}

// Preflight 1.1: a worker has no binary unit. Before this, prefixFor's
// default arm made UnitName(RoleWorker, h) the host's binary RUN unit, so a
// stop or reset naming role=worker would have ended the run unit.
func TestAWorkerHasNoBinaryUnitName(t *testing.T) {
	if got := UnitName(RoleWorker, "shop.example.com"); got != "" {
		t.Fatalf("UnitName(RoleWorker) = %q, want \"\"", got)
	}
	if UnitName(RoleRun, "shop.example.com") != "carlos-instance@shop.example.com.service" {
		t.Error("the run unit's name moved")
	}
}
```

Add `"strings"` and the `provision` import to the test file if absent.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `GOFLAGS=-mod=mod GOPROXY=off nice -n 19 go test ./internal/instancectl -run 'TestWorker|TestRootfsUnitNames|TestRootfsExeDir|TestAWorkerHasNoBinaryUnitName' -count=1`
Expected: FAIL to build (`undefined: WorkerInstance` and the rest).

- [ ] **Step 3: Implement the names**

In `internal/instancectl/names.go`: add `RoleWorker` to the `Role` constants and to `ParseRole`; give `prefixFor` a `case RoleWorker: return ""` and make `UnitName` return `""` when the prefix is `""`; the prefixes; the functions in the Interfaces block. `ParseWorkerInstance` splits at the LAST `:`, requires `release.ValidWorkerName(name)`, and applies `ParseGenInstance`'s iid rules (non-empty, no `:`, `/` or NUL, not `.` or `..`). `ParseWorkerKey` splits at the last `@`, refuses a second `@` in the iid, then applies the same rules. `ParseUnitName` tries, in order: `ParseGenUnitName`, `ParseRootfsGenUnitName`, `ParseWorkerUnitName`, then the prefix table with `UnitPrefixRootfsCmd` and `UnitPrefixRootfs` added before `UnitPrefixRun` (the longer prefixes first: `carlos-instance-rootfs@` is not a prefix of `carlos-instance@`, but keep the order explicit). `IsRootfsUnit` is a prefix test over the four rootfs prefixes after `.service` is cut. Add the `Launch` fields, `RootfsLaunch`, `StagedImage`, `ErrStagedImage`, the exe constants and `RootfsExeDir` (`filepath.Join(root, key, RootfsExeDirName, string(role))`), `RootfsReadyPath`.

`grep -n 'UnitName(' internal/instancectl/*.go` and check that no existing caller can now receive a worker role (none parses `worker` from a request before Task 5, which refuses it on every binary verb).

- [ ] **Step 4: Run the tests to verify they pass**

Run: `GOFLAGS=-mod=mod GOPROXY=off nice -n 19 go test ./internal/instancectl -run 'TestWorker|TestRootfsUnitNames|TestRootfsExeDir|TestAWorkerHasNoBinaryUnitName|TestParseUnitName|TestUnitName|TestGen|TestSweep|TestParseRole' -count=1`
Expected: PASS (every existing `ParseUnitName` and sweep test still green).

- [ ] **Step 5: Commit**

```bash
gofmt -l internal/instancectl
git add internal/instancectl/names.go internal/instancectl/names_test.go
git commit -m "instancectl: worker role, rootfs unit names and the two launch schemas (rootfs apps plan 2, task 1)"
```

---

### Task 2: `Route.Runtime` (contract deviation 1)

**Files:**
- Modify: `internal/registry/registry.go` (struct after `Hibernate` at `:173`; the migration appended after `import_gate`, the list's last entry at `:611`; `routeCols` and `routeColCount` at `:893-904`; `scanRoute`, `routeArgs`, Upsert's CASE arms beside `update_settings` and `build_state` at `:1207-1210`; `snapshotWhenSetCols` at `:3307`)
- Modify: `internal/registry/registry_test.go` (`TestUpsertRoundTripsAllColumns` at `:64`)
- Create: `internal/registry/testdata/routes-before-runtime.sql` (the pre-column `CREATE TABLE routes`, copied from `git show 15a85ddf:internal/registry/registry.go`)

**Interfaces:**
- Produces:
  ```go
  // RuntimeRootfsV1 is the one non-empty Route.Runtime this release knows. "" is a binary.
  const RuntimeRootfsV1 = "rootfs-v1"
  func ValidRuntime(s string) bool            // "" or RuntimeRootfsV1
  // Runtime on Route: how the row's process is launched; materialized from the record at mint (Plan 3), read by the activator and the control service. Fixed for the row's life. Not in Fingerprint (it never changes on a row, and an insert already moves the fingerprint).
  Runtime string
  ```
  Upsert inserts `t.Runtime`; on conflict it keeps `routes.runtime` whatever the incoming row says, so a row's runtime changes only by deletion and a new mint (index decision 1). The one exception is a re-tenanted host (`tenantChangedSQL` true: another account or app now owns the host): that is a new row life, so it takes `excluded.runtime`, as `update_settings` and `build_state` already do there (preflight 2.2). There is no setter, in this plan or any later one. Plan 3 adds the predicates over the column and `ResidentInstances` with its remote dispatch. `runtime` joins `snapshotWhenSetCols` (`registry.go:3307`), so `SnapshotFingerprint` does not move on every box at upgrade (preflight 2.3; `build_state`, `seed_source` and `import_gate` took that hit). If #328 lands first, its three columns are already appended and `routeColCount` becomes 59 here, not 56; the migrations are idempotent and tolerate "duplicate column", so their order cannot clash (preflight 7.1).

- [ ] **Step 1: Write the failing tests**

In `TestUpsertRoundTripsAllColumns`, add `Runtime: RuntimeRootfsV1,` to `want` (the existing comparison then covers it). Append:

```go
func TestUpsertNeverChangesRuntime(t *testing.T) {
	reg, err := Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	rt := Route{Host: "shop.example.com", Kind: "instance", Socket: "/run/carlos/instances/shop.example.com/app.sock", Hibernate: true, Runtime: RuntimeRootfsV1}
	if err := reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	rt.Runtime = ""
	if err := reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	got, err := reg.Get("shop.example.com")
	if err != nil || got == nil || got.Runtime != RuntimeRootfsV1 {
		t.Fatalf("Get after an empty Upsert = %+v, %v", got, err) // never got.Runtime here: got may be nil
	}
	// And the other direction: a binary row never becomes rootfs by Upsert.
	bin := Route{Host: "blog.example.com", Kind: "instance", Socket: "/run/carlos/instances/blog.example.com/app.sock", Hibernate: true}
	if err := reg.Upsert(bin); err != nil {
		t.Fatal(err)
	}
	bin.Runtime = RuntimeRootfsV1
	if err := reg.Upsert(bin); err != nil {
		t.Fatal(err)
	}
	if got, err := reg.Get("blog.example.com"); err != nil || got == nil || got.Runtime != "" {
		t.Fatalf("a binary row after a rootfs Upsert = %+v, %v", got, err)
	}
}

// Preflight 2.2: a host re-tenanted to another account or app is a new row
// life (tenantChangedSQL, registry.go:1167: the effective account or the app
// differs), so it takes the incoming runtime, as update_settings and
// build_state do in the same arm. Assertions: Upsert {shop.example.com,
// Account acct1, App shop, Runtime ""}; Upsert the same host with Account
// acct2, App shop, Runtime RuntimeRootfsV1: Get answers RuntimeRootfsV1.
// Upsert it again as acct2/shop with Runtime "": Get still answers
// RuntimeRootfsV1 (fixed for this life). Upsert it as acct2/blog with
// Runtime "": Get answers "" (the app changed: another new life).
func TestUpsertTakesTheRuntimeOfARetenantedHost(t *testing.T)

// TestMigrateAddsRuntimeToAnOldRegistry: a registry file created with the
// pre-column schema opens, lists its rows with Runtime "", and accepts a
// rootfs Upsert. Assertions, each its own t.Errorf: (1) Open succeeds on a
// database built with testdata/routes-before-runtime.sql and one row
// (shop.example.com); (2) Get("shop.example.com").Runtime == ""; (3)
// PRAGMA table_info(routes) lists a "runtime" column after Open; (4) an
// Upsert of blog.example.com with Runtime RuntimeRootfsV1 reads back
// RuntimeRootfsV1; (5) a second Open of the same file succeeds (the
// migration is idempotent).
func TestMigrateAddsRuntimeToAnOldRegistry(t *testing.T)

// Preflight 2.3: runtime is set once at insert, so a snapshot fingerprint
// taken before the column must not move when the column arrives empty.
func TestRuntimeIsASnapshotWhenSetColumn(t *testing.T) {
	if !snapshotWhenSetCols["runtime"] {
		t.Fatal("runtime is not in snapshotWhenSetCols; every box's SnapshotFingerprint moves at upgrade")
	}
}

func TestValidRuntime(t *testing.T) {
	for s, want := range map[string]bool{"": true, RuntimeRootfsV1: true, "rootfs": false, "rootfs-v2": false, "binary": false} {
		if got := ValidRuntime(s); got != want {
			t.Errorf("ValidRuntime(%q) = %v", s, got)
		}
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `GOFLAGS=-mod=mod GOPROXY=off nice -n 19 go test ./internal/registry -run 'TestUpsertRoundTripsAllColumns|TestUpsertNeverChangesRuntime|TestUpsertTakesTheRuntimeOfARetenantedHost|TestMigrateAddsRuntime|TestValidRuntime|TestRuntimeIsASnapshotWhenSetColumn' -count=1`
Expected: FAIL (`unknown field Runtime`).

- [ ] **Step 3: Add the column in the six places**

Follow `routeCols`'s own comment (`registry.go:883-892`): the struct field, `ALTER TABLE routes ADD COLUMN runtime TEXT NOT NULL DEFAULT ''` appended to the migration list after `import_gate` (`:611`), `routeCols` gains `runtime` at the end with `routeColCount` 56, `scanRoute` and `routeArgs` gain it in that position, and Upsert's conflict arm is `runtime=CASE WHEN <tenantChangedSQL> THEN excluded.runtime ELSE routes.runtime END` (fixed for the row's life; a re-tenanted host is a new life). `snapshotWhenSetCols` gains `"runtime": true`. The sixth place, remote dispatch, needs nothing here: Upsert already ships whole rows through `routeCols`; Plan 3 adds `ResidentInstances`' case.

- [ ] **Step 4: Run the registry tests**

Run: `GOFLAGS=-mod=mod GOPROXY=off nice -n 19 go test ./internal/registry -run 'TestUpsert|TestMigrate|TestValidRuntime|TestRuntimeIsASnapshotWhenSetColumn|TestSnapshotFingerprint|TestRouteCols|TestScanRoute' -count=1`
Expected: PASS.

- [ ] **Step 5: Mutation check**

Make the conflict arm `runtime=excluded.runtime`: `TestUpsertNeverChangesRuntime` fails. Make it `runtime=routes.runtime` with no CASE: `TestUpsertTakesTheRuntimeOfARetenantedHost` fails. Revert by hand and confirm with `git diff`.

- [ ] **Step 6: Commit**

```bash
git add internal/registry/registry.go internal/registry/registry_test.go internal/registry/testdata/routes-before-runtime.sql
git commit -m "registry: Route.Runtime column (rootfs apps plan 2, task 2; contract deviation 1)"
```

---

### Task 3: Staging the image, and the sweep (spec §5.1 staging half, C2)

**Files:**
- Modify: `internal/release/release.go` (beside `Artifact`, `:123`)
- Modify: `internal/release/adopt.go:29-31, 1696, 1716, 1724, 2107, 2327` (every `m.Artifacts[adoptPlatform]` reader in this file), `stageFrom` (`:2321`; its `stageArtifactFrom` call near `:2384` and its sibling writes), `:2209` (`stageCheck.runtime`), `:1614-1640` (`adoptHost` passes the row's runtime and re-checks the manifest it holds; Astra R2 finding 6)
- Modify: `internal/release/staged.go:155` (`RetainedStaged` reads `BoxArtifact`; preflight 1.7)
- Modify: `internal/release/proofgate.go:326` (`manifestSHA` reads `BoxArtifact`; preflight 1.7)
- Modify: `internal/release/versions.go:121` (`stageArtifactFrom` gains a mode)
- Create: `internal/release/adopt_rootfs_test.go`
- Modify: `internal/host/versionsweep_test.go`

**Interfaces:**
- Consumes: Plan 1's `Manifest.Kind == "rootfs"`, `Manifest.Processes`, `KindRootfs`, and the constants `RootfsArtifactKey = "rootfs-linux-arm64"` and `RootfsArtifactFile = "rootfs.squashfs"` (Plan 1 Task 2; this plan never redefines them).
- Produces:
  ```go
  func rootfsArtifactKeyFor(platform string) string              // "rootfs-" + platform; equals Plan 1's RootfsArtifactKey constant on linux-arm64, and names no artifact Plan 1 would accept on any other platform
  func BoxPlatform() string                                      // adoptPlatform, for the control service
  func (m *Manifest) IsRootfs() bool                             // m.Kind == KindRootfs
  // BoxArtifact is the one artifact a box of this platform stages: Artifacts[platform] for a binary, Artifacts[rootfsArtifactKeyFor(platform)] for a rootfs. Never the other key.
  func (m *Manifest) BoxArtifact(platform string) (Artifact, bool)
  func stageArtifactFrom(optDir, acct, ver, app, wantSHA string, mode os.FileMode, open func() (io.ReadCloser, error)) error
  // stageCheck gains `runtime string`: the runtime of the row this staging is for ("" binary, registry.RuntimeRootfsV1). The zero value is a binary row.
  // runtimeMatches is nil when a rootfs manifest meets a rootfs row or a binary/static manifest a binary row; else an error wrapping errRuntimeMismatch.
  func runtimeMatches(m *Manifest, runtime string) error
  var errRuntimeMismatch = errors.New("release: the release's kind does not match the row's runtime")
  // The fleet owner record (contract deviation 2); Plan 4 writes it.
  func FleetOwnerKey(acct, fleet string) string                  // "accounts/" + acct + "/fleets/" + fleet + ".json"
  type FleetOwner struct {
      Fleet     string `json:"fleet"`
      Account   string `json:"account"`
      CreatedAt int64  `json:"created_at,omitempty"`
  }
  ```
  The image is staged at `VersionPath(optDir, acct, ver, app)` with mode `0o644`; a binary keeps `0o755`. A row stages only the kind its runtime runs (Astra R2 finding 6): `stageFrom` calls `runtimeMatches(m, chk.runtime)` first, before the staged-copy check and before any download, and `adoptHost` re-checks the manifest it ends up holding, because `stageAuthorized`'s retained-copy recovery (`RetainedStaged`) returns a manifest without passing `stageFrom`.

  Two more readers learn the rootfs key (preflight 1.7), because each still reads `Artifacts[adoptPlatform]` and so answers nothing for every rootfs release:
  - `RetainedStaged(optDir, acct, app, ver)` (`staged.go:155`) reads `m.BoxArtifact(adoptPlatform)`. Today it returns nil for a rootfs manifest, so the retained-copy case Astra R2 finding 6 guards cannot happen and its test cannot fail. `internal/host/buildstate.go:793` calls it too and gets the same answer.
  - `(*ProofGate).manifestSHA` (`proofgate.go:326`) reads `m.BoxArtifact(adoptPlatform).SHA256`. Today it answers `""` for a rootfs release, and `proofgate.go:273` reads `""` as "no build for this platform" and skips the health-proof gate, so an unproven image would go live.
  - `signedhead.go:23` stays binary-only: its `m.Kind != "binary"` guard is the point of it.

  The staged-manifest sibling is what root validates every rootfs start against (Task 5's `validateStagedImage` refuses without it), so for a rootfs manifest a failed sibling write fails the stage and nothing is pointed live; for a binary it stays best-effort, as today (preflight 1.6).

- [ ] **Step 1: Write the failing tests**

Create `internal/release/adopt_rootfs_test.go`:

```go
package release

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"testing"
)

// stagedRootfsManifest is a valid rootfs manifest as Plan 1's ship writes one:
// kind rootfs, the artifact under RootfsArtifactKey, and never under the
// binary key. (Named apart from Plan 1's rootfsManifest() fixture in the
// same package.)
func stagedRootfsManifest(t *testing.T, image []byte) *Manifest {
	t.Helper()
	sum := sha256.Sum256(image)
	return &Manifest{Schema: 1, App: "shop", Version: "v1", Kind: KindRootfs,
		Artifacts: map[string]Artifact{RootfsArtifactKey: {File: "rootfs.squashfs", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(image))}},
		Processes: map[string]Process{ProcessWeb: {Command: []string{"/app/serve"}}}}
}

// C2: a box from before this feature looks up Artifacts[adoptPlatform]. On a
// rootfs manifest that key must not exist, so such a box stages nothing
// (stageFrom's "no build for this platform, skipping" branch), whatever
// else it understood. Pinned on the manifest shape, not on behaviour, so a
// later change that adds a "linux-arm64" entry to a rootfs manifest fails
// here before it reaches a box.
func TestRootfsManifestNeverCarriesTheBinaryArtifactKey(t *testing.T) {
	m := stagedRootfsManifest(t, []byte("squashfs"))
	if _, ok := m.Artifacts["linux-arm64"]; ok {
		t.Fatal("a rootfs manifest carries the binary key; an old box would stage the image as a binary")
	}
	if _, ok := m.Artifacts[adoptPlatform]; ok {
		t.Fatal("a rootfs manifest carries this box's binary key")
	}
	if validateManifest(m) != nil {
		t.Fatalf("fixture is not a valid rootfs manifest: %v", validateManifest(m))
	}
}

func TestBoxArtifactPicksTheKindsOwnKey(t *testing.T) {
	m := stagedRootfsManifest(t, []byte("squashfs"))
	if a, ok := m.BoxArtifact("linux-arm64"); !ok || a.File != "rootfs.squashfs" {
		t.Errorf("BoxArtifact(rootfs) = %+v %v", a, ok)
	}
	b := &Manifest{Kind: "binary", Artifacts: map[string]Artifact{"linux-arm64": {File: "shop"}, RootfsArtifactKey: {File: "rootfs.squashfs"}}}
	if a, ok := b.BoxArtifact("linux-arm64"); !ok || a.File != "shop" {
		t.Errorf("BoxArtifact(binary) = %+v %v", a, ok)
	}
	if _, ok := b.BoxArtifact("linux-amd64"); ok {
		t.Error("BoxArtifact found a build for a platform the manifest lacks")
	}
	if _, ok := m.BoxArtifact("linux-amd64"); ok {
		t.Error("BoxArtifact found an image for a platform the manifest lacks")
	}
}

// The image is staged where a binary is (contract deviation 3), hashed on
// the way in, and never executable.
func TestStageFromStagesTheImageAtTheVersionPathReadOnly(t *testing.T) {
	old := adoptPlatform
	adoptPlatform = "linux-arm64"
	t.Cleanup(func() { adoptPlatform = old })
	image := []byte("not really a squashfs, but the bytes are the test")
	m := stagedRootfsManifest(t, image)
	optDir := t.TempDir()
	s := newMemStore(t) // the package's in-memory Store fixture
	putArtifact(t, s, "acct1", "shop", "v1", "rootfs.squashfs", image)
	raw, _ := json.Marshal(m)
	got, err := stageFrom(context.Background(), s, optDir, "acct1", "shop", "v1", "shop.example.com", stageCheck{runtime: registry.RuntimeRootfsV1}, false, m, raw, false)
	if err != nil || got == nil {
		t.Fatalf("stageFrom: %v", err)
	}
	fi, err := os.Stat(VersionPath(optDir, "acct1", "v1", "shop"))
	if err != nil {
		t.Fatalf("image not at the version path: %v", err)
	}
	if fi.Mode().Perm() != 0o644 {
		t.Errorf("image mode %o, want 0644 (an image is mounted, never executed)", fi.Mode().Perm())
	}
	if sum, _ := FileSHA256(VersionPath(optDir, "acct1", "v1", "shop")); !strings.EqualFold(sum, m.Artifacts[RootfsArtifactKey].SHA256) {
		t.Error("staged bytes do not hash to the manifest's digest")
	}
	// Corrupt bytes are refused and nothing is left under the name.
	putArtifact(t, s, "acct1", "shop", "v2", "rootfs.squashfs", []byte("tampered"))
	m2 := stagedRootfsManifest(t, image)
	m2.Version = "v2"
	raw2, _ := json.Marshal(m2)
	if _, err := stageFrom(context.Background(), s, optDir, "acct1", "shop", "v2", "shop.example.com", stageCheck{runtime: registry.RuntimeRootfsV1}, false, m2, raw2, false); !errors.Is(err, errArtifactMismatch) {
		t.Fatalf("tampered image: err = %v, want errArtifactMismatch", err)
	}
	if _, err := os.Stat(VersionPath(optDir, "acct1", "v2", "shop")); err == nil {
		t.Error("a tampered image was left staged")
	}
}

// Astra R2 finding 6, the stage half: a row stages only its own kind, and
// the refusal comes before a byte is downloaded.
func TestStageFromRefusesAReleaseOfTheOtherRuntime(t *testing.T) {
	old := adoptPlatform
	adoptPlatform = "linux-arm64"
	t.Cleanup(func() { adoptPlatform = old })
	image := []byte("squashfs")
	rfs := stagedRootfsManifest(t, image)
	bin := &Manifest{Schema: 1, App: "shop", Version: "v1", Kind: "binary",
		Artifacts: map[string]Artifact{"linux-arm64": {File: "linux-arm64", SHA256: rfs.Artifacts[RootfsArtifactKey].SHA256, Size: int64(len(image))}}}
	for _, c := range []struct {
		name, file, runtime string
		m                   *Manifest
	}{{"rootfs release, binary row", "rootfs.squashfs", "", rfs}, {"binary release, rootfs row", "linux-arm64", registry.RuntimeRootfsV1, bin}} {
		optDir := t.TempDir()
		s, reads := countArtifactReads(newMemStore(t)) // the store, wrapped to count Get/Open of artifact keys
		putArtifact(t, s, "acct1", "shop", "v1", c.file, image)
		raw, _ := json.Marshal(c.m)
		if _, err := stageFrom(context.Background(), s, optDir, "acct1", "shop", "v1", "shop.example.com", stageCheck{runtime: c.runtime}, false, c.m, raw, false); !errors.Is(err, errRuntimeMismatch) {
			t.Errorf("%s: err = %v, want errRuntimeMismatch", c.name, err)
		}
		if reads() != 0 {
			t.Errorf("%s: the artifact was read before the refusal", c.name)
		}
		if _, err := os.Lstat(VersionPath(optDir, "acct1", "v1", "shop")); err == nil {
			t.Errorf("%s: something was staged", c.name)
		}
	}
}

// Astra R2 finding 6, at the layer that receives the row: the adopt pass
// (adoptHost through PassFilter, adoptRefusesManifest's harness,
// adopt_test.go:905). Two sub-tests, each asserting all four: after the
// pass, LiveVersion is still v1; nothing exists at VersionPath(v2); no
// restart was requested; the printed lines contain one naming the host,
// "v2" and "runtime".
//   - "fresh": a binary row live on v1 whose channel moves to a rootfs v2.
//   - "retained copy": the same, but v2's image and its staged-manifest
//     sibling are already on disk and verified (StageArtifact plus
//     StageManifest of putRootfsRelease's bytes), so stageAuthorized takes
//     RetainedStaged's path and never reaches stageFrom. Here VersionPath(v2)
//     exists before and after; assert live is v1 and the line is printed.
//     This case fails before RetainedStaged reads BoxArtifact for the wrong
//     reason (nil identity), so build it after that change and check it
//     fails under mutation 3.
func TestAdoptPassRefusesARootfsReleaseForABinaryRow(t *testing.T)

// The other direction: a rootfs row (Upsert with Runtime RuntimeRootfsV1)
// moving to a rootfs v2 stages it at VersionPath(v2) with mode 0644, its
// bytes hash to the manifest's rootfs artifact, its staged-manifest sibling
// reads back with Kind rootfs, and LiveVersion is v2.
func TestAdoptPassStagesARootfsReleaseForARootfsRow(t *testing.T)

// Preflight 1.6: the sibling is root's source of truth for a rootfs start,
// so a rootfs stage whose sibling cannot be written fails; a binary stage
// with the same fault still succeeds (best-effort, as today). The fault: a
// directory planted at StagedManifestPath(optDir, acct, ver, app) before
// stageFrom runs, so the write's rename fails. Assertions: rootfs, err !=
// nil and its text names the sibling; binary, err == nil.
func TestStageFromFailsARootfsStageWhoseSiblingCannotBeWritten(t *testing.T)

// Preflight 1.7: retained-copy recovery finds a staged image by its own
// key. Stage image bytes at VersionPath(opt, "acct1", "v1", "shop") and its
// sibling with StageManifest(stagedRootfsManifest's JSON): RetainedStaged
// answers a non-nil identity whose Digest is the image's sha256 and whose
// manifest IsRootfs. With the bytes changed after staging, it answers nil.
// Fails today: staged.go:155 reads Artifacts[adoptPlatform] and returns nil.
func TestRetainedStagedFindsAStagedRootfsImage(t *testing.T)

// Preflight 1.7: the proof gate reads a rootfs release's digest. Built on
// newProofEnv (proofgate_test.go:41) with the "new" release replaced by
// putRootfsRelease(t, e.store, "bab", "console", "new", []byte("bad image"),
// false), promoted again, and the route's Runtime set to RuntimeRootfsV1:
// with requireDev and no proof, the pass prints "is not proven on dev;
// staying on old", live stays "old", and Waits() names the image's sha256.
// Fails today: manifestSHA answers "" and the gate is skipped.
func TestProofGateHoldsAnUnprovenRootfsRelease(t *testing.T)

func TestFleetOwnerKey(t *testing.T) {
	if got := FleetOwnerKey("acct1", "pi"); got != "accounts/acct1/fleets/pi.json" {
		t.Errorf("FleetOwnerKey = %q", got)
	}
}
```

Use the package's existing store and artifact helpers: `NewDirStore(t.TempDir())` for the store, and `putRootfsRelease` (`rootfs_test.go:36`) or `shipRelease` (`release_test.go:39`) to put a release, in place of the placeholder names `newMemStore`/`putArtifact`; `countArtifactReads` wraps a store and returns the wrapper and a counter of `Get`/`Open` of `ArtifactKey(...)` keys. The two adopt-pass tests use `shipRelease`, `addRoute` (plus an `Upsert` setting `Runtime` for the rootfs row), `Promote`, `PassFilter` and the printed-line capture of `adoptRefusesManifest`; Plan 1's `putRootfsRelease` seeds v2; the refused pass prints one line containing `runtime` and the host. Add imports (`encoding/json`, `errors`, `strings`, `registry`).

Append to `internal/host/versionsweep_test.go`:

```go
// Spec §5.1: a superseded image is swept after the grace, a referenced one
// never. The image sits at the version path (contract deviation 3), so the
// pin set that keeps a binary keeps it; this test is the proof that the
// path choice holds, not a second mechanism.
func TestSweepStagedVersionsTreatsRootfsImagesAsVersions(t *testing.T) {
	t.Parallel()
	optDir := t.TempDir()
	stage := func(ver string, age time.Duration) {
		p := release.VersionPath(optDir, "acct1", ver, "shop")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("squashfs"), 0o644); err != nil {
			t.Fatal(err)
		}
		when := time.Now().Add(-age)
		if err := os.Chtimes(p, when, when); err != nil {
			t.Fatal(err)
		}
	}
	stage("img-old", 48*time.Hour)
	stage("img-live", 48*time.Hour)
	reg := fakeLister{routes: []registry.Route{{Host: "shop.example.com", Kind: "instance", Version: "img-live", Runtime: registry.RuntimeRootfsV1}}}
	sweepStagedVersions(reg, optDir, noGenerations(t), release.DefaultSweepGrace, time.Now())
	if staged(t, optDir, "img-old") {
		t.Error("the superseded image survived the sweep")
	}
	if !staged(t, optDir, "img-live") {
		t.Error("the image a route runs was swept")
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `GOFLAGS=-mod=mod GOPROXY=off nice -n 19 go test ./internal/release -run 'TestRootfsManifest|TestBoxArtifact|TestStageFromStagesTheImage|TestStageFromRefuses|TestStageFromFailsARootfsStage|TestAdoptPassRefuses|TestAdoptPassStagesARootfs|TestRetainedStagedFindsAStagedRootfsImage|TestProofGateHoldsAnUnprovenRootfsRelease|TestFleetOwnerKey' -count=1 && GOFLAGS=-mod=mod GOPROXY=off nice -n 19 go test ./internal/host -run TestSweepStagedVersionsTreatsRootfsImages -count=1`
Expected: FAIL to build in `release` (`undefined: BoxArtifact`). The host test passes already: it is a pin, not a RED test (preflight 2.8), and the task report says so.

- [ ] **Step 3: Implement**

In `release.go`: `rootfsArtifactKeyFor`, `IsRootfs`, `BoxArtifact`, `FleetOwnerKey`, `FleetOwner`. Comment `rootfsArtifactKeyFor` as the manifest's artifact key, distinct from Plan 1's `IsRootfsArtifactKey` (`rootfs_ship.go:352`), which tests a bucket key (preflight 4.10). In `adopt.go`: `BoxPlatform`; replace every `m.Artifacts[adoptPlatform]` with `m.BoxArtifact(adoptPlatform)` (lines 1696, 1716, 1724, 2107, 2327). In `staged.go:155` and `proofgate.go:326` the same. After the change, `grep -n 'Artifacts\[adoptPlatform\]' internal/release/*.go | grep -v _test` returns only `signedhead.go:23` (binary-only on purpose). In `stageFrom` (`:2321`; the `stageArtifactFrom` call near `:2384`) pass `0o644` when `m.IsRootfs()`, else `0o755`. For a rootfs manifest, the fresh-download `StageManifest` failure returns `fmt.Errorf("%s/%s: stage manifest sibling: %w", app, ver, err)` instead of printing; on the staged-copy reuse path, after `sibling(...)`, a rootfs manifest requires `ReadStagedManifest` to answer a manifest with `IsRootfs()`, else the same error. The binary paths keep their best-effort print. `stageCheck` gains `runtime string`; `stageFrom` begins with `if err := runtimeMatches(m, chk.runtime); err != nil { return nil, fmt.Errorf("%s/%s: %w", app, ver, err) }`. In `adoptHost`, the stage check passed to `ensureStagedDigest` and `stageAuthorized` is `chk := cfg.stage; chk.runtime = rt.Runtime` (a copy: `verified` stays the pass's shared map), and right after the staging switch, before `releaseIdentity(m)`, `if err := runtimeMatches(m, rt.Runtime); err != nil` prints `  <host>: <ver>: <err>; not staged for this row` and returns (a diagnostic line, not a deck row). In `versions.go:121` add the `mode os.FileMode` parameter and use it in `safefile.Write`. The "no build, skipping" message at `:2375` stays as it is: for a rootfs manifest on a box of another platform it names the missing key, which is `rootfsArtifactKeyFor(adoptPlatform)` (use `%s` on the key `BoxArtifact` looked up; add a small helper `boxArtifactKey(m, platform) string`).

- [ ] **Step 4: Run the tests to verify they pass**

Run: `GOFLAGS=-mod=mod GOPROXY=off nice -n 19 go test ./internal/release ./internal/host -run 'TestRootfsManifest|TestBoxArtifact|TestStageFrom|TestFleetOwnerKey|TestSweepStaged|TestEnsureStaged|TestAdopt|TestTheOldStageRule|TestFrozenRules|TestRetainedStaged|TestProof|TestVerifyStaged|TestSignedHead' -count=1`
Expected: PASS. `TestFrozenRulesMatchTheBaseCommit` compares with `git show 64a002c8`, so this task's `adopt.go` edits cannot break it.

- [ ] **Step 5: Mutation checks**

Each by hand edit, confirmed with `git diff`, and reverted the same way.
1. Make `BoxArtifact` return `m.Artifacts[platform]` for every kind: `TestStageFromStagesTheImageAtTheVersionPathReadOnly` fails with the "no ... build" line. Accept either key in the expected text (`linux-arm64` or `rootfs-linux-arm64`), so what is checked is that it fails (preflight 2.7).
2. Make `runtimeMatches` return nil: `TestStageFromRefusesAReleaseOfTheOtherRuntime` and both sub-tests of `TestAdoptPassRefusesARootfsReleaseForABinaryRow` fail.
3. Keep `runtimeMatches` but drop `adoptHost`'s re-check: the "retained copy" sub-test of `TestAdoptPassRefusesARootfsReleaseForABinaryRow` fails. It must fail; if it passes, the retained-copy path is not being reached and the test is rebuilt (preflight 2.6).
4. Put `Artifacts[adoptPlatform]` back in `staged.go:155`: `TestRetainedStagedFindsAStagedRootfsImage` fails. Put it back in `proofgate.go:326`: `TestProofGateHoldsAnUnprovenRootfsRelease` fails.
5. Make the rootfs sibling failure a print again: `TestStageFromFailsARootfsStageWhoseSiblingCannotBeWritten` fails.

- [ ] **Step 6: Commit**

```bash
git add internal/release internal/host/versionsweep_test.go
git commit -m "release: stage a rootfs image at the version path, read-only, by its own artifact key (rootfs apps plan 2, task 3)"
```

---

### Task 4: The five rootfs unit templates (spec §5.3, §8)

**Files:**
- Create: `internal/host/units/carlos-instance-rootfs@.service`, `carlos-instance-rootfs-gen@.service`, `carlos-instance-rootfs-worker@.service`, `carlos-instance-rootfs-cmd@.service`, `carlos-instance-rootfs-probe.service`
- Create: `internal/host/units_rootfs_test.go`
- Modify: `internal/host/bootstrap.go:64-99` (`tmpfilesConf`: nothing new is needed for `_probe`, it exists; add nothing to `enabledUnits`)
- Modify: `internal/host/units_isolation_test.go:345` (the "must not be enabled" list gains the rootfs probe and templates)

(Amended 2026-10-25, preflight 1.3 and 2.9: the binary probe's `box-addrs` bind, the `opt-own-build` listing in `probe_hardening.go` and `TestOnlyTheProbesBindTheBoxAddressList` moved to Task 7a, which writes the bind's source. A bind without its source fails the binary probe unit at namespace setup, `/ready` goes false and every nested binary instance on the box refuses to wake. The rootfs probe's own `box-addrs` bind stays here: nothing starts that unit before Task 7, which writes its source first.)

**Interfaces:**
- Consumes: the restatement table above; `instancectl` names from Task 1; the binary templates as the base text.
- Produces: the five units, embedded by the existing glob (`bootstrap.go:36` covers `units/*.service`). The gen and worker templates key nothing by `%I` inside the namespace or by `%i` anywhere (the control service's drop-ins supply `Slice=`, `BindPaths=`, `ReadWritePaths=`, `WorkingDirectory=`, `RootImage=`, the two `BindReadOnlyPaths=` and `StandardOutput=`), exactly as `carlos-instance-gen@.service` does today (`TestGenerationTemplateKeysNothingByItsInstanceString`).

The per-template lines (everything outside the shared rootfs block):

| | rootfs@ | rootfs-gen@ | rootfs-worker@ | rootfs-cmd@ | rootfs-probe |
|---|---|---|---|---|---|
| `Description=` | `carlos rootfs instance %I` | `carlos rootfs instance generation %I` | `carlos rootfs worker %I` | `carlos rootfs instance %I (cmd)` | `carlos rootfs isolation probe` |
| `[Unit]` coupling | as `carlos-instance@.service:14-16` | same | same | same (`BindsTo=carlos-edge.service`: a worker or command dies with the agent) | `Requires=`/`After=` the two mounts, as `carlos-instance-probe.service:11-12` |
| `Type=` | `simple` | `simple` | `simple` | `oneshot`, `RemainAfterExit=yes`, `TimeoutStartSec=6h5m` | `oneshot`, `TimeoutStartSec=30` |
| `ExecStart=` | `/opt/carlos/carlos instance-exec --rootfs run %I` | `... --rootfs run %I` | `... --rootfs worker %I` | `... --rootfs cmd %I` | `/opt/carlos/carlos instance-probe --rootfs` |
| `ExecStopPost=` | `/opt/carlos/carlos instance-exit --rootfs run %I` | same | `... instance-exit --rootfs worker %I` | `... instance-exit --rootfs cmd %I` | none |
| `SuccessExitStatus=` | `129 130 141 143` | same | same | none (the agent reads the status) | none |
| `StandardOutput=` | `file:/run/carlos/logs/%I.run.sock` | from the drop-in | from the drop-in | `file:/run/carlos/logs/%I.cmd.sock`, `StandardError=file:/run/carlos/logs/%I.cmd-err.sock` | `truncate:/run/carlos-control/rootfs-probe.out`, `StandardError=journal` |
| `BindPaths=`, `ReadWritePaths=`, `WorkingDirectory=` | `/data/instances/%I /run/carlos/instances/%I`, cwd `/data/instances/%I` | from the drop-in (template carries `WorkingDirectory=/data/instances`, the fail-closed line gen@ carries at `:28`) | from the drop-in (same fail-closed line) | as rootfs@ | `_probe`, as `carlos-instance-probe.service:24-25` |
| `RootImage=` | `/run/carlos-control/exe/%I/rootfs/run/image` | from the drop-in | from the drop-in | `/run/carlos-control/exe/%I/rootfs/cmd/image` | `/run/carlos-control/exe/_probe/rootfs/run/image` |
| `BindReadOnlyPaths=` (per instance) | `/run/carlos-control/exe/%I/rootfs/run/launch.json:/opt/carlos/launch.json /run/carlos-control/exe/%I/rootfs/run/resolv.conf:/etc/resolv.conf` | from the drop-in | from the drop-in | the `rootfs/cmd/` pair | the `_probe` `rootfs/run/` pair plus `/run/carlos-control/exe/_probe/rootfs/run/box-addrs:/opt/carlos/box-addrs` (the box's own addresses the probe must find closed; Task 7 writes the source before it starts this unit; the binary probe gets its own bind from `/run/carlos-control/exe/_probe/box-addrs` in Task 7a) |
| `Slice=` | `carlos-instances-%i.slice` | from the drop-in | from the drop-in | `carlos-instances-%i.slice` | `carlos-instances.slice` |
| resources | `TasksMax=256`, `OOMScoreAdjust=500`, `OOMPolicy=kill` | same | same | same | `TasksMax=64`, `MemoryMax=64M`, `CPUQuota=50%`, `CPUWeight=50`, `IOWeight=50` (as the binary probe, `:132-139`) |

The shared block is the restatement table's "keep" and "replace" column, between the markers `# --- the rootfs namespace (restated from carlos-instance@.service for an image root; rootfs apps design §5.3) ---` and `# --- per-service resources; the tier lives on the host slice (§4.3) ---`, in this order: `RootImageOptions=ro,nosuid,nodev`, `MountAPIVFS=yes`, `ProtectSystem=strict`, `TemporaryFileSystem=/data:ro`, `TemporaryFileSystem=/run/carlos:ro`, `TemporaryFileSystem=/opt/carlos:ro`, `BindReadOnlyPaths=/opt/carlos/carlos`, `ProtectHome=yes`, `TemporaryFileSystem=/tmp:mode=1777,nosuid,nodev`, `PrivateDevices=yes`, `TemporaryFileSystem=/dev/shm:mode=1777,nosuid,nodev`, `PrivateIPC=yes`, `TemporaryFileSystem=/dev/mqueue:ro`, `TemporaryFileSystem=/dev/pts:ro`, `ProtectControlGroups=strict`, `ProtectProc=invisible`, `ProcSubset=pid`, `PrivatePIDs=yes`, `RestrictNamespaces=yes`, `NoNewPrivileges=yes`, `CapabilityBoundingSet=`, `RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX`, the `IPAddressDeny=` line copied byte for byte from `carlos-instance@.service:142`, `ProtectKernelTunables=yes`, `ProtectKernelModules=yes`, `ProtectKernelLogs=yes`, `ProtectClock=yes`, `ProtectHostname=yes`, `RemoveIPC=yes`, `LockPersonality=yes`, `RestrictRealtime=yes`, `MemoryDenyWriteExecute=yes`, `SystemCallArchitectures=native`. Carry the binary block's comments where the line is kept; write a new comment on every replaced or new line saying which binary line it stands in for and which probe line proves it (the table's wording).

- [ ] **Step 1: Write the failing tests**

Create `internal/host/units_rootfs_test.go`:

```go
package host

import (
	"strings"
	"testing"
)

var rootfsTemplates = []string{"carlos-instance-rootfs@.service", "carlos-instance-rootfs-gen@.service", "carlos-instance-rootfs-worker@.service", "carlos-instance-rootfs-cmd@.service", "carlos-instance-rootfs-probe.service"}

func rootfsBlock(t *testing.T, name string) string {
	t.Helper()
	u := readUnit(t, name)
	start := strings.Index(u, "# --- the rootfs namespace")
	end := strings.Index(u, "# --- per-service resources")
	if start < 0 || end < 0 || end < start {
		t.Fatalf("%s: rootfs namespace block markers missing", name)
	}
	return u[start:end]
}

// The five rootfs units carry one restated namespace block, byte for byte,
// so a property the rootfs probe proves is the property a rootfs tenant
// gets (spec §5.3, §8; the binary templates' TestInstanceTemplatesShareOneNamespace).
func TestRootfsTemplatesShareOneNamespace(t *testing.T) {
	t.Parallel()
	ref := rootfsBlock(t, "carlos-instance-rootfs@.service")
	for _, name := range rootfsTemplates[1:] {
		if rootfsBlock(t, name) != ref {
			t.Errorf("%s rootfs namespace block differs from carlos-instance-rootfs@.service", name)
		}
	}
}

// The restatement, pinned as an exact diff against the binary block: every
// directive the binary block has is either kept or in the dropped set, and
// every directive the rootfs block adds is in the added set. Any other
// difference is a change nobody argued for.
func TestRootfsNamespaceRestatesTheBinaryBlock(t *testing.T) {
	t.Parallel()
	binary := readUnit(t, "carlos-instance@.service")
	bstart, bend := strings.Index(binary, "# --- the namespace"), strings.Index(binary, "# --- per-service resources")
	bin := map[string]bool{}
	for _, d := range directives(binary[bstart:bend]) {
		bin[d] = true
	}
	rfs := map[string]bool{}
	for _, d := range directives(rootfsBlock(t, "carlos-instance-rootfs@.service")) {
		rfs[d] = true
	}
	dropped := map[string]string{
		"TemporaryFileSystem=/var/cache:ro":                                      "the host's /var is not in an image root (probe root-image, mounts-allowlisted)",
		"TemporaryFileSystem=/var/lib:ro":                                        "same",
		"InaccessiblePaths=/etc/carlos /run/carlos-control":                      "neither path exists in an image root (probe etc-carlos, control-unreachable)",
		"PrivateTmp=yes":                                                         "replaced by a tmpfs on /tmp (probe tmp-private)",
		"ProtectControlGroups=yes":                                               "replaced by strict (probe cgroup-strict)",
		"BindReadOnlyPaths=-/run/systemd/resolve/resolv.conf:/etc/resolv.conf": "replaced by root's per-instance copy outside the block (probe dns)",
	}
	added := map[string]bool{
		"RootImageOptions=ro,nosuid,nodev":              true,
		"MountAPIVFS=yes":                               true,
		"TemporaryFileSystem=/tmp:mode=1777,nosuid,nodev": true,
		"ProtectControlGroups=strict":                   true,
		"TemporaryFileSystem=/dev/pts:ro":               true, // deviation 8; once Plan 6 adds it to the binary block it is kept, and Plan 6 drops this entry
	}
	for d := range bin {
		if rfs[d] {
			continue
		}
		if _, ok := dropped[d]; !ok {
			t.Errorf("binary block line %q is missing from the rootfs block and is not in the dropped table", d)
		}
	}
	for d := range dropped {
		if !bin[d] {
			t.Errorf("dropped table names %q, which the binary block no longer has; update the restatement", d)
		}
		if rfs[d] {
			t.Errorf("rootfs block still carries %q, which the table drops", d)
		}
	}
	for d := range rfs {
		if bin[d] || added[d] {
			continue
		}
		t.Errorf("rootfs block adds %q, which the restatement table does not name", d)
	}
	for d := range added {
		if !rfs[d] {
			t.Errorf("rootfs block lacks %q", d)
		}
	}
	// The egress fence is the binary block's, byte for byte.
	if !hasDirective(rootfsBlock(t, "carlos-instance-rootfs@.service"), instanceDeny) {
		t.Error("rootfs block's IPAddressDeny= differs from the binary block's")
	}
	// R11: the block itself keeps MemoryDenyWriteExecute=yes for every
	// template, the probe included. A jit release loses it only through
	// the per-start drop-in root writes (Task 5), never in a unit file.
	for _, name := range rootfsTemplates {
		if !hasDirective(rootfsBlock(t, name), "MemoryDenyWriteExecute=yes") {
			t.Errorf("%s block lacks MemoryDenyWriteExecute=yes", name)
		}
	}
}

// C3 in the unit files: every bind source a rootfs unit names is the
// instance's own two directories, the platform binary, or root's exe
// layout for that unit. Nothing from the version store, the live links or
// another instance can be bound, whatever the control service writes.
func TestRootfsTemplatesBindOnlyTheInstancesOwnAndRoots(t *testing.T) {
	t.Parallel()
	allowed := func(src, name string) bool {
		own := "%I"
		if name == "carlos-instance-rootfs-probe.service" {
			own = "_probe"
		}
		switch {
		case src == "/data/instances/"+own, src == "/run/carlos/instances/"+own, src == "/opt/carlos/carlos":
			return true
		case strings.HasPrefix(src, "/run/carlos-control/exe/"+own+"/rootfs/"):
			return true
		}
		return false
	}
	for _, name := range rootfsTemplates {
		for _, d := range directives(readUnit(t, name)) {
			for _, key := range []string{"BindPaths=", "BindReadOnlyPaths=", "RootImage="} {
				if !strings.HasPrefix(d, key) {
					continue
				}
				for _, spec := range strings.Fields(strings.TrimPrefix(d, key)) {
					src, _, _ := strings.Cut(strings.TrimPrefix(spec, "-"), ":")
					if !allowed(src, name) {
						t.Errorf("%s binds %q, outside the instance's own paths and root's exe layout", name, src)
					}
				}
			}
			if strings.Contains(d, "/opt/carlos/versions") || strings.Contains(d, "/opt/carlos/live") || strings.Contains(d, "/opt/carlos/app") {
				t.Errorf("%s names a build path: %q (the image is the app)", name, d)
			}
		}
	}
}

func TestRootfsTemplatesPerUnitLines(t *testing.T) {
	t.Parallel()
	for name, wants := range map[string][]string{
		"carlos-instance-rootfs@.service": {"Type=simple", "ExecStart=/opt/carlos/carlos instance-exec --rootfs run %I", "ExecStopPost=/opt/carlos/carlos instance-exit --rootfs run %I",
			"RootImage=/run/carlos-control/exe/%I/rootfs/run/image",
			"BindReadOnlyPaths=/run/carlos-control/exe/%I/rootfs/run/launch.json:/opt/carlos/launch.json /run/carlos-control/exe/%I/rootfs/run/resolv.conf:/etc/resolv.conf",
			"BindPaths=/data/instances/%I /run/carlos/instances/%I", "WorkingDirectory=/data/instances/%I", "StandardOutput=file:/run/carlos/logs/%I.run.sock",
			"Slice=carlos-instances-%i.slice", "Restart=no", "KillMode=mixed", "TimeoutStopSec=20", "BindsTo=carlos-edge.service",
			"Requires=data-instances.mount run-carlos-instances.mount run-carlos-logs.mount", "SuccessExitStatus=129 130 141 143", "TasksMax=256", "OOMScoreAdjust=500", "OOMPolicy=kill", "User=carlos"},
		"carlos-instance-rootfs-gen@.service":    {"Type=simple", "ExecStart=/opt/carlos/carlos instance-exec --rootfs run %I", "ExecStopPost=/opt/carlos/carlos instance-exit --rootfs run %I", "WorkingDirectory=/data/instances", "SuccessExitStatus=129 130 141 143", "Restart=no", "User=carlos"},
		"carlos-instance-rootfs-worker@.service": {"Type=simple", "ExecStart=/opt/carlos/carlos instance-exec --rootfs worker %I", "ExecStopPost=/opt/carlos/carlos instance-exit --rootfs worker %I", "WorkingDirectory=/data/instances", "SuccessExitStatus=129 130 141 143", "Restart=no", "BindsTo=carlos-edge.service", "User=carlos"},
		"carlos-instance-rootfs-cmd@.service": {"Type=oneshot", "RemainAfterExit=yes", "TimeoutStartSec=6h5m", "ExecStart=/opt/carlos/carlos instance-exec --rootfs cmd %I", "ExecStopPost=/opt/carlos/carlos instance-exit --rootfs cmd %I",
			"RootImage=/run/carlos-control/exe/%I/rootfs/cmd/image", "StandardOutput=file:/run/carlos/logs/%I.cmd.sock", "StandardError=file:/run/carlos/logs/%I.cmd-err.sock", "WorkingDirectory=/data/instances/%I", "User=carlos"},
		"carlos-instance-rootfs-probe.service": {"Type=oneshot", "ExecStart=/opt/carlos/carlos instance-probe --rootfs", "RootImage=/run/carlos-control/exe/_probe/rootfs/run/image",
			"BindPaths=/data/instances/_probe /run/carlos/instances/_probe", "StandardOutput=truncate:/run/carlos-control/rootfs-probe.out", "Slice=carlos-instances.slice", "TasksMax=64", "MemoryMax=64M", "CPUQuota=50%", "CPUWeight=50", "IOWeight=50", "User=carlos",
			"BindReadOnlyPaths=/run/carlos-control/exe/_probe/rootfs/run/launch.json:/opt/carlos/launch.json /run/carlos-control/exe/_probe/rootfs/run/resolv.conf:/etc/resolv.conf /run/carlos-control/exe/_probe/rootfs/run/box-addrs:/opt/carlos/box-addrs"},
	} {
		u := readUnit(t, name)
		for _, w := range wants {
			if !hasDirective(u, w) {
				t.Errorf("%s lacks %q", name, w)
			}
		}
		if strings.Contains(u, "ExecStopPost=+") {
			t.Errorf("%s uses ExecStopPost=+ (codex R3-2)", name)
		}
		if name == "carlos-instance-rootfs-cmd@.service" && strings.Contains(u, "\nSuccessExitStatus=") {
			t.Errorf("%s counts a signal's exit as success", name)
		}
	}
	// The compound-instance templates key nothing by their instance string
	// inside the namespace or anywhere by %i (zero-downtime plan 2 D1).
	for _, name := range []string{"carlos-instance-rootfs-gen@.service", "carlos-instance-rootfs-worker@.service"} {
		for _, d := range directives(readUnit(t, name)) {
			for _, key := range []string{"Slice=", "BindPaths=", "ReadWritePaths=", "StandardOutput=", "RootImage="} {
				if strings.HasPrefix(d, key) {
					t.Errorf("%s carries %q; it belongs in the drop-in", name, d)
				}
			}
			if strings.HasPrefix(d, "BindReadOnlyPaths=") && strings.Contains(d, "/run/carlos-control/exe") {
				t.Errorf("%s binds a per-instance source itself: %q", name, d)
			}
			if strings.Contains(d, "%i") || (strings.Contains(d, "%I") && !strings.HasPrefix(d, "ExecStart=") && !strings.HasPrefix(d, "ExecStopPost=") && !strings.HasPrefix(d, "Description=")) {
				t.Errorf("%s keys %q by its instance string", name, d)
			}
		}
	}
}
```

In `units_isolation_test.go:345`, extend the "must not be enabled" assertion with `have["carlos-instance-rootfs-probe.service"] || have["carlos-instance-rootfs@.service"]`.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `GOFLAGS=-mod=mod GOPROXY=off nice -n 19 go test ./internal/host -run 'TestRootfs' -count=1`
Expected: FAIL (`carlos-instance-rootfs@.service: open ... no such file`).

- [ ] **Step 3: Write the five units**

Start each from its binary sibling (`carlos-instance@.service`, `carlos-instance-gen@.service`, `carlos-instance-sidecar@.service` for the worker, `carlos-instance-cmd@.service`, `carlos-instance-probe.service`), apply the per-template table, replace the namespace block with the restated block (identical text in all five; write it once and paste), and remove every `app`/`live` bind. Keep the comment style of the originals; every comment that cites a design section keeps the citation and adds the rootfs spec's. Every rootfs `ExecStopPost=` passes `--rootfs` before the role, as `ExecStart=` does (`instance-exit` takes `worker` only with it; Task 6). The binary probe unit is not touched in this task.

- [ ] **Step 4: Run the units tests**

Run: `GOFLAGS=-mod=mod GOPROXY=off nice -n 19 go test ./internal/host -run 'TestRootfs|TestInstanceTemplates|TestEmbeddedUnits|TestControlUnitsShape|TestSameUIDAudit|TestNamespaceBlock|TestCmdTemplate|TestGenerationTemplate' -count=1`
Expected: PASS. `TestSameUIDAuditIsCoveredByTheTemplates` reads only `carlos-instance@.service` and keeps passing; it is deliberately not extended, since inside an image root no host tree is mounted at all (the probe's `mounts-allowlisted` is that audit's rootfs form).

- [ ] **Step 5: Mutation checks**

Each must make exactly the named test fail; revert each by hand and confirm with `git diff`.
1. Add `TemporaryFileSystem=/var/lib:ro` to the rootfs probe's block only: `TestRootfsTemplatesShareOneNamespace`.
2. Change `ProtectControlGroups=strict` to `yes` in all five: `TestRootfsNamespaceRestatesTheBinaryBlock` (an unnamed addition and a line the table drops).
3. Add `BindReadOnlyPaths=/opt/carlos/live/%I:/opt/carlos/app` to rootfs@: `TestRootfsTemplatesBindOnlyTheInstancesOwnAndRoots`.
4. Give the worker template a `Slice=carlos-instances-%i.slice`: `TestRootfsTemplatesPerUnitLines`.

- [ ] **Step 6: `systemd-analyze verify`, where the tool exists**

If `internal/host` has a test that renders the embedded units and runs `systemd-analyze verify` (grep `systemd-analyze` under `internal/host`), add the five names to its list. If not, run it here: DOCS-T1 runs Debian 13 (kernel 6.12 deb13, systemd 257), so `systemd-analyze verify --recursive-errors=no internal/host/units/carlos-instance-rootfs@.service` and the four others run locally, unprivileged. The expected output is nothing about these units but the ordinary "unit not found" for `carlos-edge.service` and the mounts. Put the command and its output in this task's report (Task 10 creates the checklist and copies it in; preflight 1.9).

- [ ] **Step 7: Commit**

```bash
git add internal/host/units internal/host/units_rootfs_test.go internal/host/units_isolation_test.go
git commit -m "units: rootfs templates and probe with the restated namespace block (rootfs apps plan 2, task 4)"
```

---

### Task 5: The control service's rootfs start path (C3, C4, C5)

**Files:**
- Create: `internal/instancectl/rootfs.go`
- Create: `internal/instancectl/rootfs_test.go`
- Modify: `internal/instancectl/server.go` (`Server` fields `:36-151`; `RunWithRegistry` `:162`; `request`/`verbShape`/`parseRequest` `:337-434`; `handleStart` `:461`; `handleStop` `:660`; `handleReset` `:701`; `handleSweep` `:722`; `Handler` `:306`; `RunProbe` `:930`)
- Modify: `internal/instancectl/gen.go:41` (a shared drop-in body), `gen.go:398` (`genUnitOfExeKey` names the rootfs gen unit for a rootfs exe dir; preflight 1.2), `cmd.go:41` (`handleCmd`'s rootfs branch), `cmd.go:117` (`handleCmdStatus` reads `runtime=rootfs`), `cmd.go:169` (`cleanCmdExe` removes the rootfs cmd layout), `client.go` (new verbs), `claimunit.go` (none: the claim launch stays binary-only, see below)
- Modify: `internal/instancectl/server_test.go:72-81` (`fakeCtl` matches the longest key; preflight 2.12)
- Modify: `internal/host/claimstop_run.go:36` (the registry view gains `HostRuntime`)
- Modify: `approved_rootfs_copy_test.go` (`rootfsCopyBuilt` gains RFS-2-C07, C08, C10, whose deck file cell is `internal/instancectl/rootfs.go`)

**Interfaces:**
- Consumes: Task 1 names; `release.ReadStagedManifest` (`versions.go:261`), `release.VersionPath`, `release.BoxPlatform`, `release.RootfsArtifactKey`, `Manifest.IsRootfs`, `Manifest.Processes`, `release.ProcessWeb`, `release.ValidWorkerName`; `instancefs.OpenBeneath`; `registry.RuntimeRootfsV1`; `ensureExe`'s `replaceLink` (`hardening.go:109`); `GenDropIn` (`gen.go:41`); `sliceTier`; `WaitCgroupEmpty`; `refuseStart`; `beginLegacyStart`/`fenceLegacyStarts` (`legacystart.go`).
- Produces:
  ```go
  // RegistryView is what the control service reads of the registry: a host's account and app, and its runtime.
  type RegistryView struct {
      HostApp     func(host string) (acct, app string, err error)
      HostRuntime func(host string) (string, error)
  }
  func RunWithRegistryView(args []string, view RegistryView)       // RunWithRegistry(args, hostApp) becomes RunWithRegistryView(args, RegistryView{HostApp: hostApp})
  // If #328 has landed first (its P2 T4 gives RunWithRegistry an egress parameter), the signature is
  // RunWithRegistryView(args, view, egress *EgressAsserter), with the one-line RunWithRegistry wrapper kept.
  // Egress is not a registry read and stays out of RegistryView (preflight 7.3).

  // Server gains:
  HostRuntime   func(host string) (string, error)   // nil refuses every rootfs start
  ProbeImage    func(dst string) error              // writes the probe's squashfs; nil skips the rootfs probe (tests of other verbs)
  RootfsProbeOut string                             // /run/carlos-control/rootfs-probe.out

  // validateStagedImage is root's check before it mounts an image into a tenant's namespace (C3, C4): the row is a rootfs row; the path is exactly release.VersionPath for the host's account and app at img.Version; the file is opened beneath the version store with no symlink; its sha256 is img.Digest (cached by identity); the root-written staged manifest is a rootfs manifest whose artifact digest is img.Digest and which declares the process (or, for a cmd with Argv, declares nothing about it). It returns the root-resolved launch.
  func (s *Server) validateStagedImage(host string, role Role, img StagedImage) (RootfsLaunch, error)
  func resolveRootfsLaunch(m *release.Manifest, host string, role Role, img StagedImage) (RootfsLaunch, error)
  // ensureRootfsExe lays out <ExeRoot>/<key>/rootfs/<role>/: image -> imagePath, launch.json (0644, O_EXCL temp + rename), resolv.conf (a copy of resolverFile()).
  func (s *Server) ensureRootfsExe(key string, role Role, imagePath string, launch RootfsLaunch) error
  func (s *Server) removeRootfsExe(key string, role Role)
  func RootfsGenDropIn(host string, n uint64, tier cgroup.Limit) string   // exactly one Slice=<SliceName(host)> line (the per-host slice #328's allow lands on)
  func WorkerDropIn(host, name string, tier cgroup.Limit) string          // exactly one Slice=<SliceName(host)> line
  // rootfsView is genView (gen.go:127) for a rootfs gen or worker unit: ONE show of the unit and its host slice,
  // "show -p Slice,RootImage,NeedDaemonReload,MemoryMax,MemoryHigh,MemorySwapMax,CPUWeight,CPUQuotaPerSecUSec,IOWeight <unit> <SliceName(host)>".
  // applied: Slice == SliceName(host), RootImage == image, NeedDaemonReload == no, and (gen only, withTier) the three memory
  // lines are the tier's; tierSet: the slice already carries every value setTier would give it (genView's rule). Any failure is a no to both.
  func (s *Server) rootfsView(ctx context.Context, host, unit, image string, tier cgroup.Limit, withTier bool) (slice string, applied, tierSet bool)
  // genUnitOfExeKey (gen.go:398) answers RootfsGenUnitNameOf(iid, n) when <ExeRoot>/<key>/rootfs/ exists, else the binary
  // GenUnitNameOf as today, so sweepGenLeftovers (gen.go:349) judges and skips a rootfs generation's exe dir by the unit that ran (preflight 1.2).
  // The JIT opt-in (R11, spec §5.11, C10): a second per-start drop-in, by unit name, for every rootfs role (run, gen, worker, cmd, and Plan 6's tty).
  const JITDropInName = "50-carlos-jit.conf"
  const JITDropIn = "# Written by carlos instance-control for one start of a release that declares jit (rootfs apps design §5.11); removed when the unit stops.\n[Service]\nMemoryDenyWriteExecute=no\n"
  // writeJITDropIn writes <DropInDir>/<unit>.d/50-carlos-jit.conf when jit, removes it otherwise. It reports whether the file's presence changed; the caller daemon-reloads when it changed OR when jitReloadOwed says a reload is owed (Astra R2 finding 1).
  func (s *Server) writeJITDropIn(unit string, jit bool) (changed bool, err error)
  // removeJITDropIn removes the unit's jit drop-in (stop, sweep, cleanCmdExe, the mismatch path). It does not daemon-reload, but a removal that deleted a file bumps s.jitRemovals, so the next rootfs start of ANY unit reloads before it starts: systemd may still hold the unit loaded with MemoryDenyWriteExecute=no (systemd.unit(5): a loaded unit's configuration changes only on reload).
  func (s *Server) removeJITDropIn(unit string)
  // The owed-reload state, under s.mu: jitRemovals counts removals that deleted a file (and mismatch-path marks); jitReloadedThrough is the count a successful daemon-reload began after; jitReloadedOnce is false until this service's first successful reload, because a restarted service cannot know what systemd has loaded.
  //   jitRemovals, jitReloadedThrough uint64; jitReloadedOnce bool
  // jitReloadOwed: !jitReloadedOnce || jitRemovals != jitReloadedThrough.
  func (s *Server) jitReloadOwed() bool
  // jitDaemonReload snapshots jitRemovals, runs daemon-reload, and on success records the snapshot as jitReloadedThrough and sets jitReloadedOnce. A removal that lands during the reload stays owed.
  func (s *Server) jitDaemonReload(ctx context.Context) error
  // startRootfsCmd is handleCmd's rootfs branch: the rootfs cmd unit's state check, root's validation, the rootfs/cmd layout, the tier rule, start --no-block and the invocation poll, all on RootfsUnitName(RoleCmd, host).
  func (s *Server) startRootfsCmd(w http.ResponseWriter, r *http.Request, req request)
  func (s *Server) ReadyRootfs() (ProbeReport, bool)
  // Client:
  func (c *Client) StartRootfs(ctx context.Context, host string, gen uint64, memoryMax int64, img StagedImage) (string, error)
  func (c *Client) StartRootfsWorker(ctx context.Context, host, name string, memoryMax int64, img StagedImage) (string, error)
  func (c *Client) StopRootfs(ctx context.Context, host string, role Role, gen uint64, worker string) error
  func (c *Client) CmdRootfs(ctx context.Context, host string, memoryMax int64, img StagedImage) (string, error)
  // CmdStatusRootfs is CmdStatus for the rootfs cmd unit: GET /cmd/{host}?invocation=&runtime=rootfs. Plan 3's cmdUnit polls through it for a rootfs row.
  func (c *Client) CmdStatusRootfs(ctx context.Context, host, invocation string) (CmdStatus, error)
  func (c *Client) ReadyRootfs(ctx context.Context) error          // nil on 204; *NotReadyError on 503 with the rootfs report
  // StartRootfs, StartRootfsWorker and CmdRootfs wrap ErrStagedImage on a 403, as the binary verbs wrap ErrStagedExe,
  // so the agent can tell "root refused before it laid anything out" from a start failure (preflight 1.8).
  ```
  Wire shape: `POST /start?host=H&role=run|worker&memory_max=N&runtime=rootfs&image=<path>&version=<v>&digest=<hex>&process=<name>[&gen=n][&worker=<name>]`; `POST /cmd?...&runtime=rootfs&image=&version=&digest=[&process=<name>]` with an optional JSON body `{"argv":[...]}` (at most 64 KiB; `process` and `argv` are exclusive, one is required); `GET /cmd/{host}?invocation=<id>&runtime=rootfs` polls the rootfs cmd unit (without `runtime` it polls the binary one, as today); `POST /stop?host=&role=run|worker|cmd&runtime=rootfs[&gen=n][&worker=<name>]`; `POST /reset` the same; `GET /ready/rootfs`. `runtime` is only ever `rootfs`. The image fields and `runtime` go together only on the **launch** verbs (`verbShape.rootfs`: `/start`, `/cmd`): `image=` without `runtime=rootfs`, or `runtime=rootfs` without `image=`, is a 400. The **termination** verbs (`verbShape.rootfsStop`: `/stop`, `/reset`) and the status poll take `runtime=rootfs` alone and answer 400 to any of `image`, `version`, `digest` or `process` (Astra R1 finding 6: the two rules were one before, and `/stop` could never have parsed). **`role=worker` is a rootfs role only**: `parseRequest` answers 400 to `role=worker` without `runtime=rootfs` on every verb (`/start`, `/seed`, `/stop`, `/reset`, `/cmd`, `GET /cmd/{host}`), before any handler runs (preflight 1.1; otherwise `POST /stop?role=worker` would name the host's binary run unit). A rootfs launch verb's `memory_max` goes through the existing `v.tier` check (`server.go:382-392`), never a parallel parser, so whatever tiers that check admits (#329's four sizes, once landed) reach rootfs verbs too (preflight 7.4). Every rootfs verb is registered through `claimAwareLegacy` (`server.go:1066`), so **on a box with host lifecycle claim control armed every rootfs verb answers 503**, as every other launch verb does; the claim launch (`ClaimUnits`; `start` at `instancectl/claimunit.go:136` refuses an executable under `LiveDir` at `:139` and knows no image) is not taught rootfs in this plan. The agent's `RootfsPlacementAllowed` reports the armed claim as RFS-2-C06 before it ever calls (Task 8), and `startRole`'s `ErrClaimIsolationUnavailable` (`containment.go:329`) stands for the rootfs path too (Task 9).

`startRootfs(w, r, req)` in order:
1. `s.HostRuntime == nil` → 403 `ErrStagedImage: this service has no registry view`. `HostRuntime(host)` must be `registry.RuntimeRootfsV1`, else 403 (RFS-2-C07's root-side form: `not starting <unit>: <host> is not a rootfs instance on this box`). A binary row can never be started from an image.
2. `rep, ok := s.ReadyRootfs(); !ok` → 503 with RFS-2-C02 and the first failing check's name. The box check that counts (spec §5.7): the probe must have passed on this boot.
3. `launch, err := s.validateStagedImage(host, role, img)` → 403 with the reason (the agent maps 403 to `ErrStagedImage`: nothing was laid out).
4. `refuseStart(disk)`; `ensureRootfsExe(key, role, img.Path, launch)` where key is `InstanceID(host)` (run, gen 0), `GenKey(host, n)` (gen), `WorkerKey(host, name)` (worker).
5. Drop-ins and the reload, with **no daemon-reload on an ordinary start** (wake latency 1 and 2c, main fef28dc5 and 236753a7; census ruling wake-latency-1: a reload is about a third of a wake on a small box; preflight 2.11, 7.13):
   - Gen or worker: write the drop-in (`RootfsGenDropIn` or `WorkerDropIn`). A worker's drop-in is written only when its bytes differ from the file on disk: worker names are reused, and rewriting identical bytes changes the mtime and makes systemd report `NeedDaemonReload=yes` for a loaded unit. (A gen's name is never reused, `gen.go:338-340`, so `writeGenDropIn`'s shape is enough there.)
   - Every role: `changed, err := writeJITDropIn(unit, launch.JIT)` (R11: present only when the root-staged manifest declares `jit`; a stale one from an earlier jit release is removed here before a non-jit start).
   - Gen or worker: one `rootfsView(ctx, host, unit, <the drop-in's RootImage path>, tier, withTier)` read, `withTier` true for a gen and false for a worker. Reload (`jitDaemonReload`) only when `!applied || changed || s.jitReloadOwed()` (Astra R2 finding 1: a cleanup path deleted a jit drop-in without a reload, so systemd may still hold `MemoryDenyWriteExecute=no` for a reused name); after a reload, read the view again and refuse 502 `not starting <unit>: its drop-in did not apply (slice "<slice>")` with the files removed when it still does not apply (`startGen`'s pattern, `gen.go:210-218`).
   - Run or cmd (template units; their only drop-in is the jit one): reload only when `changed || s.jitReloadOwed()`.
   - A failed reload is a 502, nothing starts and the reload stays owed (`gen.go:211-216`'s pattern). `jitReloadOwed()` is true once per control-service start (`!jitReloadedOnce`), so the first rootfs start after a restart reloads once; every later ordinary start does not.
6. Tier (Astra R1 finding 5): only a gen-0 **run** start sets the host slice's tier (`setTier`), as `handleStart` does for a cold instance. A generation start (`gen > 0`), a worker start and a cmd start set it only when `!s.slicePopulated(host) && !tierSet`, exactly as `startGen` (`gen.go:223`), the sidecar arm (`server.go:511`) and `handleCmd` (`cmd.go:84`) do: a populated slice may be carrying the swap's raised incumbent-plus-successor limit (`swap.go:517`, `RaiseGenParent`), and lowering it to one tier mid-overlap would OOM two healthy generations. For a gen, `tierSet` is the view's; a worker or cmd start that reads no view uses `tierSet = false`.
6a. **The #328 slot** (gap 1 of "Coordination with #328/#329"): right after the tier step and before `systemctl start`, the line `// #328: s.Egress.Assert(ctx, host) here (egress checked before the unit starts)`. Nothing else in this plan; #328 fills it and adds `TestEgressAssertedBeforeStart/rootfs-<role>` (preflight 7.5). The same marked line goes in `startRootfsCmd` at the same point.
7. `systemctl start`; then `show -p InvocationID,Slice,ControlGroup,MemoryDenyWriteExecute`: the ControlGroup must be under `/carlos.slice/carlos-instances.slice/<SliceName(host)>/` (C5: nothing the image starts escapes the host slice), and `MemoryDenyWriteExecute` must be `no` when `launch.JIT` and `yes` otherwise (C10: the effective property is checked after every start); on either mismatch the unit is stopped, waited empty, its jit drop-in removed, a reload marked owed (`jitRemovals++` even when no file was there: the loaded config was stale), and the request answered 502 naming the property, so the retry reloads.
8. On a `start` failure, `rootfsMountFailure(out string) (path string, ok bool)` looks for a path under systemd's image root, `/run/systemd/mount-rootfs/`, in a `Failed to set up mount namespacing` or `No such file or directory` line; it strips that prefix and answers the image path, and the start answers 502 with RFS-2-C10 naming it, so the agent's event line says which mount point the image lacks (Review Focus 1). Any other path (a missing bind source under `/run/carlos-control/exe`, for one) is a box fault, not the image's, and the failure is answered as a raw 502 with systemd's output, never RFS-2-C10 (preflight 2.14: "rebuild it" would send a tenant to fix the box).

`startRootfsCmd` (`handleCmd`'s branch when `req.runtime == "rootfs"`) follows `handleCmd` (`cmd.go:41-112`) on `RootfsUnitName(RoleCmd, host)`: the per-host cmd lock; the loaded-state refusal (409) and `reset-failed` on `failed`, both on the rootfs cmd unit; steps 1 to 3 above with `RoleCmd`; `ensureRootfsExe(InstanceID(host), RoleCmd, ...)`; the jit drop-in and its reload (step 5's run-or-cmd rule: `changed || jitReloadOwed()`); the tier rule of step 6 (cmd: populated slice left alone); the #328 slot (step 6a); `start --no-block`; the invocation poll of `cmd.go:94-112` on the rootfs unit; then the step-7 property check on the first `show` that returns the new invocation. `handleCmdStatus` (`cmd.go:117`) picks `RootfsUnitName(RoleCmd, host)` when the query carries `runtime=rootfs`. `cleanCmdExe(ctx, host)` (`cmd.go:169`) learns the rootfs unit: when the rootfs cmd unit is `inactive` or `failed` it removes `rootfs/cmd` under the host's exe key and the unit's jit drop-in; the binary cmd layout is handled as today.

`validateStagedImage`'s digest cache: `type imageDigests struct{ mu sync.Mutex; m map[string]digestEntry }` keyed by path, `digestEntry{dev, ino uint64; size int64; mtime time.Time; sum string}`; a hit requires all four to match the fresh `Lstat`/`Stat` of the opened fd (`unix.Fstat`); a miss hashes and stores.

`resolveRootfsLaunch`: `m.IsRootfs()` or `ErrStagedImage` (RFS-2-C07); `m.BoxArtifact(release.BoxPlatform())` present with `SHA256` equal (case-insensitive) to `img.Digest`, else refused; role `RoleRun` requires `img.Process == release.ProcessWeb` and `img.Argv == nil`; `RoleWorker` requires `release.ValidWorkerName(img.Process)` and the process declared and not `web`/`release`/`console`; `RoleCmd` requires exactly one of: `img.Process` declared and not `web` (the `release` process for Plan 3, any worker name for a one-off run of it), or `img.Argv` non-empty (an operator's `carlos run`); a `Process` not in `m.Processes` is RFS-2-C08. The launch for a declared process `p` is `RootfsLaunch{Schema: RootfsLaunchSchema, Host: host, Process: name, Argv: p.Command, Env: p.Env, WorkingDir: p.WorkingDir, Version, Digest, JIT: m.JIT}`; a declared command with an empty argv is refused. The launch for an explicit argv (Astra R1 finding 7) is `RootfsLaunch{..., Process: "cmd", Argv: img.Argv, Env: web.Env, WorkingDir: web.WorkingDir, JIT: m.JIT}` where `web` is `m.Processes[release.ProcessWeb]` (always declared on a valid manifest): a one-off command runs where and with what the app's own process runs, so `bin/rails` resolves against the image's `working_dir` and `bundle` along the image's `PATH` (the trampoline's rule, Task 6), and never from `/` or along `DefaultImagePath` when the image declared otherwise. `JIT` is read from the root-staged manifest and nowhere else (spec §5.11 "who decides"): the request has no jit field, and one that appears in the query is ignored.

`WorkerDropIn(host, name, tier)`:
```
# Written by carlos instance-control for one rootfs worker; removed when it stops (rootfs apps plan 2).
[Service]
Slice=<SliceName(host)>
BindPaths=/data/instances/<iid> /run/carlos/instances/<iid>
ReadWritePaths=/data/instances/<iid> /run/carlos/instances/<iid>
WorkingDirectory=/data/instances/<iid>
RootImage=/run/carlos-control/exe/<WorkerKey>/rootfs/worker/image
BindReadOnlyPaths=/run/carlos-control/exe/<WorkerKey>/rootfs/worker/launch.json:/opt/carlos/launch.json /run/carlos-control/exe/<WorkerKey>/rootfs/worker/resolv.conf:/etc/resolv.conf
StandardOutput=file:<WorkerLogSocket(host, name)>
```
No memory lines: a worker shares the host slice's tier (spec §5.4). `RootfsGenDropIn` is `GenDropIn`'s lines with the `BindReadOnlyPaths=` app/live line replaced by `RootImage=` plus the rootfs pair under `/run/carlos-control/exe/<GenKey>/rootfs/run/`, and the same memory lines, taken from this start's `memory_max` every time (nothing is cached, so a size #328 sets applies at the next start; gap 3); factor `GenDropIn` into a header-plus-exe-lines helper so the two cannot drift.

- [ ] **Step 1: Write the failing tests**

Create `internal/instancectl/rootfs_test.go`. Build on `fakeCtl` (`server_test.go:20`) and the server constructor the existing tests use. A fixture `rootfsFixture(t)` stages an image at `release.VersionPath(opt, "acct1", "v1", "shop")`, writes the staged manifest sibling with `release.StageManifest` from a rootfs manifest (kind rootfs, `JIT: false`, artifact digest of the image, processes `web: ["/app/serve"]` with `WorkingDir: "/app"` and `Env: {"PATH": "/app/bin:/usr/local/bundle/bin:/usr/bin", "RAILS_ENV": "production"}` (the image's own `PATH` and `WORKDIR`, as Plan 1's `ApplyImageConfig` fills them), `jobs: ["/app/jobs"]`, `release: ["/app/migrate"]` with `WorkingDir: "/app"`, `Env: {"PATH": "/app/bin:/usr/bin"}`), and gives the server `HostApp` answering `("acct1", "shop", nil)` for `shop.example.com` and `HostRuntime` answering `registry.RuntimeRootfsV1`, and `LocalAddrs` answering `172.31.7.19/32` (Task 7's probe test writes `box-addrs` from it). The fixture's `CgroupRoot` is a temp dir; `f.populate(t, populated bool)` writes `carlos.slice/carlos-instances.slice/<SliceName(host)>/cgroup.events` with `populated 1` or `populated 0`, which is what `slicePopulated` (`gen.go:105`) reads. `fakeCtl.answers` and `fakeCtl.fail` keys are leading-argument prefixes, and **`fakeCtl` now picks the longest matching key** (preflight 2.12: today it ranges over the maps with `HasPrefix` in Go's random order, `server_test.go:72-81`, so `show -p InvocationID` beside `show -p InvocationID,Slice,...` answered at random). A per-unit answer is keyed by the full `show -p ... <unit>` line. `f.answerView(t, unit, applied bool)` answers the one `rootfsView` show for a gen or worker unit (two blocks, the unit's then the slice's): `Slice`, `RootImage` and `NeedDaemonReload=no` matching when `applied`, `Slice=-.slice` when not, and the tier's memory lines. `f.warm(t)` makes one successful rootfs run start (and so the reload a fresh Server owes) and resets `f.ctl.calls`, so a later assertion sees only the start under test.

```go
func TestRootfsStartLaysOutRootsLaunchAndStartsTheRootfsUnit(t *testing.T) {
	f := rootfsFixture(t)
	f.ctl.answers["show -p InvocationID"] = "InvocationID=" + strings.Repeat("ab", 16) + "\n"
	f.ctl.answers["show -p InvocationID,Slice,ControlGroup,MemoryDenyWriteExecute"] = "InvocationID=" + strings.Repeat("ab", 16) + "\nSlice=" + SliceName(f.host) + "\nControlGroup=/carlos.slice/carlos-instances.slice/" + SliceName(f.host) + "/" + RootfsUnitName(RoleRun, f.host) + "\nMemoryDenyWriteExecute=yes\n"
	status, body := f.post(t, "/start", f.startQuery(RoleRun, release.ProcessWeb, 0))
	if status != 200 {
		t.Fatalf("start: %d %s", status, body)
	}
	unit := RootfsUnitName(RoleRun, f.host)
	f.ctl.mustHaveCall(t, "start "+unit)
	f.ctl.mustNotHaveCall(t, "start "+UnitName(RoleRun, f.host))
	dir := RootfsExeDir(f.srv.ExeRoot, provision.InstanceID(f.host), RoleRun)
	if target, err := os.Readlink(filepath.Join(dir, RootfsExeImage)); err != nil || target != f.imagePath {
		t.Errorf("image link = %q, %v", target, err)
	}
	var l RootfsLaunch
	raw, err := os.ReadFile(filepath.Join(dir, RootfsExeLaunch))
	if err != nil || json.Unmarshal(raw, &l) != nil {
		t.Fatalf("launch.json: %v", err)
	}
	if l.Schema != RootfsLaunchSchema || l.Host != f.host || l.Process != release.ProcessWeb || !reflect.DeepEqual(l.Argv, []string{"/app/serve"}) || l.Version != "v1" || !strings.EqualFold(l.Digest, f.digest) {
		t.Errorf("launch = %+v", l)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, RootfsExeResolv)); string(b) != f.resolvConf {
		t.Errorf("resolv.conf copy = %q", b)
	}
	if fi, _ := os.Stat(filepath.Join(dir, RootfsExeLaunch)); fi.Mode().Perm() != 0o644 {
		t.Errorf("launch.json mode %o", fi.Mode().Perm())
	}
}

// C4: the command comes from the root-written staged manifest and nowhere
// else. A process the manifest does not declare, a manifest that is not a
// rootfs one, an image whose digest is not the manifest's, a path that is
// not the host's own staged copy, and a row that is not a rootfs row are
// each refused with 403 before anything is laid out or started.
func TestRootfsStartRefusals(t *testing.T) {
	cases := []struct {
		name  string
		mut   func(f *rootfsFixture)
		query func(f *rootfsFixture) url.Values
		want  string
	}{
		{"undeclared process", nil, func(f *rootfsFixture) url.Values { return f.startQuery(RoleRun, "cron", 0) }, "is not a process this release declares"}, // RFS-2-C08, the table's exact text
		{"worker asked as web", nil, func(f *rootfsFixture) url.Values { return f.startQuery(RoleRun, "jobs", 0) }, "run role is web"},
		{"binary manifest", func(f *rootfsFixture) { f.restageManifest(t, func(m *release.Manifest) { m.Kind = "binary"; m.Artifacts = map[string]release.Artifact{"linux-arm64": m.Artifacts[release.RootfsArtifactKey]} }) }, nil, "is a binary, not a rootfs image"},
		{"digest not the manifest's", func(f *rootfsFixture) { f.restageManifest(t, func(m *release.Manifest) { a := m.Artifacts[release.RootfsArtifactKey]; a.SHA256 = strings.Repeat("0", 64); m.Artifacts[release.RootfsArtifactKey] = a }) }, nil, "digest"},
		{"another app's image", nil, func(f *rootfsFixture) url.Values { q := f.startQuery(RoleRun, release.ProcessWeb, 0); q.Set("image", release.VersionPath(f.srv.OptDir, "acct1", "v1", "blog")); return q }, "is not shop.example.com's staged v1"},
		{"a symlink in the path", func(f *rootfsFixture) { f.symlinkVersionDir(t) }, nil, "symlink"},
		{"not a rootfs row", func(f *rootfsFixture) { f.srv.HostRuntime = func(string) (string, error) { return "", nil } }, nil, "is not a rootfs instance on this box"},
		{"no registry view", func(f *rootfsFixture) { f.srv.HostRuntime = nil }, nil, "no registry view"},
		{"missing sibling", func(f *rootfsFixture) { os.Remove(release.StagedManifestPath(f.srv.OptDir, "acct1", "v1", "shop")) }, nil, "staged manifest"},
		{"image without runtime", nil, func(f *rootfsFixture) url.Values { q := f.startQuery(RoleRun, release.ProcessWeb, 0); q.Del("runtime"); return q }, "runtime"},
		{"runtime without image", nil, func(f *rootfsFixture) url.Values { q := f.startQuery(RoleRun, release.ProcessWeb, 0); q.Del("image"); q.Del("version"); q.Del("digest"); return q }, "image"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := rootfsFixture(t)
			if c.mut != nil {
				c.mut(f)
			}
			q := f.startQuery(RoleRun, release.ProcessWeb, 0)
			if c.query != nil {
				q = c.query(f)
			}
			status, body := f.post(t, "/start", q)
			if status != 403 && status != 400 {
				t.Fatalf("status %d, want 403 or 400: %s", status, body)
			}
			if !strings.Contains(body, c.want) {
				t.Errorf("body %q lacks %q", body, c.want)
			}
			for _, call := range f.ctl.calls {
				if strings.HasPrefix(call, "start ") || strings.HasPrefix(call, "set-property") {
					t.Errorf("systemctl %q ran after a refusal", call)
				}
			}
			if _, err := os.Stat(RootfsExeDir(f.srv.ExeRoot, provision.InstanceID(f.host), RoleRun)); err == nil {
				t.Error("exe layout written after a refusal")
			}
		})
	}
}

func TestRootfsStartRefusesWhileTheRootfsProbeHasNotPassed(t *testing.T) {
	f := rootfsFixture(t)
	f.srv.setRootfsReport(ProbeReport{Ready: false, Lines: []VerdictLine{{Check: "root-image", Verdict: "fail", Detail: "ext4"}}})
	status, body := f.post(t, "/start", f.startQuery(RoleRun, release.ProcessWeb, 0))
	if status != 503 || !strings.Contains(body, "root-image") {
		t.Fatalf("status %d body %q", status, body)
	}
	f.ctl.mustNotHaveCall(t, "start ")
}

func TestRootfsDigestIsCachedByIdentityAndRehashedOnChange(t *testing.T) {
	f := rootfsFixture(t)
	reads := f.countReads(t) // wraps the image file's open path through a counting instancefs.OpenBeneath seam on the server
	if _, err := f.srv.validateStagedImage(f.host, RoleRun, f.img(release.ProcessWeb)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.srv.validateStagedImage(f.host, RoleRun, f.img(release.ProcessWeb)); err != nil {
		t.Fatal(err)
	}
	if n := reads(); n != 1 {
		t.Errorf("the image was read %d times for two validations; the cache should make it one", n)
	}
	// A rewritten file (same size, new mtime) is hashed again and refused.
	f.rewriteImage(t, []byte(strings.Repeat("x", len(f.image))))
	if _, err := f.srv.validateStagedImage(f.host, RoleRun, f.img(release.ProcessWeb)); !errors.Is(err, ErrStagedImage) {
		t.Fatalf("changed image accepted from the cache: %v", err)
	}
}

// Preflight 2.11: a worker start whose view already applies starts with no
// daemon-reload (wake latency); one whose view does not apply reloads once,
// re-reads, and starts nothing when it still does not apply.
func TestRootfsWorkerStartWritesItsDropInAndProvesIt(t *testing.T) {
	f := rootfsFixture(t)
	f.warm(t) // the one reload a fresh Server owes is behind us
	unit := WorkerUnitName(f.host, "jobs")
	f.answerView(t, unit, true)
	f.ctl.answers["show -p InvocationID,Slice,ControlGroup,MemoryDenyWriteExecute"] = "InvocationID=" + strings.Repeat("cd", 16) + "\nSlice=" + SliceName(f.host) + "\nControlGroup=/carlos.slice/carlos-instances.slice/" + SliceName(f.host) + "/" + unit + "\nMemoryDenyWriteExecute=yes\n"
	q := f.startQuery(RoleWorker, "jobs", 0)
	q.Set("worker", "jobs")
	status, body := f.post(t, "/start", q)
	if status != 200 {
		t.Fatalf("worker start: %d %s", status, body)
	}
	got, err := os.ReadFile(filepath.Join(f.srv.DropInDir, unit+".d", DropInName))
	if err != nil || string(got) != WorkerDropIn(f.host, "jobs", cgroup.TierChildren) {
		t.Errorf("drop-in:\n%s\n%v", got, err)
	}
	f.ctl.mustHaveCallsInOrder(t, "show -p Slice,RootImage,NeedDaemonReload", "start "+unit)
	f.ctl.mustNotHaveCall(t, "daemon-reload")
	if strings.Contains(string(got), "MemoryMax=") {
		t.Error("a worker drop-in caps memory; workers share the host slice's tier")
	}
	// The drop-in that does not apply: one reload, a second look, no start.
	f2 := rootfsFixture(t)
	f2.warm(t)
	f2.answerView(t, unit, false)
	if status, _ := f2.post(t, "/start", q); status != 502 {
		t.Errorf("a drop-in that did not apply answered %d", status)
	}
	f2.ctl.mustHaveCallsInOrder(t, "show -p Slice,RootImage,NeedDaemonReload", "daemon-reload", "show -p Slice,RootImage,NeedDaemonReload")
	f2.ctl.mustNotHaveCall(t, "start "+unit)
}

// Preflight 1.1: role=worker is a rootfs role only. Through Handler(), every
// binary verb answers 400 to it and no systemctl call runs.
func TestBinaryVerbsRefuseTheWorkerRole(t *testing.T) {
	f := rootfsFixture(t)
	for _, c := range []struct{ method, path string }{{"POST", "/start"}, {"POST", "/seed"}, {"POST", "/stop"}, {"POST", "/reset"}, {"POST", "/cmd"}, {"GET", "/cmd/" + f.host}} {
		q := url.Values{"host": {f.host}, "role": {"worker"}, "worker": {"jobs"}, "memory_max": {strconv.FormatInt(cgroup.TierChildren.MemoryMax, 10)}}
		status, body := f.do(t, c.method, c.path, q) // the same request helper post/get use
		if status != 400 || !strings.Contains(body, "worker") {
			t.Errorf("%s %s role=worker: %d %s, want 400", c.method, c.path, status, body)
		}
	}
	if len(f.ctl.calls) != 0 {
		t.Errorf("systemctl ran: %v", f.ctl.calls)
	}
}

// Preflight 1.2: sweepGenLeftovers judges a rootfs generation's exe dir by
// the rootfs gen unit. A rootfs gen 2 whose stop failed (in the failed map
// under RootfsGenUnitName) keeps <ExeRoot>/<GenKey>/ whole (image link,
// launch.json, resolv.conf); the same dir with the rootfs gen unit inactive
// and its cgroup empty is removed; a binary gen dir beside it keeps today's
// behaviour.
func TestSweepKeepsAStuckRootfsGenerationsExeDir(t *testing.T)

// Preflight 2.14: only a path under systemd's image root is the image's.
func TestRootfsStartMapsOnlyImagePathsToTheImageSentence(t *testing.T) {
	f := rootfsFixture(t)
	unit := RootfsUnitName(RoleRun, f.host)
	f.ctl.fail["start "+unit] = errors.New("exit status 1")
	f.ctl.answers["start "+unit] = "Failed to set up mount namespacing: /run/carlos-control/exe/shop.example.com/rootfs/run/resolv.conf: No such file or directory\n"
	status, body := f.post(t, "/start", f.startQuery(RoleRun, release.ProcessWeb, 0))
	if status != 502 || strings.Contains(body, "the image has no") || !strings.Contains(body, "/run/carlos-control/exe") {
		t.Fatalf("a missing bind source: %d %q, want a raw 502 naming the host path", status, body)
	}
}

// C5: a unit systemd placed outside the host slice is ended, not served.
func TestRootfsStartStopsAUnitOutsideTheHostSlice(t *testing.T) {
	f := rootfsFixture(t)
	f.ctl.answers["show -p InvocationID,Slice,ControlGroup,MemoryDenyWriteExecute"] = "InvocationID=" + strings.Repeat("ab", 16) + "\nSlice=system.slice\nControlGroup=/system.slice/" + RootfsUnitName(RoleRun, f.host) + "\nMemoryDenyWriteExecute=yes\n"
	status, body := f.post(t, "/start", f.startQuery(RoleRun, release.ProcessWeb, 0))
	if status != 502 || !strings.Contains(body, "slice") {
		t.Fatalf("status %d body %q", status, body)
	}
	f.ctl.mustHaveCall(t, "stop "+RootfsUnitName(RoleRun, f.host))
}

func TestRootfsCmdTakesAProcessOrAnArgvNeverBoth(t *testing.T) {
	f := rootfsFixture(t)
	f.ctl.answers["show -p ActiveState"] = "inactive\n"
	f.ctl.answers["show -p InvocationID"] = "InvocationID=" + strings.Repeat("ef", 16) + "\n"
	// A declared process (the release process, Plan 3's caller).
	status, _ := f.post(t, "/cmd", f.cmdQuery("release", nil))
	if status != 200 {
		t.Fatalf("cmd release: %d", status)
	}
	l := f.readLaunch(t, RootfsExeDir(f.srv.ExeRoot, provision.InstanceID(f.host), RoleCmd))
	if !reflect.DeepEqual(l.Argv, []string{"/app/migrate"}) || l.WorkingDir != "/app" || l.Env["PATH"] != "/app/bin:/usr/bin" {
		t.Errorf("release launch = %+v", l)
	}
	// An operator argv (carlos run). Astra R1 finding 7: it keeps its argv
	// and inherits web's env and working_dir, so a relative command resolves
	// where the app's own process would run it (/app/bin/rails, Task 6's
	// rule) and a bare name resolves along the image's own PATH
	// (/usr/local/bundle/bin), never from / or the default path.
	f = rootfsFixture(t)
	f.ctl.answers["show -p ActiveState"] = "inactive\n"
	f.ctl.answers["show -p InvocationID"] = "InvocationID=" + strings.Repeat("ef", 16) + "\n"
	if status, _ := f.post(t, "/cmd", f.cmdQuery("", []string{"bin/rails", "db:migrate:status"})); status != 200 {
		t.Fatalf("cmd argv: %d", status)
	}
	l = f.readLaunch(t, RootfsExeDir(f.srv.ExeRoot, provision.InstanceID(f.host), RoleCmd))
	if l.Process != "cmd" || !reflect.DeepEqual(l.Argv, []string{"bin/rails", "db:migrate:status"}) {
		t.Errorf("argv launch = %+v", l)
	}
	if l.WorkingDir != "/app" || l.Env["PATH"] != "/app/bin:/usr/local/bundle/bin:/usr/bin" || l.Env["RAILS_ENV"] != "production" {
		t.Errorf("an explicit argv did not inherit web's working_dir and env: %+v", l)
	}
	f.ctl.mustHaveCall(t, "start --no-block "+RootfsUnitName(RoleCmd, f.host))
	f.ctl.mustNotHaveCall(t, "start --no-block "+UnitName(RoleCmd, f.host))
	for _, bad := range []struct {
		process string
		argv    []string
	}{{"", nil}, {"release", []string{"x"}}, {release.ProcessWeb, nil}} {
		f := rootfsFixture(t)
		if status, _ := f.post(t, "/cmd", f.cmdQuery(bad.process, bad.argv)); status != 400 && status != 403 {
			t.Errorf("cmd process=%q argv=%v answered %d", bad.process, bad.argv, status)
		}
	}
}

func TestRootfsStartMapsAMissingMountPointToItsPath(t *testing.T) {
	f := rootfsFixture(t)
	f.ctl.fail["start "+RootfsUnitName(RoleRun, f.host)] = errors.New("exit status 1")
	f.ctl.answers["start "+RootfsUnitName(RoleRun, f.host)] = "Job for carlos-instance-rootfs@shop.example.com.service failed. See \"systemctl status\" ... Failed to set up mount namespacing: /run/systemd/mount-rootfs/etc/resolv.conf: No such file or directory\n"
	status, body := f.post(t, "/start", f.startQuery(RoleRun, release.ProcessWeb, 0))
	if status != 502 || !strings.Contains(body, "/etc/resolv.conf") || !strings.Contains(body, "the image has no") {
		t.Fatalf("status %d body %q", status, body)
	}
}

func TestRootfsSweepCoversTheRootfsTemplatesAndTheirFiles(t *testing.T) {
	f := rootfsFixture(t)
	w := WorkerUnitName(f.host, "jobs")
	g := RootfsGenUnitName(f.host, 2)
	f.ctl.answers["list-units"] = RootfsUnitName(RoleRun, f.host) + " loaded active running\n" + w + " loaded active running\n" + g + " loaded failed failed\n"
	f.ctl.answers["list-jobs"] = ""
	f.ctl.answers["show -p ActiveState"] = "inactive\n"
	// Worker and generation exe directories, planted as a start would.
	for _, key := range []string{WorkerKey(f.host, "jobs"), GenKey(f.host, 2)} {
		if err := os.MkdirAll(filepath.Join(f.srv.ExeRoot, key, RootfsExeDirName), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	status, body := f.post(t, "/sweep", nil)
	if status != 200 {
		t.Fatalf("sweep: %d %s", status, body)
	}
	for _, unit := range []string{RootfsUnitName(RoleRun, f.host), w, g} {
		f.ctl.mustHaveCall(t, "stop "+unit)
	}
	for _, key := range []string{WorkerKey(f.host, "jobs"), GenKey(f.host, 2)} {
		if _, err := os.Stat(filepath.Join(f.srv.ExeRoot, key)); err == nil {
			t.Errorf("exe directory %s survived the sweep", key)
		}
	}
	// Review Focus 4: the list-units glob must name the rootfs prefixes.
	for _, call := range f.ctl.calls {
		if strings.HasPrefix(call, "list-units") {
			for _, p := range []string{UnitPrefixRootfs, UnitPrefixRootfsGen, UnitPrefixRootfsWorker, UnitPrefixRootfsCmd} {
				if !strings.Contains(call, p+"*.service") {
					t.Errorf("sweep does not list %s", p)
				}
			}
		}
	}
}

// Astra R1 finding 6: a termination verb carries runtime=rootfs and no
// image, and the parser takes it; an image on a termination verb is a 400.
func TestRootfsStopPicksTheRootfsUnit(t *testing.T) {
	f := rootfsFixture(t)
	for _, c := range []struct {
		role   Role
		worker string
		gen    string
		unit   string
	}{{RoleRun, "", "", RootfsUnitName(RoleRun, f.host)}, {RoleWorker, "jobs", "", WorkerUnitName(f.host, "jobs")}, {RoleCmd, "", "", RootfsUnitName(RoleCmd, f.host)}, {RoleRun, "", "3", RootfsGenUnitName(f.host, 3)}} {
		q := url.Values{"host": {f.host}, "role": {string(c.role)}, "runtime": {"rootfs"}}
		if c.worker != "" {
			q.Set("worker", c.worker)
		}
		if c.gen != "" {
			q.Set("gen", c.gen)
		}
		for _, verb := range []string{"/stop", "/reset"} {
			if status, body := f.post(t, verb, q); status != 204 {
				t.Errorf("%s %s: %d %s", verb, c.unit, status, body)
			}
		}
		f.ctl.mustHaveCall(t, "stop "+c.unit)
		f.ctl.mustHaveCall(t, "reset-failed "+c.unit)
		f.ctl.mustNotHaveCall(t, "stop "+UnitName(c.role, f.host))
		withImage := url.Values{}
		for k, v := range q {
			withImage[k] = v
		}
		withImage.Set("image", f.imagePath)
		if status, body := f.post(t, "/stop", withImage); status != 400 || !strings.Contains(body, "image") {
			t.Errorf("stop with an image: %d %s, want 400", status, body)
		}
	}
	// A stopped rootfs cmd unit loses its layout and its jit drop-in.
	f.ctl.answers["show -p ActiveState "+RootfsUnitName(RoleCmd, f.host)] = "inactive\n"
	f.post(t, "/stop", url.Values{"host": {f.host}, "role": {"cmd"}, "runtime": {"rootfs"}})
	if _, err := os.Stat(RootfsExeDir(f.srv.ExeRoot, provision.InstanceID(f.host), RoleCmd)); err == nil {
		t.Error("rootfs/cmd layout survived the stop")
	}
}

// Astra R1 finding 1, control side: with the ROOTFS cmd unit running under
// invocation X and the binary cmd unit inactive under another, the status
// poll with runtime=rootfs reports running, the poll without it reports
// gone (it is the binary unit's), and the stop with runtime=rootfs ends the
// rootfs unit. All through the real handler and the real parser.
func TestRootfsCmdStatusAndStopFollowTheRootfsUnit(t *testing.T) {
	f := rootfsFixture(t)
	x, y := strings.Repeat("ab", 16), strings.Repeat("cd", 16)
	fields := "show -p InvocationID,ActiveState,SubState,Result,ExecMainStatus,ExecMainCode "
	f.ctl.answers[fields+RootfsUnitName(RoleCmd, f.host)] = "InvocationID=" + x + "\nActiveState=active\nSubState=running\nResult=success\nExecMainStatus=0\nExecMainCode=0\n"
	f.ctl.answers[fields+UnitName(RoleCmd, f.host)] = "InvocationID=" + y + "\nActiveState=inactive\nSubState=dead\nResult=success\nExecMainStatus=0\nExecMainCode=exited\n"
	f.srv.cmdWaitBound = 50 * time.Millisecond // the long-poll bound, shrunk (the server's existing test seam)
	var st CmdStatus
	status := f.get(t, "/cmd/"+f.host, url.Values{"invocation": {x}, "runtime": {"rootfs"}}, &st)
	if status != 200 || st.State != CmdRunning {
		t.Fatalf("rootfs poll: %d %+v, want running", status, st)
	}
	status = f.get(t, "/cmd/"+f.host, url.Values{"invocation": {x}}, &st)
	if status != 200 || st.State != CmdGone {
		t.Fatalf("binary poll of a rootfs invocation: %d %+v, want gone (it is another unit)", status, st)
	}
	if status := f.get(t, "/cmd/"+f.host, url.Values{"invocation": {x}, "runtime": {"rootfs"}, "image": {f.imagePath}}, &st); status != 400 {
		t.Errorf("a status poll with an image answered %d", status)
	}
	if status, body := f.post(t, "/stop", url.Values{"host": {f.host}, "role": {"cmd"}, "runtime": {"rootfs"}}); status != 204 {
		t.Fatalf("stop: %d %s", status, body)
	}
	f.ctl.mustHaveCall(t, "stop "+RootfsUnitName(RoleCmd, f.host))
	f.ctl.mustNotHaveCall(t, "stop "+UnitName(RoleCmd, f.host))
}

// Astra R1 finding 5: a generation, worker or cmd start never lowers a
// populated host slice (the swap may have raised it for the overlap); a
// gen-0 run start always sets it.
func TestRootfsGenStartLeavesAPopulatedSliceAlone(t *testing.T) {
	setsTier := func(calls []string) bool {
		for _, c := range calls {
			if strings.HasPrefix(c, "set-property") && strings.Contains(c, "MemoryMax=") {
				return true
			}
		}
		return false
	}
	genAnswers := func(f *rootfsFixture, unit string) {
		f.answerView(t, unit, true) // the slice block does NOT carry the tier, so tierSet is false
		f.ctl.answers["show -p InvocationID,Slice,ControlGroup,MemoryDenyWriteExecute"] = "InvocationID=" + strings.Repeat("ab", 16) + "\nSlice=" + SliceName(f.host) + "\nControlGroup=/carlos.slice/carlos-instances.slice/" + SliceName(f.host) + "/" + unit + "\nMemoryDenyWriteExecute=yes\n"
	}
	// Populated: the generation start leaves the limit alone.
	f := rootfsFixture(t)
	f.populate(t, true)
	genAnswers(f, RootfsGenUnitName(f.host, 2))
	if status, body := f.post(t, "/start", f.startQuery(RoleRun, release.ProcessWeb, 2)); status != 200 {
		t.Fatalf("gen start: %d %s", status, body)
	}
	if setsTier(f.ctl.calls) {
		t.Error("a generation start lowered a populated slice's limit (the swap's raised parent)")
	}
	// Cold: the generation start sets it, as startGen does.
	f = rootfsFixture(t)
	f.populate(t, false)
	genAnswers(f, RootfsGenUnitName(f.host, 2))
	if status, _ := f.post(t, "/start", f.startQuery(RoleRun, release.ProcessWeb, 2)); status != 200 || !setsTier(f.ctl.calls) {
		t.Error("a generation start on a cold slice did not set the tier")
	}
	// Populated, gen 0: a run start sets it (a cold instance's own start).
	f = rootfsFixture(t)
	f.populate(t, true)
	f.ctl.answers["show -p InvocationID,Slice,ControlGroup,MemoryDenyWriteExecute"] = "InvocationID=" + strings.Repeat("ab", 16) + "\nSlice=" + SliceName(f.host) + "\nControlGroup=/carlos.slice/carlos-instances.slice/" + SliceName(f.host) + "/" + RootfsUnitName(RoleRun, f.host) + "\nMemoryDenyWriteExecute=yes\n"
	if status, _ := f.post(t, "/start", f.startQuery(RoleRun, release.ProcessWeb, 0)); status != 200 || !setsTier(f.ctl.calls) {
		t.Error("a gen-0 run start did not set the tier")
	}
}

// R11, C10: a release that declares jit starts without
// MemoryDenyWriteExecute through root's per-start drop-in, in every role;
// one that does not keeps the line, and a stale jit drop-in is removed
// before its start. Each case first makes one successful start (f.warm), so
// the fresh Server's owed reload is spent and the daemon-reload asserted
// below is the one the changed jit file causes (preflight 2.13).
func TestRootfsJITReleaseStartsWithoutMDWEAndANonJITWithIt(t *testing.T) {
	for _, role := range []struct {
		name  string
		start func(f *rootfsFixture) (int, string)
		unit  func(f *rootfsFixture) string
	}{
		{"run", func(f *rootfsFixture) (int, string) { return f.post(t, "/start", f.startQuery(RoleRun, release.ProcessWeb, 0)) }, func(f *rootfsFixture) string { return RootfsUnitName(RoleRun, f.host) }},
		{"gen", func(f *rootfsFixture) (int, string) { return f.post(t, "/start", f.startQuery(RoleRun, release.ProcessWeb, 2)) }, func(f *rootfsFixture) string { return RootfsGenUnitName(f.host, 2) }},
		{"worker", func(f *rootfsFixture) (int, string) { q := f.startQuery(RoleWorker, "jobs", 0); q.Set("worker", "jobs"); return f.post(t, "/start", q) }, func(f *rootfsFixture) string { return WorkerUnitName(f.host, "jobs") }},
		{"cmd", func(f *rootfsFixture) (int, string) { return f.post(t, "/cmd", f.cmdQuery("release", nil)) }, func(f *rootfsFixture) string { return RootfsUnitName(RoleCmd, f.host) }},
	} {
		for _, jit := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/jit=%v", role.name, jit), func(t *testing.T) {
				f := rootfsFixture(t)
				f.warm(t)
				f.restageManifest(t, func(m *release.Manifest) { m.JIT = jit })
				unit := role.unit(f)
				// A stale drop-in from an earlier jit release of this app.
				if !jit {
					f.plantJITDropIn(t, unit)
				}
				f.answerStart(t, unit, jit) // show answers for the role, MemoryDenyWriteExecute = no when jit
				if status, body := role.start(f); status != 200 {
					t.Fatalf("start: %d %s", status, body)
				}
				_, err := os.Stat(filepath.Join(f.srv.DropInDir, unit+".d", JITDropInName))
				if jit && err != nil {
					t.Errorf("jit release: no %s for %s", JITDropInName, unit)
				}
				if !jit && err == nil {
					t.Errorf("non-jit release: %s left for %s", JITDropInName, unit)
				}
				if jit {
					if got, _ := os.ReadFile(filepath.Join(f.srv.DropInDir, unit+".d", JITDropInName)); string(got) != JITDropIn {
						t.Errorf("jit drop-in:\n%s", got)
					}
				}
				f.ctl.mustHaveCallsInOrder(t, "daemon-reload", "start")
				l := f.readLaunch(t, RootfsExeDir(f.srv.ExeRoot, f.keyFor(role.name), roleOf(role.name)))
				if l.JIT != jit {
					t.Errorf("launch.json jit = %v", l.JIT)
				}
			})
		}
	}
}

// C10: the effective property is checked after every start; a unit whose
// MemoryDenyWriteExecute does not match the release's jit is stopped and
// the start answered 502, in both directions.
func TestRootfsJITMismatchStopsTheUnit(t *testing.T) {
	for _, c := range []struct {
		jit       bool
		effective string
	}{{true, "yes"}, {false, "no"}} {
		f := rootfsFixture(t)
		f.restageManifest(t, func(m *release.Manifest) { m.JIT = c.jit })
		unit := RootfsUnitName(RoleRun, f.host)
		f.ctl.answers["show -p InvocationID,Slice,ControlGroup,MemoryDenyWriteExecute"] = "InvocationID=" + strings.Repeat("ab", 16) + "\nSlice=" + SliceName(f.host) + "\nControlGroup=/carlos.slice/carlos-instances.slice/" + SliceName(f.host) + "/" + unit + "\nMemoryDenyWriteExecute=" + c.effective + "\n"
		status, body := f.post(t, "/start", f.startQuery(RoleRun, release.ProcessWeb, 0))
		if status != 502 || !strings.Contains(body, "MemoryDenyWriteExecute") {
			t.Fatalf("jit=%v effective=%s: %d %s", c.jit, c.effective, status, body)
		}
		f.ctl.mustHaveCall(t, "stop "+unit)
		if _, err := os.Stat(filepath.Join(f.srv.DropInDir, unit+".d", JITDropInName)); err == nil {
			t.Error("the jit drop-in survived a stopped start")
		}
	}
}

// Spec §5.11 "who decides": jit comes from the root-staged manifest and
// nowhere else. A jit field in the query or in the tenant's launch file
// changes nothing.
func TestRootfsJITComesOnlyFromTheStagedManifest(t *testing.T) {
	f := rootfsFixture(t) // manifest: jit false
	unit := RootfsUnitName(RoleRun, f.host)
	f.answerStart(t, unit, false)
	q := f.startQuery(RoleRun, release.ProcessWeb, 0)
	q.Set("jit", "1")
	if status, body := f.post(t, "/start", q); status != 200 {
		t.Fatalf("start: %d %s", status, body)
	}
	if _, err := os.Stat(filepath.Join(f.srv.DropInDir, unit+".d", JITDropInName)); err == nil {
		t.Error("a query field turned jit on")
	}
	if l := f.readLaunch(t, RootfsExeDir(f.srv.ExeRoot, provision.InstanceID(f.host), RoleRun)); l.JIT {
		t.Error("launch.json says jit for a manifest that does not")
	}
}

// Astra R2 finding 1: cleanup deletes the jit drop-in without a reload, so
// the next non-jit start of the same unit name finds nothing to remove.
// systemd keeps the unit loaded with MemoryDenyWriteExecute=no until a
// reload (systemd.unit(5)); without one the post-start check would stop a
// healthy non-jit release. f.loadedJIT models exactly that: the effective
// property changes only on daemon-reload.
func TestRootfsNonJITStartAfterJITCleanupReloads(t *testing.T) {
	for _, role := range []string{"run", "worker", "cmd"} {
		t.Run(role, func(t *testing.T) {
			f := rootfsFixture(t)
			f.loadedJIT(t)
			unit := f.unitFor(role)
			f.restageManifest(t, func(m *release.Manifest) { m.JIT = true })
			if status, body := f.startRole(t, role); status != 200 {
				t.Fatalf("jit start: %d %s", status, body)
			}
			f.ctl.answers["show -p ActiveState "+unit] = "inactive\n"
			if status, body := f.stopRole(t, role); status != 204 {
				t.Fatalf("stop: %d %s", status, body)
			}
			if _, err := os.Stat(filepath.Join(f.srv.DropInDir, unit+".d", JITDropInName)); err == nil {
				t.Fatal("the stop left the jit drop-in")
			}
			mark := len(f.ctl.calls)
			f.restageManifest(t, func(m *release.Manifest) { m.JIT = false })
			if status, body := f.startRole(t, role); status != 200 {
				t.Fatalf("non-jit start after cleanup: %d %s (it started on the cached jit setting)", status, body)
			}
			f.ctl.mustHaveCallsInOrderFrom(t, mark, "daemon-reload", "start "+unit)
		})
	}
}

// The owed reload is cleared only by a reload that succeeds. After a jit
// start and its stop: daemon-reload fails once, so the non-jit start answers
// 502 and no "start" follows; the next start reloads and answers 200. A new
// Server over the same DropInDir and the same loaded model (a restarted
// control service) reloads before its first rootfs start although no file
// changed.
func TestRootfsJITReloadStaysOwedUntilItSucceeds(t *testing.T)

func TestRootfsVerbsAnswer503UnderClaimControl(t *testing.T) {
	f := rootfsFixture(t)
	f.srv.ClaimStop = http.NotFoundHandler()
	for _, path := range []string{"/start", "/stop", "/cmd"} {
		if status, _ := f.post(t, path, f.startQuery(RoleRun, release.ProcessWeb, 0)); status != 503 {
			t.Errorf("%s under claim control answered %d", path, status)
		}
	}
	f.ctl.mustNotHaveCall(t, "start ")
}

// Astra R1 finding 6: every client verb reaches the REAL parser. The
// client is wired to f.srv.Handler() over httptest (as newClient wires the
// existing client tests, client_test.go:16), so a verb whose query the
// parser refuses fails here, not on a box. Preflight 1.8: a 403 from root
// (here, a digest the manifest does not name) comes back from StartRootfs,
// StartRootfsWorker and CmdRootfs as an error that errors.Is
// ErrStagedImage; add that assertion for each of the three after the
// successful calls below.
func TestClientRootfsVerbsReachTheRealParser(t *testing.T) {
	f := rootfsFixture(t)
	f.answerStart(t, RootfsUnitName(RoleRun, f.host), false)
	c := f.client(t) // *Client over httptest.NewServer(f.srv.Handler())
	ctx := context.Background()
	if _, err := c.StartRootfs(ctx, f.host, 0, cgroup.TierChildren.MemoryMax, f.img(release.ProcessWeb)); err != nil {
		t.Fatalf("StartRootfs: %v", err)
	}
	for _, c2 := range []struct {
		role   Role
		gen    uint64
		worker string
		unit   string
	}{{RoleRun, 0, "", RootfsUnitName(RoleRun, f.host)}, {RoleRun, 3, "", RootfsGenUnitName(f.host, 3)}, {RoleWorker, 0, "jobs", WorkerUnitName(f.host, "jobs")}, {RoleCmd, 0, "", RootfsUnitName(RoleCmd, f.host)}} {
		if err := c.StopRootfs(ctx, f.host, c2.role, c2.gen, c2.worker); err != nil {
			t.Errorf("StopRootfs(%s, %d, %q): %v", c2.role, c2.gen, c2.worker, err)
		}
		f.ctl.mustHaveCall(t, "stop "+c2.unit)
	}
	f.ctl.answers["show -p ActiveState"] = "inactive\n"
	f.ctl.answers["show -p InvocationID"] = "InvocationID=" + strings.Repeat("ef", 16) + "\n"
	inv, err := c.CmdRootfs(ctx, f.host, cgroup.TierChildren.MemoryMax, StagedImage{Path: f.imagePath, Version: "v1", Digest: f.digest, Argv: []string{"bin/rails", "db:migrate:status"}})
	if err != nil || inv == "" {
		t.Fatalf("CmdRootfs: %q %v", inv, err)
	}
	f.ctl.answers["show -p InvocationID,ActiveState,SubState,Result,ExecMainStatus,ExecMainCode "+RootfsUnitName(RoleCmd, f.host)] = "InvocationID=" + inv + "\nActiveState=inactive\nSubState=dead\nResult=success\nExecMainStatus=0\nExecMainCode=exited\n"
	if st, err := c.CmdStatusRootfs(ctx, f.host, inv); err != nil || st.State != CmdDone {
		t.Errorf("CmdStatusRootfs = %+v, %v", st, err)
	}
	// ReadyRootfs: nil on 204, *NotReadyError carrying the report on 503
	// (mirror TestClientReadyIsNilOn204AndCarriesTheReportOn503).
	if err := c.ReadyRootfs(ctx); err != nil {
		t.Errorf("ReadyRootfs with both probes green: %v", err)
	}
	f.srv.setRootfsReport(ProbeReport{Ready: false, Lines: []VerdictLine{{Check: "root-image", Verdict: "fail"}}})
	var nr *NotReadyError
	if err := c.ReadyRootfs(ctx); !errors.As(err, &nr) || len(nr.Report.Lines) == 0 {
		t.Errorf("ReadyRootfs with a failing rootfs probe: %v", err)
	}
}
```

Write `rootfsFixture` with the helpers the tests name (`post`, `get`, `do` (the request both use, any method), `client`, `startQuery`, `cmdQuery`, `img`, `restageManifest`, `symlinkVersionDir`, `rewriteImage`, `countReads`, `readLaunch`, `setRootfsReport`, `populate`, `warm`, `answerView`, `plantJITDropIn`, `answerStart` (the `show` answers one role's start path reads: the `rootfsView` show for a gen or worker, applied, and the post-start show, with `MemoryDenyWriteExecute=no` when asked for jit), `loadedJIT` (Astra R2 finding 1: a `fakeCtl.dynamic func(args []string) (string, bool)` hook, consulted before `answers`; add the field if absent. On `daemon-reload` it snapshots, per unit, whether `<DropInDir>/<unit>.d/50-carlos-jit.conf` exists; the post-start `show -p InvocationID,Slice,ControlGroup,MemoryDenyWriteExecute <unit>` answers `MemoryDenyWriteExecute=no` when that unit's last snapshot had the file and `yes` otherwise, so a unit not reloaded keeps its loaded setting), `unitFor`/`startRole`/`stopRole` (one role's unit, its start request and its `runtime=rootfs` stop), `keyFor`/`roleOf` (the exe key and role for `run`, `gen`, `worker`, `cmd`), and `mustHaveCall`/`mustNotHaveCall`/`mustHaveCallsInOrder`/`mustHaveCallsInOrderFrom` (the same, over `calls[from:]`) on `fakeCtl` if they do not exist). `countReads` needs one seam: `Server.openBeneath func(dir, name string, flag int, perm os.FileMode) (*os.File, error)` defaulting to `instancefs.OpenBeneath`. If `Server` has no shrinkable long-poll bound (`cmdWaitBound` above is a placeholder name), use the seam `cmdWait()` already reads (`cmd.go`, grep `cmdWait`).

`fakeCtl` (`server_test.go:20`, matching at `:72-81`) changes in two ways, both test-only: it picks the **longest** matching key in `fail` and in `answers` (deterministic; no existing test can depend on a random pick, preflight 2.12), and when a `fail` key matches it returns the longest-matching `answers` value as the output with the error (today it returns `""`, so `TestRootfsStartMapsAMissingMountPointToItsPath` could never see systemd's text). After this change alone, before any rootfs code, run the existing tests that use `fakeCtl` (`nice -n 19 go test ./internal/instancectl -run 'TestStart|TestStop|TestReset|TestCmd|TestGen|TestSweep|TestProbe|TestAllow|TestSeed|TestSidecar|TestClaim' -count=1`) to show it breaks nothing.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `GOFLAGS=-mod=mod GOPROXY=off nice -n 19 go test ./internal/instancectl -run 'TestRootfs|TestClientRootfs|TestBinaryVerbsRefuseTheWorkerRole|TestSweepKeepsAStuckRootfs' -count=1`
Expected: FAIL to build (`undefined: RegistryView`, `validateStagedImage`, ...).

- [ ] **Step 3: Implement the control service's rootfs path**

In `rootfs.go`: the functions in the Interfaces block, `startRootfs`, `rootfsMountFailure`, the digest cache, the rootfs report fields (`rootfsReport ProbeReport`, `rootfsProbed bool` under `s.mu`) and `ReadyRootfs` (ready iff the binary report is ready, the rootfs report is ready, and `ExeCurrent` passes; a 503 body is the rootfs report, with a synthetic `{Check: "nested", Verdict: "fail", Detail: "<first failing binary line>"}` prepended when the binary probe is the reason). `handleReadyRootfs` mirrors `handleReady` (`server.go:822`) including the `BuildHeader`.

In `server.go`: `request` gains `runtime string`, `worker string`, `image StagedImage`; `verbShape` gains `rootfs bool` (the launch verbs `/start` and `/cmd`: `runtime=rootfs` and the image fields come together or not at all), `rootfsStop bool` (`/stop`, `/reset` and `GET /cmd/{host}`: `runtime=rootfs` alone; `image`, `version`, `digest` or `process` is a 400) and `worker bool`; `parseRequest` (`server.go:361`) reads `runtime`, `image`/`version`/`digest`/`process`, `worker` (only with `role=worker`, `release.ValidWorkerName`), refuses `role=worker` without `runtime=rootfs` with a 400 on every verb, applies the two rules above, reads a rootfs launch's `memory_max` through the same `v.tier` branch as a binary one, and for `/cmd` decodes the optional JSON body into `req.image.Argv` (`http.MaxBytesReader` 64 KiB). `handleStart`: after `parseRequest`, `if req.runtime == "rootfs" { s.startRootfs(w, r, req); return }` (roles for rootfs: run, worker; a worker without `worker=` is 400). `handleCmd` (`cmd.go:41`): after `parseRequest`, `if req.runtime == "rootfs" { s.startRootfsCmd(w, r, req); return }`. `handleCmdStatus` (`cmd.go:117`): `unit := UnitName(RoleCmd, host)`, or `RootfsUnitName(RoleCmd, host)` when the query carries `runtime=rootfs` (parsed through the `rootfsStop` rule). `handleStop`/`handleReset`: with `runtime=rootfs` the unit is `RootfsUnitName`, `RootfsGenUnitName` or `WorkerUnitName`; the `RoleRun` legacy fence (`fenceLegacyStarts`) runs for the rootfs run unit too (same host, same semantics); a stopped rootfs cmd removes `rootfs/cmd` and its jit drop-in (`cleanCmdExe` learns the rootfs unit), a stopped worker removes its key directory and jit drop-in, a stopped gen removes its files (`removeGenFiles` learns `ParseRootfsGenUnitName`; the `.d` directory it removes holds the jit drop-in too), a stopped rootfs run unit removes its jit drop-in. `handleSweep` lists the four rootfs prefixes too and, per swept unit, removes rootfs files by kind (`IsRootfsUnit`) and the unit's jit drop-in; `sweepGenLeftovers` (`gen.go:349`) checks rootfs-gen drop-ins as well, maps each `GenKey` dir to its unit through `genUnitOfExeKey` (which now answers the rootfs gen unit when `<key>/rootfs/` exists, so the `failed` map, keyed by the rootfs unit's name, is honoured), and gains a sibling pass over `ExeRoot` for `ParseWorkerKey` directories whose unit is inactive or failed with an empty cgroup. `Handler` registers `GET /ready/rootfs` (not claim-aware, like `/ready`). `RunProbe` runs the rootfs probe after the binary one (Task 7 fills it in; here, leave `runRootfsProbe` as a stub that records "not yet run"). `RunWithRegistryView` replaces `RunWithRegistry`'s body; keep `RunWithRegistry` as a one-line wrapper so `internal/host/claimstop_run.go:36` compiles, then change that caller to pass a view whose `HostRuntime` reads `rt.Runtime` from the registry (beside `instanceRegistryHostApp`).

In `rootfs.go` for R11: `writeJITDropIn` is `writeGenDropIn`'s shape (`gen.go:60-69`: mkdir `<unit>.d`, temp file, rename) with `JITDropInName` and the fixed `JITDropIn` body when `jit` (skipping the write when the file already holds those bytes), and `os.Remove` of that one file when not (never the directory, which a gen or worker drop-in shares); it reports whether the file's presence or bytes changed. `removeJITDropIn` bumps `s.jitRemovals` when its `os.Remove` deleted a file (never on `ErrNotExist`). `startRootfs` and `startRootfsCmd` call `writeJITDropIn`, then follow step 5's reload rule, before `start`, and read `MemoryDenyWriteExecute` in the same `show` as `ControlGroup`; the mismatch path is the C5 path (`stop`, `WaitCgroupEmpty`, `removeJITDropIn`, 502 `not serving <unit>: MemoryDenyWriteExecute is <got>, the release's jit is <jit>`). The probe units never get the drop-in: `runRootfsProbe` and `RunProbe` do not call `writeJITDropIn`, and Task 7's `mdwe` check proves the line from inside.

In `client.go`: the six verbs (`CmdStatusRootfs` is `CmdStatus`'s body with `runtime=rootfs` in the query; the three launch verbs wrap `ErrStagedImage` on a 403 as the binary verbs wrap `ErrStagedExe`); `ReadyRootfs` is `Ready`'s body against `RootfsReadyPath`.

In `gen.go`: `GenDropIn` becomes `genDropInHeader(host, tier) + exeLines` with `RootfsGenDropIn` supplying the rootfs lines; `genUnitOfExeKey` as the Interfaces block says.

Copy (RFS-2-C07, C08, C10): the literals live in `internal/instancectl/rootfs.go`, exactly the deck's text (`<process>` and `<path>` are `%s`); add the three ids to `rootfsCopyBuilt` under a `// Plan 2 Task 5: the control service's rootfs start (internal/instancectl/rootfs.go)` comment. C02's 503 form is written here too, but its deck cell names `internal/host/rootfsplacement.go` (Task 8 adds the id); keep this copy's text identical.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `GOFLAGS=-mod=mod GOPROXY=off nice -n 19 go test ./internal/instancectl ./internal/host -run 'TestRootfs|TestClient|TestStart|TestStop|TestReset|TestSweep|TestCmd|TestGen|TestClaimStop|TestBinaryVerbsRefuseTheWorkerRole|TestParseRequest' -count=1 && GOFLAGS=-mod=mod GOPROXY=off nice -n 19 go test . -run 'TestRootfsBuiltCopy|TestRootfsCopy' -count=1`
Expected: PASS (every existing server test still green: binary requests carry no `runtime` and take the old paths unchanged; the copy gate finds C07, C08 and C10 in `internal/instancectl/rootfs.go`).

- [ ] **Step 5: Mutation checks**

1. Make `resolveRootfsLaunch` skip the `IsRootfs` check: `TestRootfsStartRefusals/binary manifest` fails.
2. Make `validateStagedImage` compare `img.Path` with `strings.HasPrefix(path, versions)` instead of equality: `another app's image` fails.
3. Drop the `ControlGroup` check: `TestRootfsStartStopsAUnitOutsideTheHostSlice` fails.
4. Drop `HostRuntime` from `startRootfs`: `not a rootfs row` fails.
5. Make `handleCmdStatus` ignore `runtime`: `TestRootfsCmdStatusAndStopFollowTheRootfsUnit` fails (the rootfs poll reports gone).
6. Make a gen start call `setTier` unconditionally: `TestRootfsGenStartLeavesAPopulatedSliceAlone` fails.
7. Make the argv branch leave `Env` and `WorkingDir` empty: `TestRootfsCmdTakesAProcessOrAnArgvNeverBoth` fails on the inherited `working_dir`.
8. Drop the `MemoryDenyWriteExecute` comparison: `TestRootfsJITMismatchStopsTheUnit` fails. Read `jit` from the query instead of the manifest: `TestRootfsJITComesOnlyFromTheStagedManifest` fails.
9. Reload only when `writeJITDropIn` reports a change (drop `jitReloadOwed()`): `TestRootfsNonJITStartAfterJITCleanupReloads` fails with a 502 naming `MemoryDenyWriteExecute`. Clear the owed state before the reload instead of after it succeeds: `TestRootfsJITReloadStaysOwedUntilItSucceeds` fails.
10. Reload on every gen and worker start (the old step 5): `TestRootfsWorkerStartWritesItsDropInAndProvesIt` fails on `daemon-reload`.
11. Drop the `role=worker` refusal from `parseRequest`: `TestBinaryVerbsRefuseTheWorkerRole` fails.
12. Make `genUnitOfExeKey` always answer the binary gen unit: `TestSweepKeepsAStuckRootfsGenerationsExeDir` fails.
13. Let `rootfsMountFailure` take any path: `TestRootfsStartMapsOnlyImagePathsToTheImageSentence` fails.
Revert each by hand and confirm with `git diff`.

- [ ] **Step 6: Commit**

```bash
git add internal/instancectl internal/host/claimstop_run.go approved_rootfs_copy_test.go
git commit -m "instance-control: rootfs start, stop, cmd and sweep from a root-resolved manifest command (rootfs apps plan 2, task 5)"
```

---

### Task 6: The trampoline's rootfs launch shape (spec §5.2, C4)

**Files:**
- Modify: `internal/instanceexec/exec.go` (`RunExec` `:42`, its usage `:44` and role refusal `:53`; `launchTarget` `:128`, `recordTarget` `:140`)
- Create: `internal/instanceexec/exec_rootfs.go`
- Create: `internal/instanceexec/exec_rootfs_test.go`
- Modify: `internal/instanceexec/exit.go` (`RunExit` `:33`, its usage `:35` and role refusal `:43`; `writeExitRecord` resolves a worker instance through `recordTarget`)

Both commands gain `--rootfs` and take `worker` only with it (preflight 1.1, moved here from Task 1): usage `usage: carlos instance-exec [--rootfs] <run|seed|sidecar|cmd|worker> <instance-id>` (the same for `instance-exit`), and the role refusal `role %q is not run, seed, sidecar or cmd (worker needs --rootfs)` when `worker` comes without the flag. Both are diagnostics, not copy. Task 4's rootfs templates pass `--rootfs` to both.

**Interfaces:**
- Consumes: `instancectl.Launch` (schema 2 fields), `instancectl.RootfsLaunch`, `RootfsLaunchPath`, `RoleWorker`, `ParseWorkerInstance`, `WorkerLaunchFileName`, `WorkerExitRecordName`, `registry.RuntimeRootfsV1`; `instancefs.ReadBeneath`; `scopedInit` (`init_linux.go:60`).
- Produces:
  ```go
  // RunExec gains --rootfs: the unit is a rootfs template and the launch is the two-file shape below. --rootfs with --claim-reservation is refused.
  // execRootfsLaunch reads the TENANT half (env only) from the instance directory and the ROOT half (the command) from rootLaunch (RootfsLaunchPath in production), checks them against each other and the unit's instance, resolves the command inside the image, and launches.
  func execRootfsLaunch(dataDir, rootLaunch string, role instancectl.Role, inst string, execFn func(argv0 string, argv, env []string) error) error
  // ResolveRootfsCommand resolves argv0 by Plan 1's rule (rootfsimage.lookupCommand and absolute, processes.go:93-127; the index's
  // path resolution rule), so ship and box agree. It builds candidate paths and NEVER cleans them: the kernel, inside the
  // namespace, walks each candidate's raw components in order, so a ".." applies after the symlinks before it, a walk past a
  // missing component is ENOENT, ".." at "/" stays at "/", and the walk is bounded (ELOOP). Candidates, with dir = workDir or
  // "" when unset:
  //   - argv0 absolute: argv0 as given.
  //   - argv0 containing a slash: join(dir, argv0), never the unit's working directory (the tenant's writable data dir).
  //   - a bare name: for each entry of path when pathSet (the manifest's PATH, even when it is ""), else of DefaultImagePath;
  //     an empty entry is "."; an absolute entry gives entry+"/"+argv0; a relative one join(dir, entry+"/"+argv0). Never the tenant's PATH.
  // join(dir, p) is "/"+p when dir is "" or "/", else dir+"/"+p: string concatenation, no filepath.Join (which cleans).
  // stat is os.Stat in production (inside the namespace, the image is "/"). The first candidate that is a regular file with an
  // execute bit wins, returned exactly as built (execve gets the same string, so it resolves the same way).
  func ResolveRootfsCommand(argv0, path string, pathSet bool, workDir string, stat func(string) (os.FileInfo, error)) (string, error)
  const DefaultImagePath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin" // pinned equal to rootfsimage.DefaultPath by TestDefaultImagePathIsShipsDefault
  // MergeRootfsEnv is the process environment: the manifest's env underneath, the tenant launch's env (which carries the agent-owned variables last) on top, one entry per key, insertion order kept.
  func MergeRootfsEnv(manifest map[string]string, tenant []string) []string
  var errRootfsLaunchRefused = errors.New("instance-exec: rootfs launch refused")
  ```
  Refusals, each a distinct wrapped error: the tenant file's schema is not `LaunchSchemaRootfs`; its `Runtime` is not `registry.RuntimeRootfsV1`; its `Argv` is not empty; its `Host` fails `ValidHostShape` or `InstanceID(Host) != iid`; the root file does not parse, has `Schema != RootfsLaunchSchema`, `Host != tenant.Host`, `Process != tenant.Process`, or empty `Argv`; the root file is not owned by uid 0 or its parent is writable (`Lstat` on `rootLaunch` and `filepath.Dir(rootLaunch)`: uid 0 and mode without `o+w`); `WorkingDir` set but not absolute, or `os.Chdir(WorkingDir)` fails (the kernel resolves the directory's symlinks; preflight 6.5); the command does not resolve. The box refuses a `WorkingDir` that does not exist although Plan 1's ship accepts one (`lookupCommand` ignores an unresolvable working dir): the box side fails closed and stays (preflight 4.5); the controller files the Plan 1 follow-up to refuse it at ship and in `--check` too. The binary shape (`execLaunch`) is untouched and refuses a schema-2 file as it refuses any unknown schema (`exec.go:97`), so a rootfs launch file under a binary unit never runs, and `--rootfs` with a schema-1 file never runs either.

- [ ] **Step 1: Write the failing tests**

Create `internal/instanceexec/exec_rootfs_test.go` (`//go:build linux`). Fixture: a `dataDir` with `instances/shop.example.com/launch.run.json` (schema 2, `Runtime: registry.RuntimeRootfsV1`, `Process: "web"`, `Env: {"PATH=/tenant/bin", "RAILS_ENV=production", "CARLOS_SOCKET=/run/carlos/instances/shop.example.com/app.sock", "CARLOS_DB=/data/instances/shop.example.com/shop.example.com.db"}`), a fake image root under `t.TempDir()` with `app/serve` (0755) and `usr/bin/bundle` (0755), and a root launch file written by the test. Root ownership cannot be faked in a test, so `execRootfsLaunch` takes its ownership check through a package var `rootLaunchOwned = func(path string) error` that production sets to the real `Lstat` check (`realRootLaunchOwned`) and tests override; one test overrides it to fail and asserts the refusal, and `TestRealRootLaunchOwnedRefusesAFileNotOwnedByRoot` runs the real check (preflight 2.17).

```go
func TestRootfsLaunchExecsTheRootCommandWithTheMergedEnv(t *testing.T) {
	f := rootfsExecFixture(t)
	f.writeRoot(t, instancectl.RootfsLaunch{Schema: 1, Host: f.host, Process: "web", Argv: []string{"serve", "-p", "3000"}, Env: map[string]string{"PATH": f.imagePath("app") + ":" + f.imagePath("usr/bin"), "RAILS_LOG_TO_STDOUT": "1", "RAILS_ENV": "development"}, Version: "v1", Digest: f.digest})
	var c captured
	if err := execRootfsLaunch(f.dataDir, f.rootLaunch, instancectl.RoleRun, f.iid, c.exec); err != nil {
		t.Fatal(err)
	}
	if c.argv0 != f.imagePath("app/serve") {
		t.Errorf("argv0 = %q, want the command resolved along the MANIFEST's PATH", c.argv0)
	}
	if !reflect.DeepEqual(c.argv, []string{"serve", "-p", "3000"}) {
		t.Errorf("argv = %v (argv[0] stays as the manifest wrote it)", c.argv)
	}
	env := envMap(c.env)
	if env["RAILS_ENV"] != "production" {
		t.Errorf("tenant env does not win over the manifest's: RAILS_ENV=%q", env["RAILS_ENV"])
	}
	if env["RAILS_LOG_TO_STDOUT"] != "1" || env["CARLOS_SOCKET"] == "" || env["CARLOS_DB"] == "" {
		t.Errorf("merged env lost an entry: %v", env)
	}
	if env["PATH"] != "/tenant/bin" {
		t.Errorf("the process PATH is the tenant's (%q); only RESOLUTION ignores it", env["PATH"])
	}
	if dups := duplicateKeys(c.env); len(dups) > 0 {
		t.Errorf("duplicate env keys %v (codex R1-16)", dups)
	}
}

// C4: the tenant half names no command, and a command that appears there
// is a refusal, not an argv. Each case rewrites one field of a good pair.
func TestRootfsLaunchRefusesEveryWayATenantCouldNameTheCommand(t *testing.T) {
	cases := map[string]func(f *rootfsExecFixture){
		"tenant argv":              func(f *rootfsExecFixture) { f.tenant.Argv = []string{"/data/instances/" + f.iid + "/evil"} },
		"tenant schema 1":          func(f *rootfsExecFixture) { f.tenant.Schema = 1 },
		"tenant runtime":           func(f *rootfsExecFixture) { f.tenant.Runtime = "" },
		"tenant host":              func(f *rootfsExecFixture) { f.tenant.Host = "blog.example.com" },
		"tenant process":           func(f *rootfsExecFixture) { f.tenant.Process = "jobs" },
		"tenant PATH for lookup":   func(f *rootfsExecFixture) { f.root.Env = nil; f.root.Argv = []string{"evil"}; f.plantTenantExecutable(t, "evil") },
		"root schema":              func(f *rootfsExecFixture) { f.root.Schema = 2 },
		"root host":                func(f *rootfsExecFixture) { f.root.Host = "blog.example.com" },
		"root empty argv":          func(f *rootfsExecFixture) { f.root.Argv = nil },
		"root not root-owned":      func(f *rootfsExecFixture) { f.ownedByRoot = errors.New("uid 1000") },
		"working dir missing":      func(f *rootfsExecFixture) { f.root.WorkingDir = f.imagePath("nowhere") },
		"working dir relative":     func(f *rootfsExecFixture) { f.root.WorkingDir = "app" },
		"command not executable":   func(f *rootfsExecFixture) { f.root.Argv = []string{f.imagePath("app/config.yml")} },
		"command absent":           func(f *rootfsExecFixture) { f.root.Argv = []string{"/app/missing"} },
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			f := rootfsExecFixture(t)
			f.root = goodRootLaunch(f)
			mut(f)
			f.writeBoth(t)
			var c captured
			err := execRootfsLaunch(f.dataDir, f.rootLaunch, instancectl.RoleRun, f.iid, c.exec)
			if err == nil || c.calls != 0 {
				t.Fatalf("launched (%d calls, err %v)", c.calls, err)
			}
			if !errors.Is(err, errRootfsLaunchRefused) {
				t.Errorf("err = %v, want errRootfsLaunchRefused", err)
			}
		})
	}
}

func TestRootfsLaunchChdirsToTheManifestWorkingDir(t *testing.T) {
	f := rootfsExecFixture(t)
	root := goodRootLaunch(f)
	root.WorkingDir = f.imagePath("app")
	root.Argv = []string{"bin/rails", "server"}
	f.plantImageExecutable(t, "app/bin/rails")
	f.root = root
	f.writeBoth(t)
	var c captured
	if err := execRootfsLaunch(f.dataDir, f.rootLaunch, instancectl.RoleRun, f.iid, c.exec); err != nil {
		t.Fatal(err)
	}
	if c.argv0 != f.imagePath("app/bin/rails") {
		t.Errorf("a slashed relative command resolves against working_dir; got %q", c.argv0)
	}
	if wd, _ := os.Getwd(); wd != f.imagePath("app") {
		t.Errorf("cwd = %q, want the manifest's working_dir", wd)
	}
}

// Plan 1's path rule (preflight 2.15, 2.16, 6.1, 6.3): candidates are never
// cleaned and the kernel resolves them. The test runs over a real tree with
// RELATIVE symlinks and a stat that prefixes the tree's root by string
// concatenation (never filepath.Join), so the kernel's walk is what decides.
// Tree: usr/bin/bundle 0755, app/bin/rails 0755, app/README 0644,
// opt/x/bundle 0755, app/sub/bin/rails 0755, app/link -> sub/deep (relative),
// app/sub/deep/ (a directory), app/bin/node 0755.
func TestResolveRootfsCommand(t *testing.T) {
	root := rootfsTree(t) // builds the tree above under t.TempDir()
	stat := func(p string) (os.FileInfo, error) { return os.Stat(root + p) }
	cases := []struct {
		argv0, path string
		pathSet     bool
		wd, want    string
		err         bool
	}{
		{"/usr/bin/bundle", "", false, "", "/usr/bin/bundle", false},
		{"bundle", "/opt/x:/usr/bin", true, "", "/opt/x/bundle", false}, // the manifest's PATH wins, first hit
		{"bundle", "", false, "", "/usr/bin/bundle", false},             // PATH unset: DefaultImagePath, which holds /usr/bin
		{"bundle", "", true, "", "", true},                              // PATH="" is one empty entry, ".", from "/": no /bundle
		{"rails", "", true, "/app/bin", "/app/bin/./rails", false},     // PATH="": "." is the working dir
		{"rails", "bin:/usr/bin", true, "/app", "/app/bin/rails", false}, // a relative entry is taken from the working dir
		{"rails", "", false, "", "", true},                              // nowhere on the default PATH
		{"bin/rails", "", false, "/app", "/app/bin/rails", false},       // a slash: relative to working_dir
		{"README", "/app", true, "", "", true},                          // on the PATH but not executable
		{"../bin/rails", "", false, "/app/x", "", true},                 // /app/x is missing: ENOENT past it, never a lexical /app/bin/rails
		{"../bin/rails", "", false, "/app/link", "/app/link/../bin/rails", false}, // ".." after the symlink: /app/sub/bin/rails
		{"", "", false, "", "", true},
		{"app/bin/rails", "", false, "", "/app/bin/rails", false}, // a slash and no working_dir: from "/", never the unit's cwd
	}
	for _, c := range cases {
		got, err := ResolveRootfsCommand(c.argv0, c.path, c.pathSet, c.wd, stat)
		if (err != nil) != c.err || got != c.want {
			t.Errorf("ResolveRootfsCommand(%q, %q, %v, %q) = %q, %v; want %q, err=%v", c.argv0, c.path, c.pathSet, c.wd, got, err, c.want, c.err)
		}
	}
	// The symlink case resolves to the file the kernel finds, not the
	// lexical one (app/bin/rails exists too, as a decoy).
	a, _ := os.Stat(root + "/app/link/../bin/rails")
	b, _ := os.Stat(root + "/app/sub/bin/rails")
	if a == nil || b == nil || !os.SameFile(a, b) {
		t.Error("the candidate does not resolve through the symlink first")
	}
}

// Preflight 2.17: the production ownership check, unreplaced, on a file this
// (non-root) test owns, refuses it.
func TestRealRootLaunchOwnedRefusesAFileNotOwnedByRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root: every file the test makes is root's")
	}
	p := filepath.Join(t.TempDir(), "launch.json")
	if err := os.WriteFile(p, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := realRootLaunchOwned(p); err == nil {
		t.Fatal("a launch file owned by the test's uid passed the root-ownership check")
	}
}

// Preflight 1.1: worker is a rootfs role only, on both commands.
func TestWorkerRoleNeedsRootfs(t *testing.T) {
	// parseExecArgs and parseExitArgs are RunExec's and RunExit's flag and
	// role parsing, factored out so the rule is testable without exiting.
	if _, _, err := parseExecArgs([]string{"worker", "shop.example.com:jobs"}); err == nil {
		t.Error("instance-exec took worker without --rootfs")
	}
	if _, _, err := parseExecArgs([]string{"--rootfs", "worker", "shop.example.com:jobs"}); err != nil {
		t.Errorf("instance-exec --rootfs worker: %v", err)
	}
	if _, _, err := parseExitArgs([]string{"worker", "shop.example.com:jobs"}); err == nil {
		t.Error("instance-exit took worker without --rootfs")
	}
	if _, _, err := parseExitArgs([]string{"--rootfs", "worker", "shop.example.com:jobs"}); err != nil {
		t.Errorf("instance-exit --rootfs worker: %v", err)
	}
}

// Ship (Plan 1) and box resolve a bare command along the same default PATH.
func TestDefaultImagePathIsShipsDefault(t *testing.T) {
	if DefaultImagePath != rootfsimage.DefaultPath {
		t.Fatalf("DefaultImagePath %q, rootfsimage.DefaultPath %q", DefaultImagePath, rootfsimage.DefaultPath)
	}
}

func TestWorkerAndGenInstancesResolveTheirRootfsFiles(t *testing.T) {
	iid, name, err := launchTarget(instancectl.RoleWorker, "shop.example.com:jobs")
	if err != nil || iid != "shop.example.com" || name != instancectl.WorkerLaunchFileName("jobs") {
		t.Errorf("worker launchTarget = %q %q %v", iid, name, err)
	}
	if _, _, err := launchTarget(instancectl.RoleWorker, "shop.example.com"); err == nil {
		t.Error("a worker unit without a name was accepted")
	}
	if _, _, err := launchTarget(instancectl.RoleRun, "shop.example.com:jobs"); err == nil {
		t.Error("a run unit accepted a worker instance string")
	}
	iid, rec, err := recordTarget(instancectl.RoleWorker, "shop.example.com:jobs", strings.Repeat("ab", 16))
	if err != nil || iid != "shop.example.com" || rec != instancectl.WorkerExitRecordName("jobs", strings.Repeat("ab", 16)) {
		t.Errorf("worker recordTarget = %q %q %v", iid, rec, err)
	}
}

func TestBinaryTrampolineRefusesARootfsLaunchFileAndTheReverse(t *testing.T) {
	f := rootfsExecFixture(t)
	f.root = goodRootLaunch(f)
	f.writeBoth(t)
	var c captured
	if err := execLaunch(f.dataDir, instancectl.RoleRun, f.iid, c.exec); err == nil || c.calls != 0 {
		t.Fatalf("the binary shape ran a schema-2 launch file: %v", err)
	}
	// And a binary (schema 1) tenant file under --rootfs.
	writeLaunch(t, filepath.Join(f.dataDir, "instances", f.iid), instancectl.RoleRun, instancectl.Launch{Schema: 1, Host: f.host, Argv: []string{"/opt/carlos/live/" + f.host}, Env: nil})
	if err := execRootfsLaunch(f.dataDir, f.rootLaunch, instancectl.RoleRun, f.iid, c.exec); err == nil || c.calls != 0 {
		t.Fatalf("the rootfs shape ran a schema-1 launch file: %v", err)
	}
}
```

Write the fixture helpers (`rootfsExecFixture`, `goodRootLaunch`, `writeRoot`, `writeBoth`, `plantImageExecutable`, `plantTenantExecutable`, `imagePath`, `rootfsTree`, `envMap`, `duplicateKeys`). `execRootfsLaunch` changes the process cwd whenever a launch sets `WorkingDir`: `rootfsExecFixture` registers a `t.Cleanup` that restores it, and no test in this file calls `t.Parallel()`.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `GOFLAGS=-mod=mod GOPROXY=off nice -n 19 go test ./internal/instanceexec -run 'TestRootfsLaunch|TestResolveRootfsCommand|TestDefaultImagePath|TestWorkerAndGen|TestBinaryTrampolineRefuses|TestRealRootLaunchOwned|TestWorkerRoleNeedsRootfs' -count=1`
Expected: FAIL to build.

- [ ] **Step 3: Implement**

`exec_rootfs.go`: `execRootfsLaunch` reads the tenant file through `instancefs.ReadBeneath` exactly as `execLaunch` does (`exec.go:85-92`), with `launchTarget` extended for `RoleWorker` (`ParseWorkerInstance` → `WorkerLaunchFileName`) and for the rootfs-gen instance string (`ParseGenInstance`, as today); reads the root file with `os.ReadFile` (it is root's, bound read-only; `rootLaunchOwned(rootLaunch)` first); runs the refusal list in the Interfaces block in that order; `os.Chdir(WorkingDir)` when set (a failure is the "working dir missing" refusal); `ResolveRootfsCommand(argv0, root.Env["PATH"], pathSet, root.WorkingDir, os.Stat)` where `pathSet` is whether the key is present; `execFn(resolved, launch.Argv, MergeRootfsEnv(root.Env, tenant.Env))`. `RunExec` and `RunExit`: factor the flag and role parsing into `parseExecArgs(args []string) (role instancectl.Role, inst string, err error)` and `parseExitArgs` (the same shape) so the rule is testable; each has a `--rootfs` bool flag and refuses `worker` without it. `RunExec` with `--rootfs` calls `execRootfsLaunch(dataDir(), instancectl.RootfsLaunchPath, role, inst, scopedInit)` and refuses `--rootfs` together with `--claim-reservation`. `recordTarget` learns `RoleWorker`.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `GOFLAGS=-mod=mod GOPROXY=off nice -n 19 go test ./internal/instanceexec -run 'TestRootfsLaunch|TestResolveRootfsCommand|TestDefaultImagePath|TestWorkerAndGen|TestBinaryTrampolineRefuses|TestRealRootLaunchOwned|TestWorkerRoleNeedsRootfs|TestExec|TestLaunch|TestExit|TestRecord' -count=1`
Expected: PASS.

- [ ] **Step 5: Mutation checks**

Each by hand edit, confirmed with `git diff`, and reverted the same way. Delete the `len(tenant.Argv) != 0` refusal: `TestRootfsLaunchRefusesEveryWayATenantCouldNameTheCommand/tenant argv` fails. Make resolution read the tenant's `PATH`: `/tenant PATH for lookup` fails. Build candidates with `filepath.Join`: `TestResolveRootfsCommand` fails on the `/app/x` and `/app/link` cases. Treat `pathSet == false` and `PATH=""` alike: the `PATH=""` cases fail.

- [ ] **Step 6: Commit**

```bash
git add internal/instanceexec
git commit -m "instance-exec: the rootfs launch shape, command from root's launch only (rootfs apps plan 2, task 6)"
```

---

### Task 7: The rootfs probe and `rootfs_ready` (spec §5.3, §8)

**Files:**
- Create: `internal/instanceexec/probe_rootfs.go`, `probe_rootfs_linux.go`, `probe_rootfs_other.go`, `probe_rootfs_test.go`
- Modify: `internal/instanceexec/probe.go:28` (`probeEnv` gains `devPts`, `openPtmx`, `boxAddrs`, `mmapWX`; `ptsPrivate`), `:88` (`RunProbe` gains `--rootfs`), `:98` (`productionProbeEnv` sets `boxAddrs` and `mmapWX`)
- Modify: `internal/instanceexec/probe_hardening.go:40` (`hardeningChecks` factored into `optOwnBuildCheck` plus `networkAndIPCChecks`; `mdweHeld` in `networkAndIPCChecks`; `boxAddrClosed` defined here, called from the rootfs probe only until Task 7a)
- Create: `internal/instanceexec/probe_hardening_linux.go` (`realMmapWX`), `probe_hardening_other.go` (`errors.ErrUnsupported`)
- Modify: `internal/instanceexec/probe_test.go:22` (`goodEnv` gains the `boxAddrs` file and `mmapWX`)
- Create: `internal/instancectl/probeimage.go` (`BuildProbeImage`), `internal/instancectl/probeimage_test.go`
- Modify: `internal/instancectl/rootfs.go` (`runRootfsProbe`), `hardening.go` (`probeBoxAddrs`, `writeProbeBoxAddrs`), `names.go` (`BoxAddrsPath`, `ProbeBoxAddrsName`), `server.go:930` (`RunProbe` calls `runRootfsProbe`), `server.go:173` (production `ProbeImage`, `RootfsProbeOut`)
- Modify: `internal/host/bootstrap.go:64` (no new tmpfiles line is needed: `probe.out`'s directory is `/run/carlos-control`, root's)

(Amended 2026-10-25, preflight 1.4, 1.10, 2.18: this task owns `mdwe` in both probes and `realMmapWX`, and owns `BoxAddrsPath`, `ProbeBoxAddrsName`, `probeBoxAddrs`, `writeProbeBoxAddrs` and the `box-addr` check, but runs `box-addr` **in the rootfs probe only**, with the rootfs probe's own `box-addrs` file. The binary probe gets `box-addr`, its bind and the deny together in Task 7a. So `rootfs_ready` is true only where the box's own addresses already answer EPERM from inside an image, which until Task 7a means a box with no global or public interface address: the fail-closed direction.)

**Interfaces:**
- Consumes: `probeEnv` and its checks (`probe.go:28, 168`), `hardeningChecks` (`probe_hardening.go:40`), `instancefs.MountOptionOf`, `localPrefixes` and `s.LocalAddrs` (`localaddrs.go:39`); Plan 1's `rootfsimage.NewTree`, `(*Tree).ApplyLayer`, `rootfsimage.AddMountPoints`, `rootfsimage.WriteSquashfs` (contract deviation 5).
- Produces:
  ```go
  // instanceexec
  // probeEnv (the binary probe's, shared) gains, for deviation 8:
  //   devPts   string          // /dev/pts
  //   openPtmx func() error    // open("/dev/ptmx", O_RDWR|O_NOCTTY), closed at once; !linux stub returns an error
  // and, for #367 and R11:
  //   boxAddrs string          // instancectl.BoxAddrsPath, /opt/carlos/box-addrs: root's list of the box's own interface addresses, one per line (read by the rootfs probe here; by the binary probe from Task 7a)
  //   mmapWX   func() error     // mmap(PROT_READ|PROT_WRITE|PROT_EXEC) of one page, unmapped at once; !linux stub returns an error (both probes, this task)
  // ptsPrivate is the pts-private check: devPts lists nothing and openPtmx fails. Plan 6 calls it from the binary probe.
  func ptsPrivate(e probeEnv) (detail string, ok bool)
  // boxAddrClosed is the box-addr check: every address in boxAddrs answers EPERM to a sendto (as private-v4 does); a missing or unreadable file, or one with no address, fails (root writes it before every run).
  func boxAddrClosed(e probeEnv) (detail string, ok bool)
  // mdweHeld is the mdwe check: mmapWX fails with EPERM (MemoryDenyWriteExecute=yes is in force; the probe never gets the jit drop-in, C10).
  func mdweHeld(e probeEnv) (detail string, ok bool)
  type rootfsProbeEnv struct {
      probeEnv
      mountinfo  string                        // /proc/self/mountinfo
      rootMarker string                        // /.carlos-rootfs-probe, written into the probe image
      launchPath string                        // instancectl.RootfsLaunchPath
      tmpRoot    string                        // /tmp
      selfCgroupFile string                    // /proc/self/cgroup (named apart from the embedded probeEnv.selfCgroup func, probe.go:57, which cpu-limits and io-weight use; preflight 2.19)
      cgroupRoot string                        // /sys/fs/cgroup
      ownerUID   func(path string) (uint32, error)
      mkfile     func(path string) error       // create-then-remove; the write probe
  }
  func runRootfsChecks(e rootfsProbeEnv) instancectl.ProbeReport
  type mountEntry struct{ Point, Root, FSType, Source, Options string }
  func parseMountinfo(b []byte) ([]mountEntry, error)
  // mountsAllowlisted is C3's probe form: every mount point is / or under an allowed prefix, and no mount's root or source names the version store, the live links, or an instance directory other than own. Instance directories are matched by PATH COMPONENT: any Root, Source or mount point with a component pair "instances"/x or ".instances"/x where x != own is refused (a sibling bind's Root is "/.instances/<x>"; preflight 2.20).
  func mountsAllowlisted(entries []mountEntry, own string) (detail string, ok bool)

  // instancectl
  const ProbeImageDir = "/run/carlos-control/probe"
  const ProbeImagePath = ProbeImageDir + "/rootfs.squashfs"   // both declared (preflight 1.10); runRootfsProbe reads ProbeImagePath
  const RootfsProbeMarker = "/.carlos-rootfs-probe"
  const BoxAddrsPath = "/opt/carlos/box-addrs"     // where a probe reads the list; bound read-only from root's exe layout
  const ProbeBoxAddrsName = "box-addrs"             // the file name under <ExeRoot>/_probe/rootfs/run/ (rootfs probe, here) and <ExeRoot>/_probe/ (binary probe, Task 7a)
  // probeBoxAddrs is what a probe should find closed: the address of every single-address local prefix (/32, /128) that is not
  // loopback, link-local or unspecified; sorted, deduplicated. Wider local ranges (127.0.0.0/8) are the loopback lines' job.
  // Comment it: link-local is dropped here because the fence's fe80::/10 and 169.254.0.0/16 already cover it, while #328's
  // host-side boxAddrs keeps fe80 on purpose (it filters allows, not probes) (preflight 7.7).
  func probeBoxAddrs(local []netip.Prefix) []netip.Addr
  // writeProbeBoxAddrs writes probeBoxAddrs(s.LocalAddrs()) to dir/ProbeBoxAddrsName, one address per line, 0644, temp-and-rename (root-owned; the probe binds it read-only). An address read failure writes nothing and returns the error.
  func (s *Server) writeProbeBoxAddrs(dir string) error
  // BuildProbeImage writes the minimal image the rootfs probe runs from: /home, /root and the marker as one in-memory tar layer applied to rootfsimage.NewTree(<temp spool beside dst>), then rootfsimage.AddMountPoints (the mount points and the empty /etc/resolv.conf carlos ship guarantees, so the probe image is shaped exactly as a shipped one), then rootfsimage.WriteSquashfs into a temp file beside dst, renamed onto dst; the spool is removed on every path. It never calls (*Tree).Normalise: WriteSquashfs calls it itself (squashfs.go:49) and forces the root to 0755 (preflight 4.3).
  func BuildProbeImage(dst string) error
  func (s *Server) runRootfsProbe(ctx context.Context)
  ```
  `RunProbe` (`server.go:930`) runs `runRootfsProbe` after the binary probe's report is stored. `runRootfsProbe`: `s.ProbeImage == nil` → report `{rootfs-probe: unverified, "no probe image on this service"}` and not ready; else `BuildProbeImage` once per service start (keep a `probeImageBuilt` flag; a failure is a `fail` line `probe-image`); `ensureRootfsExe(ProbeDirName, RoleRun, ProbeImagePath, RootfsLaunch{Schema: 1, Host: ProbeDirName, Process: "probe", Argv: []string{SystemBinary, "version"}, Version: "probe", Digest: <sha256 of the image file>})`; `writeProbeBoxAddrs(RootfsExeDir(ExeRoot, ProbeDirName, RoleRun))` (the `box-addrs` file the rootfs probe template binds, Task 4; a failure is a `fail` line `box-addrs` and the unit is not started, since its bind source would be missing); never `writeJITDropIn` (the probe proves the default); `systemctl start RootfsProbeUnit` (a failure is `rootfs-probe-unit fail <output>`: this is the behavioural gate for a kernel that cannot mount squashfs or a systemd that refuses the unit); read `RootfsProbeOut`; store under `s.mu` as `rootfsReport`, `rootfsProbed = true`; log non-ok lines as the binary probe does.

- [ ] **Step 1: Write the failing tests**

Create `internal/instanceexec/probe_rootfs_test.go` (`//go:build linux`), building a `goodRootfsEnv(t)` from `goodEnv(t)` (`probe_test.go:22`) plus: a mountinfo fixture string with `/` as `squashfs` on `/dev/loop3`, `/proc`, `/sys`, `/sys/fs/cgroup` (`ro`), `/dev`, `/dev/shm`, `/dev/mqueue`, `/run`, `/run/carlos`, `/run/carlos/instances/_probe` (root field `/.instances/_probe`), `/data`, `/data/instances/_probe` (root `/.instances/_probe`), `/tmp`, `/opt/carlos`, `/opt/carlos/carlos`, `/opt/carlos/launch.json`, `/opt/carlos/box-addrs`, `/etc/resolv.conf`; a marker file; an `opt/carlos` listing of exactly `box-addrs`, `carlos` and `launch.json`; a parsable launch.json naming `_probe`; a `boxAddrs` file listing `10.0.3.17` and `2001:db8::7` with a `sendUDP` that answers EPERM for both; an `mmapWX` that answers EPERM; an empty `devPts` dir and an `openPtmx` that fails; `ownerUID` answering 0; `selfCgroupFile` content `0::/`; a `cgroupRoot` dir listing `cgroup.procs`, `cpu.max`, `cpu.weight`, `io.weight` and nothing named `*.slice`. `goodEnv(t)` itself gains the same `boxAddrs` file (its `sendUDP` fake answers EPERM for both addresses, as it does for the private ranges) and an `mmapWX` answering `syscall.EPERM`, so the binary probe's existing tests exercise `mdwe` now and `box-addr` once Task 7a adds it there.

```go
func TestRootfsProbePassesInsideAnImageRoot(t *testing.T) {
	r := runRootfsChecks(goodRootfsEnv(t))
	if !r.Ready {
		t.Fatalf("not ready: %+v", r.Lines)
	}
	for _, c := range []string{"root-image", "mounts-allowlisted", "data-tree", "run-tree", "opt-own-image", "launch-root-owned", "root-read-only", "tmp-private", "etc-carlos", "control-unreachable", "pid1", "shm-private", "symlink-eloop", "nosymfollow", "imds-v4", "imds-tcp", "cgroup-strict", "pts-private", "dns", "loopback-v4", "private-v4", "box-addr", "mdwe"} {
		if v := verdict(r, c); v != "ok" {
			t.Errorf("%s = %s", c, v)
		}
	}
	for _, gone := range []string{"var-empty", "cgroup-ro", "cgroup-ro-mount", "opt-own-build"} {
		if v := verdict(r, gone); v != "<missing>" {
			t.Errorf("binary-only check %s is in the rootfs report", gone)
		}
	}
}

func TestRootfsProbeFailsWhenTheRootIsNotTheImage(t *testing.T) {
	e := goodRootfsEnv(t)
	e.setMount(t, "/", "ext4", "/dev/root")
	if r := runRootfsChecks(e); r.Ready || verdict(r, "root-image") != "fail" {
		t.Errorf("an ext4 root passed: %+v", r.Lines)
	}
	e = goodRootfsEnv(t)
	os.Remove(e.rootMarker)
	if r := runRootfsChecks(e); r.Ready || verdict(r, "root-image") != "fail" {
		t.Error("a root without the probe marker passed")
	}
}

// C3 from inside: a mount from another instance's directory, from the
// version store or from the live links fails the allowlist, whatever
// else is right.
func TestRootfsProbeFailsOnAForeignMount(t *testing.T) {
	for name, line := range map[string]string{
		"sibling data":   "99 1 8:1 /.instances/blog.example.com /data/instances/blog.example.com rw,nosymfollow - ext4 /dev/root rw",
		"sibling root only": "99 1 8:1 /.instances/blog.example.com /data/elsewhere rw,nosymfollow - ext4 /dev/root rw", // the Root names a sibling, the mount point does not (preflight 2.20)
		"sibling run dir":   "99 1 0:30 /instances/blog.example.com /run/carlos/instances/blog.example.com rw - tmpfs tmpfs rw",
		"version store":  "99 1 8:1 /opt/carlos/versions/v1/acct1/blog /opt/carlos/app ro - ext4 /dev/root rw",
		"live link":      "99 1 8:1 /opt/carlos/live /opt/carlos/live ro - ext4 /dev/root rw",
		"host var":       "99 1 8:1 /var/lib /var/lib ro - ext4 /dev/root rw",
		"host etc":       "99 1 8:1 /etc/carlos /etc/carlos ro - ext4 /dev/root rw",
	} {
		t.Run(name, func(t *testing.T) {
			e := goodRootfsEnv(t)
			e.addMountLine(t, line)
			r := runRootfsChecks(e)
			if r.Ready || verdict(r, "mounts-allowlisted") != "fail" {
				t.Errorf("ready=%v mounts-allowlisted=%s", r.Ready, verdict(r, "mounts-allowlisted"))
			}
		})
	}
}

func TestRootfsProbeFailsWhenOptCarriesABuild(t *testing.T) {
	e := goodRootfsEnv(t)
	if err := os.WriteFile(filepath.Join(e.optRoot, "app"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if r := runRootfsChecks(e); r.Ready || verdict(r, "opt-own-image") != "fail" {
		t.Error("an /opt/carlos with a build passed")
	}
}

func TestRootfsProbeFailsWhenTheLaunchIsNotRootsOrNotForTheProbe(t *testing.T) {
	e := goodRootfsEnv(t)
	e.ownerUID = func(string) (uint32, error) { return 1000, nil }
	if r := runRootfsChecks(e); r.Ready || verdict(r, "launch-root-owned") != "fail" {
		t.Error("a non-root launch passed")
	}
	e = goodRootfsEnv(t)
	e.writeLaunch(t, instancectl.RootfsLaunch{Schema: 1, Host: "shop.example.com", Process: "web", Argv: []string{"/app/serve"}})
	if r := runRootfsChecks(e); r.Ready || verdict(r, "launch-root-owned") != "fail" {
		t.Error("another host's launch passed")
	}
}

func TestRootfsProbeFailsWhenCgroupsAreNotStrict(t *testing.T) {
	e := goodRootfsEnv(t)
	os.Mkdir(filepath.Join(e.cgroupRoot, "carlos.slice"), 0o755)
	if r := runRootfsChecks(e); r.Ready || verdict(r, "cgroup-strict") != "fail" {
		t.Error("a cgroup view showing carlos.slice passed (ProtectControlGroups=strict ignored)")
	}
	e = goodRootfsEnv(t)
	os.WriteFile(e.selfCgroupFile, []byte("0::/carlos.slice/carlos-instances.slice/x.service\n"), 0o644)
	if r := runRootfsChecks(e); r.Ready || verdict(r, "cgroup-strict") != "fail" {
		t.Error("a non-root cgroup path passed")
	}
	e = goodRootfsEnv(t)
	e.writable = func(string) error { return nil }
	if r := runRootfsChecks(e); r.Ready || verdict(r, "cgroup-strict") != "fail" {
		t.Error("a writable cgroup.procs passed")
	}
}

func TestRootfsProbeFailsWhenTheRootIsWritableOrTmpIsNotPrivate(t *testing.T) {
	e := goodRootfsEnv(t)
	e.mkfile = func(path string) error { return nil } // every create succeeds, including at /
	if r := runRootfsChecks(e); r.Ready || verdict(r, "root-read-only") != "fail" {
		t.Error("a writable root passed")
	}
	e = goodRootfsEnv(t)
	os.WriteFile(filepath.Join(e.tmpRoot, "carlos-probe"), nil, 0o644)
	if r := runRootfsChecks(e); r.Ready || verdict(r, "tmp-private") != "fail" {
		t.Error("a /tmp holding the host's fixture passed")
	}
}

func TestRootfsProbeFailsWhenPtsIsVisible(t *testing.T) {
	e := goodRootfsEnv(t)
	os.WriteFile(filepath.Join(e.devPts, "0"), nil, 0o600)
	if r := runRootfsChecks(e); r.Ready || verdict(r, "pts-private") != "fail" {
		t.Error("a /dev/pts listing a terminal passed")
	}
	e = goodRootfsEnv(t)
	e.openPtmx = func() error { return nil }
	if r := runRootfsChecks(e); r.Ready || verdict(r, "pts-private") != "fail" {
		t.Error("an openable /dev/ptmx passed")
	}
}

// #367, rootfs probe half: each address root listed answers EPERM; one that
// does not fails the line and is named; a missing or empty list fails (root
// writes it before every run, so its absence is a fault, never a pass).
// Task 7a adds the same cases against runChecks for the binary probe.
func TestRootfsBoxAddrClosed(t *testing.T) {
	e := goodRootfsEnv(t) // lists 10.0.3.17 and 2001:db8::7; sendUDP answers EPERM
	if r := runRootfsChecks(e); verdict(r, "box-addr") != "ok" {
		t.Fatalf("box-addr = %s: %s", verdict(r, "box-addr"), detail(r, "box-addr"))
	}
	e = goodRootfsEnv(t)
	inner := e.sendUDP
	e.sendUDP = func(network, addr string) error {
		if strings.HasPrefix(addr, "[2001:db8::7]") {
			return nil // reachable
		}
		return inner(network, addr)
	}
	if r := runRootfsChecks(e); r.Ready || verdict(r, "box-addr") != "fail" || !strings.Contains(detail(r, "box-addr"), "2001:db8::7") {
		t.Errorf("a reachable box address passed: %s %s", verdict(r, "box-addr"), detail(r, "box-addr"))
	}
	e = goodRootfsEnv(t)
	os.Remove(e.boxAddrs)
	if r := runRootfsChecks(e); r.Ready || verdict(r, "box-addr") != "fail" {
		t.Error("a missing box-addrs list passed")
	}
	e = goodRootfsEnv(t)
	os.WriteFile(e.boxAddrs, nil, 0o644)
	if r := runRootfsChecks(e); r.Ready || verdict(r, "box-addr") != "fail" {
		t.Error("an empty box-addrs list passed")
	}
}

// R11, C10, in BOTH probes from this task: the probes never get the jit
// drop-in, so write-and-execute memory must be refused inside them.
func TestMDWEHeld(t *testing.T) {
	e := goodEnv(t) // mmapWX answers EPERM
	if r := runChecks(e); verdict(r, "mdwe") != "ok" {
		t.Fatalf("binary probe mdwe = %s", verdict(r, "mdwe"))
	}
	e.mmapWX = func() error { return nil }
	if r := runChecks(e); r.Ready || verdict(r, "mdwe") != "fail" {
		t.Error("binary probe: a writable+executable mapping passed")
	}
	re := goodRootfsEnv(t)
	re.mmapWX = func() error { return nil }
	if r := runRootfsChecks(re); r.Ready || verdict(r, "mdwe") != "fail" {
		t.Error("rootfs probe: a writable+executable mapping passed")
	}
}

func TestParseMountinfo(t *testing.T) {
	entries, err := parseMountinfo([]byte("36 35 7:3 / / ro,relatime - squashfs /dev/loop3 ro\n40 36 0:25 /.instances/_probe /data/instances/_probe rw,nosuid,nodev,noexec,nosymfollow - ext4 /dev/root rw\n"))
	if err != nil || len(entries) != 2 {
		t.Fatalf("%v %v", entries, err)
	}
	if entries[0].FSType != "squashfs" || entries[0].Source != "/dev/loop3" || entries[1].Root != "/.instances/_probe" || entries[1].Point != "/data/instances/_probe" {
		t.Errorf("parsed %+v", entries)
	}
	// Octal escapes in paths (a space is \040) are decoded.
	entries, _ = parseMountinfo([]byte("1 0 0:1 / /mnt/a\\040b rw - tmpfs tmpfs rw\n"))
	if entries[0].Point != "/mnt/a b" {
		t.Errorf("escape not decoded: %q", entries[0].Point)
	}
}
```

In `internal/instancectl/rootfs_test.go`, add:

```go
func TestRunProbeRunsTheRootfsProbeAndReadyRootfsNeedsBoth(t *testing.T) {
	f := rootfsFixture(t)
	built := 0
	f.srv.ProbeImage = func(dst string) error { built++; return os.WriteFile(dst, []byte("squashfs"), 0o644) }
	f.srv.ProbeOut, f.srv.RootfsProbeOut = f.tmpFile(t, `{"ready":true,"lines":[]}`), f.tmpFile(t, `{"ready":true,"lines":[{"check":"root-image","verdict":"ok"}]}`)
	f.srv.RunProbe(context.Background())
	f.srv.RunProbe(context.Background())
	if built != 1 {
		t.Errorf("probe image built %d times per service start, want 1", built)
	}
	f.ctl.mustHaveCall(t, "start "+RootfsProbeUnit)
	if dir := RootfsExeDir(f.srv.ExeRoot, ProbeDirName, RoleRun); !exists(filepath.Join(dir, RootfsExeImage)) || !exists(filepath.Join(dir, RootfsExeLaunch)) || !exists(filepath.Join(dir, ProbeBoxAddrsName)) {
		t.Error("the probe's rootfs exe layout is missing (image, launch.json, box-addrs)")
	}
	if _, err := os.Stat(filepath.Join(f.srv.DropInDir, RootfsProbeUnit+".d", JITDropInName)); err == nil {
		t.Error("the probe unit got the jit drop-in; it must prove the default (R11)")
	}
	if _, ok := f.srv.ReadyRootfs(); !ok {
		t.Fatal("not rootfs-ready with both probes green")
	}
	// The binary probe failing takes rootfs readiness with it.
	os.WriteFile(f.srv.ProbeOut, []byte(`{"ready":false,"lines":[{"check":"pid1","verdict":"fail"}]}`), 0o644)
	f.srv.RunProbe(context.Background())
	rep, ok := f.srv.ReadyRootfs()
	if ok || rep.Lines[0].Check != "nested" {
		t.Errorf("rootfs ready with the binary probe failing: %v %+v", ok, rep.Lines)
	}
	// A probe unit that cannot start (no squashfs on this kernel) is a fail line, never a default.
	f2 := rootfsFixture(t)
	f2.srv.ProbeImage = f.srv.ProbeImage
	f2.ctl.fail["start "+RootfsProbeUnit] = errors.New("exit status 1")
	f2.ctl.answers["start "+RootfsProbeUnit] = "Failed to mount squashfs\n"
	f2.srv.RunProbe(context.Background())
	if rep, ok := f2.srv.ReadyRootfs(); ok || verdictOf(rep, "rootfs-probe-unit") != "fail" {
		t.Errorf("a probe unit that failed to start left the box ready: %+v", rep.Lines)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Also add `TestProbeBoxAddrsAreTheInterfaceAddresses` to `internal/instancectl/hardening_test.go`:

```go
func TestProbeBoxAddrsAreTheInterfaceAddresses(t *testing.T) {
	got := probeBoxAddrs(parsePrefixes("127.0.0.0/8", "127.0.0.1/32", "172.31.7.19/32", "203.0.113.7/32", "::1/128", "fe80::1/128", "2001:db8::7/128", "172.31.7.19/32"))
	want := []string{"172.31.7.19", "2001:db8::7", "203.0.113.7"}
	if len(got) != len(want) {
		t.Fatalf("probeBoxAddrs = %v, want %v", got, want)
	}
	for i := range want {
		if got[i].String() != want[i] {
			t.Errorf("probeBoxAddrs[%d] = %s, want %s", i, got[i], want[i])
		}
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `GOFLAGS=-mod=mod GOPROXY=off nice -n 19 go test ./internal/instanceexec ./internal/instancectl -run 'TestRootfsProbe|TestRootfsBoxAddrClosed|TestMDWEHeld|TestParseMountinfo|TestRunProbeRunsTheRootfs|TestBuildProbeImage|TestProbeBoxAddrs' -count=1`
Expected: FAIL to build.

- [ ] **Step 3: Implement**

`probe_rootfs.go`: `runRootfsChecks` reuses `exactly`, `listNames`, `pass`/`add` and the binary checks it keeps by calling the same helpers (`data-tree`, `run-tree`, `pid1`, `control-unreachable`, `etc-carlos`, `shm-private`, `symlink-eloop`, `nosymfollow`, `imds-*`, then `hardeningChecks` minus `opt-own-build`: factor `hardeningChecks` into `optOwnBuildCheck` plus `networkAndIPCChecks(e, add, pass)` so both probes call the second). `networkAndIPCChecks` gains `mdwe` (`mdweHeld`, R11) after `private-v6`, so the binary probe reports it with no further wiring. `box-addr` (`boxAddrClosed`, defined in `probe_hardening.go`) is called by `runRootfsChecks` right after `networkAndIPCChecks`, and only there; Task 7a moves the call into `networkAndIPCChecks` (preflight 1.4). `opt-own-image` lists exactly `box-addrs`, `carlos`, `launch.json`. `boxAddrClosed` reads `e.boxAddrs`, parses one address per line (`netip.ParseAddr`; a bad line fails the check naming it), and for each sends `e.sendUDP("udp4"|"udp6", net.JoinHostPort(a.String(), "9"))` expecting `syscall.EPERM` (the `private-v4` idiom, `probe_hardening.go:109-115`); an IPv6 address on a box whose `sendUDP` answers `noV6` is `unverified` for that address, as `private-v6` does, but a list with no address at all is `fail`. `mdweHeld` calls `e.mmapWX()` and passes on `EPERM`. `probe_hardening_linux.go`: `realMmapWX` through `golang.org/x/sys/unix` (`unix.Mmap(-1, 0, pagesize, PROT_READ|PROT_WRITE|PROT_EXEC, MAP_PRIVATE|MAP_ANONYMOUS)`, `Munmap` on success); `probe_hardening_other.go`: `errors.ErrUnsupported`. `hardening.go`: `probeBoxAddrs` and `writeProbeBoxAddrs` as the Interfaces block says; `names.go`: the two constants. New lines: `root-image`, `mounts-allowlisted`, `opt-own-image`, `launch-root-owned`, `root-read-only`, `tmp-private`, `pts-private` (`ptsPrivate`, deviation 8), `cgroup-strict` (replacing `cgroup-ro`/`cgroup-ro-mount`: `selfCgroupFile` reads `0::/`; `mountOption(cgroupRoot, "ro")`; `writable(cgroupRoot/cgroup.procs)` is EROFS; the listing has no `*.slice`). `mountsAllowlisted`'s allowed prefixes: `/proc`, `/sys`, `/dev`, `/run`, `/tmp`, `/data`, `/opt/carlos`, `/etc/resolv.conf`; refused if `Root` or `Source` contains `/opt/carlos/versions`, `/opt/carlos/live`, `/var/`, `/etc/carlos`, or if `Root`, `Source` or the mount point has the path components `instances`/`<x>` or `.instances`/`<x>` with `x != own` (split on `/`, never a substring test; preflight 2.20). `probe_rootfs_linux.go`: `productionRootfsProbeEnv()` (the production `probeEnv` plus the new paths; `ownerUID` via `Lstat` and `Stat_t.Uid`; `mkfile` = `os.OpenFile(O_CREATE|O_EXCL)` then remove; `devPts: "/dev/pts"`, `openPtmx` = `os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)` closed at once); `probe_rootfs_other.go`: the stub. `productionProbeEnv()` (`probe.go:98`, shared) gains `boxAddrs: instancectl.BoxAddrsPath` and `mmapWX: realMmapWX` (the binary probe reads `boxAddrs` only from Task 7a). `RunProbe` (`probe.go:88`) gains `--rootfs` and prints `runRootfsChecks(productionRootfsProbeEnv())`.

`probeimage.go`: `BuildProbeImage` as its comment says, through Plan 1's exported tree API only (no second squashfs writer, no `fs.FS` adapter). Test `TestBuildProbeImage` in `internal/instancectl/probeimage_test.go`: the written file opens with `squashfs.New` and holds the marker, every `rootfsimage.MountPoints` directory and an empty `etc/resolv.conf`, all owned 0:0; a failure leaves neither `dst` nor the spool behind. `rootfs.go`: `runRootfsProbe` as the Interfaces block says; `RunProbe` calls it last. `server.go:173`: `ProbeImage: BuildProbeImage`, `RootfsProbeOut: filepath.Join(controlsock.Dir, "rootfs-probe.out")`.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `GOFLAGS=-mod=mod GOPROXY=off nice -n 19 go test ./internal/instanceexec ./internal/instancectl -run 'TestRootfsProbe|TestRootfsBoxAddrClosed|TestMDWEHeld|TestParseMountinfo|TestRunProbe|TestBuildProbeImage|TestProbeBoxAddrs|TestProbe|TestHardening|TestReady|TestAllow' -count=1`
Expected: PASS (the binary probe's tests pass with `mdwe` in their reports and no `box-addr` line yet).

- [ ] **Step 5: Mutation checks**

Each by hand edit, confirmed with `git diff`, and reverted the same way. Make `mountsAllowlisted` ignore the `Root` field: `TestRootfsProbeFailsOnAForeignMount/sibling root only` fails. Replace the component match with the old substring test for `/instances/<x>` (which never matches a Root of `/.instances/<x>`): `sibling root only` fails. Make `ReadyRootfs` ignore the binary report: the "binary probe failing" half of `TestRunProbeRunsTheRootfsProbeAndReadyRootfsNeedsBoth` fails. Make `boxAddrClosed` answer `ok` on an empty list: `TestRootfsBoxAddrClosed` fails. Make `mdweHeld` pass on any answer: `TestMDWEHeld` fails.

- [ ] **Step 6: Commit**

```bash
git add internal/instanceexec internal/instancectl
git commit -m "instance-probe: the rootfs probe, run from a built image, and /ready/rootfs (rootfs apps plan 2, task 7)"
```

---

### Task 7a: The box's own addresses are denied for every nested unit (spec §5.9, C6; amadan #367; Astra R1 finding 3)

**Not held** (amended 2026-10-25, preflight 6.14, 7.17): the index's #328 agreement (51302418) fixes slice ownership. This task writes only `IPAddressDeny=`, only on `carlos-instances.slice`; #328 writes only `IPAddressAllow=` on per-host slices. Neither has a textual or semantic conflict with the other (preflight 7.7, 7.8). If #328 R9 moves slice ownership, only this task is reworked.

**Files:**
- Modify: `internal/instancectl/hardening.go` (`allowResolvers` `:244-266` unchanged; `denyLocalAddrs`, `denyLoop`, `denyLoopWith` beside it), `server.go:930` (`RunProbe` calls `denyLocalAddrs` and `writeProbeBoxAddrs` before the binary probe starts), `server.go:911` (`probeLoop` starts `denyLoop`), the production server literal (`DenyEvery`)
- Modify: `internal/instancectl/hardening_test.go`
- Modify: `internal/instanceexec/probe_hardening.go` (the `box-addr` call moves from `runRootfsChecks` into `networkAndIPCChecks`, after `mdwe`; `opt-own-build`'s listing at `:43-44`), `probe_rootfs.go` (drop its own `box-addr` call), `probe_hardening_test.go`
- Modify: `internal/host/units/carlos-instance-probe.service:31` (the binary probe's `box-addrs` bind, moved here from Task 4; preflight 1.3)
- Modify: `internal/host/units_rootfs_test.go` (`TestOnlyTheProbesBindTheBoxAddressList`, moved here from Task 4)

Task 7 already built `BoxAddrsPath`, `ProbeBoxAddrsName`, `probeBoxAddrs`, `writeProbeBoxAddrs`, `boxAddrClosed`, `mdweHeld` and `realMmapWX`; this task adds the deny and gives the binary probe its `box-addr` line, its bind and its file, all in one commit, so the binary probe never binds a file nobody writes (preflight 1.3, 1.4).

**Why.** The templates' `IPAddressDeny=` (`carlos-instance@.service:142`) names loopback, RFC 1918, CGNAT, link-local, IMDS and ULA. It does not name the box's own addresses when those are globally routable: a public IPv4 on the interface of a fleet box outside AWS, or a global IPv6 on any box (EC2 with IPv6 on eth0). Traffic to a local address never leaves the box, so an instance can reach every listener the box binds to all addresses through such an address, past any inbound firewall. `localPrefixes` (`localaddrs.go:39`) already reads every address that routes to the box, as root, from procfs; today it only refuses a resolver allow (`resolverAllow`, `hardening.go:197`; `ResolverAllowed` `:173`). This task renders the same set as `IPAddressDeny=` on `carlos-instances.slice`, whose lists systemd merges into every unit below it (the same reason the resolver allow lives there), for binary and rootfs units alike, and proves it from inside both probes. **Allow beats deny** in the merged lists, so this deny holds only while no allow at any level contains a box address: `resolverAllow` refuses local addresses, and #328 drops every box address from its allows on each Assert and on its 30 s sweep (P2 T2's `isLocal` drop). Nothing may relax either.

**Interfaces:**
- Consumes: `localPrefixes`, `isLocal`, `s.LocalAddrs`, `InstancesSlice`, `s.Systemctl`, `probeLoop`, `RunProbe`; Task 7's `runRootfsProbe`, `RootfsExeDir`, `BoxAddrsPath`, `ProbeBoxAddrsName`, `probeBoxAddrs`, `writeProbeBoxAddrs`, `boxAddrClosed`, `networkAndIPCChecks`.
- Produces:
  ```go
  // denyLocalAddrs renders the box's own addresses (localPrefixes; the same set #328's EgressAsserter.LocalAddrs reads) as
  // IPAddressDeny= on carlos-instances.slice: its OWN set-property --runtime call, "IPAddressDeny=" (reset) then
  // "IPAddressDeny=<prefixes>", sorted and deduplicated so the runtime drop-in does not churn. It is a second call after
  // allowResolvers' (two calls, never one; preflight 2.21). It sets only the deny; IPAddressAllow= is allowResolvers' and
  // #328's. When the addresses cannot be read it changes nothing (the last deny stands) and returns the error. It remembers
  // the set it applied (s.lastDeny, under s.mu) for denyLoop.
  func (s *Server) denyLocalAddrs(ctx context.Context) error
  // DenyEvery is denyLoop's cadence: how often the box's addresses are re-read for a change (10 s in production).
  DenyEvery time.Duration   // on Server
  // denyLoop is denyLoopWith over a time.Ticker on DenyEvery (returns at once when DenyEvery is 0). Started by probeLoop, stopped with it.
  func (s *Server) denyLoop(ctx context.Context)
  // denyLoopWith: on each tick re-read localPrefixes, and when the set differs from lastDeny call denyLocalAddrs and then the
  // marked slot "// #328: s.Egress.Sweep(ctx) here (nil-safe)" (#328 adds the call; preflight 7.9). done, when not nil, is
  // called after each tick is handled: the test seam that lets a test count ticks instead of sleeping (preflight 2.24).
  func (s *Server) denyLoopWith(ctx context.Context, ticks <-chan time.Time, done func())
  ```
  `RunProbe` (`server.go:930`), after `allowResolvers`: `denyLocalAddrs(ctx)` (a failure is `{Check: "box-addr-deny", Verdict: "fail", Detail: err}` and not ready, exactly as `resolver-allow`), then `writeProbeBoxAddrs(filepath.Join(s.ExeRoot, ProbeDirName))` (a failure is `box-addrs fail`, and the binary probe unit is not started: its bind source would be missing), then the binary probe starts. `runRootfsProbe` (Task 7) already writes its own copy before its start. So the deny is in place before the first nested start (`/ready` waits on the probe) and before `rootfs_ready`. `probeLoop` (`server.go:911`) runs `go s.denyLoop(ctx)` beside its ticker; the production server sets `DenyEvery: 10 * time.Second`.

  Probe fixtures #328 owns (preflight 7.10): if this plan lands first, #328's P2 T13/T14 root-runner fixtures that call `RunProbe` set `LocalAddrs`, expect `_probe/box-addrs`, and remove the slice's `IPAddressDeny` runtime drop-in in cleanup. Nothing here changes for them.

- [ ] **Step 1: Write the failing tests**

Append to `internal/instancectl/hardening_test.go`, beside `TestAllowFollowsTheFileInstancesSee` (`:91`). The fixture is the inline server those tests build, `&Server{Systemctl: ctl.run, Logf: t.Logf, LocalAddrs: ...}` (`:99`), and `newServer(t, ctl, func(s *Server) {...})` for `RunProbe`, as `TestProbeRunReopensTheResolversFirst` does (preflight 2.23; there is no `newHardeningServer`):

```go
// #367: the box's own addresses are denied on the instances slice, from the
// same list the resolver allow is checked against, with only the deny in
// the call (the allow is allowResolvers' and #328's, never touched here).
func TestDenyLocalAddrsRendersEveryLocalPrefix(t *testing.T) {
	ctl := &fakeCtl{}
	s := &Server{Systemctl: ctl.run, Logf: t.Logf, LocalAddrs: func() ([]netip.Prefix, error) {
		return parsePrefixes("172.31.7.19/32", "203.0.113.7/32", "2001:db8::7/128", "127.0.0.0/8", "fe80::1/128", "172.31.7.19/32"), nil
	}}
	if err := s.denyLocalAddrs(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := "set-property --runtime " + InstancesSlice + " IPAddressDeny= IPAddressDeny=127.0.0.0/8 172.31.7.19/32 2001:db8::7/128 203.0.113.7/32 fe80::1/128"
	if got := ctl.joined(); got != want {
		t.Errorf("calls = %q, want exactly %q", got, want)
	}
	// The allow and the deny can never overlap: a resolver inside a local
	// prefix is refused by resolverAllow, so no allow at this level ever
	// contains a box address (allow beats deny in systemd's merged lists).
	allow, refused := resolverAllow([]byte("nameserver 172.31.7.19\nnameserver 10.0.0.2\n"), mustPrefixes(t, s.LocalAddrs))
	if len(allow) != 1 || allow[0] != "10.0.0.2/32" || len(refused) != 1 {
		t.Errorf("resolverAllow against the deny set = %v %v", allow, refused)
	}
}

// Unreadable addresses change nothing: the last deny stands and the error
// is returned (RunProbe makes it a failing line, so the box is not ready).
func TestDenyLocalAddrsKeepsTheLastDenyWhenAddressesCannotBeRead(t *testing.T) {
	ctl := &fakeCtl{}
	s := &Server{Systemctl: ctl.run, Logf: t.Logf, LocalAddrs: func() ([]netip.Prefix, error) { return nil, errors.New("fib_trie: permission denied") }}
	if err := s.denyLocalAddrs(context.Background()); err == nil {
		t.Fatal("no error")
	}
	if got := ctl.joined(); got != "" {
		t.Errorf("systemctl ran with no addresses to set: %q", got)
	}
}

// Preflight 2.24: counted over ticks, never wall time.
func TestDenyLoopReappliesOnAnAddressChange(t *testing.T) {
	ctl := &fakeCtl{}
	var mu sync.Mutex
	set := parsePrefixes("172.31.7.19/32")
	s := &Server{Systemctl: ctl.run, Logf: t.Logf, LocalAddrs: func() ([]netip.Prefix, error) { mu.Lock(); defer mu.Unlock(); return set, nil }}
	ticks, handled := make(chan time.Time), make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.denyLoopWith(ctx, ticks, func() { handled <- struct{}{} })
	tick := func() { ticks <- time.Time{}; <-handled }
	tick()
	if n := ctl.count("IPAddressDeny=172.31.7.19/32"); n != 1 {
		t.Fatalf("first tick applied the deny %d times, want 1", n)
	}
	for i := 0; i < 5; i++ {
		tick()
	}
	if n := ctl.count("set-property"); n != 1 {
		t.Errorf("an unchanged address set was re-applied: %d set-property calls over 6 ticks", n)
	}
	mu.Lock()
	set = parsePrefixes("172.31.7.19/32", "2001:db8::7/128") // an IPv6 address came up
	mu.Unlock()
	tick()
	if n := ctl.count("IPAddressDeny=172.31.7.19/32 2001:db8::7/128"); n != 1 {
		t.Errorf("the changed set was applied %d times on the next tick, want 1", n)
	}
}

// RunProbe applies the deny and writes the binary probe's list before the
// probe unit starts, so what the probe tests is what root just set.
func TestRunProbeDeniesAndListsBoxAddressesBeforeTheProbe(t *testing.T) {
	dir := t.TempDir()
	resolv := filepath.Join(dir, "resolv.conf")
	if err := os.WriteFile(resolv, []byte("nameserver 10.0.0.2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctl := &fakeCtl{}
	local := func() ([]netip.Prefix, error) { return parsePrefixes("172.31.7.19/32", "2001:db8::7/128"), nil }
	s, _ := newServer(t, ctl, func(s *Server) {
		s.ResolvConf, s.ExeRoot, s.LocalAddrs = resolv, filepath.Join(dir, "exe"), local
		s.ProbeOut = writeTemp(t, `{"ready":true,"lines":[]}`)
	})
	s.RunProbe(context.Background())
	ctl.mustHaveCallsInOrder(t, "set-property --runtime "+InstancesSlice+" IPAddressAllow=", "set-property --runtime "+InstancesSlice+" IPAddressDeny=", "start carlos-instance-probe.service")
	b, err := os.ReadFile(filepath.Join(s.ExeRoot, ProbeDirName, ProbeBoxAddrsName))
	if err != nil || string(b) != "172.31.7.19\n2001:db8::7\n" {
		t.Errorf("probe box-addrs = %q, %v", b, err)
	}
	// Unreadable addresses: not ready, and box-addr-deny itself says so
	// (resolver-allow reads the same addresses, so a check on either line
	// alone could pass for the wrong reason; preflight 2.22).
	s.LocalAddrs = func() ([]netip.Prefix, error) { return nil, errors.New("fib_trie: permission denied") }
	s.RunProbe(context.Background())
	rep, ok := s.Ready()
	if ok {
		t.Error("ready with no box addresses")
	}
	if verdictOf(rep, "box-addr-deny") != "fail" {
		t.Errorf("box-addr-deny = %q, want fail: %+v", verdictOf(rep, "box-addr-deny"), rep.Lines)
	}
}
```

Append to `internal/instanceexec/probe_hardening_test.go` (`//go:build linux`):

```go
// #367, binary probe half: the same rule as TestRootfsBoxAddrClosed (Task 7),
// now in the binary probe's report through networkAndIPCChecks.
func TestBinaryProbeBoxAddrClosed(t *testing.T) {
	e := goodEnv(t) // lists 10.0.3.17 and 2001:db8::7; sendUDP answers EPERM
	if r := runChecks(e); verdict(r, "box-addr") != "ok" {
		t.Fatalf("box-addr = %s: %s", verdict(r, "box-addr"), detail(r, "box-addr"))
	}
	e = goodEnv(t)
	inner := e.sendUDP
	e.sendUDP = func(network, addr string) error {
		if strings.HasPrefix(addr, "[2001:db8::7]") {
			return nil // reachable
		}
		return inner(network, addr)
	}
	if r := runChecks(e); r.Ready || verdict(r, "box-addr") != "fail" || !strings.Contains(detail(r, "box-addr"), "2001:db8::7") {
		t.Errorf("a reachable box address passed: %s %s", verdict(r, "box-addr"), detail(r, "box-addr"))
	}
	e = goodEnv(t)
	os.Remove(e.boxAddrs)
	if r := runChecks(e); r.Ready || verdict(r, "box-addr") != "fail" {
		t.Error("a missing box-addrs list passed")
	}
	// Both probes report it once: the rootfs probe no longer calls it itself.
	if n := countLines(runRootfsChecks(goodRootfsEnv(t)), "box-addr"); n != 1 {
		t.Errorf("the rootfs report has %d box-addr lines, want 1", n)
	}
}
```

Append to `internal/host/units_rootfs_test.go` (moved from Task 4):

```go
// Both probes are handed the box's own addresses as a root-owned file at
// /opt/carlos/box-addrs, and the instance templates are not (an instance
// has no business knowing them; the probe tests that they are closed).
func TestOnlyTheProbesBindTheBoxAddressList(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"carlos-instance-probe.service", "carlos-instance-rootfs-probe.service"} {
		if !strings.Contains(readUnit(t, name), ":/opt/carlos/box-addrs") {
			t.Errorf("%s does not bind /opt/carlos/box-addrs", name)
		}
	}
	for _, name := range []string{"carlos-instance@.service", "carlos-instance-gen@.service", "carlos-instance-sidecar@.service", "carlos-instance-cmd@.service", "carlos-instance-seed@.service", "carlos-instance-rootfs@.service", "carlos-instance-rootfs-gen@.service", "carlos-instance-rootfs-worker@.service", "carlos-instance-rootfs-cmd@.service"} {
		if strings.Contains(readUnit(t, name), "box-addrs") {
			t.Errorf("%s binds the box address list", name)
		}
	}
}
```

Write the small helpers the tests name if they do not exist (`parsePrefixes` exists from Task 7; `mustPrefixes`, `writeTemp`, `fakeCtl.count`, `verdictOf`, `detail`, `countLines`).

- [ ] **Step 2: Run the tests to verify they fail**

Run: `GOFLAGS=-mod=mod GOPROXY=off nice -n 19 go test ./internal/instancectl -run 'TestDenyLocalAddrs|TestDenyLoop|TestRunProbeDenies' -count=1 && GOFLAGS=-mod=mod GOPROXY=off nice -n 19 go test ./internal/instanceexec -run 'TestBinaryProbeBoxAddrClosed' -count=1 && GOFLAGS=-mod=mod GOPROXY=off nice -n 19 go test ./internal/host -run 'TestOnlyTheProbesBind' -count=1`
Expected: FAIL (`undefined: denyLocalAddrs`; the binary report has no `box-addr` line; the binary probe unit binds no list).

- [ ] **Step 3: Implement**

`hardening.go`: `denyLocalAddrs` as the Interfaces block says, built like `allowResolvers` (`:244-266`) with the deny key; prefixes rendered with `netip.Prefix.String()`, sorted, deduplicated; `s.lastDeny []netip.Prefix` under `s.mu`. `denyLoop`/`denyLoopWith`: each tick `localPrefixes()`, compare to `lastDeny` as sorted strings, call `denyLocalAddrs` on a difference, then the `#328` marked line, log the change (`instance-control: box addresses changed: <n> prefixes`); a read error is logged once per change of error text and otherwise ignored here (RunProbe turns it into a failing line on the probe's cadence). `server.go`: `RunProbe` gains the two calls after `allowResolvers` with their failing lines; `probeLoop` starts `denyLoop`; the production server gets `DenyEvery`.

`probe_hardening.go`: `networkAndIPCChecks` calls `boxAddrClosed` after `mdwe`, and `runRootfsChecks` drops its own call, so each probe reports `box-addr` once. `opt-own-build`'s `exactly` gains `"box-addrs"`: `exactly(e.optRoot, "app", "box-addrs", "carlos", "live")` (`:43-44`; a missing file fails `box-addr`, not this line). `carlos-instance-probe.service:31`: append ` /run/carlos-control/exe/_probe/box-addrs:/opt/carlos/box-addrs` to the existing `BindReadOnlyPaths=` line, outside its namespace block, with a comment (the box's own addresses, which the probe must find closed; #367).

- [ ] **Step 4: Run the tests to verify they pass**

Run: `GOFLAGS=-mod=mod GOPROXY=off nice -n 19 go test ./internal/instancectl ./internal/instanceexec ./internal/host -run 'TestDenyLocalAddrs|TestDenyLoop|TestProbeBoxAddrs|TestRunProbe|TestAllow|TestProbeRun|TestBinaryProbeBoxAddrClosed|TestRootfsBoxAddrClosed|TestMDWEHeld|TestProbe|TestRootfsProbe|TestOnlyTheProbesBind|TestRootfsTemplates|TestInstanceTemplates|TestNamespaceBlock' -count=1`
Expected: PASS (the binary probe's existing tests pass with `box-addr` and `mdwe` in their reports).

- [ ] **Step 5: Mutation checks**

Each by hand edit, confirmed with `git diff`, and reverted the same way.
1. Make `denyLocalAddrs` skip IPv6 prefixes: `TestDenyLocalAddrsRendersEveryLocalPrefix` fails.
2. Make `denyLocalAddrs` send `IPAddressDeny=` (the reset) when the addresses cannot be read: `TestDenyLocalAddrsKeepsTheLastDenyWhenAddressesCannotBeRead` fails.
3. Make `denyLoopWith` re-apply on every tick: `TestDenyLoopReappliesOnAnAddressChange` fails on the six-tick count.
4. Drop the `box-addr-deny` line from `RunProbe` (keep `resolver-allow`'s): `TestRunProbeDeniesAndListsBoxAddressesBeforeTheProbe` fails on its own assertion.
5. Remove the `box-addrs` bind from the binary probe unit: `TestOnlyTheProbesBindTheBoxAddressList` fails.

- [ ] **Step 6: Commit**

```bash
git add internal/instancectl internal/instanceexec internal/host/units/carlos-instance-probe.service internal/host/units_rootfs_test.go
git commit -m "instance-control: deny the box's own addresses on the instances slice and prove it in both probes (rootfs apps plan 2, task 7a; #367)"
```

---

### Task 8: Box facts, the placement refusal, `CARLOS_DEPLOYMENT_SINGLE_TENANT` and `rootfs_ready` (spec §5.7 box half, C1)

**Files:**
- Create: `internal/host/rootfsplacement.go`, `internal/host/rootfsplacement_test.go`
- Modify: `internal/hostenv/hostenv.go:70` (`Optional`), `hostenv_test.go`
- Modify: `internal/status/snapshot.go` (`Probes` after `FloorGuardReady` `:51`; `BoxMetrics` beside `floor_guard_ready` `:479`; the copy in `CollectBox` `:1058`)
- Modify: `internal/host/agent.go:487-489` (wiring right after `swapOn := swapArming(os.Getenv, eb)`, beside `eb.NestedOK` at `:480`), the status tick's `status.Probes` literal (`agent.go:4009`)
- Modify: `internal/activator/backend_exec.go` (`ExecBackend` gains the two fields `RootfsOK` and `RootfsPlacement`, declared here because this task's wiring assigns them; nil means no rootfs row starts, and nothing reads them until Task 9; preflight 1.5)
- Modify: `approved_rootfs_copy_test.go` (`rootfsCopyBuilt` gains RFS-2-C01 to C06, C11 and C12, whose deck file cell is `internal/host/rootfsplacement.go`)

**Interfaces:**
- Consumes: `registry.Route`, `registry.RuntimeRootfsV1`, `registry.FleetPlacement`; `release.FleetOwnerKey`, `release.FleetOwner`, `release.RouteAccount`, `release.Store` (`Get(ctx, key) ([]byte, string, error)`, a missing key `os.ErrNotExist`-wrapped; see the resolved open check at the top); `identity` and `fleetStore`, which `RunAgent` already resolves and opens once (`agent.go:371-384`: `resolveFleetIdentity` (`fleetidentity.go:53`), then `openDeployStore` (`agent.go:4560`, `openDeployStoreEnv` `:4582`)); `swapOn`, `swapArming`'s result (`rollout.go:170`, called once at `agent.go:487`); `instancectl.Client.ReadyRootfs` and `*instancectl.NotReadyError`.
- Produces:
  ```go
  // RootfsBoxFacts is what the box knows that decides whether a rootfs row may run here (spec §5.7).
  type RootfsBoxFacts struct {
      NestedReady  bool   // the nested gate passes: instancefs.SelfCheck, the three nosymfollow mounts, the control service's /ready
      RootfsReady  bool   // the control service's /ready/rootfs answered 204 this boot
      RootfsBlocked string // the first failing rootfs probe line's Check when RootfsReady is false
      SingleTenant bool   // CARLOS_DEPLOYMENT_SINGLE_TENANT=1
      Fleet        string // CARLOS_FLEET; "" on a platform box
      Pools        string // CARLOS_POOLS, so the refusal can say a pool is not ownership
      ClaimControl bool   // host lifecycle claim control is armed: rootfs launches are not built under it
      OverlapSwaps bool   // swapArming's answer (rollout.go:170): CARLOS_SWAP=overlap with generations and their containment on, the condition the rollout scheduler arms on (Plan 3 D2; Plan 3's ArmRootfs is the runtime half)
      // FleetOwner reports whether acct owns Fleet (the console-written record at release.FleetOwnerKey). nil on a non-fleet box.
      FleetOwner func(acct string) (bool, error)
  }
  var ErrRootfsPlacement = errors.New("rootfs placement refused")
  // RootfsBoxReady is the box-local half (deviation 7): the first failing rule, wrapping ErrRootfsPlacement, in this order: claim control armed (RFS-2-C06); not nested-ready (RFS-2-C01); rootfs probe not passed (RFS-2-C02); overlap swaps not configured (RFS-2-C11). It reads no row, so the status snapshot publishes it as rootfs_ready.
  func RootfsBoxReady(f RootfsBoxFacts) error
  // OwnBoxAllowed is the ownership half, for any row, binary or rootfs (exported for Plan 4 and the R8 follow-up owner door; #328 v1 does not call it): SingleTenant allows; a non-fleet box refuses (RFS-2-C03, or RFS-2-C12 naming the pool when Pools is set); a fleet box with no FleetOwner, an owner read that fails, or an owner record naming another account refuses (RFS-2-C04, RFS-2-C04 with the error, RFS-2-C05). Wraps ErrRootfsPlacement.
  func OwnBoxAllowed(f RootfsBoxFacts, rt registry.Route) error
  // RootfsPlacementAllowed is the box-side half of spec §5.7: nil for a row that is not a rootfs row; else RootfsBoxReady(f), then OwnBoxAllowed(f, rt).
  func RootfsPlacementAllowed(f RootfsBoxFacts, rt registry.Route) error
  // rootfsBlockedWord is the closed check word for rootfs_blocked: "claim-control", "nested", the failing probe line's Check, or "overlap-swaps"; "" when RootfsBoxReady is nil.
  func rootfsBlockedWord(f RootfsBoxFacts) string
  // fleetOwnerCheck reads release.FleetOwnerKey(acct, fleet) from the deployment store (body, _, err := store.Get(ctx, key)), bounded by 10 s, cached 5 minutes on a positive answer and 30 s on a negative one. An os.ErrNotExist-wrapped error is (false, nil) and cached as a negative: every Store answers a missing key so, and the fleet door answers another account's key with the same 404. A record whose Fleet or Account differ from the key is (false, nil). Any other error (a 5xx, a timeout, an S3 AccessDenied on a box whose IAM user lacks s3:ListBucket) is returned and never cached, so it is RFS-2-C04 with the error, never a verdict.
  func fleetOwnerCheck(store release.Store, fleet string, now func() time.Time) func(acct string) (bool, error)
  // singleTenant is CARLOS_DEPLOYMENT_SINGLE_TENANT: "1" is true; "" and "0" are false; anything else is false and logged once.
  func singleTenant(getenv func(string) string) bool
  // rootfsBoxFacts builds the facts the wake and the status probe share, from the agent's wiring. Called per check (the readiness answer is live).
  func (a *agentRootfs) facts() RootfsBoxFacts
  ```
  `status.Probes` gains `RootfsReady bool` and `RootfsBlocked string`; `BoxMetrics` gains `RootfsReady bool \`json:"rootfs_ready,omitempty"\`` and `RootfsBlocked string \`json:"rootfs_blocked,omitempty"\`` (private metrics, directly on `BoxMetrics` beside `Layout`, not inside `LayoutReport`: Plan 4's `boxRootfsReady` reads `b.Metrics.RootfsReady`; a check word carries no host). The agent sets `RootfsReady = RootfsBoxReady(facts) == nil` and `RootfsBlocked = rootfsBlockedWord(facts)` (deviation 7): every box-local rule, so a console that sees `rootfs_ready` knows the box would start a rootfs row whose ownership holds. `hostenv.Optional` gains `"CARLOS_DEPLOYMENT_SINGLE_TENANT"` in sorted position.

- [ ] **Step 1: Write the failing tests**

Create `internal/host/rootfsplacement_test.go`:

```go
package host

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func rootfsRow(acct string) registry.Route {
	return registry.Route{Host: "shop.example.com", Kind: "instance", Hibernate: true, Runtime: registry.RuntimeRootfsV1, Account: acct, Region: "fleet/pi"}
}

func ownerYes(string) (bool, error) { return true, nil }
func ownerNo(string) (bool, error)  { return false, nil }

// Spec §8: shared box, flat box, unready box, each refused from the box
// side; and the ownership rules of §5.7 in both their forms.
func TestRootfsPlacementAllowed(t *testing.T) {
	t.Parallel()
	ready := RootfsBoxFacts{NestedReady: true, RootfsReady: true, OverlapSwaps: true}
	cases := []struct {
		name  string
		facts RootfsBoxFacts
		rt    registry.Route
		want  string // "" = allowed
	}{
		{"not a rootfs row", RootfsBoxFacts{}, registry.Route{Host: "blog.example.com", Kind: "instance"}, ""},
		{"claim control armed", RootfsBoxFacts{NestedReady: true, RootfsReady: true, SingleTenant: true, OverlapSwaps: true, ClaimControl: true}, rootfsRow("acct1"), "claim control"},
		{"flat box", RootfsBoxFacts{NestedReady: false, RootfsReady: false, SingleTenant: true}, rootfsRow("acct1"), "nested isolation"},
		{"rootfs probe not passed", RootfsBoxFacts{NestedReady: true, RootfsReady: false, RootfsBlocked: "root-image", SingleTenant: true, OverlapSwaps: true}, rootfsRow("acct1"), "root-image"},
		{"overlap swaps off", RootfsBoxFacts{NestedReady: true, RootfsReady: true, SingleTenant: true}, rootfsRow("acct1"), "overlap"},
		{"single tenant, any box", RootfsBoxFacts{NestedReady: true, RootfsReady: true, SingleTenant: true, OverlapSwaps: true}, rootfsRow("acct1"), ""},
		{"shared platform box", ready, rootfsRow("acct1"), "shared"},
		{"dedicated pool is not ownership", func() RootfsBoxFacts { f := ready; f.Pools = "gold"; return f }(), rootfsRow("acct1"), "pool"},
		{"fleet box, owner unknown", func() RootfsBoxFacts { f := ready; f.Fleet = "pi"; return f }(), rootfsRow("acct1"), "cannot confirm"},
		{"fleet box, owner read fails", func() RootfsBoxFacts { f := ready; f.Fleet = "pi"; f.FleetOwner = func(string) (bool, error) { return false, errors.New("store down") }; return f }(), rootfsRow("acct1"), "cannot confirm"},
		{"fleet box, another account", func() RootfsBoxFacts { f := ready; f.Fleet = "pi"; f.FleetOwner = ownerNo; return f }(), rootfsRow("acct2"), "does not own"},
		{"fleet box, the owner", func() RootfsBoxFacts { f := ready; f.Fleet = "pi"; f.FleetOwner = ownerYes; return f }(), rootfsRow("acct1"), ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := RootfsPlacementAllowed(c.facts, c.rt)
			if c.want == "" {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				return
			}
			if err == nil || !errors.Is(err, ErrRootfsPlacement) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want ErrRootfsPlacement mentioning %q", err, c.want)
			}
		})
	}
}

// The two halves are what RootfsPlacementAllowed is made of, and the
// ownership half holds for a binary row exactly as for a rootfs one (Plan 4
// and the R8 follow-up read it for any row).
func TestPlacementHalves(t *testing.T) {
	t.Parallel()
	own := RootfsBoxFacts{Fleet: "pi", FleetOwner: ownerYes} // not nested, no probe: the box-local half fails
	if err := OwnBoxAllowed(own, registry.Route{Host: "blog.example.com", Kind: "instance", Account: "acct1"}); err != nil {
		t.Errorf("ownership refused a binary row on its owner's fleet: %v", err)
	}
	if err := RootfsBoxReady(own); err == nil {
		t.Error("a box that is not nested-ready reported rootfs-ready")
	}
	if w := rootfsBlockedWord(RootfsBoxFacts{NestedReady: true, RootfsReady: true}); w != "overlap-swaps" {
		t.Errorf("rootfsBlockedWord = %q", w)
	}
}

// The owner check asks the store for the account's own record, keyed by
// the ROW's account and the BOX's fleet, so another account's record can
// never vouch for this row (bucket records are not a tenancy boundary:
// the record read is for the account being judged). Cache order fixed per
// preflight 2.25: a negative answer is re-read after its 30 s expire, and
// only a FRESH negative can be served from the cache under a store fault.
func TestFleetOwnerCheckReadsTheRowsAccountRecord(t *testing.T) {
	t.Parallel()
	s := &faultStore{Store: release.NewDirStore(t.TempDir())} // test-only: Get fails once with the error failNext sets
	body, _ := json.Marshal(release.FleetOwner{Fleet: "pi", Account: "acct1"})
	if _, err := s.Put(context.Background(), release.FleetOwnerKey("acct1", "pi"), body, ""); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	check := fleetOwnerCheck(s, "pi", func() time.Time { return now })
	if ok, err := check("acct1"); !ok || err != nil {
		t.Fatalf("owner: %v %v", ok, err)
	}
	if ok, err := check("acct2"); ok || err != nil {
		t.Fatalf("non-owner (absent record): %v %v", ok, err)
	}
	// A record at the right key naming another fleet or account is no proof.
	forged, _ := json.Marshal(release.FleetOwner{Fleet: "other", Account: "acct3"})
	s.Put(context.Background(), release.FleetOwnerKey("acct3", "pi"), forged, "")
	if ok, _ := check("acct3"); ok {
		t.Error("a mismatched record vouched")
	}
	// Positive answers are cached for five minutes.
	s.Delete(context.Background(), release.FleetOwnerKey("acct1", "pi"))
	if ok, _ := check("acct1"); !ok {
		t.Error("a positive answer was not cached")
	}
	now = now.Add(6 * time.Minute)
	if ok, _ := check("acct1"); ok {
		t.Error("a positive answer outlived its cache")
	}
	// acct2's first negative expired long ago: this is a fresh read, and a
	// fresh negative is cached for thirty seconds.
	if ok, err := check("acct2"); ok || err != nil {
		t.Fatalf("fresh negative: %v %v", ok, err)
	}
	s.failNext(errors.New("store down"))
	if ok, err := check("acct2"); ok || err != nil {
		t.Errorf("a negative answer within 30 s should be served from the cache: %v %v", ok, err)
	}
	now = now.Add(time.Minute)
	s.failNext(errors.New("store down"))
	if _, err := check("acct2"); err == nil {
		t.Error("a store failure after the cache expired must be an error, never a verdict")
	}
	// An error is never cached: the next read goes to the store again.
	if ok, err := check("acct2"); ok || err != nil {
		t.Errorf("after a failed read: %v %v, want a fresh negative", ok, err)
	}
}

func TestSingleTenantSetting(t *testing.T) {
	t.Parallel()
	for v, want := range map[string]bool{"1": true, "": false, "0": false, "yes": false, "true": false} {
		if got := singleTenant(func(string) string { return v }); got != want {
			t.Errorf("singleTenant(%q) = %v", v, got)
		}
	}
}
```

`faultStore` is a test-only wrapper in `rootfsplacement_test.go`: it embeds a `release.Store` (a `release.NewDirStore(t.TempDir())`, as `boxreference_test.go:67` uses) and `failNext(err)` makes its next `Get` return that error, mutex-guarded (preflight 2.25; `internal/host` has no `newFakeStore`). Append to `internal/hostenv/hostenv_test.go`:

```go
func TestSingleTenantIsAnAllowedHostEnvVariable(t *testing.T) {
	if !Allowed("CARLOS_DEPLOYMENT_SINGLE_TENANT") {
		t.Fatal("CARLOS_DEPLOYMENT_SINGLE_TENANT is not in the host.env allowlist")
	}
	if !sort.StringsAreSorted(Optional) {
		t.Error("Optional is no longer sorted")
	}
}
```

In `internal/status`, extend the existing snapshot round-trip test (grep `FloorGuardReady` in `snapshot_test.go`) with `RootfsReady: true, RootfsBlocked: ""` and assert `rootfs_ready` lands in the private metrics JSON and never in the public `Box`/fleet shape (`BuildFleet` copies by name, as `Layout`'s comment at `:594` says).

- [ ] **Step 2: Run the tests to verify they fail**

Run: `GOFLAGS=-mod=mod GOPROXY=off nice -n 19 go test ./internal/host -run 'TestRootfsPlacement|TestPlacementHalves|TestFleetOwnerCheck|TestSingleTenant' -count=1 && GOFLAGS=-mod=mod GOPROXY=off nice -n 19 go test ./internal/hostenv ./internal/status -run 'TestSingleTenant|TestRootfs|TestSnapshot' -count=1`
Expected: FAIL to build in `host` and `hostenv`.

- [ ] **Step 3: Implement**

`rootfsplacement.go` as the Interfaces block says. `RootfsPlacementAllowed` builds each refusal with `fmt.Errorf("%w: %s", ErrRootfsPlacement, <string table text>)`. `fleetOwnerCheck` uses `body, _, err := store.Get(ctx, key)` (three results) with `context.WithTimeout(10*time.Second)`; `errors.Is(err, os.ErrNotExist)` is `(false, nil)`, cached 30 s (the fleet door answers 404 for another account's prefix as for a missing key, `edge/storedoor.go:155-163`, and its client maps a 404 to `os.ErrNotExist`, `fleetapi.go:150`; that is the right reading). Every other error is returned and not cached. Copy: the refusal texts are the deck's RFS-2-C01 to C06, C11 and C12, literals in this file (`<check>` and `<pool>` are `%s`); add the eight ids to `rootfsCopyBuilt` under `// Plan 2 Task 8: the box-side placement refusal (internal/host/rootfsplacement.go)`. `hostenv.go`: add the name to `Optional` between `CARLOS_BACKHAUL_MAX_INFLIGHT` and `CARLOS_DNS_PROVIDER`. `snapshot.go`: the four fields and the copy in `CollectBox`.

`agent.go` wiring, right after `swapOn := swapArming(os.Getenv, eb)` (`:487`; `eb.NestedOK` is set at `:480`): build `rf := &agentRootfs{nested: eb.NestedOK, control: eb.Control (asserted to the client type), single: singleTenant(os.Getenv), fleet: identity.Fleet ("" when identErr is errNotFleetBox or any other error), pools: os.Getenv("CARLOS_POOLS"), claim: eb.Cfg.HostWrites.Enabled, overlap: swapOn}`. `overlap` is `swapArming`'s returned value, never a second call: `swapArming` logs, checks delegation and asks for a real placement, and its answer is what `activator.SetGenerations` and `eb.GenContainment` already got (preflight 2.27). On a fleet box whose `fleetStore` opened (`agent.go:378-384`), `rf.owner = fleetOwnerCheck(fleetStore, identity.Fleet, time.Now)`; with no `fleetStore`, `rf.owner` stays nil, which `OwnBoxAllowed` reads as RFS-2-C04. Set `eb.RootfsOK = rf.ready` (calls `ReadyRootfs` under `DeadlineReady`) and `eb.RootfsPlacement = func(rt registry.Route) error { return RootfsPlacementAllowed(rf.facts(), rt) }` (the two fields this task declares on `ExecBackend`). In the status tick's `status.Probes` literal (`agent.go:4009`), set `RootfsReady = RootfsBoxReady(rf.facts()) == nil` and `RootfsBlocked = rootfsBlockedWord(rf.facts())` (thread `rf` to the tick as the tick's other probes are threaded); on a box with no control client both stay zero.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `GOFLAGS=-mod=mod GOPROXY=off nice -n 19 go test ./internal/host ./internal/hostenv ./internal/status -run 'TestRootfs|TestPlacementHalves|TestFleetOwner|TestSingleTenant|TestSnapshot|TestSeed|TestFetch|TestHostEnv|TestSwapArming' -count=1 && GOFLAGS=-mod=mod GOPROXY=off nice -n 19 go test . -run 'TestRootfsBuiltCopy|TestRootfsCopy' -count=1 && GOFLAGS=-mod=mod GOPROXY=off go build ./internal/activator`
Expected: PASS; the copy gate finds the eight rows in `internal/host/rootfsplacement.go`.

- [ ] **Step 5: Mutation checks**

Each by hand edit, confirmed with `git diff`, and reverted the same way. Make `RootfsPlacementAllowed` treat `Pools != ""` as ownership: `dedicated pool is not ownership` fails (spec B1-1). Make `fleetOwnerCheck` accept any record at the key without comparing fields: the forged-record assertion fails. Make it cache an error as a negative: the last assertion of `TestFleetOwnerCheckReadsTheRowsAccountRecord` fails.

- [ ] **Step 6: Commit**

```bash
git add internal/host/rootfsplacement.go internal/host/rootfsplacement_test.go internal/host/agent.go internal/hostenv internal/status internal/activator/backend_exec.go approved_rootfs_copy_test.go
git commit -m "host: the box-side rootfs placement refusal, the single-tenant setting and rootfs_ready (rootfs apps plan 2, task 8)"
```

---

### Task 9: The agent's rootfs start path (spec §5.2 environment, C1, C4)

**Files:**
- Modify: `internal/activator/control.go:17-42` (a `RootfsControl` interface beside `GenControl` at `:38`), `internal/activator/genbackend.go:281` (`GenTier` answers `rootfsTier` for a rootfs row) and `backend_exec.go:418` (`tier` likewise)
- Modify: `internal/activator/backend_exec.go` (`Start` `:1834`; `StartGenExe` `:1879`; `LegacyRunGone` `:2615`; `spawnHealthTimeout` `:43`; the `RootfsOK` and `RootfsPlacement` fields were declared in Task 8 and are read here)
- Create: `internal/activator/rootfs.go`
- Modify: `internal/activator/unitproc.go:102-130` (`newUnitProcFor` `:102`, `unitName` `:111`, `stopRole` `:121` become runtime-aware), `prepare.go:275` (`writeLaunchFor`; `writeRootfsLaunchFor` beside it)
- Modify: `approved_rootfs_copy_test.go` (`rootfsCopyBuilt` gains RFS-2-C09, whose deck file cell is `internal/activator/rootfs.go`)
- Modify: `internal/activator/unitproc_test.go:24` (`fakeControl` implements `RootfsControl`)
- Modify: `internal/activator/cmdunit.go:256-283` (`cmdUnit.Poll`, `StopAndSettle`), `backend_exec.go:1647-1660` (`waitRoleCgroupEmpty` names the unit through `unitNameFor`)
- Create: `internal/activator/rootfs_test.go`

**Interfaces:**
- Consumes: Task 5's client verbs; Task 1's names; Task 8's `ExecBackend.RootfsOK` and `RootfsPlacement`; `registry.RuntimeRootfsV1`; `b.LiveIdentity` (`backend_exec.go:1760`, which materializes the live link through `ensureLiveLink`'s `Materialize` hook, `:1739-1750`), `release.VerifyStaged`, `b.GenTier`, `prepareKeyedAt(rt, role, sock, gen, steps *wakeSteps) (instancePaths, *edge.ControlListener, *logListener, map[string]string, instancekey.Layer, error)` (`prepare.go:59`; the `steps` parameter is b612e710's), `wakeSteps` (`wakesteps.go:12`), `agentOwnedVars` (`:2310`), `childEnv` (`:2818`), `waitHealthyCtx`, `normalizeSocketMode`, `runExecGate`, `markStartUncertain`, `killFailedGen`'s pattern.
- Produces:
  ```go
  // RootfsControl is the rootfs half of the instance-control channel (rootfs apps plan 2). A Control without it refuses every rootfs start.
  type RootfsControl interface {
      StartRootfs(ctx context.Context, host string, gen uint64, memoryMax int64, img instancectl.StagedImage) (string, error)
      StartRootfsWorker(ctx context.Context, host, name string, memoryMax int64, img instancectl.StagedImage) (string, error)
      StopRootfs(ctx context.Context, host string, role instancectl.Role, gen uint64, worker string) error
      CmdRootfs(ctx context.Context, host string, memoryMax int64, img instancectl.StagedImage) (string, error)
      CmdStatusRootfs(ctx context.Context, host, invocation string) (instancectl.CmdStatus, error)   // the rootfs cmd unit's long-poll (Astra R1 finding 1)
      ReadyRootfs(ctx context.Context) error
  }
  var _ RootfsControl = (*instancectl.Client)(nil)

  // cmdUnit (cmdunit.go:245) is runtime-aware through rt.Runtime, with no new field: Poll uses rootfsControl().CmdStatusRootfs and StopAndSettle uses StopRootfs(ctx, host, RoleCmd, 0, "") for a rootfs row, Control.CmdStatus and Control.Stop(RoleCmd) for a binary one; both wait on waitRoleCgroupEmpty, which names the unit through unitNameFor. Plan 3 builds &cmdUnit{b, rt, inv, out, errs} for a rootfs row as for a binary one.
  // waitRoleCgroupEmpty (backend_exec.go:1647) reads cgroup.events of unitNameFor(rt, role, 0), so the termination proof is of the unit that ran.

  // ExecBackend's two fields, declared in Task 8 and read here:
  //   RootfsOK        func() error                    // the rootfs probe passed on this boot; nil: no rootfs row starts
  //   RootfsPlacement func(rt registry.Route) error   // host.RootfsPlacementAllowed with the box's facts; nil: no rootfs row starts
  // rootfsGates is every refusal a rootfs start makes before it touches anything, in this order (preflight 2.28):
  // nestedGate; the flat-row check (a rootfs row whose layout is not nested: RFS-2-C01's text); RootfsOK (nil: errNoRootfsControl);
  // RootfsPlacement(rt) (nil: errNoRootfsControl); claim control armed (b.Cfg.HostWrites.Enabled: ErrClaimIsolationUnavailable,
  // as startRole, containment.go:329); b.rootfsControl() (a Control that is not a RootfsControl: errNoRootfsControl). It runs BEFORE LiveIdentity, so a refused start never materializes the live link or
  // asks root to stage anything.
  func (b *ExecBackend) rootfsGates(rt registry.Route) error

  // rootfsHealthTimeout is a rootfs web process's health bound (spec §5.2: at most 120 s). A var so tests can shrink it; Plan 3's healthBoundFor reads it.
  var rootfsHealthTimeout = release.RootfsHealthTimeout
  // rootfsTier is a rootfs row's memory tier (R9, deviation 9): GenTier and tier answer it for rt.Runtime == registry.RuntimeRootfsV1, before TierOf is consulted.
  // It is the BASE tier: #328 P3 T3 wraps the base as SizedLimit(rt, base), so an operator size wins and rootfs is the default under it
  // (gap 2 of "Coordination with #328/#329"). Keep the rootfs answer in the one place the base is computed, so that wrap covers it.
  var rootfsTier = cgroup.TierChildren
  var errNoRootfsControl = errors.New("activator: the instance control channel cannot start a rootfs instance")
  // rootfsOwnedNames are set by the agent on every rootfs launch, whatever the instance's files say.
  var rootfsOwnedNames = []string{"CARLOS_SOCKET", "CARLOS_DB"}
  func rootfsVars(vars map[string]string, sock, dbPath string) map[string]string
  // startRootfs is Start for a rootfs row after rootfsGates passed: the two-file launch, root's start, the 120 s health wait. id is the image to run: Start resolves it from the live link (LiveIdentity) after the gates; StartGenExe passes the recorded one.
  func (b *ExecBackend) startRootfs(ctx context.Context, rt registry.Route, sock string, n uint64, id release.StagedIdentity) (Proc, string, error)
  func (b *ExecBackend) rootfsControl() (RootfsControl, error)
  func (b *ExecBackend) writeRootfsLaunchFor(p instancePaths, role instancectl.Role, gen uint64, host, process string, env []string) error
  // unitNameFor is unitName with the runtime: a rootfs row's units are the rootfs templates'.
  func unitNameFor(rt registry.Route, role instancectl.Role, gen uint64) string
  func (b *ExecBackend) stopRole(ctx context.Context, rt registry.Route, role instancectl.Role, gen uint64) error   // signature change: rt instead of host
  ```
  `Start` (`:1834`): before the layout switch, `if rt.Runtime == registry.RuntimeRootfsV1 { if err := b.rootfsGates(rt); err != nil { return nil, "", err }; return b.startRootfsFromLive(ctx, rt, rt.Socket, 0) }`; a rootfs row whose layout is not nested refuses in `rootfsGates` with RFS-2-C01's text (never the `childProc` path: spec anti-goal "a rootfs app running flat"). `StartGenExe` dispatches the same way, `rootfsGates` first, with `id` and the generation's own socket (`g.Socket`, the `sock` `rootfsVars` puts in `CARLOS_SOCKET`, Plan 3 D1). `startRootfsFromLive` is `LiveIdentity` + `VerifyStaged` + `startRootfs`, so the Materialize hook and its root-stage relay run only after every gate passed (preflight 2.28). `startRootfs`, in order: `var steps wakeSteps; steps.begin(time.Now())`; `unitGen(n)`; `steps.mark(.., "build")`; `var prep wakeSteps; p, ctl, logs, fileEnv, keyLayer, err := b.prepareKeyedAt(rt, instancectl.RoleRun, sock, gen, &prep)` (the current signature; preflight 2.29, 5.17; `keyLayer` goes on the handle as `spawnUnitFrom` keeps it, instance-key ruling 29); `childVars := rootfsVars(b.agentOwnedVars(rt, sock+".control", fileEnv, ctl != nil), sock, p.dbPath)`; `steps.mark(.., "prepare ("+prep.String()+")")`; `writeRootfsLaunchFor(p, RoleRun, gen, rt.Host, release.ProcessWeb, childEnv(childVars))` writing `Launch{Schema: LaunchSchemaRootfs, Host, Runtime: RuntimeRootfsV1, Process: web, Env}` with no `Argv`; `steps.mark(.., "launch file")`; `runExecGate`; `steps.mark(.., "gate")`; `rc.StartRootfs(ctx, host, gen, tier.MemoryMax, StagedImage{Path: id.StagedPath, Version: id.Version, Digest: id.Digest, Process: release.ProcessWeb})` with `tier = b.GenTier(rt, id.Version)`; `steps.mark(.., "root start")`; the failure handling of `spawnUnitFrom` (`backend_exec.go:2464-2519`) applied with `instancectl.ErrStagedImage` in `ErrStagedExe`'s place; the started line `activator: <host>: started <unit> memory.max=<n> (<steps>)` exactly as `spawnUnitFrom` logs it; `newUnitProcFor` with the rootfs unit name; `waitHealthyCtx(ctx, sock, rootfsHealthTimeout)`; on failure the stop-and-return shape of `startUnitAt` (`backend_exec.go:2566-2595`), the error carrying RFS-2-C09. There is **no egress slot in the activator** (Plan 5 is withdrawn; #328 asserts egress in root's own start functions, Task 5 step 6a; preflight 7.6). `LegacyRunGone` (`:2615`) stops `unitNameFor(rt, RoleRun, 0)` through `StopRootfs` when the row is rootfs. Copy: RFS-2-C09 is a literal in `internal/activator/rootfs.go`, and the agent's forms of C01 (flat row) and C07 sit beside it with texts identical to the deck's (their deck cells name the other file); add C09 to `rootfsCopyBuilt` under `// Plan 2 Task 9: the agent's rootfs start (internal/activator/rootfs.go)`.

- [ ] **Step 1: Write the failing tests**

Create `internal/activator/rootfs_test.go`, on `fakeControl` (`unitproc_test.go:24`) extended with `StartRootfs`, `StartRootfsWorker`, `StopRootfs`, `CmdRootfs`, `ReadyRootfs` recording `"start-rootfs <host> gen=<n> memory_max=<m> process=<p> version=<v>"` and so on, and the backend fixture the existing unit tests use (grep `newTestBackend` or the helper `TestStartUnit*` tests build; nested data dir and run dir overrides). The fixture stages a fake image at `release.VersionPath(opt, acct, "v1", app)` and points `live/<host>` at it. Health: the tests that need a healthy wake bind a listener on the socket path inside `fakeControl.onStart`, as the existing unit-start tests do.

```go
func rootfsRoute(b *ExecBackend) registry.Route {
	rt := nestedRoute(b, "shop.example.com") // the fixture's nested row builder
	rt.Runtime = registry.RuntimeRootfsV1
	rt.App, rt.Account, rt.Version = "shop", "acct1", "v1"
	return rt
}

func TestRootfsStartAsksRootForTheImageWithWebAndNeverTheBinaryStart(t *testing.T) {
	b, ctl := newRootfsBackend(t) // RootfsOK and RootfsPlacement both nil-error
	rt := rootfsRoute(b)
	ctl.onStart = serveHealthy(t, rt.Socket)
	p, ver, err := b.Start(context.Background(), rt)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer p.Stop(context.Background())
	img := ctl.lastRootfsImage()
	if img.Process != release.ProcessWeb || img.Version != "v1" || img.Path != release.VersionPath(b.OptDir, "acct1", "v1", "shop") || img.Digest == "" {
		t.Errorf("image named to root = %+v", img)
	}
	if ver != "v1" {
		t.Errorf("spawn version %q", ver)
	}
	for _, c := range ctl.calls {
		if strings.HasPrefix(c, "start shop.example.com") || strings.HasPrefix(c, "start-gen") {
			t.Errorf("a binary start was sent for a rootfs row: %q", c)
		}
	}
	if up := p.(*unitProc); up.unit != instancectl.RootfsUnitName(instancectl.RoleRun, rt.Host) {
		t.Errorf("proc watches %q", up.unit)
	}
}

// Spec §5.2: the web process gets its socket and database as environment,
// agent-owned, and its launch file names no argv.
func TestRootfsLaunchFileCarriesSocketAndDBAndNoArgv(t *testing.T) {
	b, ctl := newRootfsBackend(t)
	rt := rootfsRoute(b)
	// The tenant tries to redirect both through its own env file.
	writeInstanceEnv(t, b, rt, "CARLOS_DB=/etc/passwd\nCARLOS_SOCKET=/run/carlos/other.sock\nRAILS_ENV=production\n")
	ctl.onStart = serveHealthy(t, rt.Socket)
	p, _, err := b.Start(context.Background(), rt)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Stop(context.Background())
	l := readLaunchFile(t, b, rt, instancectl.RoleRun) // instancectl.Launch
	if l.Schema != instancectl.LaunchSchemaRootfs || l.Runtime != registry.RuntimeRootfsV1 || l.Process != release.ProcessWeb || len(l.Argv) != 0 {
		t.Errorf("launch = %+v", l)
	}
	env := envMap(l.Env)
	if env["CARLOS_SOCKET"] != rt.Socket || env["CARLOS_DB"] != rt.DBPath {
		t.Errorf("agent-owned variables lost to the tenant's file: socket=%q db=%q", env["CARLOS_SOCKET"], env["CARLOS_DB"])
	}
	if env["RAILS_ENV"] != "production" || env["CARLOS_HOST"] != rt.Host {
		t.Errorf("env = %v", env)
	}
}

// C1 from the agent: every gate refuses before root is asked, before any
// listener is bound, before a launch file is written, and before the live
// link is materialized (preflight 2.28: the Materialize hook relays a stage
// to root, so it is "asking root" too).
func TestRootfsStartRefusesBeforeRootOnEveryGate(t *testing.T) {
	cases := map[string]func(b *ExecBackend){
		"no rootfs channel":    func(b *ExecBackend) { b.Control = plainControl(b.Control) }, // a Control without RootfsControl
		"rootfs probe failed":  func(b *ExecBackend) { b.RootfsOK = func() error { return errors.New("root-image fail") } },
		"no rootfs gate":       func(b *ExecBackend) { b.RootfsOK = nil },
		"placement refused":    func(b *ExecBackend) { b.RootfsPlacement = func(registry.Route) error { return fmt.Errorf("%w: shared", ErrRootfsPlacementAgent) } },
		"no placement gate":    func(b *ExecBackend) { b.RootfsPlacement = nil },
		"claim control armed":  func(b *ExecBackend) { b.Cfg.HostWrites.Enabled = true },
		"flat row":             func(b *ExecBackend) { /* the case sets the row flat below */ },
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			b, ctl := newRootfsBackend(t)
			mut(b)
			rt := rootfsRoute(b)
			os.Remove(b.liveLink(rt.Host)) // so LiveIdentity would have to materialize it
			materialized := 0
			b.Materialize = func(context.Context, string) error { materialized++; return errors.New("not in this test") }
			if name == "flat row" {
				rt.DBPath, rt.Socket = provision.DefaultDBPath(b.DataDir, rt.Host), provision.DefaultSocket(rt.Host)
			}
			_, _, err := b.Start(context.Background(), rt)
			if err == nil {
				t.Fatal("started")
			}
			if len(ctl.calls) != 0 {
				t.Errorf("root was asked: %v", ctl.calls)
			}
			if materialized != 0 {
				t.Errorf("the live link was materialized %d times before the gate", materialized)
			}
			if _, serr := os.Stat(filepath.Join(provision.InstanceDir(b.DataDir, rt.Host), instancectl.LaunchFileName(instancectl.RoleRun))); serr == nil {
				t.Error("a launch file was written before the gate")
			}
			if name == "flat row" && !strings.Contains(err.Error(), "nested isolation") {
				t.Errorf("flat row error = %v", err)
			}
		})
	}
}

func TestRootfsStartRefusesWhenRootRefusesTheImageAndCleansUp(t *testing.T) {
	b, ctl := newRootfsBackend(t)
	ctl.startErr = fmt.Errorf("%w: digest", instancectl.ErrStagedImage)
	rt := rootfsRoute(b)
	_, _, err := b.Start(context.Background(), rt)
	if !errors.Is(err, instancectl.ErrStagedImage) {
		t.Fatalf("err = %v", err)
	}
	// Root refused before it laid anything out: no stop is needed and the
	// control listener is closed (the socket path is free again).
	if ln, lerr := net.Listen("unix", rt.Socket+".control"); lerr != nil {
		t.Errorf("control listener still bound: %v", lerr)
	} else {
		ln.Close()
	}
}

// R9: a rootfs row runs in the 1 GiB tier, and root is asked with it.
func TestRootfsRowsGetTheChildrenTier(t *testing.T) {
	b, ctl := newRootfsBackend(t)
	rt := rootfsRoute(b)
	if got := b.GenTier(rt, "v1"); got != cgroup.TierChildren {
		t.Fatalf("GenTier = %+v, want TierChildren", got)
	}
	ctl.onStart = serveHealthy(t, rt.Socket)
	p, _, err := b.Start(context.Background(), rt)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Stop(context.Background())
	ctl.mustHaveCallPrefix(t, fmt.Sprintf("start-rootfs shop.example.com gen=0 memory_max=%d", cgroup.TierChildren.MemoryMax))
}

func TestRootfsHealthBoundIs120Seconds(t *testing.T) {
	if rootfsHealthTimeout != 120*time.Second {
		t.Fatalf("rootfsHealthTimeout = %v", rootfsHealthTimeout)
	}
	// And a rootfs wake uses it: with a short override the wake fails with the
	// rootfs line, and the unit is stopped through the rootfs verb.
	old := rootfsHealthTimeout
	rootfsHealthTimeout = 200 * time.Millisecond
	t.Cleanup(func() { rootfsHealthTimeout = old })
	b, ctl := newRootfsBackend(t)
	rt := rootfsRoute(b)
	_, _, err := b.Start(context.Background(), rt) // nothing serves the socket
	if err == nil || !strings.Contains(err.Error(), "did not answer on its socket") {
		t.Fatalf("err = %v", err)
	}
	ctl.mustHaveCallPrefix(t, "stop-rootfs shop.example.com role=run gen=0")
}

func TestRootfsStopAndObserveUseTheRootfsUnitName(t *testing.T) {
	b, ctl := newRootfsBackend(t)
	rt := rootfsRoute(b)
	ctl.onStart = serveHealthy(t, rt.Socket)
	p, _, err := b.Start(context.Background(), rt)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctl.mustHaveCallPrefix(t, "stop-rootfs shop.example.com role=run gen=0")
	for _, c := range ctl.calls {
		if strings.HasPrefix(c, "stop shop.example.com") {
			t.Errorf("a binary stop was sent for a rootfs row: %q", c)
		}
	}
	if err := b.LegacyRunGone(context.Background(), rt); err != nil && !strings.Contains(err.Error(), "not proven") {
		t.Errorf("LegacyRunGone: %v", err)
	}
	ctl.mustHaveCallPrefix(t, "stop-rootfs shop.example.com role=run gen=0")
}

// Astra R1 finding 1, agent side: a cmd unit of a rootfs row polls the
// rootfs cmd unit, stops it through the rootfs verb and proves THAT unit's
// cgroup empty. The fake cgroup reader records which unit it was asked
// about; the rootfs cmd unit's cgroup stays populated, the binary one's is
// empty, so a proof of the wrong unit would wrongly succeed.
func TestRootfsCmdUnitPollsStopsAndProvesTheRootfsUnit(t *testing.T) {
	b, ctl := newRootfsBackend(t)
	rt := rootfsRoute(b)
	var asked []string
	populated := map[string]bool{instancectl.RootfsUnitName(instancectl.RoleCmd, rt.Host): true}
	b.CgroupEvents = func(slice, unit string) (bool, bool, error) {
		asked = append(asked, unit)
		return true, populated[unit], nil
	}
	old := roleEmptyBound
	roleEmptyBound = 50 * time.Millisecond
	t.Cleanup(func() { roleEmptyBound = old })
	ctl.cmdStatusRootfs = instancectl.CmdStatus{InvocationID: "inv-r", State: instancectl.CmdRunning}
	ctl.cmdStatus = instancectl.CmdStatus{InvocationID: "inv-r", State: instancectl.CmdGone} // what the BINARY unit's poll would say
	u := &cmdUnit{b: b, rt: rt, inv: "inv-r", out: emptyCmdStream(t), errs: emptyCmdStream(t)}
	st, err := u.Poll(context.Background())
	if err != nil || st.State != instancectl.CmdRunning {
		t.Fatalf("Poll = %+v, %v; want running from the rootfs unit", st, err)
	}
	ctl.mustHaveCallPrefix(t, "cmdstatus-rootfs shop.example.com inv-r")
	for _, c := range ctl.calls {
		if strings.HasPrefix(c, "cmdstatus shop.example.com") {
			t.Errorf("the binary cmd unit was polled: %q", c)
		}
	}
	if err := u.StopAndSettle(context.Background()); err == nil {
		t.Fatal("StopAndSettle proved a unit whose cgroup is still populated")
	}
	ctl.mustHaveCallPrefix(t, "stop-rootfs shop.example.com role=cmd gen=0")
	for _, c := range ctl.calls {
		if strings.HasPrefix(c, "stop shop.example.com cmd") {
			t.Errorf("the binary cmd unit was stopped: %q", c)
		}
	}
	if len(asked) == 0 || asked[0] != instancectl.RootfsUnitName(instancectl.RoleCmd, rt.Host) {
		t.Errorf("cgroup proof asked about %v, want the rootfs cmd unit", asked)
	}
	populated[instancectl.RootfsUnitName(instancectl.RoleCmd, rt.Host)] = false
	if err := u.StopAndSettle(context.Background()); err != nil {
		t.Fatalf("StopAndSettle once the rootfs unit's cgroup is empty: %v", err)
	}
	// A binary row's cmd unit is unchanged: binary poll, binary stop, binary unit.
	brt := nestedRoute(b, "blog.example.com")
	ub := &cmdUnit{b: b, rt: brt, inv: "inv-b", out: emptyCmdStream(t), errs: emptyCmdStream(t)}
	ub.Poll(context.Background())
	ctl.mustHaveCallPrefix(t, "cmdstatus blog.example.com inv-b")
	asked = nil
	ub.StopAndSettle(context.Background())
	ctl.mustHaveCallPrefix(t, "stop blog.example.com cmd")
	if len(asked) == 0 || asked[0] != instancectl.UnitName(instancectl.RoleCmd, brt.Host) {
		t.Errorf("binary cgroup proof asked about %v", asked)
	}
}

func TestBinaryRowsAreUntouchedByTheRootfsPath(t *testing.T) {
	b, ctl := newRootfsBackend(t)
	rt := nestedRoute(b, "blog.example.com")
	ctl.onStart = serveHealthy(t, rt.Socket)
	p, _, err := b.Start(context.Background(), rt)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Stop(context.Background())
	for _, c := range ctl.calls {
		if strings.HasPrefix(c, "start-rootfs") {
			t.Errorf("a rootfs start for a binary row: %q", c)
		}
	}
	l := readLaunchFile(t, b, rt, instancectl.RoleRun)
	if l.Schema != instancectl.LaunchSchema || l.Runtime != "" || len(l.Argv) == 0 {
		t.Errorf("binary launch file changed shape: %+v", l)
	}
}
```

Where the test names `ErrRootfsPlacementAgent`, use `host.ErrRootfsPlacement` if `activator` may import `host` without a cycle; it may not (`host` imports `activator`), so the placement gate's error is opaque to the activator: the test uses a plain `errors.New` and checks only that nothing reached root. Rename accordingly. `emptyCmdStream(t)` is a `*cmdStream` over a closed listener whose `Drain` returns at once (build it as `TestStopAndSettleDrainsBothStreams` builds its streams, `cmdunit_test.go:153`); `fakeControl.cmdStatusRootfs` is what `CmdStatusRootfs` answers, recorded as `"cmdstatus-rootfs <host> <inv>"`.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `GOFLAGS=-mod=mod GOPROXY=off nice -n 19 go test ./internal/activator -run 'TestRootfs|TestBinaryRowsAreUntouched' -count=1` (`TestRootfsRowsGetTheChildrenTier` and `TestRootfsCmdUnitPollsStopsAndProvesTheRootfsUnit` included; `fakeControl` records `memory_max=<n>` in its start line)
Expected: FAIL to build (`fakeControl` lacks the rootfs verbs; `RootfsOK` undefined).

- [ ] **Step 3: Implement**

`control.go`: `RootfsControl`. `backend_exec.go`: `rootfsGates`; `Start` and `StartGenExe` dispatch (gates first); `tier` (`:418`) and `GenTier` (`genbackend.go:281`) answer `rootfsTier` for a rootfs row in the base position, before `TierOf`; `LegacyRunGone` through `unitNameFor`/`StopRootfs`; `waitRoleCgroupEmpty` (`:1647`) replaces `instancectl.UnitName(role, rt.Host)` with `unitNameFor(rt, role, 0)`. `cmdunit.go`: `Poll` and `StopAndSettle` dispatch on `u.rt.Runtime` as the Interfaces block says (`rootfsControl()` failing is the poll's or the stop's error: a rootfs row with a control that cannot name images cannot have started a command, and the error is returned, never a silent binary poll). `rootfs.go`: the functions in the Interfaces block; `startRootfs` is `spawnUnitFrom`'s shape with the rootfs differences listed above, written as its own function rather than more branches in `spawnUnitFrom` (the binary path stays byte-for-byte). `unitproc.go`: `newUnitProcFor` takes the unit name from `unitNameFor(rt, role, gen)`; `stopRole(ctx, rt, role, gen)` picks `StopRootfs` when `rt.Runtime == RuntimeRootfsV1` (worker name `""`: the run role); update its callers (`unitproc.go:176`, `LegacyRunGone`, any other `stopRole` caller: `grep -n 'stopRole(' internal/activator`). `prepare.go`: `writeLaunchFor` keeps its signature for the binary shape; `writeRootfsLaunchFor` is the schema-2 writer beside it. `unitproc_test.go`: `fakeControl` gains the six verbs (`CmdStatusRootfs` included), recording their arguments; `lastRootfsImage()` and `mustHaveCallPrefix` helpers.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `GOFLAGS=-mod=mod GOPROXY=off nice -n 19 go test ./internal/activator -run 'TestRootfs|TestBinaryRowsAreUntouched|TestStartUnit|TestSpawnUnit|TestGen|TestCmdUnit|TestStopAndSettle|TestUnitProc|TestLegacyRunGone|TestNested|TestPrepare|TestWakeSteps' -count=1 && GOFLAGS=-mod=mod GOPROXY=off nice -n 19 go test . -run 'TestRootfsBuiltCopy|TestRootfsCopy' -count=1`
Expected: PASS, including the existing nested-start, generation and cmd-unit tests named in the pattern; the copy gate finds RFS-2-C09 in `internal/activator/rootfs.go`.

- [ ] **Step 5: Mutation checks**

Each by hand edit, confirmed with `git diff`, and reverted the same way.
1. Make `rootfsVars` set the two variables only when absent: `TestRootfsLaunchFileCarriesSocketAndDBAndNoArgv` fails.
2. Drop the `RootfsPlacement` call: `placement refused` fails.
3. Let a flat rootfs row fall through to `startChildAt`: `flat row` fails.
4. Make `waitRoleCgroupEmpty` name the unit with `instancectl.UnitName` again: `TestRootfsCmdUnitPollsStopsAndProvesTheRootfsUnit` fails (the first `StopAndSettle` succeeds on the wrong, empty cgroup).
5. Call `LiveIdentity` before `rootfsGates` in `Start`: every case of `TestRootfsStartRefusesBeforeRootOnEveryGate` fails on the materialize count.

- [ ] **Step 6: Commit**

```bash
git add internal/activator approved_rootfs_copy_test.go
git commit -m "activator: start a rootfs row from its image through root, with CARLOS_SOCKET and CARLOS_DB agent-owned (rootfs apps plan 2, task 9)"
```

---

### Task 10: The dev-box witness (spec §8: "The isolation probe in rootfs mode, run on a dev box")

**Files:**
- Create: `cmd/rootfswitness/main.go` (a test app, as `cmd/zddprobe` is), `cmd/rootfswitness/oci.go` (the OCI-layout helper), `cmd/rootfswitness/main_test.go`
- Create: `docs/superpowers/plans/2026-10-24-rootfs-apps-2-verify.md` (the checklist; the operator fills in results)

**Who runs what** (amended 2026-10-25, preflight 3.8): the implementer writes the program, its unit test and the checklist, and runs nothing against the dev deployment (`common.md` forbids implementers running commands against a real console or box). Steps 2 to 6 are for the operator or the harness session, inside R10's approved scope. Task 7a is built (its hold is lifted), so its box steps (step 3's deny check, step 5.5) run rather than being recorded as not run (preflight 2.30).

**Interfaces:**
- Consumes: Plan 1's `carlos ship --rootfs <dir|oci-layout> --processes <file.json>`; the dev e2e fleet box of Paul's ruling R10 (approved 2026-10-24: one new t4g.small, arm64, in the dev account, AWS profile `kass`, region eu-west-1, as a fleet box with its fleet token, with a store bucket and an IAM user for it, all deleted after the checks; the same box Plan 4 Task 11 uses), running a binary built from this branch; Task 9's start path. This task does not widen that approval: a different account, region, resource type, cost or duration needs a fresh one from Paul.
- Produces: `rootfswitness`, a static Go program that serves HTTP on `CARLOS_SOCKET`: `GET /` answers 200 `ok`; `GET /facts` answers JSON `{pid, uid, cwd, root_fstype, root_mode, mounts: [...], carlos_env: {CARLOS_SOCKET, CARLOS_DB, CARLOS_HOST}, db_dir_writable, root_writable, etc_carlos_readable, secret_readable, setid_mode, resolved: <the address a lookup of "example.com" returned, or the error>, wx_mmap: <nil or the error of an mmap(PROT_WRITE|PROT_EXEC)>}` read from `/proc/self/mountinfo`, `os.Getuid`, `os.Getwd`, `os.Lstat("/")` (`root_mode`, octal with the sticky bit), an `O_CREAT|O_EXCL` probe at `/witness-write` and in `filepath.Dir(CARLOS_DB)`, `os.ReadDir("/etc/carlos")`, a read of `/app/secret` (`secret_readable`), the octal mode of `/app/setid` including set-id bits (`setid_mode`), `net.DefaultResolver.LookupHost` (Review Focus 5) and `unix.Mmap` (R11); `GET /facts?try=<addr:port>` adds `try: {addr, err}`, the error of a 2 s TCP connect to that address from inside (Task 7a's check, by hand). Built with `CGO_ENABLED=0 GOOS=linux GOARCH=arm64`. `rootfswitness make-oci <src-dir> <dst-dir>` (run on the workstation, host arch) writes an OCI image layout of `src-dir` as one layer whose root entry `./` has mode `01777`, with a config naming `WorkingDir` `/app`: the Plan 1 carry-forward's input (a 01777 OCI root forced to 0755 at ship).

- [ ] **Step 1: Write the witness and the checklist**

`cmd/rootfswitness/main.go` as the Interfaces block says; no flags, no `--socket` (a rootfs app gets its socket from the environment, spec §5.2). Exit 1 with a line on stderr when `CARLOS_SOCKET` is unset. SIGTERM drains and exits 0, as `zddprobe` does. `oci.go`: `writeOCILayout(src, dst string, rootMode fs.FileMode) error` behind `make-oci`. Unit tests in `main_test.go`: the handler's `/facts` JSON parses and `root_fstype` and `root_mode` come from fixtures; `writeOCILayout` output is read back by Plan 1's OCI reader (the function `carlos ship --rootfs` uses on a layout directory, in `internal/rootfsimage`) and its single layer's root entry carries mode `01777` before normalisation. Run: `GOFLAGS=-mod=mod GOPROXY=off nice -n 19 go test ./cmd/rootfswitness -count=1` (a new package, small, so the whole package is its own target). Write `2026-10-24-rootfs-apps-2-verify.md` with one section per step below, each command and an empty result and verdict line, plus a section "Task 4: systemd-analyze verify" holding the output Task 4's report recorded (preflight 1.9).

- [ ] **Step 2: Build the image directories and ship them** (operator)

On a workstation with the Plan 1 CLI:

```bash
scratch=$(mktemp -d)            # under $TMPDIR; removed by name at the end
mkdir -p $scratch/root/app $scratch/root/etc
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o $scratch/root/app/witness ./cmd/rootfswitness
: > $scratch/root/etc/resolv.conf
printf 'not for others\n' > $scratch/root/app/secret && chmod 0600 $scratch/root/app/secret   # Plan 1 widens it to o+r
cp $scratch/root/app/witness $scratch/root/app/setid && chmod 04755 $scratch/root/app/setid     # Plan 1 clears the set-id bit
cat > $scratch/processes.json <<'JSON'
{"web":{"command":["/app/witness"]},"jobs":{"command":["/app/witness","worker"]}}
JSON
carlos ship --app witness --version w1 --rootfs $scratch/root --processes $scratch/processes.json
carlos promote --app witness --version w1 --channel edge
# The OCI form with a 01777 root (Plan 1 carry-forward):
go run ./cmd/rootfswitness make-oci $scratch/root $scratch/oci
carlos ship --app witness --version w3 --rootfs $scratch/oci --processes $scratch/processes.json
```

`carlos ship` adds the mount points and the empty `/etc/resolv.conf` itself (Plan 1 deviation 8), so the `etc/resolv.conf` line above only makes the directory's shape explicit. Expected: the bucket holds `apps/<acct>/witness/releases/w1/rootfs.squashfs` and a manifest with `kind: rootfs` and no `linux-arm64` artifact; the same for `w3`.

- [ ] **Step 3: Box facts before the instance** (operator)

On the dev box, as root (SSM), with this branch's binary installed and the control service restarted:

```bash
grep -w squashfs /proc/filesystems || modprobe squashfs && grep -w squashfs /proc/filesystems
systemctl --version | head -1                        # expect systemd 257
uname -r                                              # record the kernel
systemd-analyze verify /opt/carlos/units/carlos-instance-rootfs@.service   # or wherever bootstrap installs them; expect no error about this unit
systemctl status carlos-instance-rootfs-probe.service --no-pager          # inactive (dead), last run succeeded
cat /run/carlos-control/rootfs-probe.out | jq .
curl -s --unix-socket /run/carlos-control/control.sock http://x/ready/rootfs -o /dev/null -w '%{http_code}\n'   # as root; expect 204
```

Then write this fleet's owner record by hand, since Plan 4 (which writes it for real) has not merged yet: a JSON `release.FleetOwner{Fleet, Account}` for the witness's fleet and account at `release.FleetOwnerKey(acct, fleet)` in the dev deployment's bucket (`aws s3 cp --profile kass`). Before it is written, a wake of the witness refuses with RFS-2-C04 (record that line); delete it at cleanup.

Also (Task 7a): `systemctl show -p IPAddressDeny --value carlos-instances.slice` lists the box's interface addresses (its private IPv4 and, if the box has one, its global IPv6) beside nothing else, and `cat /run/carlos-control/exe/_probe/box-addrs` lists the same addresses; both probe reports carry `box-addr ok` and `mdwe ok`.

**The Plan 1 image carry-forwards**, once `w1` is staged (record each verdict; preflight 6.7, 6.8, 6.9):
- **Kernel mount** (Plan 1 Task 6 moved this here): the probe's `root-image ok` line is the first proof; then by hand, `mkdir -p /run/w1chk && mount -t squashfs -o loop,ro <VersionPath of w1> /run/w1chk && ls -la /run/w1chk /run/w1chk/app && umount /run/w1chk && rmdir /run/w1chk`.
- **4 KiB padding**: `stat -c %s <VersionPath of w1>` is a multiple of 4096 (`echo $(( $(stat -c %s <path>) % 4096 ))` prints 0), and the loop mount above succeeded.
- **unsquashfs comparison**: `apt-get install -y squashfs-tools` on the box (a small package, inside R10's scope). Either copy the cross-built test binary (`GOOS=linux GOARCH=arm64 go test -c -o rootfsimage.test ./internal/rootfsimage` on the workstation, with `internal/rootfsimage/testdata` beside it if the test reads any) and run `./rootfsimage.test -test.run TestSquashfsMatchesUnsquashfs -test.v` (it was skipped on DOCS-T1, which has no unsquashfs), or run `unsquashfs -lln <VersionPath of w1>` and compare it with the source tree's listing (`find $scratch/root -printf '%M %u/%g %s %P\n'`, normalised as Plan 1 normalises).
- **Ship-time normalisation, seen on the box**: in `unsquashfs -lln` every entry is `0/0`, `app/secret` is `-rw-r--r--`, `app/setid` is `-rwxr-xr-x` (no `s`), and `/` is `drwxr-xr-x`.

Expected: `squashfs` listed; the probe report has `ready: true` and every line `ok` (or `unverified` only on the v6 lines); `/ready/rootfs` answers 204. If `root-image` fails with `ext4`, `RootImage=` did not take: check `journalctl -u carlos-instance-rootfs-probe` for the dissect error and whether the `image` symlink is followed (the fallback is a per-start drop-in carrying `RootImage=` with the real path, as the gen template does; record which). If `cgroup-strict` fails with the listing populated, systemd ignored `strict`: record the systemd version and stop; the block needs a different proof before anything else runs.

- [ ] **Step 4: Create a rootfs row and wake it** (operator)

Plan 3 owns minting `Runtime` from a record, so for this witness the row is written by hand on the dev box with `carlos add` plus a one-off `sqlite3 /data/registry.db "UPDATE routes SET runtime='rootfs-v1' WHERE host='witness.<dev apps domain>'"` (as `carlos`, with the agent stopped and restarted around it; record the exact host). The row must be nested (`carlos status --layout` says `nested`) and hibernate-flagged. Then:

```bash
curl -s https://witness.<dev apps domain>/            # expect ok
curl -s https://witness.<dev apps domain>/facts | jq .
systemctl status 'carlos-instance-rootfs@*' --no-pager
systemctl show -p Slice,ControlGroup,RootImage 'carlos-instance-rootfs@witness*.service'
carlos logs --app witness | tail -20
```

Expected in `/facts`: `root_fstype: squashfs`; `root_mode` is `0755`; `uid` is the box's carlos uid; `cwd` is `/data/instances/<iid>`; `carlos_env` carries all three; `db_dir_writable: true`; `root_writable: false`; `etc_carlos_readable: false`; `secret_readable: true` (the 0600 file was widened at ship); `setid_mode` has no set-id bit; `mounts` lists nothing under `/opt/carlos/versions`, `/opt/carlos/live` or another instance; `resolved` is an address (Review Focus 5: if it is an error naming `address family not supported`, record it and open the follow-up named there). `systemctl show` reports the host slice and `RootImage=/run/carlos-control/exe/<iid>/rootfs/run/image`. Then `carlos status --layout` and the box's status snapshot (`rootfs_ready: true`).

**The 01777 OCI root** (preflight 6.10): promote `w3` (the OCI layout with a 01777 root). After the swap, `/facts` has `root_mode` `0755` (forced at ship; the sticky world-writable root is gone), the witness still serves (carlos traverses `/`), `root_writable: false`, and `db_dir_writable: true` (the app writes only to its data dir and `/tmp`). Promote `w1` back.

- [ ] **Step 5: The refusals, from the box side** (operator)

Each with the console check bypassed (the row exists already):
1. Stop the agent, `UPDATE routes SET runtime='rootfs-v1'` on a flat test row, start the agent, request the host: `carlos logs` shows RFS-2-C01's text and no unit started.
2. Ownership on the fleet box: rewrite the hand-written owner record to name another account: the next wake refuses with RFS-2-C05; restore it. (RFS-2-C03, a shared platform box, is covered by Task 8's table only: this task's approval is for the one fleet box, not a platform box.)
3. Break the rootfs probe with a runtime drop-in on `carlos-instance-rootfs-probe.service` that sets `ProtectControlGroups=yes` (so the cgroup view is no longer the unit's own): after `systemctl restart carlos-instance-control.service` the report's `cgroup-strict` line fails, `rootfs_ready` is false in the status snapshot, and a wake of the witness refuses with RFS-2-C02 naming `cgroup-strict`. Remove the drop-in, `daemon-reload`, restart the control service, confirm ready again. Then the other failure shape: a drop-in adding `TemporaryFileSystem=/var/lib:ro`, a mount point the probe image lacks, makes the probe unit fail to start and the verdict `rootfs-probe-unit fail`; same refusal, same recovery.
4. Tamper: `cp` another file over the staged image at `VersionPath` (keep the original aside): a wake refuses with root's 403 (`digest`) in `carlos logs`; restore the file.
5. The box's own addresses (Task 7a, #367), from inside the witness: with `A` the box's private IPv4 and `G` its global IPv6 if it has one (`ip -6 addr show scope global`), and sshd or the edge listening on all addresses: `curl -s 'https://witness.<dev apps domain>/facts?try=A:22'` and `...?try=[G]:22` both answer an `operation not permitted` error (EPERM from the BPF filter), never `connection refused` or a connect. Then the hazard #328 drops box addresses for, by hand: `systemctl set-property --runtime carlos-instances-<iid>.slice IPAddressAllow=G/128` (the witness's host slice, where #328's allows land), repeat the `[G]:22` try: it now **connects** (allow beats deny across the merged lists); `systemctl set-property --runtime carlos-instances-<iid>.slice IPAddressAllow=`; the try answers EPERM again. Record all three answers: they are the systemd evidence for #328's rule that an allow never contains a box address (P2 T2's `isLocal` drop; preflight 7.8).
6. The JIT opt-in (R11, C10): `/facts` on the non-jit witness has `wx_mmap` set to an EPERM error, and `systemctl show -p MemoryDenyWriteExecute --value 'carlos-instance-rootfs@witness*.service'` prints `yes`. Ship a second version `w2` of the same directory with `--jit` (Plan 1's flag for `"jit": true`), promote it: after the swap, `/facts` has `wx_mmap: null`, `show -p MemoryDenyWriteExecute` prints `no`, and `/run/systemd/system/carlos-instance-rootfs@<esc>.service.d/50-carlos-jit.conf` exists; `cat /run/carlos-control/rootfs-probe.out | jq '.lines[] | select(.check=="mdwe")'` is still `ok` (the probe never gets the drop-in). Promote `w1` back: the drop-in is gone and `show` prints `yes` again.

- [ ] **Step 6: Clean up and record** (operator)

Remove the witness row and releases from the dev deployment (`carlos remove`, the bucket objects for `w1`, `w2`, `w3`, the hand-written fleet owner record, the staged copies the sweep will take); the box, its store bucket and IAM user are deleted by Plan 4 Task 11's cleanup, or here if Plan 4 is not run on it within the approved duration; `rm -rf "$scratch"` by the exact name `mktemp` printed. Write every command, its output and the verdict into `2026-10-24-rootfs-apps-2-verify.md`, with the systemd and kernel versions, the two fallbacks' outcomes (symlinked `RootImage=`, `ProtectControlGroups=strict`) and the four Plan 1 carry-forward verdicts.

- [ ] **Step 7: Commit**

The implementer commits the program and the empty checklist after Step 1; the operator's filled-in results are a second commit.

```bash
git add cmd/rootfswitness docs/superpowers/plans/2026-10-24-rootfs-apps-2-verify.md
git commit -m "rootfswitness and the dev-box verification checklist (rootfs apps plan 2, task 10)"
```

---

### Task 11: The census (AGENTS.md "The census: an approval, not a decision", #369; preflight 3.1, 7.14)

New on 2026-10-25. Runs after Tasks 1 to 10 are committed and before the Luna pass on build-added strings and the final review. Plan 2 adds and changes units that root runs or that read root-owned state: the staged image and staged-manifest reads under the version store (`validateStagedImage`, `resolveRootfsLaunch`, `RetainedStaged`, `manifestSHA`), `launch.json` and the `resolv.conf` copy (`ensureRootfsExe`), the jit, gen and worker drop-ins, the probe image (`BuildProbeImage`), the `box-addrs` file, `set-property IPAddressDeny`, the adopt staging changes, the trampoline's root-launch read and the registry column. `TestPlan14RootReadCensus` and the record-write inventories (`internal/provision/*_census_test.go`) fail until this task is done. Never the old hand-overlay recipe for approvals.

**Files:**
- Create: `internal/provision/testdata/plan14-root-reads-rootfs-apps-2-new.tsv` (the hand-written decision rows), `internal/provision/testdata/plan14-root-reads-rootfs-apps-2.tsv` (written by `census-propose`), `docs/superpowers/notes/census-proposal-rootfs-apps-2.md` (written by `census-propose`, then given its hand sections), `internal/provision/rootfs_apps_2_census_test.go` (the record-write entries, if the inventories need any)
- Modify: `internal/provision/testdata/plan14-root-reads-chain.tsv` (the `-new` line by hand; the tool's line by the tool)
- Create: `.superpowers/sdd/2026-10-24-rootfs-apps-2-box-isolation/census-claims.tsv` (the CLAIMS file)

**Interfaces:**
- Consumes: the branch tip after Task 10; Plan 1's census as the model (`plan14-root-reads-rootfs-apps-1-new.tsv`, `plan14-root-reads-rootfs-apps-1.tsv`, `docs/superpowers/notes/census-proposal-rootfs-apps-1.md`, `internal/provision/rootfs_apps_1_census_test.go`).
- Produces: a clean census at the tip, an approval card for the cross-model reviewer, and a decisions list for Paul. Every row carries `rev3=census-ruling-rootfs-apps-2` from the start.

- [ ] **Step 1: The card**

Run: `GOFLAGS=-buildvcs=false nice -n 19 make census-card`
Expected: the card prints and nothing is written. Each change has a class: `body`, `sites`, `envelope` (approvals) or `reads`, `new`, `removed`, `other` (decisions). Save the output in the task report.

- [ ] **Step 2: The decision rows, by hand**

For every `reads`, `new`, `removed` or `other` change, write a row in `plan14-root-reads-rootfs-apps-2-new.tsv` following the chain's overlays (Plan 1's `-new` file is the closest model: a header saying what the overlay is, one comment line per group, one `@legacy` or unit row per unit with its fingerprint, file, unit, disposition and a basis that says who runs the unit, as which user, and what the read is). For a box unit, say which input a tenant, an app or a box agent can create, write or name, and why the read cannot be aimed at it: for example, `validateStagedImage` opens only `release.VersionPath` for the row's own account, app and version, beneath the version store with no symlink, and checks the digest against root's own staged manifest. Add the file's line to `plan14-root-reads-chain.tsv` before the tool's line will go, as Plan 1's chain has `-rootfs-apps-1-new.tsv` before `-rootfs-apps-1.tsv`. These rows are Paul's decisions; the task never marks them decided.

- [ ] **Step 3: The CLAIMS file**

One line per changed unit the card lists as an approval: `<file>:<unit><TAB><what changed, and that no read was added or which one was>`. Example: `internal/release/staged.go:RetainedStaged	reads the staged manifest's artifact through BoxArtifact (the rootfs key for a rootfs manifest); the same two reads (the sibling, the staged file's digest), no read added`.

- [ ] **Step 4: Propose**

Run: `GOFLAGS=-buildvcs=false nice -n 19 make census-propose NAME=rootfs-apps-2 CLAIMS=.superpowers/sdd/2026-10-24-rootfs-apps-2-box-isolation/census-claims.tsv`
Expected: it writes the overlay, the `@legacy` fingerprints, the envelope re-pins, the seal, its chain line (last in the chain) and the card, and reports the census clean. If it refuses, it wrote nothing: fix the CLAIMS file or a missing decision row and rerun with the same NAME (it replaces only its own overlay, which must still be the chain's last line).

Then add the card's hand sections, as Plan 1's card has them: `## Decisions (hand-written, not by census-propose)` listing every row of Step 2 with its basis, and `## Record-write census (hand-written, internal/provision/rootfs_apps_2_census_test.go)`. Re-add them whenever `census-propose` runs again (it rewrites the card).

- [ ] **Step 5: The record-write census**

Run: `GOFLAGS=-buildvcs=false nice -n 19 go test ./internal/provision -run 'Census' -count=1`
Expected: PASS. Where an inventory fails on a write this plan added, add hand-written entries in `rootfs_apps_2_census_test.go` in the shape of `rootfs_apps_1_census_test.go`, and list them in the card's record-write section.

- [ ] **Step 6: Approval by a cross-model reviewer; decisions to Paul through the controller**

This task does not post to #280 and does not ask Paul. It hands the controller: the card, the branch's diff against main on the amadan.net remote, and the decisions list. The controller asks a reviewer from the other model family than the author (Astra via codex for this Claude-written plan; never the author) for a verdict on every `body`, `sites` and `envelope` unit and every re-pinned envelope, citing the lines it read. The reviewer escalates if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. The controller records each verdict on #280 with the reviewer and the tip, and takes the Step 2 decisions and any escalation to Paul. If #328 has landed first, the second to land re-seals over the other's moved units (`scanRoute`, `routeArgs`, `RunProbe`; preflight 7.14): rerun Steps 1 to 5 after the merge.

- [ ] **Step 7: Commit**

```bash
git add internal/provision/testdata/plan14-root-reads-rootfs-apps-2-new.tsv internal/provision/testdata/plan14-root-reads-rootfs-apps-2.tsv internal/provision/testdata/plan14-root-reads-chain.tsv docs/superpowers/notes/census-proposal-rootfs-apps-2.md .superpowers/sdd/2026-10-24-rootfs-apps-2-box-isolation/census-claims.tsv
git add internal/provision/rootfs_apps_2_census_test.go 2>/dev/null || true   # only if Step 5 needed it
git commit -m "census: rootfs apps Plan 2 overlay, decisions and approval card (rootfs apps plan 2, task 11)"
```

The census is approved only when the reviewer's verdicts and Paul's decisions are recorded on #280; until then the branch does not merge.

---

## What later plans call

- **Plan 3 (lifecycle):** `registry.Route.Runtime`, `RuntimeRootfsV1`, `ValidRuntime` (Task 2's column, fixed at mint; no setter) under `provision.Record.Runtime`, which Plan 3 adds and materializes; `ExecBackend.Start`/`StartGenExe` dispatch on the runtime and `startRootfs` composes the web environment with `rootfsVars(vars, sock, dbPath)` (Plan 3 adds `rootfsWorkerVars` and `rootfsCmdVars` beside it); `rootfsHealthTimeout` (Plan 3's `healthBoundFor` reads it); `rootfsTier`; `RootfsControl.StartRootfsWorker(ctx, host, name, memoryMax, StagedImage{Path, Version, Digest, Process: name})` and `StopRootfs(ctx, host, RoleWorker, 0, name)` for workers, with `WorkerUnitName`, `WorkerLaunchFileName`, `WorkerLogSocket`, `WorkerExitRecordName` for the agent's prepare and exit observer; `CmdRootfs(ctx, host, memoryMax, StagedImage{..., Process: release.ProcessRelease})` for the `release` process at swap, from the NEW image's identity, and `CmdRootfs` with `StagedImage.Argv` (and a tenant launch file whose `Process` is `"cmd"`, never an argv) for `carlos run`; an explicit argv inherits `web`'s `env` and `working_dir` from the manifest on root's side (Task 5, finding 7), so Plan 3 sends `spec.Args` as given. Polling and stopping a rootfs command: `cmdUnit` is runtime-aware from `rt.Runtime` (Task 9, finding 1), so Plan 3 builds `&cmdUnit{b, rt, inv, out, errs}` for a rootfs row as for a binary one; its `Poll` goes through `RootfsControl.CmdStatusRootfs(ctx, host, inv)` and its `StopAndSettle` through `StopRootfs(ctx, host, RoleCmd, 0, "")` plus `waitRoleCgroupEmpty`, which names the unit through `unitNameFor`; Plan 3's fakes script `CmdStatusRootfs` for a rootfs row. The staged manifest beside an image is root-written (`release.ReadStagedManifest`): Plan 3 reads a version's process declaration from it (its `ExecBackend.Processes`); root reads `jit` from the same file (R11) and applies it on `/start` and `/cmd` alike, so Plan 3 carries nothing for it. `RootfsPlacementAllowed` runs on every rootfs start; Plan 3 adds no placement check. The always-on start at boot and after adoption calls `ExecBackend.Start` as any wake does.
- **Plan 4 (console):** `BoxMetrics.RootfsReady`/`RootfsBlocked` (`rootfs_ready`, `rootfs_blocked`, directly on `BoxMetrics`) for placement: true means every box-local rule holds; the console checks ownership itself. `release.FleetOwnerKey`/`FleetOwner` to write at `fleets create`, delete at removal, backfill once, with a `hostops` classifier family (Plan 4 Task 5a); `CARLOS_DEPLOYMENT_SINGLE_TENANT` in the console's env and its operator-only setting, parsed to the same three values the box reads (`""`, `"0"`, `"1"`).
- **#328/#329 (egress and sizes; replaces the withdrawn Plan 5):** the per-host slice (`SliceName(host)`, `carlos-instances-<iid>.slice`) is where #328's `IPAddressAllow=` lands, for rootfs rows as for binary ones; rootfs rows are ordinary nested exec instance rows (`Kind == "instance"`, no `Backing` override), so `boxWhollyNested` counts them without keying on `Runtime`. The box's own addresses are denied on `carlos-instances.slice` by Task 7a's `(*Server).denyLocalAddrs(ctx) error` from the `localPrefixes` set `EgressAsserter.LocalAddrs` also reads, and proved by the probes' `box-addr` line; an allow on the host slice is merged with that deny and wins, so #328's drop of box addresses from every allow is what keeps C6 (Task 10 step 5.5 is the systemd demonstration). `RootfsGenDropIn` and `WorkerDropIn` each carry exactly one `Slice=<SliceName(host)>` line; the rootfs run and cmd templates carry `Slice=carlos-instances-%i.slice`, the gen and worker templates none, the rootfs probe `Slice=carlos-instances.slice`. The three interfaces #328 calls: the `// #328: s.Egress.Assert(ctx, host) here` slot in `startRootfs` and `startRootfsCmd` (Task 5 step 6a); `rootfsTier` as the base `SizedLimit(rt, base)` wraps (Task 9); a rootfs size applying at the next start (Task 5's drop-in rule). And the `// #328: s.Egress.Sweep(ctx) here` slot in `denyLoopWith` (Task 7a). `host.OwnBoxAllowed(f, rt)` stays exported for Plan 4 and the R8 follow-up owner door (pending Paul); #328 v1 does not call it.
- **Plan 6 (interactive):** a role and units of its own (`RoleTTY`, `carlos-instance-tty@.service` and `carlos-instance-rootfs-tty@.service`, the latter Task 4's rootfs cmd template with the tty swaps and `rootfs/tty/` in place of `rootfs/cmd/`); `RootfsUnitName(RoleTTY, host)`, `IsRootfsUnit` and `ParseUnitName` learn the prefix; `POST /tty` takes exactly `/cmd`'s rootfs fields (`runtime=rootfs&image=&version=&digest=`, and `process=console` or a JSON `{"argv": [...]}` body), and `resolveRootfsLaunch` gives `RoleTTY` the `RoleCmd` rule, an explicit argv inheriting `web`'s `env` and `working_dir` included; `writeJITDropIn(unit, launch.JIT)` and the post-start `MemoryDenyWriteExecute` check apply to the tty units by unit name (R11: every process of a jit release); a tty status poll follows `CmdStatusRootfs`'s `runtime=rootfs` shape; the rootfs block's `TemporaryFileSystem=/dev/pts:ro` and `ptsPrivate` are already here (deviation 8).

## Open items this plan leaves on purpose

- Live resize of a rootfs generation (#328's `/size` knows only the binary `GenUnitName`): in v1 a size applies at the next start; a follow-up.
- Plan 1 follow-up (preflight 4.5, filed by the controller): refuse a `working_dir` that does not exist in the image at ship and in `--check`, so the error comes before the deploy; the box already refuses it (Task 6).
- Rootfs launches under host lifecycle claim control (`ClaimUnits`, `hostbox.RoleLaunchRequest.Executable` is a file, not an image). Every rootfs verb answers 503 on an armed box and the agent refuses with RFS-2-C06 before asking. Needs its own slice of the claim design.
- glibc resolver under `RestrictAddressFamilies=` (Review Focus 5), decided by the witness.
- A residual of Task 7a, stated: on a box whose interface carries its public address (a fleet box outside AWS), an app that calls its own public hostname reaches a box address and is refused. That is spec §5.9's rule ("the box's own addresses ... stay denied whatever the list says"); the app calls itself over its socket or through its edge hostname from outside the box. On EC2 the public address is NAT (an Elastic IP), not an interface address, and is not affected. The guide (Plan 4) should say so in one line.
- Task 7a denies interface addresses; a `local` route an operator adds (`ip route add local ...`) is denied too because `localPrefixes` lists LOCAL routes. A public address that is not on an interface (an EC2 Elastic IP, which is NAT) is not a box address and is not denied; that is unchanged.

## String table (RFS-2)

Human-readable text this plan introduces, for the series copy deck. Diagnostics, log fragments, JSON keys and probe check names are not listed (copy review covers human text only). The file cell is the one Go file that holds the literal, with where it appears as the note; the deck carries the same cells (amended 2026-10-25, preflight 3.6). A string found during the build with no row here gets one from RFS-2-C13 (Global Constraints).

| ID | File (where it appears) | Text |
|---|---|---|
| RFS-2-C01 | internal/host/rootfsplacement.go (RootfsPlacementAllowed, flat or not nested-ready; the activator's flat-row refusal in internal/activator/rootfs.go carries the same text) | rootfs instances need nested isolation, and this box does not have it yet |
| RFS-2-C02 | internal/host/rootfsplacement.go (RootfsPlacementAllowed, probe not passed; the control service's 503 in internal/instancectl/rootfs.go carries the same text) | this box has not passed the rootfs isolation probe on this boot (<check>) |
| RFS-2-C03 | internal/host/rootfsplacement.go (RootfsPlacementAllowed, platform box) | rootfs instances run only on a customer's own boxes. this box is shared: it is not a fleet box and the deployment is not single-tenant |
| RFS-2-C12 | internal/host/rootfsplacement.go (RootfsPlacementAllowed, platform box serving a pool) | rootfs instances run only on a customer's own boxes. a dedicated pool (<pool>) does not make this box one customer's |
| RFS-2-C04 | internal/host/rootfsplacement.go (RootfsPlacementAllowed, fleet owner unknown or unreadable) | this fleet box cannot confirm which account owns its fleet, so it will not start a rootfs instance |
| RFS-2-C05 | internal/host/rootfsplacement.go (RootfsPlacementAllowed, another account) | this instance belongs to an account that does not own this fleet |
| RFS-2-C06 | internal/host/rootfsplacement.go (RootfsPlacementAllowed, claim armed) | rootfs instances are not started under host lifecycle claim control yet, and this box has it armed |
| RFS-2-C07 | internal/instancectl/rootfs.go (control service, manifest not rootfs; the agent's form for a binary staged under a rootfs row in internal/activator/rootfs.go carries the same text) | the staged release for this instance is a binary, not a rootfs image |
| RFS-2-C08 | internal/instancectl/rootfs.go (control service, undeclared process) | <process> is not a process this release declares |
| RFS-2-C09 | internal/activator/rootfs.go (activator, health bound) | the web process did not answer on its socket within 120 s |
| RFS-2-C10 | internal/instancectl/rootfs.go (control service, mount setup failed) | the image has no <path>, which the instance needs; rebuild it with carlos ship |
| RFS-2-C11 | internal/host/rootfsplacement.go (RootfsBoxReady, overlap swaps not configured) | rootfs instances need overlap deploys, and this box does not run them: set CARLOS_SWAP=overlap in its host.env |

## Self-review

1. **Spec coverage (this plan's scope).** §5.1 staging half: Task 3 (artifact key, `VersionPath`, 0644, sha-checked, streamed through the existing `stageArtifactFrom`, sweep). §5.3: Task 4 (five templates, the restated block, probe mode), Task 7 (the probe, `rootfs_ready`). §5.2 trampoline: Task 6 (rootfs shape, argv check replaced by the root-launch rule, C4). §5.7 box half: Task 8 (nested-ready, rootfs probe, single-tenant setting, fleet ownership, pools never). §5.9's "the box's own addresses stay denied" and C6's box half: Task 7a (the deny on `carlos-instances.slice`, both probes' `box-addr`, #367). §5.11 and C10 (R11): Task 5 (`jit` from the root-staged manifest, the per-start drop-in for every role, the effective-property check), Task 4 and Task 7 (`MemoryDenyWriteExecute=yes` pinned in the block and proved by `mdwe`), Task 10 step 6. Control start path by `Route.Runtime`, `RoleWorker` and the encoding, claim-armed behaviour: Tasks 1, 5, 9. The cmd unit's poll, stop and termination proof for a rootfs command: Tasks 5 and 9 (finding 1). C1: Tasks 8, 9. C2: Task 3 (and the proof gate and retained-copy recovery learn the rootfs key). C3: Tasks 4, 5, 7. C4: Tasks 5, 6. C5: Tasks 4, 5, 7. C6's box half: Task 7a; its allow half is #328's. §8's box run: Task 10, with Plan 1's image carry-forwards. The census for every root read this adds: Task 11. Image format: squashfs via `RootImage=`, proven behaviourally by the probe and checked on the dev box (Task 10 step 3); dm-verity not required (the digest is checked by root before the mount and the image is read-only by construction; a verity hash would only move the same check into the kernel).
2. **Step scan.** Every code step names a file and a signature; bodies appear only for the drop-in text, the unit tables and the probe check list, which the signatures do not determine. No "TBD", no "handle edge cases".
3. **Type consistency.** `StagedImage{Path, Version, Digest, Process, Argv}` is the same in Tasks 1, 5, 9; `RootfsLaunch` (with `JIT`) the same in Tasks 1, 5, 6, 7; `CmdStatusRootfs(ctx, host, invocation)` the same on the client (Task 5) and `RootfsControl` (Task 9); `BoxAddrsPath`, `ProbeBoxAddrsName`, `probeBoxAddrs` and `writeProbeBoxAddrs` defined in Task 7 and used by Tasks 4 (as literal paths), 7 and 7a, `denyLocalAddrs` in 7a only; `ExecBackend.RootfsOK`/`RootfsPlacement` declared in Task 8 and read in Task 9; `prepareKeyedAt`'s six results and `steps` parameter as main has them (Task 9); `ResolveRootfsCommand(argv0, path, pathSet, workDir, stat)` the same in Task 6's Interfaces, test and step 3; `RootfsExeDir(root, key, role)` the same in Tasks 1, 4 (as literal paths), 5, 7; `WorkerInstance`/`WorkerKey` separators (`:` and `@`) the same in Tasks 1, 4, 5; `rootfsHealthTimeout` named in the constraints, Task 9 and RFS-2-C09; `RootfsBoxFacts` fields the same in Task 8's three consumers; `Client.ReadyRootfs` the same in Tasks 5, 8, 9.
4. **Review Focus.** Each line's test is in a task: 1 → Task 5 (`TestRootfsStartMapsAMissingMountPointToItsPath`); 2 → Task 5 (`TestRootfsDigestIsCachedByIdentityAndRehashedOnChange`); 3 → Task 5's exe layout test (the copy follows the source: add the rewrite assertion to `TestRootfsStartLaysOutRootsLaunchAndStartsTheRootfsUnit`'s fixture, a second start after changing `f.resolvConf`); 4 → Tasks 1 and 5 (`TestWorkerKeyIsNeverAGenerationKeyOrAHostDirectory`, `TestRootfsSweepCoversTheRootfsTemplatesAndTheirFiles`); 5 → Task 10 step 4 (the witness's `resolved` field).
5. **Amendment check (2026-10-25).** Every preflight row is applied in the task it names, listed under "Pre-flight amendments" with its id; no task text still names Plan 5, `PUT /egress`, an activator egress slot or a per-start daemon-reload; every test run uses `-run` under `nice -n 19`.
6. **Proportion.** The plan is long for a plan because the security surface is wide (five units, a probe, two services, a trampoline) and each property carries a test and a mutation check; the code it describes is several thousand lines across nine packages, and no task transcribes a body the tests determine.
