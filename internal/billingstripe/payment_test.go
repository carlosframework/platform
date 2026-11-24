package billingstripe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

func paymentRequest() billing.PaymentCheckoutRequest {
	return billing.PaymentCheckoutRequest{AccountSqid: "bab", Customer: "cus_1", Currency: "eur", Amount: 1500,
		Description: "example.com", Reference: "purchase_1", SuccessURL: "https://console.example.com/done", CancelURL: "https://console.example.com/cancel",
		ExpiresAt: providerDate.Add(time.Hour), Key: "payment-key"}
}

func paymentSessionJSON(status, intentStatus string) string {
	var pi any
	if intentStatus != "" {
		pi = map[string]any{"id": "pi_1", "status": intentStatus, "amount": 1845, "currency": "eur"}
	}
	b, _ := json.Marshal(map[string]any{"id": "cs_1", "mode": "payment", "livemode": false, "status": status,
		"url": "https://checkout.stripe.com/c/pay/cs_1", "currency": "eur", "amount_subtotal": 1500, "amount_total": 1845, "payment_intent": pi})
	return string(b)
}

func TestPaymentCheckoutForm(t *testing.T) {
	var cap capture
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cap.add(r)
		fmt.Fprint(w, paymentSessionJSON("open", ""))
	}))
	defer srv.Close()
	p := prepProvider(t, srv.URL, nil)
	req := paymentRequest()
	prep, err := p.PreparePaymentCheckout(req)
	if err != nil {
		t.Fatal(err)
	}
	if cap.count() != 0 {
		t.Fatal("Prepare made a request")
	}
	want := url.Values{
		"mode": {"payment"}, "payment_intent_data[capture_method]": {"manual"},
		"payment_intent_data[setup_future_usage]":           {"off_session"},
		"saved_payment_method_options[payment_method_save]": {"enabled"},
		"line_items[0][price_data][currency]":               {"eur"}, "line_items[0][price_data][unit_amount]": {"1500"},
		"line_items[0][price_data][product_data][name]": {"example.com"}, "line_items[0][price_data][tax_behavior]": {"exclusive"},
		"line_items[0][quantity]": {"1"}, "automatic_tax[enabled]": {"true"}, "customer": {"cus_1"},
		"expires_at": {strconv.FormatInt(req.ExpiresAt.Unix(), 10)}, "metadata[account]": {"bab"}, "metadata[purchase]": {"purchase_1"},
		"success_url": {req.SuccessURL}, "cancel_url": {req.CancelURL},
	}
	got, err := url.ParseQuery(string(prep.Body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range want {
		if !reflect.DeepEqual(got[k], v) {
			t.Errorf("form field %s differs", k)
		}
	}
	if got.Get("adaptive_pricing[enabled]") != "false" || got.Get("customer_update[address]") != "auto" {
		t.Error("fixed pricing or tax address collection missing")
	}
	res, err := p.Send(context.Background(), prep)
	if err != nil {
		t.Fatal(err)
	}
	sent := cap.last()
	if sent.method != "POST" || sent.path != "/v1/checkout/sessions" || sent.key != req.Key || string(sent.body) != string(prep.Body) {
		t.Fatal("Send changed request")
	}
	if res.Payment == nil || res.Payment.SessionID != "cs_1" || res.Payment.Authorised || res.Payment.Amount != 1500 || res.Payment.AmountTotal != 1845 || res.Payment.Currency != "eur" {
		t.Fatalf("payment: %+v", res.Payment)
	}
}

func TestPaymentCheckoutAuthorised(t *testing.T) {
	for _, tc := range []struct {
		session, intent string
		want            bool
	}{
		{"complete", "requires_capture", true}, {"complete", "requires_payment_method", false}, {"open", "requires_capture", false},
		{"complete", "processing", false}, {"complete", "succeeded", false}, {"complete", "canceled", false}, {"expired", "", false},
	} {
		t.Run(tc.session+"_"+tc.intent, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != "/v1/checkout/sessions/cs_1" || r.URL.Query().Get("expand[]") != "payment_intent" {
					t.Error("wrong payment read")
				}
				fmt.Fprint(w, paymentSessionJSON(tc.session, tc.intent))
			}))
			defer srv.Close()
			p := prepProvider(t, srv.URL, nil)
			info, err := p.PaymentCheckout(context.Background(), "cs_1")
			if err != nil {
				t.Fatal(err)
			}
			if info.Authorised != tc.want || info.Status != tc.session || info.IntentStatus != tc.intent {
				t.Fatalf("payment: %+v", info)
			}
			if tc.intent != "" && info.PaymentIntent != "pi_1" {
				t.Error("missing payment intent")
			}
		})
	}
}

func TestCaptureAndCancelUseIdempotencyKey(t *testing.T) {
	for _, op := range []string{"capture", "cancel"} {
		t.Run(op, func(t *testing.T) {
			var cap capture
			status := "succeeded"
			if op == "cancel" {
				status = "canceled"
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				cap.add(r)
				fmt.Fprintf(w, `{"id":"pi_1","status":%q,"amount":1845,"currency":"eur"}`, status)
			}))
			defer srv.Close()
			p := prepProvider(t, srv.URL, nil)
			prepare := p.PrepareCapture
			if op == "cancel" {
				prepare = p.PrepareCancelPayment
			}
			prep, err := prepare("pi_1", "operation-key")
			if err != nil {
				t.Fatal(err)
			}
			if cap.count() != 0 {
				t.Fatal("Prepare made a request")
			}
			res, err := p.Send(context.Background(), prep)
			if err != nil {
				t.Fatal(err)
			}
			sent := cap.last()
			if sent.method != "POST" || sent.path != "/v1/payment_intents/pi_1/"+op || sent.key != "operation-key" || len(sent.body) != 0 {
				t.Fatal("wrong keyed payment operation")
			}
			if res.Payment == nil || res.Payment.PaymentIntent != "pi_1" || res.Payment.Status != "" || res.Payment.IntentStatus != status || res.Payment.Authorised || res.Payment.Amount != 0 || res.Payment.AmountTotal != 1845 {
				t.Fatalf("payment: %+v", res.Payment)
			}
		})
	}
}

func TestCaptureLostAnswerIsIndeterminate(t *testing.T) {
	var cap capture
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cap.add(r)
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		conn.Close()
	}))
	defer srv.Close()
	p := prepProvider(t, srv.URL, nil)
	prep, err := p.PrepareCapture("pi_1", "capture-key")
	if err != nil {
		t.Fatal(err)
	}
	res, err := p.Send(context.Background(), prep)
	if !errors.Is(err, billing.ErrNoResponse) && !errors.Is(err, billing.ErrIndeterminate) {
		t.Fatalf("lost answer: %v", err)
	}
	if res.Payment != nil || cap.count() != 1 {
		t.Fatal("lost answer returned success or retried")
	}
}

func TestPaymentRefusesInvalidInputs(t *testing.T) {
	p := prepProvider(t, "http://127.0.0.1:1", nil)
	for _, edit := range []func(*billing.PaymentCheckoutRequest){
		func(r *billing.PaymentCheckoutRequest) { r.Customer = "../bad" }, func(r *billing.PaymentCheckoutRequest) { r.AccountSqid = "" },
		func(r *billing.PaymentCheckoutRequest) { r.Currency = "EUR" }, func(r *billing.PaymentCheckoutRequest) { r.Amount = 0 },
		func(r *billing.PaymentCheckoutRequest) { r.Description = "" }, func(r *billing.PaymentCheckoutRequest) { r.Reference = "" },
		func(r *billing.PaymentCheckoutRequest) { r.SuccessURL = "" }, func(r *billing.PaymentCheckoutRequest) { r.CancelURL = "" },
		func(r *billing.PaymentCheckoutRequest) { r.ExpiresAt = time.Time{} }, func(r *billing.PaymentCheckoutRequest) { r.Key = "" },
	} {
		req := paymentRequest()
		edit(&req)
		if _, err := p.PreparePaymentCheckout(req); err == nil {
			t.Error("invalid request accepted")
		}
	}
	for _, prepare := range []func(string, string) (billing.Prepared, error){p.PrepareCapture, p.PrepareCancelPayment} {
		if _, err := prepare("../bad", "key"); err == nil {
			t.Error("invalid intent accepted")
		}
		if _, err := prepare("pi_1", ""); err == nil {
			t.Error("empty key accepted")
		}
	}
	if _, err := p.PaymentCheckout(context.Background(), "../bad"); err == nil {
		t.Error("invalid session accepted")
	}
}

func TestPaymentFormattingRedactsKeys(t *testing.T) {
	req := paymentRequest()
	req.Key = "secret-idempotency-canary"
	p := prepProvider(t, "http://127.0.0.1:1", nil)
	prep, err := p.PreparePaymentCheckout(req)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []any{req, &req, prep, &prep, p, p.client} {
		for _, format := range []string{"%v", "%+v", "%#v"} {
			s := fmt.Sprintf(format, v)
			for _, secret := range []string{req.Key, "rk_test_abc", "whsec_primary"} {
				if strings.Contains(s, secret) {
					t.Fatal("formatted value contains a key or secret")
				}
			}
		}
	}
}

func TestPaymentWriteOutcomes(t *testing.T) {
	for _, op := range []string{"checkout", "capture", "cancel"} {
		t.Run(op, func(t *testing.T) {
			for _, tc := range []struct {
				name   string
				status int
				body   string
				want   error
			}{
				{"declined", 402, `{"error":{"type":"card_error"}}`, billing.ErrPaymentFailed},
				{"in_flight", 409, `{"error":{"code":"idempotency_key_in_use"}}`, billing.ErrInFlight},
				{"rate_limit", 429, `{}`, billing.ErrNotExecuted},
				{"refused", 400, `{}`, billing.ErrRefused},
				{"mismatch", 400, `{"error":{"type":"idempotency_error"}}`, billing.ErrIdempotencyMismatch},
				{"server_error", 500, `{}`, billing.ErrIndeterminate},
				{"null", 200, `null`, billing.ErrIndeterminate},
				{"empty", 200, `{}`, billing.ErrIndeterminate},
				{"malformed", 200, `{"secret":`, billing.ErrIndeterminate},
				{"wrong_intent", 200, `{"id":"pi_wrong","status":"succeeded","amount":1845,"currency":"eur"}`, billing.ErrIndeterminate},
				{"not_settled", 200, `{"id":"pi_1","status":"requires_capture","amount":1845,"currency":"eur"}`, billing.ErrIndeterminate},
			} {
				t.Run(tc.name, func(t *testing.T) {
					srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						w.Header().Set("Idempotent-Replayed", "true")
						w.Header().Set("Date", providerDate.Format(http.TimeFormat))
						w.WriteHeader(tc.status)
						fmt.Fprint(w, tc.body)
					}))
					defer srv.Close()
					p := prepProvider(t, srv.URL, nil)
					var prep billing.Prepared
					var err error
					switch op {
					case "checkout":
						prep, err = p.PreparePaymentCheckout(paymentRequest())
					case "capture":
						prep, err = p.PrepareCapture("pi_1", "key")
					case "cancel":
						prep, err = p.PrepareCancelPayment("pi_1", "key")
					}
					if err != nil {
						t.Fatal(err)
					}
					res, err := p.Send(context.Background(), prep)
					if !errors.Is(err, tc.want) || res.Payment != nil || !res.Replayed || !res.ProviderTime.Equal(providerDate) {
						t.Fatalf("result %+v, error %v", res, err)
					}
				})
			}
		})
	}
}

func TestPaymentCheckoutRejectsUntrustedResponse(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(map[string]any)
	}{
		{"wrong_session", func(s map[string]any) { s["id"] = "cs_other" }},
		{"wrong_mode", func(s map[string]any) { s["mode"] = "subscription" }},
		{"missing_amount", func(s map[string]any) { delete(s, "amount_subtotal") }},
		{"missing_total", func(s map[string]any) { delete(s, "amount_total") }},
		{"wrong_total", func(s map[string]any) { s["amount_total"] = 1 }},
		{"missing_livemode", func(s map[string]any) { delete(s, "livemode") }},
		{"bad_status", func(s map[string]any) { s["status"] = "unknown" }},
		{"bad_redirect", func(s map[string]any) { s["url"] = "https://attacker.example/c" }},
		{"unexpanded_intent", func(s map[string]any) { s["payment_intent"] = "pi_1" }},
		{"missing_intent", func(s map[string]any) { s["payment_intent"] = nil }},
		{"wrong_intent_amount", func(s map[string]any) { s["payment_intent"].(map[string]any)["amount"] = 1500 }},
		{"wrong_intent_currency", func(s map[string]any) { s["payment_intent"].(map[string]any)["currency"] = "usd" }},
		{"adaptive_pricing", func(s map[string]any) { s["adaptive_pricing"] = map[string]any{"enabled": true} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var s map[string]any
			if err := json.Unmarshal([]byte(paymentSessionJSON("complete", "requires_capture")), &s); err != nil {
				t.Fatal(err)
			}
			tc.edit(s)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { json.NewEncoder(w).Encode(s) }))
			defer srv.Close()
			p := prepProvider(t, srv.URL, nil)
			info, err := p.PaymentCheckout(context.Background(), "cs_1")
			if err == nil || info.Authorised {
				t.Fatalf("accepted untrusted response: %+v", info)
			}
		})
	}
}

func TestPaymentCheckoutNotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"error":{"code":"resource_missing"}}`)
	}))
	defer srv.Close()
	p := prepProvider(t, srv.URL, nil)
	if _, err := p.PaymentCheckout(context.Background(), "cs_1"); !errors.Is(err, billing.ErrNotFound) {
		t.Fatalf("missing session: %v", err)
	}
}

func refundObjectJSON(id, status string, metadata map[string]string) string {
	b, _ := json.Marshal(map[string]any{"id": id, "object": "refund", "amount": 1845, "currency": "eur", "payment_intent": "pi_1",
		"status": status, "metadata": metadata, "charge": "ch_1"})
	return string(b)
}

func TestRefundFormAndIdempotency(t *testing.T) {
	var cap capture
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cap.add(r)
		fmt.Fprint(w, refundObjectJSON("re_1", "pending", map[string]string{"purchase": "purchase_1", "attempt": "2"}))
	}))
	defer srv.Close()
	p := prepProvider(t, srv.URL, nil)
	prep, err := p.PrepareRefund("pi_1", "purchase_1", 2, "refund-key")
	if err != nil {
		t.Fatal(err)
	}
	if cap.count() != 0 {
		t.Fatal("Prepare made a request")
	}
	again, err := p.PrepareRefund("pi_1", "purchase_1", 2, "refund-key")
	if err != nil || string(again.Body) != string(prep.Body) {
		t.Fatal("two prepares differ")
	}
	got, err := url.ParseQuery(string(prep.Body))
	if err != nil {
		t.Fatal(err)
	}
	want := url.Values{"payment_intent": {"pi_1"}, "metadata[purchase]": {"purchase_1"}, "metadata[attempt]": {"2"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("form: %v", got)
	}
	if prep.Kind != billing.PreparedRefund || prep.Method != http.MethodPost || prep.Path != "/v1/refunds" || prep.Key != "refund-key" {
		t.Fatalf("prepared: %s %s %s", prep.Kind, prep.Method, prep.Path)
	}
	res, err := p.Send(context.Background(), prep)
	if err != nil {
		t.Fatal(err)
	}
	sent := cap.last()
	if sent.method != "POST" || sent.path != "/v1/refunds" || sent.key != "refund-key" || string(sent.body) != string(prep.Body) {
		t.Fatal("Send changed the request")
	}
	wantInfo := billing.RefundInfo{ID: "re_1", PaymentIntent: "pi_1", Status: billing.RefundPending, Amount: 1845, Currency: "eur", Purchase: "purchase_1", Attempt: 2}
	if res.Refund == nil || *res.Refund != wantInfo || res.Payment != nil {
		t.Fatalf("refund: %+v", res.Refund)
	}
	for _, bad := range []struct {
		pi, purchase string
		attempt      int
		key          string
	}{
		{"../bad", "purchase_1", 1, "k"}, {"pi_1", "", 1, "k"}, {"pi_1", "bad\npurchase", 1, "k"},
		{"pi_1", strings.Repeat("p", 501), 1, "k"}, {"pi_1", "purchase_1", 0, "k"}, {"pi_1", "purchase_1", -1, "k"}, {"pi_1", "purchase_1", 1, ""},
	} {
		if _, err := p.PrepareRefund(bad.pi, bad.purchase, bad.attempt, bad.key); err == nil {
			t.Errorf("invalid refund accepted: %q %q %d %q", bad.pi, bad.purchase, bad.attempt, bad.key)
		}
	}
}

func TestRefundLostAnswerIsIndeterminate(t *testing.T) {
	t.Run("connection_lost", func(t *testing.T) {
		var cap capture
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			cap.add(r)
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			conn.Close()
		}))
		defer srv.Close()
		p := prepProvider(t, srv.URL, nil)
		prep, err := p.PrepareRefund("pi_1", "purchase_1", 1, "refund-key")
		if err != nil {
			t.Fatal(err)
		}
		res, err := p.Send(context.Background(), prep)
		if !errors.Is(err, billing.ErrNoResponse) && !errors.Is(err, billing.ErrIndeterminate) {
			t.Fatalf("lost answer: %v", err)
		}
		if res.Refund != nil || cap.count() != 1 {
			t.Fatal("lost answer returned success or retried")
		}
	})
	tag := map[string]string{"purchase": "purchase_1", "attempt": "1"}
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"server_error", 500, `{}`, billing.ErrIndeterminate},
		{"in_flight", 409, `{"error":{"code":"idempotency_key_in_use"}}`, billing.ErrInFlight},
		{"rate_limit", 429, `{}`, billing.ErrNotExecuted},
		{"refused", 400, `{"error":{"type":"invalid_request_error","code":"charge_already_refunded"}}`, billing.ErrRefused},
		{"mismatch", 400, `{"error":{"type":"idempotency_error"}}`, billing.ErrIdempotencyMismatch},
		{"null", 200, `null`, billing.ErrIndeterminate},
		{"empty", 200, `{}`, billing.ErrIndeterminate},
		{"malformed", 200, `{"id":`, billing.ErrIndeterminate},
		{"wrong_intent", 200, strings.Replace(refundObjectJSON("re_1", "succeeded", tag), "pi_1", "pi_other", 1), billing.ErrIndeterminate},
		{"wrong_purchase", 200, refundObjectJSON("re_1", "succeeded", map[string]string{"purchase": "purchase_2", "attempt": "1"}), billing.ErrIndeterminate},
		{"wrong_attempt", 200, refundObjectJSON("re_1", "succeeded", map[string]string{"purchase": "purchase_1", "attempt": "2"}), billing.ErrIndeterminate},
		{"unknown_status", 200, refundObjectJSON("re_1", "settled", tag), billing.ErrIndeterminate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Date", providerDate.Format(http.TimeFormat))
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			p := prepProvider(t, srv.URL, nil)
			prep, err := p.PrepareRefund("pi_1", "purchase_1", 1, "refund-key")
			if err != nil {
				t.Fatal(err)
			}
			res, err := p.Send(context.Background(), prep)
			if !errors.Is(err, tc.want) || res.Refund != nil || !res.ProviderTime.Equal(providerDate) {
				t.Fatalf("result %+v, error %v", res, err)
			}
		})
	}
}

func TestRefundReadAndListByPaymentIntent(t *testing.T) {
	tagged := map[string]string{"purchase": "purchase_1", "attempt": "3"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("refund read is a %s", r.Method)
		}
		switch r.URL.Path {
		case "/v1/refunds/re_1":
			fmt.Fprint(w, refundObjectJSON("re_1", "succeeded", tagged))
		case "/v1/refunds/re_bad":
			fmt.Fprint(w, refundObjectJSON("re_other", "succeeded", tagged))
		case "/v1/refunds/re_missing":
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"error":{"code":"resource_missing"}}`)
		case "/v1/refunds":
			q := r.URL.Query()
			switch {
			case q.Get("payment_intent") == "pi_1" && q.Get("starting_after") == "":
				fmt.Fprintf(w, `{"has_more":true,"data":[%s,%s]}`, refundObjectJSON("re_2", "failed", tagged),
					refundObjectJSON("re_3", "pending", map[string]string{"purchase": "purchase_1", "attempt": "x"}))
			case q.Get("payment_intent") == "pi_1" && q.Get("starting_after") == "re_3":
				fmt.Fprintf(w, `{"has_more":false,"data":[%s]}`, refundObjectJSON("re_4", "canceled", nil))
			case q.Get("payment_intent") == "pi_other":
				fmt.Fprintf(w, `{"has_more":false,"data":[%s]}`, refundObjectJSON("re_5", "succeeded", tagged))
			default:
				t.Errorf("unexpected list %s", r.URL.RawQuery)
			}
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	p := prepProvider(t, srv.URL, nil)
	ctx := context.Background()
	got, err := p.Refund(ctx, "re_1")
	want := billing.RefundInfo{ID: "re_1", PaymentIntent: "pi_1", Status: billing.RefundSucceeded, Amount: 1845, Currency: "eur", Purchase: "purchase_1", Attempt: 3}
	if err != nil || got != want {
		t.Fatalf("read: %+v, %v", got, err)
	}
	if _, err := p.Refund(ctx, "re_missing"); !errors.Is(err, billing.ErrNotFound) {
		t.Fatalf("missing refund: %v", err)
	}
	if _, err := p.Refund(ctx, "re_bad"); err == nil {
		t.Fatal("accepted another refund's answer")
	}
	if _, err := p.Refund(ctx, "../bad"); err == nil {
		t.Fatal("invalid refund id accepted")
	}
	list, err := p.Refunds(ctx, "pi_1")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 || list[0].ID != "re_2" || list[0].Status != billing.RefundFailed || list[0].Attempt != 3 || list[0].Purchase != "purchase_1" ||
		list[1].ID != "re_3" || list[1].Status != billing.RefundPending || list[1].Attempt != 0 ||
		list[2].ID != "re_4" || list[2].Status != billing.RefundCanceled || list[2].Purchase != "" || list[2].Attempt != 0 {
		t.Fatalf("list: %+v", list)
	}
	if _, err := p.Refunds(ctx, "pi_other"); err == nil {
		t.Fatal("list accepted a refund of another PaymentIntent")
	}
	if _, err := p.Refunds(ctx, "../bad"); err == nil {
		t.Fatal("invalid PaymentIntent accepted")
	}
}

func TestPaymentCheckoutReadsCaptureBefore(t *testing.T) {
	deadline := providerDate.Add(7 * 24 * time.Hour)
	card := func(details map[string]any) map[string]any {
		return map[string]any{"id": "ch_1", "payment_method_details": details}
	}
	for _, tc := range []struct {
		name   string
		charge any
		want   time.Time
	}{
		{"expanded", card(map[string]any{"type": "card", "card": map[string]any{"capture_before": deadline.Unix()}}), deadline},
		{"no_card", card(map[string]any{"type": "sepa_debit"}), time.Time{}},
		{"null_capture_before", card(map[string]any{"type": "card", "card": map[string]any{"capture_before": nil}}), time.Time{}},
		{"unexpanded", "ch_1", time.Time{}},
		{"no_charge", nil, time.Time{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var s map[string]any
			if err := json.Unmarshal([]byte(paymentSessionJSON("complete", "requires_capture")), &s); err != nil {
				t.Fatal(err)
			}
			s["payment_intent"].(map[string]any)["latest_charge"] = tc.charge
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !reflect.DeepEqual(r.URL.Query()["expand[]"], []string{"payment_intent", "payment_intent.latest_charge"}) {
					t.Errorf("expand: %v", r.URL.Query()["expand[]"])
				}
				json.NewEncoder(w).Encode(s)
			}))
			defer srv.Close()
			p := prepProvider(t, srv.URL, nil)
			info, err := p.PaymentCheckout(context.Background(), "cs_1")
			if err != nil {
				t.Fatal(err)
			}
			if !info.CaptureBefore.Equal(tc.want) || (!tc.want.IsZero() && info.CaptureBefore.Location() != time.UTC) || !info.Authorised {
				t.Fatalf("capture before %v, want %v", info.CaptureBefore, tc.want)
			}
		})
	}
}
