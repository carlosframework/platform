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

// Item is one line of a subscription: a price and its quantity.
type Item struct {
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
}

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

// MaxCustomerSubscriptions bounds CustomerSubscriptions.
const MaxCustomerSubscriptions = 10

var (
	// ErrBadEvent is any signature or shape failure on an event.
	ErrBadEvent = errors.New("billing: event refused")
	// ErrNotFound is the provider saying the object does not exist.
	ErrNotFound = errors.New("billing: not found")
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
	// CustomerSubscriptions names a customer's subscriptions, newest
	// first, at most MaxCustomerSubscriptions: the hourly pass's discovery
	// of a first purchase whose events were all missed. One request.
	CustomerSubscriptions(ctx context.Context, customer string) ([]string, error)
	// Check is the readiness check: the provider account and every price
	// of the book agree with the configuration.
	Check(ctx context.Context, book *plans.PriceBook, prices PriceMap) error
}
