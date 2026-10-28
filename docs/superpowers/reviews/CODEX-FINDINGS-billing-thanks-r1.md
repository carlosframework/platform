# Astra findings: billing-thanks, round 1 of 3

gpt-6-astra via codex, high, at 0cfdf542. Unedited.

Round 1 at `0cfdf542576c4d4431d2e9e37b03a09f80c98afc`. No P1 findings.

1. **P2 — Long account names overflow the thank-you panel at 390 px.**  
   [layout.html:697](/home/paulca/.cache/tmp/claude-1001/billing-thanks/internal/console/templates/layout.html:697) applies `text-wrap: pretty` without allowing breaks inside words. The panel includes the account name, which accepts 63 consecutive letters. Such a name extends beyond the panel and viewport in either theme.  
   **Fix:** Add `overflow-wrap: anywhere` to the welcome paragraph. Verify with a 63-character unbroken account name at 390 px.  
   **Fault family:** Responsive containment of user-provided text.

Validation: `git diff --check` passed. Targeted billing-page and Checkout-return tests could not start because the read-only sandbox prevented Go from creating its build directory. Theme, width and reduced-motion checks were static; browser rendering was not verified. No files changed.

**READY AFTER FIXES**