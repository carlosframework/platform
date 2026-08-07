package lease

// CARLOS_S3_ENDPOINT tests. Unlike lease_test.go these need no AWS and no
// CARLOS_TEST_S3_BUCKET: the point of the override is that S3 traffic can be
// pointed anywhere, so the test points it at an httptest server and asserts
// the request actually arrives. A regression here — the leaser silently going
// back to real AWS — is exactly what cost this deployment hibernation and the
// whole `carlos instances create` provisioning path.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/benbjohnson/litestream"
	lss3 "github.com/benbjohnson/litestream/s3"
)

// fakeS3 is just enough of S3 for the leaser's three verbs (GET/PUT/DELETE on
// one key) to complete a full acquire-then-release, recording every request so
// a test can assert on where the traffic went.
type fakeS3 struct {
	mu   sync.Mutex
	reqs []string // "METHOD /path"
	body []byte   // last PUT body
}

func (f *fakeS3) record(method, path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, method+" "+path)
}

func (f *fakeS3) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.reqs...)
}

func (f *fakeS3) putBody() []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]byte(nil), f.body...)
}

func newFakeS3(t *testing.T) (*fakeS3, string) {
	t.Helper()
	f := &fakeS3{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.record(r.Method, r.URL.Path)
		switch r.Method {
		case http.MethodGet:
			// No lease on the key yet. The XML body matters: litestream
			// classifies "absent" by the S3 error CODE, and a bare 404 with no
			// body would read as a hard failure instead.
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>` +
				`<Error><Code>NoSuchKey</Code><Message>no such key</Message></Error>`))
		case http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			f.mu.Lock()
			f.body = b
			f.mu.Unlock()
			w.Header().Set("ETag", `"lease-etag"`)
			w.WriteHeader(http.StatusOK)
		case http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(srv.Close)
	return f, srv.URL
}

// fakeCreds plants credentials the AWS default chain will resolve without
// touching the operator's real profile or IMDS — the same isolation instinct
// as carlosTestEnv, applied to the SDK instead of the carlos binary.
func fakeCreds(t *testing.T) {
	t.Helper()
	t.Setenv("AWS_ACCESS_KEY_ID", "test-key")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test-secret")
	t.Setenv("AWS_SESSION_TOKEN", "")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
}

// TestAcquire_ReachesEndpointOverride is the regression test for the bug this
// file exists for: with CARLOS_S3_ENDPOINT set, the lease's lock.json must be
// written through the override — not to real AWS. It asserts on the recorded
// requests, so it fails loudly (rather than hanging on a live AWS dial) if the
// leaser ever stops honouring the endpoint.
func TestAcquire_ReachesEndpointOverride(t *testing.T) {
	f, url := newFakeS3(t)
	fakeCreds(t)
	t.Setenv("CARLOS_S3_ENDPOINT", url)

	// Region deliberately empty: on a compatible store there is no AWS region
	// to inherit, and an unsigned-for-any-region client fails every request.
	held, err := Acquire(context.Background(), "test-bucket", "inst/example.com", "")
	if err != nil {
		t.Fatalf("Acquire against %s: %v", url, err)
	}

	got := f.requests()
	// Path-style addressing: bucket in the path, not the hostname — a
	// compatible store has no per-bucket virtual host.
	wantKey := "/test-bucket/inst/example.com/lock.json"
	var sawGet, sawPut bool
	for _, r := range got {
		switch r {
		case "GET " + wantKey:
			sawGet = true
		case "PUT " + wantKey:
			sawPut = true
		}
	}
	if !sawGet || !sawPut {
		t.Fatalf("lease traffic did not reach the override: got %v, want a GET and a PUT of %s", got, wantKey)
	}

	// The PUT body is the lock itself — proof the acquire really happened
	// here rather than the server merely being probed.
	var lease litestream.Lease
	if err := json.Unmarshal(f.putBody(), &lease); err != nil {
		t.Fatalf("decode written lock.json (%q): %v", f.putBody(), err)
	}
	if lease.Owner == "" {
		t.Errorf("written lease carries no owner: %+v", lease)
	}

	if err := held.Release(context.Background()); err != nil {
		t.Fatalf("Release: %v", err)
	}
	var sawDelete bool
	for _, r := range f.requests() {
		if r == "DELETE "+wantKey {
			sawDelete = true
		}
	}
	if !sawDelete {
		t.Errorf("release did not reach the override: got %v", f.requests())
	}
}

// TestNewLeaserClient_EndpointConfig pins the client options either side of the
// override, because the no-override case is the flagship's production path and
// must stay byte-identical to what it was before endpoint.go existed.
func TestNewLeaserClient_EndpointConfig(t *testing.T) {
	fakeCreds(t)

	t.Run("override sets a path-style base endpoint", func(t *testing.T) {
		t.Setenv("CARLOS_S3_ENDPOINT", "https://fsn1.your-objectstorage.com")
		c, err := newLeaserClient(context.Background(), "eu-central-1")
		if err != nil {
			t.Fatalf("newLeaserClient: %v", err)
		}
		o := c.Options()
		if o.BaseEndpoint == nil || *o.BaseEndpoint != "https://fsn1.your-objectstorage.com" {
			t.Errorf("BaseEndpoint = %v, want the override", o.BaseEndpoint)
		}
		if !o.UsePathStyle {
			t.Error("UsePathStyle = false, want true under an endpoint override")
		}
	})

	t.Run("no override leaves stock AWS addressing", func(t *testing.T) {
		t.Setenv("CARLOS_S3_ENDPOINT", "")
		c, err := newLeaserClient(context.Background(), "eu-west-1")
		if err != nil {
			t.Fatalf("newLeaserClient: %v", err)
		}
		o := c.Options()
		if o.BaseEndpoint != nil {
			t.Errorf("BaseEndpoint = %q, want nil (stock AWS)", *o.BaseEndpoint)
		}
		if o.UsePathStyle {
			t.Error("UsePathStyle = true, want false without an override")
		}
	})
}

// TestNewReplicaClient_EndpointConfig covers the other half of a lease: the
// LTX files beside lock.json. A replica client that ignored the override while
// the leaser honoured it would split one lease across two stores.
func TestNewReplicaClient_EndpointConfig(t *testing.T) {
	t.Run("override", func(t *testing.T) {
		t.Setenv("CARLOS_S3_ENDPOINT", "https://fsn1.your-objectstorage.com")
		c := newReplicaClient("b", "p", "eu-central-1")
		if c.Endpoint != "https://fsn1.your-objectstorage.com" {
			t.Errorf("Endpoint = %q, want the override", c.Endpoint)
		}
		if !c.ForcePathStyle {
			t.Error("ForcePathStyle = false, want true under an endpoint override")
		}
		if c.Bucket != "b" || c.Path != "p" || c.Region != "eu-central-1" {
			t.Errorf("bucket/path/region = %q/%q/%q, want b/p/eu-central-1", c.Bucket, c.Path, c.Region)
		}
	})

	t.Run("no override", func(t *testing.T) {
		t.Setenv("CARLOS_S3_ENDPOINT", "")
		c := newReplicaClient("b", "p", "eu-west-1")
		if c.Endpoint != "" || c.ForcePathStyle {
			t.Errorf("Endpoint/ForcePathStyle = %q/%v, want empty/false without an override", c.Endpoint, c.ForcePathStyle)
		}
	})
}

// TestEffectiveRegion guards the asymmetry that would otherwise appear under
// an override: litestream's replica client defaults its own region for a
// non-AWS store, the leaser's ready-made client cannot.
func TestEffectiveRegion(t *testing.T) {
	tests := []struct {
		name, endpoint, region, want string
	}{
		{"no override keeps the AWS default chain", "", "", ""},
		{"no override keeps an explicit region", "", "eu-west-1", "eu-west-1"},
		{"override keeps an explicit region", "https://s3.example.com", "fsn1", "fsn1"},
		{"override fills an empty region", "https://s3.example.com", "", lss3.DefaultRegion},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("CARLOS_S3_ENDPOINT", tt.endpoint)
			if got := effectiveRegion(tt.region); got != tt.want {
				t.Errorf("effectiveRegion(%q) with endpoint %q = %q, want %q", tt.region, tt.endpoint, got, tt.want)
			}
		})
	}
}
