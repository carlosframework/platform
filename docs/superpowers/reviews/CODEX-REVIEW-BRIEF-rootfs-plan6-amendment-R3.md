# Review brief: rootfs apps Plan 6 (interactive sessions), the preflight amendment of 2026-10-30, round 3 of 3

Repo carlos/platform, branch `rootfs-apps-6-interactive`, at the commit named in your prompt (this brief's commit). Round 1 reviewed 5d802f2e, and round 2 reviewed 25b12960.
Under review: rev 3 of the amendment in `docs/superpowers/plans/2026-10-24-rootfs-apps-6-interactive.md`. That is:
- the new subsection "### Amendment rev 3: review dispositions (Astra R2 of the amendment)";
- every line marked "rev 3";
- everything rounds 1 and 2 covered: the "## Amendment 2026-10-30 (preflight)" section and its rev 2 dispositions, Task 7a, and every block marked "Amended 2026-10-30" or "rev 2".

`git diff 25b12960 -- docs/superpowers/plans/` shows what rev 3 changed. The branch's code commits (Task 2: 6672a22e, a62099ee) are not under review.

Authorities: as in rounds 1 and 2.
- The spec, rev 5: `docs/superpowers/specs/2026-10-24-rootfs-apps-design.md`.
- The run design, rev 4: `docs/superpowers/specs/2026-10-08-carlos-run-design.md`.
- The index: `docs/superpowers/plans/2026-10-24-rootfs-apps-0-index.md`.
- main's code at c24e7a04, plus `internal/interactive` as on the branch.
- The preflight table: `/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/.superpowers/sdd/2026-10-24-rootfs-apps-6-interactive/preflight.md`.
- The reverted Plan 3 Task 12: `git show 6c6f8607 56cc06aa`, with its review `task-12-r1-astra.md` in `/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-3/.superpowers/sdd/2026-10-24-rootfs-apps-3-lifecycle/`.

Do not review against unmerged branches. If this needs one, say so as a P1 and stop.

You are an independent reviewer. Read the changes, then the code they name, and check every claim against that code.

## Fixed: do not re-argue

- The preflight's rulings PF-1 to PF-32, accepted as written.
- `--version` stays deferred (#431).
- Paul's rulings R7, R10 and R11. The census rule of 2026-10-26.
- The wording of RFS-6-C47 and C65 is for Paul's copy review.
- The coordinator's direction:
  - prefer refusing a case up front over tolerating it;
  - for the Task 16 cutover, keep the up-front refusal ("not picked", `Why: "cutover"`) and the no-redial rule; the CLI keeps following through the drain and exits 3 only after a terminal expiry lands following activation, by its own retry or by the sweep.
- Known, not a finding: until the copy review's commit adds RFS-6-C65 to `rootfsCopyIDs`, `TestRootfsCopyDeckParses` and `TestRootfsCopyRecordIsComplete` fail on this branch.
- Findings that earlier rounds marked resolved. Raise one again only with new evidence.

## Dispositions of earlier rounds

Round 1 (`docs/superpowers/reviews/CODEX-FINDINGS-rootfs-plan6-amendment-R1.md`); round 2 reported each as below.

- P1-1, hibernating rootfs commands never reached the lease kill: resolved in rev 2. The lease watch covers every rootfs entry, and an unwatched start is refused.
- P1-2, the declared-process selector: resolved in rev 2. `CmdSpec.Process` is carried across six hops.
- P1-3, the removal guards: resolved in rev 2. The owners keep their names and gain a role parameter.
- P1-4, C47's consumers: resolved in rev 2. Three checked records change in one commit.
- P1-5, the pickup retry after a drain: partly resolved in rev 2, which refused up front with no redial. Rev 3 completes the witness and the CLI timeline (round 2's P1 below).
- P2-6, the request budget: partly resolved in rev 2. Rev 3 adds the change index and the serial (round 2's P2 below).
- P2-7, the deck's counts: resolved in rev 2.

Round 2 (`docs/superpowers/reviews/CODEX-FINDINGS-rootfs-plan6-amendment-R2.md`):

- P1, the Task 16 cutover witness needed an impossible CLI exit time: addressed in rev 3 with Astra's fix. Task 16 now has the CLI timeline against the real gate, a corrected deadline claim, and two witnesses: `…ExpiresBySweep`, which holds the CLI's expire POST, and `…ExpiresByTheCLI`. The same family was swept in Tasks 10 and 11: activation needs `lifetimeSettle` plus a watch pass or cutover poll, and there is a new `TestAWaitingSessionExpiresDuringTheDrain`.
- P2, the budget omitted change-index requests: addressed in rev 3. Task 10 counts the four scoped mutations as 8 index requests, apart from the serial's 2, gives totals, and lists the retries separately. Task 16 gains the same accounting.

## Round 3

First give one line per P1 and P2 from rounds 1 and 2: resolved, partly, or not. Carry every unresolved or partly resolved finding forward at its current severity, then add new findings. The verdict covers everything outstanding, earlier rounds included.

This is the last round. A NOT READY must also say whether its P1s share one cause, and whether refusing the case up front, or cutting the feature, would remove them.

## What to check

1. **The Task 16 cutover timeline (round 2's P1).** Walk `followRun` (`run.go`: `expireAt`, `runAPI.expire`, `runAnswer`, `runConsoleError`, `runPageGiveUp`, `runNotPickedUp`) against the real gate (`internal/console/lifetimes_cutover.go`: `admit`, `serveAdmitted`, `activateWhenDrained`, `lifetimesWatchInterval`, `lifetimeSettle`, `StartLifetimesCutoverWatch`, the cutover door's own activation), `handleAPIRunExpire` and `runTransitionRefused` (`internal/console/apirunsfollow.go`) and `sweepExpireQueued` (`internal/console/runsweep.go`). Questions:
   - Can the CLI exit, or give up, before a terminal expiry?
   - Is the state the same whichever path wins, with one result, one run-end row and one transition?
   - Is each witness deterministic as specified: the held RoundTripper in `…BySweep`, and no sweep in `…ByTheCLI`?
   - Are the finish-retry and activation bounds now true?
2. **The swept session timelines (Tasks 10 and 11).** Does each claim about the drain hold against the gate?
   - an admission refused with C37;
   - a session admitted earlier working through the drain;
   - an expiry or end during the drain going to `endPending`;
   - the sweep's first admitted pass coming after activation;
   - no box re-dial.

   Does each test drive activation the only way the gate allows?
3. **The budget (round 2's P2).** Check Task 10's and Task 16's counts against `internal/release/changeindex.go` (`ChangeScope`, `dataPrefixes`, `bumpAfterMutation`, `bumpChangeIndex`), `internal/release/serial.go` (`BumpSerial`), `internal/release/store.go` (`EnableChangeIndex`, `NewDeploymentS3Store`), `internal/provision` (`updateRecord`, `LifetimeJudge.Observe`, `RecordKey`), `internal/interactive` (`GrantKey`) and `internal/runs` (`RunsPrefix`). Are the totals right: 21 judged and 18 legacy for an ordinary session, and 12 and 10 for a fleet run beyond its chunks? Is any store call still missing?
4. **New problems rev 3 introduced:** a test name that a `-run` pattern does not match, a test that cannot be built from the plan's description, or a claim that contradicts another task.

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

This is round 3, so a NOT READY also says whether the P1s share one cause, and whether refusing the case up front or cutting the feature would remove them.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.
