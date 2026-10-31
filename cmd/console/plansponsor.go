package main

import (
	"errors"
	"log"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/plans"
)

// sponsorAtStart settles the catalog's launch sponsorship
// (console.SettleLaunchSponsorship): it records the rule every account
// insert applies, and applies it to the accounts already here. It returns
// the catalog to serve with. When a cutoff does not settle, plans are off
// for this start: no catalog, as if none were configured, said loudly, and
// plansOff is true so billing is left off rather than refusing the start.
// The next start tries again.
//
// When an old rule could not be removed (console.ErrLaunchRuleNotCleared)
// it returns the error and the console must not start: the stale rule
// would go on sponsoring every account inserted under a catalog that no
// longer asks for it. systemd restarts the console.
func sponsorAtStart(st *console.Store, cat *plans.Catalog, now time.Time) (_ *plans.Catalog, plansOff bool, _ error) {
	n, err := console.SettleLaunchSponsorship(st, cat, now)
	if errors.Is(err, console.ErrLaunchRuleNotCleared) {
		return nil, true, err
	}
	if err != nil {
		log.Printf("console: PLANS ARE OFF: CARLOS_PLAN_CATALOG is set, but its launch sponsorship "+
			"(sponsor_accounts_before) did not settle: %v. This console runs with no plans and no billing; "+
			"fix it and restart, and the next start tries again", err)
		return nil, true, nil
	}
	if n > 0 {
		log.Printf("console: sponsored %d existing accounts with no limits (created before %s)", n,
			cat.SponsorCutoff().UTC().Format(time.RFC3339))
	}
	return cat, false, nil
}

// billingConfigFor is billingConfig, except that billing stays off,
// loudly, on a start whose plans sponsorAtStart turned off: billing needs a
// catalog, and refusing the start would take the whole console down for a
// sponsorship the next start retries.
func billingConfigFor(getenv func(string) string, cat *plans.Catalog, plansOff bool) (*console.BillingConfig, error) {
	if plansOff {
		if mode := strings.TrimSpace(getenv("CARLOS_BILLING")); mode != "" && mode != "off" {
			log.Print("console: BILLING IS OFF: CARLOS_BILLING is set, but billing needs plans, which are off for this start")
		}
		return nil, nil
	}
	return billingConfig(getenv, cat)
}
