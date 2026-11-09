# Review brief: CLI registry step 1, Task 7 (system, root-run), round 1 of 3

Repo carlos/platform, branch `cli-registry-words`. Under review: the diff
`60ec807c..b1abd1d1` (`system*.go`, `commands.go`, corpus).
Authorities: `docs/superpowers/specs/2026-11-09-cli-registry-design.md`
(rev 5, merged on main), sections A2, A6, A8 and B1 "Errors"; the plan's
Task 1 (`docs/superpowers/plans/2026-11-09-cli-registry-words.md`) and its
Interfaces block, which later tasks consume.

You are an independent reviewer. Read the diff, then the spec and the
plan, and check the code against them.

## What to check

The spec's A0 (box plumbing stays whole), A2 (fallback with `consumed`),
A6 (`system router` transparent), B6 (`system demos`, `box`/`group role`)
are the authorities, with the plan's Task 7 and the dispatcher audit
(part B, "system").

1. Byte for byte: for every `system` verb, does every invocation shape
   (bare, help words, unknown words, `router` forms, flags before and
   after the verb, bad values) produce today's stdout, stderr and exit
   code? Compare the diff against the code at 7f4bdf3a, not only the
   corpus.
2. Root-side order: does anything that runs as root (`apply`,
   `guard-*`, `group-maintenance`, `files`, `host-env`, `named-units`,
   `install-channel`, `journal-migrate`, `floor-allows-prev`,
   `runsc-ensure`, `exec-sandbox-allows-prev`, `db-worker`) now run a
   check in a different order, receive different arguments, or skip a
   check? Any such change is a P1.
3. `system demos` split: does every verb still run today's manual loop
   and after-loop checks, with the same error for every bad input?
4. Do the corpus extras pin the risky shapes, and is anything missing?
5. Census: is this argument routing only (no root-read added)?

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
