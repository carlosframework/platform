# Review brief: CLI registry step 1, Task 3 (golden corpus), round 1 of 3

Repo carlos/platform, branch `cli-registry-words`. Under review: the diff
`e7c1c945..3ab5be86` (`clireg_golden_test.go`, `testdata/clireg-golden.jsonl`, `commands.go` skips).
Authorities: `docs/superpowers/specs/2026-11-09-cli-registry-design.md`
(rev 5, merged on main), sections A2, A6, A8 and B1 "Errors"; the plan's
Task 1 (`docs/superpowers/plans/2026-11-09-cli-registry-words.md`) and its
Interfaces block, which later tasks consume.

You are an independent reviewer. Read the diff, then the spec and the
plan, and check the code against them.

## What to check

1. Is the corpus deterministic and isolated (spec E1, plan Task 3 Steps
   2-3b): empty environment plus the listed variables, CARLOS_DATA_DIR,
   symlinks, the closed proxy, argv[0], 10 s limit failing, recording
   twice? Can a case read or write anything outside its directory (the
   config walk-up above the case dir; git walk-up for canary)?
2. Would replay catch a changed exit code, stream or message in any
   dispatcher converted later (Tasks 4-7)? Is the normalisation (log
   timestamp, case dir) too broad?
3. Does the generator cover what spec E1 lists: branch bare/help/-h/
   --help/unknown word/unknown flag, leaf -h/unknown flag, aliases,
   transparent words, When on and off? Are the skips justified (agent,
   adopt, plumbing)?
4. Is the base build (git archive of 7f4bdf3a, built in a temp dir,
   removed) sound, and does the file format replay exactly?

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line).

## Output

Findings ranked P1, P2, P3, each with evidence, failure scenario, fix and
fault family. End with exactly one verdict: READY, READY AFTER FIXES (no
P1), or NOT READY (P1s listed).

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
