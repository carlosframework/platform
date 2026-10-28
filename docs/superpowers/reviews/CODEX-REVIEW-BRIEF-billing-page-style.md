# Review brief: branch billing-page-style, round 1 of 3

Repo carlos/platform, branch `billing-page-style`, the commit that adds this brief (named in your prompt).
Under review: the diff `origin/main...HEAD` (a restyle of the console billing page: internal/console/templates/billing.html, layout.html CSS, billingpage.go view model, billingpage_copy.go).
Authorities (merged on main): Plan 6b `docs/superpowers/plans/2026-10-25-plans-6b-checkout-flow.md` Task 8 and its ledger rulings in `docs/superpowers/notes/plans-6b-ledger.md` (notably the Task 8 currency ruling: every sold currency's prices render, CSS :has shows the checked one, radios required in the buy form, a refused currency query preselects nothing, no client JS). Paul approved the new strings unchanged on 2026-10-28.

You are an independent reviewer. Read the diff and check every claim against the code.

## Fixed: do not re-argue

- The visual direction (summary tile, plan cards, segmented currency control, pack rows). Report only defects.
- Copy text (approved by Paul).

## What to check

1. Behaviour unchanged: form field names (plan, currency, pack_<name>, start_over, renewal, csrf), the decision's action order, every notice state, member/operator/owner differences, the fixed-currency case.
2. The currency invariant: the buy form can never submit a currency whose prices are not on the page, and the visible prices are the checked currency's; a refused query selects nothing; still no client JS.
3. Accessibility: each radio and quantity input has a real label, focus is visible, the visually hidden radios are still keyboard operable and announced, contrast of the new colours.
4. The new view-model code (limits shown per plan and pack "adds"): correct values from the catalog, team plans, overflow or missing limits, no panic on an empty or unusual catalog, no provider calls added.
5. Narrow screens (390 px) and long values (big numbers, long plan names).

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

## Output

Findings ranked P1, P2, P3 with file:line evidence, failure scenario and fix. End with exactly one verdict: **READY**, **READY AFTER FIXES**, or **NOT READY**.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.
