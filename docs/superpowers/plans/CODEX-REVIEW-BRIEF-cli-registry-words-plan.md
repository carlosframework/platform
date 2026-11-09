# Review brief: CLI registry step 1 (words) plan, round 2 of 3

Repo carlos/platform, branch `cli-registry-words`, commit 8d9848935c92368d3075441346ffaace7fc5d95b.
Under review: `docs/superpowers/plans/2026-11-09-cli-registry-words.md`.
Authorities (merged on main): `docs/superpowers/specs/2026-11-09-cli-registry-design.md`
rev 5 (approved by Paul 2026-11-09), its findings files, the dispatcher
audit `docs/superpowers/notes/2026-11-09-cli-dispatch-audit.md`, AGENTS.md
("Stopping rules", "The census"). Do not review against unmerged
branches; if this work needs one, say so as a P1 and stop.

You are an independent reviewer. Read the plan, then the spec and the
code it names, and check every claim against that code.

## Fixed: do not re-argue

- The spec rev 5 and every ruling recorded in it (A0: no leaf dispatches
  on a word, no lint; box plumbing dispatchers stay whole; production
  changes are `change`). Review the plan against the spec, not the spec.
- This plan is step 1 only (words). Arguments, metadata beyond
  `Audience`, tool eligibility and `GoldenArgs` are steps 2-6.

## Round 2

Earlier round: `CODEX-FINDINGS-cli-registry-words-plan.md` (round 1).
First give one line per P1 and P2 from round 1: resolved, partly, or
not. Carry every unresolved or partly resolved finding forward at its
current severity, then add new findings. The verdict covers everything
outstanding, earlier rounds included. Fixes are marked **(plan R1-N)**.

## What to check

1. Does the plan implement every step-1 item of spec F (and A, D, E1-E2,
   G) with no gap, and nothing that belongs to later steps?
2. Can each task be built as written against the current code: the
   names, files and line ranges it cites, the dispatchers it assigns to
   each of Tasks 4-7 (is every dispatcher in main.go's switch and every
   nested one in the audit assigned exactly once?), and the interfaces in
   Task 1 that later tasks consume?
3. Task 3: is the corpus deterministic (environment, normalisation,
   parallelism, the base build from `git archive`), and would it catch a
   changed exit code, stream or message in any converted dispatcher? Does
   recording from the fork point at every task keep the gate honest?
4. Task 7 and the box plumbing: does anything in the plan change
   root-side order or behaviour?
5. Task 8: will the guard pass on the real table without weakening slice
   3's rules, and does the docsite move keep every doc check?
6. Ordering: does the branch build and pass its tests after each task?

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
