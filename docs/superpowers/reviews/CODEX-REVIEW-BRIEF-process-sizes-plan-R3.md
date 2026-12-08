# Review brief: process sizes plan, round 3 of 3

Repo carlos/platform, branch `process-formation-1743`, commit named in the
reviewer's prompt.
Under review: `docs/superpowers/plans/2026-12-07-process-sizes.md`, against
its spec `docs/superpowers/specs/2026-12-06-process-formation-design.md`
(rev 7). Authorities (merged on main): the instance sizes spec
(`2026-10-21-instance-sizes-and-egress-design.md`), the rootfs apps spec
(`2026-10-24-rootfs-apps-design.md`), AGENTS.md.

You are an independent reviewer. Read the plan, the spec, then the code the
plan names, and check every claim against that code.

## Fixed: do not re-argue

- The spec's §5 rulings (Paul), including ruling 6: the rev 6 review's
  P1s and P2s are fixed in rev 7 and **this plan review checks those
  fixes**; the over-commit is a warning, not a refusal.
- The sizes spec's rulings 11 and 12.

## What to check

1. **The rev 6 findings are fixed.** For every P1 and P2 in
   `CODEX-FINDINGS-process-formation-R5.md` and
   `FABLE-FINDINGS-process-formation-R5.md`, say whether the spec (rev 7)
   and the plan's owning task fix it: resolved, partly, or not.
2. Security and termination: Tasks 2, 3, 5 and 6 (worker slice start, egress
   over every slice under one lock, termination proofs and teardown,
   host-empty proofs). Does each task's test actually fail if the property it
   guards is broken? Is any site that grants release, retirement, a move or
   egress left out of `HostSlices` or the guard test's allow-list?
3. Interfaces: do names, signatures and types agree across tasks; does each
   task's Consumes match an earlier task's Produces?
4. The console side (Tasks 11-14): lifetime keying under purge, recreate and
   rename; the destination gate's coverage; the re-sign's revision and audit
   discipline; the drop report's three states.
5. The plan's own open points and deviations from the spec (its "Open
   points" section and the drafter's notes): `instances list` gains a
   `PROCESS-SIZES` column (the code has no `SIZE` column); no console
   promotion floor exists to copy, so an older console is covered by the
   drop report; no separate join gate. Are these sound?
6. Census and review gating: are the census-scope tasks and the per-task
   reviews (stopping rule 3) right?
7. Proportion: the plan is long (about 970 lines). Name any section that
   writes code instead of deciding it.

## Round 3

Earlier rounds: round 1 (`*-FINDINGS-process-sizes-plan-R1.md`) and round 2
(`*-FINDINGS-process-sizes-plan-R2.md`: Astra 4 P1, 3 P2; Fable 1 P1, 4 P2).
After round 2, stopping rule 2 triggered and Paul ruled (2026-12-07, spec §5
ruling 7): (1) a permanent first-use console floor, written only after a
successful set; (2) one publication-state transition table used by the door,
the re-sign and the GET, with table tests; (3) one enumeration classification
with positive fixtures against the real production sites plus the negative.
Review the mechanisms, not those choices.

First give one line per round 2 P1 and P2 from both files: resolved, partly,
or not. Carry unresolved ones forward, then add new findings. This is the last
round without Paul's go: a NOT READY also says whether the P1s share one
cause, and whether refusing the case up front or cutting the feature would
remove them.

Open points the plan raises for you to judge: the door reports success and
retries the floor put on the next re-sign if the put fails after the commit;
the dev drill makes the dev deployment's console floor permanent.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish; follow-up list.

A P1 states its failure scenario and the evidence (file:line). Do not raise a
P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3, each with the task, the problem, verified
evidence, the failure scenario, a concrete fix and its fault family. Then the
item 1 table. End with exactly one verdict: READY, READY AFTER FIXES, or NOT
READY.

Do not edit files. Do not spawn reviewers of your own. Do not run the full
test suites.
