# Review brief: rootfs apps Plan 6 (interactive sessions), the preflight amendment of 2026-10-30, round 1 of 3

Repo carlos/platform, branch `rootfs-apps-6-interactive`, at the commit named in your prompt (this brief's commit, on main c24e7a04).
Under review: in `docs/superpowers/plans/2026-10-24-rootfs-apps-6-interactive.md`, the section "## Amendment 2026-10-30 (preflight)", the new "### Task 7a", every block or line marked "Amended 2026-10-30" (or "amended 2026-10-30") in Global Constraints, the file table and Tasks 1, 3 to 16, and the string table rows RFS-6-C47 and RFS-6-C65. Also the two rows in `docs/superpowers/plans/2026-10-24-rootfs-apps-copy.md` (RFS-6-C47, now `pending`, and RFS-6-C65, new and `pending`) and the deck's header and counts. `git diff c24e7a04 -- docs/superpowers/plans/` shows exactly what changed. The rest of the plan was accepted in Astra R1 and R2 (2026-10-24). Read it only for context.

Authorities:
- `docs/superpowers/specs/2026-10-24-rootfs-apps-design.md` rev 5 (§5.5, §5.6, §5.10 and C9, §5.11 and C10, C5, C7), and the run design `docs/superpowers/specs/2026-10-08-carlos-run-design.md` rev 4.
- The series index, `docs/superpowers/plans/2026-10-24-rootfs-apps-0-index.md`.
- main's code at c24e7a04 (this branch has no code changes).
- The preflight table, `/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/.superpowers/sdd/2026-10-24-rootfs-apps-6-interactive/preflight.md`. It is git-excluded, so read it at that path. It is the accepted record of what changed on main since the plan was written, with its rulings PF-1 to PF-32.
- The reverted Plan 3 Task 12, which Task 7a brings back in part: `git show 6c6f8607 56cc06aa` (reverted at bba9a52d). Its review and report are at `/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-3/.superpowers/sdd/2026-10-24-rootfs-apps-3-lifecycle/task-12-r1-astra.md` and `task-12-report.md`.

Do not review against unmerged branches. If this amendment needs one, say so as a P1 and stop.

You are an independent reviewer. Read the amendment and the changed tasks, then the code they name, and check every claim against that code at c24e7a04.

## Fixed: do not re-argue

- The preflight's rulings PF-1 to PF-32, accepted as written (SDD ledger, 2026-10-30). Report only a mechanism in the amendment that fails to honour one, or a task that leaves one out.
- `--version` stays deferred (#431). RFS-3-C17 to C22 and C26 stay unbuilt. The P1s of Plan 3 Task 12 R1 that were about `--version` (#2, #3) and its P2 #5 are out of scope.
- Paul's earlier rulings recorded in the plan and the index: R7 (fleet runs over the box door, Task 16), R10, R11.
- The census rule of 2026-10-26: the reviewer approves census classes on #280, and Paul is never asked.
- The text of RFS-6-C47 and C65 goes to Paul's copy review. Do not review wording. Do check that each row's context is right, that the rows are complete, and that the gate's bookkeeping holds.

## What to check

1. **Task 7a against Plan 3 Task 12 R1 P1 #1 (C7).** Does Call A1 close the failure that review describes: an attached rootfs command outliving the lease, an entry already stopping, a start in flight? Call A1 adds a root kill for the rootfs one-shot roles at loss, a graceful stop at `residentLeaseShort` whatever the entry's state, a second kill when an in-flight start returns, and `oneShotHeadroom` before the start. Check it against `internal/activator/rootfs_service.go` (`watchResidentLease`, `residentLeaseShort`, `residentLeaseLost`, `residentLeaseLostLocked`, `killResidentGens`), `internal/activator/rootfsworkers.go` (`stopRootfsWorkersAtLoss`, `workerHeadroom`, `workerStartLead`), `internal/activator/cmd.go` (`cmdHold.stop`, `cmdHoldsLocked`, `RunCmd`), `internal/instancectl/server.go` (`parseRequest`'s kill rule), `internal/instancectl/rootfs.go` (`stopRootfs`) and `internal/instancectl/gen.go` (`killGen`). Call A1 goes beyond PF-3's letter, which took the worker shape with no kill. Say whether it is needed and whether it is safe (root code, census). Is there a window where a cmd or tty unit runs past the lease's safety deadline? If so, give it with the timings (`residentDrainBudget`, `DeadlineControl`, `roleEmptyBound`, `TimeoutStopSec=20`).
2. **Task 7a against P1 #4 (INV-2).** Does `CmdSpec.AfterSettled` keep `CARLOS_RUN_DIR` until the unit is proven gone on every `RunCmd` path in `internal/activator/cmd.go`: each refusal, `abandon`, a start that returned no unit, a start that may have begun (unit with error), a failed own Stop, `settleCmds`, `interruptCmdsLocked`, the sweep's retry, the lease stop and Shutdown? Is it called exactly once, never under `a.mu`? Does the box (`internal/host/runexec.go`, `execute`, `finish`, `cleanUp`) still delete the directory on paths that never called `RunCmd`, and leave it on every other path?
3. **Task 7a's start path.** `StartCmd`'s rootfs arm reuses Plan 3's `startRootfsCmd`, which `StartRelease` uses today, generalized by `rootfsCmdLaunch`. Check: the release's bytes are unchanged; the run's launch file is schema 2 with process `cmd` and no argv; the argv reaches root as `StagedImage.Argv` and root accepts it for `RoleCmd` (`resolveRootfsLaunch`); the env is composed only (`rootfsLaunchEnv(rootfsCmdVars(...))`, INV-5); `spec.serving` and `spec.genEnv` are set for a rootfs generation (`RunCmd`; `Gen.StagedPath` for a rootfs generation, `internal/activator/rootfs.go`); `runExecGate` in `startRootfsCmd` is harmless for a run. Do the invariant tables Task 7a names exist and still hold? And `plan3_groups_test.go`: is moving RFS-3-C27 into `plan3CopyA` correct, and does `TestPlan3CopyGroups` pass with it?
4. **Task 9 (PF-3, PF-17, PF-18).** Is the tty hold reached by every lease path the cmd hold is? Are all four `e.cmd == nil` sites in `internal/activator/activator.go` and the cancel in `beginStopLocked` covered? Is the release's busy check (`internal/activator/rootfsrelease.go`) narrowed correctly?
5. **Tasks 10, 11 and 16 (PF-4) against `internal/console/lifetimes_cutover.go`.** Check `serveAdmitted`, `admit`, `done`, `lifetimesExempt`, `lifetimesIteration` and `recordCtx`:
   - Does ending the request's unit at the upgrade leave the gate's count right in every state (before, draining, on)?
   - Is exempting the box doors safe? They must read and write no instance record outside their own steps.
   - Does each record write run in its own mutating unit, with no unit held across a long connection?
   - Is a refused end finished correctly by the sweep (`endPending`), including when a new session has replaced the marker?
   - Does a relay's pickup or finish refused while draining recover without losing the run?
   - Do the named tests drive a real drain and activation (`newLifetimesFx`, the cutover door)?
6. **The other folded rulings.** Each line marked amended should match its PF row and today's code. In particular:
   - PF-6: `TTYControl` and the fifth client verb.
   - PF-7: every role-blind site the preflight lists is named.
   - PF-8: the binary probe's production wiring.
   - PF-9: `instance-exit --rootfs tty`.
   - PF-15: `HoldsAwake`, and where the check sits.
   - PF-16: `fleetIdentityOK` and `consoleRegistry.FleetOwners`.
   - PF-21: the `appsSetRun` signature and both nothing-given checks.
   - PF-22: is the request budget complete and right?
   - PF-23: the perf skip must not skip the setting door.
   - PF-13: striking C28 also needs `plan3CopyRuns` edited.
7. **Copy bookkeeping.** RFS-6-C47 has a second consumer, the zero-downtime record `zdd.apps-set.nothing` (`docs/superpowers/plans/2026-10-07-zero-downtime-deploys-6-copy.json`, `approved_copy_zdd_test.go`). Does Task 4 handle it? The deck now has RFS-6-C65 while `rootfsCopyIDs` does not. The amendment says the review's commit adds it. Is that stated clearly enough, and in the right task? Today `TestRootfsCopyDeckParses` and `TestRootfsCopyRecordIsComplete` fail on this branch for that one id, and that is known.
8. **Buildability.** Every test name has assertions, every command runs the tests it names (check the `-run` patterns match the names), and every new or changed signature is exact. Is the ordering of tasks right: 7a after 5 and 6, and 8 to 16 after 7a? Does any amended task consume something no task produces?

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The census, and review of any newly changed security, root, termination or production-storage behaviour, still check the fix; see AGENTS.md, "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section or task, the problem, the evidence (file:line, verified), the failure scenario, a concrete fix and the invariant or trust boundary it breaks (that is its fault family). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: one or more P1s, listed.

In round 3, a NOT READY also says whether the P1s share one cause, and whether refusing the case up front or cutting the feature would remove them.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.
