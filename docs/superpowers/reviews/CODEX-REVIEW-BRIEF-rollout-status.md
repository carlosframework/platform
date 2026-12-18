# Review brief: branch rollout-status, round 4, approved by Paul, limited to the cut

Repo carlos/platform, branch `rollout-status`, the commit named in your prompt.
Under review: what changed since round 3 (ba973b851): the commit "deploy --json: no follow command, and no account work", and the merge of main on top of it. Read the rest of `origin/main...HEAD` only as far as that needs.
Authorities: AGENTS.md, `docs/site/cli.md` on main, `deploywatch.go` (the deploy watch this must agree with).

You are an independent reviewer. Read the change, then the code it
names, and check every claim against that code.

## Fixed: do not re-argue

- Paul, 2026-12-14: take Dylan's `deploys-status` over and fix the six review findings on the branch page.
- Paul, 2026-12-14 (#1974): the name is `carlos rollout status`; and the rollout has no outcome unless every instance was seen: one gate (`unseen`), one guard test (`TestRolloutOutcomeNeedsEveryInstanceSeen`). A failure beside an instance that could not be seen is in its row, not in the headline or the exit code. That cost is accepted.
- The wording goes to Paul separately. Report wording only where it is false.
- Out of scope, follow-ups: a credential that can read this and cannot promote; the console leaving a record it
  cannot read off the instance list without saying so (the deploy watch has the same gap).

## What to check

1. Exit 0 or `final: true` said of a rollout that is not over, or not wholly seen. Walk every path in
   `readRolloutStatus`, `readRolloutInstance` and `summarizeRollout`.
2. An error or an unanswerable question that exits 3, 4 or 5, or an outcome that exits 1 without saying why.
3. Any answer that differs from what `carlos deploy` would conclude from the same report.
4. `deploy` without the new flags behaves as before, byte for byte, including the proposed, held and no-instance paths
   that moved from `runDeploy` to `deployAnnounce.answered`. `deployWatch`'s timeout text after `pendingReason` was split out.
5. `--json`: exactly one line on stdout on every path that exits 0, `--help` aside. No trace left of `follow` or of the account
   resolution that served it, in code, docs or tests.
6. `docs/site/cli.md`: every statement true of the code; the `carlos deploy` section whole again.
7. The new tests fail when the rule they name is broken.

## Round 4

Earlier rounds: `ASTRA-FINDINGS-rollout-status-R1.md`, `REVIEW-rollout-status-R1-fable.md`, `-R2.md` and `-R3.md`. After round 3
(one P1, in the account family that rounds 1 and 2 had also found) Paul chose on 2026-12-14 (#1974) to cut `follow`, and approved
this round for the cut alone.

First give one line per P1 and P2 from round 3: resolved, partly, or not. Then new findings in the changed code.

How round 3 was answered, where it was not simply fixed as asked:

- P1 1: `follow` and `deployAnnounce.account` are gone; a deploy names its account as it does on main. The bug they led into is on
  main without this branch, and is #1975.
- P2 3, an account name that changes meaning between two reads of `rollout status`: declined. Every command of this CLI that makes
  more than one request has it, and it is not this command's to solve alone.
- P2 4: `runDeploy` promotes and watches the version as typed, as on main. Only the `--json` line carries the stored name.
- P2 5: the line carries the channel as the console has it. That a padded `--channel` finds no instance to watch is main's behaviour.
- The census and the copy review are their own gates, after this.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the problem, the evidence
(file:line, verified), the failure scenario, a concrete fix and the
invariant or trust boundary it breaks (that is its fault family). End with
exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
