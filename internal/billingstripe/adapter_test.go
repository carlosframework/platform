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

func testProvider(t *testing.T, base string, live bool, secrets ...string) *Provider {
	t.Helper()
	key := "rk_test_abc"
	if live {
		key = "rk_live_abc"
	}
	if len(secrets) == 0 {
		secrets = []string{"whsec_primary"}
	}
	p, err := NewProvider(ProviderConfig{SecretKey: key, Account: "acct_1", WebhookSecrets: secrets, LiveMode: live, BaseURL: base})
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}
	return p
}

func TestNewProviderRefuses(t *testing.T) {
	good := ProviderConfig{SecretKey: "rk_test_abc", Account: "acct_1", WebhookSecrets: []string{"whsec_a"}}
	for name, edit := range map[string]func(*ProviderConfig){
		"full secret key":  func(c *ProviderConfig) { c.SecretKey = "sk_test_abc" },
		"live key in test": func(c *ProviderConfig) { c.SecretKey = "rk_live_abc" },
		"test key in live": func(c *ProviderConfig) { c.LiveMode = true },
		"no account":       func(c *ProviderConfig) { c.Account = "" },
		"bad account":      func(c *ProviderConfig) { c.Account = "cus_1" },
		"no secrets":       func(c *ProviderConfig) { c.WebhookSecrets = nil },
		"empty secret":     func(c *ProviderConfig) { c.WebhookSecrets = []string{""} },
		"four secrets":     func(c *ProviderConfig) { c.WebhookSecrets = []string{"whsec_a", "whsec_b", "whsec_c", "whsec_d"} },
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
		{"charge.refunded", `{"id":"ch_1"}`, billing.EventIgnored, ""},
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
 "current_period_end":%d,"cancel_at_period_end":true,"metadata":{"account_sqid":"bab"},
 "items":{"has_more":false,"data":[
  {"id":"si_1","quantity":1,"price":{"id":"price_p","currency":"usd"}},
  {"id":"si_2","quantity":3,"price":{"id":"price_a","currency":"usd"}}]}}`, end.Unix())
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
		ID: "sub_1", Customer: "cus_1", Account: "bab", ProviderStatus: "past_due", State: billing.StatePaid, Live: true,
		Currency: "usd", LiveMode: false, PeriodEnd: end, CancelAtPeriodEnd: true, ItemsComplete: true,
		Items: []billing.Item{{PriceID: "price_p", Quantity: 1, Currency: "usd"}, {PriceID: "price_a", Quantity: 3, Currency: "usd"}},
	}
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
	reads    int
}

func (f *fakeStripe) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	var obj any
	switch {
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
	fs := &fakeStripe{account: "acct_1", prices: map[string]map[string]any{}, products: map[string]map[string]any{}}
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
	// Request budget: the account, each price, each distinct product.
	if fs.reads > 1+18+6 {
		t.Errorf("check made %d reads", fs.reads)
	}
}

func TestCreateCheckoutSendsItems(t *testing.T) {
	var form map[string][]string
	var idem string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		form = r.PostForm
		idem = r.Header.Get("Idempotency-Key")
		fmt.Fprint(w, `{"id":"cs_1","url":"https://checkout.stripe.com/c/pay/cs_1","status":"open","livemode":false,"currency":"usd"}`)
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	_, err := c.CreateCheckout(context.Background(), CreateCheckoutParams{
		Items:      []LineItem{{PriceID: "price_p", Quantity: 1}, {PriceID: "price_a", Quantity: 2}},
		SuccessURL: "https://example.com/s", CancelURL: "https://example.com/c", CustomerID: "cus_1", Currency: "usd",
		Metadata: CheckoutMetadata{AccountSqid: "bab", IntentID: "intent_1", PriceBook: "example-v1", Currency: "usd"},
	}, "idem-1")
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		"line_items[0][price]": "price_p", "line_items[0][quantity]": "1",
		"line_items[1][price]": "price_a", "line_items[1][quantity]": "2",
		"adaptive_pricing[enabled]": "false", "currency": "usd",
		"metadata[account_sqid]": "bab", "metadata[price_book]": "example-v1", "metadata[currency]": "usd", "metadata[checkout_intent]": "intent_1",
		"subscription_data[metadata][account_sqid]": "bab", "subscription_data[metadata][price_book]": "example-v1",
	} {
		if got := form[k]; len(got) != 1 || got[0] != v {
			t.Errorf("form[%q] = %v, want %q", k, got, v)
		}
	}
	for _, k := range []string{"metadata[terms_version]", "metadata[plan]", "metadata[band]", "line_items[2][price]"} {
		if _, ok := form[k]; ok {
			t.Errorf("form carries %q", k)
		}
	}
	if idem != "idem-1" {
		t.Errorf("Idempotency-Key = %q", idem)
	}
	for name, items := range map[string][]LineItem{
		"no items":     nil,
		"zero":         {{PriceID: "price_p", Quantity: 0}},
		"bad price id": {{PriceID: "price p", Quantity: 1}},
	} {
		_, err := c.CreateCheckout(context.Background(), CreateCheckoutParams{
			Items: items, SuccessURL: "https://example.com/s", CancelURL: "https://example.com/c", CustomerID: "cus_1", Currency: "usd",
			Metadata: CheckoutMetadata{AccountSqid: "bab", IntentID: "intent_1", PriceBook: "example-v1", Currency: "usd"},
		}, "idem-2")
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestCustomerSubscriptionsLists(t *testing.T) {
	var query string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/subscriptions" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		query = r.URL.RawQuery
		fmt.Fprint(w, `{"has_more":false,"data":[{"id":"sub_2","livemode":false},{"id":"sub_1","livemode":false}]}`)
	}))
	defer srv.Close()
	p := testProvider(t, srv.URL, false)
	ids, err := p.CustomerSubscriptions(context.Background(), "cus_1")
	if err != nil || len(ids) != 2 || ids[0] != "sub_2" || ids[1] != "sub_1" {
		t.Fatalf("ids = %v, %v", ids, err)
	}
	for _, want := range []string{"customer=cus_1", "status=all", "limit=10"} {
		if !strings.Contains(query, want) {
			t.Errorf("query %q lacks %s", query, want)
		}
	}
	if _, err := p.CustomerSubscriptions(context.Background(), "../x"); err == nil {
		t.Error("bad customer id accepted")
	}
}
