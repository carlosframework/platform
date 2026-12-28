package billingstripe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/plans"
)

func TestStateOf(t *testing.T) {
	for status, want := range map[string]billing.State{
		"active": billing.StatePaid, "trialing": billing.StatePaid, "past_due": billing.StatePaid,
		"incomplete": billing.StatePending,
		"canceled":   billing.StateEnded, "incomplete_expired": billing.StateEnded, "unpaid": billing.StateEnded,
		"paused": billing.StateEnded, "weird": billing.StateEnded, "": billing.StateEnded,
	} {
		if got := stateOf(status); got != want {
			t.Errorf("stateOf(%q) = %q, want %q", status, got, want)
		}
	}
}

// Settlement is not entitlement: unpaid has ended paid limits but Stripe
// can still collect on it (Call 2).
func TestLiveOf(t *testing.T) {
	for status, want := range map[string]bool{
		"active": true, "trialing": true, "past_due": true, "incomplete": true, "unpaid": true,
		"canceled": false, "incomplete_expired": false, "paused": false, "weird": false,
	} {
		if got := liveOf(status); got != want {
			t.Errorf("liveOf(%q) = %v, want %v", status, got, want)
		}
	}
}

// Billable is running and charging: a trial, an incomplete first payment
// and every ended status are not. RenewalFailing is past due alone.
func TestBillableAndRenewalFailing(t *testing.T) {
	for status, want := range map[string][2]bool{
		"active": {true, false}, "past_due": {true, true},
		"trialing": {false, false}, "incomplete": {false, false}, "unpaid": {false, false},
		"canceled": {false, false}, "incomplete_expired": {false, false}, "paused": {false, false}, "weird": {false, false},
	} {
		sub := subscriptionOf(&Subscription{ID: "sub_1", Status: status, Currency: "usd"}, time.Time{})
		if got := [2]bool{sub.Billable, sub.RenewalFailing}; got != want {
			t.Errorf("%q: Billable, RenewalFailing = %v, want %v", status, got, want)
		}
		if billableOf(status) != want[0] {
			t.Errorf("billableOf(%q) = %v, want %v", status, !want[0], want[0])
		}
	}
}

func testProvider(t *testing.T, base string, live bool, secrets ...string) *Provider {
	t.Helper()
	key := "rk_test_abc"
	if live {
		key = "rk_live_abc"
	}
	if len(secrets) == 0 {
		secrets = []string{"whsec_primary"}
	}
	p, err := NewProvider(ProviderConfig{SecretKey: key, Account: "acct_1", WebhookSecrets: secrets, LiveMode: live, BaseURL: base, PortalConfiguration: "bpc_1"})
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}
	return p
}

func TestNewProviderRefuses(t *testing.T) {
	good := ProviderConfig{SecretKey: "rk_test_abc", Account: "acct_1", WebhookSecrets: []string{"whsec_a"}, PortalConfiguration: "bpc_1"}
	for name, edit := range map[string]func(*ProviderConfig){
		"full secret key":  func(c *ProviderConfig) { c.SecretKey = "sk_test_abc" },
		"live key in test": func(c *ProviderConfig) { c.SecretKey = "rk_live_abc" },
		"test key in live": func(c *ProviderConfig) { c.LiveMode = true },
		"no account":       func(c *ProviderConfig) { c.Account = "" },
		"bad account":      func(c *ProviderConfig) { c.Account = "cus_1" },
		"no secrets":       func(c *ProviderConfig) { c.WebhookSecrets = nil },
		"empty secret":     func(c *ProviderConfig) { c.WebhookSecrets = []string{""} },
		"four secrets":     func(c *ProviderConfig) { c.WebhookSecrets = []string{"whsec_a", "whsec_b", "whsec_c", "whsec_d"} },
		"no portal":        func(c *ProviderConfig) { c.PortalConfiguration = "" },
		"portal not bpc_":  func(c *ProviderConfig) { c.PortalConfiguration = "acct_1" },
		"portal bad chars": func(c *ProviderConfig) { c.PortalConfiguration = "bpc_../x" },
		"bad coupon":       func(c *ProviderConfig) { c.HouseCoupon = "house/100" },
		"bad price id":     func(c *ProviderConfig) { c.PriceIDs = []string{"price_a", "../x"} },
	} {
		c := good
		edit(&c)
		if _, err := NewProvider(c); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := NewProvider(good); err != nil {
		t.Errorf("good config: %v", err)
	}
}

func TestProviderStringRedactsKey(t *testing.T) {
	p := testProvider(t, "http://127.0.0.1:1", false)
	for _, s := range []string{fmt.Sprint(p), fmt.Sprintf("%+v", p), fmt.Sprintf("%#v", p)} {
		if strings.Contains(s, "rk_test_abc") || strings.Contains(s, "whsec_primary") {
			t.Errorf("formatted provider leaks a secret: %s", s)
		}
	}
}

func signedEvent(t *testing.T, secret string, now time.Time, typ string, live bool, object string) ([]byte, http.Header) {
	t.Helper()
	payload := []byte(fmt.Sprintf(`{"id":"evt_1","type":%q,"created":%d,"livemode":%v,"data":{"object":%s}}`, typ, now.Unix(), live, object))
	h := http.Header{}
	h.Set("Stripe-Signature", header(now.Unix(), sign(secret, now.Unix(), payload)))
	return payload, h
}

func TestParseEventKinds(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	p := testProvider(t, "http://127.0.0.1:1", false, "whsec_primary", "whsec_previous")
	cases := []struct {
		typ, object string
		kind        billing.EventKind
		want        string
	}{
		{"customer.subscription.created", `{"id":"sub_1","object":"subscription"}`, billing.EventSubscription, "sub_1"},
		{"customer.subscription.updated", `{"id":"sub_2"}`, billing.EventSubscription, "sub_2"},
		{"customer.subscription.deleted", `{"id":"sub_3"}`, billing.EventSubscription, "sub_3"},
		{"invoice.paid", `{"id":"in_1","subscription":"sub_4"}`, billing.EventSubscription, "sub_4"},
		{"invoice.payment_failed", `{"id":"in_2","subscription":"sub_5"}`, billing.EventSubscription, "sub_5"},
		{"invoice.paid", `{"id":"in_3","subscription":{"id":"sub_6","object":"subscription"}}`, billing.EventSubscription, "sub_6"},
		{"invoice.paid", `{"id":"in_4","subscription":null}`, billing.EventIgnored, ""},
		{"invoice.payment_failed", `{"id":"in_5"}`, billing.EventIgnored, ""},
		{"checkout.session.completed", `{"id":"cs_1"}`, billing.EventCheckout, "cs_1"},
		{"charge.succeeded", `{"id":"ch_1","object":"charge"}`, billing.EventPayment, "ch_1"},
		{"charge.captured", `{"id":"ch_2","object":"charge","invoice":"in_1"}`, billing.EventPayment, "ch_2"},
		{"charge.refunded", `{"id":"py_3","object":"charge"}`, billing.EventPayment, "py_3"},
		{"charge.failed", `{"id":"ch_4"}`, billing.EventIgnored, ""},
	}
	for _, tc := range cases {
		raw, h := signedEvent(t, "whsec_primary", now, tc.typ, false, tc.object)
		ev, err := p.ParseEvent(raw, h, now)
		if err != nil {
			t.Errorf("%s %s: %v", tc.typ, tc.object, err)
			continue
		}
		if ev.Kind != tc.kind || ev.Object != tc.want || ev.ID != "evt_1" || ev.LiveMode {
			t.Errorf("%s %s: got %+v, want kind %s object %q", tc.typ, tc.object, ev, tc.kind, tc.want)
		}
	}

	// Signed with the previous secret: accepted during rotation.
	raw, h := signedEvent(t, "whsec_previous", now, "customer.subscription.updated", true, `{"id":"sub_7"}`)
	if ev, err := p.ParseEvent(raw, h, now); err != nil || ev.Object != "sub_7" || !ev.LiveMode {
		t.Errorf("previous secret: %+v, %v", ev, err)
	}

	// Refusals are all ErrBadEvent.
	bad := map[string]func() ([]byte, http.Header){
		"wrong secret": func() ([]byte, http.Header) {
			return signedEvent(t, "whsec_other", now, "customer.subscription.updated", false, `{"id":"sub_1"}`)
		},
		"no header": func() ([]byte, http.Header) {
			raw, _ := signedEvent(t, "whsec_primary", now, "customer.subscription.updated", false, `{"id":"sub_1"}`)
			return raw, http.Header{}
		},
		"stale": func() ([]byte, http.Header) {
			return signedEvent(t, "whsec_primary", now.Add(-time.Hour), "customer.subscription.updated", false, `{"id":"sub_1"}`)
		},
		"subscription id with a slash": func() ([]byte, http.Header) {
			return signedEvent(t, "whsec_primary", now, "customer.subscription.updated", false, `{"id":"../sub_1"}`)
		},
		"subscription with no id": func() ([]byte, http.Header) {
			return signedEvent(t, "whsec_primary", now, "customer.subscription.updated", false, `{"object":"subscription"}`)
		},
		"charge with a bad id": func() ([]byte, http.Header) {
			return signedEvent(t, "whsec_primary", now, "charge.refunded", false, `{"id":"ch/1"}`)
		},
		"charge with no id": func() ([]byte, http.Header) {
			return signedEvent(t, "whsec_primary", now, "charge.succeeded", false, `{"object":"charge"}`)
		},
		"checkout with a bad id": func() ([]byte, http.Header) {
			return signedEvent(t, "whsec_primary", now, "checkout.session.completed", false, `{"id":"cs 1"}`)
		},
	}
	for name, mk := range bad {
		raw, h := mk()
		if _, err := p.ParseEvent(raw, h, now); !errors.Is(err, billing.ErrBadEvent) {
			t.Errorf("%s: err = %v, want ErrBadEvent", name, err)
		}
	}
	// A previously separate adversarial case: a timestamp centuries ahead.
	raw, h = signedEvent(t, "whsec_primary", now.AddDate(400, 0, 0), "invoice.paid", false, `{"id":"in_1","subscription":"sub_1"}`)
	if _, err := p.ParseEvent(raw, h, now); !errors.Is(err, billing.ErrBadEvent) {
		t.Errorf("future timestamp: err = %v", err)
	}
}

func TestSubscriptionMapsFields(t *testing.T) {
	end := time.Date(2027, 10, 25, 12, 0, 0, 0, time.UTC)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/subscriptions/sub_1":
			fmt.Fprintf(w, `{"id":"sub_1","customer":"cus_1","status":"past_due","livemode":false,"currency":"usd",
 "current_period_start":%d,"current_period_end":%d,"cancel_at_period_end":true,"metadata":{"account_sqid":"bab","role":"boxes"},
 "items":{"has_more":false,"data":[
  {"id":"si_1","quantity":1,"price":{"id":"price_p","currency":"usd"}},
  {"id":"si_2","quantity":3,"price":{"id":"price_a","currency":"usd"}}]}}`, end.AddDate(0, -1, 0).Unix(), end.Unix())
		case "/v1/subscriptions/sub_more":
			fmt.Fprint(w, `{"id":"sub_more","customer":"cus_1","status":"active","livemode":false,"currency":"usd","items":{"has_more":true,"data":[]}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"error":{"type":"invalid_request_error","code":"resource_missing"}}`)
		}
	}))
	defer srv.Close()
	p := testProvider(t, srv.URL, false)

	sub, err := p.Subscription(context.Background(), "sub_1")
	if err != nil {
		t.Fatal(err)
	}
	want := billing.Subscription{
		ID: "sub_1", Customer: "cus_1", Account: "bab", Role: "boxes", ProviderStatus: "past_due", State: billing.StatePaid, Live: true,
		Currency: "usd", LiveMode: false, PeriodStart: end.AddDate(0, -1, 0), PeriodEnd: end, CancelAtPeriodEnd: true, ItemsComplete: true,
		Items:          []billing.Item{{ItemID: "si_1", PriceID: "price_p", Quantity: 1, Currency: "usd"}, {ItemID: "si_2", PriceID: "price_a", Quantity: 3, Currency: "usd"}},
		Collecting:     true, // past due: still collecting
		Billable:       true, // past due: still running and charging
		RenewalFailing: true, // past due: the renewal is failing
		FreshRead:      true, // a read; the prices carry no unit_amount, so Annual is unknown
	}
	if sub.ProviderTime.IsZero() {
		t.Error("ProviderTime not set from the response's Date")
	}
	sub.ProviderTime = time.Time{}
	got, _ := json.Marshal(sub)
	exp, _ := json.Marshal(want)
	if string(got) != string(exp) {
		t.Errorf("Subscription =\n %s\nwant\n %s", got, exp)
	}
	more, err := p.Subscription(context.Background(), "sub_more")
	if err != nil || more.ItemsComplete {
		t.Errorf("has_more: ItemsComplete = %v, %v", more != nil && more.ItemsComplete, err)
	}
	if _, err := p.Subscription(context.Background(), "sub_gone"); !errors.Is(err, billing.ErrNotFound) {
		t.Errorf("404: err = %v, want ErrNotFound", err)
	}
	if _, err := p.Subscription(context.Background(), "../x"); err == nil || errors.Is(err, billing.ErrNotFound) {
		t.Errorf("bad id: err = %v", err)
	}
}

func TestCheckoutSubscription(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/checkout/sessions/cs_1":
			fmt.Fprint(w, `{"id":"cs_1","livemode":false,"subscription":{"id":"sub_9","customer":"cus_1","status":"active","livemode":false}}`)
		case "/v1/checkout/sessions/cs_none":
			fmt.Fprint(w, `{"id":"cs_none","livemode":false,"subscription":null}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"error":{"type":"invalid_request_error"}}`)
		}
	}))
	defer srv.Close()
	p := testProvider(t, srv.URL, false)
	if id, err := p.CheckoutSubscription(context.Background(), "cs_1"); err != nil || id != "sub_9" {
		t.Errorf("cs_1 = %q, %v", id, err)
	}
	if id, err := p.CheckoutSubscription(context.Background(), "cs_none"); err != nil || id != "" {
		t.Errorf("cs_none = %q, %v", id, err)
	}
	if _, err := p.CheckoutSubscription(context.Background(), "cs_gone"); !errors.Is(err, billing.ErrNotFound) {
		t.Errorf("404: %v", err)
	}
}

// fakeStripe answers the readiness check's reads from in-memory prices.
type fakeStripe struct {
	mu       sync.Mutex
	account  string
	prices   map[string]map[string]any // price id -> JSON object
	products map[string]map[string]any
	portal   map[string]any // the configured bpc_1
	coupons  map[string]map[string]any
	queries  map[string]string // path -> raw query of its last read
	reads    int
}

func (f *fakeStripe) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	if f.queries == nil {
		f.queries = map[string]string{}
	}
	f.queries[r.URL.Path] = r.URL.RawQuery
	var obj any
	switch {
	case r.URL.Path == "/v1/billing_portal/configurations/bpc_1":
		if f.portal != nil {
			obj = f.portal
		}
	case strings.HasPrefix(r.URL.Path, "/v1/coupons/"):
		if c, ok := f.coupons[strings.TrimPrefix(r.URL.Path, "/v1/coupons/")]; ok {
			obj = c
		}
	case r.URL.Path == "/v1/account":
		obj = map[string]any{"id": f.account}
	case strings.HasPrefix(r.URL.Path, "/v1/prices/"):
		if p, ok := f.prices[strings.TrimPrefix(r.URL.Path, "/v1/prices/")]; ok {
			obj = p
		}
	case strings.HasPrefix(r.URL.Path, "/v1/products/"):
		if p, ok := f.products[strings.TrimPrefix(r.URL.Path, "/v1/products/")]; ok {
			obj = p
		}
	}
	if obj == nil {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"error":{"type":"invalid_request_error","code":"resource_missing"}}`)
		return
	}
	_ = json.NewEncoder(w).Encode(obj)
}

var nonAlnum = regexp.MustCompile(`[^A-Za-z0-9]`)

func checkFixture(t *testing.T) (*plans.PriceBook, billing.PriceMap, *fakeStripe) {
	t.Helper()
	cat, err := plans.LoadCatalog("../plans/testdata/example-catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	book, err := plans.LoadPriceBook("../plans/testdata/example-pricebook.json", cat)
	if err != nil {
		t.Fatal(err)
	}
	raw := map[string]string{}
	fs := &fakeStripe{account: "acct_1", prices: map[string]map[string]any{}, products: map[string]map[string]any{},
		portal: lockedPortal(), coupons: map[string]map[string]any{"house_forever": houseCoupon()}}
	add := func(r billing.PriceRef, amount int64) {
		id := "price_" + nonAlnum.ReplaceAllString(r.Key(), "")
		prod := "prod_" + r.Kind + r.Name
		raw[r.Key()] = id
		fs.prices[id] = map[string]any{
			"id": id, "object": "price", "active": true, "livemode": false, "currency": r.Currency,
			"unit_amount": amount, "product": prod, "tax_behavior": "exclusive", "billing_scheme": "per_unit",
			"transform_quantity": nil, "metadata": map[string]string{"price_key": r.Key()},
			"recurring":        map[string]any{"interval": "year", "interval_count": 1, "usage_type": "licensed"},
			"currency_options": map[string]any{r.Currency: map[string]any{"unit_amount": amount, "tax_behavior": "exclusive"}},
		}
		fs.products[prod] = map[string]any{"id": prod, "active": true, "livemode": false}
	}
	for plan, byCur := range book.Plans {
		for cur, amount := range byCur {
			add(billing.PriceRef{Book: book.Version, Kind: billing.KindPlan, Name: plan, Currency: cur}, amount)
		}
	}
	for pack, byCur := range book.Packs {
		for cur, amount := range byCur {
			add(billing.PriceRef{Book: book.Version, Kind: billing.KindPack, Name: pack, Currency: cur}, amount)
		}
	}
	b, _ := json.Marshal(raw)
	pm, err := billing.ParsePriceMap(string(b), book)
	if err != nil {
		t.Fatal(err)
	}
	return book, pm, fs
}

func TestCheckRefusesMismatchedPrices(t *testing.T) {
	const key = "example-v1/pack/apps/usd"
	const id = "price_examplev1packappsusd"
	cases := map[string]func(f *fakeStripe){
		"inactive":        func(f *fakeStripe) { f.prices[id]["active"] = false },
		"wrong mode":      func(f *fakeStripe) { f.prices[id]["livemode"] = true },
		"wrong currency":  func(f *fakeStripe) { f.prices[id]["currency"] = "eur" },
		"amount off by 1": func(f *fakeStripe) { f.prices[id]["unit_amount"] = 1201 },
		"monthly":         func(f *fakeStripe) { f.prices[id]["recurring"].(map[string]any)["interval"] = "month" },
		"every two years": func(f *fakeStripe) { f.prices[id]["recurring"].(map[string]any)["interval_count"] = 2 },
		"metered":         func(f *fakeStripe) { f.prices[id]["recurring"].(map[string]any)["usage_type"] = "metered" },
		"not recurring":   func(f *fakeStripe) { delete(f.prices[id], "recurring") },
		"tiered":          func(f *fakeStripe) { f.prices[id]["billing_scheme"] = "tiered" },
		"tax inclusive":   func(f *fakeStripe) { f.prices[id]["tax_behavior"] = "inclusive" },
		"transform quantity": func(f *fakeStripe) {
			f.prices[id]["transform_quantity"] = map[string]any{"divide_by": 2, "round": "up"}
		},
		"a second currency": func(f *fakeStripe) {
			f.prices[id]["currency_options"].(map[string]any)["eur"] = map[string]any{"unit_amount": 500}
		},
		"own option disagrees": func(f *fakeStripe) {
			f.prices[id]["currency_options"].(map[string]any)["usd"] = map[string]any{"unit_amount": 700}
		},
		"price_key of another": func(f *fakeStripe) {
			f.prices[id]["metadata"] = map[string]string{"price_key": "example-v1/pack/email/usd"}
		},
		"no price_key":     func(f *fakeStripe) { f.prices[id]["metadata"] = map[string]string{} },
		"archived product": func(f *fakeStripe) { f.products["prod_packapps"]["active"] = false },
		"missing price":    func(f *fakeStripe) { delete(f.prices, id) },
		"wrong account":    func(f *fakeStripe) { f.account = "acct_2" },
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			book, pm, fs := checkFixture(t)
			edit(fs)
			srv := httptest.NewServer(fs)
			defer srv.Close()
			err := testProvider(t, srv.URL, false).Check(context.Background(), book, pm)
			if err == nil {
				t.Fatal("accepted")
			}
			want := key
			if name == "archived product" { // every apps price shares the product: the first in key order is named
				want = "example-v1/pack/apps/"
			}
			if name != "wrong account" && !strings.Contains(err.Error(), want) {
				t.Errorf("error %q does not name %s", err, want)
			}
			if strings.Contains(err.Error(), id) || strings.Contains(err.Error(), "1201") || strings.Contains(err.Error(), "prod_") {
				t.Errorf("error %q carries an id or amount", err)
			}
		})
	}
	book, pm, fs := checkFixture(t)
	srv := httptest.NewServer(fs)
	defer srv.Close()
	if err := testProvider(t, srv.URL, false).Check(context.Background(), book, pm); err != nil {
		t.Fatalf("all good: %v", err)
	}
	// Request budget: the account, each price, each distinct product, the
	// portal configuration.
	if fs.reads > 1+24+8+1 {
		t.Errorf("check made %d reads", fs.reads)
	}
}

// lockedPortal is a portal configuration the readiness check accepts:
// active, test mode, payment methods and invoices only, address edits.
func lockedPortal() map[string]any {
	return map[string]any{
		"id": "bpc_1", "object": "billing_portal.configuration", "active": true, "livemode": false,
		"features": map[string]any{
			"customer_update":       map[string]any{"enabled": true, "allowed_updates": []string{"address", "name", "tax_id"}},
			"subscription_update":   map[string]any{"enabled": false},
			"subscription_cancel":   map[string]any{"enabled": false},
			"payment_method_update": map[string]any{"enabled": true},
			"invoice_history":       map[string]any{"enabled": true},
		},
	}
}

// houseCoupon is a house coupon the readiness check accepts.
func houseCoupon() map[string]any {
	return map[string]any{"id": "house_forever", "object": "coupon", "valid": true, "livemode": false,
		"percent_off": 100, "amount_off": nil, "duration": "forever", "max_redemptions": nil, "redeem_by": nil}
}

func portalFeature(f *fakeStripe, name string) map[string]any {
	return f.portal["features"].(map[string]any)[name].(map[string]any)
}

func TestCheckRefusesUnlockedPortal(t *testing.T) {
	cases := map[string]func(f *fakeStripe){
		"inactive":                  func(f *fakeStripe) { f.portal["active"] = false },
		"other mode":                func(f *fakeStripe) { f.portal["livemode"] = true },
		"payment method update off": func(f *fakeStripe) { portalFeature(f, "payment_method_update")["enabled"] = false },
		"invoice history off":       func(f *fakeStripe) { portalFeature(f, "invoice_history")["enabled"] = false },
		"subscription update on":    func(f *fakeStripe) { portalFeature(f, "subscription_update")["enabled"] = true },
		"subscription cancel on":    func(f *fakeStripe) { portalFeature(f, "subscription_cancel")["enabled"] = true },
		"email allowed": func(f *fakeStripe) {
			portalFeature(f, "customer_update")["allowed_updates"] = []string{"address", "email"}
		},
		"shipping allowed":      func(f *fakeStripe) { portalFeature(f, "customer_update")["allowed_updates"] = []string{"shipping"} },
		"no such configuration": func(f *fakeStripe) { f.portal = nil },
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			book, pm, fs := checkFixture(t)
			edit(fs)
			srv := httptest.NewServer(fs)
			defer srv.Close()
			err := testProvider(t, srv.URL, false).Check(context.Background(), book, pm)
			if err == nil {
				t.Fatal("accepted")
			}
			if !strings.Contains(err.Error(), "portal") || strings.Contains(err.Error(), "bpc_1") {
				t.Errorf("error %q: should say portal, without the id", err)
			}
		})
	}
	// Customer update off altogether, or limited to address: accepted.
	for name, edit := range map[string]func(f *fakeStripe){
		"customer update off": func(f *fakeStripe) {
			portalFeature(f, "customer_update")["enabled"] = false
			portalFeature(f, "customer_update")["allowed_updates"] = []string{"email"}
		},
		"address only":  func(f *fakeStripe) { portalFeature(f, "customer_update")["allowed_updates"] = []string{"address"} },
		"as configured": func(*fakeStripe) {},
	} {
		book, pm, fs := checkFixture(t)
		edit(fs)
		srv := httptest.NewServer(fs)
		if err := testProvider(t, srv.URL, false).Check(context.Background(), book, pm); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		srv.Close()
	}
}

func TestCheckRefusesBadHouseCoupon(t *testing.T) {
	cases := map[string]func(c map[string]any){
		"invalid":         func(c map[string]any) { c["valid"] = false },
		"other mode":      func(c map[string]any) { c["livemode"] = true },
		"50%":             func(c map[string]any) { c["percent_off"] = 50 },
		"no percent":      func(c map[string]any) { delete(c, "percent_off") },
		"once":            func(c map[string]any) { c["duration"] = "once" },
		"repeating":       func(c map[string]any) { c["duration"] = "repeating" },
		"amount_off":      func(c map[string]any) { c["amount_off"] = 1000 },
		"restricted":      func(c map[string]any) { c["applies_to"] = map[string]any{"products": []string{"prod_planpersonal"}} },
		"max redemptions": func(c map[string]any) { c["max_redemptions"] = 100 },
		"redeem by":       func(c map[string]any) { c["redeem_by"] = 1893456000 },
		"missing":         nil,
	}
	houseProvider := func(t *testing.T, base string) *Provider {
		return prepProvider(t, base, func(c *ProviderConfig) { c.HouseCoupon = "house_forever" })
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			book, pm, fs := checkFixture(t)
			if edit == nil {
				delete(fs.coupons, "house_forever")
			} else {
				edit(fs.coupons["house_forever"])
			}
			srv := httptest.NewServer(fs)
			defer srv.Close()
			err := houseProvider(t, srv.URL).Check(context.Background(), book, pm)
			if err == nil {
				t.Fatal("accepted")
			}
			if !strings.Contains(err.Error(), "house coupon") || strings.Contains(err.Error(), "house_forever") {
				t.Errorf("error %q: should say house coupon, without the id", err)
			}
		})
	}
	book, pm, fs := checkFixture(t)
	srv := httptest.NewServer(fs)
	defer srv.Close()
	if err := houseProvider(t, srv.URL).Check(context.Background(), book, pm); err != nil {
		t.Fatalf("good coupon: %v", err)
	}
	// applies_to is only returned when expanded: unrestricted must be read,
	// not assumed.
	if q := fs.queries["/v1/coupons/house_forever"]; !strings.Contains(q, "expand%5B%5D=applies_to") {
		t.Errorf("coupon read query %q does not expand applies_to", q)
	}
	// No house coupon configured: none is read.
	_, _, fs2 := checkFixture(t)
	srv2 := httptest.NewServer(fs2)
	defer srv2.Close()
	if err := testProvider(t, srv2.URL, false).Check(context.Background(), book, pm); err != nil {
		t.Fatal(err)
	}
	if _, read := fs2.queries["/v1/coupons/house_forever"]; read {
		t.Error("a coupon was read with none configured")
	}
}
