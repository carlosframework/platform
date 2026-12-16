# Review brief: binary-app JIT opt-in plan, round 1 of 3

Repo carlos/platform, branch `binary-jit-405`, commit 1ecd2878a86cfb398cb1bb3cb72256a3e5e655b1.
Under review: `docs/superpowers/plans/2026-12-15-binary-jit.md`, against its spec
`docs/superpowers/specs/2026-12-15-binary-jit-design.md` (both on this branch;
the spec is Paul-approved, the plan is what you review).
Authorities: `docs/superpowers/specs/2026-10-24-rootfs-apps-design.md` §5.11 (R11,
merged) and the merged rootfs jit code in `internal/instancectl/rootfs.go`.

You are an independent reviewer. Read the plan, then the code it names, and
check every claim against that code.

## Fixed: do not re-argue

- Paul's rulings: the tenant opts in per release through the manifest (R11),
  not an operator grant; binary units get the same as rootfs; #405 option B
  (per-worker scoping), non-nested `carlos-app@`, claims, and the release/roll
  are out of scope.
- Session calls recorded in the plan's decisions 1 and 6 (pin the resolved
  version only for jit releases; keep the drop-in across stops). Attack their
  safety, not their cost trade-off.

## What to check

1. Trust boundary: root must decide jit only from what root staged. Can the
   agent, the app or a tenant make a non-jit release (or another app's
   release) start with MemoryDenyWriteExecute=no? Check the live-link read,
   `StagedManifestPath` provenance (who writes it, `internal/release/adopt.go`),
   and `validateStagedExe`.
2. Decision 1's race: a jit release's read and the bind must name the same
   version; a non-jit read can only make a start stricter. Is that true for
   every start path (run, seed, sidecar, gen, cmd, tty), including egress
   `restartRunning` try-restarts and any other systemctl start/restart of a
   binary unit outside these handlers?
3. Decision 2's invariant on shared sources (`<iid>/app` bound by run, seed and
   sidecar): tighten-before-move, loosen-after, under one lock. Find a state
   that pairs a non-jit binary with the drop-in.
4. Decision 6: with drop-ins kept across stops, can any later start of a
   unit run with a stale drop-in without passing through `layoutBinaryBuild`?
   Is the reload-owed accounting right (gen names never reused; sweep; a
   restarted instance-control)?
5. Demo boxes never get jit; probes never get the drop-in.
6. Wire shapes additive; old boxes refusing jit manifests (rollout note);
   console door re-ship conflict.
7. Tasks executable as written: names, files and line ranges exist; tests
   would fail without the change; census task complete.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a
P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section or task, the problem, the
evidence (file:line, verified), the failure scenario, a concrete fix and the
invariant or trust boundary it breaks (its fault family). End with exactly one
verdict: **READY**, **READY AFTER FIXES**, or **NOT READY**.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your
own. Do not run the full test suites.
