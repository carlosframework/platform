- R1 P1-1, renewal spending authority: **resolved** by P4 and §5.2’s commitment ledger.
- R1 P1-2, duplicate authorizations after outages: **resolved** by bounded resends and reconciliation.
- R1 P1-3, Checkout-dependent payment reads: **resolved** by §6.3a.
- R1 P1-4, attachment authority: **partly resolved**; point’s implicit detach remains outside the proposed check.
- R1 P1-5, existing detach access: **resolved** by the explicit exception.
- R1 P2-6, billing currency onboarding: **resolved** by owner-confirmed currency at mint.
- R1 P2-7, terminal `unpaid`: **resolved** by §6.4.
- R1 P2-8, person-purchase disclosure: **resolved** by the provenance filter.

Reviewed `55b1c80548544f14f7795f2ed2d3c8c25a6a087c`. No files changed or tests run. Discussion 1483 was inaccessible from the sandbox; its rulings were taken from the brief.

1. **P1 — Point can still detach another app’s retained claims (§§4.5, 6.6; carried from R1 P1-4).**

   The proposed check authorizes the destination app ([spec:218](/home/paulca/amadan.net/carlos/platform-design-domain-resale/docs/superpowers/specs/2026-11-28-domain-resale-design.md:218)). However, point calls `takeOverPurgedClaim`, which releases a claim using its existing `c.App`, without checking the service’s binding ([domainpoint.go:196](/home/paulca/amadan.net/carlos/platform-design-domain-resale/internal/console/domainpoint.go:196)). That release can also retire a first-route record ([domainattach.go:437](/home/paulca/amadan.net/carlos/platform-design-domain-resale/internal/console/domainattach.go:437)).

   **Failure:** A credential bound to app A points a service-bought domain whose claims remain on purged app B. A passes the new check, then point deletes B’s claims and potentially its route record. This contradicts §4.1’s restriction that every attachment and detachment reaches only the bound app.

   **Fix:** Refuse cross-app takeover by a bound service before any DNS or claim mutation; leave that recovery to a person. Add a witness using a retained claim from a purged app.

   **Fault family:** consistent authority across attachment paths. This family has findings in two consecutive rounds, triggering stopping rule 2. The choices are upfront refusal (recommended), removing service takeover, or one authorization guard covering every affected app with a guard test.

2. **P1 — Recovered authorizations can enter registration without enough capture lifetime (§§6.3, 6.3a).**

   Reconciliation continues for approximately seven days, and any recovered `requires_capture` intent enters `authorised`. The spec stores `CaptureBefore` but asserts that the existing 24-hour registration deadline remains safely inside it ([spec:451](/home/paulca/amadan.net/carlos/platform-design-domain-resale/docs/superpowers/specs/2026-11-28-domain-resale-design.md:451)). Existing registration checks only the payment status, then starts its deadline from the registrar attempt ([domainbuy.go:829](/home/paulca/amadan.net/carlos/platform-design-domain-resale/internal/console/domainbuy.go:829)).

   **Failure:** After a lost response and prolonged read outage, an authorization is recovered minutes before `CaptureBefore`. Registration starts while the intent still requires capture; the hold expires before registration reconciliation and capture finish. Carloku incurs the registration cost and receives no payment. Stripe explicitly requires capture before the charge’s individual deadline: [https://docs.stripe.com/payments/place-a-hold-on-a-payment-method](https://docs.stripe.com/payments/place-a-hold-on-a-payment-method).

   **Fix:** Require sufficient remaining authorization lifetime before starting registration. Bound setup and registration reconciliation by `CaptureBefore`, with capture margin, using provider time. Cancel an authorization recovered too late; test recovery immediately before expiry.

   **Fault family:** registration must complete within its payment authorization.

3. **P2 — The common owner gate would remove existing member access to domain listings (§4.2).**

   The spec describes the person side of every listed door as owner-only ([spec:131](/home/paulca/amadan.net/carlos/platform-design-domain-resale/docs/superpowers/specs/2026-11-28-domain-resale-design.md:131)). Today, `domainListAPIGate` deliberately admits any account member ([apidomainbuy.go:341](/home/paulca/amadan.net/carlos/platform-design-domain-resale/internal/console/apidomainbuy.go:341)).

   **Failure:** Applying the specified common gate prevents a non-owner member from using the existing account domain list.

   **Fix:** Explicitly preserve the list’s person-member admission while requiring owner authority for its new service callers.

   **Fault family:** existing caller compatibility.

4. **P2 — Inline-contact privacy does not cover registrar error text (§§6.2, 7).**

   The service path requires `EnsureContact` ([spec:396](/home/paulca/amadan.net/carlos/platform-design-domain-resale/docs/superpowers/specs/2026-11-28-domain-resale-design.md:396)). That method returns provider errors unchanged; the adapter retains provider descriptions and scrubs only API credentials ([client.go:578](/home/paulca/amadan.net/carlos/platform-design-domain-resale/internal/registrar/openprovider/client.go:578)). Purchase processing logs returned errors ([domainbuy.go:1004](/home/paulca/amadan.net/carlos/platform-design-domain-resale/internal/console/domainbuy.go:1004)).

   **Failure:** A registrar validation response echoing a customer’s email, phone or address puts that contact data into operational logs despite its exclusion from API replies and saved contacts.

   **Fix:** Require contact-operation errors to discard provider descriptions, retaining classifications and numeric codes, as transfer errors already do. Add a fixture whose error description echoes contact fields and verify they reach neither logs nor audit details.

   **Fault family:** registrant data crossing into diagnostics.

**NOT READY — P1 findings 1 and 2.**