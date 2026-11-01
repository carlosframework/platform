# Review brief: rootfs apps Plan 6 (interactive sessions), the preflight amendment of 2026-10-30, round 2 of 3

Repo carlos/platform, branch `rootfs-apps-6-interactive`, at the commit named in your prompt (this brief's commit). Round 1 reviewed 5d802f2e.
Under review: rev 2 of the amendment in `docs/superpowers/plans/2026-10-24-rootfs-apps-6-interactive.md`. That is:
- the new subsection "### Amendment rev 2: review dispositions (Astra R1 of the amendment)";
- every line or block marked "rev 2";
- everything round 1 covered: the "## Amendment 2026-10-30 (preflight)" section, Task 7a, and every block marked "Amended 2026-10-30".

Also the copy deck `docs/superpowers/plans/2026-10-24-rootfs-apps-copy.md`: RFS-6-C47's file cell, and the "## Counts" section.

`git diff 5d802f2e -- docs/superpowers/plans/` shows what rev 2 changed. Commit 6672a22e on the branch is Task 2's code (`internal/interactive`). It is not under review, but its `Open` type is consumed here.

Authorities: as in round 1 (`docs/superpowers/reviews/CODEX-REVIEW-BRIEF-rootfs-plan6-amendment.md`).
- The spec, rev 5: `docs/superpowers/specs/2026-10-24-rootfs-apps-design.md`.
- The run design, rev 4: `docs/superpowers/specs/2026-10-08-carlos-run-design.md`.
- The index: `docs/superpowers/plans/2026-10-24-rootfs-apps-0-index.md`.
- main's code at c24e7a04, plus `internal/interactive` at 6672a22e.
- The preflight table: `/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/.superpowers/sdd/2026-10-24-rootfs-apps-6-interactive/preflight.md`.
- The reverted Plan 3 Task 12: `git show 6c6f8607 56cc06aa`, with its review `task-12-r1-astra.md` in `/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-3/.superpowers/sdd/2026-10-24-rootfs-apps-3-lifecycle/`.

Do not review against unmerged branches. If this needs one, say so as a P1 and stop.

You are an independent reviewer. Read the changes, then the code they name, and check every claim against that code.

## Fixed: do not re-argue

- The preflight's rulings PF-1 to PF-32, accepted as written.
- `--version` stays deferred (#431).
- Paul's rulings R7, R10 and R11. The census rule of 2026-10-26.
- The wording of RFS-6-C47 and C65 is for Paul's copy review.
- The coordinator's direction for this round: resolve every round 1 finding, and prefer refusing a case up front over tolerating it (AGENTS.md stopping rules).
- Known, not a finding: until the copy review's commit adds RFS-6-C65 to `rootfsCopyIDs`, `TestRootfsCopyDeckParses` and `TestRootfsCopyRecordIsComplete` fail on this branch.

## Round 2

Earlier rounds: round 1, `docs/superpowers/reviews/CODEX-FINDINGS-rootfs-plan6-amendment-R1.md`.

First give one line per P1 and P2 from round 1: resolved, partly, or not. Carry every unresolved or partly resolved finding forward at its current severity, then add new findings. The verdict covers everything outstanding, earlier rounds included.

## What to check

1. **P1-1, the lease kill on hibernating rootfs rows (Task 7a "Lease", Task 9, and Call A1).** Rev 2 makes these changes:
   - `installProcLocked` installs the lease watch for every rootfs entry, and keeps its resident-only actions (begin-stop, generation kills, worker stops) for residents.
   - `residentLeaseLostLocked` returns `(gens, oneShots)`, with `gens` nil for a hibernating entry.
   - The tick's fallback widens to a rootfs entry with one-shot holds.
   - A rootfs one-shot is refused when `!residentWatchedLocked(e)`.

   Check them against `internal/activator/activator.go` (`installProcLocked`, `finishStop`'s close of `ownerDone`), `internal/activator/rootfs_service.go` (`watchResidentLeaseLocked`, `watchResidentLease`, `residentLeaseShort`, `residentLeaseLost`, `rootfsTick`) and `internal/activator/rootfsworkers.go` (`residentWatchedLocked`, the worker install's use of it). Questions:
   - Does a hibernating row's replica carry `residentOwnership`?
   - Does installing the watch on hibernating entries change anything a hibernating row's web or its tests rely on? Check `ownerDone`, `ownerKilled`, `TestResidentProcessInstallsGoThroughOnePlace`, and the resident lease tests.
   - Is any start, already-stopping or asleep-then-woken path left where a cmd or tty unit outlives the safety deadline?
2. **P1-2, the declared-process selector (Task 8's six-hop list, and Tasks 6, 10, 11 and 12).** Is `Process` carried without loss from `interactive.Open` (`internal/interactive/interactive.go`, as built at 6672a22e) to root's `StagedImage.Process`? Is it never inferred from an argv? Does the console's audit still get the resolved argv? Do the shape refusals (`errCmdLaunchShape`, `errBinaryProcess`) fire before anything is listened on or written?
3. **P1-3, the removal guards (Task 6).** Keeping `cleanCmdExe`, `removeCmdExe` and instancectl's `startRootfsCmd` by name, with a role parameter: does that leave `rootfsRemovalOwners`, `rawRemovalOwners`, `preStartCallers` and `removalAllowPins` (with its ceiling) unchanged? Would the four named guards pass? Also Task 7a's move of `startRootfsRun` and `KillOneShot` into `backend_rootfs.go`, `oneShotKiller` in `rootfsSeamInterfaces`, and Task 8's `TTYControl` row in `rootfsBinaryVerbs`. Are these allowed growths under `TestRootfsInvariantTablesOnlyGrow`? Do they make `TestRootfsFilesNameNoBinaryVerb` read every new rootfs arm?
4. **P1-4, C47's consumers (Task 4).** Are there exactly three checked consumers (`RFS-6-C47`, `zdd.apps-set.nothing`, `IP1-57`), each updated in the one commit, with its gate run? Is there any other test that reads the string?
5. **P1-5, fleet runs at a cutover (Task 16).** Check the numbers: `lifetimeSettle`, `runs.PickupWindow`, the drain's refusal of the create and of the pickup CAS, and `activateWhenDrained`'s start point. Is it true that no queued fleet run can be picked across a drain? Is the up-front not-picked with `Why: "cutover"`, and no redial, a clean outcome for the CLI (`run.go`'s "not picked up" line) and for the sweep (`sweepExpireQueued`)? Is the picked-run finish retry bounded and safe? It relies on `runs.WriteResult` being create-only.
6. **P2-6 and P2-7.** Is Task 10's request budget now complete against the code (`LifetimeJudge.Observe`, `updateRecord`, `appconfig.GetInteractive`)? Do the deck's counts match its rows?
7. **New problems rev 2 introduced:** a test name that a `-run` pattern does not match, a signature two tasks give differently, or a task that consumes something no task produces.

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
