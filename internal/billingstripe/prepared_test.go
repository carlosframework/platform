package billingstripe

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

// prepProvider is a test-mode provider against base, with cfg edited.
func prepProvider(t *testing.T, base string, edit func(*ProviderConfig)) *Provider {
	t.Helper()
	cfg := ProviderConfig{
		SecretKey: "rk_test_abc", Account: "acct_1", WebhookSecrets: []string{"whsec_primary"},
		PortalConfiguration: "bpc_1", BaseURL: base,
	}
	if edit != nil {
		edit(&cfg)
	}
	p, err := NewProvider(cfg)
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}
	return p
}

var providerDate = time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)

func checkoutRequest() billing.CheckoutRequest {
	return billing.CheckoutRequest{
		Customer: "cus_1", AccountSqid: "bab", IntentID: "ci_1", Book: "example-v1", Currency: "usd",
		Items:      []billing.CheckoutItem{{PriceID: "price_p", Quantity: 1}, {PriceID: "price_a", Quantity: 2}},
		SuccessURL: "https://console.example.com/billing?done=1", CancelURL: "https://console.example.com/billing",
		ExpiresAt: providerDate.Add(time.Hour), IdempotencyKey: "key-checkout-1",
	}
}

func changeRequest() billing.ChangeRequest {
	return billing.ChangeRequest{
		Subscription: "sub_1",
		Items: []billing.ItemChange{
			{ItemID: "si_1", Quantity: 12},
			{ItemID: "si_2", PriceID: "price_b", Quantity: 1},
			{ItemID: "si_3", Delete: true},
			{PriceID: "price_new", Quantity: 3},
		},
		Proration: billing.ProrateNow, ProrationDate: providerDate.Add(1500 * time.Millisecond), IdempotencyKey: "key-change-1",
	}
}

// allPrepared is one Prepared of every kind, from p.
func allPrepared(t *testing.T, p *Provider) map[string]billing.Prepared {
	t.Helper()
	out := map[string]billing.Prepared{}
	var err error
	if out["customer"], err = p.PrepareCustomer("bab", "key-customer-1"); err != nil {
		t.Fatal(err)
	}
	if out["checkout"], err = p.PrepareCheckout(checkoutRequest()); err != nil {
		t.Fatal(err)
	}
	if out["expire"], err = p.PrepareExpire("cs_1", "key-expire-1"); err != nil {
		t.Fatal(err)
	}
	if out["change"], err = p.PrepareChange(changeRequest()); err != nil {
		t.Fatal(err)
	}
	if out["renewal"], err = p.PrepareRenewal("sub_1", false, "key-renewal-1"); err != nil {
		t.Fatal(err)
	}
	return out
}

// captured is one request an httptest server received.
type captured struct {
	method, path, key string
	body              []byte
	length            int64    // the request's Content-Length, -1 when unknown
	chunked           []string // its Transfer-Encoding
}

type capture struct {
	mu   sync.Mutex
	reqs []captured
}

func (c *capture) add(r *http.Request) captured {
	b, _ := io.ReadAll(r.Body)
	got := captured{method: r.Method, path: r.URL.Path, key: r.Header.Get("Idempotency-Key"), body: b,
		length: r.ContentLength, chunked: r.TransferEncoding}
	c.mu.Lock()
	c.reqs = append(c.reqs, got)
	c.mu.Unlock()
	return got
}

func (c *capture) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.reqs)
}

func (c *capture) last() captured {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reqs[len(c.reqs)-1]
}

// okBody answers a write of each kind with a minimal valid object.
func okBody(path string) string {
	switch {
	case path == "/v1/customers":
		return `{"id":"cus_9","livemode":false}`
	case path == "/v1/checkout/sessions" || len(path) > len("/v1/checkout/sessions/"):
		if path == "/v1/checkout/sessions" {
			return `{"id":"cs_9","livemode":false,"status":"open","url":"https://checkout.stripe.com/c/pay/cs_9","currency":"usd","customer":"cus_1","expires_at":1793000000,"metadata":{"checkout_intent":"ci_1"}}`
		}
		if len(path) > 7 && path[len(path)-7:] == "/expire" {
			return `{"id":"cs_1","livemode":false,"status":"expired","currency":"usd","customer":"cus_1","metadata":{"checkout_intent":"ci_1"}}`
		}
	}
	return `{"id":"sub_1","customer":"cus_1","status":"active","livemode":false,"currency":"usd","items":{"has_more":false,"data":[{"id":"si_1","quantity":12,"price":{"id":"price_p","currency":"usd"}}]}}`
}

func TestPrepareIsDeterministic(t *testing.T) {
	var c capture
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := c.add(r)
		fmt.Fprint(w, okBody(got.path))
	}))
	defer srv.Close()
	p := prepProvider(t, srv.URL, nil)
	first, second := allPrepared(t, p), allPrepared(t, p)
	wantPath := map[string]string{
		"customer": "/v1/customers", "checkout": "/v1/checkout/sessions", "expire": "/v1/checkout/sessions/cs_1/expire",
		"change": "/v1/subscriptions/sub_1", "renewal": "/v1/subscriptions/sub_1",
	}
	wantKind := map[string]string{
		"customer": billing.PreparedCustomer, "checkout": billing.PreparedCheckout, "expire": billing.PreparedExpire,
		"change": billing.PreparedChange, "renewal": billing.PreparedRenewal,
	}
	for name, a := range first {
		b := second[name]
		if a.Kind != b.Kind || a.Method != b.Method || a.Path != b.Path || a.Key != b.Key || string(a.Body) != string(b.Body) {
			t.Errorf("%s: two prepares differ:\n %+v\n %+v", name, a, b)
		}
		if a.Kind != wantKind[name] || a.Method != http.MethodPost || a.Path != wantPath[name] {
			t.Errorf("%s: %s %s %s", name, a.Kind, a.Method, a.Path)
		}
		// Keys sorted: the body is its own canonical form encoding.
		v, err := url.ParseQuery(string(a.Body))
		if err != nil || v.Encode() != string(a.Body) {
			t.Errorf("%s: body is not canonical (sorted keys): %q", name, a.Body)
		}
		if _, err := p.Send(context.Background(), a); err != nil {
			t.Errorf("%s: send: %v", name, err)
			continue
		}
		got := c.last()
		if got.method != a.Method || got.path != a.Path || got.key != a.Key || string(got.body) != string(a.Body) {
			t.Errorf("%s: server got %s %s key %q body %q; prepared %q", name, got.method, got.path, got.key, got.body, a.Body)
		}
		if got.length != int64(len(a.Body)) || len(got.chunked) != 0 {
			t.Errorf("%s: sent with Content-Length %d, Transfer-Encoding %v; want %d, none", name, got.length, got.chunked, len(a.Body))
		}
	}

	// The change's and renewal's parameters, exactly.
	change, _ := url.ParseQuery(string(first["change"].Body))
	wantChange := url.Values{
		"items[0][id]": {"si_1"}, "items[0][quantity]": {"12"},
		"items[1][id]": {"si_2"}, "items[1][price]": {"price_b"}, "items[1][quantity]": {"1"},
		"items[2][id]": {"si_3"}, "items[2][deleted]": {"true"},
		"items[3][price]": {"price_new"}, "items[3][quantity]": {"3"},
		"proration_behavior": {"always_invoice"}, "payment_behavior": {"pending_if_incomplete"},
		"proration_date": {strconv.FormatInt(providerDate.Unix()+1, 10)},
	}
	if change.Encode() != wantChange.Encode() {
		t.Errorf("change body\n %s\nwant\n %s", change.Encode(), wantChange.Encode())
	}
	none := changeRequest()
	none.Proration = billing.ProrateNone
	pn, err := p.PrepareChange(none)
	if err != nil {
		t.Fatal(err)
	}
	nv, _ := url.ParseQuery(string(pn.Body))
	if nv.Get("proration_behavior") != "none" || nv.Has("payment_behavior") {
		t.Errorf("ProrateNone body %q", pn.Body)
	}
	if string(first["renewal"].Body) != "cancel_at_period_end=true" {
		t.Errorf("stop renewal body %q", first["renewal"].Body)
	}
	if r, _ := p.PrepareRenewal("sub_1", true, "k"); string(r.Body) != "cancel_at_period_end=false" {
		t.Errorf("resume renewal body %q", r.Body)
	}
	if string(first["customer"].Body) != "metadata%5Baccount_sqid%5D=bab" {
		t.Errorf("customer body %q: metadata only, no address", first["customer"].Body)
	}
	if len(first["expire"].Body) != 0 {
		t.Errorf("expire body %q", first["expire"].Body)
	}

	// Refused before any request: no key, a missing id, no items, an
	// unknown proration.
	n := c.count()
	bad := map[string]func() error{
		"customer no key":  func() error { _, err := p.PrepareCustomer("bab", ""); return err },
		"customer no sqid": func() error { _, err := p.PrepareCustomer("", "k"); return err },
		"expire bad id":    func() error { _, err := p.PrepareExpire("../cs", "k"); return err },
		"renewal no key":   func() error { _, err := p.PrepareRenewal("sub_1", true, ""); return err },
		"change no items":  func() error { r := changeRequest(); r.Items = nil; _, err := p.PrepareChange(r); return err },
		"change proration": func() error { r := changeRequest(); r.Proration = "later"; _, err := p.PrepareChange(r); return err },
		"change bad sub":   func() error { r := changeRequest(); r.Subscription = "sub 1"; _, err := p.PrepareChange(r); return err },
		"checkout no key": func() error {
			r := checkoutRequest()
			r.IdempotencyKey = ""
			_, err := p.PrepareCheckout(r)
			return err
		},
		"checkout no exp": func() error {
			r := checkoutRequest()
			r.ExpiresAt = time.Time{}
			_, err := p.PrepareCheckout(r)
			return err
		},
		"checkout no items": func() error { r := checkoutRequest(); r.Items = nil; _, err := p.PrepareCheckout(r); return err },
	}
	for name, f := range bad {
		if f() == nil {
			t.Errorf("%s: prepared", name)
		}
	}
	if c.count() != n {
		t.Errorf("a Prepare made a request")
	}
}

func TestPrepareCheckoutCarriesResolvedCoupon(t *testing.T) {
	p := prepProvider(t, "http://127.0.0.1:1", nil)
	req := checkoutRequest()
	plain, err := p.PrepareCheckout(req)
	if err != nil {
		t.Fatal(err)
	}
	v, _ := url.ParseQuery(string(plain.Body))
	want := url.Values{
		"mode": {"subscription"}, "currency": {"usd"}, "customer": {"cus_1"},
		"line_items[0][price]": {"price_p"}, "line_items[0][quantity]": {"1"},
		"line_items[1][price]": {"price_a"}, "line_items[1][quantity]": {"2"},
		"adaptive_pricing[enabled]": {"false"}, "billing_address_collection": {"required"},
		"customer_update[address]": {"auto"}, "customer_update[name]": {"auto"},
		"tax_id_collection[enabled]": {"true"}, "automatic_tax[enabled]": {"true"},
		"expires_at":  {strconv.FormatInt(providerDate.Add(time.Hour).Unix(), 10)},
		"success_url": {req.SuccessURL}, "cancel_url": {req.CancelURL},
		"allow_promotion_codes":  {"true"},
		"metadata[account_sqid]": {"bab"}, "metadata[checkout_intent]": {"ci_1"},
		"metadata[price_book]": {"example-v1"}, "metadata[currency]": {"usd"},
		"subscription_data[metadata][account_sqid]":    {"bab"},
		"subscription_data[metadata][checkout_intent]": {"ci_1"},
		"subscription_data[metadata][price_book]":      {"example-v1"},
		"subscription_data[metadata][currency]":        {"usd"},
	}
	if v.Encode() != want.Encode() {
		t.Errorf("checkout body\n %s\nwant\n %s", v.Encode(), want.Encode())
	}

	req.Coupon = "house_forever"
	house, err := p.PrepareCheckout(req)
	if err != nil {
		t.Fatal(err)
	}
	hv, _ := url.ParseQuery(string(house.Body))
	if hv.Get("discounts[0][coupon]") != "house_forever" || hv.Has("allow_promotion_codes") {
		t.Errorf("house body %q", house.Body)
	}
	// The coupon id is frozen in the bytes: the provider's own house
	// coupon setting plays no part.
	other := prepProvider(t, "http://127.0.0.1:1", func(c *ProviderConfig) { c.HouseCoupon = "another_coupon" })
	again, _ := other.PrepareCheckout(req)
	if string(again.Body) != string(house.Body) {
		t.Errorf("the provider's configured coupon changed the prepared bytes")
	}
}

// A Checkout create prepared before tax_id_collection existed is stored
// with its bytes and resent as they are: Send never re-encodes a Prepared,
// so the new fields reach only newly prepared requests.
func TestSendStoredCheckoutWithoutTaxIDFieldsIsUnchanged(t *testing.T) {
	var c capture
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := c.add(r)
		fmt.Fprint(w, okBody(got.path))
	}))
	defer srv.Close()
	p := prepProvider(t, srv.URL, nil)

	// The body PrepareCheckout produced before this change, frozen.
	stored := billing.Prepared{
		Kind: billing.PreparedCheckout, Method: http.MethodPost, Path: "/v1/checkout/sessions", Key: "key-checkout-1",
		Body: []byte("adaptive_pricing%5Benabled%5D=false&allow_promotion_codes=true&automatic_tax%5Benabled%5D=true" +
			"&billing_address_collection=required&cancel_url=https%3A%2F%2Fconsole.example.com%2Fbilling" +
			"&currency=usd&customer=cus_1&customer_update%5Baddress%5D=auto&expires_at=1792933200" +
			"&line_items%5B0%5D%5Bprice%5D=price_p&line_items%5B0%5D%5Bquantity%5D=1" +
			"&line_items%5B1%5D%5Bprice%5D=price_a&line_items%5B1%5D%5Bquantity%5D=2" +
			"&metadata%5Baccount_sqid%5D=bab&metadata%5Bcheckout_intent%5D=ci_1&metadata%5Bcurrency%5D=usd" +
			"&metadata%5Bprice_book%5D=example-v1&mode=subscription" +
			"&subscription_data%5Bmetadata%5D%5Baccount_sqid%5D=bab&subscription_data%5Bmetadata%5D%5Bcheckout_intent%5D=ci_1" +
			"&subscription_data%5Bmetadata%5D%5Bcurrency%5D=usd&subscription_data%5Bmetadata%5D%5Bprice_book%5D=example-v1" +
			"&success_url=https%3A%2F%2Fconsole.example.com%2Fbilling%3Fdone%3D1"),
	}
	want := string(stored.Body)
	if _, err := p.Send(context.Background(), stored); err != nil {
		t.Fatal(err)
	}
	if got := c.last(); string(got.body) != want || got.key != "key-checkout-1" {
		t.Errorf("stored create was altered:\n got %q\nwant %q", got.body, want)
	}
	if string(stored.Body) != want {
		t.Errorf("Send changed the stored body")
	}

	// A newly prepared request carries the new fields, and differs from the
	// stored one by exactly those two.
	fresh, err := p.PrepareCheckout(checkoutRequest())
	if err != nil {
		t.Fatal(err)
	}
	fv, _ := url.ParseQuery(string(fresh.Body))
	sv, _ := url.ParseQuery(want)
	for _, k := range []string{"customer_update[name]", "tax_id_collection[enabled]"} {
		if fv.Get(k) == "" || sv.Has(k) {
			t.Errorf("%s: fresh %q, stored %q", k, fv.Get(k), sv.Get(k))
		}
		fv.Del(k)
	}
	if fv.Encode() != sv.Encode() {
		t.Errorf("fresh and stored differ by more than the new fields:\n %s\n %s", fv.Encode(), sv.Encode())
	}
	if fv.Has("tax_id_collection[required]") {
		t.Errorf("tax id collection must stay optional")
	}
}

func TestSendVerbatimOneRequest(t *testing.T) {
	var c capture
	var mode atomic.Value
	mode.Store("500")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.add(r)
		switch mode.Load() {
		case "500":
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"error":{"type":"api_error"}}`)
		case "hang":
			<-r.Context().Done()
		case "ok":
			fmt.Fprint(w, okBody(r.URL.Path))
		case "drop":
			// Read the request, then close the connection with no answer.
			hj, _ := w.(http.Hijacker)
			conn, _, _ := hj.Hijack()
			conn.Close()
		}
	}))
	defer srv.Close()
	p := prepProvider(t, srv.URL, nil)
	prep, err := p.PrepareChange(changeRequest())
	if err != nil {
		t.Fatal(err)
	}

	if _, err := p.Send(context.Background(), prep); !errors.Is(err, billing.ErrIndeterminate) {
		t.Fatalf("500: %v", err)
	}
	if c.count() != 1 || string(c.last().body) != string(prep.Body) || c.last().key != prep.Key {
		t.Fatalf("500: %d requests, body %q", c.count(), c.last().body)
	}

	mode.Store("hang")
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	_, err = p.Send(ctx, prep)
	cancel()
	if !errors.Is(err, billing.ErrNoResponse) {
		t.Fatalf("timeout: %v", err)
	}
	if c.count() != 2 || string(c.last().body) != string(prep.Body) {
		t.Fatalf("timeout: %d requests in all", c.count())
	}

	// A connection dropped after the request was written: the transport
	// must not resend it on its own, for any kind. On a pooled, kept-alive
	// connection net/http would: an Idempotency-Key header makes a POST
	// replayable when its body can be rewound, and always when it is empty
	// (Expire). The send before each drop would warm such a connection.
	for name, kind := range allPrepared(t, p) {
		mode.Store("ok")
		if _, err := p.Send(context.Background(), prep); err != nil {
			t.Fatalf("%s: warm the connection: %v", name, err)
		}
		before := c.count()
		mode.Store("drop")
		if _, err := p.Send(context.Background(), kind); !errors.Is(err, billing.ErrNoResponse) {
			t.Fatalf("%s: dropped: %v", name, err)
		}
		if got := c.count() - before; got != 1 {
			t.Errorf("%s: dropped connection: %d requests, want 1 (no transport retry)", name, got)
		}
		if got := c.last(); string(got.body) != string(kind.Body) || got.key != kind.Key {
			t.Errorf("%s: dropped request carried body %q key %q", name, got.body, got.key)
		}
	}
	sent := c.count()

	// A malformed Prepared is never sent.
	for name, bad := range map[string]billing.Prepared{
		"no key":     {Kind: prep.Kind, Method: http.MethodPost, Path: prep.Path, Body: prep.Body},
		"GET":        {Kind: prep.Kind, Method: http.MethodGet, Path: prep.Path, Body: prep.Body, Key: "k"},
		"bad path":   {Kind: prep.Kind, Method: http.MethodPost, Path: "/v1/../x", Body: prep.Body, Key: "k"},
		"other host": {Kind: prep.Kind, Method: http.MethodPost, Path: "//evil.example/v1/x", Body: prep.Body, Key: "k"},
		"no kind":    {Method: http.MethodPost, Path: prep.Path, Body: prep.Body, Key: "k"},
	} {
		if _, err := p.Send(context.Background(), bad); !errors.Is(err, billing.ErrRefused) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if c.count() != sent {
		t.Errorf("a malformed Prepared was sent")
	}
}

func TestOutcomeClasses(t *testing.T) {
	type answer struct {
		status int
		body   string
	}
	cases := []struct {
		name string
		ans  *answer // nil: no answer at all
		want error   // nil: success
	}{
		{"2xx", &answer{200, ""}, nil},
		{"402", &answer{402, `{"error":{"type":"card_error","code":"card_declined"}}`}, billing.ErrPaymentFailed},
		{"card_error on a 400", &answer{400, `{"error":{"type":"card_error"}}`}, billing.ErrPaymentFailed},
		{"409 same key executing", &answer{409, `{"error":{"type":"idempotency_error","code":"idempotency_key_in_use"}}`}, billing.ErrInFlight},
		{"409 key in use, other type", &answer{409, `{"error":{"type":"invalid_request_error","code":"idempotency_key_in_use"}}`}, billing.ErrInFlight},
		{"409 lock on the object", &answer{409, `{"error":{"type":"invalid_request_error","code":"lock_timeout"}}`}, billing.ErrNotExecuted},
		{"409 unexplained", &answer{409, ``}, billing.ErrNotExecuted},
		{"idempotency parameter mismatch", &answer{400, `{"error":{"type":"idempotency_error"}}`}, billing.ErrIdempotencyMismatch},
		{"429", &answer{429, `{"error":{"type":"rate_limit_error"}}`}, billing.ErrNotExecuted},
		{"400", &answer{400, `{"error":{"type":"invalid_request_error","code":"parameter_missing"}}`}, billing.ErrRefused},
		{"404", &answer{404, `{"error":{"type":"invalid_request_error","code":"resource_missing"}}`}, billing.ErrRefused},
		{"500", &answer{500, `{"error":{"type":"api_error"}}`}, billing.ErrIndeterminate},
		{"503", &answer{503, ``}, billing.ErrIndeterminate},
		{"2xx that does not decode", &answer{200, `{"nope":`}, billing.ErrIndeterminate},
		{"transport error", nil, billing.ErrNoResponse},
	}
	classes := []error{billing.ErrPaymentFailed, billing.ErrRefused, billing.ErrNotExecuted, billing.ErrInFlight,
		billing.ErrNoResponse, billing.ErrIndeterminate, billing.ErrIdempotencyMismatch}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.ans == nil {
					hj, _ := w.(http.Hijacker)
					conn, _, _ := hj.Hijack()
					conn.Close()
					return
				}
				body := tc.ans.body
				if tc.ans.status == 200 && body == "" {
					body = okBody(r.URL.Path)
				}
				w.WriteHeader(tc.ans.status)
				fmt.Fprint(w, body)
			}))
			defer srv.Close()
			p := prepProvider(t, srv.URL, nil)
			prep, _ := p.PrepareRenewal("sub_1", true, "key-1")
			res, err := p.Send(context.Background(), prep)
			if tc.want == nil {
				if err != nil || res.Subscription == nil || res.Subscription.ID != "sub_1" {
					t.Fatalf("success: %+v, %v", res, err)
				}
				return
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			for _, other := range classes {
				if other != tc.want && errors.Is(err, other) {
					t.Errorf("err %v is also %v", err, other)
				}
			}
		})
	}
}

// TestTruncated5xxStaysIndeterminate: a 5xx whose body is cut off mid-read
// is still a 5xx. Its outcome is indeterminate (fact 5, Invariant 8), never
// ErrNoResponse, which a caller would resend.
func TestTruncated5xxStaysIndeterminate(t *testing.T) {
	for _, status := range []int{500, 502, 503} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Length", "200")
				w.WriteHeader(status)
				fmt.Fprint(w, `{"error":{"type":"api_e`)
				w.(http.Flusher).Flush()
				panic(http.ErrAbortHandler) // close the connection mid-body
			}))
			defer srv.Close()
			p := prepProvider(t, srv.URL, nil)
			for name, prep := range allPrepared(t, p) {
				_, err := p.Send(context.Background(), prep)
				if !errors.Is(err, billing.ErrIndeterminate) || errors.Is(err, billing.ErrNoResponse) {
					t.Errorf("%s: truncated %d = %v, want ErrIndeterminate only", name, status, err)
				}
			}
		})
	}
	// A transport failure before any status stays ErrNoResponse.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, _ := w.(http.Hijacker)
		conn, _, _ := hj.Hijack()
		conn.Close()
	}))
	defer srv.Close()
	p := prepProvider(t, srv.URL, nil)
	prep, _ := p.PrepareRenewal("sub_1", true, "key-1")
	if _, err := p.Send(context.Background(), prep); !errors.Is(err, billing.ErrNoResponse) {
		t.Fatalf("no answer = %v, want ErrNoResponse", err)
	}
}

func TestReplayedAndProviderTime(t *testing.T) {
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Date", providerDate.Format(http.TimeFormat))
		w.Header().Set("Idempotent-Replayed", "true")
		w.WriteHeader(status)
		if status == http.StatusOK {
			fmt.Fprint(w, okBody(r.URL.Path))
		} else {
			fmt.Fprint(w, `{"error":{"type":"card_error"}}`)
		}
	}))
	defer srv.Close()
	p := prepProvider(t, srv.URL, nil)
	for name, prep := range allPrepared(t, p) {
		res, err := p.Send(context.Background(), prep)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !res.Replayed || !res.ProviderTime.Equal(providerDate) {
			t.Errorf("%s: Replayed %v ProviderTime %v", name, res.Replayed, res.ProviderTime)
		}
		switch name {
		case "customer":
			if res.Customer != "cus_9" {
				t.Errorf("customer = %q", res.Customer)
			}
		case "checkout", "expire":
			if res.Checkout == nil || res.Checkout.IntentID != "ci_1" {
				t.Errorf("%s: checkout = %+v", name, res.Checkout)
			}
		case "change", "renewal":
			if res.Subscription == nil || !res.Subscription.ProviderTime.Equal(providerDate) || res.Subscription.Items[0].ItemID != "si_1" {
				t.Errorf("%s: subscription = %+v", name, res.Subscription)
			}
		}
	}
	status = http.StatusPaymentRequired
	prep, _ := p.PrepareChange(changeRequest())
	res, err := p.Send(context.Background(), prep)
	if !errors.Is(err, billing.ErrPaymentFailed) || !res.Replayed || !res.ProviderTime.Equal(providerDate) {
		t.Errorf("replayed decline: %+v, %v", res, err)
	}
	// A read carries its Date too.
	status = http.StatusOK
	sub, err := p.Subscription(context.Background(), "sub_1")
	if err != nil || !sub.ProviderTime.Equal(providerDate) {
		t.Errorf("read ProviderTime: %+v, %v", sub, err)
	}
}

// recorder is a ClockRecorder on a frozen monotonic clock: Now is exactly
// the last observed Date.
func recorder() *billing.ClockRecorder {
	return &billing.ClockRecorder{Monotonic: func() time.Duration { return 0 }}
}

func TestObserveDateOnEveryResponse(t *testing.T) {
	var answer atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a := answer.Load().(string)
		if a == "hang" {
			<-r.Context().Done()
			return
		}
		w.Header().Set("Date", providerDate.Format(http.TimeFormat))
		switch a {
		case "ok":
			fmt.Fprint(w, okBody("/v1/subscriptions/sub_1"))
		case "404":
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"error":{"type":"invalid_request_error"}}`)
		case "500":
			w.WriteHeader(http.StatusInternalServerError)
		case "empty":
			fmt.Fprint(w, `{"data":[],"has_more":false}`)
		}
	}))
	defer srv.Close()
	p := prepProvider(t, srv.URL, nil)
	prep, _ := p.PrepareRenewal("sub_1", true, "k")
	calls := map[string]func(ctx context.Context){
		"ok":    func(ctx context.Context) { _, _ = p.Subscription(ctx, "sub_1") },
		"404":   func(ctx context.Context) { _, _ = p.Subscription(ctx, "sub_1") },
		"500":   func(ctx context.Context) { _, _ = p.Send(ctx, prep) },
		"empty": func(ctx context.Context) { _, _ = p.LiveSubscriptions(ctx, "cus_1") },
	}
	for name, call := range calls {
		answer.Store(name)
		rec := recorder()
		call(billing.WithClock(context.Background(), rec))
		if now, err := rec.Now(); err != nil || !now.Equal(providerDate) {
			t.Errorf("%s: recorder = %v, %v; want %v", name, now, err, providerDate)
		}
	}
	answer.Store("hang")
	rec := recorder()
	ctx, cancel := context.WithTimeout(billing.WithClock(context.Background(), rec), 100*time.Millisecond)
	_, err := p.Subscription(ctx, "sub_1")
	cancel()
	if err == nil {
		t.Fatal("hung read succeeded")
	}
	if _, err := rec.Now(); !errors.Is(err, billing.ErrNoProviderTime) {
		t.Errorf("a timeout before headers fed the recorder: %v", err)
	}
}

func TestClockProbeIsOnePriceGet(t *testing.T) {
	var c capture
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.add(r)
		w.Header().Set("Date", providerDate.Format(http.TimeFormat))
		fmt.Fprintf(w, `{"id":%q,"livemode":false}`, r.URL.Path[len("/v1/prices/"):])
	}))
	defer srv.Close()
	p := prepProvider(t, srv.URL, func(cfg *ProviderConfig) { cfg.PriceIDs = []string{"price_c", "price_a", "price_b"} })
	rec := recorder()
	if err := p.ClockProbe(billing.WithClock(context.Background(), rec)); err != nil {
		t.Fatal(err)
	}
	if c.count() != 1 || c.last().method != http.MethodGet || c.last().path != "/v1/prices/price_a" {
		t.Fatalf("probe: %d requests, last %+v", c.count(), c.last())
	}
	if now, err := rec.Now(); err != nil || !now.Equal(providerDate) {
		t.Errorf("recorder = %v, %v", now, err)
	}
	// No price configured: an error, and no request.
	none := prepProvider(t, srv.URL, nil)
	if err := none.ClockProbe(context.Background()); err == nil {
		t.Error("probe with no price succeeded")
	}
	if c.count() != 1 {
		t.Errorf("probe with no price made a request")
	}
}

// listServer serves a customer's subscriptions, ascending by id, the way
// Stripe pages: limit, starting_after, has_more.
type listServer struct {
	t       *testing.T
	mu      sync.Mutex
	objects []string // JSON objects with "id"
	ids     []string
	queries []url.Values
}

func (s *listServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := r.URL.Query()
	s.queries = append(s.queries, q)
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 {
		limit = 10
	}
	start := 0
	if after := q.Get("starting_after"); after != "" {
		for i, id := range s.ids {
			if id == after {
				start = i + 1
			}
		}
	}
	stop := min(start+limit, len(s.ids))
	w.Header().Set("Date", providerDate.Format(http.TimeFormat))
	fmt.Fprint(w, `{"data":[`)
	for i := start; i < stop; i++ {
		if i > start {
			fmt.Fprint(w, ",")
		}
		fmt.Fprint(w, s.objects[i])
	}
	fmt.Fprintf(w, `],"has_more":%v}`, stop < len(s.ids))
}

func (s *listServer) addSub(id, status string) {
	s.ids = append(s.ids, id)
	s.objects = append(s.objects, fmt.Sprintf(`{"id":%q,"customer":"cus_1","status":%q,"livemode":false}`, id, status))
}

func (s *listServer) requests() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.queries)
}

func TestLiveSubscriptionsPagesToCompletion(t *testing.T) {
	ls := &listServer{t: t}
	for i := 0; i < 200; i++ {
		ls.addSub(fmt.Sprintf("sub_%04d", i), "canceled")
	}
	ls.addSub("sub_9999", "active")
	srv := httptest.NewServer(ls)
	defer srv.Close()
	ids, err := prepProvider(t, srv.URL, nil).LiveSubscriptions(context.Background(), "cus_1")
	if err != nil || len(ids) != 1 || ids[0] != "sub_9999" {
		t.Fatalf("ids = %v, %v", ids, err)
	}
	if ls.requests() != 3 {
		t.Fatalf("%d requests, want 3", ls.requests())
	}
	for i, q := range ls.queries {
		if q.Get("customer") != "cus_1" || q.Get("status") != "all" || q.Get("limit") != "100" {
			t.Errorf("page %d query %v", i, q)
		}
	}
	if ls.queries[0].Has("starting_after") || ls.queries[1].Get("starting_after") != "sub_0099" || ls.queries[2].Get("starting_after") != "sub_0199" {
		t.Errorf("cursors: %v %v %v", ls.queries[0], ls.queries[1], ls.queries[2])
	}
	// Every live status counts; ended ones do not.
	ls2 := &listServer{t: t}
	for _, st := range []string{"active", "trialing", "past_due", "incomplete", "unpaid", "canceled", "incomplete_expired", "paused"} {
		ls2.addSub("sub_"+st, st)
	}
	srv2 := httptest.NewServer(ls2)
	defer srv2.Close()
	ids, err = prepProvider(t, srv2.URL, nil).LiveSubscriptions(context.Background(), "cus_1")
	if err != nil || len(ids) != 5 {
		t.Errorf("live ids = %v, %v", ids, err)
	}
	if _, err := prepProvider(t, srv2.URL, nil).LiveSubscriptions(context.Background(), "../cus"); err == nil {
		t.Error("bad customer id accepted")
	}
}

func TestLiveSubscriptionsEmptyListIsOneRequest(t *testing.T) {
	ls := &listServer{t: t}
	srv := httptest.NewServer(ls)
	defer srv.Close()
	ids, err := prepProvider(t, srv.URL, nil).LiveSubscriptions(context.Background(), "cus_1")
	if err != nil || len(ids) != 0 || ls.requests() != 1 {
		t.Fatalf("ids = %v, %v after %d requests", ids, err, ls.requests())
	}
}

func TestLiveSubscriptionsIncomplete(t *testing.T) {
	ls := &listServer{t: t}
	for i := 0; i < billing.MaxListPages*100+1; i++ {
		ls.addSub(fmt.Sprintf("sub_%05d", i), "canceled")
	}
	srv := httptest.NewServer(ls)
	defer srv.Close()
	ids, err := prepProvider(t, srv.URL, nil).LiveSubscriptions(context.Background(), "cus_1")
	if !errors.Is(err, billing.ErrIncomplete) || ids != nil {
		t.Fatalf("ids = %v, err = %v; want ErrIncomplete", ids, err)
	}
	if ls.requests() != billing.MaxListPages {
		t.Errorf("%d requests, want %d", ls.requests(), billing.MaxListPages)
	}
	// Exactly ten full pages is complete.
	ls.ids, ls.objects = ls.ids[:billing.MaxListPages*100], ls.objects[:billing.MaxListPages*100]
	ls.queries = nil
	if _, err := prepProvider(t, srv.URL, nil).LiveSubscriptions(context.Background(), "cus_1"); err != nil {
		t.Errorf("ten pages: %v", err)
	}
	// A page that says there is more but holds nothing is broken, not
	// incomplete and not empty.
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":[],"has_more":true}`)
	}))
	defer broken.Close()
	if ids, err := prepProvider(t, broken.URL, nil).LiveSubscriptions(context.Background(), "cus_1"); err == nil || ids != nil {
		t.Errorf("broken pagination: %v, %v", ids, err)
	}
}

func TestCustomerCheckoutsPages(t *testing.T) {
	ls := &listServer{t: t}
	for i := 0; i < 150; i++ {
		id := fmt.Sprintf("cs_%04d", i)
		ls.ids = append(ls.ids, id)
		ls.objects = append(ls.objects, fmt.Sprintf(`{"id":%q,"livemode":false,"status":"expired","customer":"cus_1","expires_at":1793000000,"metadata":{"checkout_intent":"ci_%d"}}`, id, i))
	}
	ls.ids = append(ls.ids, "cs_9999")
	ls.objects = append(ls.objects, `{"id":"cs_9999","livemode":false,"status":"open","url":"https://checkout.stripe.com/c/pay/cs_9999","customer":"cus_1","subscription":null,"expires_at":1793000000,"metadata":{"checkout_intent":"ci_new","purchase":"dp_purchase"}}`)
	srv := httptest.NewServer(ls)
	defer srv.Close()
	after := providerDate.Add(1500 * time.Millisecond)
	got, err := prepProvider(t, srv.URL, nil).CustomerCheckouts(context.Background(), "cus_1", after)
	if err != nil || len(got) != 151 || ls.requests() != 2 {
		t.Fatalf("%d sessions, %v, after %d requests", len(got), err, ls.requests())
	}
	last := got[150]
	want := billing.CheckoutInfo{ID: "cs_9999", URL: "https://checkout.stripe.com/c/pay/cs_9999", Customer: "cus_1", IntentID: "ci_new", Reference: "dp_purchase",
		State: billing.CheckoutOpen, ExpiresAt: time.Unix(1793000000, 0).UTC()}
	if last != want {
		t.Errorf("last = %+v\nwant %+v", last, want)
	}
	if got[0].State != billing.CheckoutExpired {
		t.Errorf("first state %q", got[0].State)
	}
	// Inclusive, to the second: a session created in the same second as
	// createdAfter is listed.
	for i, q := range ls.queries {
		if q.Get("customer") != "cus_1" || q.Get("created[gte]") != strconv.FormatInt(providerDate.Unix()+1, 10) || q.Has("created[gt]") || q.Get("limit") != "100" {
			t.Errorf("page %d query %v", i, q)
		}
	}
	if ls.queries[1].Get("starting_after") != "cs_0099" {
		t.Errorf("cursor %v", ls.queries[1])
	}
}

func TestRenewalInvoiceQuantities(t *testing.T) {
	periodStart := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	ps := periodStart.Unix()
	year := int64(365 * 24 * 3600)
	inv := &listServer{t: t}
	addInv := func(id, reason string, start, end int64) {
		inv.ids = append(inv.ids, id)
		inv.objects = append(inv.objects, fmt.Sprintf(`{"id":%q,"subscription":"sub_1","billing_reason":%q,"status":"paid","period_start":%d,"period_end":%d}`, id, reason, start, end))
	}
	// Stripe's invoice period looks back one period on a renewal: the
	// renewal for the period starting at ps has period_end == ps.
	for i := 0; i < 120; i++ {
		addInv(fmt.Sprintf("in_%04d", i), "subscription_update", ps-100, ps-100)
	}
	addInv("in_create", "subscription_create", ps-year, ps-year)
	addInv("in_next", "subscription_cycle", ps, ps+year) // next year's renewal: period_start == ps, not it
	addInv("in_cycle", "subscription_cycle", ps-year, ps)
	lines := &listServer{t: t}
	addLine := func(id, price string, qty int64, typ string, proration bool) {
		lines.ids = append(lines.ids, id)
		lines.objects = append(lines.objects, fmt.Sprintf(`{"id":%q,"type":%q,"proration":%v,"quantity":%d,"price":{"id":%q}}`, id, typ, proration, qty, price))
	}
	for i := 0; i < 100; i++ {
		price := "price_a"
		if i == 0 {
			price = "price_p"
		}
		addLine(fmt.Sprintf("il_%04d", i), price, 1, "subscription", false)
	}
	addLine("il_0100", "price_a", 2, "subscription", false)
	addLine("il_0101", "price_a", 5, "subscription", true) // a proration line is not the renewal's quantity
	addLine("il_0102", "price_x", 1, "invoiceitem", false)
	var invoicePaths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/invoices":
			invoicePaths = append(invoicePaths, r.URL.RawQuery)
			if r.URL.Query().Get("subscription") != "sub_1" || r.URL.Query().Has("status") {
				t.Errorf("invoice query %q", r.URL.RawQuery)
			}
			inv.ServeHTTP(w, r)
		case "/v1/invoices/in_cycle/lines":
			lines.ServeHTTP(w, r)
		default:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"error":{"type":"invalid_request_error"}}`)
		}
	}))
	defer srv.Close()
	p := prepProvider(t, srv.URL, nil)
	got, err := p.RenewalInvoice(context.Background(), "sub_1", periodStart)
	if err != nil {
		t.Fatal(err)
	}
	if got.Invoice != "in_cycle" || !got.PeriodStart.Equal(periodStart) || len(got.ByPrice) != 2 || got.ByPrice["price_p"] != 1 || got.ByPrice["price_a"] != 101 {
		t.Errorf("got %+v", got)
	}
	if inv.requests() != 2 || lines.requests() != 2 {
		t.Errorf("%d invoice pages, %d line pages; want 2 and 2", inv.requests(), lines.requests())
	}
	if _, err := p.RenewalInvoice(context.Background(), "sub_1", periodStart.Add(time.Hour)); !errors.Is(err, billing.ErrNotFound) {
		t.Errorf("no such renewal: %v", err)
	}
	if _, err := p.RenewalInvoice(context.Background(), "../sub", periodStart); err == nil {
		t.Error("bad subscription id accepted")
	}
}

func TestCollectingOf(t *testing.T) {
	cases := []struct {
		status, invoice string
		pending, want   bool
	}{
		{"active", "paid", false, false},
		{"active", "", false, false},
		{"active", "open", false, true},
		{"active", "draft", false, false},
		{"active", "paid", true, true},
		{"past_due", "paid", false, true},
		{"unpaid", "", false, true},
		{"incomplete", "open", false, true},
		{"trialing", "paid", false, false},
		{"canceled", "open", false, false},
		{"incomplete_expired", "open", false, false},
	}
	for _, tc := range cases {
		if got := collectingOf(tc.status, tc.invoice, tc.pending); got != tc.want {
			t.Errorf("collectingOf(%q, %q, %v) = %v, want %v", tc.status, tc.invoice, tc.pending, got, tc.want)
		}
	}
	// End to end: the read expands latest_invoice and discounts, and maps
	// pending_update.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query()["expand[]"]; len(got) != 2 || got[0] != "latest_invoice" || got[1] != "discounts" {
			t.Errorf("read query %q", r.URL.RawQuery)
		}
		fmt.Fprint(w, `{"id":"sub_1","customer":"cus_1","status":"active","livemode":false,"currency":"usd",
 "pending_update":{"expires_at":1793000000},"latest_invoice":{"id":"in_1","status":"open"},
 "items":{"has_more":false,"data":[{"id":"si_1","quantity":1,"price":{"id":"price_p","currency":"usd"}}]}}`)
	}))
	defer srv.Close()
	sub, err := prepProvider(t, srv.URL, nil).Subscription(context.Background(), "sub_1")
	if err != nil || !sub.Collecting || !sub.PendingUpdate || !sub.PendingExpires.Equal(time.Unix(1793000000, 0).UTC()) {
		t.Errorf("sub = %+v, %v", sub, err)
	}
}

func TestPrepareCheckoutRefuses(t *testing.T) {
	p := prepProvider(t, "http://127.0.0.1:1", nil)
	cases := map[string]func(r *billing.CheckoutRequest){
		"no items":            func(r *billing.CheckoutRequest) { r.Items = nil },
		"zero quantity":       func(r *billing.CheckoutRequest) { r.Items[0].Quantity = 0 },
		"bad price id":        func(r *billing.CheckoutRequest) { r.Items[0].PriceID = "price p" },
		"no success url":      func(r *billing.CheckoutRequest) { r.SuccessURL = "" },
		"no cancel url":       func(r *billing.CheckoutRequest) { r.CancelURL = "" },
		"no account":          func(r *billing.CheckoutRequest) { r.AccountSqid = "" },
		"no intent":           func(r *billing.CheckoutRequest) { r.IntentID = "" },
		"bad intent":          func(r *billing.CheckoutRequest) { r.IntentID = "ci/1" },
		"no book":             func(r *billing.CheckoutRequest) { r.Book = "" },
		"upper-case currency": func(r *billing.CheckoutRequest) { r.Currency = "USD" },
		"no customer":         func(r *billing.CheckoutRequest) { r.Customer = "" },
		"bad customer":        func(r *billing.CheckoutRequest) { r.Customer = "../cus" },
		"bad coupon":          func(r *billing.CheckoutRequest) { r.Coupon = "house/100" },
	}
	for name, edit := range cases {
		r := checkoutRequest()
		r.Items = append([]billing.CheckoutItem(nil), r.Items...)
		edit(&r)
		if _, err := p.PrepareCheckout(r); err == nil {
			t.Errorf("%s: prepared", name)
		}
	}
}

// A Checkout answer that is not a fixed-currency session on Stripe's own
// host is not the session asked for: indeterminate, never handed on.
func TestSendCheckoutAnswerIsTheSessionAskedFor(t *testing.T) {
	cases := map[string]string{
		"other currency":   `{"id":"cs_9","livemode":false,"status":"open","url":"https://checkout.stripe.com/c/pay/cs_9","currency":"eur"}`,
		"no currency":      `{"id":"cs_9","livemode":false,"status":"open","url":"https://checkout.stripe.com/c/pay/cs_9"}`,
		"adaptive pricing": `{"id":"cs_9","livemode":false,"status":"open","url":"https://checkout.stripe.com/c/pay/cs_9","currency":"usd","adaptive_pricing":{"enabled":true}}`,
		"converted":        `{"id":"cs_9","livemode":false,"status":"open","url":"https://checkout.stripe.com/c/pay/cs_9","currency":"usd","currency_conversion":{"source_currency":"eur"}}`,
		"other host":       `{"id":"cs_9","livemode":false,"status":"open","url":"https://checkout.example.com/c/pay/cs_9","currency":"usd"}`,
	}
	for name, body := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) }))
		p := prepProvider(t, srv.URL, nil)
		prep, _ := p.PrepareCheckout(checkoutRequest())
		res, err := p.Send(context.Background(), prep)
		if !errors.Is(err, billing.ErrIndeterminate) || res.Checkout != nil {
			t.Errorf("%s: %+v, %v", name, res.Checkout, err)
		}
		srv.Close()
	}
}
