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
	ProviderStatus string // the provider's own word, for operators
	State          State  // the adapter's mapping: what the plan does with it
	// Live is settlement, separate from entitlement: true while the
	// provider may still charge or collect on the subscription (active,
	// trialing, past due, incomplete, unpaid). An unpaid subscription has
	// lost paid limits (State ended) but is still live, so a billing problem
	// on it cannot be closed until it is cancelled at the provider.
	Live              bool
	Currency          string
	LiveMode          bool
	PeriodEnd         time.Time
	CancelAtPeriodEnd bool
	Items             []Item
	ItemsComplete     bool // false when the provider said there are more items than it sent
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
}

// Renewing is a live subscription that will renew at its period end.
func (s *Subscription) Renewing() bool { return s.Live && !s.CancelAtPeriodEnd }

// EventKind says what an event asks the console to re-read.
type EventKind string

const (
	EventSubscription EventKind = "subscription"
	EventCheckout     EventKind = "checkout"
	EventIgnored      EventKind = "ignored"
)

// Event is a verified provider event, reduced to what to read next.
type Event struct {
	ID       string
	Kind     EventKind
	Object   string // the subscription or checkout id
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
	State                                     CheckoutState
	ExpiresAt                                 time.Time
}

// The kinds of Prepared.
const (
	PreparedCustomer = "customer"
	PreparedCheckout = "checkout"
	PreparedExpire   = "expire"
	PreparedChange   = "change"
	PreparedRenewal  = "renewal"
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

// Result is what a definite answer to a Send says. Which fields are set
// depends on the Prepared's kind.
type Result struct {
	// Subscription is the answer to a change or renewal. Its Collecting is
	// authoritative only from a Subscription read: a write's answer does
	// not carry the latest invoice, so there it reflects only the status
	// and a pending update.
	Subscription *Subscription
	Checkout     *CheckoutInfo // a Checkout create or expiry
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

	// The Prepare methods encode a write exactly as Send will send it, with
	// the given idempotency key. They make no request.
	PrepareCustomer(accountSqid, key string) (Prepared, error)
	PrepareCheckout(req CheckoutRequest) (Prepared, error)
	PrepareExpire(sessionID, key string) (Prepared, error)
	PrepareChange(req ChangeRequest) (Prepared, error)
	PrepareRenewal(subscription string, renew bool, key string) (Prepared, error)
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
