package lease_test

import (
	"context"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/leasetest"
)

const (
	stagingAK     = "AKIATEST"
	stagingSecret = "test-secret"
	stagingRegion = "eu-west-2"
)

var stagingCreds = aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
	return aws.Credentials{AccessKeyID: stagingAK, SecretAccessKey: stagingSecret}, nil
})

func hmacSHA(key []byte, s string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(s))
	return h.Sum(nil)
}

// verifySigV4 recomputes the signature of a received request from first
// principles (the AWS spec's canonical request and key derivation, not the
// SDK's code), so the hand-built request is checked against an independent
// reading of what S3 would check. It returns the X-Amz-Date it saw.
func verifySigV4(r *http.Request) error {
	auth := r.Header.Get("Authorization")
	rest, ok := strings.CutPrefix(auth, "AWS4-HMAC-SHA256 ")
	if !ok {
		return fmt.Errorf("authorization %q", auth)
	}
	f := map[string]string{}
	for _, part := range strings.Split(rest, ", ") {
		k, v, _ := strings.Cut(part, "=")
		f[k] = v
	}
	date := r.Header.Get("X-Amz-Date")
	scope := date[:8] + "/" + stagingRegion + "/s3/aws4_request"
	if f["Credential"] != stagingAK+"/"+scope {
		return fmt.Errorf("credential scope %q, want %q", f["Credential"], scope)
	}
	var canon strings.Builder
	canon.WriteString(r.Method + "\n")
	canon.WriteString(strings.SplitN(r.RequestURI, "?", 2)[0] + "\n") // the path as sent: S3 canonicalizes it once-encoded
	canon.WriteString(r.URL.RawQuery + "\n")
	for _, h := range strings.Split(f["SignedHeaders"], ";") {
		v := r.Header.Get(h)
		if h == "host" {
			v = r.Host
		}
		if h == "content-length" {
			v = fmt.Sprint(r.ContentLength)
		}
		canon.WriteString(h + ":" + strings.TrimSpace(v) + "\n")
	}
	canon.WriteString("\n" + f["SignedHeaders"] + "\n" + r.Header.Get("X-Amz-Content-Sha256"))
	sum := sha256.Sum256([]byte(canon.String()))
	sts := "AWS4-HMAC-SHA256\n" + date + "\n" + scope + "\n" + hex.EncodeToString(sum[:])
	k := hmacSHA([]byte("AWS4"+stagingSecret), date[:8])
	k = hmacSHA(k, stagingRegion)
	k = hmacSHA(k, "s3")
	k = hmacSHA(k, "aws4_request")
	if got := hex.EncodeToString(hmacSHA(k, sts)); got != f["Signature"] {
		return fmt.Errorf("signature mismatch\ncanonical request:\n%s", canon.String())
	}
	return nil
}

type recorded struct {
	method, uri, date, payload, contentType, copySource, ifMatch, ifNoneMatch, body string
	sigErr                                                                          error
}

// stagingFixture is a staging mirror over leasetest's local S3, with every
// request recorded and its signature verified on arrival. Optionally an
// override answers instead of the model (a failing S3).
func stagingFixture(t *testing.T, override func(w http.ResponseWriter, r *http.Request) bool) (*lease.StagingMirror, *leasetest.VersionedBucket, func() []recorded) {
	t.Helper()
	bucket := leasetest.NewVersionedBucket()
	bucket.AddBucket("data-uk")
	bucket.AddBucket("data-ie")
	handler, _ := leasetest.NewS3Server(bucket)
	var mu sync.Mutex
	var reqs []recorded
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		reqs = append(reqs, recorded{r.Method, r.RequestURI, r.Header.Get("X-Amz-Date"), r.Header.Get("X-Amz-Content-Sha256"),
			r.Header.Get("Content-Type"), r.Header.Get("X-Amz-Copy-Source"), r.Header.Get("X-Amz-Copy-Source-If-Match"),
			r.Header.Get("If-None-Match"), string(body), verifySigV4(r)})
		mu.Unlock()
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		if override != nil && override(w, r) {
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return lease.NewStagingMirrorAt(srv.URL, stagingRegion, stagingCreds), bucket, func() []recorded {
		mu.Lock()
		defer mu.Unlock()
		return append([]recorded(nil), reqs...)
	}
}

var signAt = time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)

func TestStagingMirrorCopyVersioned(t *testing.T) {
	m, bucket, reqs := stagingFixture(t, nil)
	bucket.Put("data-ie", "instances/h/generations/0 1+a/lvl.ltx", []byte("body"))
	etag := fmt.Sprintf("%x", md5sum("body"))
	ctx := context.Background()
	gotETag, ver, err := m.CopyVersionedAt(ctx, signAt, "data-ie", "instances/h/generations/0 1+a/lvl.ltx", etag, "data-uk", "moves/h/op/replica/x y.ltx")
	if err != nil || gotETag != etag || ver == "" {
		t.Fatalf("copy: etag %q ver %q err %v", gotETag, ver, err)
	}
	if got, _ := bucket.Current("data-uk", "moves/h/op/replica/x y.ltx"); string(got) != "body" {
		t.Fatalf("destination %q", got)
	}
	r := reqs()[0]
	if r.sigErr != nil {
		t.Fatal(r.sigErr)
	}
	if r.date != "20261006T090000Z" || r.payload != "UNSIGNED-PAYLOAD" || r.method != "PUT" {
		t.Fatalf("request %+v", r)
	}
	if r.copySource != "/data-ie/instances/h/generations/0%201%2Ba/lvl.ltx" || r.ifMatch != `"`+etag+`"` {
		t.Fatalf("copy headers: source %q if-match %q", r.copySource, r.ifMatch)
	}
	if r.uri != "/data-uk/moves/h/op/replica/x%20y.ltx" {
		t.Fatalf("destination path %q", r.uri)
	}
	// no source ETag: no precondition header
	if _, _, err := m.CopyVersionedAt(ctx, signAt, "data-ie", "instances/h/generations/0 1+a/lvl.ltx", "", "data-uk", "moves/h/op/replica/z"); err != nil {
		t.Fatal(err)
	}
	if rs := reqs(); rs[1].ifMatch != "" || rs[1].sigErr != nil {
		t.Fatalf("unconditional copy: %+v", rs[1])
	}
}

func md5sum(s string) [16]byte { return md5.Sum([]byte(s)) }

func TestStagingMirrorCopyFailures(t *testing.T) {
	m, bucket, reqs := stagingFixture(t, func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case strings.Contains(r.URL.Path, "late"):
			w.WriteHeader(200)
			io.WriteString(w, "<Error><Code>InternalError</Code><Message>x</Message></Error>")
			return true
		case strings.Contains(r.URL.Path, "boom"):
			w.WriteHeader(503)
			io.WriteString(w, "<Error><Code>SlowDown</Code><Message>x</Message></Error>")
			return true
		case strings.Contains(r.URL.Path, "empty"):
			w.WriteHeader(200)
			return true
		}
		return false
	})
	bucket.Put("data-ie", "k", []byte("body"))
	ctx := context.Background()
	// the source changed since it was listed
	if _, _, err := m.CopyVersionedAt(ctx, signAt, "data-ie", "k", "0000", "data-uk", "d"); !errors.Is(err, lease.ErrCopySourceChanged) {
		t.Fatalf("stale source: %v", err)
	}
	if _, ok := bucket.Current("data-uk", "d"); ok {
		t.Fatal("a stale-source copy landed")
	}
	// a 200 carrying an <Error> body is a failure
	if _, _, err := m.CopyVersionedAt(ctx, signAt, "data-ie", "k", "", "data-uk", "late"); err == nil || !strings.Contains(err.Error(), "InternalError") {
		t.Fatalf("late failure: %v", err)
	}
	if _, _, err := m.CopyVersionedAt(ctx, signAt, "data-ie", "k", "", "data-uk", "empty"); err == nil {
		t.Fatal("a 200 with no result is not a success")
	}
	// any other status names the code, and is sent once (no retry)
	before := len(reqs())
	_, _, err := m.CopyVersionedAt(ctx, signAt, "data-ie", "k", "", "data-uk", "boom")
	if err == nil || !strings.Contains(err.Error(), "SlowDown") || errors.Is(err, lease.ErrCopySourceChanged) {
		t.Fatalf("503: %v", err)
	}
	if n := len(reqs()) - before; n != 1 {
		t.Fatalf("a failing request was sent %d times", n)
	}
}

func TestStagingMirrorPutAndDelete(t *testing.T) {
	m, bucket, reqs := stagingFixture(t, nil)
	ctx := context.Background()
	v1, err := m.PutVersionedAt(ctx, signAt, "data-uk", "moves/h/op/timers/t.json", []byte(`{"a":1}`))
	if err != nil || v1 == "" {
		t.Fatalf("put: %q %v", v1, err)
	}
	v2, err := m.PutVersionedAt(ctx, signAt, "data-uk", "moves/h/op/timers/t.json", []byte(`{"a":2}`))
	if err != nil || v2 == "" || v2 == v1 {
		t.Fatalf("overwrite: %q %v", v2, err)
	}
	sum := sha256.Sum256([]byte(`{"a":1}`))
	r := reqs()[0]
	if r.sigErr != nil || r.payload != hex.EncodeToString(sum[:]) || r.contentType != "application/json" || r.ifNoneMatch != "" || r.body != `{"a":1}` {
		t.Fatalf("put request %+v", r)
	}
	if _, err := m.PutIfAbsentVersionedAt(ctx, signAt, "data-uk", "moves/h/op/move.json", []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if rs := reqs(); rs[2].ifNoneMatch != "*" || rs[2].sigErr != nil {
		t.Fatalf("create-only request %+v", rs[2])
	}
	if _, err := m.PutIfAbsentVersionedAt(ctx, signAt, "data-uk", "moves/h/op/move.json", []byte("{}")); !errors.Is(err, lease.ErrExists) {
		t.Fatalf("second create-only: %v", err)
	}
	// an empty body still signs and lands
	if _, err := m.PutVersionedAt(ctx, signAt, "data-uk", "empty", nil); err != nil {
		t.Fatal(err)
	}
	if err := m.DeleteAt(ctx, signAt, "data-uk", "moves/h/op/timers/t.json"); err != nil {
		t.Fatal(err)
	}
	if _, ok := bucket.Current("data-uk", "moves/h/op/timers/t.json"); ok {
		t.Fatal("still current after DeleteAt")
	}
	for i, r := range reqs() {
		if r.sigErr != nil {
			t.Fatalf("request %d: %v", i, r.sigErr)
		}
	}
	// a missing bucket is an error naming the code
	if _, err := m.PutVersionedAt(ctx, signAt, "nope", "k", []byte("x")); err == nil || !strings.Contains(err.Error(), "NoSuchBucket") {
		t.Fatalf("missing bucket: %v", err)
	}
}

// The signature carries the timestamp it was given and nothing else: the
// same inputs sign identically however much later they are sent, and a
// signAt in the far past is used as is (the mirror reads no clock).
func TestStagingMirrorSignsOnlyAtSignAt(t *testing.T) {
	var auths []string
	m, _, reqs := stagingFixture(t, func(w http.ResponseWriter, r *http.Request) bool {
		auths = append(auths, r.Header.Get("Authorization"))
		return false
	})
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if _, err := m.PutVersionedAt(ctx, signAt, "data-uk", "k", []byte("x")); err != nil {
			t.Fatal(err)
		}
		time.Sleep(1100 * time.Millisecond) // a second boundary passes between sends
	}
	if len(auths) != 2 || auths[0] != auths[1] {
		t.Fatalf("same signAt, different signatures: %q", auths)
	}
	old := time.Date(2001, 1, 2, 3, 4, 5, 0, time.UTC)
	if _, err := m.PutVersionedAt(ctx, old, "data-uk", "k", []byte("x")); err != nil {
		t.Fatal(err)
	}
	if rs := reqs(); rs[2].date != "20010102T030405Z" {
		t.Fatalf("date %q", rs[2].date)
	}
}

// A mutation without a signing time (a caller that bypassed the guard)
// sends nothing.
func TestStagingMirrorRefusesAZeroSignTime(t *testing.T) {
	m, _, reqs := stagingFixture(t, nil)
	ctx := context.Background()
	if _, err := m.PutVersionedAt(ctx, time.Time{}, "data-uk", "k", []byte("x")); err == nil {
		t.Fatal("put signed at the zero time")
	}
	if _, _, err := m.CopyVersionedAt(ctx, time.Time{}, "data-ie", "k", "", "data-uk", "d"); err == nil {
		t.Fatal("copy signed at the zero time")
	}
	if err := m.DeleteAt(ctx, time.Time{}, "data-uk", "k"); err == nil {
		t.Fatal("delete signed at the zero time")
	}
	if n := len(reqs()); n != 0 {
		t.Fatalf("%d requests sent", n)
	}
}

// Get is the ordinary read, delegated.
func TestStagingMirrorGetDelegates(t *testing.T) {
	m, bucket, _ := stagingFixture(t, nil)
	bucket.Put("data-uk", "r", []byte("receipts"))
	got, err := m.Get(context.Background(), "data-uk", "r")
	if err != nil || string(got) != "receipts" {
		t.Fatalf("get: %q %v", got, err)
	}
	if _, err := m.Get(context.Background(), "data-uk", "absent"); !errors.Is(err, lease.ErrMirrorNotFound) {
		t.Fatalf("get of an absent key: %v", err)
	}
}

// A staging bucket must be versioned: a 2xx with no x-amz-version-id is a
// failure for every mutation that is sealed by version, never an empty id.
func TestStagingMirrorRefusesAMissingVersionID(t *testing.T) {
	m, bucket, _ := stagingFixture(t, func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.Contains(r.URL.Path, "unversioned") {
			return false
		}
		if r.Header.Get("X-Amz-Copy-Source") != "" {
			io.WriteString(w, `<CopyObjectResult><ETag>"abc"</ETag></CopyObjectResult>`)
		}
		w.Header().Set("ETag", `"abc"`)
		return true // a 200 with no x-amz-version-id
	})
	bucket.Put("data-ie", "k", []byte("body"))
	ctx := context.Background()
	for name, call := range map[string]func() error{
		"copy": func() error {
			_, _, err := m.CopyVersionedAt(ctx, signAt, "data-ie", "k", "", "data-uk", "unversioned/c")
			return err
		},
		"put": func() error {
			_, err := m.PutVersionedAt(ctx, signAt, "data-uk", "unversioned/p", []byte("x"))
			return err
		},
		"put-if-absent": func() error {
			_, err := m.PutIfAbsentVersionedAt(ctx, signAt, "data-uk", "unversioned/pia", []byte("x"))
			return err
		},
	} {
		if err := call(); err == nil || !strings.Contains(err.Error(), "version id") {
			t.Errorf("%s with no version id: %v", name, err)
		}
	}
}

// Final review finding 4: a versioning-suspended bucket answers every write
// with the version id "null", and the next write to the key overwrites that
// same version. It names no immutable object, so it is refused like a
// missing id, for every mutation that returns one.
func TestStagingMirrorRefusesTheNullVersionID(t *testing.T) {
	m, bucket, _ := stagingFixture(t, func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.Contains(r.URL.Path, "suspended") {
			return false
		}
		// Headers first: a body written before them sends them.
		w.Header().Set("ETag", `"abc"`)
		w.Header().Set("X-Amz-Version-Id", "null")
		if r.Header.Get("X-Amz-Copy-Source") != "" {
			io.WriteString(w, `<CopyObjectResult><ETag>"abc"</ETag></CopyObjectResult>`)
		}
		return true
	})
	bucket.Put("data-ie", "k", []byte("body"))
	ctx := context.Background()
	body := "sealed"
	sum := sha256.Sum256([]byte(body))
	for name, call := range map[string]func() (string, error){
		"copy": func() (string, error) {
			_, v, err := m.CopyVersionedAt(ctx, signAt, "data-ie", "k", "", "data-uk", "suspended/c")
			return v, err
		},
		"put": func() (string, error) {
			return m.PutVersionedAt(ctx, signAt, "data-uk", "suspended/p", []byte("x"))
		},
		"put-reader": func() (string, error) {
			return m.PutReaderVersionedAt(ctx, signAt, "data-uk", "suspended/r", strings.NewReader(body), int64(len(body)), hex.EncodeToString(sum[:]))
		},
		"put-if-absent": func() (string, error) {
			return m.PutIfAbsentVersionedAt(ctx, signAt, "data-uk", "suspended/pia", []byte("x"))
		},
	} {
		v, err := call()
		if err == nil || v != "" || !strings.Contains(err.Error(), "version id") {
			t.Errorf("%s answered with the null version: %q, %v", name, v, err)
		}
	}
	for _, v := range []string{"", "null"} {
		if lease.UsableVersionID(v) {
			t.Errorf("UsableVersionID(%q) = true", v)
		}
	}
	if !lease.UsableVersionID("3HL4kqtJlcpXroDTDmJ+rmSpXd3dIbrHY") {
		t.Error("a real version id is not usable")
	}
}

// A redirect is an error, and it is never followed: no second request,
// whatever the status (a 307/308 would resend the mutation, a 301/302/303
// would turn it into a GET).
func TestStagingMirrorNeverFollowsARedirect(t *testing.T) {
	for _, code := range []int{301, 302, 303, 307, 308} {
		m, bucket, reqs := stagingFixture(t, func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path == "/elsewhere" {
				t.Errorf("a redirect was followed: %s %s", r.Method, r.URL.Path)
			}
			w.Header().Set("Location", "http://"+r.Host+"/elsewhere")
			w.WriteHeader(code)
			return true
		})
		bucket.Put("data-ie", "k", []byte("body"))
		ctx := context.Background()
		_, cerr := m.PutVersionedAt(ctx, signAt, "data-uk", "k", []byte("x"))
		_, _, kerr := m.CopyVersionedAt(ctx, signAt, "data-ie", "k", "", "data-uk", "d")
		_, perr := m.PutIfAbsentVersionedAt(ctx, signAt, "data-uk", "m", []byte("x"))
		derr := m.DeleteAt(ctx, signAt, "data-uk", "k")
		for name, err := range map[string]error{"put": cerr, "copy": kerr, "put-if-absent": perr, "delete": derr} {
			if err == nil || !strings.Contains(err.Error(), fmt.Sprint(code)) {
				t.Errorf("%d on %s: %v", code, name, err)
			}
		}
		if n := len(reqs()); n != 4 {
			t.Errorf("%d: %d requests for 4 calls", code, n)
		}
	}
}

// PutReaderVersionedAt streams a body of a known size and sha256 (the
// sealed archive, kept on disk) under the same single signature: the
// payload hash it signs is the one given, the body lands whole, and a
// reader that ends early is never sent as a complete object.
func TestStagingMirrorPutReader(t *testing.T) {
	m, bucket, reqs := stagingFixture(t, nil)
	ctx := context.Background()
	body := strings.Repeat("sealed ", 1000)
	sum := sha256.Sum256([]byte(body))
	ver, err := m.PutReaderVersionedAt(ctx, signAt, "data-uk", "moves/h/op/files/files-x.sealed", strings.NewReader(body), int64(len(body)), hex.EncodeToString(sum[:]))
	if err != nil || ver == "" {
		t.Fatalf("put: %q %v", ver, err)
	}
	r := reqs()[0]
	if r.sigErr != nil || r.payload != hex.EncodeToString(sum[:]) || r.body != body || r.ifNoneMatch != "" {
		t.Fatalf("request %+v", r.sigErr)
	}
	if got, ok := bucket.Current("data-uk", "moves/h/op/files/files-x.sealed"); !ok || string(got) != body {
		t.Fatalf("not stored: %q", got)
	}
	// A hash that is not 64 hex digits, a negative size, or a zero signing
	// time sends nothing.
	n := len(reqs())
	for _, c := range []struct {
		size int64
		sha  string
		at   time.Time
	}{{int64(len(body)), "nothex", signAt}, {-1, hex.EncodeToString(sum[:]), signAt}, {int64(len(body)), hex.EncodeToString(sum[:]), time.Time{}}} {
		if _, err := m.PutReaderVersionedAt(ctx, c.at, "data-uk", "k", strings.NewReader(body), c.size, c.sha); err == nil {
			t.Fatalf("accepted size %d sha %q at %v", c.size, c.sha, c.at)
		}
	}
	if len(reqs()) != n {
		t.Fatal("a refused put sent a request")
	}
	// A reader shorter than its declared size fails rather than landing a
	// truncated object.
	if _, err := m.PutReaderVersionedAt(ctx, signAt, "data-uk", "short", strings.NewReader("abc"), 10, hex.EncodeToString(sum[:])); err == nil {
		t.Fatal("a short body was accepted")
	}
	if _, ok := bucket.Current("data-uk", "short"); ok {
		t.Fatal("a short body landed")
	}
}
