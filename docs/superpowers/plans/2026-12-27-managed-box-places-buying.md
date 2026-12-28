# Buying and enforcing box places: implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** An owner buys box places by the month, and no box is created without a paid place.

**Architecture:** Box prices are a separate setting. One function classifies every subscription as plan, boxes or unknown, and the existing sync routes on it. A box purchase reuses the plan's checkout intents and operation journal, with its own intent table and its own row of stored facts. Every purchase and every box creation reads Stripe again under the account's billing lock.

**Tech stack:** Go, SQLite, the existing `billing`, `billingstripe`, `billingtest` and `console` packages.

**Spec:** `docs/superpowers/specs/2026-12-27-managed-fleet-billing-design.md` (slice 2). Slice 1 (`Subscription.Role`, the role guard in `decideBilling`) is done.

## Global constraints

- No amount or Stripe ID in this repository, tests aside.
- No box prices set: nothing changes, no new Stripe request, no new refusal.
- Box prices set but unreadable: no box can be bought or created, and yearly billing carries on.
- Lock order: platform lifecycle, billing hold, fleet. No SQL transaction is open across a Stripe request.
- No new regular polling, apart from the hourly read of a recorded live box subscription.
- Every sentence a person reads goes through Paul's copy review and is applied as approved. Until then it is marked `// COPY`.
- Only targeted `-run` tests on this machine. CI runs the rest.

## Review focus

1. A yearly subscription that someone edits to carry the role or a box price: its end still applies, but it grants nothing new and raises no limit (Task 3).
2. Two create requests for the last place, for different fleets, at once: one succeeds (Task 5).
3. A renewal invoice still in draft, and an unpaid increase after a paid renewal: places stay (Task 2).
4. A database restored to before a purchase: the paid places are found, and nothing is sold twice (Tasks 4 and 5).
5. An abandoned card-setup or domain checkout: it does not block buying places (Task 4).

---

### Task 1: Box prices

**Files:** create `internal/billing/boxprices.go` and `_test.go`; modify `internal/billing/billing.go` (`Provider`), `internal/billingstripe/adapter.go`, `internal/billing/billingtest/fake.go`, `cmd/console/billing.go`, `internal/console/billing.go`.

**Interfaces, produces:**

```go
type BoxPrice struct {
	Price   string   `json:"price"`   // provider price ID
	Amount  int64    `json:"amount"`  // minor units a month, before VAT
	Earlier []string `json:"earlier"` // former price IDs of this size and currency, still recognised
}
type BoxPrices struct {
	Sell  bool                           `json:"sell"`
	Sizes map[string]map[string]BoxPrice `json:"sizes"` // size, then currency
}
type BoxPriceRef struct{ Size, Currency string }
func ParseBoxPrices(raw string) (*BoxPrices, error)
func (p *BoxPrices) Lookup(priceID string) (BoxPriceRef, bool) // nil receiver: false
// Provider gains:
CheckBoxPrices(ctx context.Context, p *BoxPrices) error
// console.BillingConfig gains:
Boxes *billing.BoxPrices; BoxesBroken bool
// billingRuntime gains: boxesReady atomic.Bool
```

- [ ] Test `TestParseBoxPrices`: a good value; then refusals for an unknown field, no sizes, a size without every currency in `plans.SoldCurrencies`, an amount of 0, a malformed price ID, and one price ID used twice (in `earlier` too).
- [ ] Implement with `DisallowUnknownFields` and the 64 KiB bound the price map uses.
- [ ] Test `TestCheckBoxPrices` in `billingstripe`: refuses a yearly price, the wrong amount or currency, an inactive price and the wrong mode. It checks `Price` only, never `Earlier`. Implement beside `priceProblem`, sharing its currency, amount and tax checks.
- [ ] Test `TestBillingConfigBoxPrices` in `cmd/console`: `CARLOS_BILLING_BOX_PRICES` unset gives nil and not broken; malformed gives `BoxesBroken` with a logged line that names the variable and not its value, and a nil error; a price ID that is also in `CARLOS_BILLING_PRICES` is broken.
- [ ] In `billingReadyCheck`, run `CheckBoxPrices` after the yearly check. A failure leaves `boxesReady` false and `ready` as it was.
- [ ] Commit: `billing: monthly box prices, in their own setting`

### Task 2: What a subscription is, and whether its month is paid

**Files:** modify `internal/billing/billing.go`, `internal/billingstripe/{client,adapter,prepared}.go`, `billingtest/fake.go`; create `internal/billing/boxes.go` and `_test.go`.

**Interfaces, produces:**

```go
// billing.Subscription gains:
PeriodPaid bool // running, and the first or renewal invoice of this period is paid or still a draft renewal
// billing.CheckoutRequest and billing.CheckoutInfo gain:
Role string // metadata role; "" is a plan
const RoleBoxes = "boxes"
type SubscriptionKind int
const ( SubPlan SubscriptionKind = iota; SubBoxes; SubUnknown )
// ClassifySubscription returns the places by size for SubBoxes, and why for SubUnknown.
func ClassifySubscription(sub *Subscription, p *BoxPrices) (SubscriptionKind, map[string]int, error)
```

- [ ] Test `TestPeriodPaid` in `billingstripe`, a table of status, `billing_reason` and invoice status:

| status | reason | invoice | paid |
|---|---|---|---|
| active | subscription_create | paid | yes |
| active | subscription_create | open | no |
| active | subscription_cycle | paid, draft | yes |
| active | subscription_cycle | open, void, uncollectible | no |
| active | subscription_update | any | yes |
| active | none sent, or a reason not listed here | any | no |
| past_due, trialing, unpaid, incomplete, canceled | any | any | no |

- [ ] Decode `billing_reason` beside the invoice status and set `PeriodPaid`.
- [ ] Test `TestClassifySubscription`: no role and no box price is a plan, whatever else it holds; the role with every line a box price in the subscription's currency is boxes, with its places, on an earlier price ID too; unknown for a role other than `boxes`, a box price with no role, a yearly line among boxes, the wrong currency, a size twice, a quantity below 1, and `ItemsComplete` false with the role. With nil prices, no role is a plan and any role is unknown.
- [ ] `PrepareCheckout` writes `role` in the session and subscription metadata only when it is set. A test pins that the plan checkout's bytes are unchanged. Sessions read back carry `Role`.
- [ ] Commit: `billing: tell a box subscription from a plan`

### Task 3: Recording box subscriptions, and keeping them away from the plan

**Files:** create `internal/console/boxbilling.go`, `boxbillingstore.go` and tests; modify `billingsync.go`, `billingops.go`, `billingpass.go`, `billingcheckout.go`, `billingretire.go`, `billingstore.go`, `apibilling.go`, `opactions_policy.go`, `store_gate.go`.

**Interfaces:** consumes Task 2. Produces:

```go
// Table billing_boxes, one row an account.
type boxBilling struct {
	AccountID                       int64
	Subscription, ProviderStatus    string
	Currency                        string
	Places                          map[string]int // by size, as last read; {} for a subscription that isn't ours
	PeriodPaid, Live, Collecting    bool
	PendingUpdate, CancelAtPeriodEnd bool
	PeriodEnd, SyncedAt             time.Time
}
func (b *boxBilling) granted() map[string]int // Places when PeriodPaid, else empty; nil receiver: empty
func (s *Store) BoxBilling(accountID int64) (*boxBilling, error)
func (s *Store) PutBoxBilling(b boxBilling) error
func (s *Store) LiveBoxBilling(afterAccountID int64, limit int) ([]boxBilling, error)
type boxDecision struct { Save bool; Next boxBilling; Problem *problemNote }
func decideBoxes(in boxInput) boxDecision
// syncSubscriptionReadLocked also returns the kind:
(*billing.Subscription, billing.SubscriptionKind, error)
```

- [ ] Test `TestDecideBoxes`: the wrong mode or account is a problem; a live one beside a recorded live one is `second_subscription`; an ended one beside another is nothing; a replacement after the end is adopted; the recorded one always saves its facts, with no places once it is unknown.
- [ ] Route in `syncSubscriptionReadLocked`, by ID first and then by kind. The recorded plan takes the plan path and the recorded box subscription the box path. Anything else goes by `ClassifySubscription`. Unknown and live opens `unrecognised`; unknown and ended is nothing. With `BoxesBroken`, a role is logged and nothing is saved or opened.
- [ ] A recorded plan that now classifies as unknown: `decideBilling` treats it as unrecognised, so it opens a problem and changes no plan, and its end still applies. Test `TestEditedPlanGrantsNothingNew`: with the role added, a pack raise in the same read isn't granted, and a cancel moves the account to the default plan.
- [ ] Extend `TestAnotherSubscriptionNeverMovesThePlan` to run with box prices set, and assert the box row in each order as well as the plan.
- [ ] `finishOpLocked` applies its read through the same routing. An `opBoxes` operation is only ever read and settled there, never sent again. Test: a lost answer that Stripe applied settles, and one it never saw stays unresolved with no second request.
- [ ] The hourly pass reads `LiveBoxBilling` too. Test that an account with no box subscription costs no extra request.
- [ ] The plan checkout's "already" check counts only subscriptions whose kind isn't `SubBoxes`. Test: an account with live boxes and an ended plan can buy a plan.
- [ ] `accountSubscribed` is true for a live box row, and for an open problem that names a subscription not known to have ended. Test both in `TestModeratorMayTouch…`.
- [ ] The retirement gate: resolve the box checkout as it does the plan's, then refuse with `delete.boxes` while any box subscription is live, set to end or not.
- [ ] Closing an `unrecognised` problem syncs the subscription first and resolves the problem if it is now recognised. A corrected box price setting then recovers a paid purchase without polling. Test it.
- [ ] Commit: `console billing: record box subscriptions beside the plan`

### Task 4: Buying, buying more and stopping

**Files:** create `internal/console/boxbuying.go` and `_test.go`; modify `billingstore.go` (intents), `billingcheckout.go`, `billingpass.go`, `routedecls.go`.

**Interfaces, produces:**

```go
// checkoutIntent gains Role. Rows with RoleBoxes live in billing_box_checkout_intents,
// which has the same columns; Packs holds places by size. Store methods pick the table by role:
func (s *Store) BoxCheckoutIntent(accountID int64) (*checkoutIntent, error)
// CheckoutIntentBySession and the non-terminal listing read both tables.
const opBoxes = "boxes"
type boxAsk struct { Size string; Places int; Confirmed bool } // Places is the new total of that size
type boxReply struct { URL string; Change changeReply }          // URL: the payment page
func (s *Server) buyBoxesLocked(h billingHold, ctx context.Context, acct *Account, snap managedConfigSnapshot, ask boxAsk, now time.Time) (boxReply, error)
func (s *Server) stopBoxesLocked(h billingHold, ctx context.Context, acct *Account, now time.Time) (changeReply, error)
func (s *Server) boxSaleRefusal(acct *Account, snap managedConfigSnapshot, size string, total int) error
// readBoxesLocked reads every live subscription of the customer and syncs each, then answers the box row.
func (s *Server) readBoxesLocked(h billingHold, ctx context.Context, acct *Account, now time.Time) (*boxBilling, *billing.Subscription, error)
```

Routes, both for owners with CSRF: `POST /a/{sqid}/billing/boxes`, `POST /a/{sqid}/billing/boxes/stop`.

The order inside `buyBoxesLocked` is the design:

1. Refuse while the account is being deleted, has an open billing problem, or `boxSaleRefusal` says no. That covers: sales off or prices not ready, managed fleets off or without providers, the account not allowed, a plan that is unpaid or has no fleets, a size in no region, and a total of all sizes above the account's limit. It makes no Stripe request.
2. Settle our own box checkout if one is unfinished. Completed: go on. Open and for the same request: answer its URL. Open for another: expire it. Still unclear: refuse.
3. List the customer's checkout sessions from the last `checkoutLifetime`. Refuse while an open one has the box role.
4. `readBoxesLocked`. Any Stripe error refuses.
5. No live box subscription: a new intent with the role, in the plan's currency, through `createSessionLocked`.
6. A live one: settle its outstanding operation, and refuse if it is still outstanding. Refuse unless the month is paid, nothing is pending or being collected, and it isn't set to end. Refuse fewer or the same. Unconfirmed: a quote. Confirmed: one `opBoxes` change with `ProrateNow`, on the size's existing line, or a new line of the current price.

- [ ] Test `TestBuyBoxesRefusals`: one row for each refusal in step 1, each making no provider request.
- [ ] Test `TestBuyFirstBoxes`: one checkout, monthly price, plan currency, role set, house coupon for a house account; places appear only once paid.
- [ ] Test `TestBuyBoxesAfterALostWebhook` and `TestBuyBoxesAfterARestore`: a paid subscription the console never recorded is found in step 4 and nothing is sold twice. An open box session the console has no row for refuses; an open setup or domain session doesn't.
- [ ] Test `TestCheckoutCompletesBetweenTheReads`: the session completes after step 3's list, and step 4 sees its subscription.
- [ ] Test `TestRaiseBoxes`: a quote, then one charge; a declined card changes nothing; a pending payment and a lost answer each block the next purchase and send nothing twice.
- [ ] The estimate uses the days in the current month: `prorateMonthly(amount, qty, now, periodStart, periodEnd)`, rounded up. Add `PeriodStart` to `billing.Subscription`.
- [ ] A confirmed raise needs `requireFreshAuth` before the hold, as packs do. The first purchase doesn't, as the plan's checkout doesn't: the owner enters the card at Stripe.
- [ ] Stopping is one `opRenewal` on the box subscription. It is allowed while sales are off, a problem is open or the plan has ended. Test each.
- [ ] Commit: `console billing: buy box places, buy more, stop`

### Task 5: No box without a place

**Files:** create `internal/console/boxplaces.go` and `_test.go`; modify `managedhistory.go`, `managedstore.go`, `managedapi.go`, `managedview.go`.

**Interfaces, produces:**

```go
// boxPlaces is what the account has paid for, read just now. nil: places aren't enforced here.
type boxPlaces struct{ Paid map[string]int }
func (s *Server) boxPlacesLocked(h billingHold, ctx context.Context, acct *Account, now time.Time) (*boxPlaces, error)
// managedPlacesUsed counts by size: boxes neither terminated nor confirmed lost, plus
// boxes an open operation asked for and hasn't been given a row for yet.
func managedPlacesUsed(ctx context.Context, q managedQuerier, account string) (map[string]int, error)
// managedRequest gains Places *boxPlaces, read by ReserveManaged. It is no part of
// managedPayload, so a replay with other places is still the same request.
// fleetShowReply and fleetShowPlan gain, only when enforced:
Places *fleetShowPlaces `json:"places,omitempty"` // {size, paid, used}
```

- [ ] `reserveManagedFleetChecked`: after the lifecycle lock and the replay lookup, take the billing hold and read the places, then take the fleet lock. Keep the hold until the reservation commits. A replayed request never reads Stripe.
- [ ] `boxPlacesLocked` answers nil when billing is off, when prices were never configured, and for the ops account. It refuses with 503 when prices are broken or Stripe can't answer, and answers no places for an account with no customer, without a request.
- [ ] In `ReserveManaged`'s transaction, before the operation is inserted: refuse with 409 and code `places` when the used plus requested boxes of the size exceed the paid ones. The limits stay as they are, and `managedAllocate` doesn't ask again for an operation that already holds its places.
- [ ] Test `TestReserveNeedsAPlace`: none paid; the wrong size; exactly enough; a removed box frees its place only once terminated; a confirmed-lost box frees it; an add waiting for storage holds it.
- [ ] Test `TestTwoReservationsShareNoPlace` with two fleets at once, under `-race`.
- [ ] Test `TestPlacesFollowTheMoney`: past due, ended or unknown subscriptions refuse; a draft renewal doesn't; Stripe being down refuses with 503 and writes nothing.
- [ ] A seeded simulation, `TestPlacesInvariant`: 300 random runs of buy, raise, decline, renew, fail, stop, create, remove, lose and restore. After each step, no box was created beyond the places paid for at that moment, and no charge was made twice.
- [ ] The plan endpoint makes the same check, so `carlos fleets create` refuses before it asks for confirmation.
- [ ] Commit: `managed fleets: a box needs a paid place`

### Task 6: The Billing page and the CLI

**Files:** modify `internal/console/{billingpage,billingpage_copy}.go`, `internal/console/templates/billing.html`, the CLI's `fleets_managed.go` and `fleets.go` at the repository root, `docs/site/cli.md`.

- [ ] Draft every string, with a preview of the Billing page, and send it to copy review. Nothing below ships without its result.
- [ ] A Boxes section under the plan's own controls, shown when sales are on or the account has a live box subscription. Each size: its price, the places paid and in use, a quantity and a button. Then the renewal date, and Stop, which names the boxes that will be stopped and when. Members see it without controls. It reads stored facts and makes no Stripe request.
- [ ] States with their own line: not paid, payment pending, checkout open, set to end, sales off, plan ended.
- [ ] `create` and `boxes add` print the console's refusal with the Billing page's address. `show` prints places paid and in use.
- [ ] Page tests for each state, at 390px and 1280px, and for a member.
- [ ] Commit: `console: the Boxes section on the Billing page`

### Task 7: Operator documents

**Files:** modify `docs/managed-fleets-runbook.md`, the changelog entry (`internal/changelog`), the configuration reference in `docs/site`.

- [ ] The restore steps start the restored console without `CARLOS_MANAGED_FLEETS_BACKEND` every time. With it unset, set `enabled` to `false`, do the checks, and only then set it again. First prove with a test that the settings can be written while it is unset; if they can't, allow that.
- [ ] A step to settle the account's customer, open checkouts and purchases before turning managed fleets back on.
- [ ] How to set prices, turn sales off and give an account fewer places (spec rule 10).
- [ ] The rollback floor: this release, once a place has been sold.
- [ ] Part of Task 6's copy review. Commit: `docs: running paid managed fleets`

## Before the merge

- [ ] Astra reviews the branch, three rounds at most.
- [ ] CI passes on the branch with main merged in.
- [ ] Paul's go. Box prices stay unset everywhere until slices 3 and 4 are done.
