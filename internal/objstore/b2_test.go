package objstore

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

// ---- stub plumbing ---------------------------------------------------------
//
// b2Provisioner's whole HTTP surface is the single `do` func field (b2Doer),
// so a test drives it with a plain closure rather than a stub struct — there
// is only one method to fake, unlike s3API/iamAPI's several.

// b2JSONResponse builds an *http.Response with status and a JSON-encoded
// body, the shape every stub in this file answers a call with.
func b2JSONResponse(t *testing.T, status int, v any) *http.Response {
	t.Helper()
	body, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal stub response: %v", err)
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(bytes.NewReader(body)), Header: make(http.Header)}
}

// decodeRequestBody decodes req's JSON body into v, failing the test if it
// is not valid JSON. Every stub below uses it to assert what the
// provisioner actually sent on the wire.
func decodeRequestBody(t *testing.T, req *http.Request, v any) {
	t.Helper()
	if err := json.NewDecoder(req.Body).Decode(v); err != nil {
		t.Fatalf("decode request body for %s: %v", req.URL.Path, err)
	}
}

// authOK is the fixed answer this file's stubs give to b2_authorize_account
// whenever a test needs one: account acct1, a fresh api000 apiUrl, token1.
func authOK(t *testing.T) *http.Response {
	return b2JSONResponse(t, 200, map[string]any{
		"accountId":          "acct1",
		"authorizationToken": "token1",
		"apiInfo": map[string]any{
			"storageApi": map[string]any{"apiUrl": "https://api000.backblazeb2.com"},
		},
	})
}

// ---- behaviour ------------------------------------------------------------

// MintKey authorises, resolves the target's bucket name to a bucket id, then
// creates a key with the right name/capabilities/bucketId and returns
// applicationKeyId + applicationKey as (id, secret).
func TestMintKeyAuthorisesResolvesBucketAndCreatesKey(t *testing.T) {
	var calls []string
	p := &b2Provisioner{keyID: "master-id", appKey: "master-key"}
	p.do = func(req *http.Request) (*http.Response, error) {
		switch {
		case req.URL.Host == "api.backblazeb2.com":
			calls = append(calls, "authorize")
			if u, pw, ok := req.BasicAuth(); !ok || u != "master-id" || pw != "master-key" {
				t.Fatalf("authorise basic auth = %q/%q (ok=%v), want master-id/master-key", u, pw, ok)
			}
			return authOK(t), nil
		case strings.HasSuffix(req.URL.Path, "b2_list_buckets"):
			calls = append(calls, "list_buckets")
			if got := req.Header.Get("Authorization"); got != "token1" {
				t.Fatalf("list_buckets Authorization = %q, want token1", got)
			}
			var in b2ListBucketsRequest
			decodeRequestBody(t, req, &in)
			if in.AccountID != "acct1" || in.BucketName != "my-bucket" {
				t.Fatalf("list_buckets request = %+v", in)
			}
			return b2JSONResponse(t, 200, map[string]any{
				"buckets": []map[string]string{{"bucketId": "bkt123", "bucketName": "my-bucket"}},
			}), nil
		case strings.HasSuffix(req.URL.Path, "b2_create_key"):
			calls = append(calls, "create_key")
			if got := req.Header.Get("Authorization"); got != "token1" {
				t.Fatalf("create_key Authorization = %q, want token1", got)
			}
			var in b2CreateKeyRequest
			decodeRequestBody(t, req, &in)
			if in.AccountID != "acct1" || in.KeyName != "app1" || in.BucketID != "bkt123" {
				t.Fatalf("create_key request = %+v", in)
			}
			if len(in.Capabilities) != len(b2KeyCapabilities) {
				t.Fatalf("capabilities = %v, want %v", in.Capabilities, b2KeyCapabilities)
			}
			for i := range b2KeyCapabilities {
				if in.Capabilities[i] != b2KeyCapabilities[i] {
					t.Fatalf("capabilities = %v, want %v", in.Capabilities, b2KeyCapabilities)
				}
			}
			return b2JSONResponse(t, 200, map[string]string{
				"applicationKeyId": "005app1id",
				"applicationKey":   "K005secret",
				"keyName":          "app1",
			}), nil
		default:
			t.Fatalf("unexpected request to %s", req.URL.String())
			return nil, nil
		}
	}

	id, secret, err := p.MintKey(context.Background(), Target{Principal: "app1", Bucket: "my-bucket"})
	if err != nil {
		t.Fatal(err)
	}
	if id != "005app1id" || secret != "K005secret" {
		t.Fatalf("MintKey = (%q, %q), want (005app1id, K005secret)", id, secret)
	}
	want := []string{"authorize", "list_buckets", "create_key"}
	if len(calls) != len(want) {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
	for i := range want {
		if calls[i] != want[i] {
			t.Fatalf("calls = %v, want %v", calls, want)
		}
	}
}

// An expired auth token (401 expired_auth_token) causes exactly one
// re-authorise, and the retried call carries the fresh token.
func TestExpiredAuthTokenTriggersExactlyOneReauthorise(t *testing.T) {
	p := &b2Provisioner{keyID: "master-id", appKey: "master-key"}
	p.auth = &b2Auth{accountID: "acct1", apiURL: "https://api000.backblazeb2.com", token: "stale-token"}

	var authorizeCalls, deleteCalls int
	p.do = func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == "api.backblazeb2.com" {
			authorizeCalls++
			return b2JSONResponse(t, 200, map[string]any{
				"accountId":          "acct1",
				"authorizationToken": "fresh-token",
				"apiInfo": map[string]any{
					"storageApi": map[string]any{"apiUrl": "https://api000.backblazeb2.com"},
				},
			}), nil
		}
		if strings.HasSuffix(req.URL.Path, "b2_delete_key") {
			deleteCalls++
			if deleteCalls == 1 {
				if got := req.Header.Get("Authorization"); got != "stale-token" {
					t.Fatalf("first delete attempt Authorization = %q, want stale-token", got)
				}
				return b2JSONResponse(t, 401, map[string]any{
					"status": 401, "code": "expired_auth_token", "message": "auth token expired",
				}), nil
			}
			if got := req.Header.Get("Authorization"); got != "fresh-token" {
				t.Fatalf("retried delete Authorization = %q, want fresh-token", got)
			}
			return b2JSONResponse(t, 200, map[string]string{}), nil
		}
		t.Fatalf("unexpected request to %s", req.URL.String())
		return nil, nil
	}

	if err := p.DeleteKey(context.Background(), Target{Principal: "app1", Bucket: "b1"}, "005xyz"); err != nil {
		t.Fatalf("DeleteKey: %v", err)
	}
	if authorizeCalls != 1 {
		t.Fatalf("authorizeCalls = %d, want exactly 1", authorizeCalls)
	}
	if deleteCalls != 2 {
		t.Fatalf("deleteCalls = %d, want 2 (the 401 and its retry)", deleteCalls)
	}
}

// DeleteKey on an already-gone key (B2's bad_request answer to an unknown
// applicationKeyId) is success, not an error.
func TestDeleteKeyAlreadyGoneIsSuccess(t *testing.T) {
	p := &b2Provisioner{}
	p.auth = &b2Auth{accountID: "acct1", apiURL: "https://api000.backblazeb2.com", token: "token1"}
	p.do = func(req *http.Request) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, "b2_delete_key") {
			return b2JSONResponse(t, 400, map[string]any{
				"status": 400, "code": "bad_request", "message": "applicationKeyId not valid: 005gone",
			}), nil
		}
		t.Fatalf("unexpected request to %s", req.URL.String())
		return nil, nil
	}
	if err := p.DeleteKey(context.Background(), Target{Principal: "app1", Bucket: "b1"}, "005gone"); err != nil {
		t.Fatalf("DeleteKey on already-gone key: %v", err)
	}
}

// ReapKeys deletes only keys whose keyName matches t.Principal AND whose
// applicationKeyId is not in keep — a key with a DIFFERENT keyName must
// survive even though it is not in keep either, because ReapKeys must never
// touch another app's (or the operator's own) keys.
func TestReapKeysOnlyTouchesMatchingPrincipalNotInKeep(t *testing.T) {
	p := &b2Provisioner{}
	p.auth = &b2Auth{accountID: "acct1", apiURL: "https://api000.backblazeb2.com", token: "token1"}
	deleted := map[string]bool{}
	p.do = func(req *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(req.URL.Path, "b2_list_keys"):
			return b2JSONResponse(t, 200, map[string]any{
				"keys": []map[string]string{
					{"applicationKeyId": "K1", "keyName": "app1"},
					{"applicationKeyId": "K2", "keyName": "app1"},
					{"applicationKeyId": "OTHER", "keyName": "someone-elses-app"},
				},
				"nextApplicationKeyId": "",
			}), nil
		case strings.HasSuffix(req.URL.Path, "b2_delete_key"):
			var in b2DeleteKeyRequest
			decodeRequestBody(t, req, &in)
			deleted[in.ApplicationKeyID] = true
			return b2JSONResponse(t, 200, map[string]string{}), nil
		default:
			t.Fatalf("unexpected request to %s", req.URL.String())
			return nil, nil
		}
	}

	if err := p.ReapKeys(context.Background(), Target{Principal: "app1", Bucket: "b1"}, []string{"K1"}); err != nil {
		t.Fatal(err)
	}
	if !deleted["K2"] {
		t.Fatal("expected K2 (matching principal, not in keep) to be deleted")
	}
	if deleted["K1"] {
		t.Fatal("K1 is in keep — must not be deleted")
	}
	if deleted["OTHER"] {
		t.Fatal("OTHER has a different keyName — ReapKeys must never touch it, kept or not")
	}
}

// ReapKeys paginates b2_list_keys on nextApplicationKeyId and reaps matching
// keys found on both pages.
func TestReapKeysPaginatesAcrossPages(t *testing.T) {
	p := &b2Provisioner{}
	p.auth = &b2Auth{accountID: "acct1", apiURL: "https://api000.backblazeb2.com", token: "token1"}
	var listCalls int
	deleted := map[string]bool{}
	p.do = func(req *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(req.URL.Path, "b2_list_keys"):
			listCalls++
			var in b2ListKeysRequest
			decodeRequestBody(t, req, &in)
			if listCalls == 1 {
				if in.StartApplicationKeyID != "" {
					t.Fatalf("first list_keys StartApplicationKeyID = %q, want empty", in.StartApplicationKeyID)
				}
				return b2JSONResponse(t, 200, map[string]any{
					"keys":                 []map[string]string{{"applicationKeyId": "K1", "keyName": "app1"}},
					"nextApplicationKeyId": "K1",
				}), nil
			}
			if in.StartApplicationKeyID != "K1" {
				t.Fatalf("second list_keys StartApplicationKeyID = %q, want K1", in.StartApplicationKeyID)
			}
			return b2JSONResponse(t, 200, map[string]any{
				"keys":                 []map[string]string{{"applicationKeyId": "K2", "keyName": "app1"}},
				"nextApplicationKeyId": "",
			}), nil
		case strings.HasSuffix(req.URL.Path, "b2_delete_key"):
			var in b2DeleteKeyRequest
			decodeRequestBody(t, req, &in)
			deleted[in.ApplicationKeyID] = true
			return b2JSONResponse(t, 200, map[string]string{}), nil
		default:
			t.Fatalf("unexpected request to %s", req.URL.String())
			return nil, nil
		}
	}

	if err := p.ReapKeys(context.Background(), Target{Principal: "app1", Bucket: "b1"}, nil); err != nil {
		t.Fatal(err)
	}
	if listCalls != 2 {
		t.Fatalf("listCalls = %d, want 2", listCalls)
	}
	if !deleted["K1"] || !deleted["K2"] {
		t.Fatalf("expected both K1 and K2 deleted (one per page), got %v", deleted)
	}
}

// EnsureUser makes no network call at all — B2 has no user object to
// create — and answers the stable "b2-key-name:<principal>" reference the
// seam's doc promises for a backend with no principal.
func TestEnsureUserMakesNoNetworkCall(t *testing.T) {
	p := &b2Provisioner{do: func(req *http.Request) (*http.Response, error) {
		t.Fatalf("EnsureUser must not make a network call, got request to %s", req.URL.String())
		return nil, nil
	}}
	ref, err := p.EnsureUser(context.Background(), Target{Principal: "app1", Bucket: "b1"})
	if err != nil {
		t.Fatal(err)
	}
	if ref != "b2-key-name:app1" {
		t.Fatalf("EnsureUser ref = %q, want b2-key-name:app1", ref)
	}
}

// Capabilities reports MintsKeys true and IsolationCredential, matching the
// brief exactly.
func TestB2Capabilities(t *testing.T) {
	got := (&b2Provisioner{}).Capabilities()
	want := Capabilities{MintsKeys: true, Isolation: IsolationCredential}
	if got != want {
		t.Fatalf("Capabilities = %+v, want %+v", got, want)
	}
}
