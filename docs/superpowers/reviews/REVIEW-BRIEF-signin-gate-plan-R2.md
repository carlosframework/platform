# Review brief: sign-in gate implementation plan, round 2 of 3

Repo carlos/platform, branch `signin-gate`, commit named in your prompt.
Under review: `docs/superpowers/plans/2026-12-07-signin-gate-plan.md`.
Authority: the approved spec `docs/superpowers/specs/2026-12-07-signin-gate-design.md`
(rev 8, approved for planning under Paul's R13) and the code on this tip. The spec's
design is fixed; do not re-review it. Review the PLAN.

This is a defensive design review of our own product (CARLOS); the plan builds a sign-in
gate that protects customers' internal apps.

## What to check

1. Coverage: every mechanism, refusal, table, test and guard the spec requires appears in
   exactly one task, and nothing the spec does not ask for is added.
2. Order: each task's prerequisites land before it; the first merge is observable (the
   handbook signs in end to end); no task depends on unmerged work elsewhere.
3. Each task names real files and functions (verify paths), writes its tests first, and
   has a done check that is a targeted `go test ./pkg -run ...`; production-wired
   witnesses where the spec or AGENTS.md requires them.
4. Review classes (stopping rule 3) are marked correctly: security gate, root/census,
   cache, production storage, redirect.
5. Census, docs (`docs/site/cli.md`), copy review, cross-compile and the whole-branch
   review are present; no release step without Paul.
6. Anything that would not compile, would fail the existing gate (census, SQL census,
   route inventories, code-health), or contradicts the spec.

## Round 2

Round 1 findings: `ASTRA-FINDINGS-signin-gate-plan-R1.md` and
`FABLE-FINDINGS-signin-gate-plan-R1.md`; plan rev 2 ends with a table mapping each to its
fix. First give one line per round-1 P1/P2 from YOUR OWN round-1 file: resolved, partly,
or not. Then new findings, including any rev 2 introduced (the new task order, the B8
layer, the fixture, the deploy-watch client task, the console inventories rule, the
code-health extractions). Round 3 is the last without Paul's go.

## Severity, output

- **P1**: the plan would not produce a working, safe build of the spec, or a task
  would fail the gate. Blocks the build.
- **P2**: wrong or missing; fixed without another round.
- **P3**: clarity; follow-up list.

Findings ranked P1, P2, P3, each with the task, the problem, evidence (file:line), the
failure, and a fix. End with exactly one verdict: **READY**, **READY AFTER FIXES**, or
**NOT READY**. Do not edit files, spawn agents, or run the full test suites.
