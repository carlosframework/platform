// Package billingtest is an in-memory billing.Provider for tests.
package billingtest

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/plans"
)

// Fake is an in-memory billing.Provider. Set Subs and Checkouts to what the
// provider would say; set Err to make every call fail, CheckErr to fail
// only the readiness check. Calls counts every call but ParseEvent.
type Fake struct {
	mu        sync.Mutex
	Subs      map[string]*billing.Subscription
	Checkouts map[string]string
	Err       error
	CheckErr  error
	Calls     int
	// SubErr fails Subscription for one id only.
	SubErr map[string]error
	// CustomerCalls counts CustomerSubscriptions calls.
	CustomerCalls int
	// BeforeSubscription, when set, runs at the start of every
	// Subscription call, outside the Fake's lock (so it may call back into
	// the code under test); a non-nil error is returned as the read's.
	BeforeSubscription func(id string) error
}

// New is an empty Fake.
func New() *Fake {
	return &Fake{Subs: map[string]*billing.Subscription{}, Checkouts: map[string]string{}}
}

// Lock and Unlock guard a test's edits to the maps while the code under
// test may be reading them.
func (f *Fake) Lock()   { f.mu.Lock() }
func (f *Fake) Unlock() { f.mu.Unlock() }

// ParseEvent accepts a JSON {"id","kind","object","live"} body under the
// header Fake-Signature: ok.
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
	case billing.EventSubscription, billing.EventCheckout, billing.EventIgnored:
	default:
		return billing.Event{}, billing.ErrBadEvent
	}
	return billing.Event{ID: e.ID, Kind: billing.EventKind(e.Kind), Object: e.Object, LiveMode: e.Live}, nil
}

// Subscription returns a copy of Subs[id], or billing.ErrNotFound.
func (f *Fake) Subscription(_ context.Context, id string) (*billing.Subscription, error) {
	f.mu.Lock()
	hook := f.BeforeSubscription
	f.mu.Unlock()
	if hook != nil {
		if err := hook(id); err != nil {
			f.mu.Lock()
			f.Calls++
			f.mu.Unlock()
			return nil, err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Calls++
	if f.Err != nil {
		return nil, f.Err
	}
	if err := f.SubErr[id]; err != nil {
		return nil, err
	}
	s, ok := f.Subs[id]
	if !ok {
		return nil, billing.ErrNotFound
	}
	c := *s
	c.Items = append([]billing.Item(nil), s.Items...)
	return &c, nil
}

// CustomerSubscriptions returns the ids of Subs on customer, in id order.
func (f *Fake) CustomerSubscriptions(_ context.Context, customer string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Calls++
	f.CustomerCalls++
	if f.Err != nil {
		return nil, f.Err
	}
	var ids []string
	for id, s := range f.Subs {
		if s.Customer == customer {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	if len(ids) > billing.MaxCustomerSubscriptions {
		ids = ids[:billing.MaxCustomerSubscriptions]
	}
	return ids, nil
}

// CheckoutSubscription returns Checkouts[id], "" when absent.
func (f *Fake) CheckoutSubscription(_ context.Context, id string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Calls++
	if f.Err != nil {
		return "", f.Err
	}
	return f.Checkouts[id], nil
}

// Check returns Err, then CheckErr.
func (f *Fake) Check(context.Context, *plans.PriceBook, billing.PriceMap) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Calls++
	if f.Err != nil {
		return f.Err
	}
	return f.CheckErr
}

var _ billing.Provider = (*Fake)(nil)
