- **R2 P1-1: Resolved.** The send-time guard covers first sends, resends and authentication confirms.
- **R2 P1-2: Resolved.** Authentication now operates on the renewal’s existing PaymentIntent.
- **R2 P2-1: Partly resolved.** The selected card is persisted, but the provider interface cannot receive that selection. Carried below.
- **R2 P2-2: Resolved.** Waiting advances simulated time; the pass bound counts settling actions.
- **R2 P2-3: Resolved.** Missing-card and tax-location blocks have notices, recovery and termination paths.
- **R2 P2-4: Resolved.** Tax updates are durable and read back before confirmation.
- **R2 P2-5: Resolved.** Adoption reclassifies previously recorded payments and refunds transactionally.
- **R2 P2-6: Resolved for declined creation.** The 402 response preserves the PaymentIntent, with discovery when unavailable.

Reviewed `1c55137a4`. No files changed, tests run or live transactions made. No P1 findings.

1. **P2 — Tasks 4, 6 and 8: the saved renewal card cannot reach the specified selector.**

   Decision 3 prefers the card stored in console.db, but [`CardOnFile(ctx, customer)` accepts only the customer]( /home/paulca/amadan.net/carlos/platform-domain-renewals/docs/superpowers/plans/2026-11-28-domain-registration-3-renewals.md:205). The [Stripe provider has no console store]( /home/paulca/amadan.net/carlos/platform-domain-renewals/internal/billingstripe/adapter.go:49), and the proposed interface supplies no method for reading a particular saved card and checking its attachment.

   **Failure:** Change card records B locally, while Stripe still has default A. Calling the specified provider selector still returns A; clearing its cache does not communicate B.

   **Fix:** Pass the preferred payment-method ID into `CardOnFile`, or add a provider read for that ID and perform selection in the console. Verify attachment before using it; test detached-card fallback.

   **Fault family:** payment recovery through the owner’s action; carries R2 P2-1.

2. **P2 — Task 7: preflight holds bypass unpaid deadline termination.**

   The [decision table]( /home/paulca/amadan.net/carlos/platform-domain-renewals/docs/superpowers/plans/2026-11-28-domain-registration-3-renewals.md:317) makes `renewPreShort` and `renewPreNoPrice` wait without a deadline transition. The unpaid deadline branches sit under `renewPreOurs`. This also conflicts with [R10b’s termination bound]( /home/paulca/amadan.net/carlos/platform-domain-renewals/docs/superpowers/plans/2026-11-28-domain-registration-3-renewals.md:333).

   **Failure:** An automatic renewal remains balance-blocked through `PayUntil`, two days before `RenewBy`. It remains live instead of ending unpaid and releasing the domain for a manual attempt. Even if a later preflight terminates it at `RenewBy`, that exceeds R10b’s one-day allowance.

   **Fix:** Give unpaid deadline termination precedence over preflight holds. Reconcile potentially sent payments first; cancel a known unpaid intent; otherwise finish without cancellation. Test both held states across the deadline and restart.

   **Fault family:** complete payment-state transitions.

3. **P2 — Task 8: Authenticate assumes every successful response contains a redirect.**

   The [operation returns only a bank URL]( /home/paulca/amadan.net/carlos/platform-domain-renewals/docs/superpowers/plans/2026-11-28-domain-registration-3-renewals.md:365), and the [handler always redirects to `next_action.redirect_to_url.url`]( /home/paulca/amadan.net/carlos/platform-domain-renewals/docs/superpowers/plans/2026-11-28-domain-registration-3-renewals.md:373). Confirmation can instead succeed immediately or return another payment state; Stripe documents these alternatives. [https://docs.stripe.com/payments/3d-secure/authentication-flow](https://docs.stripe.com/payments/3d-secure/authentication-flow)

   **Failure:** Authentication completes without an interactive challenge, or completes before recovery reads the intent. There is no next-action URL, so the prescribed handler cannot return the owner to the renewal’s status correctly.

   **Fix:** Return a structured outcome. Redirect externally only for a validated redirect action; otherwise return to the renewal card and let settlement proceed. Test immediate success, processing, decline and recovery after authentication already completed.

   **Fault family:** complete authentication-result handling.

4. **P2 — Tasks 4 and 7: confirmation errors cannot satisfy the new attempt-metadata check.**

   The [confirm and authenticate signatures]( /home/paulca/amadan.net/carlos/platform-domain-renewals/docs/superpowers/plans/2026-11-28-domain-registration-3-renewals.md:199) carry neither renewal reference nor attempt number. Nevertheless, [402 handling requires metadata matching the current request’s renewal and attempt]( /home/paulca/amadan.net/carlos/platform-domain-renewals/docs/superpowers/plans/2026-11-28-domain-registration-3-renewals.md:208). Only creation explicitly sets those metadata fields.

   **Failure:** Attempt 1 creates an intent and declines. Attempt 2 confirms the same intent and declines again; its metadata still names attempt 1. The prescribed validation discards the legitimate response, while discovery matching attempt 2 cannot find it.

   **Fix:** Separate creation identity from confirmation-attempt identity. For confirmations, validate the returned ID against the already adopted intent and reconcile by that ID; retain creation metadata for lost-create discovery. Add consecutive-decline and lost-confirm-response tests.

   **Fault family:** provider outcome and identity preservation.

Apply these P2 fixes without reopening the review.

**READY AFTER FIXES**