# Review brief: config receipts Plan 1 branch, round 4 (scoped, approved by Paul)

Repo carlos/platform, branch `config-receipts-1`, commit 5a2defb62b6fe860af8af7c14ffbf5c66101a8a3.
Paul approved a fourth round scoped to ONE thing: the config PUT door's body parsing and its guard tests, after the fix for round 3's P1 (`docs/superpowers/reviews/CODEX-FINDINGS-config-receipts-branch-3.md`: a trailing JSON object after the first dropped a supplied if_version). Fix diff: `cc241263..5a2defb62b6fe860af8af7c14ffbf5c66101a8a3`. Rulings: `.superpowers/sdd/2026-11-03-config-receipts-plan-1/fix3-rulings.md` and `fix2-rulings.md`. Fixer's report: "Fix wave 3" in `.superpowers/sdd/2026-11-03-config-receipts-plan-1/final-fix-report.md`.

## Scope

Only: how `handleAPIConfigPut` (internal/console/apiconfig.go) and the team scope gate it relies on (internal/console/teamdoors.go, scopeEnvironmentBody) read and decode the request body, how if_version presence is decided, and the guard tests for both. The question: is there still ANY body (any JSON form, member case, duplicate, trailing content, chunking, size near the cap, or a difference between what the gate sees and what the handler applies) for which a supplied if_version is not enforced, or for which the gate scopes one environment and the handler writes another? Nothing else is in scope; do not re-review the rest of the branch.

## Severity

- **P1**: a body for which a supplied precondition is not enforced, or gate and handler disagree. Blocks merge.
- **P2**: wrong or missing within scope. Fixed without another round.
- **P3**: polish. Follow-up list.

## Output

The round-3 P1: resolved, partly, or not. Then findings in scope (file:line, failure scenario with an exact body, fix). Then exactly one verdict: **READY**, **READY AFTER FIXES**, or **NOT READY**.

Do not edit files. Do not spawn subagents.
