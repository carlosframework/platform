Reviewed `42a78509d`. No files changed, test suites run, or live transactions made.

Round-one findings:

- **P1-1: Resolved.** Durable request storage and exhaustive PaymentIntent discovery cover lost creation.
- **P1-2: Partly resolved.** Terminal automatic attempts cannot be recreated; prepared attempts still lack a send-time deadline check. Carried as P1-1 below.
- **P1-3: Resolved.** Direct PaymentIntents remove invoice-credit settlement.
- **P1-4: Resolved.** Restore is explicitly excluded before charging.
- **P1-5: Resolved.** The persisted activation gate and earlier preview address accidental activation.
- **P1-6: Resolved.** Renewal declarations have distinct names.
- **P2-1: Partly resolved.** A new confirmation can name another card, but Add a card does not necessarily select it. Carried as P2-1 below.
- **P2-2: Resolved.** Terminal transitions durably owe notices.
- **P2-3: Partly resolved.** Retained-payment and notification invariants are corrected; the progress bound remains invalid. Carried as P2-2 below.

1. **P1-1 — Task 7: a prepared attempt can first charge after its payment deadline.**

   The exhaustive decision table guards preparation with `Now < PayUntil`, but directs `renewPayPrepared → renewSendAttempt` without that condition ([plan:298](/home/paulca/amadan.net/carlos/platform-domain-renewals/docs/superpowers/plans/2026-11-28-domain-registration-3-renewals.md:298)). The send move checks auto-renew and activation only.

   **Failure:** Prepare a manual charge shortly before its 24-hour deadline, crash before sending, and restart after the deadline while the registrar still allows renewal. The specified transition sends and charges. This contradicts the payment windows at [plan:49](/home/paulca/amadan.net/carlos/platform-domain-renewals/docs/superpowers/plans/2026-11-28-domain-registration-3-renewals.md:49). `recoveryEligible` does not supply this automatically: its request-specific deadline is optional ([billingops.go:416](/home/paulca/amadan.net/carlos/platform-domain-renewals/internal/console/billingops.go:416)).

   **Fix:** Guard first sends as well as preparation and resends. Expired unsent attempts must terminate without sending; potentially executed attempts must reconcile. Test restart across `PayUntil` for both create and confirm.

   **Fault family:** bounded automatic charging, repeated from R1. Stopping rule 2 now applies: choose a fail-closed restart gate, cut deferred automatic sends, or enforce the deadline in one function with a guard test; I recommend the last option.

2. **P1-2 — Tasks 4, 7 and 8: Add a card cannot complete payment-specific authentication.**

   Decision 5 directs an owner to add the card again and retry off-session ([plan:71](/home/paulca/amadan.net/carlos/platform-domain-renewals/docs/superpowers/plans/2026-11-28-domain-registration-3-renewals.md:71)). The existing action creates a setup Checkout, not authentication of the renewal’s PaymentIntent ([payment.go:224](/home/paulca/amadan.net/carlos/platform-domain-renewals/internal/billingstripe/payment.go:224)).

   **Failure:** The bank requires authentication for this payment despite successful card setup. Every prescribed retry remains off-session and fails again. Stripe explicitly documents this case, including test card `4000002760003184`, and directs integrations to authenticate the declined PaymentIntent: [https://docs.stripe.com/payments/save-and-reuse-cards-only?payment-ui=direct-api&platform=web](https://docs.stripe.com/payments/save-and-reuse-cards-only?payment-ui=direct-api&platform=web).

   **Fix:** Add an owner-only console flow that completes authentication on the existing PaymentIntent, preserving deadline, cancellation and settlement rules. Test setup success followed by authentication-required payment, browser authentication, and exactly one charge.

   **Fault family:** payment recovery through the owner’s action.

3. **P2-1 — Tasks 4 and 8: Change card still does not reliably change the renewal’s card.**

   The selector prefers an explicit customer default ([plan:69](/home/paulca/amadan.net/carlos/platform-domain-renewals/docs/superpowers/plans/2026-11-28-domain-registration-3-renewals.md:69)); Add a card only starts setup and never changes that default ([billingcard.go:59](/home/paulca/amadan.net/carlos/platform-domain-renewals/internal/console/billingcard.go:59)).

   **Failure:** Default card A declines; the owner adds working card B; Try again selects A again. Separately, Add a card is refused when buying is disabled or the account lacks custom-domain entitlement ([billingcard.go:22](/home/paulca/amadan.net/carlos/platform-domain-renewals/internal/console/billingcard.go:22)), although manual renewal deliberately uses the broader `domainPurchaseReady` gate.

   **Fix:** Make successful Change card update the selected default, invalidate the card cache, and permit card recovery for eligible existing registrations independently of new-purchase eligibility. Test both an explicit old default and disabled purchasing.

   **Fault family:** payment recovery through the advertised owner action. This carries R1 P2-1.

4. **P2-2 — Task 7: R10’s twenty-pass termination bound does not follow from its assumptions.**

   R10 requires termination within twenty passes of the last injected failure, assuming only that time advances and an unknown registrar result receives operator resolution after seven days ([plan:313](/home/paulca/amadan.net/carlos/platform-domain-renewals/docs/superpowers/plans/2026-11-28-domain-registration-3-renewals.md:313)).

   **Failure:** Twenty passes advance time by twenty minutes while the next payment is three days away, or operator resolution is seven days away. Remaining live is correct, but the oracle fails.

   **Fix:** Specify that the simulation advances to the next scheduled event, and measure the bounded settlement steps after required deadlines and operator intervention. Keep elapsed-time assertions separate.

   **Fault family:** simulation oracle validity. This carries R1 P2-3.

5. **P2-3 — Tasks 4, 7 and 8: missing-card and invalid-tax-location outcomes have no decision path.**

   `CardOnFile` can return no card and `TaxQuote` can return `ErrTaxLocation` ([plan:181](/home/paulca/amadan.net/carlos/platform-domain-renewals/docs/superpowers/plans/2026-11-28-domain-registration-3-renewals.md:181)), but neither appears in the closed facts and transition table ([plan:279](/home/paulca/amadan.net/carlos/platform-domain-renewals/docs/superpowers/plans/2026-11-28-domain-registration-3-renewals.md:279)). Try again accepts only declined renewals.

   **Failure:** An automatic renewal reaches charging with no saved card. Preparation cannot produce the required request, but the plan defines neither the owed warning nor an owner-triggered recovery from that state.

   **Fix:** Define both blocked-input outcomes, their durable notices, recovery actions and deadline transitions. A renewal without a PaymentIntent must never attempt cancellation of one. Add missing-card and invalid-location lifecycle tests.

   **Fault family:** complete payment-state transitions.

6. **P2-4 — Tasks 4 and 7: retry tax calculations cannot reach the existing PaymentIntent.**

   The budget promises a tax calculation per attempt ([plan:86](/home/paulca/amadan.net/carlos/platform-domain-renewals/docs/superpowers/plans/2026-11-28-domain-registration-3-renewals.md:86)), but `PrepareConfirmCharge` accepts only intent, card and key ([plan:183](/home/paulca/amadan.net/carlos/platform-domain-renewals/docs/superpowers/plans/2026-11-28-domain-registration-3-renewals.md:183)).

   **Failure:** The customer changes their taxable address between declined attempts. The fresh calculation differs, but confirmation still uses the original amount and calculation. Stripe does not update either automatically: [https://docs.stripe.com/tax/payment-intent/simplified](https://docs.stripe.com/tax/payment-intent/simplified).

   **Fix:** Specify a durable update of both amount and calculation before the next confirmation, with recovery after a lost update response. Test changed tax between attempts.

   **Fault family:** charge amount and tax-calculation consistency.

7. **P2-5 — Tasks 6 and 7: a charge recorded before PaymentIntent adoption stays misclassified.**

   The plan adds matching by `domain_renewals.payment_intent` ([plan:260](/home/paulca/amadan.net/carlos/platform-domain-renewals/docs/superpowers/plans/2026-11-28-domain-registration-3-renewals.md:260)), but creation confirms immediately, before that ID is stored.

   **Failure:** Creation succeeds and its response is lost. The webhook records the charge against its customer before recovery adopts the intent. Matching therefore misses the domain and inferred tax. Subsequent recording skips existing movements ([billingpayments_store.go:176](/home/paulca/amadan.net/carlos/platform-domain-renewals/internal/console/billingpayments_store.go:176)); rematching processes only `account_id = 0`, excluding this already-associated payment ([billingpayments_store.go:220](/home/paulca/amadan.net/carlos/platform-domain-renewals/internal/console/billingpayments_store.go:220)).

   **Fix:** Reconcile payment classification and tax when the renewal adopts its PaymentIntent, including already-account-associated movements and their refunds. Test webhook delivery before adoption.

   **Fault family:** durable payment attribution and accounting.

8. **P2-6 — Task 4: declined creation loses the PaymentIntent needed for immediate retry.**

   The plan promises `ErrPaymentFailed` with an existing retryable intent ([plan:189](/home/paulca/amadan.net/carlos/platform-domain-renewals/docs/superpowers/plans/2026-11-28-domain-registration-3-renewals.md:189)). However, the existing error envelope discards `error.payment_intent` ([client.go:213](/home/paulca/amadan.net/carlos/platform-domain-renewals/internal/billingstripe/client.go:213)), and `Send` returns before decoding a result on errors ([prepared.go:202](/home/paulca/amadan.net/carlos/platform-domain-renewals/internal/billingstripe/prepared.go:202)).

   **Failure:** Create-and-confirm returns HTTP 402. The engine knows payment failed but has no intent ID to read, retry or cancel. Discovery is prescribed only for lost creation past the resend window.

   **Fix:** Extend the sanitized error/result contract to preserve and validate the declined intent’s identity, or explicitly discover it immediately. Add an adapter-to-engine test using an actual 402-shaped response.

   **Fault family:** provider outcome and identity preservation.

**NOT READY — P1-1, P1-2.**