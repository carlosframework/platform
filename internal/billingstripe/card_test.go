package billingstripe

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/billing"
)

func TestCustomerDetailsForm(t *testing.T) {
	var cap capture
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cap.add(r)
		fmt.Fprint(w, `{"id":"cus_1","livemode":false}`)
	}))
	defer srv.Close()
	p := prepProvider(t, srv.URL, nil)
	prep, err := p.PrepareCustomer("bab", "customer:bab:1", billing.CustomerDetails{Email: "owner@example.com", Country: "IE", PostalCode: "D01 A123"})
	if err != nil {
		t.Fatal(err)
	}
	form, _ := url.ParseQuery(string(prep.Body))
	for key, want := range map[string]string{"metadata[account_sqid]": "bab", "email": "owner@example.com", "address[country]": "IE", "address[postal_code]": "D01 A123"} {
		if form.Get(key) != want {
			t.Errorf("%s=%q, want %q", key, form.Get(key), want)
		}
	}
	if _, err := p.Send(context.Background(), prep); err != nil {
		t.Fatal(err)
	}
	if string(cap.last().body) != string(prep.Body) || cap.last().key != prep.Key {
		t.Fatal("prepared customer changed")
	}
}

func TestSetupCheckoutFormAndRefusals(t *testing.T) {
	for _, which := range []string{"ok", "wrong customer", "wrong mode", "untrusted url", "missing mode", "missing livemode"} {
		t.Run(which, func(t *testing.T) {
			var cap capture
			response := `{"id":"cs_setup","mode":"setup","status":"open","livemode":false,"customer":"cus_1","url":"https://checkout.stripe.com/c/pay/cs_setup"}`
			switch which {
			case "wrong customer":
				response = strings.ReplaceAll(response, "cus_1", "cus_other")
			case "wrong mode":
				response = strings.ReplaceAll(response, `"mode":"setup"`, `"mode":"payment"`)
			case "untrusted url":
				response = strings.ReplaceAll(response, "checkout.stripe.com", "attacker.example")
			case "missing mode":
				response = strings.ReplaceAll(response, `"mode":"setup",`, "")
			case "missing livemode":
				response = strings.ReplaceAll(response, `"livemode":false,`, "")
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { cap.add(r); fmt.Fprint(w, response) }))
			defer srv.Close()
			p := prepProvider(t, srv.URL, nil)
			req := billing.SetupCheckoutRequest{AccountSqid: "bab", Customer: "cus_1", SuccessURL: "https://console.example.com/billing", CancelURL: "https://console.example.com/billing", Key: "setup-key"}
			prep, err := p.PrepareSetupCheckout(req)
			if err != nil {
				t.Fatal(err)
			}
			if cap.count() != 0 {
				t.Fatal("prepare sent request")
			}
			form, _ := url.ParseQuery(string(prep.Body))
			for key, want := range map[string]string{"mode": "setup", "customer": "cus_1", "payment_method_types[0]": "card", "success_url": req.SuccessURL, "cancel_url": req.CancelURL, "metadata[account]": "bab"} {
				if form.Get(key) != want {
					t.Errorf("%s=%q", key, form.Get(key))
				}
			}
			if form.Has("line_items[0][quantity]") || form.Has("payment_intent_data[capture_method]") {
				t.Fatal("setup must not charge")
			}
			result, err := p.Send(context.Background(), prep)
			if which != "ok" {
				if !errors.Is(err, billing.ErrIndeterminate) {
					t.Fatalf("untrusted response: %+v %v", result, err)
				}
				return
			}
			if err != nil || result.Checkout == nil || result.Checkout.Customer != req.Customer {
				t.Fatalf("setup result: %+v %v", result, err)
			}
			if cap.last().path != "/v1/checkout/sessions" || cap.last().key != req.Key || string(cap.last().body) != string(prep.Body) {
				t.Fatal("send changed setup")
			}
		})
	}
}
