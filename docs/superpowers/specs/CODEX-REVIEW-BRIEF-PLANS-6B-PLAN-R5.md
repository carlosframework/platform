# Plan review brief, round 5: Plans 6b

Round 4 reviewed 98fc42c8; its findings are
docs/superpowers/specs/CODEX-FINDINGS-PLANS-6B-PLAN-R4.md. Revision 5 is
`git diff 98fc42c8..HEAD`. All binding text from revisions 2 and 3 is
now inlined: review the plan as one file. Rulings, context and
read-only rules as in rounds 1-4.

The late-restore-after-renewal case (inherited finding 2) is now an
accepted residual risk R1 with detection (restore_after_renewal problem
from the renewal invoice, no provider write) and a 5-minute clock-skew
guard against the provider's Date header. Judge whether R1's detection
is sound and complete, not whether the risk should exist. Same for R2
(an unconfirmed Checkout create abandoned; its URL was never shown).

Report:
1. A disposition table for round 4's five findings, R1 and R2.
2. Only NEW findings, graded Critical / Important / Minor with a concrete
   failure scenario. Check: the fixed deletion-gate order; admission
   never reducing; opOutstanding used everywhere including the index;
   prepared requests resent verbatim (coupon moved to console config);
   the read-before-resend exception for customer create.
3. Paul must decide whether the restricted key gains Invoices read for
   R1's detection: say if a cheaper signal exists (for example the
   subscription's latest_invoice lines already readable, or webhook
   payloads) that avoids widening the key.
4. A verdict: accept, accept with fixes, or changes required.

Do not review the wording.
