# Review brief: instance usage Task 3 (the flush queue), round 1 of 3

Repo carlos/platform, branch `instance-usage`, commit 964f7b7ce.
Under review: the code in commit 964f7b7ce (`git show 964f7b7ce`), Task 3
of `docs/superpowers/plans/2026-11-29-instance-usage.md`.
Authorities: `docs/superpowers/specs/2026-11-29-instance-usage-design.md`
(rev 5, merged on main as 96731431a) §5, §6 and §12 (switch, census);
the plan's Task 3 and Global Constraints; AGENTS.md. Do not review
against unmerged branches.

You are an independent reviewer. This is a per-task review because the
flush feeds billing and runs in the root binary's agent (AGENTS.md
stopping rule 3). Read the diff, then the code around it, and check every
claim against that code.

## Fixed: do not re-argue

- Paul's ruling (spec §2): counts are a lower bound; a lost count is
  acceptable, a double count is not.
- The design (writer id per process, batch id per drain, `applied` kept
  forever, the 24-hour drop horizon as a limit on starting writes,
  per-object ordering, one object per box, date and app) is reviewed and
  closed.

## What to check

1. Exactly once: no interleaving of failed, lost-answer, delayed and
   retried conditional Puts, overlapping writers on one box, restarts,
   or horizon drops merges a batch into an object twice. Ordering: a later
   batch is never written to an object while an earlier batch still owes
   it.
2. The horizon: no write or retry is started for a bucket whose hour began
   more than 24 hours before the tick; exactly 24 hours is kept; drops are
   counted in `DroppedBytes` and on the box status.
3. Keys and bodies: an unsafe account or app never produces a key outside
   `usage/instances/`; a body failing its v1/key check stops that object's
   write and leaves the batch queued (until the horizon); the queue never
   wedges other objects.
4. The old `usage/edge/` family is byte-identical and still skips empty
   flushes; the instance write runs on the same (prefix-rebased) store.
5. The off switch `CARLOS_INSTANCE_USAGE=off`: no counting, no writes.
6. The randomized simulation (T5) actually checks the invariants the spec
   lists after every step, and would fail on the obvious breakages.
7. Root-binary hygiene: ctx passed on, no sleeps in tests, logs bounded
   (an unsafe name logs once per bucket today: is that a problem?).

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
your own. Do not run the full test suites.
