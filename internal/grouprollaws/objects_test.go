package grouprollaws

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/grouproll"
	"github.com/carlosframework/platform/internal/release"
)

// s3Recorder answers S3 REST requests as S3 does: an unsigned HeadBucket
// on any region's endpoint gets a 403 naming the bucket's region (region,
// default the test config's eu-west-1; headStatus and noRegion vary it),
// a request on another region's endpoint gets the 301 PermanentRedirect
// the SDK does not follow, and GETs of objects get status and body.
type s3Recorder struct {
	mu         sync.Mutex
	reqs       []*http.Request // every request but the HeadBuckets
	heads      []*http.Request
	status     int
	body       string
	region     string
	headStatus int
	noRegion   bool
	// redirectBody replaces the 301's body (default a PermanentRedirect).
	redirectBody string
}

func (r *s3Recorder) Do(req *http.Request) (*http.Response, error) {
	region := r.region
	if region == "" {
		region = "eu-west-1"
	}
	header := http.Header{"Content-Type": []string{"application/xml"}}
	if !r.noRegion {
		header.Set("X-Amz-Bucket-Region", region)
	}
	if req.Method == http.MethodHead {
		r.mu.Lock()
		r.heads = append(r.heads, req)
		r.mu.Unlock()
		status := r.headStatus
		if status == 0 {
			status = 403
		}
		return &http.Response{StatusCode: status, Status: http.StatusText(status), Header: header,
			Body: io.NopCloser(bytes.NewReader(nil)), Request: req}, nil
	}
	r.mu.Lock()
	r.reqs = append(r.reqs, req)
	r.mu.Unlock()
	if !strings.Contains(req.URL.Host, "s3."+region+".amazonaws.com") {
		body := `<Error><Code>PermanentRedirect</Code><Message>x</Message><Endpoint>b.s3.` + region + `.amazonaws.com</Endpoint></Error>`
		if r.redirectBody != "" {
			body = r.redirectBody
		}
		return &http.Response{StatusCode: 301, Status: http.StatusText(301), Header: header,
			Body: io.NopCloser(bytes.NewReader([]byte(body))), Request: req}, nil
	}
	status, body := r.status, r.body
	if status != 200 && body == "" {
		body = `<Error><Code>NoSuchKey</Code><Message>x</Message></Error>`
		if status != 404 {
			body = `<Error><Code>InternalError</Code><Message>x</Message></Error>`
		}
	}
	return &http.Response{StatusCode: status, Status: http.StatusText(status),
		Header:  http.Header{"Content-Type": []string{"application/xml"}, "Etag": []string{`"e"`}},
		Body:    io.NopCloser(bytes.NewReader([]byte(body))),
		Request: req}, nil
}

// The edges files are read through the adapter's object store: the
// configured region's S3 endpoint whatever the environment names, every
// failure (a missing object too) an api Uncertain, and no write path.
func TestBucketReadsOnly(t *testing.T) {
	t.Setenv("CARLOS_S3_ENDPOINT", "http://127.0.0.1:9")
	t.Setenv("AWS_ENDPOINT_URL", "http://127.0.0.1:9")
	t.Setenv("AWS_ENDPOINT_URL_S3", "http://127.0.0.1:9")
	rec := &s3Recorder{status: 200, body: `{"v":1}`}
	store := testAdapterWith(t, rec).Bucket("carlos-dev-store")
	body, _, err := store.Get(ctx, "control/edges/g-0123.json")
	if err != nil || string(body) != `{"v":1}` {
		t.Fatalf("Get = %q, %v", body, err)
	}
	if len(rec.reqs) != 1 {
		t.Fatalf("requests = %d", len(rec.reqs))
	}
	q := rec.reqs[0]
	if q.Method != http.MethodGet || !strings.HasPrefix(q.URL.Host, "carlos-dev-store.s3.eu-west-1.amazonaws.com") ||
		q.URL.Path != "/control/edges/g-0123.json" {
		t.Fatalf("request = %s %s%s", q.Method, q.URL.Host, q.URL.Path)
	}
	for _, status := range []int{404, 500, 403} {
		_, _, err := testAdapterWith(t, &s3Recorder{status: status}).Bucket("b").Get(ctx, "k")
		if u := uncertainKey(t, err); u.Key != "api" {
			t.Fatalf("status %d: %v", status, err)
		}
	}
	// Over 4 MiB is the script's output cap.
	big := &s3Recorder{status: 200, body: strings.Repeat("x", outputCap+1)}
	if _, _, err := testAdapterWith(t, big).Bucket("b").Get(ctx, "k"); !uncertainKey(t, err).OutputTooLarge {
		t.Fatalf("over the cap: %v", err)
	}
	rec = &s3Recorder{status: 200}
	store = testAdapterWith(t, rec).Bucket("b")
	if _, err := store.Put(ctx, "k", []byte("x"), ""); refusalKey(t, err) != "unsupported" {
		t.Fatalf("Put = %v", err)
	}
	if err := store.Delete(ctx, "k"); refusalKey(t, err) != "unsupported" {
		t.Fatalf("Delete = %v", err)
	}
	if len(rec.reqs) != 0 {
		t.Fatalf("a write was sent: %d requests", len(rec.reqs))
	}
	var _ grouproll.Objects = testAdapterWith(t, rec)
}

// The flagship's shape: the group in us-east-1, its deployment bucket in
// eu-west-1. The bucket's region is resolved once, by one unsigned
// HeadBucket, and every read of it goes to the eu-west-1 endpoint signed
// for eu-west-1; a bucket in the config's own region uses the config's
// client.
func TestBucketReadsCrossRegion(t *testing.T) {
	rec := &s3Recorder{status: 200, body: `{"v":1}`, region: "eu-west-1"}
	a := testAdapterIn(t, rec, "us-east-1")
	store := a.Bucket("carlos-flagship-store")
	for _, key := range []string{"control/edges/g-1.json", "control/edges/g-2.json"} {
		body, _, err := store.Get(ctx, key)
		if err != nil || string(body) != `{"v":1}` {
			t.Fatalf("Get %s = %q, %v", key, body, err)
		}
	}
	if _, err := a.Bucket("carlos-flagship-store").List(ctx, "control/edges/"); err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(rec.heads) != 1 {
		t.Fatalf("HeadBuckets = %d, want one per bucket per process", len(rec.heads))
	}
	h := rec.heads[0]
	if !strings.HasPrefix(h.URL.Host, "carlos-flagship-store.s3.us-east-1.amazonaws.com") || h.Header.Get("Authorization") != "" {
		t.Fatalf("HeadBucket = %s (Authorization %q), want unsigned on the config region",
			h.URL.Host, h.Header.Get("Authorization"))
	}
	for _, q := range rec.reqs {
		if !strings.HasPrefix(q.URL.Host, "carlos-flagship-store.s3.eu-west-1.amazonaws.com") ||
			!strings.Contains(q.Header.Get("Authorization"), "/eu-west-1/s3/aws4_request") {
			t.Fatalf("read %s %s signed %q, want the bucket's region", q.Method, q.URL.Host, q.Header.Get("Authorization"))
		}
	}
	// A bucket in the config's region: resolved the same way, read there.
	same := &s3Recorder{status: 200, body: `{}`, region: "us-east-1"}
	if _, _, err := testAdapterIn(t, same, "us-east-1").Bucket("carlos-data-us").Get(ctx, "k"); err != nil {
		t.Fatalf("same-region Get: %v", err)
	}
	if q := same.reqs[0]; !strings.HasPrefix(q.URL.Host, "carlos-data-us.s3.us-east-1.amazonaws.com") {
		t.Fatalf("same-region read went to %s", q.URL.Host)
	}
}

// A 301 is never the generic api answer: an unresolvable region and a
// wrong-region answer after resolution are Uncertain(bucket_region) naming
// the bucket, for Get, List and ListDirs alike.
func TestBucketRegionNeverSilent(t *testing.T) {
	reads := map[string]func(release.Store) error{
		"Get":      func(s release.Store) error { _, _, err := s.Get(ctx, "k"); return err },
		"List":     func(s release.Store) error { _, err := s.List(ctx, "p/"); return err },
		"ListDirs": func(s release.Store) error { _, err := s.ListDirs(ctx, "p/"); return err },
	}
	want := func(t *testing.T, what string, err error) {
		t.Helper()
		u := uncertainKey(t, err)
		if u.Key != "bucket_region" || u.Bucket != "carlos-flagship-store" || u.Timeout {
			t.Fatalf("%s: %+v, want bucket_region naming the bucket", what, u)
		}
		if got := err.Error(); !strings.Contains(got, "carlos-flagship-store") {
			t.Fatalf("%s: text %q does not name the bucket", what, got)
		}
		if d := u.Details(); d["bucket"] != "carlos-flagship-store" {
			t.Fatalf("%s: details %v", what, d)
		}
	}
	for name, fn := range reads {
		// No region in the HeadBucket answer: refused before any read.
		rec := &s3Recorder{status: 200, noRegion: true}
		want(t, name+" unresolved", fn(testAdapterIn(t, rec, "us-east-1").Bucket("carlos-flagship-store")))
		if len(rec.reqs) != 0 {
			t.Fatalf("%s: %d reads sent with no region", name, len(rec.reqs))
		}
		// A malformed region is not trusted either.
		rec = &s3Recorder{status: 200, region: "eu-west-1/../x"}
		want(t, name+" malformed", fn(testAdapterIn(t, rec, "us-east-1").Bucket("carlos-flagship-store")))
		// Resolved, then S3 answers 301 (the region moved or was wrong).
		rec = &s3Recorder{status: 200, region: "eu-west-1"}
		a := testAdapterIn(t, rec, "us-east-1")
		a.bucketRegion = map[string]string{"carlos-flagship-store": "eu-central-1"}
		want(t, name+" 301", fn(a.Bucket("carlos-flagship-store")))
	}
	// A 301 whose body overruns the output cap is the cap's answer, not a
	// wrong region (Astra r1 P2).
	big := &s3Recorder{status: 200, region: "eu-west-1", redirectBody: strings.Repeat("x", outputCap+1)}
	a := testAdapterIn(t, big, "us-east-1")
	a.bucketRegion = map[string]string{"carlos-flagship-store": "eu-central-1"}
	if _, _, err := a.Bucket("carlos-flagship-store").Get(ctx, "k"); !uncertainKey(t, err).OutputTooLarge {
		t.Fatalf("301 over the cap: %v", err)
	}
	// The resolution's other failures keep their meaning: a HeadBucket
	// that answers 500 with no region is bucket_region, not api.
	rec := &s3Recorder{headStatus: 500, noRegion: true}
	_, _, err := testAdapterIn(t, rec, "us-east-1").Bucket("carlos-flagship-store").Get(ctx, "k")
	want(t, "head 500", err)
}
