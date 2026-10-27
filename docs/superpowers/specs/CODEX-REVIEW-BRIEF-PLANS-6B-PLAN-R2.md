# Plan review brief, round 2: Plans 6b

Round 1 reviewed b6005e86; its findings are in
docs/superpowers/specs/CODEX-FINDINGS-PLANS-6B-PLAN.md (copied from the
round-1 output). Paul has since accepted all sixteen "Calls for Paul" as
recommended (69b01f37); they are rulings, not to reopen. Call 7 is now
the ruling for disk: not multiplied or pooled, teams keep 10 GB per
running thing.

Context, scope and read-only rules are as in
CODEX-REVIEW-BRIEF-PLANS-6B-PLAN.md. The revision is
`git diff 69b01f37..HEAD`; the plan ends with a "Revision 2 fixes" table.

Report:
1. A disposition table for round 1's thirteen findings and the listed
   gaps: fixed, partly fixed or not fixed, with plan line evidence.
2. Only NEW findings the revision introduces, graded Critical /
   Important / Minor with a concrete failure scenario. Look hard at the
   new member lock and its order (member -> billing -> lapse -> store),
   billingHold and the *Locked split of 6a's syncSubscription, the
   billing_operations table (one outstanding operation, settlement on
   expiry and reordered webhooks, crash recovery), invite consent and
   the token-bound seat charge, the retirement gate, intent resumption
   within 23 hours, and the request budget.
3. A verdict: accept, accept with fixes, or changes required.

Do not review the wording.
