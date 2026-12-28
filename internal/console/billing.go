package console

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/fxrate"
	"github.com/carlosframework/platform/internal/plans"
)

// BillingConfig is a console's billing configuration (plans-caps-packs spec
// §9, §10). nil on Config means billing is off: the webhook answers 404,
// the billing doors 409, the sync pass returns at once, and no billing row
// is written.
type BillingConfig struct {
	LiveMode bool
	Book     *plans.PriceBook
	Prices   billing.PriceMap
	Provider billing.Provider
	// HouseCoupon is the coupon id a house account's Checkout carries
	// (CARLOS_STRIPE_HOUSE_COUPON), "" for none. The console copies it into
	// CheckoutRequest.Coupon, so it is frozen in the prepared bytes.
	HouseCoupon string
	// Rates is where the daily euro reference rates come from
	// (billingRatesPass); nil fetches none.
	Rates fxrate.Source
	// Boxes is the monthly prices of managed boxes
	// (CARLOS_BILLING_BOX_PRICES). nil was never configured: nobody pays for
	// boxes and none needs a place. BoxesBroken is configured but unreadable:
	// no box is sold or created until it is corrected, and yearly billing
	// carries on.
	Boxes       *billing.BoxPrices
	BoxesBroken bool
}

// billingRuntime is a server's billing state. ready is set once the
// provider's readiness check has passed; until then the webhook answers 503
// and nothing syncs. locks serialise one account's syncs: the console runs
// as one process per deployment, so an in-process lock is enough.
type billingRuntime struct {
	cfg   *BillingConfig
	ready atomic.Bool
	// boxesReady is set once the provider agrees with the box prices.
	// Selling needs it. Recognising a place already paid for doesn't.
	boxesReady atomic.Bool
	locks      keyedLocks
	// monotonic is the monotonic source every request's ClockRecorder reads
	// (plans 6b, Invariant 9): nil is the process's own clock; tests inject
	// the Fake's so provider time can be aged without waiting.
	monotonic func() time.Duration
	// wait is the in-handler retry backoff (Call 17): nil sleeps on the
	// console clock, honouring ctx; tests replace it.
	wait func(ctx context.Context, d time.Duration)
}

func newBillingRuntime(cfg *BillingConfig) *billingRuntime {
	if cfg == nil {
		return nil
	}
	return &billingRuntime{cfg: cfg}
}
