package billingstripe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// --- GetPrice: path, method, headers, decoding ---

func TestGetPrice_PathMethodAndHeaders(t *testing.T) {
	var gotMethod, gotPath string
	var gotHeader http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotHeader = r.Header.Clone()
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "price_123", "currency": "usd", "livemode": false})
	}))
	defer srv.Close()

	c := testClient(t, srv.URL)
	if _, err := c.GetPrice(context.Background(), "price_123"); err != nil {
		t.Fatalf("GetPrice: %v", err)
	}
	if gotMethod != http.MethodGet {
		t.Errorf("method = %q, want GET", gotMethod)
	}
	if gotPath != "/v1/prices/price_123" {
		t.Errorf("path = %q", gotPath)
	}
	if got := gotHeader.Get("Authorization"); got != "Bearer rk_test_123" {
		t.Errorf("Authorization = %q", got)
	}
	if got := gotHeader.Get("Stripe-Version"); got != apiVersion {
		t.Errorf("Stripe-Version = %q, want %q", got, apiVersion)
	}
	if got := gotHeader.Get("Idempotency-Key"); got != "" {
		t.Errorf("GET must not carry Idempotency-Key, got %q", got)
	}
}

func TestGetPrice_RejectsInvalidID(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++ }))
	defer srv.Close()
	c := testClient(t, srv.URL)
	for _, id := range []string{"../../../etc/passwd", "price_1/../../v1/customers", "price 1", "", strings.Repeat("a", 256)} {
		_, err := c.GetPrice(context.Background(), id)
		e, ok := err.(*Error)
		if !ok || e.Code != CodeInvalidID {
			t.Errorf("id %q: err = %v, want CodeInvalidID", id, err)
		}
	}
	if calls != 0 {
		t.Fatalf("expected no HTTP request, got %d", calls)
	}
}

func TestGetPrice_DecodesFullFieldSet(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "price_1", "active": true, "livemode": true, "currency": "usd",
			"unit_amount": 1999, "tax_behavior": "exclusive", "billing_scheme": "per_unit",
			"transform_quantity": map[string]any{"divide_by": 5, "round": "up"},
			"metadata":           map[string]string{"band": "A"},
			"recurring":          map[string]any{"interval": "month", "interval_count": 1, "usage_type": "licensed"},
		})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	p, err := c.GetPrice(context.Background(), "price_1")
	if err != nil {
		t.Fatalf("GetPrice: %v", err)
	}
	if !p.Active || !p.LiveMode || p.Currency != "usd" || p.UnitAmount != 1999 {
		t.Fatalf("unexpected price: %+v", p)
	}
	if p.TaxBehavior != "exclusive" || p.BillingScheme != "per_unit" {
		t.Fatalf("unexpected price: %+v", p)
	}
	if p.Recurring.Interval != "month" || p.Recurring.IntervalCount != 1 || p.Recurring.UsageType != "licensed" {
		t.Fatalf("unexpected recurring: %+v", p.Recurring)
	}
	if p.Metadata["band"] != "A" {
		t.Fatalf("unexpected metadata: %+v", p.Metadata)
	}
	if !strings.Contains(string(p.TransformQuantity), `"divide_by":5`) {
		t.Fatalf("TransformQuantity not preserved raw: %s", p.TransformQuantity)
	}
}

func TestGetPrice_NullRecurringMetadataTransformQuantity(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "price_1", "currency": "usd", "livemode": true,
			"recurring": nil, "metadata": nil, "transform_quantity": nil,
		})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	p, err := c.GetPrice(context.Background(), "price_1")
	if err != nil {
		t.Fatalf("GetPrice with null sub-objects: %v", err)
	}
	if p.Recurring.Interval != "" || p.Recurring.IntervalCount != 0 {
		t.Errorf("Recurring should be zero value on null, got %+v", p.Recurring)
	}
	if p.Metadata != nil {
		t.Errorf("Metadata should be nil on null, got %+v", p.Metadata)
	}
	if p.TransformQuantity != nil && string(p.TransformQuantity) != "null" {
		t.Errorf("TransformQuantity = %s, want nil or literal null", p.TransformQuantity)
	}
}

func TestGetPrice_PassesThroughUnexpectedCurrencyAndFalseLiveMode(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "price_1", "currency": "not-a-real-currency", "livemode": false, "active": false,
		})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	p, err := c.GetPrice(context.Background(), "price_1")
	if err != nil {
		t.Fatalf("GetPrice: %v", err)
	}
	if p.Currency != "not-a-real-currency" {
		t.Errorf("Currency = %q, want pass-through of unrecognized value", p.Currency)
	}
	if p.LiveMode {
		t.Errorf("LiveMode = true, want false")
	}
}

func TestGetPrice_APIErrorDoesNotLeakProviderMessage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]any{
				"type": "invalid_request_error", "code": "resource_missing",
				"message": "No such price: 'price_1' for account acct_secret123 owned by jane@example.com",
				"param":   "id",
			},
		})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	_, err := c.GetPrice(context.Background(), "price_1")
	e, ok := err.(*Error)
	if !ok || e.Code != CodeAPIError {
		t.Fatalf("err = %v, want CodeAPIError", err)
	}
	msg := e.Error()
	for _, secret := range []string{"acct_secret123", "jane@example.com", "rk_test_123", "param", "No such price"} {
		if strings.Contains(msg, secret) {
			t.Fatalf("Error() leaked %q: %s", secret, msg)
		}
	}
}

func TestGetPrice_MalformedJSONBodyIsDecodeErrorNotCrash(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("not json at all {{{"))
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	_, err := c.GetPrice(context.Background(), "price_1")
	e, ok := err.(*Error)
	if !ok || e.Code != CodeDecodeError {
		t.Fatalf("err = %v, want CodeDecodeError", err)
	}
	if strings.Contains(e.Error(), "not json at all") {
		t.Fatalf("Error() leaked raw body: %s", e.Error())
	}
}

// --- Strict decode: Price rejects null / missing / invalid id / missing livemode ---

func TestPriceUnmarshalJSON_Strictness(t *testing.T) {
	if err := json.Unmarshal([]byte(`{"id":"price_1","livemode":false}`), &Price{}); err != nil {
		t.Fatalf("valid price with explicit livemode:false: %v", err)
	}
	cases := map[string]string{
		"null body":         `null`,
		"missing id":        `{"livemode":false}`,
		"empty id":          `{"id":"","livemode":false}`,
		"invalid id shape":  `{"id":"price 1","livemode":false}`,
		"path traversal id": `{"id":"../../v1/customers","livemode":false}`,
		"missing livemode":  `{"id":"price_1"}`,
		"null livemode":     `{"id":"price_1","livemode":null}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			var p Price
			if err := json.Unmarshal([]byte(body), &p); err == nil {
				t.Fatalf("%s: expected error, got price %+v", name, p)
			}
		})
	}
}

func TestPriceUnmarshalJSON_ResetsStaleFieldsWhenAbsent(t *testing.T) {
	p := Price{
		ProductID:       "prod_old",
		CurrencyOptions: map[string]json.RawMessage{"usd": json.RawMessage(`{"unit_amount":100}`)},
	}
	minimal := `{"id":"price_1","livemode":true}`
	if err := json.Unmarshal([]byte(minimal), &p); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if p.ProductID != "" {
		t.Errorf("ProductID = %q, want cleared (absent in this response)", p.ProductID)
	}
	if p.CurrencyOptions != nil {
		t.Errorf("CurrencyOptions = %+v, want nil (absent in this response)", p.CurrencyOptions)
	}
}

// --- ListCheckouts: query shape, pagination, bounds ---

func TestListCheckouts_QueryShapeFirstPage(t *testing.T) {
	var gotQuery map[string][]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = map[string][]string(r.URL.Query())
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{}, "has_more": false})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	if _, err := c.ListCheckouts(context.Background(), 1000, 2000); err != nil {
		t.Fatalf("ListCheckouts: %v", err)
	}
	if got := gotQuery["limit"]; len(got) != 1 || got[0] != "100" {
		t.Errorf("limit = %v", got)
	}
	if got := gotQuery["created[gte]"]; len(got) != 1 || got[0] != "1000" {
		t.Errorf("created[gte] = %v", got)
	}
	if got := gotQuery["created[lte]"]; len(got) != 1 || got[0] != "2000" {
		t.Errorf("created[lte] = %v", got)
	}
	if _, ok := gotQuery["starting_after"]; ok {
		t.Errorf("starting_after must be absent on the first page, got %v", gotQuery["starting_after"])
	}
}

func TestListCheckouts_PathAndVersionHeader(t *testing.T) {
	var gotPath, gotVersion string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotVersion = r.Header.Get("Stripe-Version")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{}, "has_more": false})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	if _, err := c.ListCheckouts(context.Background(), 0, 1); err != nil {
		t.Fatalf("ListCheckouts: %v", err)
	}
	if gotPath != "/v1/checkout/sessions" {
		t.Errorf("path = %q", gotPath)
	}
	if gotVersion != apiVersion {
		t.Errorf("Stripe-Version = %q", gotVersion)
	}
}

func TestListCheckouts_UsesStartingAfterOnSubsequentPage(t *testing.T) {
	var gotCursors []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cursor := r.URL.Query().Get("starting_after")
		gotCursors = append(gotCursors, cursor)
		if cursor == "" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data":     []map[string]any{{"id": "cs_1", "livemode": true}, {"id": "cs_2", "livemode": true}},
				"has_more": true,
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data":     []map[string]any{{"id": "cs_3", "livemode": true}},
			"has_more": false,
		})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	out, err := c.ListCheckouts(context.Background(), 0, 100)
	if err != nil {
		t.Fatalf("ListCheckouts: %v", err)
	}
	if len(out) != 3 || out[0].ID != "cs_1" || out[1].ID != "cs_2" || out[2].ID != "cs_3" {
		t.Fatalf("unexpected result: %+v", out)
	}
	if len(gotCursors) != 2 || gotCursors[0] != "" || gotCursors[1] != "cs_2" {
		t.Fatalf("unexpected cursor sequence: %v", gotCursors)
	}
}

// A listing that fails on a later page returns the sessions of the pages
// it read together with the error: each was a provider answer, and a
// caller that records what it reads must not lose them.
func TestListCheckouts_ALaterPagesFailureKeepsTheEarlierPages(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("starting_after") == "" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data":     []map[string]any{{"id": "cs_1", "livemode": true}, {"id": "cs_2", "livemode": true}},
				"has_more": true,
			})
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	out, err := c.ListCheckouts(context.Background(), 0, 100)
	if err == nil {
		t.Fatal("a failed second page: no error")
	}
	if len(out) != 2 || out[0].ID != "cs_1" || out[1].ID != "cs_2" {
		t.Fatalf("the pages read before the failure: %+v", out)
	}
}

// A page with a session that does not decode fails the listing, and the
// sessions on it that did decode are still returned with the error.
func TestListCheckouts_AMalformedSessionKeepsTheOthersOnItsPage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data":     []map[string]any{{"id": "cs_1", "status": "complete", "livemode": true}, {"id": "cs_bad"}, {"id": "cs_2", "status": "open", "livemode": true}},
			"has_more": false,
		})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	out, err := c.ListCheckouts(context.Background(), 0, 100)
	var listErr *Error
	if !errors.As(err, &listErr) || listErr.Code != CodeDecodeError {
		t.Fatalf("a session that does not decode: %v; want a decode error", err)
	}
	if len(out) != 2 || out[0].ID != "cs_1" || out[0].Status != "complete" || out[1].ID != "cs_2" {
		t.Fatalf("the sessions that did decode: %+v; want the ones before and after the malformed one", out)
	}
}

// A page that repeats a session is broken pagination, and what it said is
// still returned with the error: the repeat, and what follows it.
func TestListCheckouts_ABrokenPageStillReturnsWhatItSaid(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("starting_after") == "" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data":     []map[string]any{{"id": "cs_1", "status": "expired", "livemode": true}},
				"has_more": true,
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data":     []map[string]any{{"id": "cs_1", "status": "complete", "livemode": true}, {"id": "cs_2", "status": "open", "livemode": true}},
			"has_more": false,
		})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	out, err := c.ListCheckouts(context.Background(), 0, 100)
	var listErr *Error
	if !errors.As(err, &listErr) || listErr.Code != CodeBrokenPagination {
		t.Fatalf("a repeated session: %v; want broken pagination", err)
	}
	if len(out) != 3 || out[0].ID != "cs_1" || out[0].Status != "expired" || out[1].ID != "cs_1" || out[1].Status != "complete" || out[2].ID != "cs_2" {
		t.Fatalf("what the pages said: %+v; want both answers about cs_1 and the session after the repeat", out)
	}
}

func TestListCheckouts_RejectsInvalidBoundsWithoutHTTPCall(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++ }))
	defer srv.Close()
	c := testClient(t, srv.URL)

	if _, err := c.ListCheckouts(context.Background(), -1, 100); err == nil {
		t.Error("expected error for negative createdAfter")
	}
	if _, err := c.ListCheckouts(context.Background(), 100, 99); err == nil {
		t.Error("expected error when createdBefore < createdAfter")
	}
	if calls != 0 {
		t.Fatalf("expected no HTTP request for invalid bounds, got %d", calls)
	}
}

func TestListCheckouts_EqualBoundsAllowed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{}, "has_more": false})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	if _, err := c.ListCheckouts(context.Background(), 500, 500); err != nil {
		t.Fatalf("equal createdAfter/createdBefore should be allowed: %v", err)
	}
}

func TestListCheckouts_EmptyTerminatingPageSucceeds(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{}, "has_more": false})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	out, err := c.ListCheckouts(context.Background(), 0, 1)
	if err != nil {
		t.Fatalf("ListCheckouts: %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("expected empty result, got %+v", out)
	}
}

func TestListCheckouts_NullDataTerminatesCleanly(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": nil, "has_more": false})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	out, err := c.ListCheckouts(context.Background(), 0, 1)
	if err != nil {
		t.Fatalf("ListCheckouts: %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("expected empty result, got %+v", out)
	}
}

func TestListCheckouts_EmptyPageWithHasMoreIsBrokenPagination(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{}, "has_more": true})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	_, err := c.ListCheckouts(context.Background(), 0, 1)
	e, ok := err.(*Error)
	if !ok || e.Code != CodeBrokenPagination {
		t.Fatalf("err = %v, want CodeBrokenPagination", err)
	}
}

func TestListCheckouts_RepeatedCursorDetected(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		// Always the same single id, has_more forever: must not loop or
		// silently accept the duplicate as a new record.
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data":     []map[string]any{{"id": "cs_stuck", "livemode": true}},
			"has_more": true,
		})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	_, err := c.ListCheckouts(context.Background(), 0, 1)
	e, ok := err.(*Error)
	if !ok || e.Code != CodeBrokenPagination {
		t.Fatalf("err = %v, want CodeBrokenPagination", err)
	}
	if calls != 2 {
		t.Fatalf("expected exactly 2 calls before detecting the stuck cursor, got %d", calls)
	}
}

func TestListCheckouts_MissingSessionIDRejected(t *testing.T) {
	// Session.UnmarshalJSON itself now refuses a response missing "id" (or
	// "livemode"), so this fails at decode time rather than reaching
	// ListCheckouts' own validID/seen check — CodeDecodeError, not
	// CodeBrokenPagination.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data":     []map[string]any{{"status": "open"}}, // no "id" field
			"has_more": false,
		})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	_, err := c.ListCheckouts(context.Background(), 0, 1)
	e, ok := err.(*Error)
	if !ok || e.Code != CodeDecodeError {
		t.Fatalf("err = %v, want CodeDecodeError", err)
	}
}

func TestListCheckouts_NullSessionObjectRejected(t *testing.T) {
	// A null array element decodes through Session.UnmarshalJSON with a
	// literal "null" body, which its id/livemode presence check refuses —
	// CodeDecodeError, not CodeBrokenPagination.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[null],"has_more":false}`))
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	_, err := c.ListCheckouts(context.Background(), 0, 1)
	e, ok := err.(*Error)
	if !ok || e.Code != CodeDecodeError {
		t.Fatalf("err = %v, want CodeDecodeError (a null session must not decode as an empty-ID session)", err)
	}
}

func TestListCheckouts_BoundedAt10000(t *testing.T) {
	var page int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&page, 1)
		var data []map[string]any
		for i := 0; i < 100; i++ {
			data = append(data, map[string]any{"id": fmt.Sprintf("cs_%d_%d", n, i), "livemode": true})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data, "has_more": true})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	_, err := c.ListCheckouts(context.Background(), 0, 1)
	e, ok := err.(*Error)
	if !ok || e.Code != CodeTooManyRecords {
		t.Fatalf("err = %v, want CodeTooManyRecords", err)
	}
	// 10000 exactly must NOT trip the bound (100 pages); 10100 (101 pages) must.
	if page < 101 {
		t.Fatalf("bound tripped too early at page %d", page)
	}
}

func TestListCheckouts_OversizeResponseRejected(t *testing.T) {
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
	_, err := c.ListCheckouts(context.Background(), 0, 1)
	e, ok := err.(*Error)
	if !ok || e.Code != CodeResponseTooLarge {
		t.Fatalf("err = %v, want CodeResponseTooLarge", err)
	}
}

func TestListCheckouts_LiveModeAndMetadataDecodedAcrossPages(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{
				{"id": "cs_1", "livemode": true, "metadata": map[string]string{"plan": "personal"}},
				{"id": "cs_2", "livemode": false, "metadata": nil},
			},
			"has_more": false,
		})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	out, err := c.ListCheckouts(context.Background(), 0, 1)
	if err != nil {
		t.Fatalf("ListCheckouts: %v", err)
	}
	if len(out) != 2 {
		t.Fatalf("got %d sessions, want 2", len(out))
	}
	if !out[0].LiveMode || out[0].Metadata["plan"] != "personal" {
		t.Errorf("session0 = %+v", out[0])
	}
	if out[1].LiveMode || out[1].Metadata != nil {
		t.Errorf("session1 = %+v", out[1])
	}
}

func TestListCheckouts_ErrorDoesNotLeakProviderMessage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]any{
				"type": "rate_limit_error", "code": "rate_limit_error",
				"message": "Secret internal detail about account acct_deadbeef",
			},
		})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	_, err := c.ListCheckouts(context.Background(), 0, 1)
	e, ok := err.(*Error)
	if !ok || e.Code != CodeAPIError {
		t.Fatalf("err = %v, want CodeAPIError", err)
	}
	if strings.Contains(e.Error(), "acct_deadbeef") || strings.Contains(e.Error(), "Secret internal detail") {
		t.Fatalf("Error() leaked provider message: %s", e.Error())
	}
}

// --- ActiveTaxRegistrations: query shape, decoding, pagination boundary ---

func TestActiveTaxRegistrations_QueryPathAndVersion(t *testing.T) {
	var gotPath, gotVersion string
	var gotQuery map[string][]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotVersion = r.Header.Get("Stripe-Version")
		gotQuery = map[string][]string(r.URL.Query())
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{}, "has_more": false})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	if _, err := c.ActiveTaxRegistrations(context.Background()); err != nil {
		t.Fatalf("ActiveTaxRegistrations: %v", err)
	}
	if gotPath != "/v1/tax/registrations" {
		t.Errorf("path = %q", gotPath)
	}
	if gotVersion != apiVersion {
		t.Errorf("Stripe-Version = %q", gotVersion)
	}
	if got := gotQuery["status"]; len(got) != 1 || got[0] != "active" {
		t.Errorf("status = %v", got)
	}
	if got := gotQuery["limit"]; len(got) != 1 || got[0] != "100" {
		t.Errorf("limit = %v", got)
	}
}

func TestActiveTaxRegistrations_DecodesFields(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{
				{
					"id": "txr_1", "country": "DE", "status": "active", "active_from": 1700000000,
					"country_options": map[string]any{"de": map[string]any{"type": "standard"}},
				},
			},
			"has_more": false,
		})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	regs, err := c.ActiveTaxRegistrations(context.Background())
	if err != nil {
		t.Fatalf("ActiveTaxRegistrations: %v", err)
	}
	if len(regs) != 1 {
		t.Fatalf("got %d registrations, want 1", len(regs))
	}
	r := regs[0]
	if r.ID != "txr_1" || r.Country != "DE" || r.Status != "active" || r.ActiveFrom != 1700000000 {
		t.Fatalf("unexpected registration: %+v", r)
	}
	if opt, ok := r.CountryOptions["de"]; !ok || opt.Type != "standard" {
		t.Fatalf("unexpected country_options: %+v", r.CountryOptions)
	}
}

func TestActiveTaxRegistrations_HasMoreTrueIsRejected(t *testing.T) {
	// This endpoint has no pagination loop: even a single record on a
	// has_more:true page is treated as "too many to enumerate safely"
	// rather than silently returning a partial list.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data":     []map[string]any{{"id": "txr_1", "country": "DE"}},
			"has_more": true,
		})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	_, err := c.ActiveTaxRegistrations(context.Background())
	e, ok := err.(*Error)
	if !ok || e.Code != CodeTooManyRecords {
		t.Fatalf("err = %v, want CodeTooManyRecords", err)
	}
}

func TestActiveTaxRegistrations_NullDataSucceedsEmpty(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": nil, "has_more": false})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	regs, err := c.ActiveTaxRegistrations(context.Background())
	if err != nil {
		t.Fatalf("ActiveTaxRegistrations: %v", err)
	}
	if len(regs) != 0 {
		t.Fatalf("expected empty result, got %+v", regs)
	}
}

func TestActiveTaxRegistrations_MalformedCountryOptionsTypeIsDecodeError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// "type" is a number where a string is expected.
		_, _ = w.Write([]byte(`{"data":[{"id":"txr_1","country_options":{"de":{"type":42}}}],"has_more":false}`))
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	_, err := c.ActiveTaxRegistrations(context.Background())
	e, ok := err.(*Error)
	if !ok || e.Code != CodeDecodeError {
		t.Fatalf("err = %v, want CodeDecodeError", err)
	}
}

func TestActiveTaxRegistrations_ErrorSanitized(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]any{
				"type": "api_error", "code": "api_error",
				"message": "internal trace id 8f21 for key rk_live_should_never_appear",
			},
		})
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	_, err := c.ActiveTaxRegistrations(context.Background())
	e, ok := err.(*Error)
	if !ok || e.Code != CodeAPIError {
		t.Fatalf("err = %v, want CodeAPIError", err)
	}
	if strings.Contains(e.Error(), "rk_live_should_never_appear") || strings.Contains(e.Error(), "trace id") {
		t.Fatalf("Error() leaked provider message: %s", e.Error())
	}
}

func TestActiveTaxRegistrations_UnexpectedStatusWithEmptyBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(599)
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	_, err := c.ActiveTaxRegistrations(context.Background())
	e, ok := err.(*Error)
	if !ok || e.Code != CodeAPIError || e.HTTPStatus != 599 {
		t.Fatalf("err = %v, want CodeAPIError status=599", err)
	}
}
