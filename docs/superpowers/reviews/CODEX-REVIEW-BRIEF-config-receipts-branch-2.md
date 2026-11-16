# Review brief: config receipts Plan 1 branch, round 2 of 3, plus census

Repo carlos/platform, branch `config-receipts-1`, commit 74670ba17430c587d5d0866cd35b61493a46ea66.
Round 1: `docs/superpowers/reviews/CODEX-FINDINGS-config-receipts-branch-1.md` (2 P1, 5 P2 plus one P2 triage row; census all APPROVE at f24e42ff).
The fix wave is `08eed55a..74670ba17430c587d5d0866cd35b61493a46ea66`; the controller's rulings for it are in `.superpowers/sdd/2026-11-03-config-receipts-plan-1/final-fix-rulings.md` and the fixer's report in `.superpowers/sdd/2026-11-03-config-receipts-plan-1/final-fix-report.md`. Copy changes came from `docs/superpowers/reviews/LUNA-COPY-RESULT-config-receipts-1.md`; judge truth, not wording.
Authorities as in round 1 (spec §4, plan 1, main at 5394c7f9).

## Fixed: do not re-argue

Paul's rulings in the spec; the controller's rulings in `docs/superpowers/reviews/config-receipts-1-ledger-minors.md`, `final-fix-rulings.md`, and these two new ones: the end-of-request re-read that sets version_after (combined unconditional writes; team creation then minting) may include a concurrent writer's change; if that re-read fails or the team no longer owns the bundle, the 200 carries no receipt. P3 items from round 1's triage stay deferred.

## What to do

First, one line per round-1 P1 and P2 (including the If-Match triage row): resolved, partly, or not. Then review the fix diff for new breakage in the same terms as round 1 (conditional-write soundness, authority, confidentiality, compatibility). Then census: the card `docs/superpowers/notes/census-proposal-config-receipts-1.md` was re-proposed; give a verdict per unit and re-pinned envelope at this tip.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list; never a reason for another round.

A P1 states its failure scenario and evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Disposition lines, then findings ranked P1/P2/P3 (file:line, problem, evidence, failure scenario, fix, fault family), then census verdicts, then exactly one verdict: **READY**, **READY AFTER FIXES**, or **NOT READY**.

Do not edit files. Do not spawn subagents. Focused `go test -run` only if your sandbox allows it.
