# Astra findings: billing-page-style, round 1 of 3

gpt-6-astra via codex, high, at 468fac58. Unedited.

Review round 1 at `468fac587c3a0fa554cfb01b1d27317b4eba3502`. No P1 findings identified.

1. **P2 — Team summary uses current members instead of paid seats.**  
   [billingpage.go:381](/home/paulca/.cache/tmp/claude-1001/billing-page-style/internal/console/billingpage.go:381) passes `members` directly to `Effective`. Enforced limits instead use the stored seats when positive ([planlapse.go:103](/home/paulca/.cache/tmp/claude-1001/billing-page-style/internal/console/planlapse.go:103)). With the example catalog, a Community account retaining 20 paid seats after membership falls to 10 displays **50 apps and instances**, although its entitlement remains **100** until renewal.  
   **Fix:** Apply the existing `teamMembers` rule to the current-plan summary. Keep current membership for purchase previews.

2. **P2 — Quantity input boundaries have insufficient contrast.**  
   [layout.html:651](/home/paulca/.cache/tmp/claude-1001/billing-page-style/internal/console/templates/layout.html:651) replaces the native number-input border with `--rule` against `--bg`: approximately **1.22:1 in light mode** and **1.27:1 in dark mode**. An unfocused, empty input without visible spinner controls becomes difficult to locate. Hover and focus styling do not address its initial visibility.  
   **Fix:** Use a control-border colour with at least 3:1 contrast in both themes. This follows the input-boundary guidance in [https://www.w3.org/WAI/WCAG22/Understanding/non-text-contrast.html](https://www.w3.org/WAI/WCAG22/Understanding/non-text-contrast.html).

3. **P2 — Long plan names overflow the cards.**  
   [layout.html:622](/home/paulca/.cache/tmp/claude-1001/billing-page-style/internal/console/templates/layout.html:622) makes the name a flex item with its default minimum width and no word-breaking rule. A long, unbroken catalog name cannot shrink or wrap within the card; at 390 px it can extend beyond the viewport, and on desktop beyond its card.  
   **Fix:** Allow the name to shrink with `min-width: 0` and wrap with `overflow-wrap: anywhere`. Apply equivalent handling to the summary’s plan name.

Validation: `git diff --check` passed. Targeted billing-page tests could not start because the read-only sandbox prevented Go from creating its build directory. Layout findings are from static CSS inspection; browser rendering was not verified. No files were changed.

**READY AFTER FIXES**