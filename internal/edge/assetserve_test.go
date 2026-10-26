package edge

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/assetcache"
)

// These tests are not acceptance: they commit real entries into a real
// assetcache.Store on t.TempDir() and answer from them through a recorder.

var serveTestStored = time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)

type serveFS struct{}

func (serveFS) Space(string) (uint64, uint64, error) { return 64 << 30, 64 << 30, nil }

func serveStore(t *testing.T) *assetcache.Store {
	t.Helper()
	s, err := assetcache.Open(assetcache.Config{
		Dir:    t.TempDir(),
		Budget: 1 << 30,
		FS:     serveFS{},
		Now:    func() time.Time { return serveTestStored },
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

var serveKey = assetcache.Key{Account: "acct", App: "shop", Gen: "g1", Host: "shop.example.com", Path: "/assets/app.js"}

// serveBody compresses well, so the store keeps a gzip copy when asked.
var serveBody = []byte(strings.Repeat("console.log('hello from the asset cache');\n", 100))

func serveHeader() http.Header {
	return http.Header{
		"Content-Type":  {"text/javascript"},
		"Etag":          {`"v1"`},
		"Cache-Control": {"public, max-age=3600"},
	}
}

// serveEntry commits body under key with header and returns the stored entry.
func serveEntry(t *testing.T, s *assetcache.Store, key assetcache.Key, body []byte, h http.Header, gz bool) *assetcache.Entry {
	t.Helper()
	f, err := s.Reserve(key, int64(len(body)))
	if err != nil {
		t.Fatalf("Reserve: %v", err)
	}
	if _, err := f.Write(body); err != nil {
		t.Fatalf("Write: %v", err)
	}
	m := assetcache.Meta{Header: h, Lifetime: time.Hour, Expires: serveTestStored.Add(time.Hour)}
	if err := f.Commit(m, gz); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	e, ok := s.Get(key)
	if !ok {
		t.Fatal("Get: no entry after Commit")
	}
	return e
}

func serveReq(method string, kv ...string) *http.Request {
	r := httptest.NewRequest(method, "https://shop.example.com/assets/app.js", nil)
	for i := 0; i+1 < len(kv); i += 2 {
		if kv[i+1] != "" {
			r.Header.Set(kv[i], kv[i+1])
		}
	}
	return r
}

func serveAt() time.Time { return serveTestStored.Add(10 * time.Minute) }

func doServe(t *testing.T, e *assetcache.Entry, r *http.Request, result string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	if err := serveAssetEntry(rec, r, e, serveAt(), result); err != nil {
		t.Fatalf("serveAssetEntry: %v", err)
	}
	return rec
}

func gunzipBytes(t *testing.T, b []byte) []byte {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("gunzip: %v", err)
	}
	return out
}

func TestServeAssetEntryHit(t *testing.T) {
	e := serveEntry(t, serveStore(t), serveKey, serveBody, serveHeader(), true)
	rec := doServe(t, e, serveReq("GET"), "hit")
	if rec.Code != 200 {
		t.Fatalf("status = %d", rec.Code)
	}
	if !bytes.Equal(rec.Body.Bytes(), serveBody) {
		t.Fatalf("body differs: %d bytes, want %d", rec.Body.Len(), len(serveBody))
	}
	h := rec.Header()
	if got := h.Get("Carlos-Cache"); got != "hit" {
		t.Errorf("Carlos-Cache = %q, want hit", got)
	}
	if got := h.Get("Age"); got != "600" {
		t.Errorf("Age = %q, want 600", got)
	}
	if got := h.Get("Content-Type"); got != "text/javascript" {
		t.Errorf("Content-Type = %q", got)
	}
	if got := h.Get("ETag"); got != `"v1"` {
		t.Errorf("ETag = %q, want the identity validator", got)
	}
	if got := h.Get("Cache-Control"); got != "public, max-age=3600" {
		t.Errorf("Cache-Control = %q", got)
	}
	if got := h.Get("Content-Length"); got != strconv.Itoa(len(serveBody)) {
		t.Errorf("Content-Length = %q", got)
	}
	if h.Get("Content-Encoding") != "" {
		t.Errorf("Content-Encoding = %q on an identity answer", h.Get("Content-Encoding"))
	}
}

func TestServeAssetEntryGzipWhenAccepted(t *testing.T) {
	e := serveEntry(t, serveStore(t), serveKey, serveBody, serveHeader(), true)
	rec := doServe(t, e, serveReq("GET", "Accept-Encoding", "gzip, br"), "hit")
	h := rec.Header()
	if h.Get("Content-Encoding") != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", h.Get("Content-Encoding"))
	}
	if got := h.Get("ETag"); got != `W/"v1"` {
		t.Errorf("ETag = %q, want the weakened identity validator", got)
	}
	if got := h.Get("Content-Length"); got != strconv.Itoa(rec.Body.Len()) {
		t.Errorf("Content-Length = %q, body is %d bytes", got, rec.Body.Len())
	}
	if !bytes.Equal(gunzipBytes(t, rec.Body.Bytes()), serveBody) {
		t.Error("gunzipped body differs from the identity body")
	}
	if rec.Body.Len() >= len(serveBody) {
		t.Errorf("gzip body is %d bytes, identity is %d", rec.Body.Len(), len(serveBody))
	}
	// gzip refused by q=0 gets identity.
	rec = doServe(t, e, serveReq("GET", "Accept-Encoding", "gzip;q=0"), "hit")
	if rec.Header().Get("Content-Encoding") != "" || !bytes.Equal(rec.Body.Bytes(), serveBody) {
		t.Error("gzip;q=0 was answered with the gzip copy")
	}
}

func TestServeAssetEntryConditional(t *testing.T) {
	e := serveEntry(t, serveStore(t), serveKey, serveBody, serveHeader(), true)

	rec := doServe(t, e, serveReq("GET", "If-None-Match", `"v1"`), "hit")
	if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
		t.Fatalf("identity validator: status %d, %d body bytes; want 304 and none", rec.Code, rec.Body.Len())
	}
	if got := rec.Header().Get("Carlos-Cache"); got != "hit" {
		t.Errorf("304 Carlos-Cache = %q", got)
	}

	rec = doServe(t, e, serveReq("GET", "Accept-Encoding", "gzip", "If-None-Match", `W/"v1"`), "hit")
	if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
		t.Fatalf("weak gzip validator: status %d, %d body bytes; want 304 and none", rec.Code, rec.Body.Len())
	}
	if got := rec.Header().Get("ETag"); got != `W/"v1"` {
		t.Errorf("304 ETag = %q, want the weak validator", got)
	}
	if got := rec.Header().Get("Vary"); got != "Accept-Encoding" {
		t.Errorf("304 Vary = %q", got)
	}

	rec = doServe(t, e, serveReq("GET", "If-None-Match", `"other"`), "hit")
	if rec.Code != 200 {
		t.Errorf("a different validator got %d, want 200", rec.Code)
	}
}

func TestServeAssetEntryIfModifiedSince(t *testing.T) {
	h := serveHeader()
	h.Del("Etag")
	h.Set("Last-Modified", "Fri, 23 Oct 2026 08:00:00 GMT")
	e := serveEntry(t, serveStore(t), serveKey, serveBody, h, false)
	rec := doServe(t, e, serveReq("GET", "If-Modified-Since", "Fri, 23 Oct 2026 08:00:00 GMT"), "hit")
	if rec.Code != http.StatusNotModified {
		t.Fatalf("status = %d, want 304", rec.Code)
	}
	rec = doServe(t, e, serveReq("GET", "If-Modified-Since", "Thu, 22 Oct 2026 08:00:00 GMT"), "hit")
	if rec.Code != 200 {
		t.Fatalf("older If-Modified-Since: status = %d, want 200", rec.Code)
	}
}

func TestServeAssetEntryRange(t *testing.T) {
	e := serveEntry(t, serveStore(t), serveKey, serveBody, serveHeader(), true)
	rec := doServe(t, e, serveReq("GET", "Accept-Encoding", "gzip", "Range", "bytes=5-14"), "hit")
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("status = %d, want 206", rec.Code)
	}
	if !bytes.Equal(rec.Body.Bytes(), serveBody[5:15]) {
		t.Errorf("body = %q, want %q", rec.Body.Bytes(), serveBody[5:15])
	}
	h := rec.Header()
	if got, want := h.Get("Content-Range"), fmt.Sprintf("bytes 5-14/%d", len(serveBody)); got != want {
		t.Errorf("Content-Range = %q, want %q", got, want)
	}
	if h.Get("Content-Encoding") != "" {
		t.Errorf("a range was answered from the gzip copy (Content-Encoding %q)", h.Get("Content-Encoding"))
	}
	if got := h.Get("ETag"); got != `"v1"` {
		t.Errorf("ETag = %q, want the strong identity validator", got)
	}
	if got := h.Get("Vary"); got != "Accept-Encoding" {
		t.Errorf("Vary = %q", got)
	}

	// If-Range with the strong validator keeps the range.
	rec = doServe(t, e, serveReq("GET", "Range", "bytes=0-3", "If-Range", `"v1"`), "hit")
	if rec.Code != http.StatusPartialContent {
		t.Errorf("If-Range with the identity validator: status %d, want 206", rec.Code)
	}

	// Unsatisfiable.
	rec = doServe(t, e, serveReq("GET", "Range", fmt.Sprintf("bytes=%d-", len(serveBody)+10)), "hit")
	if rec.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Errorf("past the end: status %d, want 416", rec.Code)
	}
	if got, want := rec.Header().Get("Content-Range"), fmt.Sprintf("bytes */%d", len(serveBody)); got != want {
		t.Errorf("416 Content-Range = %q, want %q", got, want)
	}
}

func TestServeAssetEntryIfRangeWithWeakETagGetsWholeBody(t *testing.T) {
	e := serveEntry(t, serveStore(t), serveKey, serveBody, serveHeader(), true)
	rec := doServe(t, e, serveReq("GET", "Accept-Encoding", "gzip", "Range", "bytes=0-9", "If-Range", `W/"v1"`), "hit")
	if rec.Code != 200 {
		t.Fatalf("status = %d, want 200 (a weak validator never matches If-Range)", rec.Code)
	}
	if !bytes.Equal(rec.Body.Bytes(), serveBody) {
		t.Errorf("body is %d bytes, want the whole identity body (%d)", rec.Body.Len(), len(serveBody))
	}
	if rec.Header().Get("Content-Encoding") != "" || rec.Header().Get("Content-Range") != "" {
		t.Errorf("Content-Encoding %q, Content-Range %q", rec.Header().Get("Content-Encoding"), rec.Header().Get("Content-Range"))
	}
}

func TestServeAssetEntryMultipleRangesGetTheWholeBody(t *testing.T) {
	e := serveEntry(t, serveStore(t), serveKey, serveBody, serveHeader(), true)
	r := serveReq("GET", "Accept-Encoding", "gzip", "Range", "bytes=0-4, 10-14")
	rec := doServe(t, e, r, "hit")
	if rec.Code != 200 {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); strings.HasPrefix(ct, "multipart/") {
		t.Fatalf("Content-Type = %q: a multipart answer", ct)
	}
	if !bytes.Equal(rec.Body.Bytes(), serveBody) {
		t.Errorf("body is %d bytes, want the whole identity body (%d)", rec.Body.Len(), len(serveBody))
	}
	if rec.Header().Get("Content-Encoding") != "" || rec.Header().Get("Content-Range") != "" {
		t.Errorf("Content-Encoding %q, Content-Range %q", rec.Header().Get("Content-Encoding"), rec.Header().Get("Content-Range"))
	}
	if got := r.Header.Get("Range"); got != "bytes=0-4, 10-14" {
		t.Errorf("the caller's request lost its Range header: %q", got)
	}
	// A single range still works beside it.
	rec = doServe(t, e, serveReq("GET", "Range", "bytes=0-4"), "hit")
	if rec.Code != http.StatusPartialContent {
		t.Errorf("one range: status %d, want 206", rec.Code)
	}
}

func TestServeAssetEntryVaryOnBothRepresentations(t *testing.T) {
	e := serveEntry(t, serveStore(t), serveKey, serveBody, serveHeader(), true)
	for name, r := range map[string]*http.Request{
		"identity": serveReq("GET"),
		"gzip":     serveReq("GET", "Accept-Encoding", "gzip"),
		"range":    serveReq("GET", "Range", "bytes=0-9"),
		"304":      serveReq("GET", "If-None-Match", `"v1"`),
		"head":     serveReq("HEAD"),
	} {
		rec := doServe(t, e, r, "hit")
		if got := rec.Header().Values("Vary"); len(got) != 1 || got[0] != "Accept-Encoding" {
			t.Errorf("%s: Vary = %q, want exactly Accept-Encoding", name, got)
		}
	}
	// An app Vary that already names Accept-Encoding is not repeated.
	h := serveHeader()
	h.Set("Vary", "accept-encoding")
	e2 := serveEntry(t, serveStore(t), serveKey, serveBody, h, true)
	rec := doServe(t, e2, serveReq("GET"), "hit")
	if got := rec.Header().Values("Vary"); len(got) != 1 {
		t.Errorf("Vary = %q, want one line", got)
	}
}

func TestServeAssetEntryNoTransformHasNoGzip(t *testing.T) {
	e := serveEntry(t, serveStore(t), serveKey, serveBody, serveHeader(), false)
	rec := doServe(t, e, serveReq("GET", "Accept-Encoding", "gzip"), "hit")
	if rec.Code != 200 || !bytes.Equal(rec.Body.Bytes(), serveBody) {
		t.Fatalf("status %d, body %d bytes", rec.Code, rec.Body.Len())
	}
	h := rec.Header()
	if h.Get("Content-Encoding") != "" {
		t.Errorf("Content-Encoding = %q", h.Get("Content-Encoding"))
	}
	if h.Get("Vary") != "" {
		t.Errorf("Vary = %q on an entry with a single representation", h.Get("Vary"))
	}
	if got := h.Get("ETag"); got != `"v1"` {
		t.Errorf("ETag = %q, want it left strong", got)
	}
}

func TestServeAssetEntryKeepsCSPAndCORP(t *testing.T) {
	h := serveHeader()
	h.Set("Content-Security-Policy", "default-src 'self'")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Access-Control-Allow-Origin", "*")
	e := serveEntry(t, serveStore(t), serveKey, serveBody, h, true)
	for name, r := range map[string]*http.Request{
		"identity": serveReq("GET"),
		"gzip":     serveReq("GET", "Accept-Encoding", "gzip"),
		"range":    serveReq("GET", "Range", "bytes=0-9"),
		"304":      serveReq("GET", "If-None-Match", `"v1"`),
	} {
		rec := doServe(t, e, r, "hit")
		for k, want := range map[string]string{
			"Content-Security-Policy":      "default-src 'self'",
			"Cross-Origin-Resource-Policy": "same-origin",
			"Access-Control-Allow-Origin":  "*",
		} {
			if got := rec.Header().Get(k); got != want {
				t.Errorf("%s: %s = %q, want %q", name, k, got, want)
			}
		}
	}
}

func TestServeAssetEntryHead(t *testing.T) {
	e := serveEntry(t, serveStore(t), serveKey, serveBody, serveHeader(), true)
	rec := doServe(t, e, serveReq("HEAD"), "hit")
	if rec.Code != 200 || rec.Body.Len() != 0 {
		t.Fatalf("HEAD: status %d, %d body bytes", rec.Code, rec.Body.Len())
	}
	if got := rec.Header().Get("Content-Length"); got != strconv.Itoa(len(serveBody)) {
		t.Errorf("Content-Length = %q, want the identity length", got)
	}
	if rec.Header().Get("Carlos-Cache") != "hit" || rec.Header().Get("Age") != "600" {
		t.Errorf("Carlos-Cache %q, Age %q", rec.Header().Get("Carlos-Cache"), rec.Header().Get("Age"))
	}

	rec = doServe(t, e, serveReq("HEAD", "Accept-Encoding", "gzip"), "hit")
	if rec.Body.Len() != 0 || rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("gzip HEAD: %d body bytes, Content-Encoding %q", rec.Body.Len(), rec.Header().Get("Content-Encoding"))
	}
	full := doServe(t, e, serveReq("GET", "Accept-Encoding", "gzip"), "hit")
	if got, want := rec.Header().Get("Content-Length"), strconv.Itoa(full.Body.Len()); got != want {
		t.Errorf("gzip HEAD Content-Length = %q, the GET sends %s bytes", got, want)
	}
}

func TestServeAssetEntryCarriesNoVersion(t *testing.T) {
	h := serveHeader()
	h.Set("X-Carlos-Version", "v9")
	e := serveEntry(t, serveStore(t), serveKey, serveBody, h, true)
	for _, ae := range []string{"", "gzip"} {
		rec := doServe(t, e, serveReq("GET", "Accept-Encoding", ae), "hit")
		if got := rec.Header().Get("X-Carlos-Version"); got != "" {
			t.Errorf("Accept-Encoding %q: X-Carlos-Version = %q", ae, got)
		}
	}
}

func TestServeAssetEntryReportsTheResultItIsGiven(t *testing.T) {
	e := serveEntry(t, serveStore(t), serveKey, serveBody, serveHeader(), true)
	for _, result := range []string{"hit", "miss"} {
		rec := doServe(t, e, serveReq("GET"), result)
		if got := rec.Header().Get("Carlos-Cache"); got != result {
			t.Errorf("Carlos-Cache = %q, want %q", got, result)
		}
	}
	// A stored Carlos-Cache never wins over the given result.
	h := serveHeader()
	h.Set("Carlos-Cache", "bypass")
	e2 := serveEntry(t, serveStore(t), serveKey, serveBody, h, false)
	rec := doServe(t, e2, serveReq("GET"), "miss")
	if got := rec.Header().Values("Carlos-Cache"); len(got) != 1 || got[0] != "miss" {
		t.Errorf("Carlos-Cache = %q, want exactly miss", got)
	}
}

func TestServeAssetEntryOpenFailureWritesNothing(t *testing.T) {
	s := serveStore(t)
	old := serveEntry(t, s, serveKey, serveBody, serveHeader(), true)
	cur := serveEntry(t, s, serveKey, []byte("replacement body"), serveHeader(), false)
	rec := httptest.NewRecorder()
	if err := serveAssetEntry(rec, serveReq("GET"), old, serveAt(), "hit"); err == nil {
		t.Fatal("serveAssetEntry on a replaced entry returned nil")
	}
	if len(rec.Header()) != 0 || rec.Body.Len() != 0 || rec.Flushed {
		t.Errorf("a failed open wrote: headers %v, %d body bytes, flushed %v", rec.Header(), rec.Body.Len(), rec.Flushed)
	}
	// The current entry has no gzip copy: it serves identity.
	rec = httptest.NewRecorder()
	if err := serveAssetEntry(rec, serveReq("GET", "Accept-Encoding", "gzip"), cur, serveAt(), "hit"); err != nil {
		t.Fatalf("the current entry must serve identity: %v", err)
	}
	if rec.Body.String() != "replacement body" {
		t.Errorf("body = %q", rec.Body.String())
	}
}

func TestServeAssetEntryReleasesItsLease(t *testing.T) {
	s := serveStore(t)
	e := serveEntry(t, s, serveKey, serveBody, serveHeader(), true)
	for _, r := range []*http.Request{
		serveReq("GET"), serveReq("GET", "Accept-Encoding", "gzip"), serveReq("HEAD"),
		serveReq("GET", "If-None-Match", `"v1"`), serveReq("GET", "Range", "bytes=9999999-"),
	} {
		doServe(t, e, r, "hit")
	}
	serveEntry(t, s, serveKey, []byte("replacement body"), serveHeader(), false)
	if st := s.Stats(); st.Retired != 0 {
		t.Errorf("Stats.Retired = %d after replacing an entry that was served from: a reader leaked its lease", st.Retired)
	}
}

// TestServeAssetEntryPreconditionFailed: a 412 has no body, so it must not
// keep the gzip copy's Content-Length or Content-Encoding. The server leg
// reads the body to its end, as a client does, to prove the framing.
func TestServeAssetEntryPreconditionFailed(t *testing.T) {
	h := serveHeader()
	h.Set("Last-Modified", "Fri, 23 Oct 2026 08:00:00 GMT")
	e := serveEntry(t, serveStore(t), serveKey, serveBody, h, true)
	cases := map[string][]string{
		"if-match":             {"If-Match", `"other"`},
		"if-unmodified-since":  {"If-Unmodified-Since", "Thu, 22 Oct 2026 08:00:00 GMT"},
		"if-none-match (304)":  {"If-None-Match", `W/"v1"`},
		"if-modified-since304": {"If-Modified-Since", "Fri, 23 Oct 2026 08:00:00 GMT"},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := serveAssetEntry(w, r, e, serveAt(), "hit"); err != nil {
			t.Errorf("serveAssetEntry: %v", err)
		}
	}))
	defer srv.Close()
	for name, kv := range cases {
		want := http.StatusPreconditionFailed
		if strings.Contains(name, "304") {
			want = http.StatusNotModified
		}
		for _, ae := range []string{"gzip", "identity"} {
			rec := doServe(t, e, serveReq("GET", "Accept-Encoding", ae, kv[0], kv[1]), "hit")
			if rec.Code != want {
				t.Fatalf("%s ae=%q: status %d, want %d", name, ae, rec.Code, want)
			}
			if rec.Body.Len() != 0 {
				t.Errorf("%s ae=%q: %d body bytes", name, ae, rec.Body.Len())
			}
			for _, k := range []string{"Content-Encoding", "Content-Length"} {
				if v := rec.Header().Get(k); v != "" {
					t.Errorf("%s ae=%q: %s = %q on a bodyless answer", name, ae, k, v)
				}
			}
			if rec.Header().Get("Carlos-Cache") != "hit" || rec.Header().Get("Vary") != "Accept-Encoding" {
				t.Errorf("%s ae=%q: Carlos-Cache %q, Vary %q", name, ae, rec.Header().Get("Carlos-Cache"), rec.Header().Get("Vary"))
			}

			req, _ := http.NewRequest("GET", srv.URL, nil)
			req.Header.Set(kv[0], kv[1])
			if ae != "" {
				req.Header.Set("Accept-Encoding", ae) // set by hand: the transport then neither adds gzip nor decodes
			}
			resp, err := srv.Client().Do(req)
			if err != nil {
				t.Fatalf("%s ae=%q: %v", name, ae, err)
			}
			b, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil {
				t.Errorf("%s ae=%q: reading the body: %v", name, ae, err)
			}
			if resp.StatusCode != want || len(b) != 0 {
				t.Errorf("%s ae=%q: over the wire status %d with %d body bytes, want %d with none", name, ae, resp.StatusCode, len(b), want)
			}
		}
	}
}
