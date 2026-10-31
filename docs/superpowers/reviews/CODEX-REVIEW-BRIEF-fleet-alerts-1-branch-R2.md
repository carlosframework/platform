# Review brief: fleet alerts Plan 1, whole branch, round 2 of 3

Repo carlos/platform, branch `design-fleet-alerts`.
- **Under review:** the fix diff `6f28faaeeedfc41488f699d681678e7e87c12490..<this brief's parent>`.
- **For context:** the full branch diff from `c24e7a04b16ebafe305f662bdd19fd915e5ff8c5`.
- **Authorities:** as in `CODEX-REVIEW-BRIEF-fleet-alerts-1-branch.md`.

## Round 2

Earlier round: R1 on 6f28faae, `CODEX-FINDINGS-fleet-alerts-1-branch-R1.md`. NOT READY: 2 P1s, 5 P2s and 1 P3. The census was approved for every class.

The controller ruled on each finding. The rulings are R-37 to R-45, with reasons, in `.superpowers/sdd/2026-10-30-fleet-alerts-1-engine-connectors/progress.md`, a git-ignored file in the worktree that you can read on disk. Summary:

| Finding | Ruling |
|---|---|
| P1 1 | R-37: unsubscribe clears the confirmation, and only a recipient's fresh confirm link lifts it |
| P1 2 | R-38: every process's first pass reconciles each sealed target and persists `needs_reentry` |
| P2 3 | R-39: a flapping hold starts whenever the firing members empty, for any reason |
| P2 4 | R-40b: certificates are judged from fresh boxes, and members are kept while any box is stale |
| P2 5 | R-41: no unconditional fallback after an error |
| P2 6 | R-42: setting a rule Off deletes its unsent rows, and the drain rechecks |
| P2 7 | R-43, R-44, R-45: the Luna docs pass |
| P3 8 | comment reworded |

The fix report is `.superpowers/sdd/2026-10-30-fleet-alerts-1-engine-connectors/final-fix-report.md`.

First give one line per R1 P1 and P2: resolved, partly, or not. Carry any unresolved finding forward at its severity, then add new findings in the fix diff only. The verdict covers everything outstanding.

Check the census too:
- The fix diff should move no root-read census envelope. Confirm that.
- Confirm the record-write census re-pin of `NewServer` and the new authority site (`seal.Open`) are accurate.

## Fixed: do not re-argue

- Paul's rulings, and the controller rulings R-1 to R-45.
- The residuals the controller accepted:
  - an all-gone flapping incident closes as "cleared"
  - an R-42-deleted fire leaves its incident marked notified

  Raise one of these only if it is unsafe.

## Severity, output and verdict

As in round 1's brief: P1, P2 and P3 with evidence, ending in READY, READY AFTER FIXES or NOT READY.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.
