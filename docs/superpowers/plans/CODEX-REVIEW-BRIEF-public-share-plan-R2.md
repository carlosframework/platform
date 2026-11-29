# Review brief: public shares slice 1 plan, round 2 of 3

Repo carlos/platform, branch `public-share`, commit 2d295212932808479d1fe03995f7943a3501e694.
Under review: `docs/superpowers/plans/2026-11-28-public-share-slice1.md`.
Authorities: the spec `docs/superpowers/specs/2026-11-28-public-share-design.md`
rev 3.1 on this branch (its review closed at round 3, READY AFTER FIXES,
fixes applied: `CODEX-FINDINGS-public-share-R3.md`), the copy record
`docs/superpowers/plans/2026-11-28-public-share-copy.md` (approved), and,
merged on main, the linked deployments design and AGENTS.md. Do not review
against unmerged branches; if this work needs one, say so as a P1 and stop.

You are an independent reviewer. Read the plan, then the code it names,
and check every claim against that code (base origin/main e210550b1).

## Fixed: do not re-argue

- The spec's design and Paul's rulings in its §10 (2026-11-28, #1464):
  no liveness-based ending, an 8-hour lifetime, the weaker stop guarantee,
  no numeric request budget, default on, 3 live shares per account, free
  accounts included, the person's 10-a-day create budget, `share-<6>`.
- The approved copy. Report only a string the plan uses wrongly.

## What to check

1. Does the plan implement the spec, all of it and only it? Name any spec
   requirement no task carries, or a task that adds something the spec
   does not have.
2. Will each task's code work as written against the real code: the
   functions, gates, helpers, templates and tests it names (for example
   `apiPrincipalAccount`, `apiPerson`, `linkRoleCreates`,
   `allowAppCreate`, `linkRoute`'s pre-sync, `linkedRefusalFor`,
   `account_fleet.html`'s chip, `newLinkScene`, `rawErr`, the demo
   operator gate, `closedDoors`/`mintDoors`/`systemDoors`)?
3. Task 4 claims the one-publication rule needs no extra SQL clause
   because the share credential can only ever publish its immutable
   `share_name` and the apps table holds one row per account and name.
   Is that true, including trashed rows and the publish door's idempotent
   retry?
4. The trust boundary: can anything in the plan let a share credential, or
   a request through the tunnel, reach more than the spec allows?
5. The repo's gates: the code-health ratchet (`server.go`, `apimode.go`,
   `log.Fatal`, sleeps), parity, the docsite check, the clireg golden,
   the census scope of `internal/share` and the root package.
6. Are the tests named enough to catch the failures in the review focus?

## Round 2

Earlier round: `docs/superpowers/plans/CODEX-FINDINGS-public-share-plan-R1.md`
(against rev 1). The plan's last section maps each finding. First give one
line per P1 and P2 from round 1: resolved, partly, or not; carry forward
any not resolved; then add new findings, with the fault family beside
each. Check in particular the new Task 6b and the `internal/share`
`Console` split it relies on.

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
