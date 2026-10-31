# Review brief: branch sponsor-existing-accounts, round 3 of 3

Repo carlos/platform, branch `sponsor-existing-accounts`, the commit that adds this brief (named in your prompt).
Under review: the diff `origin/main...HEAD`. Paul's ruling (2026-10-31): every account that exists when plan limits switch on is sponsored with no limits, so no existing user hits a cap or has to pay; new accounts get normal plans. A new optional catalog field `sponsor_accounts_before` (RFC 3339) names the cutoff. Round 1 (findings in `~/.cache/sponsor-existing-accounts/review-r1.md`, all four addressed) led to a redesign. Settlement is now synchronous at console startup (`sponsorAtStart` / `SettleLaunchSponsorship` / `Store.SponsorExistingAccounts`), before billing, NewServer, workers and the listener. It writes every sponsored row in one transaction. A future cutoff, an unreadable account manifest or a failed write makes that start run with plans and billing off. The derived `sponsorOwed` gate was removed. Paul's rulings, added in this round: sponsored rows are exempt from the plan 3b daemon and always-on refusals; the billing page shows "Unlimited" for sponsored values.

## Invariant

No limit, cap, grace step, mail pause, throttle or limits record acts on an account that is owed a sponsorship, at any point, including before settlement, during a failed settlement, and across console restarts. Settlement never overwrites a row written by an operator or a checkout.

## Round 3 (final)

Round 2 (`~/.cache/sponsor-existing-accounts/review-r2.md`) found a P1, late materialization escaping sponsorship, and a P2, fractional cutoffs. Paul chose the structural fix for the P1: **sponsor on insert.** The rule lives in a one-row table, `plan_launch_sponsorship`. `SettleLaunchSponsorship` records the rule at startup and sponsors the existing accounts in the same transaction. A start with plans off clears it. Every account insert (`CreateAccount`, `EnsureAccount` used by NewServer materialization, `console member` and late CLI mints, and the ops backfill) applies the rule in its own transaction. The invariant is stated in `internal/console/plansponsor.go`. Fractional cutoffs are refused before parsing.

## What to check

1. The invariant holds on every path that makes an account row exist. Hunt for any insert into `accounts` that bypasses the rule, and for any way an account becomes visible to enforcement or checkout before its row commits.
2. Clearing and recording the rule can't leave it stale or wrong: a plans-off start clears it, and a `console member` run concurrent with a console start is safe.
3. The P2 fix is complete.
4. Earlier rounds' fault families don't recur (enforcement consistency, the payment boundary, settlement completeness, cutoff precision).
5. Census: the `internal/plans` envelope was re-pinned at this commit. Approve or reject it. Also check that the new table's classification in the claim SQL gate is right.

This is the final round. Report only real defects. P3s go on a follow-up list.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

## Output

Findings ranked P1, P2, P3 with file:line, failure scenario and fix, then the census verdict. End with exactly one verdict: **READY**, **READY AFTER FIXES**, or **NOT READY**.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.
