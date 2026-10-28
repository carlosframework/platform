# Review brief: census for branch rootfs-apps-4-console, round 1 of 3

Repo carlos/platform, branch `rootfs-apps-4-console`, commit b0f90c61d01276cb43147ecc02e0137b27766b3c, worktree /home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-4.
Under review: the census card `docs/superpowers/notes/census-proposal-rootfs-apps-4.md`, its overlay under `internal/provision/testdata/` (plan14-root-reads-rootfs-apps-4*.tsv), its claims file, and the card's hand sections. Read them against the diff `origin/main...b0f90c61d01276cb43147ecc02e0137b27766b3c` (merge base 674fec48). The card names one unit, `cli.go` `runShip` (the new `--env` flag of `carlos ship --check`); the branch also changes root-package files that the census tool did not list as units (apimode.go, instances_cli.go, instances_rootfs.go, ship_check.go, ship_rootfs.go): confirm whether that is right under AGENTS.md's census scope.
Authorities: AGENTS.md "The census: the reviewer decides" and "Stopping rules"; the rootfs spec §5.8 (the local check). The branch is rootfs apps Plan 4 (console, CLI, docs, a sample app, and ship --check --env).

You are the independent census reviewer (the code was written by Claude models). You decide every class.

## What to check
1. For every unit and envelope: approve or reject per AGENTS.md. Reject if the change lets root open, run, query or follow anything it did not before, from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment root relies on; if a new unit's disposition is wrong for its reads; or if the diff cannot settle it.
2. `--env`: its values go only to the developer's local container runtime as -e argv during `carlos ship --check`; they never reach a box, root, the console or a shipped release.
3. The record-write census: confirm no record-write site changed (TestPlan9B8RecordWriteCensus passes with main's inventory).

## Severity
P1 blocks merge; P2 fixed without another round; P3 follow-up. A P1 states its failure scenario and evidence (file:line).

## Output
First a table with one row per unit and envelope: unit, class/disposition, verdict (APPROVE/REJECT), lines read. Then findings ranked P1, P2, P3. End with exactly one verdict: READY (every unit approved, no P1, no P2) / READY AFTER FIXES / NOT READY.

Do not edit files. Do not spawn reviewers or subagents. Do not run the full test suites.
