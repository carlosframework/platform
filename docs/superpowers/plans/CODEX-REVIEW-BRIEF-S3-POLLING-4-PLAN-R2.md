# Review brief: S3 polling part 4 implementation plan, round 2 of 3

Repo carlos/platform, branch `s3-polling-4`, the commit named in your prompt.
Under review: `docs/superpowers/plans/2026-11-27-s3-polling-4.md`.
Authorities (MERGED on main, e210550): `docs/superpowers/specs/2026-11-27-s3-polling-4-design.md`
rev 4 and its review history `docs/superpowers/specs/CODEX-FINDINGS-S3-POLLING-4-R1.md`..`R3.md`;
part 3's plan `docs/superpowers/plans/2026-11-27-s3-polling-3.md` (built and merged: requestwitness,
DirStore.Requests, the host and console request witnesses).

You are an independent reviewer. Read the plan, then the code it names, and check every claim
against that code.

## Fixed: do not re-argue

- Paul approved spec rev 4 as is (its §7 option (a)): build it, relying on this plan's review and
  the differential tests. Do not re-argue the spec's goals, the moves-idle exception, the G2
  diagnostic exceptions, or the §3.3 unchanged readers. Report mechanisms in the PLAN that fail to
  honour the spec, or spec rules the plan cannot implement as written against the code.
- The spec's central rule (§3.1): "a filtered pass certifies nothing about the whole set". The
  plan implements it once (`Coverage.Certifies`). Check that it really is one mechanism and that
  no whole-set consumer escapes it.

## What to check

1. Every spec requirement (§3.1 rules 1-10, §3.2 four readers, §4 acceptance: the randomized
   differential tests, every deterministic witness, the startup witness, counting) has a task,
   and each task's tests include its slice of the differential tests.
2. The plan's interfaces match the code: names, signatures, packages, import cycles (e.g. the
   test-only `internal/provision/judgediff` importing registry and release), the DirStore hook,
   `getEach`/`ObserveWith` prefetch keeping record-before-slot and today's GET counts.
3. Reconcile (Task 2): is the consumer list of `recordScan` fields complete (reconcile.go,
   seedreconcile.go, the forward phase, haingress, agent)? Does the removal guard (keep rows whose
   host was listed but skipped) close the row-minted-after-selection race without changing
   fixed-state behaviour? Does the `freshStore` re-scan stay consistent? Replica observation for
   out-of-scope records with no assignment (reconcile.go:1521-1528, replicaplacement.go:49,
   replicadeploy.go:94, rollout NoteReplicaDeploy).
4. Agent gates (Task 3): rules 9 and 10 decided before `DepartureInventory.Begin`
   (agent.go:2332); `DepartureSummary`, the inventory nudger and admission facts as the inputs;
   whether a filtered pass's incomplete instance family (departure_inventory.go family/merge) can
   still mislead any consumer of `InventorySnapshot` (hadepartures.go:559, hadepartures_scan.go,
   hadepartures_wiring.go:237) when no departure is in progress; admission (agent.go:2379).
5. Console and housekeeper readers (Tasks 4-8): each selector against its reader's code
   (runsweep.go, seedsweep.go, lifetimes_migrate.go, retention.go, movespass.go movesIdle).
6. The differential harness: can it actually detect the round 1-3 spec findings (whole-set gates,
   duplicate seed hosts, journals without route rows, startup admission)? Are failures placed
   only on skipped records, and are both runs independently reset?
7. Anything a task needs that no task provides; task order; per-task review sizing.

## Round 2

Earlier rounds: `docs/superpowers/plans/CODEX-FINDINGS-S3-POLLING-4-PLAN-R1.md`. First give one line per P1 and P2 from round 1: resolved, partly, or not. Carry every unresolved or partly resolved finding forward at its current severity, then add new findings. The verdict covers everything outstanding. Rev 2 marks each fix **(plan R1-N)**; the nudger term was dropped rather than renamed (reason in Task 3).

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep
the review open.

## Output

Findings ranked P1, P2, P3. Each gives the task, the problem, the evidence (file:line, verified),
the failure scenario, a concrete fix and the invariant or trust boundary it breaks (its fault
family). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: one or more P1s, listed.

In round 3, a NOT READY also says whether the P1s share one cause, and whether refusing the case
up front or cutting the feature would remove them.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run
the full test suites.
