package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/plans"
)

const (
	exampleCatalogPath = "../../internal/plans/testdata/example-catalog.json"
	exampleBookPath    = "../../internal/plans/testdata/example-pricebook.json"
	testSecretKey      = "rk_test_51SecretValue"
)

func billingCatalog(t *testing.T) *plans.Catalog {
	t.Helper()
	c, err := plans.LoadCatalog(exampleCatalogPath)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

var keyChars = regexp.MustCompile(`[^A-Za-z0-9]`)

// examplePrices is a full CARLOS_BILLING_PRICES for the example book.
func examplePrices(t *testing.T, book *plans.PriceBook) map[string]string {
	t.Helper()
	m := map[string]string{}
	add := func(r billing.PriceRef) { m[r.Key()] = "price_" + keyChars.ReplaceAllString(r.Key(), "") }
	for name := range book.Plans {
		for _, c := range book.Currencies {
			add(billing.PriceRef{Book: book.Version, Kind: billing.KindPlan, Name: name, Currency: c})
		}
	}
	for name := range book.Packs {
		for _, c := range book.Currencies {
			add(billing.PriceRef{Book: book.Version, Kind: billing.KindPack, Name: name, Currency: c})
		}
	}
	return m
}

func billingEnv(t *testing.T) map[string]string {
	t.Helper()
	book, err := plans.LoadPriceBook(exampleBookPath, billingCatalog(t))
	if err != nil {
		t.Fatal(err)
	}
	prices, _ := json.Marshal(examplePrices(t, book))
	return map[string]string{
		"CARLOS_BILLING":                     "test",
		"CARLOS_PRICE_BOOK":                  exampleBookPath,
		"CARLOS_BILLING_PRICES":              string(prices),
		"CARLOS_STRIPE_SECRET_KEY":           testSecretKey,
		"CARLOS_STRIPE_ACCOUNT":              "acct_1Example",
		"CARLOS_STRIPE_WEBHOOK_SECRET":       "whsec_primary",
		"CARLOS_STRIPE_PORTAL_CONFIGURATION": "bpc_1Example",
	}
}

func getenvFrom(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestBillingConfigOff(t *testing.T) {
	for _, mode := range []string{"", "off"} {
		env := billingEnv(t)
		env["CARLOS_BILLING"] = mode
		env["CARLOS_STRIPE_SECRET_KEY"] = "garbage"
		cfg, err := billingConfig(getenvFrom(env), nil)
		if cfg != nil || err != nil {
			t.Errorf("CARLOS_BILLING=%q: %v, %v; want nil, nil", mode, cfg, err)
		}
	}
}

func TestBillingConfigRefuses(t *testing.T) {
	approved := filepath.Join(t.TempDir(), "approved.json")
	otherCatalog := filepath.Join(t.TempDir(), "other.json")
	src, err := os.ReadFile(exampleBookPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(approved, []byte(strings.Replace(string(src), `"status": "draft"`, `"status": "approved"`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(otherCatalog, []byte(strings.Replace(string(src), `"2026-11-14-v1"`, `"2026-01-01-v0"`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, variable string
		edit           func(env map[string]string)
		noCatalog      bool
	}{
		{"mode on", "CARLOS_BILLING", func(e map[string]string) { e["CARLOS_BILLING"] = "on" }, false},
		{"test with a live key", "CARLOS_STRIPE_SECRET_KEY", func(e map[string]string) { e["CARLOS_STRIPE_SECRET_KEY"] = "rk_live_51SecretValue" }, false},
		{"live with a test key", "CARLOS_STRIPE_SECRET_KEY", func(e map[string]string) {
			e["CARLOS_BILLING"] = "live"
			e["CARLOS_PRICE_BOOK"] = approved
		}, false},
		{"full secret key", "CARLOS_STRIPE_SECRET_KEY", func(e map[string]string) { e["CARLOS_STRIPE_SECRET_KEY"] = "sk_test_51SecretValue" }, false},
		{"bare prefix", "CARLOS_STRIPE_SECRET_KEY", func(e map[string]string) { e["CARLOS_STRIPE_SECRET_KEY"] = "rk_test_" }, false},
		{"no account", "CARLOS_STRIPE_ACCOUNT", func(e map[string]string) { delete(e, "CARLOS_STRIPE_ACCOUNT") }, false},
		{"account not acct_", "CARLOS_STRIPE_ACCOUNT", func(e map[string]string) { e["CARLOS_STRIPE_ACCOUNT"] = "cus_1" }, false},
		{"no webhook secret", "CARLOS_STRIPE_WEBHOOK_SECRET", func(e map[string]string) { delete(e, "CARLOS_STRIPE_WEBHOOK_SECRET") }, false},
		{"webhook secret not whsec_", "CARLOS_STRIPE_WEBHOOK_SECRET", func(e map[string]string) { e["CARLOS_STRIPE_WEBHOOK_SECRET"] = "secret" }, false},
		{"three previous secrets", "CARLOS_STRIPE_PREVIOUS_WEBHOOK_SECRETS", func(e map[string]string) {
			e["CARLOS_STRIPE_PREVIOUS_WEBHOOK_SECRETS"] = "whsec_a,whsec_b,whsec_c"
		}, false},
		{"repeated secret", "CARLOS_STRIPE_PREVIOUS_WEBHOOK_SECRETS", func(e map[string]string) {
			e["CARLOS_STRIPE_PREVIOUS_WEBHOOK_SECRETS"] = "whsec_primary"
		}, false},
		{"previous secret not whsec_", "CARLOS_STRIPE_PREVIOUS_WEBHOOK_SECRETS", func(e map[string]string) {
			e["CARLOS_STRIPE_PREVIOUS_WEBHOOK_SECRETS"] = "whsec_a,,"
		}, false},
		{"no catalog", "CARLOS_PLAN_CATALOG", func(map[string]string) {}, true},
		{"book path missing", "CARLOS_PRICE_BOOK", func(e map[string]string) { e["CARLOS_PRICE_BOOK"] = filepath.Join(t.TempDir(), "none.json") }, false},
		{"no book", "CARLOS_PRICE_BOOK", func(e map[string]string) { delete(e, "CARLOS_PRICE_BOOK") }, false},
		{"book over another catalog", "CARLOS_PRICE_BOOK", func(e map[string]string) { e["CARLOS_PRICE_BOOK"] = otherCatalog }, false},
		{"live with a draft book", "CARLOS_PRICE_BOOK", func(e map[string]string) {
			e["CARLOS_BILLING"] = "live"
			e["CARLOS_STRIPE_SECRET_KEY"] = "rk_live_51SecretValue"
		}, false},
		{"prices missing a key", "CARLOS_BILLING_PRICES", func(e map[string]string) {
			var m map[string]string
			_ = json.Unmarshal([]byte(e["CARLOS_BILLING_PRICES"]), &m)
			delete(m, "example-v1/pack/email/gbp")
			b, _ := json.Marshal(m)
			e["CARLOS_BILLING_PRICES"] = string(b)
		}, false},
		{"prices not json", "CARLOS_BILLING_PRICES", func(e map[string]string) { e["CARLOS_BILLING_PRICES"] = "price_x" }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := billingEnv(t)
			tc.edit(env)
			cat := billingCatalog(t)
			if tc.noCatalog {
				cat = nil
			}
			cfg, err := billingConfig(getenvFrom(env), cat)
			if err == nil || cfg != nil {
				t.Fatalf("accepted: %v", cfg)
			}
			if want := "console: invalid billing configuration: " + tc.variable; err.Error() != want {
				t.Errorf("error %q, want %q", err, want)
			}
			for _, v := range env {
				if len(v) > 6 && strings.Contains(err.Error(), v) {
					t.Errorf("error %q carries a value", err)
				}
			}
		})
	}
}

func TestBillingConfigTestModeAcceptsDraft(t *testing.T) {
	env := billingEnv(t)
	env["CARLOS_STRIPE_PREVIOUS_WEBHOOK_SECRETS"] = "whsec_old1, whsec_old2"
	cfg, err := billingConfig(getenvFrom(env), billingCatalog(t))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LiveMode || cfg.Book == nil || cfg.Book.Version != "example-v1" || cfg.Provider == nil {
		t.Fatalf("cfg = %+v", cfg)
	}
	if _, ok := cfg.Prices.ID(billing.PriceRef{Book: "example-v1", Kind: billing.KindPlan, Name: "personal", Currency: "usd"}); !ok {
		t.Error("price map lacks personal/usd")
	}
}

func TestBillingConfigLiveAcceptsApproved(t *testing.T) {
	approved := filepath.Join(t.TempDir(), "approved.json")
	src, err := os.ReadFile(exampleBookPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(approved, []byte(strings.Replace(string(src), `"status": "draft"`, `"status": "approved"`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	env := billingEnv(t)
	env["CARLOS_BILLING"] = "live"
	env["CARLOS_STRIPE_SECRET_KEY"] = "rk_live_51SecretValue"
	env["CARLOS_PRICE_BOOK"] = approved
	cfg, err := billingConfig(getenvFrom(env), billingCatalog(t))
	if err != nil || !cfg.LiveMode || !cfg.Book.Approved() {
		t.Fatalf("live + approved: %+v, %v", cfg, err)
	}
}

func TestBillingConfigPortalAndCoupon(t *testing.T) {
	cases := []struct {
		name, variable string
		edit           func(env map[string]string)
	}{
		{"no portal configuration", "CARLOS_STRIPE_PORTAL_CONFIGURATION", func(e map[string]string) { delete(e, "CARLOS_STRIPE_PORTAL_CONFIGURATION") }},
		{"portal not bpc_", "CARLOS_STRIPE_PORTAL_CONFIGURATION", func(e map[string]string) { e["CARLOS_STRIPE_PORTAL_CONFIGURATION"] = "acct_1Example" }},
		{"bare portal prefix", "CARLOS_STRIPE_PORTAL_CONFIGURATION", func(e map[string]string) { e["CARLOS_STRIPE_PORTAL_CONFIGURATION"] = "bpc_" }},
		{"portal with a slash", "CARLOS_STRIPE_PORTAL_CONFIGURATION", func(e map[string]string) { e["CARLOS_STRIPE_PORTAL_CONFIGURATION"] = "bpc_1/../x" }},
		{"coupon with a slash", "CARLOS_STRIPE_HOUSE_COUPON", func(e map[string]string) { e["CARLOS_STRIPE_HOUSE_COUPON"] = "house/100" }},
		{"coupon with a space", "CARLOS_STRIPE_HOUSE_COUPON", func(e map[string]string) { e["CARLOS_STRIPE_HOUSE_COUPON"] = "house 100" }},
		// The variables are checked in order: an earlier fault is named first.
		{"bad prices and portal", "CARLOS_BILLING_PRICES", func(e map[string]string) {
			e["CARLOS_BILLING_PRICES"] = "x"
			delete(e, "CARLOS_STRIPE_PORTAL_CONFIGURATION")
		}},
		{"bad portal and coupon", "CARLOS_STRIPE_PORTAL_CONFIGURATION", func(e map[string]string) {
			delete(e, "CARLOS_STRIPE_PORTAL_CONFIGURATION")
			e["CARLOS_STRIPE_HOUSE_COUPON"] = "house/100"
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := billingEnv(t)
			tc.edit(env)
			cfg, err := billingConfig(getenvFrom(env), billingCatalog(t))
			if err == nil || cfg != nil {
				t.Fatalf("accepted: %v", cfg)
			}
			if want := "console: invalid billing configuration: " + tc.variable; err.Error() != want {
				t.Errorf("error %q, want %q", err, want)
			}
		})
	}
	// No house coupon: optional, empty.
	cfg, err := billingConfig(getenvFrom(billingEnv(t)), billingCatalog(t))
	if err != nil || cfg.HouseCoupon != "" {
		t.Fatalf("no coupon: %+v, %v", cfg, err)
	}
	env := billingEnv(t)
	env["CARLOS_STRIPE_HOUSE_COUPON"] = " house-forever_1 "
	cfg, err = billingConfig(getenvFrom(env), billingCatalog(t))
	if err != nil || cfg.HouseCoupon != "house-forever_1" {
		t.Fatalf("coupon: %+v, %v", cfg, err)
	}
}

func TestBillingConfigBoxPrices(t *testing.T) {
	const good = `{"sell":true,"sizes":{"small":{"usd":{"price":"price_bu","amount":1},"eur":{"price":"price_be","amount":1},"gbp":{"price":"price_bg","amount":1}}}}`
	for name, tc := range map[string]struct {
		raw           string
		boxes, broken bool
	}{
		"unset":     {"", false, false},
		"good":      {good, true, false},
		"malformed": {`{"sell":`, false, true},
		"null":      {`null`, false, true},
	} {
		env := billingEnv(t)
		env["CARLOS_BILLING_BOX_PRICES"] = tc.raw
		cfg, err := billingConfig(getenvFrom(env), billingCatalog(t))
		if err != nil {
			t.Fatalf("%s: yearly billing stopped: %v", name, err)
		}
		if (cfg.Boxes != nil) != tc.boxes || cfg.BoxesBroken != tc.broken {
			t.Errorf("%s: boxes %v, broken %v", name, cfg.Boxes, cfg.BoxesBroken)
		}
	}
	// A box price that is also a yearly one could make either subscription
	// look like the other.
	env := billingEnv(t)
	var yearly map[string]string
	if err := json.Unmarshal([]byte(env["CARLOS_BILLING_PRICES"]), &yearly); err != nil {
		t.Fatal(err)
	}
	for _, id := range yearly {
		env["CARLOS_BILLING_BOX_PRICES"] = strings.Replace(good, "price_bu", id, 1)
		break
	}
	if cfg, err := billingConfig(getenvFrom(env), billingCatalog(t)); err != nil || cfg.Boxes != nil || !cfg.BoxesBroken {
		t.Errorf("a yearly price as a box price: %+v, %v", cfg, err)
	}
}
