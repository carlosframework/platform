package objstore

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

// jsonResponse builds an *http.Response carrying body as its JSON-encoded
// content, so a stub linodeDoer can answer a call the way the real API
// would without standing up a server.
func jsonResponse(t *testing.T, status int, body any) *http.Response {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal stub response body: %v", err)
	}
	return &http.Response{
		StatusCode: status,
		Body:       io.NopCloser(bytes.NewReader(data)),
		Header:     make(http.Header),
	}
}

// linodeID parses the trailing path segment of a DELETE URL
// (".../object-storage/keys/7") as an integer, failing the test loudly if
// the URL this file built doesn't end in one.
func linodeID(t *testing.T, path string) int {
	t.Helper()
	parts := strings.Split(path, "/")
	id, err := strconv.Atoi(parts[len(parts)-1])
	if err != nil {
		t.Fatalf("path %q does not end in an integer id: %v", path, err)
	}
	return id
}

// MintKey sends the target's label, the configured region, the target's
// bucket and read_write permissions, and returns the access_key/secret_key
// pair the create response carries.
func TestMintKeySendsLabelRegionBucketPermissions(t *testing.T) {
	var gotMethod, gotPath string
	var gotAuth string
	var gotBody linodeCreateKeyRequest
	p := &linodeProvisioner{
		s3Buckets: s3Buckets{cfg: S3Config{Region: "eu-central-1"}},
		token:     "test-token",
		do: func(req *http.Request) (*http.Response, error) {
			gotMethod = req.Method
			gotPath = req.URL.Path
			gotAuth = req.Header.Get("Authorization")
			if err := json.NewDecoder(req.Body).Decode(&gotBody); err != nil {
				t.Fatalf("decode request body: %v", err)
			}
			return jsonResponse(t, http.StatusOK, linodeKey{
				ID:        42,
				Label:     "acct/app1",
				AccessKey: "AK-MINTED",
				SecretKey: "SECRET-MINTED",
			}), nil
		},
	}

	id, secret, err := p.MintKey(context.Background(), Target{Principal: "acct/app1", Bucket: "app1-bucket"})
	if err != nil {
		t.Fatal(err)
	}
	if gotMethod != http.MethodPost {
		t.Fatalf("method = %q, want POST", gotMethod)
	}
	if gotPath != "/v4/object-storage/keys" {
		t.Fatalf("path = %q, want /v4/object-storage/keys", gotPath)
	}
	if gotAuth != "Bearer test-token" {
		t.Fatalf("Authorization = %q, want Bearer test-token", gotAuth)
	}
	if gotBody.Label != "acct/app1" {
		t.Fatalf("label = %q, want acct/app1", gotBody.Label)
	}
	if len(gotBody.BucketAccess) != 1 {
		t.Fatalf("bucket_access has %d entries, want 1: %+v", len(gotBody.BucketAccess), gotBody.BucketAccess)
	}
	ba := gotBody.BucketAccess[0]
	if ba.Region != "eu-central-1" || ba.BucketName != "app1-bucket" || ba.Permissions != "read_write" {
		t.Fatalf("bucket_access = %+v, want region eu-central-1, bucket app1-bucket, permissions read_write", ba)
	}
	if id != "AK-MINTED" || secret != "SECRET-MINTED" {
		t.Fatalf("MintKey = (%q, %q), want (AK-MINTED, SECRET-MINTED)", id, secret)
	}
}

// DeleteKey resolves the record's access key to Linode's integer id via the
// list, and DELETEs that id — never the access key string itself, which
// Linode's delete endpoint has no way to accept.
func TestDeleteKeyResolvesAccessKeyToIntegerID(t *testing.T) {
	var deletePath string
	var deleteCalled bool
	p := &linodeProvisioner{token: "tok", do: func(req *http.Request) (*http.Response, error) {
		switch req.Method {
		case http.MethodGet:
			return jsonResponse(t, http.StatusOK, linodeKeyList{
				Data: []linodeKey{
					{ID: 7, Label: "acct/app1", AccessKey: "AK-TARGET"},
					{ID: 8, Label: "acct/app1", AccessKey: "AK-OTHER"},
				},
				Page: 1, Pages: 1,
			}), nil
		case http.MethodDelete:
			deleteCalled = true
			deletePath = req.URL.Path
			return jsonResponse(t, http.StatusOK, struct{}{}), nil
		default:
			t.Fatalf("unexpected method %s", req.Method)
			return nil, nil
		}
	}}

	if err := p.DeleteKey(context.Background(), Target{Principal: "acct/app1", Bucket: "b1"}, "AK-TARGET"); err != nil {
		t.Fatal(err)
	}
	if !deleteCalled {
		t.Fatal("expected a DELETE call")
	}
	if got := linodeID(t, deletePath); got != 7 {
		t.Fatalf("deleted linode id = %d, want 7 (AK-TARGET's id)", got)
	}
}

// DeleteKey on a key the list still shows but whose DELETE answers 404 —
// deleted concurrently between the list and the delete — is success, the
// same "already gone" idempotence every backend in this package promises.
func TestDeleteKeyAbsentIs404IsSuccess(t *testing.T) {
	p := &linodeProvisioner{token: "tok", do: func(req *http.Request) (*http.Response, error) {
		switch req.Method {
		case http.MethodGet:
			return jsonResponse(t, http.StatusOK, linodeKeyList{
				Data: []linodeKey{{ID: 9, Label: "acct/app1", AccessKey: "AK-GONE"}},
				Page: 1, Pages: 1,
			}), nil
		case http.MethodDelete:
			return jsonResponse(t, http.StatusNotFound, map[string]string{"errors": "Not found"}), nil
		default:
			t.Fatalf("unexpected method %s", req.Method)
			return nil, nil
		}
	}}

	if err := p.DeleteKey(context.Background(), Target{Principal: "acct/app1", Bucket: "b1"}, "AK-GONE"); err != nil {
		t.Fatalf("DeleteKey on a 404: %v", err)
	}
}

// ReapKeys deletes only keys labelled t.Principal that are not in keep. A
// key sharing the SAME access key value but carrying a DIFFERENT label
// (another app's, or an operator's own hand-made key) must survive
// untouched — the label match is this method's entire safety property, not
// an optimisation over listing.
func TestReapKeysOnlyTouchesMatchingLabelNotKept(t *testing.T) {
	deleted := map[int]bool{}
	p := &linodeProvisioner{token: "tok", do: func(req *http.Request) (*http.Response, error) {
		switch req.Method {
		case http.MethodGet:
			return jsonResponse(t, http.StatusOK, linodeKeyList{
				Data: []linodeKey{
					{ID: 1, Label: "acct/app1", AccessKey: "KEEP"},
					{ID: 2, Label: "acct/app1", AccessKey: "REAP"},
					{ID: 3, Label: "acct/other-app", AccessKey: "REAP"}, // same access key text, different label
				},
				Page: 1, Pages: 1,
			}), nil
		case http.MethodDelete:
			deleted[linodeID(t, req.URL.Path)] = true
			return jsonResponse(t, http.StatusOK, struct{}{}), nil
		default:
			t.Fatalf("unexpected method %s", req.Method)
			return nil, nil
		}
	}}

	if err := p.ReapKeys(context.Background(), Target{Principal: "acct/app1", Bucket: "b1"}, []string{"KEEP"}); err != nil {
		t.Fatal(err)
	}
	if !deleted[2] {
		t.Fatal("expected id 2 (label acct/app1, not kept) to be reaped")
	}
	if deleted[1] {
		t.Fatal("id 1 is in keep and must not be reaped")
	}
	if deleted[3] {
		t.Fatal("id 3 carries a different label and must NEVER be reaped, even though its access key matches a reaped one")
	}
}

// ReapKeys paginates the account-wide list until page == pages, and reaps
// matching keys found on every page, not just the first.
func TestReapKeysPaginatesAcrossTwoPages(t *testing.T) {
	deleted := map[int]bool{}
	var pagesSeen []string
	p := &linodeProvisioner{token: "tok", do: func(req *http.Request) (*http.Response, error) {
		switch req.Method {
		case http.MethodGet:
			page := req.URL.Query().Get("page")
			pagesSeen = append(pagesSeen, page)
			switch page {
			case "1":
				return jsonResponse(t, http.StatusOK, linodeKeyList{
					Data:  []linodeKey{{ID: 101, Label: "acct/app1", AccessKey: "REAP-P1"}},
					Page:  1,
					Pages: 2,
				}), nil
			case "2":
				return jsonResponse(t, http.StatusOK, linodeKeyList{
					Data:  []linodeKey{{ID: 102, Label: "acct/app1", AccessKey: "REAP-P2"}},
					Page:  2,
					Pages: 2,
				}), nil
			default:
				t.Fatalf("unexpected page query %q", page)
				return nil, nil
			}
		case http.MethodDelete:
			deleted[linodeID(t, req.URL.Path)] = true
			return jsonResponse(t, http.StatusOK, struct{}{}), nil
		default:
			t.Fatalf("unexpected method %s", req.Method)
			return nil, nil
		}
	}}

	if err := p.ReapKeys(context.Background(), Target{Principal: "acct/app1", Bucket: "b1"}, nil); err != nil {
		t.Fatal(err)
	}
	if len(pagesSeen) != 2 {
		t.Fatalf("pages requested = %v, want 2 pages", pagesSeen)
	}
	if !deleted[101] || !deleted[102] {
		t.Fatalf("expected keys from both pages reaped, got %v", deleted)
	}
}
