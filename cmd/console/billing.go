package main

import (
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/billingstripe"
	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/fxrate"
	"github.com/carlosframework/platform/internal/plans"
)

// billingConfigError names the variable at fault and never its value: the
// values are secrets, or carry them.
func billingConfigError(variable string) error {
	return fmt.Errorf("console: invalid billing configuration: %s", variable) // copy: Luna, 2026-10-25
}

// billingConfig reads the billing configuration from the console's
// environment (plans-caps-packs spec §3, §9). CARLOS_BILLING unset or "off"
// is nil, nil: billing is dormant and nothing else is read. The keys come
// from the console's EnvironmentFile only, never a flag, a file path or the
// bucket. A live console refuses a draft price book.
func billingConfig(getenv func(string) string, cat *plans.Catalog) (*console.BillingConfig, error) {
	mode := strings.TrimSpace(getenv("CARLOS_BILLING"))
	if mode == "" || mode == "off" {
		return nil, nil
	}
	if mode != "test" && mode != "live" {
		return nil, billingConfigError("CARLOS_BILLING")
	}
	live := mode == "live"
	if cat == nil {
		return nil, billingConfigError("CARLOS_PLAN_CATALOG")
	}
	key := strings.TrimSpace(getenv("CARLOS_STRIPE_SECRET_KEY"))
	prefix := "rk_test_"
	if live {
		prefix = "rk_live_"
	}
	if !strings.HasPrefix(key, prefix) || len(key) <= len(prefix) {
		return nil, billingConfigError("CARLOS_STRIPE_SECRET_KEY")
	}
	account := strings.TrimSpace(getenv("CARLOS_STRIPE_ACCOUNT"))
	if !strings.HasPrefix(account, "acct_") || len(account) <= len("acct_") {
		return nil, billingConfigError("CARLOS_STRIPE_ACCOUNT")
	}
	primary := strings.TrimSpace(getenv("CARLOS_STRIPE_WEBHOOK_SECRET"))
	if !strings.HasPrefix(primary, "whsec_") || len(primary) <= len("whsec_") {
		return nil, billingConfigError("CARLOS_STRIPE_WEBHOOK_SECRET")
	}
	secrets := []string{primary}
	if rotation := strings.TrimSpace(getenv("CARLOS_STRIPE_PREVIOUS_WEBHOOK_SECRETS")); rotation != "" {
		seen := map[string]bool{primary: true}
		for _, v := range strings.Split(rotation, ",") {
			s := strings.TrimSpace(v)
			if !strings.HasPrefix(s, "whsec_") || len(s) <= len("whsec_") || seen[s] {
				return nil, billingConfigError("CARLOS_STRIPE_PREVIOUS_WEBHOOK_SECRETS")
			}
			seen[s] = true
			secrets = append(secrets, s)
		}
		if len(secrets) > 3 {
			return nil, billingConfigError("CARLOS_STRIPE_PREVIOUS_WEBHOOK_SECRETS")
		}
	}
	bookPath := strings.TrimSpace(getenv("CARLOS_PRICE_BOOK"))
	if bookPath == "" {
		return nil, billingConfigError("CARLOS_PRICE_BOOK")
	}
	book, err := plans.LoadPriceBook(bookPath, cat)
	if err != nil || (live && !book.Approved()) {
		return nil, billingConfigError("CARLOS_PRICE_BOOK")
	}
	prices, err := billing.ParsePriceMap(getenv("CARLOS_BILLING_PRICES"), book)
	if err != nil {
		return nil, billingConfigError("CARLOS_BILLING_PRICES")
	}
	boxes, boxesBroken := boxPrices(getenv("CARLOS_BILLING_BOX_PRICES"), prices)
	portal := strings.TrimSpace(getenv("CARLOS_STRIPE_PORTAL_CONFIGURATION"))
	if !billingstripe.ValidPortalConfiguration(portal) {
		return nil, billingConfigError("CARLOS_STRIPE_PORTAL_CONFIGURATION")
	}
	coupon := strings.TrimSpace(getenv("CARLOS_STRIPE_HOUSE_COUPON"))
	if coupon != "" && !billingstripe.ValidCouponID(coupon) {
		return nil, billingConfigError("CARLOS_STRIPE_HOUSE_COUPON")
	}
	// The clock probe reads one of the current book's prices.
	var priceIDs []string
	for _, ref := range prices.Refs(book.Version) {
		if id, ok := prices.ID(ref); ok {
			priceIDs = append(priceIDs, id)
		}
	}
	provider, err := billingstripe.NewProvider(billingstripe.ProviderConfig{
		SecretKey: key, Account: account, WebhookSecrets: secrets, LiveMode: live,
		PortalConfiguration: portal, HouseCoupon: coupon, PriceIDs: priceIDs,
	})
	if err != nil {
		return nil, billingConfigError("CARLOS_STRIPE_SECRET_KEY")
	}
	return &console.BillingConfig{LiveMode: live, Book: book, Prices: prices, Provider: provider, HouseCoupon: coupon,
		Rates: fxrate.ECB{URL: fxrate.ECBDailyURL},
		Boxes: boxes, BoxesBroken: boxesBroken,
	}, nil
}

// boxPrices reads the monthly prices of managed boxes. Unset is nil: nobody
// pays for boxes. A value that can't be used never stops the console, as
// yearly billing doesn't need it, but it is reported as broken so that no
// box is sold or created free of charge meanwhile.
func boxPrices(raw string, prices billing.PriceMap) (*billing.BoxPrices, bool) {
	if strings.TrimSpace(raw) == "" {
		return nil, false
	}
	p, err := billing.ParseBoxPrices(raw)
	if err == nil && p.Overlaps(prices) {
		err = errors.New("a box price is also a yearly price")
	}
	if err != nil {
		log.Printf("console: CARLOS_BILLING_BOX_PRICES can't be used, so no managed box can be bought or created: %v", err)
		return nil, true
	}
	return p, false
}
