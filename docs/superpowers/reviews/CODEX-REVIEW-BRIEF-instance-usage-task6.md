# Review brief: instance usage Task 6 (@from and the usage route), round 1 of 3

Repo carlos/platform, branch `instance-usage`, commit 93887f31c.
Under review: the code in commit 93887f31c (`git show 93887f31c`), Task 6
of `docs/superpowers/plans/2026-11-29-instance-usage.md` (including its
round 3 note on request-driven jobs).
Authorities: `docs/superpowers/specs/2026-11-29-instance-usage-design.md`
(rev 5, merged on main as 96731431a) §4, §7, §8, §13; the plan's Task 6
and Global Constraints; AGENTS.md. Do not review against unmerged
branches.

You are an independent reviewer. This is a per-task review because it
is a security gate (tenant isolation across a memo; the hostname-history
check that makes the identity valid) and a cache user (AGENTS.md stopping
rule 3). Read the diff, then the code around it, and check every claim
against that code.

## Fixed: do not re-argue

- Paul's ruling (spec §2): a lower bound, no completeness claim, whole
  months from `from` only, no partial answer.
- The design of `@from` (spec §4): written create-only at the first
  verified-active hold with the switch on; moved only forward and only on
  a real break, judged by `HostsState.At` against the recorded
  activation; a pending or retrying start-up check (including an unread
  state after a failed first read) is 503 and touches nothing.

## What to check

1. Isolation: the memo key is (account sqid, app, month); the gate and
   the history check run before every memo hit; a usage credential for
   app A can never receive app B's answer, in any account.
2. `@from`: every branch of `usageFromCheck` against spec §4 and the
   console's real hostname-history state machine (`hostsused.go`):
   unread, incomplete, invalidated, latched, active-unverified,
   active-verified with the same or a new `At`; races between two
   consoles; never moving backwards; `RunUsageFrom` writes it on
   switch-on with no route call.
3. The read: only dates from max(month start, `from`) to today; only the
   app's own keys; absent objects are zero; any read, decode, key or
   size fault is a 503 and a failed `InstanceUsageRead` run, never a
   smaller figure; the per-key dry body does not weaken validation; the
   10,000-instance cap; sums and ordering.
4. The settled-day cache change (`usageDayDate`): no other family's keys
   change meaning; fleet-prefixed instance keys are not admitted.
5. The implementer's concerns, each to be ruled on: the job listed only
   while the switch is on; a store error on `@from` reusing copy F6; an
   over-cap object's misleading log line; an over-cap settled object
   staying cached as an error for up to six hours; a client hang-up
   marking the job failed.
6. The jobs guard change (`TestEveryWorkerReportsItsRuns` and the
   request-job list) keeps its check that every claim worker reports.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open. The census tests fail on this
branch until Task 9 writes its card; that is known.

## Output

Findings ranked P1, P2, P3. Each gives the problem, the evidence
(file:line, verified), the failure scenario, a concrete fix and the
invariant or trust boundary it breaks (its fault family). End with
exactly one verdict: **READY**, **READY AFTER FIXES** (no P1), or
**NOT READY** (P1s listed).

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
