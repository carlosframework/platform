# Review brief: branch plans-6c-stripe-setup (live path), round 3 of 3

Repo carlos/platform, branch `plans-6c-stripe-setup`, the commit that adds this brief (named in your prompt).
Under review: the diff `origin/main...HEAD`. It adds `scripts/stripe-setup.sh` (sandbox setup, now with a guarded `--live` mode), the approved price book `deploy/billing/pricebook-2026-11-01-v1.json` (the draft's amounts, approved by Paul), the runbook `docs/superpowers/plans/2026-10-27-plans-6c-stripe-setup.md`, and fake-CLI tests in `cmd/console/stripesetup_script_test.go`. This script will next run against Carloku's live Stripe account, creating the products, yearly prices, portal configuration, house coupon and webhook endpoint that the flagship console's billing reads.

## Invariant

The script never writes to an account or mode other than the one named. In live mode it writes only live objects that exactly match the approved book and what the console's readiness check expects. A rerun is idempotent and never moves or changes an existing price.

## Round 3 (final)

Round 2 (`~/.cache/plans-6c-live/review-r2.md`) found 4 P1s and a P2. Stopping rule 2 applied, so these were fixed structurally:
- The script refuses traced execution and BASH_ENV before any key handling.
- The secret goes only to a script-made 0700 `mktemp -d` directory, through a held descriptor under umask 077.
- Paul ruled (2026-11-01) that an account created at or after the cutoff, including during the switch-on window, is a new account on the normal plan. The by-hand gap step is gone.
- Webhook endpoints must have `application == null`.
- The house command names the flagship console.

## What to check

1. Each round 2 finding is resolved, with no new instance of the secret-handling or webhook-scope families.
2. Anything still blocking a safe first live run: dry run, `--check`, `--apply`, `--check`.

This is the final round. Report only real defects; P3s go on a follow-up list. Don't reopen Paul's launch-window ruling.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

## Output

Findings ranked P1, P2, P3 with file:line, failure scenario and fix. End with exactly one verdict: **READY**, **READY AFTER FIXES**, or **NOT READY**.

Do not edit files. Do not call Stripe. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.
