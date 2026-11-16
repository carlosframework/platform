# Review brief: config receipts Plan 1 branch, round 3 of 3 (last), plus census

Repo carlos/platform, branch `config-receipts-1`, commit 21f246da49c30e5d41b9010389f541761f511d91.
Earlier rounds: `CODEX-FINDINGS-config-receipts-branch-1.md` (2 P1, 5 P2) and `CODEX-FINDINGS-config-receipts-branch-2.md` (1 P1, 1 P2), both in `docs/superpowers/reviews/`.
This round's fix wave is `33397adf..21f246da49c30e5d41b9010389f541761f511d91`; its binding rulings are `.superpowers/sdd/2026-11-03-config-receipts-plan-1/fix2-rulings.md` (Paul's ruling under stopping rule 2) and the fixer's report is the "Fix wave 2" section of `.superpowers/sdd/2026-11-03-config-receipts-plan-1/final-fix-report.md`.
Authorities as in round 1 (spec §4, plan 1, main at 5394c7f9).

## Fixed: do not re-argue

Paul's ruling in fix2-rulings.md: no If-Match synonym (a request carrying one is refused); if_version accepted only as a non-empty JSON string, presence decided once from the raw body; null, empty, non-string or repeated member is a 400 before any read. All earlier rulings (spec, ledger-minors file, final-fix-rulings.md). Deferred P3s stay deferred.

## What to do

First, one line per round-2 P1 and P2: resolved, partly, or not. Then check the fix diff for new breakage, in particular any remaining way a body that names if_version (any case, any JSON form, any position) is applied unconditionally. Then the census verdict per unit and re-pinned envelope at this tip (`docs/superpowers/notes/census-proposal-config-receipts-1.md`).

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list; never a reason for another round.

A P1 states its failure scenario and evidence (file:line). Do not raise a P2 to P1 to keep the review open. This is round 3: a NOT READY also says whether the P1s share one cause, and whether refusing the case up front or cutting the feature would remove them.

## Output

Disposition lines, findings P1/P2/P3 (file:line, problem, evidence, failure scenario, fix, fault family), census verdicts, then exactly one verdict: **READY**, **READY AFTER FIXES**, or **NOT READY**.

Do not edit files. Do not spawn subagents.
