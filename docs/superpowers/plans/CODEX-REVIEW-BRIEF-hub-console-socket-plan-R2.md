# Review brief: hub console socket (implementation plan), round 2 of 3

Repo carlos/platform, branch `console-addr-from-install`, commit db6dee85c028c0138dffa513cff94b911688331a.
Under review: `docs/superpowers/plans/2026-11-24-hub-console-socket.md`.
Authorities: `docs/superpowers/specs/2026-11-24-hub-console-address-from-install-design.md`
rev 3 on this branch, whose design review is CLOSED (Paul's decisions of
2026-11-24 are its §12, §14 and §15; its findings files sit beside it), and
the code on `main` (this branch is main plus docs). Do not review against
other unmerged branches; if this work needs one, say so as a P1 and stop.

You are an independent reviewer. Read the plan, then the spec, then the code
it names, and check every claim against that code.

## Fixed: do not re-argue

- The design (spec rev 3) and Paul's decisions: the `carlos-` runtime
  directory prefix reserved in `internal/caps` with a guard test; a
  root-written drop-in plus a console-owned socket is "the console install
  writes it"; the route scan stays one release, then goes. Report only plan
  steps that fail to implement the spec, or that would not work.
- Round 1 P1-2 of the design review (version-path provenance) is declined;
  the design review agreed in round 2.

## What to check

1. Does every task implement its spec section exactly, and does the plan
   miss anything the spec requires (§4, §4a, §5, §6, §7, §8, §10)?
2. Task 1: does routing everything through `ValidCapabilities` really
   cover ship, adopt, converge and render? Is the guard test's scan sound
   (what could spell the directive and escape it)? Is `RuntimeDirClaimant`'s
   fail-closed behaviour right?
3. Task 3: the `systemctl show` properties and their output format, the
   marker ordering, `hostfloor.Durable` and `rootstate` store semantics,
   placement in `runAdoptUnderRootRelease` (`internal/host/agent.go`).
4. Task 4: the edge's selection, the unix proxy, the last-call record, and
   whether the tests would catch a regression in the trust rule at
   `internal/edge/replicaconsole.go:16-26`.
5. Task 5: serving a second listener through `consoleStop`
   (`cmd/console/stop.go`) and its shutdown; `http.LocalAddrContextKey`
   for a unix listener.
6. Task 6: the heartbeat to API to CLI path, the UX pass and copy steps
   in the order AGENTS.md requires.
7. Task 8 and the review sizing: census scope, the guard tests named, the
   merge steps.

## Round 2

Earlier rounds: `docs/superpowers/plans/CODEX-FINDINGS-hub-console-socket-plan-R1.md`.
The round number counts every earlier review of this plan.

First give one line per P1 and P2 from round 1: resolved, partly, or not.
Carry every unresolved or partly resolved finding forward at its current
severity, then add new findings. The verdict covers everything outstanding,
earlier rounds included. Tasks 1-3 have code on the branch already
(`internal/caps`, `internal/consolefleet`, `internal/host/consolefleet.go`);
you may read it to check the plan, but this round reviews the plan.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The
  census, and review of any newly changed security, root, termination
  or production-storage behaviour, still check the fix; see AGENTS.md,
  "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section or task, the problem,
the evidence (file:line, verified), the failure scenario, a concrete
fix and the invariant or trust boundary it breaks (that is its fault
family). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

In round 3, a NOT READY also says whether the P1s share one cause, and
whether refusing the case up front or cutting the feature would remove
them.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
