# Review brief: process formation spec, round 3 of 3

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
- §5 rulings 7-11 (chained per-record deploys, the §6.7 cut, and the four
  cures chosen after round 2) are Paul's. Review the mechanisms, not the
  choices.
- Instance sizes ruling 11 (no new per-box polling) and ruling 12 (no live
  memory change) stand.

## What to check

Rev 4 applies Paul's four choices after round 2 (spec §5 rulings 8-11):
refusals both ways and one judged follower function with a randomized
simulation test (§6.6); no live moves, the formation pinned into the web
attempt and carried with the build (§6.4, §6.6); the formation as its own
signed object (§6.2, §6.8); one admission gate with hint memory and
re-stamping (§7). Review the mechanisms, not those choices.

1. §6.6 `NextFollower`: do its conditions cover begin, replay and retry
   against `NewAttemptAllowed`, `DurableAttempt`, `CarryBaselines`,
   `RetryRequested`, coordinator loss and parent lifetime change? Does the
   web order gate (every pinned type's followers bound to this attempt ID
   and done) close the round 2 bypasses?
2. §6.6 the pinned formation carried with the build: can a web generation
   ever start with a worker set other than the one pinned for its build,
   including on a halted attempt with mixed boxes, a rollback, a retry, and
   an agent restart (§6.4 persisted set)?
3. §6.2/§6.8: the own signed object. Is there any writer or reader path
   (purge, create, older console, a deploy run by an older console) that
   still loses or ignores it?
4. §7: does the gate at `activator/stateless.go:333` see every swap and
   start on a fleet box; does hint memory keep ruling 11 for every failure
   class; is the cold-start exception sound?
5. §6.4: the worker-only generation's recovery evidence (name and build
   persisted, sweep before exec).

## Round 3

Earlier rounds: round 1 at b27e71ab5 (`CODEX-FINDINGS-process-formation-R1.md`,
Astra 5 P1; `FABLE-FINDINGS-process-formation-R1.md`, Fable 3 P1) and round 2
at f0522bc4e (`CODEX-FINDINGS-process-formation-R2.md`, Astra 6 P1, 2 P2;
`FABLE-FINDINGS-process-formation-R2.md`, Fable 1 P1, 7 P2). Stopping rule 2
triggered after round 2 on four families (launch authority, worker-set
proof, policy writers, size freshness); Paul chose the cure for each
(rulings 8-11). This is the last round without Paul's go.

First give one line per P1 and P2 from round 2 (both files): resolved,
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
- **NOT READY**: one or more P1s, listed. Also say whether the P1s share
  one cause, and whether refusing the case up front or cutting the feature
  would remove them.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
