package billingstripe

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func testClient(t *testing.T, base string) *Client {
	t.Helper()
	c, err := NewClient("rk_test_123", WithBaseURL(base))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	return c
}

func validMetadata() CheckoutMetadata {
	return CheckoutMetadata{AccountSqid: "acct_1", IntentID: "intent_test", PriceBook: "example-v1", Currency: "eur"}
}

func TestNewClient_RequiresRestrictedKey(t *testing.T) {
	if _, err := NewClient("sk_live_full_access"); err == nil {
		t.Fatal("expected error for a non-restricted secret key")
	}
	if _, err := NewClient("rk_test_ok"); err != nil {
		t.Fatalf("unexpected error for a restricted key: %v", err)
	}
}

// --- CreateCheckout: exact form shape ---

func TestCreateCheckout_FormAndHeaders(t *testing.T) {
	var gotMethod, gotPath string
	var gotHeader http.Header
	var gotForm map[string][]string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotHeader = r.Header.Clone()
		if err := r.ParseForm(); err != nil {
			t.Fatalf("ParseForm: %v", err)
		}
		gotForm = map[string][]string(r.PostForm)
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":       "cs_test_1",
			"url":      "https://checkout.stripe.com/c/pay/cs_test_1",
			"status":   "open",
			"livemode": false,
			"currency": "eur",
		})
	}))
	defer srv.Close()

	c := testClient(t, srv.URL)
	p := CreateCheckoutParams{
		Currency:          "eur",
		Items:             []LineItem{{PriceID: "price_123", Quantity: 3}},
		SuccessURL:        "https://example.com/success",
		CancelURL:         "https://example.com/cancel",
		CustomerID:        "cus_abc",
		ClientReferenceID: "ref_1",
		Metadata:          validMetadata(),
	}
	sess, err := c.CreateCheckout(context.Background(), p, "idem-key-1")
	if err != nil {
		t.Fatalf("CreateCheckout: %v", err)
	}
	if sess.ID != "cs_test_1" || sess.Status != "open" {
		t.Fatalf("unexpected session: %+v", sess)
	}

	if gotMethod != http.MethodPost {
		t.Errorf("method = %q, want POST", gotMethod)
	}
	if len(gotForm["customer_update[address]"]) != 0 || len(gotForm["billing_address_collection"]) != 0 {
		t.Fatal("checkout may replace validated tax country")
	}
	if gotPath != "/v1/checkout/sessions" {
		t.Errorf("path = %q", gotPath)
	}
	if got := gotHeader.Get("Authorization"); got != "Bearer rk_test_123" {
		t.Errorf("Authorization = %q", got)
	}
	if got := gotHeader.Get("Stripe-Version"); got != apiVersion {
		t.Errorf("Stripe-Version = %q, want %q", got, apiVersion)
	}
	if got := gotHeader.Get("Idempotency-Key"); got != "idem-key-1" {
		t.Errorf("Idempotency-Key = %q", got)
	}
	if got := gotHeader.Get("Content-Type"); got != "application/x-www-form-urlencoded" {
		t.Errorf("Content-Type = %q", got)
	}

	want := map[string]string{
		"mode":                                      "subscription",
		"line_items[0][price]":                      "price_123",
		"line_items[0][quantity]":                   "3",
		"success_url":                               "https://example.com/success",
		"cancel_url":                                "https://example.com/cancel",
		"automatic_tax[enabled]":                    "true",
		"client_reference_id":                       "ref_1",
		"customer":                                  "cus_abc",
		"allow_promotion_codes":                     "true",
		"currency":                                  "eur",
		"adaptive_pricing[enabled]":                 "false",
		"metadata[account_sqid]":                    "acct_1",
		"metadata[price_book]":                      "example-v1",
		"metadata[currency]":                        "eur",
		"metadata[checkout_intent]":                 "intent_test",
		"subscription_data[metadata][account_sqid]": "acct_1",
		"subscription_data[metadata][price_book]":   "example-v1",
		"subscription_data[metadata][currency]":     "eur",
	}
	for k, v := range want {
		got := gotForm[k]
		if len(got) != 1 || got[0] != v {
			t.Errorf("form[%q] = %v, want [%q]", k, got, v)
		}
	}
	forbidden := []string{"payment_method_types", "currency_options", "discounts[0][coupon]", "customer_email", "metadata[terms_version]", "metadata[plan]", "metadata[band]"}
	for _, k := range forbidden {
		if _, ok := gotForm[k]; ok {
			t.Errorf("form unexpectedly contains %q", k)
		}
	}
}

func TestCreateCheckout_HouseCouponSuppressesPromotionCodes(t *testing.T) {
	var gotForm map[string][]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		gotForm = map[string][]string(r.PostForm)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "cs_1", "url": "https://checkout.stripe.com/c/pay/cs_1", "livemode": false, "currency": "eur"})
	}))
	defer srv.Close()

	c := testClient(t, srv.URL)
	p := CreateCheckoutParams{Currency: "eur", CustomerID: "cus_abc",
		Items:       []LineItem{{PriceID: "price_123", Quantity: 1}},
		SuccessURL:  "https://example.com/s",
		CancelURL:   "https://example.com/c",
		Metadata:    validMetadata(),
		HouseCoupon: "house-100",
	}
	if _, err := c.CreateCheckout(context.Background(), p, "idem-2"); err != nil {
		t.Fatalf("CreateCheckout: %v", err)
	}
	if got := gotForm["discounts[0][coupon]"]; len(got) != 1 || got[0] != "house-100" {
		t.Errorf("discounts[0][coupon] = %v", got)
	}
	if _, ok := gotForm["allow_promotion_codes"]; ok {
		t.Error("allow_promotion_codes must be absent when a house coupon is set")
	}
}

// Prices are fixed per currency. Every session is asked for in one
// currency with Adaptive Pricing off, a purchase priced from a book says
// which book and currency in the metadata of the session and of the
// subscription, and a session that comes back in another currency, with
// Adaptive Pricing on, with a conversion, or with no currency at all, is
// refused.
func TestCreateCheckout_FixedCurrency(t *testing.T) {
	type response map[string]any
	ok := func(currency string) response {
		return response{"id": "cs_1", "url": "https://checkout.stripe.com/c/pay/cs_1", "livemode": false, "currency": currency}
	}
	with := func(r response, k string, v any) response { r[k] = v; return r }
	for name, tc := range map[string]struct {
		currency string
		answer   response
		wantCode string
	}{
		"usd":                              {"usd", ok("usd"), ""},
		"gbp":                              {"gbp", ok("gbp"), ""},
		"adaptive pricing reported off":    {"gbp", with(ok("gbp"), "adaptive_pricing", map[string]any{"enabled": false}), ""},
		"a null conversion":                {"gbp", with(ok("gbp"), "currency_conversion", nil), ""},
		"the session is in another":        {"gbp", ok("eur"), CodeCurrencyMismatch},
		"the session names no currency":    {"gbp", response{"id": "cs_1", "url": "https://checkout.stripe.com/c/pay/cs_1", "livemode": false}, CodeCurrencyMismatch},
		"adaptive pricing came back on":    {"gbp", with(ok("gbp"), "adaptive_pricing", map[string]any{"enabled": true}), CodeCurrencyMismatch},
		"the session carries a conversion": {"gbp", with(ok("gbp"), "currency_conversion", map[string]any{"source_currency": "gbp", "fx_rate": "1.2"}), CodeCurrencyMismatch},
	} {
		t.Run(name, func(t *testing.T) {
			var gotForm map[string][]string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = r.ParseForm()
				gotForm = map[string][]string(r.PostForm)
				_ = json.NewEncoder(w).Encode(tc.answer)
			}))
			defer srv.Close()
			meta := validMetadata()
			meta.PriceBook, meta.Currency = "2026-10-01-draft1", tc.currency
			p := CreateCheckoutParams{CustomerID: "cus_abc", Items: []LineItem{{PriceID: "price_123", Quantity: 1}}, SuccessURL: "https://example.com/s", CancelURL: "https://example.com/c", Metadata: meta, Currency: tc.currency}
			sess, err := testClient(t, srv.URL).CreateCheckout(context.Background(), p, "idem-3")
			for k, want := range map[string]string{
				"currency": tc.currency, "adaptive_pricing[enabled]": "false",
				"metadata[currency]": tc.currency, "metadata[price_book]": "2026-10-01-draft1",
				"subscription_data[metadata][currency]": tc.currency, "subscription_data[metadata][price_book]": "2026-10-01-draft1",
			} {
				if got := gotForm[k]; len(got) != 1 || got[0] != want {
					t.Errorf("form[%q] = %v, want %q", k, got, want)
				}
			}
			if tc.wantCode == "" {
				if err != nil || !sess.FixedCurrency(tc.currency) {
					t.Fatalf("CreateCheckout: %+v %v", sess, err)
				}
				return
			}
			// The refusal names the session the provider did create, so
			// the caller can expire it.
			if e, isErr := err.(*Error); !isErr || e.Code != tc.wantCode || sess != nil || e.SessionID != "cs_1" {
				t.Fatalf("CreateCheckout: %+v %v, want %s naming cs_1 and no session", sess, err, tc.wantCode)
			}
		})
	}
}

// A currency that is not a lower-case three-letter code, or metadata that
// disagrees with it, or lacks a book or a currency, never reaches Stripe.
func TestCreateCheckout_RefusesAMalformedCurrency(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "cs_1", "url": "https://checkout.stripe.com/c/pay/cs_1", "livemode": false, "currency": "eur"})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	base := CreateCheckoutParams{CustomerID: "cus_abc", Items: []LineItem{{PriceID: "price_123", Quantity: 1}}, SuccessURL: "https://example.com/s", CancelURL: "https://example.com/c", Metadata: validMetadata(), Currency: "eur"}
	for name, edit := range map[string]func(p *CreateCheckoutParams){
		"no currency":                          func(p *CreateCheckoutParams) { p.Currency = "" },
		"upper case":                           func(p *CreateCheckoutParams) { p.Currency = "EUR" },
		"not a code":                           func(p *CreateCheckoutParams) { p.Currency = "euro" },
		"metadata in another currency":         func(p *CreateCheckoutParams) { p.Metadata.PriceBook, p.Metadata.Currency = "b1", "usd" },
		"metadata with a book and no currency": func(p *CreateCheckoutParams) { p.Metadata.Currency = "" },
		"metadata with a currency and no book": func(p *CreateCheckoutParams) { p.Metadata.PriceBook = "" },
	} {
		p := base
		edit(&p)
		if _, err := c.CreateCheckout(context.Background(), p, "idem"); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if calls != 0 {
		t.Fatalf("%d requests were sent", calls)
	}
}

func TestCreateCheckout_RequiresIdempotencyKey(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "cs_1", "url": "https://checkout.stripe.com/c/pay/cs_1"})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	p := CreateCheckoutParams{Currency: "eur", CustomerID: "cus_abc", Items: []LineItem{{PriceID: "price_123", Quantity: 1}}, SuccessURL: "https://example.com/s", CancelURL: "https://example.com/c", Metadata: validMetadata()}
	_, err := c.CreateCheckout(context.Background(), p, "")
	if err == nil {
		t.Fatal("expected an error for a missing idempotency key")
	}
	if e, ok := err.(*Error); !ok || e.Code != CodeMissingIdempotencyKey {
		t.Fatalf("err = %v, want CodeMissingIdempotencyKey", err)
	}
	if calls != 0 {
		t.Fatalf("expected no HTTP request, got %d", calls)
	}
}

func TestCreateCheckout_MissingMetadataRejected(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++ }))
	defer srv.Close()
	c := testClient(t, srv.URL)
	p := CreateCheckoutParams{Currency: "eur", CustomerID: "cus_abc", Items: []LineItem{{PriceID: "price_123", Quantity: 1}}, SuccessURL: "https://example.com/s", CancelURL: "https://example.com/c"}
	_, err := c.CreateCheckout(context.Background(), p, "idem")
	if err == nil {
		t.Fatal("expected an error for incomplete checkout metadata")
	}
	if calls != 0 {
		t.Fatalf("expected no HTTP request, got %d", calls)
	}
}

func TestCreateCheckout_MissingIntentIDRejectedWithoutHTTPCall(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++ }))
	defer srv.Close()
	c := testClient(t, srv.URL)
	meta := validMetadata()
	meta.IntentID = ""
	p := CreateCheckoutParams{Currency: "eur", CustomerID: "cus_abc", Items: []LineItem{{PriceID: "price_123", Quantity: 1}}, SuccessURL: "https://example.com/s", CancelURL: "https://example.com/c", Metadata: meta}
	_, err := c.CreateCheckout(context.Background(), p, "idem")
	if err == nil {
		t.Fatal("expected an error for a missing checkout intent id")
	}
	if e, ok := err.(*Error); !ok || e.Code != CodeInvalidParams {
		t.Fatalf("err = %v, want CodeInvalidParams", err)
	}
	if calls != 0 {
		t.Fatalf("expected no HTTP request, got %d", calls)
	}
}

func TestCreateCheckout_InvalidIntentIDRejectedWithoutHTTPCall(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++ }))
	defer srv.Close()
	c := testClient(t, srv.URL)
	meta := validMetadata()
	meta.IntentID = "../../etc/passwd"
	p := CreateCheckoutParams{Currency: "eur", CustomerID: "cus_abc", Items: []LineItem{{PriceID: "price_123", Quantity: 1}}, SuccessURL: "https://example.com/s", CancelURL: "https://example.com/c", Metadata: meta}
	_, err := c.CreateCheckout(context.Background(), p, "idem")
	if err == nil {
		t.Fatal("expected an error for a malformed checkout intent id")
	}
	if e, ok := err.(*Error); !ok || e.Code != CodeInvalidParams {
		t.Fatalf("err = %v, want CodeInvalidParams", err)
	}
	if calls != 0 {
		t.Fatalf("expected no HTTP request, got %d", calls)
	}
}

func TestCreateCheckout_RejectsUnexpectedRedirectHost(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "cs_1", "url": "https://evil.example.com/phish", "livemode": false})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	p := CreateCheckoutParams{Currency: "eur", CustomerID: "cus_abc", Items: []LineItem{{PriceID: "price_123", Quantity: 1}}, SuccessURL: "https://example.com/s", CancelURL: "https://example.com/c", Metadata: validMetadata()}
	_, err := c.CreateCheckout(context.Background(), p, "idem")
	e, ok := err.(*Error)
	if !ok || e.Code != CodeUnexpectedRedirectURL {
		t.Fatalf("err = %v, want CodeUnexpectedRedirectURL", err)
	}
}

func TestCreatePortal_ValidatesRedirectHost(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "bps_1", "url": "https://billing.stripe.com/session/bps_1"})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	ps, err := c.CreatePortal(context.Background(), "cus_1", "https://example.com/back", "bpc_1", "idem")
	if err != nil {
		t.Fatalf("CreatePortal: %v", err)
	}
	if ps.URL != "https://billing.stripe.com/session/bps_1" {
		t.Fatalf("unexpected url: %s", ps.URL)
	}
}

func TestCreatePortal_RejectsBadRedirectHost(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "bps_1", "url": "https://checkout.stripe.com/session/bps_1"})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	_, err := c.CreatePortal(context.Background(), "cus_1", "https://example.com/back", "bpc_1", "idem")
	e, ok := err.(*Error)
	if !ok || e.Code != CodeUnexpectedRedirectURL {
		t.Fatalf("err = %v, want CodeUnexpectedRedirectURL", err)
	}
}

// --- ID validation / path traversal ---

func TestGetCheckout_RejectsInvalidID(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++ }))
	defer srv.Close()
	c := testClient(t, srv.URL)
	for _, id := range []string{"../../../etc/passwd", "cs_1/../../v1/customers", "cs 1", ""} {
		_, err := c.GetCheckout(context.Background(), id)
		e, ok := err.(*Error)
		if !ok || e.Code != CodeInvalidID {
			t.Errorf("id %q: err = %v, want CodeInvalidID", id, err)
		}
	}
	if calls != 0 {
		t.Fatalf("expected no HTTP request, got %d", calls)
	}
}

func TestGetCheckout_ExpandsSubscriptionAsID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("expand[]"); got != "subscription" {
			t.Errorf("expand[] = %q", got)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "cs_1", "status": "complete", "payment_status": "paid",
			"customer": "cus_1", "subscription": "sub_1", "livemode": true,
			"metadata": map[string]string{"plan": "personal"},
		})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	sess, err := c.GetCheckout(context.Background(), "cs_1")
	if err != nil {
		t.Fatalf("GetCheckout: %v", err)
	}
	if sess.CustomerID != "cus_1" || sess.SubscriptionID != "sub_1" || sess.Subscription != nil {
		t.Fatalf("unexpected session: %+v", sess)
	}
	if sess.Metadata["plan"] != "personal" {
		t.Fatalf("metadata not decoded: %+v", sess.Metadata)
	}
}

func TestGetCheckout_ExpandsSubscriptionAsObject(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "cs_1", "status": "complete",
			"customer": "cus_1", "livemode": true,
			"subscription": map[string]any{
				"id": "sub_1", "status": "active", "customer": "cus_1", "livemode": true,
				"created": 1700000000, "current_period_start": 1700000000, "current_period_end": 1702592000,
				"items": map[string]any{"data": []map[string]any{
					{"id": "si_1", "quantity": 3, "price": map[string]any{"id": "price_1"}},
				}},
			},
		})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	sess, err := c.GetCheckout(context.Background(), "cs_1")
	if err != nil {
		t.Fatalf("GetCheckout: %v", err)
	}
	if sess.SubscriptionID != "sub_1" {
		t.Fatalf("SubscriptionID = %q", sess.SubscriptionID)
	}
	if sess.Subscription == nil {
		t.Fatal("expected Subscription to be populated from the expanded object")
	}
	if sess.Subscription.Status != "active" || len(sess.Subscription.Items) != 1 {
		t.Fatalf("unexpected expanded subscription: %+v", sess.Subscription)
	}
	if sess.Subscription.Items[0].PriceID != "price_1" || sess.Subscription.Items[0].Quantity != 3 {
		t.Fatalf("unexpected item: %+v", sess.Subscription.Items[0])
	}
}

func TestExpireCheckout_RequiresIdempotencyKey(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "cs_1", "status": "expired", "livemode": false})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	if _, err := c.ExpireCheckout(context.Background(), "cs_1", ""); err == nil {
		t.Fatal("expected error for missing idempotency key")
	}
	if calls != 0 {
		t.Fatalf("expected no HTTP call, got %d", calls)
	}
	sess, err := c.ExpireCheckout(context.Background(), "cs_1", "idem-4")
	if err != nil {
		t.Fatalf("ExpireCheckout: %v", err)
	}
	if sess.Status != "expired" {
		t.Fatalf("status = %q", sess.Status)
	}
}

// --- GetSubscription: full field set, multi-item preserved ---

func TestGetSubscription_ParsesAllFieldsAndAllItems(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/subscriptions/sub_1" {
			t.Errorf("path = %q", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "sub_1", "customer": "cus_1", "status": "active", "livemode": true,
			"created": 1700000000, "current_period_start": 1700000000, "current_period_end": 1702592000,
			"cancel_at_period_end": true,
			"metadata":             map[string]string{"account_sqid": "acct_1"},
			"items": map[string]any{"data": []map[string]any{
				{"id": "si_1", "quantity": 2, "price": map[string]any{"id": "price_1"}},
				{"id": "si_2", "quantity": 1, "price": map[string]any{"id": "price_2"}},
			}},
		})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	sub, err := c.GetSubscription(context.Background(), "sub_1")
	if err != nil {
		t.Fatalf("GetSubscription: %v", err)
	}
	if sub.ID != "sub_1" || sub.CustomerID != "cus_1" || sub.Status != "active" || !sub.CancelAtPeriodEnd {
		t.Fatalf("unexpected subscription: %+v", sub)
	}
	if !sub.Created.Equal(time.Unix(1700000000, 0).UTC()) {
		t.Errorf("Created = %v", sub.Created)
	}
	if !sub.CurrentPeriodStart.Equal(time.Unix(1700000000, 0).UTC()) || !sub.CurrentPeriodEnd.Equal(time.Unix(1702592000, 0).UTC()) {
		t.Errorf("period = %v .. %v", sub.CurrentPeriodStart, sub.CurrentPeriodEnd)
	}
	if sub.Metadata["account_sqid"] != "acct_1" {
		t.Errorf("metadata = %+v", sub.Metadata)
	}
	// Both items must survive — this package never silently keeps only the first.
	if len(sub.Items) != 2 {
		t.Fatalf("Items = %+v, want 2", sub.Items)
	}
	if sub.Items[0].ID != "si_1" || sub.Items[0].PriceID != "price_1" || sub.Items[0].Quantity != 2 {
		t.Errorf("item0 = %+v", sub.Items[0])
	}
	if sub.Items[1].ID != "si_2" || sub.Items[1].PriceID != "price_2" || sub.Items[1].Quantity != 1 {
		t.Errorf("item1 = %+v", sub.Items[1])
	}
}

func TestUpdateQuantity_SendsAlwaysInvoiceProration(t *testing.T) {
	var gotForm map[string][]string
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_ = r.ParseForm()
		gotForm = map[string][]string(r.PostForm)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "si_1", "quantity": 5, "price": map[string]any{"id": "price_1"}})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	item, err := c.UpdateQuantity(context.Background(), "si_1", 5, "idem-5")
	if err != nil {
		t.Fatalf("UpdateQuantity: %v", err)
	}
	if item.Quantity != 5 || item.PriceID != "price_1" {
		t.Fatalf("unexpected item: %+v", item)
	}
	if gotPath != "/v1/subscription_items/si_1" {
		t.Errorf("path = %q", gotPath)
	}
	if got := gotForm["proration_behavior"]; len(got) != 1 || got[0] != "always_invoice" {
		t.Errorf("proration_behavior = %v", got)
	}
	if got := gotForm["quantity"]; len(got) != 1 || got[0] != "5" {
		t.Errorf("quantity = %v", got)
	}
}

func TestUpdateQuantity_RejectsInvalidItemID(t *testing.T) {
	c := testClient(t, "http://unused.invalid")
	_, err := c.UpdateQuantity(context.Background(), "../etc/passwd", 1, "idem")
	if e, ok := err.(*Error); !ok || e.Code != CodeInvalidID {
		t.Fatalf("err = %v, want CodeInvalidID", err)
	}
}

// --- ListSubscriptions: pagination, bound, broken cursor ---

func TestListSubscriptions_Paginates(t *testing.T) {
	page1 := []string{"sub_1", "sub_2"}
	page2 := []string{"sub_3"}
	var gotCursors []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cursor := r.URL.Query().Get("starting_after")
		gotCursors = append(gotCursors, cursor)
		var ids []string
		hasMore := false
		if cursor == "" {
			ids, hasMore = page1, true
		} else if cursor == "sub_2" {
			ids, hasMore = page2, false
		}
		var data []map[string]any
		for _, id := range ids {
			data = append(data, map[string]any{"id": id, "status": "active", "customer": "cus_1", "livemode": true})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data, "has_more": hasMore})
	}))
	defer srv.Close()

	c := testClient(t, srv.URL)
	subs, err := c.ListSubscriptions(context.Background())
	if err != nil {
		t.Fatalf("ListSubscriptions: %v", err)
	}
	if len(subs) != 3 {
		t.Fatalf("got %d subscriptions, want 3: %+v", len(subs), subs)
	}
	if subs[0].ID != "sub_1" || subs[1].ID != "sub_2" || subs[2].ID != "sub_3" {
		t.Fatalf("unexpected order: %+v", subs)
	}
	if len(gotCursors) != 2 || gotCursors[0] != "" || gotCursors[1] != "sub_2" {
		t.Fatalf("unexpected cursor sequence: %v", gotCursors)
	}
}

func TestListSubscriptions_RejectsBrokenCursor(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		// Always returns the same id and claims more exist: a cursor that
		// never advances must not loop forever.
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data":     []map[string]any{{"id": "sub_stuck", "status": "active", "livemode": true}},
			"has_more": true,
		})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	_, err := c.ListSubscriptions(context.Background())
	e, ok := err.(*Error)
	if !ok || e.Code != CodeBrokenPagination {
		t.Fatalf("err = %v, want CodeBrokenPagination", err)
	}
	if calls != 2 {
		t.Fatalf("expected exactly 2 calls before detecting the stuck cursor, got %d", calls)
	}
}

func TestListSubscriptions_BoundedAt10000(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cursor := r.URL.Query().Get("starting_after")
		start := 0
		if cursor != "" {
			n, err := strconv.Atoi(cursor)
			if err != nil {
				t.Fatalf("unexpected cursor %q", cursor)
			}
			start = n
		}
		var data []map[string]any
		for i := 0; i < listPageLimit; i++ {
			data = append(data, map[string]any{"id": strconv.Itoa(start + i + 1), "status": "active", "livemode": true})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data, "has_more": true})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	_, err := c.ListSubscriptions(context.Background())
	e, ok := err.(*Error)
	if !ok || e.Code != CodeTooManyRecords {
		t.Fatalf("err = %v, want CodeTooManyRecords", err)
	}
}

// --- do(): redirects, size bound, timeouts, network errors, sanitized errors ---

func TestDo_RefusesRedirect(t *testing.T) {
	evilCalls := 0
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		evilCalls++
	}))
	defer evil.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, evil.URL+"/steal", http.StatusFound)
	}))
	defer srv.Close()

	c := testClient(t, srv.URL)
	_, err := c.GetSubscription(context.Background(), "sub_1")
	e, ok := err.(*Error)
	if !ok || e.Code != CodeUnexpectedRedirect {
		t.Fatalf("err = %v, want CodeUnexpectedRedirect", err)
	}
	if e.HTTPStatus != http.StatusFound {
		t.Errorf("HTTPStatus = %d", e.HTTPStatus)
	}
	if evilCalls != 0 {
		t.Fatalf("the redirect target must never be contacted, got %d calls", evilCalls)
	}
}

func TestDo_BoundedResponseSize(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		buf := make([]byte, maxResponseBytes+1024)
		for i := range buf {
			buf[i] = ' '
		}
		_, _ = w.Write(buf)
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	_, err := c.GetSubscription(context.Background(), "sub_1")
	e, ok := err.(*Error)
	if !ok || e.Code != CodeResponseTooLarge {
		t.Fatalf("err = %v, want CodeResponseTooLarge", err)
	}
}

func TestDo_TimeoutClassification(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-block
	}))
	defer func() {
		close(block)
		srv.Close()
	}()

	c := testClient(t, srv.URL)
	c.httpClient.Timeout = 50 * time.Millisecond // same-package test: override the 15s default directly

	_, err := c.GetSubscription(context.Background(), "sub_1")
	e, ok := err.(*Error)
	if !ok || e.Code != CodeTimeout {
		t.Fatalf("err = %v, want CodeTimeout", err)
	}
}

func TestDo_NetworkErrorClassification(t *testing.T) {
	// A port nothing listens on: connection refused immediately, not a timeout.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := l.Addr().String()
	l.Close() // now guaranteed unused for this test's duration

	c := testClient(t, "http://"+addr)
	_, err = c.GetSubscription(context.Background(), "sub_1")
	e, ok := err.(*Error)
	if !ok || e.Code != CodeNetwork {
		t.Fatalf("err = %v, want CodeNetwork", err)
	}
}

func TestDo_APIErrorSanitized(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusPaymentRequired)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]any{
				"type":    "card_error",
				"code":    "card_declined",
				"message": "Sensitive: card ending 4242 held by Jane Roe <jane@example.com>",
				"param":   "customer[email]",
			},
		})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	_, err := c.GetSubscription(context.Background(), "sub_1")
	e, ok := err.(*Error)
	if !ok || e.Code != CodeAPIError {
		t.Fatalf("err = %v, want CodeAPIError", err)
	}
	if e.HTTPStatus != http.StatusPaymentRequired || e.StripeType != "card_error" || e.StripeCode != "card_declined" {
		t.Fatalf("unexpected fields: %+v", e)
	}
	msg := e.Error()
	for _, secret := range []string{"4242", "Jane Roe", "jane@example.com", "customer[email]", "Sensitive"} {
		if strings.Contains(msg, secret) {
			t.Fatalf("Error() leaked response-body content %q: %s", secret, msg)
		}
	}
}

// --- Strict decode: Session/Subscription reject null / missing / invalid id / missing livemode ---

func TestSessionUnmarshalJSON_Strictness(t *testing.T) {
	if err := json.Unmarshal([]byte(`{"id":"cs_1","livemode":false}`), &Session{}); err != nil {
		t.Fatalf("valid session with explicit livemode:false: %v", err)
	}
	cases := map[string]string{
		"null body":         `null`,
		"missing id":        `{"livemode":false}`,
		"empty id":          `{"id":"","livemode":false}`,
		"invalid id shape":  `{"id":"cs 1","livemode":false}`,
		"path traversal id": `{"id":"../../v1/customers","livemode":false}`,
		"missing livemode":  `{"id":"cs_1"}`,
		"null livemode":     `{"id":"cs_1","livemode":null}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			var s Session
			if err := json.Unmarshal([]byte(body), &s); err == nil {
				t.Fatalf("%s: expected error, got session %+v", name, s)
			}
		})
	}
}

func TestSessionUnmarshalJSON_ResetsStaleFieldsWhenAbsent(t *testing.T) {
	s := Session{
		BillingCountry: "US",
		Subscription:   &Subscription{ID: "sub_old"},
	}
	full := `{"id":"cs_1","livemode":true,"customer_details":{"address":{"country":"DE"}},"subscription":"sub_1"}`
	if err := json.Unmarshal([]byte(full), &s); err != nil {
		t.Fatalf("decode full: %v", err)
	}
	if s.BillingCountry != "DE" || s.SubscriptionID != "sub_1" {
		t.Fatalf("unexpected after full decode: %+v", s)
	}
	// Re-decoding a response with no customer_details and a bare (not
	// expanded) subscription id must not let the previous BillingCountry or
	// expanded Subscription object survive on a struct that gets reused.
	minimal := `{"id":"cs_2","livemode":true,"subscription":"sub_2"}`
	if err := json.Unmarshal([]byte(minimal), &s); err != nil {
		t.Fatalf("decode minimal: %v", err)
	}
	if s.BillingCountry != "" {
		t.Errorf("BillingCountry = %q, want cleared", s.BillingCountry)
	}
	if s.Subscription != nil {
		t.Errorf("Subscription = %+v, want nil (no expanded object in this response)", s.Subscription)
	}
	if s.SubscriptionID != "sub_2" {
		t.Errorf("SubscriptionID = %q", s.SubscriptionID)
	}
}

func TestSubscriptionUnmarshalJSON_Strictness(t *testing.T) {
	if err := json.Unmarshal([]byte(`{"id":"sub_1","livemode":false}`), &Subscription{}); err != nil {
		t.Fatalf("valid subscription with explicit livemode:false: %v", err)
	}
	cases := map[string]string{
		"null body":         `null`,
		"missing id":        `{"livemode":false}`,
		"empty id":          `{"id":"","livemode":false}`,
		"invalid id shape":  `{"id":"sub 1","livemode":false}`,
		"path traversal id": `{"id":"../../v1/customers","livemode":false}`,
		"missing livemode":  `{"id":"sub_1"}`,
		"null livemode":     `{"id":"sub_1","livemode":null}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			var s Subscription
			if err := json.Unmarshal([]byte(body), &s); err == nil {
				t.Fatalf("%s: expected error, got subscription %+v", name, s)
			}
		})
	}
}

func TestSubscriptionUnmarshalJSON_ResetsStaleFieldsWhenAbsent(t *testing.T) {
	s := Subscription{
		Metadata: map[string]string{"account_sqid": "acct_old"},
		Items:    []SubscriptionItem{{ID: "si_old"}},
	}
	minimal := `{"id":"sub_1","livemode":true,"status":"active"}`
	if err := json.Unmarshal([]byte(minimal), &s); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if s.Metadata != nil {
		t.Errorf("Metadata = %+v, want nil (absent in this response)", s.Metadata)
	}
	if len(s.Items) != 0 {
		t.Errorf("Items = %+v, want empty (absent in this response)", s.Items)
	}
}

// --- ListSubscriptions: all statuses requested, empty+has_more, multi-page cycle ---

func TestListSubscriptions_RequestsAllStatuses(t *testing.T) {
	var gotStatus string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotStatus = r.URL.Query().Get("status")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{}, "has_more": false})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	if _, err := c.ListSubscriptions(context.Background()); err != nil {
		t.Fatalf("ListSubscriptions: %v", err)
	}
	if gotStatus != "all" {
		t.Errorf("status = %q, want all — the default list excludes canceled subscriptions", gotStatus)
	}
}

func TestListSubscriptions_EmptyPageWithHasMoreIsBrokenPagination(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{}, "has_more": true})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	_, err := c.ListSubscriptions(context.Background())
	e, ok := err.(*Error)
	if !ok || e.Code != CodeBrokenPagination {
		t.Fatalf("err = %v, want CodeBrokenPagination", err)
	}
}

func TestListSubscriptions_DetectsMultiPageCycle(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var id string
		switch r.URL.Query().Get("starting_after") {
		case "":
			id = "sub_a"
		case "sub_a":
			id = "sub_b"
		case "sub_b":
			id = "sub_a" // A -> B -> A: a same-as-last-page check alone would miss this.
		default:
			t.Fatalf("unexpected cursor %q", r.URL.Query().Get("starting_after"))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data":     []map[string]any{{"id": id, "status": "active", "livemode": true}},
			"has_more": true,
		})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	_, err := c.ListSubscriptions(context.Background())
	e, ok := err.(*Error)
	if !ok || e.Code != CodeBrokenPagination {
		t.Fatalf("err = %v, want CodeBrokenPagination", err)
	}
	if calls != 3 {
		t.Fatalf("expected exactly 3 calls before detecting the cycle, got %d", calls)
	}
}

// --- Client: the secret key never appears in an accidental %v/%+v/%#v ---

func TestClient_StringRedactsSecretKey(t *testing.T) {
	c := testClient(t, "http://unused.invalid")
	forms := []string{c.String(), c.GoString(), fmt.Sprintf("%v", c), fmt.Sprintf("%+v", c), fmt.Sprintf("%#v", c)}
	for _, s := range forms {
		if strings.Contains(s, "rk_test_123") {
			t.Fatalf("secret key leaked: %s", s)
		}
	}
}

func TestDo_PinnedAPIVersionOnEveryRequest(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Header.Get("Stripe-Version"))
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{}, "has_more": false})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	_, _ = c.ListSubscriptions(context.Background())
	if len(got) == 0 {
		t.Fatal("no requests observed")
	}
	for _, v := range got {
		if v != "2025-02-24.acacia" {
			t.Errorf("Stripe-Version = %q", v)
		}
	}
}

// The fence request carries the operation's key and nothing that is billed:
// no quantity, no proration. What the provider answers decides what is
// known about the key, and only two answers say anything holds it.
func TestFenceQuantityKey(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		body     string
		wantKind string
		wantErr  bool
	}{
		{"the update ran: the key is now this request's", 200, `{"id":"si_1","quantity":10,"price":{"id":"price_1"}}`, FenceTaken, false},
		{"refused as a parameter mismatch: the key is the quantity update's", 400, `{"error":{"type":"idempotency_error","message":"Keys for idempotent requests can only be used with the same parameters they were first used with."}}`, FenceHeldByRequest, false},
		{"a request under the key is executing: ask again", 409, `{"error":{"type":"idempotency_error","code":"idempotency_key_in_use"}}`, "", false},
		{"a missing item holds nothing: a 404 saves no result", 404, `{"error":{"type":"invalid_request_error","code":"resource_missing","message":"No such subscription item"}}`, "", true},
		{"a server error holds nothing", 500, `{"error":{"type":"api_error"}}`, "", true},
		{"another refusal holds nothing", 400, `{"error":{"type":"invalid_request_error","code":"parameter_missing"}}`, "", true},
		{"a mismatch answered with another status holds nothing", 402, `{"error":{"type":"idempotency_error"}}`, "", true},
		{"rate limited holds nothing", 429, `{"error":{"type":"rate_limit_error"}}`, "", true},
		{"an answer for another item holds nothing", 200, `{"id":"si_other","quantity":10,"price":{"id":"price_1"}}`, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var form map[string][]string
			var key, path string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = r.ParseForm()
				form, key, path = r.PostForm, r.Header.Get("Idempotency-Key"), r.URL.Path
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			kind, err := testClient(t, srv.URL).FenceQuantityKey(context.Background(), "si_1", 7, "op-key")
			if kind != tc.wantKind || (err != nil) != tc.wantErr {
				t.Fatalf("kind=%q err=%v, want kind=%q err=%v", kind, err, tc.wantKind, tc.wantErr)
			}
			if path != "/v1/subscription_items/si_1" || key != "op-key" {
				t.Fatalf("sent to %q under key %q", path, key)
			}
			if len(form) != 1 || len(form["metadata[quantity_fence]"]) != 1 || form["metadata[quantity_fence]"][0] != "7" {
				t.Fatalf("the fence request carries more than its marker: %v", form)
			}
		})
	}
	c := testClient(t, "http://127.0.0.1:1")
	if _, err := c.FenceQuantityKey(context.Background(), "../x", 1, "k"); err == nil {
		t.Fatal("an invalid item id was accepted")
	}
	if _, err := c.FenceQuantityKey(context.Background(), "si_1", 1, ""); err == nil {
		t.Fatal("a fence with no key was accepted")
	}
}
