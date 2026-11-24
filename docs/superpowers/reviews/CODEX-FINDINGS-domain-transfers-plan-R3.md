- R2 P1 #1, payment failure — **Partly:** post-capture `requires_payment_method` is handled, but the new mapping also terminates a retryable Checkout payment; finding 3.
- R2 P1 #2, refund recovery — **Partly:** filtering by attempt fixes selection after a saved transition, but not a crash while starting the replacement attempt; finding 2.
- R2 P1 #3, unknown registrar outcome — **Resolved:** uncertainty remains live and preserves deletion exclusion and domain uniqueness.
- R2 P1 #4, empty failure reason — **Resolved:** registrar outcome is stored independently of its optional reason.
- R2 P2 #5, authorisation deadline — **Resolved:** the provider’s deadline replaces observation time, with a creation-time fallback.

1. **P1 — Task 6: a definite submit refusal is discarded.**

   **Evidence:** [plan:235](/home/paulca/.cache/tmp/design-domain-transfers/docs/superpowers/plans/2026-11-21-domain-registration-transfers-in.md:235) maps an absent post-submit transfer to `rUnknown`; [plan:238](/home/paulca/.cache/tmp/design-domain-transfers/docs/superpowers/plans/2026-11-21-domain-registration-transfers-in.md:238) explicitly makes subsequent reads, not send replies, authoritative. Yet [plan:92](/home/paulca/.cache/tmp/design-domain-transfers/docs/superpowers/plans/2026-11-21-domain-registration-transfers-in.md:92) defines `ErrRefused` as definite, with nothing pending.

   **Failure:** `RequestTransfer` definitively rejects the auth code without creating a transfer record. Every subsequent status read returns `TransferNone`. The engine never reaches `rFailed`, never promptly cancels the authorisation, and blocks another attempt until an operator intervenes. This contradicts the required refusal scenario at [plan:39](/home/paulca/.cache/tmp/design-domain-transfers/docs/superpowers/plans/2026-11-21-domain-registration-transfers-in.md:39).

   **Fix:** persist a documented definite submit refusal as an authoritative registrar fact and feed it into `decideTransfer`. Specify that later absence or read errors cannot erase that fact. Only an ambiguous or lost reply remains unknown. Test refusal followed by perpetual `TransferNone`, including restart.

   **Invariant / fault family:** definite external outcomes must survive reconciliation and drive settlement.

2. **P1 — Task 6: replacement refund recovery loses the current attempt across a crash.**

   **Evidence:** [plan:230](/home/paulca/.cache/tmp/design-domain-transfers/docs/superpowers/plans/2026-11-21-domain-registration-transfers-in.md:230) increments the attempt after failure, but [plan:237](/home/paulca/.cache/tmp/design-domain-transfers/docs/superpowers/plans/2026-11-21-domain-registration-transfers-in.md:237) sends before recording the result. [Plan:235](/home/paulca/.cache/tmp/design-domain-transfers/docs/superpowers/plans/2026-11-21-domain-registration-transfers-in.md:235) lists refunds only when `RefundID` is empty. The existing billing contract explicitly requires prepared writes to be persisted before sending: [billing.go:238](/home/paulca/.cache/tmp/design-domain-transfers/internal/billing/billing.go:238).

   **Failure:** stored refund R0 has failed. The engine sends replacement R1, which succeeds, then crashes before saving its attempt and ID. After restart, the stored ID still selects R0. If Stripe has pruned R1’s idempotency key, resending cannot recover its response; another full refund is refused because the payment is already refunded. R1 is never discovered, and the purchase never terminates. Stripe permits key pruning after 24 hours: [https://docs.stripe.com/api/idempotent_requests](https://docs.stripe.com/api/idempotent_requests).

   **Fix:** atomically persist the next attempt, clear the previous active refund ID, and save the prepared request **before** sending. Recovery must list and reconcile that persisted attempt before resending. Test R0 remaining visible, a lost R1 response, and restart beyond key retention.

   **Invariant / fault family:** I6 and refund settlement require a durable identity for every attempted external mutation.

3. **P1 — Task 6: an ordinary Checkout decline prematurely ends the transfer.**

   **Evidence:** [plan:235](/home/paulca/.cache/tmp/design-domain-transfers/docs/superpowers/plans/2026-11-21-domain-registration-transfers-in.md:235) unconditionally maps `requires_payment_method` to `pFailed`; [plan:226](/home/paulca/.cache/tmp/design-domain-transfers/docs/superpowers/plans/2026-11-21-domain-registration-transfers-in.md:226) makes `rNotSent + pFailed` terminal. The facts contain neither Checkout status nor payment phase. Existing buying instead waits for authorisation or Checkout expiry: [domainbuy.go:630](/home/paulca/.cache/tmp/design-domain-transfers/internal/console/domainbuy.go:630).

   **Failure:** a customer’s first card attempt is declined while Checkout remains open. The next pass marks the transfer failed and clears its auth code. The customer then successfully retries payment in the same Checkout, but terminal purchases are excluded from advancement at [domainbuy.go:602](/home/paulca/.cache/tmp/design-domain-transfers/internal/console/domainbuy.go:602). Their transfer never starts. Stripe explicitly permits payment retries from `requires_payment_method`: [https://docs.stripe.com/payments/paymentintents/lifecycle](https://docs.stripe.com/payments/paymentintents/lifecycle).

   **Fix:** represent the Checkout/payment phase in the facts. A retryable pre-authorisation state must remain awaiting payment; distinguish it from a confirmed failure after capture was attempted. Define Checkout expiry and setup-failure transitions explicitly. Test a decline, an intervening worker pass and restart, then successful authorisation.

   **Invariant / fault family:** payment outcomes must be interpreted in their lifecycle phase before releasing a live purchase.

4. **P2 — Tasks 3 and 6: the declared interfaces omit data their consumers require.**

   **Evidence:** `transferFacts` at [plan:214](/home/paulca/.cache/tmp/design-domain-transfers/docs/superpowers/plans/2026-11-21-domain-registration-transfers-in.md:214) lacks the persisted alert history declared at [plan:173](/home/paulca/.cache/tmp/design-domain-transfers/docs/superpowers/plans/2026-11-21-domain-registration-transfers-in.md:173). `RefundInfo` at [plan:114](/home/paulca/.cache/tmp/design-domain-transfers/docs/superpowers/plans/2026-11-21-domain-registration-transfers-in.md:114) gains attempt metadata, but no purchase metadata.

   **Failure:** the pure function cannot distinguish an already-delivered alert from one due now, despite the once/weekly rules. The refund consumer cannot perform the required purchase-and-attempt filter using the declared return type.

   **Fix:** pass alert history or explicit due-alert facts into `decideTransfer`; expose and parse purchase identity in `RefundInfo`. Test repeat passes and restart after successful alert delivery.

   **Invariant / fault family:** the declared interfaces must carry every fact required by their consumers.

5. **P2 — Task 6: the simulation contract contradicts the table and does not check progress.**

   **Evidence:** I1 at [plan:232](/home/paulca/.cache/tmp/design-domain-transfers/docs/superpowers/plans/2026-11-21-domain-registration-transfers-in.md:232) forbids terminal states with `rNotSent`, while [plan:226](/home/paulca/.cache/tmp/design-domain-transfers/docs/superpowers/plans/2026-11-21-domain-registration-transfers-in.md:226) explicitly requires one. I1–I8 otherwise constrain safety, not eventual settlement.

   **Failure:** a legitimate pre-submit cancellation violates I1. Conversely, the stuck refund in finding 2 can remain live indefinitely without violating any of the listed invariants.

   **Fix:** permit proven pre-submit termination in I1. Add progress assertions: after providers give stable definitive outcomes and injected failures stop, the engine must settle within bounded passes; unresolved obligations must produce their required alerts. Generate valid provider transitions, with lost and stale observations separately.

   **Invariant / fault family:** simulation assertions must check both safe transitions and eventual progress.

6. **P2 — Task 6: the operator-resolution gate names different authority policies.**

   **Evidence:** [plan:239](/home/paulca/.cache/tmp/design-domain-transfers/docs/superpowers/plans/2026-11-21-domain-registration-transfers-in.md:239) says both “system-operator doors” and “the gate the billing operator pages use.” Billing pages use `operatorOnly` and database `IsOperator`: [opbilling.go:456](/home/paulca/.cache/tmp/design-domain-transfers/internal/console/opbilling.go:456), [server.go:3978](/home/paulca/.cache/tmp/design-domain-transfers/internal/console/server.go:3978). `apiSystemOperator` checks the store-operator list: [apisystem.go:49](/home/paulca/.cache/tmp/design-domain-transfers/internal/console/apisystem.go:49). `apiSystemRoller` admits ops-account owners or configured system operators: [apisystemupdate.go:144](/home/paulca/.cache/tmp/design-domain-transfers/internal/console/apisystemupdate.go:144).

   **Failure:** builders can reasonably choose different principals to grant authority over transfer settlement.

   **Fix:** name the exact authorisation predicate and API authentication mechanism; test each relevant operator category, an ordinary account owner and a service principal.

   **Invariant / fault family:** settlement authority must have one explicit, testable boundary.

No P3 findings.

Openprovider documents `/v1` endpoints and the transfer operation; its documented `REQ`, `ACT` and `FAI` states support the proposed neutral mapping. The API version is not a blocker. [https://developer.openprovider.com/rest-api-documentation.html](https://developer.openprovider.com/rest-api-documentation.html), [https://docs.openprovider.com/](https://docs.openprovider.com/)

The three P1s share an incomplete contract for retaining and interpreting facts around `decideTransfer`. Upfront eligibility refusals cannot eliminate crashes or retryable payment outcomes. Cutting transfers would remove these paths; narrowing the TLD list would not. The approved single-function approach can accommodate the fixes above.

Reviewed commit `2d1b31d01e17bc04feb2ab6092aedc8ce7c80d03`, round 3 of 3. No files changed, subagents spawned, or test suites run.

NOT READY