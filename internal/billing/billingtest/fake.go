// Package billingtest is an in-memory billing.Provider for tests: a Fake
// that behaves like the payment provider the console talks to, including
// every unclear outcome the console must recover from.
//
// What it models (plan 6b, "Provider facts" 1 to 10):
//
//   - Per-key idempotency. Send stores the answer of every request that
//     began executing under its key; the same bytes again replay it
//     (Result.Replayed), a 5xx included; other bytes under the key are an
//     idempotency error (billing.ErrIdempotencyMismatch and ErrKeyReused,
//     as the adapter reports it: not a refusal). Keys can be pruned
//     after 24 h (PruneKeysOlderThan), after which the same bytes execute
//     anew.
//   - Pending updates: a ProrateNow change whose payment fails softly waits
//     as a pending update (FailPayment), paid later (PayPending) or dropped
//     (ExpirePending, or provider time passing PendingExpires).
//   - Unclear outcomes: a request lost before delivery (FailBeforeDelivery),
//     a response lost after applying (LoseNextResponse), a request that
//     lands only after further calls (CompleteLater), cached 500s before
//     and after applying, 409 in flight (InFlight), 429 (RateLimit), and a
//     request that first applies after a renewal (ApplyAfterRenewal).
//   - Renewal across a period boundary with a renewal invoice (Renew).
//   - Checkout sessions, their completion, expiry and races.
//   - One-off payments: authorise (CompletePaymentCheckout, with a card
//     capture deadline CaptureWindow ahead), capture, cancel, and full
//     refunds whose status a test moves on (NextRefundStatus,
//     SettleRefund).
//   - Provider time: every response carries ProviderClock as its Date,
//     independent of the console's wall clock (SetConsoleClock) and of an
//     injectable monotonic clock (AdvanceMonotonic).
//   - Paging like the provider: limit up to 100, has_more, starting_after;
//     every page is one request in CallsBy.
//
// One-shot knobs are fields; set them before the code under test runs, or
// under Lock while it may be running. Methods (InFlight, CompleteLater,
// Renew, ...) take the lock themselves: never call them while holding Lock.
package billingtest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/plans"
)

var (
	// ErrCrash is what Send returns when CrashBeforeSend or CrashAfterSend
	// fires: the console process "dies" at that point. It is deliberately
	// none of billing's outcome classes. The console's send path must treat
	// an error outside the classes as "stop and record nothing more" and
	// return it, so the operation row stays as it was before the send
	// (sending). The test then discards that Server, builds a new one on
	// the same store with the same Fake (a restart), and drives recovery.
	ErrCrash = errors.New("billingtest: injected crash")
	// ErrInjected is an injected read failure (InvoiceReadFails).
	ErrInjected = errors.New("billingtest: injected failure")
	// ErrKeyReused is the provider's idempotency error: a key sent again
	// with other parameters. Send wraps it with billing.ErrRefused.
	ErrKeyReused = errors.New("billingtest: idempotency key reused with other parameters")
)

// Invoice billing reasons.
const (
	ReasonCycle  = "subscription_cycle"  // a renewal
	ReasonUpdate = "subscription_update" // a proration charge
	ReasonCreate = "subscription_create" // a Checkout's first invoice
)

// maxPage is the provider's largest page.
const maxPage = 100

// Customer is a customer at the provider.
type Customer struct {
	ID, Account string
	Details     billing.CustomerDetails
}

// Invoice is an invoice at the provider. Lines use PriceID and Quantity.
type Invoice struct {
	ID, Subscription, Reason string
	PeriodStart              time.Time
	Lines                    []billing.Item
}

// Session is a Checkout session at the provider: what a read shows, when
// it was created, and what was asked for (CompleteCheckout builds the
// subscription from it).
type Session struct {
	billing.CheckoutInfo
	Created time.Time
	Request billing.CheckoutRequest
}

// PageRequest is one list page the Fake served.
type PageRequest struct {
	Method        string // the CallsBy key it was counted under
	Limit         int
	StartingAfter string
	IDs           []string // what the page held
	HasMore       bool
}

// Fake is an in-memory billing.Provider.
//
// 6a's fields keep their meaning: Subs, Checkouts, Err, CheckErr, Calls,
// SubErr, BeforeSubscription.
type Fake struct {
	mu sync.Mutex

	// Subs is the provider's subscriptions by id. Reads return copies.
	// Items seeded without an ItemID get a stable one when first served.
	// Tests set every fact, Billable and RenewalFailing included; the Fake
	// keeps them on its own transitions (a checkout runs, a cancel ends).
	Subs map[string]*billing.Subscription
	// Checkouts maps a checkout id to the subscription it made (6a's
	// CheckoutSubscription); Sessions is consulted when absent.
	Checkouts map[string]string
	// Err fails every call (no Date): a provider that cannot be reached.
	// Reads return it as it is; Send wraps it in billing.ErrNoResponse.
	Err error
	// CheckErr fails only the readiness check.
	CheckErr    error
	BoxCheckErr error // what CheckBoxPrices answers
	// Calls counts every request but ParseEvent. It equals the sum of
	// CallsBy.
	Calls int
	// SubErr fails Subscription for one id only.
	SubErr map[string]error
	// BeforeSubscription, when set, runs at the start of every
	// Subscription call, outside the Fake's lock (so it may call back into
	// the code under test); a non-nil error is returned as the read's.
	BeforeSubscription func(id string) error

	// Customers, Sessions and Invoices are the rest of the provider's
	// state. AddSession and AddInvoice seed them with ids.
	Customers       map[string]*Customer
	Sessions        map[string]*Session
	Invoices        map[string]*Invoice
	paymentSessions map[string]*paymentSession
	refunds         map[string]*billing.RefundInfo

	// Movements is the provider's balance movements and Charges its
	// charges with their refunds by charge id (see fake_money.go).
	Movements []billing.Movement
	Charges   map[string]billing.ChargeRecord
	// MoneyErr fails only the two money reads (MoneyMovements and
	// ChargePayments): a key without their permissions.
	MoneyErr error
	// ChargeErr fails ChargePayments for one charge only.
	ChargeErr map[string]error

	// CallsBy counts requests by method name: "Subscription",
	// "CheckoutSubscription", "Check", "Send", "Checkout", "PortalURL",
	// "ClockProbe", "PaymentCheckout", "Refund", and one per list page
	// under "LiveSubscriptions", "CustomerCheckouts", "RenewalInvoice"
	// (invoice pages), "RenewalInvoiceLines" (line pages), "Refunds" and
	// "MoneyMovements".
	// "ChargePayments" counts one each. A request that fails
	// still counts; a CrashBeforeSend does not (nothing was sent).
	CallsBy map[string]int
	// Sent is every Prepared Send received, in order (not those stopped by
	// CrashBeforeSend): a test compares resent bytes with these.
	Sent []billing.Prepared
	// PageLog is every list page served, in order.
	PageLog []PageRequest

	// ProviderClock is the provider's time: every response's Date (to the
	// second), the base of pending-update and session expiry, and the
	// clock keys age on. Move it with SetProviderClock, AdvanceProvider or
	// Elapse. New sets it to the current time.
	ProviderClock time.Time

	// PageSize is the limit the Fake's lists ask for, as the adapter does:
	// 0 is 100, and anything above 100 is 100.
	PageSize int
	// Headerless makes every response arrive with no Date header: calls
	// succeed, but nothing is observed and ProviderTime is zero.
	Headerless bool
	// HeaderlessTimeout fails the next n requests of any kind (reads, list
	// pages, the probe, Send) with billing.ErrNoResponse before any header
	// arrives: no Date, and a Send so failed was not executed.
	HeaderlessTimeout int
	// ProbeErr fails every ClockProbe with this error, no Date, until
	// cleared.
	ProbeErr error

	// FailBeforeDelivery loses the next n Sends before they reach the
	// provider: billing.ErrNoResponse, nothing executed or stored.
	FailBeforeDelivery int
	// RateLimit answers the next n Sends with a 429: billing.ErrNotExecuted,
	// nothing executed or stored (fact 2).
	RateLimit int
	// LoseNextResponse executes and stores the next Send that executes, then
	// loses its response: billing.ErrNoResponse (fact 4). One-shot.
	LoseNextResponse bool
	// Cached500Before makes the next Send that executes fail with a 500
	// before applying anything; the 500 is stored under its key, so a
	// resend returns it again (fact 5). One-shot.
	Cached500Before bool
	// Cached500After is Cached500Before after applying. One-shot.
	Cached500After bool
	// FailPayment declines the next n ProrateNow charges softly: the change
	// waits as a pending update (PendingUpdate, PendingExpires, Collecting)
	// and the Send succeeds, granting nothing (fact 8).
	FailPayment int
	// DeclineHard declines the next n ProrateNow charges outright:
	// billing.ErrPaymentFailed, nothing applied, the answer stored.
	DeclineHard int
	// CrashBeforeSend makes the next Send return ErrCrash before the
	// provider receives anything (not counted, not in Sent). One-shot.
	CrashBeforeSend bool
	// CrashAfterSend makes the next Send reach the provider and be handled
	// in full (applied and stored, if it would be), then return ErrCrash in
	// place of the answer: the console dies before recording. One-shot.
	CrashAfterSend bool
	// NextRefundStatus is the status the next refund create gives its
	// refund ("" is succeeded, as a card refund usually is at once): set
	// pending or requires_action, then move it on with SettleRefund.
	// One-shot.
	NextRefundStatus string
	// CaptureWindow is how long an authorisation CompletePaymentCheckout
	// makes stays capturable (PaymentInfo.CaptureBefore): 0 is seven days,
	// as for most cards; negative is a provider that does not say.
	CaptureWindow time.Duration
	// PaymentTax is the exclusive tax a one-off Checkout created from now
	// on adds to its total (AmountTotal = Amount + PaymentTax), as automatic
	// tax does: 0 is none.
	PaymentTax int64
	// LapseAuthorisations, when set, makes an uncaptured authorisation
	// lapse at its CaptureBefore, as a card's does: the PaymentIntent turns
	// canceled and a capture refuses. Off by default (authorisations never
	// lapse), so tests that do not ask for it are unchanged.
	LapseAuthorisations bool
	// BeforeSend, when set, runs at the start of every Send, outside the
	// Fake's lock, after CrashBeforeSend is checked: something that happens
	// at the provider just before the request arrives (a buyer completing a
	// session, say). A non-nil error is returned as the Send's answer,
	// raw: unless it wraps an outcome class, the console treats it like
	// ErrCrash.
	BeforeSend func(p billing.Prepared) error

	keys       map[string]*keyEntry
	pending    map[string][]billing.Item // a pending update's target items, by subscription
	late       []*lateSend
	held       map[string]bool // ApplyAfterRenewal keys not yet sent
	inFlight   int
	lateArmed  bool
	lateAfter  int
	invoiceErr int
	seq        int // id counter
	callSeq    int // request counter, for CompleteLater

	mono    atomic.Int64 // the monotonic source, nanoseconds
	cmu     sync.Mutex
	console time.Time // the console's injected wall clock
}

type keyEntry struct {
	method, path string
	body         []byte
	executing    bool // held or landing later: a resend is a 409
	result       billing.Result
	err          error
	storedAt     time.Time
}

func (e *keyEntry) same(p billing.Prepared) bool {
	return e.method == p.Method && e.path == p.Path && bytes.Equal(e.body, p.Body)
}

// lateSend is an executing request that lands later: at the end of call
// number dueSeq (CompleteLater) or at the next Renew (ApplyAfterRenewal).
type lateSend struct {
	p            billing.Prepared
	body         any
	dueSeq       int
	afterRenewal bool
}

// New is an empty Fake whose provider and console clocks read the current
// time, to the second.
func New() *Fake {
	f := &Fake{}
	f.init()
	now := time.Now().UTC().Truncate(time.Second)
	f.ProviderClock = now
	f.console = now
	return f
}

func (f *Fake) init() {
	if f.Subs == nil {
		f.Subs = map[string]*billing.Subscription{}
	}
	if f.Checkouts == nil {
		f.Checkouts = map[string]string{}
	}
	if f.Customers == nil {
		f.Customers = map[string]*Customer{}
	}
	if f.Sessions == nil {
		f.Sessions = map[string]*Session{}
	}
	if f.paymentSessions == nil {
		f.paymentSessions = map[string]*paymentSession{}
	}
	if f.refunds == nil {
		f.refunds = map[string]*billing.RefundInfo{}
	}
	if f.Invoices == nil {
		f.Invoices = map[string]*Invoice{}
	}
	if f.Charges == nil {
		f.Charges = map[string]billing.ChargeRecord{}
	}
	if f.CallsBy == nil {
		f.CallsBy = map[string]int{}
	}
	if f.keys == nil {
		f.keys = map[string]*keyEntry{}
	}
	if f.pending == nil {
		f.pending = map[string][]billing.Item{}
	}
	if f.held == nil {
		f.held = map[string]bool{}
	}
}

// Lock and Unlock guard a test's edits to the maps and knobs while the
// code under test may be calling the Fake.
func (f *Fake) Lock()   { f.mu.Lock() }
func (f *Fake) Unlock() { f.mu.Unlock() }

// ---- clocks ----

// SetProviderClock sets the provider's time.
func (f *Fake) SetProviderClock(t time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ProviderClock = t
}

// AdvanceProvider moves the provider's time only.
func (f *Fake) AdvanceProvider(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ProviderClock = f.ProviderClock.Add(d)
}

// SetConsoleClock sets the console's wall clock, which tests inject as the
// console's now (ConsoleNow). Provider time never follows it.
func (f *Fake) SetConsoleClock(t time.Time) {
	f.cmu.Lock()
	defer f.cmu.Unlock()
	f.console = t
}

// AdvanceConsole moves the console's wall clock only.
func (f *Fake) AdvanceConsole(d time.Duration) {
	f.cmu.Lock()
	defer f.cmu.Unlock()
	f.console = f.console.Add(d)
}

// ConsoleNow reads the console's wall clock. The method value f.ConsoleNow
// is a func() time.Time a test injects as the console's now.
func (f *Fake) ConsoleNow() time.Time {
	f.cmu.Lock()
	defer f.cmu.Unlock()
	return f.console
}

// Monotonic reads the injected monotonic clock: inject it as a
// billing.ClockRecorder's Monotonic (or use Recorder). It takes no lock.
func (f *Fake) Monotonic() time.Duration { return time.Duration(f.mono.Load()) }

// AdvanceMonotonic moves the monotonic clock only: local time passing with
// no new provider observation.
func (f *Fake) AdvanceMonotonic(d time.Duration) { f.mono.Add(int64(d)) }

// Elapse is real time passing: the provider clock, the console clock and
// the monotonic clock all move by d.
func (f *Fake) Elapse(d time.Duration) {
	f.AdvanceProvider(d)
	f.AdvanceConsole(d)
	f.AdvanceMonotonic(d)
}

// Recorder is a billing.ClockRecorder on the Fake's monotonic clock.
func (f *Fake) Recorder() *billing.ClockRecorder {
	return &billing.ClockRecorder{Monotonic: f.Monotonic}
}

// date is the Date header the next response carries: zero when Headerless.
func (f *Fake) date() time.Time {
	if f.Headerless {
		return time.Time{}
	}
	return f.ProviderClock.UTC().Truncate(time.Second)
}

// respond observes the response's Date into ctx's recorder.
func (f *Fake) respond(ctx context.Context) time.Time {
	d := f.date()
	billing.ObserveDate(ctx, d)
	return d
}

// ---- request bookkeeping (all under f.mu) ----

// begin counts one request and settles time-driven provider state.
func (f *Fake) begin(method string) {
	f.init()
	f.Calls++
	f.CallsBy[method]++
	f.callSeq++
	f.settle()
}

// end lands every CompleteLater request now due.
func (f *Fake) end() {
	var keep []*lateSend
	for _, l := range f.late {
		if !l.afterRenewal && f.callSeq >= l.dueSeq {
			f.land(l)
			continue
		}
		keep = append(keep, l)
	}
	f.late = keep
}

func (f *Fake) timedOut() bool {
	if f.HeaderlessTimeout > 0 {
		f.HeaderlessTimeout--
		return true
	}
	return false
}

func (f *Fake) nextID(prefix string) string {
	f.seq++
	return fmt.Sprintf("%s_fake_%06d", prefix, f.seq)
}

// settle applies what provider time does by itself: pending updates and
// open sessions expire. It also gives seeded items their ids.
func (f *Fake) settle() {
	now := f.ProviderClock
	for _, s := range f.paymentSessions {
		if s.Status == "open" && !now.Before(s.Request.ExpiresAt) {
			s.Status = "expired"
		}
		if f.LapseAuthorisations && s.IntentStatus == "requires_capture" && !s.CaptureBefore.IsZero() && !now.Before(s.CaptureBefore) {
			s.IntentStatus, s.Authorised = "canceled", false
		}
	}
	for id, s := range f.Subs {
		for i := range s.Items {
			if s.Items[i].ItemID == "" {
				s.Items[i].ItemID = fmt.Sprintf("si_%s_%d", id, i)
			}
		}
		if s.PendingUpdate && !s.PendingExpires.IsZero() && !now.Before(s.PendingExpires) {
			f.dropPending(s)
		}
	}
	for _, s := range f.Sessions {
		if s.State == billing.CheckoutOpen && !s.ExpiresAt.IsZero() && !now.Before(s.ExpiresAt) {
			s.State = billing.CheckoutExpired
		}
	}
}

func (f *Fake) dropPending(s *billing.Subscription) {
	s.PendingUpdate, s.PendingExpires, s.Collecting = false, time.Time{}, false
	delete(f.pending, s.ID)
}

func snapshot(s *billing.Subscription) *billing.Subscription {
	c := *s
	c.Items = slices.Clone(s.Items)
	return &c
}

func cloneResult(r billing.Result) billing.Result {
	if r.Payment != nil {
		c := *r.Payment
		r.Payment = &c
	}
	if r.Refund != nil {
		c := *r.Refund
		r.Refund = &c
	}
	if r.Subscription != nil {
		r.Subscription = snapshot(r.Subscription)
	}
	if r.Checkout != nil {
		c := *r.Checkout
		r.Checkout = &c
	}
	return r
}

func sortedKeys[V any](m map[string]V, keep func(V) bool) []string {
	var ids []string
	for id, v := range m {
		if keep(v) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

func (f *Fake) pageLimit() int {
	if f.PageSize <= 0 || f.PageSize > maxPage {
		return maxPage
	}
	return f.PageSize
}

// list serves ids (in id order) page by page as the provider does, one
// counted request per page, calling each for every id served. More than
// billing.MaxListPages pages is billing.ErrIncomplete.
func (f *Fake) list(ctx context.Context, method string, ids []string, each func(id string)) error {
	limit := f.pageLimit()
	pos := map[string]int{}
	for i, id := range ids {
		pos[id] = i
	}
	after := ""
	for page := 1; ; page++ {
		f.begin(method)
		if f.Err != nil {
			f.end()
			return f.Err
		}
		if f.timedOut() {
			f.end()
			return fmt.Errorf("%w: timed out before headers", billing.ErrNoResponse)
		}
		start := 0
		if after != "" {
			start = pos[after] + 1
		}
		stop := min(start+limit, len(ids))
		got := ids[start:stop]
		hasMore := stop < len(ids)
		f.PageLog = append(f.PageLog, PageRequest{Method: method, Limit: limit, StartingAfter: after, IDs: slices.Clone(got), HasMore: hasMore})
		f.respond(ctx)
		for _, id := range got {
			each(id)
		}
		f.end()
		if !hasMore {
			return nil
		}
		if page == billing.MaxListPages {
			return billing.ErrIncomplete
		}
		after = got[len(got)-1]
	}
}

// ---- 6a's reads ----

// ParseEvent accepts a JSON {"id","kind","object","live"} body under the
// header Fake-Signature: ok. It is not counted.
func (f *Fake) ParseEvent(raw []byte, header http.Header, _ time.Time) (billing.Event, error) {
	if header.Get("Fake-Signature") != "ok" {
		return billing.Event{}, billing.ErrBadEvent
	}
	var e struct {
		ID     string `json:"id"`
		Kind   string `json:"kind"`
		Object string `json:"object"`
		Live   bool   `json:"live"`
	}
	if err := json.Unmarshal(raw, &e); err != nil || e.ID == "" {
		return billing.Event{}, billing.ErrBadEvent
	}
	switch billing.EventKind(e.Kind) {
	case billing.EventSubscription, billing.EventCheckout, billing.EventIgnored, billing.EventPayment:
	default:
		return billing.Event{}, billing.ErrBadEvent
	}
	return billing.Event{ID: e.ID, Kind: billing.EventKind(e.Kind), Object: e.Object, LiveMode: e.Live}, nil
}

// Subscription returns a copy of Subs[id] with ProviderTime set, or
// billing.ErrNotFound.
func (f *Fake) Subscription(ctx context.Context, id string) (*billing.Subscription, error) {
	f.mu.Lock()
	hook := f.BeforeSubscription
	f.mu.Unlock()
	if hook != nil {
		if err := hook(id); err != nil {
			f.mu.Lock()
			f.begin("Subscription")
			f.end()
			f.mu.Unlock()
			return nil, err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.begin("Subscription")
	defer f.end()
	if f.Err != nil {
		return nil, f.Err
	}
	if f.timedOut() {
		return nil, fmt.Errorf("%w: timed out before headers", billing.ErrNoResponse)
	}
	if err := f.SubErr[id]; err != nil {
		return nil, err
	}
	d := f.respond(ctx)
	s, ok := f.Subs[id]
	if !ok {
		return nil, billing.ErrNotFound
	}
	c := snapshot(s)
	c.ProviderTime = d
	c.FreshRead = true // a read, as the real adapter marks it; write answers stay false
	return c, nil
}

// CheckoutSubscription returns Checkouts[id], else the session's
// subscription, "" when neither names one.
func (f *Fake) CheckoutSubscription(ctx context.Context, id string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.begin("CheckoutSubscription")
	defer f.end()
	if f.Err != nil {
		return "", f.Err
	}
	if f.timedOut() {
		return "", fmt.Errorf("%w: timed out before headers", billing.ErrNoResponse)
	}
	f.respond(ctx)
	if sub, ok := f.Checkouts[id]; ok {
		return sub, nil
	}
	if s, ok := f.Sessions[id]; ok {
		return s.Subscription, nil
	}
	return "", nil
}

// Check returns Err, then CheckErr.
func (f *Fake) Check(ctx context.Context, _ *plans.PriceBook, _ billing.PriceMap) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.begin("Check")
	defer f.end()
	if f.Err != nil {
		return f.Err
	}
	if f.timedOut() {
		return fmt.Errorf("%w: timed out before headers", billing.ErrNoResponse)
	}
	f.respond(ctx)
	return f.CheckErr
}

// CheckBoxPrices answers BoxCheckErr.
func (f *Fake) CheckBoxPrices(ctx context.Context, _ *billing.BoxPrices) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.begin("CheckBoxPrices")
	defer f.end()
	if f.Err != nil {
		return f.Err
	}
	if f.timedOut() {
		return fmt.Errorf("%w: timed out before headers", billing.ErrNoResponse)
	}
	f.respond(ctx)
	return f.BoxCheckErr
}

// ---- 6b's reads ----

// LiveSubscriptions pages through every subscription of customer, in id
// order and in every status, and returns the live ones.
func (f *Fake) LiveSubscriptions(ctx context.Context, customer string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ids := sortedKeys(f.Subs, func(s *billing.Subscription) bool { return s.Customer == customer })
	out := []string{}
	err := f.list(ctx, "LiveSubscriptions", ids, func(id string) {
		if s := f.Subs[id]; s != nil && s.Live {
			out = append(out, id)
		}
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// CustomerCheckouts pages through customer's sessions created at or after
// createdAfter, in id order. The bound is inclusive: with whole-second
// clocks, a session created in the same second as the bound is listed.
func (f *Fake) CustomerCheckouts(ctx context.Context, customer string, createdAfter time.Time) ([]billing.CheckoutInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ids := sortedKeys(f.Sessions, func(s *Session) bool { return s.Customer == customer && !s.Created.Before(createdAfter) })
	ids = append(ids, sortedKeys(f.paymentSessions, func(s *paymentSession) bool {
		return s.Request.Customer == customer && !s.Created.Before(createdAfter)
	})...)
	slices.Sort(ids)
	out := []billing.CheckoutInfo{}
	err := f.list(ctx, "CustomerCheckouts", ids, func(id string) {
		if s := f.Sessions[id]; s != nil {
			out = append(out, s.CheckoutInfo)
		} else if s := f.paymentSessions[id]; s != nil {
			out = append(out, billing.CheckoutInfo{ID: s.SessionID, URL: s.URL, Customer: s.Request.Customer,
				Reference: s.Request.Reference, State: billing.CheckoutState(s.Status), ExpiresAt: s.Request.ExpiresAt})
		}
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Checkout reads one session, or billing.ErrNotFound.
func (f *Fake) Checkout(ctx context.Context, sessionID string) (billing.CheckoutInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.begin("Checkout")
	defer f.end()
	if f.Err != nil {
		return billing.CheckoutInfo{}, f.Err
	}
	if f.timedOut() {
		return billing.CheckoutInfo{}, fmt.Errorf("%w: timed out before headers", billing.ErrNoResponse)
	}
	f.respond(ctx)
	s, ok := f.Sessions[sessionID]
	if !ok {
		return billing.CheckoutInfo{}, billing.ErrNotFound
	}
	return s.CheckoutInfo, nil
}

// RenewalInvoice pages through every invoice of the subscription (one
// request per page under "RenewalInvoice"), picks the renewal
// (ReasonCycle) whose period starts at periodStart, then pages through its
// lines (under "RenewalInvoiceLines") and sums quantity per price.
// billing.ErrNotFound when there is no such invoice.
func (f *Fake) RenewalInvoice(ctx context.Context, subscription string, periodStart time.Time) (billing.InvoiceQuantities, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.invoiceErr > 0 {
		f.invoiceErr--
		f.begin("RenewalInvoice")
		f.end()
		return billing.InvoiceQuantities{}, ErrInjected
	}
	ids := sortedKeys(f.Invoices, func(inv *Invoice) bool { return inv.Subscription == subscription })
	var match *Invoice
	err := f.list(ctx, "RenewalInvoice", ids, func(id string) {
		inv := f.Invoices[id]
		if match == nil && inv != nil && inv.Reason == ReasonCycle && inv.PeriodStart.Unix() == periodStart.Unix() {
			match = inv
		}
	})
	if err != nil {
		return billing.InvoiceQuantities{}, err
	}
	if match == nil {
		return billing.InvoiceQuantities{}, billing.ErrNotFound
	}
	lineIDs := make([]string, len(match.Lines))
	byLine := map[string]billing.Item{}
	for i, l := range match.Lines {
		lineIDs[i] = fmt.Sprintf("il_%s_%06d", match.ID, i)
		byLine[lineIDs[i]] = l
	}
	out := billing.InvoiceQuantities{Invoice: match.ID, PeriodStart: match.PeriodStart, ByPrice: map[string]int64{}}
	if err := f.list(ctx, "RenewalInvoiceLines", lineIDs, func(id string) {
		l := byLine[id]
		out.ByPrice[l.PriceID] += l.Quantity
	}); err != nil {
		return billing.InvoiceQuantities{}, err
	}
	return out, nil
}

// PortalURL opens a portal session: a write at the provider, counted in
// Writes.
func (f *Fake) PortalURL(ctx context.Context, customer, _, _ string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.begin("PortalURL")
	defer f.end()
	if f.Err != nil {
		return "", f.Err
	}
	if f.timedOut() {
		return "", fmt.Errorf("%w: timed out before headers", billing.ErrNoResponse)
	}
	f.respond(ctx)
	if customer == "" {
		return "", fmt.Errorf("%w: no customer", billing.ErrRefused)
	}
	return fmt.Sprintf("https://billing.example.test/portal/%s/%d", customer, f.callSeq), nil
}

// ClockProbe observes ProviderClock into ctx's recorder. It fails with
// ProbeErr when set, or ErrNoResponse under HeaderlessTimeout, and
// observes nothing when Headerless.
func (f *Fake) ClockProbe(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.begin("ClockProbe")
	defer f.end()
	if f.Err != nil {
		return f.Err
	}
	if f.ProbeErr != nil {
		return f.ProbeErr
	}
	if f.timedOut() {
		return fmt.Errorf("%w: timed out before headers", billing.ErrNoResponse)
	}
	f.respond(ctx)
	return nil
}

// Writes is the number of write requests the Fake received: Sends and
// portal sessions. Background passes must leave it unchanged.
func (f *Fake) Writes() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.CallsBy["Send"] + f.CallsBy["PortalURL"]
}

// ---- prepared requests ----

type customerBody struct {
	Account string                  `json:"account"`
	Details billing.CustomerDetails `json:"details,omitempty"`
}

type checkoutBody struct {
	Customer    string                 `json:"customer"`
	AccountSqid string                 `json:"account_sqid"`
	IntentID    string                 `json:"intent_id"`
	Book        string                 `json:"book"`
	Currency    string                 `json:"currency"`
	Items       []billing.CheckoutItem `json:"items"`
	SuccessURL  string                 `json:"success_url"`
	CancelURL   string                 `json:"cancel_url"`
	Coupon      string                 `json:"coupon"`
	ExpiresAt   int64                  `json:"expires_at"`
	Role        string                 `json:"role,omitempty"`
}

type expireBody struct {
	Session string `json:"session"`
}

type changeBody struct {
	Subscription  string               `json:"subscription"`
	Items         []billing.ItemChange `json:"items"`
	Proration     billing.Proration    `json:"proration"`
	ProrationDate int64                `json:"proration_date"`
}

type renewalBody struct {
	Subscription string `json:"subscription"`
	Renew        bool   `json:"renew"`
}

func unix(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

func fromUnix(s int64) time.Time {
	if s == 0 {
		return time.Time{}
	}
	return time.Unix(s, 0).UTC()
}

func pathFor(kind string, body any) string {
	switch b := body.(type) {
	case *billing.SetupCheckoutRequest, *paymentCheckoutBody:
		return "/v1/checkout/sessions"
	case *refundBody:
		return "/v1/refunds"
	case *paymentActionBody:
		action := "capture"
		if b.Cancel {
			action = "cancel"
		}
		return "/v1/payment_intents/" + b.Intent + "/" + action
	case *customerBody:
		return "/v1/customers"
	case *checkoutBody:
		return "/v1/checkout/sessions"
	case *expireBody:
		return "/v1/checkout/sessions/" + b.Session + "/expire"
	case *changeBody:
		return "/v1/subscriptions/" + b.Subscription
	case *renewalBody:
		return "/v1/subscriptions/" + b.Subscription
	}
	return "/v1/unknown/" + kind
}

func prepare(kind, key string, body any) (billing.Prepared, error) {
	if key == "" {
		return billing.Prepared{}, fmt.Errorf("billingtest: %s: no idempotency key", kind)
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return billing.Prepared{}, err
	}
	return billing.Prepared{Kind: kind, Method: http.MethodPost, Path: pathFor(kind, body), Body: raw, Key: key}, nil
}

// PrepareCustomer encodes a customer create for the account.
func (f *Fake) PrepareCustomer(accountSqid, key string, details ...billing.CustomerDetails) (billing.Prepared, error) {
	if accountSqid == "" {
		return billing.Prepared{}, errors.New("billingtest: customer: no account")
	}
	body := &customerBody{Account: accountSqid}
	if len(details) > 1 {
		return billing.Prepared{}, billing.ErrRefused
	}
	if len(details) == 1 {
		body.Details = details[0]
	}
	return prepare(billing.PreparedCustomer, key, body)
}

// PrepareCheckout encodes a Checkout create.
func (f *Fake) PrepareCheckout(req billing.CheckoutRequest) (billing.Prepared, error) {
	if req.Customer == "" || req.IntentID == "" || len(req.Items) == 0 {
		return billing.Prepared{}, errors.New("billingtest: checkout: customer, intent and items are required")
	}
	return prepare(billing.PreparedCheckout, req.IdempotencyKey, &checkoutBody{
		Customer: req.Customer, AccountSqid: req.AccountSqid, IntentID: req.IntentID, Book: req.Book, Currency: req.Currency,
		Items: slices.Clone(req.Items), SuccessURL: req.SuccessURL, CancelURL: req.CancelURL, Coupon: req.Coupon,
		ExpiresAt: unix(req.ExpiresAt), Role: req.Role,
	})
}

// PrepareExpire encodes a session expiry.
func (f *Fake) PrepareExpire(sessionID, key string) (billing.Prepared, error) {
	if sessionID == "" {
		return billing.Prepared{}, errors.New("billingtest: expire: no session")
	}
	return prepare(billing.PreparedExpire, key, &expireBody{Session: sessionID})
}

// PrepareChange encodes a subscription change. ProrationDate is kept to
// the second, as the provider takes it.
func (f *Fake) PrepareChange(req billing.ChangeRequest) (billing.Prepared, error) {
	if req.Subscription == "" || len(req.Items) == 0 {
		return billing.Prepared{}, errors.New("billingtest: change: subscription and items are required")
	}
	if req.Proration != billing.ProrateNone && req.Proration != billing.ProrateNow {
		return billing.Prepared{}, fmt.Errorf("billingtest: change: proration %q", req.Proration)
	}
	return prepare(billing.PreparedChange, req.IdempotencyKey, &changeBody{
		Subscription: req.Subscription, Items: slices.Clone(req.Items), Proration: req.Proration, ProrationDate: unix(req.ProrationDate),
	})
}

// PrepareRenewal encodes stopping (renew false) or resuming renewal.
func (f *Fake) PrepareRenewal(subscription string, renew bool, key string) (billing.Prepared, error) {
	if subscription == "" {
		return billing.Prepared{}, errors.New("billingtest: renewal: no subscription")
	}
	return prepare(billing.PreparedRenewal, key, &renewalBody{Subscription: subscription, Renew: renew})
}

// decode is the provider parsing a request: anything malformed, or a path
// that is not the body's, is a validation error.
func decode(p billing.Prepared) (any, error) {
	var body any
	switch p.Kind {
	case billing.PreparedSetupCheckout:
		body = &billing.SetupCheckoutRequest{}
	case billing.PreparedPaymentCheckout:
		body = &paymentCheckoutBody{}
	case billing.PreparedCapture, billing.PreparedCancelPayment:
		body = &paymentActionBody{}
	case billing.PreparedRefund:
		body = &refundBody{}
	case billing.PreparedCustomer:
		body = &customerBody{}
	case billing.PreparedCheckout:
		body = &checkoutBody{}
	case billing.PreparedExpire:
		body = &expireBody{}
	case billing.PreparedChange:
		body = &changeBody{}
	case billing.PreparedRenewal:
		body = &renewalBody{}
	default:
		return nil, fmt.Errorf("%w: unknown request kind %q", billing.ErrRefused, p.Kind)
	}
	if p.Method != http.MethodPost || p.Key == "" {
		return nil, fmt.Errorf("%w: not a keyed POST", billing.ErrRefused)
	}
	if err := json.Unmarshal(p.Body, body); err != nil {
		return nil, fmt.Errorf("%w: body does not parse", billing.ErrRefused)
	}
	if pathFor(p.Kind, body) != p.Path {
		return nil, fmt.Errorf("%w: path %s does not match the body", billing.ErrRefused, p.Path)
	}
	return body, nil
}

// validate is the provider's parameter validation, before execution: a
// refusal here is not stored under the key (fact 2).
func (f *Fake) validate(body any) error {
	if b, ok := body.(*paymentCheckoutBody); ok {
		if b.Request.ExpiresAt.Before(f.ProviderClock.Add(30*time.Minute)) || b.Request.ExpiresAt.After(f.ProviderClock.Add(24*time.Hour)) {
			return billing.ErrRefused
		}
	}
	if b, ok := body.(*checkoutBody); ok {
		exp := fromUnix(b.ExpiresAt)
		now := f.ProviderClock
		if exp.Before(now.Add(30*time.Minute)) || exp.After(now.Add(24*time.Hour)) {
			return fmt.Errorf("%w: expires_at must be 30 minutes to 24 hours ahead", billing.ErrRefused)
		}
	}
	return nil
}

// Send is one request: p's bytes under p's key, answered as the provider
// would, given the knobs. See the package doc and each knob.
func (f *Fake) Send(ctx context.Context, p billing.Prepared) (billing.Result, error) {
	f.mu.Lock()
	if f.CrashBeforeSend {
		f.CrashBeforeSend = false
		f.mu.Unlock()
		return billing.Result{}, ErrCrash
	}
	hook := f.BeforeSend
	f.mu.Unlock()
	var hookErr error
	if hook != nil {
		hookErr = hook(p)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	f.begin("Send")
	defer f.end()
	f.Sent = append(f.Sent, billing.Prepared{Kind: p.Kind, Method: p.Method, Path: p.Path, Body: bytes.Clone(p.Body), Key: p.Key})
	var r billing.Result
	err := hookErr
	if err == nil {
		r, err = f.send(ctx, p)
	}
	if f.CrashAfterSend {
		f.CrashAfterSend = false
		return billing.Result{}, ErrCrash
	}
	return r, err
}

func (f *Fake) send(ctx context.Context, p billing.Prepared) (billing.Result, error) {
	if f.Err != nil {
		// An unreachable provider: delivery unknown, so no response, never
		// a raw error (which the console treats as a crash).
		return billing.Result{}, fmt.Errorf("%w: %w", billing.ErrNoResponse, f.Err)
	}
	if f.timedOut() {
		return billing.Result{}, fmt.Errorf("%w: timed out before headers", billing.ErrNoResponse)
	}
	if f.FailBeforeDelivery > 0 {
		f.FailBeforeDelivery--
		return billing.Result{}, fmt.Errorf("%w: lost before delivery", billing.ErrNoResponse)
	}
	if f.RateLimit > 0 {
		f.RateLimit--
		return billing.Result{ProviderTime: f.respond(ctx)}, fmt.Errorf("%w: 429", billing.ErrNotExecuted)
	}
	if e, ok := f.keys[p.Key]; ok {
		d := f.respond(ctx)
		switch {
		case !e.same(p):
			return billing.Result{ProviderTime: d}, fmt.Errorf("%w: %w", billing.ErrIdempotencyMismatch, ErrKeyReused)
		case e.executing:
			return billing.Result{ProviderTime: d}, fmt.Errorf("%w: 409", billing.ErrInFlight)
		}
		r := cloneResult(e.result)
		r.Replayed, r.ProviderTime = true, d
		if r.Subscription != nil {
			r.Subscription.ProviderTime = d
		}
		return r, e.err
	}
	if f.inFlight > 0 {
		f.inFlight--
		return billing.Result{ProviderTime: f.respond(ctx)}, fmt.Errorf("%w: 409", billing.ErrInFlight)
	}
	body, err := decode(p)
	if err == nil {
		err = f.validate(body)
	}
	if err != nil {
		return billing.Result{ProviderTime: f.respond(ctx)}, err
	}

	// Execution begins: from here the answer is stored under the key.
	e := &keyEntry{method: p.Method, path: p.Path, body: bytes.Clone(p.Body), storedAt: f.ProviderClock}
	f.keys[p.Key] = e
	if f.held[p.Key] {
		delete(f.held, p.Key)
		e.executing = true
		f.late = append(f.late, &lateSend{p: p, body: body, afterRenewal: true})
		return billing.Result{}, fmt.Errorf("%w: timed out", billing.ErrNoResponse)
	}
	if f.lateArmed {
		f.lateArmed = false
		e.executing = true
		f.late = append(f.late, &lateSend{p: p, body: body, dueSeq: f.callSeq + f.lateAfter})
		return billing.Result{}, fmt.Errorf("%w: timed out", billing.ErrNoResponse)
	}
	if f.Cached500Before {
		f.Cached500Before = false
		e.err = fmt.Errorf("%w: 500", billing.ErrIndeterminate)
		return billing.Result{ProviderTime: f.respond(ctx)}, e.err
	}
	r, err := f.execute(body)
	e.result, e.err = cloneResult(r), err
	if f.Cached500After {
		f.Cached500After = false
		e.result, e.err = billing.Result{}, fmt.Errorf("%w: 500", billing.ErrIndeterminate)
		return billing.Result{ProviderTime: f.respond(ctx)}, e.err
	}
	if f.LoseNextResponse {
		f.LoseNextResponse = false
		return billing.Result{}, fmt.Errorf("%w: response lost", billing.ErrNoResponse)
	}
	d := f.respond(ctx)
	r.ProviderTime = d
	if r.Subscription != nil {
		r.Subscription.ProviderTime = d
	}
	return r, err
}

// land executes a late request and stores its answer under its key (the
// response itself was lost long ago).
func (f *Fake) land(l *lateSend) {
	r, err := f.execute(l.body)
	if e, ok := f.keys[l.p.Key]; ok && e.executing {
		// storedAt stays when execution began: the provider ages a key from
		// the original request (fact 6).
		e.executing, e.result, e.err = false, cloneResult(r), err
	}
}

// execute applies a parsed request to the provider's state.
func (f *Fake) execute(body any) (billing.Result, error) {
	switch b := body.(type) {
	case *paymentCheckoutBody:
		id := f.nextID("cs")
		s := &paymentSession{PaymentInfo: billing.PaymentInfo{SessionID: id, URL: "https://checkout.example.test/c/" + id,
			Status: "open", Amount: b.Request.Amount, AmountTotal: b.Request.Amount + f.PaymentTax, Currency: b.Request.Currency}, Request: b.Request, Created: f.ProviderClock}
		f.paymentSessions[id] = s
		info := s.PaymentInfo
		return billing.Result{Payment: &info}, nil
	case *paymentActionBody:
		for _, s := range f.paymentSessions {
			if s.PaymentIntent != b.Intent {
				continue
			}
			if s.IntentStatus != "requires_capture" {
				return billing.Result{}, billing.ErrRefused
			}
			s.IntentStatus = "succeeded"
			if b.Cancel {
				s.IntentStatus = "canceled"
			}
			s.Authorised = false
			info := billing.PaymentInfo{PaymentIntent: s.PaymentIntent, IntentStatus: s.IntentStatus, AmountTotal: s.AmountTotal, Currency: s.Currency}
			return billing.Result{Payment: &info}, nil
		}
		return billing.Result{}, billing.ErrRefused
	case *refundBody:
		return f.createRefund(b)
	case *billing.SetupCheckoutRequest:
		id := f.nextID("cs")
		info := billing.CheckoutInfo{ID: id, URL: "https://checkout.example.test/c/" + id, Customer: b.Customer, State: billing.CheckoutOpen}
		return billing.Result{Checkout: &info}, nil
	case *customerBody:
		id := f.nextID("cus")
		f.Customers[id] = &Customer{ID: id, Account: b.Account, Details: b.Details}
		return billing.Result{Customer: id}, nil
	case *checkoutBody:
		id := f.nextID("cs")
		s := &Session{
			CheckoutInfo: billing.CheckoutInfo{ID: id, URL: "https://checkout.example.test/c/" + id, Customer: b.Customer,
				IntentID: b.IntentID, Role: b.Role, State: billing.CheckoutOpen, ExpiresAt: fromUnix(b.ExpiresAt)},
			Created: f.ProviderClock,
			Request: billing.CheckoutRequest{Customer: b.Customer, AccountSqid: b.AccountSqid, IntentID: b.IntentID, Book: b.Book,
				Currency: b.Currency, Items: slices.Clone(b.Items), SuccessURL: b.SuccessURL, CancelURL: b.CancelURL,
				Coupon: b.Coupon, ExpiresAt: fromUnix(b.ExpiresAt), Role: b.Role},
		}
		f.Sessions[id] = s
		info := s.CheckoutInfo
		return billing.Result{Checkout: &info}, nil
	case *expireBody:
		if ps, ok := f.paymentSessions[b.Session]; ok {
			// A one-off Checkout: only an open one can be expired.
			if ps.Status != "open" {
				return billing.Result{}, fmt.Errorf("%w: only an open session can be expired", billing.ErrRefused)
			}
			ps.Status = "expired"
			return billing.Result{Checkout: &billing.CheckoutInfo{ID: ps.SessionID, Reference: ps.Request.Reference, State: billing.CheckoutExpired, ExpiresAt: ps.Request.ExpiresAt}}, nil
		}
		s, ok := f.Sessions[b.Session]
		if !ok {
			return billing.Result{}, fmt.Errorf("%w: no such session", billing.ErrRefused)
		}
		if s.State != billing.CheckoutOpen {
			return billing.Result{}, fmt.Errorf("%w: only an open session can be expired", billing.ErrRefused)
		}
		s.State = billing.CheckoutExpired
		info := s.CheckoutInfo
		return billing.Result{Checkout: &info}, nil
	case *changeBody:
		return f.applyChange(b)
	case *renewalBody:
		s, ok := f.Subs[b.Subscription]
		if !ok {
			return billing.Result{}, fmt.Errorf("%w: no such subscription", billing.ErrRefused)
		}
		if !s.Live {
			return billing.Result{}, fmt.Errorf("%w: the subscription has ended", billing.ErrRefused)
		}
		s.CancelAtPeriodEnd = !b.Renew
		return billing.Result{Subscription: snapshot(s)}, nil
	}
	return billing.Result{}, fmt.Errorf("%w: unknown request", billing.ErrRefused)
}

// applyChange is a subscription update. ProrateNone applies at once.
// ProrateNow is charged first: DeclineHard refuses it, FailPayment leaves
// it pending, otherwise it applies and writes a proration invoice. Either
// way an earlier pending update is discarded (the Fake's choice; the
// console never changes a subscription with an operation outstanding).
func (f *Fake) applyChange(b *changeBody) (billing.Result, error) {
	s, ok := f.Subs[b.Subscription]
	if !ok {
		return billing.Result{}, fmt.Errorf("%w: no such subscription", billing.ErrRefused)
	}
	if !s.Live {
		return billing.Result{}, fmt.Errorf("%w: the subscription has ended", billing.ErrRefused)
	}
	items := slices.Clone(s.Items)
	for _, c := range b.Items {
		if c.ItemID == "" {
			if c.PriceID == "" || c.Delete {
				return billing.Result{}, fmt.Errorf("%w: a new item needs a price", billing.ErrRefused)
			}
			if slices.ContainsFunc(items, func(it billing.Item) bool { return it.PriceID == c.PriceID }) {
				return billing.Result{}, fmt.Errorf("%w: price %s is already on the subscription", billing.ErrRefused, c.PriceID)
			}
			items = append(items, billing.Item{ItemID: f.nextID("si"), PriceID: c.PriceID, Quantity: c.Quantity, Currency: s.Currency})
			continue
		}
		i := slices.IndexFunc(items, func(it billing.Item) bool { return it.ItemID == c.ItemID })
		if i < 0 {
			return billing.Result{}, fmt.Errorf("%w: no item %s", billing.ErrRefused, c.ItemID)
		}
		if c.Delete {
			items = slices.Delete(items, i, i+1)
			continue
		}
		if c.PriceID != "" {
			items[i].PriceID = c.PriceID
		}
		items[i].Quantity = c.Quantity
	}
	if b.Proration == billing.ProrateNow {
		if f.DeclineHard > 0 {
			f.DeclineHard--
			return billing.Result{}, fmt.Errorf("%w: card declined", billing.ErrPaymentFailed)
		}
		if f.FailPayment > 0 {
			f.FailPayment--
			f.pending[s.ID] = items
			s.PendingUpdate, s.PendingExpires, s.Collecting = true, f.pendingExpiry(s), true
			return billing.Result{Subscription: snapshot(s)}, nil
		}
		f.dropPending(s)
		s.Items = items
		f.writeInvoice(s, ReasonUpdate, f.ProviderClock)
		return billing.Result{Subscription: snapshot(s)}, nil
	}
	f.dropPending(s)
	s.Items = items
	return billing.Result{Subscription: snapshot(s)}, nil
}

// pendingExpiry is fact 8: the period end when that is within 23 hours,
// otherwise 23 hours after the update.
func (f *Fake) pendingExpiry(s *billing.Subscription) time.Time {
	now := f.ProviderClock
	limit := now.Add(23 * time.Hour)
	if s.PeriodEnd.After(now) && !s.PeriodEnd.After(limit) {
		return s.PeriodEnd
	}
	return limit
}

func (f *Fake) writeInvoice(s *billing.Subscription, reason string, periodStart time.Time) string {
	id := f.nextID("in")
	lines := make([]billing.Item, len(s.Items))
	for i, it := range s.Items {
		lines[i] = billing.Item{PriceID: it.PriceID, Quantity: it.Quantity, Currency: it.Currency}
	}
	f.Invoices[id] = &Invoice{ID: id, Subscription: s.ID, Reason: reason, PeriodStart: periodStart, Lines: lines}
	return id
}

// ---- provider-side events and outcome knobs ----

// InFlight answers the next n Sends of a key not yet stored with a 409:
// billing.ErrInFlight, nothing executed or stored (fact 3: another request
// with the key is executing). The next Send after them executes.
func (f *Fake) InFlight(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inFlight = n
}

// CompleteLater makes the next Send that executes return
// billing.ErrNoResponse without applying, and land after n further
// requests of any kind have been answered (0: as soon as the Send itself
// is answered). Until it lands, a resend under its key is a 409, and reads
// do not show it: a negative read is not final.
func (f *Fake) CompleteLater(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lateArmed, f.lateAfter = true, n
}

// ApplyAfterRenewal holds the Send under key (sent later): it returns
// billing.ErrNoResponse, resends are a 409, and it applies at the next
// Renew, after the renewal invoice is written. Risk R1: a request that
// first applies after a renewal.
func (f *Fake) ApplyAfterRenewal(key string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	f.held[key] = true
}

// PruneKeysOlderThan forgets every stored key older than d by the provider
// clock (fact 6): the same bytes then execute anew, and other bytes are no
// longer an idempotency error.
func (f *Fake) PruneKeysOlderThan(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cutoff := f.ProviderClock.Add(-d)
	for k, e := range f.keys {
		if !e.executing && e.storedAt.Before(cutoff) {
			delete(f.keys, k)
		}
	}
}

// InvoiceReadFails fails the next n RenewalInvoice calls at their first
// request with ErrInjected (each counted under "RenewalInvoice").
func (f *Fake) InvoiceReadFails(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.invoiceErr = n
}

// Renew is the subscription reaching its period end: ProviderClock moves up
// to the old period end if it is behind (never back). A renewing
// subscription moves its period a year on (a month for boxes), keeps its items, drops any
// pending update, and gets a renewal invoice (ReasonCycle, PeriodStart the
// old period end) of its items' quantities. One set to cancel at period
// end ends instead. Then every request held by ApplyAfterRenewal applies.
// Renew is not a request: it is not counted.
func (f *Fake) Renew(subscription string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	f.settle()
	s, ok := f.Subs[subscription]
	if !ok || !s.Live {
		return fmt.Errorf("billingtest: %s is not a live subscription", subscription)
	}
	f.dropPending(s)
	if f.ProviderClock.Before(s.PeriodEnd) {
		f.ProviderClock = s.PeriodEnd
	}
	if s.CancelAtPeriodEnd {
		s.Live, s.State, s.ProviderStatus = false, billing.StateEnded, "canceled"
		s.Billable, s.RenewalFailing, s.PeriodPaid = false, false, false
	} else {
		old := s.PeriodEnd
		s.PeriodStart, s.PeriodEnd, s.PeriodPaid = old, periodAfter(s.Role, old), true
		f.writeInvoice(s, ReasonCycle, old)
	}
	var keep []*lateSend
	for _, l := range f.late {
		if l.afterRenewal {
			f.land(l)
			continue
		}
		keep = append(keep, l)
	}
	f.late = keep
	return nil
}

// periodAfter is when a period that starts at from ends: boxes are paid for
// by the month, and everything else by the year.
func periodAfter(role string, from time.Time) time.Time {
	if role == billing.RoleBoxes {
		return from.AddDate(0, 1, 0)
	}
	return from.AddDate(1, 0, 0)
}

// PayPending is the buyer paying a pending update later: its items apply
// and a proration invoice is written.
func (f *Fake) PayPending(subscription string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	f.settle()
	s, ok := f.Subs[subscription]
	if !ok || !s.PendingUpdate {
		return fmt.Errorf("billingtest: %s has no pending update", subscription)
	}
	if items, ok := f.pending[subscription]; ok {
		s.Items = items
	}
	f.dropPending(s)
	f.writeInvoice(s, ReasonUpdate, f.ProviderClock)
	return nil
}

// ExpirePending drops a pending update now, as the provider does at
// PendingExpires: nothing applied.
func (f *Fake) ExpirePending(subscription string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	s, ok := f.Subs[subscription]
	if !ok || !s.PendingUpdate {
		return fmt.Errorf("billingtest: %s has no pending update", subscription)
	}
	f.dropPending(s)
	return nil
}

// CompleteCheckout is the buyer paying an open session: it makes a live,
// paid subscription of the session's items (period ending a year from the
// provider clock, or a month for boxes, metadata naming the account), marks the session
// complete, and returns the subscription's id. A session that is not open
// (expired, completed, or past its expires_at) refuses.
func (f *Fake) CompleteCheckout(sessionID string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	f.settle()
	s, ok := f.Sessions[sessionID]
	if !ok || s.State != billing.CheckoutOpen {
		return "", fmt.Errorf("billingtest: session %s is not open", sessionID)
	}
	sub := &billing.Subscription{
		ID: f.nextID("sub"), Customer: s.Customer, Account: s.Request.AccountSqid, ProviderStatus: "active",
		State: billing.StatePaid, Live: true, Billable: true, Currency: s.Request.Currency, Role: s.Request.Role,
		PeriodStart: f.ProviderClock, PeriodEnd: periodAfter(s.Request.Role, f.ProviderClock), PeriodPaid: true, ItemsComplete: true,
	}
	for _, it := range s.Request.Items {
		sub.Items = append(sub.Items, billing.Item{ItemID: f.nextID("si"), PriceID: it.PriceID, Quantity: it.Quantity, Currency: s.Request.Currency})
	}
	f.Subs[sub.ID] = sub
	s.State, s.Subscription = billing.CheckoutComplete, sub.ID
	f.Checkouts[sessionID] = sub.ID
	f.writeInvoice(sub, ReasonCreate, f.ProviderClock)
	return sub.ID, nil
}

// ExpireCheckout expires an open session at the provider (not a console
// request).
func (f *Fake) ExpireCheckout(sessionID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	s, ok := f.Sessions[sessionID]
	if !ok || s.State != billing.CheckoutOpen {
		return fmt.Errorf("billingtest: session %s is not open", sessionID)
	}
	s.State = billing.CheckoutExpired
	return nil
}

// AddSession seeds a session, giving it an id, URL and creation time when
// they are empty. It returns the id.
func (f *Fake) AddSession(s *Session) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	if s.ID == "" {
		s.ID = f.nextID("cs")
	}
	if s.URL == "" {
		s.URL = "https://checkout.example.test/c/" + s.ID
	}
	if s.Created.IsZero() {
		s.Created = f.ProviderClock
	}
	f.Sessions[s.ID] = s
	return s.ID
}

// AddInvoice seeds an invoice, giving it an id when empty. It returns the
// id.
func (f *Fake) AddInvoice(inv *Invoice) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	if inv.ID == "" {
		inv.ID = f.nextID("in")
	}
	f.Invoices[inv.ID] = inv
	return inv.ID
}

var _ billing.Provider = (*Fake)(nil)

type paymentSession struct {
	billing.PaymentInfo
	Created time.Time
	Request billing.PaymentCheckoutRequest
}

type paymentCheckoutBody struct {
	Request billing.PaymentCheckoutRequest
}
type paymentActionBody struct {
	Intent string
	Cancel bool
}

// PreparePaymentCheckout encodes a one-off payment for later capture using
// req.Key. It makes no provider call; the session adds PaymentTax.
func (f *Fake) PreparePaymentCheckout(req billing.PaymentCheckoutRequest) (billing.Prepared, error) {
	if req.AccountSqid == "" || req.Customer == "" || req.Currency == "" || req.Amount <= 0 || req.Description == "" || req.Reference == "" || req.SuccessURL == "" || req.CancelURL == "" || req.ExpiresAt.IsZero() {
		return billing.Prepared{}, billing.ErrRefused
	}
	key := req.Key
	req.Key = ""
	return prepare(billing.PreparedPaymentCheckout, key, &paymentCheckoutBody{Request: req})
}

// PrepareCapture encodes capture of an authorised PaymentIntent under key.
// It makes no provider call.
func (f *Fake) PrepareCapture(paymentIntent, key string) (billing.Prepared, error) {
	if paymentIntent == "" {
		return billing.Prepared{}, billing.ErrRefused
	}
	return prepare(billing.PreparedCapture, key, &paymentActionBody{Intent: paymentIntent})
}

// PrepareCancelPayment encodes release of a PaymentIntent's authorisation
// under key. It makes no provider call.
func (f *Fake) PrepareCancelPayment(paymentIntent, key string) (billing.Prepared, error) {
	if paymentIntent == "" {
		return billing.Prepared{}, billing.ErrRefused
	}
	return prepare(billing.PreparedCancelPayment, key, &paymentActionBody{Intent: paymentIntent, Cancel: true})
}

// PaymentCheckout reads the session and PaymentIntent status. ErrNotFound if
// absent. Amount is the requested pre-tax amount; AmountTotal adds the
// PaymentTax the session was created with.
func (f *Fake) PaymentCheckout(ctx context.Context, sessionID string) (billing.PaymentInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.begin("PaymentCheckout")
	defer f.end()
	if f.Err != nil {
		return billing.PaymentInfo{}, f.Err
	}
	if f.timedOut() {
		return billing.PaymentInfo{}, billing.ErrNoResponse
	}
	f.respond(ctx)
	s, ok := f.paymentSessions[sessionID]
	if !ok {
		return billing.PaymentInfo{}, billing.ErrNotFound
	}
	return s.PaymentInfo, nil
}

// CompletePaymentCheckout simulates a buyer completing an open session and
// authorising its payment. It returns the new PaymentIntent ID, sets Status
// to complete and IntentStatus to requires_capture, and leaves capture to Send.
// Missing or expired sessions, and sessions already complete, return ErrRefused.
func (f *Fake) CompletePaymentCheckout(sessionID string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	f.settle()
	s, ok := f.paymentSessions[sessionID]
	if !ok || s.Status != "open" {
		return "", billing.ErrRefused
	}
	s.Status = "complete"
	if s.PaymentIntent == "" {
		s.PaymentIntent = f.nextID("pi")
	}
	s.IntentStatus = "requires_capture"
	s.Authorised = true
	switch {
	case f.CaptureWindow == 0:
		s.CaptureBefore = f.ProviderClock.Add(7 * 24 * time.Hour).UTC()
	case f.CaptureWindow > 0:
		s.CaptureBefore = f.ProviderClock.Add(f.CaptureWindow).UTC()
	}
	return s.PaymentIntent, nil
}

// DeclinePaymentCheckout simulates a buyer's card declined in an open
// session: the session stays open, so the buyer may try again, and its
// PaymentIntent needs a new payment method. A session that is not open
// refuses.
func (f *Fake) DeclinePaymentCheckout(sessionID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	f.settle()
	s, ok := f.paymentSessions[sessionID]
	if !ok || s.Status != "open" {
		return billing.ErrRefused
	}
	if s.PaymentIntent == "" {
		s.PaymentIntent = f.nextID("pi")
	}
	s.IntentStatus, s.Authorised = "requires_payment_method", false
	return nil
}

func (f *Fake) PrepareSetupCheckout(req billing.SetupCheckoutRequest) (billing.Prepared, error) {
	if req.Customer == "" || req.AccountSqid == "" || req.SuccessURL == "" || req.CancelURL == "" {
		return billing.Prepared{}, billing.ErrRefused
	}
	return prepare(billing.PreparedSetupCheckout, req.Key, &req)
}

type refundBody struct {
	Intent   string
	Purchase string
	Attempt  int
}

// PrepareRefund encodes a full refund of a captured PaymentIntent under
// key, tagged with purchase and attempt. It makes no provider call.
func (f *Fake) PrepareRefund(paymentIntent, purchase string, attempt int, key string) (billing.Prepared, error) {
	if paymentIntent == "" || purchase == "" || attempt < 1 {
		return billing.Prepared{}, billing.ErrRefused
	}
	return prepare(billing.PreparedRefund, key, &refundBody{Intent: paymentIntent, Purchase: purchase, Attempt: attempt})
}

// createRefund refunds a captured intent in full. An intent not captured,
// or one already refunded (a refund pending, requiring action or
// succeeded), refuses; after a failed or canceled refund the money is
// still ours to refund. The refund's status is NextRefundStatus, else
// succeeded.
func (f *Fake) createRefund(b *refundBody) (billing.Result, error) {
	var session *paymentSession
	for _, s := range f.paymentSessions {
		if s.PaymentIntent == b.Intent {
			session = s
		}
	}
	if session == nil || session.IntentStatus != "succeeded" {
		return billing.Result{}, fmt.Errorf("%w: nothing captured to refund", billing.ErrRefused)
	}
	for _, r := range f.refunds {
		if r.PaymentIntent == b.Intent && !refundReturnsNothing(r.Status) {
			return billing.Result{}, fmt.Errorf("%w: already refunded", billing.ErrRefused)
		}
	}
	status := f.NextRefundStatus
	f.NextRefundStatus = ""
	if status == "" {
		status = billing.RefundSucceeded
	}
	r := &billing.RefundInfo{ID: f.nextID("re"), PaymentIntent: b.Intent, Status: status, Amount: session.AmountTotal,
		Currency: session.Currency, Purchase: b.Purchase, Attempt: b.Attempt}
	f.refunds[r.ID] = r
	info := *r
	return billing.Result{Refund: &info}, nil
}

func refundReturnsNothing(status string) bool {
	return status == billing.RefundFailed || status == billing.RefundCanceled
}

// SettleRefund is the provider moving a refund that is pending or requires
// action to status (succeeded, failed, canceled, or the other unsettled
// status). A refund already settled, or one that does not exist, refuses.
func (f *Fake) SettleRefund(refundID, status string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	r, ok := f.refunds[refundID]
	if !ok || (r.Status != billing.RefundPending && r.Status != billing.RefundRequiresAction) {
		return fmt.Errorf("billingtest: refund %s is not pending", refundID)
	}
	switch status {
	case billing.RefundPending, billing.RefundRequiresAction, billing.RefundSucceeded, billing.RefundFailed, billing.RefundCanceled:
	default:
		return fmt.Errorf("billingtest: refund status %q", status)
	}
	r.Status = status
	return nil
}

// Refund reads one refund. ErrNotFound when there is none.
func (f *Fake) Refund(ctx context.Context, refundID string) (billing.RefundInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.begin("Refund")
	defer f.end()
	if f.Err != nil {
		return billing.RefundInfo{}, f.Err
	}
	if f.timedOut() {
		return billing.RefundInfo{}, billing.ErrNoResponse
	}
	f.respond(ctx)
	r, ok := f.refunds[refundID]
	if !ok {
		return billing.RefundInfo{}, billing.ErrNotFound
	}
	return *r, nil
}

// Refunds lists every refund of the PaymentIntent in id (creation) order,
// paged like the provider's lists. ErrNotFound when no payment has that
// intent.
func (f *Fake) Refunds(ctx context.Context, paymentIntent string) ([]billing.RefundInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	known := paymentIntent != "" && len(sortedKeys(f.paymentSessions, func(s *paymentSession) bool { return s.PaymentIntent == paymentIntent })) > 0
	if !known {
		f.begin("Refunds")
		defer f.end()
		if f.Err != nil {
			return nil, f.Err
		}
		if f.timedOut() {
			return nil, billing.ErrNoResponse
		}
		f.respond(ctx)
		return nil, billing.ErrNotFound
	}
	ids := sortedKeys(f.refunds, func(r *billing.RefundInfo) bool { return r.PaymentIntent == paymentIntent })
	out := []billing.RefundInfo{}
	if err := f.list(ctx, "Refunds", ids, func(id string) { out = append(out, *f.refunds[id]) }); err != nil {
		return nil, err
	}
	return out, nil
}
