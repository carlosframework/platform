package billingstripe

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

func TestPeriodPaid(t *testing.T) {
	for _, tc := range []struct {
		status, reason string
		invoices       []string
		want           bool
	}{
		{"active", "subscription_create", []string{"paid"}, true},
		{"active", "subscription_create", []string{"open", "draft", "void", ""}, false},
		{"active", "subscription_cycle", []string{"paid", "draft"}, true},
		{"active", "subscription_cycle", []string{"open", "void", "uncollectible", ""}, false},
		{"active", "subscription_update", []string{"paid", "open", "draft", "void"}, true},
		{"active", "", []string{"paid", ""}, false},
		{"active", "manual", []string{"paid"}, false},
		{"past_due", "subscription_update", []string{"paid"}, false},
		{"trialing", "subscription_create", []string{"paid"}, false},
		{"unpaid", "subscription_cycle", []string{"draft"}, false},
		{"incomplete", "subscription_create", []string{"paid"}, false},
		{"canceled", "subscription_cycle", []string{"paid"}, false},
	} {
		for _, inv := range tc.invoices {
			raw := fmt.Sprintf(`{"id":"sub_1","livemode":false,"status":%q,"customer":"cus_1","current_period_start":1800000000,"current_period_end":1802678400,
 "metadata":{"role":"boxes"},"items":{"data":[]},"latest_invoice":{"id":"in_1","status":%q,"billing_reason":%q}}`, tc.status, inv, tc.reason)
			var s Subscription
			if err := json.Unmarshal([]byte(raw), &s); err != nil {
				t.Fatal(err)
			}
			got := subscriptionOf(&s, time.Time{})
			if got.PeriodPaid != tc.want {
				t.Errorf("%s, %s, %q: paid = %v, want %v", tc.status, tc.reason, inv, got.PeriodPaid, tc.want)
			}
			if got.Role != "boxes" || got.PeriodStart.Unix() != 1800000000 {
				t.Fatalf("subscription = %+v", got)
			}
		}
	}
	// An invoice the read did not expand proves nothing.
	var s Subscription
	if err := json.Unmarshal([]byte(`{"id":"sub_1","livemode":false,"status":"active","latest_invoice":"in_1"}`), &s); err != nil {
		t.Fatal(err)
	}
	if subscriptionOf(&s, time.Time{}).PeriodPaid {
		t.Error("paid without an invoice")
	}
}

func TestCheckBoxPrices(t *testing.T) {
	fixture := func() (*billing.BoxPrices, *fakeStripe) {
		_, _, fs := checkFixture(t)
		var parts []string
		for i, c := range []string{"usd", "eur", "gbp"} {
			id, amount := "price_box"+c, 1000+i
			parts = append(parts, fmt.Sprintf(`%q:{"price":%q,"amount":%d,"earlier":["price_old%s"]}`, c, id, amount, c))
			fs.prices[id] = map[string]any{
				"id": id, "object": "price", "active": true, "livemode": false, "currency": c,
				"unit_amount": amount, "product": "prod_box", "tax_behavior": "exclusive", "billing_scheme": "per_unit",
				"metadata":  map[string]string{"price_key": "boxes/small/" + c},
				"recurring": map[string]any{"interval": "month", "interval_count": 1, "usage_type": "licensed"},
			}
		}
		fs.products["prod_box"] = map[string]any{"id": "prod_box", "active": true, "livemode": false}
		p, err := billing.ParseBoxPrices(`{"sell":true,"sizes":{"small":{` + strings.Join(parts, ",") + `}}}`)
		if err != nil {
			t.Fatal(err)
		}
		return p, fs
	}
	check := func(edit func(*fakeStripe)) error {
		p, fs := fixture()
		if edit != nil {
			edit(fs)
		}
		srv := httptest.NewServer(fs)
		defer srv.Close()
		return testProvider(t, srv.URL, false).CheckBoxPrices(context.Background(), p)
	}
	// The earlier prices don't exist at the provider at all, and pass.
	if err := check(nil); err != nil {
		t.Fatalf("all good: %v", err)
	}
	for name, edit := range map[string]func(*fakeStripe){
		"yearly":           func(f *fakeStripe) { f.prices["price_boxeur"]["recurring"].(map[string]any)["interval"] = "year" },
		"another amount":   func(f *fakeStripe) { f.prices["price_boxeur"]["unit_amount"] = 1 },
		"another currency": func(f *fakeStripe) { f.prices["price_boxeur"]["currency"] = "usd" },
		"inactive":         func(f *fakeStripe) { f.prices["price_boxeur"]["active"] = false },
		"the other mode":   func(f *fakeStripe) { f.prices["price_boxeur"]["livemode"] = true },
		"another key":      func(f *fakeStripe) { f.prices["price_boxeur"]["metadata"] = map[string]string{"price_key": "x"} },
		"missing":          func(f *fakeStripe) { delete(f.prices, "price_boxeur") },
		"archived product": func(f *fakeStripe) { f.products["prod_box"]["active"] = false },
	} {
		err := check(edit)
		if err == nil {
			t.Errorf("%s: accepted", name)
		} else if !strings.Contains(err.Error(), "boxes/small/eur") || strings.Contains(err.Error(), "price_boxeur") {
			t.Errorf("%s: error %q should name the key and no id", name, err)
		}
	}
}

// Only a box checkout says what it is for, and it takes no promotion code.
func TestPrepareCheckoutRole(t *testing.T) {
	p := testProvider(t, "http://127.0.0.1:1", false)
	req := billing.CheckoutRequest{Customer: "cus_1", AccountSqid: "acc", IntentID: "ci_1", Book: "b1", Currency: "eur",
		Items: []billing.CheckoutItem{{PriceID: "price_1", Quantity: 1}}, SuccessURL: "https://c.example/done", CancelURL: "https://c.example",
		ExpiresAt: time.Unix(1_800_000_000, 0), IdempotencyKey: "checkout:ci_1"}
	form := func(role, coupon string) url.Values {
		r := req
		r.Role, r.Coupon = role, coupon
		out, err := p.PrepareCheckout(r)
		if err != nil {
			t.Fatal(err)
		}
		v, err := url.ParseQuery(string(out.Body))
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	plan := form("", "")
	if plan.Has("metadata[role]") || plan.Has("subscription_data[metadata][role]") || plan.Get("allow_promotion_codes") != "true" {
		t.Errorf("plan checkout = %v", plan)
	}
	boxes := form("boxes", "")
	if boxes.Get("metadata[role]") != "boxes" || boxes.Get("subscription_data[metadata][role]") != "boxes" || boxes.Has("allow_promotion_codes") {
		t.Errorf("box checkout = %v", boxes)
	}
	if house := form("boxes", "house_forever"); house.Get("discounts[0][coupon]") != "house_forever" {
		t.Errorf("house box checkout = %v", house)
	}
	info, err := sessionInfo(&Session{ID: "cs_1", Status: "open", Metadata: map[string]string{"role": "boxes"}})
	if err != nil || info.Role != "boxes" {
		t.Errorf("session = %+v, %v", info, err)
	}
}
