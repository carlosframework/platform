Reviewed `b9d0b360a`, round 1. No files changed or test suites run.

1. **P1-1 — Tasks 4 and 7: invoice creation cannot recover after idempotency retention expires.**

   The proposed provider can retrieve an invoice only by ID ([plan:152](/home/paulca/amadan.net/carlos/platform-domain-renewals/docs/superpowers/plans/2026-11-28-domain-registration-3-renewals.md:152)), while unknown writes eventually depend on that read ([plan:264](/home/paulca/amadan.net/carlos/platform-domain-renewals/docs/superpowers/plans/2026-11-28-domain-registration-3-renewals.md:264)). If Stripe creates the invoice but its response is lost, a restart after key retention leaves no invoice ID to read. The renewal stays stuck; resending outside retention can create another invoice. Stripe permits keys to be pruned after 24 hours: [https://docs.stripe.com/api/idempotent_requests](https://docs.stripe.com/api/idempotent_requests).

   **Fix:** Add exhaustive invoice discovery by customer and renewal metadata, plus reconciliation of an ambiguously created invoice item before adding another. Persist each write’s identity and first-send time. Test crashes after invoice and item creation with restart beyond retention. Existing transfers explicitly discover lost Checkout creations ([domaintransfer.go:421](/home/paulca/amadan.net/carlos/platform-domain-renewals/internal/console/domaintransfer.go:421)). **Fault family:** durable recovery of external money operations.

2. **P1-2 — Tasks 6, 7 and 12: terminal automatic renewals are automatically recreated, including after expiry.**

   The scheduler creates a renewal whenever no live renewal or retained payment exists ([plan:365](/home/paulca/amadan.net/carlos/platform-domain-renewals/docs/superpowers/plans/2026-11-28-domain-registration-3-renewals.md:365)). The store deliberately permits another attempt after a full refund ([plan:224](/home/paulca/amadan.net/carlos/platform-domain-renewals/docs/superpowers/plans/2026-11-28-domain-registration-3-renewals.md:224)). Consequently, a registrar refusal followed by refund causes another automatic charge on the next hourly pass. Likewise, an invoice voided at expiry becomes eligible for recreation. The new invoice’s `cOpen → aPay` transition has no upper time bound ([plan:262](/home/paulca/amadan.net/carlos/platform-domain-renewals/docs/superpowers/plans/2026-11-28-domain-registration-3-renewals.md:262)).

   **Fix:** Persist completion of the automatic attempt for each registration and term. Require an explicit owner action to restart a terminal attempt. Enforce the automatic payment deadline on initial payments as well as declined retries, while still settling payments already received. Test scheduler and engine together through refund, expiry and restart. **Fault family:** bounded automatic charging.

3. **P1-3 — Tasks 4 and 7: an invoice paid using customer credit cannot be refunded through the proposed mechanism.**

   The plan treats invoice payment as a PaymentIntent charge and reuses `PrepareRefund` ([plan:48](/home/paulca/amadan.net/carlos/platform-domain-renewals/docs/superpowers/plans/2026-11-28-domain-registration-3-renewals.md:48)). That implementation requires a valid PaymentIntent and refunds only its remaining charge ([refund.go:17](/home/paulca/amadan.net/carlos/platform-domain-renewals/internal/billingstripe/refund.go:17)). Stripe automatically applies customer credit to finalized invoices: [https://docs.stripe.com/invoicing/customer/balance](https://docs.stripe.com/invoicing/customer/balance).

   A renewal funded partly by credit and partly by card therefore cannot return the full consideration through that refund. A fully credit-funded invoice can have no refundable card payment. Credit can also be consumed during finalization, before the plan’s guarded pay operation.

   **Fix:** Model invoice settlement sources and their reversal, including credit restoration. Place the auto-renew authorization boundary before the first operation that can consume funds. Add fully and partially credit-funded refusal and toggle-race tests. **Fault family:** payment authorization and full restitution.

4. **P1-4 — Task 3: widening `Lookup` does not implement the promised renewal during grace.**

   Task 3 specifies `/domains/{id}/renew` and suggests admitting another status through `registered()` ([plan:115](/home/paulca/amadan.net/carlos/platform-domain-renewals/docs/superpowers/plans/2026-11-28-domain-registration-3-renewals.md:115)). However, Openprovider requires a **restore** operation for domains in soft quarantine, even when only the normal renewal fee applies: [https://openprovider.help/books/api-integrations/page/managing-domain-renewals-in-whmcs-with-openprovider](https://openprovider.help/books/api-integrations/page/managing-domain-renewals-in-whmcs-with-openprovider). The existing lookup also discards deleted records before checking their status ([client.go:294](/home/paulca/amadan.net/carlos/platform-domain-renewals/internal/registrar/openprovider/client.go:294)).

   An owner following the promised renew-in-grace path can therefore receive `not_ours` or a renewal refusal instead of recovering the domain.

   **Fix:** Specify and verify the provider’s soft-quarantine read, restore operation, cost and completion evidence. Preserve the distinction between a recoverable domain and a completed renewal. Test the entire grace renewal, including a lost restore response. Refuse unsupported or extra-fee restoration before charging. **Fault family:** registrar lifecycle and settlement evidence.

5. **P1-5 — Tasks 12 and 16: flagship approval is a release instruction, not an enforced activation gate.**

   The scheduler is added to the running purchase loop ([plan:360](/home/paulca/amadan.net/carlos/platform-domain-renewals/docs/superpowers/plans/2026-11-28-domain-registration-3-renewals.md:360)); the approval appears only in the rollout steps ([plan:414](/home/paulca/amadan.net/carlos/platform-domain-renewals/docs/superpowers/plans/2026-11-28-domain-registration-3-renewals.md:414)). Existing readiness checks contain no renewal activation approval ([domainbuy.go:26](/home/paulca/amadan.net/carlos/platform-domain-renewals/internal/console/domainbuy.go:26)). Deploying the merged code through another release would start notifications and eventual charges for existing default-on registrations.

   The required pre-merge API preview is also unavailable: the current domain response exposes expiry but neither `auto_renew` nor projected scheduling ([apidomainbuy.go:380](/home/paulca/amadan.net/carlos/platform-domain-renewals/internal/console/apidomainbuy.go:380)); those additions arrive in slice B itself.

   **Fix:** Ship the read-only preview before activation and add a persisted or deployment-configured activation gate checked before automatic notices and renewal creation. Activate it under the stated GO, with tests proving deployment and restart alone cannot activate it. **Fault family:** production activation authorization.

6. **P1-6 — Tasks 6 and 7: the prescribed declarations collide with existing transfer declarations.**

   Task 6 requires the outcome types exactly as Task 7 declares them. Task 7 redeclares `refundOutcome` and proposes `rNotSent`, `rUnknown`, `aWait` and `aCreateRefund` ([plan:243](/home/paulca/amadan.net/carlos/platform-domain-renewals/docs/superpowers/plans/2026-11-28-domain-registration-3-renewals.md:243)). These already exist in package `console` ([domaintransfer_facts.go:18](/home/paulca/amadan.net/carlos/platform-domain-renewals/internal/console/domaintransfer_facts.go:18), [domaintransfer_facts.go:58](/home/paulca/amadan.net/carlos/platform-domain-renewals/internal/console/domaintransfer_facts.go:58), [domaintransfer_decide.go:30](/home/paulca/amadan.net/carlos/platform-domain-renewals/internal/console/domaintransfer_decide.go:30)). Implementing the declarations as directed will not compile.

   **Fix:** Give renewal-specific outcomes and actions distinct names. Explicitly reuse the existing refund type if its semantics are shared. **Fault family:** package declaration compatibility.

7. **P2-1 — Tasks 4, 7 and 8: “Change card” does not change the card used by an existing invoice.**

   The invoice pins `default_payment_method`, but `PreparePayInvoice` accepts no replacement payment method ([plan:48](/home/paulca/amadan.net/carlos/platform-domain-renewals/docs/superpowers/plans/2026-11-28-domain-registration-3-renewals.md:48), [plan:155](/home/paulca/amadan.net/carlos/platform-domain-renewals/docs/superpowers/plans/2026-11-28-domain-registration-3-renewals.md:155)). Existing Add a card merely creates a setup Checkout ([payment.go:224](/home/paulca/amadan.net/carlos/platform-domain-renewals/internal/billingstripe/payment.go:224)). After a decline, adding a working card therefore leaves scheduled retries using the original card.

   **Fix:** Define how a replacement card becomes selected for this renewal and pass it explicitly on a new payment attempt, preserving the stored request for an unresolved attempt. Test decline, card replacement and successful retry on the same invoice. **Fault family:** payment recovery through the advertised owner action.

8. **P2-2 — Task 7: terminal emails have no durable delivery path.**

   Terminal decisions promise owner emails and operator alerts ([plan:265](/home/paulca/amadan.net/carlos/platform-domain-renewals/docs/superpowers/plans/2026-11-28-domain-registration-3-renewals.md:265)), but the engine advances only live renewals and stores delivery markers without an owed-notice mechanism. A crash after terminal settlement but before delivery can permanently lose the notification. Sending first instead can make settlement depend on email availability.

   **Fix:** Persist owed notices with the terminal transition and process outstanding notices for terminal renewals. The existing transfer implementation explicitly separates these operations ([domaintransfer_notices.go:14](/home/paulca/amadan.net/carlos/platform-domain-renewals/internal/console/domaintransfer_notices.go:14)). Test terminal-write crashes and delivery failure. **Fault family:** durable notifications independent of settlement.

9. **P2-3 — Task 7: the simulation’s invariants contradict permitted behavior.**

   R2 prohibits two paid invoices for a term, although the store explicitly permits a fresh attempt after full refund. A refunded attempt followed by a successful manual retry violates that oracle. R9 also requires exactly-once alert delivery despite crashes after any step ([plan:266](/home/paulca/amadan.net/carlos/platform-domain-renewals/docs/superpowers/plans/2026-11-28-domain-registration-3-renewals.md:266)); delivery followed by a crash before recording it cannot provide that guarantee. Existing transfer notices explicitly acknowledge this duplicate-delivery window ([domaintransfer_notices.go:35](/home/paulca/amadan.net/carlos/platform-domain-renewals/internal/console/domaintransfer_notices.go:35)).

   **Fix:** Define R2 around retained payment, with every preceding paid attempt fully reversed. Define notification delivery as at-least-once unless the delivery service supplies durable deduplication. State the clock advancement and operator-resolution assumptions required for bounded progress. **Fault family:** simulation oracle validity.

**NOT READY — P1-1, P1-2, P1-3, P1-4, P1-5, P1-6.**