# Review brief: sign-in gate implementation plan, round 3 of 3 (the last without Paul's go)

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

## Round 3 (the last without Paul's go)

Earlier rounds: your own `*-FINDINGS-signin-gate-plan-R{1,2}.md`. Plan rev 3 ends with a
"Round 2 findings and their fixes" table. The spec is now rev 8.1: §22 adds four author
clarifications that came out of round 2 (demo apps refused at set, set/clear for people
only, `signin_state`, a citation); check the plan follows them. First one line per
round-2 P1/P2 from YOUR OWN round-2 file: resolved, partly, or not. Then new findings.
A NOT READY must name the smallest change to READY.

## Severity, output

- **P1**: the plan would not produce a working, safe build of the spec, or a task
  would fail the gate. Blocks the build.
- **P2**: wrong or missing; fixed without another round.
- **P3**: clarity; follow-up list.

Findings ranked P1, P2, P3, each with the task, the problem, evidence (file:line), the
failure, and a fix. End with exactly one verdict: **READY**, **READY AFTER FIXES**, or
**NOT READY**. Do not edit files, spawn agents, or run the full test suites.
