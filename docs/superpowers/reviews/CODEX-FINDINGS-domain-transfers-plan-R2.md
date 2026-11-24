Reviewed round 2 at `d2c3c5fcefcd6d83d02e4db8ba7e79ef4a275f34`. No files changed, subagents spawned, or test suites run.

| Round 1 finding | Assessment |
|---|---|
| 1 · P1 capture uncertainty | **Partly** — read-back resolves lost capture replies, but a definite payment-failure state remains unhandled; carried below. |
| 2 · P1 refund completion | **Partly** — refund status is tracked, but failed-attempt recovery can loop; carried below. |
| 3 · P1 registrar resubmission | **Partly** — one purchase never resends, but premature termination permits a second purchase while the first remains unresolved; carried below. |
| 4 · P1 auth-code retention | **Resolved** — submission CAS consumes the code; pre-submit terminal paths clear it. |
| 5 · P1 completion replay | **Resolved** — Task 6 requires the existing-registration identity check and crash test. |
| 6 · P1 expiry-alert delivery | **Resolved** — Task 7 records delivery only after the error-returning alert succeeds. |
| 7 · P1 performance fixture | **Resolved** — Task 9 explicitly adds the parameterised target and fake dependencies. |
| 8 · P2 cross-kind resumption | **Resolved** — admission and resumption explicitly reject the other kind. |
| 9 · P2 DS testing seam | **Resolved** — resolver-address injection, type 43, response validation and TCP fallback are specified. |
| 10 · P2 unpaid auto-renew | **Resolved** — unpaid completion explicitly records `AutoRenew: false`. |
| 11 · P2 record-write census | **Resolved** — Task 12 names both inventories, review, targeted gates and gitleaks exclusion. |

1. **P1 — Task 6: `requires_payment_method` has no settlement path.** Carried from R1 #1.

   [Plan:212](/home/paulca/.cache/tmp/design-domain-transfers/docs/superpowers/plans/2026-11-21-domain-registration-transfers-in.md:212) handles `succeeded`, `requires_capture` and `canceled`, but only recognises capture refusal while the intent still requires capture. Stripe can return a failed payment to `requires_payment_method`; the existing buying engine explicitly handles that outcome at [domainbuy.go:707](/home/paulca/.cache/tmp/design-domain-transfers/internal/console/domainbuy.go:707). See [https://docs.stripe.com/payments/paymentintents/lifecycle](https://docs.stripe.com/payments/paymentintents/lifecycle).

   **Failure:** capture fails into `requires_payment_method`, then the registrar completes. `Payment` stays empty, so the transfer cannot reach `unpaid` or deliver its unpaid notice.

   **Fix:** specify an exhaustive PaymentIntent outcome table, including confirmed payment failure, and test that outcome followed by both registrar completion and failure across restart.

   **Fault family:** terminal payment states require confirmed payment outcomes.

2. **P1 — Tasks 3 and 6: refund recovery can repeatedly select the failed refund.** Carried from R1 #2.

   [Plan:216](/home/paulca/.cache/tmp/design-domain-transfers/docs/superpowers/plans/2026-11-21-domain-registration-transfers-in.md:216) clears `RefundID` and increments `RefundAttempt` after failure. The next pass first lists refunds to recover a lost creation response. Nothing distinguishes the failed previous attempt from an outstanding current attempt. Stripe’s list returns existing refunds, without the proposed filtering rule: [https://docs.stripe.com/api/refunds/list](https://docs.stripe.com/api/refunds/list).

   **Failure:** refund R0 fails; its ID is cleared; the next list finds R0 again. The worker reads its failure, clears it again and never sends the replacement refund.

   **Fix:** define refund selection explicitly: exclude failed/canceled attempts, correlate recovered refunds with the current attempt, and verify the full refunded amount and currency before settlement. Test failed R0 remaining in every list while R1 is created, including a lost R1 response and restart.

   **Fault family:** every failed charged transfer must reach a confirmed refund.

3. **P1 — Tasks 5–7: `failed/unconfirmed` releases obligations before the transfer is settled.** Carried from R1 #3.

   [Plan:211](/home/paulca/.cache/tmp/design-domain-transfers/docs/superpowers/plans/2026-11-21-domain-registration-transfers-in.md:211) cancels the hold and marks an unknown transfer failed, then watches for only 14 days. However, `failed` is excluded from the live-purchase predicate at [domainstore.go:101](/home/paulca/.cache/tmp/design-domain-transfers/internal/console/domainstore.go:101), which controls both domain uniqueness and deletion obligations. Account deletion uses that same predicate at [ownership.go:918](/home/paulca/.cache/tmp/design-domain-transfers/internal/console/ownership.go:918).

   **Failure:** an unresolved transfer becomes failed; an app-less account can now be deleted, or another transfer can start for the same domain. A later completion then belongs to a deleted account or competes with another purchase’s domain-only status reconciliation. Separately, a restart after `WatchUntil` permanently misses even a completion that occurred inside the watch period.

   This contradicts the approved requirement to keep an unknown transfer tracked at [spec:793](/home/paulca/.cache/tmp/design-domain-transfers/docs/superpowers/specs/2026-11-01-domain-registration-design.md:793).

   **Fix:** keep registrar uncertainty as a live obligation, independently of payment lapse. Preserve deletion exclusion and domain uniqueness until a definitive registrar outcome or an explicitly recorded operator resolution. Test deletion, another start, and restart beyond the proposed watch deadline.

   **Fault family:** an unknown external mutation must not be treated as settled.

4. **P1 — Tasks 5 and 6: an empty failure reason loses the registrar’s failure outcome.** New.

   `TransferStatus.Reason` explicitly permits `""` at [plan:86](/home/paulca/.cache/tmp/design-domain-transfers/docs/superpowers/plans/2026-11-21-domain-registration-transfers-in.md:86), but the durable failure marker is just `RegistrarFailed string` at [plan:170](/home/paulca/.cache/tmp/design-domain-transfers/docs/superpowers/plans/2026-11-21-domain-registration-transfers-in.md:170). Settlement subsequently depends on that marker being set.

   **Failure:** an accepted, captured transfer returns `TransferFailed` with no mapped reason. Persisting its empty reason leaves the same representation as “failure not observed”; the refund transition is never selected.

   **Fix:** store registrar outcome separately from its optional reason, using an enum or explicit failure flag. Test an empty-reason failure after capture, including restart before refund creation.

   **Fault family:** durable registrar outcomes must remain distinguishable from unknown outcomes.

5. **P2 — Task 6: the pre-expiry alert uses the console’s observation time.** New.

   [Plan:211](/home/paulca/.cache/tmp/design-domain-transfers/docs/superpowers/plans/2026-11-21-domain-registration-transfers-in.md:211) equates six days after `SetupStartedAt` with one day before authorisation expiry. Buying sets that field when the console observes authorisation, using `time.Now()`, at [domainbuy.go:639](/home/paulca/.cache/tmp/design-domain-transfers/internal/console/domainbuy.go:639).

   **Failure:** Checkout authorises during a console outage. After recovery, the six-day clock starts late, so the promised warning can arrive after the hold expires.

   **Fix:** persist the provider’s authorisation deadline and schedule against it; define a conservative fallback when unavailable. Test delayed observation. Stripe exposes the card deadline as `capture_before`: [https://docs.stripe.com/payments/place-a-hold-on-a-payment-method](https://docs.stripe.com/payments/place-a-hold-on-a-payment-method).

   **Fault family:** expiry warnings must precede the external deadline.

The payment, refund and unknown-mutation families recur across R1 and R2. [AGENTS.md:55](/home/paulca/.cache/tmp/design-domain-transfers/AGENTS.md:55) therefore requires choosing between refusing the affected cases, cutting the feature, or enforcing the invariant in one place with guard tests or simulation before another fix wave. I recommend one settlement decision function, tested across registrar/payment outcomes and crash boundaries.

NOT READY