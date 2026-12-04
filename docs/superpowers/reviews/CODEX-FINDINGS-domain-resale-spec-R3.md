- R2 P1-1, cross-app claim takeover: **resolved** by §6.6’s refusal before mutation and exclusion of service callers from takeover.
- R2 P1-2, insufficient authorization lifetime: **partly resolved**; the margins work with a real deadline, but the fallback remains unsafe.
- R2 P2-3, member access to listings: **resolved** by §4.2’s separate person and service admission rules.
- R2 P2-4, contact data in registrar errors: **resolved** by §6.2’s required scrubbing and diagnostic witness.

Reviewed `a5cb7fa001cc0df22fa737078de10543ba62f5fd`. No files changed or tests run.

1. **P1 — The six-day fallback can admit registration after the safe authorization window (§6.3; carried from R2 P1-2).**

   **Evidence:** [Spec:496](/home/paulca/amadan.net/carlos/platform-design-domain-resale/docs/superpowers/specs/2026-11-28-domain-resale-design.md:496) substitutes intent creation plus six days when `CaptureBefore` is absent. [Spec:510](/home/paulca/amadan.net/carlos/platform-design-domain-resale/docs/superpowers/specs/2026-11-28-domain-resale-design.md:510) then admits registration with 30 hours remaining against that substituted deadline. Missing deadlines are an accepted adapter result: [payment.go:96](/home/paulca/amadan.net/carlos/platform-design-domain-resale/internal/billingstripe/payment.go:96), explicitly tested with `null_capture_before` in [payment_test.go:538](/home/paulca/amadan.net/carlos/platform-design-domain-resale/internal/billingstripe/payment_test.go:538).

   Stripe documents a **4-day-18-hour** authorization window for Visa merchant-initiated transactions, shorter than this fallback. [https://docs.stripe.com/payments/place-a-hold-on-a-payment-method](https://docs.stripe.com/payments/place-a-hold-on-a-payment-method)

   **Failure scenario:** An immediately authorized Visa payment is recovered 110 hours after creation without `CaptureBefore`. The substituted deadline is hour 144, so the apparent 34 hours remaining passes admission. The actual hold expires at hour 114—only four hours away. Registration can succeed with an ambiguous response and be reconciled after that expiry, leaving Carloku with the registration cost and an uncapturable payment. The proposed 24-hour reconciliation allowance permits this sequence.

   **Concrete fix:** Remove the six-day fallback for direct purchases. Without a verified capture deadline, refuse before zone creation or registration, cancel the authorization through the existing reconciliation path, and report a stable reason. Add a missing-deadline witness asserting no zone or registration call.

   **Fault family:** registration must complete within its payment authorization. This is the same invariant as R2 P1-2, now failing in two consecutive rounds. Refusing the unknown-deadline case removes the remaining P1 without cutting resale; cutting off-session registration would also remove it, but would remove the requested feature. The three-round budget is exhausted.

**NOT READY — P1-1: unsafe authorization-deadline fallback.**