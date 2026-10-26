package console

import (
	"sync/atomic"

	"github.com/carlosframework/platform/internal/billing"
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
}

// billingRuntime is a server's billing state. ready is set once the
// provider's readiness check has passed; until then the webhook answers 503
// and nothing syncs. locks serialise one account's syncs: the console runs
// as one process per deployment, so an in-process lock is enough.
type billingRuntime struct {
	cfg   *BillingConfig
	ready atomic.Bool
	locks keyedLocks
}

func newBillingRuntime(cfg *BillingConfig) *billingRuntime {
	if cfg == nil {
		return nil
	}
	return &billingRuntime{cfg: cfg}
}
