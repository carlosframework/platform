Reviewed round 1 at `b77e1ec730a6656943ea7c7d4d2e3da1e6a83ec7`. No files changed; no test suites run.

1. **P1 — Task 6: capture uncertainty can become a terminal purchase.**  
   [Plan:186](/home/paulca/.cache/tmp/design-domain-transfers/docs/superpowers/plans/2026-11-21-domain-registration-transfers-in.md:186) says to retry an indeterminate capture, then process registrar completion. Before authorisation lapse, neither `Captured` nor `CaptureFailed` need be true, yet completion selects `done`. A capture request that never reached Stripe can therefore leave a completed transfer marked paid, stop retries, and let the hold expire without an unpaid alert.

   A second failure occurs when capture succeeded but its response was lost: after Stripe prunes the idempotency key, another capture can return a definite refusal even though payment succeeded. The existing buying engine resolves this through `PaymentCheckout` before deciding ([domainbuy.go:696](/home/paulca/.cache/tmp/design-domain-transfers/internal/console/domainbuy.go:696)). Stripe documents key pruning after 24 hours: [https://docs.stripe.com/api/idempotent_requests](https://docs.stripe.com/api/idempotent_requests).

   **Fix:** reconcile the PaymentIntent before classifying capture failure or selecting a terminal state. Persist registrar completion separately while payment remains unknown. Test lost responses both before execution and after execution, including restart beyond key retention. **Fault family:** terminal payment states require confirmed payment outcomes.

2. **P1 — Tasks 3 and 6: refund creation is not refund completion.**  
   [Plan:107](/home/paulca/.cache/tmp/design-domain-transfers/docs/superpowers/plans/2026-11-21-domain-registration-transfers-in.md:107) adds only `PrepareRefund`; [plan:187](/home/paulca/.cache/tmp/design-domain-transfers/docs/superpowers/plans/2026-11-21-domain-registration-transfers-in.md:187) makes a successful send terminal and marks the purchase refunded. Stripe refunds can instead be `pending`, `requires_action`, `failed`, or `canceled`: [https://docs.stripe.com/api/refunds/object](https://docs.stripe.com/api/refunds/object).

   If the adapter treats an accepted pending refund as success, tracking stops before the customer receives their money. If it treats pending as indeterminate, resending the same key can replay the original pending response indefinitely. There is no refund identity/status in the current result interface ([billing.go:253](/home/paulca/.cache/tmp/design-domain-transfers/internal/billing/billing.go:253)).

   **Fix:** specify a neutral refund result and read/reconciliation operation, persist the refund ID, and remain refunding until success is confirmed. Define recovery after failed refunds and lost responses beyond key retention. Test pending→success, pending→failure, and restart. **Fault family:** every failed charged transfer must reach a confirmed refund.

3. **P1 — Tasks 2 and 6: safe registrar resubmission rests on an unestablished idempotency guarantee.**  
   [Plan:185](/home/paulca/.cache/tmp/design-domain-transfers/docs/superpowers/plans/2026-11-21-domain-registration-transfers-in.md:185) resends after `TransferNone`, asserting that the adapter is idempotent by `Key`. Task 2 specifies no provider field, header, or durable mechanism establishing that guarantee. The existing adapter explicitly ignores registration keys because Openprovider provides no registration idempotency key ([client.go:256](/home/paulca/.cache/tmp/design-domain-transfers/internal/registrar/openprovider/client.go:256)).

   After a lost first response, a retry’s refusal does not prove that the first request failed. Nevertheless, Task 6’s refusal path cancels payment and stops tracking. The existing registration engine explicitly protects this case ([domainbuy.go:957](/home/paulca/.cache/tmp/design-domain-transfers/internal/console/domainbuy.go:957)).

   **Fix:** establish the transfer-specific provider guarantee before relying on it; otherwise specify reconciliation that never treats a retry refusal as proof against an earlier unknown attempt. Test delayed visibility and retry refusal across restart. Openprovider’s current portal lists transfers under `/v1`, but I could not verify transfer-key idempotency from its published reference: [https://developer.openprovider.com/](https://developer.openprovider.com/). **Fault family:** an unknown external mutation must not be settled from a later request’s outcome.

4. **P1 — Tasks 5 and 6: the auth-code retention rule contradicts the approved spec.**  
   [Plan:147](/home/paulca/.cache/tmp/design-domain-transfers/docs/superpowers/plans/2026-11-21-domain-registration-transfers-in.md:147) clears the code in the successor of `transfer_submitting`; [plan:185](/home/paulca/.cache/tmp/design-domain-transfers/docs/superpowers/plans/2026-11-21-domain-registration-transfers-in.md:185) explicitly retains it during ambiguous submission. That can last indefinitely after the request reached the registrar. The approved requirement deletes it in the same move that records submission ([spec:785](/home/paulca/.cache/tmp/design-domain-transfers/docs/superpowers/specs/2026-11-01-domain-registration-design.md:785)).

   Shared pre-submit terminal paths also preserve details: expired Checkout and contact refusal use transitions that do not clear secrets ([domainbuy.go:481](/home/paulca/.cache/tmp/design-domain-transfers/internal/console/domainbuy.go:481), [domainbuy.go:490](/home/paulca/.cache/tmp/design-domain-transfers/internal/console/domainbuy.go:490)).

   **Fix:** specify a submission protocol that consumes the persisted code in the submission-recording transition and reconciles after crashes. Any permitted later submission requiring the code needs fresh input. Clear it on abandoned/failed Checkout paths too. Test the stored record immediately after submission, during ambiguity, and after every terminal path. **Fault family:** bounded lifetime of the transfer secret.

5. **P1 — Task 6: completion cannot recover from a crash after inserting the registration.**  
   [Plan:186](/home/paulca/.cache/tmp/design-domain-transfers/docs/superpowers/plans/2026-11-21-domain-registration-transfers-in.md:186) specifies `AddDomainRegistration` followed by `done`/`unpaid`. That store method performs an unconditional insert ([domainstore.go:447](/home/paulca/.cache/tmp/design-domain-transfers/internal/console/domainstore.go:447)).

   A crash between those operations leaves the purchase pending. Every subsequent completion pass attempts the same insert and hits the domain primary key, so the purchase never terminates. Buying already handles this exact recovery boundary by checking the existing registration’s identity ([domainbuy.go:987](/home/paulca/.cache/tmp/design-domain-transfers/internal/console/domainbuy.go:987)).

   **Fix:** extract that idempotent recording behavior or atomically record the registration and purchase transition. Accept an existing row only after verifying the expected ownership and registration identity. Add a crash test between insert and transition. **Fault family:** durable completion must be replayable.

6. **P1 — Task 7: a failed expiry alert is permanently marked delivered.**  
   [Plan:205](/home/paulca/.cache/tmp/design-domain-transfers/docs/superpowers/plans/2026-11-21-domain-registration-transfers-in.md:205) calls `purchaseAlert`, then marks the registration alerted. But `purchaseAlert` returns no error and only logs a paging failure ([domainbuy.go:1117](/home/paulca/.cache/tmp/design-domain-transfers/internal/console/domainbuy.go:1117)).

   A temporary paging outage on the first eligible day therefore sets `expiry_alerted_at`; later passes exclude the domain, and it can expire without a delivered warning.

   **Fix:** use an alert operation that reports delivery failure, and mark the registration only after success. Test failure on the first pass followed by successful delivery on the next. **Fault family:** expiry warnings must remain retryable until delivered.

7. **P1 — Task 9: the new parameterised screen lacks its mandatory performance fixture.**  
   [Plan:237](/home/paulca/.cache/tmp/design-domain-transfers/docs/superpowers/plans/2026-11-21-domain-registration-transfers-in.md:237) adds `GET /a/{sqid}/domains/{domain}/transfer`, but Task 9 names only running the walk and adding an `over:` record.

   The structural check requires a `perfTargets` entry for every parameterised screen unless explicitly skipped; an `over:` record does not satisfy it ([perfwalk_test.go:683](/home/paulca/.cache/tmp/design-domain-transfers/internal/console/perfwalk_test.go:683)). Implementing the listed file changes leaves the required test failing before timing starts.

   **Fix:** add `perfwalk_test.go` to Task 9, supply a concrete target, and seed its registrar, catalog, contact, NS and DS dependencies without public-network calls. **Fault family:** every registered screen must have executable performance coverage.

8. **P2 — Tasks 5 and 6: cross-kind exclusion does not cover existing-purchase resumption.**  
   The proposed uniqueness test ([plan:160](/home/paulca/.cache/tmp/design-domain-transfers/docs/superpowers/plans/2026-11-21-domain-registration-transfers-in.md:160)) checks inserts, but buying first returns any same-account live purchase as its quote ([domainbuy.go:62](/home/paulca/.cache/tmp/design-domain-transfers/internal/console/domainbuy.go:62)) and resumes it without checking kind ([domainbuy.go:181](/home/paulca/.cache/tmp/design-domain-transfers/internal/console/domainbuy.go:181)).

   Consequently, a buy request can return a pending transfer’s Checkout instead of refusing the incompatible operation.

   **Fix:** make admission and resumption kind-aware while retaining the cross-kind unique index. Test both request directions through the start functions/doors. **Fault family:** a retry must resume the operation the caller requested.

9. **P2 — Task 6: the DS test lacks a resolver injection seam.**  
   [Plan:181](/home/paulca/.cache/tmp/design-domain-transfers/docs/superpowers/plans/2026-11-21-domain-registration-transfers-in.md:181) hardcodes system-resolver discovery, while [plan:190](/home/paulca/.cache/tmp/design-domain-transfers/docs/superpowers/plans/2026-11-21-domain-registration-transfers-in.md:190) requires testing against a local UDP responder. `Config.LookupDS` can replace the whole lookup, but cannot direct the real parser/exchange to that responder.

   **Fix:** define a lower-level resolver-address or dial seam. Specify DS as `dnsmessage.Type(43)` with `UnknownResource`; this dependency has no `TypeDS` constant ([message.go:37](/home/paulca/go/pkg/mod/golang.org/x/net@v0.62.0/dns/dnsmessage/message.go:37)). Test negative answers, malformed/mismatched responses, timeout and TCP fallback against local ephemeral ports. **Fault family:** DNS admission must be fail-closed and testable without external DNS.

10. **P2 — Task 6: unpaid registrations retain auto-renew intent.**  
    [Plan:186](/home/paulca/.cache/tmp/design-domain-transfers/docs/superpowers/plans/2026-11-21-domain-registration-transfers-in.md:186) records `AutoRenew: true` even when finishing unpaid. The approved unpaid behavior turns it off ([spec:229](/home/paulca/.cache/tmp/design-domain-transfers/docs/superpowers/specs/2026-11-01-domain-registration-design.md:229)); buying implements that update ([domainbuy.go:709](/home/paulca/.cache/tmp/design-domain-transfers/internal/console/domainbuy.go:709)).

    **Fix:** persist `AutoRenew: false` for unpaid completion and assert it in the capture-failure and late-completion tests. **Fault family:** unpaid registrations must not retain renewal intent.

11. **P2 — Task 12: the census instructions omit the concrete record-write repins.**  
    [Plan:273](/home/paulca/.cache/tmp/design-domain-transfers/docs/superpowers/plans/2026-11-21-domain-registration-transfers-in.md:273) describes the root-read census and conditionally mentions a record-write layer. The route work necessarily changes `routeDecls` and `linkedPolicies`, both separately fingerprinted by the record-write census ([domains_plan_2a_census_test.go:30](/home/paulca/.cache/tmp/design-domain-transfers/internal/provision/domains_plan_2a_census_test.go:30)).

    **Fix:** explicitly require the record-write inventory update, independent review, its targeted gate, and the new layer’s gitleaks exclusion. The root-read proposal does not replace this work. **Fault family:** both census inventories must cover their changed source.

NOT READY