# Review brief: deploy edge default, round 1 of 3

Repo carlos/platform, branch `fix/deploy-edge-718`.
Under review: the full diff from origin/main to the branch tip containing this brief.
Authorities: discussion #718; merged specs
`docs/superpowers/specs/2026-10-05-deploy-credential-design.md` (especially R2, R5 and section 7);
release pipelines v2 design in platform-infrastructure at
`platform-design/superpowers/specs/2026-08-20-release-pipelines-v2-design.md`.
The issue's option 1 narrows the meaning of pipelined for deploy scope: the
exact default single edge channel with no bake or rules is exempt. Everything
else remains restricted. Explicit bake strings, including 0s, remain restricted.

You are an independent Opus reviewer. Read the diff and verify against code.
No completed review rounds yet. Sonnet investigation and Opus availability
attempts were rejected by the provider's weekly usage limit; neither produced
findings or constitutes a completed review. Maximum three rounds. Stop at the
first round with no P1. Fix P2s without reopening, subject to census and review
of newly changed security behavior. P3s are follow-ups only. Two consecutive
rounds finding the same invariant broken require stopping for the owner's choice.

## Fixed: do not re-argue

- Keep apps create's signed pipeline file; absence retains the legacy ladder.
- Keep rung scope, hotfix refusal, stable refusal and scoped signing.
- No new CLI command, production change or new user-facing wording.

## What to check

1. Every early and primitive callback scope check receives the actual pipeline.
2. Only the exact single unrestricted edge channel is exempt, including gate
   passes. All approval rules, bake strings, other single channels, empty and
   multiple channel configurations remain restricted. Unreadable pipeline
   handling and rechecks before writes remain intact.
3. The CLI uses the existing table for every nondefault configuration and
   preserves the existing missing-pipeline display.
4. Read the census card `docs/superpowers/notes/census-proposal-deploy-edge-718.md`
   and approve or reject every entry and envelope with file:line evidence.
   No new root reads are intended. The root package envelope changes because
   runPipelineShow's display condition changes.
5. Tests cover grant scope, protected configurations, promote, rollback and
   signed grants. Consider authorization races and the accepted R5 gap.

## Severity

- P1: unsafe, would not compile, a test fails, or would not work. Blocks merge.
- P2: wrong or missing. Fix without another round; census and newly changed
  security behavior still need checking.
- P3: clarity or polish. Record as follow-up, never start another round.

Each finding states scenario, verified file:line evidence, concrete fix and
invariant or trust boundary (fault family). Do not raise P2 to P1 to keep review open.
End with exactly one verdict: READY (no P1/P2), READY AFTER FIXES (P2 only),
or NOT READY (P1 present). Round 3 NOT READY also names whether a shared cause
can be removed by refusing the case or cutting the feature.

Do not edit files, spawn reviewers or subagents, or run full test suites.
