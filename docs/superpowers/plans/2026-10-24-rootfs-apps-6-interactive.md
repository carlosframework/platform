# Rootfs apps Plan 6: interactive sessions (`carlos run -it`, `carlos console`) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A member types into a live terminal on one instance (`carlos run -it --app shop --instance shop.example.com -- bin/rails console`, or `carlos console` for the manifest's declared `console` process). The session runs inside the instance's namespace and slice. It is refused unless the app allows interactive sessions, and it is audited and bounded.

**Architecture:** The CLI opens a WebSocket to the console. The console admits the session on the instance record, then writes a grant signed with the release key into the bucket. The box that owns the instance sees the record, verifies the grant, and dials out to the console's box door. The console joins the two connections. On the box, the agent allocates a pseudo-terminal and starts a new one-shot unit, `carlos-instance-tty@` or its rootfs twin, through the control service. The unit's trampoline receives the terminal's far end over its stdin socket and runs the command on it as the controlling terminal. The terminal is never opened by path inside any namespace: every instance template hides `/dev/pts`.

**Tech Stack:** Go 1.26; `golang.org/x/net/websocket`, which is in the already-required `golang.org/x/net` (v0.60.0 at c24e7a04, `go.mod:28`; PF-26), so `go.mod` does not change; `golang.org/x/sys/unix` for the terminal ioctls and termios; systemd 257 units; the existing instance-control service.

**Spec:** `docs/superpowers/specs/2026-10-24-rootfs-apps-design.md` rev 5, §5.10 and correctness rule C9; §5.11 and C10 for the JIT opt-in's reach into sessions. The run design (`docs/superpowers/specs/2026-10-08-carlos-run-design.md` rev 4) is the base this extends. Read both. The series map and shared contract are in `docs/superpowers/plans/2026-10-24-rootfs-apps-0-index.md`.

## Review dispositions (Astra R1)

Findings from `CODEX-FINDINGS-ROOTFS-PLANS-R1.md` that this plan owns, each checked against the plan's text and the code first.

- **Finding 10: accepted.** Checked: `interactiveHub.live` holds a marker live only once its id is in the hub, and Task 10 wrote the marker (step 4) before registering (step 5), so a second admission in that gap read the first marker as dead and replaced it, and both sessions went on to register. Fixed with the first remedy offered: the session is reserved in the hub before the grant and the admission, `live` counts a reserved id as held, a failed admission releases the reservation (no audit row, no ended mark), and `activate` follows a successful admission. Tests pause between the record publication and the registration, with the second client arriving before and after its own pre-upgrade check. Task 10.
- **Finding 11: accepted.** Checked: `runs.ChunkBytes` is 262,144 (`internal/runs/runs.go:35`) and the chunker sends whole chunks (`chunker.go:118-133`), while Task 2's `Send` refused any payload over `MaxFrame - 1` (65,535 bytes). Fixed with a bounded run-specific frame size, not fragmentation: `interactive.RunMaxFrame = 1 + RunChunkHeader + runs.ChunkBytes` (262,157 bytes), used only on the run relay's connection at both ends (`DialFrame`, `SendFrame`, and the box run door's `MaxPayloadBytes`); sessions keep `MaxFrame`. One chunk is one frame, so the console still holds at most one chunk per relay. Tests carry a full 262,144-byte chunk and refuse one byte more. Tasks 2 and 16.
- **Finding 12: accepted.** Checked: `RunPick` refuses an empty boot (`internal/provision/run.go:133-136`), `launchable` refuses a record whose `BootID` is not `w.boot` (`internal/host/runexec.go:327`), and `w.boot` is `newBootID()`, the agent process's own id (`internal/host/runs.go:77-83, 368`), while `recordIncarnation` names the instance's life. Task 16 named a "hello" it never defined and took the incarnation from it. Fixed: the relay's first frame is a defined `RunHello{Schema, Run, Box, Boot}`; the console's pickup CAS uses the hello's box and boot; the console acknowledges a landed CAS (`RunPicked`) or says it did not (`not-picked`); the box starts nothing until it has the acknowledgement and has read the record back naming its own box and boot. Incarnation stays out of the hello and is checked as today. Task 16.
- **R11 (Paul's ruling, spec rev 5 §5.11): taken in, no new code here.** An interactive session of a release that declares `jit` runs without `MemoryDenyWriteExecute`, like every other process of that release. The rootfs `/tty` start goes through Plan 2's rootfs start path (D3), so it gets Plan 2's JIT rendering and effective-property check with no Plan 6 code; Task 6 adds a test that pins it, and Task 16's fleet runs use the cmd role, which Plan 2 covers.

String IDs added or changed: none. Every new sentence in these fixes is a box or console diagnostic, or an existing row (RFS-6-C32 for the lost race, `runs.InterruptedLost` for a relay lost after pickup).

### Cross-plan changes

- **Plan 2** (R11): its JIT rendering and the effective `MemoryDenyWriteExecute` check must sit in the shared rootfs start path that `resolveRootfsLaunch` serves, so they apply to `RoleTTY` as well as `RoleCmd`, `RoleWorker` and the web roles; Task 6's `TestRootfsTTYStartFollowsTheReleasesJIT` consumes whatever name Plan 2 gives the drop-in.
- **The index**, shared contract: `interactive.RunMaxFrame` and `RunHello` are Plan 6's names; nothing else in the series uses the relay.

## Review dispositions (Astra R2)

Findings from `CODEX-FINDINGS-ROOTFS-PLANS-R2.md` that touch this plan, checked against Plan 2's start path first.

- **Finding 1: accepted (consumer).** Checked: the tty unit name is reused across sessions, and a session's end removes its jit drop-in through Plan 2's stop path, so a non-jit session after a jit one was the same stale-load case. Plan 2 Task 5's owed reload covers the tty start with no Plan 6 code (the rootfs `/tty` start is Plan 2's start path, D3); Task 6 adds `TestRootfsTTYNonJITSessionAfterAJITOneReloads` on Plan 2's `loadedJIT` model so the tty role cannot drift.
- **Finding 5 (consumer): taken in.** Task 16 Step 5 marks RFS-3-C28 `struck` under the gate's rule (Plan 1 Task 1) instead of deleting it.

String IDs added or changed: none.

## Amendment 2026-10-30 (preflight)

The preflight of 2026-10-30 (`.superpowers/sdd/2026-10-24-rootfs-apps-6-interactive/preflight.md`, read against main c24e7a04) found this plan not buildable as written. Its rulings PF-1 to PF-32 are accepted as written (the SDD ledger, `progress.md`). This section says what changed. Each changed task carries its changes under a line that starts **Amended 2026-10-30**.

**File and line references (PF-5).** The plan's file:line references were taken on main of 2026-10-24, and most have moved. A reference written "see preflight §1 row N" points at that row, which gives today's location. A reference this amendment did not re-check is left in the step text; where it and the row differ, the row wins.

**Order.** Tasks 2, 3, 5, 6 and 7 build now, because none of them depends on this amendment. Task 4 waits for the copy review of RFS-6-C47. Task 7a comes after Task 7 and after this amendment's review: it uses Task 5's `instancectl.OneShot` and Task 6's role-aware `stopRootfs`. Tasks 8 to 16 come after Task 7a. Task 13 also waits for the copy review of RFS-6-C65.

**What changed.** One line each; the task holds the detail.

1. **New Task 7a, `carlos run` on rootfs rows** (PF-1, PF-2, PF-32). It brings back the run half of the reverted Plan 3 Task 12 (56cc06aa and 6c6f8607, reverted at bba9a52d) without `--version`. It fixes that task's Astra R1 P1 #1 (a rootfs command outlives the lease) and P1 #4 (the run directory is deleted before the termination proof), builds RFS-3-C27, and lets rootfs records through `runClassRefusal`'s always-on arm. P1 #2, P1 #3 and P2 #5 of that review were about `--version` and go with it: `--version` stays deferred (#431), and RFS-3-C17 to C22 and C26 stay unbuilt.
2. **Task 9** (PF-3, PF-17, PF-18). At a rootfs instance's lease loss the tty hold is killed and proven gone beside the cmd hold (Task 7a), the workers and the generations, within the lease margin. A session is not refused for a release process. The four idle and stop checks and the stop's cancel cover both holds.
3. **Tasks 10, 11 and 16** (PF-4). A long connection (a session's CLI leg, its box leg, a run relay) holds no lifetimes unit. Each record write takes its own mutating admission through `Server.lifetimesStep` (Task 10). A write refused while the gate drains ends the session with RFS-6-C37 at admission, or is finished by the sweep at the end. Each task tests a cutover that drains and activates while a long session or relay stays open.
4. **Rulings folded into tasks:** PF-6 (Tasks 6 and 8), PF-7 (Tasks 5, 6 and 8), PF-8 (Tasks 5 and 15), PF-9 (Tasks 5 and 7), PF-10 and PF-21 (Task 4), PF-11 (Task 13), PF-12 (every task that builds a row), PF-13 (Task 16), PF-14 (Tasks 3, 6, 7a and 16), PF-15 (Tasks 12 and 16), PF-16 (Tasks 11 and 16), PF-17 and PF-18 (Task 9), PF-19 (Tasks 3, 12 and 16), PF-20 (Task 10), PF-22 (Task 10), PF-23 (Tasks 10, 11 and 16), PF-24 (Global Constraints, Tasks 4, 10 and 11), PF-26 (Tech Stack), PF-27 (Tasks 5 and 6), PF-30 (Task 16), PF-32 (Tasks 7a and 8). PF-29 needs no change.
5. **Copy** (PF-10, PF-11). RFS-6-C47 is revised and RFS-6-C65 is new. Both are `pending` in the deck and the string table until Paul's copy review.

**Call A1: root kills a rootfs one-shot unit at lease loss.** This goes beyond the letter of PF-3, so the review should check it. PF-3 has cmd and tty holds stopped and proven at lease loss beside the workers, in the shape Plan 3 accepted for workers (no kill: root refuses one for a worker). For runs and sessions that shape alone does not close Task 12 R1 P1 #1, the failure this amendment was asked to fix. A stop is SIGTERM, then SIGKILL after `TimeoutStopSec=20` (`internal/host/units/carlos-instance-rootfs-cmd@.service:36`). After the loss, another box may acquire the lease once the safety margin has passed. Root's `/stop` refuses `kill=1` for anything but a generation (see preflight §1 row 6; the rule is in `parseRequest`, `internal/instancectl/server.go`), and Astra's fix for P1 #1 named that root-side change. So Task 7a makes it:
- root accepts `kill=1` on a rootfs stop of a one-shot role (`instancectl.OneShot`: cmd, and tty once Task 5 names it), and kills with the generations' `killGen` (`internal/instancectl/gen.go:459`);
- the agent kills cmd holds (Task 7a) and tty holds (Task 9) at the loss, beside `killResidentGens` and `stopRootfsWorkersAtLoss`, on every rootfs row, hibernating or resident (rev 2: the lease watch is installed for every rootfs entry, and the tick's fallback reaches a hibernating entry's one-shots; a rootfs one-shot whose entry is not under the watch is refused before it starts);
- at `residentLeaseShort` the agent stops them gracefully (30 s before the safety deadline, `residentDrainBudget`; a 20 s stop fits);
- a start in flight at the loss is killed at once and again when its start returns;
- a rootfs one-shot starts only while the lease is safe for at least `oneShotStartLead()` more, the worker rule (`workerStartLead`, `internal/activator/rootfsworkers.go:122-150`).

Workers keep Plan 3's shape. Cost if wrong: one more root verb under the census (Task 7a's proposal on #280). Without it, a command that ignores SIGTERM keeps writing for up to 20 s after the loss (C7).

**Mixed versions.** A console with Task 7a admits a rootfs run. A box below Task 7a's release still refuses it at `StartCmd` (`errRootfsBinaryLaunch`, see preflight §1 row 1), and its runs worker reports that as a failed start (`runs.InterruptedStartFailed`, exit 125). Nothing runs from the wrong image. For sessions, a box from before Task 12 never dials, and the session expires with RFS-6-C18 (Review Focus 4).

**Known limit (PF-15).** On a born-HA host (region HA, dev only), only the box whose activator holds the host awake acts on a session or a fleet run. On a sleeping HA host a session expires with RFS-6-C18.

**Cross-plan changes.**
- The index's Plan 3 row still lists "`carlos run` for rootfs (off fleet boxes) and `--version`". Rootfs runs are now Plan 6 Task 7a, and `--version` is deferred (#431). The index line changes when this plan merges.
- `plan3_groups_test.go`: Task 7a moves RFS-3-C27 from `plan3CopyRuns` to `plan3CopyA`, the group `carlos run` belonged to before the cut. Task 16 takes RFS-3-C28 out of `plan3CopyRuns` when it strikes the row.
- Two other checked records hold today's `appsSetNothing`: `zdd.apps-set.nothing` (`docs/superpowers/plans/2026-10-07-zero-downtime-deploys-6-copy.json:53`, `TestZeroDowntimeCopyIsApplied`) and `IP1-57` (`docs/superpowers/plans/2026-10-21-instance-policy-copy.json:82`, `TestInstancePolicyCopyIsApplied`). Task 4 changes both to RFS-6-C47's approved text in the same commit as the code (rev 2, Astra R1 P1-4).

String IDs added or changed: RFS-6-C47 (revised, pending) and RFS-6-C65 (new, pending). Task 7a builds RFS-3-C27 (approved). Task 16 strikes RFS-3-C28 (PF-13).

### Amendment rev 2: review dispositions (Astra R1 of the amendment)

Findings from `docs/superpowers/reviews/CODEX-FINDINGS-rootfs-plan6-amendment-R1.md`, each checked against the code at c24e7a04 first. All seven are accepted. Where a case could be refused up front instead of tolerated, it is refused (AGENTS.md stopping rules).

- **P1-1, hibernating rootfs commands never reach the lease kill: accepted.** Checked: `installProcLocked` (`internal/activator/activator.go`) installs the lease watch only for `Resident()`, which excludes hibernating rootfs rows (`internal/registry/runtime.go`), and `rootfsTick`'s fallback (`rootfs_service.go`) also asks `Resident()`. Fix, in Task 7a:
  - the watch is installed for every rootfs entry. Its resident-only actions stay resident-only; its one-shot stop and kill apply to every rootfs entry, awake or stopping, with a start in flight killed again when it returns;
  - the tick's fallback reaches a hibernating entry's one-shots;
  - both callers of the changed `residentLeaseLostLocked` run the returned funcs off `a.mu`;
  - a rootfs one-shot whose entry is not under the watch is refused before it starts.

  Task 9 covers the tty role on the same paths. Witnesses: `TestHibernatingRootfsLeaseLossKillsItsRun`, `TestHibernatingRootfsTickFallbackKillsItsRun`, `TestRootfsRunRefusedWhenUnwatched` (Task 7a) and `TestHibernatingRootfsLeaseLossKillsItsSession` (Task 9).
- **P1-2, no interface carries the declared-process selector: accepted.** Checked: `TTYSpec` had only the terminal fields, `CmdSpec` (`internal/activator/cmdunit.go`) has no process field, and root gives a declared process its own env and working directory but an argv web's (`internal/instancectl/rootfs.go`, `resolveRootfsLaunch`). Fix: `CmdSpec.Process`, carried end to end (Task 8's six-hop list). The CLI's `Open.Process` is kept by the console (Task 10, which no longer rewrites `Open` to the resolved argv), forwarded by the splice (Task 11) and set by the box (Task 12). The backend picks `rootfsCmdLaunch{Process}` or `{Argv}`, exactly one. Tests: `TestRootfsTTYKeepsTheDeclaredProcess` (Task 8), `TestRootfsTTYDeclaredProcessKeepsItsEnvAndDir` (Task 6), `TestInteractiveWorkerPassesTheProcessThrough` (Task 12), and the extended `TestConsoleProcessResolvesFromTheManifest` and `TestSpliceCarriesBothWays`.
- **P1-3, renaming the cleanup owner breaks the pinned removal guards: accepted.** Checked: `rootfsRemovalOwners` names `cleanCmdExe` (`internal/instancectl/rootfs_removal_guard_test.go`), `removalAllowPins` pins it, and its ceiling refuses any new entry (`internal/activator/rootfs_invariants_test.go`). Fix (Task 6): no owner is renamed or added. `cleanCmdExe`, `removeCmdExe` and instancectl's `startRootfsCmd` keep their names and gain a role parameter. The guard lists stay byte for byte. Task 6 runs all four guards: `TestRootfsFilesAreRemovedOnlyBehindTheProof`, `TestRootfsRemovalGuardFixtures`, `TestRootfsRemovalOwnersUnchanged` and `TestRootfsInvariantTablesOnlyGrow`. In the same family, Task 7a's rootfs run arm and `KillOneShot` move into `backend_rootfs.go`, so the INV-1 verb guard reads them. `oneShotKiller` joins `rootfsSeamInterfaces`, and Task 8 adds the binary tty verbs to `rootfsBinaryVerbs`. Both are detector lists that may only grow.
- **P1-4, C47's third checked consumer: accepted.** Checked: `IP1-57` in `docs/superpowers/plans/2026-10-21-instance-policy-copy.json:82` holds today's text, and `TestInstancePolicyCopyIsApplied` (`approved_instance_policy_copy_test.go:42`) checks it. Fix (Task 4): all three checked records change in one commit (RFS-6-C47, `zdd.apps-set.nothing`, `IP1-57`), and the task runs all three gates. A `git grep` before the edit confirms there is no fourth.
- **P1-5, a pickup retry after draining cannot fit the window: accepted, refused up front.** Checked: `lifetimeSettle` = 60 s (`internal/console/lifetimes_cutover.go:44`) runs from the drain's start or the last legacy unit, `runs.PickupWindow` = 60 s, and runs past their deadline are never picked (`internal/host/runs.go`, `consider`). So a fleet run queued when a drain starts can never be picked in time. Fix (Task 16): the relay answers not-picked with `Why: "cutover"`, the box never redials it, and the run expires as an unpicked run does. (Rev 3 corrects how the CLI sees it: the CLI does not exit at its deadline. It keeps following through the drain and exits 3 after the terminal expiry lands, following activation. See Task 16.) It needs no new copy. A run picked before the drain finishes normally; its finish CAS lands after activation. Test: `TestQueuedFleetRunAtACutoverExpires`, with the gate and run clocks advancing together.
- **P2-6, the request budget left out reads: accepted.** Task 10's budget now counts:
  - the setting reads, 1 on the console and 1 on the box;
  - the judge's slot GET on every judged record read;
  - logical transitions apart from CAS retries;
  - the one extra clear attempt, and when it happens.
- **P2-7, the deck's totals were wrong: accepted.** Recounted from the rows: 401 rows, 397 live (2 of them pending), 4 struck. Plan 1 has 99 rows and Plan 4 146, 2 of them struck.

String IDs added or changed in rev 2: none.

### Amendment rev 3: review dispositions (Astra R2 of the amendment)

Findings from `docs/superpowers/reviews/CODEX-FINDINGS-rootfs-plan6-amendment-R2.md`, checked against the code at c24e7a04 first. Both are accepted. Round 2 marked R1 P1-1 to P1-4 and P2-7 resolved, and R1 P1-5 and P2-6 partly resolved. These two findings complete them.

- **P1, the Task 16 cutover witness required an impossible CLI exit time: accepted, with Astra's fix as given.** Checked:
  - `followRun` (`run.go`) reports "not picked up" only after its expire POST (`runAPI.expire`) answers `RunExpired`, or after a poll reads the terminal state.
  - The draining gate refuses that POST with 503 (`serveAdmitted`, `lifetimes_cutover.go`).
  - `runAnswer` types only 4xx as `runConsoleError`, so after a 503 the CLI keeps `expireAt` and asks again on its next poll, about once a second.

  The cutover refusal and the no-redial rule are unchanged. Task 16 now says, against the real gate:
  - the CLI keeps following through the drain;
  - activation comes once `lifetimeSettle` (60 s) has passed, on the next cutover watch pass (10 s) or the operator's cutover poll;
  - the terminal expiry then lands by whichever is first: the CLI's next expire POST, or the run sweep (every 30 s);
  - the CLI exits 3 with today's `runNotPickedUp` line only after that.

  The rev 2 claim that the CLI reports at its pickup deadline is corrected (Task 16 and the rev 2 P1-5 line). Two witnesses replace the one:
  - `TestQueuedFleetRunAtACutoverExpiresBySweep` holds the CLI's expire request, so the sweep wins deterministically. The released POST then answers 409 "already ended" and writes nothing new.
  - `TestQueuedFleetRunAtACutoverExpiresByTheCLI` runs no sweep, so the CLI's POST wins.

  **The same family, swept (rev 3).** Every claimed timeline against the real gate:
  - Tasks 10 and 11's cutover tests no longer claim the gate "activates" when the drain empties. Each advances the gate clock past `lifetimeSettle` and runs one `lifetimesWatchOnce`.
  - Task 10 states the session timeline: no admission while draining (RFS-6-C37, CLI exit 2); a session admitted earlier works through the drain; an end during the drain reaches the CLI at once and waits for the sweep's first pass after activation.
  - New witness: `TestAWaitingSessionExpiresDuringTheDrain`.
  - Task 16's finish-retry bound is corrected to include the watch's cadence.
- **P2, Task 10's budget left out the change-index requests: accepted.** Checked:
  - the console's deployment store enables the change index (`NewDeploymentS3Store`);
  - every successful mutation in a change scope bumps `control/changes.json` with a GET and a conditional PUT (`bumpAfterMutation`, `changeIndexAttempts` = 4, `changeIndexBumpBudget` = 2 s);
  - `BumpSerial` is a separate GET and PUT of `control/serial`, which is in no scope.

  Task 10's budget now counts the four scoped mutations (two record PUTs, the grant PUT and DELETE) as 8 index requests, apart from the serial's 2. It gives totals: 21 requests judged and 18 legacy for an ordinary session, plus 2 for `carlos console`. It lists record CAS, judge-round, index CAS and serial CAS retries separately. The same accounting is added to Task 16 for a fleet run (12 judged and 10 legacy beyond the chunks; `runs/` keys are a data prefix, so they bump no index).

String IDs added or changed in rev 3: none.

### Amendment rev 4: review dispositions (Astra R3 of the amendment)

Findings from `docs/superpowers/reviews/CODEX-FINDINGS-rootfs-plan6-amendment-R3.md`: NOT READY on one P1 with one cause (the cross-package test harness), plus two P2s. By the controller's ruling (platform-60) there is no fourth round. All three are fixed here, and Task 16's and Task 10's own task reviews check the fixes.

- **P1, the real-CLI expiry witnesses could not compile in `internal/console`: fixed with Astra's narrower remedy (Task 16).**
  - The witnesses move to the root package (`run_cutover_witness_test.go`, `package main`), where `followRun`, `runAPI` and `runTerm` live. The console is built as `auth_e2e_test.go` builds it.
  - The console's clock, watch and sweep are reached through three controls in `internal/console/cutover_witness_controls.go`: `UseLifetimesClockForTest`, `LifetimesWatchOnceForTest` and `RunSweepPassForTest`. Both files carry the build tag `carlos_cutover_witness`, which no other code uses.
  - The controls reuse the existing pattern of `UseSQLInstanceIdentityForTest` (`internal/console/claim_sql_instance.go`): an exported `…ForTest` that panics outside a test binary. Each one only forwards to the production function, so production behaviour does not change.
  - `.amadan/test-gate.sh` gains one job that runs the tagged witnesses, because the gate passes no tags.
  - `TestCutoverWitnessControlsAreTagged` holds the tag and the forwarding shape.
  - Both deterministic winner cases are kept: the sweep wins with the CLI's POST held, and the CLI wins with no sweep before it.
  - The files list and test commands are updated.
- **P2, Task 16's budget left out the relay's `request.json` GET: fixed.** The totals are now 13 judged and 11 legacy beyond the chunks. Today's run traffic (admission, follow polls, expire, cancel and ack, audit) is named as outside the subtotal. Task 10's 21 and 18 are unchanged.
- **P2, Task 10's claim that a restarted agent never re-dials was false before `PickupBy`: corrected, and the guarantee made explicit.** `seen` is per agent and only saves a dial. The guarantee against a second launch is the console's box door. It upgrades only an `active`, not-yet-attached id, and gives an ended (`ended` or `endPending`), unknown or earlier-console id the same 404. Without the upgrade the box gets no `Open` and calls no `RunCmd`. This guarantee was chosen over persisting `seen`: it holds across agent and console restarts alike, and costs no box state. Witnesses: `TestBoxDoorRefusesAnEndedSessionBeforeItsPickupBy` (Task 11) and `TestARestartedWorkerCannotRelaunchAnEndedSession` (Task 12).

String IDs added or changed in rev 4: none. Paul's copy review approved RFS-6-C47 and RFS-6-C65 unchanged (2026-10-30). The deck and the gate's inventory are updated in the commit after this one.

---

## Contract deviations

1. **A role and two templates of its own, not the cmd unit.** The index row for this plan says "the box's pty cmd unit", and the brief suggested reusing `carlos-instance-cmd@` and Plan 2's `carlos-instance-rootfs-cmd@`. That cannot work against the code, for three reasons:
   - The spec allows a session "beside any `carlos run`" (§5.10). A unit name is one per role per instance (`instancectl.UnitName`, `internal/instancectl/names.go:103`), so a run and a session on one instance need two roles.
   - The cmd template's stdio is two listener files (`carlos-instance-cmd@.service:37-38`). A session needs one bidirectional stdin socket instead.
   - The cmd role's executable sources (`cmd-app`, `cmd-live`, merge ruling M4, `names.go:84-87`) must not be repointed by a second one-shot starting beside it.

   This plan adds `instancectl.RoleTTY = "tty"`, `UnitPrefixTTY = "carlos-instance-tty@"`, `UnitPrefixRootfsTTY = "carlos-instance-rootfs-tty@"` and the sources `tty-app` and `tty-live`. The new templates are the cmd templates outside named lines, and a test holds them there. They carry the same namespace block, byte for byte, so the index's "one restated namespace block" rule still holds.
2. **`TemporaryFileSystem=/dev/pts:ro` in both namespace blocks, settled (index decision 5).** Plan 2 already carries the line in the rootfs block, after `TemporaryFileSystem=/dev/mqueue:ro`, and its rootfs probe already proves it with `pts-private` through `ptsPrivate(e probeEnv)` (Plan 2 deviation 8, Task 7). This plan adds the same line, at the same place, to the binary block of every binary instance template and the binary probe, and calls Plan 2's `ptsPrivate` from the binary probe's checks (Task 5). It does not edit the rootfs block.
3. **How the agent tells the control service a row is rootfs: Plan 2's `/cmd` fields (index decision 13).** A rootfs start on `POST /cmd` carries `runtime=rootfs&image=<staged path>&version=<v>&digest=<hex>` and either `process=<name>` or a JSON body `{"argv": [...]}` (at most 64 KiB; exactly one of the two), which `parseRequest` reads into `request.runtime` and `request.image` (`instancectl.StagedImage{Path, Version, Digest, Process, Argv}`); the client verb is `Client.CmdRootfs(ctx, host, memoryMax, img StagedImage)`. `POST /tty` takes exactly the same fields (Task 6), with `process=console` for `carlos console` and the argv body for `carlos run -it -- <args>`, and its client verb is `Client.TTYRootfs(ctx, host, memoryMax, img StagedImage)`. `resolveRootfsLaunch` gives `RoleTTY` the `RoleCmd` rule (a declared process other than `web`, or an argv). The agent's tenant launch file for a rootfs session is Plan 2's schema 2 (`Process: "console"` or `"cmd"`, no argv).
4. **`carlos run` on fleet boxes rides this plan's door (Paul's ruling R7).** Task 16 carries a non-interactive `carlos run` to fleet boxes over the same box-dials-the-console door, and removes the fleet arm of `runClassRefusal` that Plan 3 kept (Plan 3 D4). Until Task 16 merges, runs stay refused on fleet boxes; sessions are admitted there from Task 10 on, because their transport never needed a box write.

## Where the code differs from the spec (for the index's list)

1. **Console to box is not "over the box's existing outbound tunnel" (spec §5.10, Transport).** The code cannot carry that:
   - The tunnel hub lives in the agent's edge process on the console's box (`internal/edge/tunnel.go:81-98`). The console process has no door to it.
   - The box end of a tunnel serves the box's edge, which routes by Host to tenant sockets (`internal/host/agent.go:927`, `internal/tunnelclient/tunnelclient.go:271-293`), not to the agent.
   - Platform boxes have no tunnel at all (`tunnelLoop` is inert without `CARLOS_TUNNEL_*`, `internal/host/tunnel_client.go:35-46`). A single-tenant deployment's boxes (spec §6 step 4) could then never host a session.

   This plan keeps the property the spec wanted: nothing connects to a box. Every box dials out to the console's box door for each session. The door's address comes from a grant the console signs with the release key (`s.cfg.Key`, `internal/console/server.go:575`, the key door-key records are signed with at `internal/console/apidoorkeys.go:142`). The box verifies the grant with `CARLOS_RELEASE_PUBKEY`, which every box already holds (`internal/hostenv/hostenv.go:45`). A fleet box also presents its tunnel credential on the dial. No new box setting is needed.
2. **`carlos run`'s box-side record writes are not available on fleet boxes.** The store door lets a fleet box write only `fleets/<fleet>/**` and its app log families (`internal/edge/storedoor.go:530-566`). Sessions therefore make the box write nothing to the bucket. Every state change is the console's, and box results travel on the session's own connection.
3. **The run design's "the console never connects to a box" still holds.** What is new is that boxes connect to the console. The db region forward spec rejected the edge mesh for console-to-box traffic (`2026-10-22-db-region-forward-design.md` §5.1), and this plan does not use it either.

## Global Constraints

- C9 (verbatim): "An interactive session runs inside the instance's namespace and slice like every other process of the instance (C5), and is refused unless the app allows it." Each half has a test that fails if it breaks (Tasks 4, 5, 8, 12, 15).
- C5 (verbatim): "Every rootfs process (web, workers, seed, run) is inside the instance's slice and tier. Nothing the image starts escapes the cgroup."
- Authority (spec §5.10): "Members with a role that may run commands today, plus an explicit per-app setting that allows interactive sessions, off by default." Today that means a person who is a member (run spec §2 ruling 1). Service credentials are refused (`svcrole.Set{}`).
- Audit (spec §5.10): "Who, which instance, start, end and exit status, as `carlos run` records today. Keystrokes and output are not recorded in v1."
- Limits: at most one session per instance at a time, beside any run. A session ends after 30 minutes with no keystroke, and after 6 hours at most (`runs.MaxTimeout`). Pickup window 60 s (`runs.PickupWindow`). Hangup grace 10 s. Keepalive every 15 s; a connection is lost after 45 s of silence.
- Hibernated instances are woken first, through `Service.RunCmd`'s wake (`internal/activator/cmd.go:449-484`), as `carlos run` does.
- Host lifecycle claim: a box with claim control armed refuses (`refused: "claim"`, from `ErrCmdClaim`, `internal/activator/cmd.go:31`, and the control service's `claimAwareLegacy` 503, `internal/instancectl/server.go:1066-1074`). A host-claim console refuses every session route with RFS-6-C35, listed in `claimUnsupported`.
- R6: the platform never inspects an image. `carlos console` resolves only the manifest's declared `console` process (`release.ProcessConsole`, Plan 1).
- No new Go module. Use `golang.org/x/net/websocket` and `golang.org/x/sys/unix`, both already required.
- Linux-only syscalls (pty ioctls, `SCM_RIGHTS`, `TIOCSCTTY`) go behind `//go:build linux` with a `!linux` stub. The CLI's terminal code builds on darwin, linux and windows. Windows refuses with RFS-6-C07.
- Copy: every user-facing string is in the table at the end, IDs `RFS-6-C01` to `RFS-6-C65` (C65 added and C47 revised 2026-10-30, both approved unchanged by Paul's copy review the same day). The series deck gates them (Plan 1 Task 1). Style: no em dashes, lower case after a full stop inside a sentence (the run deck's voice), neutral names only (`shop`, `example.com`).
- Census, per the index's repo rules:
  - new routes join `internal/console/testdata/claim-routes.txt` with claim fixtures;
  - new person-only doors join `closedDoors` (`internal/console/svcroutes_test.go:85`);
  - the setting door joins `policyDoors` (`:81`);
  - changes to root-run code (the control service) re-pin `TestPlan14RootReadCensus` through the census overlay recipe. **Amended 2026-10-30 (PF-14):** follow the 2026-10-26 rule: `make census-card`, CLAIMS, `make census-propose`; Astra approves on #280; Paul is never asked. The branch keeps one overlay, `plan14-root-reads-rootfs-apps-6.tsv`, on the chain, extended by each task that moves the census (3, 6, 7a, 16).

  No console SQL table is added. The `sessions` table name is taken, by web logins.
- Test names: `shop`, hosts under `example.com`. A claim or console fixture that seeds a tenant-named app is given a `shop` app of its own (a `shopManifest()` helper: `titoManifest()` with the name changed, as Plan 4 adds one; reuse Plan 4's if it has merged), never the tenant's name. **Amended 2026-10-30 (PF-24):** Plan 4's helper is on main as `shopManifest(app, domain)` (`internal/console/remoteinstances_test.go:57`); reuse it. Claim-census fixtures follow their harness and use the `bab` paths it uses, as the steps below write them. Behavioural tests use accounts `bah` and `baj` (`domains.Sqid(7)`, `Sqid(8)`), never `bab` or `k3x`.
- **Lifetimes (amended 2026-10-30, PF-4).** Every console request is a lifetimes unit (`serveAdmitted`, see preflight §1 row 10), and a GET is admitted as a read. A long connection holds no unit. The CLI door ends its request's unit at the upgrade. The box doors are in `lifetimesExempt`, because they read no record. Each record write a session or a relay makes (grant, record transition, audit, serial bump) runs in its own mutating unit through `Server.lifetimesStep` (Task 10), held only for that step's store calls.
- **Region HA (amended 2026-10-30, PF-15).** On a born-HA route (`registry.Route.HA`), the box acts on a session or a fleet run only when its activator holds the host awake (`activator.Service.HoldsAwake`, Task 12). Otherwise it ignores the record before reading anything.
- Tests: locally, only the touched package with `-run`, and leave `GOCACHE` at its default. New `internal/host` tests call `t.Parallel()` unless they set env, cwd, umask, log output or package vars.
- Refusals and launches are tested through real wiring: a real `console.Server` on `httptest`, a real activator with the existing fake control channel, and, in Task 15, real units on the root runner.

## Review Focus

1. **The member's terminal is left in raw mode.** This can happen on any exit path after raw mode starts: an End frame, a console refusal after the upgrade, a WebSocket read error, SIGTERM or SIGHUP to the CLI, or a panic in the bridge. Expected: the terminal is restored every time before the last line is printed. Test: Task 13 `TestSessionRestoresTheTerminalOnEveryExit`.
2. **A console restart or release while sessions are open.** Every open session ends. The CLI says it lost the console (RFS-6-C17). Each box closes its session within its bound. The next session on the same instance must not be refused as "already open" because of the dead process's record marker. Test: Task 10 `TestAdmissionReplacesAMarkerFromAnotherConsoleBoot` and Task 11 `TestSweepClearsMarkersOfOtherBoots`.
3. **A flood of output or a large paste.** Expected: nothing buffers without bound. A slow reader slows the tenant through the pty, because every hop sends synchronously, one frame at a time. Test: Task 11 `TestSpliceAppliesBackpressure`.
4. **The box never dials.** Causes: a box on a release before this plan, a fleet box whose firewall lets only the tunnel host through, a box with no `CARLOS_RELEASE_PUBKEY`. Expected: at 60 s the CLI says no box opened the session, names the likely causes (RFS-6-C18) and exits 3. The marker is cleared, so a retry is admitted. Test: Task 10 `TestPickupWindowExpiresTheSession`.
5. **Two members open a session on one instance at the same moment, or a move starts as a session opens.** Expected: exactly one is admitted, by the record's ETag, and the other gets RFS-6-C32. A move freeze interrupts an open session with the move's stop reason. Test: Task 10 `TestTwoSessionsRaceOneAdmission` and `TestAdmissionHoldsItsReservationUntilRegistered` (the gap between the record and the hub, Astra R1 finding 10), and Task 9 `TestEveryStopPathSettlesTheSessionBeforeReplicationCloses`.

---

## File structure

| Path | Responsibility |
|---|---|
| `internal/interactive/` (new) | ids, bucket keys, limits, the frame protocol over x/net/websocket, `Open`/`Status`/`End`, the signed `Grant` |
| `internal/provision/interactive.go` (new) | `InteractiveState` on the record; admit and clear transitions |
| `internal/provision/reconcile.go` | the `InteractiveSeen` hook beside `RunSeen` |
| `internal/appconfig/interactive.go` (new) | the per-app `Interactive` setting in the default bundle |
| `internal/console/apiinteractivesetting.go` (new) | `PUT …/interactive`, the setting door |
| `internal/console/apiinteractive.go` (new) | the CLI's WebSocket door: refusals, admission, grant, audit |
| `internal/console/interactivehub.go` (new) | in-process sessions, the box attach, the splice, the end |
| `internal/console/apiinteractivebox.go` (new) | `GET /api/box/interactive/{id}`, the box door |
| `internal/console/runsweep.go` | an interactive phase in the existing sweep worker |
| `internal/host/units/carlos-instance-tty@.service`, `carlos-instance-rootfs-tty@.service` (new) | the session units |
| `internal/host/units/*.service` (instance templates, probe) | `TemporaryFileSystem=/dev/pts:ro` in the namespace block |
| `internal/instancectl/names.go`, `cmd.go`, `server.go`, `stagedexe.go`, `client.go` | `RoleTTY`, `POST /tty`, `GET /tty/{host}`, stop, reset and sweep coverage |
| `internal/instanceexec/tty_linux.go`, `tty_other.go` (new), `exec.go`, `exit.go`, `probe.go`, `probe_rootfs_linux.go`, `probe_rootfs_other.go` | the trampoline's tty role (both programs, PF-9); the `pts-private` probe check and its production wiring (PF-8) |
| `internal/activator/cmdunit.go`, `backend_rootfs.go`, `cmd.go`, `rootfs_service.go`, `unitproc.go`; `internal/instancectl/server.go`, `rootfs.go`; `internal/console/apiruns.go`; `internal/host/runexec.go`; `docs/site/cli.md` | Task 7a (amended 2026-10-30): `carlos run` on rootfs rows, the one-shot kill at lease loss, the run directory kept until the termination proof |
| `internal/activator/pty_linux.go`, `pty_other.go` (new), `cmdunit.go`, `cmd.go`, `activator.go`, `prepare.go` | pty allocation and handoff; the tty start; the entry's `tty` hold |
| `internal/layout/plan.go` | `launch.tty.json` is a platform name |
| `internal/host/interactive.go` (new), `agent.go`, `changeindex.go` | the box's session worker and its wiring |
| `interactive_cli.go`, `interactive_term_unix.go`, `interactive_term_linux.go`, `interactive_term_darwin.go`, `interactive_term_other.go` (new), `run.go`, `apps_swap.go`, `main.go` | `carlos run -it`, `carlos console`, `carlos apps set --interactive` |
| `internal/host/runrelay.go` (new), `runexec.go`, `runs.go`; `internal/console/apirunsbox.go` (new), `apiruns.go` | Task 16: `carlos run` on fleet boxes over the box door (R7) |
| `docs/site/cli.md` | the sections |

---

### Task 1: Preflight and copy rows

No code. This task proves the dependencies are on `main` and the copy is approved.

**Files:**
- Modify: `docs/superpowers/plans/2026-10-24-rootfs-apps-copy.md` (only if its RFS-6 rows are missing)

**Interfaces:**
- Consumes: Plan 1's gate (the series deck and its built list); Plan 2's `carlos-instance-rootfs-cmd@.service`, its `/cmd` rootfs branch and `ptsPrivate`; Plan 3's `Record.Runtime`; Plan 2's `Route.Runtime`; `runClassRefusal` as Plan 3 leaves it (fleet arm kept, D4 of Plan 3).
- Produces: nothing new.

- [ ] **Step 1: Check the dependencies are merged**

Run:
```bash
git grep -n 'carlos-instance-rootfs-cmd@' -- internal/host/units internal/instancectl | head -3
git grep -n 'Runtime  *string' -- internal/provision/provision.go internal/registry | head -3
git grep -n 'ProcessConsole' -- internal/release | head -2
```
Expected: each prints at least one line. If any prints nothing, stop: Plans 1 to 3 are not merged.

- [ ] **Step 2: Check that `carlos run` admits a rootfs row**

Read `runClassRefusal` (`internal/console/apiruns.go:55-70` at 64a002c8) as Plan 3 left it. Expected: it returns `""` for a `Runtime == "rootfs-v1"` record that does not sleep on a platform box (Plan 3 Task 12), and still refuses every fleet-placed record (`:66-68`, Plan 3 D4: kept until this plan's Task 16, ruling R7). If the always-on refusal (`:61`) still applies to rootfs records, stop and raise it. Sessions do not use the fleet arm: Task 10 splits `runClassRefusal` into `instanceClassRefusal` (every arm but the fleet one, which sessions use) and the fleet arm on top (which runs keep until Task 16).

**Amended 2026-10-30 (PF-1, PF-2).** This check has been run, and it fails: Plan 3 Task 12 was reverted (bba9a52d), so the always-on arm refuses every rootfs record (see preflight §1 rows 1 and 10). It is not a stop any more. Task 7a builds the missing half. This step now only confirms that nothing else changed since the preflight: `git grep -n 'does not sleep, so the platform' internal/console/apiruns.go` prints one line. After Task 7a lands, the arm reads `!rec.HibernateOrDefault() && rec.Runtime != provision.RuntimeRootfsV1`.

- [ ] **Step 3: Check the copy rows**

Confirm that rows RFS-6-C01 to RFS-6-C64 (the table at the end of this plan) are in the deck and marked approved. If they are missing, add them as pending, exactly as written here, and stop until Paul has reviewed them. (Note: the deck was approved by delegation on 2026-10-24 (Paul asked for a Luna copy pass instead of a string-by-string review; see the deck header), so the gate's approval step is satisfied; the step applies only to rows added after that date.) Every later task adds the ids it writes to the series gate's built list (Plan 1 Task 1's test) in the same commit.

**Amended 2026-10-30 (PF-10, PF-11, PF-12).** RFS-6-C01 to C64 were approved on 2026-10-24, but two rows are owed. RFS-6-C47 is revised, to keep `--egress-allow` and `--size` (today's `appsSetNothing` is IP1-57). RFS-6-C65 is new: `-it` with `--idempotency-key`. Both are `pending` in the deck and in the string table below until Paul's copy review. Task 4 waits for C47 and Task 13 for C65. The gate's inventory (`rootfsCopyIDs`, `approved_rootfs_copy_test.go`) gains "RFS-6-C65" in the commit that applies the review: the deck and the inventory must name the same rows (`TestRootfsCopyDeckParses`, `TestRootfsCopyRecordIsComplete`). No RFS-6 row's file cell names a real path. So each task that builds a row rewrites that row's file cell to the path it wrote, with the old cell as a note in parentheses, as Plans 2 to 4 did. The text never changes, so no review is needed.

---

### Task 2: `internal/interactive`, the shared vocabulary

**Files:**
- Create: `internal/interactive/interactive.go` (ids, keys, limits, `Open`, `Status`, `End`)
- Create: `internal/interactive/frames.go` (the WebSocket frame protocol)
- Create: `internal/interactive/grant.go` (the signed grant, the box token)
- Test: `internal/interactive/interactive_test.go`, `frames_test.go`, `grant_test.go`

**Interfaces:**
- Consumes: `runs.CheckArgv`, `runs.PickupWindow`, `runs.MaxTimeout`, `runs.RefusedFlat|Claim|Wake|Incarnation|Import` (`internal/runs/runs.go:21-52`); `release.AppPrefix`; `release.ProcessConsole` (Plan 1).
- Produces:
```go
package interactive

const (
    Subprotocol    = "carlos-interactive/1"
    MaxFrame       = 64 << 10
    RunChunkHeader = 12                                // seq uint64 big-endian, stream byte, 3 reserved zero bytes
    RunMaxFrame    = 1 + RunChunkHeader + runs.ChunkBytes // 262,157: the kind byte, the header and one full output chunk; the run relay only (Task 16)
    KeepaliveEvery = 15 * time.Second
    KeepaliveLost  = 45 * time.Second
    PickupWindow   = runs.PickupWindow // 60 s
    IdleTimeout    = 30 * time.Minute
    MaxDuration    = runs.MaxTimeout   // 6 h
    HangupGrace    = 10 * time.Second
    OpenWait       = 10 * time.Second
    DefaultTerm    = "xterm-256color"
    DefaultCols, DefaultRows = 80, 24
    MaxCols, MaxRows         = 1000, 1000
    HeaderToken      = "X-Carlos-Session-Token"
    AttachPathPrefix = "/api/box/interactive/"
)
func NewID(r io.Reader) (string, error) // "tty_" + 26 of [a-z2-7], 128 bits, runs' encoding
func MintID() (string, error)
func ValidID(id string) bool           // ^tty_[a-z2-7]{26}$
func Prefix(acct, app string) string   // release.AppPrefix(acct, app) + "interactive/"
func GrantKey(acct, app, id string) string // Prefix + id + ".json"
func AttachURL(origin, id string) string   // origin + AttachPathPrefix + id
func WebSocketURL(httpURL string) (string, error) // https->wss, http->ws, other schemes refused

type Open struct {
    Schema  int      `json:"schema"`  // 1
    Argv    []string `json:"argv,omitempty"`
    Process string   `json:"process,omitempty"` // "" or release.ProcessConsole
    Term    string   `json:"term"`
    Cols    int      `json:"cols"`
    Rows    int      `json:"rows"`
}
func (o Open) Normalized() Open // Term "" -> DefaultTerm; Cols or Rows 0 -> 80x24
func (o Open) Check() error     // ErrBadSchema, ErrNoCommand, ErrProcessWithArgv, ErrBadProcess, ErrBadTerm, ErrBadSize, or runs.CheckArgv's error

type Status struct{ State string `json:"state"` }
const (StateWaiting = "waiting"; StateStarting = "starting"; StateStarted = "started")

type End struct {
    Reason  string    `json:"reason"`
    Exit    int       `json:"exit"`
    Refused string    `json:"refused,omitempty"`
    Detail  string    `json:"detail,omitempty"` // a console sentence, a wake reason, a stop reason
    Started time.Time `json:"started,omitempty"`
    Ended   time.Time `json:"ended"`
    Box     string    `json:"box,omitempty"`
}
const (
    EndExited = "exited"; EndIdle = "idle"; EndLimit = "limit"; EndHangup = "hangup"
    EndInterrupted = "interrupted"; EndLost = "lost"; EndExpired = "expired"
    EndCancelled = "cancelled"; EndReplaced = "replaced"; EndRefused = "refused"
)
const (RefusedOff = "off"; RefusedBusy = "busy") // beside runs.Refused*

const (KindData byte = 'd'; KindResize byte = 'r'; KindAlive byte = 'k'
       KindOpen byte = 'o'; KindStatus byte = 's'; KindEnd byte = 'x')
func Send(ws *websocket.Conn, kind byte, payload []byte) error // SendFrame(ws, kind, payload, MaxFrame)
func SendFrame(ws *websocket.Conn, kind byte, payload []byte, maxFrame int) error // one binary message, kind byte first; refuses 1+len(payload) > maxFrame with ErrFrameTooBig
func SendJSON(ws *websocket.Conn, kind byte, v any) error
func Receive(ws *websocket.Conn) (kind byte, payload []byte, err error) // ErrBadFrame on an empty or text message
func ResizePayload(cols, rows uint16) []byte // 4 bytes, big-endian
func ParseResize(p []byte) (cols, rows uint16, ok bool) // ok only for 4 bytes, both in 1..1000
func NewServer(h func(*websocket.Conn)) websocket.Server // Handshake accepts only Subprotocol; it does not check Origin, because every route behind it authenticates by header
func Dial(ctx context.Context, url, origin string, header http.Header) (*websocket.Conn, error) // DialFrame(ctx, url, origin, header, MaxFrame)
func DialFrame(ctx context.Context, url, origin string, header http.Header, maxFrame int) (*websocket.Conn, error) // TLS NextProtos {"http/1.1"}, Protocol {Subprotocol}, MaxPayloadBytes maxFrame

type Grant struct {
    V           int       `json:"v"` // 1
    ID          string    `json:"id"`
    Account     string    `json:"account"`
    App         string    `json:"app"`
    Host        string    `json:"host"`
    Incarnation string    `json:"incarnation"`
    Attach      string    `json:"attach"` // AttachURL(console origin, ID)
    Token       string    `json:"token"`  // the box's bearer for the attach
    By          string    `json:"by"`
    IssuedAt    time.Time `json:"issued_at"`
    PickupBy    time.Time `json:"pickup_by"`
}
func SignGrant(priv ed25519.PrivateKey, g Grant) ([]byte, error)
func VerifyGrant(pub ed25519.PublicKey, wire []byte, now time.Time) (Grant, error) // ErrGrantSignature, ErrGrantShape, ErrGrantExpired
func MintToken() (plain string, hash [32]byte, err error) // 32 random bytes, base64url
func TokenMatches(plain string, hash [32]byte) bool       // constant time
```
The grant's wire form is the doorkey shape, `{"payload": base64(json), "sig": base64}` (`internal/doorkey/doorkey.go:155-185`). The signature covers `"carlos-interactive-grant/1\n" + payload`, so no doorkey or channel-pointer signature can stand in for a grant. `VerifyGrant` refuses an id that fails `ValidID`, a host that fails `provision.ValidHostShape`, an `Attach` that is not http(s) or does not end in `AttachPathPrefix+ID`, an `IssuedAt` more than 2 minutes in the future, and `now` past `PickupBy`.

- [ ] **Step 1: Write the failing tests**

```go
func TestIDShape(t *testing.T) // NewID(bytes.NewReader(make([]byte,16))) == "tty_aaaaaaaaaaaaaaaaaaaaaaaaaa"; ValidID rejects "run_…", "tty_", "tty_../x", 25 or 27 letters
func TestOpenCheck(t *testing.T) // table:
//  {Argv: nil, Process: ""} -> ErrNoCommand
//  {Argv: {"sh"}, Process: "console"} -> ErrProcessWithArgv
//  {Process: "web"} -> ErrBadProcess
//  {Argv: {"bin/rails","console"}, Term: "xterm-256color", Cols: 120, Rows: 40} -> nil
//  Term "x;rm" -> ErrBadTerm; Term of 65 bytes -> ErrBadTerm
//  Cols 0 after Normalized() -> 80; Cols 1001 -> ErrBadSize
//  Argv with "\x00" -> errors.Is(err, runs.ErrArgNUL)
func TestResizeRoundTrip(t *testing.T) // ParseResize(ResizePayload(120,40)) == 120,40,true; 3 bytes, 0x0 and 1001 -> ok false
func TestFramesRoundTripAndRefuseOversize(t *testing.T) // httptest server from NewServer echoing; Send/Receive each kind; Send of MaxFrame bytes -> ErrFrameTooBig; a text message -> ErrBadFrame; a receiver at MaxFrame given a larger frame -> websocket.ErrFrameTooLarge
func TestRunFramesCarryAFullChunk(t *testing.T) // finding 11: both ends at RunMaxFrame (DialFrame, and the server sets ws.MaxPayloadBytes): SendFrame of KindData with RunChunkHeader + runs.ChunkBytes (262,156) bytes round-trips byte for byte; one byte more -> ErrFrameTooBig; the same full frame to a MaxFrame receiver -> websocket.ErrFrameTooLarge
func TestDialRefusesAnotherSubprotocol(t *testing.T) // a server whose Handshake wants "x" -> Dial fails
func TestGrantVerifies(t *testing.T)
func TestGrantRefusesTamperWrongKeyAndExpiry(t *testing.T) // flip any payload byte -> ErrGrantSignature; other key -> ErrGrantSignature; now > PickupBy -> ErrGrantExpired; Attach "https://evil.example.com/x" -> ErrGrantShape
func TestADoorKeySignatureIsNotAGrant(t *testing.T) // doorkey.Sign(priv, rec) bytes -> VerifyGrant error
func TestTokenMatches(t *testing.T)
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/interactive/ -run 'TestIDShape|TestOpenCheck|TestResize|TestFrames|TestRunFrames|TestDial|TestGrant|TestADoorKey|TestToken' -count=1`
Expected: FAIL, because the package does not exist yet.

- [ ] **Step 3: Implement the three files to the interfaces above**

`SendFrame` writes `kind` then payload as one `websocket.Message` binary send. `Receive` uses `websocket.Message.Receive` into `[]byte`; a `string` (text frame) is `ErrBadFrame`. Term pattern: `^[A-Za-z0-9][A-Za-z0-9.+_-]{0,63}$`.

- [ ] **Step 4: Run them and see them pass**

Run the same command. Expected: PASS. Then `GOOS=windows go build ./internal/interactive/ && GOOS=darwin go build ./internal/interactive/`. Expected: no output.

- [ ] **Step 5: Commit**

```bash
git add internal/interactive
git commit -m "interactive: ids, limits, frames and the signed grant (rootfs plan 6)"
```

---

### Task 3: The record marker and reconcile's hook

**Files:**
- Create: `internal/provision/interactive.go`
- Modify: `internal/provision/provision.go` (the field beside `ActiveRun`; see preflight §1 row 3)
- Modify: `internal/provision/reconcile.go` (the field beside `RunSeen`, and the call beside `RunSeen`'s; see preflight §1 row 3)
- Test: `internal/provision/interactive_test.go`

**Amended 2026-10-30 (PF-14, PF-19).** `SetRecordInteractive` wraps `updateRecord` exactly as `SetRecordRun` does (see preflight §1 row 3), so record reads and writes go through the lifetime judge when the caller's context carries `provision.WithLifetimes`. It never writes the record by another path. Add a test, `TestSetRecordInteractiveIsJudged`, in the shape of `TestUpdateRecordRefusesAStaleRecordUnderAJudge` (`internal/provision/lifetime_judge_test.go:323`): under `WithLifetimes(ctx, NewLifetimeJudge())`, with a host incarnation slot that no longer vouches for the record, `SetRecordInteractive(..., InteractiveAdmit(...))` returns the same error that test expects, and the record's bytes are unchanged. The census goes through the 2026-10-26 recipe (Global Constraints), not a proposal for Paul.

**Interfaces:**
- Consumes: `updateRecord` (the transition helper `SetRecordRun` wraps, `internal/provision/run.go:80-83`); `ErrRunMoving`, `ErrRunImport` (`run.go:52-62`).
- Produces:
```go
type InteractiveState struct {
    ID       string    `json:"id"`
    By       string    `json:"by,omitempty"`
    Console  string    `json:"console"`   // the admitting console process's boot id
    PickupBy time.Time `json:"pickup_by"`
}
// Record gains, beside ActiveRun:
Interactive *InteractiveState `json:"interactive,omitempty"`

type InteractiveAdmission struct {
    ID, By, Console string
    PickupBy        time.Time
    // Live reports whether an existing marker is a session this console still holds.
    // nil means every existing marker is live.
    Live func(InteractiveState) bool
}
var (ErrInteractiveOpen = errors.New("provision: an interactive session is open on the instance")
     ErrInteractiveConflict = errors.New("provision: interactive session state conflict"))
type InteractiveOpenError struct{ State InteractiveState } // Is(ErrInteractiveOpen)
func SetRecordInteractive(ctx context.Context, s release.Store, acct, app, host string, mut func(*Record) error) (*Record, error)
func InteractiveAdmit(p InteractiveAdmission) func(*Record) error // order: malformed -> ErrInteractiveConflict; Move != nil -> ErrRunMoving; live marker -> *InteractiveOpenError; ImportUncommitted -> ErrRunImport; else set (replacing a dead marker)
func InteractiveClear(id string) func(*Record) error // ErrInteractiveConflict unless the marker names id
// ReconcileConfig gains:
InteractiveSeen func(rec Record) // called like RunSeen when rec.Interactive != nil
```
Sessions do not refuse moves, and the move transitions are not touched. A move in flight refuses a new session, and a move freeze interrupts an open one on the box (Task 9).

- [ ] **Step 1: Write the failing tests**

```go
func TestInteractiveAdmitAndClear(t *testing.T) // admit -> record JSON has "interactive":{"id":"tty_a",...}; Clear("tty_b") -> ErrInteractiveConflict; Clear("tty_a") -> field absent
func TestInteractiveAdmitRefusesALiveMarkerAndReplacesADeadOne(t *testing.T) // Live returns true -> *InteractiveOpenError naming By; Live returns false -> replaced, new ID stored
func TestInteractiveAdmitRefusesMovesAndImports(t *testing.T) // rec.Move set -> errors.Is(ErrRunMoving); uncommitted import -> ErrRunImport
func TestInteractiveDoesNotBlockAnOpenRunOrAMove(t *testing.T) // ActiveRun queued -> admit succeeds; marker present -> SetRecordMove succeeds
func TestOrdinaryWritersCarryInteractive(t *testing.T) // TestOrdinaryWritersCarryActiveRun's shape (run_test.go:188): SetRecordRegion and UpdateRecord leave m["interactive"] byte-identical
func TestReconcileCallsInteractiveSeen(t *testing.T) // a pass over a record with a marker calls the hook once; a record without one does not
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/provision/ -run 'TestInteractive|TestOrdinaryWritersCarryInteractive|TestReconcileCallsInteractiveSeen' -count=1`
Expected: FAIL, undefined: InteractiveState.

- [ ] **Step 3: Implement the transitions and the hook as specified**

The hook call goes in the same loop as `RunSeen` (`reconcile.go:1177`), guarded by `cfg.InteractiveSeen != nil && rec.Interactive != nil`.

- [ ] **Step 4: Run them and see them pass, then the record's census**

Run the Step 2 command, then `go test ./internal/provision/ -run 'TestPlan14RootReadCensus|TestOrdinaryWriters|TestSetRecordInteractiveIsJudged' -count=1`. Expected: PASS. If the root-read census moved, follow the census overlay recipe (amended 2026-10-30, PF-14: `plan14-root-reads-rootfs-apps-6.tsv`, `make census-propose`, Astra approves on #280) before going on.

- [ ] **Step 5: Commit**

```bash
git add internal/provision
git commit -m "provision: the interactive session marker and reconcile's hook (rootfs plan 6)"
```

---

### Task 4: The per-app setting (`carlos apps set --interactive on|off`)

**Files:**
- Create: `internal/appconfig/interactive.go`; Modify: `internal/appconfig/appconfig.go` (the field beside `Swap`; see preflight §1 row 4)
- Create: `internal/console/apiinteractivesetting.go`; Modify: `internal/console/authcli.go` (register beside `/swap`; see preflight §1 row 4)
- Modify: `apps_swap.go` (usage, strings, flag, request), `apps_updates.go` (`appsSetRun`; see preflight §1 row 4)
- Modify: `internal/console/svcroutes_test.go` (`policyDoors`, `closedDoors`); `internal/console/testdata/claim-routes.txt`; `internal/console/claim_invariant_fixtures_test.go` (a door fixture beside the swap fixture; see preflight §1 row 4)
- Modify: `docs/superpowers/plans/2026-10-07-zero-downtime-deploys-6-copy.json` (the `zdd.apps-set.nothing` record takes RFS-6-C47's approved text) and `docs/superpowers/plans/2026-10-21-instance-policy-copy.json` (the `IP1-57` record, `:82`, takes it too; rev 2, Astra R1 P1-4)
- Test: `internal/appconfig/interactive_test.go`, `internal/console/apiinteractivesetting_test.go`, `apps_swap_test.go`, `apps_updates_test.go`

**Amended 2026-10-30 (PF-10, PF-21, PF-24, PF-12).**
- Do not start this task until RFS-6-C47 is `approved`. C47 is revised to keep `--egress-allow` and `--size`, which `apps set` gained with instance policy (#328/#329); the string table below has the draft.
- `appsSetRun` is now `appsSetRun(ctx, sess, acct, app, swap *swapPolicyReq, policy updatePolicyReq, change *policyChange)` (`apps_updates.go`). Append `interactive *bool` after `change`, and extend its nothing-given check: `swap == nil && policy == nil && change == nil && interactive == nil`. `runAppsSet`'s own check (`apps_swap.go`, before `resolveMode`) gets the same clause.
- Count `appsSetNothing` at the base commit before the edit (the copy-review scope trap). At c24e7a04 there is one definition (`apps_swap.go:41`) and three uses (`apps_swap.go:100`, `:169`, `apps_updates.go:94`). Two tests compare by the name (`apps_swap_test.go:54`, `apps_updates_test.go:247`), so they follow by name.
- **Every checked consumer of the text (rev 2, Astra R1 P1-4).** Three records are checked as applied to `apps_swap.go`, and all three change in Task 4's one commit, to RFS-6-C47's approved text, byte for byte:
  1. `RFS-6-C47` in `docs/superpowers/plans/2026-10-24-rootfs-apps-copy.md`, which joins `rootfsCopyBuilt` and is then checked by `TestRootfsBuiltCopyIsApplied`;
  2. `zdd.apps-set.nothing` in `docs/superpowers/plans/2026-10-07-zero-downtime-deploys-6-copy.json:53`, checked by `TestZeroDowntimeCopyIsApplied` (`approved_copy_zdd_test.go`);
  3. `IP1-57` in `docs/superpowers/plans/2026-10-21-instance-policy-copy.json:82`, checked by `TestInstancePolicyCopyIsApplied` (`approved_instance_policy_copy_test.go:42`).

  Check for a fourth before the edit, with `git grep -n 'nothing to set. Pass --swap' -- '*.json' '*.md' '*.go'`. At c24e7a04 the only other hits are notes and Luna briefs (`docs/superpowers/notes/copy-instance-policy-plan1.md`, `docs/superpowers/specs/LUNA-COPY-*-INSTANCE-POLICY.md`), which no test reads. They are history and are left as they are.
- `policyDoors` already holds `/{app}/policy`. Add `/{app}/interactive` beside it.
- The claim fixture uses the harness's `bab` path, as Step 4 writes it (PF-24). The behavioural tests in Step 1 use accounts `bah` and `baj` and the app `shop`.
- Rewrite the deck's file cells of RFS-6-C38 to C47 to the paths written (PF-12).

**Interfaces:**
- Consumes: `release.WithAppMutation`, `getForWriteAt`, `touchLogged` (`internal/appconfig/swap.go:58-115`); `apiAccountApp`, `allowWrite`, `readJSONStrictLimit`, `configStoreError`, `audit`, `bumpSerial` (as `handleAPISwapPut` uses them, `internal/console/apiswap.go:32-85`); `RoleOwner`.
- Produces:
```go
// appconfig.Manifest gains (default bundle only, additive to schema 1, omitempty):
Interactive bool `json:"interactive,omitempty"`
func GetInteractive(ctx context.Context, s release.Store, acct, app string) (bool, error) // no config.json -> false
func SetInteractive(ctx context.Context, s release.Store, acct, app string, on bool) (bool, error) // writes nothing when unchanged; off is the absent key
// console: PUT /api/cli/apps/{account}/{app}/interactive, cliRoute with svcrole.Set{}
// body {"interactive": true|false} (strict reader, 8 KiB); answer {"interactive": bool}
// turning it on needs acct.Role == RoleOwner (403 RFS-6-C38); any member may turn it off
// CLI: (s *apiSession) setInteractive(ctx, a apiAcct, app string, on bool) (bool, error)
// appsSetRun(ctx, sess, acct, app, swap *swapPolicyReq, policy updatePolicyReq, change *policyChange, interactive *bool) // amended 2026-10-30 (PF-21)
```

- [ ] **Step 1: Write the failing tests**

```go
// appconfig
func TestInteractiveDefaultsOffAndWritesNothing(t *testing.T) // GetInteractive on no config.json -> false; SetInteractive(false) -> no object created
func TestInteractiveOnKeepsTheRestOfTheBundle(t *testing.T) // vars, Swap and ExecDelivery survive; JSON has "interactive": true
func TestSettingInteractiveRestartsNothing(t *testing.T) // render a route's exec config before and after SetInteractive(true): bytes equal (renderExecConfig, syncexec.go:1421), so config sync writes nothing
// console
func TestInteractiveSettingNeedsAnOwnerToTurnOn(t *testing.T) // member -> 403 RFS-6-C38 and config unchanged; owner -> 200 {"interactive":true}, audit row RFS-6-C40, serial bumped
func TestInteractiveSettingAnyMemberTurnsOff(t *testing.T)
func TestInteractiveSettingRefusesServiceCredentials(t *testing.T) // 403 closed-door sentence
func TestInteractiveSettingRefusesAMissingField(t *testing.T) // {} -> 400 RFS-6-C39
// CLI
func TestAppsSetInteractive(t *testing.T) // "on" and "off" build the request; "yes" -> RFS-6-C43; nothing given -> RFS-6-C47; output RFS-6-C44 / C45
func TestAppsSetInteractiveAloneIsSomethingToSet(t *testing.T) // amended 2026-10-30 (PF-21): appsSetRun(ctx, sess, acct, "shop", nil, nil, nil, &on) reaches the interactive door and not RFS-6-C47; all four nil -> exactly RFS-6-C47
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/appconfig/ -run 'TestInteractive|TestSettingInteractive' -count=1; go test ./internal/console/ -run TestInteractiveSetting -count=1; go test . -run TestAppsSetInteractive -count=1`
Expected: FAIL.

- [ ] **Step 3: Implement**

`SetInteractive` copies `claimRawSetSwapPolicy`'s CAS read-modify-write, inside `release.WithAppMutation(…, "appconfig.SetInteractive", …)`. The CLI flag is `--interactive`, a string `on|off`, given alongside `--swap`. Replace `appsSetNothing`'s text with RFS-6-C47's approved text (one definition, three uses, and the zero-downtime record: see the amendment above). Count the occurrences at the base commit before the edit.

- [ ] **Step 4: Census, then run everything**

- Add `"/{app}/interactive"` to `policyDoors`.
- Add `"PUT /api/cli/apps/{account}/{app}/interactive"` to `closedDoors`.
- Add `route PUT /api/cli/apps/{account}/{app}/interactive` to `claim-routes.txt`.
- Add a door fixture: `claimAPI(http.MethodPut, "/api/cli/apps/bab/shop/interactive", `{"interactive":true}`)`, the swap fixture's shape.

Run: the Step 2 commands, then `go test ./internal/console/ -run 'TestEveryCLIDoorNamesItsRoles|TestClaimConsoleRouteCensus|TestClaimConsoleMutationInvariant' -count=1` and `GOFLAGS=-buildvcs=false go test . -run 'TestAppsSet|TestZeroDowntimeCopyIsApplied|TestInstancePolicyCopyIsApplied|TestRootfsCopy|TestRootfsBuilt' -count=1`. Expected: PASS.

- [ ] **Step 5: Commit** (add RFS-6-C38 to C47 to the built list)

```bash
git add internal/appconfig internal/console apps_swap.go apps_swap_test.go apps_updates.go apps_updates_test.go approved_rootfs_copy_test.go docs/superpowers/plans/2026-10-24-rootfs-apps-copy.md docs/superpowers/plans/2026-10-07-zero-downtime-deploys-6-copy.json docs/superpowers/plans/2026-10-21-instance-policy-copy.json
git commit -m "interactive: the per-app setting and carlos apps set --interactive (rootfs plan 6)"
```

---

### Task 5: The tty role's names, the templates, `/dev/pts` hidden, the probe check

**Files:**
- Modify: `internal/instancectl/names.go:25-44` (role), `:71-99` (prefixes, sources)
- Create: `internal/host/units/carlos-instance-tty@.service`, `internal/host/units/carlos-instance-rootfs-tty@.service`
- Modify: the namespace block of every binary instance template and the binary probe (`carlos-instance@`, `-gen@`, `-seed@`, `-sidecar@`, `-cmd@`, `-probe`). Add after `TemporaryFileSystem=/dev/mqueue:ro` (`carlos-instance-cmd@.service:103`): `TemporaryFileSystem=/dev/pts:ro`, with a comment saying why. Plan 2's rootfs block already carries the line (deviation 2); it is not edited.
- Modify: `internal/instanceexec/probe.go` (`runChecks` calls Plan 2's `ptsPrivate(e)` as the `pts-private` line; `probeEnv.devPts` and `openPtmx` are Plan 2's)
- Modify: `internal/host/units_rootfs_test.go` (Plan 2's `rootfsTemplates` gains `carlos-instance-rootfs-tty@.service`; its per-unit table gains the tty lines; the `added` entry for `/dev/pts:ro` in `TestRootfsNamespaceRestatesTheBinaryBlock` is dropped, since the binary block now has it)
- Modify: `internal/layout/plan.go:208` (the role list)
- Test: `internal/host/units_isolation_test.go:231-317, 421-479`, `internal/host/host_test.go:45`, `internal/host/units_hardening_test.go:45,113`, `internal/instancectl/names_test.go`, `internal/instanceexec/probe_test.go`
- Every line number in this list is as of 2026-10-24: see preflight §1 row 5 for today's.

**Amended 2026-10-30 (PF-7, PF-8, PF-9, PF-27).**
- **Role (PF-27).** `ParseRole` now accepts five literals, `RoleWorker` among them. `RoleTTY` makes six. Worker rules stay as they are.
- **Names (PF-7).** `RootfsUnitName`, `IsRootfsUnit` and `ParseUnitName` know run, cmd and worker today. Each learns `RoleTTY` (`UnitPrefixRootfsTTY`), and `RootfsExeDir(root, key, RoleTTY)` is `<root>/<key>/rootfs/tty`. `TestRoleTTYNames` asserts each of them for the rootfs prefix too: `RootfsUnitName(RoleTTY, "bill-2.example.com") == "carlos-instance-rootfs-tty@bill\x2d2.example.com.service"`, and `ParseUnitName` of that answers `(RoleTTY, …)` with `IsRootfsUnit` true.
- **Rootfs tty template (PF-9).** Its `ExecStopPost=` is `/opt/carlos/carlos instance-exit --rootfs tty %I`, as the rootfs cmd template's is `instance-exit --rootfs cmd %I`. The swap table's rootfs row and `TestRootfsTTYTemplateEqualsRootfsCmdOutsideTheNamedLines` use that line. Task 7 teaches both programs `tty`.
- **The probe (PF-8).** `productionProbeEnv` (`internal/instanceexec/probe.go`, see preflight §1 row 5) sets neither `devPts` nor `openPtmx`. Only `productionRootfsProbeEnv` does (`probe_rootfs_linux.go`, with the `!linux` stub `probe_rootfs_other.go`). Without that wiring, the binary probe's new `pts-private` line always fails, and every box loses `NestedOK` at roll. So this task wires both into the binary probe's production env: a linux setter beside the rootfs one, and the existing `!linux` stub. Add a test, `TestBinaryProbeEnvWiresPts` (linux): `productionProbeEnv()` has a non-nil `devPts` and `openPtmx`, and `ptsPrivate` over it answers through them (a fixture with an empty directory and an `openPtmx` that fails reads ok). Task 15's checklist rolls dev first and watches `nested` readiness.
- Produces:
```go
const RoleTTY Role = "tty"          // ParseRole accepts it
const UnitPrefixTTY = "carlos-instance-tty@"
const UnitPrefixRootfsTTY = "carlos-instance-rootfs-tty@"
const (TTYExeApp = "tty-app"; TTYExeLive = "tty-live")
const TTYHello = "carlos-tty/1" // the one payload sent with the pty fd
func OneShot(r Role) bool       // RoleCmd or RoleTTY
// UnitName(RoleTTY, host) == "carlos-instance-tty@" + Escape(InstanceID(host)) + ".service"
// RootfsUnitName(RoleTTY, host) == "carlos-instance-rootfs-tty@" + Escape(InstanceID(host)) + ".service" (Plan 2's function learns the role)
// IsRootfsUnit and ParseUnitName learn UnitPrefixRootfsTTY ((RoleTTY, esc)); RootfsExeDir(root, key, RoleTTY) is <root>/<key>/rootfs/tty
```
The tty template is `carlos-instance-cmd@.service` with exactly these swaps, and `TestTTYTemplateEqualsCmdOutsideTheNamedLines` holds them:

| cmd line | tty line |
|---|---|
| `Description=carlos exec-backed instance %I (cmd)` | `Description=carlos exec-backed instance %I (tty)` |
| `ExecStart=/opt/carlos/carlos instance-exec cmd %I` | `ExecStart=/opt/carlos/carlos instance-exec tty %I` |
| `ExecStopPost=/opt/carlos/carlos instance-exit cmd %I` | `ExecStopPost=/opt/carlos/carlos instance-exit tty %I` |
| `StandardOutput=file:/run/carlos/logs/%I.cmd.sock` | `StandardInput=file:/run/carlos/logs/%I.tty.sock` then `StandardOutput=journal` |
| `StandardError=file:/run/carlos/logs/%I.cmd-err.sock` | `StandardError=journal` |
| `BindReadOnlyPaths=/run/carlos-control/exe/%I/cmd-app:/opt/carlos/app /run/carlos-control/exe/%I/cmd-live:/opt/carlos/live` | the same with `tty-app` and `tty-live` |

PID 1 connects `StandardInput=file:` to the agent's socket as root, outside the namespace, on the nosymfollow logs mount, as for the cmd streams. The journal lines carry only the trampoline's own diagnostics, because the tenant's stdio is the pty. The rootfs tty template is Plan 2's `carlos-instance-rootfs-cmd@.service` with the same `Description=`, `ExecStart=` (`instance-exec --rootfs tty %I`), `ExecStopPost=` (`instance-exit --rootfs tty %I`, amended 2026-10-30, PF-9) and stdio swaps, and with every `rootfs/cmd/` path under `/run/carlos-control/exe/%I/` (its `RootImage=` and its two `BindReadOnlyPaths=` sources) as `rootfs/tty/`. It binds no `tty-app`/`tty-live` (the image is the app), and its namespace block is Plan 2's rootfs block, byte for byte.

- [ ] **Step 1: Write the failing tests**

```go
func TestTTYTemplateEqualsCmdOutsideTheNamedLines(t *testing.T) // TestCmdTemplateEqualsSeedOutsideTheNamedLines's method (units_isolation_test.go:421) with the table above
func TestRootfsTTYTemplateEqualsRootfsCmdOutsideTheNamedLines(t *testing.T) // the swaps above, and rootfs/cmd/ -> rootfs/tty/; Plan 2's TestRootfsTemplatesShareOneNamespace and TestRootfsTemplatesBindOnlyTheInstancesOwnAndRoots then cover it through rootfsTemplates
// TestInstanceTemplatesShareOneNamespace: add both tty templates to its list (:242), and "TemporaryFileSystem=/dev/pts:ro" to its wants (:247)
// TestInstanceTemplatesShareOneNamespace's per-unit wants: "carlos-instance-tty@.service": {"Type=oneshot","RemainAfterExit=yes","TimeoutStartSec=6h5m",
//   "ExecStart=/opt/carlos/carlos instance-exec tty %I","StandardInput=file:/run/carlos/logs/%I.tty.sock","Slice=carlos-instances-%i.slice",
//   "KillMode=mixed","TimeoutStopSec=20","WorkingDirectory=/data/instances/%I","User=carlos"}; no SuccessExitStatus=
func TestRoleTTYNames(t *testing.T) // ParseRole("tty"); UnitName(RoleTTY,"bill-2.example.com") == `carlos-instance-tty@bill\x2d2.example.com.service`; ParseUnitName round trip; OneShot
func TestProbePtsPrivate(t *testing.T) // fixture: devPts empty and ptmx open fails -> "pts-private" ok; devPts lists "0" -> fail; ptmx opens -> fail (and Ready false)
```
Also add both tty templates to the embedded-unit list in `host_test.go:45` and to the hardening lists (`units_hardening_test.go:45`, `:113` with `{"%I", "tty-"}`), and add `RoleTTY` to `layout/plan.go:208`'s platform-name list.

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/host/ -run 'TestTTYTemplate|TestRootfsTTYTemplate|TestInstanceTemplatesShareOneNamespace|TestEmbeddedUnits|TestUnitsHardening' -count=1; go test ./internal/instancectl/ -run TestRoleTTYNames -count=1; go test ./internal/instanceexec/ -run 'TestProbePtsPrivate|TestBinaryProbeEnvWiresPts' -count=1`
Expected: FAIL.

- [ ] **Step 3: Write the names, the two templates, the block line and the probe check**

The binary probe's check is `detail, ok := ptsPrivate(e); pass("pts-private", detail, ok)`: Plan 2 wrote `ptsPrivate` and the production `devPts`/`openPtmx` wiring (and the `!linux` stub) for the rootfs probe, so this task adds one call, not a second implementation. (Amended 2026-10-30, PF-8: Plan 2's wiring covers only the rootfs probe's env. This task also sets the two fields in the binary probe's production env, as above.)

- [ ] **Step 4: Run them and see them pass**

Run the Step 2 commands. Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/instancectl/names.go internal/instancectl/names_test.go internal/host/units internal/host/*_test.go internal/instanceexec/probe*.go internal/layout/plan.go
git commit -m "units: the tty templates; /dev/pts hidden in every instance namespace (rootfs plan 6)"
```

---

### Task 6: The control service's `/tty` routes

**Files:**
- Modify: `internal/instancectl/cmd.go:41-180` (`handleCmd`, `handleCmdStatus`, `cleanCmdExe` take the role)
- Modify: `internal/instancectl/stagedexe.go:132-150` (`ensureCmdExeAt`, `removeCmdExe` take the role's sources)
- Modify: `internal/instancectl/server.go:323-331` (routes), `:661`, `:695`, `:702` (role sets and the one-shot exe clean), `:726` (sweep patterns), `:788` (sweep exe clean)
- Modify: `internal/instancectl/client.go:197-232`
- Modify: `internal/instancectl/rootfs.go` (`startRootfsCmd`, `rootfsUnitOf`, `stopRootfs`, `resolveRootfsLaunch` take the role; see preflight §1 row 6)
- Test: `internal/instancectl/cmd_test.go`, `server_test.go`, `rootfs_test.go`
- Every line number above is as of 2026-10-24: see preflight §1 row 6 for today's.

**Amended 2026-10-30 (PF-6, PF-7, PF-14, PF-27).**
- **Five client verbs (PF-6).** `instancectl.Client` gains a fifth, so the activator's optional `TTYControl` (Task 8) is met by the real client:
  ```go
  func (c *Client) TTYStatusRootfs(ctx context.Context, host, invocation string) (CmdStatus, error) // GET /tty/{host}?runtime=rootfs, as CmdStatusRootfs is for /cmd
  ```
  Test `TestTTYStatusRootfsPollsTheRootfsTTYUnit`: the status long-poll reads `carlos-instance-rootfs-tty@…` and never `carlos-instance-tty@` or either cmd unit.
- **Role-aware throughout (PF-7).**
  - `handleCmdStatus`, which refuses every role but cmd today, takes the role from its route.
  - `cmdLocks` is keyed by (role, host), so a session's start never waits behind a run's lock on the same host.
  - The rootfs branch's `startRootfsCmd` takes the role (unit, preflight role, exe dir), and its JIT drop-in, reload and effective-property check stay shared (R11). It keeps its name.
  - `rootfsUnitOf` and `stopRootfs` learn `RoleTTY`. `stopRootfs`'s cmd-only cleanup becomes `OneShot(role)`.
  - **The cleanup keeps its owner's name (rev 2, Astra R1 P1-3).** Root's file removals are pinned by function name, so no owner is renamed or added. `cleanCmdExe` keeps its name and gains the role: `func (s *Server) cleanCmdExe(ctx context.Context, role Role, host string, rootfs bool) error`. It serves both one-shot roles: the role's unit, its lock (keyed by role and host), the role's rootfs files behind `removeRootfsUnitFiles`, and the role's binary sources through `removeCmdExe(role, iid)`. `removeCmdExe` and the instancectl `startRootfsCmd` keep their names too. Every caller passes `RoleCmd` or `RoleTTY`; no forwarding wrapper is added. The pinned lists stay byte for byte as they are:
    - `rootfsRemovalOwners` (with `cleanCmdExe`, `startRootfsCmd`, `stopRootfs`) and `rawRemovalOwners` (with `removeCmdExe`) in `internal/instancectl/rootfs_removal_guard_test.go`;
    - `removalAllowPins` and its ceiling in `internal/activator/rootfs_invariants_test.go`, which may never gain an entry.
    
    Task 6's checks run all four guards: `TestRootfsFilesAreRemovedOnlyBehindTheProof` and `TestRootfsRemovalGuardFixtures` (instancectl), `TestRootfsRemovalOwnersUnchanged` and `TestRootfsInvariantTablesOnlyGrow` (activator).
  - `resolveRootfsLaunch` gives `RoleTTY` the `RoleCmd` rule (a declared process other than `web`, or an argv), in place of today's "role tty has no rootfs unit".
  - Test `TestRootfsTTYDeclaredProcessKeepsItsEnvAndDir` (rev 2, P1-2): a staged manifest whose `console` process and `web` have different `env` and `working_dir`, and the same command. `POST /tty` with `process=console` writes a root launch with the console's env and working directory. The argv body with that same command gets web's.
  - Tests: `TestTTYAndCmdLocksAreSeparate` (a cmd start held mid-flight does not block `POST /tty` for the same host; two `POST /tty` for one host serialize); `TestRootfsTTYStopNamesTheTTYUnit` (`POST /stop?role=tty&runtime=rootfs` stops `carlos-instance-rootfs-tty@…`, removes `rootfs/tty/`, and leaves `rootfs/cmd/` alone).
- **Role sets (PF-27).** `/stop` and `/reset` take `RoleTTY` beside `RoleWorker`. Worker rules are not touched.
- **Census (PF-14).** The control service is root code. Re-pin through the 2026-10-26 recipe on the branch's one overlay (Global Constraints). Astra approves on #280. Do not wait for Paul.

**Interfaces:**
- Consumes: Task 5's names; Plan 2's rootfs branch in `handleCmd` (`cmd.go:38`): the `runtime=rootfs` request with `image`, `version`, `digest` and `process` or the argv body (D3), `validateStagedImage`, `resolveRootfsLaunch`, `ensureRootfsExe`, `removeRootfsExe`.
- Produces:
```go
// routes, both under claimAwareLegacy:
//   POST /tty           -> s.handleOneShot(RoleTTY)       (POST /cmd -> s.handleOneShot(RoleCmd))
//   GET  /tty/{host}    -> s.handleOneShotStatus(RoleTTY)
func (c *Client) TTY(ctx context.Context, host string, memoryMax int64) (string, error)
func (c *Client) TTYExe(ctx context.Context, host string, memoryMax int64, x StagedExe) (string, error)
func (c *Client) TTYStatus(ctx context.Context, host, invocation string) (CmdStatus, error)
func (c *Client) TTYRootfs(ctx context.Context, host string, memoryMax int64, img StagedImage) (string, error) // POST /tty with Plan 2's rootfs fields (D3)
```
Behaviour is `/cmd`'s exactly, with the role's unit and the role's exe sources; for a rootfs request, the role's rootfs unit (`RootfsUnitName(RoleTTY, host)`) and `RootfsExeDir(..., RoleTTY)`, validated and resolved exactly as Plan 2's `/cmd` rootfs branch does. The tier is set only on a cold slice (`cmd.go:84-89`), so a session is inside the instance's slice and tier (C5, C9). `/stop` and `/reset` accept `RoleTTY`, and `/sweep` lists both tty prefixes and removes `tty-app`/`tty-live`.

- [ ] **Step 1: Write the failing tests**

```go
func TestTTYStartsTheTTYUnitInTheInstanceSlice(t *testing.T) // calls contain "set-property --runtime carlos-instances-h.example.com.slice" (cold) and "start --no-block carlos-instance-tty@h.example.com.service"; never "carlos-instance-cmd@"
func TestTTYLeavesAPopulatedSliceAlone(t *testing.T)
func TestTTYAndCmdRunSideBySide(t *testing.T) // cmd unit active -> POST /tty still starts; tty active -> POST /tty 409
func TestTTYExeUsesItsOwnSources(t *testing.T) // StagedExe lands under exe/<iid>/tty-app and tty-live; cmd-app untouched
func TestRootfsRowStartsTheRootfsTTYUnit(t *testing.T) // runtime=rootfs&image=&version=&digest=&process=console -> "start --no-block carlos-instance-rootfs-tty@…"; launch.json under rootfs/tty/ names the manifest's console argv; an argv body instead -> Process "cmd"; process=web -> 403
func TestTTYStatusLongPoll(t *testing.T) // running / done / gone, as the cmd tests
func TestTTYRefusedWithClaimControlArmed(t *testing.T) // ClaimStop set -> 503 for POST /tty and GET /tty/{host}
func TestSweepCoversTTYUnits(t *testing.T) // list-units pattern includes "carlos-instance-tty@*.service" and the rootfs one; tty exe removed
func TestRootfsTTYStartFollowsTheReleasesJIT(t *testing.T) // R11: a staged manifest with jit: the rootfs tty start carries Plan 2's JIT drop-in and passes Plan 2's effective-property check; without jit, neither; the same assertion Plan 2 makes for /cmd, so the two cannot drift
func TestRootfsTTYNonJITSessionAfterAJITOneReloads(t *testing.T) // Astra R2 finding 1, on Plan 2's loadedJIT model: a jit session's tty start, its end (POST /stop role=tty runtime=rootfs removes the drop-in, no reload), then a non-jit session on the same unit name: "daemon-reload" precedes its "start", and the start answers 200 with MemoryDenyWriteExecute=yes; Plan 2's TestRootfsNonJITStartAfterJITCleanupReloads with role "tty"
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/instancectl/ -run 'TestTTY|TestRootfsRowStartsTheRootfsTTYUnit|TestRootfsTTYStopNamesTheTTYUnit|TestSweepCoversTTYUnits|TestRootfsTTYStartFollowsTheReleasesJIT|TestRootfsTTYNonJITSessionAfterAJITOneReloads' -count=1`
Expected: FAIL.

- [ ] **Step 3: Parametrize the handlers by role, register the routes, add the client methods**

Replace every `== RoleCmd` that means "a one-shot" with `OneShot(role)`.

- [ ] **Step 4: Run the package's tests and the root-read census**

Run: `go test ./internal/instancectl/ -run 'TTY|Cmd|Sweep|Stop|Reset|Names|TestRootfsFilesAreRemovedOnlyBehindTheProof|TestRootfsRemovalGuardFixtures' -count=1`, `TMPDIR=/tmp/k go test ./internal/activator/ -run 'TestRootfsRemovalOwnersUnchanged|TestRootfsInvariantTablesOnlyGrow' -count=1`, then `go test ./internal/provision/ -run TestPlan14RootReadCensus -count=1`. Expected: PASS. The control service is root code, so if the census moves, re-pin it with the overlay recipe (amended 2026-10-30, PF-14: `make census-card`, CLAIMS, `make census-propose`; Astra approves on #280; Paul is not asked).

- [ ] **Step 5: Commit**

```bash
git add internal/instancectl
git commit -m "instance-control: POST /tty and GET /tty/{host} (rootfs plan 6)"
```

---

### Task 7: The trampoline's tty role

**Files:**
- Create: `internal/instanceexec/tty_linux.go`, `internal/instanceexec/tty_other.go`
- Modify: `internal/instanceexec/exec.go:41-67` (usage and dispatch: `tty` reads `launch.tty.json` and launches through `ttyLaunch`)
- Modify: `internal/instanceexec/init_linux.go:64-105` (`runInitChecked` takes the tenant's stdio and whether to give it a controlling terminal)
- Modify: `internal/instanceexec/exit.go` (`parseExitArgs` and its role refusals learn `tty`; see preflight §1 row 7)
- Test: `internal/instanceexec/tty_linux_test.go`, `internal/instanceexec/exit_test.go`
- Every line number above is as of 2026-10-24: see preflight §1 row 7 for today's.

**Amended 2026-10-30 (PF-9).** Both programs learn `tty`. `instance-exec`'s `parseExecArgs`, `launchTarget` and `recordTarget` accept `tty` and `--rootfs tty` (`launch.tty.json`). `instance-exit`, which every tty unit's `ExecStopPost=` runs, accepts `tty %I` and `--rootfs tty %I` exactly as it accepts `cmd`. Test `TestExitAcceptsTheTTYRole`: `parseExitArgs([]string{"tty", "x"})` and `([]string{"--rootfs", "tty", "x"})` parse to role tty, and an unknown role is still refused with today's usage text. The usage strings are internal-subcommand diagnostics, not copy.

**Interfaces:**
- Consumes: `instancectl.RoleTTY`, `instancectl.TTYHello`; `execLaunch`'s validation (`exec.go:80-122`) and Plan 2's `execRootfsLaunch`, unchanged for the tty role: `--rootfs tty %I` runs `execRootfsLaunch(dataDir(), instancectl.RootfsLaunchPath, RoleTTY, inst, ttyLaunch)`, and `launchTarget` learns `RoleTTY` (`launch.tty.json`).
- Produces:
```go
// linux:
func receivePTY(sock *os.File, wait time.Duration) (*os.File, error) // one recvmsg; payload == TTYHello and exactly one SCM_RIGHTS fd, else errNoTerminal; the fd must be a char device with major 136..143 (Unix98 pty slave) answering TCGETS, else errNotAPTY
func ttyLaunch(argv0 string, argv, env []string) error // receivePTY(os.Stdin, 10*time.Second), close fd 0, then runTTYInit
func runTTYInit(argv0 string, argv, env []string, pty *os.File, scope func() error) error
// runTTYInit = runInitChecked with Files {pty,pty,pty} and SysProcAttr{Setsid: true, Setctty: true, Ctty: 0};
// it closes its own copy of pty after the fork, so the agent's master reads EIO once the tenant's side is gone.
// !linux: ttyLaunch returns errors.New("instance-exec: tty sessions need linux")
```
The tenant is a session leader with the pty as its controlling terminal. The trampoline is in another session, so Ctrl-C (0x03) reaches only the tenant's foreground process group through the line discipline. The tenant's process group is orphaned (its parent, the trampoline, is in another session), so the kernel discards a terminal-generated SIGTSTP for it and Ctrl-Z cannot freeze the session. Stop signals (SIGTERM from `KillMode=mixed`) are forwarded as today (`init_linux.go:53`).

- [ ] **Step 1: Write the failing tests** (linux, using real ptys made by the test)

```go
func TestReceivePTYTakesExactlyOnePTY(t *testing.T) // socketpair; send TTYHello + slave fd -> returned fd is a tty
func TestReceivePTYRefusesAPlainFile(t *testing.T) // send a regular file's fd -> errNotAPTY
func TestReceivePTYRefusesNoFdAndWrongHello(t *testing.T) // no SCM_RIGHTS -> errNoTerminal; "hello" payload -> errNoTerminal; nothing within wait -> errNoTerminal
func TestTTYTenantOwnsTheTerminal(t *testing.T) // runTTYInit in a child process (re-exec the test binary): the tenant runs `sh -c 'tty -s && ps -o sid= -o tpgid= -p $$'`;
//   reading the master shows the tenant's sid equals its pid's session and tpgid equals its pgid; writing 0x03 to the master ends a tenant `sleep 30` with exit 130
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/instanceexec/ -run 'TestReceivePTY|TestTTYTenant|TestExitAcceptsTheTTYRole' -count=1`
Expected: FAIL.

- [ ] **Step 3: Implement**

Read with `unix.Recvmsg` into a 64-byte buffer and `unix.CmsgSpace(4)` of out-of-band data. Parse with `unix.ParseSocketControlMessage` and `unix.ParseUnixRights`. Get the major number with `unix.Major(uint64(st.Rdev))`.

- [ ] **Step 4: Run them and see them pass; cross-compile**

Run the Step 2 command, then `GOOS=darwin go build ./internal/instanceexec/ && GOOS=windows go build ./internal/instanceexec/`. Expected: PASS, then no output.

- [ ] **Step 5: Commit**

```bash
git add internal/instanceexec
git commit -m "instance-exec: the tty role takes its terminal over stdin (rootfs plan 6)"
```

---

### Task 7a: `carlos run` on rootfs rows (amended 2026-10-30; PF-1, PF-2, PF-32, Call A1)

This task brings back the run half of Plan 3 Task 12, which Paul cut on 2026-10-26: commits 56cc06aa and 6c6f8607, reverted at bba9a52d. It leaves out `--version` and fixes two P1s from that task's Astra round 1. Read for the shape: `git show 6c6f8607 56cc06aa`; the review, `task-12-r1-astra.md`; and the implementer's report, `task-12-report.md` (both in Plan 3's SDD directory, `.superpowers/sdd/2026-10-24-rootfs-apps-3-lifecycle/` on the `rootfs-apps-3` worktree).

- **P1 #1, a rootfs command outlives the lease (C7).** The command is killed at the loss, through a root-side one-shot kill (Call A1, in the amendment). It is stopped at `residentLeaseShort` whatever the entry's state, and a start in flight is killed again when it returns.
- **P1 #4, the run directory is deleted before the termination proof (INV-2).** The directory becomes the activator's to remove, through `CmdSpec.AfterSettled`, once the unit is proven gone. That includes a start that may have begun.
- Take nothing of `--version`: no `CmdSpec.Build`, `ErrCmdVersion`, `cmdBuildIdentity`, `cmdHold.build`, `runs.Meta.Version`, `runs.Request.Version`, `RefusedVersion`, `runVersionChecked`, `MetaDigest` change, `--version` flag or `runCopySuperseded`. P1 #2, P1 #3 and P2 #5 were about it, and go with it.

This task depends on Task 5 (`instancectl.OneShot`) and Task 6 (`stopRootfs` and the one-shot cleanup by role). Tasks 8, 10, 15 and 16 build on it.

**Files:**
- Modify: `internal/activator/cmdunit.go` (`StartCmd` takes the rootfs arm before every binary step; `CmdSpec.AfterSettled`; see preflight §1 row 8)
- Modify: `internal/activator/backend_rootfs.go` (`startRootfsCmd` takes a `rootfsCmdLaunch`; `StartRelease` passes its process; see preflight §1 row 8)
- Modify: `internal/activator/cmd.go` (`RunCmd`: the lease headroom for a rootfs row and `AfterSettled` on every path; `cmdHold` gains `afterSettled`; `stopOneShotsAtLeaseLocked`; see preflight §1 row 9)
- Modify: `internal/activator/rootfs_service.go` (`residentLeaseShort`, `residentLeaseLost`, `residentLeaseLostLocked`, `rootfsTick`'s fallback; see preflight §1 row 9), `internal/activator/activator.go` (`installProcLocked` watches every rootfs entry, rev 2)
- Modify: `internal/activator/backend_rootfs.go` (`startRootfsRun`, `KillOneShot`; rev 2: here, not `unitproc.go`, so the INV-1 guard reads them), `internal/activator/backend_unit.go` (`SplitBackend.KillOneShot`), `internal/activator/rootfs_invariants_test.go` (`rootfsSeamInterfaces` gains `oneShotKiller`)
- Modify: `internal/instancectl/server.go` (`parseRequest`'s kill rule), `internal/instancectl/rootfs.go` (`stopRootfs` with `kill` for a one-shot role), `internal/instancectl/client.go` (`StopRootfs` types an unproven one-shot kill as `ErrGenUnproven`)
- Modify: `internal/console/apiruns.go` (`runClassRefusal`'s always-on arm; see preflight §1 row 10)
- Modify: `internal/host/runexec.go` (`execute` hands the run directory to `AfterSettled`; `cleanUp`; see preflight §1 row 16)
- Modify: `docs/site/cli.md` (`### carlos run`: RFS-3-C27 as its own paragraph after "A hibernating instance is woken first…"), `approved_rootfs_copy_test.go` (`rootfsCopyBuilt` gains RFS-3-C27), `plan3_groups_test.go` (RFS-3-C27 moves from `plan3CopyRuns` to `plan3CopyA`), `docs/superpowers/plans/2026-10-24-rootfs-apps-copy.md` (RFS-3-C27's file cell gains the note "built by Plan 6 Task 7a")
- Create: `internal/activator/rootfs_cmd_test.go`, `internal/activator/rootfs_cmd_lease_test.go`, `internal/console/apiruns_rootfs_test.go`
- Test: `internal/activator/rootfs_invariants_test.go` (INV-1, INV-4 and INV-5 run rows), `internal/activator/rootfs_test.go` (`TestRootfsRowsNeverTakeABinaryLaunch`'s cmd row), `internal/activator/cmd_test.go`, `internal/instancectl/rootfs_test.go`, `internal/host/runexec_linux_test.go`

**Interfaces:**
- Consumes (Plan 3, on main): `startRootfsCmd` and `stagedImageOf` (`internal/activator/backend_rootfs.go`), `rootfsCmdVars` (`rootfsenv.go:20`), `rootfsLaunchEnv`, `rootfsGates`, `refuseRootfs` and `errRootfsRefused` (`rootfs.go`), `errPartialStagedIdentity` (`identity.go:99`), `rootfsCtlHarness` (`rootfs_ctl_harness_test.go:70`), `watchOf` (`rootfsrelease.go:50`), `workerProofBound`, `workerHeadroom`'s shape (`rootfsworkers.go:115-150`), `residentDrainBudget`, `killResidentGens`, `stopRootfsWorkersAtLoss`, `genKiller` (`opset.go:168`); `killGen` (`internal/instancectl/gen.go:459`). From Task 5: `instancectl.OneShot`. From Task 6: the role-aware `stopRootfs` and `cleanCmdExe` (its name kept, rev 2).
- Produces:
```go
// internal/activator
type rootfsCmdLaunch struct {
    Process string   // a declared process: release.ProcessRelease (Group R), release.ProcessConsole (Task 8); "" for an argv
    Argv    []string // an operator's command: carlos run (here), run -it (Task 8); nil for a process. Exactly one of the two is set.
}
func (b *ExecBackend) startRootfsCmd(ctx context.Context, rt registry.Route, id release.StagedIdentity, l rootfsCmdLaunch, env map[string]string, stdout, stderr io.Writer) (CmdUnit, error)
//   the launch file (schema 2, never an argv) names l.Process, or "cmd" for an argv;
//   root gets stagedImageOf(id, l.Process, l.Argv) through CmdRootfs at b.tier(rt).MemoryMax (PF-32: there is no rootfsTier).
//   StartRelease passes rootfsCmdLaunch{Process: release.ProcessRelease}: its requests and launch file are byte-identical to today's.

// CmdSpec gains (callers set it):
AfterSettled func()
//   Called exactly once, never with a.mu held, when no unit of this run can be running:
//   before RunCmd returns on every path that starts no unit (each refusal, an abandon, a start that returned no unit),
//   otherwise from the settle that first proves the unit gone (its own Stop, settleCmds, interruptCmdsLocked's stop (gone since #2090),
//   the sweep's retry, the lease-loss stop). Never called while the proof is missing: an agent that exits first
//   leaves the directory to the next agent's boot pass, which runs after the startup sweep.

type oneShotKiller interface {
    KillOneShot(ctx context.Context, rt registry.Route, role instancectl.Role) error
}
// ExecBackend.KillOneShot: a rootfs row only: StopRootfs(ctx, rt.Host, role, 0, "", true), then
//   waitRoleCgroupEmpty(ctx, rt, role); a binary row returns errOneShotKillBinary (binary rows hold no resident lease).
// SplitBackend.KillOneShot forwards by pick(rt), as KillGen does.
var errOneShotKillBinary = errors.New("activator: a binary row's command has no lease kill")
func oneShotStartLead() time.Duration // instancectl.DeadlineControl + workerProofBound: the worker rule (workerStartLead)
var errOneShotNoHeadroom = errors.New("activator: the instance's lease is too close to its safety deadline to start a command")
func (a *Service) oneShotHeadroom(rep Rep) error // workerHeadroom with oneShotStartLead; nil without a lease signal
func (a *Service) stopOneShotsAtLeaseLocked(e *actEntry, rt registry.Route, kill bool) []func()
func oneShotHoldsLocked(e *actEntry) bool // len(cmdHoldsLocked(e)) > 0 here; Task 9: either role
func (a *Service) residentLeaseLostLocked(e *actEntry, err error) (gens []uint64, oneShots []func()) // rev 2: gens nil for a hibernating entry
func (b *ExecBackend) startRootfsRun(ctx context.Context, rt registry.Route, spec CmdSpec) (CmdUnit, error) // backend_rootfs.go (rev 2)
//   one func per hold of e that may be running (cmdHoldsLocked here; Task 9 widens it to both roles), run off a.mu:
//   kill false (residentLeaseShort): h.stop(ctx, StopLeaseLost) bounded by cmdStopBound;
//   kill true (residentLeaseLostLocked, and the tick's fallback): KillOneShot(rt, role) at once, again once h.started closes with a unit,
//   then h.stop(ctx, StopLeaseLost) to settle streams and record the reason. A failed kill or settle is logged;
//   the entry's stop path still keeps the lease's release until the hold is proven (settleCmds).

// internal/instancectl
// parseRequest: kill=1 is accepted for a generation stop (today) and for a runtime=rootfs stop of a role with OneShot(role);
//   anything else is still "kill=1 belongs to a generation stop only" (a 400 diagnostic, not copy).
// stopRootfs: with req.kill on a one-shot role, killGen(ctx, host, unit) (SIGKILL, stop, cgroup proven empty),
//   then the role's exe cleanup; an unproven kill answers statusGenUnproven with the files kept.
// Client.StopRootfs types statusGenUnproven as ErrGenUnproven when kill is set, as for a generation or a worker.

// internal/console
// runClassRefusal's always-on arm: case !rec.HibernateOrDefault() && rec.Runtime != provision.RuntimeRootfsV1
//   (the fleet arm is unchanged: a rootfs record on a fleet is still refused, until Task 16).
```

Rules:
- **`StartCmd` on a rootfs row.** The layout check (`ErrCmdNotNested`) and `checkCmdRunDir` stay first and shared. A rootfs row then leaves the binary path before `nestedGate`, into `func (b *ExecBackend) startRootfsRun(ctx context.Context, rt registry.Route, spec CmdSpec) (CmdUnit, error)`. That function lives in `backend_rootfs.go`, as does `KillOneShot`, so the INV-1 verb guard (`TestRootfsFilesNameNoBinaryVerb`, which reads `rootfs*.go` and `backend_rootfs.go` whole) reads every rootfs arm of this task (rev 2). `StartCmd` in `cmdunit.go` only dispatches to it. `oneShotKiller` joins `rootfsSeamInterfaces`, a detector list that may only grow, so the guard also reads `SplitBackend.KillOneShot`.
  - `spec.serving` is required. `RunCmd` sets it from the serving generation, whose rootfs `Gen` carries `Build`, `StagedPath` and `Digest`. Without one, the run is refused with `refuseRootfs(errNoCmdExe)`, and a partial one with `refuseRootfs(errPartialStagedIdentity)`. Nothing is laid out.
  - `spec.genEnv` is required (`errNoGenEnv`), and `replicaKeyGate` is asked as for a binary run.
  - Then `startRootfsCmd(ctx, rt, id, rootfsCmdLaunch{Argv: spec.Args}, b.rootfsCmdVars(rt, spec.genEnv, b.pathsFor(rt).dbPath, spec.RunID, spec.RunDir), spec.Stdout, spec.Stderr)`, where `id` is `spec.serving` as a `release.StagedIdentity`. The argv is `spec.Args` exactly as given, with no live-link prefix. The image's PATH finds its first word.
  - Root's `ErrStagedImage` and `ErrStartRefused` come back marked `refuseRootfs` with no unit. Any other error after the POST hands back the runtime-aware `cmdUnit` with the error.
  - A binary row's path, launch file and requests are byte-identical to today's (`TestBinaryStartCmdLaunchGolden`).
  - No egress step: #328 checks in root's rootfs start.
- **`RunCmd`.**
  - Right after its last check under `a.mu` (the one after `recordBuild`), and before `StartCmd`, a rootfs row's run asks `oneShotHeadroom(e.rep)` off `a.mu`. Less than `oneShotStartLead()` left refuses with `&CmdStoppedError{Reason: StopLeaseLost}` through `abandon`, and nothing starts.
  - The `releaseOps` refusal stays: a run and a release share the cmd unit.
  - `AfterSettled` is honoured on every path, as its comment says. Its once-guard lives on the hold. A refusal before the hold exists (`ErrCmdClaim`, `ErrCmdNotInstance`, `ErrCmdNotNested`, `*CmdWakeError`, `ErrCmdBusy`, the first `*CmdStoppedError`) calls it before returning.
- **Lease** (Call A1; rev 2, Astra R1 P1-1: every rootfs row, hibernating or resident).
  - **The watch covers every rootfs entry.** Today `installProcLocked` installs the lease watch only for `e.route.Resident()`, so a hibernating rootfs row's run or session would never reach the kill. It now installs it for `e.route.Rootfs()`. The watch's existing actions stay resident-only: `beginStopLocked` at short and at loss, the generation kills and the worker stops. A hibernating row's web keeps today's path (the sweep's `rep.Err` stop). The one-shot actions below apply to every rootfs entry. `residentWatchedLocked` (`rootfsworkers.go`) already answers for any entry, so it needs no change. A hibernating row's replica is the same `execLease` (`ActivatorLeased` covers every row with a runtime), so it carries the lease signal (`residentOwnership`).
  - `residentLeaseShort` calls `stopOneShotsAtLeaseLocked(e, e.route, false)` for an entry that is the host's, in any state (awake or stopping, resident or hibernating), and runs the funcs off `a.mu`. Today it returns early for an entry that is not awake. That early return now skips only the resident's `beginStopLocked`.
  - `residentLeaseLostLocked(e, err) (gens []uint64, oneShots []func())`. `gens` is today's list for a resident, and nil for a hibernating entry (its generations stay the sweep's) and for an entry that is no longer the host's. `oneShots` holds the kill funcs for every rootfs entry that is the host's, whatever its state. Both callers change:
    - `residentLeaseLost` runs the funcs in the same `WaitGroup` as `stopRootfsWorkersAtLoss` and `killResidentGens`. Those two still run only when `gens != nil`.
    - The tick's fallback (`rootfsTick`, `rootfs_service.go`, for a replica with no lease signal) widens its condition from `e.route.Resident()` to `e.route.Rootfs() && (e.route.Resident() || oneShotHoldsLocked(e))`. It latches `e.ownerKilled` as today, and runs each returned func with `go f()` off `a.mu`, beside today's `go a.killResidentGens` and `go a.stopRootfsWorkersAtLoss` for a resident.
  - **Refused up front when unwatched.** `RunCmd`'s last check under `a.mu` refuses a rootfs one-shot whose entry is not under the watch (`!residentWatchedLocked(e)`). This is the worker rule (`rootfsworkers.go`, the install refuses an unwatched resident worker). The refusal is `&CmdStoppedError{Reason: StopLeaseLost}`, and nothing starts. So no rootfs run or session can start where no lease path would reach it.
- **Console** (PF-2): the always-on arm passes a rootfs record, for runs here and for sessions through Task 10's `instanceClassRefusal`. A rootfs record placed on a fleet still gets the fleet sentence.
- **Box** (P1 #4):
  - `execute` sets `spec.AfterSettled` to remove the run's directory (`runs.RemoveRunDir`; an error is logged).
  - `cleanUp` takes `removeDir bool`. It is true only on paths that never called `RunCmd`, which are the incarnation refusal before launch. Every path after `RunCmd` leaves the directory to `AfterSettled`.
  - The boot pass's removal (`runs.go`, after the startup sweep has proven a previous agent's cmd units gone) is unchanged.
- **Copy:** RFS-3-C27 goes in `docs/site/cli.md` as approved: "For a rootfs app the command after -- runs inside the instance's image and is found on the image's PATH." RFS-3-C28 is not written (PF-13).
- **Census** (PF-14): the instancectl change is root code. Re-pin on the branch's overlay through the 2026-10-26 recipe, and Astra approves on #280.

- [ ] **Step 1: Write the failing tests**

```go
// internal/activator/rootfs_cmd_test.go (rootfsCtlHarness; TMPDIR=/tmp/k, the harness binds a unix socket)
func TestRootfsRunRunsArgsInTheImage(t *testing.T) // the POST /cmd carries runtime=rootfs, the serving image's path, version and digest,
//   memory_max == b.tier(rt).MemoryMax, and the body {"argv": spec.Args} exactly (no "/opt/carlos/live/" prefix); launch.cmd.json is
//   schema 2 with Process "cmd" and no Argv; its env has CARLOS_SOCKET == rt.Socket, CARLOS_DB == the row's dbPath, CARLOS_RUN_ID and
//   CARLOS_RUN_DIR, and no CARLOS_CONTROL_SOCKET or CARLOS_PURGE; no request names "carlos-instance-cmd@"
func TestRootfsRunNeedsTheServingImage(t *testing.T) // spec.serving nil: errors.Is(err, errRootfsRefused) and errNoCmdExe; a partial identity:
//   errPartialStagedIdentity; in both, no /cmd request, no launch file, no listener socket left
func TestRootfsRunRefusedByRootIsARefusal(t *testing.T) // the harness answers /cmd 503 then 403: errRootfsRefused, unit nil, both listeners closed
func TestRootfsRunPollsAndStopsTheRootfsUnit(t *testing.T) // linux/arm64 only (root starts rootfs images only there; skip elsewhere,
//   saying why), through Service.RunCmd on an awake resident: Poll answers CmdRunning then CmdDone; Stop sends "stop carlos-instance-rootfs-cmd@…"
//   and is unproven while that unit's cgroup is populated; a Bounce keeps the stop pending with lease and replica held until it empties
func TestStartReleaseIsUnchanged(t *testing.T) // StartRelease's /cmd query, body (none) and launch.cmd.json (Process "release") are
//   byte-identical to a golden captured from main before the refactor
// internal/activator/cmd_test.go
func TestRunCmdAfterSettledRunsOnceOnEveryPath(t *testing.T) // table, a counting AfterSettled on each:
//   ErrCmdClaim, ErrCmdBusy, a Prepare error, ctx cancelled before start -> called once, before RunCmd returns;
//   StartCmd returns (nil, err) -> once before return; StartCmd returns (unit, err) with a unit whose first StopAndSettle fails ->
//   0 at return, then 1 after retryCmdSettlesLocked's settle succeeds; a started run whose Stop fails -> 0 after Stop,
//   1 after the instance's stop (settleCmds) proves it; a started run whose Stop succeeds -> 1, and a second Stop leaves it at 1
// internal/activator/rootfs_cmd_lease_test.go (rootfs_resident_lease_test.go's rig: residentDrainBudget shortened, a fake backend
//   recording KillGen, worker stops and KillOneShot in order)
func TestResidentLeaseLossKillsAnAttachedRun(t *testing.T) // awake resident, run attached, web drain stalled: the loss asks
//   KillOneShot(rt, RoleCmd) at once, beside KillGen and the worker stops, before the entry's stop settles anything;
//   Interrupted() == (StopLeaseLost, the loss time); the lease is released only after the run's hold is proven
func TestResidentLeaseLossKillsTheRunOfAnAlreadyStoppingEntry(t *testing.T) // P1 #1's scenario: the entry is stopping (idle stop,
//   drain stalled) when the lease runs short and then is lost: residentLeaseShort stops the run anyway, and the loss kills it
func TestResidentLeaseLossKillsARunWhoseStartIsInFlight(t *testing.T) // StartCmd blocked: the loss asks KillOneShot once at once;
//   StartCmd then returns a unit: KillOneShot is asked again, the hold settles, AfterSettled runs once
func TestResidentLeaseShortStopsTheRunBeforeTheDrain(t *testing.T) // hanging renewal: the run's StopAndSettle starts at residentLeaseShort,
//   not after the stalled web drain, and is proven before the safety deadline
func TestRootfsRunRefusedWithoutLeaseHeadroom(t *testing.T) // SafeUntil now+oneShotStartLead()-1ms at the last check:
//   *CmdStoppedError{StopLeaseLost}; StartCmd never called; AfterSettled once
func TestBinaryRunsNeverAskTheLeaseKill(t *testing.T) // a binary always-on row's run: no KillOneShot asked on any path
// rev 2 (Astra R1 P1-1): a hibernating rootfs row (Hibernate true, Runtime rootfs-v1), woken by RunCmd:
func TestHibernatingRootfsLeaseLossKillsItsRun(t *testing.T) // the watch is installed at the wake's install (ownerDone non-nil);
//   at short the run's stop starts; at loss KillOneShot(rt, RoleCmd) is asked at once; no KillGen and no worker stop are asked
//   (its web stays the sweep's); an entry already stopping (idle stop, drain stalled) gets the same kill
func TestHibernatingRootfsTickFallbackKillsItsRun(t *testing.T) // a replica with no lease signal and Err() set: one tick asks
//   KillOneShot once (latched), off a.mu; a later tick asks nothing more
func TestRootfsRunRefusedWhenUnwatched(t *testing.T) // an awake rootfs entry whose replica has a lease signal but no watch running:
//   RunCmd answers *CmdStoppedError{StopLeaseLost}; StartCmd never called; AfterSettled once
func TestResidentLeaseWatchUnchangedForResidents(t *testing.T) // TestResidentLeaseHangStopsBeforeTheDeadline's and
//   TestResidentLeaseLossKillsAtOnce's expectations still hold (beginStopLocked, KillGen, worker stops) with no run attached
// internal/activator/rootfs_invariants_test.go and rootfs_test.go
//   INV-1 rootfsProofHandles: a "rootfs run cmdUnit (StartCmd)" row through productionBackend, no binary unit present;
//   INV-4 rootfsRefusals: "a rootfs run with no image (errNoCmdExe, marked)";
//   INV-5 rootfsLaunchRows: "run", the launch.cmd.json StartCmd writes under t.Setenv("PATH", "/agent/bin") (no agent PATH in it);
//   TestRootfsRowsNeverTakeABinaryLaunch's cmd row: the rootfs arm's errNoCmdExe and nothing asked of root, no longer errRootfsBinaryLaunch
// internal/instancectl/rootfs_test.go
func TestRootfsOneShotStopKills(t *testing.T) // POST /stop?host=h&role=cmd&runtime=rootfs&kill=1: systemctl gets
//   "kill --signal=SIGKILL carlos-instance-rootfs-cmd@h.service" then "stop carlos-instance-rootfs-cmd@h.service", the cgroup is waited empty,
//   rootfs/cmd/ is removed, 204; a cgroup that stays populated -> statusGenUnproven and rootfs/cmd/ kept; the same with role=tty once Task 5 names it
func TestKillStaysOffTheOtherStops(t *testing.T) // kill=1 refused (400) for role=worker runtime=rootfs, for role=cmd without runtime=rootfs,
//   for role=run with no gen; still accepted for role=run gen=3 (the generation kill, unchanged)
func TestStopRootfsTypesAnUnprovenOneShotKill(t *testing.T) // client: StopRootfs(ctx, h, RoleCmd, 0, "", true) against a statusGenUnproven answer (500) -> errors.Is(err, ErrGenUnproven)
// internal/console/apiruns_rootfs_test.go
func TestRunDoorAdmitsRootfsResident(t *testing.T) // rootfs record, Hibernate false, platform region "uk", account bah, app shop: 202;
//   an always-on binary record: 409 with today's "does not sleep" sentence
func TestRunDoorStillRefusesARootfsFleetInstance(t *testing.T) // rootfs record on "fleet/home": 409, today's fleet sentence (until Task 16)
// internal/host/runexec_linux_test.go (fakeLauncher honours AfterSettled: it calls it as the activator would)
func TestRunDirKeptUntilTheUnitIsProvenGone(t *testing.T) // a run with one staged input file; the handle's Stop fails and the fake holds
//   AfterSettled: after execute returns, result.json is written and the run dir and its input still exist; calling the held AfterSettled removes the dir
func TestRunDirKeptAfterAStartThatMayHaveBegun(t *testing.T) // RunCmd returns (nil, errors.New("start cmd unit: timeout")) without calling
//   AfterSettled: result Interrupted InterruptedStartFailed, the dir still exists; AfterSettled then removes it
func TestRunDirRemovedWhenNothingStarted(t *testing.T) // RunCmd answers ErrCmdClaim and calls AfterSettled before returning: the dir is gone
//   when execute returns; an incarnation refusal before RunCmd: the dir is gone (cleanUp removeDir true)
```

- [ ] **Step 2: Run them and see them fail**

Run (each with `dangerouslyDisableSandbox`, `nice -n 19`):
```bash
TMPDIR=/tmp/k go test ./internal/activator/ -run 'TestRootfsRun|TestStartReleaseIsUnchanged|TestRunCmdAfterSettledRunsOnceOnEveryPath|TestResidentLeaseLossKills|TestResidentLeaseShortStopsTheRun|TestBinaryRunsNeverAskTheLeaseKill|TestHibernatingRootfs|TestResidentLeaseWatchUnchangedForResidents|TestRootfsFilesNameNoBinaryVerb|TestRootfsInvariantTablesOnlyGrow|TestResidentProcessInstallsGoThroughOnePlace|TestRootfsRowsNeverTakeABinaryLaunch|TestEveryRootfsProofNamesTheRootfsUnit|TestRootfsRefusalsAreNotBuildFailures|TestRootfsLaunchFilesCarryOnlyComposedEnv' -count=1
TMPDIR=/tmp/g go test ./internal/instancectl/ -run 'TestRootfsOneShotStopKills|TestKillStaysOffTheOtherStops|TestStopRootfsTypesAnUnprovenOneShotKill' -count=1
go test ./internal/console/ -run 'TestRunDoorAdmitsRootfsResident|TestRunDoorStillRefusesARootfsFleetInstance' -count=1
go test ./internal/host/ -run 'TestRunDir' -count=1
```
Expected: FAIL. `TestStartReleaseIsUnchanged` passes before the refactor and must keep passing, so capture its golden first.

- [ ] **Step 3: Implement**

Generalize `startRootfsCmd` first and run `TestStartReleaseIsUnchanged` and the Group R tests (`go test ./internal/activator/ -run 'Release' -count=1`): PASS. Then add the rootfs arm, `AfterSettled`, the headroom, the lease stops and kills, the root kill and the console arm. Write RFS-3-C27 and move it in `plan3_groups_test.go`.

- [ ] **Step 4: Run them and see them pass; then the guards, the census and the copy gate**

Run the Step 2 commands. Then:
```bash
TMPDIR=/tmp/k go test ./internal/activator/ -run 'Cmd|RunCmd|TestBinaryStartCmdLaunchGolden|TestEntriesEnterThroughPutEntryLocked|TestResidentLease|TestRootfsAdmissionWaitsForTheStartupProof' -count=1
go test ./internal/host/ -run 'TestRun|TestRuns' -count=1
go test ./internal/provision/ -run TestPlan14RootReadCensus -count=1
GOFLAGS=-buildvcs=false go test . -run 'TestRootfsCopy|TestRootfsBuilt|TestPlan3CopyGroups|TestPlan3MachineryInventory|TestRun' -count=1
go test ./internal/docsite/ -count=1
GOOS=darwin go build ./... && GOOS=windows go build ./... && GOOS=linux GOARCH=arm64 go build ./...
```
Expected: PASS and no build output. Every existing `TestRunCmd*` and `TestResidentLease*` passes unchanged. If the root-read census moved, re-pin it (PF-14) before committing.

- [ ] **Step 5: Commit**

```bash
git add internal/activator internal/instancectl internal/console/apiruns.go internal/console/apiruns_rootfs_test.go internal/host/runexec.go internal/host/runexec_linux_test.go internal/provision/testdata docs/site/cli.md approved_rootfs_copy_test.go plan3_groups_test.go docs/superpowers/plans/2026-10-24-rootfs-apps-copy.md
git commit -m "carlos run: rootfs rows run in their image; a one-shot is killed at lease loss; the run dir waits for the proof (rootfs plan 6 task 7a)"
```

---

### Task 8: The agent's pty, its handoff, and the tty start

**Files:**
- Create: `internal/activator/pty_linux.go`, `internal/activator/pty_other.go`
- Modify: `internal/activator/cmdunit.go:37-73` (`CmdSpec.TTY`), `:94-105` (`CmdUnit.Terminal`), `:172-243` (`StartCmd` dispatches on `spec.TTY`)
- Modify: `internal/activator/prepare.go:87`, `:147`, `:158` (`RoleCmd` becomes `instancectl.OneShot(role)`)
- Modify: `internal/activator/control.go` (the optional `TTYControl`), `internal/activator/backend_rootfs.go` (Task 7a's `startRootfsCmd` takes the role)
- Test: `internal/activator/pty_linux_test.go`, `internal/activator/cmdunit_test.go`
- Every line number above is as of 2026-10-24: see preflight §1 row 8 for today's.

**Amended 2026-10-30 (PF-6, PF-7, PF-32, PF-1).**
- **`TTYControl` (PF-6).** `Control` is not extended, so no control fake has to change. The five verbs are an optional interface, asserted where they are used, as `cmdExeStarter` is (`cmdunit.go`). A control that lacks it gives `ErrNoTTY`, and nothing is listened on or started:
  ```go
  type TTYControl interface {
      TTY(ctx context.Context, host string, memoryMax int64) (string, error)
      TTYExe(ctx context.Context, host string, memoryMax int64, x instancectl.StagedExe) (string, error)
      TTYStatus(ctx context.Context, host, invocation string) (instancectl.CmdStatus, error)
      TTYRootfs(ctx context.Context, host string, memoryMax int64, img instancectl.StagedImage) (string, error)
      TTYStatusRootfs(ctx context.Context, host, invocation string) (instancectl.CmdStatus, error)
  }
  var _ TTYControl = (*instancectl.Client)(nil)
  ```
- **Consumes, amended.** Task 6's five client verbs (through `TTYControl`), and Task 7a's rootfs `StartCmd` arm, `startRootfsCmd` and `rootfsCmdLaunch`.
- **The declared-process selector, end to end (rev 2, Astra R1 P1-2).** `carlos console` and `run -it -- bin/rails console` can carry the same command. Root, though, runs a declared process with that process's own env and working directory, and an argv with web's (`resolveRootfsLaunch`, `internal/instancectl/rootfs.go`). So the choice travels as a field at every hop and is never inferred from the argv:
  1. CLI: `interactive.Open{Process: release.ProcessConsole, Argv: nil}` for `carlos console`, and `Open{Argv: args}` for `run -it` (Task 13). `Open.Check` refuses both (`ErrProcessWithArgv`, Task 2, on the branch).
  2. Console: `hubSession.open` keeps the `Open` exactly as the CLI sent it. The console checks that the serving manifest declares `console` (RFS-6-C33) and records the resolved argv in the audit row, but it does not rewrite `Open` (Task 10).
  3. Splice: the box receives that `Open` unchanged (Task 11, step 1).
  4. Box: `CmdSpec{TTY: &TTYSpec{…}, Process: open.Process, Args: open.Argv}` (Task 12).
  5. Activator: `StartCmd` checks the shape (above). A rootfs session starts `startRootfsCmd` with `rootfsCmdLaunch{Process: spec.Process}` when `spec.Process != ""`, and `rootfsCmdLaunch{Argv: spec.Args}` otherwise. The launch file names `Process: "console"` or `"cmd"`.
  6. Root: `TTYRootfs` gets `StagedImage{…, Process: "console"}` or `StagedImage{…, Argv: args}`, never both. `resolveRootfsLaunch` gives the console process its own env and working directory (Task 6).

  A binary row with `Process` set is refused before anything starts (`errBinaryProcess`). A binary release declares no processes, so the console has already refused it with RFS-6-C33. The box reports any other start refusal as RFS-6-C31.
- **Binary tty verbs in the INV-1 guard (rev 2).** `rootfsBinaryVerbs` (`internal/activator/rootfs_invariants_test.go`, a detector list that may only grow) gains `"TTYControl": {"TTY", "TTYExe", "TTYStatus"}`, so rootfs code can never reach the binary tty unit. The rootfs tty start and poll use `TTYRootfs` and `TTYStatusRootfs`, and live in `backend_rootfs.go` with Task 7a's run arm.
- **Role-aware unit (PF-7).** `cmdUnit` gains `role instancectl.Role`. `Poll` reads `CmdStatus`/`CmdStatusRootfs` for `RoleCmd` and `TTYStatus`/`TTYStatusRootfs` for `RoleTTY`. `StopAndSettle` stops and proves `u.role` (`stopRole(sctx, u.rt, u.role, 0)`, `waitRoleCgroupEmpty(wctx, u.rt, u.role)`), never a hard-coded `RoleCmd` (see preflight §1 row 8). Test `TestTTYUnitPollsAndStopsItsOwnRole`: a tty unit's Poll and StopAndSettle never name a cmd unit, on either runtime.
- **The rootfs tty start (PF-1, PF-32).** It is Task 7a's `startRootfsCmd` with the role as a parameter. The pty handoff's stdin socket takes the place of the two stream listeners, and the launch file is `launch.tty.json` (schema 2, `Process` `"console"` or `"cmd"`). It is called with `rootfsCmdLaunch{Process: release.ProcessConsole}` for `carlos console` and `rootfsCmdLaunch{Argv: args}` for `run -it`, at `b.tier(rt)`: there is no `rootfsTier`. The environment is `rootfsLaunchEnv(rootfsVars(ttyVars(...), rt.Socket, dbPath))`, following `ReleaseEnv`'s steps for the rest (see preflight §1 row 8). Task 7a's `spec.serving` and `spec.genEnv` for a rootfs row serve both roles.
- Produces:
```go
type TTYSpec struct {
    Term       string
    Cols, Rows uint16
}
// CmdSpec gains: TTY *TTYSpec // non-nil: a session; RunDir is unused and Stdout/Stderr must be nil
// CmdSpec gains (rev 2, Astra R1 P1-2): Process string // a declared process to run instead of Args: "" or release.ProcessConsole.
//   Exactly one of Process and Args is set for a session; a run (TTY nil) never sets Process. StartCmd refuses both or neither
//   with errCmdLaunchShape, and Process on a binary row with errBinaryProcess, before anything is listened on or written.
var errCmdLaunchShape = errors.New("activator: a command names either a declared process or an argv, exactly one")
var errBinaryProcess = errors.New("activator: a binary row runs no declared process")
type Terminal interface {
    io.Reader // the pty master; reads EIO once the tenant's side has closed
    io.Writer
    Resize(cols, rows uint16) error // TIOCSWINSZ on the master: the kernel sends SIGWINCH to the foreground group
    Hangup() error                  // closes the master: SIGHUP to the tenant's session
}
// CmdUnit gains: Terminal() Terminal // nil for a run
const TTYSocketName = "tty"
var ErrNoTTY = errors.New("activator: this box cannot open terminal sessions") // the !linux stub, and a start without a pty
// linux:
func openPTY(cols, rows uint16) (master, slave *os.File, err error)
// /dev/ptmx O_RDWR|O_NOCTTY|O_CLOEXEC; TIOCSPTLCK 0; slave by TIOCGPTPEER (never opened by path); TIOCEXCL on the slave; TIOCSWINSZ on the master
type ttyHandoff struct{ /* listener, slave */ }
func listenTTY(path string, slave *os.File) (*ttyHandoff, error)
func (h *ttyHandoff) Handed() bool // whether the fd went to a root peer
func (h *ttyHandoff) Close() error
var ttyPeerOK = func(c *net.UnixConn) error // SO_PEERCRED uid must be 0: PID 1's exec child connects StandardInput= before it drops to User=carlos
```
For a session, `ttyVars` is `cmdVars` without `CARLOS_RUN_ID` and `CARLOS_RUN_DIR`, plus `TERM=<spec.TTY.Term>` and `CARLOS_SESSION_ID=<spec.RunID>`. The handoff accepts connections until a root peer arrives. Any other peer is closed without a byte or an fd. The root peer gets one `sendmsg` of `TTYHello` with `UnixRights(slave)`, then the agent closes its slave. The tty start writes `launch.tty.json` with argv `[liveLink(host), args...]` for a binary row, and calls `Control.TTY`, or `TTYExe` when `spec.serving` is set. For a rootfs row it writes Plan 2's schema 2 launch (`writeRootfsLaunchFor(p, RoleTTY, 0, host, process, env)`, `Process` `"console"` for `carlos console` and `"cmd"` for `run -it -- <args>`, never an argv) and calls `TTYRootfs` with `StagedImage{Path, Version, Digest}` of the serving image plus `Process: release.ProcessConsole` or `Argv: args` (D3), at `b.tier(rt).MemoryMax` (amended 2026-10-30, PF-32: Plan 2 has no `rootfsTier`). A tty unit whose invocation is done without `Handed()` reports as `runs.InterruptedStartFailed`.

- [ ] **Step 1: Write the failing tests**

```go
func TestOpenPTYLocksOutOtherOpeners(t *testing.T) // linux: open("/dev/pts/N") by path as this (non-root) user -> EBUSY (TIOCEXCL); window size reads back cols x rows
func TestTTYHandoffGivesTheFdOnlyToRoot(t *testing.T) // ttyPeerOK stays the production check; the test (non-root) connects first and gets EOF and no SCM_RIGHTS;
//   then the test swaps ttyPeerOK for "uid == os.Getuid()" (not parallel), connects again, receives TTYHello + a tty fd; Handed() true
func TestStartCmdTTYStartsTheTTYRole(t *testing.T) // fake Control: TTY called (never Cmd); launch.tty.json argv[0] == "/opt/carlos/live/<host>"; env has TERM and CARLOS_SESSION_ID, no CARLOS_RUN_DIR, no CARLOS_CONTROL_SOCKET
func TestStartCmdTTYRefusesAFlatRow(t *testing.T) // ErrCmdNotNested; nothing listened or started
func TestStartCmdTTYOnARootfsRow(t *testing.T)     // fake Control: TTYRootfs called with the serving image and Process "console" (or Argv for run -it); launch.tty.json is schema 2 with no argv; TTY and TTYExe never called
func TestTTYUnitStopAndSettleClosesTheMaster(t *testing.T)
func TestTTYUnitPollsAndStopsItsOwnRole(t *testing.T) // amended 2026-10-30 (PF-7): binary and rootfs: Poll calls TTYStatus / TTYStatusRootfs, StopAndSettle stops role tty and waits on the tty unit's cgroup; no call names a cmd unit
func TestStartCmdTTYWithoutTTYControlIsErrNoTTY(t *testing.T) // amended 2026-10-30 (PF-6): a Control that does not implement TTYControl: ErrNoTTY, no socket listened, no launch file
func TestRootfsTTYKeepsTheDeclaredProcess(t *testing.T) // rev 2 (P1-2): spec {Process "console"} and spec {Args ["bin/rails","console"]}, the same command:
//   the first's TTYRootfs carries StagedImage.Process "console" and no Argv, launch.tty.json Process "console"; the second's carries Argv and
//   Process "", launch.tty.json Process "cmd"; both set, or neither -> errCmdLaunchShape; Process on a binary row -> errBinaryProcess; nothing started in the refusals
```

- [ ] **Step 2: Run them and see them fail**

Run: `TMPDIR=/tmp/k go test ./internal/activator/ -run 'TestOpenPTY|TestTTYHandoff|TestStartCmdTTY|TestTTYUnit|TestRootfsTTYKeepsTheDeclaredProcess|TestRootfsFilesNameNoBinaryVerb|TestRootfsInvariantTablesOnlyGrow' -count=1`
Expected: FAIL.

- [ ] **Step 3: Implement**

Put the PTY ioctls in `pty_linux.go`: `unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0)`, `unix.IoctlRetInt(fd, unix.TIOCGPTPEER)` (pass `O_RDWR|O_NOCTTY|O_CLOEXEC` with a raw `unix.Syscall` if `IoctlRetInt` cannot carry the flags), `unix.IoctlSetInt(slave, unix.TIOCEXCL, 0)` and `unix.IoctlSetWinsize`. `pty_other.go` returns `ErrNoTTY`. `cmdUnit` gains `tty *ttyHandoff` and `master *os.File`. `StopAndSettle` closes the master after the cgroup is proven empty.

- [ ] **Step 4: Run them and see them pass; cross-compile**

Run the Step 2 command, then `go test ./internal/activator/ -run 'TestStartCmd|TestCmdUnit' -count=1` and `GOOS=darwin go build ./internal/activator/ && GOOS=windows go build ./internal/activator/`. Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/activator
git commit -m "activator: the session's pty and its handoff to the tty unit (rootfs plan 6)"
```

---

### Task 9: The session joins the instance's writer lifecycle

**Files:**
- Modify: `internal/activator/activator.go:505-516` (the entry gains `tty *cmdHold`), `:2669-2671` (`beginStopLocked` cancels both prepares), `:4660` (the idle check)
- Modify: `internal/activator/cmd.go`:
  - `:91-130`: `cmdHold.role`;
  - `:268-279`: `Release` clears its own slot;
  - `:284-294`: `cmdBusyLocked` becomes `holdBusyLocked(e, role)`;
  - `:300-311`: `cmdHoldsLocked` includes `e.tty`;
  - `:318-327`: `cmdStartInFlightLocked` covers both;
  - `:400-406`: `retryCmdSettlesLocked` covers both;
  - `:449-505`: `RunCmd` picks the slot by `spec.TTY`.
- Modify: `internal/activator/rootfs_service.go` and `cmd.go` (Task 7a's `stopOneShotsAtLeaseLocked` covers the tty hold), `internal/activator/rootfsrelease.go` (the release's busy check counts cmd holds only), `internal/activator/swap.go`, `generations_file.go` (the other users of the cmd hold)
- Test: `internal/activator/cmd_test.go`, `internal/activator/rootfs_cmd_lease_test.go`
- Every line number above is as of 2026-10-24: see preflight §1 row 9 for today's. The idle and stop checks on `e.cmd == nil` are four sites now, not one, plus the cancel in `beginStopLocked`.

**Amended 2026-10-30 (PF-3, PF-17, PF-18, Call A1).**
- **Lease loss (PF-3).** A rootfs instance's tty hold is stopped and proven at its lease events exactly as Task 7a stops its cmd hold. `stopOneShotsAtLeaseLocked` covers every hold that may be running, of either role (`holdsLocked(e)`, which `cmdHoldsLocked` becomes):
  - at `residentLeaseShort` it stops the hold gracefully, whether the entry is awake or already stopping;
  - at the loss it kills the unit with `KillOneShot(rt, RoleTTY)`, at once and again when a start in flight returns, beside the cmd hold, `killResidentGens` and `stopRootfsWorkersAtLoss`, within the lease margin. This holds on a hibernating rootfs row as on a resident one (rev 2: Task 7a's watch covers every rootfs entry, and `oneShotHoldsLocked` counts both roles);
  - a rootfs session starts only with `oneShotHeadroom` left.

  The session learns the reason (`Interrupted() == StopLeaseLost`), and the box ends it as interrupted (Task 12).
- **Releases (PF-17).** `RunCmd` refuses a run while a release process runs, because they share the cmd unit (`a.releaseOps`). It does not refuse a session for one: the tty unit is its own. `rootfsrelease.go` asks `holdBusyLocked(e, instancectl.RoleCmd)` where it asks `cmdBusyLocked(e)` today, so a 6 h session never holds a deploy's release, and RFS-6-C30 ("still closing the last session") is never reported for a release.
- **Idle and stop checks (PF-18).** Each of the four `e.cmd == nil` checks (see preflight §1 row 9) becomes "no hold of either role" (`e.cmd == nil && e.tty == nil`). `beginStopLocked` cancels both holds' prepares. A session holds the idle timer, so an instance is never hibernated or plan-disabled mid-session.

**Interfaces:**
- Consumes: Task 8's `CmdSpec.TTY`, `CmdUnit.Terminal`; Task 7a's `stopOneShotsAtLeaseLocked`, `KillOneShot`, `oneShotHeadroom`, `CmdSpec.AfterSettled` (a session passes nil).
- Produces:
```go
var ErrTTYBusy = errors.New("activator: a session is already attached to this instance")
// CmdHandle gains: Terminal() Terminal // the started unit's, nil for a run
// RunCmd(ctx, rt, spec) with spec.TTY != nil: refusals as for a run (ErrCmdClaim, ErrCmdNotInstance, ErrCmdNotNested, *CmdWakeError, *CmdStoppedError),
//   ErrTTYBusy when e.tty is set or an unsettled tty hold is left; it never looks at e.cmd, so a run and a session coexist
```
Every stop path settles a tty hold before replication closes, as for a run: hibernation, `Bounce`, convergence, a failed serving process, the move freeze, agent shutdown, and a swap that retires the session's generation (`interruptCmdsLocked`, `swap.go:645`). Amended 2026-12-23 (#2090): a swap no longer stops the session. It keeps its generation's build (`supersedeCmdsLocked`) and settles when it ends or at the next stop of the instance. While a session is attached, the idle sweep does not stop the entry.

- [ ] **Step 1: Write the failing tests**

```go
func TestEveryStopPathSettlesTheSessionBeforeReplicationCloses(t *testing.T) // TestEveryStopPathSettlesTheRunBeforeReplicationCloses (cmd_test.go:215) run with spec.TTY set; the stop reasons arrive as Interrupted()
func TestRunCmdHoldsTheIdleTimerForASession(t *testing.T)
func TestASessionAndARunCoexist(t *testing.T) // RunCmd(run) then RunCmd(tty) both succeed; a second tty -> ErrTTYBusy; a second run -> ErrCmdBusy
func TestASessionIsInterruptedWhenItsGenerationRetires(t *testing.T) // swap retires gen -> Interrupted() == StopRelease
func TestRunCmdSessionRefusesWithClaimControlArmed(t *testing.T) // ErrCmdClaim
func TestRunCmdSessionWakesAHibernatedInstanceFirst(t *testing.T)
// amended 2026-10-30 (PF-3, PF-17, PF-18), in rootfs_cmd_lease_test.go on Task 7a's rig:
func TestResidentLeaseLossKillsTheSessionBesideTheRun(t *testing.T) // a resident with a run and a session attached, web drain stalled:
//   the loss asks KillOneShot(rt, RoleCmd) and KillOneShot(rt, RoleTTY), both at once, beside KillGen and the worker stops, before the
//   entry's stop settles anything; both Interrupted() == StopLeaseLost; the lease is released only after both holds are proven
func TestResidentLeaseLossKillsTheSessionOfAnAlreadyStoppingEntry(t *testing.T) // the entry is already stopping with its drain stalled:
//   residentLeaseShort stops the session, and the loss kills it
func TestResidentLeaseLossKillsASessionWhoseStartIsInFlight(t *testing.T) // the tty StartCmd blocked: KillOneShot(rt, RoleTTY) once at once,
//   and again when the start returns a unit; the hold is then proven
func TestRootfsSessionRefusedWithoutLeaseHeadroom(t *testing.T) // SafeUntil inside oneShotStartLead(): *CmdStoppedError{StopLeaseLost}, no tty start
func TestHibernatingRootfsLeaseLossKillsItsSession(t *testing.T) // rev 2 (Astra R1 P1-1): a hibernating rootfs row woken by RunCmd(tty), with a run beside it:
//   at loss KillOneShot(rt, RoleTTY) and KillOneShot(rt, RoleCmd) are both asked at once, no KillGen; the tick fallback (no lease signal)
//   reaches the session too; an unwatched entry refuses the session before any tty start
// in cmd_test.go:
func TestASessionIsNotRefusedForARelease(t *testing.T) // a releaseOps entry for the host: RunCmd(run) -> ErrCmdBusy, RunCmd(tty) admitted;
//   with a session attached, the release's busy check (rootfsrelease.go) reads not busy
func TestASessionHoldsEveryIdleAndStopCheck(t *testing.T) // with only e.tty set, each of the four sites leaves the entry as it is: the idle sleep,
//   the plans awake ceiling, the plan-disabled stop of a route, and the no-restart of a worker a lapse turned off; beginStopLocked
//   cancels the session's prepare as it does a run's
```

- [ ] **Step 2: Run them and see them fail**

Run: `TMPDIR=/tmp/k go test ./internal/activator/ -run 'TestEveryStopPathSettlesTheSession|TestRunCmdHoldsTheIdleTimerForASession|TestASession|TestRunCmdSession|TestResidentLeaseLossKillsTheSession|TestResidentLeaseLossKillsASession|TestRootfsSessionRefusedWithoutLeaseHeadroom|TestHibernatingRootfsLeaseLossKillsItsSession' -count=1`
Expected: FAIL.

- [ ] **Step 3: Implement the second slot**

Keep one `cmdLeft` list for unsettled holds of either role. `holdBusyLocked(e, role)` counts only that role's holds.

- [ ] **Step 4: Run the package's run and session tests**

Run: `TMPDIR=/tmp/k go test ./internal/activator/ -run 'Cmd|Session|Run|TestResidentLease|Release' -count=1`. Expected: PASS, including every existing `TestRunCmd*`, Task 7a's lease tests and Group R's release tests.

- [ ] **Step 5: Commit**

```bash
git add internal/activator
git commit -m "activator: a session is held and settled like a run, beside it (rootfs plan 6)"
```

---

### Task 10: The console's session door (the CLI leg)

**Files:**
- Create: `internal/console/apiinteractive.go`, `internal/console/interactivehub.go`
- Modify: `internal/console/server.go` (`Server.bootID string` minted in `NewServer` from 16 random bytes; `Server.interactive *interactiveHub`); `internal/console/authcli.go:736-740` (register the route beside the run routes)
- Modify: `internal/console/svcroutes_test.go` (`closedDoors`), `testdata/claim-routes.txt`, `claim_invariant_test.go:101` (`claimUnsupported` gains RFS-6-C35 with its reason), `claim_invariant_fixtures_test.go` (a refused fixture beside `:1488`)
- Modify: `internal/console/lifetimes_cutover.go` (`lifetimesStep`, `endRequestUnit`), `internal/console/server.go` (`consolePerfSkip`)
- Test: `internal/console/apiinteractive_test.go`, `internal/console/apiinteractive_lifetimes_test.go`
- Every line number above is as of 2026-10-24: see preflight §1 row 10 for today's.

**Amended 2026-10-30 (PF-2, PF-4, PF-20, PF-22, PF-23, PF-24, PF-12).**
- **Rootfs records (PF-2).** `instanceClassRefusal` is factored from `runClassRefusal` as Task 7a left it: its always-on arm already passes `rec.Runtime == provision.RuntimeRootfsV1`, so sessions get that pass. `TestInteractiveAdmitsARootfsResident`: a rootfs record that does not sleep, on a platform region, is admitted (Status `waiting`).
- **Incarnation (PF-20).** The incarnation comes from `provision.Incarnation`, as the run door's does, not `hostclaim.Incarnation`.
- **`release.Channel` (see preflight §1 row 10)** takes the release public key now: `release.Channel(ctx, s, pub, acct, app, channel)`.
- **Lifetimes (PF-4).** The request is admitted as a read by `serveAdmitted`, so the refusals before the upgrade read the record judged, as any GET does. The rest of the session holds no unit:
  - At the upgrade, the handler ends its request's unit (`endRequestUnit(r.Context())`). A session open for 6 hours therefore never holds a cutover's drain.
  - Steps 3 to 6 (reserve, grant `Put`, the record CAS, `activate`, the serial bump and the `interactive-start` row) run as one write step: `s.lifetimesStep(ctx, true, …)`, bounded by `interactive.OpenWait` as before. If the gate refuses the step (the gate is draining), the session ends: End refused, `Detail` RFS-6-C37. The reservation is released, and nothing is written.
  - Every end (the marker clear, the grant delete and the `interactive-end` row) is its own write step. If the gate refuses it while draining, the hub keeps the id in `endPending` with its End, and the sweep finishes it (Task 11). The CLI still gets its End at once.
  - **The timeline against the real gate (rev 3).** No session is admitted while the gate drains: its write step is refused, so it ends with RFS-6-C37 and the CLI exits 2. A session admitted before the drain keeps working through it: the box door needs no write, and keepalives and data are frames. An end during the drain reaches the CLI at once, and its writes wait for the sweep. The sweep runs as a mutating `lifetimesIteration` every 30 s, so its first pass is admitted only after activation. Activation comes once `lifetimeSettle` (60 s) has passed since the later of the drain's start and the last legacy unit's end, on the next cutover watch pass (10 s) or the operator's cutover poll. So an ended session's marker and grant stay for at most about `lifetimeSettle` + 10 s + 30 s after the drain's last legacy unit ends. **No second launch (rev 4, Astra R3 P2: the guarantee is the console's, not the agent's).** The agent's `seen` map lives in memory and only saves a dial: the same agent never dials an id twice. A restarted agent has an empty `seen`, and before `PickupBy` it still finds a valid grant, so it may dial again. The guarantee against a second launch is the box door. It upgrades only an id the hub holds as `active` and not yet attached (Task 11, door rules 2 and 3). An id the hub has ended (`ended`, or in `endPending` while its writes wait for the sweep), never held, or held only by an earlier console process gets the same 404. A second attach to a live session gets 409. Without the upgrade the box never receives `Open`, so it never calls `RunCmd`. Past `PickupBy`, the agent also drops the grant itself (`ErrGrantExpired`).
- **Request budget (PF-22; rev 2, Astra R1 P2-6; rev 3, Astra R2 P2).** These are the store requests for one ordinary session: admitted, attached, ended. "Judged" means the context carries the lifetime judge (lifetimes on). A judged record read is then the record GET plus the host incarnation slot GET (`LifetimeJudge.Observe`, `internal/provision/lifetime_judge.go`). With lifetimes off (legacy), it is the record GET alone. The record sequence a judged write carries is inside the record body, so it costs no request of its own.
  - **Console, before the upgrade:** 1 judged record read (2 GETs judged, 1 legacy), and 1 GET of the app's `config.json` for the interactive setting (`appconfig.GetInteractive`). For `carlos console`, add 1 channel pointer GET and 1 manifest GET.
  - **Console, two logical record transitions: admit and clear.** Each is one `updateRecord`: a judged read (2 GETs judged, 1 legacy) and one conditional PUT. When the end step is refused while draining, the sweep makes the clear instead. That replaces the ordinary clear, so it is still one transition.
  - **Console, the grant:** 1 PUT at admission and 1 DELETE at the end.
  - **Console, the change index (automatic, rev 3).** The console's deployment store has the change index enabled (`NewDeploymentS3Store`, `EnableChangeIndex`, `internal/release/store.go`). After every successful mutation of a key in a change scope, it bumps `control/changes.json` (`bumpAfterMutation`, `internal/release/changeindex.go`): one GET and one conditional PUT. Both the record (`apps/<acct>/<app>/instances/<host>.json`) and the grant (`apps/<acct>/<app>/interactive/<id>.json`) are in the app's scope `apps/<acct>/<app>`. So the session's four scoped mutations (two record PUTs, the grant PUT and the grant DELETE) add 4 index GETs and 4 index PUTs: 8 requests.
  - **Console, the serial bump:** `s.bumpSerial` after admission is `release.BumpSerial`, one GET and one conditional PUT of `control/serial` (`internal/release/serial.go`). It is separate from the index, and `control/serial` is in no change scope, so it bumps no index: 2 requests.
  - **Console total, ordinary session, no retries:**
    - judged: 2 (pre-upgrade read) + 1 (setting) + 2 × (2 + 1) (two transitions) + 2 (grant) + 8 (index) + 2 (serial) = 21 requests, plus 2 for `carlos console`;
    - legacy: 1 + 1 + 2 × (1 + 1) + 2 + 8 + 2 = 18, plus 2 for `carlos console`.
  - **Retries, counted apart from the totals above. Each is bounded, and each is a retry, not another transition:**
    - *Record CAS*: a conflicting conditional PUT repeats `updateRecord`'s read and PUT (a judged one re-observes, `TestUpdateRecordJudgeRechecksLifetimeAfterCASConflict`). Its index bump happens once, after the PUT that lands.
    - *Judge rounds*: if the incarnation slot moves under a judged read, the read repeats, up to 3 rounds of 2 GETs.
    - *Index CAS*: a lost index race repeats its GET and PUT, up to `changeIndexAttempts` = 4 attempts with 20 to 120 ms of jitter, within `changeIndexBumpBudget` (2 s). A failure is logged, and the write it follows stands.
    - *Serial CAS*: a lost serial race repeats its GET and PUT, up to 4 attempts within the 2 s context `bumpSerial` gives it. A failure is logged, and boxes fall back to the hourly pass.
    - *Extra clear attempt*: the only one is a sweep's clear after a new session has replaced the marker. That is 1 judged read and no PUT (`ErrInteractiveConflict`), so no index bump. The old grant's DELETE still happens once, with its index bump.
  - **Owning box:** 1 grant GET and 1 `config.json` GET (the box half of C9, `allowed`). The box writes nothing, so it makes no index or serial request. It reads no record of its own: the marker reaches it on the reconcile pass and change index it already runs, judged there as today. Nothing new is polled.
  - **Every other box:** none. It ignores the marker before reading anything (Task 12). The index generation the session's writes move for the app scope is read by the boxes' existing change-index poll, which makes no extra request for it.
  - **Connections:** one WebSocket from the CLI and one from the box, each open for the session. Keepalives are frames, not store requests.
- **Perf ring (PF-23).** `consolePerfSkip` skips `GET` on a path that starts `/api/cli/apps/` and ends `/interactive` with an `/instances/` segment, so the setting door's `PUT …/{app}/interactive` is still measured. It also skips the box doors' prefixes (`interactive.AttachPathPrefix`, and Task 16's `interactive.RunAttachPathPrefix`).
- **Fixtures (PF-24).** The claim fixture keeps the harness's `bab` path, as Step 4 writes it. The behavioural tests use accounts `bah` and `baj`, the app `shop`, and `shopManifest(app, domain)`.
- **File cells (PF-12).** Rewrite the deck's file cells of RFS-6-C27 and C32 to C37 to the paths written.

**Interfaces:**
- Consumes: Tasks 2 to 4; `runClassRefusal` (split here, D4), `runMovingMsg`, `runImportMsg`, `runTooManyMsg` and the not-an-instance sentence (`internal/console/apiruns.go:28-70, 178`); `s.cli.instances.allow`; `provision.Incarnation` (amended, PF-20); `release.Channel`, `release.GetManifest` (`internal/release/release.go:1238, 710`; see preflight §1 row 10); `s.auditActivity`; `s.bumpSerial`; `s.lifetimesAdmit`, `s.recordCtx`, `unitFrom`, `lifetimesExempt` (`internal/console/lifetimes_cutover.go`).
- Produces (amended 2026-10-30, PF-4):
```go
// lifetimesStep runs one record step of a long connection as its own unit: admitted with mutating, run under
// s.recordCtx(ctx, u), ended when f returns. A refused admission returns an error wrapping errLifetimesRefused
// (with the gate's sentence) and does not call f. On a console the gate does not govern, f runs as today.
func (s *Server) lifetimesStep(ctx context.Context, mutating bool, f func(context.Context) error) error
var errLifetimesRefused = errors.New("console: the lifetimes gate refused this step")
// endRequestUnit ends the unit serveAdmitted admitted for this request (once-only, nil-safe): a long connection
// holds no unit past its upgrade.
func endRequestUnit(ctx context.Context)
// interactiveHub gains: endPending map[string]interactive.End // ended sessions whose end step the gate refused; the sweep finishes them
```
- Produces:
```go
// GET /api/cli/apps/{account}/{app}/instances/{host}/interactive, cliRoute with svcrole.Set{}, a WebSocket (interactive.NewServer)
func (s *Server) handleAPIInteractive(w http.ResponseWriter, r *http.Request)
type interactiveHub struct{ /* mu; byID map[string]*hubSession; byHost map[string]string; ended map[string]bool; afterAdmit func(id string) (a test seam, nil in production) */ }
func newInteractiveHub() *interactiveHub
func (h *interactiveHub) live(st provision.InteractiveState, boot string) bool // st.Console == boot and st.ID held here, reserved or active (finding 10)
func (h *interactiveHub) reserve(sess *hubSession)  // byID[sess.id] = sess, not active; before the grant and the admission
func (h *interactiveHub) activate(id string) bool   // a reserved id becomes active: byHost set; false if it was never reserved
func (h *interactiveHub) release(id string)          // drops a reserved, never-active id: no ended mark, since no session started
type hubSession struct {
    id, acct, app, host, incarnation, fleet, by string
    tokenHash [32]byte
    open      interactive.Open // as the CLI sent it (rev 2: never rewritten; Process kept)
    argv      []string         // the resolved command, for the audit row only
    cli       *websocket.Conn
    attach    chan *boxConn    // Task 11 hands the box's connection here
    pickupBy  time.Time
    active    bool             // false while reserved (finding 10); the box door attaches only to an active session
}
const claimInteractiveUnsupportedMsg = "interactive sessions are not available on this console yet. they need the host-claim launch protocol" // RFS-6-C35
```
Before the upgrade, refusals come as JSON errors, in this order (each its own status):
1. not a person: 404;
2. `apiAccountApp`;
3. host-claim console: 409 RFS-6-C35;
4. rate: 429 `runTooManyMsg`;
5. no bucket: 503 RFS-6-C37; `s.cfg.Key == nil`: 503 RFS-6-C34;
6. host shape or no record: 404 with run's not-an-instance sentence;
7. `instanceClassRefusal`: 409 (every arm of `runClassRefusal` but the fleet one, which this task factors out: `runClassRefusal(rec)` becomes `instanceClassRefusal(rec)` then the fleet arm, unchanged for runs until Task 16; a session is admitted on a fleet box, D4);
8. moving: 409 `runMovingMsg`;
9. setting off: 409 RFS-6-C27;
10. uncommitted import: 409 `runImportMsg`;
11. a live marker: 409 RFS-6-C32.

After the upgrade:
1. Clear the deadlines `ReadTimeout` left on the hijacked connection (`ws.SetDeadline(time.Time{})`; the console's server sets `ReadTimeout` 5 minutes, `internal/console/httpserver.go:20`).
2. Read the `Open` frame within `OpenWait`. It must pass `Normalized().Check()`, else End refused RFS-6-C36. A `console` process resolves to the argv of `Processes["console"]` in the manifest of the version the record's channel serves, else End refused RFS-6-C33. (Rev 2, Astra R1 P1-2: the resolved argv is used only for this check and the audit row. `hubSession.open` keeps the `Open` exactly as received, `Process: "console"` and no argv, and that is what the box gets, so root runs the declared process with its own env and working directory.)
3. Mint the id and the token, and **reserve the session in the hub** (`s.interactive.reserve(sess)`, finding 10). From here until step 6, every failure releases the reservation (`release(id)`, deferred and disarmed by a successful `activate`), and the steps' store calls run under a context bounded by `interactive.OpenWait`, so a reservation never outlives its admission.
4. Sign the grant (Attach is `interactive.AttachURL(s.cfg.Origin, id)`) and `Put` it at `GrantKey`.
5. Admit on the record (`Console: s.bootID`, `PickupBy: now+60s`, `Live: func(st provision.InteractiveState) bool { return s.interactive.live(st, s.bootID) }`). Because the id is already reserved, any other admission on this console that reads this marker, from the moment the CAS lands, finds it live and is refused with RFS-6-C32; a session of another console boot is dead by `Console`, as before. A refusal deletes the grant, releases the reservation and ends with its sentence. (Paul's ruling, 2026-10-31, superseding "writes no audit row": every refusal of a caller the door has placed in the account, before the upgrade or after it, writes one `interactive-refused` audit row through `s.auditActivity`, `TargetType` instance, `Target` the host, `Detail` JSON: the requested argv or process, the HTTP status before the upgrade, the refusal code and the sentence sent. It is the console's own database, so no store request is added. An unauthenticated request stays unlogged: the auth layer answers 401 before the door. So do a host-claim console's RFS-6-C35, where an app's SQL write is admitted through the claim's bucket objects, and the rate's 429, a flood control rather than an access decision. The 429, the person 404 and the membership 404 (no account the caller is placed in) each write a journal line instead (log.Printf: the caller, the account, app and host asked for, and the status), at most one per caller per minute.)
6. `activate(id)` (the hub's `afterAdmit` seam runs just before it), bump the serial, write the `interactive-start` audit row (`Detail` JSON: id, argv, process, version), and send Status `waiting`.
7. Wait for the box until `PickupBy`, else End expired, ending as below.
8. The CLI closing before the box attaches ends the session as cancelled.

Every end after step 6 clears the marker by `InteractiveClear(id)`, deletes the grant, writes the `interactive-end` audit row (`Detail` JSON: id, reason, refused, exit, started, ended, box), and marks the id ended in the hub.

- [ ] **Step 1: Write the failing tests** (real `Server`, `httptest`, `DirStore`, a WebSocket client from `interactive.Dial`)

```go
func TestInteractiveRefusalsInOrder(t *testing.T) // one sub-test per refusal 1-11, each asserting status and exact sentence, and that nothing was written: no record change, no grant object, no interactive-start or interactive-end row, no serial bump. Each writes its one interactive-refused row (Paul's ruling, 2026-10-31; TestEveryRefusalWritesOneRefusedRow)
func TestInteractiveAdmitsAFleetInstance(t *testing.T) // a rootfs record on fleet/home: admitted (waiting); a carlos run on the same record is still refused with the fleet sentence (until Task 16)
func TestInteractiveRefusedWhenTheAppDisallows(t *testing.T) // C9, console half: setting off -> 409 RFS-6-C27; turning it on admits the same request
func TestInteractiveAdmitsAndWaits(t *testing.T) // record has the marker with Console == bootID; grant verifies under ReleasePub with Attach == origin+"/api/box/interactive/"+id; audit interactive-start; first frame Status waiting
func TestConsoleProcessResolvesFromTheManifest(t *testing.T) // Open{Process:"console"} -> hub session argv == manifest's console command and hub session open.Process == "console", open.Argv nil (rev 2); a manifest without one -> End refused, Detail RFS-6-C33
func TestPickupWindowExpiresTheSession(t *testing.T) // PickupBy shortened through a hub field: End{Reason: expired}; marker cleared; grant deleted; audit end "expired"; a new request is admitted
func TestAdmissionReplacesAMarkerFromAnotherConsoleBoot(t *testing.T) // a marker with Console "old" -> admitted, marker replaced
func TestTwoSessionsRaceOneAdmission(t *testing.T) // two clients at once -> one waiting, one 409 RFS-6-C32 naming the first's caller
func TestAdmissionHoldsItsReservationUntilRegistered(t *testing.T) // finding 10: hub.afterAdmit blocks A after its record CAS, before activate.
//   (a) B arrives now: 409 RFS-6-C32 naming A's caller, before the upgrade.
//   (b) B is held (a seam) after its own pre-upgrade check, which ran before A's CAS, and released once A's CAS lands: End refused, Detail RFS-6-C32.
//   Then A is released: Status waiting; the record's marker still names A's id; one interactive-start audit row in all; B wrote no grant that survives.
func TestAFailedAdmissionReleasesItsReservation(t *testing.T) // a Move set on the record between the pre-upgrade check and the admission: End refused with runMovingMsg; the hub holds no entry for the id; the grant is deleted; no audit row; after the move clears, a new request is admitted
func TestCancelledBeforePickup(t *testing.T) // CLI closes while waiting -> marker cleared, audit end "cancelled"
func TestTheSessionOutlivesTheServersReadTimeout(t *testing.T) // NewHTTPServer with ReadTimeout 200ms: a session idle 500ms still receives frames
func TestInteractiveOnAHostClaimConsole(t *testing.T) // 409 RFS-6-C35 before any read
func TestInteractiveAdmitsARootfsResident(t *testing.T) // amended (PF-2): rootfs record, Hibernate false, region "uk": Status waiting
// amended 2026-10-30 (PF-4), apiinteractive_lifetimes_test.go, on newLifetimesFx and its cutover door (lifetimes_cutover_test.go):
func TestAWaitingSessionHoldsNoLifetimesUnit(t *testing.T) // gate before; a session admitted and waiting (its CLI socket open, the
//   6-hour shape: nothing ends it during the test); the cutover is asked: drainedCh closes within 1 s of real time, because the session
//   holds no unit; the gate stays draining until the test advances the gate clock (useLifetimesClock) past lifetimeSettle and runs one
//   lifetimesWatchOnce, which activates it (rev 3: activation needs the settle and a watch pass or cutover poll, never only the drain);
//   the session is still waiting and still answers keepalives throughout; a write the session makes afterwards (its end) is judged
func TestAdmissionRefusedWhileDrainingEndsWithC37(t *testing.T) // the gate draining (a legacy unit held open by the test keeps it there):
//   the pre-upgrade checks pass (a read is admitted), the Open frame arrives, the write step is refused: End refused, Detail RFS-6-C37;
//   no grant object, record bytes unchanged, no audit row, no serial bump, the hub holds no entry for the id
func TestAWaitingSessionExpiresDuringTheDrain(t *testing.T) // rev 3: a session admitted before the drain, no box ever attaches; its PickupBy passes
//   while the gate drains: the CLI gets End expired at PickupBy (no write is needed to tell it), the end step is refused, the id is in endPending;
//   after activation (clock past lifetimeSettle, one watch pass) one sweep pass clears the marker, deletes the grant and writes one interactive-end
//   row with reason "expired"
func TestASessionsEndStepIsItsOwnUnit(t *testing.T) // a session admitted before the cutover ends (CLI closes) after it activated: the clear,
//   the grant delete and the audit row run in one unit admitted on (the record write is judged); none runs under the request's ended unit
func TestPerfRingSkipsTheSessionDoor(t *testing.T) // amended (PF-23): consolePerfSkip is true for GET …/instances/shop.example.com/interactive and
//   /api/box/interactive/<id>, false for PUT /api/cli/apps/bah/shop/interactive
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/console/ -run 'TestInteractive|TestConsoleProcess|TestPickupWindow|TestAdmissionReplaces|TestAdmissionHolds|TestAFailedAdmission|TestTwoSessions|TestCancelledBeforePickup|TestTheSessionOutlives|TestAWaitingSessionHoldsNoLifetimesUnit|TestAWaitingSessionExpiresDuringTheDrain|TestAdmissionRefusedWhileDraining|TestASessionsEndStep|TestPerfRingSkipsTheSessionDoor' -count=1`
Expected: FAIL.

- [ ] **Step 3: Implement the door and the hub's CLI half**

- [ ] **Step 4: Census, then run**

- Add `"GET /api/cli/apps/{account}/{app}/instances/{host}/interactive"` to `closedDoors`.
- Add the route to `claim-routes.txt`.
- Add a refused fixture: `claimRefusedAPI(http.MethodGet, "/api/cli/apps/bab/shop/instances/shop.example.com/interactive", "")`, status 409, msg `claimInteractiveUnsupportedMsg`.
- Add `claimUnsupported[claimInteractiveUnsupportedMsg] = "a session launches a tty unit the claim's isolated root protocol has no reservation for (#250); every session route refuses before it reads anything"`.

Run: the Step 2 command, then `go test ./internal/console/ -run 'TestEveryCLIDoorNamesItsRoles|TestClaimConsoleRouteCensus|TestClaimConsoleMutationInvariant|TestDrainingRefusesEveryClaimsOffMutation|TestActivationWaitsForAdmittedWork|TestDetachedContinuationsOwnTheirUnit|TestAPIRun' -count=1`. Expected: PASS.

- [ ] **Step 5: Commit** (built list: RFS-6-C27, C32 to C37)

```bash
git add internal/console
git commit -m "console: the interactive session door, admission and audit (rootfs plan 6)"
```

---

### Task 11: The console's box door, the splice, the sweep

**Files:**
- Create: `internal/console/apiinteractivebox.go`; Modify: `internal/console/interactivehub.go`
- Modify: `internal/console/server.go` (register `GET /api/box/interactive/{id}` with `registerRoute`)
- Modify: `internal/console/runsweep.go:73` (an interactive phase in `runSweepPass`; housekeeping deletes orphan grants)
- Modify: `testdata/claim-routes.txt`, `claim_invariant_fixtures_test.go` (refused fixture)
- Modify: `internal/console/lifetimes_cutover.go` (`lifetimesExempt` names the box door), `internal/console/view.go` (`consoleRegistry` gains `FleetOwners`)
- Test: `internal/console/apiinteractivebox_test.go`, `internal/console/runsweep_test.go`, `internal/console/apiinteractive_lifetimes_test.go`
- Every line number above is as of 2026-10-24: see preflight §1 row 11 for today's (`runSweepPass`, `findFleetBox`, `mintFleetToken`, `consoleRegistry`, `openRegistry`, `registerRoute`, `Registry.FleetOwners`). There are no `/api/box/` routes on main yet, so this is a new namespace.

**Amended 2026-10-30 (PF-4, PF-16, PF-23).**
- **Lifetimes (PF-4).**
  - `lifetimesExempt` takes the path prefix `interactive.AttachPathPrefix`, and its comment says why: the box door reads and writes no instance record. It checks the hub, the token and the registry. The fleet it checks against is the one Task 10 stored on the `hubSession` at admission. So the box leg, open as long as the session, holds no unit.
  - The splice's end is Task 10's end step, in its own unit.
  - The sweep's interactive phase runs inside `runSweepPass`, which runs under `lifetimesIteration` (a mutating unit per pass; see preflight §1 row 11). It finishes `endPending` ids: it clears the marker, deletes the grant, and writes the `interactive-end` row with the recorded End's reason, not `lost`, once only. Then it drops the id. If a new session has replaced the marker meanwhile, `InteractiveClear(id)` answers `ErrInteractiveConflict` and the sweep leaves the new marker alone. It still deletes the old grant and writes the old session's end row. An `endPending` id is never live (`live` answers false), so a new admission may replace its marker.
- **Fleet owner (PF-16).** `fleetIdentityOK` also requires that the fleet belongs to the session's account: `owners, err := reg.FleetOwners(); err == nil && owners[wantFleet] == wantAccount`, the hub's rule from fleet public routes (65fd8060). An error reading the owners is a refusal. `TokenHash` is the sha256 hex of the token string (`mintFleetToken`); compare it with `subtle.ConstantTimeCompare`.
- **Perf ring (PF-23).** Task 10's `consolePerfSkip` already skips `interactive.AttachPathPrefix`.

**Interfaces:**
- Consumes: Task 10's hub, `lifetimesStep` and `endPending`; `findFleetBox` and `openRegistry`; `registry.FleetPlacement`; `Registry.FleetOwners` (`internal/registry/fleets.go`, see preflight §1 row 11).
- Produces:
```go
func (s *Server) handleBoxInteractive(w http.ResponseWriter, r *http.Request)
type boxConn struct{ ws *websocket.Conn; box string }
func fleetIdentityOK(reg consoleRegistry, name, token, wantFleet, wantAccount string) bool // amended (PF-16): name "<fleet>/<label>", fleet == wantFleet,
//   FleetOwners()[wantFleet] == wantAccount, box active, sha256 hex of token equals TokenHash (constant time)
// consoleRegistry gains: FleetOwners() (map[string]string, error)
func (h *interactiveHub) splice(ctx context.Context, sess *hubSession, box *boxConn) interactive.End
func (s *Server) interactiveSweep(ctx context.Context, recs []provision.Record, now time.Time)
```
The box door:
1. A host-claim console answers 409 RFS-6-C35.
2. An id failing `ValidID`, an id not in the hub or only reserved there (not yet `active`), an id the hub has ended (`ended` or `endPending`, rev 4: it never becomes `active` again), a wrong `X-Carlos-Session-Token`, or a fleet-placed record without a valid fleet identity of the record's fleet (`Authorization: Bearer` and `Carlos-Tunnel-Name`, the store door's headers) all get the same `http.NotFound`.
3. A second attach gets 409.
4. Otherwise it upgrades and hands the connection to the session.

These are box diagnostics, not human text. The box's label is the fleet name's label, or the `X-Carlos-Box` header for a platform box, used only in End and audit.

The splice:
1. Send `Open` to the box, as the CLI sent it (`hubSession.open`; rev 2, P1-2: `Process` kept, never replaced by the resolved argv).
2. Box to CLI: forward `KindStatus`, `KindData` and the box's `KindEnd`. CLI to box: forward `KindData` and `KindResize`. Answer `KindAlive` per leg; it is never forwarded.
3. Every `Send` is synchronous on its own goroutine, one frame at a time, so a slow reader stalls its writer and nothing queues.
4. Each leg's read deadline is `KeepaliveLost`, refreshed on every frame. The console sends `KindAlive` to both legs every `KeepaliveEvery`.
5. Endings:
   - CLI gone: send End hangup to the box, then wait up to `HangupGrace + 30s` for the box's End.
   - Box gone: End lost to the CLI.
   - Past `MaxDuration + 1 minute`: End limit to both.
   - Otherwise the box's End is the session's end.

The sweep phase:
- A marker whose `Console != s.bootID`, or that is past `PickupBy` and not held in the hub, is cleared by `InteractiveClear` and its grant deleted. An `interactive-end` row with reason `lost` is written unless the hub has the id as ended.
- Housekeeping deletes `interactive/*.json` grants older than `runs.KeepFor` that no record names, but only on a read that saw every record (as the run orphan phase does).

- [ ] **Step 1: Write the failing tests**

```go
func TestBoxDoorRefusesWithoutTheToken(t *testing.T) // wrong token, unknown id, bad id -> 404, and the CLI still waits
func TestBoxDoorNeedsTheFleetsOwnCredential(t *testing.T) // fleet record: no credential -> 404; another fleet's box -> 404; a detached box -> 404; the right box -> attached
func TestBoxDoorTakesOneBox(t *testing.T) // second attach -> 409
func TestBoxDoorRefusesAnEndedSessionBeforeItsPickupBy(t *testing.T) // rev 4 (Astra R3 P2): a session attached and ended early (box End exited 0),
//   while the gate drains so its marker and grant stay (endPending), PickupBy still ahead: a fresh dial with the grant's valid token -> 404, no
//   upgrade, no Open sent; the same after activation and the sweep; the hub's id is never active again
func TestSpliceCarriesBothWays(t *testing.T) // CLI data reaches the box; box data, status and end reach the CLI; resize reaches the box as 4 bytes;
//   rev 2: a carlos console session's Open reaches the box as {Process: "console", Argv: nil}
func TestSpliceAppliesBackpressure(t *testing.T) // a CLI that stops reading: after the transport's buffers fill, the box's Send blocks; the hub's heap growth while the box pushes 64 MiB stays below 4 MiB (runtime.ReadMemStats delta)
func TestCLIGoneHangsUpTheBox(t *testing.T) // close CLI -> box receives End{Reason: hangup}
func TestBoxGoneEndsTheCLIAsLost(t *testing.T)
func TestSilentLegIsLost(t *testing.T) // keepalive bounds shortened through hub fields
func TestSweepClearsMarkersOfOtherBoots(t *testing.T) // marker Console "old" -> cleared, grant deleted, one audit row "lost"; a marker held in the hub is left alone
func TestSweepDeletesOrphanGrants(t *testing.T)
// amended 2026-10-30:
func TestBoxDoorRefusesAFleetOfAnotherAccount(t *testing.T) // PF-16: a session of account bah on a record placed on fleet/home, where the fleets
//   table says home belongs to baj; the box presents home's valid credential: 404, the CLI still waits; FleetOwners failing: 404
func TestCutoverDrainsWhileASplicedSessionRuns(t *testing.T) // PF-4: CLI and box attached, data flowing both ways; the cutover is asked: the gate
//   drains (drainedCh closes within 1 s) while bytes still cross the splice; the test then advances the gate clock past lifetimeSettle and runs
//   one lifetimesWatchOnce: the gate activates, and bytes still cross; the box door's request was never counted (lifetimesExempt)
func TestAnEndRefusedWhileDrainingIsFinishedByTheSweep(t *testing.T) // PF-4: the gate draining (a legacy unit held by the test); the box sends
//   End exited 0: the CLI gets it at once; the marker and the grant stay; the hub has the id in endPending; a sweep pass attempted while
//   draining is not admitted (lifetimesIteration, mutating) and writes nothing; the test releases the legacy unit, advances the gate clock
//   past lifetimeSettle and runs one lifetimesWatchOnce, which activates the gate (rev 3); one sweep pass then clears the marker, deletes the
//   grant and writes one interactive-end row with reason "exited" (not "lost"); a second pass writes nothing
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/console/ -run 'TestBoxDoor|TestSplice|TestCLIGone|TestBoxGone|TestSilentLeg|TestSweepClearsMarkers|TestSweepDeletesOrphanGrants|TestCutoverDrainsWhileASplicedSessionRuns|TestAnEndRefusedWhileDraining' -count=1`
Expected: FAIL.

- [ ] **Step 3: Implement the door, the splice and the sweep phase**

- [ ] **Step 4: Census, then run**

Add `route GET /api/box/interactive/{id}` to `claim-routes.txt`, and a refused fixture: `claimRefusedAPI(http.MethodGet, "/api/box/interactive/tty_aaaaaaaaaaaaaaaaaaaaaaaaaa", "")`, 409, `claimInteractiveUnsupportedMsg`. Run the Step 2 command, then `go test ./internal/console/ -run 'TestClaimConsoleRouteCensus|TestClaimConsoleMutationInvariant|TestRunSweep|TestDrainingRefusesEveryClaimsOffMutation|TestActivationWaitsForAdmittedWork|TestFleet' -count=1`. Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/console
git commit -m "console: the box door and the splice; the sweep clears dead sessions (rootfs plan 6)"
```

---

### Task 12: The box's session worker

**Files:**
- Create: `internal/host/interactive.go`
- Modify: `internal/host/agent.go` (arm beside `armRunsPass`, `withInteractiveHook` beside `withRunsHook`, `runInteractivePass` beside `runRunsPass`) and `internal/host/changeindex.go` (`runInteractivePass` beside `runRunsPass`); see preflight §1 row 12 for today's lines
- Modify: `internal/activator/activator.go` (`Service.HoldsAwake`, beside `Owns`)
- Test: `internal/host/interactive_test.go`, `internal/host/interactive_e2e_linux_test.go`, `internal/activator/cmd_test.go`

**Amended 2026-10-30 (PF-15, PF-19, PF-12).**
- **Region HA (PF-15).** Every region peer of a born-HA host adopts its record, so `owned` is true on each of them, and several boxes would dial one session. The first to reach the door may be a box whose `RunCmd` wake the HA acquire refuses. So `consider`'s first check is "owned, and for an HA route (`rt.HA`) this box holds the host awake". A box that does not hold it ignores the record before it reads the grant: no request, no dial, no log line. If no box holds a sleeping HA host awake, its session expires with RFS-6-C18. That is a known limit, dev only (the amendment above).
  ```go
  // activator: whether host's entry is this box's, awake, and holds its lease (ownedLocked(e, false) == nil).
  func (a *Service) HoldsAwake(host string) bool
  // the worker gains: holds func(host string) bool // svc.HoldsAwake; consulted only for rt.HA
  ```
- **Judged reads (PF-19).** The worker takes the box judge (`newBoxJudge`). Each pass, and each session's own reads, run under `provision.WithLifetimes(ctx, judge)`. Every record read goes through `judgedRecord`, as the runs worker's do. `armInteractivePass(svc, reg, events, judge)` takes it; a nil judge is a claims-on box.
- **Wiring** moved (see preflight §1 row 12). `runRefusedWords` is at `runevents.go:70`. `release.ParsePublicKey` is at `internal/release/release.go:717` and is used as `agent.go` uses it for `CARLOS_RELEASE_PUBKEY`.
- **File cells (PF-12).** Rewrite the deck's file cells of RFS-6-C48 to C57 to the paths written.

**Interfaces:**
- Consumes: Task 2 (frames, grant); Task 3 (`InteractiveSeen`); Task 4 (`appconfig.GetInteractive`); Task 9 (`RunCmd` with `TTY`, `CmdHandle.Terminal`); `runLauncher`, `owned` (`internal/host/runs.go:22-27, 132-140`); `openDeployStore`; `release.ParsePublicKey(getenv("CARLOS_RELEASE_PUBKEY"), …)`; `runRefusedWords` (`internal/host/runevents.go:65`).
- Produces:
```go
type interactiveWorker struct {
    store   release.Store
    routes  func(host string) (*registry.Route, error)
    launch  runLauncher
    pub     ed25519.PublicKey
    box     string
    fleet   func() (name, token string, ok bool) // CARLOS_TUNNEL_NAME/_TOKEN when set
    allowed func(ctx context.Context, acct, app string) (bool, error) // appconfig.GetInteractive
    dial    func(ctx context.Context, url, origin string, h http.Header) (*websocket.Conn, error) // interactive.Dial
    events  activator.EventSink
    now     func() time.Time
    idle, max, grace time.Duration // the interactive constants; tests shorten them
    // mu; noted map[host]provision.Record; seen map[id]bool; active map[host]*sessionRun
}
func newInteractiveWorker(...) *interactiveWorker
func (w *interactiveWorker) note(rec provision.Record) // InteractiveSeen: remember, never block
func (w *interactiveWorker) pass(ctx context.Context)
func armInteractivePass(svc *activator.Service, reg *registry.Registry, events activator.EventSink, judge *provision.LifetimeJudge) // amended (PF-19)
func withInteractiveHook(cfg provision.ReconcileConfig) provision.ReconcileConfig
func runInteractivePass(ctx context.Context)
func sessionStartedLine(id, by string) string                 // RFS-6-C48
func sessionEndedLine(id string, e interactive.End) string    // RFS-6-C49 to C57
```
For each noted record, `consider` checks, in this order:
1. The row is owned (`runsWorker.owned`'s rule) and, for an HA route, `holds(rec.Host)` (amended, PF-15), else ignore.
2. The marker's id is not seen yet.
3. Read the grant at `GrantKey` and verify it under `pub`. A forged or unreadable grant is logged once and ignored, and the box never dials.
4. Account, app and host match the record, and `now` is before `PickupBy`, else ignore.
5. Dial `grant.Attach` with `X-Carlos-Session-Token: grant.Token` and `X-Carlos-Box`, plus the fleet credential when `fleet()` is ok.
6. Read `Open` within `OpenWait`.

Then it refuses over the connection, as End refused, for:
- an incarnation that differs from the record's (`incarnation`);
- `allowed` answering false (`off`);
- `rec.ImportUncommitted()` (`import`);
- `RunCmd` errors: `ErrCmdClaim` is `claim`, `ErrCmdNotNested` is `flat`, `*CmdWakeError` is `wake` with its member-safe reason in `Detail`, `ErrTTYBusy` is `busy`.

A newer session id for a host whose session this worker still runs ends the old one first, as `replaced`. The worker calls `RunCmd` with `CmdSpec{RunID: id, TTY: &activator.TTYSpec{Term, Cols, Rows}, Process: open.Process, Args: open.Argv}` (rev 2, P1-2). Before `RunCmd`, the worker sends Status `starting`; after it returns a handle, Status `started` and the `opened` log line.

The bridge:
- master to `KindData` (reads of at most 32 KiB);
- `KindData` to the master, resetting the idle timer;
- `KindResize` to `Terminal().Resize`;
- `KindAlive` both ways every `KeepaliveEvery`, with the read deadline at `KeepaliveLost`.

Endings:
- The master reads EIO, then `Poll` reports done: End exited, with `Exit` from `ExecMainStatus`, after the last output frame.
- Idle or max reached, a console End hangup, or the connection lost: `Hangup()`. If `Poll` is not done within `grace`, `Stop`.
- The handle's `Interrupted()` reason: End interrupted, with the reason in `Detail`.
- After every end: `Stop`, `Release`, and the `ended` log line.

The worker never writes the bucket.

- [ ] **Step 1: Write the failing tests**

```go
func TestInteractiveWorkerIgnoresAForgedGrant(t *testing.T) // grant signed by another key -> dial never called, launcher never called
func TestARestartedWorkerCannotRelaunchAnEndedSession(t *testing.T) // rev 4 (Astra R3 P2): a real console.Server (as TestInteractiveSessionEndToEnd);
//   a session runs on worker A and ends early; a new worker B (empty seen, as after an agent restart) is noted the same record, its grant valid
//   and PickupBy ahead: B dials, the box door answers 404, B's launcher RunCmd is never called, and B logs the refusal once and marks the id seen
func TestInteractiveWorkerPassesTheProcessThrough(t *testing.T) // rev 2 (P1-2): Open{Process "console"} -> the launcher's CmdSpec.Process "console", Args nil; Open{Argv} -> Process "", Args the argv
func TestInteractiveWorkerRefusesWhenTheAppDisallows(t *testing.T) // C9, box half: allowed false -> End{Refused: "off"} on the connection; launcher.RunCmd never called
func TestInteractiveWorkerMapsLaunchRefusals(t *testing.T) // ErrCmdClaim -> claim, ErrCmdNotNested -> flat, *CmdWakeError -> wake + Detail, ErrTTYBusy -> busy
func TestInteractiveWorkerOnlyActsOnOwnedRows(t *testing.T)
func TestInteractiveWorkerOnAnHARouteOnlyWhenItHoldsTheHost(t *testing.T) // amended (PF-15): rt.HA true and holds false: no grant read (a counting store), no dial;
//   holds true: dials; rt.HA false: holds never consulted
func TestInteractiveWorkerReadsRecordsJudged(t *testing.T) // amended (PF-19): with a judge and a host incarnation slot that no longer vouches for the record: no grant read, no dial
func TestHoldsAwake(t *testing.T) // activator, cmd_test.go: an awake owned entry -> true; asleep, stopping, a lost lease, no entry -> false
func TestInteractiveWorkerPresentsTheFleetCredential(t *testing.T) // fleet ok -> Authorization "Bearer tok" and Carlos-Tunnel-Name "f/box-a" on the dial
func TestInteractiveWorkerEndsAnIdleSession(t *testing.T) // idle 50ms -> Hangup then End idle
func TestInteractiveWorkerHangsUpThenStops(t *testing.T) // console End hangup -> Hangup(); unit not done within grace -> Stop() called
func TestInteractiveWorkerReportsAnInterruption(t *testing.T) // Interrupted() "the instance was restarted" -> End interrupted, Detail that text
func TestInteractiveWorkerWritesNothingToTheBucket(t *testing.T) // a store wrapper failing every Put/Delete; a full session still ends exited
func TestInteractiveSessionEndToEnd(t *testing.T) // linux, interactive_e2e_linux_test.go: a real console.Server on httptest and a real worker;
//   the launcher fake's Terminal is a real pty whose slave runs /bin/cat (started by the test); a client from interactive.Dial
//   opens the session, sends "hello\r", reads "hello"; sends a resize and the slave's TIOCGWINSZ reads it back; sends 0x04, gets End exited 0;
//   the audit has interactive-start and interactive-end; the record has no marker afterwards
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/host/ -run 'TestInteractiveWorker|TestInteractiveSessionEndToEnd|TestARestartedWorkerCannotRelaunchAnEndedSession' -count=1` and `TMPDIR=/tmp/k go test ./internal/activator/ -run TestHoldsAwake -count=1`
Expected: FAIL.

- [ ] **Step 3: Implement the worker and wire it**

Arm it only with an activator, a registry, a store and a parseable `CARLOS_RELEASE_PUBKEY`. Otherwise log `agent: interactive sessions disabled: <why>` once.

- [ ] **Step 4: Run them and see them pass**

Run the Step 2 command and `go test ./internal/host/ -run 'TestRuns|TestReconcileHooks' -count=1`. Expected: PASS.

- [ ] **Step 5: Commit** (built list: RFS-6-C48 to C57)

```bash
git add internal/host internal/activator approved_rootfs_copy_test.go docs/superpowers/plans/2026-10-24-rootfs-apps-copy.md
git commit -m "agent: the box's interactive session worker (rootfs plan 6)"
```

---

### Task 13: The CLI, `carlos run -it` and `carlos console`

**Files:**
- Create: `interactive_cli.go`, `interactive_term_unix.go` (`//go:build linux || darwin`), `interactive_term_linux.go`, `interactive_term_darwin.go` (the termios ioctl numbers), `interactive_term_other.go` (`//go:build !linux && !darwin`)
- Modify: `run.go:28-32` (usage gains RFS-6-C01), `:41-88` (`runOpts.interactive`; flags `it` and `interactive`; RFS-6-C03 to C05), `:757-790` (`runRun` hands `-it` to `runSession`)
- Modify: `main.go:90` (`case "console": runConsole(args)`)
- Test: `interactive_cli_test.go`, `run_test.go`
- Every line number above is as of 2026-10-24: see preflight §1 row 13 for today's (`parseRunArgs`, `runRun`, the `case "run"` dispatch; no `console` verb exists yet).

**Amended 2026-10-30 (PF-11, PF-12).**
- `carlos run` has gained `--idempotency-key` (5c7b0fa6). A session is never replayed, so `parseRunArgs` refuses `-it` (or `--interactive`) together with `--idempotency-key`, using RFS-6-C65's approved text. The check sits beside C03 to C05, before any dial, and exits 2 with the usage text after it, as the other parse refusals do.
- Do not write RFS-6-C65 until the copy review has approved it. The same commit adds "RFS-6-C65" to `rootfsCopyIDs` (if the review's commit did not) and to `rootfsCopyBuilt`.
- Rewrite the deck's file cells of RFS-6-C01 to C31 and C65 to the paths written (PF-12).

**Interfaces:**
- Consumes: Task 2's `Dial`, frames, `WebSocketURL`; `resolveMode`, `resolvedAccount`, `resolvedApp`, `apiPath`, `printUsing`, `sess.c.base`, `sess.c.token` (`auth.go:391-395`).
- Produces:
```go
type terminal interface {
    MakeRaw() (restore func() error, err error)
    Size() (cols, rows uint16, err error)
    Resizes() (<-chan struct{}, func()) // SIGWINCH on unix
    IsTerminal() bool                    // stdin and stdout both
}
func newTerminal(in, out *os.File) terminal // !linux&&!darwin: IsTerminal false, MakeRaw returns errTermUnsupported (RFS-6-C07)
type sessionClient struct {
    dial func(ctx context.Context, url, origin string, h http.Header) (*websocket.Conn, error)
    term terminal
    in   io.Reader; out, errw io.Writer
}
func runSession(ctx context.Context, c sessionClient, url, origin, token, host, app string, open interactive.Open) int
func sessionExit(host, app string, e interactive.End) (code int, line string)
func runConsole(args []string)
```
`runSession`:
1. Refuse when `!term.IsTerminal()` (RFS-6-C06, exit 2).
2. Dial `WebSocketURL(origin + apiPath(acct, app, "/instances/<host>/interactive"))` with `Authorization: Bearer <token>`. A failed dial is RFS-6-C16, exit 1. An HTTP refusal before the upgrade prints the console's sentence, exit 2.
3. Send `Open`, with Term from `$TERM` and the terminal's size.
4. Print Status lines (C13 to C15) to stderr before raw mode.
5. Enter raw mode on `started`.
6. Bridge stdin to `KindData` (4 KiB reads), `KindData` to stdout, and resizes to `KindResize`, with keepalives.
7. On every exit path, restore the terminal first, then print `sessionExit`'s line and exit with its code.

A Ctrl-C before `started` (cooked mode, SIGINT) closes the connection and exits 130 with RFS-6-C23. After `started`, Ctrl-C and Ctrl-D are bytes for the remote terminal. SIGTERM or SIGHUP to the CLI restores the terminal and closes the connection.

Exit codes from `sessionExit`:

| End | code | line |
|---|---|---|
| exited | the command's status | none |
| idle / limit | 124 | C19 / C20 |
| interrupted / lost | 125 | C21 / C22 |
| cancelled | 130 | C23 |
| expired | 3 | C18 |
| refused by the box (`flat`, `claim`, `wake`, `off`, `incarnation`, `import`, `busy`, other) | 3 | C24, C25, C26, C27, C28, C29, C30, C31 |
| refused by the console (Detail set) | 2 | the Detail sentence |
| the console connection lost (no End) | 1 | C17 |

- [ ] **Step 1: Write the failing tests** (a fake `terminal` and an `httptest` WebSocket server playing the console)

```go
func TestParseRunArgsInteractive(t *testing.T) // "-it" and "--interactive" set it; with --file -> RFS-6-C03; --timeout given -> C04; --follow -> C05; no "--" command -> usage;
//   amended (PF-11): with --idempotency-key k1 -> exactly RFS-6-C65, and without -it the same key still parses as today
func TestRunConsoleTakesNoCommand(t *testing.T) // RFS-6-C11
func TestSessionRefusesWithoutATerminal(t *testing.T) // RFS-6-C06, exit 2, no dial
func TestSessionSendsOpenAndBridges(t *testing.T) // Open has argv, TERM from env ("" -> xterm-256color), size from the terminal; stdin bytes arrive as KindData; KindData lands on stdout
func TestSessionForwardsResizes(t *testing.T)
func TestSessionExitCodes(t *testing.T) // table over sessionExit: every row above
func TestSessionRestoresTheTerminalOnEveryExit(t *testing.T) // Review Focus 1: End exited, End refused after started, connection dropped, SIGTERM via the signal channel, a panic in the stdin copier: restore called once each time, before the last line
func TestConsoleSendsTheConsoleProcess(t *testing.T) // carlos console -> Open{Process: "console", Argv: nil}
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test . -run 'TestParseRunArgsInteractive|TestRunConsole|TestSession|TestConsoleSendsTheConsoleProcess' -count=1`
Expected: FAIL.

- [ ] **Step 3: Implement**

On unix, raw mode clears `ICANON|ECHO|ISIG|IEXTEN|IXON|ICRNL|OPOST` and sets `VMIN=1`, `VTIME=0`, the `cfmakeraw` set, through `unix.IoctlGetTermios`/`IoctlSetTermios`. The request numbers are `unix.TCGETS`/`TCSETS` on linux and `unix.TIOCGETA`/`TIOCSETA` on darwin. Size comes from `unix.IoctlGetWinsize(fd, unix.TIOCGWINSZ)`.

- [ ] **Step 4: Run them and see them pass; cross-compile the CLI**

Run the Step 2 command, then `GOOS=windows go build . && GOOS=darwin go build .`. Expected: PASS, then no output.

- [ ] **Step 5: Commit** (built list: RFS-6-C01 to C31, and C65 once approved)

```bash
git add interactive_cli.go interactive_cli_test.go interactive_term_*.go run.go run_test.go main.go approved_rootfs_copy_test.go docs/superpowers/plans/2026-10-24-rootfs-apps-copy.md
git commit -m "cli: carlos run -it and carlos console (rootfs plan 6)"
```

---

### Task 14: Docs

**Files:**
- Modify: `docs/site/cli.md` (`### carlos run` gains RFS-6-C58 and C61; a new `### carlos console` section, RFS-6-C59; `carlos apps set` gains RFS-6-C60); see preflight §1 row 14 for today's headings

**Amended 2026-10-30 (PF-12, PF-13).** Task 7a has already put RFS-3-C27 in `### carlos run`, as its own paragraph after the one on hibernating instances. C58 goes after C27's paragraph, and C61 after the section's exit-code paragraph. No RFS-3-C28 sentence exists, so there is nothing to work around. Rewrite the deck's file cells of RFS-6-C58 to C61 to `docs/site/cli.md`, with the old cells as notes.

**Interfaces:**
- Consumes: the approved rows.
- Produces: the `### carlos console` heading `internal/docsite` requires for the new verb.

- [ ] **Step 1: Run the docsite gate and see it fail**

Run: `go test ./internal/docsite/ -count=1`
Expected: FAIL, because `console` is a dispatch verb with no heading on the CLI page.

- [ ] **Step 2: Write the sections from the approved rows, with fenced examples that use only real verbs**

```sh
carlos apps set shop --interactive on
carlos run -it --app shop --instance shop.example.com -- bin/rails console
carlos console --app shop --instance shop.example.com
```

- [ ] **Step 3: Run the docsite gate and the copy gate**

Run: `go test ./internal/docsite/ -count=1` and the series copy gate (Plan 1 Task 1's test, `-run` its name). Expected: PASS, with every RFS-6 id built and applied, and no em dash.

- [ ] **Step 4: Commit** (built list: RFS-6-C58 to C61)

```bash
git add docs/site/cli.md approved_rootfs_copy_test.go docs/superpowers/plans/2026-10-24-rootfs-apps-copy.md
git commit -m "docs: interactive sessions (rootfs plan 6)"
```

---

### Task 15: Production-wired witnesses for C9, and the dev-box checklist

**Files:**
- Create: `internal/host/interactive_rootrunner_linux_test.go` (`//go:build linux && rootrunner`, the pattern of `internal/host/dbreads_rootrunner_linux_test.go:1-60`)

**Amended 2026-10-30 (PF-1, PF-8).** The witness's rootfs half (a session on a rootfs instance, and the dev-box check against one) needs Task 7a's rootfs start. Add one witness: `TestRootfsRunIsInsideTheInstance`, which runs `carlos run` through the real rootfs cmd unit on an arm64 runner. Its report's `/proc/self/cgroup` ends in `carlos-instances-<host>.slice/carlos-instance-rootfs-cmd@<host>.service`, and its `/` is the image's (C5). The roll goes dev first, because Task 5 adds `pts-private` to the binary probe, which gates `NestedOK` on every box. After the dev roll, check that each dev box still passes the nested gate (the control service's `/ready` with the probe report, which `NestedOK` and `NestedReady` read) before any flagship box takes the release.

**Interfaces:**
- Consumes: everything above; the root runner (role `carlos-root-runner`, `root-runner.py`).
- Produces: the witness; nothing for later tasks.

- [ ] **Step 1: Write the witness**

```go
// Real units installed by ensureSystemUnits into /etc; the real control service; this test binary at /opt/carlos/carlos
// and as the live link of two instances, a.example.com and b.example.com, both nested; the agent half as carlos in a child process.
func TestInteractiveSessionIsInsideTheInstance(t *testing.T)
//  1. StartCmd(TTY) for a.example.com through the real ExecBackend; the payload (this binary, argv "session-payload") runs on the pty and prints a report
//  2. the report's /proc/self/cgroup line ends in carlos-instances-a.example.com.slice/carlos-instance-tty@a.example.com.service   (slice, C5/C9)
//  3. readdir(/data/instances) lists only a.example.com's id; /opt/carlos/live holds only a.example.com   (namespace)
//  4. readdir(/dev/pts) is empty and open(/dev/ptmx) fails   (pts-private)
//  5. tty -s succeeds on fd 0, and fd 0 is the agent's pty (same TIOCGPTN as the master)
//  6. from a session on b.example.com, open("/dev/pts/<a's N>") fails with ENOENT; from the host as carlos it fails with EBUSY (TIOCEXCL)
//  7. a non-root connect to a.example.com's tty.sock before PID 1 gets no fd, and the unit still starts
func TestInteractiveSessionRefusedWhenTheAppDisallows(t *testing.T)
//  the box worker against the real activator with app config interactive=false: End refused "off"; systemctl shows no carlos-instance-tty@ unit ever started (C9)
```

- [ ] **Step 2: Run it on the root runner**

Run on the runner: `go test -tags rootrunner ./internal/host/ -run 'TestInteractiveSession|TestRootfsRunIsInsideTheInstance' -count=1 -v`
Expected: PASS, with the report lines in the log. If an assertion fails, fix the template or code in its task; do not edit the witness.

- [ ] **Step 3: The dev-box checklist** (after merge and roll, dev first)

0. (Amended 2026-10-30, PF-8.) Roll dev first. Before anything else, check that every dev box still reports `nested` readiness with the new `pts-private` probe line. If a box lost it, stop the roll: the probe's production wiring (Task 5) is wrong on that box.
1. `carlos apps set <app> --interactive on` as an owner. Then `carlos run -it` against a nested binary instance, and against a rootfs instance on a dev fleet box (the R10 box only with Paul's approval of this use: R10 covers Plans 2 and 4's checks).
2. In the session, run `cat /proc/self/cgroup` and `ls /data/instances /dev/pts`. Expected: the instance's own slice, its own directory, an empty `/dev/pts`.
3. Resize the window and see the REPL redraw. Press Ctrl-C in `sleep 100` and get the prompt back. Press Ctrl-D in `rails console` and see the CLI exit 0.
4. Pull the network for 60 s. Expected: the CLI says RFS-6-C17, and `systemctl list-units 'carlos-instance-tty@*'` on the box is empty within two minutes.
5. Leave a session idle 30 minutes. Expected: exit 124, RFS-6-C19.
6. Open a session on a hibernated instance. Expected: it wakes first and does not hibernate while the session is open.
7. Run `carlos restart` during a session. Expected: exit 125, "the instance was restarted".
8. `carlos console` on an app with no declared console. Expected: RFS-6-C33, exit 2.
9. Turn the setting off. Expected: RFS-6-C27.
10. `carlos logs` shows the open and end lines. The audit shows `interactive-start` and `interactive-end` with who, which instance and the exit.

- [ ] **Step 4: Cross-compile once**

Run: `GOOS=darwin go build ./... && GOOS=windows go build ./... && GOOS=linux GOARCH=arm64 go build ./...`. Expected: no output.

- [ ] **Step 5: Commit**

```bash
git add internal/host/interactive_rootrunner_linux_test.go
git commit -m "witness: an interactive session is inside its instance (rootfs plan 6)"
```

---

### Task 16: `carlos run` on fleet boxes over the box door (Paul's ruling R7)

A fleet box cannot make a run's bucket writes (the pickup CAS on the record, the `runs/<id>/out/` chunks, `result.json`: the store door refuses them, Plan 3 D4). This task carries the run over the same box-dials-the-console door a session uses: the console signs a grant per run, the box dials, and the console makes every bucket write on the box's behalf. The CLI, `request.json`, the record's `ActiveRun` and the output the CLI polls are unchanged, so `carlos run` behaves on a fleet box as it does anywhere else. Platform and single-tenant boxes keep today's bucket path.

**Files:**
- Modify: `internal/interactive/grant.go` (`Grant.Kind`), `interactive.go` (the run constants and keys); tests beside them
- Create (rev 4, Astra R3 P1, the witness harness): `run_cutover_witness_test.go` in the root package, `package main`, with `//go:build carlos_cutover_witness`. It holds the two real-CLI expiry witnesses. `internal/console/cutover_witness_controls.go`, with `//go:build carlos_cutover_witness`, holds the console controls they need. Modify `.amadan/test-gate.sh`: one more job runs them in the gate (Step 2 below).
- Create: `internal/console/apirunsbox.go`, `internal/console/apirunsbox_test.go`; Modify: `internal/console/apiruns.go` (admission writes the grant for a fleet-placed record; `runClassRefusal` loses its fleet arm), `internal/console/interactivehub.go` (run relays beside sessions), `internal/console/runsweep.go` (expire unattached relays), `server.go` (register `GET /api/box/runs/{id}`), `testdata/claim-routes.txt`, `claim_invariant_fixtures_test.go`
- Modify: `internal/host/runexec.go`, `internal/host/runs.go` (the runs worker's writes go through a `runSink`; a fleet box uses the relay sink); Create: `internal/host/runrelay.go`, `internal/host/runrelay_test.go`
- Modify: `docs/site/cli.md` (strike RFS-3-C28's sentence, write RFS-6-C62), the series deck (strike RFS-3-C28, add RFS-6-C62 to C64), `approved_rootfs_copy_test.go`
- Modify (amended 2026-10-30): `plan3_groups_test.go` (RFS-3-C28 leaves `plan3CopyRuns`), `internal/console/lifetimes_cutover.go` (`lifetimesExempt` names `interactive.RunAttachPathPrefix`)
- Every line number in this task is as of 2026-10-24: see preflight §1 row 16 for today's (`recordIncarnation`, `runFinishOurs`, `execute`, `launchable`, `finish`, `cleanUp`, `pickup`, `pickedAnyway`, `RunPick`, `RunFinish`, the store door's ACLs).

**Amended 2026-10-30 (PF-1, PF-4, PF-13, PF-15, PF-16, PF-19, PF-23, PF-30).**
- **Rootfs runs (PF-1).** Task 7a has made a rootfs run work on a platform box. This task's fleet path carries the same `RunCmd`, so a rootfs instance on a fleet box runs `carlos run` too, which is what RFS-6-C62 claims. Add `TestFleetRunsWorkerRelaysARootfsRun`: the real runsWorker over `relayRunSink`, with a rootfs route and the fake launcher, completes a run, and the console-written `result.json` has its exit. The run directory stays the activator's to remove (`AfterSettled`, Task 7a) on both sinks.
- **Lifetimes (PF-4).**
  - `/api/box/runs/{id}` is in `lifetimesExempt`, so the relay connection, open as long as the run, holds no unit.
  - Each record step of `relayRun` is its own `s.lifetimesStep(ctx, true, …)`: the pickup CAS with its read-back, the finish CAS, and rule 5's lost-run finish.
  - Chunk `Put`s and `result.json` are `runs/` objects, not record work, so they take no unit and go on while the gate drains.
  - **A fleet run still queued when the gate starts draining is not picked; it expires (rev 2, Astra R1 P1-5).** The numbers: the pickup window is `runs.PickupWindow` = 60 s from admission (`internal/runs/runs.go:32`). The gate activates no sooner than `lifetimeSettle` = 60 s after the later of the drain's start and the last legacy unit's end (`internal/console/lifetimes_cutover.go:44`, `activateWhenDrained`). The pickup is a console record CAS, which the gate refuses while draining. No run is admitted during draining either: the create is a mutating request, and `TestDrainingRefusesEveryClaimsOffMutation` holds that. So a fleet run queued when the drain starts has at most 60 s of window left and needs at least 60 s of drain. It can never be picked before its deadline, and a retry after activation could never fit. The plan therefore refuses it up front, with no retry:
    - The relay answers `RunPicked{State: RunStateNotPicked, Why: RunNotPickedCutover}` and closes. `RunPicked` gains a `Why` field and the constant `RunNotPickedCutover` (in Interfaces below).
    - The box's relay sink marks the run id done in its `unfit` map, as for a request it refused. It never dials it again. It writes no result, and the record is unchanged.
    - **What the CLI sees, against the real gate (rev 3, Astra R2 P1).** The CLI does not exit at the pickup deadline. When `followRun` (`run.go`) finds the run still queued at `expireAt`, it POSTs `…/runs/{id}/expire` (`runAPI.expire`). While the gate drains, that POST is refused with 503 (`serveAdmitted`: a mutating request, `msgLifetimesDraining`). A 503 is not a `runConsoleError`, since `runAnswer` types only 4xx that way, so `expireAt` is kept, and the CLI asks again on each poll, about once a second. Its status GETs are admitted as reads, so it keeps following. It never sees a terminal state during the drain, and `runPageGiveUp` (2 min, which counts only polls with no state) never fires.
    - **Activation.** The gate activates once `lifetimeSettle` (60 s) has passed since the later of the drain's start and the last legacy unit's end. It happens on the next cutover watch pass (every `lifetimesWatchInterval`, 10 s) or on the operator's next cutover-door poll, whichever comes first.
    - **The terminal expiry.** After activation, one of two paths lands it first:
      - the CLI's next expire POST, at most about 1 s after activation, expires the run itself and prints today's `runNotPickedUp` line ("not picked up within 60 seconds. the run did not start. try again"), exit 3;
      - or the console's run sweep (`sweepExpireQueued`, one `lifetimesIteration` pass every 30 s) expires it first. Then the CLI's next poll reads `RunExpired` and prints the same line, exit 3.

      Either way the record ends `RunExpired` with the `RefusedExpired` result, written exactly once (the expiry is a CAS on the queued state, so the loser's write fails or reads the terminal state). The CLI exits 3 only after that terminal expiry has landed. No new string is needed.
    - Platform-box runs are unaffected: their pickup is the box's own record write, which the console's gate does not govern.
  - A run picked before the drain keeps running through it: chunks and `result.json` land, since `runs/` is not record work. Its finish CAS, refused while draining, is retried in a fresh `lifetimesStep` each time, with backoff from 250 ms doubling to 5 s. It goes on until the CAS lands, until the record no longer names the run as the hello's (`ErrRunConflict`), or until the console stops. The CAS lands on the first attempt after activation. Activation comes on the cutover watch's next 10 s pass or the operator's next cutover poll, once `lifetimeSettle` has passed, and the backoff adds at most 5 s after it (rev 3: the earlier "at most `lifetimeSettle` plus 5 s" left out the watch's cadence). If the console stops first, today's lost sweep finishes the run at `Deadline + runs.LostAfter` (1 h). It keeps the relay's `result.json`, because `runs.WriteResult` is create-only.
  - The run admission's grant `Put` is part of the create request's own mutating unit, as `request.json` is today.
- **Request budget for a fleet run, on the console (rev 3, the same accounting as Task 10).** These are the console's requests beyond today's run admission, which is unchanged except for the grant:
  - 1 run-grant PUT at admission. `RunGrantKey` is under `apps/<acct>/<app>/runs/`, and `runs` is a data prefix (`dataPrefixes`, `internal/release/changeindex.go`), so it bumps no index.
  - Before the pickup, 1 `request.json` GET (`runs.ReadRequest`, `internal/runs/store.go`), which the relay reads to set the pickup's deadline (rev 4, Astra R3 P2).
  - The pickup and the finish, each one `updateRecord`: a judged read (2 GETs, or 1 legacy) and a conditional PUT. Each landed PUT then bumps the index, 1 GET and 1 PUT.
  - Per output chunk, 1 PUT. Then 1 `result.json` PUT. Both are under `runs/`, so they bump no index.
  - In total, beyond the chunks: judged 1 + 1 + 2 × (3 + 2) + 1 = 13 requests, and legacy 1 + 1 + 2 × (2 + 2) + 1 = 11. The terms are the grant PUT, the `request.json` GET, the two transitions with their index bumps, and the result PUT (rev 4; rev 3 left out the `request.json` GET).
  - Not in this subtotal: today's run traffic, which Task 16 does not change. That is the run's admission (`request.json` and input PUTs), the CLI's follow polls, its expire, cancel and ack POSTs, the console's reads behind them, and the run-start and run-end audit rows (console SQL).
  - Retries are as in Task 10: record CAS, judge rounds, and index CAS up to 4 attempts in 2 s. A finish refused while draining is a lifetimes refusal, decided before any store call, so it costs no request until activation.
  - The box makes no bucket write. Its reads are today's (`request.json`, inputs, the record), plus 1 run-grant GET.
- **Fleet owner (PF-16).** The run door uses Task 11's `fleetIdentityOK(reg, name, token, fleet, rec.Account)`, the owner check included.
- **Region HA (PF-15) and judged reads (PF-19).** `sinkFor` and the relay act on an HA route only when `HoldsAwake(rec.Host)`, as Task 12 does. Every record read in the relay sink (the read-back after `RunPicked`) goes through `judgedRecord` under the box judge.
- **Boot (PF-30).** `RunHello.Boot` is `newBootID()`, the agent process's id. Comment it "agent boot". It is never the kernel boot id that #451 writes into the legacy lease owner.
- **RFS-3-C28 (PF-13).** It was never built: no `cli.md` sentence, not in `rootfsCopyBuilt`. Step 5 marks it `struck` in the deck, adds it to `rootfsCopyStruck`, and takes it out of `plan3CopyRuns`, or `TestPlan3CopyGroups` reports a group naming a row that is not live. It removes no sentence. RFS-6-C62 is written as its own paragraph after Task 7a's RFS-3-C27.
- **Perf ring (PF-23).** `consolePerfSkip` skips `interactive.RunAttachPathPrefix` (Task 10's clause).
- **Census (PF-14).** `PROPOSED-rootfs-apps-6` rows go through `make census-propose`, and Astra approves on #280.

**Interfaces:**
- Consumes: Task 2's `Grant`, `SignGrant`, `VerifyGrant`, `MintToken`, `TokenMatches`, `DialFrame`, `SendFrame`/`Receive` at `RunMaxFrame`; Task 11's `fleetIdentityOK` and box-door shape; Task 12's dial (`fleet()` credential, `X-Carlos-Box`); `runs.RequestKey`, `ChunkKey`, `ResultKey`, `runs.Result`, `runs.PickupWindow`; the existing run admission (`apiruns.go`) and the box's `runsWorker` (`internal/host/runexec.go:127-470`).
- Produces:
  ```go
  // internal/interactive
  const (KindSession = "session"; KindRun = "run")          // Grant.Kind; "" reads as KindSession (Task 2's grants)
  const RunAttachPathPrefix = "/api/box/runs/"
  func RunGrantKey(acct, app, runID string) string           // runs.Prefix(acct, app, runID) + "grant.json"
  func RunAttachURL(origin, runID string) string
  // Grant gains Kind string `json:"kind,omitempty"`; VerifyGrant checks ID by kind (ValidID for a session,
  // runs.ValidID for a run) and Attach's prefix by kind. The signature domain is unchanged; Kind is inside the payload.
  // The run relay's connection runs at RunMaxFrame at both ends (Task 2; finding 11): the box dials with DialFrame(..., RunMaxFrame)
  // and sends with SendFrame(..., RunMaxFrame); handleBoxRun sets ws.MaxPayloadBytes = RunMaxFrame after the upgrade. Sessions keep MaxFrame.
  // Frames, in order (finding 12):
  //   box -> console: KindOpen, a RunHello, first and once;
  //   console -> box: KindStatus, a RunPicked: State RunStatePicked once the pickup CAS has landed, or RunStateNotPicked when it has not;
  //   box -> console, only after picked: KindData, each RunChunkHeader bytes (seq uint64 big-endian, stream byte runs.StreamOut or
  //     runs.StreamErr, 3 zero bytes) then one chunk body of 1..runs.ChunkBytes bytes, so a full chunk is one frame; then KindEnd with a runs.Result JSON;
  //   KindAlive both ways, as for sessions.
  type RunHello struct {
      Schema int    `json:"schema"` // 1
      Run    string `json:"run"`    // must equal the door path's id
      Box    string `json:"box"`    // runsWorker.box (BoxLabel()), stored as RunState.Box
      Boot   string `json:"boot"`   // runsWorker.boot (newBootID(), this agent process's id), stored as RunState.BootID; never the record's incarnation
  }
  type RunPicked struct {
      State    string    `json:"state"` // RunStatePicked or RunStateNotPicked
      Box      string    `json:"box,omitempty"`
      Boot     string    `json:"boot,omitempty"`
      Deadline time.Time `json:"deadline,omitempty"`
      Why      string    `json:"why,omitempty"` // rev 2: RunNotPickedCutover when the console's lifetimes gate is draining
  }
  const (RunStatePicked = "picked"; RunStateNotPicked = "not-picked")
  const RunNotPickedCutover = "cutover" // rev 2: the box forgets the run for good and never redials it
  // internal/console
  func (s *Server) handleBoxRun(w http.ResponseWriter, r *http.Request) // the box door for runs: Task 11's refusals and credential rule
  func (s *Server) relayRun(ctx context.Context, rel *runRelay, box *boxConn) // performs, as the box would: the pickup transition, each chunk Put, result.json, the finish transition
  // internal/host
  type runSink interface {
      // Pickup answers the record the run launches from: bucketRunSink's is SetRecordRun(RunPick) with pickedAnyway's read-back, as today;
      // relayRunSink's is the record read back after the console's RunPicked (the rules below).
      Pickup(ctx context.Context, rec provision.Record, req runs.Request) (*provision.Record, error)
      Chunk(ctx context.Context, seq int64, stream string, body []byte) error
      Finish(ctx context.Context, rec provision.Record, req runs.Request, res runs.Result) error
  }
  type bucketRunSink struct{ /* today's writes, moved behind the interface unchanged */ }
  type relayRunSink struct{ /* one dialed connection; never touches the store */ }
  func (w *runsWorker) sinkFor(ctx context.Context, rec provision.Record, req runs.Request) (runSink, error) // fleet box: verify the grant at RunGrantKey and dial; else bucketRunSink
  ```

Rules:
- The console writes a run grant only for a fleet-placed record, at admission, after `request.json` and before the record's `ActiveRun` (so a box that sees the run sees its grant); a record off a fleet gets none and its box uses the bucket path exactly as today.
- A box picks the relay when it is a fleet box (`resolveFleetIdentity` succeeds); it reads `request.json`, input files (`runs.InputKey`) and the record through the door as today, since all are readable there. A grant that does not verify, or names another account, app, host or run, is ignored, logged once, and the run expires at its pickup window (the console's existing expiry). It never falls back to bucket writes, which the door refuses anyway.
- Cancellation stays the record's (`cancelRequested`): the box reads it as today.
- The console's relay is what makes the writes, through the same record transitions the box would call (`runFinishOurs`'s rule, with the box label and boot ID from the hello), so the record's run history, `carlos run --follow` and the audit rows are identical for both paths.
- **The pickup (finding 12).** The boot ID and the incarnation are different values and travel separately. The boot ID is the box agent process's id (`newBootID`, `internal/host/runs.go:77`): `RunPick` stores it and `launchable` (`runexec.go:327`) and `runFinishOurs` compare it. It reaches the console only in the `RunHello`. The incarnation names the instance's life (`recordIncarnation`): it is in `request.json` and the record, both of which the box reads through the door as today, and `execute` still compares them and reports `RefusedIncarnation` through the relay. It is never in the hello and never stands in for the boot.
  1. The box sends `RunHello{1, id, w.box, w.boot}` as its first frame.
  2. The console refuses (closes; a diagnostic, logged) a hello whose `Run` is not the path's id or whose `Box` or `Boot` is empty or longer than 128 bytes. Otherwise it reads `request.json` and runs `provision.SetRecordRun(..., provision.RunPick(id, hello.Box, hello.Boot, now.Add(req.Timeout())))`. An error is followed by a read-back with `pickedAnyway`'s rule (the run is this box's when `ActiveRun` names the id, `Box == hello.Box`, `BootID == hello.Boot`, state picked or cancel), because a CAS that landed can answer an error.
  3. A landed pickup is acknowledged with `RunPicked{RunStatePicked, hello.Box, hello.Boot, deadline}`; anything else with `RunPicked{State: RunStateNotPicked}`, and the console closes.
  4. The box starts nothing until it has `RunStatePicked` naming its own box and boot, within `interactive.OpenWait`, and has then read the record through the door and found it naming the run as its own under the same rule. Not picked, a mismatch, silence or a dropped connection: it closes, forgets the run and writes no result; whoever holds the run ends it. Only then does the worker call `w.start(exec)`, and `launchable` passes because the record carries this box's own box and boot.
  5. After a landed pickup, a box connection that drops before the box's `KindEnd` makes the console write the result itself, `runs.Result{Interrupted: runs.InterruptedLost}` with the last seq it stored, and the finish transition under the hello's box and boot, so the run does not wait for `runs.LostAfter`. The box, for its part, stops a run whose relay dropped (RFS-6-C64).
- Claim control: unchanged; a claim-armed box refuses as today (`ErrCmdClaim`), and a host-claim console refuses the box door with RFS-6-C35.

- [ ] **Step 1: Write the failing tests**

```go
func TestRunGrantVerifiesByKind(t *testing.T)            // a run grant with a run_ id verifies; a session grant's tty_ id under Kind run, or a run id under Kind session, is ErrGrantShape; Attach must end in RunAttachPathPrefix+id
func TestRunDoorAdmitsAFleetInstance(t *testing.T)       // apiruns: a record on fleet/home is 202 (Plan 3's fleet sentence is gone); the grant object exists at RunGrantKey; a platform-box record gets no grant
func TestBoxRunDoorNeedsTheFleetsOwnCredential(t *testing.T) // as TestBoxDoorNeedsTheFleetsOwnCredential, at /api/box/runs/{id}
func TestRelayWritesWhatTheBoxWouldHave(t *testing.T)    // a fake box sends its hello, waits for picked, sends two chunks and End{exit 0}: the record's ActiveRun moves queued -> picked -> done; runs.ChunkKey objects and result.json are byte-identical to what bucketRunSink writes for the same inputs
func TestRelayCarriesAFullSizedChunk(t *testing.T)        // finding 11: a chunk of exactly runs.ChunkBytes (262,144) bytes crosses as one frame and is stored byte for byte; a frame one byte larger, hand-built by the fake box, is refused by the door's receive (websocket.ErrFrameTooLarge) and the run ends as lost (rule 5)
func TestFleetRunsWorkerRelaysLargeOutput(t *testing.T)    // finding 11, the real runsWorker and chunker over relayRunSink: the fake launcher writes 600 KiB to spec.Stdout in one Write, which the chunker cuts into chunks of 262,144, 262,144 and 90,112 bytes in the bucket, and the CLI's poll reads all 614,400 bytes in order
func TestRunPickupUsesTheBoxBootNotTheIncarnation(t *testing.T) // finding 12: hello {Box "box-a", Boot "b00t"} on a record whose incarnation is "inc-1": ActiveRun.Box == "box-a", BootID == "b00t"; the real runsWorker's launchable passes with w.box "box-a", w.boot "b00t", and refuses with w.boot "inc-1"
func TestRelayWorkerStartsNothingBeforeThePickupAck(t *testing.T) // finding 12: a console seam delays RunPicked: the launcher's RunCmd is not called before it; RunStateNotPicked (the run was cancelled first) -> RunCmd never called, no result from the box; silence past OpenWait (shortened) -> never called, connection closed; a RunPicked naming another boot -> never called
func TestRunHelloIsChecked(t *testing.T)                   // another run's id, an empty boot, a 129-byte box: closed, no pickup CAS, the record unchanged
func TestRelayLostAfterPickupEndsTheRunAsLost(t *testing.T) // the fake box drops after RunPicked and one chunk: result.json has Interrupted InterruptedLost and LastSeq 1; ActiveRun is done under the hello's box and boot
func TestFleetRunsWorkerWritesNothingToTheBucket(t *testing.T) // a fleet runsWorker with a store failing every Put/Delete: the run completes through the relay; the CLI's poll reads the console-written output
func TestPlatformRunsWorkerIsUnchanged(t *testing.T)     // a platform box: bucketRunSink; no dial is attempted
func TestForgedRunGrantExpiresTheRun(t *testing.T)       // a grant signed by another key: no dial; the console's sweep expires the run at PickupWindow with today's result
// amended 2026-10-30:
func TestFleetRunsWorkerRelaysARootfsRun(t *testing.T)     // PF-1: as above, on a rootfs route
func TestRunRelayHoldsNoUnitAcrossACutover(t *testing.T)   // PF-4: a relay picked before the drain, streaming chunks; the cutover is asked: the gate drains
//   (the relay holds no unit) while chunks still land; the box's End during draining: result.json written at once, the finish CAS refused;
//   the gate clock (useLifetimesClock) advanced past lifetimeSettle and one lifetimesWatchOnce run: activation, then the finish lands once, judged
// rev 3 (Astra R2 P1), placed by rev 4 (Astra R3 P1): two witnesses, one per path to the terminal expiry. They are in the root package,
// run_cutover_witness_test.go (package main, //go:build carlos_cutover_witness), because followRun, runAPI and runTerm are package main's.
// They build the console as auth_e2e_test.go does in package main: console.Open, console.NewServer over a DirStore and a temp registry,
// httptest, and an apiSession{c: newConsoleClient(ts.URL, token)} for a member's CLI token. They reach the console's clock, watch and sweep
// only through the tagged controls in internal/console/cutover_witness_controls.go. Before NewServer (which captures the gate's clock):
// restore := console.UseLifetimesClockForTest(clock.Now), where clock is the test's own, starting at time.Now(). The real followRun over
// runAPI uses a runTerm whose now is clock.Now. The fleet and its box are created through registry.Registry (CreateFleet, then AddFleetBox
// with the sha256 hex of a token the test chose), and the test plays the box with interactive.DialFrame at RunMaxFrame.
// In both: a fleet run admitted at t0; the drain starts at t0+10s (the cutover door, POSTed with an operator's token) with no legacy unit
// left; the box dials at t0+20s and gets RunPicked{not-picked, Why "cutover"}, with the record unchanged and no result; the box's next two
// passes do not dial (a counting dial); from t0+60s every expire POST the CLI sends answers 503, and the CLI is still following at t0+69s (no
// exit, no line printed); at t0+70s the test calls srv.LifetimesWatchOnceForTest(ctx), which activates the gate; a pickup is never attempted
// after activation.
func TestQueuedFleetRunAtACutoverExpiresBySweep(t *testing.T) // the CLI's HTTP client (sess.c.httpc.Transport wrapped by a test RoundTripper)
//   holds its first expire POST sent after activation until released; at t0+71s srv.RunSweepPassForTest(ctx, clock.Now()) answers true
//   (admitted) and writes the expiry transition, the RefusedExpired result and one run-end row; the held POST is then released: RunExpire
//   conflicts and runTransitionRefused answers 409 "already ended" (a runConsoleError, so the CLI stops asking), writing nothing new; the CLI's
//   next poll reads RunExpired: exactly one runNotPickedUp line, exit 3
func TestQueuedFleetRunAtACutoverExpiresByTheCLI(t *testing.T) // RunSweepPassForTest is not called before the CLI's POST: the CLI's first
//   expire POST after activation answers 200 RunExpired: one runNotPickedUp line, exit 3; RunSweepPassForTest called afterwards writes nothing
//   (one RefusedExpired result, one run-end row)
// internal/console/cutover_witness_controls.go (//go:build carlos_cutover_witness; rev 4). Each control also panics outside a test binary
// (testing.Testing()), the pattern of UseSQLInstanceIdentityForTest (internal/console/claim_sql_instance.go). Each forwards to the
// production function and adds no behaviour:
//   func UseLifetimesClockForTest(now func() time.Time) (restore func())       // sets lifetimesNow, the gate's clock seam; call before NewServer
//   func (s *Server) LifetimesWatchOnceForTest(ctx context.Context)             // s.lifetimesWatchOnce(ctx): one marker read and activateWhenDrained
//   func (s *Server) RunSweepPassForTest(ctx context.Context, now time.Time) bool // one pass as StartRunSweep runs it: s.lifetimesIteration(ctx,
//                                                                                //   "run sweep", true, false, ...) around s.runSweepPass(ctx, now, false);
//                                                                                //   reports whether the gate admitted it
func TestCutoverWitnessControlsAreTagged(t *testing.T) // in internal/console, untagged: go/parser reads cutover_witness_controls.go: its first
//   line is "//go:build carlos_cutover_witness", it declares exactly these three functions, and each body is one call (or assignment) of the named
//   production function plus the testing.Testing() guard; no other file names the tag except run_cutover_witness_test.go and .amadan/test-gate.sh
func TestBoxRunDoorRefusesAFleetOfAnotherAccount(t *testing.T) // PF-16: as Task 11's, at /api/box/runs/{id}
func TestRelaySinkOnAnHARouteOnlyWhenItHoldsTheHost(t *testing.T) // PF-15: rt.HA and not held: no grant read, no dial
```

- [ ] **Step 2: Run them to make sure they fail**

Run: `go test ./internal/interactive/ -run 'TestRunGrant|TestRunFrames' -count=1`, `go test ./internal/console/ -run 'TestRunDoorAdmitsAFleetInstance|TestBoxRunDoor|TestRelay|TestRunPickupUsesTheBoxBoot|TestRunHelloIsChecked|TestForgedRunGrant|TestRunRelayHoldsNoUnitAcrossACutover|TestCutoverWitnessControlsAreTagged' -count=1`, `GOFLAGS=-buildvcs=false go test -tags carlos_cutover_witness . -run '^TestQueuedFleetRunAtACutoverExpires' -count=1` (rev 4: the two real-CLI witnesses, root package, matched by one pattern), `go test ./internal/host/ -run 'TestFleetRunsWorker|TestPlatformRunsWorker|TestRelayWorkerStartsNothing|TestRelaySinkOnAnHARoute' -count=1`
Expected: FAIL.

- [ ] **Step 3: Implement** as above. Move today's runs-worker writes behind `bucketRunSink` first, with no behaviour change, and run `go test ./internal/host/ -run 'TestRuns|TestRunResult' -count=1` (PASS) before adding the relay.

- [ ] **Step 4: Census, then run**

Add `route GET /api/box/runs/{id}` to `claim-routes.txt` and a refused fixture (409, `claimInteractiveUnsupportedMsg`). (Rev 4, Astra R3 P1.) Add one job to `.amadan/test-gate.sh`, beside the `rest` job: `start cutover-witness go test -count=1 -timeout 30m -tags carlos_cutover_witness -run '^TestQueuedFleetRunAtACutoverExpires' .` Without it, the gate, which passes no tags, would never build the tagged witnesses. The tag `carlos_cutover_witness` is used by those two tests, the controls file and this one gate line only. The .sh is a census unit, so it goes on the census card with the rest of this task. No production build sets the tag, and the controls file adds no behaviour: `TestCutoverWitnessControlsAreTagged` holds both. The runs worker change is agent code; the console's record and `runs/` writes are new Put sites: add them to the record-write census as Plan 1 Task 3 Step 4 does, `PROPOSED-rootfs-apps-6`, and the proposal on #280. Run the Step 2 commands and `go test ./internal/console/ -run 'TestClaimConsoleRouteCensus|TestClaimConsoleMutationInvariant|TestAPIRun|TestRunSweep' -count=1`. Expected: PASS.

- [ ] **Step 5: Docs and copy.** In `docs/site/cli.md`'s `carlos run` section, remove RFS-3-C28's sentence and write RFS-6-C62 in its place; mark RFS-3-C28 `struck` in the deck (it stays in `rootfsCopyIDs`, joins `rootfsCopyStruck`) and remove it from `rootfsCopyBuilt` (the gate's struck-row rule, Plan 1 Task 1), and add RFS-6-C62 to C64. (Amended 2026-10-30, PF-13: there is no C28 sentence and C28 is not in `rootfsCopyBuilt`. Strike the row, add it to `rootfsCopyStruck`, take it out of `plan3CopyRuns`, and write C62 as its own paragraph after RFS-3-C27's. Rewrite the file cells of C62 to C64 to the paths written, PF-12.) Run `go test ./internal/docsite/ -count=1` and `GOFLAGS=-buildvcs=false go test . -run 'TestRootfsCopy|TestRootfsBuilt|TestPlan3CopyGroups' -count=1`. Expected: PASS.

- [ ] **Step 6: The dev-box check** (ask Paul first: ruling R10 approved the dev fleet box for Plans 2 and 4's checks only, so using it, or any box, here needs his approval of that scope): `carlos run --app shop --instance <host> -- /rails/bin/rails runner 'puts ActiveRecord::Base.connection.tables.sort.join(" ")'` on the fleet instance prints the tables, `carlos logs` shows the run, and the box made no `runs/` write (the store door's refusal log is empty for it).

- [ ] **Step 7: Commit**

```bash
git add internal/interactive internal/console internal/host docs/site/cli.md docs/superpowers/plans/2026-10-24-rootfs-apps-copy.md approved_rootfs_copy_test.go plan3_groups_test.go internal/provision run_cutover_witness_test.go .amadan/test-gate.sh
git commit -m "carlos run: reach fleet boxes over the box-dials-the-console door (rootfs plan 6, ruling R7)"
```

---

## Calls made in this plan (for review)

- The box dials the console for each session, authorized by a grant signed with the release key. No console-to-box path and no new box setting (see the spec differences above).
- A session has its own role and units, so it runs beside a run. Sessions and runs do not block each other. A session does not block a move. A move in flight refuses a new session, and the move's freeze interrupts an open one. A deploy, a restart, a hibernation or a move ends an open session with the stop's reason.
- The agent allocates the pty and hands its far end to the trampoline over the unit's stdin socket, to a root peer only. `/dev/pts` is hidden in every instance namespace, which also stops tenants opening each other's terminals, and the slave carries `TIOCEXCL`.
- The per-app setting lives in the app's default config bundle. An owner turns it on, and any member may turn it off. Both doors and the box check it.
- Idle means no keystroke for 30 minutes; output does not count. The maximum is 6 hours, and there is no `--timeout` for sessions. The hangup grace is 10 s, then the unit's stop (SIGTERM, then SIGKILL 20 s later).
- No resume after a dropped connection in v1. The Windows CLI refuses `-it`.
- `carlos console` resolves `console` from the manifest of the version the instance's channel serves, on the console. For a binary app (no `processes`) it refuses with RFS-6-C33.
- A non-interactive `carlos run` on a fleet box is carried over the same door (Task 16, ruling R7): the box dials per run, and the console makes the record and `runs/` writes the store door would refuse the box.
- (Amended 2026-10-30.) `carlos run` reaches rootfs rows (Task 7a), without `--version`. At a rootfs instance's lease loss, root kills its run and session units outright, beside the generations and the workers (Call A1). A run's directory goes only once its unit is proven gone. Long connections hold no lifetimes unit, and each record write takes its own.

---

## String table

Every string is human text the plan introduces. Existing approved strings it reuses are not listed: run's not-an-instance, `runClassRefusal`, `runMovingMsg`, `runImportMsg`, `runTooManyMsg`, `runDirectModeMsg`, the argv refusals, and the activator stop reasons.

| ID | Where | Text |
|---|---|---|
| RFS-6-C01 | `run.go` usage | `carlos run --app <app> --instance <host> -it -- <arg>...` |
| RFS-6-C02 | `run.go` flag `-it`, `--interactive` | `run the command in a terminal session. what you type goes to it, and its screen comes back` |
| RFS-6-C03 | `run.go` | `-it takes no --file. a session reads from your keyboard instead` |
| RFS-6-C04 | `run.go` | `-it takes no --timeout. a session ends after 30 minutes without a keystroke, and after 6 hours at most` |
| RFS-6-C05 | `run.go` | `-it takes no --follow. a session cannot be picked up again once its connection is gone` |
| RFS-6-C06 | `interactive_cli.go` | `carlos run -it needs a terminal. run it from an interactive shell, or leave out -it to run the command without one` |
| RFS-6-C07 | `interactive_term_other.go` | `terminal sessions do not work on Windows yet. use carlos run without -it, or a macOS or Linux terminal` |
| RFS-6-C08 | `interactive_cli.go` usage | `usage: carlos console --app <app> --instance <host>` |
| RFS-6-C09 | flag `--app` | `the app whose console to open` |
| RFS-6-C10 | flag `--instance` | `the instance to open it on` |
| RFS-6-C11 | `interactive_cli.go` | `carlos console takes no command. it opens the console process the app's manifest declares. to run another command: carlos run -it --app <app> --instance <host> -- <command>` |
| RFS-6-C12 | `interactive_cli.go` | `carlos console works only through a signed-in console, and this shell is in direct bucket mode. unset CARLOS_DEPLOYMENT_BUCKET and CARLOS_DEPLOYMENT_DIR, then run carlos auth login --console <url>` |
| RFS-6-C13 | status | `%s: waiting for its box to open the session` |
| RFS-6-C14 | status | `%s: starting the session. a sleeping instance wakes first` |
| RFS-6-C15 | status | `%s: connected. the session ends when the command exits` |
| RFS-6-C16 | `interactive_cli.go` | `could not open a session connection to %s: %v` |
| RFS-6-C17 | `interactive_cli.go` | `lost the connection to %s. the box closes the session within two minutes` |
| RFS-6-C18 | `sessionExit` | `%s: no box opened the session within 60 seconds. its box may be running an older release, or may not reach the console` |
| RFS-6-C19 | `sessionExit` | `%s: the session ended after 30 minutes without a keystroke` |
| RFS-6-C20 | `sessionExit` | `%s: the session ended at its 6 hour limit` |
| RFS-6-C21 | `sessionExit` | `%s: the session was interrupted: %s` |
| RFS-6-C22 | `sessionExit` | `%s: the connection to its box dropped, so the session was closed` |
| RFS-6-C23 | `sessionExit` | `%s: the session was cancelled before it started` |
| RFS-6-C24 | `sessionExit` | `%s: the box is not on the nested layout yet, so it cannot open a session` |
| RFS-6-C25 | `sessionExit` | `%s: the box has host claims armed. it cannot open a session yet` |
| RFS-6-C26 | `sessionExit` | `%s: the instance did not wake. %s` |
| RFS-6-C27 | console door and `sessionExit` | `interactive sessions are off for %s. an owner can turn them on with carlos apps set %s --interactive on` |
| RFS-6-C28 | `sessionExit` | `%s was deleted and created again after this session was requested. the session did not start` |
| RFS-6-C29 | `sessionExit` | `%s is an import that is not committed yet. the session did not start` |
| RFS-6-C30 | `sessionExit` | `%s: its box is still closing the last session. try again in a minute` |
| RFS-6-C31 | `sessionExit` | `carlos run: the box did not open the session: %s` |
| RFS-6-C32 | console door | `%s already has an interactive session open, started by %s` |
| RFS-6-C33 | console door | `%s runs a release that declares no console process. add a console entry to processes in the app's manifest, or name the command: carlos run -it --app %s --instance %s -- <command>` |
| RFS-6-C34 | console door | `interactive sessions need this console to hold the release signing key` |
| RFS-6-C35 | console doors, host-claim | `interactive sessions are not available on this console yet. they need the host-claim launch protocol` |
| RFS-6-C36 | console door | `the session request is malformed` |
| RFS-6-C37 | console door | `could not open the session. try again` |
| RFS-6-C38 | setting door | `only an owner of the account can turn interactive sessions on` |
| RFS-6-C39 | setting door | `say whether interactive sessions are on or off` |
| RFS-6-C40 | setting door audit detail | `turned interactive sessions %s for %s (%s)` |
| RFS-6-C41 | `apps_swap.go` usage | `  --interactive on\|off    whether members may open a terminal session on the app's instances, with carlos run -it or carlos console. it is off until an owner turns it on. a session can read and change everything the instance can` |
| RFS-6-C42 | flag `--interactive` | `on or off: whether members may open terminal sessions on the app's instances` |
| RFS-6-C43 | `apps_swap.go` | `apps set: --interactive is on or off, not %q` |
| RFS-6-C44 | `apps_swap.go` | `%s: interactive sessions are on. any member can open a terminal on its instances with carlos run -it` |
| RFS-6-C45 | `apps_swap.go` | `%s: interactive sessions are off` |
| RFS-6-C46 | `apps_swap.go` | `apps set: the change did not stick (the console stored interactive %s). run it again` |
| RFS-6-C47 | `apps_swap.go` `appsSetNothing`, replaces IP1-57 (revised 2026-10-30, PF-10; approved unchanged by Paul's copy review, 2026-10-30) | `apps set: nothing to set. Pass --swap, --swap-concurrency, --egress-allow, --size or --interactive` |
| RFS-6-C48 | `carlos logs` | `interactive session %s opened by %s` |
| RFS-6-C49 | `carlos logs` | `interactive session %s ended with exit %d after %s` |
| RFS-6-C50 | `carlos logs` | `interactive session %s ended after %s: %s` |
| RFS-6-C51 | `carlos logs` reason | `30 minutes passed without a keystroke` |
| RFS-6-C52 | `carlos logs` reason | `it reached its 6 hour limit` |
| RFS-6-C53 | `carlos logs` reason | `the person's connection closed` |
| RFS-6-C54 | `carlos logs` reason | `the box lost its connection to the console` |
| RFS-6-C55 | `carlos logs` | `interactive session %s did not start: %s` |
| RFS-6-C56 | `carlos logs` refusal | `interactive sessions are off for this app` |
| RFS-6-C57 | `carlos logs` refusal | `the box was still closing the last session` |
| RFS-6-C58 | `cli.md`, `### carlos run` | `With -it, the command runs in a terminal session instead: what you type goes to it and its screen comes back, so a REPL or a shell works. The app must allow it first, with carlos apps set <app> --interactive on, which only an owner can do. A session ends when the command exits, after 30 minutes without a keystroke, after 6 hours, or soon after your connection drops. A deploy, a restart or a move of the instance ends it too. Ctrl-C and Ctrl-D go to the command. One session at a time per instance, beside any run. Who opened it, where, when it ended and how are in the audit log. What you type and what it prints are not kept.` |
| RFS-6-C59 | `cli.md`, `### carlos console` | `Opens the console process your app's manifest declares, in a terminal session, as carlos run -it would. carlos ship fills one in for Rails, Laravel and Django apps when the manifest has none. An app without one is refused, and the message says how to name a command instead.` |
| RFS-6-C60 | `cli.md`, `carlos apps set` | `--interactive on lets any member open a terminal session on the app's instances with carlos run -it or carlos console. A session can read and change everything the instance can, so it is off until an owner turns it on. Any member can turn it off.` |
| RFS-6-C61 | `cli.md`, exit codes | `A session exits with the command's own status, 124 when it ended for lack of keystrokes or at 6 hours, 125 when it was interrupted or its box's connection dropped, 130 when you cancelled it before it started, 3 when the box refused it or none opened it within 60 seconds, 2 when the console refused it, and 1 when carlos lost its connection to the console.` |
| RFS-6-C62 | `cli.md`, `### carlos run`, replaces RFS-3-C28 | `On a customer fleet, the instance's box reaches the console for the run itself, so carlos run works there as it does on any other box.` |
| RFS-6-C63 | `carlos logs` (box, a run grant that did not verify) | `run %s was not started on this box: its grant could not be verified` |
| RFS-6-C64 | `carlos logs` (box, the relay dropped mid-run) | `run %s lost its connection to the console, so it was stopped` |
| RFS-6-C65 | `run.go` `parseRunArgs`, `-it` with `--idempotency-key` (new 2026-10-30, PF-11; approved unchanged by Paul's copy review, 2026-10-30) | `-it takes no --idempotency-key. a session is never repeated by a retry` |
