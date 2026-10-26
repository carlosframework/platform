package billingstripe

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fullPortalConfigJSON mirrors the shape Stripe's API actually returns
// (https://docs.stripe.com/api/customer_portal/configurations/object),
// trimmed to the fields PortalConfiguration decodes.
func fullPortalConfigJSON(overrides map[string]any) map[string]any {
	body := map[string]any{
		"id":       "bpc_1",
		"object":   "billing_portal.configuration",
		"active":   true,
		"livemode": true,
		"features": map[string]any{
			"customer_update": map[string]any{
				"enabled":         true,
				"allowed_updates": []string{"email", "tax_id"},
			},
			"subscription_update": map[string]any{
				"enabled": false,
			},
			"subscription_cancel": map[string]any{
				"enabled": true,
				"mode":    "at_period_end",
			},
			"payment_method_update": map[string]any{
				"enabled": true,
			},
			"invoice_history": map[string]any{
				"enabled": true,
			},
		},
	}
	for k, v := range overrides {
		body[k] = v
	}
	return body
}

func TestGetPortalConfiguration_ExactPathAndFields(t *testing.T) {
	var gotMethod, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		_ = json.NewEncoder(w).Encode(fullPortalConfigJSON(nil))
	}))
	defer srv.Close()

	c := testClient(t, srv.URL)
	pc, err := c.GetPortalConfiguration(context.Background(), "bpc_1")
	if err != nil {
		t.Fatalf("GetPortalConfiguration: %v", err)
	}
	if gotMethod != http.MethodGet {
		t.Errorf("method = %q, want GET", gotMethod)
	}
	if gotPath != "/v1/billing_portal/configurations/bpc_1" {
		t.Errorf("path = %q", gotPath)
	}

	if pc.ID != "bpc_1" || !pc.LiveMode || !pc.Active {
		t.Fatalf("unexpected configuration: %+v", pc)
	}
	if !pc.Features.CustomerUpdate.Enabled {
		t.Error("Features.CustomerUpdate.Enabled = false")
	}
	if got := pc.Features.CustomerUpdate.AllowedUpdates; len(got) != 2 || got[0] != "email" || got[1] != "tax_id" {
		t.Errorf("Features.CustomerUpdate.AllowedUpdates = %v", got)
	}
	if pc.Features.SubscriptionUpdate.Enabled {
		t.Error("Features.SubscriptionUpdate.Enabled = true, want false")
	}
	if !pc.Features.SubscriptionCancel.Enabled || pc.Features.SubscriptionCancel.Mode != "at_period_end" {
		t.Errorf("Features.SubscriptionCancel = %+v", pc.Features.SubscriptionCancel)
	}
	if !pc.Features.PaymentMethodUpdate.Enabled {
		t.Error("Features.PaymentMethodUpdate.Enabled = false")
	}
	if !pc.Features.InvoiceHistory.Enabled {
		t.Error("Features.InvoiceHistory.Enabled = false")
	}
}

func TestGetPortalConfiguration_RejectsInvalidID(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++ }))
	defer srv.Close()
	c := testClient(t, srv.URL)
	for _, id := range []string{"../../../etc/passwd", "bpc_1/../../v1/customers", "bpc 1", ""} {
		_, err := c.GetPortalConfiguration(context.Background(), id)
		e, ok := err.(*Error)
		if !ok || e.Code != CodeInvalidID {
			t.Errorf("id %q: err = %v, want CodeInvalidID", id, err)
		}
	}
	if calls != 0 {
		t.Fatalf("expected no HTTP request, got %d", calls)
	}
}

func TestGetPortalConfiguration_MissingIDInvalid(t *testing.T) {
	body := fullPortalConfigJSON(nil)
	delete(body, "id")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(body)
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	_, err := c.GetPortalConfiguration(context.Background(), "bpc_1")
	e, ok := err.(*Error)
	if !ok || e.Code != CodeDecodeError {
		t.Fatalf("err = %v, want CodeDecodeError", err)
	}
}

func TestGetPortalConfiguration_NullIDInvalid(t *testing.T) {
	body := fullPortalConfigJSON(map[string]any{"id": nil})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(body)
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	_, err := c.GetPortalConfiguration(context.Background(), "bpc_1")
	e, ok := err.(*Error)
	if !ok || e.Code != CodeDecodeError {
		t.Fatalf("err = %v, want CodeDecodeError", err)
	}
}

func TestGetPortalConfiguration_MissingLiveModeInvalid(t *testing.T) {
	body := fullPortalConfigJSON(nil)
	delete(body, "livemode")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(body)
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	_, err := c.GetPortalConfiguration(context.Background(), "bpc_1")
	e, ok := err.(*Error)
	if !ok || e.Code != CodeDecodeError {
		t.Fatalf("err = %v, want CodeDecodeError", err)
	}
}

func TestGetPortalConfiguration_NullLiveModeInvalid(t *testing.T) {
	body := fullPortalConfigJSON(map[string]any{"livemode": nil})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(body)
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	_, err := c.GetPortalConfiguration(context.Background(), "bpc_1")
	e, ok := err.(*Error)
	if !ok || e.Code != CodeDecodeError {
		t.Fatalf("err = %v, want CodeDecodeError", err)
	}
}

func TestGetPortalConfiguration_NullBodyInvalid(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("null"))
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	_, err := c.GetPortalConfiguration(context.Background(), "bpc_1")
	e, ok := err.(*Error)
	if !ok || e.Code != CodeDecodeError {
		t.Fatalf("err = %v, want CodeDecodeError", err)
	}
}

func TestGetPortalConfiguration_SanitizedErrorOnAPIError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]any{
				"type":    "invalid_request_error",
				"code":    "resource_missing",
				"message": "No such configuration: 'bpc_1' for account acct_secret_123",
			},
		})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	_, err := c.GetPortalConfiguration(context.Background(), "bpc_1")
	e, ok := err.(*Error)
	if !ok || e.Code != CodeAPIError {
		t.Fatalf("err = %v, want CodeAPIError", err)
	}
	if e.HTTPStatus != http.StatusNotFound || e.StripeType != "invalid_request_error" || e.StripeCode != "resource_missing" {
		t.Fatalf("unexpected fields: %+v", e)
	}
	if strings.Contains(e.Error(), "acct_secret_123") {
		t.Fatalf("Error() leaked response-body content: %s", e.Error())
	}
}

// --- CreatePortal: configuration is required and sent on the wire ---

func TestCreatePortal_SendsConfigurationForm(t *testing.T) {
	var gotMethod, gotPath string
	var gotForm map[string][]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		_ = r.ParseForm()
		gotForm = map[string][]string(r.PostForm)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "bps_1", "url": "https://billing.stripe.com/session/bps_1"})
	}))
	defer srv.Close()

	c := testClient(t, srv.URL)
	ps, err := c.CreatePortal(context.Background(), "cus_1", "https://example.com/back", "bpc_1", "idem")
	if err != nil {
		t.Fatalf("CreatePortal: %v", err)
	}
	if ps.ID != "bps_1" {
		t.Fatalf("unexpected session: %+v", ps)
	}
	if gotMethod != http.MethodPost {
		t.Errorf("method = %q, want POST", gotMethod)
	}
	if gotPath != "/v1/billing_portal/sessions" {
		t.Errorf("path = %q", gotPath)
	}
	want := map[string]string{
		"customer":      "cus_1",
		"return_url":    "https://example.com/back",
		"configuration": "bpc_1",
	}
	for k, v := range want {
		got := gotForm[k]
		if len(got) != 1 || got[0] != v {
			t.Errorf("form[%q] = %v, want [%q]", k, got, v)
		}
	}
}

func TestCreatePortal_RequiresValidConfigurationID(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++ }))
	defer srv.Close()
	c := testClient(t, srv.URL)
	for _, id := range []string{"", "../../../etc/passwd", "bpc_1/../../v1/customers", "bpc 1"} {
		_, err := c.CreatePortal(context.Background(), "cus_1", "https://example.com/back", id, "idem")
		e, ok := err.(*Error)
		if !ok || e.Code != CodeInvalidID {
			t.Errorf("configurationID %q: err = %v, want CodeInvalidID", id, err)
		}
	}
	if calls != 0 {
		t.Fatalf("expected no HTTP request, got %d", calls)
	}
}

func TestCreatePortal_RequiresIdempotencyKey(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "bps_1", "url": "https://billing.stripe.com/session/bps_1"})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	_, err := c.CreatePortal(context.Background(), "cus_1", "https://example.com/back", "bpc_1", "")
	e, ok := err.(*Error)
	if !ok || e.Code != CodeMissingIdempotencyKey {
		t.Fatalf("err = %v, want CodeMissingIdempotencyKey", err)
	}
	if calls != 0 {
		t.Fatalf("expected no HTTP request, got %d", calls)
	}
}

func TestCreatePortal_RejectsInvalidCustomerID(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++ }))
	defer srv.Close()
	c := testClient(t, srv.URL)
	_, err := c.CreatePortal(context.Background(), "../etc/passwd", "https://example.com/back", "bpc_1", "idem")
	e, ok := err.(*Error)
	if !ok || e.Code != CodeInvalidID {
		t.Fatalf("err = %v, want CodeInvalidID", err)
	}
	if calls != 0 {
		t.Fatalf("expected no HTTP request, got %d", calls)
	}
}

func TestCreatePortal_RejectsMissingReturnURL(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++ }))
	defer srv.Close()
	c := testClient(t, srv.URL)
	_, err := c.CreatePortal(context.Background(), "cus_1", "", "bpc_1", "idem")
	e, ok := err.(*Error)
	if !ok || e.Code != CodeInvalidParams {
		t.Fatalf("err = %v, want CodeInvalidParams", err)
	}
	if calls != 0 {
		t.Fatalf("expected no HTTP request, got %d", calls)
	}
}
