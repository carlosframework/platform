package edge

import (
	"net/http"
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
