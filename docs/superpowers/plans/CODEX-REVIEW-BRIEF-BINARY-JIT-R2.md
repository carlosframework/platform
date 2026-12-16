# Review brief: binary-app JIT opt-in plan, round 2 of 3

Repo carlos/platform, branch `binary-jit-405`, commit 1562cb734ecf39c4203e4794f32af7ec81980b19 (the plan; the next commit adds only this brief).
Under review: `docs/superpowers/plans/2026-12-15-binary-jit.md`, against its spec
`docs/superpowers/specs/2026-12-15-binary-jit-design.md` rev 2 (both on this
branch; the spec is Paul-approved, the plan is what you review).
Authorities: `docs/superpowers/specs/2026-10-24-rootfs-apps-design.md` §5.11 (R11,
merged) and the merged rootfs jit code in `internal/instancectl/rootfs.go`.

You are an independent reviewer. Read the plan, then the code it names, and
check every claim against that code.

## Fixed: do not re-argue

- Paul's rulings: the tenant opts in per release through the manifest (R11),
  not an operator grant; binary units get the same as rootfs; #405 option B,
  non-nested `carlos-app@`, claims, and the release and roll are out of scope.
- **Spec rev 2, "The invariant" (Paul, 2026-12-15, commit 3feb1fcc9): the
  boundary is the app, not the release.** Within one app, a race that runs a
  release without `jit` with `MemoryDenyWriteExecute=no` is accepted:
  adoption moving the live link, a version restaged with new bytes, a shared
  mount changed between starts, an egress `try-restart`. A finding that only
  shows such a within-app race is out of scope. Report it only if it crosses
  an app, an account or a host, reaches a demo box or a probe, or lets a
  stale file outlive a start.
- Session call (decision 6): stops and sweeps leave the drop-in. Attack its
  safety, not its cost.
- Round 1 dispositions are in the plan's "Round 1 findings" table. Raise a
  declined one again only with new evidence that it crosses the app boundary.

## What to check

1. **The app boundary.** Can any start give a unit of host H
   `MemoryDenyWriteExecute=no` from a manifest that is not a root-staged
   binary manifest of H's own app, by account and app from the registry row?
   Look at the live-link read (`release.LiveTarget`, the exact
   `VersionPath` comparison, `RouteAccount`'s mapping of invalid accounts to
   ops), the `exe` path (`validateStagedExe`), and `ReadStagedManifest`.
   Check host reuse across apps and accounts: run, seed, sidecar, cmd, tty,
   and generation n. Check the plan's claim that retirement stops a host's
   units before its row can name another app.
2. **Fail-closed starts (rule 2).** Does every binary start path write the
   drop-in, or strictly remove it, before `systemctl start`? Does every
   removal error other than `ENOENT` refuse the start? Is the reload-owed
   accounting right for a removal at a start, a failed reload after a
   changed write, `removeGenFiles`, a restarted instance-control, and
   `genView`'s new MDWE check? Is anything other than these handlers able to
   start a binary unit that carries a leftover file (claims, egress)?
3. **Demo boxes and probes** never get the drop-in, on any family.
4. **Test and gate completeness.**
   - Would each new test fail without its change?
   - Are all the existing fixtures that the new show strings and owed reloads
     break listed in the task that breaks them, and run in its verification
     step? (Round 1 P1-7 listed some: confirm and find any others.)
   - Does the binary entry point pass `TestRootfsFilesAreRemovedOnlyBehindTheProof`?
   - Are `make code-health` (`handleAPIShip`, `apimode.go`, `runShip`) and
     the census chain file covered?

## Round 2

Earlier rounds: `docs/superpowers/plans/CODEX-FINDINGS-BINARY-JIT-PLAN-R1.md`
(round 1, Astra, at ae12d68fc: NOT READY, 8 P1).

First give one line per P1 and P2 from round 1: resolved, partly, or not.
Judge P1-1 to P1-4 against rev 2, where only what crosses the app boundary
remains a finding. Carry every unresolved or partly resolved finding forward
at its current severity, then add new findings. The verdict covers everything
outstanding, round 1 included.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The
  census, and review of any newly changed security, root, termination or
  production-storage behaviour, still check the fix; see AGENTS.md,
  "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a
P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section or task, the problem, the
evidence (file:line, verified), the failure scenario, a concrete fix and the
invariant or trust boundary it breaks (that is its fault family). End with
exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
