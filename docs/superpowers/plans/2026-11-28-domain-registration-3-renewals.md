# Domain registration, Plan 3: renewals Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A domain bought or transferred here never lapses by accident. An owner can renew a domain for a year by hand from its page or with `carlos domains renew`, and every registration has an auto-renew switch, on by default: with it on, Carloku tells the owner the price 45 days before the renewal deadline, charges the account's card on file off-session 30 days before it, renews at the registrar only once the charge has succeeded, and records the registrar's new expiry.

**Architecture:** A renewal is a row in a new account-level table, `domain_renewals`: at most one live row per domain, and at most one automatic row per registration and term, ever. Each is advanced by the existing purchase pass (`StartDomainPurchasePass`). Every decision is made by one pure function, `decideRenewal`, over a closed set of registrar, payment and refund outcomes (the shape Paul ruled for transfers on 2026-11-22), checked by a randomized simulation. The charge is one off-session PaymentIntent per renewal with a Stripe Tax calculation linked to it (new surface on `billing.Provider`, Stripe adapter and fake). The `registrar` seam gains `Renew`, `RenewalCost` and the registrar's renewal deadline on `Lookup` (Openprovider adapter and fake). Slice A ships manual renewal and a read-only preview of what automatic renewal would do; slice B ships automatic renewal behind an activation gate that only an operator command turns on. Auto-renew is one operation, `setDomainAutoRenew`, that the CLI and console doors call now and a service door can call later.

**Tech Stack:** Go, modernc SQLite (console.db), `internal/registrar` + `internal/registrar/openprovider` (REST `/v1`), `internal/billing` + `internal/billingstripe` (Stripe API `2025-02-24.acacia`, pinned in `internal/billingstripe/client.go:35`; Stripe Tax calculations), `internal/domainreg`, `html/template` console pages from the mockup kit.

**Spec:** `docs/superpowers/specs/2026-11-01-domain-registration-design.md`, revision 5 (approved 2026-11-21). Read R5, §4.2, §5.1 (the renewal paragraph after step 7), §5.5, §6.1-§6.3, §7, §11.3, §11.6 item 2, §11.7 (permissions) and §12.6 before any task.

**Plans in this series:** 1 buy (live). 2a account-level domains (live). Transfers in (live, 55f34c39). 2b reconcile, apex reconverge, alerts (not started). **3 renewals (this plan).** 4 customer records, change owner, transfer out.

**Why now (Paul, 2026-11-28, `carlos/platform` discussion 1483):** renewals ship first, before apps may resell domains to their own customers (a separate design on branch `design-domain-resale`, not merged; this plan depends on nothing in it, stopping rule 4). Charges are to the account's card on file, off-session. Auto-renew must be a per-domain switch that a later service role can flip, so the toggle is one operation with one implementation. Spec R16 also needs this plan before the first transferred domain's next expiry (rushedsunlight.com, a year after its transfer).

## Review history

**Status: reviewed, rounds 1-3 of 3; ready after the round 3 fixes below (applied in this revision; no further round, stopping rule 1).**

**Round 1**, Astra on b9d0b360a (`docs/superpowers/reviews/CODEX-FINDINGS-domain-renewals-plan-R1.md`): NOT READY, 6 P1 and 3 P2, all accepted and resolved below. Changes are marked **(r1 N)** where they land.

| Finding (fault family) | Resolution |
|---|---|
| P1-1 Lost invoice creation past key retention (durable recovery of external money operations) | The invoice is replaced by one off-session PaymentIntent per renewal (Decision 2 says why: fewer recovery paths). Every external write persists its identity, `Prepared` request and first-send time before its first send; it is resent verbatim only inside `resendLifetime` (22 h, `billinghold.go:45`, through `recoveryEligible`); past it, a lost PaymentIntent creation is discovered by listing the customer's PaymentIntents from the first send and matching `metadata[renewal]` and `metadata[attempt]`, as `adoptTransferCheckout` (`domaintransfer.go:421`) finds a lost Checkout. Tasks 4 and 7 test a crash after the create with a restart past retention. |
| P1-2 Terminal automatic renewals recreated (bounded automatic charging) | A unique index allows one automatic renewal per registration and term, whatever its state, so a refunded, cancelled or expired one is never recreated by the schedule; only an owner's manual renewal starts another for that term. The automatic payment deadline bounds the first payment as well as retries; payments already received are still settled. Tests drive the schedule and the engine together through refund, deadline and restart (Task 14). |
| P1-3 Customer credit applied to an invoice cannot be refunded (payment authorisation and full restitution) | No invoice: a PaymentIntent never applies the customer's credit balance (credit applies to invoices, https://docs.stripe.com/invoicing/customer/balance), so the only funds are the card charge, which `PrepareRefund` returns in full. The auto-renew check sits on the move that records the create, the first request that can take money. |
| P1-4 Renewal in grace needs a restore (registrar lifecycle and settlement evidence) | Verified from Openprovider's API reference (below): `/v1/domains/{id}/renew` and `/v1/domains/{id}/restore` both exist, and the domain read carries `renewal_date` ("the date and time by which a domain must be renewed to avoid expiration"), `can_renew`, `soft_quarantine_expiry_date` and `restorable_until`; the TLD read carries `renew_price` and `soft_restore_price`. What a restore does to the expiry and how its completion shows is not documented, and the sandbox cannot show it, so **restore is cut**: Carloku renews only while `can_renew` is true and before `renewal_date`, refuses before charging after that, and restore in soft quarantine is a follow-up. Every deadline in this plan counts back from `renewal_date`, not `expiration_date`, which the reference says "is not the primary reference for domain expiration". |
| P1-5 Approval is a release step, not a gate (production activation authorisation) | An activation gate in console.db, off by default, set only by `carlos system domains renewals activate` (a system operator, audited), checked in code before any automatic notice, automatic renewal creation or automatic payment. Deploys, restarts, migrations and configuration never set it (Task 12 tests). The read-only preview (each registration's `auto_renew`, renewal deadline and projected notice and charge dates in the API and `carlos system domains renewals preview`) ships in slice A, so the list Paul approves exists before slice B can act. |
| P1-6 Declarations collide with transfers' (package declaration compatibility) | Every renewal outcome, action and decision type has a `renew` prefix (Task 7 lists them). `refundOutcome` is reused because its meaning is identical: the current refund attempt of a succeeded PaymentIntent, succeeded only for the full amount and currency. |
| P2-1 Change card does not reach an existing invoice (payment recovery through the owner's action) | Each payment attempt is a confirm of the renewal's PaymentIntent that names its card explicitly, chosen when the attempt is prepared. A stored attempt is never rewritten; a card added after a decline is used by the next attempt, which the owner can start at once with Try again (Task 8). |
| P2-2 Terminal emails have no durable path (durable notifications) | Owed notices are recorded in the terminal move itself and delivered by a notices pass over ended renewals, as `domaintransfer_notices.go` does, separately from settlement. |
| P2-3 Simulation oracles contradict the design (simulation oracle validity) | R2 now says: for each registration and term, at most one succeeded payment is kept, and every other succeeded payment was refunded in full. Notices are at least once. Progress assumes the clock advances, the fakes settle, and an operator resolves any renewal still unknown after 7 days; the simulation injects that. |

**Round 2**, Astra on 42a78509d (`docs/superpowers/reviews/CODEX-FINDINGS-domain-renewals-plan-R2.md`): NOT READY, 2 P1 and 6 P2. Astra found round 1's P1-1, P1-3, P1-4, P1-5, P1-6 and P2-2 resolved; R1 P1-2 is carried as R2 P1-1, R1 P2-1 as R2 P2-1 and R1 P2-3 as R2 P2-2. R2 P1-1 repeated the bounded automatic charging family, so stopping rule 2 applied, and **Paul ruled (2026-11-29, discussion 1483): one deadline guard.** Every send of a renewal charge, first send or resend, create or confirm, manual or automatic, goes through one function that refuses after the attempt's payment deadline (an unsent attempt ends without charging; one that may have been sent reconciles first), with a guard test that no other code path sends a renewal charge. Changes are marked **(r2 N)**.

| Finding (fault family) | Resolution |
|---|---|
| P1-1 A prepared attempt can first charge after its deadline (bounded automatic charging, stopping rule 2) | Paul's ruling, built as `sendRenewalCharge` (Task 7): the only function that sends a renewal charge. Each attempt stores its own `PayUntil`; at or past it (by our clock or the provider's), an attempt never sent ends unsent and one that may have been sent is reconciled by a read (or the list) before anything else. `TestOnlyTheDeadlineGuardSendsRenewalCharges` (an AST guard over the module) and simulation invariant R11 hold it; `TestRenewalRestartAcrossPayUntil` covers create and confirm. |
| P1-2 Add a card cannot complete payment-specific authentication (payment recovery through the owner's action) | An owner-only Authenticate flow on the renewal card confirms the existing PaymentIntent on-session from the server with a `return_url` and sends the browser to Stripe's `next_action.redirect_to_url` (Stripe's documented redirect path, https://docs.stripe.com/payments/3d-secure/authentication-flow, "Redirect to the bank website"). The confirm goes through `sendRenewalCharge`, so the deadline, cancellation and settlement rules are the same; one PaymentIntent per renewal means at most one charge. Tested with the fake and witnessed on dev with test card 4000002760003184 (Tasks 7, 8, 11). |
| P2-1 Change card does not reliably change the card (payment recovery through the owner's action) | Change card is the renewal's own setup flow: its completion records the new card as the account's renewal card, which Decision 3 now prefers to the customer's default, and clears the card cache. It is gated by `domainPurchaseReady` and ownership of a live renewal, not by new-purchase eligibility (Task 8). The customer's default is left alone, so the plan's own payments do not move. |
| P2-2 R10's twenty-pass bound does not follow (simulation oracle validity) | The simulation jumps the clock to the next scheduled event when a pass only waits, and R10 counts settling passes, not waiting ones; elapsed-time bounds are a separate assertion (R10b). |
| P2-3 No card and an untaxable address have no path (complete payment-state transitions) | A new payment outcome, `renewPayBlocked`, with the reason `no_card` or `tax_location`: owed notices on the decline schedule, recovery by Change card or the billing portal's address and then Try again, and at `PayUntil` the renewal ends without charging, cancelling a PaymentIntent only when one exists. |
| P2-4 A retry's tax calculation never reaches the PaymentIntent (charge amount and tax consistency) | Before each confirm, a fresh calculation; when its total or ID differs from the PaymentIntent's, a durable update of `amount`, the calculation hook and `metadata[tax_calculation]`, confirmed by a read, comes first (Tasks 4, 7). |
| P2-5 A charge recorded before adoption stays misclassified (durable payment attribution) | Adopting a PaymentIntent (from the create's answer, a read or the list) reclassifies, in the same transaction, every recorded payment and refund of that PaymentIntent, whatever its account, as the renewal's domain payment with its inferred tax (`ClassifyRenewalPayments`, Task 6). |
| P2-6 A declined create loses its PaymentIntent (provider outcome and identity) | The Stripe error envelope keeps `error.payment_intent` (ID, status, metadata, validated against the request's renewal and attempt), and `Send` returns it beside `ErrPaymentFailed`; an answer without it goes straight to discovery (Task 4). |

**Round 3**, Astra on 1c55137a4 (`docs/superpowers/reviews/CODEX-FINDINGS-domain-renewals-plan-R3.md`): READY AFTER FIXES, no P1 and four P2. Astra found R2 P1-1, P1-2, P2-2, P2-3, P2-4, P2-5 and P2-6 (for declined creation) resolved; R2 P2-1 was carried as R3 P2-1. Stopping rule 1: the four fixes are applied as stated, without reopening the review. Changes are marked **(r3 N)**.

| Finding (fault family) | Resolution |
|---|---|
| P2-1 The saved renewal card cannot reach the selector (payment recovery through the owner's action) | `CardOnFile` takes the preferred payment method ID (the account's renewal card) and uses it only after reading it and finding it a card attached to that customer; otherwise it falls back to the default, then the newest card, and says so. Tests for a detached renewal card (Tasks 4, 8). |
| P2-2 Preflight holds bypass the unpaid deadline (complete payment-state transitions) | The decision table's first rule is now the deadline: at or after `PayUntil` with no succeeded payment, whatever the preflight says, a possibly sent attempt is reconciled first, a known unpaid PaymentIntent is cancelled, and otherwise the renewal ends without a cancel. Both holds (`renewPreShort`, `renewPreNoPrice`) are tested across the deadline and a restart (Task 7). |
| P2-3 Authenticate assumes a redirect (complete authentication-result handling) | `authenticateDomainRenewal` returns a structured outcome; the door redirects off-site only for a validated `redirect_to_url` action, and otherwise returns to the renewal card while settlement proceeds. Tests for immediate success, processing, a decline and an authentication already completed (Task 8). |
| P2-4 Confirmation errors cannot match attempt metadata (provider outcome and identity preservation) | Creation identity (`metadata[renewal]` and the creation attempt, used only for lost-create discovery) is separate from confirmation attempts (numbered in the renewal's details and keys, never in metadata). A confirm's or authenticate's 402 or lost answer is matched and read by the adopted PaymentIntent's ID. Tests for consecutive declines and a lost confirm answer (Tasks 4, 7). |

## Slices and switch-on

Two merges, in this order (stopping rule 6: the first changes something Paul can see):

- **Slice A, manual renewal and the preview (Tasks 1-11).** "Renew for a year" on a bought domain's page and `carlos domains renew <name>`: the off-session charge, the registrar renewal, the new expiry on the page, the renewal card, the failure paths, the operator resolve door, expiry alerts counted per term, a daily refresh of each registration's renewal deadline, and the read-only preview of what automatic renewal would do (r1 P1-5). What Paul sees on dev: renew a sandbox domain with a Stripe test card and watch its expiry move a year; read the preview for dev and flagship. Nothing renews by itself. Switch-on: rides the buy door (`domainPurchaseReady`), on at merge on dev, on flagship with the next release.
- **Slice B, auto-renew (Tasks 12-18).** The activation gate, the switch (console, CLI), the 45-day notice, the scheduled charge, retries, reminders with auto-renew off, expiry emails, the new operator alert rules, and renewal state on the Domains pages and `carlos domains list --all`. It is built on a fresh branch off `main` after slice A lands (`domain-renewals-b`). Merging and deploying it changes nothing on any deployment: the gate is off until an operator runs `carlos system domains renewals activate` there. Dev is activated after the merge; flagship only with Paul's GO, given against the slice A preview (Task 18).

## Global Constraints

- **Money (R5, §4.2, §5.1):** charge in full, no separate authorisation (§5.1's renewal paragraph wins over §6.1's "authorise-and-capture for purchases and renewals"); renew at the registrar only after the PaymentIntent reads `succeeded`; record the registrar's new expiry, never a computed one (§12.6). A definite registrar refusal refunds in full. An ambiguous renew is never retried blind: `Lookup` settles it (the registrar's expiry moved past the term's), or an operator does. An ambiguous payment answer is never read as a decline.
- **Every external write is durable before it is sent (r1 P1-1).** Its identity (idempotency key, attempt number), its `Prepared` request and its first-send time (provider time, `providerNow`) are recorded in a CAS move before the first send. It is resent only verbatim and only while `recoveryEligible` allows (`resendLifetime`, 22 h). Past that window, a creation whose answer was lost is discovered by listing (PaymentIntents by customer and `created`, refunds by PaymentIntent) and matching our metadata; only when the list, read in full, holds none is it known never to have executed.
- **One kept charge per registration and term (r1 P1-2, P2-3).** A term is the deadline a renewal extends (`term_from`, the registration's `expires_at` when the renewal starts). At most one automatic renewal exists per registration and term, in any state. A manual renewal for a term is only started by an owner, and only when no renewal of that term is live or kept a payment. Every idempotency key derives from the renewal ID and attempt.
- **Money received is renewed or refunded.** Once a renewal's PaymentIntent reads `succeeded`, the renewal ends only as `renewed`, or as `failed` with a full refund that succeeded (or an operator's `refunded_outside`), whatever the switch, the gate or the clock say by then.
- **The switch and the gate decide before money can move (r1 P1-3, P1-5).** The first request that can take money is the PaymentIntent create (it confirms at once). For an automatic renewal, the move that records the create, and each later move that records a confirm, also requires in its SQL `domain_registrations.auto_renew = 1` and the activation gate on. A toggle or deactivation that commits first wins; one that commits after is told this term's payment is already under way.
- **One deadline guard (Paul's ruling, 2026-11-29, r2 P1-1).** `sendRenewalCharge` is the only code that sends a renewal charge: the create, every off-session confirm and the on-session authentication confirm, first send or resend, manual or automatic. It refuses at or past the attempt's `PayUntil`: an attempt never sent ends without charging; one that may have been sent is reconciled by a read or the list first. `TestOnlyTheDeadlineGuardSendsRenewalCharges` fails on any other path.
- **Deadlines (r1 P1-2, P1-4).** The registrar's `renewal_date` (`RenewBy`) is the deadline: after it the registrar wants a restore, which this plan does not do. Automatic payment, first attempt and retries alike, is only sent in `[ChargeAt, RenewBy - 2 days)`; manual payment only in `[CreatedAt, min(CreatedAt + 24 h, RenewBy - 1 h))`. A renewal whose payment window closes unpaid cancels its PaymentIntent and ends; a payment that succeeded anyway is renewed if the registrar still accepts it, else refunded.
- **Never a surprise (§4.2, §6.2):** the automatic charge is never earlier than 14 days after the emailed notice, and it charges the price the notice named, in the account's billing currency. A renewal is never blocked by the margin rule (§6.2): a registrar renewal cost above the TLD's `max_cost` alerts the operator and the renewal goes ahead at the noticed price.
- **Our problems are never the customer's (§6.2, §6.3):** a registrar balance too low to cover the renewal holds the charge (nothing is taken) and alerts the operator; it never fails the customer's renewal or reaches them as an error before the last day.
- Registrar-side auto-renew stays OFF on every registration (§5.5). Nothing in this plan turns it on, and `Renew` is the only renewal Carloku makes. No restore (r1 P1-4).
- **Permissions (§11.7):** owners only, for renewing, the switch, the renewal card, the card shown, Try again, Authenticate and Change card; every member keeps seeing the expiry on the Domains pages. Every account door is person-only now (`Allow: svcrole.Set{}`): the service role of discussion 1483 is the resale design's to add, by calling the same operations. The preview, resolve and activation doors are system operators' (`apiSystemOperator`).
- A registration whose purchase or transfer ended `unpaid` (§5.1 step 7) gets no notice, reminder, automatic or manual renewal and cannot have auto-renew turned on: its doors refuse with "contact support" copy and the operator is alerted at 7 days (my call: Plan 1 told that owner "we will contact you about paying for it", and charging a renewal on top of an unpaid year would compound it).
- **Notices are at least once and never gate settlement (r1 P2-2).** A notice a transition makes due is owed in that transition's own move; delivery is a separate CAS move per recipient, run after a live renewal's pass and by a notices pass over ended renewals (the `domaintransfer_notices.go` shape, its backoff and give-up rules).
- No registrar, DNS host or payment provider name in any customer-facing string; emails link to console pages only. Every user-facing string (console, CLI, emails, operator alerts, docs) is approved by Luna before it goes in a file (Task 2), from the layout the UX pass fixed (Task 1). Copy rules: no em or en dashes, curly quotes in prose, `cli.`/`door.` keys lower case with no final full stop.
- Every new route gets its `parity/parity.tsv` row (then `make parity-doc`), its route-register entries (linkedpolicy.go, claim_invariant_fixtures_test.go, claim_invariant_probes_read_test.go, svcroutes_test.go, apilinks_test.go, the submission-gate list) and `Gate: gateNoHostClaim`, as the transfer doors do; every new CLI word a `clireg` node and row, and a `docs/site/cli.md` mention with a fenced example (`internal/docsite`).
- `domain_renewals` is classified in `store_gate.go` (account-keyed, no app), so the HostClaim gate's table census stays complete.
- **Names (r1 P1-6):** package `console` already declares `registrarOutcome`, `paymentOutcome`, `rNotSent`, `rUnknown`, `aWait`, `aCreateRefund` and the rest for transfers (`domaintransfer_facts.go`, `domaintransfer_decide.go`). Every renewal type and constant is prefixed `renew`; `refundOutcome` and its constants are reused as they are.
- Writing Go here (AGENTS.md): ctx passed on; no `time.Sleep` in tests (the purchase clock seam `s.transferNow()` and a `renewalStepHook` crash seam like `transferStepHook`); `errors.Is`/`As`; no function over 300 lines or file over 3,000; `make code-health` before every push. The engine goes in files of its own, never in `domainbuy.go`.
- CI traps from earlier domain plans: console chrome CSS changes re-pin `demo_claim_footer_test.go` digests; an account page over 500 ms cold needs an `over:` record in `internal/console/testdata/perf-budgets.txt`; a new census layer file goes in `scripts/gitleaks-gate/notscanned.go`.
- Review budget (stopping rule 3), by risk class: per-task Astra review on Tasks 3 (registrar spend), 4 (billing), 6 (production storage), 7 (billing and termination; Fable joins), 8 (security gates), 12 (production activation), 13 (security gate) and 14 (billing: when money is taken). Everything else (UI, copy, catalog, CLI, the preview, alerts, docs) is covered by each slice's whole-branch review. At most three rounds each.
- Local verification: targeted `-run` on touched packages only (docs-t1 rules); CI runs everything. Root-package tests need `TMPDIR` set to a fresh `mktemp -d /var/tmp/...`.

## Decisions this plan makes (builder's calls, each to confirm in review)

1. **Storage: a table of its own, not a purchase kind.** A renewal has no Checkout, contact, zone or claim, and a live row in `domain_purchases` would read as "Buying" on the Domains page, block Point (`domainpoint.go:154`) and count toward the daily cap (`PurchasesToday`). `domain_renewals` keeps those paths untouched; the three that must see renewals are named in Task 6 (`DomainObligations`, `matchPayment`, the webhook nudge).
2. **The charge is one off-session PaymentIntent per renewal, not an invoice (r1 P1-1, P1-3, P2-1).** Compared with the invoice of round 1, it has fewer recovery paths: one creation to discover instead of two (invoice and item), no finalize or void step, no customer-side payment page racing our own sends, no customer credit to settle or restore, and a refund that is the existing `PrepareRefund` unchanged. The steps: a Stripe Tax calculation (`POST /v1/tax/calculations`, the customer's own address and tax IDs, the line's amount, `tax_behavior=exclusive`, the account's default tax code as purchase Checkout uses); it writes nothing, so a lost answer is simply asked again. Then `POST /v1/payment_intents` with `amount` = the calculation's `amount_total`, `customer`, `payment_method` (Decision 3), `confirm=true`, `off_session=true`, `hooks[inputs][tax][calculation]`, `metadata[account]`, `metadata[renewal]`, `metadata[attempt]`, so Stripe records the tax transaction on success and its reversal on refund (https://docs.stripe.com/tax/payment-intent/simplified). A declined attempt leaves the PaymentIntent `requires_payment_method` (or `requires_action` when the bank wants authentication); the next attempt is `POST /v1/payment_intents/{id}/confirm` with the card named again and `off_session=true`. Before each confirm after the first, a fresh calculation; when its total or ID differs from the PaymentIntent's, a durable `POST /v1/payment_intents/{id}` updating `amount`, `hooks[inputs][tax][calculation]` and `metadata[tax_calculation]`, confirmed by a read, comes first (r2 P2-4). A declined create answers 402 with the PaymentIntent in `error.payment_intent`, which the adapter keeps (r2 P2-6). Cancel (`PrepareCancelPayment`, existing) ends an unpaid one. Tax is computed by Stripe Tax as Checkout computes it for purchases; `matchPayment` already files the difference between the charge and the quoted price as tax (`billingpayments_store.go:96`).
3. **"The card on file"** is the account's renewal card when one is recorded and still attached to the customer (set by the renewal's Change card, r2 P2-1), else the customer's `invoice_settings.default_payment_method` when set, else the most recently attached card. The renewal card is kept in console.db, not as the customer's default, so changing it never moves the plan's own payments. Today the console never reads a payment method: purchase Checkout saves the card for off-session use (`payment.go:26`) without making it the default, and the billing page's Add a card (`billingcard.go`) does not either. Each payment attempt names the card chosen when the attempt is prepared; a stored attempt is never rewritten.
4. **Timing, counted from `RenewBy` (r1 P1-4).** `RenewBy` is the registrar's `renewal_date`, refreshed daily for registrations within 120 days of it (slice A) and at every renewal's preflight. Notice at `RenewBy - 45 days`. Automatic charge at `ChargeAt = max(RenewBy - 30 days, notice + 14 days)`. If `ChargeAt` falls later than `RenewBy - 3 days` (a registration that reached the window late: activation, an outage, a transfer completing with little left), nothing is charged automatically: the owner gets the renew-by-hand notice and the operator an alert. Turning auto-renew on is a notice given in person: the door shows the price and the charge date, and `ChargeAt = max(RenewBy - 30 days, now)`.
5. **Declines.** A declined attempt is retried every 3 days and once more 3 days before `RenewBy`, each a new confirm with the card on file at that moment. `requires_action` (the bank wants the cardholder for this payment) cannot be completed off-session: the renewal card offers the owner Authenticate, which confirms the same PaymentIntent on-session and sends them to their bank's page and back (r2 P1-2). No card on file, or an address Stripe Tax cannot place, blocks the attempt before any send (`renewPayBlocked`): the owner is asked to Change card, or to correct the address in the billing portal, then Try again (r2 P2-3). The owner is emailed at the first decline, at 10 days and at 4 days before `RenewBy`, each linking to the renewal card (Try again, Change card). When the window closes unpaid, the PaymentIntent is cancelled, the renewal ends `failed` (`unpaid`), the owner gets the not-renewed email and the operator an alert; the owner can still renew by hand until `RenewBy - 1 h`. A manual renewal that is declined stays retryable from its card for 24 hours, then is cancelled.
6. **Ambiguous renew.** After `Renew` is sent, only `Lookup` settles it: an expiry later than `term_from` is renewed. Reads at 10 minutes, doubling to an hour; operator alerts at 1 hour, 24 hours, then daily; never resent. The operator resolve door (`renewed` with `Lookup` agreeing, `not_renewed` which refunds, `refunded_outside`) ends one that never settles. Before any charge, a renewal reads `Lookup`: a domain not in our account, `can_renew` false, or `RenewBy` passed ends `failed` (`not_ours`, `not_renewable`) with nothing charged; an expiry already later than `term_from` (an earlier unknown renew that landed late) is adopted without a charge, ends `failed` (`already_renewed`) and alerts the operator.
7. **Price frozen at notice; currency the account's.** A catalog without a renewal price for the TLD in the account's currency holds the renewal (nothing charged) and alerts the operator. The margin comparison uses the TLD's `max_cost` (Plan 1's implementation note), so no exchange rate is needed.
8. **After the deadline (r1 P1-4).** Carloku does not restore. The owner gets an email when `RenewBy` passes unrenewed and at expiry, saying to contact support; the operator is alerted. Restore in soft quarantine (Openprovider's `/v1/domains/{id}/restore`, priced by `soft_restore_price`) is a follow-up, once its effect on the expiry and its completion evidence are confirmed against the live API. Removing the zone and claim once the registrar reports the domain gone (§4.2's last sentence) needs Plan 2b's daily reconcile and is not in this plan.

## Registrar API facts this plan rests on (r1 P1-4)

From Openprovider's API reference, `/v1` spec at https://developer.openprovider.com/data/swagger.spec.js (rendered at https://developer.openprovider.com/reference.html?group=Domain) and the `/v1beta` spec at https://docs.openprovider.com/swagger.json, read 2026-11-28:
- `POST /v1/domains/{id}/renew`, body `{"domain":{"name","extension"},"id","period"}`, answer `data.status`. `POST /v1/domains/{id}/restore`, body without a period, answer `data.status`.
- `GET /v1/domains/{id}` gives `renewal_date` ("The date and time by which a domain must be renewed to avoid expiration, please always refer to the renewal_date to process domain renewals"), `expiration_date` ("not the primary reference for domain expiration in Openprovider"), `registry_expiration_date`, `can_renew`, `status`, `soft_quarantine_expiry_date`, `hard_quarantine_expiry_date`, `restorable_until`.
- `GET /v1/tlds/{name}` prices include `renew_price`, `soft_restore_price` ("Price of domain restoration during soft quarantine or grace period") and `restore_price`; `GET /v1/domains/prices` takes an `operation`.
- Openprovider's help says a domain in soft quarantine must be restored, not renewed, at the normal renewal fee, and hard quarantine costs more: https://openprovider.help/books/api-integrations/page/managing-domain-renewals-in-whmcs-with-openprovider.

## Request budget (§7.2)

S3: none. Registrar: one `Lookup` per registration per day for those within 120 days of `RenewBy` (the deadline refresh); per renewal one `Lookup` before the charge, one `Balance` and one `RenewalCost` per payment attempt, one `Renew`, then `Lookup` reads on the schedule above until settled. Stripe: per renewal one tax calculation per attempt, one PaymentIntent create, one confirm per retry (preceded by one update when the tax changed), one on-session confirm per Authenticate, one cancel or refund when needed, a PaymentIntent read only when due (right after a send, then every 10 minutes while declined), a PaymentIntent list only for a creation lost past the 22-hour window; one card read per notice email and per owner view of a bought domain's page or the confirm page, cached 10 minutes per customer. The schedule pass reads console.db only, hourly.

## Review Focus

1. **The card is declined until the deadline.** Expected: retries on schedule, each naming the card then on file, three owner emails, nothing renewed, the PaymentIntent cancelled when the window closes, `failed` (`unpaid`), the not-renewed email and the operator alert; the schedule never starts another automatic renewal for that term. Tests in Task 7: `TestRenewalDeclinedUntilDeadlineCancelsAndFails`; Task 14: `TestScheduleNeverRecreatesATerminalAutomaticRenewal`.
2. **The registrar's renew answer is lost.** Expected: the renewal stays `renewing`, `Lookup` reads on schedule, no second `Renew`, alerts at 1 h and 24 h; when `Lookup` shows the new expiry it is recorded and the renewal ends `renewed`; an operator `not_renewed` refunds. Tests in Task 7: `TestRenewalLostRenewAnswerSettledByLookup`, `TestRenewalOperatorNotRenewedRefunds`, and the simulation.
3. **The owner turns auto-renew off, or an operator deactivates, while the charge is being prepared.** Expected: before the create move, nothing is created and the renewal ends `failed` (`auto_renew_off` or `deactivated`); after it, the payment and renewal go through and the door says so. Test in Task 13: `TestAutoRenewOffRacesTheCreateMove` (both orders, plus a restart between); Task 12: `TestDeactivateRacesTheCreateMove`.
4. **The PaymentIntent create's answer is lost and the console is down for two days.** Expected: no resend after 22 hours; the list by customer finds the PaymentIntent by its metadata and the renewal adopts it (succeeded: renew; declined: the retry schedule); a list holding none means it never ran, and the attempt is prepared again under a new attempt number. Test in Task 7: `TestRenewalLostCreatePastRetentionIsDiscovered`.
5. **Merging and restarting slice B, with every registration already `auto_renew = 1`.** Expected: no notice, no automatic renewal and no payment until an operator activates the deployment; the preview lists what activation would do. Tests in Task 12: `TestActivationGateOffByDefaultAcrossRestartsAndConfig`, `TestNothingAutomaticWhileGateOff`.

---

### Task 1: UX pass in the mockup kit

**Files:**
- Modify: `docs/superpowers/mockups/domains-account-kit/domain-bought.html` (the Renewal card: renewal deadline tile, price, card, auto-renew switch, Renew for a year; state chips "Renews on 2 Nov 2027", "Payment failed, retrying", "Auto-renew off", "Not renewable here, contact support")
- Create: `docs/superpowers/mockups/domains-account-kit/renew-confirm.html`, `renewal-card.html` (Charging, Paid, Renewing, Renewed; Payment failed with Try again and Change card; Needs your bank's approval with Authenticate; No card or address problem with its fix; Refunded), `renewal-authenticated.html` (the page the bank returns to), `renewal-emails.html` (every owner email of Decisions 4, 5 and 8 as a person reads it: subject, first line, the one link), `renewal-preview.html` (the operator preview as the CLI prints it)
- Modify: `overview.html` (a bought card's renewal chip)

- [ ] **Step 1:** Draw each screen from `docs/console-mockup-kit/shell.html` with components from `docs/console-styleguide.md`; the CLI's human output for `domains renew`, `domains auto-renew`, the `list --all` columns and `system domains renewals preview` as fenced blocks in `renewal-card.html` and `renewal-preview.html`.
- [ ] **Step 2:** UX pass at 390 px and desktop, light and dark: lead with the state (when it renews, for how much, on which card), problems as chips, little reading; `impeccable` critique and distill; fix what reads badly.
- [ ] **Step 3:** Commit `mockups: domain renewals`; post the paths on the branch discussion. Tasks 3-7 do not wait for Paul's look; Tasks 8 and 16 do unless he says go on.

### Task 2: Copy review (Luna), before any string is in a file

**Files:**
- Create: `docs/superpowers/specs/LUNA-COPY-BRIEF-DOMAINS-3.md`, then `LUNA-COPY-RESULT-DOMAINS-3.md`

- [ ] **Step 1:** Brief every string both slices need, keyed and placed (mockup path and element): the Renewal card and its chips, the confirm page, the renewal card stages, refusals (`renewing is unavailable right now`, no renewal price, unpaid registration, a renewal already under way, not ours, past the deadline), Authenticate and its return page, Change card and its return, the no-card and address blocks (r2 P1-2, P2-1, P2-3), the switch and its answers (on with the charge date and price; on now charging; off; off too late this term), every owner email, every operator alert subject and body (including the slice A rewrite of `domainExpiryCopy`, which today says "Nothing renews domains yet"), the preview's and activation's CLI lines, the CLI lines, the `docs/site/cli.md` paragraphs and the operator runbook paragraph. Facts that must stay true: the price and date named; nothing is renewed until it is paid; money taken for a renewal that does not happen is refunded in full; turning auto-renew off stops this term only before the payment; after the deadline the owner must contact support; no registrar, DNS host or payment provider names.
- [ ] **Step 2:** Run `codex exec -m gpt-6-luna -s read-only` on the brief (the house pattern in `LUNA-COPY-BRIEF-DOMAINS-1.md`). If the account refuses Luna, stop and ask Paul before using another model. Apply the result table verbatim; resolve flags with Luna, not by hand.
- [ ] **Step 3:** Commit `domains: approved renewal copy (Luna pass DOMAINS-3)`. Later tasks copy strings from the result into `*_copy.go` files and pin them in `approved_domain_renewal_copy_test.go`; a string a later task finds missing goes back to Luna first.

### Task 3: Registrar: Renew, RenewalCost and the renewal deadline (risky: per-task review, registrar spend)

**Files:**
- Modify: `internal/registrar/registrar.go`, `internal/registrar/registrar_test.go`, `internal/registrar/registrartest/fake.go`
- Modify: `internal/registrar/openprovider/client.go`, `internal/registrar/openprovider/client_test.go`; Create: `internal/registrar/openprovider/testdata/renew_*.json`, `tld_prices.json`, `domain_renewal_date.json`

**Interfaces:**
- Produces, in `registrar`:
  ```go
  type Renewal struct {
      Domain, RegistrarID string
      Years               int       // 1
      TermFrom            time.Time // the expiry this renews; the adapter refuses before sending if the registrar's differs
      Key                 string    // the renewal ID, for logs and tests (no provider key)
  }
  // Registered gains RenewBy time.Time (the registrar's renewal deadline;
  // zero when it does not say) and CanRenew bool.
  // Registrar gains:
  // Renew sends one renewal. ErrRefused: definite, nothing renewed.
  // ErrIndeterminate: it may have been sent; only Lookup decides.
  // A nil error returns the registrar's answer; the caller still confirms
  // the new expiry by Lookup before recording it.
  Renew(ctx context.Context, r Renewal) (Registered, error)
  // RenewalCost is the registrar's price to renew domain for a year.
  RenewalCost(ctx context.Context, domain string) (Money, error)
  ```
  The fake: `RenewErr` one-shot, `RenewApplies bool` (an indeterminate answer that still renewed), `LookupLag int` (Lookup keeps the old expiry for N reads after a renew), `RenewCosts map[string]Money`, `RenewBy` and `CanRenew` per domain (a domain past its `RenewBy` refuses `Renew`), a renew moves `Expires` and `RenewBy` by a year, `Calls` gains `"renew:<d>"`.
- Openprovider (`/v1`, the facts above): `Renew` sends `POST /domains/{id}/renew` with `domain`, `id` and `period` 1, and joins `sends()` and `refusalKind()`, so after send anything but a documented refusal read whole is `ErrIndeterminate`; a `Lookup` first refuses (`ErrRefused`, nothing sent) when the ID or expiry no longer match, `can_renew` is false or `renewal_date` has passed. `Lookup` maps `renewal_date` to `RenewBy` and `can_renew` to `CanRenew`, and keeps reading `expiration_date` as `Expires` (what the registration records and the renewal compares; this plan does not change that meaning). `RenewalCost` reads `/domains/prices` with the renew operation, as `CheckTransfer` reads the transfer price (`client.go:656`). No restore call.

- [ ] **Step 1: Write failing tests:** `TestFakeRenewMovesExpiryAndLookupLags`, `TestRenewSendsIDAndPeriod`, `TestRenewTimeoutIsIndeterminate`, `TestRenewDocumentedRefusalIsRefused`, `TestRenewRefusesStaleTermOrPastDeadlineBeforeSending` (no POST), `TestRenewalCostParsesPrice`, `TestLookupReadsRenewalDateAndCanRenew`.
- [ ] **Step 2: Run** `go test ./internal/registrar/... -run 'Renew|LookupReadsRenewalDate'`; expect FAIL.
- [ ] **Step 3: Implement.** Every `registrar.Registrar` implementation compiles (`git grep -n 'registrar.Registrar' -- '*.go'`).
- [ ] **Step 4: Run**; expect PASS.
- [ ] **Step 5: Commit** `registrar: renew, renewal cost and the renewal deadline (Openprovider /v1)`.
- [ ] **Step 6: Astra task review** (external API mapping, indeterminate after send).

### Task 4: Billing: off-session PaymentIntent charges with Stripe Tax, and the card on file (risky: per-task review, billing)

**Files:**
- Modify: `internal/billing/billing.go` (Provider near `:349`, `Result` at `:288`, the `Prepared` kinds at `:260`), `internal/billing/billingtest/fake.go`
- Create: `internal/billingstripe/offsession.go`, `internal/billingstripe/offsession_test.go`; Modify: `internal/billingstripe/prepared.go` (Send dispatch)

**Interfaces:**
- Produces, in `billing`:
  ```go
  type TaxQuote struct { Calculation string; Amount, Tax, Total int64; Currency string } // Total = what the PaymentIntent charges
  type Card struct { ID, Brand, Last4 string; ExpMonth, ExpYear int }
  type ChargeRequest struct {
      AccountSqid, Customer string
      Tax           TaxQuote // Total is the amount; Calculation is linked
      Description   string   // statement and receipt line, e.g. "example.com, one year"
      Reference     string   // our renewal ID, metadata[renewal]
      Attempt       int      // metadata[attempt]: the creation attempt, 1 or more; confirmations never write it (r3 4)
      PaymentMethod string   // Card.ID, required
  }
  type IntentInfo struct {
      ID, Status, Customer string // Status: succeeded, processing, requires_payment_method, requires_action, canceled
      Reference string; Attempt int // from metadata: the renewal and its creation attempt
      Amount, Received int64; Currency string
      Decline string // neutral: "declined", "authentication_required", "insufficient_funds", "expired_card", ""
      TaxCalculation string // metadata[tax_calculation]
      NextActionURL string  // redirect_to_url.url while requires_action; never stored, logged or printed, only used as the 303 Location
  }
  // PreparedOffSessionCharge and PreparedConfirmCharge join the kinds.
  // Provider gains:
  TaxQuote(ctx context.Context, customer, currency string, amount int64, reference string) (TaxQuote, error) // writes nothing; ErrTaxLocation when the customer's address cannot be taxed
  PrepareOffSessionCharge(req ChargeRequest, key string) (Prepared, error)                     // create with confirm=true, off_session=true, hooks[inputs][tax][calculation]
  PrepareConfirmCharge(intent string, paymentMethod string, key string) (Prepared, error)      // a retry on the same PaymentIntent, off_session=true
  PrepareUpdateCharge(intent string, tax TaxQuote, key string) (Prepared, error)                // amount, the calculation hook and metadata[tax_calculation] (r2 P2-4)
  PrepareAuthenticateCharge(intent, paymentMethod, returnURL, key string) (Prepared, error)     // on-session confirm with return_url, no off_session (r2 P1-2)
  SetupCheckoutCard(ctx context.Context, sessionID string) (Card, string /*customer*/, bool /*complete*/, error) // the card a completed setup Checkout saved (r2 P2-1)
  Intent(ctx context.Context, id string) (IntentInfo, error)                                  // ErrNotFound when absent
  CustomerIntents(ctx context.Context, customer string, createdAfter time.Time) ([]IntentInfo, error) // exhaustive; ErrIncomplete past MaxListPages
  CardOnFile(ctx context.Context, customer, preferred string) (Card, bool /*preferred used*/, bool /*found*/, error) // Decision 3: preferred (the account's renewal card) is read and used only when it is a card attached to customer; else the default, then the newest card (r3 1)
  // Result gains: Intent *IntentInfo
  ```
  A declined create or confirm is `ErrPaymentFailed` (definite: the PaymentIntent exists and is retryable), and `Send` returns `Result.Intent` beside it, read from the 402 body's `error.payment_intent` (ID, status, metadata) after checking its ID shape. For a create, its metadata must name this request's renewal and creation attempt; a 402 without a matching one is returned with no intent, and the engine discovers it by the list at once (r2 P2-6). For a confirm or authenticate, its ID must equal the PaymentIntent the request names, and a 402 without it, or a lost answer, is settled by reading that ID (r3 4); everything else goes through the existing `classify` (`prepared.go`), so a lost answer is `ErrNoResponse`/`ErrIndeterminate`, never a decline. The existing `PrepareCancelPayment` and `PrepareRefund` are used unchanged. The fake: PaymentIntents with scripted create and confirm outcomes (succeeded, declined, `requires_action`, a lost answer that applied or did not), the list, a card per customer, tax quotes, and the refund lifecycle it already has; it never applies a customer balance.

- [ ] **Step 0: Check the pinned API version.** In Stripe test mode, with Paul's test key on dev (no production change), confirm that `2025-02-24.acacia` accepts `hooks[inputs][tax][calculation]` on create and confirm. If it does not, stop and ask Paul: the choices are moving the pin (a change to every billing shape, its own plan) or the custom integration (`create_from_calculation` with the renewal ID as its unique `reference`, and `create_reversal` on refund), which adds two writes to recover.
- [ ] **Step 1: Write failing tests:** `TestOffSessionChargeFormLinksTaxAndNamesCard` (decoded form: amount = total, `confirm`, `off_session`, `payment_method`, the calculation hook, metadata), `TestConfirmChargeNamesItsCardAndKey`, `TestChargeDeclinedIsPaymentFailed`, `TestChargeAuthenticationRequiredReadsAsDecline`, `TestChargeLostAnswerIsIndeterminate`, `TestCustomerIntentsIsExhaustiveAndParsesMetadata`, `TestTaxQuoteWritesNothingAndReadsTotal`, `TestTaxQuoteLocationError`, `TestCardOnFilePrefersInvoiceDefaultThenNewestCard`, `TestCardOnFileUsesPreferredOnlyWhenAttached` (preferred attached: used; detached, another customer's or not a card: falls back and says so) (r3 1), `TestFakeOffSessionLifecycle`, `TestChargeRequestStringRedacted`, `TestDeclined402KeepsItsPaymentIntent` (a real 402-shaped body; a mismatched metadata is dropped) (r2 P2-6), `TestDeclined402OnConfirmMatchesByID` (a second decline of the same PaymentIntent, whose metadata still names creation attempt 1, is kept; another ID is dropped) (r3 4), `TestUpdateChargeSendsAmountAndCalculation` (r2 P2-4), `TestAuthenticateChargeIsOnSessionWithReturnURL` and `TestNextActionURLNeverInStringOrLog` (r2 P1-2), `TestSetupCheckoutCardReadsTheSavedCard` (r2 P2-1).
- [ ] **Step 2: Run** `go test ./internal/billing/... ./internal/billingstripe/ -run 'OffSession|ConfirmCharge|Charge|CustomerIntents|TaxQuote|CardOnFile'`; expect FAIL.
- [ ] **Step 3: Implement.** Every `billing.Provider` implementation compiles (`git grep -n 'billing.Provider' -- '*.go'`).
- [ ] **Step 4: Run**; expect PASS; `go vet ./internal/billing/... ./internal/billingstripe/ ./internal/console/`.
- [ ] **Step 5: Commit** `billing: off-session charges with Stripe Tax, and the card on file`.
- [ ] **Step 6: Astra task review** (billing).

### Task 5: Catalog: renewal quotes

**Files:**
- Modify: `internal/domainreg/catalog.go`, `internal/domainreg/catalog_test.go`

**Interfaces:**
- Produces: `func (c *Catalog) QuoteRenewal(domain, currency string, cost registrar.Money) (Quote, bool /*above ceiling*/, error)`: the TLD's `Renew` price in `currency` (`ErrTLDNotOffered` when the TLD or the currency has none); `above` true when `cost` exceeds `MaxCost` or its currency differs, never an error (§6.2: renewals are never blocked on margin).

- [ ] **Step 1: Write failing tests:** `TestQuoteRenewalUsesRenewPrice`, `TestQuoteRenewalAboveCeilingNeverRefuses`, `TestQuoteRenewalMissingCurrency`.
- [ ] **Step 2: Run** `go test ./internal/domainreg/ -run QuoteRenewal`; expect FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run**; expect PASS.
- [ ] **Step 5: Commit** `domainreg: renewal quotes`.

### Task 6: Store: renewals, deadlines, per-term notices and alerts (risky: per-task review, production storage)

**Files:**
- Create: `internal/console/domainrenewstore.go`, `internal/console/domainrenewstore_test.go`, `internal/console/domainrenew_facts.go` (the outcome enums and `renewFacts` exactly as Task 7 declares them, each stored as a stable string as `domaintransfer_facts.go` does, no logic)
- Modify: `internal/console/domainstore.go` (migration chain, `DomainRegistration`, `RegistrationsExpiringBefore`, `MarkExpiryAlerted`, `DomainObligations`), `internal/console/store_gate.go:250`, `internal/console/billingpayments_store.go:83` (`matchPayment`), `internal/console/billingwebhook.go` (nudge)

**Interfaces:**
- Produces:
  ```go
  type RenewalTrigger string // "auto", "manual"
  type RenewalState string
  const (
      RenewalChecking  RenewalState = "checking"  // created; Lookup, balance and price not yet passed
      RenewalCharging  RenewalState = "charging"  // an attempt prepared, sent, declined or unknown: nothing kept yet
      RenewalRenewing  RenewalState = "renewing"  // paid; Renew sent or about to be
      RenewalRefunding RenewalState = "refunding" // the registrar refused or an operator said not renewed
      RenewalRenewed   RenewalState = "renewed"   // terminal
      RenewalFailed    RenewalState = "failed"    // terminal; Reason: auto_renew_off, deactivated, unpaid, not_ours, not_renewable, already_renewed, refused, cancelled, refunded_outside
  )
  type DomainRenewal struct {
      ID string // "rn_" + 16 random hex
      Domain, RegistrarID string; AccountID int64
      TermFrom, RenewBy time.Time; Trigger RenewalTrigger
      State RenewalState; Reason string
      Currency string; Amount int64
      PaymentIntent string
      renewalDetails // Principal, Facts, Attempts (each: number, kind (create, confirm, authenticate), key, the stored request, card, PayUntil, FirstSentAt, Ended), TaxUpdate (its stored request and calculation), RefundPrepared, NextReadAt, NextPayAt, Owed and Delivery (notices)
      Revision int64; CreatedAt, UpdatedAt time.Time
  }
  func (s *Store) CreateDomainRenewal(ctx context.Context, r DomainRenewal) error // ErrRenewalLive; ErrRenewalTermTaken
  func (s *Store) DomainRenewal(ctx context.Context, id string) (*DomainRenewal, error)
  // MoveDomainRenewal is a CAS on revision. With guard.AutoRenew the UPDATE
  // also needs auto_renew = 1; with guard.Activated it also needs the
  // activation gate on (Task 12). ErrRenewalMoved when either fails.
  func (s *Store) MoveDomainRenewal(ctx context.Context, before DomainRenewal, to RenewalState, set func(*DomainRenewal), guard renewGuard) error
  func (s *Store) LiveDomainRenewals(ctx context.Context) ([]DomainRenewal, error)
  func (s *Store) RenewalsOwingNotices(ctx context.Context) ([]DomainRenewal, error)
  func (s *Store) LiveRenewalFor(ctx context.Context, accountID int64, domain string) (*DomainRenewal, error)
  func (s *Store) AdvanceRegistrationExpiry(ctx context.Context, domain, registrarID string, from, to, renewBy time.Time) (bool, error) // CAS on expires_at = from; to > from
  func (s *Store) SetRegistrationRenewBy(ctx context.Context, domain, registrarID string, renewBy time.Time, canRenew bool) error
  func (s *Store) SetAutoRenew(ctx context.Context, accountID int64, domain string, on bool) (DomainRegistration, error)
  func (s *Store) SetRenewalTerm(ctx context.Context, domain string, term int64, set func(*renewalTermState)) error // CAS on the stored term
  // DomainRegistration gains RenewBy time.Time, CanRenew bool, Term
  // renewalTermState {Term int64 (the expiry it is for), NoticeAt time.Time,
  // InPerson bool, Price int64, Currency string, Sent map[string]time.Time}
  // and ExpiryAlertedFor int64 (the expiry the operator was alerted for).
  ```
  Schema: `CREATE TABLE domain_renewals (...)`; `CREATE UNIQUE INDEX domain_renewals_live ON domain_renewals(domain) WHERE state NOT IN ('renewed','failed')`; `CREATE UNIQUE INDEX domain_renewals_auto_term ON domain_renewals(domain, registrar_id, term_from) WHERE trigger = 'auto'` (r1 P1-2: one automatic renewal per registration and term, in any state); `ALTER TABLE domain_registrations ADD COLUMN renew_by INTEGER NOT NULL DEFAULT 0`, `ADD COLUMN can_renew INTEGER NOT NULL DEFAULT 1`, `ADD COLUMN renewal TEXT NOT NULL DEFAULT '{}'` and `ADD COLUMN expiry_alerted_for INTEGER NOT NULL DEFAULT 0`, then a one-time backfill (recorded in `domain_meta`) setting `expiry_alerted_for = expires_at` where `expiry_alerted_at > 0`, so no registration is alerted twice for one expiry. `RegistrationsExpiringBefore` selects `expiry_alerted_for != expires_at` (per term: `expiry_alerted_at` alone would never alert a renewed domain again). `CreateDomainRenewal` refuses, in its transaction, a manual renewal of a term that has a live renewal or one that kept a payment (`renewed`), and an automatic one of a term that has any automatic one (`ErrRenewalTermTaken`). `DomainObligations` adds live renewals (a renewal holding money blocks account deletion). `matchPayment` also looks up `domain_renewals.payment_intent`, so the money record files a renewal as `domain`. `ClassifyRenewalPayments(tx, renewalID, paymentIntent)` runs in the same transaction as the move that adopts a PaymentIntent (from the create's answer, a read, a 402 body or the list): every `billing_payments` row of that PaymentIntent, whatever its `account_id`, and the refunds and reversals of its charge, take the renewal's account, reason `domain` (a reversal or failed payment keeps its reason), the domain as detail and the inferred tax, as `matchPayment` and `inheritRefundTax` would have set them (r2 P2-5). The account's renewal card is a `domain_meta` row per account (`renewal_card:<account>` = payment method ID, set time), written only by Change card's completion (r2 P2-1). The webhook's `EventPayment` branch nudges the purchase pass when the charge's PaymentIntent is a live renewal's.

- [ ] **Step 1: Write failing tests:** `TestOneLiveRenewalPerDomain`, `TestOneAutomaticRenewalPerTermEvenAfterFailure`, `TestManualRenewalAfterRefundedAutomatic`, `TestMoveRenewalGuardAutoRenewAndGate` (with either off the move fails and nothing changes), `TestAdvanceRegistrationExpiryIsCAS` (replay is a no-op; never backwards), `TestRegistrationsExpiringBeforeIsPerTerm` (alerted for the old expiry, renewed, alerted again for the new), `TestMigrateRenewalsBackfillsAlertedFor` (idempotent, twice), `TestDomainObligationsCountsLiveRenewal`, `TestMatchPaymentFilesRenewalAsDomain`, `TestWebhookPaymentNudgesLiveRenewal`, `TestStoreGateClassifiesDomainRenewals`, `TestRenewalDetailsUnknownOutcomeFailsTheRead`, `TestClassifyRenewalPaymentsFixesPaymentsRecordedBeforeAdoption` (the webhook records the charge and a refund against the customer's account first; adoption reclassifies both) (r2 P2-5), `TestRenewalCardRoundTrip`.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'Renewal|AdvanceRegistrationExpiry|RegistrationsExpiringBefore|MigrateRenewals|DomainObligationsCountsLiveRenewal|MatchPaymentFilesRenewal|WebhookPaymentNudges|StoreGate'`; expect FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run**; expect PASS; also `-run 'StoreGate|ClaimSQL|SavedContact|MigrateDomains|ExpiryPass'`.
- [ ] **Step 5: Commit** `console: domain renewals, deadlines, per-term notices and alerts in the store`.
- [ ] **Step 6: Astra task review** (production storage, the money record).

### Task 7: The renewal engine (risky: per-task review, billing and termination)

**Files:**
- Create: `internal/console/domainrenew_decide.go`, `internal/console/domainrenew_decide_test.go` (table and simulation), `internal/console/domainrenew.go`, `internal/console/domainrenew_test.go`, `internal/console/domainrenew_notices.go`, `internal/console/domainrenew_copy.go` (approved strings from Task 2), `internal/console/domainrenew_resolve.go`, `internal/console/domainrenew_resolve_test.go`
- Modify: `internal/console/domainbuy.go` (`domainPurchasePass` also advances `LiveDomainRenewals` and runs the renewal notices pass, each in its own error slot), `internal/console/routedecls.go` and the registers (the resolve door)

**Interfaces:**
- Consumes: Tasks 3-6; `alertOperator`; `ownerNoticeErr` (`domainpurchase_shared.go:306`); `holdBilling`, `providerNow`, `sendPreparedLocked` and `recoveryEligible` (`billinghold.go`, `billingops.go:403`), as card setup sends (`billingcard.go`); the transfer refund rules (`refundTransfer`, `gatherTransferRefund`: persist the attempt's `Prepared` before its first send, find a lost one by listing refunds tagged with this renewal ID and attempt, adopt before resending) and the transfer notices shape (`domaintransfer_notices.go`). Copy those rules; factor shared helpers out of the transfer files only if `TestDecideTransferSimulation` and every transfer test pass unchanged.
- **The settlement function** (`domainrenew_decide.go`, pure, no I/O; every name prefixed `renew`, r1 P1-6):
  ```go
  type renewPreflight int // renewPreNone, renewPreOurs (expiry == TermFrom, CanRenew, before RenewBy), renewPreAlreadyRenewed (registrar expiry > TermFrom), renewPreNotOurs, renewPreNotRenewable (CanRenew false or past RenewBy), renewPreShort (balance below the cost), renewPreNoPrice
  type renewPayment int   // renewPayNone (no attempt prepared), renewPayPrepared (stored, not yet sent), renewPayBlocked (no card or an untaxable address; BlockReason says which, r2 P2-3), renewPaySent (sent, answer not read), renewPayDeclined, renewPayNeedsAction, renewPayProcessing, renewPaySucceeded, renewPayCancelled, renewPayLost (sent, past the resend window, not yet found by the list)
  type renewRegistrar int // renewRegNotSent, renewRegUnknown (sent, Lookup still shows TermFrom or cannot read), renewRegRenewed (Lookup expiry > TermFrom), renewRegRefused (definite refusal, Lookup still shows TermFrom)
  // refundOutcome (fNone, fPending, fSucceeded, fFailed) is reused from domaintransfer_facts.go: same meaning.
  type renewFacts struct {
      Trigger RenewalTrigger; AutoRenew, Activated bool
      Preflight renewPreflight
      Payment renewPayment; BlockReason string; Attempt int; AttemptFirstSent time.Time; AttemptPayUntil time.Time; NextPayAt time.Time; HasIntent bool
      Registrar renewRegistrar; Renewed *registrar.Registered; RenewSentAt time.Time
      Refund refundOutcome; RefundAttempt int; RefundID string
      Resolution string // operator: "", "renewed", "not_renewed", "refunded_outside"
      Owed, Alerts map[string]time.Time
      Now, ProviderNow, ChargeAt, PayUntil, TermFrom, RenewBy, CreatedAt time.Time
  }
  type renewAction int // renewWait, renewPreflightRead, renewPrepareAttempt, renewUpdateTax, renewSendAttempt, renewEndUnsent, renewDiscover, renewCancel, renewSendRenew, renewRecordRenewed, renewCreateRefund, renewFinish
  type renewDecision struct { Action renewAction; Terminal RenewalState; Reason string; Owe []string /* notices this move makes due */ }
  func decideRenewal(f renewFacts) renewDecision
  ```
  Decision table (exhaustive over the enums; anything not listed is `renewWait`):
  - **Deadline first (r3 2):** at or after `PayUntil` with no succeeded payment, whatever the preflight outcome (holds included): an attempt that may have been sent is reconciled first (a read, or the list for a lost create); a PaymentIntent known unpaid is `renewCancel`led; otherwise `renewFinish` without a cancel. Either way failed `unpaid` (automatic) or `cancelled` (manual), owing the not-renewed notice. Every row below applies only before `PayUntil` or once a payment has succeeded.
  - **Before money:** `renewPreNone` → `renewPreflightRead`. `renewPreNotOurs`/`renewPreNotRenewable` → `renewFinish` failed (`not_ours`/`not_renewable`), owing the owner and operator notices. `renewPreAlreadyRenewed` → `renewRecordRenewed` with the registrar's expiry, then failed `already_renewed`, owing an operator alert (no charge). `renewPreShort`/`renewPreNoPrice` before `PayUntil` → wait, the operator alert owed daily and at 10 and 4 days before `RenewBy`; preflight again at the next pay time (at `PayUntil` the deadline rule ends it, r3 2). `renewPreOurs`: automatic with `!AutoRenew` or `!Activated` and no attempt sent → `renewFinish` failed (`auto_renew_off`/`deactivated`), nothing taken; `renewPayNone` at or after `ChargeAt` and before `PayUntil` → `renewPrepareAttempt` (a fresh tax quote, the card on file, a new attempt number, the `Prepared` stored with its key); `renewPayPrepared` before `AttemptPayUntil` → `renewUpdateTax` when its fresh calculation differs from the PaymentIntent's (r2 P2-4), else `renewSendAttempt` through `sendRenewalCharge` (the move recording the send carries the auto-renew and gate guard); `renewPayPrepared` at or after `AttemptPayUntil` → `renewEndUnsent`, then, with `HasIntent`, `renewCancel`, else `renewFinish` (r2 P1-1); `renewPayBlocked` → the owner notice owed on the decline schedule (and an operator alert for `tax_location`); before `PayUntil`, a new preparation at the next pay time or the owner's Try again; at or after it, `renewCancel` only with `HasIntent`, then failed (`unpaid` or `cancelled`) (r2 P2-3); `renewPayNone` at or after `PayUntil` → failed (`unpaid` or `cancelled`), nothing taken.
  - **An attempt in flight:** `renewPaySent` within the resend window → wait for the read, then resend verbatim only through `sendRenewalCharge` (which also needs `recoveryEligible` and the attempt's `PayUntil` not reached; past it, the read or the list decides); `renewPayLost` → `renewDiscover` (list the customer's PaymentIntents from `AttemptFirstSent - 1 h`, match renewal and creation attempt (only a create is ever discovered; a confirm or authenticate with a lost answer is read by the adopted PaymentIntent's ID, r3 4); one found is adopted and read; none in a full list means never created, and the next decision prepares attempt + 1). `renewPayProcessing` → wait.
  - **Declined:** `renewPayDeclined`/`renewPayNeedsAction` → owner notice owed at the first decline, and at 10 and 4 days before `RenewBy` (once each); at `NextPayAt` while before `PayUntil`, `renewPrepareAttempt` (a confirm on the same PaymentIntent naming the card on file now); `renewPayNeedsAction` also offers the owner Authenticate, an attempt of kind authenticate sent through the same guard (r2 P1-2); at or after `PayUntil`, or automatic with `!AutoRenew` or `!Activated`, `renewCancel`, then failed (`unpaid`, `cancelled`, `auto_renew_off` or `deactivated`), owing the not-renewed notice.
  - `renewPayCancelled` with `renewRegNotSent` → `renewFinish` with the reason recorded at the cancel (nothing taken).
  - **Paid:** `renewPaySucceeded` + `renewRegNotSent` → `renewSendRenew` (whatever the switch, the gate, the window or the clock say). `renewPaySucceeded` + `renewRegUnknown` → wait, operator alerts owed at 1 h, 24 h, then daily after `RenewSentAt`; never `renewSendRenew` again; `Resolution` "renewed" reads as `renewRegRenewed` only with a `Lookup` agreeing, "not_renewed" as `renewRegRefused`. `renewPaySucceeded` + `renewRegRenewed` → `renewRecordRenewed`, then `renewFinish` renewed, owing the owner's renewed notice. `renewPaySucceeded` + `renewRegRefused`: `fNone`/`fFailed` → `renewCreateRefund` (a new attempt after a failure, owing an alert); `fPending` → wait; `fSucceeded` → `renewFinish` failed `refused`, owing owner and operator notices. `Resolution` "refunded_outside" → `renewFinish` failed `refunded_outside`.
  Invariants, asserted by `TestDecideRenewalSimulation` (randomized: 10,000 runs of random registrar, `Lookup` lag, balance, tax, create, confirm, card changes, toggle, gate and refund answers, lost answers, provider-time jumps past the resend window, and a crash after any step, replayed through the real engine over the fakes, the schedule pass (Task 14) and a fresh `Server` on restart; the seed printed on failure) (r1 P2-3):
  - R1 `Renew` is called only after the PaymentIntent reads `succeeded`, and at most once per renewal.
  - R2 for each registration and term, at most one succeeded payment is kept; every other succeeded payment for that term was refunded in full.
  - R3 `renewed` ⇒ a succeeded payment, and the recorded expiry is the registrar's from `Lookup` and later than `TermFrom`.
  - R4 `failed` ⇒ no succeeded payment, or a refund of the full received amount and currency succeeded, or an operator recorded `refunded_outside`.
  - R5 a create or confirm for an automatic renewal is recorded only in a move that saw `auto_renew = 1` and the gate on, and no stored request is resent outside `recoveryEligible`.
  - R6 `expires_at` only moves forward, only from `TermFrom`.
  - R7 definite outcomes are sticky (`renewRegRenewed`, `renewRegRefused`, `renewPaySucceeded`, `renewPayCancelled` are never replaced by an unknown or an older read).
  - R8 the renewal stays live, holding its domain's unique index and counted by `DomainObligations`, until terminal; the schedule never creates a second automatic renewal for a term.
  - R9 notices: every owed notice is delivered at least once, or given up on by the notices rules with the operator's drop alert owed; a recipient whose delivery is recorded never gets it again.
  - R10 progress (r2 P2-2), under these assumptions: provider and registrar answers become definite and stable after some step, and the simulated operator resolves any renewal still `renewRegUnknown` 7 days after `RenewSentAt`. When a pass only waits, the simulation moves the clock to the next scheduled event (the next pay, read, alert, `PayUntil`, `ChargeAt` or resolution time). Then every renewal is terminal within 20 settling passes (passes that act, not passes that wait) after the last injected failure.
  - R10b elapsed time, a separate assertion: every renewal is terminal by the latest of its `PayUntil`, `RenewSentAt + 7 days` and the last injected failure, plus one day.
  - R11 deadline (r2 P1-1): the fake provider records every renewal charge send (create, confirm, authenticate) with its attempt; none is at or after that attempt's `PayUntil` by either clock, and every send passed through `sendRenewalCharge` (a counter the fake checks against the guard's own).
- **The engine** (`domainrenew.go`), one pass per live renewal, the transfer shape: gather facts (preflight `Lookup`, `Balance`, `RenewalCost` with `QuoteRenewal`'s ceiling flag alerting the operator once; the PaymentIntent read when due; `Lookup` after `Renew` on its schedule; the refund read), call `decideRenewal`, perform the one action, record facts, the result and any owed notices in one CAS move. `renewSendRenew` moves to `renewing` with `RenewSentAt` first, then calls `Renew` (a crash after the move is `renewRegUnknown`); every create, confirm and authenticate send goes through `sendRenewalCharge` (`domainrenew_send.go`, below); a definite `ErrRefused` is recorded as `renewRegRefused` only once a `Lookup` still shows `TermFrom`. The PaymentIntent ID is recorded from the create's answer, a read or the list, before anything else uses it. Whatever a send answers, the next pass's reads, not the send's reply, decide what happened. Notices are delivered after the pass by `domainrenew_notices.go`, and for ended renewals by its notices pass (r1 P2-2).
- **The deadline guard (Paul's ruling, r2 P1-1)** (`domainrenew_send.go`):
  ```go
  // sendRenewalCharge is the only code that sends a renewal charge.
  func (s *Server) sendRenewalCharge(ctx context.Context, h billingHold, r *DomainRenewal, attempt int) (renewSendResult, error)
  ```
  It reloads the renewal (CAS on revision) and reads provider time (`providerNow`). At or past the attempt's `PayUntil` by our clock or the provider's, it sends nothing: an attempt with no `FirstSentAt` is ended unsent in a move; one with `FirstSentAt` is marked for reconciliation, and the next pass reads the PaymentIntent (or lists them) before deciding. Otherwise it records `FirstSentAt` (first send, in the move carrying the auto-renew and gate guard for an automatic renewal) or checks `recoveryEligible` (resend), then sends the stored request verbatim. The stored request is an unexported `renewalChargeRequest` whose only unwrap is inside this function. `TestOnlyTheDeadlineGuardSendsRenewalCharges` parses every non-test Go file of the module and fails when `PrepareOffSessionCharge`, `PrepareConfirmCharge` or `PrepareAuthenticateCharge` is referenced outside `domainrenew_send.go` (their declarations in `billing`, `billingstripe` and `billingtest` aside), when `renewalChargeRequest` is unwrapped outside `sendRenewalCharge`, or when `domainrenew_send.go` calls `Send` outside it.
- **Operator resolve door:** `POST /api/cli/system/domains/renewals/{id}/resolve` `{"outcome":"renewed"|"not_renewed"|"refunded_outside","note"}`, `apiSystemOperator`, service-closed, audited, `gateNoHostClaim`; only for a renewal that is paid with `renewRegUnknown` (or, for `refunded_outside`, refunding); "renewed" needs `Lookup` to show an expiry later than `TermFrom`. As `handleAPITransferResolve` (`domaintransfer_resolve.go`), and joining the same registers.

- [ ] **Step 1: Write failing tests:** `TestDecideRenewalTable` (every row above), `TestDecideRenewalSimulation` (R1-R10), and on a renewal fixture beside `newPurchaseFixture`: `TestRenewalHappyPathRecordsRegistrarExpiry` (one PaymentIntent, tax linked, one renew, expiry from `Lookup`, owner notified), `TestRenewalDeclinedUntilDeadlineCancelsAndFails`, `TestRenewalDeclinedThenNewCardRetrySucceeds` (r1 P2-1: decline, a card added, Try again confirms with the new card; the stored first attempt is unchanged), `TestRenewalNeedsActionAsksForCardAgain`, `TestRenewalLostCreatePastRetentionIsDiscovered` (crash after the create, restart 48 h later in provider time: no resend, the list adopts it), `TestRenewalLostCreateNeverExecutedPreparesNextAttempt`, `TestRenewalLostRenewAnswerSettledByLookup` (with `LookupLag`), `TestRenewalOperatorNotRenewedRefunds`, `TestRenewalRefusedRefundsInFull`, `TestRenewalNotOursOrPastDeadlineChargesNothing`, `TestRenewalAlreadyRenewedAdoptsWithoutCharge`, `TestRenewalBalanceShortHoldsAndAlerts`, `TestRenewalCostAboveCeilingAlertsAndRenews`, `TestRenewalLostPayAnswerNeverReadAsDecline`, `TestRenewalRefundSurvivesCrashPastKeyRetention`, `TestRenewalResumesAfterRestartWithoutSecondChargeOrRenew`, `TestRenewalTerminalNoticeSurvivesCrashAndDeliveryFailure` (r1 P2-2), `TestOnlyTheDeadlineGuardSendsRenewalCharges` and `TestRenewalRestartAcrossPayUntil` (prepared but unsent create and confirm, and sent but unread ones, each with a restart after `PayUntil`: the unsent end without a send, the sent reconcile by a read first) (r2 P1-1), `TestRenewalAuthenticateCompletesOneCharge` (decline with `authentication_required`, Authenticate, the fake completes authentication: exactly one succeeded charge; a cancel at `PayUntil` after an unfinished authentication leaves none) (r2 P1-2), `TestRenewalNoCardAndTaxLocationBlockThenRecover` (blocked, notified, Change card or an address fix, Try again, paid; and blocked until `PayUntil`: ended, no cancel without a PaymentIntent) (r2 P2-3), `TestRenewalRetryUpdatesTaxBeforeConfirm` (the address changes between attempts; the update lands before the confirm; a lost update answer is settled by a read) (r2 P2-4), `TestRenewalDeclinedCreateAdoptsIntentFrom402` (r2 P2-6), `TestRenewalHeldPastPayUntilEnds` (balance short, and no catalog price, each held through `PayUntil` with a restart across it: ended `unpaid` without a send; with a PaymentIntent from an earlier attempt, cancelled first) (r3 2), `TestRenewalConsecutiveDeclinesKeepTheIntent` (three declines on one PaymentIntent, each confirm its own key and attempt number, the intent kept throughout) and `TestRenewalLostConfirmAnswerReadByID` (no list, no new create) (r3 4), `TestRenewResolveOnlyForUnknownAndAudited` (system operator allowed; an account owner, an ops-account owner not on the list and a service principal refused).
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestDecideRenewal|TestRenewal|TestRenewResolve'`; expect FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** the same plus `-run 'TestDecideTransfer|TestTransfer|TestPurchase|TestStart'` (purchases and transfers unchanged); expect PASS.
- [ ] **Step 5: Commit** `console: domain renewal engine (charge, renew, record, refund)`.
- [ ] **Step 6: Astra and Fable task review** (money flow, termination of every path).

### Task 8: Manual renewal: the operation, its doors and the renewal card (risky: per-task review, security gates)

**Files:**
- Create: `internal/console/domainrenew_start.go`, `internal/console/apidomainrenew.go`, `internal/console/apidomainrenew_test.go`, `internal/console/accountdomainrenew.go`, `internal/console/accountdomainrenew_test.go`, `internal/console/templates/account_domain_renew.html`, `internal/console/templates/account_domain_renewal.html`
- Modify: `internal/console/accountdomainspage.go` (the Renewal card on a bought domain's page, its header comment), `internal/console/templates/account_domain.html`, `internal/console/accountdomains_copy.go`, `internal/console/routedecls.go` and the registers, `parity/parity.tsv`, `internal/console/perfwalk_test.go` and `internal/console/testdata/perf-budgets.txt` (the confirm page, fakes seeded, no network)

**Interfaces:**
- Produces the operation every door calls:
  ```go
  type renewalActor struct { Principal string; Via string /* "console", "cli"; a later service door adds its own */ }
  type renewalQuote struct { Domain string; Expires, RenewBy time.Time; Price int64; Currency string; Card *billing.Card; AutoRenew bool; Live *DomainRenewal }
  func (s *Server) quoteDomainRenewal(ctx context.Context, acct *Account, domain string) (renewalQuote, *doorRefusal)
  func (s *Server) startDomainRenewal(ctx context.Context, acct *Account, domain string, confirmed renewalQuote, actor renewalActor) (*DomainRenewal, *doorRefusal)
  func (s *Server) retryDomainRenewal(ctx context.Context, acct *Account, id string, actor renewalActor) (*DomainRenewal, *doorRefusal) // Try again: the next attempt now, with the card on file now; only while declined or blocked and before PayUntil
  type renewAuthOutcome struct { Kind string /* "redirect", "succeeded", "processing", "declined", "done_already" */; URL string /* set only for "redirect" */ } // r3 3
  func (s *Server) authenticateDomainRenewal(ctx context.Context, acct *Account, id string, actor renewalActor) (renewAuthOutcome, *doorRefusal) // r2 P1-2: only while the payment needs action and before PayUntil; prepares an authenticate attempt and sends it through sendRenewalCharge
  func (s *Server) startRenewalCardChange(ctx context.Context, acct *Account, id string) (string /*setup Checkout*/, *doorRefusal)       // r2 P2-1
  func (s *Server) finishRenewalCardChange(ctx context.Context, acct *Account, id, session string) *doorRefusal                          // records the account's renewal card, clears the card cache
  ```
  Refusals, all before any charge: `domainPurchaseReady` false (404, door absent); not a registration of this account (404, byte-identical to unknown); an `unpaid` registration; a live renewal (its card's address instead); a term already renewed; past `RenewBy - 1 h` or `CanRenew` false (contact support); no catalog price; the registrar balance short (`renewing is unavailable right now` + operator alert, as buying refuses); a price changed since the quote (Plan 1's `price_changed`). A manual renewal is created with trigger `manual`, `TermFrom` = the registration's expiry, the quoted price, and audited with the actor (`auditAccount`). Manual renewal needs no activation (r1 P1-5 gates only what happens without a person).
- Routes (owners; persons only; `Allow: svcrole.Set{}`; `gateNoHostClaim`):
  - API: `POST /api/cli/accounts/{account}/domains/renewals/check {"name"}` → `{"domain","expires","renew_by","price","currency","card":{"brand","last4"}|null,"auto_renew","renewal":{"id","state"}|null}`; `POST /api/cli/accounts/{account}/domains/renewals {"name","price","currency"}` → `{"id","state","renewal_url"}`; `GET /api/cli/accounts/{account}/domains/renewals/{id}` → `{"id","domain","state","reason","expires","renewal_url"}` (nudges the pass; another account's ID 404s as unknown); `POST /api/cli/accounts/{account}/domains/renewals/{id}/retry`.
  - Browser: `GET /a/{sqid}/domains/renew/{domain}` the confirm page (Task 1 mockup); `POST /a/{sqid}/domains/renew/{domain}` (CSRF, `requireFreshAuth` last) → 303 to the card; `GET /a/{sqid}/domains/renewals/{id}` the renewal card, polling `GET .../renewals/{id}/status`; `POST /a/{sqid}/domains/renewals/{id}/retry` (CSRF, `requireFreshAuth` last).
  - Authenticate (r2 P1-2): `POST /a/{sqid}/domains/renewals/{id}/authenticate` (CSRF, `requireFreshAuth` last) confirms the PaymentIntent on-session with `return_url` = `GET /a/{sqid}/domains/renewals/{id}/authenticated`, then acts on the structured outcome (r3 3): only when the PaymentIntent is `requires_action` with `next_action.type` `redirect_to_url` and an `https` URL (from the answer, or a read if the answer was lost) does it 303 off-site; immediate success, processing, a decline, or an intent that no longer needs action (authentication already completed) 303 back to the renewal card, with the pass nudged, and settlement proceeds; the return page checks that its `payment_intent` parameter is the renewal's (the client secret is ignored and never logged), reads the PaymentIntent, nudges the pass and shows the card. At `PayUntil` the engine cancels the PaymentIntent, so an authentication finished later charges nothing; one that finished first is settled (renew or refund).
  - Change card (r2 P2-1): `POST /a/{sqid}/domains/renewals/{id}/card` (CSRF) opens a setup Checkout (the existing `PrepareSetupCheckout`) returning to `GET /a/{sqid}/domains/renewals/{id}/card/done?session=`, which reads it with `SetupCheckoutCard`, checks the customer, records the account's renewal card and clears the card cache. Both are gated by `domainPurchaseReady`, an owner and a live renewal of the account, not by `domainBuyReady` or the custom-domain entitlement that the billing page's Add a card needs (`billingcard.go:22`).
  - A bought domain's page gains the Renewal card: the deadline tile, price, the card it charges (or "no card yet" with Add a card) and, for owners, Renew for a year (or the live renewal's card). The header comment's "Nothing offers a card change beside next year's price until renewals exist" goes.

- [ ] **Step 1: Write failing tests:** `TestRenewDoorsAbsentWhenNotConfigured`, `TestRenewDoorsOwnerOnlyServiceClosedCSRFFreshAuth`, `TestRenewCheckShowsPriceDeadlineAndCard`, `TestRenewStartRefusals` (table above), `TestRenewStartPriceChanged`, `TestRenewalStatusOtherAccount404`, `TestRenewalCardStages` (charging, declined with Try again and Change card, renewing, renewed, refunded), `TestRenewalRetryOnlyWhenDeclinedAndInWindow`, `TestRenewalAuthenticateDoorOwnerOnlyAndRedirects` (the return page rejects another PaymentIntent; nothing secret in the page or log), `TestRenewalAuthenticateOutcomes` (immediate success, processing, a decline, already completed before the read, and a `requires_action` whose next action is not a valid redirect: each back to the renewal card, no off-site redirect) (r3 3), `TestRenewalChangeCardBeatsTheOldDefault` (default card A declines, B added through Change card, Try again charges B), `TestRenewalDetachedRenewalCardFallsBack` (B detached at the provider: the next attempt uses the default and the card shown says so) (r3 1), `TestRenewalChangeCardWorksWithBuyingOff` (r2 P1-2, P2-1), `TestBoughtDomainPageRenewalCard` (owner sees card and button; member sees expiry and price only).
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'RenewDoors|RenewCheck|RenewStart|RenewalStatus|RenewalCard|RenewalRetry|BoughtDomainPageRenewal'`; expect FAIL.
- [ ] **Step 3: Implement**; strings from Task 2's result only.
- [ ] **Step 4: Run**; expect PASS; the register tests (`SvcRoutes|APILinks|ClaimInvariant|LinkedPolicy|Parity|ClaimConsoleRouteCensus|SubmissionGate`), `go test ./internal/parity/`, and `TestConsoleScreensMeetTheBudget`.
- [ ] **Step 5: Commit** `console: renew a domain by hand, the renewal card`.
- [ ] **Step 6: Astra task review** (security gates, neutral refusals).

### Task 9: `carlos domains renew`

**Files:**
- Create: `domains_renew_cli.go`, `domains_renew_cli_test.go`; Modify: `domains_cli.go` (verb and usage), `domains_buy_copy.go` (approved strings), `apimode.go` (beside `postDomainPurchase`), `commands.go` (clireg node), `parity/parity.tsv`, `parity/cli.tsv` (regenerated), `docs/site/cli.md` (the `### carlos domains` section: example line and paragraph)

**Interfaces:**
- `carlos domains renew <name> [--yes] [--no-wait] [--account] [--console]`: prints the domain, current expiry, the deadline, price and the card; confirms unless `--yes`; starts; then waits like `buy` (`waitDomainPurchase`), printing each new state once, exit 0 at `renewed` with the new expiry, non-zero at `failed` with the reason. Declined or no card: prints the renewal card's console address (Try again, Change card) and keeps waiting unless `--no-wait`.

- [ ] **Step 1: Write failing tests:** `TestDomainsRenewPrintsPriceDeadlineAndCard`, `TestDomainsRenewWaitsToRenewed`, `TestDomainsRenewDeclinedPrintsConsoleLink` (no payment provider URL in the output), `TestDomainsRenewFailedExitsNonZero`.
- [ ] **Step 2: Run** `go test . -run TestDomainsRenew` (TMPDIR per Global Constraints); expect FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run**; expect PASS; `go test . -run 'CLIGolden|Parity|CLIReg'` (re-record the golden corpus for the new verb), `go test ./internal/docsite/`, `GOOS=darwin go build ./...`, `GOOS=windows go build ./...`.
- [ ] **Step 5: Commit** `cli: carlos domains renew`.

### Task 10: The deadline refresh and the read-only preview (r1 P1-5)

**Files:**
- Create: `internal/console/domainrenew_preview.go`, `internal/console/domainrenew_preview_test.go`, `system_domains_renewals_cli.go`, `system_domains_renewals_cli_test.go`
- Modify: `internal/console/domainexpiry.go` (the daily pass also refreshes `RenewBy` and `CanRenew` by `Lookup` for registrations within 120 days of their deadline, and alerts per term through Task 6; its comment "Nothing renews domains yet" is rewritten for slice A), `internal/console/domainexpiry_copy.go` (Task 2's slice A operator lines: the owner can renew from the domain's page or with `carlos domains renew`), `internal/console/domainexpiry_test.go`, `internal/console/apidomainbuy.go` (`handleAPIAccountDomains`: additive JSON fields per bought domain, `auto_renew`, `renew_by`, `renewal: {"notice_at","charge_at","price","currency","automatic": true|false,"why_not"}` as projected, never acted on in slice A), `internal/console/routedecls.go` and the registers, `commands.go`, `parity/parity.tsv`, `docs/site/cli.md`

**Interfaces:**
- `func renewalProjection(r DomainRegistration, catalog *domainreg.Catalog, currency string, now time.Time) projectedRenewal` is the one function slice B's schedule (Task 14) also uses for its dates, so the preview and what activation does cannot drift apart. `GET /api/cli/system/domains/renewals/preview` (`apiSystemOperator`, service-closed, read-only) lists every registration on the deployment: account, domain, expiry, `renew_by`, `auto_renew`, unpaid or not, the projected notice and charge dates, the price, and whether it would be charged automatically or get the renew-by-hand notice. `carlos system domains renewals preview` prints it.

- [ ] **Step 1: Write failing tests:** `TestExpiryPassAlertsAgainAfterRenewal`, `TestDailyRefreshReadsRenewBy` (within 120 days only; one `Lookup` each), `TestPreviewProjectsNoticeAndChargeDates` (on time, late, auto-renew off, unpaid, no price), `TestPreviewIsReadOnlyAndOperatorOnly`, `TestAccountDomainsJSONGainsRenewalAdditively` (older fields unchanged), `TestSystemDomainsRenewalsPreviewPrints`.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'ExpiryPass|DailyRefresh|Preview|AccountDomainsJSON'` and `go test . -run TestSystemDomainsRenewalsPreview`; expect FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run**; expect PASS; register, parity, CLI golden and docsite tests.
- [ ] **Step 5: Commit** `console, cli: renewal deadlines and the read-only renewal preview`.

### Task 11: Slice A: runbook, census, review, merge and the dev witness

**Files:**
- Modify: `docs/site/domains-buying.md` (the runbook: renewals by hand, the card on file, the deadline, the resolve door, the preview, what the operator is alerted about)

- [ ] **Step 1: Census, both inventories.** (a) Root reads: `make census-card`, a CLAIMS file for the CLI units, `make census-propose NAME=domain-renewals-a CLAIMS=<file>`. (b) Record writes: `routeDecls` and `linkedPolicies` change, so add `internal/provision/domain_renewals_census_test.go` on top of the current tip's layer (as `domain_transfers_census_test.go` did), wire it into `plan9_b8_census_test.go`, and add it to `scripts/gitleaks-gate/notscanned.go`. `go test ./internal/provision/ -run 'Plan9B8|Plan14|Census'`, `make gitleaks`. Astra gives the verdict on #280.
- [ ] **Step 2:** Whole-branch review of slice A (Astra and Fable on one brief from `REVIEW-BRIEF-TEMPLATE.md`, the round history carried); one fix wave; scoped re-review. `make code-health`; CI green (`amadan ci status carlos/platform -branch domain-renewals`).
- [ ] **Step 3:** Merge with Paul's go (`amadan branch merge carlos/platform domain-renewals -squash -expect <tip> -message ...`, subject under 80 characters); release with a dev roll per the release recipe.
- [ ] **Step 4: Dev witness:** renew a sandbox domain on dev with a Stripe test card from the console and with `carlos domains renew`; a declined test card, then Change card and Try again; test card 4000002760003184 (authentication on every payment): the off-session attempt needs action, Authenticate completes it at the bank's test page, and Stripe shows exactly one charge (r2 P1-2); record each state with timestamps and the expiry before and after in the discussion. Run `carlos system domains renewals preview` on dev and, after the flagship roll with the next release, on flagship, and post both on the discussion: that is the list Paul's slice B GO is given against.

### Task 12: The activation gate (risky: per-task review, production activation)

**Files:**
- Create: `internal/console/domainrenew_gate.go`, `internal/console/domainrenew_gate_test.go`
- Modify: `system_domains_renewals_cli.go` (and its test), `internal/console/routedecls.go` and the registers, `commands.go`, `parity/parity.tsv`, `docs/site/domains-buying.md`

**Interfaces:**
- The gate is one row in `domain_meta` (`renewals_auto = {"on":bool,"by","at","note"}`), absent meaning off. Only `POST /api/cli/system/domains/renewals/activation {"on","note"}` (`apiSystemOperator`, service-closed, audited with `auditSystem`) writes it; `GET` of the same path reads it. CLI: `carlos system domains renewals activate --note <why>`, `deactivate --note <why>`, `status`, as `carlos system antivirus enable|disable|status` are shaped. No environment variable, flag, `Config` field, migration or backfill reads or writes it.
- `func (s *Server) renewalsActivated(ctx context.Context) (bool, error)`: an error reads as off. Checked before every automatic notice and every automatic renewal creation (Task 14), and in SQL by every move that records an automatic create or confirm (`renewGuard.Activated`, Task 6). Deactivating stops new automatic notices, creations and payments at once; automatic renewals not yet paid end `failed` (`deactivated`); paid ones still renew or refund (Global Constraints).

- [ ] **Step 1: Write failing tests:** `TestActivationGateOffByDefaultAcrossRestartsAndConfig` (a fresh store, a restart over the same store, every `Config` the console can boot with and every environment variable it reads: off), `TestNothingAutomaticWhileGateOff` (the schedule and the engine over registrations due today: no notice, no renewal row, no Stripe call), `TestActivateIsSystemOperatorOnlyAndAudited`, `TestDeactivateRacesTheCreateMove`, `TestGateReadErrorIsOff`, CLI `TestSystemDomainsRenewalsActivateStatus`.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'ActivationGate|NothingAutomatic|Activate|Deactivate|GateReadError'` and `go test . -run TestSystemDomainsRenewals`; expect FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run**; expect PASS; register, parity, CLI golden and docsite tests.
- [ ] **Step 5: Commit** `console, cli: the renewals activation gate`.
- [ ] **Step 6: Astra task review** (production activation).

### Task 13: The auto-renew operation and its doors (risky: per-task review, security gate)

**Files:**
- Create: `internal/console/domainautorenew.go`, `internal/console/domainautorenew_test.go`
- Modify: `internal/console/apidomainrenew.go`, `internal/console/accountdomainrenew.go`, `internal/console/templates/account_domain.html`, `internal/console/routedecls.go` and the registers, `parity/parity.tsv`; Create: `domains_autorenew_cli.go`, `domains_autorenew_cli_test.go`; Modify: `domains_cli.go`, `apimode.go`, `commands.go`, `docs/site/cli.md`

**Interfaces:**
- Produces the one implementation every door calls, now and later:
  ```go
  type autoRenewResult struct {
      On bool
      ChargeAt time.Time; Price int64; Currency string // on: when and how much this term; zero when nothing will charge this term (or the deployment is not activated)
      Effect string // "scheduled", "charging_now", "not_active_here", "off", "off_cancelled" (an unsent or declined attempt was ended), "off_too_late" (this term's payment was already sent)
  }
  func (s *Server) setDomainAutoRenew(ctx context.Context, acct *Account, domain string, on bool, actor renewalActor) (autoRenewResult, *doorRefusal)
  ```
  It authorises nothing (the door does: owners now; a service door later checks its own binding) and does everything else: the registration must be this account's and not `unpaid`; off writes `auto_renew = 0` in one transaction with reading the live renewal, so the answer says whether this term's payment was already sent; on writes `auto_renew = 1` and, when the term has no emailed notice, records an in-person notice (`InPerson`, the price shown, Decision 4) so the answer's `ChargeAt` is what will happen once the deployment is activated; both audited with the actor. Idempotent: setting the current value changes nothing and answers the same. It works with the gate off (it only records the owner's choice).
- Doors (owners, persons only, `Allow: svcrole.Set{}`, `gateNoHostClaim`): `PUT /api/cli/accounts/{account}/domains/auto-renew {"name","on"}` → the result as JSON; `POST /a/{sqid}/domains/auto-renew/{domain}` (CSRF) from the Renewal card's switch, flashing the effect. CLI: `carlos domains auto-renew <name> on|off` (`on`/`off` declared enum values of the leaf), printing the effect and, for on, the charge date and price.

- [ ] **Step 1: Write failing tests:** `TestAutoRenewOperationEffects` (table: on with time, on inside 30 days charging now, on with the gate off, off with nothing live, off ending a declined renewal, off too late after the create move, setting the same value twice), `TestAutoRenewOffRacesTheCreateMove` (Review Focus 3), `TestAutoRenewRefusesUnpaidRegistration`, `TestAutoRenewDoorsOwnerOnlyServiceClosedCSRF`, `TestAutoRenewAudited`, CLI `TestDomainsAutoRenewOnPrintsChargeDate`, `TestDomainsAutoRenewOffTooLate`.
- [ ] **Step 2: Run** `go test ./internal/console/ -run AutoRenew` and `go test . -run TestDomainsAutoRenew`; expect FAIL.
- [ ] **Step 3: Implement**; strings from Task 2's result.
- [ ] **Step 4: Run**; expect PASS; the register, parity, CLI golden and docsite tests as in Tasks 8 and 9.
- [ ] **Step 5: Commit** `console, cli: the auto-renew switch, one operation behind every door`.
- [ ] **Step 6: Astra task review** (the gate, the race with the engine).

### Task 14: The schedule pass: notices, due renewals, reminders and deadline emails (risky: per-task review, billing: when money is taken)

**Files:**
- Create: `internal/console/domainrenew_schedule.go`, `internal/console/domainrenew_schedule_test.go`
- Modify: `internal/console/domainbuy.go` (`StartDomainPurchasePass` runs it hourly, like `domainExpiryDaily`), `internal/console/domainrenew_copy.go`

**Interfaces:**
- Produces `func (s *Server) domainRenewalSchedulePass(ctx context.Context, now time.Time) error`, console.db only but for one card read per notice. It does nothing but log one line when `renewalsActivated` is false. Otherwise, for each registration not `unpaid`, per term (`Term == expires_at`, else the state is reset for the new term), with every date from `renewalProjection` (Task 10):
  - auto-renew on, within 45 days of `RenewBy`, no notice: if the projected charge is automatic, email the notice (price frozen into `Term`, the charge date, the card) and record it only on delivery; else email the renew-by-hand notice and alert the operator, once.
  - auto-renew on, noticed, `now >= ChargeAt`, `now < RenewBy - 3 days`, and no automatic renewal for the term in any state (r1 P1-2): `CreateDomainRenewal` (trigger `auto`, the noticed price and currency, `ChargeAt`, `PayUntil = RenewBy - 2 days`); `ErrRenewalLive` and `ErrRenewalTermTaken` are no-ops.
  - auto-renew off: reminders at 30, 7 and 1 days before `RenewBy`, each once, linking to the domain's page.
  - `RenewBy` passed and the expiry unmoved: the past-deadline email, and the expiry email at expiry, each once, saying to contact support (Decision 8).
  Every email records its key in `Term.Sent` only when `ownerNoticeErr` delivered it; an undelivered one is tried at the next pass (at least once).

- [ ] **Step 1: Write failing tests:** `TestScheduleNoticeAt45DaysThenChargeAt30`, `TestScheduleChargesNoticedPrice` (catalog changed after the notice), `TestScheduleLateNoticeNeverChargesAutomatically`, `TestScheduleInPersonNoticeChargesAtThirtyDays`, `TestScheduleOffSendsThreeRemindersOnce`, `TestSchedulePastDeadlineAndExpiryEmailsOnce`, `TestScheduleNextTermStartsFresh` (after a renewal the notice comes again a year on), `TestScheduleSkipsUnpaidRegistrations`, `TestScheduleRetriesUndeliveredEmail`, `TestScheduleNeverRecreatesATerminalAutomaticRenewal` (with the engine: a refused-and-refunded one, a cancelled-at-deadline one and a restart between; no second automatic renewal and no second charge for the term; an owner's manual renewal afterwards succeeds), `TestScheduleUsesThePreviewsDates` (the preview and the schedule agree for every case of `TestPreviewProjectsNoticeAndChargeDates`), `TestScheduleDoesNothingWhileGateOff`.
- [ ] **Step 2: Run** `go test ./internal/console/ -run TestSchedule`; expect FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run**; expect PASS; also `-run 'TestDecideRenewal|TestRenewal|ExpiryPass|ActivationGate'`.
- [ ] **Step 5: Commit** `console: renewal notices, scheduled charges, reminders and deadline emails`.
- [ ] **Step 6: Astra task review** (when money is taken; the 14-day rule; one automatic renewal per term).

### Task 15: Operator alerts once renewals are automatic

**Files:**
- Modify: `internal/console/domainexpiry.go`, `internal/console/domainexpiry_copy.go`, `internal/console/domainexpiry_test.go`

**Interfaces:**
- Where the deployment is activated, `domainExpiryPass` changes from "every registration at 60 days" to: auto-renew on and the term not renewed at 7 days before `RenewBy` (naming the live renewal's state, or "no renewal started"); an `unpaid` registration at 7 days; any registration past `RenewBy` with its expiry unmoved. Each once per term (`ExpiryAlertedFor` and a kind), marked only on delivery. Auto-renew off is the owner's choice and pages nobody before the deadline. Not activated: slice A's 60-day alert, unchanged.

- [ ] **Step 1: Write failing tests:** `TestExpiryAlertsStuckAutoRenewAtSevenDays`, `TestExpiryIgnoresAutoRenewOffUntilDeadline`, `TestExpiryAlertsUnpaidRegistration`, `TestExpiryAlertsOncePerTermAndKind`, `TestExpiryKeepsSixtyDayAlertWhileNotActivated`.
- [ ] **Step 2: Run** `go test ./internal/console/ -run Expiry`; expect FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run**; expect PASS.
- [ ] **Step 5: Commit** `console: operator expiry alerts for renewals that are stuck`.

### Task 16: Renewal state on the Domains pages and `domains list --all`

**Files:**
- Modify: `internal/console/accountdomainspage.go`, `internal/console/accountdomains.go`, `internal/console/templates/account_domains.html`, `internal/console/templates/account_domain.html`, `internal/console/accountdomains_copy.go`, `internal/console/accountdomainspage_test.go`; `domains_account_cli.go`, `domains_account_cli_test.go`; `docs/site/cli.md`

- [ ] **Step 1: Write failing tests:** `TestDomainCardRenewalChip` (renews on, payment failed, auto-renew off, contact support), `TestDomainPageRenewalCardShowsSwitchForOwners`, `TestDomainsListAllShowsRenewal` (from slice A's additive JSON).
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'DomainCardRenewal|DomainPageRenewal'` and `go test . -run TestDomainsListAllShowsRenewal`; expect FAIL.
- [ ] **Step 3: Implement**; strings from Task 2's result.
- [ ] **Step 4: Run**; expect PASS; `TestConsoleScreensMeetTheBudget`, the CLI golden and docsite tests.
- [ ] **Step 5: Commit** `console, cli: renewal state on the domains pages and list`.

### Task 17: Docs for slice B

**Files:**
- Modify: `docs/site/cli.md` (auto-renew: on by default, the notice, the charge 30 days before the deadline, retries, turning it off, renewing by hand), `docs/site/domains-buying.md` (the runbook: activation, the schedule, what pages the operator, the resolve door), `internal/console/domainexpiry.go` and `domainbuy.go` comments that still say nothing renews

- [ ] **Step 1:** Write from Task 2's approved lines only; `go test ./internal/docsite/`.
- [ ] **Step 2: Commit** `docs: domain auto-renew`.

### Task 18: Slice B: census, review, merge and activation

- [ ] **Step 1: Census**, both inventories, as Task 11 Step 1 (`NAME=domain-renewals-b`, a layer on top of slice A's).
- [ ] **Step 2:** Whole-branch review of slice B (Astra and Fable, one brief, round history carried); one fix wave; scoped re-review; `make code-health`; CI green.
- [ ] **Step 3:** Merge with Paul's go; release; roll dev and flagship. Nothing automatic happens on either: the gate is off.
- [ ] **Step 4: Dev:** `carlos system domains renewals activate --note "dev witness"`. Witness on a sandbox domain registered for the purpose whose `RenewBy` falls inside 45 days (a real console has no clock seam): its notice, its scheduled charge with a test card, the renewal and the new expiry; turning it off with a declined attempt ends it; deactivating stops the next notice.
- [ ] **Step 5: Flagship, with Paul's GO** (AGENTS.md production approval: it starts charging customers' cards without a person present). Ask on the branch discussion with the current `carlos system domains renewals preview` output for flagship beside it: every registration, its notice and charge dates and price, and any that would get the renew-by-hand notice. Existing registrations all read `auto_renew = 1` (the column's default since Plan 1, never shown to anyone), so the preview is what activation does. If Paul wants some or all to start off, that is a one-time, audited data change made before activation through `setDomainAutoRenew` with an operator actor, not a flag. With the GO, `carlos system domains renewals activate --note "<Paul's GO, date>"`; watch the first hourly schedule pass's notices against the preview; record the first automatic renewal on flagship when it happens (for rushedsunlight.com, once its transfer has completed, about 30 days before its deadline).

## Spec points found ambiguous or contradicted by the code

1. **Renewal price:** §4.2 says the catalog price "at the time of charging", §6.2 "the price the owner was told". This plan charges the noticed price (Decision 7).
2. **Late arrivals:** §4.2's 45-day notice and 30-day charge assume every registration reaches the window on time. Registrations at activation, after an outage, or with auto-renew turned on late do not. Decision 4 handles them.
3. **Authorise or charge:** §6.1 says renewals are "authorise-and-capture"; §5.1's renewal paragraph (B1) says charge in full. This plan follows §5.1.
4. **"The card on file" does not exist in the code.** The console never reads a payment method; purchase Checkout saves the card for off-session use but not as the customer's default, and Add a card does not set one. Decision 3 defines it.
5. **Every existing registration already has auto-renew on** (`domain_registrations.auto_renew DEFAULT 1`, Plan 1), though Plan 2a held the switch back and no owner has seen it. The activation gate and the preview (Tasks 10, 12, 18) are how Paul sees and decides what that means.
6. **The expiry alert marker is one-shot** (`expiry_alerted_at`), so a renewed domain would never be alerted again; Task 6 makes it per term.
7. **No `Renew` and no renewal idempotency at the registrar.** Openprovider has no idempotency key (`client.go:260`), so "reconciled" can only mean reading the expiry by `Lookup`.
8. **"Expiry" is not the registrar's renewal deadline.** The adapter records `expiration_date`, which Openprovider's reference says "is not the primary reference for domain expiration"; renewals must go by `renewal_date`. §4.2's "30 days before expiry" is read here as 30 days before `renewal_date`, and the recorded expiry keeps its meaning.
9. **Renewal in grace is a restore at Openprovider** (r1 P1-4), which the spec does not mention; §4.2's "can renew by hand" ends at the registrar's deadline in this plan, and restore is a follow-up (Decision 8).
10. **The margin rule for renewals** compares the registrar's renewal cost with "the catalog price", which is in another currency; Plan 1 replaced that comparison with `max_cost`, and this plan uses `max_cost` too.
11. **Unpaid registrations:** §5.1 step 7 promises the owner "a payment link", but the built copy says "we will contact you" and nothing makes one. This plan keeps such registrations out of renewals until an operator settles them.
12. **Removing the zone and claim when the registrar reports the domain gone** (§4.2) needs Plan 2b's reconcile, not built; it stays out of this plan.
13. **Operator resolve doors have no CLI.** The transfer resolve door is API-only; this plan adds the renewal one the same way. A `carlos` verb for both is a follow-up (the "operate via API and CLI" rule); the preview and activation doors do get one.

## Follow-ups (not in this plan)

- Restore in soft quarantine (Openprovider `/v1/domains/{id}/restore`), once its effect on the expiry and its completion evidence are confirmed against the live API.
- A `carlos system domains resolve` verb over the transfer and renewal resolve doors.
- The service role and resale (`design-domain-resale`), which call `setDomainAutoRenew` and the renewal operations through their own door.
