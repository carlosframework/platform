# Review brief: instance usage, whole branch, round 1 of 3

Repo carlos/platform, branch `instance-usage`, commit c5cdec97c5c405f03bc975d7c4367d53f3f8b62b.
Under review: the diff `git diff origin/main...HEAD` (origin is the
amadan.net remote), excluding review briefs and findings files.
Authorities: `docs/superpowers/specs/2026-11-29-instance-usage-design.md`
(rev 5, merged on main as 96731431a), the plan
`docs/superpowers/plans/2026-11-29-instance-usage.md` (on this branch;
its own review history is at its end), the approved copy
`docs/superpowers/notes/instance-usage-copy.md`, AGENTS.md. Do not review
against unmerged branches.

You are an independent reviewer giving the one whole-branch review
before merge (AGENTS.md stopping rule 3). Read the diff, then the code
around it, and check every claim against that code.

## Fixed: do not re-argue

- Paul's ruling (spec §2): a lower bound; no completeness, no partial
  answer; whole UTC months from `from`; one object per box, date and app.
- The design (spec rev 5) is reviewed and closed. Review the code
  against it.
- Per-task Astra reviews already ran on Tasks 2, 3, 5 and 6 (findings in
  `docs/superpowers/reviews/CODEX-FINDINGS-instance-usage-task{2,3,5,6}-R1.md`);
  all were READY AFTER FIXES and their P2s are fixed. A P3 parked: the
  oversized-object log in `internal/console/usagedays.go` names the
  economics sweep.
- The census card has its own independent review running in parallel;
  do not duplicate it.

## What to check

1. Spec coverage end to end: R1-R7, D1-D8, T1-T13. Anything the spec
   requires that the branch does not do, or does differently.
2. Changes produced by P2 fixes that touch security and were not
   re-reviewed (AGENTS.md rule 1): the usage credential's rotation
   refusal while the switch is off (both rotate doors, commit 928e5f8ca);
   the bounded `@from` check and overflow checks (2f26b3e70).
3. Behaviour changes outside the feature: `getJSON` in the root package
   now returns an overflow error past 1 MiB for every caller instead of a
   silently truncated body (apimode_limit.go); the services help and its
   golden files; the jobs guard now admitting declared request jobs;
   code moved for the code-health ratchet (internal/host/canary_count.go,
   internal/console/hostnorm.go, apimode_limit.go, cmd/console
   startPostClaimWork, internal/host newUsageMeter): confirm each move is
   verbatim and behaviour-neutral.
4. The CLI output against the approved copy and the UX rule (state first),
   and `docs/site/cli.md`, parity rows.
5. Cross-task integration: the names, keys and shapes the meter, the
   flush, the route and the CLI share; the end-to-end test.
6. Rollout safety (spec §12): with `CONSOLE_INSTANCE_USAGE` off nothing
   user-visible changes on a console; with `CARLOS_INSTANCE_USAGE=off`
   a box writes nothing new; a box rolled back to an older build leaves
   nothing an older reader misparses.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the problem, the evidence
(file:line, verified), the failure scenario, a concrete fix and the
invariant or trust boundary it breaks (its fault family). End with
exactly one verdict: **READY**, **READY AFTER FIXES** (no P1), or
**NOT READY** (P1s listed).

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites (targeted `go test -run` is
fine; the sandbox may refuse to build).
