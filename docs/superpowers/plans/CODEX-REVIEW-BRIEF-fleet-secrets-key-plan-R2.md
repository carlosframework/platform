# Review brief: fleet secrets key implementation plan, round 2 of 3

Repo carlos/platform, branch `design-fleet-secrets-key`, commit named in your prompt.
Under review: `docs/superpowers/plans/2026-10-29-fleet-secrets-key.md`.
Authorities: the APPROVED spec `docs/superpowers/specs/2026-10-29-fleet-secrets-key-design.md` (rev 5, Paul 2026-10-29; its §2.1 invariants bind), the code on this branch (main 0c39af30), `AGENTS.md`. Do not edit files.

You are an independent reviewer. Read the plan and the spec, then the code each task names, and check every file:line, signature and name against the code.

## Fixed: do not re-argue

- The spec, approved after three Astra rounds (findings `docs/superpowers/specs/CODEX-FINDINGS-fleet-secrets-key-R1.md`, `-R2.md`, `-R3.md`). Review the plan against it, not the design itself.
- Spec §2.1: I1 confidentiality is hard; I2 availability is best effort. Further direct-mode, copy-path or race findings against I2 alone are not findings.
- The plan's rulings R-1 to R-3; challenge one only with an I1 failure or a would-not-work failure.

## What to check

1. Every spec requirement has a task, and no task builds something the spec does not ask for.
2. I1 in the plan: does Task 6's guard (`TestOnlySealKeyForBuildsSealers`) and its allowlist really catch every seal path in the code today (list any `appconfig.Seal*`, `archive.Seal` or key-parsing site the plan misses), and can Task 5's `sealKeyFor` ever return a key for a fleet not owned by the app's account?
3. Signatures and interfaces: do later tasks use exactly what earlier tasks produce? Would any changed signature (objstore, mail, `SetSecret`, `storeSealKey`, `convergeCallbackKey`, `rotateWebhookBudget`) break a caller the plan does not list?
4. Task 3's bucket owner record update and the hostops classifier change: is it safe, and is the order (record before registry) right for direct mode (Task 8)?
5. Lock order (account before app) on every path Tasks 5-7 put under `lockAccount`: any path that already holds an app or hostname lock first?
6. Tests: does each named test prove what its task claims, through production wiring (AGENTS.md "Rules this repo has paid for")?

## Round 2

Earlier round: `docs/superpowers/plans/CODEX-FINDINGS-fleet-secrets-key-plan-R1.md` (3 P1, 5 P2, all accepted). First give one line per round 1 finding: resolved, partly, or not. Carry unresolved ones forward at their severity, then add new findings, naming the invariant beside each (stopping rule 2).

## Severity

- **P1**: unsafe (an I1 break), would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list.

A P1 states its failure scenario and the evidence (file:line). Name the invariant beside each finding. Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3, each with task, problem, evidence (file:line) and fix. Then one verdict line: READY, READY AFTER FIXES (no P1), or NOT READY. A round with no P1 ends the review. This is round 2 of at most 3.
