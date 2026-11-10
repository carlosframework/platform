package grouprollaws

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/grouproll"
)

// s3Recorder answers S3 REST requests: GETs of objects, nothing else.
type s3Recorder struct {
	mu     sync.Mutex
	reqs   []*http.Request
	status int
	body   string
}

func (r *s3Recorder) Do(req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	r.reqs = append(r.reqs, req)
	r.mu.Unlock()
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
