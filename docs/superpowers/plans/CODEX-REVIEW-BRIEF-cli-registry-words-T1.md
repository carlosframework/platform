# Review brief: CLI registry step 1, Task 1 (clireg core), round 1 of 3

Repo carlos/platform, branch `cli-registry-words`. Under review: the diff
`fb0bba0d^..fb0bba0d` (`internal/clireg/`).
Authorities: `docs/superpowers/specs/2026-11-09-cli-registry-design.md`
(rev 5, merged on main), sections A2, A6, A8 and B1 "Errors"; the plan's
Task 1 (`docs/superpowers/plans/2026-11-09-cli-registry-words.md`) and its
Interfaces block, which later tasks consume.

You are an independent reviewer. Read the diff, then the spec and the
plan, and check the code against them.

## What to check

1. Does `Dispatch` implement A2 exactly: words only; every remaining
   argument passed unchanged; aliases; `When`; transparent words (once
   per level, recorded in `consumed`); `Default`/`DefaultLeaf` with
   `DefaultOn` (absent, flag = starts with `-`, word); `Fallback(args,
   consumed)`; `OnError` nearest on the path? Any argv shape where it
   consumes, drops or reorders an argument is a P1.
2. Does `Validate` refuse every A8 case, and refuse nothing a real
   dispatcher in the audit (`docs/superpowers/notes/2026-11-09-cli-dispatch-audit.md`)
   will need? The implementer added a stricter rule (a branch whose
   `DefaultOn` does not cover all three cases needs a `Fallback`): is it
   right?
3. `Runnable` and `ID`: will the projection (one line per leaf and
   unnamed default) and the parity guard built on it see every
   dispatchable path, with no duplicates?
4. Do the tests pin the behaviour, or would a plausible bug pass?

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
