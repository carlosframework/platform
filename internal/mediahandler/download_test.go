package mediahandler

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/media"
)

const mib = 1 << 20

// harness is a handler Config wired to an s3Server on a shared clock.
// Its wait records each resume delay and returns at once; onWait, when
// set, runs inside it.
type harness struct {
	s      *s3Server
	clock  *testClock
	cfg    Config
	mu     sync.Mutex
	logs   []string
	delays []time.Duration
	onWait func()
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{clock: newClock()}
	h.s = newS3(t, h.clock)
	h.cfg = Config{
		Scratch: t.TempDir(),
		HTTP:    h.s.srv.Client(), // compression on: the request must still ask for identity
		Now:     h.clock.Now,
		Logf: func(format string, args ...any) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.logs = append(h.logs, fmt.Sprintf(format, args...))
		},
		wait: func(ctx context.Context, d time.Duration) error {
			h.mu.Lock()
			h.delays = append(h.delays, d)
			fn := h.onWait
			h.mu.Unlock()
			if fn != nil {
				fn()
			}
			return ctx.Err()
		},
	}
	if err := prepareScratch(h.cfg.Scratch); err != nil {
		t.Fatal(err)
	}
	return h
}

func (h *harness) Logs() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.logs...)
}

func (h *harness) Delays() []time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]time.Duration(nil), h.delays...)
}

// download runs download into <scratch>/in/source with a 20 s limit.
func (h *harness) download(t *testing.T, p media.Payload) error {
	t.Helper()
	// 5 s: a handler that read a held body would wait this long and
	// answer the context's error.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return download(ctx, h.cfg.withDefaults(), p, sourcePath(h.cfg))
}

func randomBytes(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

func codeOf(err error) string {
	var je jobError
	if errors.As(err, &je) {
		return je.code
	}
	if errors.Is(err, errGrantExpired) {
		return "errGrantExpired"
	}
	if err == nil {
		return "nil"
	}
	return "other: " + err.Error()
}

// wantNoSource fails t if the scratch source file exists.
func (h *harness) wantNoSource(t *testing.T) {
	t.Helper()
	if _, err := os.Lstat(sourcePath(h.cfg)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("scratch source still there after a failed download (%v)", err)
	}
}

func (h *harness) wantSource(t *testing.T, data []byte) {
	t.Helper()
	got, err := os.ReadFile(sourcePath(h.cfg))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("source on disk is %d bytes and differs from the %d stored", len(got), len(data))
	}
}

func gets(rs []s3Request) []s3Request {
	var out []s3Request
	for _, r := range rs {
		if r.Method == "GET" {
			out = append(out, r)
		}
	}
	return out
}

// TestDownloadSendsTheSignedHeaders: the store sees the signed If-Match
// exactly, Accept-Encoding: identity, Range on a resume, Go's User-Agent
// and nothing else; no header carries anything from the payload. The
// query is the presigned one (the server refuses any other).
func TestDownloadSendsTheSignedHeaders(t *testing.T) {
	h := newHarness(t)
	data := randomBytes(t, 3*mib)
	p := h.s.payload(t, media.PresetVideo720p, data, 8*mib)
	h.s.Cuts = []int64{mib}
	if err := h.download(t, p); err != nil {
		t.Fatalf("download: %s", codeOf(err))
	}
	h.wantSource(t, data)
	h.s.CheckClean(t)
	rs := h.s.Requests()
	if len(rs) != 2 {
		t.Fatalf("%d requests, want 2 (one cut, one resume)", len(rs))
	}
	allowed := map[string]bool{"If-Match": true, "Accept-Encoding": true, "User-Agent": true, "Range": true}
	payloadBits := []string{testExec, media.PresetVideo720p, "uploads", "derived", "media-results", testToken, "X-Amz", "ASIA"}
	for i, r := range rs {
		for k, vs := range r.Header {
			if !allowed[k] {
				t.Errorf("request %d sent header %s", i, k)
			}
			for _, v := range vs {
				for _, bit := range payloadBits {
					if strings.Contains(v, bit) {
						t.Errorf("request %d header %s carries %q from the payload", i, k, bit)
					}
				}
			}
		}
		if got := r.Header.Get("If-Match"); got != `"`+testETag+`"` {
			t.Errorf("request %d If-Match = %q, want the signed value", i, got)
		}
		if got := r.Header.Values("Accept-Encoding"); len(got) != 1 || got[0] != "identity" {
			t.Errorf("request %d Accept-Encoding = %q, want identity (F20)", i, got)
		}
	}
	if rs[0].Header.Get("Range") != "" || rs[1].Header.Get("Range") != fmt.Sprintf("bytes=%d-", mib) {
		t.Errorf("Range = %q then %q, want none then bytes=%d-", rs[0].Header.Get("Range"), rs[1].Header.Get("Range"), mib)
	}

	// F20: a gzip-encoded object arrives as the stored bytes, not
	// inflated, even through a client with compression on.
	t.Run("gzip object", func(t *testing.T) {
		h := newHarness(t)
		var z bytes.Buffer
		zw := gzip.NewWriter(&z)
		zw.Write(bytes.Repeat([]byte("carlos media "), 200000))
		zw.Close()
		stored := z.Bytes()
		p := h.s.payload(t, media.PresetVideo720p, nil, int64(len(stored)))
		h.s.SetSource(stored, testETag, "gzip")
		if err := h.download(t, p); err != nil {
			t.Fatalf("download: %s", codeOf(err))
		}
		h.wantSource(t, stored)
	})

	// The handler's own client asks for no compression, takes no proxy
	// and follows no redirect.
	t.Run("default client", func(t *testing.T) {
		c := defaultHTTPClient()
		tr, ok := c.Transport.(*http.Transport)
		if !ok || !tr.DisableCompression || tr.Proxy != nil || tr.ResponseHeaderTimeout == 0 || tr.DialContext == nil || tr.TLSHandshakeTimeout == 0 {
			t.Fatalf("default transport %+v: want DisableCompression, no proxy, header, dial and TLS timeouts", tr)
		}
		if c.CheckRedirect == nil || c.CheckRedirect(nil, nil) != http.ErrUseLastResponse {
			t.Fatal("default client follows redirects")
		}
		if (Config{}).withDefaults().HTTP.Transport.(*http.Transport).DisableCompression != true {
			t.Fatal("Config's default HTTP is not defaultHTTPClient")
		}
	})

	// A 3xx is answered as it is, whatever the given client would do.
	t.Run("no redirect", func(t *testing.T) {
		h := newHarness(t)
		p := h.s.payload(t, media.PresetVideo720p, randomBytes(t, 1024), mib)
		h.s.OnGet = func(n int) int { return http.StatusTemporaryRedirect }
		if err := h.download(t, p); codeOf(err) != media.CodeSourceUnreadable {
			t.Fatalf("download after a 307 = %s, want source_unreadable", codeOf(err))
		}
		if rs := h.s.Requests(); len(rs) != 1 {
			t.Fatalf("%d requests, want 1: the redirect was followed", len(rs))
		}
		h.s.CheckClean(t)
		h.wantNoSource(t)
	})
}

// TestDownloadResumesUnderIfMatch: an 8 MiB source cut at 1 MiB and 5
// MiB arrives whole; each resume carries If-Match and the Range from the
// bytes written, after 1 s and then 2 s.
func TestDownloadResumesUnderIfMatch(t *testing.T) {
	h := newHarness(t)
	data := randomBytes(t, 8*mib)
	p := h.s.payload(t, media.PresetVideo720p, data, 8*mib)
	h.s.Cuts = []int64{mib, 5 * mib}
	if err := h.download(t, p); err != nil {
		t.Fatalf("download: %s", codeOf(err))
	}
	h.wantSource(t, data)
	h.s.CheckClean(t)
	rs := h.s.Requests()
	wantRange := []string{"", fmt.Sprintf("bytes=%d-", mib), fmt.Sprintf("bytes=%d-", 5*mib)}
	wantStatus := []int{200, 206, 206}
	if len(rs) != len(wantRange) {
		t.Fatalf("%d requests, want %d", len(rs), len(wantRange))
	}
	for i, r := range rs {
		if r.Header.Get("Range") != wantRange[i] || r.Status != wantStatus[i] {
			t.Errorf("request %d: Range %q status %d, want %q %d", i, r.Header.Get("Range"), r.Status, wantRange[i], wantStatus[i])
		}
		if r.Header.Get("If-Match") != `"`+testETag+`"` {
			t.Errorf("request %d: no signed If-Match", i)
		}
	}
	if d := h.Delays(); len(d) != 2 || d[0] != time.Second || d[1] != 2*time.Second {
		t.Errorf("resume delays %v, want [1s 2s]", d)
	}
}

// TestDownloadSourceChanged: the object changes between the cut and the
// resume, so the resume's If-Match answers 412: source_changed, and the
// partial file is removed.
func TestDownloadSourceChanged(t *testing.T) {
	h := newHarness(t)
	data := randomBytes(t, 2*mib)
	p := h.s.payload(t, media.PresetVideo720p, data, 8*mib)
	h.s.Cuts = []int64{mib}
	h.s.OnGet = func(n int) int {
		if n == 2 {
			h.s.SetSource(data, "a-new-etag", "")
		}
		return 0
	}
	if err := h.download(t, p); codeOf(err) != media.CodeSourceChanged {
		t.Fatalf("download = %s, want source_changed", codeOf(err))
	}
	if rs := h.s.Requests(); len(rs) != 2 || rs[1].Status != http.StatusPreconditionFailed {
		t.Fatalf("requests %+v, want a cut GET then a 412", rs)
	}
	h.wantNoSource(t)
}

// TestDownloadCapWhileStreaming: with no Content-Length, a body one byte
// past the cap is source_too_large and the scratch file is removed. A
// chunked body at the cap downloads: its last chunk marks it whole. So do
// one whose size a resume's Content-Range gave, and one with a
// Content-Length.
func TestDownloadCapWhileStreaming(t *testing.T) {
	for _, c := range []struct {
		name    string
		size    int
		chunked bool
		cuts    []int64
		want    string
	}{
		{"one past the cap", mib + 1, true, nil, media.CodeSourceTooLarge},
		{"at the cap, chunked", mib, true, nil, "nil"},
		{"at the cap, size from the resume", mib, true, []int64{mib / 2}, "nil"},
		{"at the cap, Content-Length", mib, false, nil, "nil"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			data := randomBytes(t, c.size)
			p := h.s.payload(t, media.PresetVideo720p, data, mib)
			h.s.Chunked = c.chunked
			h.s.Cuts = c.cuts
			if err := h.download(t, p); codeOf(err) != c.want {
				t.Fatalf("download of %d bytes under a %d cap = %s, want %s", c.size, mib, codeOf(err), c.want)
			}
			if c.want == "nil" {
				h.wantSource(t, data)
			} else {
				h.wantNoSource(t)
			}
		})
	}
}

// TestDownloadContentLengthOverCap: a 200 whose Content-Length is over
// the cap is source_too_large before any byte is read. The server sends
// the headers and then nothing, so a handler that read the body would
// wait until its context ended instead.
func TestDownloadContentLengthOverCap(t *testing.T) {
	h := newHarness(t)
	p := h.s.payload(t, media.PresetVideo720p, randomBytes(t, mib+1), mib)
	h.s.HoldGet = 1
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := download(ctx, h.cfg.withDefaults(), p, sourcePath(h.cfg)); codeOf(err) != media.CodeSourceTooLarge {
		t.Fatalf("download = %s, want source_too_large", codeOf(err))
	}
	h.wantNoSource(t)
}

// TestDownloadAfterExpiryExits75: a resume the store refuses because
// the grant has expired makes Run exit 75 and write no result; nor does
// any transfer begin once the clock reads the expiry.
func TestDownloadAfterExpiryExits75(t *testing.T) {
	run := func(t *testing.T, h *harness, p media.Payload) int {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		return Run(ctx, h.cfg, marshal(t, p))
	}
	noPUT := func(t *testing.T, h *harness) {
		t.Helper()
		for _, r := range h.s.Requests() {
			if r.Method != "GET" {
				t.Errorf("the server saw a %s of %s after the grant expired", r.Method, r.Path)
			}
		}
		if _, ok := h.s.Object(resultPath); ok {
			t.Error("a result object was written")
		}
	}

	t.Run("resume refused after the expiry", func(t *testing.T) {
		h := newHarness(t)
		p := h.s.payload(t, media.PresetVideo720p, randomBytes(t, 2*mib), 8*mib)
		h.s.Cuts = []int64{mib}
		h.s.OnGet = func(n int) int {
			if n == 2 {
				h.clock.Set(h.s.expiry)
			}
			return 0
		}
		if code := run(t, h, p); code != media.ExitGrantExpired {
			t.Fatalf("Run = %d, want %d", code, media.ExitGrantExpired)
		}
		if rs := h.s.Requests(); len(rs) != 2 || rs[1].Status != http.StatusForbidden {
			t.Fatalf("requests %+v, want a cut GET then a 403", rs)
		}
		noPUT(t, h)
		h.wantNoSource(t)
	})

	t.Run("no resume begins at the expiry", func(t *testing.T) {
		h := newHarness(t)
		p := h.s.payload(t, media.PresetVideo720p, randomBytes(t, 2*mib), 8*mib)
		h.s.Cuts = []int64{mib}
		h.onWait = func() { h.clock.Set(h.s.expiry) }
		if code := run(t, h, p); code != media.ExitGrantExpired {
			t.Fatalf("Run = %d, want %d", code, media.ExitGrantExpired)
		}
		if rs := h.s.Requests(); len(rs) != 1 {
			t.Fatalf("%d requests, want 1: a resume began at the expiry", len(rs))
		}
		noPUT(t, h)
	})

	t.Run("no download begins at the expiry", func(t *testing.T) {
		h := newHarness(t)
		p := h.s.payload(t, media.PresetVideo720p, randomBytes(t, 1024), 8*mib)
		h.clock.Set(h.s.expiry)
		if code := run(t, h, p); code != media.ExitGrantExpired {
			t.Fatalf("Run = %d, want %d", code, media.ExitGrantExpired)
		}
		if rs := h.s.Requests(); len(rs) != 0 {
			t.Fatalf("%d requests, want none", len(rs))
		}
	})
}

// TestDownload403BeforeExpiryIsUnreadable: a 403 while the grant is
// live (an infected object, a policy) is source_unreadable, on the first
// GET or on a resume, and never resumed.
func TestDownload403BeforeExpiryIsUnreadable(t *testing.T) {
	for _, at := range []int{1, 2} {
		t.Run(fmt.Sprint("GET ", at), func(t *testing.T) {
			h := newHarness(t)
			p := h.s.payload(t, media.PresetVideo720p, randomBytes(t, 2*mib), 8*mib)
			h.s.Cuts = []int64{mib}
			h.s.OnGet = func(n int) int {
				if n == at {
					return http.StatusForbidden
				}
				return 0
			}
			if err := h.download(t, p); codeOf(err) != media.CodeSourceUnreadable {
				t.Fatalf("download = %s, want source_unreadable", codeOf(err))
			}
			if rs := h.s.Requests(); len(rs) != at {
				t.Fatalf("%d requests, want %d", len(rs), at)
			}
			h.wantNoSource(t)
		})
	}
}

// TestDownloadStatuses: 404 is source_not_found; another 4xx is
// source_unreadable at once; a 5xx is retried as a broken connection,
// from the start when nothing was written.
func TestDownloadStatuses(t *testing.T) {
	for _, c := range []struct {
		status int
		want   string
		reqs   int
	}{
		{http.StatusNotFound, media.CodeSourceNotFound, 1},
		{http.StatusBadRequest, media.CodeSourceUnreadable, 1},
		{http.StatusRequestedRangeNotSatisfiable, media.CodeSourceUnreadable, 1},
		{http.StatusInternalServerError, "nil", 2},
		{http.StatusBadGateway, "nil", 2},
		{http.StatusServiceUnavailable, "nil", 2},
		{http.StatusGatewayTimeout, "nil", 2},
		{dropConnection, "nil", 2},
	} {
		t.Run(fmt.Sprint(c.status), func(t *testing.T) {
			h := newHarness(t)
			data := randomBytes(t, 4096)
			p := h.s.payload(t, media.PresetVideo720p, data, mib)
			h.s.OnGet = func(n int) int {
				if n == 1 {
					return c.status
				}
				return 0
			}
			if err := h.download(t, p); codeOf(err) != c.want {
				t.Fatalf("download = %s, want %s", codeOf(err), c.want)
			}
			rs := h.s.Requests()
			if len(rs) != c.reqs {
				t.Fatalf("%d requests, want %d", len(rs), c.reqs)
			}
			if c.want == "nil" {
				h.wantSource(t, data)
				if rs[1].Header.Get("Range") != "" {
					t.Errorf("a retry with nothing written sent Range %q", rs[1].Header.Get("Range"))
				}
				if d := h.Delays(); len(d) != 1 || d[0] != time.Second {
					t.Errorf("delays %v, want [1s]", d)
				}
			}
		})
	}
	t.Run("missing object", func(t *testing.T) {
		h := newHarness(t)
		p := h.s.payload(t, media.PresetVideo720p, nil, mib)
		h.s.mu.Lock()
		delete(h.s.objects, srcPath)
		h.s.mu.Unlock()
		if err := h.download(t, p); codeOf(err) != media.CodeSourceNotFound {
			t.Fatalf("download = %s, want source_not_found", codeOf(err))
		}
	})
}

// TestDownloadResumeMustContinue: each wrong answer to a resume is
// refused. Where the fault is in the headers, the server then holds the
// body, so a handler that read it would hang to its context instead: the
// refusal comes before a byte is written.
func TestDownloadResumeMustContinue(t *testing.T) {
	for _, c := range []struct {
		name         string
		firstChunked bool
		fault        func(*s3Server)
		want         string
	}{
		{"range ignored (200)", true, func(s *s3Server) { s.IgnoreRange, s.HoldGet = true, 2 }, media.CodeUnreadable},
		{"another offset", false, func(s *s3Server) { s.SkewRange, s.HoldGet = 1, 2 }, media.CodeUnreadable},
		{"total grew", false, func(s *s3Server) { s.TotalLie, s.HoldGet = 1, 2 }, media.CodeUnreadable},
		{"total shrank", false, func(s *s3Server) { s.TotalLie, s.HoldGet = -1000, 2 }, media.CodeUnreadable},
		{"range ends before the object", false, func(s *s3Server) { s.ShortRange, s.HoldGet = 2, 2 }, media.CodeUnreadable},
		{"Content-Length is not the range's", false, func(s *s3Server) { s.LengthLie, s.HoldGet = 1, 2 }, media.CodeUnreadable},
		{"total over the cap", true, func(s *s3Server) { s.TotalLie, s.HoldGet = 8*mib, 2 }, media.CodeSourceTooLarge},
		{"no ETag", false, func(s *s3Server) { s.NoETag, s.HoldGet = true, 2 }, media.CodeUnreadable},
		// A chunked body that ends cleanly short of its Content-Range.
		{"body short of its range", false, func(s *s3Server) { s.Chunked, s.TrimBody = true, 1 }, media.CodeUnreadable},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			// The cap is the source's size, so a resume that started the
			// body again would also pass it.
			p := h.s.payload(t, media.PresetVideo720p, randomBytes(t, 2*mib), 2*mib)
			h.s.Cuts = []int64{mib}
			h.s.Chunked = c.firstChunked
			h.s.OnGet = func(n int) int {
				if n == 2 {
					h.s.mu.Lock()
					c.fault(h.s)
					h.s.mu.Unlock()
				}
				return 0
			}
			if err := h.download(t, p); codeOf(err) != c.want {
				t.Fatalf("download = %s, want %s", codeOf(err), c.want)
			}
			if rs := h.s.Requests(); len(rs) != 2 {
				t.Fatalf("%d requests, want 2", len(rs))
			}
			h.wantNoSource(t)
		})
	}
}

// TestDownloadUnknownSizeIsNeverWhole is Astra's case: a chunked first
// answer breaks after 4 bytes, and the resume answers "bytes 4-5/*" with
// 2 bytes and a clean end. Nothing ever gave the object's size, so the
// download fails rather than keep 6 bytes of a 10-byte object.
//
// The held variant answers "bytes 4-9/*" (the whole rest) and then sends
// nothing: the "*" is refused from the headers, before a byte is read.
func TestDownloadUnknownSizeIsNeverWhole(t *testing.T) {
	for _, held := range []bool{false, true} {
		t.Run(fmt.Sprint("held ", held), func(t *testing.T) {
			h := newHarness(t)
			p := h.s.payload(t, media.PresetVideo720p, []byte("0123456789"), mib)
			h.s.Chunked = true
			h.s.Cuts = []int64{4}
			h.s.NoTotal = true
			if held {
				h.s.HoldGet = 2
			} else {
				h.s.ShortRange = 2
			}
			if err := h.download(t, p); codeOf(err) != media.CodeUnreadable {
				t.Fatalf("download = %s, want unreadable", codeOf(err))
			}
			rs := h.s.Requests()
			if len(rs) != 2 || rs[1].Header.Get("Range") != "bytes=4-" {
				t.Fatalf("requests %+v, want a cut GET then a resume from 4", rs)
			}
			h.wantNoSource(t)
		})
	}
}

// TestDownloadFirstAnswerMustBeFramed: a 200 delimited only by the
// connection's close, and a 206 to a GET that sent no Range, are
// unreadable before any byte is read (the server then sends nothing).
func TestDownloadFirstAnswerMustBeFramed(t *testing.T) {
	for _, c := range []struct {
		name  string
		fault func(*s3Server)
	}{
		{"close-delimited 200", func(s *s3Server) { s.CloseDelimited = true }},
		{"206 with no Range", func(s *s3Server) { s.PartialFirst, s.HoldGet = true, 1 }},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			p := h.s.payload(t, media.PresetVideo720p, randomBytes(t, 4096), mib)
			c.fault(h.s)
			if err := h.download(t, p); codeOf(err) != media.CodeUnreadable {
				t.Fatalf("download = %s, want unreadable", codeOf(err))
			}
			if rs := h.s.Requests(); len(rs) != 1 {
				t.Fatalf("%d requests, want 1", len(rs))
			}
			h.wantNoSource(t)
		})
	}
}

// TestDownloadRefusesAChangedETag: a store that ignores If-Match and
// answers another object's ETag is source_changed before a byte of it is
// written, on the first GET or on a resume (which here also brings
// different bytes). The server holds the body after the headers.
func TestDownloadRefusesAChangedETag(t *testing.T) {
	for _, at := range []int{1, 2} {
		t.Run(fmt.Sprint("GET ", at), func(t *testing.T) {
			h := newHarness(t)
			p := h.s.payload(t, media.PresetVideo720p, randomBytes(t, 2*mib), 8*mib)
			h.s.Cuts = []int64{mib}
			h.s.IgnoreIfMatch = true
			h.s.OnGet = func(n int) int {
				if n == at {
					h.s.SetSource(randomBytes(t, 2*mib), "another-etag", "")
					h.s.mu.Lock()
					h.s.HoldGet = at
					h.s.mu.Unlock()
				}
				return 0
			}
			if err := h.download(t, p); codeOf(err) != media.CodeSourceChanged {
				t.Fatalf("download = %s, want source_changed", codeOf(err))
			}
			if rs := h.s.Requests(); len(rs) != at {
				t.Fatalf("%d requests, want %d", len(rs), at)
			}
			h.wantNoSource(t)
		})
	}
}

// fakeIdle stands in for the idle timer: the test fires it by hand when
// the server has stalled (stall), and a timer armed after that fires at
// once.
type fakeIdle struct {
	mu        sync.Mutex
	armed     bool
	fire      func()
	stalled   bool
	durations []time.Duration
	resets    int
}

type fakeIdleTimer struct {
	fi *fakeIdle
	f  func()
}

func (fi *fakeIdle) new(d time.Duration, f func()) idleTimer {
	fi.mu.Lock()
	defer fi.mu.Unlock()
	fi.durations = append(fi.durations, d)
	return &fakeIdleTimer{fi: fi, f: f}
}

func (t *fakeIdleTimer) Reset(time.Duration) bool {
	t.fi.mu.Lock()
	defer t.fi.mu.Unlock()
	t.fi.armed, t.fi.fire = true, t.f
	t.fi.resets++
	if t.fi.stalled {
		t.fi.stalled = false
		t.f()
	}
	return false
}

func (t *fakeIdleTimer) Stop() bool {
	t.fi.mu.Lock()
	defer t.fi.mu.Unlock()
	t.fi.armed = false
	return false
}

// stall fires the armed timer, or the next one armed.
func (fi *fakeIdle) stall() {
	fi.mu.Lock()
	defer fi.mu.Unlock()
	if fi.armed {
		fi.fire()
		return
	}
	fi.stalled = true
}

// TestDownloadIdleTimeoutResumes: a body that stops sending is, once the
// idle timer (60 s) fires, a broken connection: the download resumes
// from the bytes written and completes.
func TestDownloadIdleTimeoutResumes(t *testing.T) {
	h := newHarness(t)
	fi := &fakeIdle{}
	h.cfg.idle = fi.new
	data := randomBytes(t, 2*mib)
	p := h.s.payload(t, media.PresetVideo720p, data, 8*mib)
	h.s.StallAt = mib
	go func() {
		<-h.s.Stalled
		fi.stall()
	}()
	if err := h.download(t, p); err != nil {
		t.Fatalf("download: %s", codeOf(err))
	}
	h.wantSource(t, data)
	rs := h.s.Requests()
	if len(rs) != 2 {
		t.Fatalf("%d requests, want 2 (a stalled GET and a resume)", len(rs))
	}
	var from int64
	if _, err := fmt.Sscanf(rs[1].Header.Get("Range"), "bytes=%d-", &from); err != nil || from < 1 || from > mib {
		t.Fatalf("resume Range %q, want bytes=N- with 0 < N <= %d", rs[1].Header.Get("Range"), mib)
	}
	if d := h.Delays(); len(d) != 1 || d[0] != time.Second {
		t.Errorf("delays %v, want [1s]", d)
	}
	fi.mu.Lock()
	defer fi.mu.Unlock()
	for _, d := range fi.durations {
		if d != 60*time.Second {
			t.Errorf("idle timer of %v, want 60s", d)
		}
	}
}

// TestDownloadRefusesAnUnsignedSource: the source transfer must carry
// exactly one strong If-Match that its query signs; anything else is
// engine_failed before any request. A lower-case header name is fine.
func TestDownloadRefusesAnUnsignedSource(t *testing.T) {
	for _, c := range []struct {
		name  string
		fault func(*media.Transfer)
		want  string
	}{
		{"no If-Match", func(s *media.Transfer) { delete(s.Header, "If-Match") }, media.CodeEngineFailed},
		{"two If-Match", func(s *media.Transfer) { s.Header["if-match"] = s.Header["If-Match"] }, media.CodeEngineFailed},
		{"weak", func(s *media.Transfer) { s.Header["If-Match"] = `W/"` + testETag + `"` }, media.CodeEngineFailed},
		{"unquoted", func(s *media.Transfer) { s.Header["If-Match"] = testETag }, media.CodeEngineFailed},
		{"empty", func(s *media.Transfer) { s.Header["If-Match"] = `""` }, media.CodeEngineFailed},
		{"not signed", func(s *media.Transfer) {
			s.Query = strings.Replace(s.Query, "X-Amz-SignedHeaders=host%3Bif-match", "X-Amz-SignedHeaders=host", 1)
		}, media.CodeEngineFailed},
		{"lower-case name", func(s *media.Transfer) {
			s.Header["if-match"] = s.Header["If-Match"]
			delete(s.Header, "If-Match")
		}, "nil"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			data := randomBytes(t, 4096)
			p := h.s.payload(t, media.PresetVideo720p, data, mib)
			src := p.Transfers.Source
			src.Header = map[string]string{}
			for k, v := range p.Transfers.Source.Header {
				src.Header[k] = v
			}
			if !strings.Contains(src.Query, "X-Amz-SignedHeaders=host%3Bif-match") {
				t.Fatal("the test payload's source query changed shape")
			}
			c.fault(&src)
			p.Transfers.Source = src
			if err := h.download(t, p); codeOf(err) != c.want {
				t.Fatalf("download = %s, want %s", codeOf(err), c.want)
			}
			if c.want == "nil" {
				h.wantSource(t, data)
				return
			}
			if n := len(h.s.Requests()); n != 0 {
				t.Fatalf("%d requests, want none", n)
			}
			h.wantNoSource(t)
		})
	}
}

// TestDownloadUnparsableURL: a source URL Go cannot parse is
// engine_failed with no request, and the error does not quote it.
func TestDownloadUnparsableURL(t *testing.T) {
	h := newHarness(t)
	p := h.s.payload(t, media.PresetVideo720p, randomBytes(t, 1024), mib)
	p.Transfers.Source.URL = h.s.srv.URL + "/src/%zz"
	err := h.download(t, p)
	if codeOf(err) != media.CodeEngineFailed {
		t.Fatalf("download = %s, want engine_failed", codeOf(err))
	}
	if strings.Contains(err.Error(), "%zz") || strings.Contains(err.Error(), h.s.srv.URL) {
		t.Fatalf("error %q quotes the URL", err)
	}
	if n := len(h.s.Requests()); n != 0 {
		t.Fatalf("%d requests, want none", n)
	}
	h.wantNoSource(t)
}

func TestContentRange(t *testing.T) {
	for h, want := range map[string]struct {
		start, end, total int64
		ok                bool
	}{
		"bytes 0-9/10":    {0, 9, 10, true},
		"bytes 4-9/10":    {4, 9, 10, true},
		"bytes 4-5/*":     {4, 5, -1, true},
		"bytes 5-4/10":    {ok: false}, // end < start
		"bytes 0-9/9":     {ok: false}, // total <= end
		"bytes 0-9/0":     {ok: false},
		"bytes -1-9/10":   {ok: false},
		"bytes 0-9":       {ok: false},
		"bytes */10":      {ok: false},
		"items 0-9/10":    {ok: false},
		"bytes 0-x/10":    {ok: false},
		"bytes 0-9/ten":   {ok: false},
		"":                {ok: false},
		"bytes 0-9/10 ":   {ok: false},
		"bytes 00-9/10":   {0, 9, 10, true},
		"bytes 0-9/10/11": {ok: false},
	} {
		s, e, tot, ok := contentRange(h)
		if ok != want.ok || ok && (s != want.start || e != want.end || tot != want.total) {
			t.Errorf("contentRange(%q) = %d %d %d %v, want %+v", h, s, e, tot, ok, want)
		}
	}
}

// TestS3ServerChecksSignedHeaderValues: the test store refuses (403) and
// records a request whose signed header is missing, repeated or has
// another value, for a GET and for a PUT, and honours If-None-Match.
// Task 6's upload tests rely on it.
func TestS3ServerChecksSignedHeaderValues(t *testing.T) {
	h := newHarness(t)
	p := h.s.payload(t, media.PresetVideo720p, randomBytes(t, 1024), mib)
	tr := p.Transfers
	send := func(method string, x media.Transfer, header map[string][]string) int {
		t.Helper()
		req, err := http.NewRequest(method, tr.URL(x), strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		for k, vs := range header {
			for _, v := range vs {
				req.Header.Add(k, v)
			}
		}
		resp, err := h.s.srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	good := `"` + testETag + `"`
	for _, c := range []struct {
		name   string
		method string
		x      media.Transfer
		header map[string][]string
		want   int
		bad    bool
	}{
		{"GET right", "GET", tr.Source, map[string][]string{"If-Match": {good}}, 200, false},
		{"GET no If-Match", "GET", tr.Source, nil, 403, true},
		{"GET other If-Match", "GET", tr.Source, map[string][]string{"If-Match": {`"other"`}}, 403, true},
		{"GET two If-Match", "GET", tr.Source, map[string][]string{"If-Match": {good, good}}, 403, true},
		{"PUT other Content-Type", "PUT", tr.Result, map[string][]string{"Content-Type": {"text/plain"}, "If-None-Match": {"*"}}, 403, true},
		{"PUT no If-None-Match", "PUT", tr.Result, map[string][]string{"Content-Type": {"application/json"}}, 403, true},
		{"PUT right", "PUT", tr.Result, map[string][]string{"Content-Type": {"application/json"}, "If-None-Match": {"*"}}, 200, false},
		{"PUT again", "PUT", tr.Result, map[string][]string{"Content-Type": {"application/json"}, "If-None-Match": {"*"}}, 412, false},
	} {
		before := len(h.s.Problems())
		if got := send(c.method, c.x, c.header); got != c.want {
			t.Errorf("%s: status %d, want %d", c.name, got, c.want)
		}
		if recorded := len(h.s.Problems()) > before; recorded != c.bad {
			t.Errorf("%s: problem recorded %v, want %v", c.name, recorded, c.bad)
		}
	}
}

// TestDownloadGivesUpAfter20Resumes: a body that breaks 21 times is
// unreadable after exactly 20 resumes, each from the bytes written, with
// the delays 1, 2, 4, 8 s and then 10 s.
func TestDownloadGivesUpAfter20Resumes(t *testing.T) {
	h := newHarness(t)
	p := h.s.payload(t, media.PresetVideo720p, randomBytes(t, 64*1024), mib)
	for i := 1; i <= 21; i++ {
		h.s.Cuts = append(h.s.Cuts, int64(i*1000))
	}
	if err := h.download(t, p); codeOf(err) != media.CodeUnreadable {
		t.Fatalf("download = %s, want unreadable", codeOf(err))
	}
	rs := h.s.Requests()
	if len(rs) != 21 {
		t.Fatalf("%d requests, want 21 (one GET and 20 resumes)", len(rs))
	}
	for i := 1; i < len(rs); i++ {
		if want := fmt.Sprintf("bytes=%d-", i*1000); rs[i].Header.Get("Range") != want {
			t.Errorf("resume %d Range %q, want %q", i, rs[i].Header.Get("Range"), want)
		}
	}
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second}
	for len(want) < 20 {
		want = append(want, 10*time.Second)
	}
	if got := h.Delays(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("delays %v, want %v", got, want)
	}
	h.wantNoSource(t)
}

// TestDownloadNeverReplacesAFile: the source path is created, never
// opened through something already there.
func TestDownloadNeverReplacesAFile(t *testing.T) {
	h := newHarness(t)
	p := h.s.payload(t, media.PresetVideo720p, randomBytes(t, 1024), mib)
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, sourcePath(h.cfg)); err != nil {
		t.Fatal(err)
	}
	if err := h.download(t, p); codeOf(err) != media.CodeEngineFailed {
		t.Fatalf("download over a link = %s, want engine_failed", codeOf(err))
	}
	if b, _ := os.ReadFile(outside); string(b) != "keep" {
		t.Fatalf("the link's target was written: %q", b)
	}
	if len(h.s.Requests()) != 0 {
		t.Fatal("a request was made")
	}
}

func TestResumeDelay(t *testing.T) {
	for n, want := range map[int]time.Duration{0: time.Second, 1: 2 * time.Second, 2: 4 * time.Second, 3: 8 * time.Second, 4: 10 * time.Second, 19: 10 * time.Second, 63: 10 * time.Second, 64: 10 * time.Second} {
		if got := resumeDelay(n); got != want {
			t.Errorf("resumeDelay(%d) = %v, want %v", n, got, want)
		}
	}
}

// TestWaitCtxEndsWithTheContext: the real wait returns when ctx ends,
// not after its delay.
func TestWaitCtxEndsWithTheContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan error, 1)
	go func() { done <- waitCtx(ctx, time.Hour) }()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("waitCtx = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("waitCtx ignored its context")
	}
	if err := waitCtx(context.Background(), time.Millisecond); err != nil {
		t.Fatalf("waitCtx(1ms) = %v", err)
	}
}

// TestRunRejectsABadPayload: a payload that is not exactly the payload
// exits 1 before any request and before the scratch is touched.
func TestRunRejectsABadPayload(t *testing.T) {
	h := newHarness(t)
	scratch := t.TempDir() // a fresh one, so prepareScratch's dirs show
	good := h.s.payload(t, media.PresetVideo720p, randomBytes(t, 1024), mib)
	goodJSON := marshal(t, good)
	mutate := func(f func(*media.Payload)) string {
		p := good
		p.Transfers.Outputs = append([]media.Transfer(nil), good.Transfers.Outputs...)
		f(&p)
		return marshal(t, p)
	}
	cases := map[string]string{
		"empty":            "",
		"bad JSON":         "{\"v\":1,",
		"not JSON":         "CARLOS_MEDIA_JOB",
		"version 2":        mutate(func(p *media.Payload) { p.V = 2 }),
		"31-hex execution": mutate(func(p *media.Payload) { p.Execution = testExec[:31] }),
		"upper-case hex":   mutate(func(p *media.Payload) { p.Execution = strings.ToUpper(testExec) }),
		"unknown preset":   mutate(func(p *media.Payload) { p.Preset = "video-4k" }),
		"two outputs":      mutate(func(p *media.Payload) { p.Transfers.Outputs = p.Transfers.Outputs[:2] }),
		"no byte cap":      mutate(func(p *media.Payload) { p.Limits.SourceBytes = 0 }),
		"no expiry":        mutate(func(p *media.Payload) { p.Expiry = 0 }),
		"unknown field":    strings.Replace(goodJSON, `{"v":1,`, `{"v":1,"zz":1,`, 1),
		"trailing data":    goodJSON + ` {}`,
		"over the limit":   goodJSON + strings.Repeat(" ", media.MaxOverrideBytes),
	}
	cfg := h.cfg
	cfg.Scratch = scratch
	for name, payload := range cases {
		if code := Run(context.Background(), cfg, payload); code != media.ExitFailed {
			t.Errorf("%s: Run = %d, want %d", name, code, media.ExitFailed)
		}
	}
	if n := len(h.s.Requests()); n != 0 {
		t.Fatalf("bad payloads made %d requests", n)
	}
	// A payload Validate refuses is logged with one fixed reason,
	// whatever Validate's own message says.
	for _, name := range []string{"version 2", "31-hex execution", "unknown preset", "two outputs"} {
		before := len(h.Logs())
		Run(context.Background(), cfg, cases[name])
		if got := h.Logs()[before:]; len(got) != 1 || got[0] != "codec: payload refused: payload does not have the payload's shape" {
			t.Errorf("%s: logged %q", name, got)
		}
	}
	if ents, _ := os.ReadDir(scratch); len(ents) != 0 {
		t.Fatalf("a bad payload touched the scratch: %v", ents)
	}
	// The good payload is accepted (a control for the cases above).
	if _, err := parsePayload(goodJSON); err != nil {
		t.Fatalf("the good payload is refused: %v", err)
	}
}

// TestRunPreparesScratchAndDownloads: a good payload makes in, out and
// tmp at 0700 and downloads the source to in/source. Random bytes then
// sniff as no container: the run exits 1 (Task 6's run_test.go drives
// whole conversions).
func TestRunPreparesScratchAndDownloads(t *testing.T) {
	h := newHarness(t)
	data := randomBytes(t, 4096)
	p := h.s.payload(t, media.PresetAudioAAC, data, mib)
	cfg := h.cfg
	cfg.Scratch = t.TempDir()
	if code := Run(context.Background(), cfg, marshal(t, p)); code != media.ExitFailed {
		t.Fatalf("Run = %d, want %d for bytes that are no container", code, media.ExitFailed)
	}
	for _, d := range []string{"in", "out", "tmp"} {
		fi, err := os.Lstat(filepath.Join(cfg.Scratch, d))
		if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v %v, want a 0700 directory", d, fi, err)
		}
	}
	got, err := os.ReadFile(filepath.Join(cfg.Scratch, "in", "source"))
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("in/source: %d bytes, %v", len(got), err)
	}
	// A scratch whose "in" is a link is refused before the source is
	// fetched (its result, engine_failed, is TestRunScratchUnusableWritesEngineFailed's).
	cfg.Scratch = t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(cfg.Scratch, "in")); err != nil {
		t.Fatal(err)
	}
	before := len(gets(h.s.Requests()))
	if code := Run(context.Background(), cfg, marshal(t, p)); code != media.ExitFailed || len(gets(h.s.Requests())) != before {
		t.Fatalf("Run over a linked in/ = %d with %d GETs", code, len(gets(h.s.Requests()))-before)
	}
}

// TestHandlerNeverLogsTransfers: across a run of failures and resumes,
// no log line (and no error download returns) carries a signature, the
// token, an X-Amz parameter, the store's address or the source key.
func TestHandlerNeverLogsTransfers(t *testing.T) {
	type scenario struct {
		name  string
		setup func(h *harness, data []byte)
	}
	var all []string
	check := func(name string, h *harness, lines []string) {
		for _, line := range lines {
			for _, secret := range h.s.secrets() {
				if strings.Contains(line, secret) {
					t.Errorf("%s: %q contains %q", name, line, secret)
				}
			}
		}
		all = append(all, lines...)
	}
	for _, sc := range []scenario{
		{"resumes", func(h *harness, data []byte) { h.s.Cuts = []int64{1000, 2000, 3000} }},
		{"changed", func(h *harness, data []byte) {
			h.s.Cuts = []int64{1000}
			h.s.OnGet = func(n int) int {
				if n == 2 {
					h.s.SetSource(data, "x", "")
				}
				return 0
			}
		}},
		{"denied", func(h *harness, data []byte) { h.s.OnGet = func(int) int { return 403 } }},
		{"expired", func(h *harness, data []byte) {
			h.s.Cuts = []int64{1000}
			h.s.OnGet = func(n int) int {
				if n == 2 {
					h.clock.Set(h.s.expiry)
				}
				return 0
			}
		}},
		{"gives up", func(h *harness, data []byte) {
			for i := 1; i <= 21; i++ {
				h.s.Cuts = append(h.s.Cuts, int64(i*100))
			}
		}},
		{"redirect", func(h *harness, data []byte) { h.s.OnGet = func(int) int { return 307 } }},
		{"unreachable", func(h *harness, data []byte) { h.s.srv.Close() }},
	} {
		h := newHarness(t)
		data := randomBytes(t, 8192)
		p := h.s.payload(t, media.PresetVideo720p, data, mib)
		sc.setup(h, data)
		cfg := h.cfg
		cfg.Scratch = t.TempDir()
		Run(context.Background(), cfg, marshal(t, p))
		check(sc.name, h, h.Logs())
		// download's own error, as a caller might print it.
		h2 := newHarness(t)
		p2 := h2.s.payload(t, media.PresetVideo720p, data, mib)
		sc.setup(h2, data)
		if err := h2.download(t, p2); err != nil {
			check(sc.name+" error", h2, []string{err.Error(), fmt.Sprintf("%+v", err)})
		}
	}
	// A refused payload is not quoted either.
	h := newHarness(t)
	p := h.s.payload(t, media.PresetVideo720p, nil, mib)
	p.V = 2
	Run(context.Background(), h.cfg, marshal(t, p))
	bad := marshal(t, h.s.payload(t, media.PresetVideo720p, nil, mib))
	Run(context.Background(), h.cfg, bad[:len(bad)-40])
	// json's unknown-field error quotes the field's name.
	Run(context.Background(), h.cfg, strings.Replace(bad, `{"v":1,`, `{"v":1,"X-Amz-Signature=`+testToken+`":1,`, 1))
	// A presigned URL where Validate looks (Fable's cases).
	signedURL := p.Transfers.URL(p.Transfers.Source)
	inPreset := h.s.payload(t, media.PresetVideo720p, nil, mib)
	inPreset.Preset = signedURL
	Run(context.Background(), h.cfg, marshal(t, inPreset))
	inName := h.s.payload(t, media.PresetVideo720p, nil, mib)
	inName.Transfers.Outputs = append([]media.Transfer(nil), inName.Transfers.Outputs...)
	inName.Transfers.Outputs[0].Name = inName.Transfers.URL(inName.Transfers.Outputs[0])
	Run(context.Background(), h.cfg, marshal(t, inName))
	if n := len(h.Logs()); n != 5 {
		t.Fatalf("%d refusal lines, want 5", n)
	}
	check("bad payload", h, h.Logs())
	if len(all) == 0 {
		t.Fatal("no log lines were checked")
	}
}

// TestConfigDefaults: the paths default to CARLOS_MEDIA_FFMPEG and
// CARLOS_MEDIA_FFPROBE when absolute, else Debian's ffmpeg, and to
// CARLOS_MEDIA_SCRATCH, else /scratch; a set field is kept.
func TestConfigDefaults(t *testing.T) {
	t.Setenv(ScratchEnv, "")
	t.Setenv(FFmpegEnv, "")
	t.Setenv(FFprobeEnv, "")
	c := Config{}.withDefaults()
	if c.FFmpeg != "/usr/bin/ffmpeg" || c.FFprobe != "/usr/bin/ffprobe" || c.Scratch != "/scratch" || c.Now == nil || c.Logf == nil || c.wait == nil || c.idle == nil || c.HTTP == nil {
		t.Fatalf("defaults %+v", c)
	}
	if idleTimeout != 60*time.Second {
		t.Fatalf("idleTimeout = %v, want 60s (the controller's ruling)", idleTimeout)
	}
	t.Setenv(ScratchEnv, "/var/media/x1")
	if got := (Config{}).withDefaults().Scratch; got != "/var/media/x1" {
		t.Fatalf("Scratch = %q, want the environment's", got)
	}
	t.Setenv(FFmpegEnv, "/opt/fake/ffmpeg")
	t.Setenv(FFprobeEnv, "/opt/fake/ffprobe")
	if got := (Config{}).withDefaults(); got.FFmpeg != "/opt/fake/ffmpeg" || got.FFprobe != "/opt/fake/ffprobe" {
		t.Fatalf("FFmpeg, FFprobe = %q, %q, want the environment's", got.FFmpeg, got.FFprobe)
	}
	if got := (Config{Scratch: "/s", FFmpeg: "/f"}).withDefaults(); got.Scratch != "/s" || got.FFmpeg != "/f" || got.FFprobe != "/opt/fake/ffprobe" {
		t.Fatalf("set fields replaced: %+v", got)
	}
	// A relative path is not taken: children start by absolute path.
	t.Setenv(FFmpegEnv, "bin/ffmpeg")
	t.Setenv(FFprobeEnv, "ffprobe")
	if got := (Config{}).withDefaults(); got.FFmpeg != DefaultFFmpeg || got.FFprobe != DefaultFFprobe {
		t.Fatalf("FFmpeg, FFprobe = %q, %q, want the defaults for relative paths", got.FFmpeg, got.FFprobe)
	}
}

// TestDownloadStarTotalAfterAKnownSize: once the first answer gave the
// size, a resume whose Content-Range total is "*" is accepted against it.
func TestDownloadStarTotalAfterAKnownSize(t *testing.T) {
	h := newHarness(t)
	data := randomBytes(t, 2*mib)
	p := h.s.payload(t, media.PresetVideo720p, data, 8*mib)
	h.s.Cuts = []int64{mib}
	h.s.NoTotal = true
	if err := h.download(t, p); err != nil {
		t.Fatalf("download: %s", codeOf(err))
	}
	h.wantSource(t, data)
	if rs := h.s.Requests(); len(rs) != 2 || rs[1].Status != http.StatusPartialContent {
		t.Fatalf("requests %+v, want a cut GET then a 206", rs)
	}
}

// TestDownloadCutChunkedStreamResumes: a chunked 200 cut before its last
// chunk is a broken connection, never a whole file. It resumes, and the
// resume must be a 206 with a known total; with a "*" total it fails.
func TestDownloadCutChunkedStreamResumes(t *testing.T) {
	for _, c := range []struct {
		name    string
		noTotal bool
		want    string
	}{
		{"206 with a total", false, "nil"},
		{"206 with *", true, media.CodeUnreadable},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			data := randomBytes(t, 2*mib)
			p := h.s.payload(t, media.PresetVideo720p, data, 8*mib)
			h.s.Chunked = true
			h.s.Cuts = []int64{mib}
			h.s.NoTotal = c.noTotal
			if err := h.download(t, p); codeOf(err) != c.want {
				t.Fatalf("download = %s, want %s", codeOf(err), c.want)
			}
			rs := h.s.Requests()
			if len(rs) != 2 || rs[1].Header.Get("Range") != fmt.Sprintf("bytes=%d-", mib) {
				t.Fatalf("requests %+v, want the cut GET then a resume from %d", rs, mib)
			}
			if c.want == "nil" {
				h.wantSource(t, data)
			} else {
				h.wantNoSource(t)
			}
		})
	}
}
