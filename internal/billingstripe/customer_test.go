package billingstripe

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func validCustomerParams() CustomerParams {
	return CustomerParams{Country: "US", PostalCode: "10001", AccountSqid: "acct_1", IntentID: "intent_test"}
}

// --- CreateCustomer: exact form shape ---

func TestCreateCustomer_FormAndHeaders(t *testing.T) {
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
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "cus_1", "livemode": false,
			"address":  map[string]any{"country": "US"},
			"shipping": nil,
			"metadata": map[string]string{"account_sqid": "acct_1", "checkout_intent": "intent_test"},
		})
	}))
	defer srv.Close()

	c := testClient(t, srv.URL)
	cus, err := c.CreateCustomer(context.Background(), validCustomerParams(), "idem-cus-1")
	if err != nil {
		t.Fatalf("CreateCustomer: %v", err)
	}
	if cus.ID != "cus_1" || cus.LiveMode {
		t.Fatalf("unexpected customer: %+v", cus)
	}

	if gotMethod != http.MethodPost {
		t.Errorf("method = %q, want POST", gotMethod)
	}
	if gotPath != "/v1/customers" {
		t.Errorf("path = %q", gotPath)
	}
	if got := gotHeader.Get("Idempotency-Key"); got != "idem-cus-1" {
		t.Errorf("Idempotency-Key = %q", got)
	}

	want := map[string]string{
		"address[country]":          "US",
		"address[postal_code]":      "10001",
		"tax[validate_location]":    "immediately",
		"metadata[account_sqid]":    "acct_1",
		"metadata[checkout_intent]": "intent_test",
	}
	for k, v := range want {
		got := gotForm[k]
		if len(got) != 1 || got[0] != v {
			t.Errorf("form[%q] = %v, want [%q]", k, got, v)
		}
	}
	forbidden := []string{"address[line1]", "address[line2]", "address[city]", "address[state]", "shipping", "name", "email"}
	for _, k := range forbidden {
		if _, ok := gotForm[k]; ok {
			t.Errorf("create form unexpectedly contains %q", k)
		}
	}
}

func TestCreateCustomer_PostalCodeOmittedWhenEmpty(t *testing.T) {
	var gotForm map[string][]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		gotForm = map[string][]string(r.PostForm)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "cus_1", "livemode": false})
	}))
	defer srv.Close()

	c := testClient(t, srv.URL)
	p := CustomerParams{Country: "GB", AccountSqid: "acct_1", IntentID: "intent_test"}
	if _, err := c.CreateCustomer(context.Background(), p, "idem-cus-2"); err != nil {
		t.Fatalf("CreateCustomer: %v", err)
	}
	if _, ok := gotForm["address[postal_code]"]; ok {
		t.Errorf("address[postal_code] must be absent when PostalCode is empty on create, got %v", gotForm["address[postal_code]"])
	}
}

func TestCreateCustomer_RequiresIdempotencyKey(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "cus_1", "livemode": false})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	_, err := c.CreateCustomer(context.Background(), validCustomerParams(), "")
	e, ok := err.(*Error)
	if !ok || e.Code != CodeMissingIdempotencyKey {
		t.Fatalf("err = %v, want CodeMissingIdempotencyKey", err)
	}
	if calls != 0 {
		t.Fatalf("expected no HTTP request, got %d", calls)
	}
}

// --- Invalid params: never reach the network ---

func TestCreateCustomer_InvalidCountryRejected(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++ }))
	defer srv.Close()
	c := testClient(t, srv.URL)

	for _, country := range []string{"", "us", "USA", "U", "U1", "U\x00", "**"} {
		p := validCustomerParams()
		p.Country = country
		_, err := c.CreateCustomer(context.Background(), p, "idem")
		e, ok := err.(*Error)
		if !ok || e.Code != CodeInvalidParams {
			t.Errorf("country %q: err = %v, want CodeInvalidParams", country, err)
		}
	}
	if calls != 0 {
		t.Fatalf("expected no HTTP request, got %d", calls)
	}
}

func TestCreateCustomer_InvalidPostalCodeRejected(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++ }))
	defer srv.Close()
	c := testClient(t, srv.URL)

	longPostal := strings.Repeat("1", maxPostalCodeLen+1)
	for _, postal := range []string{longPostal, "1000\x00", "10\n01", "10\t01"} {
		p := validCustomerParams()
		p.PostalCode = postal
		_, err := c.CreateCustomer(context.Background(), p, "idem")
		e, ok := err.(*Error)
		if !ok || e.Code != CodeInvalidParams {
			t.Errorf("postal %q: err = %v, want CodeInvalidParams", postal, err)
		}
	}
	if calls != 0 {
		t.Fatalf("expected no HTTP request, got %d", calls)
	}
}

func TestCreateCustomer_MissingMetadataRejected(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++ }))
	defer srv.Close()
	c := testClient(t, srv.URL)

	p := validCustomerParams()
	p.AccountSqid = ""
	if _, err := c.CreateCustomer(context.Background(), p, "idem"); err == nil {
		t.Error("expected error for empty AccountSqid")
	}

	p = validCustomerParams()
	p.IntentID = ""
	if _, err := c.CreateCustomer(context.Background(), p, "idem"); err == nil {
		t.Error("expected error for empty IntentID")
	}

	p = validCustomerParams()
	p.IntentID = "../../v1/customers"
	if _, err := c.CreateCustomer(context.Background(), p, "idem"); err == nil {
		t.Error("expected error for a malformed IntentID")
	}

	p = validCustomerParams()
	p.AccountSqid = "acct\x001"
	if _, err := c.CreateCustomer(context.Background(), p, "idem"); err == nil {
		t.Error("expected error for a control character in AccountSqid")
	}

	if calls != 0 {
		t.Fatalf("expected no HTTP request, got %d", calls)
	}
}

// --- UpdateCustomerLocation: clears stale fields ---

func TestUpdateCustomerLocation_FormClearsStaleFieldsAndPostalCode(t *testing.T) {
	var gotPath string
	var gotForm map[string][]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_ = r.ParseForm()
		gotForm = map[string][]string(r.PostForm)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "cus_1", "livemode": false})
	}))
	defer srv.Close()

	c := testClient(t, srv.URL)
	p := CustomerParams{Country: "GB", AccountSqid: "acct_1", IntentID: "intent_test"} // no postal code
	if _, err := c.UpdateCustomerLocation(context.Background(), "cus_1", p, "idem-upd-1"); err != nil {
		t.Fatalf("UpdateCustomerLocation: %v", err)
	}
	if gotPath != "/v1/customers/cus_1" {
		t.Errorf("path = %q", gotPath)
	}
	want := map[string]string{
		"address[country]":       "GB",
		"address[postal_code]":   "", // clears a stale postal code from a prior US/CA/IN update
		"address[line1]":         "",
		"address[line2]":         "",
		"address[city]":          "",
		"address[state]":         "",
		"shipping":               "",
		"tax[validate_location]": "immediately",
	}
	for k, v := range want {
		got, ok := gotForm[k]
		if !ok || len(got) != 1 || got[0] != v {
			t.Errorf("form[%q] = %v (present=%v), want [%q]", k, got, ok, v)
		}
	}
}

func TestUpdateCustomerLocation_SendsGivenPostalCode(t *testing.T) {
	var gotForm map[string][]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		gotForm = map[string][]string(r.PostForm)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "cus_1", "livemode": false})
	}))
	defer srv.Close()

	c := testClient(t, srv.URL)
	p := validCustomerParams() // PostalCode: "10001"
	if _, err := c.UpdateCustomerLocation(context.Background(), "cus_1", p, "idem-upd-2"); err != nil {
		t.Fatalf("UpdateCustomerLocation: %v", err)
	}
	if got := gotForm["address[postal_code]"]; len(got) != 1 || got[0] != "10001" {
		t.Errorf("address[postal_code] = %v, want [10001]", got)
	}
}

func TestUpdateCustomerLocation_RejectsInvalidID(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++ }))
	defer srv.Close()
	c := testClient(t, srv.URL)
	for _, id := range []string{"../../../etc/passwd", "cus_1/../../v1/customers", "cus 1", ""} {
		_, err := c.UpdateCustomerLocation(context.Background(), id, validCustomerParams(), "idem")
		e, ok := err.(*Error)
		if !ok || e.Code != CodeInvalidID {
			t.Errorf("id %q: err = %v, want CodeInvalidID", id, err)
		}
	}
	if calls != 0 {
		t.Fatalf("expected no HTTP request, got %d", calls)
	}
}

func TestUpdateCustomerLocation_RequiresIdempotencyKey(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "cus_1", "livemode": false})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	_, err := c.UpdateCustomerLocation(context.Background(), "cus_1", validCustomerParams(), "")
	e, ok := err.(*Error)
	if !ok || e.Code != CodeMissingIdempotencyKey {
		t.Fatalf("err = %v, want CodeMissingIdempotencyKey", err)
	}
	if calls != 0 {
		t.Fatalf("expected no HTTP request, got %d", calls)
	}
}

// --- GetCustomer: tax expand, DTO decoding, shipping null vs present ---

func TestGetCustomer_RequestsTaxExpand(t *testing.T) {
	var gotPath, gotExpand string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotExpand = r.URL.Query().Get("expand[]")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "cus_1", "livemode": true})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	if _, err := c.GetCustomer(context.Background(), "cus_1"); err != nil {
		t.Fatalf("GetCustomer: %v", err)
	}
	if gotPath != "/v1/customers/cus_1" {
		t.Errorf("path = %q", gotPath)
	}
	if gotExpand != "tax" {
		t.Errorf("expand[] = %q, want tax", gotExpand)
	}
}

func TestGetCustomer_RejectsInvalidID(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++ }))
	defer srv.Close()
	c := testClient(t, srv.URL)
	for _, id := range []string{"../../../etc/passwd", "cus_1/../../v1/customers", "cus 1", ""} {
		_, err := c.GetCustomer(context.Background(), id)
		e, ok := err.(*Error)
		if !ok || e.Code != CodeInvalidID {
			t.Errorf("id %q: err = %v, want CodeInvalidID", id, err)
		}
	}
	if calls != 0 {
		t.Fatalf("expected no HTTP request, got %d", calls)
	}
}

func TestGetCustomer_DecodesDTOFields(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "cus_1", "livemode": true,
			"address":  map[string]any{"country": "US"},
			"shipping": nil,
			"metadata": map[string]string{"account_sqid": "acct_1", "checkout_intent": "intent_test"},
			"tax": map[string]any{
				"automatic_tax": "supported",
				"location":      map[string]any{"country": "US"},
			},
		})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	cus, err := c.GetCustomer(context.Background(), "cus_1")
	if err != nil {
		t.Fatalf("GetCustomer: %v", err)
	}
	if cus.ID != "cus_1" || !cus.LiveMode || cus.Country != "US" || cus.HasShipping {
		t.Fatalf("unexpected customer: %+v", cus)
	}
	if cus.AutomaticTax != "supported" || cus.TaxCountry != "US" {
		t.Fatalf("unexpected tax fields: %+v", cus)
	}
	if cus.Metadata["account_sqid"] != "acct_1" || cus.Metadata["checkout_intent"] != "intent_test" {
		t.Fatalf("unexpected metadata: %+v", cus.Metadata)
	}
}

func TestGetCustomer_ShippingNullVersusPresent(t *testing.T) {
	cases := []struct {
		name     string
		shipping any
		want     bool
	}{
		{"null", nil, false},
		{"present", map[string]any{"address": map[string]any{"country": "CA"}}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id": "cus_1", "livemode": false, "shipping": tc.shipping,
				})
			}))
			defer srv.Close()
			c := testClient(t, srv.URL)
			cus, err := c.GetCustomer(context.Background(), "cus_1")
			if err != nil {
				t.Fatalf("GetCustomer: %v", err)
			}
			if cus.HasShipping != tc.want {
				t.Errorf("HasShipping = %v, want %v", cus.HasShipping, tc.want)
			}
		})
	}
}

// --- Decode strictness: null object / missing id / missing livemode must not masquerade as test mode ---

func TestGetCustomer_RejectsNullObject(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("null"))
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	_, err := c.GetCustomer(context.Background(), "cus_1")
	e, ok := err.(*Error)
	if !ok || e.Code != CodeDecodeError {
		t.Fatalf("err = %v, want CodeDecodeError", err)
	}
}

func TestGetCustomer_RejectsMissingID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"livemode": false})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	_, err := c.GetCustomer(context.Background(), "cus_1")
	e, ok := err.(*Error)
	if !ok || e.Code != CodeDecodeError {
		t.Fatalf("err = %v, want CodeDecodeError", err)
	}
}

func TestGetCustomer_RejectsMissingLiveMode(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "cus_1"})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	_, err := c.GetCustomer(context.Background(), "cus_1")
	e, ok := err.(*Error)
	if !ok || e.Code != CodeDecodeError {
		t.Fatalf("err = %v, want CodeDecodeError", err)
	}
	// A response missing livemode must error, not silently decode livemode
	// as its Go zero value (false) and let a caller mistake it for test mode.
}

func TestGetCustomer_RejectsMalformedID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "../../v1/customers", "livemode": false})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	_, err := c.GetCustomer(context.Background(), "cus_1")
	e, ok := err.(*Error)
	if !ok || e.Code != CodeDecodeError {
		t.Fatalf("err = %v, want CodeDecodeError", err)
	}
}

// --- DTO is minimal: no name/email/address-line/card field ever gets added silently ---

func TestCustomer_DTOHasNoBillingIdentityFields(t *testing.T) {
	allowed := map[string]bool{
		"ID": true, "LiveMode": true, "Country": true, "HasShipping": true,
		"AutomaticTax": true, "TaxCountry": true, "Metadata": true,
	}
	typ := reflect.TypeOf(Customer{})
	for i := 0; i < typ.NumField(); i++ {
		name := typ.Field(i).Name
		if !allowed[name] {
			t.Errorf("Customer gained an unexpected field %q — this DTO must never carry name/email/address/card", name)
		}
	}
	if typ.NumField() != len(allowed) {
		t.Errorf("Customer has %d fields, want exactly %d", typ.NumField(), len(allowed))
	}
}

// --- No secret or PII in error output ---

func TestCustomer_APIErrorSanitized(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]any{
				"type":    "invalid_request_error",
				"code":    "parameter_invalid_integer",
				"message": "Sensitive: postal code 10001 for Jane Roe <jane@example.com>",
				"param":   "address[postal_code]",
			},
		})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	_, err := c.CreateCustomer(context.Background(), validCustomerParams(), "idem")
	e, ok := err.(*Error)
	if !ok || e.Code != CodeAPIError {
		t.Fatalf("err = %v, want CodeAPIError", err)
	}
	msg := e.Error()
	for _, secret := range []string{"10001", "Jane Roe", "jane@example.com", "address[postal_code]", "Sensitive", c.secretKey} {
		if strings.Contains(msg, secret) {
			t.Fatalf("Error() leaked sensitive content %q: %s", secret, msg)
		}
	}
}
