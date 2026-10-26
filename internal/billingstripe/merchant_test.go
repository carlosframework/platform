package billingstripe

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestMerchantAccountBelongsToCredential(t *testing.T) {
	for _, body := range []string{`{"id":"acct_expected"}`, `null`, `{}`, `{"id":"cus_wrong"}`} {
		t.Run(body, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/v1/account" || r.Header.Get("Stripe-Account") != "" {
					t.Error("merchant lookup selected a connected account")
				}
				w.Write([]byte(body))
			}))
			defer ts.Close()
			id, err := testClient(t, ts.URL).MerchantAccount(context.Background())
			if body == `{"id":"acct_expected"}` {
				if err != nil || id != "acct_expected" {
					t.Fatalf("%s %v", id, err)
				}
			} else if err == nil {
				t.Fatal("invalid merchant accepted")
			}
		})
	}
}

func TestProductAndCurrencyOptionsReachLaunchValidation(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/prices/price_one":
			if r.URL.Query().Get("expand[]") != "currency_options" {
				t.Error("currency options must be expanded before rejecting adaptive-pricing conflicts")
			}
			w.Write([]byte(`{"id":"price_one","product":"prod_one","livemode":true,"currency_options":{"usd":{"unit_amount":2700}}}`))
		case "/v1/products/prod_one":
			w.Write([]byte(`{"id":"prod_one","active":true,"livemode":true,"tax_code":"txcd_verified"}`))
		default:
			t.Error("unexpected path")
			w.WriteHeader(404)
		}
	}))
	defer ts.Close()
	c := testClient(t, ts.URL)
	p, err := c.GetPrice(context.Background(), "price_one")
	if err != nil || p.ProductID != "prod_one" || len(p.CurrencyOptions) != 1 {
		t.Fatalf("price lost catalogue checks: %+v %v", p, err)
	}
	prod, err := c.GetProduct(context.Background(), p.ProductID)
	if err != nil || prod.TaxCode != "txcd_verified" || !prod.LiveMode || !prod.Active {
		t.Fatalf("product lost tax checks: %+v %v", prod, err)
	}
}

// --- Strict decode: Product rejects null / missing / invalid id / missing livemode ---

func TestProductUnmarshalJSON_Strictness(t *testing.T) {
	if err := json.Unmarshal([]byte(`{"id":"prod_1","livemode":false}`), &Product{}); err != nil {
		t.Fatalf("valid product with explicit livemode:false: %v", err)
	}
	cases := map[string]string{
		"null body":         `null`,
		"missing id":        `{"livemode":false}`,
		"empty id":          `{"id":"","livemode":false}`,
		"invalid id shape":  `{"id":"prod 1","livemode":false}`,
		"path traversal id": `{"id":"../../v1/customers","livemode":false}`,
		"missing livemode":  `{"id":"prod_1"}`,
		"null livemode":     `{"id":"prod_1","livemode":null}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			var p Product
			if err := json.Unmarshal([]byte(body), &p); err == nil {
				t.Fatalf("%s: expected error, got product %+v", name, p)
			}
		})
	}
}

func TestProductUnmarshalJSON_ResetsStaleFieldsWhenAbsent(t *testing.T) {
	p := Product{TaxCode: "txcd_old", Active: true}
	minimal := `{"id":"prod_1","livemode":true}`
	if err := json.Unmarshal([]byte(minimal), &p); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if p.TaxCode != "" {
		t.Errorf("TaxCode = %q, want cleared (absent in this response)", p.TaxCode)
	}
	if p.Active {
		t.Error("Active = true, want cleared (absent in this response)")
	}
}
