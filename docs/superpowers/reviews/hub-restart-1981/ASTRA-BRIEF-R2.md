# Review brief: branch hub-restart-1981, round 2 of 3

Repo carlos/platform, branch `hub-restart-1981`, commit named in the
reviewer's prompt. Under review: the diff `origin/main..hub-restart-1981`.
Round 1 is `ASTRA-BRIEF-R1.md` (what the change does, what to check) and
`ASTRA-FINDINGS-R1.md` (NOT READY: 3 P1, 3 P2, 1 P3) in this directory.
Read both. Since round 1 the branch was rebased onto main a4ce5da (an
unrelated edge change) and the census chain re-proposed.

This round checks the round 1 fixes (commit "instancectl: start marks R1
fixes") and anything they broke. Do not reopen settled design: the
start-mark mechanism itself was accepted in round 1 apart from the
findings below.

## Round 1 dispositions

1. P1-1 gVisor skeleton: `gvisorRunSkeleton`
   (internal/host/gvisor_units_test.go) carries the new comment and the
   two conditions; `TestGVisorMeasuredTemplates` passes.
2. P1-2 claim launches unmarked: new `instancectl.MarkingSystemctl(dir,
   raw)` (startmarks.go). The production claim launch
   (`claimLaunchFor`, internal/host/claimlaunch_production.go) now uses
   `MarkingSystemctl(claimUnitsStartMarks, claimUnitsSystemctl)`; the
   raw systemctl moved to a package var so a test can replace it.
   `bindEgressFence` uses the same wrapper. Tests:
   `TestClaimLaunchMarksItsStarts` (host, via `claimLaunchFor`),
   `TestEgressRestartsAreMarked` (instancectl, via `bindEgressFence`).
   Check: is there any other path that starts a `carlos-instance*` unit
   without one of guardStarts, bindEgressFence or MarkingSystemctl?
3. P1-3 Linux-only helper: the fleet worker test is in
   `startmarks_linux_test.go` (`//go:build linux`); darwin and windows
   cross-builds pass.
4. P2-4 rollback leaves the switch on: `sysOps.clearStartMarks`
   (production: `os.RemoveAll(instancectl.StartMarksDir)`) runs in
   `installUnits` after the timers stop, before units are disabled,
   installed or daemon-reloaded. With no directory every template's
   `|!` condition holds and markStarts writes nothing, so a control
   service of any release still running in that window starts units as
   today. `restartInstanceControl` runs before `restartEdge`; the new
   control creates the directory as it starts (Type=simple, so systemctl
   returns before that), and the bound units' conditions are read only
   when the edge has drained and started again. Test:
   `TestApplyInstallsGatesArmsAndRecords` pins clear → disable → install
   → daemon-reload → restart control → restart edge.
   Check the window: if the directory is not yet back when the bound
   units' starts run, the result is today's behaviour (they relaunch and
   the sweep stops them), not a skipped start. Is there an ordering in
   which an agent-requested start is skipped?
5. P2-5 generation marks pile up: `removeGenFiles` and
   `removeRootfsGenFiles` (internal/instancectl/gen.go) remove the
   unit's mark through `removeEntry`, not counted in `removed` (which
   asks for a daemon-reload). Test: `TestGenerationMarksGoWithTheirFiles`
   (50 generations, only the host unit's mark is left).
6. P2-6 tests: `TestStartActivatorRemindsOnlyWhenUnswept` (startActivator
   with `unsweptEvery` and the new `unsweptLogf` seam: failed sweep
   reminds; clean sweep and no socket do not), plus item 2's egress
   witness.
7. P3-7 the template comment was reworded.

## Census

The card is `docs/superpowers/notes/census-proposal-hub-restart-1981.md`.
New claims since round 1: `systemapply.go:productionSysOps`,
`systemapply.go:systemApplier.installUnits`,
`claimlaunch_production.go:var#1` and `claimLaunchFor`. The census found
no change to see in `gen.go` removals, `MarkingSystemctl` or
`bindEgressFence` and refused claims for them. Give a verdict for each
unit and each re-pinned envelope (`internal/host`,
`internal/host/units`, `internal/instancectl`), per AGENTS.md
"The census".

## Known failures, not this change

On docs-t1 these fail on main too: "hostwrite: lifecycle provider
unavailable" in `TestPlan14ActivationNamedUnitPreflight` and the
ColdHandover/RootStartup tests; `TestG3StartupAttemptBudget/parent` under
load.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open. If a finding is in the same
fault family as a round 1 finding, say so.

## Output

Findings ranked P1, P2, P3. Each gives the item, the problem, the
evidence (file:line, verified), the failure scenario, a concrete fix and
the invariant or trust boundary it breaks. Then the census verdicts. End
with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites; targeted `go test -run` on the
changed packages is fine.
