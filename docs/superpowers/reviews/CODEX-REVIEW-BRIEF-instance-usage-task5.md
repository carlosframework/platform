# Review brief: instance usage Task 5 (the usage role and its door), round 1 of 3

Repo carlos/platform, branch `instance-usage`, commit bf47d9cd5.
Under review: the code in commit bf47d9cd5 (`git show bf47d9cd5`), Task 5
of `docs/superpowers/plans/2026-11-29-instance-usage.md`.
Authorities: `docs/superpowers/specs/2026-11-29-instance-usage-design.md`
(rev 5, merged on main as 96731431a) §9 and §12; the plan's Task 5 and
Global Constraints; AGENTS.md ("A credential never mints a credential",
"Console security gates are ordered"). Do not review against unmerged
branches.

You are an independent reviewer. This is a per-task review because it
changes a security gate: who may mint a credential and which doors it
reaches (AGENTS.md stopping rule 3). Read the diff, then the code around
it, and check every claim against that code.

## Fixed: do not re-argue

- The role's design (spec §9): `usage` outside Admin's union, one door
  registered `Exactly(Usage, Instance, Operate, Admin)`, bound to one
  app, minted by an owner through the existing services doors, refused
  while `CONSOLE_INSTANCE_USAGE` is off. The browser form never lists it
  (plan round 1 ruling). The route handler is a placeholder until Task 6.

## What to check

1. Confinement: no path gives a usage credential any door but the usage
   route, for its own app only (another app: the byte-identical 404). No
   `Allow` set can carry Usage; `closedDoors`/`mintDoors` refuse it; the
   resolver fails closed on a usage row with no app, rungs or commands.
2. Every mint path: the API services door, the browser services POST
   (hand-made `role=usage`), the platform credential door, and any other
   mint or rotate path you can find. Each refuses with no app, and while
   the switch is off; none lets a credential mint a usage credential.
3. The switch: route registered only when on (404 when off); the env
   parsing; nothing else reads the switch wrongly.
4. The implementer chose `linkedRefuse` for the usage door in the
   linked-app policy (`internal/console/linkedpolicy.go`). Is that right
   given spec §8 (the route reads only this console's root boxes' count
   objects)? Say what it should be and why.
5. Tests: would they fail if a second door admitted Usage, if a mint
   path skipped a check, or if the switch were ignored?

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open. The census tests
(`TestPlan14RootReadCensus`, `TestPlan9B8RecordWriteCensus`) fail on this
branch until its census card is written (plan Task 9); that is known.

## Output

Findings ranked P1, P2, P3. Each gives the problem, the evidence
(file:line, verified), the failure scenario, a concrete fix and the
invariant or trust boundary it breaks (its fault family). End with
exactly one verdict: **READY**, **READY AFTER FIXES** (no P1), or
**NOT READY** (P1s listed).

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
