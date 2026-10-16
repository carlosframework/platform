package leasetest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// failingReader yields some bytes and then an error, like a dropped upload.
type failingReader struct{ r io.Reader }

func (f *failingReader) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	if err == io.EOF {
		return n, errors.New("connection reset")
	}
	return n, err
}

func TestS3ServerFailedUploadStoresNothing(t *testing.T) {
	m := NewVersionedBucket()
	m.AddBucket("data")
	h, _ := NewS3Server(m)
	before := m.Snapshot()
	req := httptest.NewRequest(http.MethodPut, "/data/k", &failingReader{strings.NewReader("partial")})
	req.Header.Set("If-None-Match", "*")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code < 400 {
		t.Fatalf("failed upload answered %d", rec.Code)
	}
	if m.Snapshot() != before {
		t.Fatalf("failed upload changed the bucket:\n%s", m.Snapshot())
	}
}

func do(t *testing.T, h http.Handler, method, path string, body string, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// A plain PUT (no If-None-Match) stores a new version beside the existing
// one, as S3 with versioning on does; the create-only PUT keeps refusing
// an existing current object. A plain DELETE adds a delete marker.
func TestS3ServerPlainPutCreatesAVersion(t *testing.T) {
	m := NewVersionedBucket()
	m.AddBucket("data")
	h, _ := NewS3Server(m)
	first := do(t, h, http.MethodPut, "/data/k", "one", nil)
	second := do(t, h, http.MethodPut, "/data/k", "two", nil)
	if first.Code != 200 || second.Code != 200 {
		t.Fatalf("plain puts: %d %d", first.Code, second.Code)
	}
	v1, v2 := first.Header().Get("x-amz-version-id"), second.Header().Get("x-amz-version-id")
	if v1 == "" || v2 == "" || v1 == v2 {
		t.Fatalf("version ids %q %q", v1, v2)
	}
	if got, _ := m.Current("data", "k"); string(got) != "two" {
		t.Fatalf("current %q", got)
	}
	if old, err := m.GetVersion(context.Background(), "data", "k", v1); err != nil || string(old) != "one" {
		t.Fatalf("the first version is gone: %q %v", old, err)
	}
	// a GET naming no version reads the current one
	if rec := do(t, h, http.MethodGet, "/data/k", "", nil); rec.Code != 200 || rec.Body.String() != "two" {
		t.Fatalf("plain get: %d %q", rec.Code, rec.Body.String())
	}
	if rec := do(t, h, http.MethodGet, "/data/absent", "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("plain get of an absent key: %d", rec.Code)
	}
	// the create-only path is unchanged
	if rec := do(t, h, http.MethodPut, "/data/k", "three", map[string]string{"If-None-Match": "*"}); rec.Code != http.StatusPreconditionFailed {
		t.Fatalf("create-only over a current object: %d", rec.Code)
	}
	if rec := do(t, h, http.MethodPut, "/data/fresh", "x", map[string]string{"If-None-Match": "*"}); rec.Code != 200 || rec.Header().Get("x-amz-version-id") == "" {
		t.Fatalf("create-only on a fresh key: %d", rec.Code)
	}
	// a bare DELETE leaves a delete marker, the versions stay
	if rec := do(t, h, http.MethodDelete, "/data/k", "", nil); rec.Code != http.StatusNoContent {
		t.Fatalf("bare delete: %d", rec.Code)
	}
	if _, ok := m.Current("data", "k"); ok {
		t.Fatal("the key still reads after a bare delete")
	}
	if old, err := m.GetVersion(context.Background(), "data", "k", v2); err != nil || string(old) != "two" {
		t.Fatalf("a bare delete removed a version: %q %v", old, err)
	}
}

// A copy that names no source version copies the source's current one, and
// honors x-amz-copy-source-if-match against its ETag (S3's behavior; the
// staging mirror copies this way).
func TestS3ServerCopyOfCurrentVersion(t *testing.T) {
	m := NewVersionedBucket()
	m.AddBucket("src")
	m.AddBucket("dst")
	m.Put("src", "a/b c+d", []byte("body"))
	h, _ := NewS3Server(m)
	src := "/src/a/b%20c%2Bd"
	rec := do(t, h, http.MethodPut, "/dst/out", "", map[string]string{"x-amz-copy-source": src, "x-amz-copy-source-if-match": `"` + md5hex([]byte("body")) + `"`})
	if rec.Code != 200 || rec.Header().Get("x-amz-version-id") == "" || !strings.Contains(rec.Body.String(), md5hex([]byte("body"))) {
		t.Fatalf("copy: %d %q %v", rec.Code, rec.Body.String(), rec.Header())
	}
	rec = do(t, h, http.MethodPut, "/dst/out2", "", map[string]string{"x-amz-copy-source": src, "x-amz-copy-source-if-match": `"deadbeef"`})
	if rec.Code != http.StatusPreconditionFailed || !strings.Contains(rec.Body.String(), "<Code>PreconditionFailed</Code>") {
		t.Fatalf("stale if-match: %d %q", rec.Code, rec.Body.String())
	}
	if _, ok := m.Current("dst", "out2"); ok {
		t.Fatal("a failed precondition copied")
	}
}

// Real S3 rejects a PUT whose body is not the length the request declares,
// or whose sha256 is not the one the request signed, and stores nothing. The
// fake must do the same, or a client that sends a short or altered body looks
// like it succeeded (a transport can hand the server a partial body before it
// fails).
func TestS3ServerValidatesPutBody(t *testing.T) {
	sum := sha256.Sum256([]byte("abcdefghij"))
	good := hex.EncodeToString(sum[:])
	wrong := hex.EncodeToString(make([]byte, 32))
	put := func(h http.Handler, key, body string, declared int64, sha string, extra map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, "/data/"+key, strings.NewReader(body))
		req.ContentLength = declared
		if sha != "" {
			req.Header.Set("x-amz-content-sha256", sha)
		}
		for k, v := range extra {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	for _, c := range []struct {
		name     string
		body     string
		declared int64
		sha      string
		code     string // empty: accepted
	}{
		{"exact", "abcdefghij", 10, good, ""},
		{"unsigned payload", "abcdefghij", 10, "UNSIGNED-PAYLOAD", ""},
		{"no sha header", "abcdefghij", 10, "", ""},
		{"unknown length", "abcdefghij", -1, good, ""},
		{"short body", "abc", 10, good, "IncompleteBody"},
		{"short body unsigned", "abc", 10, "UNSIGNED-PAYLOAD", "IncompleteBody"},
		{"long body", "abcdefghijkl", 10, "", "IncompleteBody"},
		{"wrong sha", "abcdefghij", 10, wrong, "XAmzContentSHA256Mismatch"},
		{"altered body", "abcdefghiX", 10, good, "XAmzContentSHA256Mismatch"},
	} {
		for _, createOnly := range []bool{false, true} {
			m := NewVersionedBucket()
			m.AddBucket("data")
			h, _ := NewS3Server(m)
			extra := map[string]string{}
			if createOnly {
				extra["If-None-Match"] = "*"
			}
			rec := put(h, "k", c.body, c.declared, c.sha, extra)
			_, stored := m.Current("data", "k")
			if c.code == "" {
				if rec.Code != 200 || !stored {
					t.Errorf("%s (create-only %v): %d, stored %v", c.name, createOnly, rec.Code, stored)
				}
				continue
			}
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "<Code>"+c.code+"</Code>") {
				t.Errorf("%s (create-only %v): %d %q, want 400 %s", c.name, createOnly, rec.Code, rec.Body.String(), c.code)
			}
			if stored {
				t.Errorf("%s (create-only %v): a rejected PUT stored the body", c.name, createOnly)
			}
		}
	}
}

// A copy carries no body: its Content-Length must be what arrives and its
// signed sha256 (when a digest) the hash of nothing. A copy that fails the
// check stores nothing.
func TestS3ServerValidatesCopyBody(t *testing.T) {
	empty := sha256.Sum256(nil)
	m := NewVersionedBucket()
	m.AddBucket("src")
	m.AddBucket("dst")
	m.Put("src", "a", []byte("body"))
	h, _ := NewS3Server(m)
	copyWith := func(dst, body string, declared int64, sha string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, "/dst/"+dst, strings.NewReader(body))
		req.ContentLength = declared
		req.Header.Set("x-amz-copy-source", "/src/a")
		if sha != "" {
			req.Header.Set("x-amz-content-sha256", sha)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	if rec := copyWith("ok", "", 0, hex.EncodeToString(empty[:])); rec.Code != 200 {
		t.Fatalf("a well-formed copy: %d %q", rec.Code, rec.Body.String())
	}
	if rec := copyWith("ok2", "", 0, "UNSIGNED-PAYLOAD"); rec.Code != 200 {
		t.Fatalf("an unsigned-payload copy: %d %q", rec.Code, rec.Body.String())
	}
	if rec := copyWith("long", "xyz", 0, ""); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "<Code>IncompleteBody</Code>") {
		t.Fatalf("a copy with a body longer than declared: %d %q", rec.Code, rec.Body.String())
	}
	if rec := copyWith("sha", "", 0, hex.EncodeToString(make([]byte, 32))); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "<Code>XAmzContentSHA256Mismatch</Code>") {
		t.Fatalf("a copy with the wrong sha256: %d %q", rec.Code, rec.Body.String())
	}
	for _, k := range []string{"long", "sha"} {
		if _, ok := m.Current("dst", k); ok {
			t.Fatalf("a rejected copy stored %q", k)
		}
	}
}

func TestS3ServerConditionalReplaceUsesReadETag(t *testing.T) {
	m := NewVersionedBucket()
	m.AddBucket("data")
	h, _ := NewS3Server(m)
	first := do(t, h, http.MethodPut, "/data/lock.json", "expired", map[string]string{"If-None-Match": "*"})
	read := do(t, h, http.MethodGet, "/data/lock.json", "", nil)
	etag := read.Header().Get("ETag")
	if etag == "" || etag != first.Header().Get("ETag") {
		t.Fatal("GET did not return current ETag", etag)
	}
	if got := do(t, h, http.MethodPut, "/data/lock.json", "new-owner", map[string]string{"If-Match": etag}); got.Code != 200 {
		t.Fatal("takeover", got.Code)
	}
	before := m.Snapshot()
	if got := do(t, h, http.MethodPut, "/data/lock.json", "stale-owner", map[string]string{"If-Match": etag}); got.Code != http.StatusPreconditionFailed {
		t.Fatal("stale CAS accepted", got.Code)
	}
	if m.Snapshot() != before {
		t.Fatal("stale CAS mutated versions")
	}
	if got := do(t, h, http.MethodPut, "/data/missing", "new", map[string]string{"If-Match": etag}); got.Code != http.StatusPreconditionFailed {
		t.Fatal("CAS on missing accepted", got.Code)
	}
	do(t, h, http.MethodDelete, "/data/lock.json", "", nil)
	if got := do(t, h, http.MethodPut, "/data/lock.json", "new", map[string]string{"If-Match": etag}); got.Code != http.StatusPreconditionFailed {
		t.Fatal("CAS over delete marker accepted", got.Code)
	}
}
