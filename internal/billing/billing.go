// Package billing is the provider-neutral boundary between the console and
// a billing provider (spec 2026-10-20-plans-caps-packs-design.md §10).
// The console imports only this package; an adapter (internal/billingstripe)
// implements Provider.
//
// A subscription is what the provider says when asked, never what an event
// body claims: an event only names which subscription to read.
package billing

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/carlosframework/platform/internal/plans"
)

// State is a subscription's provider status mapped onto what the plan
// does with it.
type State string

const (
	// StatePaid keeps paid limits: active, trialing and past due (spec
	// §9.2: paid limits while the provider retries).
	StatePaid State = "paid"
	// StatePending changes nothing: a subscription not yet paid for.
	StatePending State = "pending"
	// StateEnded drops the account to the default plan.
	StateEnded State = "ended"
)

// Item is one line of a subscription: a price and its quantity. ItemID is
// the provider's id for the line, which a ChangeRequest names.
type Item struct {
	ItemID   string
	PriceID  string
	Quantity int64
	Currency string
}

// Subscription is a fresh read of one subscription at the provider.
type Subscription struct {
	ID, Customer   string
	Account        string // the account sqid the purchase metadata names
	Role           string // what the metadata says it pays for; "" is the plan
	ProviderStatus string // the provider's own word, for operators
	State          State  // the adapter's mapping: what the plan does with it
	// Live is settlement, separate from entitlement: true while the
	// provider may still charge or collect on the subscription (active,
	// trialing, past due, incomplete, unpaid). An unpaid subscription has
	// lost paid limits (State ended) but is still live, so a billing problem
	// on it cannot be closed until it is cancelled at the provider.
	Live bool
	// Billable is the provider counting the subscription as running and
	// charging (the billing dashboard's paying, with a payment received):
	// not a trial, not waiting for its first payment, not ended.
	// RenewalFailing is a renewal charge failing while the provider
	// retries; the subscription stays Billable meanwhile.
	Billable, RenewalFailing bool
	Currency                 string
	LiveMode                 bool
	PeriodStart, PeriodEnd   time.Time
	CancelAtPeriodEnd        bool
	// PeriodPaid is stricter than State: the subscription is running, and
	// the invoice that opened this period (the first, or a renewal) is paid,
	// or is a renewal the provider is still drafting. An unpaid charge for a
	// change made since doesn't count against it.
	PeriodPaid    bool
	Items         []Item
	ItemsComplete bool // false when the provider said there are more items than it sent
	// PendingUpdate is a charged change waiting for its payment (provider
	// fact 8): its items are not applied, and it is dropped at
	// PendingExpires unless paid first.
	PendingUpdate  bool
	PendingExpires time.Time
	// Collecting is the provider still trying to collect an open invoice on
	// the subscription.
	Collecting bool
	// ProviderTime is the read's Date header; zero when the response had
	// none.
	ProviderTime time.Time
	// Annual is what the next year will charge: after discounts, before
	// tax, in minor units of Currency. AnnualKnown is false when the
	// adapter could not tell, and Annual is then 0.
	Annual      int64
	AnnualKnown bool
	// FreshRead is true only on a Provider.Subscription read. A write's
	// answer leaves it false, and the sync then keeps the stored Annual.
	FreshRead bool
}

// Renewing is a live subscription that will renew at its period end.
func (s *Subscription) Renewing() bool { return s.Live && !s.CancelAtPeriodEnd }

// EventKind says what an event asks the console to re-read.
type EventKind string

const (
	EventSubscription EventKind = "subscription"
	EventCheckout     EventKind = "checkout"
	EventIgnored      EventKind = "ignored"
	// EventPayment says money moved on a charge: Event.Object is the
	// charge id.
	EventPayment EventKind = "payment"
)

// Event is a verified provider event, reduced to what to read next.
type Event struct {
	ID       string
	Kind     EventKind
	Object   string // the subscription, checkout or charge id
	LiveMode bool
}

// MaxListPages bounds every exhaustive list: at most this many pages of up
// to 100, else ErrIncomplete (Invariant 3).
const MaxListPages = 10

// Proration is how a change is charged.
type Proration string

const (
	// ProrateNone changes quantities with no charge: reductions and
	// restores, which take effect for the next renewal's invoice.
	ProrateNone Proration = "none"
	// ProrateNow charges the prorated difference at once and applies the
	// change only once that is paid (a pending update until then).
	ProrateNow Proration = "now"
)

// ItemChange is one line of a ChangeRequest. An ItemID names an existing
// line: Delete removes it, otherwise Quantity (and PriceID, when set,
// swapping its price) is what it becomes. An empty ItemID adds a new line
// of PriceID at Quantity.
type ItemChange struct {
	ItemID, PriceID string
	Quantity        int64
	Delete          bool
}

// ChangeRequest is a subscription change, every parameter resolved:
// ProrationDate is frozen in provider time when the change is prepared.
type ChangeRequest struct {
	Subscription   string
	Items          []ItemChange
	Proration      Proration
	ProrationDate  time.Time
	IdempotencyKey string
}

// CheckoutItem is one line a Checkout sells.
type CheckoutItem struct {
	PriceID  string
	Quantity int64
}

// CheckoutRequest is a Checkout session to create, every parameter
// resolved.
type CheckoutRequest struct {
	Customer, AccountSqid, IntentID, Book, Currency string
	Items                                           []CheckoutItem
	SuccessURL, CancelURL                           string
	Coupon                                          string // the resolved coupon id, "" for none; never a flag
	ExpiresAt                                       time.Time
	IdempotencyKey                                  string
	// Role is what the subscription pays for, "" for a plan. One with a role
	// takes no promotion codes.
	Role string
}

// CustomerDetails supplies an owner's email and optional tax location at creation.
type CustomerDetails struct{ Email, Country, PostalCode string }

func (CustomerDetails) String() string     { return "billing.CustomerDetails{redacted}" }
func (d CustomerDetails) GoString() string { return d.String() }

// SetupCheckoutRequest saves a card on an existing customer without a charge.
type SetupCheckoutRequest struct {
	AccountSqid, Customer, SuccessURL, CancelURL, Key string
}

// PaymentCheckoutRequest creates a one-off Checkout payment for later capture.
type PaymentCheckoutRequest struct {
	AccountSqid, Customer, Currency string
	Amount                          int64  // Positive minor units, before tax.
	Description                     string // Line item name, for example the domain.
	Reference                       string // Our purchase ID, stored in metadata.
	SuccessURL, CancelURL           string
	ExpiresAt                       time.Time
	Key                             string // Idempotency key for the create request.
}

// String redacts the payment request, including its idempotency key.
func (PaymentCheckoutRequest) String() string { return "billing.PaymentCheckoutRequest{redacted}" }

// GoString redacts the payment request in Go-syntax formatting.
func (r PaymentCheckoutRequest) GoString() string { return r.String() }

// PaymentInfo describes a one-off Checkout session or a capture/cancel result.
// Capture/cancel results contain only PaymentIntent, IntentStatus, AmountTotal
// and Currency; session fields, Amount and CaptureBefore are zero because the
// response has no Checkout session, pre-tax subtotal or charge. A failed read
// returns a zero PaymentInfo.
type PaymentInfo struct {
	SessionID, URL, PaymentIntent string
	Status                        string // Checkout session status; empty on capture/cancel results.
	IntentStatus                  string // PaymentIntent status; empty when no expanded intent is available.
	Authorised                    bool   // Session is complete and IntentStatus is requires_capture.
	Amount                        int64  // Pre-tax minor units; zero on capture/cancel results.
	// AmountTotal is minor units including tax, positive on successful reads and
	// writes, including cancellation. It is not the amount captured; zero only
	// in a zero PaymentInfo.
	AmountTotal int64
	Currency    string
	// CaptureBefore is when an uncaptured authorisation lapses, as the
	// provider states it for the card (Stripe's capture_before on the
	// PaymentIntent's latest charge), in UTC. It is zero when the provider
	// does not say: no charge yet, a payment method that is not a card, or
	// a capture/cancel result.
	CaptureBefore time.Time
}

// The neutral statuses of a refund. Pending and RequiresAction are not yet
// settled; Succeeded is money returned; Failed and Canceled return nothing
// and leave the captured money with us.
const (
	RefundPending        = "pending"
	RefundRequiresAction = "requires_action"
	RefundSucceeded      = "succeeded"
	RefundFailed         = "failed"
	RefundCanceled       = "canceled"
)

// RefundInfo is one refund of a captured PaymentIntent, as a create answer
// or a read.
type RefundInfo struct {
	ID            string
	PaymentIntent string // the PaymentIntent refunded
	Status        string // one of the Refund statuses
	Amount        int64  // positive minor units
	Currency      string
	// Purchase and Attempt are the tags PrepareRefund set at create (the
	// refund's metadata "purchase" and "attempt"). A refund made some other
	// way carries none: Purchase "" and Attempt 0. Attempt is 0 too when its
	// tag is not a positive whole number.
	Purchase string
	Attempt  int
}

// CheckoutState is a Checkout session's state.
type CheckoutState string

const (
	CheckoutOpen     CheckoutState = "open"
	CheckoutComplete CheckoutState = "complete"
	CheckoutExpired  CheckoutState = "expired"
)

// CheckoutInfo is a read of one Checkout session.
type CheckoutInfo struct {
	ID, URL, Subscription, Customer, IntentID string
	Reference                                 string
	Role                                      string // what the request was for, "" for a plan or a card
	State                                     CheckoutState
	ExpiresAt                                 time.Time
}

// The kinds of Prepared.
const (
	PreparedSetupCheckout   = "setup_checkout"
	PreparedCustomer        = "customer"
	PreparedCheckout        = "checkout"
	PreparedExpire          = "expire"
	PreparedChange          = "change"
	PreparedRenewal         = "renewal"
	PreparedPaymentCheckout = "payment_checkout"
	PreparedCapture         = "capture"
	PreparedCancelPayment   = "cancel_payment"
	PreparedRefund          = "refund"
)

// Prepared is a write exactly as the adapter will send it: opaque to the
// console, persisted before the first send, resent only verbatim (same
// method, path, body and idempotency key).
type Prepared struct {
	Kind         string
	Method, Path string
	Body         []byte
	Key          string
}

func (Prepared) String() string     { return "billing.Prepared{redacted}" }
func (p Prepared) GoString() string { return p.String() }

// Result is what a definite answer to a Send says. Which fields are set
// depends on the Prepared's kind.
type Result struct {
	// Subscription is the answer to a change or renewal. Its Collecting is
	// authoritative only from a Subscription read: a write's answer does
	// not carry the latest invoice, so there it reflects only the status
	// and a pending update.
	Subscription *Subscription
	Checkout     *CheckoutInfo // a Checkout create or expiry
	Payment      *PaymentInfo  // a one-off Checkout create, capture or cancellation
	Refund       *RefundInfo   // a refund create
	Customer     string        // a customer create
	Replayed     bool          // the provider replayed a stored answer (fact 7)
	ProviderTime time.Time     // the response's Date header; zero when it had none
}

// InvoiceQuantities is a renewal invoice reduced to the quantity it billed
// per price.
type InvoiceQuantities struct {
	Invoice     string
	PeriodStart time.Time
	ByPrice     map[string]int64
}

var (
	// ErrBadEvent is any signature or shape failure on an event.
	ErrBadEvent = errors.New("billing: event refused")
	// ErrNotFound is the provider saying the object does not exist.
	ErrNotFound = errors.New("billing: not found")

	// The outcome classes of a Send (provider facts 1 to 5). A nil error is
	// definite success.

	// ErrPaymentFailed is definite: the charge was declined, nothing applied.
	ErrPaymentFailed = errors.New("billing: payment failed")
	// ErrRefused is definite: an executed or validation 4xx, nothing applied.
	ErrRefused = errors.New("billing: request refused")
	// ErrNotExecuted is a 429 or another pre-execution refusal: resend the
	// same bytes (fact 2).
	ErrNotExecuted = errors.New("billing: request not executed")
	// ErrInFlight is a 409 on the same key: wait, then resend the same bytes
	// (fact 3).
	ErrInFlight = errors.New("billing: request still executing")
	// ErrNoResponse is a transport error or timeout: resend the same bytes
	// inside the window (fact 4).
	ErrNoResponse = errors.New("billing: no response")
	// ErrIndeterminate is a 5xx: cached, so a resend returns it again
	// (fact 5).
	ErrIndeterminate = errors.New("billing: outcome indeterminate")

	// ErrIdempotencyMismatch is the provider refusing a key it already
	// holds for other parameters (fact 1). It is a programming error, and
	// none of the outcome classes: the key's first request may have
	// executed, so the console logs it and leaves the operation unresolved.
	ErrIdempotencyMismatch = errors.New("billing: idempotency key reused with other parameters")

	// ErrIncomplete is a list longer than MaxListPages pages.
	ErrIncomplete = errors.New("billing: list incomplete")
	// ErrNoHouseCoupon is a house Checkout with no coupon configured.
	ErrNoHouseCoupon = errors.New("billing: no house coupon configured")
)

// Provider is a billing provider as the console uses it.
type Provider interface {
	// ParseEvent verifies and reduces a webhook delivery. Any signature
	// or shape failure is ErrBadEvent.
	ParseEvent(raw []byte, header http.Header, now time.Time) (Event, error)
	// Subscription reads one subscription. ErrNotFound when the provider
	// has none; any other error is transient.
	Subscription(ctx context.Context, id string) (*Subscription, error)
	// CheckoutSubscription is the subscription a checkout made, "" when it
	// made none.
	CheckoutSubscription(ctx context.Context, checkoutID string) (string, error)
	// Check is the readiness check: the provider account and every price
	// of the book agree with the configuration.
	Check(ctx context.Context, book *plans.PriceBook, prices PriceMap) error
	// CheckBoxPrices is Check for the monthly box prices on sale. It never
	// looks at a size's earlier prices.
	CheckBoxPrices(ctx context.Context, p *BoxPrices) error

	// The Prepare methods encode a write exactly as Send will send it, with
	// the given idempotency key. They make no request.
	PrepareCustomer(accountSqid, key string, details ...CustomerDetails) (Prepared, error)
	PrepareSetupCheckout(req SetupCheckoutRequest) (Prepared, error)
	PrepareCheckout(req CheckoutRequest) (Prepared, error)
	PrepareExpire(sessionID, key string) (Prepared, error)
	PrepareChange(req ChangeRequest) (Prepared, error)
	PrepareRenewal(subscription string, renew bool, key string) (Prepared, error)
	// PreparePaymentCheckout encodes a one-off payment for later capture.
	PreparePaymentCheckout(req PaymentCheckoutRequest) (Prepared, error)
	// PaymentCheckout reads session and PaymentIntent status. ErrNotFound if absent.
	PaymentCheckout(ctx context.Context, sessionID string) (PaymentInfo, error)
	// PrepareCapture encodes capture of an authorised PaymentIntent under key.
	PrepareCapture(paymentIntent, key string) (Prepared, error)
	// PrepareCancelPayment encodes release of a PaymentIntent's authorisation under key.
	PrepareCancelPayment(paymentIntent, key string) (Prepared, error)
	// PrepareRefund encodes a full refund of a captured PaymentIntent under
	// key, tagged with the purchase and the attempt (1 or more) so a read or
	// list can tell which attempt made it.
	PrepareRefund(paymentIntent, purchase string, attempt int, key string) (Prepared, error)
	// Refund reads one refund, to reconcile one pending or whose create
	// answer was lost. ErrNotFound when the provider has none.
	Refund(ctx context.Context, refundID string) (RefundInfo, error)
	// Refunds is every refund of a PaymentIntent, to find one whose create
	// answer was lost past the idempotency key's retention. Exhaustive:
	// ErrIncomplete past MaxListPages pages. ErrNotFound when the provider
	// has no such PaymentIntent.
	Refunds(ctx context.Context, paymentIntent string) ([]RefundInfo, error)
	// Send makes exactly one request: p's bytes under p's key. A nil error
	// is definite success. Otherwise the error is one of the outcome
	// classes (ErrPaymentFailed, ErrRefused, ErrNotExecuted, ErrInFlight,
	// ErrNoResponse, ErrIndeterminate), or ErrIdempotencyMismatch, which is
	// none of them. A test double may also return errors outside all of
	// these (the billingtest Fake's ErrCrash): a caller treats any such
	// error as "stop and record nothing more", leaving the operation
	// unresolved.
	Send(ctx context.Context, p Prepared) (Result, error)

	// LiveSubscriptions names every live subscription of a customer,
	// examining subscriptions in every status. Exhaustive: ErrIncomplete
	// past MaxListPages pages.
	LiveSubscriptions(ctx context.Context, customer string) ([]string, error)
	// CustomerCheckouts is every Checkout session of a customer created at
	// or after createdAfter (to the second: a session created in the same
	// second is listed). Exhaustive.
	CustomerCheckouts(ctx context.Context, customer string, createdAfter time.Time) ([]CheckoutInfo, error)
	// Checkout reads one session. ErrNotFound when the provider has none.
	Checkout(ctx context.Context, sessionID string) (CheckoutInfo, error)
	// RenewalInvoice is the quantities the subscription's renewal invoice
	// for the period starting at periodStart billed: exhaustive invoice
	// pages, then exhaustive line pages. ErrNotFound when there is none.
	RenewalInvoice(ctx context.Context, subscription string, periodStart time.Time) (InvoiceQuantities, error)
	// PortalURL opens a customer portal session.
	PortalURL(ctx context.Context, customer, returnURL, key string) (string, error)
	// ClockProbe is one cheap read whose only purpose is the response's
	// Date header, observed into ctx's ClockRecorder.
	ClockProbe(ctx context.Context) error

	// MoneyMovements is every balance movement created in [from, to),
	// oldest first. Exhaustive: ErrIncomplete past MaxListPages pages.
	MoneyMovements(ctx context.Context, from, to time.Time) ([]Movement, error)
	// ChargePayments reads a charge and its refunds: one Payment per
	// balance movement they made. ErrNotFound when the provider has no
	// such charge; Captured false, and nothing else, when no money moved.
	ChargePayments(ctx context.Context, charge string) (ChargeRecord, error)
}

// FindItem is the subscription's item whose price is for kind and name
// (KindPlan or KindPack). An empty name matches any name of that kind.
func FindItem(sub *Subscription, prices PriceMap, kind, name string) (Item, bool) {
	if sub == nil {
		return Item{}, false
	}
	for _, it := range sub.Items {
		ref, ok := prices.Lookup(it.PriceID)
		if ok && ref.Kind == kind && (name == "" || ref.Name == name) {
			return it, true
		}
	}
	return Item{}, false
}
