# Review brief: instance senders slice 1 plan, round 3 of 3

Repo carlos/platform, branch `instance-senders-submission`, commit named in the reviewer's prompt.
Under review: `docs/superpowers/plans/2026-11-30-instance-senders-1-own-address.md`.
Authorities: `docs/superpowers/specs/2026-11-30-instance-senders-on-submission-design.md`
(revision 5, APPROVED by Paul 2026-11-30, on this branch; the plan implements its §9 slice 1),
`docs/superpowers/specs/2026-11-12-platform-mail-submission-design.md` (merged), AGENTS.md,
and the code on `origin/main` `43dce353f`.

You are an independent reviewer. Read the plan, the spec, then the code it
names, and check every claim against that code.

## Fixed: do not re-argue

- The spec is approved, including Paul's rulings in its §12 (decision 9's
  tenant cut, decision 6's single-app address grants, decision 17).
  Report only places where the plan fails to implement the spec, or would
  not work as written.

## What to check

1. **Coverage.** Every slice-1 decision the spec's §9 lists (1, 2, 3, 4(b),
   6, 10, 11, 12, 15, 16, the address and teardown parts of 13, the
   address-key part of 14) has a task that implements it and a test that
   proves it.
2. **Will it work against the code.** Named files, functions, patterns
   (claim gate wrappers, `ClassifyMutation`, `allowWrite`, clireg, parity,
   docsite, census) exist and behave as the plan assumes.
3. **Ordering.** Does any task consume something a later task produces?
   Does each task leave the tree green?
4. **Fail-closed and isolation tests.** Are decision 2's old-mailer check,
   decision 15's guard and decision 16's strict inventory tested in a way
   that would fail if the property broke?
5. **AGENTS.md rules.** File/function size ratchet, new CLI commands return
   errors, no sleeps, parity/cli.md, census, delegation, per-task review
   sizing, no AWS change.

## Round 3

Earlier rounds: `CODEX-FINDINGS-instance-senders-1-R1.md` and `-R2.md`
beside the plan (both Astra). Stopping rule 2 triggered for the census
family in round 2; revision 3 states the invariant and checks it at every
task boundary instead of enumerating tasks. This round is limited to
revision 3's diff against revision 2 (`f909e67e4..HEAD`) and whether it
removes round 2's findings. First give one line per round-2 P1 and P2:
resolved, partly, or not. Then new findings only in the diff. A fourth
round needs Paul's go. Appendix B maps each finding to its answer.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the task, the problem, the evidence
(file:line, verified), the failure scenario, a concrete fix and the
invariant it breaks. End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
