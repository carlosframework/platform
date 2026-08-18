package console

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

// fakeStripe is a fake api.stripe.com for the thin client. It records
// every form POST and serves canned sessions/subscriptions; tests mutate
// the exported fields directly between requests.
type fakeStripe struct {
	t   *testing.T
	srv *httptest.Server

	mu        sync.Mutex
	forms     map[string][]url.Values   // path -> recorded POST forms
	queries   map[string][]url.Values   // path -> recorded GET/DELETE query params
	sessions  map[string]map[string]any // checkout session id -> JSON object
	subs      []map[string]any          // list response, served in insertion order
	pageSize  int                       // 0 = everything in one page
	cancelled []string                  // DELETE /v1/subscriptions/{id} ids
	failWith  int                       // if non-zero, every request returns this status
}

func newFakeStripe(t *testing.T) *fakeStripe {
	f := &fakeStripe{t: t, forms: map[string][]url.Values{}, queries: map[string][]url.Values{}, sessions: map[string]map[string]any{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/checkout/sessions", func(w http.ResponseWriter, r *http.Request) {
		f.record(r)
		if f.fail(w) {
			return
		}
		writeStripeJSON(w, map[string]any{"id": "cs_1", "url": f.srv.URL + "/pay/cs_1"})
	})
	mux.HandleFunc("GET /v1/checkout/sessions/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.recordQuery(r)
		if f.fail(w) {
			return
		}
		f.mu.Lock()
		sess, ok := f.sessions[r.PathValue("id")]
		f.mu.Unlock()
		if !ok {
			stripeError(w, 404, "No such checkout session")
			return
		}
		writeStripeJSON(w, sess)
	})
	mux.HandleFunc("POST /v1/billing_portal/sessions", func(w http.ResponseWriter, r *http.Request) {
		f.record(r)
		if f.fail(w) {
			return
		}
		writeStripeJSON(w, map[string]any{"url": f.srv.URL + "/portal"})
	})
	mux.HandleFunc("GET /v1/subscriptions", func(w http.ResponseWriter, r *http.Request) {
		f.recordQuery(r)
		if f.fail(w) {
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		start := 0
		if after := r.URL.Query().Get("starting_after"); after != "" {
			for i, s := range f.subs {
				if s["id"] == after {
					start = i + 1
				}
			}
		}
		end, more := len(f.subs), false
		if f.pageSize > 0 && start+f.pageSize < end {
			end, more = start+f.pageSize, true
		}
		writeStripeJSON(w, map[string]any{"data": f.subs[start:end], "has_more": more})
	})
	mux.HandleFunc("POST /v1/subscription_items/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.record(r)
		if f.fail(w) {
			return
		}
		writeStripeJSON(w, map[string]any{"id": r.PathValue("id")})
	})
	mux.HandleFunc("DELETE /v1/subscriptions/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.recordQuery(r)
		if f.fail(w) {
			return
		}
		f.mu.Lock()
		f.cancelled = append(f.cancelled, r.PathValue("id"))
		f.mu.Unlock()
		writeStripeJSON(w, map[string]any{"id": r.PathValue("id"), "status": "canceled"})
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeStripe) record(r *http.Request) {
	if got := r.Header.Get("Authorization"); !strings.HasPrefix(got, "Bearer sk_") {
		f.t.Errorf("stripe auth header = %q, want Bearer sk_…", got)
	}
	_ = r.ParseForm()
	f.mu.Lock()
	f.forms[r.URL.Path] = append(f.forms[r.URL.Path], r.PostForm)
	f.mu.Unlock()
}
func (f *fakeStripe) recordQuery(r *http.Request) {
	f.mu.Lock()
	f.queries[r.URL.Path] = append(f.queries[r.URL.Path], r.URL.Query())
	f.mu.Unlock()
}
func (f *fakeStripe) fail(w http.ResponseWriter) bool {
	if f.failWith == 0 {
		return false
	}
	stripeError(w, f.failWith, "the machine is on fire")
	return true
}
func stripeError(w http.ResponseWriter, code int, msg string) {
	w.WriteHeader(code)
	writeJSONBody(w, map[string]any{"error": map[string]any{"message": msg}})
}

func writeStripeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	writeJSONBody(w, v)
}
func writeJSONBody(w http.ResponseWriter, v any) {
	_ = json.NewEncoder(w).Encode(v)
}

// fakeSession builds a Checkout Session in Stripe's wire shape with the
// subscription EXPANDED — an object, not a bare id — because
// GetCheckoutSession always asks for expand[]=subscription. Pass subID ""
// for a session that created no subscription.
func fakeSession(id, sqid, customer, subID, subStatus string) map[string]any {
	m := map[string]any{
		"id": id, "status": "complete", "client_reference_id": sqid, "customer": customer,
	}
	if subID != "" {
		m["subscription"] = map[string]any{"id": subID, "status": subStatus}
	}
	return m
}

// fakeSub builds a list entry in Stripe's wire shape.
func fakeSub(id, status, customer, sqid, itemID string, qty, created int64) map[string]any {
	m := map[string]any{
		"id": id, "status": status, "created": created, "customer": customer,
		"metadata": map[string]any{},
		"items":    map[string]any{"data": []any{}},
	}
	if sqid != "" {
		m["metadata"] = map[string]any{"account_sqid": sqid}
	}
	if itemID != "" {
		m["items"] = map[string]any{"data": []any{map[string]any{"id": itemID, "quantity": qty}}}
	}
	return m
}

func TestStripeCheckoutSessionForm(t *testing.T) {
	f := newFakeStripe(t)
	c := newStripeClient("sk_test_123", f.srv.URL)

	url1, err := c.CreateCheckoutSession(context.Background(), checkoutParams{
		Price:         "price_1",
		Quantity:      "3",
		Sqid:          "bab",
		Customer:      "cus_1",
		CustomerEmail: "should-be-ignored@example.com",
		SuccessURL:    "https://example.com/success",
		CancelURL:     "https://example.com/cancel",
	})
	if err != nil {
		t.Fatalf("CreateCheckoutSession: %v", err)
	}
	if url1 != f.srv.URL+"/pay/cs_1" {
		t.Errorf("redirectURL = %q, want %q", url1, f.srv.URL+"/pay/cs_1")
	}

	f.mu.Lock()
	forms := f.forms["/v1/checkout/sessions"]
	f.mu.Unlock()
	if len(forms) != 1 {
		t.Fatalf("recorded %d forms, want 1", len(forms))
	}
	form := forms[0]
	want := map[string]string{
		"mode":                    "subscription",
		"line_items[0][price]":    "price_1",
		"line_items[0][quantity]": "3",
		"client_reference_id":     "bab",
		"subscription_data[metadata][account_sqid]": "bab",
		"automatic_tax[enabled]":                    "true",
		"success_url":                               "https://example.com/success",
		"cancel_url":                                "https://example.com/cancel",
		"customer":                                  "cus_1",
	}
	for k, v := range want {
		if got := form.Get(k); got != v {
			t.Errorf("form[%q] = %q, want %q", k, got, v)
		}
	}
	if form.Has("customer_email") {
		t.Errorf("form has customer_email = %q, want absent when Customer set", form.Get("customer_email"))
	}

	// Second call, no Customer: expect customer_email set, no customer.
	_, err = c.CreateCheckoutSession(context.Background(), checkoutParams{
		Price:         "price_1",
		Quantity:      "1",
		Sqid:          "bab",
		CustomerEmail: "member@example.com",
		SuccessURL:    "https://example.com/success",
		CancelURL:     "https://example.com/cancel",
	})
	if err != nil {
		t.Fatalf("CreateCheckoutSession (email): %v", err)
	}
	f.mu.Lock()
	forms = f.forms["/v1/checkout/sessions"]
	f.mu.Unlock()
	if len(forms) != 2 {
		t.Fatalf("recorded %d forms, want 2", len(forms))
	}
	form2 := forms[1]
	if got := form2.Get("customer_email"); got != "member@example.com" {
		t.Errorf("form2[customer_email] = %q, want member@example.com", got)
	}
	if form2.Has("customer") {
		t.Errorf("form2 has customer = %q, want absent when Customer empty", form2.Get("customer"))
	}
}

func TestStripeGetCheckoutSession(t *testing.T) {
	f := newFakeStripe(t)
	f.sessions["cs_9"] = fakeSession("cs_9", "bab", "cus_9", "sub_9", "active")
	f.sessions["cs_free"] = fakeSession("cs_free", "bab", "cus_9", "", "")
	c := newStripeClient("sk_test_123", f.srv.URL)

	sess, err := c.GetCheckoutSession(context.Background(), "cs_9")
	if err != nil {
		t.Fatalf("GetCheckoutSession: %v", err)
	}
	want := stripeCheckoutSession{
		ID:                 "cs_9",
		Status:             "complete",
		ClientReferenceID:  "bab",
		Customer:           "cus_9",
		Subscription:       "sub_9",
		SubscriptionStatus: "active",
	}
	if sess != want {
		t.Errorf("session = %+v, want %+v", sess, want)
	}
	// The subscription must be ASKED for as an object: without expand[],
	// Stripe answers with a bare id string and the status — the thing the
	// liveness guard turns on — would never arrive.
	f.mu.Lock()
	queries := f.queries["/v1/checkout/sessions/cs_9"]
	f.mu.Unlock()
	if len(queries) != 1 {
		t.Fatalf("recorded %d session fetches, want 1", len(queries))
	}
	if got := queries[0]["expand[]"]; len(got) != 1 || got[0] != "subscription" {
		t.Errorf("expand[] = %v, want [subscription]", got)
	}

	// A session that created no subscription decodes to empty, not an error.
	if sess, err := c.GetCheckoutSession(context.Background(), "cs_free"); err != nil ||
		sess.Subscription != "" || sess.SubscriptionStatus != "" {
		t.Errorf("subscription-less session = %+v/%v, want empty subscription fields and no error", sess, err)
	}

	_, err = c.GetCheckoutSession(context.Background(), "cs_missing")
	if err == nil || !strings.Contains(err.Error(), "No such checkout session") {
		t.Errorf("err = %v, want containing %q", err, "No such checkout session")
	}
}

func TestStripePortalSessionForm(t *testing.T) {
	f := newFakeStripe(t)
	c := newStripeClient("sk_test_123", f.srv.URL)

	got, err := c.CreatePortalSession(context.Background(), "cus_1", "https://example.com/account")
	if err != nil {
		t.Fatalf("CreatePortalSession: %v", err)
	}
	if got != f.srv.URL+"/portal" {
		t.Errorf("redirectURL = %q, want %q", got, f.srv.URL+"/portal")
	}

	f.mu.Lock()
	forms := f.forms["/v1/billing_portal/sessions"]
	f.mu.Unlock()
	if len(forms) != 1 {
		t.Fatalf("recorded %d forms, want 1", len(forms))
	}
	if got := forms[0].Get("customer"); got != "cus_1" {
		t.Errorf("form[customer] = %q, want cus_1", got)
	}
	if got := forms[0].Get("return_url"); got != "https://example.com/account" {
		t.Errorf("form[return_url] = %q, want https://example.com/account", got)
	}
}

func TestStripeListSubscriptionsPaginates(t *testing.T) {
	f := newFakeStripe(t)
	f.subs = []map[string]any{
		fakeSub("sub_1", "active", "cus_1", "bab", "si_1", 2, 1000),
		fakeSub("sub_2", "trialing", "cus_2", "", "", 0, 2000),
		fakeSub("sub_3", "canceled", "cus_3", "bac", "si_3", 5, 3000),
	}
	f.pageSize = 2
	c := newStripeClient("sk_test_123", f.srv.URL)

	subs, err := c.ListSubscriptions(context.Background())
	if err != nil {
		t.Fatalf("ListSubscriptions: %v", err)
	}
	if len(subs) != 3 {
		t.Fatalf("len(subs) = %d, want 3", len(subs))
	}
	want := []stripeSubscription{
		{ID: "sub_1", Status: "active", Customer: "cus_1", Created: 1000, AccountSqid: "bab", ItemID: "si_1", Quantity: 2},
		{ID: "sub_2", Status: "trialing", Customer: "cus_2", Created: 2000, AccountSqid: "", ItemID: "", Quantity: 0},
		{ID: "sub_3", Status: "canceled", Customer: "cus_3", Created: 3000, AccountSqid: "bac", ItemID: "si_3", Quantity: 5},
	}
	for i, w := range want {
		if subs[i] != w {
			t.Errorf("subs[%d] = %+v, want %+v", i, subs[i], w)
		}
	}

	f.mu.Lock()
	queries := f.queries["/v1/subscriptions"]
	f.mu.Unlock()
	if len(queries) == 0 {
		t.Fatal("no /v1/subscriptions requests recorded")
	}
	for i, q := range queries {
		if got := q.Get("status"); got != "all" {
			t.Errorf("query[%d][status] = %q, want all", i, got)
		}
	}
}

func TestStripeSetQuantityForm(t *testing.T) {
	f := newFakeStripe(t)
	c := newStripeClient("sk_test_123", f.srv.URL)

	if err := c.SetSubscriptionQuantity(context.Background(), "si_1", 4); err != nil {
		t.Fatalf("SetSubscriptionQuantity: %v", err)
	}

	f.mu.Lock()
	forms := f.forms["/v1/subscription_items/si_1"]
	f.mu.Unlock()
	if len(forms) != 1 {
		t.Fatalf("recorded %d forms, want 1", len(forms))
	}
	if got := forms[0].Get("quantity"); got != "4" {
		t.Errorf("form[quantity] = %q, want 4", got)
	}
	if got := forms[0].Get("proration_behavior"); got != "none" {
		t.Errorf("form[proration_behavior] = %q, want none", got)
	}
}

func TestStripeCancel(t *testing.T) {
	f := newFakeStripe(t)
	c := newStripeClient("sk_test_123", f.srv.URL)

	if err := c.CancelSubscription(context.Background(), "sub_1"); err != nil {
		t.Fatalf("CancelSubscription: %v", err)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.cancelled) != 1 || f.cancelled[0] != "sub_1" {
		t.Errorf("cancelled = %v, want [sub_1]", f.cancelled)
	}
}

func TestStripeErrorSurfacesMessageNotKey(t *testing.T) {
	f := newFakeStripe(t)
	f.failWith = 402
	c := newStripeClient("sk_test_123", f.srv.URL)

	_, err := c.CreatePortalSession(context.Background(), "cus_1", "https://example.com/account")
	if err == nil {
		t.Fatal("err = nil, want error")
	}
	if !strings.Contains(err.Error(), "the machine is on fire") {
		t.Errorf("err = %v, want containing %q", err, "the machine is on fire")
	}
	if strings.Contains(err.Error(), "sk_test_123") {
		t.Errorf("err = %v, must not contain the secret key", err)
	}
}

func TestStripeLiveLapsed(t *testing.T) {
	live := []string{"active", "trialing", "past_due"}
	for _, s := range live {
		if !stripeLive(s) {
			t.Errorf("stripeLive(%q) = false, want true", s)
		}
		if stripeLapsed(s) {
			t.Errorf("stripeLapsed(%q) = true, want false", s)
		}
	}
	lapsed := []string{"canceled", "unpaid", "incomplete_expired"}
	for _, s := range lapsed {
		if !stripeLapsed(s) {
			t.Errorf("stripeLapsed(%q) = false, want true", s)
		}
		if stripeLive(s) {
			t.Errorf("stripeLive(%q) = true, want false", s)
		}
	}
	neither := []string{"incomplete", "paused", ""}
	for _, s := range neither {
		if stripeLive(s) {
			t.Errorf("stripeLive(%q) = true, want false", s)
		}
		if stripeLapsed(s) {
			t.Errorf("stripeLapsed(%q) = true, want false", s)
		}
	}
}
