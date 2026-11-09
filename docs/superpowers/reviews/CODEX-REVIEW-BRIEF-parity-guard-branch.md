# Review brief: parity guard slice 3, whole branch, round 1 of 3

Repo carlos/platform, branch `design-parity-guard`. Under review: the diff `3c38e80a23776f06ebd1eed571979f0d73653002..a06cfc26` (`git diff 3c38e80a23776f06ebd1eed571979f0d73653002..HEAD`), the whole branch.
Authorities: `docs/superpowers/specs/2026-11-09-parity-guard-design.md` rev 3.1 (approved by Paul 2026-11-09), the plan `docs/superpowers/plans/2026-11-09-parity-guard.md` (its "Decisions the builder made" are rulings), and AGENTS.md. Approved as written on this branch; review the code against them.

You are an independent reviewer. Task 2 (internal/console routeDecls and the security scanners) has its own review (rounds in `CODEX-FINDINGS-parity-guard-T2*.md`); do not re-review its security scanners. Focus on everything else, and on how the parts fit.

## Fixed: do not re-argue
- Paul's cut: CLI registry and verb enumeration are slice 4; below-top-level CLI words are shape-checked only.
- Nine work packages, IDs as in parity/packages.tsv; region moves in wp-instances, door keys in wp-db-run.

## What to check
1. `internal/parity`: the parser and `Check` implement spec C1-C4 exactly, each rule with a negative fixture (C4 list, plus C2's two). Find a malformed table that parses and checks clean.
2. C5 (`TestParityCLITopLevel`) uses `docsite.TopLevelCommands` unchanged, both directions, `__` words shape-only.
3. The console coverage test reads `routeDecls` (not one server's registrations), excludes cli kinds by Kind, and fails both ways (missing row; member not a declaration; member that is a cli door), with messages naming the row.
4. The page: generated, counts customer rows only, stale check regenerates and diffs, `make parity-doc` refuses on problems.
5. The seeded table against the code: sample at least 25 rows across areas (both, partial, gap, cli-only, console-only, operator, box-local) and check each status against the CLI dispatcher and console handler. A row that says both where one side is missing, or gap where both exist, is a P2.
6. No root-binary change: nothing in package main changed, `internal/parity` is not in `go list -deps .`, census scope untouched. The AGENTS.md rule says what the spec's Constraints ask.
7. The work-package discussions (#734-#742) link back to their rows (read one with `amadan discuss show carlos/platform 734` if the CLI works for you; otherwise skip).

## Severity
- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output
Findings ranked P1, P2, P3. Each gives the section or task, the problem, the evidence (file:line, verified), the failure scenario, a concrete fix and the invariant it breaks (its fault family). End with exactly one verdict: **READY**, **READY AFTER FIXES** (no P1; listed P2s fixed without another round), or **NOT READY** (P1s listed).

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.
