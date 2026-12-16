# Review brief: binary-app JIT opt-in branch (#405), round 3 of 3

Repo carlos/platform, branch `binary-jit-405`. Production code last changed
at 2e86cedbba0faa8fbd80bb1ef47023d4997bac90; the tip is the commit that adds
this brief and the census card (`census, review: card and branch brief for
binary jit (#405)`), named with its full SHA in your prompt.
Under review: the diff `origin/main..<tip>` (merge base
f8855891d48281065a0cccdcc2cbbd6f2374663c, on the amadan.net remote), and
the census card `docs/superpowers/notes/census-proposal-binary-jit-405.md`
with its claims (`docs/superpowers/notes/census-binary-jit-405-claims.tsv`)
and overlay (`internal/provision/testdata/plan14-root-reads-binary-jit-405.tsv`).
Authorities: the spec `docs/superpowers/specs/2026-12-15-binary-jit-design.md`
("The invariant", rules 1-5) and the plan
`docs/superpowers/plans/2026-12-15-binary-jit.md`, both Paul-approved on this
branch and landing with it; `docs/superpowers/specs/2026-10-24-rootfs-apps-design.md`
§5.11 (R11, merged) and the merged rootfs jit code in
`internal/instancectl/rootfs.go`; AGENTS.md, "The census: the reviewer
decides". Do not review against any other unmerged branch.

You are an independent reviewer. Read the diff, then the code it reaches,
and check every claim (the spec's, the plan's and the census claims')
against that code.

## Fixed: do not re-argue

- **R11:** the tenant opts in per release through the manifest's `jit`, not
  an operator grant; binary units get the same drop-in rootfs units get.
  #405 option B, non-nested `carlos-app@`, claim launches, and the release
  and roll are out of scope.
- **Spec rev 2, the app boundary (Paul, 3feb1fcc9).** A race inside one
  app that runs a release without `jit` with `MemoryDenyWriteExecute=no`
  (adoption moving the live link, a version restaged, a shared mount
  changed between starts, an egress `try-restart`) is out of scope. Report
  it only if it crosses an app, an account or a host, reaches a demo box or
  a probe, or lets a stale file outlive a start.
- **Spec rev 3, option 1 (Paul, 529c772b3):** the drop-in carries its
  owner's stamp (`JITDropInFor`) and one gate (`jitOwnerGate`) enforces it
  before every binary start and every egress `try-restart`, with a guard
  test (`TestBinaryUnitStartsPassTheJITOwnerGate`). The retirement hazard
  (a retired row's units outliving it) is filed separately; do not raise
  it here except where jit crosses it.
- **Spec rev 4 and 5, one owner in flight per instance ID (Paul,
  58c8fc3c7, 4c9ead0b5):** starts and egress restarts register their owner
  in one atomic step (`claimHostOwner`, `claimOwner`); a different owner's
  start gets 409, and egress keeps the revoke due (`keepDue`). The record is
  keyed by `provision.InstanceID`, and an unnamed slice's restart registers
  the unknown owner (`claimUnknownOwner`), which conflicts with any named
  owner. Report only mechanisms that fail to honour this.
- Session call (decision 6): stops and sweeps leave the drop-in. Attack its
  safety, not its cost.
- Declined and parked findings: the plan's round tables and
  `.superpowers/sdd/2026-12-15-binary-jit/progress.md` (lines containing
  "minor" or "Deferred"). Triage that deferred list: say for each whether
  it stays P3 or is really P2 or P1, with evidence. Raise a declined one
  again only with new evidence.

## What was built, by task

- **Task 2** (a62175d52): `release.ValidateJIT` and `ErrJITKind` (jit on
  binary and rootfs only); `validateRootfsShape` no longer refuses jit on a
  binary manifest; CLI `--jit` for binary ships (`shipKindRefusal`,
  `ship_meta.go`, `ship_from_release.go`); console door
  (`internal/console/apiship_settings.go`, outside the census scope).
- **Task 3** (fefb10663, 04976b4f3, c0dead5a7, 78662b7ad, 5d6eb69b9):
  `internal/instancectl/binaryjit.go` (owner, stamp, `resolveBinaryJIT`,
  `stagedFile`, `refuseJIT`, `jitOwnerGate`, `clearBinaryJITDropIn`,
  `restartGate`, the owner registry); wiring in `server.go` (`handleStart`,
  `handleSeed`), `gen.go` (`startGen`, `genView`, `removeGenFiles`),
  `cmd.go` (`startOneShot`), `stagedexe.go` (`validateStagedExeFor`,
  `refuseStagedExe` taking the owner), `egress.go` (`RestartGate`, host
  threaded through `assertCopyLocked`, `assertSliceLocked`, `reach`,
  `restartRunning`; `closeByRestart` passes ""), `edgefence.go`
  (`bindEgressFence` wires it); `release.LiveTarget` and `versionUnder`.
  **Fix rounds 3 and 4 (78662b7ad, the guard's verb and per-submission
  checks; 5d6eb69b9, registrations keyed by instance ID, the unknown owner,
  `RestartGate` taking the slice, `sliceInstanceID`) had no scoped
  re-review and are explicitly in scope here.**
- **Task 4** (a6114a4c2, 2e86cedbb): post-start checks (`binaryPlaced`,
  `checkMDWE`, `binaryPostStartShow`); cmd and tty single-property check;
  the seed's check before each submission and in its result show, its
  retry on its own budget (`seedStartBudget`) and fresh cleanup context,
  `refuseSeed`, `stopSeed`, `showValueErr`, `seedCleanupBudget`; start lines
  (`jitNote`, `fromVersion`); `rootfsPlaced` uses `checkMDWE`.
- **Task 5** (d189455d5): releases show jit (CLI `releaseKind`,
  `releases_api.go`; console API and chip, outside the census scope); docs.

The reports are in `.superpowers/sdd/2026-12-15-binary-jit/task-{2,3,4,5}-report.md`
(read them for the authors' own concerns, not as evidence).

## What to check

1. **The app boundary, through the gate and the guard.** Can any path give
   a unit of host H `MemoryDenyWriteExecute=no` from anything but a
   root-staged binary manifest of H's own app, by the account and app in
   H's registry row as read once by that start? Check `resolveBinaryJIT`
   (the `ValidApp` and `stampable` checks before any path is built,
   `RouteAccount`'s legacy mapping, the exact `VersionPath` comparison on
   both the exe and live-link paths, `stagedFile`), `refuseStagedExe` and
   `validateStagedExeFor` using the same owner, `jitOwnerGate`'s `wantKeep`
   byte comparison, and host reuse across apps and accounts for run, seed,
   sidecar, cmd, tty and generation n. Does
   `TestBinaryUnitStartsPassTheJITOwnerGate` (`jit_owner_guard_test.go`)
   hold every start and try-restart site of a binary unit to a dominating
   `claimHostOwner` with a deferred release and a dominating gate, or to a
   named exemption whose reason is true? Look for shapes it cannot see.
2. **One owner in flight per instance ID (rules 4 and 5).** Is the read
   and the registration in `claimOwner` one step? Can a start and an egress
   restart of the same instance ever register under different keys (a
   worker slice, `sliceInstanceID`, a hashed long host, `closeUnnamed` and
   `closeByRestart` passing "")? Is the registration held through
   `systemctl start` on every path out of each handler, and through each
   `try-restart` in `restartRunning`, with no exit between? Does a refused
   start touch nothing? Does a failed owner read (the zero owner) behave as
   the spec says?
3. **Fail-closed starts and egress restarts (rule 2).** Does every binary
   start write the drop-in or strictly remove it before `systemctl start`,
   and refuse on any removal error other than ENOENT? Is the reload debt
   right: a removal at a start, a failed reload after a change, a
   restarted control service (`jitReloadedOnce`), `removeGenFiles`,
   `genView`'s MDWE check replacing `startGen`'s own reload, and
   `restartGate`'s absent-file shortcut? After each start, is a failed or
   disagreeing MDWE reading always followed by an owed reload and a stop
   (with a wait where the code claims one) before the refusal, on a
   context the client cannot cancel? Check the seed's two submissions and
   its retry budget against `carlos-instance-seed@.service`.
4. **Demo boxes and probes** never get the drop-in, on any family
   (`refuseJIT` before any layout and before gVisor preparation; probes
   and gVisor units excluded by `binaryJITUnit`).
5. **The census units.** Give a verdict on every unit and envelope on the
   card, per AGENTS.md. The card lists `cli.go:runShip` and
   `internal/instancectl/server.go:type Server` (body), the new
   `Server.jitOwnerGate` (+ReadFile), `Server.restartGate` (+Lstat) and
   `release.LiveTarget` (+Readlink), the quiet `release.LiveVersion`, and
   the envelopes `.`, `internal/instancectl` and `internal/release`. Most
   of the branch's root changes (the owner registry, `resolveBinaryJIT`,
   `clearBinaryJITDropIn`, the post-start and seed checks, `genView`,
   `removeGenFiles`, the staged-exe threading, egress, `versionUnder`,
   `ValidateJIT` and the manifest validation change) reach the card only
   through those envelopes; the claims describe them beside the unit they
   feed. For each envelope read every changed function. In particular:
   - does root now open, read, query or follow anything from a path or
     input a tenant, an app or a box agent can create, write or name? The
     registry row's account and app reach path construction and the stamp
     line; the live link and the version store are root-written.
   - `validateManifest` now accepts `jit` on a binary manifest, so root's
     `ReadStagedManifest` accepts what it refused before. Is that the only
     validation that relaxed, and does every consumer of a binary
     manifest's `jit` sit behind the gate?
   - `JITDropIn`'s comment line changed, so the bytes rootfs units' drop-in
     carries change: does anything compare those bytes across a version
     skew (an older drop-in on disk) in a way that now fails open or
     refuses wrongly?
   - Are the claims accurate, line for line?
6. **Test and gate completeness.** Would each new test fail without its
   change (the reports name mutation checks; spot-check them)? Are the
   fixture edits each still checking what they checked before? Are the
   rootfs removal guard, `make code-health` and the census chain covered?
   Rollout: a box on an older build refuses a binary manifest with `jit`
   and will not stage it, so boxes roll before the console accepts binary
   `--jit`. Is that true, and does anything else depend on order?

## Round 3

Earlier rounds of this design and change, under every file name:
- plan round 1: `docs/superpowers/plans/CODEX-FINDINGS-BINARY-JIT-PLAN-R1.md`
  (NOT READY, 8 P1);
- plan round 2: `docs/superpowers/plans/CODEX-FINDINGS-BINARY-JIT-PLAN-R2.md`
  (NOT READY, 4 P1);
- Task 3 review: `docs/superpowers/plans/CODEX-FINDINGS-BINARY-JIT-TASK3-R1.md`
  (NOT READY, 3 P1), and its scoped re-review
  `docs/superpowers/plans/CODEX-FINDINGS-BINARY-JIT-TASK3-R2.md` (NOT
  READY: P1-1 and P2-4 open, new P2-8);
- Task 4 review: `docs/superpowers/plans/CODEX-FINDINGS-BINARY-JIT-TASK4-R1.md`
  (NOT READY, 1 P1), and its fix re-review
  `.superpowers/sdd/2026-12-15-binary-jit/task-4-astra-rereview.md`, if
  present (at the time of writing it reports P1-6, the new retry test
  breaking the code-health gate, and P2-7).

Fault families so far, as this brief's author reads them (check them
yourself): the app boundary (plan R1 P1-1 to P1-4, plan R2 P1-1, Task 3
P1-1 and P1-3); fail-closed reload debt (plan R1 P1-5, Task 3 P1-2); seed
verification and cleanup (plan R1 P2-11, Task 4 P1-1 and P2-2); guard
completeness (Task 3 P2-4 and P2-8); version parsing (plan R2 P1-4,
`versionUnder`); fixtures and gates (plan R1 P1-6 to P1-8, plan R2 P1-2
and P1-3, the Task 4 re-review's P1-6).

First give one line per P1 and P2 from Task 3's re-review (TASK3-R2), the
Task 4 review (TASK4-R1) and the Task 4 re-review if present: resolved,
partly, or not, at the tip. Carry every unresolved or partly resolved
finding forward at its current severity, then add new findings. The
verdict covers everything outstanding, earlier rounds included.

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
family). Then the census verdict: approve or reject for every unit and
envelope on the card, citing the lines you read. End with exactly one
verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

This is round 3, the last without Paul's go. A NOT READY also says
whether the P1s share one cause, and whether refusing the case up front
(a gate before the work starts, with a report for an operator) or cutting
the feature that produces them (binary jit, or a part of it such as the
live-link path, egress restarts of jit units, or jit on seed, cmd and tty)
would remove them.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
