# Review brief: census re-base C2 (branch census-rebase-c2), round 3 of 3

Repo carlos/platform, branch `census-rebase-c2`, commit b97dbcc390da2b6fa75f1281fdf4cadbc888df79.
Under review: the whole branch against origin/main.
Authorities: AGENTS.md on main ("The census", "Stopping rules"); the census tests in internal/provision on main; R0 (merged 6bead9d).

You are an independent reviewer. Read the diff, then the code it names, and check every claim against that code.

## Fixed: do not re-argue

- Paul's ruling 2 on amadan #280 and his choice of option A (recorded on #280, 2026-10-26) after stopping rule 2 fired on rounds 1-2: the census covers every file (whole file bytes) of every package in `go list -deps` of the root `carlos` binary for GOOS=linux GOARCH=amd64 and arm64, their embeds, root's systemd units and what they run, and infra. The console binary's packages and templates, and scripts/, are out of scope by design. No call graph. Do not argue for a narrower or call-graph scope.
- Claim code stays in the tree.

## What to check

1. Is the package-level scope complete by construction for the root binary: every package compiled into the linux amd64 and arm64 `carlos` binary, every file of it either arch builds (including build-tagged and cgo files), every embedded file, and anything root runs that is not Go (units, ExecStart* scripts, user_data, infra)? Does the guard test fail if a new package enters the binary without entering scope, independently of the census's own list?
2. Is any non-Go thing root executes now out of scope that was in scope before (scripts/ dropping out: does any root unit, user_data or root verb run a script from scripts/)? A root-run script out of scope is a P1.
3. The migration: carried rows byte for byte from the archived effective inventory, filtered to in-scope packages; seal; append-only chain from the new base; R0's removed and envelope-retirement paths.
4. The proofs are real: would each fail on a regression?
5. AGENTS.md: the scope stated in one paragraph with a way for an agent to check it; consistent with "Stopping rules".

## Round 3

Earlier rounds: docs/superpowers/reviews/CODEX-FINDINGS-census-rebase-c2.md (round 1) and CODEX-FINDINGS-census-rebase-c2-R2.md (round 2). First give one line per earlier P1: resolved (including by the change of design), partly, or not. Carry forward anything unresolved, then add new findings. In this round, a NOT READY also says whether the P1s share one cause, and whether refusing the case up front or cutting the feature would remove them.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list only.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3, each with section, problem, evidence (file:line, verified), failure scenario, concrete fix and the invariant it breaks. End with exactly one verdict: READY, READY AFTER FIXES, or NOT READY.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents. Do not run the full test suites.
