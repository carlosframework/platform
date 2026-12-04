# Review brief: instance usage implementation plan, round 3 of 3

Repo carlos/platform, branch `instance-usage`, commit <see the prompt>.
Under review: `docs/superpowers/plans/2026-11-29-instance-usage.md`.
Authorities: `docs/superpowers/specs/2026-11-29-instance-usage-design.md`
(revision 5, merged on main as 96731431a; reviewed in three Astra rounds,
review closed) and AGENTS.md. Do not review against unmerged branches; if
this work needs one, say so as a P1 and stop.

You are an independent reviewer. Read the plan, then the spec and the code
it names, and check every claim against that code.

## Fixed: do not re-argue

- Paul's ruling (spec §2, posted on discussion #1519, 2026-11-29): cut
  completeness. The route returns bytes counted so far as a lower bound,
  no complete claim, no partial=1, counting valid from the first whole UTC
  month after switch-on, one file per app. Report only mechanisms that fail
  to honour it.
- The spec's design (identity = instance hostname, the family's keys, the
  role shape, the route's shape) is reviewed and closed. Review whether the
  PLAN implements it faithfully and buildably, not the design itself.

## What to check

1. Spec coverage: every requirement R1-R7, decision D1-D8 and test T1-T13
   has a task that implements and tests it.
2. Exactly-once (spec §5): does Task 3's queue algorithm and `writePart`
   guarantee at most once per batch and object, at least once while queued,
   ordering per object, markers kept forever, and the drop horizon as a
   limit on starting writes? Name any interleaving that double counts.
3. `@from` (spec §4, Task 6): does `usageFromCheck` move `from` only on a
   real break and only forward, leave it untouched on a pending or retried
   start-up check, and read the console's hostname history correctly
   (`internal/console/hostsused.go` `hostsCached`, `hostsActive`,
   `invalidateHosts`, `provision.HostsState.At`)? Is `RunUsageFrom` enough
   to write `@from` on switch-on day with no route call?
4. Authority (Task 5): is the usage role truly confined to one door, and is
   every mint path (CLI services door, browser services page, platform
   credentials) covered? Check `internal/svcrole/svcrole.go`,
   `internal/console/svcprincipal.go`, `apiservices.go`, `svcpage.go`,
   `platform_credentials.go`, `svcroutes_test.go`.
5. The meter (Task 2): the three callers (`internal/edge/edge.go` ~2771,
   `demo_traffic.go` ~217, `assetcatch.go` ~1159-1177), the far catch's
   primary rule, and that the old `usage/edge/` family is byte-identical.
6. The cache (`internal/console/usagedays.go`): is the plan's change to
   `usageDayDate` and the route's use of `usageDayReader` correct for keys
   whose last segment is not a date?
7. Buildability: names, signatures and file paths that do not exist or
   conflict with the code; tests that cannot be written as described;
   AGENTS.md rules (census, parity, docsite, code health, race, copy).

## Round 2

Earlier rounds: round 1, `docs/superpowers/plans/CODEX-FINDINGS-instance-usage-plan-R1.md`
(one P1, six P2, all resolved in round 2); round 2,
`docs/superpowers/plans/CODEX-FINDINGS-instance-usage-plan-R2.md` (one P1,
one P2). The plan's "Review history" section says how each was
handled. Finding 7's call for the user's own copy review is declined: the
operator's brief for this branch names Luna (gpt-6-luna) as the copy
gate; raise it again only with new evidence.

First give one line per P1 and P2 from round 2: resolved, partly, or
not. Carry every unresolved or partly resolved finding forward at its
current severity, then add new findings. The verdict covers everything
outstanding, earlier rounds included.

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

This is round 3, the last in the budget. A NOT READY also says whether
the P1s share one cause, and whether refusing the case up front or
cutting the feature would remove them.

Note: Tasks 1 and 2 are already being built on this branch (commits
after the plan's); review the plan, not that code.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
