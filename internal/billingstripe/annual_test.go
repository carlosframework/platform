package billingstripe

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestAnnualOf(t *testing.T) {
	periodEnd := time.Date(2027, 10, 25, 0, 0, 0, 0, time.UTC)
	i64 := func(v int64) *int64 { return &v }
	f64 := func(v float64) *float64 { return &v }
	personal := SubscriptionItem{ID: "si_1", PriceID: "price_p", Quantity: 1, PriceCurrency: "usd", UnitAmount: i64(2800), Interval: "year"}
	pack := SubscriptionItem{ID: "si_2", PriceID: "price_a", Quantity: 2, PriceCurrency: "usd", UnitAmount: i64(1200), Interval: "year"}
	sub := func(items []SubscriptionItem, discounts ...Discount) *Subscription {
		return &Subscription{ID: "sub_1", Currency: "usd", CurrentPeriodEnd: periodEnd, Items: items, Discounts: discounts}
	}
	pct := func(p float64, duration string, end time.Time) Discount {
		return Discount{Coupon: Coupon{ID: "c", PercentOff: f64(p), Duration: duration}, End: end}
	}
	off := func(amount int64, currency string) Discount {
		return Discount{Coupon: Coupon{ID: "c", AmountOff: i64(amount), Currency: currency, Duration: "forever"}}
	}
	cases := []struct {
		name  string
		sub   *Subscription
		want  int64
		known bool
	}{
		{"one item", sub([]SubscriptionItem{personal}), 2800, true},
		{"with a pack", sub([]SubscriptionItem{personal, pack}), 5200, true},
		{"100% forever", sub([]SubscriptionItem{personal}, pct(100, "forever", time.Time{})), 0, true},
		{"50% forever", sub([]SubscriptionItem{personal}, pct(50, "forever", time.Time{})), 1400, true},
		{"amount off", sub([]SubscriptionItem{personal}, off(500, "usd")), 2300, true},
		{"amount off over the total", sub([]SubscriptionItem{personal}, off(5000, "usd")), 0, true},
		{"once still attached", sub([]SubscriptionItem{personal}, pct(50, "once", time.Time{})), 0, false},
		{"amount off then percent", sub([]SubscriptionItem{personal}, off(500, "usd"), pct(50, "forever", time.Time{})), 1150, true},
		{"percent then amount off", sub([]SubscriptionItem{personal}, pct(50, "forever", time.Time{}), off(500, "usd")), 900, true},
		{"floored before a later discount", sub([]SubscriptionItem{personal}, off(5000, "usd"), pct(50, "forever", time.Time{})), 0, true},
		{"repeating past the renewal", sub([]SubscriptionItem{personal}, pct(50, "repeating", periodEnd.AddDate(0, 1, 0))), 1400, true},
		{"repeating ends before the renewal", sub([]SubscriptionItem{personal}, pct(50, "repeating", periodEnd.AddDate(0, -1, 0))), 2800, true},
		{"amount off in another currency", sub([]SubscriptionItem{personal}, off(500, "eur")), 0, false},
		{"product-limited coupon", sub([]SubscriptionItem{personal},
			Discount{Coupon: Coupon{ID: "c", PercentOff: f64(50), Duration: "forever", AppliesToProducts: []string{"prod_x"}}}), 0, false},
		{"no unit amount", sub([]SubscriptionItem{{ID: "si_1", PriceID: "price_p", Quantity: 1, Interval: "year"}}), 0, false},
		{"item discount", sub([]SubscriptionItem{{ID: "si_1", PriceID: "price_p", Quantity: 1, UnitAmount: i64(2800), HasDiscounts: true, Interval: "year"}}), 0, false},
		{"monthly price", sub([]SubscriptionItem{personal, {ID: "si_3", PriceID: "price_m", Quantity: 1, PriceCurrency: "usd", UnitAmount: i64(300), Interval: "month"}}), 0, false},
		{"price with no interval", sub([]SubscriptionItem{{ID: "si_1", PriceID: "price_p", Quantity: 1, PriceCurrency: "usd", UnitAmount: i64(2800)}}), 0, false},
	}
	for _, tc := range cases {
		got, known := annualOf(tc.sub)
		if got != tc.want || known != tc.known {
			t.Errorf("%s: annualOf = %d, %v; want %d, %v", tc.name, got, known, tc.want, tc.known)
		}
	}
	more := sub([]SubscriptionItem{personal})
	more.ItemsHasMore = true
	if got, known := annualOf(more); got != 0 || known {
		t.Errorf("items has more: annualOf = %d, %v; want 0, false", got, known)
	}
}

func TestSubscriptionDecodesDiscounts(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query()["expand[]"]; !reflect.DeepEqual(got, []string{"latest_invoice", "discounts"}) {
			t.Errorf("expand = %q", got)
		}
		fmt.Fprint(w, `{"id":"sub_1","customer":"cus_1","status":"active","livemode":false,"currency":"usd",
 "current_period_end":1824422400,
 "discounts":[{"id":"di_1","coupon":{"id":"half","valid":true,"livemode":false,"percent_off":50,"duration":"repeating"},"end":1830000000},
  {"id":"di_2","coupon":{"id":"five","valid":true,"livemode":false,"amount_off":500,"currency":"usd","duration":"forever"},"end":null}],
 "items":{"has_more":false,"data":[{"id":"si_1","quantity":1,"price":{"id":"price_p","currency":"usd","unit_amount":2800,"recurring":{"interval":"year"}}},
  {"id":"si_2","quantity":2,"discounts":["di_3"],"price":{"id":"price_a","currency":"usd","unit_amount":null}}]}}`)
	}))
	defer srv.Close()
	c, err := NewClient("rk_test_abc", WithBaseURL(srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.GetSubscription(context.Background(), "sub_1")
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Discounts) != 2 {
		t.Fatalf("discounts = %+v", s.Discounts)
	}
	d0, d1 := s.Discounts[0], s.Discounts[1]
	if d0.Coupon.ID != "half" || d0.Coupon.PercentOff == nil || *d0.Coupon.PercentOff != 50 || d0.Coupon.Duration != "repeating" ||
		!d0.End.Equal(time.Unix(1830000000, 0).UTC()) {
		t.Errorf("discount 0 = %+v", d0)
	}
	if d1.Coupon.ID != "five" || d1.Coupon.AmountOff == nil || *d1.Coupon.AmountOff != 500 || d1.Coupon.Currency != "usd" || !d1.End.IsZero() {
		t.Errorf("discount 1 = %+v", d1)
	}
	if len(s.Items) != 2 {
		t.Fatalf("items = %+v", s.Items)
	}
	if it := s.Items[0]; it.UnitAmount == nil || *it.UnitAmount != 2800 || it.HasDiscounts || it.Interval != "year" {
		t.Errorf("item 0 = %+v", it)
	}
	if it := s.Items[1]; it.UnitAmount != nil || !it.HasDiscounts || it.Interval != "" {
		t.Errorf("item 1 = %+v", it)
	}
}

func TestSubscriptionAnnualReadsCoupons(t *testing.T) {
	const subBody = `{"id":"sub_1","customer":"cus_1","status":"active","livemode":false,"currency":"usd",
 "current_period_end":1824422400,"metadata":{"account_sqid":"bab"},
 "discounts":[{"id":"di_1","coupon":{"id":"half","valid":true,"livemode":false,"percent_off":50,"duration":"forever"},"end":null}],
 "items":{"has_more":false,"data":[{"id":"si_1","quantity":1,"price":{"id":"price_p","currency":"usd","unit_amount":2800,"recurring":{"interval":"year"}}}]}}`
	run := func(name string, coupon func(w http.ResponseWriter)) (*Provider, func()) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/v1/subscriptions/sub_1":
				fmt.Fprint(w, subBody)
			case r.URL.Path == "/v1/coupons/half":
				if got := r.URL.Query()["expand[]"]; !reflect.DeepEqual(got, []string{"applies_to"}) {
					t.Errorf("%s: coupon expand = %q", name, got)
				}
				coupon(w)
			default:
				t.Errorf("%s: unexpected %s %s", name, r.Method, r.URL.Path)
				http.NotFound(w, r)
			}
		}))
		return prepProvider(t, srv.URL, nil), srv.Close
	}
	// The coupon failure is logged: capture the log so it is asserted, not
	// printed.
	var logged bytes.Buffer
	prevOut, prevFlags := log.Writer(), log.Flags()
	log.SetOutput(&logged)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(prevOut); log.SetFlags(prevFlags) })

	p, done := run("half", func(w http.ResponseWriter) {
		fmt.Fprint(w, `{"id":"half","valid":true,"livemode":false,"percent_off":50,"duration":"forever"}`)
	})
	sub, err := p.Subscription(context.Background(), "sub_1")
	done()
	if err != nil || sub.Annual != 1400 || !sub.AnnualKnown || !sub.FreshRead {
		t.Errorf("half: %+v, %v", sub, err)
	}

	p, done = run("product-limited", func(w http.ResponseWriter) {
		fmt.Fprint(w, `{"id":"half","valid":true,"livemode":false,"percent_off":50,"duration":"forever","applies_to":{"products":["prod_x"]}}`)
	})
	sub, err = p.Subscription(context.Background(), "sub_1")
	done()
	if err != nil || sub.AnnualKnown || sub.Annual != 0 || !sub.FreshRead {
		t.Errorf("product-limited: %+v, %v", sub, err)
	}
	if logged.Len() != 0 {
		t.Errorf("readable coupons logged: %q", logged.String())
	}

	p, done = run("coupon fails", func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"error":{"type":"api_error"}}`)
	})
	sub, err = p.Subscription(context.Background(), "sub_1")
	done()
	if err != nil {
		t.Fatalf("coupon fails: the subscription read failed: %v", err)
	}
	if sub.AnnualKnown || sub.Annual != 0 || !sub.FreshRead {
		t.Errorf("coupon fails: %+v", sub)
	}
	const want = `billingstripe: subscription sub_1: reading coupon "half": billingstripe: api_error status=500 stripe_type=api_error; its yearly amount is unknown`
	if got := strings.TrimSpace(logged.String()); got != want {
		t.Errorf("coupon fails: logged %q, want %q", got, want)
	}
	if sub.ID != "sub_1" || sub.Customer != "cus_1" || sub.Account != "bab" || sub.Currency != "usd" || sub.ProviderStatus != "active" ||
		len(sub.Items) != 1 || sub.Items[0].PriceID != "price_p" || !sub.PeriodEnd.Equal(time.Unix(1824422400, 0).UTC()) {
		t.Errorf("coupon fails: other fields not mapped: %+v", sub)
	}
}

// A write's answer is not a read: mapped through subscriptionOf it carries
// no FreshRead.
func TestSubscriptionOfIsNotAFreshRead(t *testing.T) {
	if sub := subscriptionOf(&Subscription{ID: "sub_1", Currency: "usd"}, providerDate); sub.FreshRead {
		t.Errorf("subscriptionOf set FreshRead: %+v", sub)
	}
}
