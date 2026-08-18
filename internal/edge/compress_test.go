package edge

import (
	"bufio"
	"compress/gzip"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestAcceptsGzip pins the q-value rules. The two that matter in production
// are `gzip;q=0` (a client explicitly refusing gzip — some corporate proxies
// and old curl invocations send it) and a bare `*`, which admits gzip only
// when its own q is non-zero. A specific token always outranks the wildcard,
// so `gzip;q=0, *` is a refusal however generous the wildcard is.
func TestAcceptsGzip(t *testing.T) {
	for _, tc := range []struct {
		ae   string
		want bool
	}{
		{"", false},
		{"gzip", true},
		{"GZIP", true},
		{"x-gzip", true},
		{"gzip, deflate, br", true},
		{" gzip ; q=0.5 ", true},
		{"gzip;q=0", false},
		{"gzip;q=0.0", false},
		{"gzip;q=0, *", false},
		{"identity", false},
		{"deflate, br", false},
		{"*", true},
		{"*;q=0", false},
		{"deflate, *;q=0.1", true},
	} {
		h := http.Header{}
		if tc.ae != "" {
			h.Set("Accept-Encoding", tc.ae)
		}
		if got := acceptsGzip(h); got != tc.want {
			t.Errorf("acceptsGzip(%q) = %v, want %v", tc.ae, got, tc.want)
		}
	}
}

// TestAcceptsGzipReadsEveryLine: Accept-Encoding may arrive on several lines
// and that is identical in meaning to one comma-joined line (RFC 9110 §5.3).
// Reading it with Header.Get would see only the first, which is the exact bug
// joinHeader exists to prevent for Vary and Cache-Control.
func TestAcceptsGzipReadsEveryLine(t *testing.T) {
	h := http.Header{}
	h.Add("Accept-Encoding", "deflate")
	h.Add("Accept-Encoding", "gzip")
	if !acceptsGzip(h) {
		t.Fatal("gzip on a second Accept-Encoding line was invisible — read every line via joinHeader, not Get")
	}
}

func TestQValue(t *testing.T) {
	for _, tc := range []struct {
		params string
		want   float64
	}{
		{"", 1},
		{"q=1", 1},
		{"q=0", 0},
		{"q=0.5", 0.5},
		{" Q = 0.25 ", 0.25},
		{"q=bogus", 1}, // malformed q is ignored, not treated as a refusal
		{"charset=utf-8", 1},
	} {
		if got := qValue(tc.params); got != tc.want {
			t.Errorf("qValue(%q) = %v, want %v", tc.params, got, tc.want)
		}
	}
}

// TestCompressibleEligibility walks the response-side gate. Each false case
// is a response that would be WRONG or pointless to compress, not merely
// unprofitable — a 206 range body, an already-encoded body, an origin that
// said no-transform.
func TestCompressibleEligibility(t *testing.T) {
	base := func() http.Header {
		h := http.Header{}
		h.Set("Content-Type", "text/css")
		return h
	}
	for _, tc := range []struct {
		name   string
		mutate func(http.Header)
		status int
		want   bool
	}{
		{"plain css", func(http.Header) {}, 200, true},
		{"html error page", func(h http.Header) { h.Set("Content-Type", "text/html; charset=utf-8") }, 404, true},
		{"json api", func(h http.Header) { h.Set("Content-Type", "application/json") }, 200, true},
		{"svg", func(h http.Header) { h.Set("Content-Type", "image/svg+xml") }, 200, true},
		{"long body", func(h http.Header) { h.Set("Content-Length", "4096") }, 200, true},
		{"unknown length", func(h http.Header) { h.Del("Content-Length") }, 200, true},

		{"no content type", func(h http.Header) { h.Del("Content-Type") }, 200, false},
		{"png", func(h http.Header) { h.Set("Content-Type", "image/png") }, 200, false},
		{"event stream", func(h http.Header) { h.Set("Content-Type", "text/event-stream") }, 200, false},
		{"already encoded", func(h http.Header) { h.Set("Content-Encoding", "gzip") }, 200, false},
		{"no-transform", func(h http.Header) { h.Set("Cache-Control", "max-age=60, no-transform") }, 200, false},
		{"short body", func(h http.Header) { h.Set("Content-Length", "512") }, 200, false},
		{"exactly at threshold", func(h http.Header) { h.Set("Content-Length", "1024") }, 200, true},
		{"partial content", func(h http.Header) { h.Set("Content-Range", "bytes 0-99/4096") }, 206, false},
		{"no content", func(http.Header) {}, 204, false},
		{"reset content", func(http.Header) {}, 205, false},
		{"not modified", func(http.Header) {}, 304, false},
	} {
		h := base()
		tc.mutate(h)
		if got := compressible(h, tc.status); got != tc.want {
			t.Errorf("%s: compressible(%v, %d) = %v, want %v", tc.name, h, tc.status, got, tc.want)
		}
	}
}

// TestCompressibleTypeSuffixes: a media type we have never heard of still
// compresses when its structured suffix says it is text underneath.
func TestCompressibleTypeSuffixes(t *testing.T) {
	for _, ct := range []string{
		"application/manifest+json", "application/atom+xml", "application/ld+json",
		"application/vnd.api+json", "text/plain", "application/javascript",
		"application/wasm", "application/xml", "text/css;charset=UTF-8",
	} {
		if !compressibleType(ct) {
			t.Errorf("compressibleType(%q) = false, want true", ct)
		}
	}
	for _, ct := range []string{
		"", "image/png", "video/mp4", "application/octet-stream",
		"application/zip", "font/woff2", "text/event-stream",
	} {
		if compressibleType(ct) {
			t.Errorf("compressibleType(%q) = true, want false", ct)
		}
	}
}

// TestWeakenETag: a gzipped body is a different representation, so its
// validator must not claim byte-equality with the identity one. Weakening
// keeps conditional requests working — the stdlib's If-None-Match check
// compares weakly for GET — while dropping the strong-equality claim a
// Range request would rely on.
func TestWeakenETag(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{`"abc123"`, `W/"abc123"`},
		{`W/"abc123"`, `W/"abc123"`}, // already weak: untouched
		{"", ""},                     // absent: nothing to weaken
	} {
		h := http.Header{}
		if tc.in != "" {
			h.Set("ETag", tc.in)
		}
		weakenETag(h)
		if got := h.Get("ETag"); got != tc.want {
			t.Errorf("weakenETag(%q) -> %q, want %q", tc.in, got, tc.want)
		}
	}
}

// hijackTrackingRecorder is edge_test.go's hijackableRecorder plus a record of
// whether the call actually arrived — this test needs to prove the wrapper
// FORWARDED the hijack, not merely that it did not error.
type hijackTrackingRecorder struct {
	*httptest.ResponseRecorder
	hijacked bool
}

func (h *hijackTrackingRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h.hijacked = true
	return nil, nil, nil
}

// gzipReq builds a request that accepts gzip.
func gzipReq(method, url string) *http.Request {
	r := httptest.NewRequest(method, url, nil)
	r.Header.Set("Accept-Encoding", "gzip")
	return r
}

// TestGzipWriterKeepsCompressionHeadersOffTheCallerMap is THE test this design
// exists for. Every writer wrapper in this package embeds the writer below, so
// Header() returns one shared map all the way down — and maybeStore caches
// rec.Header().Clone(). If the compression headers landed on that shared map,
// the cache would store an IDENTITY body labelled Content-Encoding: gzip and
// serve it to every later visitor as an undecodable response.
func TestGzipWriterKeepsCompressionHeadersOffTheCallerMap(t *testing.T) {
	rec := httptest.NewRecorder()
	g := newGzipWriter(rec, gzipReq("GET", "http://app.test/tokens.css"))
	if g == nil {
		t.Fatal("newGzipWriter returned nil for a gzip-accepting GET")
	}
	g.Header().Set("Content-Type", "text/css")
	g.Header().Set("ETag", `"abc123"`)
	g.Header().Set("Content-Length", "4000")
	g.WriteHeader(http.StatusOK)
	body := strings.Repeat("a{color:red}\n", 400)
	io.WriteString(g, body)
	g.finish()

	if got := g.Header().Get("Content-Encoding"); got != "" {
		t.Errorf("caller-visible Content-Encoding = %q, want empty — the recorder above would cache an identity body labelled gzip", got)
	}
	if got := g.Header().Get("ETag"); got != `"abc123"` {
		t.Errorf("caller-visible ETag = %q, want the strong tag untouched (the cached body IS the identity one)", got)
	}
	if got := g.Header().Get("Content-Length"); got != "4000" {
		t.Errorf("caller-visible Content-Length = %q, want it untouched", got)
	}

	if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
		t.Errorf("client Content-Encoding = %q, want gzip", got)
	}
	if got := rec.Header().Get("Content-Length"); got != "" {
		t.Errorf("client Content-Length = %q, want it dropped — it described the identity body", got)
	}
	if got := rec.Header().Get("Vary"); got != "Accept-Encoding" {
		t.Errorf("client Vary = %q, want Accept-Encoding", got)
	}
	if got := rec.Header().Get("ETag"); got != `W/"abc123"` {
		t.Errorf("client ETag = %q, want the weakened form", got)
	}

	zr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatalf("client body is not gzip: %v", err)
	}
	got, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("read gzip body: %v", err)
	}
	if string(got) != body {
		t.Fatalf("decompressed body differs from what the handler wrote")
	}
	if rec.Body.Len() >= len(body) {
		t.Fatalf("compressed size %d >= identity size %d", rec.Body.Len(), len(body))
	}
}

// TestGzipWriterNilForRequestsThatCanNeverCompress: construction is where the
// request-side questions are settled, once. A nil wrapper means ServeHTTP
// leaves the writer stack exactly as it is today.
func TestGzipWriterNilForRequestsThatCanNeverCompress(t *testing.T) {
	if g := newGzipWriter(httptest.NewRecorder(), httptest.NewRequest("GET", "http://app.test/", nil)); g != nil {
		t.Error("no Accept-Encoding must yield a nil wrapper")
	}
	if g := newGzipWriter(httptest.NewRecorder(), gzipReq("HEAD", "http://app.test/big.css")); g != nil {
		t.Error("HEAD must yield a nil wrapper — there is no body to compress, and its truthful Content-Length is the whole value of the response")
	}
}

// TestGzipWriterPassesThroughIneligibleResponses: an ineligible response must
// be byte-identical to the unwrapped one, headers included.
func TestGzipWriterPassesThroughIneligibleResponses(t *testing.T) {
	rec := httptest.NewRecorder()
	g := newGzipWriter(rec, gzipReq("GET", "http://app.test/logo.png"))
	g.Header().Set("Content-Type", "image/png")
	g.Header().Set("Content-Length", "9")
	g.WriteHeader(http.StatusOK)
	io.WriteString(g, "PNG-BYTES")
	g.finish()

	if got := rec.Header().Get("Content-Encoding"); got != "" {
		t.Errorf("Content-Encoding = %q on an image, want empty", got)
	}
	if got := rec.Header().Get("Content-Length"); got != "9" {
		t.Errorf("Content-Length = %q, want it preserved on a pass-through", got)
	}
	if got := rec.Body.String(); got != "PNG-BYTES" {
		t.Errorf("body = %q, want the identity bytes", got)
	}
}

// TestGzipWriterSilentHandlerStillDeliversHeaders: the handler set headers and
// returned without ever writing. Those headers live in the PRIVATE map, so
// without a sync in finish() the stdlib would emit a bare 200 with none of
// them — X-Carlos-Version included.
func TestGzipWriterSilentHandlerStillDeliversHeaders(t *testing.T) {
	rec := httptest.NewRecorder()
	g := newGzipWriter(rec, gzipReq("GET", "http://app.test/"))
	g.Header().Set("X-Carlos-Version", "abc123")
	g.finish()

	if got := rec.Header().Get("X-Carlos-Version"); got != "abc123" {
		t.Fatalf("X-Carlos-Version = %q, want abc123 — a handler that wrote nothing still lost every header it set", got)
	}
}

// TestGzipWriter1xxDoesNotLatch mirrors recordingResponseWriter.WriteHeader: a
// 103 Early Hints block precedes the final status. Latching it would freeze
// the compression decision on a status that has no body, and the real response
// would then be delivered uncompressed — or worse, with the hints lost, since
// they live in the private map.
func TestGzipWriter1xxDoesNotLatch(t *testing.T) {
	rec := httptest.NewRecorder()
	g := newGzipWriter(rec, gzipReq("GET", "http://app.test/"))
	g.Header().Set("Link", "</tokens.css>; rel=preload")
	g.WriteHeader(http.StatusEarlyHints)

	if got := rec.Header().Get("Link"); got != "</tokens.css>; rel=preload" {
		t.Errorf("early-hints Link = %q, want it forwarded — it was set on the private map", got)
	}

	g.Header().Del("Link")
	g.Header().Set("Content-Type", "text/html")
	g.WriteHeader(http.StatusOK)
	io.WriteString(g, strings.Repeat("<p>hi</p>", 200))
	g.finish()

	if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
		t.Errorf("Content-Encoding = %q after a 103, want gzip — the 1xx latched the decision", got)
	}
	if got := rec.Header().Get("Link"); got != "" {
		t.Errorf("Link = %q, want empty — the final header block replaces the informational one", got)
	}
}

// TestGzipWriterFlushReachesTheClient: a flushed response must actually leave
// the compressor, not sit in its buffer until the handler returns. SSE never
// compresses (content type), but a streamed HTML page does.
func TestGzipWriterFlushReachesTheClient(t *testing.T) {
	rec := httptest.NewRecorder()
	g := newGzipWriter(rec, gzipReq("GET", "http://app.test/stream"))
	g.Header().Set("Content-Type", "text/html")
	g.WriteHeader(http.StatusOK)
	io.WriteString(g, strings.Repeat("<p>chunk</p>", 100))
	g.Flush()

	if rec.Body.Len() == 0 {
		t.Fatal("Flush left the bytes inside the compressor — a streaming response would hang until the handler returned")
	}
	if !rec.Flushed {
		t.Fatal("Flush did not reach the writer below")
	}
	g.finish()
}

// TestGzipWriterForwardsHijack: the upgrade path returns before this wrapper
// is ever built, so this is not a hot path — it exists so the wrapper is never
// itself the reason a hijack fails, matching the convention countingWriter and
// recordingResponseWriter already follow.
func TestGzipWriterForwardsHijack(t *testing.T) {
	rec := &hijackTrackingRecorder{ResponseRecorder: httptest.NewRecorder()}
	g := newGzipWriter(rec, gzipReq("GET", "http://app.test/"))
	if _, _, err := g.Hijack(); err != nil {
		t.Fatalf("Hijack: %v", err)
	}
	if !rec.hijacked {
		t.Fatal("Hijack did not reach the writer below")
	}
}
