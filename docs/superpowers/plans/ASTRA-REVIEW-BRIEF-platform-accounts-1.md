# Astra review brief: platform accounts slice 1 plan

You are reviewing an implementation plan cold. Read-only: do not edit, commit, run tests, or spawn reviewers of any other model.

- Spec (approved by Paul, do not reopen its decisions D1-D3 or its scope): docs/superpowers/specs/2026-11-19-platform-accounts-design.md
- Plan under review: docs/superpowers/plans/2026-11-19-platform-accounts-1-platform-layer.md
- Repo rules: AGENTS.md

Check, against the actual code in this worktree:
1. Authority: can any credential reach an account not linked to its platform, can a per-customer credential touch a second customer, can anything widen on a rolled-back console, does revoke really stop everything per request, does any person-only door open to a service credential.
2. Correctness of the plan's code facts (every file:line, function name, role table, door) and whether each task's tests would catch its failure modes.
3. Gaps: spec requirements in slice 1 scope with no task; interfaces between tasks that don't line up.
4. Over-reach: anything the plan builds that slice 1 doesn't need.

Output: findings ranked P1 (must fix before building), P2 (should fix), P3 (minor). Each with plan section/task, the code evidence (file:line), the failure scenario, and a suggested fix. End with a verdict line: READY, READY AFTER FIXES, or NOT READY. Be concise; no praise.
