# Review brief: branch checkout-tax-id, round 1 of 3

Repo carlos/platform, branch `checkout-tax-id`, the commit that adds this brief (named in your prompt).
Under review: the diff `origin/main...HEAD`: PrepareCheckout adds `tax_id_collection[enabled]=true` and `customer_update[name]=auto` so EU business customers can enter a VAT number and Stripe Tax applies reverse charge (Paul's tax setup, 2026-10-31). Confirmed against the Stripe sandbox: a session with these parameters opens with tax_id_collection {enabled: true, required: never}.

## What to check

1. Prepared requests stay byte-stable: only newly prepared Checkout requests carry the new fields; a stored request is resent verbatim (Plan 6b Invariant: prepared bytes never change under a key).
2. `customer_update[name]=auto` does not overwrite anything the console relies on (the customer name the console set, if any) in a way that breaks billing.
3. The house-coupon path, the expiry path and every other Prepare* are unchanged.
4. Docs sentence accuracy.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

## Output

Findings ranked P1, P2, P3 with file:line, failure scenario and fix. End with exactly one verdict: **READY**, **READY AFTER FIXES**, or **NOT READY**.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.
