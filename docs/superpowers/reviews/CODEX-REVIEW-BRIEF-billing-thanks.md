# Review brief: branch billing-thanks, round 1 of 3

Repo carlos/platform, branch `billing-thanks`, the commit that adds this brief (named in your prompt).
Under review: the diff `origin/main...HEAD`: a thank-you panel on the console billing page after a completed Checkout return (handleBillingDone redirects to /a/{sqid}/billing?welcome=1), plus readable pack and currency text in the plan summary. Copy approved by Paul on 2026-10-28.

## Fixed: do not re-argue

- The design and the approved copy.

## What to check

1. The panel shows only to an owner, only when the account's subscription is live and paid with a billing-owned plan, and never for a hand-typed `?welcome=1` on a free, settling, collecting or problem account, or to a member. Nothing in the panel acts on billing state (no forms, no provider calls).
2. handleBillingDone: the redirect target changes only on a completed, paid return; settling and other returns behave as before; the flag can't be used to open a redirect elsewhere.
3. The anchors (#packs-title, #upgrade) exist whenever their buttons render; Upgrade is hidden on the top plan; Add packs is hidden when the plan has no packs.
4. Currency display in capitals only; form values and the currency guard (TestBillingPagePricesFollowShownCurrency) unchanged.
5. Dark and light themes, 390 px, reduced motion.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

## Output

Findings ranked P1, P2, P3 with file:line, failure scenario and fix. End with exactly one verdict: **READY**, **READY AFTER FIXES**, or **NOT READY**.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.
