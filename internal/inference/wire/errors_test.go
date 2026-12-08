package wire

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

// TestStatusTableIsClosed: StatusOf is §2.3's thirteen pairs, no more.
func TestStatusTableIsClosed(t *testing.T) {
	want := map[string]int{
		"invalid_request_error": 400,
		"invalid_api_key":       401,
		"token_expired":         401,
		"insufficient_balance":  402,
		"spend_cap_reached":     402,
		"permission_denied":     403,
		"model_not_found":       404,
		"not_found":             404,
		"grant_closed":          409,
		"request_too_large":     413,
		"rate_limit_exceeded":   429,
		"vendor_error":          502,
		"service_unavailable":   503,
	}
	if !reflect.DeepEqual(StatusOf, want) {
		t.Fatalf("StatusOf = %v\nwant %v", StatusOf, want)
	}
}

func TestErrorType(t *testing.T) {
	want := map[int]string{
		400: "invalid_request_error", 409: "invalid_request_error", 413: "invalid_request_error",
		401: "authentication_error", 402: "insufficient_quota", 403: "permission_error",
		404: "not_found_error", 429: "rate_limit_error", 502: "api_error", 503: "api_error",
	}
	for status, typ := range want {
		if got := (Error{Status: status}).Type(); got != typ {
			t.Errorf("%d: %q, want %q", status, got, typ)
		}
	}
}

func decodeEnvelope(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var top map[string]json.RawMessage
	if err := json.Unmarshal(b, &top); err != nil {
		t.Fatalf("body %q: %v", b, err)
	}
	if len(top) != 1 || top["error"] == nil {
		t.Fatalf("top-level keys of %s: want only \"error\"", b)
	}
	var inner map[string]any
	if err := json.Unmarshal(top["error"], &inner); err != nil {
		t.Fatal(err)
	}
	return inner
}

func keysOf(m map[string]any) []string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// TestErrorEnvelopeShape: per §2.3 code, the status, exactly the four keys
// (plus the 402 extras inside "error"), a null param when there is none,
// and Retry-After on every 503.
func TestErrorEnvelopeShape(t *testing.T) {
	for code, status := range StatusOf {
		t.Run(code, func(t *testing.T) {
			e := Error{Status: status, Code: code, Message: "m"}
			// §2.3: a 402 carries what remains, inside "error": the balance
			// for insufficient_balance, the grant's cap for spend_cap_reached.
			var extra map[string]string
			switch code {
			case "insufficient_balance":
				extra = map[string]string{"available": "1.250000", "currency": "EUR"}
			case "spend_cap_reached":
				extra = map[string]string{"remaining": "0.003500", "currency": "USD"}
			}
			if extra != nil {
				e.Extra = map[string]string{"code": "smuggled", "message": "smuggled", "param": "smuggled", "type": "smuggled"}
				for k, v := range extra {
					e.Extra[k] = v
				}
			}
			rec := httptest.NewRecorder()
			WriteError(rec, e)
			if rec.Code != status {
				t.Errorf("status %d, want %d", rec.Code, status)
			}
			if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
				t.Errorf("Content-Type %q", ct)
			}
			inner := decodeEnvelope(t, rec.Body.Bytes())
			want := []string{"code", "message", "param", "type"}
			for k := range extra {
				want = append(want, k)
			}
			sort.Strings(want)
			if got := keysOf(inner); !reflect.DeepEqual(got, want) {
				t.Errorf("keys %v, want %v", got, want)
			}
			if v, ok := inner["param"]; !ok || v != nil {
				t.Errorf("param %v, want null", v)
			}
			if inner["code"] != code || inner["message"] != "m" || inner["type"] != e.Type() {
				t.Errorf("envelope %v", inner)
			}
			for k, v := range extra {
				if inner[k] != v {
					t.Errorf("error.%s = %v, want %q", k, inner[k], v)
				}
			}
			ra := rec.Header().Get("Retry-After")
			if status == 503 && ra != "5" {
				t.Errorf("503 Retry-After %q, want the 5 s default", ra)
			}
			if status != 503 && ra != "" {
				t.Errorf("Retry-After %q on %d without RetryAfter", ra, status)
			}
		})
	}
}

func TestErrorParamAndRetryAfter(t *testing.T) {
	rec := httptest.NewRecorder()
	WriteError(rec, Error{Status: 503, Code: "service_unavailable", Message: "m", Param: "x", RetryAfter: 1500 * time.Millisecond})
	if got := rec.Header().Get("Retry-After"); got != "2" {
		t.Errorf("Retry-After %q, want 2 (rounded up)", got)
	}
	if inner := decodeEnvelope(t, rec.Body.Bytes()); inner["param"] != "x" {
		t.Errorf("param %v", inner["param"])
	}
	rec = httptest.NewRecorder()
	WriteError(rec, Error{Status: 429, Code: "rate_limit_exceeded", Message: "m", RetryAfter: time.Second})
	if got := rec.Header().Get("Retry-After"); got != "1" {
		t.Errorf("429 Retry-After %q", got)
	}
}

// TestStreamErrorEvent: one SSE data event carrying the same error object.
func TestStreamErrorEvent(t *testing.T) {
	e := MsgStreamVendorError.Err("")
	b := StreamError(e)
	if !bytes.HasPrefix(b, []byte("data: {\"error\":{")) || !bytes.HasSuffix(b, []byte("}}\n\n")) {
		t.Fatalf("event %q", b)
	}
	if bytes.Count(b, []byte("\n")) != 2 {
		t.Fatalf("event %q: want exactly one line and its blank terminator", b)
	}
	inner := decodeEnvelope(t, bytes.TrimSuffix(bytes.TrimPrefix(b, []byte("data: ")), []byte("\n\n")))
	if inner["code"] != "vendor_error" || inner["type"] != "api_error" || inner["param"] != nil ||
		inner["message"] != MsgStreamVendorError.Text {
		t.Errorf("event %v", inner)
	}
	if got := keysOf(inner); strings.Join(got, ",") != "code,message,param,type" {
		t.Errorf("keys %v", got)
	}
}
