# Domain registration, transfers in Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** An account owner moves a domain they hold at another registrar into Carloku with its auth code: they pay a year's transfer, the domain keeps its nameservers, and once the transfer completes it is a bought domain on the Domains page.

**Architecture:** A transfer is a second kind of purchase in the existing account-level purchase store (`internal/console/domainstore.go`), advanced by the existing purchase pass with its own states: Checkout (authorise), submit to the registrar, capture on acceptance, wait, then record the registration with no zone, or refund. The `registrar` seam gains transfer check, request and status calls (Openprovider adapter, fake); the `billing` seam gains a refund. Plan 2a's pages and CLI gain "Move to Carloku" / `carlos domains transfer`, and handle a bought domain with no Carloku zone.

**Tech Stack:** Go, modernc SQLite (console.db), `internal/registrar` + `internal/registrar/openprovider` (REST `/v1`), `internal/billing` + `internal/billingstripe`, `golang.org/x/net/dns/dnsmessage` (already a dependency through `golang.org/x/net`) for the DS lookup, `html/template` console pages from the mockup kit.

**Spec:** `docs/superpowers/specs/2026-11-01-domain-registration-design.md`, revision 5, §12 (approved 2026-11-21). Read §12 whole, plus §5.1, §5.5, §6, §7, §11.3-§11.7. Plans 1 (`docs/superpowers/plans/2026-11-01-domain-registration-1-buy.md`) and 2a (`docs/superpowers/plans/2026-11-19-domain-registration-2a-account-domains.md`) built the engine and the account pages this plan extends.

**Plans in this series:** 1 buy (live). 2a account-level domains (merged 69b44f53, v0.40.3 on dev). **Transfers in (this plan), ahead of 2b and 3 (spec R16).** 2b reconcile/reconverge/alerts. 3 renewals (must ship within a year of the first completed transfer). 4 customer records, change owner, transfer out.

**Review history:** Astra round 1 on b77e1ec7 (`docs/superpowers/reviews/CODEX-FINDINGS-domain-transfers-plan.md`): NOT READY, 7 P1 and 4 P2, all accepted and folded in, marked **(r1 N)**. Astra round 2 on d2c3c5fc (`CODEX-FINDINGS-domain-transfers-plan-R2.md`): NOT READY, 4 P1 and 1 P2; the payment, refund and unknown-mutation families repeated, so stopping rule 2 applied. **Paul's ruling, 2026-11-22: one settlement function.** Every transfer decision is made by one pure function over a closed set of registrar, payment and refund outcomes, checked by a randomized simulation of outcomes and crash points (Task 6); round 2's findings are resolved inside it, marked **(r2 N)**. Astra round 3 on 2d1b31d0 (`CODEX-FINDINGS-domain-transfers-plan-R3.md`): NOT READY, 3 P1 sharing one cause (facts around `decideTransfer` not retained or interpreted in their phase) and 3 P2, all fixed below as **(r3 N)** without a fourth round; the budget is spent.

**Switch-on:** rides the buy door (`domainBuyReady`; off while `CARLOS_HOST_CLAIM` is on). The first real transfer is rushedsunlight.com on flagship after the release, with Paul's GO and his auth code (spec §12.7).

## Global Constraints

- **Registration only (R13):** a transfer sends the domain's current nameservers, read from public DNS at check time, and never changes them. A transfer is never submitted with an empty nameserver list.
- **Money (R14, §12.4):** authorise at Checkout; capture only once the registrar has accepted the request; a definite refusal before acceptance cancels the authorisation; a failure after capture is refunded in full; an ambiguous registrar or payment answer is never read as a failure; a capture that fails after acceptance keeps the transfer tracked, and a completion then is recorded `unpaid` (operator alerted, owner emailed), bounded by one fee.
- Registrar-side auto-renew OFF and WHOIS privacy where the TLD allows it, on every transfer (§5.5, §4.4).
- **The auth code is a secret (§7.4, anti-goal):** never logged, never in a URL or query string, never in an error string or `%v`/`%#v` output. It is held in the purchase record from start until the CAS move that records the submit; that same move clears it and the code travels to the registrar from memory only (r1 4). Every pre-submit terminal path (Checkout expired, contact refusal, setup deadline, any failure) clears it too. The CLI reads it from `--auth-code -` (stdin) as well as the flag value.
- **A transfer request is sent at most once (r1 3).** Openprovider offers no idempotency key, so after an unknown answer the engine never resends; it settles only from `TransferStatus` reads, never from a later request's outcome.
- **One settlement function (Paul, 2026-11-22):** `decideTransfer` (Task 6) is the only place that chooses a transfer's next action or terminal state; the engine only gathers facts, calls it, performs the one action it returns, and records the result. Its invariants (Task 6) are the plan's money rules, and the randomized simulation checks them across every outcome and crash point.
- **An unknown registrar outcome is never settled by the engine (r2 3).** A transfer whose acceptance or result is unknown stays live (it blocks account deletion and any other purchase of the domain) until the registrar gives a definite answer or an operator records a resolution (Task 6's operator door). Payment lapsing does not end it.
- Refusals before payment (§12.3): not registrable, TLD not marked transferable in the catalog, premium, already registered with Carloku, another ACCOUNT's claim on the apex or `www` (this account's own claims are allowed and left untouched), DNSSEC-signed (a DS record exists), nameservers unreadable, the registrar's transfer check says no, the buying entitlement (custom-domain entitlement incl. sponsored accounts), the daily cap (transfers count with purchases), and the registrar balance covering the transfer cost (§6.3: refuse and alert the operator, as buying does). Neutral refusals stay byte-identical to the buying ones.
- A completed transfer records a `DomainRegistration` with `ZoneID ""`. Every Plan 1/2a path that reads a registration must handle an empty zone: Point refuses it ("its DNS is hosted elsewhere"), the domain page shows records to set at the DNS host.
- No registrar or DNS host name in any customer-facing string; every new string is a draft in a `*_copy.go` file until the copy pass (Task 11). No em or en dashes; curly quotes in prose; nothing says the domain "renews".
- Every new route gets its `parity/parity.tsv` row (then `make parity-doc`), its route-register entries (linkedpolicy.go, claim_invariant_fixtures_test.go, claim_invariant_probes_read_test.go, svcroutes_test.go, apilinks_test.go, testdata/claim-routes.txt when not gated by `gateNoHostClaim`, the submission-gate list) and `Gate: gateNoHostClaim` for buy-door routes, as Plan 2a's doors do.
- Writing Go here (AGENTS.md): ctx passed on; no `time.Sleep` in tests; `errors.Is`/`As`; functions under 300 lines, files under 3,000 (`internal/console/domainbuy.go` is large: put the transfer engine in its own file); `make code-health` before pushing.
- CI traps from Plan 2a: console chrome CSS changes re-pin `demo_claim_footer_test.go` digests; account pages over 500 ms cold need an `over:` record in `internal/console/testdata/perf-budgets.txt`; a new census layer file goes in `scripts/gitleaks-gate/notscanned.go`.
- Review budget (AGENTS.md stopping rules): plan review by Astra, at most three rounds, stop at the first round with no P1. Per-task Astra review on Tasks 2, 3, 6 and 9 (registrar adapter, billing refund, money engine, security gates); Fable joins on Task 6 and the whole-branch review.
- Local verification: targeted `-run` on touched packages only; CI runs everything. Root-package tests need `TMPDIR` set to a fresh `mktemp -d /var/tmp/...` (not under /tmp).

## Review Focus

1. **A wrong or stale auth code.** Expected: the registrar refuses at submit (authorisation cancelled, nothing taken) or fails after acceptance (capture refunded); the card ends Failed with "the transfer code was not accepted" copy and Refunded/Not charged. Tests in Task 6: `TestTransferRefusedAtSubmitCancelsAuthorisation`, `TestTransferFailsAfterAcceptanceRefunds`.
2. **The losing registrar says nothing for a week.** Expected: the transfer stays waiting (`transfer_submitting` when acceptance is unknown, `transfer_pending` once accepted), status read every 30 minutes, never resent; operator alerts at 24 h unknown and a day before the authorisation lapses; an unconfirmed transfer stays live (blocking deletion and a second transfer) until the registrar answers or an operator resolves it; a completion after the hold lapsed is recorded `unpaid` (auto-renew off) as the customer's. Tests in Task 6: `TestDecideTransferSimulation`, `TestTransferUnknownStaysLiveBlocksDeletionAndSecondStart`.
3. **Nameservers can't be read** (NXDOMAIN, SERVFAIL, an empty answer, or a resolver timeout). Expected: refused before payment with "we couldn't read this domain's nameservers, try again" copy; a transfer is never sent with no nameservers. Tests in Task 6: `TestTransferStartRefusesUnreadableNameservers` and in Task 2 the adapter refuses an empty list (`TestRequestTransferRefusesEmptyNameservers`).
4. **The auth code leaks.** Expected: absent from every log line, error, URL and stored record after submit; `String`/`GoString` of the request redacted. Tests: Task 2 `TestTransferRequestStringRedactsAuthCode`, Task 6 `TestTransferAuthCodeClearedAtSubmitAndNeverLogged` (captures the log output of a whole transfer and greps for the code).
5. **A transferred domain (no zone) on Plan 2a's paths.** Expected: the Domains page shows "Bought here" with expiry; the domain page shows Renewal, Registered to, Addresses and records to set, plus "DNS hosted elsewhere"; Point refuses with a plain message and writes nothing; account deletion counts it. Tests in Task 8: `TestTransferredDomainPageShowsDNSElsewhere`, `TestPointRefusesDomainWithoutZone`.

---

### Task 1: UX pass in the mockup kit

**Files:**
- Create: `docs/superpowers/mockups/domains-account-kit/transfer-form.html`, `transfer-card.html` (from `docs/console-mockup-kit/shell.html`, components from `docs/console-styleguide.md`), and update `domain-elsewhere.html` with the "Move to Carloku" action and `domain-bought.html` with a "DNS hosted elsewhere" variant.

- [ ] **Step 1:** Draw the form (spec §12.3 items 1-2: before-you-start lines, auth code field, Registered to as in buy step 3, summary: price, "Your DNS and email don't change", the nameservers kept) and the card (Paid → Sent → Waiting for the current registrar (up to five days, can be approved sooner there) → Done / Failed + Refunded or Not charged).
- [ ] **Step 2:** UX pass at 390 px and desktop, light and dark; lead with state; `impeccable` critique and distill; fix what reads badly.
- [ ] **Step 3:** Commit `mockups: transfer form and card`; the controller posts the paths on the branch discussion. Tasks 2-8 do not wait for Paul's look; Task 9 does unless he says go on.

### Task 2: Registrar seam and Openprovider adapter for transfers (risky: per-task review)

**Files:**
- Modify: `internal/registrar/registrar.go`, `internal/registrar/registrar_test.go`, `internal/registrar/registrartest/fake.go`
- Modify: `internal/registrar/openprovider/client.go`, `internal/registrar/openprovider/client_test.go`; Create: `internal/registrar/openprovider/testdata/transfer_*.json`

**Interfaces:**
- Produces, in `registrar`:
  ```go
  type TransferCheck struct {
      Domain       string
      Transferable bool   // false: Reason says why (locked, too recent, ...)
      Reason       string // provider-neutral code: "locked", "recent", "expired", "not_registered", "unsupported", ""
      Cost         Money  // the registrar's transfer cost, one year
      Premium      bool
  }
  type TransferRequest struct {
      Domain, AuthCode, OwnerHandle, Key string // Key: idempotency, the purchase ID
      Nameservers                         []string
  }
  func (r TransferRequest) String() string   // auth code redacted
  func (r TransferRequest) GoString() string // same
  type TransferState string
  const (
      TransferPending   TransferState = "pending"   // accepted, waiting on the losing registrar or registry
      TransferCompleted TransferState = "completed" // the domain is now in our account
      TransferFailed    TransferState = "failed"    // definite; Reason says why
      TransferNone      TransferState = "none"      // no transfer for this domain in our account
  )
  type TransferStatus struct {
      State      TransferState
      Reason     string     // provider-neutral: "auth_code", "rejected", "timeout", "locked", ""
      Registered Registered // set when State == TransferCompleted (expiry from the registrar)
  }
  // Registrar gains:
  CheckTransfer(ctx context.Context, domain string) (TransferCheck, error)
  RequestTransfer(ctx context.Context, r TransferRequest) (TransferStatus, error) // ErrRefused definite (nothing pending), ErrIndeterminate after send
  TransferStatus(ctx context.Context, domain string) (TransferStatus, error)
  ```
  The fake: `TransferChecks map[string]TransferCheck`, `Transfers map[string]TransferStatus` (scripted; `Advance(domain, TransferStatus)` moves one), `RequestErr` one-shot, `RequestApplies bool` (an indeterminate answer whose request still took effect, for the lost-response tests), records the last `TransferRequest` it saw with the auth code (for tests) and `Calls`. `Key` is carried for logs and tests only: Openprovider has no idempotency key (`client.go:256`), and the engine never resends (r1 3).
- Openprovider (`/v1`, confirm paths and fields against developer.openprovider.com before writing testdata; the documented examples use `/v1beta/domains/transfer`): `RequestTransfer` sends the domain, `auth_code`, owner/admin/tech/billing handles = `OwnerHandle`, `name_servers` from the request, `autorenew: "off"`, privacy on, period 1; refuses an empty `Nameservers` with `ErrRefused` before any HTTP call. `TransferStatus` maps the provider's status values (pending request, active, failed/rejected codes) to the neutral states; a domain not in the account is `TransferNone`, never indeterminate. `CheckTransfer` uses the provider's transfer check/price where `/v1` has one; where it can't establish transferability it returns `Transferable: true` with the cost (best effort, spec T5).

- [ ] **Step 1: Write failing tests:** `TestTransferRequestStringRedactsAuthCode` (`fmt.Sprintf("%v %#v %+v", r, r, r)` has no auth code), `TestFakeTransferLifecycle`, `TestRequestTransferSendsAutorenewOffNameserversHandles` (decoded body), `TestRequestTransferRefusesEmptyNameservers` (no HTTP call), `TestRequestTransferTimeoutIsIndeterminate`, `TestRequestTransferBadAuthCodeIsRefused` (documented refusal code → `ErrRefused`, reason `auth_code`), `TestTransferStatusMapsPendingCompletedFailedNone`, `TestCheckTransferParsesCostAndLock`, `TestAuthCodeNeverInErrorText` (a provider error body echoing the code is not surfaced in the error string).
- [ ] **Step 2: Run** `go test ./internal/registrar/... -run 'Transfer'`; expect FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run**; expect PASS.
- [ ] **Step 5: Commit** `registrar: transfer check, request and status (Openprovider /v1)`.
- [ ] **Step 6: Astra task review** (external API mapping, secret handling).

### Task 3: Refunds in the billing seam (risky: per-task review)

**Files:**
- Modify: `internal/billing/billing.go` (Provider interface near `:336-342`, `Result` at `:253`), `internal/billing/billingtest/fake.go`
- Modify: `internal/billingstripe/payment.go`, `internal/billingstripe/payment_test.go`, `internal/billingstripe/prepared.go` (Send dispatch)

**Interfaces:**
- Produces (r1 2):
  ```go
  type RefundInfo struct {
      ID     string
      Status string // neutral: "pending", "succeeded", "failed", "canceled", "requires_action"
      Amount int64
      Currency string
  }
  // RefundInfo also carries Purchase string and Attempt int (from the refund's metadata "purchase" and "attempt", set at create) (r2 2, r3 4)
  // Result gains: Refund *RefundInfo
  // PaymentInfo gains: CaptureBefore time.Time (Stripe's card capture_before; zero when the provider doesn't say) (r2 5)
  // Provider gains:
  PrepareRefund(paymentIntent, purchase string, attempt int, key string) (Prepared, error) // full refund of a captured PaymentIntent, tagged with purchase and attempt
  Refund(ctx context.Context, refundID string) (RefundInfo, error) // read: reconcile a pending or lost refund
  Refunds(ctx context.Context, paymentIntent string) ([]RefundInfo, error) // list: find a refund whose create answer was lost past key retention
  ```
  Stripe: `POST /v1/refunds` (`payment_intent`, `metadata[purchase]`, `metadata[attempt]`, idempotency key from `key`), `GET /v1/refunds/{id}`, `GET /v1/refunds?payment_intent=`; outcomes through the existing `classify`, so a lost create is indeterminate. The fake: refund lifecycle with scripted status changes (pending → succeeded or failed). Every `billing.Provider` implementation compiles (`git grep -n 'billing.Provider' -- '*.go'`).

- [ ] **Step 1: Write failing tests:** `TestRefundFormAndIdempotency` (metadata purchase and attempt sent), `TestRefundLostAnswerIsIndeterminate`, `TestRefundReadAndListByPaymentIntent` (Attempt parsed from metadata), `TestFakeRefundLifecyclePendingToSucceededOrFailed`, `TestPaymentCheckoutReadsCaptureBefore`.
- [ ] **Step 2: Run** `go test ./internal/billing/... ./internal/billingstripe/ -run Refund`; expect FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run**; expect PASS; `go vet ./internal/billing/... ./internal/billingstripe/ ./internal/console/`.
- [ ] **Step 5: Commit** `billing: refunds with status reads`.
- [ ] **Step 6: Astra task review** (billing).

### Task 4: Catalog: transferable TLDs and transfer quotes

**Files:**
- Modify: `internal/domainreg/catalog.go`, `internal/domainreg/catalog_test.go`, `internal/domainreg/testdata/catalog.json`; the operator runbook `docs/site/domains-buying.md` (one paragraph on `transferable` and why only TLDs whose transfer adds a year are marked)

**Interfaces:**
- Produces: `TLD` gains `Transferable bool \`json:"transferable"\`` and `Transfer map[string]int64 \`json:"transfer"\`` (optional; a missing currency falls back to `Renew`). `func (c *Catalog) QuoteTransfer(domain, currency string, t registrar.TransferCheck) (Quote, error)` with `ErrTLDNotOffered` for a TLD absent or not `Transferable`, `ErrPremium`, `ErrNotTransferable` (new; `t.Transferable` false, wrapping `t.Reason`), `ErrCostAboveCeiling` (same rule as `Quote`).

- [ ] **Step 1: Write failing tests:** `TestQuoteTransferDefaultsToRenewPrice`, `TestQuoteTransferUsesTransferPriceWhenSet`, `TestQuoteTransferRefusesUnmarkedTLD`, `TestQuoteTransferRefusesLockedWithReason`, `TestQuoteTransferCostCeiling`, `TestLoadCatalogAcceptsTransferFields`.
- [ ] **Step 2: Run** `go test ./internal/domainreg/ -run 'QuoteTransfer|LoadCatalog'`; expect FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run**; expect PASS.
- [ ] **Step 5: Commit** `domainreg: transferable TLDs and transfer quotes`.

### Task 5: Store: transfer purchases and expiry alerts

**Files:**
- Modify: `internal/console/domainstore.go`, `internal/console/domainstore_test.go`
- Create: `internal/console/domaintransfer_facts.go` (pre-flight ruling: the outcome enums `registrarOutcome`, `paymentOutcome`, `refundOutcome` and the `transferFacts` struct exactly as Task 6 declares them, JSON-serialisable, no logic; Task 6 adds `decideTransfer` beside it)

**Interfaces:**
- Produces:
  ```go
  type PurchaseKind string
  const (PurchaseKindBuy PurchaseKind = "buy"; PurchaseKindTransfer PurchaseKind = "transfer")
  // DomainPurchase gains Kind PurchaseKind (column kind TEXT NOT NULL DEFAULT 'buy')
  const (
      PurchaseTransferSubmitting PurchaseState = "transfer_submitting" // sent; outcome may be unknown
      PurchaseTransferPending    PurchaseState = "transfer_pending"    // accepted by the registrar
      PurchaseTransferRefunding  PurchaseState = "transfer_refunding"  // failed after capture; refund in flight
  )
  // purchaseDetails gains (all omitempty):
  AuthCode       string    // cleared in the move that enters transfer_submitting (r1 4) and on every pre-submit terminal path; never logged
  Nameservers    []string  // read at check, sent at submit
  SubmittedAt    time.Time
  Facts          transferFacts // Task 6: the recorded registrar, payment and refund outcomes
  CaptureBefore  time.Time // provider's authorisation deadline, or CreatedAt + 6 days when unknown (r2 5)
  Alerts         map[string]time.Time // alert kind -> last sent (24h-unknown, lapse, weekly-unknown, capture-refused, refund-failed)
  NextStatusAt   time.Time // next registrar status read: 30 minutes for the first 7 days after submit, then daily
  Resolution     string    // operator-recorded outcome for an unknown transfer: "failed" or "completed"
  ResolvedBy     string
  ```
  ```go
  func (s *Store) PendingTransfers(ctx context.Context) ([]DomainPurchase, error) // kind transfer, live
  func (s *Store) RegistrationsExpiringBefore(ctx context.Context, t time.Time) ([]DomainRegistration, error) // expires_at < t and expiry_alerted_at = 0
  func (s *Store) MarkExpiryAlerted(ctx context.Context, domain string, at time.Time) error
  ```
  Schema: `ALTER TABLE domain_purchases ADD COLUMN kind ...`, `ALTER TABLE domain_registrations ADD COLUMN expiry_alerted_at INTEGER NOT NULL DEFAULT 0` (the duplicate-column tolerant loop). The new states are live (not in `liveDomainPurchaseSQL`'s terminal list), so the one-live-purchase-per-domain index and `DomainObligations` cover transfers. `String()`/`GoString()` on `purchaseDetails` (or wherever purchases are formatted for logs) redact `AuthCode`.

- [ ] **Step 1: Write failing tests:** `TestTransferPurchaseRoundTripKindAndDetails`, `TestOneLivePurchasePerDomainAcrossKinds` (a live transfer blocks a buy of the same domain and vice versa), `TestDomainObligationsCountsPendingTransfer`, `TestPurchaseDetailsRedactAuthCode`, `TestRegistrationsExpiringBeforeAndMarkAlerted`, `TestMigrateAddsKindAndExpiryAlertedIdempotent`.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TransferPurchase|LivePurchasePerDomainAcrossKinds|DomainObligationsCountsPending|RedactAuthCode|RegistrationsExpiring|MigrateAddsKind'`; expect FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run**; expect PASS; also `-run 'StoreGate|ClaimSQL|SavedContact|MigrateDomains'`.
- [ ] **Step 5: Commit** `console: transfer purchases and registration expiry alerts in the store`.

### Task 6: The transfer engine (risky: per-task review)

**Files:**
- Create: `internal/console/domainalert.go` (pre-flight ruling: `func (s *Server) alertOperator(ctx context.Context, subject, body string) error`, the paging path `purchaseAlert` uses, returning delivery failure; `purchaseAlert` becomes a logging wrapper over it; test `TestAlertOperatorReportsDeliveryFailure`), `internal/console/domaintransfer.go`, `internal/console/domaintransfer_decide.go`, `internal/console/domaintransfer_decide_test.go` (table and simulation), `internal/console/domaintransfer_test.go`, `internal/console/domaintransfer_copy.go`
- Modify: `internal/console/domainbuy.go` (dispatch transfer-kind purchases to the transfer steps from `advancePurchaseStep`; reuse `purchaseCheckout`, `purchaseMutation`, `movePurchase`, `purchaseAlert`, `purchaseOwnerNotice`), `internal/console/server.go` (`Config.LookupNS func(ctx, name) ([]*net.NS, error)` defaulting to `net.DefaultResolver.LookupNS`, and `Config.LookupDS func(ctx, name) (bool, error)` defaulting to `lookupDS` below)
- Create: `internal/console/dnsds.go`, `internal/console/dnsds_test.go`

**Interfaces:**
- Consumes: Tasks 2-5 (`transferFacts` and the outcome enums from `domaintransfer_facts.go`); `ownLiveDomainPurchase` and the resume path in `startDomainPurchase` (`domainbuy.go:62`, `:181`) become kind-aware: a live purchase of the other kind refuses with the neutral refusal, never resumes (r1 8); `admitDomainBuy`'s entitlement, cap and linked refusals (factor the shared parts into one helper both use; buying keeps refusing every existing claim, transfers refuse only another account's claim, spec T4); `purchaseContactSelection` and the frozen-contact rules (Plan 2a Task 4); `s.claims.ListWithUnread` for the claim check.
- Produces:
  ```go
  func (s *Server) quoteTransfer(ctx context.Context, acct *Account, name string) (transferQuote, *doorRefusal)
  type transferQuote struct { Quote domainreg.Quote; Nameservers []string }
  func (s *Server) startDomainTransfer(ctx context.Context, acct *Account, name, authCode string, contact purchaseContactSelection, principal string, confirmed domainreg.Quote) (*DomainPurchase, string /*checkout URL*/, *domainreg.Quote, *doorRefusal)
  func (s *Server) advanceTransferStep(ctx context.Context, acct *Account, p *DomainPurchase) error
  func lookupDS(ctx context.Context, server string, name string) (bool, error) // DS = dnsmessage.Type(43) read as UnknownResource (no TypeDS constant); UDP to server, TCP fallback on truncation; error on SERVFAIL, mismatched ID/question, malformed reply or timeout (r1 9)
  // Config gains DNSServer string (host:port; default: the first nameserver in /etc/resolv.conf); tests point it at a local responder.
  ```
  **The settlement function** (`internal/console/domaintransfer_decide.go`, pure, no I/O):
  ```go
  type registrarOutcome int // rNotSent, rUnknown (sent, no definite answer), rPending (accepted), rCompleted, rFailed (r2 4: an enum; the reason is kept beside it)
  type paymentOutcome int   // pUnknown, pAwaiting (Checkout open, no authorisation yet: includes a declined card the customer may retry, r3 3), pAuthorised (requires_capture), pCaptured (succeeded), pCancelled (Checkout expired, authorisation cancelled or lapsed: nothing taken), pFailed (requires_payment_method or another definite failure AFTER a capture attempt, nothing taken) (r2 1)
  type refundOutcome int    // fNone, fPending (current attempt pending or requires_action), fSucceeded (current attempt succeeded AND amount and currency equal the capture), fFailed (current attempt failed or canceled)
  type transferFacts struct {
      Registrar       registrarOutcome; RegistrarReason string; Completed *registrar.Registered
      Payment         paymentOutcome
      Refund          refundOutcome; RefundAttempt int; RefundID string
      Resolution      string // operator: "", "failed", "completed"
      CaptureAttempted bool  // a capture was sent; only then can requires_payment_method mean pFailed (r3 3)
      CheckoutExpires  time.Time
      Alerts          map[string]time.Time // alert kind -> last delivered, so the function can tell sent from due (r3 4)
      Now, SubmittedAt, CaptureBefore time.Time
  }
  type transferAction int // aWait, aSubmit, aCapture, aCancelAuthorisation, aCreateRefund, aRecordDone, aRecordUnpaid, aFinishFailed, aAlert
  type transferDecision struct { Action transferAction; Alert string; Terminal PurchaseState /* "" unless the action ends the purchase */ }
  func decideTransfer(f transferFacts) transferDecision
  ```
  Decision table (exhaustive over the enums; anything not listed is `aWait`):
  - `rNotSent` + `pAwaiting` → `aWait` (Checkout open, a declined card may still be retried); `rNotSent` + `pAwaiting` past `CheckoutExpires` → `aFinishFailed` (expired, not charged) (r3 3); `rNotSent` + `pAuthorised` → `aSubmit`; `rNotSent` + `pCancelled` → `aFinishFailed` (not charged).
  - `rUnknown` → `aWait`, with `aAlert` at 24 h after submit, a day before `CaptureBefore`, then weekly; never terminal (r2 3). `Resolution` "failed" → treat as `rFailed`; "completed" → treat as `rCompleted` with the operator-confirmed registration.
  - `rPending` + `pAuthorised` → `aCapture`. `rPending` + anything else → `aWait` (a capture refused or failed is alerted once).
  - `rCompleted` + `pCaptured` → `aRecordDone` (terminal `done`). `rCompleted` + `pAuthorised` → `aCapture`. `rCompleted` + `pCancelled`/`pFailed` → `aRecordUnpaid` (terminal `unpaid`, auto-renew off, owner notice, alert). `rCompleted` + `pUnknown` → `aWait`.
  - `rFailed` + `pAuthorised` → `aCancelAuthorisation`. `rFailed` + `pCancelled`/`pFailed` → `aFinishFailed` (not charged). `rFailed` + `pCaptured`: refund `fNone` or `fFailed` → `aCreateRefund` (attempt + 1 after a failure, with an alert); `fPending` → `aWait`; `fSucceeded` → `aFinishFailed` (refunded). `rFailed` + `pUnknown` → `aWait`.
  Invariants, asserted by `TestDecideTransferSimulation` (randomized: 10,000 runs of random registrar, payment and refund answers, lost answers, provider lag and a crash after any step, replayed through the real engine over the fakes and a fresh `Server` on restart; fixed seed printed on failure):
  I1 a terminal state is only reached with `Registrar` in {rCompleted, rFailed}, an operator resolution, or `rNotSent` with nothing taken (r3 5); I2 `done` ⇒ captured; I3 `unpaid` ⇒ completed and nothing captured; I4 terminal `failed` ⇒ nothing captured, or a refund of the full captured amount and currency succeeded; I5 `RequestTransfer` is called at most once per purchase; I6 at most one refund attempt is outstanding, and a failed attempt is never selected again (r2 2); I7 the purchase stays live (counted by `DomainObligations`, holding the domain's unique index) until terminal; I8 no `AuthCode` in the record after the submit move; I9 definite registrar outcomes are sticky: a recorded `rFailed` (from a submit refusal or a status read) or `rCompleted` is never replaced by `rUnknown` or `TransferNone` (r3 1); I10 progress: once the fakes give stable definite outcomes and injected failures stop, every purchase reaches a terminal state within 20 passes, and a purchase still live after its alert thresholds has delivered each due alert exactly once per its schedule (r3 5). The simulation generates valid provider transitions (pending → completed or failed; requires_capture → succeeded or canceled; refund pending → succeeded or failed) and, separately, lost and stale observations.

  **The engine** (`domaintransfer.go`), one pass per live transfer purchase:
  1. **Gather facts:** registrar status (`TransferStatus`, at `NextStatusAt` only; before submit it is `rNotSent`; after submit, none or an error is `rUnknown` UNLESS a definite outcome is already recorded, which a read never downgrades (I9, r3 1); the reason is stored beside the outcome); payment (`PaymentCheckout` read: before any authorisation, an open session is pAwaiting whatever its PaymentIntent says, an expired one pCancelled (r3 3); after: `requires_capture` → pAuthorised, `succeeded` → pCaptured, `canceled` → pCancelled, `requires_payment_method` → pFailed only when `CaptureAttempted`, unreadable → pUnknown; `CaptureBefore` stored when the provider gives it); refund (`Refund(RefundID)`, or when `RefundID` is empty `Refunds(pi)` filtered to `Purchase` = this purchase AND `Attempt` = `RefundAttempt` (r2 2), ignoring other attempts; a persisted unsent attempt (below) is reconciled by that list before it is resent).
  2. **Decide:** `decideTransfer(facts)`.
  3. **Act**, then record facts and the result in one CAS move: `aSubmit` is the at-most-once submit (CAS to `transfer_submitting` clearing `AuthCode`, then `RequestTransfer` from memory; a crash after the move is `rUnknown`, settled only by status or an operator; a definite `ErrRefused` reply is recorded as `rFailed` with its reason in the following move and is sticky, I9, r3 1); `aCapture` `PrepareCapture(pi, id+":capture")`, recording `CaptureAttempted` in the move before the send (r3 3); `aCancelAuthorisation` `PrepareCancelPayment`; `aCreateRefund` (r3 2): FIRST one CAS move that sets `RefundAttempt` to the new attempt, clears `RefundID` and stores the `Prepared` request from `PrepareRefund(pi, id, attempt, fmt.Sprintf("%s:refund:%d", id, attempt))` (the persist-before-send contract at `billing.go:238`, as `CheckoutPrepared` does); then send that stored request and record `RefundID` from the reply. After a crash or lost reply, the next pass lists refunds for this purchase and attempt and adopts the one it finds; only when none exists is the stored request resent; `aRecordDone`/`aRecordUnpaid` the idempotent registration helper (r1 5) then the terminal move; `aFinishFailed` the terminal move; `aAlert` `alertOperator` (Task 7), recording the send only on delivery.
  Whatever a send answers, the next pass's fact gathering, not the send's reply, decides what happened.
  **Operator resolution (r2 3, r3 6):** `POST /api/cli/system/domains/purchases/{id}/resolve` `{"outcome":"failed"|"completed","note"}`, authorised by `apiSystemOperator` (`internal/console/apisystem.go:49`: a person on the store's system-operator list; no ops-account-owner fallback), service-closed (`svcrole.Set{}`), audited; only for a transfer whose registrar outcome is `rUnknown`; records `Resolution` and `ResolvedBy`. "completed" requires the registrar's `Lookup` to show the domain in our account (its `Registered` becomes `Completed`).
  Start refusals, all before Checkout: the Global Constraints list, plus `CheckTransfer` and `QuoteTransfer` errors mapped to plain copy (`domaintransfer_copy.go`, drafts). Nameservers come from `LookupNS` (lower-case, trailing dot stripped, sorted); none or an error → refusal. `LookupDS` true → the DNSSEC refusal; error → "couldn't check, try again" refusal (fail closed).

- [ ] **Step 1: Write failing tests:** `TestDecideTransferTable` (every row of the decision table above, incl. pFailed after completion → unpaid, an empty-reason rFailed after capture → refund, a failed refund attempt → a new attempt), `TestDecideTransferSimulation` (invariants I1-I8, randomized as above), and on a transfer fixture beside `newPurchaseFixture`: `TestTransferHappyPathRecordsRegistrationWithoutZone` (nameservers sent = those read; registrant frozen; registration ZoneID ""; expiry from the fake; captured once; claims untouched), `TestTransferStartRefusals` (table: not registrable, TLD unmarked, premium, already ours, another account's apex claim, own apps' claims ALLOWED, DS present, DS lookup error, NS unreadable, empty NS, check says locked, daily cap, registrar balance short, sponsored account allowed), `TestTransferUnknownStaysLiveBlocksDeletionAndSecondStart` (r2 3), `TestTransferOperatorResolveOnlyForUnknownAndAudited` (a listed system operator allowed; an ops-account owner not on the list, an ordinary account owner and a service principal refused), `TestTransferSubmitRefusalIsStickyAgainstLaterNone` (r3 1, incl. restart), `TestTransferReplacementRefundSurvivesCrashPastKeyRetention` (r3 2: R0 failed and still listed, R1 succeeded with its reply lost, restart: R1 adopted, no third refund), `TestTransferDeclinedCardThenRetriedInSameCheckout` (r3 3: a decline, a worker pass and a restart, then authorisation: the transfer submits), `TestDecideTransferAlertsOncePerSchedule` (r3 4), `TestTransferCaptureBeforeDrivesLapseAlert` (r2 5: authorisation observed late; the alert still comes a day before the provider's deadline; fallback CreatedAt + 6 days), `TestTransferRefundIgnoresFailedEarlierAttemptInList` (r2 2), `TestTransferAuthCodeClearedAtSubmitAndNeverLogged` (Review Focus 4), `TestTransferAuthCodeClearedOnEveryPreSubmitTerminal`, `TestTransferCompletionReplayAfterCrashBetweenInsertAndMove`, `TestBuyAndTransferResumeOnlyTheirOwnKind`, `TestTransferStatusCadence` (30 minutes for 7 days after submit, then daily), `TestLookupDSAnswersAndFailures` (a local responder on an ephemeral 127.0.0.1 port via `Config.DNSServer`: DS present, NODATA, NXDOMAIN, SERVFAIL, mismatched ID, malformed, timeout, truncated UDP then TCP; no network).
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestDecideTransfer|TestTransfer|TestLookupDS|TestBuyAndTransfer'`; expect FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** the same plus `-run 'TestPurchase|TestStart|DomainBuy|APIDomain'` (buying unchanged); expect PASS. The operator resolve route joins the route registers and parity (Global Constraints).
- [ ] **Step 5: Commit** `console: transfer engine (submit, capture on acceptance, wait, refund)`.
- [ ] **Step 6: Astra and Fable task review** (money flow, secret handling, termination of every path).

### Task 7: Operator alert before any registration expires

**Files:**
- Create: `internal/console/domainexpiry.go`, `internal/console/domainexpiry_test.go`
- Modify: the purchase pass start (`StartDomainPurchasePass` in `domainbuy.go`) or `jobs.go` to run it once a day

**Interfaces:**
- Consumes: Task 5 `RegistrationsExpiringBefore`, `MarkExpiryAlerted`; `purchaseAlert`.
- Consumes (r1 6): Task 6's `alertOperator` (returns delivery failure). Produces: `func (s *Server) domainExpiryPass(ctx context.Context, now time.Time) error`: for each registration expiring within 60 days and not alerted, page the operator naming the domain, account and date ("nothing renews domains yet"), and mark it only when `alertOperator` returned nil. Console.db only; no registrar or bucket calls.

- [ ] **Step 1: Write failing tests:** `TestExpiryPassAlertsOnceAtSixtyDays`, `TestExpiryPassIgnoresLaterExpiries`, `TestExpiryPassRetriesAfterFailedDelivery` (first page fails, not marked; next pass delivers and marks).
- [ ] **Step 2: Run** `go test ./internal/console/ -run ExpiryPass`; expect FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run**; expect PASS.
- [ ] **Step 5: Commit** `console: alert the operator 60 days before a registration expires`.

### Task 8: Plan 2a paths for a domain with no Carloku zone

**Files:**
- Modify: `internal/console/domainpoint.go`, `internal/console/domainpoint_test.go`, `internal/console/accountdomainspage.go`, `internal/console/templates/account_domain.html`, `internal/console/accountdomains_copy.go`, `internal/console/accountdomainspage_test.go`

**Interfaces:**
- Consumes: Task 5 (`DomainRegistration.ZoneID == ""` marks DNS hosted elsewhere).
- Produces: `pointBoughtDomain` refuses a registration with `ZoneID ""` before any write, with a draft "its DNS is hosted elsewhere; attach its addresses on the app" message. The domain page for such a registration renders Addresses, Renewal (expiry, next year's price), Registered to, the records to set at its DNS host (the registered-elsewhere `claimDNSAdvice` table), and a "DNS hosted elsewhere" line; no Point form. Registered-elsewhere domain pages and cards gain "Move to Carloku" for owners when `domainBuyReady` (a link to Task 9's form); a domain with a live transfer shows its transfer card link instead.

- [ ] **Step 1: Write failing tests:** `TestPointRefusesDomainWithoutZone` (no SetManaged, no attach), `TestTransferredDomainPageShowsDNSElsewhere`, `TestElsewhereDomainOffersMoveToCarloku` (owner yes, member no, buy door off no), `TestDomainWithLiveTransferLinksItsCard`.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'PointRefusesDomainWithoutZone|TransferredDomainPage|MoveToCarloku|LiveTransferLinks'`; expect FAIL.
- [ ] **Step 3: Implement**; strings as drafts.
- [ ] **Step 4: Run**; expect PASS; also `-run 'TestPoint|DomainPage|DomainsOverview|AccountDomain'`.
- [ ] **Step 5: Commit** `console: bought domains with DNS hosted elsewhere; Move to Carloku`.

### Task 9: Transfer form, start door and the transfer card (risky: per-task review)

**Files:**
- Create: `internal/console/accountdomaintransfer.go`, `internal/console/accountdomaintransfer_test.go`, `internal/console/templates/account_domain_transfer.html`
- Modify: `internal/console/appdomainbuy.go` (the purchase card renders transfer-kind stages), `internal/console/templates/domain_buy.html`, `internal/console/routedecls.go`, the route registers and parity (Global Constraints), `internal/console/perfwalk_test.go` (a `perfTargets` entry for `GET /a/{sqid}/domains/{domain}/transfer`, with its registrar, catalog, saved contact, `LookupNS` and DNS server seeded from fakes, no public network; r1 7) and `internal/console/testdata/perf-budgets.txt`

**Interfaces:**
- Consumes: Task 6 `quoteTransfer`, `startDomainTransfer`; Plan 2a's owner/CSRF/`domainBuyReady` gate (`domainBuyBrowserGate`, account form) and saved-contact picker.
- Produces routes (owners, CSRF on POST, `Gate: gateNoHostClaim`):
  - `GET /a/{sqid}/domains/{domain}/transfer`: the form (Task 1 mockup): before-you-start lines, auth code (`type="password"`, `autocomplete="off"`), Registered to, summary with price and the nameservers kept (from `quoteTransfer`), Pay.
  - `POST /a/{sqid}/domains/{domain}/transfer`: re-quotes (Plan 1's `price_changed` path), calls `startDomainTransfer`, 303 to Checkout. The auth code travels only in the POST body; a re-shown form after a refusal never echoes it.
  - The purchase card at `/a/{sqid}/domains/purchases/{id}` shows the transfer stages (Paid, Sent, Waiting for the current registrar, Done / Failed with Refunded or Not charged) and polls the status JSON, which gains `"kind"`.

- [ ] **Step 1: Write failing tests:** `TestTransferFormShowsNameserversAndPrice`, `TestTransferPostRedirectsToCheckout`, `TestTransferFormNeverEchoesAuthCode` (after a refusal the body lacks the code), `TestTransferDoorsOwnerOnlyCSRFAndBuyDoorOff`, `TestTransferCardStages` (pending, done, failed refunded, failed not charged), `TestPurchaseStatusJSONHasKind`.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TransferForm|TransferPost|TransferDoors|TransferCard|PurchaseStatusJSONHasKind'`; expect FAIL.
- [ ] **Step 3: Implement**; strings as drafts.
- [ ] **Step 4: Run**; expect PASS; the register tests (`SvcRoutes|APILinks|ClaimInvariant|LinkedPolicy|Parity|ClaimConsoleRouteCensus|SubmissionGate`), `go test ./internal/parity/`, and the perf walk (`TestConsoleScreensMeetTheBudget`) with an `over:` record if the form's first view passes 500 ms.
- [ ] **Step 5: Commit** `console: transfer form, start door and transfer card`.
- [ ] **Step 6: Astra task review** (security gates, the auth code in transit).

### Task 10: CLI and its API door

**Files:**
- Modify: `internal/console/apidomainbuy.go`, `internal/console/apidomainbuy_test.go`, `internal/console/routedecls.go` (+ registers)
- Create: `domains_transfer_cli.go`, `domains_transfer_cli_test.go`; Modify: `domains_cli.go` (verb), `domains_buy_copy.go`, `apimode.go` (beside `postDomainPurchase`), `parity/parity.tsv` + clireg node, `docs/site/cli.md`

**Interfaces:**
- Produces API (persons only, owners, `domainBuyAPIGate`, service-closed, `gateNoHostClaim`): `POST /api/cli/accounts/{account}/domains/transfers/check {"name"}` → `{"domain","price","currency","nameservers":[...]}` or a refusal; `POST /api/cli/accounts/{account}/domains/transfers {"name","auth_code","contact_id"|"contact","currency","price"}` → `{"id","checkout_url","state"}`. Status uses the existing purchase status door (`"kind":"transfer"`).
- Produces CLI: `carlos domains transfer <name> --auth-code <code|-> [--contact <id> | --contact-file f] [--yes] [--no-wait]`: shows price and the nameservers kept, confirms, prints the Checkout link, then waits (as `buy`'s `waitDomainPurchase`, printing each new state once) until done/failed, with no wait for `live` (DNS is elsewhere). `--auth-code -` reads one line from stdin; the code never appears in output.

- [ ] **Step 1: Write failing tests:** API `TestAPITransferCheckAndStart`, `TestAPITransferOwnerOnlyServiceClosed`; CLI `TestDomainsTransferPrintsNameserversAndCheckout`, `TestDomainsTransferReadsAuthCodeFromStdin`, `TestDomainsTransferWaitsToDoneOrFailed`, `TestDomainsTransferNeverPrintsAuthCode`.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestAPITransfer'` and `go test . -run 'TestDomainsTransfer'` (TMPDIR per Global Constraints); expect FAIL.
- [ ] **Step 3: Implement**; strings as drafts.
- [ ] **Step 4: Run**; expect PASS; `go test . -run 'CLIGolden|Parity|CLIReg'` (re-record the golden corpus for the new verb), `GOOS=darwin go build ./...`, `GOOS=windows go build ./...`.
- [ ] **Step 5: Commit** `cli: carlos domains transfer`.

### Task 11: Copy pass

- [ ] **Step 1:** Brief for Luna (delegated copy review), as Plan 2a's `docs/superpowers/specs/LUNA-COPY-BRIEF-DOMAINS-2A.md`: every new string with where it shows (kit mockup paths), and the facts that must stay true: the domain's DNS and email don't change; a year is added; nothing is taken for a transfer that doesn't happen (refunded or not charged); the transfer can take up to five days and can be approved sooner at the current registrar; no registrar or DNS host names; nothing renews yet.
- [ ] **Step 2:** Run the Luna pass; apply the table verbatim; resolve flags with Luna, not by hand.
- [ ] **Step 3:** Pin approved strings (`approved_account_domains_copy_test.go` or a twin); `go test . ./internal/console/ -run Approved`.
- [ ] **Step 4: Commit** `domains: approved transfer copy (Luna pass TRANSFERS-1)`.

### Task 12: Census, review, merge, release and the first transfer

- [ ] **Step 1: Census, both inventories (r1 11).** (a) Root reads: `make census-card`, CLAIMS for the CLI units, `make census-propose NAME=domain-transfers CLAIMS=<file>`. (b) Record writes: `routeDecls` and `linkedPolicies` change, so add a layer `internal/provision/domain_transfers_census_test.go` on top of the current tip's layer (as `domains_plan_2a_census_test.go` did), re-pinning those units with no class or kind change, wire it into `plan9_b8_census_test.go`, and add the file to `scripts/gitleaks-gate/notscanned.go`. Run `go test ./internal/provision/ -run 'Plan9B8|Plan14|Census'` and `make gitleaks`. Astra gives a verdict on both on #280.
- [ ] **Step 2:** Whole-branch review, Astra and Fable on one brief; one fix wave; scoped re-review. `make code-health`; CI green.
- [ ] **Step 3:** Merge (squash, subject under 80 characters) with Paul's go; release with a dev roll per the release recipe, coordinated on #421.
- [ ] **Step 4: Dev witness:** the form and card on the dev console; `carlos domains transfer` against dev up to the registrar call (the Openprovider sandbox cannot complete a real transfer): refusals (DS, unreadable NS, unmarked TLD) and one submit that the sandbox refuses, ending Failed with the authorisation cancelled.
- [ ] **Step 5: Flagship and the first real transfer** (Paul's GO): mark `com` transferable in the flagship catalog; Paul unlocks rushedsunlight.com at eNom and supplies the auth code (he types it, or pipes it to `--auth-code -`); record each state with timestamps, the nameservers before and after (unchanged), MX unchanged, the new expiry, and the capture.
