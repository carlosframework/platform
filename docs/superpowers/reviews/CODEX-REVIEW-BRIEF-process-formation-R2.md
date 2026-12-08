# Review brief: process formation spec, round 2 of 3

Repo carlos/platform, branch `process-formation-1743`, commit named in the
reviewer's prompt.
Under review: `docs/superpowers/specs/2026-12-06-process-formation-design.md`.
Authorities (merged on main): `docs/superpowers/specs/2026-11-01-stateless-replicas-design.md`,
`docs/superpowers/specs/2026-10-21-instance-sizes-and-egress-design.md`,
`docs/superpowers/specs/2026-10-28-managed-fleets-design.md`, AGENTS.md.
Do not review against unmerged branches; if this work needs one, say so as
a P1 and stop.

You are an independent reviewer. Read the document, then the code it
names, and check every claim against that code.

## Fixed: do not re-argue

- Paul's rulings in the spec's §5 (2026-12-06, relayed on #1743): stateless
  apps only; stateless replicas §5.4/§5.5 revised (one copy of each type per
  box; a type with an entry leaves web copies; placement is a count only);
  deploy order release → workers box by box → web box by box, a failed
  worker switch stops the deploy before web; a CLI/console setting only;
  owned fleets only; approach A with a new row kind and one deploy state per
  instance; slice 0 (#1717) first. Report only mechanisms that fail to
  honour them.
- Rev 3 replaces §5 ruling 6's single deploy state with chained per-record
  attempts and cuts §6.7; both go to Paul with round 1. Review the mechanism,
  not that choice.
- Instance sizes ruling 11 (no new per-box polling) and ruling 12 (no live
  memory change) stand.

## What to check

Rev 3 reworked §6.2 (the formation moves into the signed app policy),
§6.3 (per-site kind table), §6.4 (worker-only dependencies), §6.6 (each
record keeps its own deploy; the console chains release, follower attempts
per type, then web; moving a type without a web restart), §6.7 (cut to
#1720), §6.8 (floor) and §7 (#1717 via a policy-revision hint on records).

1. §6.6 follower attempts: is the new begin reason (same target as the
   parent's attempt, parent release passed, judged against the parent read
   in the same app mutation) sound against `NewAttemptAllowed`,
   `DurableAttempt`, `CarryBaselines`, retries and a parent lifetime change?
   Can a follower attempt ever let a process copy run a build whose release
   did not pass, or skip a halted parent?
2. §6.6 the chain: does gating web's order on every active process record's
   attempt being `done` hold across coordinator loss, a process record
   retired or added mid-deploy, and a retry of a halted follower?
3. §6.6 moving a type: stopping or starting one named worker on a live web
   generation (`stopRootfsWorkersWhere`, `registerRootfsWorkers`) without a
   web restart. Do the stray rule, generation pins, `persistGenerations`,
   `replicaSwitchProof` and agent-restart recovery hold when a generation's
   worker set changes after registration?
4. §6.2/§6.8: with the formation only in the signed policy, does the floor
   close every writer (console re-sign, console artifact rollback, writer
   lease) and the retiring window?
5. §7: does the hint keep ruling 11 and the policy cache's failure classes,
   and does a swap step always see the new size?

## Round 2

Earlier rounds: round 1, `CODEX-FINDINGS-process-formation-R1.md` (Astra,
5 P1, 3 P2, 1 P3) and `FABLE-FINDINGS-process-formation-R1.md` (Fable 5.2,
3 P1, 8 P2, P3s), both at b27e71ab5. The round number counts both.

First give one line per P1 and P2 from round 1 (both files): resolved,
partly, or not. Carry every unresolved or partly resolved finding forward at
its current severity, then add new findings. The verdict covers everything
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

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
