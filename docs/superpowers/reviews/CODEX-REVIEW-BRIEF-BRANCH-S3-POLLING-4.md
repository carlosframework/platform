# Review brief: branch s3-polling-4 (S3 polling part 4 build), round 1 of 3

Repo carlos/platform, branch `s3-polling-4`, the commit named in your prompt.
Under review: the diff `<merge-base>..<tip>` named in your prompt (a review package file is given).
Authorities (MERGED on main): `docs/superpowers/specs/2026-11-27-s3-polling-4-design.md` rev 4 (Paul approved
option (a)); the plan `docs/superpowers/plans/2026-11-27-s3-polling-4.md` rev 4 (Paul approved building it as
is, 2026-12-01; the plan is on this branch). The SDD ledger with every ruling and per-task review result:
`.superpowers/sdd/2026-11-27-s3-polling-4/progress.md` (git-ignored; read it from disk).

You are an independent reviewer. Read the diff, then the code around it, and check every claim against that code.

## Fixed: do not re-argue

- Spec rev 4's goals, the moves-idle exception, the G2 diagnostic exceptions, the §3.3 unchanged readers.
- The ledger's rulings (seed count default 20 with JUDGEDIFF_SEEDS=200 run once before handoff; retention
  refusal precedence; fix-round caps). Report only mechanisms that fail them.

## What to check

1. The central rule: a filtered pass certifies nothing about the whole set. Every whole-set consumer
   (departure inventory family completeness, startup admission's Reconciled, HA ingress completeness, the run
   sweep orphan gate) goes through `Coverage.Certifies`. Find any consumer that escapes it.
2. Reconcile (internal/provision/reconcile.go, judgeselect.go) and the agent gates
   (internal/host/reconcile_filter.go): fixed-state equivalence for selected records; removal never acts on a
   host it skipped; rules 1-10; the live re-scan (rule 7'); ReplicaWatched covering every per-host holder.
3. Console/housekeeper readers: run sweep, seed sweep, migration walk, moves idle, retention (with its
   refusal-precedence fix). Any decision that depends on a record a reader no longer judges.
4. The differential harness (internal/provision/judgediff and each *_judgeselect*_test.go): independent
   copies, failures only on skipped records, oracles from the filter-off run or a reference walk, never from
   the filtered run itself. Could any of them pass while a selected-record outcome regressed?
5. Request budget: no new bucket reads except the stated retention refused-path bound; witnesses pin exact counts.
6. Repo gates: code-health ratchets (release-importers 66, file and function line allowances), cross-builds,
   test runtime in CI (make test runs without -short), census overlay (TestPlan14RootReadCensus).
7. Production test seams (ForceJudgeAllForTest, ForceFilteredForTest, *Walked hooks, reconcilePassDone):
   inert in production?

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the area, the problem, the evidence (file:line, verified), the failure
scenario, a concrete fix and the invariant or trust boundary it breaks (its fault family). End with exactly
one verdict: **READY**, **READY AFTER FIXES** (no P1; listed P2s fixed without another round), or
**NOT READY** (one or more P1s, listed).

Do not edit files. Do not spawn subagents of your own. Do not run the full test suites (targeted -run is fine).
