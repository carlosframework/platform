package host

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/applog"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/reqrec"
)

// TestRequestRecordsEndToEnd drives the production wiring end to end: a real
// registry and edge, the recorder newRequestRecorder builds against a real
// applog.Sink, and reqrecLoop closing the minute. Nothing here is a fixture
// of the recorder's inputs, so a seam that sends records to the wrong stream,
// loses the salt (no client hash) or stores a whole client address shows up
// as a failed assertion.
//
// The traffic is the shape the feature exists for: one password-reset link
// with its secret in the path, then a scanner hammering a missing page.
func TestRequestRecordsEndToEnd(t *testing.T) {
	const (
		token      = "3f9a0c1d2e4b5a6978877665544332211"
		clientAddr = "203.0.113.7"
	)

	x := newRecordsE2E(t)
	sink := x.sink
	get := func(path string) { t.Helper(); x.serve("GET", path, clientAddr) }
	// The reset link goes first so it is inside the 60-record sample, which
	// is the case where the token would leak if masking were not applied.
	// The missing page is one no protection rule matches: a probe path such
	// as /wp-login.php is filed as a watch match, not a not-found record.
	get("/reset/" + token)
	for i := 0; i < 70; i++ {
		get("/old-page.html")
	}

	x.flush()

	recs := sink.Drain()[applog.AppKey{Acct: "bab", App: "shop"}]
	var notFound, minutes []applog.Record
	for _, r := range recs {
		if r.Stream != applog.StreamEdge {
			t.Fatalf("record on stream %q, want the edge stream: %+v", r.Stream, r)
		}
		switch r.Fields["kind"] {
		case "notfound":
			notFound = append(notFound, r)
		case "minute":
			minutes = append(minutes, r)
		}
	}
	if len(notFound) != 60 {
		t.Errorf("%d notfound records, want 60 (the per-minute cap)", len(notFound))
	}
	if len(minutes) != 1 {
		t.Fatalf("%d minute records, want 1 (records: %d)", len(minutes), len(recs))
	}
	if got := minutes[0].Fields["s404"]; got != "71" {
		t.Errorf("minute s404 = %q, want 71", got)
	}
	if got := minutes[0].Fields["dropped_notfound"]; got != "11" {
		t.Errorf("minute dropped_notfound = %q, want 11", got)
	}
	if got, want := minutes[0].Fields["minute"], x.at.Truncate(time.Minute).Format(time.RFC3339); got != want {
		t.Errorf("minute = %q, want the recorder clock's %q", got, want)
	}
	if got := minutes[0].Fields["m_get"]; got != "71" {
		t.Errorf("minute m_get = %q, want 71", got)
	}

	// Every not-found record carries the salted client hash (12 hex chars,
	// which a nil salt would leave out) and the client as a /24, never the
	// address itself.
	for _, r := range notFound {
		if r.Fields["env"] != "staging" {
			t.Errorf("env = %q, want the route's environment: %v", r.Fields["env"], r.Fields)
		}
		if !isHex12(r.Fields["cid"]) {
			t.Errorf("cid = %q, want 12 hex characters: %v", r.Fields["cid"], r.Fields)
		}
		if got := r.Fields["client"]; got != "203.0.113.0/24" {
			t.Errorf("client = %q, want 203.0.113.0/24: %v", got, r.Fields)
		}
	}

	// The secret must not appear in any field, key or message.
	leaks := func(recs []applog.Record, where string) {
		t.Helper()
		for _, r := range recs {
			if strings.Contains(r.Msg, token) || strings.Contains(r.Msg, clientAddr) {
				t.Errorf("%s: token or client address in message %q", where, r.Msg)
			}
			for k, v := range r.Fields {
				for _, secret := range []string{token, clientAddr} {
					if strings.Contains(k, secret) || strings.Contains(v, secret) {
						t.Errorf("%s: %q in field %s=%q", where, secret, k, v)
					}
				}
			}
		}
	}
	// Masking must have happened rather than the record being dropped: the
	// reset link is in the sample, with its secret segment replaced.
	masked := false
	for _, r := range notFound {
		if r.Fields["path"] == "/reset/[masked]" {
			masked = true
		}
	}
	if !masked {
		t.Error("no notfound record carries the masked reset path")
	}
	leaks(recs, "drained")

	// What ships is the encoded chunk, so the records must survive that trip
	// unchanged and the token must be absent from the bytes themselves.
	b, err := applog.EncodeChunk(recs)
	if err != nil {
		t.Fatalf("EncodeChunk: %v", err)
	}
	for _, secret := range []string{token, clientAddr} {
		if strings.Contains(string(b), secret) {
			t.Errorf("%q in the encoded chunk", secret)
		}
	}
	back, err := applog.DecodeChunk(b)
	if err != nil {
		t.Fatalf("DecodeChunk: %v", err)
	}
	if !reflect.DeepEqual(back, recs) {
		t.Errorf("records changed across EncodeChunk/DecodeChunk:\n got %+v\nwant %+v", back, recs)
	}
	leaks(back, "decoded")
}

// recordsE2E is the production wiring the end-to-end tests share: a real
// registry with one service route (environment "staging") to a backend that
// 404s everything, a real edge, a real applog.Sink, and the recorder
// newRequestRecorder builds against it. The recorder's clock is fixed, so a
// run never straddles a minute; the sink's is the wall clock, as in
// production, since only its rate buckets read it.
type recordsE2E struct {
	t    *testing.T
	at   time.Time
	e    *edge.Edge
	sink *applog.Sink
	rec  *reqrec.Recorder
}

func newRecordsE2E(t *testing.T) *recordsE2E {
	t.Helper()
	backend := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(backend.Close)

	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatalf("open registry: %v", err)
	}
	t.Cleanup(func() { reg.Close() })
	if err := reg.Upsert(registry.Route{
		Host: "shop.example.com", Kind: "service", Account: "bab", App: "shop",
		Addr: backend.Listener.Addr().String(), Status: "ready", Version: "v1",
	}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if err := reg.SetEnvironment("shop.example.com", "staging"); err != nil {
		t.Fatalf("set environment: %v", err)
	}
	e, err := edge.New(reg, nil)
	if err != nil {
		t.Fatalf("edge.New: %v", err)
	}

	at := time.Date(2026, 10, 24, 21, 7, 30, 0, time.UTC)
	sink := applog.NewSink("box1", time.Now)
	rec := newRequestRecorder(sink, t.TempDir(), func(string) string { return "" }, func() time.Time { return at })
	if rec == nil {
		t.Fatal("newRequestRecorder returned nil with a sink and no kill switch")
	}
	e.EnableRequestRecords(rec)
	return &recordsE2E{t: t, at: at, e: e, sink: sink, rec: rec}
}

// serve sends one request through the edge from client and requires the
// backend's 404.
func (x *recordsE2E) serve(method, target, client string) {
	x.t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequest(method, "http://shop.example.com"+target, nil)
	r.RemoteAddr = client + ":4321"
	x.e.ServeHTTP(w, r)
	if w.Code != http.StatusNotFound {
		x.t.Fatalf("%.20s %s = %d, want 404 from the backend", method, target, w.Code)
	}
}

// flush closes the recorder's minute through reqrecLoop, as the agent does.
func (x *recordsE2E) flush() {
	tick := make(chan time.Time, 1)
	tick <- x.at.Add(time.Minute)
	close(tick)
	reqrecLoop(x.rec, tick)
}

// TestRequestRecordsHostileInputEndToEnd sends what the final review found
// getting through, over the real wiring and the chunk codec: tokens the old
// masking kept, a bare query component, control characters, and an
// extension method of 100,000 characters. The chunk must still decode (an
// oversized line would make the app's whole log window unreadable), and none
// of it may come back out.
func TestRequestRecordsHostileInputEndToEnd(t *testing.T) {
	const client = "198.51.100.23"
	x := newRecordsE2E(t)
	secrets := []string{"rKpWmTzQvLsNxYhJbCfDaGeS", "Xq3vB9kLmN2pQr7s", "T1uVwYz4aBcDeFg", "abcdefabcdefabcdefabcdefabcdefab", "hunter2"}
	paths := map[string]string{
		"/reset/rKpWmTzQvLsNxYhJbCfDaGeS":         "/reset/[masked]",
		"/reset/Xq3vB9kLmN2pQr7s/T1uVwYz4aBcDeFg": "/reset/[masked]/[masked]",
		"/zabcdefabcdefabcdefabcdefabcdefab":      "/[masked]",
	}
	for p := range paths {
		x.serve("GET", p, client)
	}
	x.serve("GET", "/login?hunter2", client)
	// Short segments survive masking, so their controls must be escaped;
	// a long one with controls in it is masked whole.
	x.serve("GET", "/x%1b/p/%0a?a%0d=1", client)
	x.serve("GET", "/forged%0a2026-10-24T21:07:30Z%20info%20login%20ok", client)
	huge := strings.Repeat("&", 100000)
	x.serve(huge, "/m", client)
	x.flush()

	recs := x.sink.Drain()[applog.AppKey{Acct: "bab", App: "shop"}]
	b, err := applog.EncodeChunk(recs)
	if err != nil {
		t.Fatalf("EncodeChunk: %v", err)
	}
	if len(b) > 64<<10 {
		t.Errorf("chunk of %d records is %d bytes", len(recs), len(b))
	}
	back, err := applog.DecodeChunk(b)
	if err != nil {
		t.Fatalf("DecodeChunk: %v (an unreadable chunk hides the app's own logs)", err)
	}
	if !reflect.DeepEqual(back, recs) {
		t.Errorf("records changed across EncodeChunk/DecodeChunk")
	}
	for _, s := range secrets {
		if strings.Contains(string(b), s) {
			t.Errorf("%q in the encoded chunk", s)
		}
	}

	seen := map[string]applog.Record{}
	for _, r := range back {
		if r.Fields["kind"] == "notfound" {
			seen[r.Fields["path"]] = r
		}
		for _, v := range append([]string{r.Msg}, mapValues(r.Fields)...) {
			for _, c := range v {
				if c < 0x20 || c == 0x7f || c >= 0x80 && c <= 0x9f {
					t.Errorf("control %U survived decoding in %q", c, v)
				}
			}
		}
	}
	for in, want := range paths {
		if _, ok := seen[want]; !ok {
			t.Errorf("%s: no record with path %q (have %v)", in, want, mapKeys(seen))
		}
	}
	if r, ok := seen["/login"]; !ok || r.Fields["qnames"] != "" {
		t.Errorf("bare query component kept: %+v", r.Fields)
	}
	if r, ok := seen[`/x\x1b/p/\x0a`]; !ok || r.Fields["qnames"] != `a\x0d` {
		t.Errorf("control path not escaped: have %v", mapKeys(seen))
	}
	if r, ok := seen["/m"]; !ok || r.Fields["method"] != "OTHER" || r.Msg != "404 OTHER /m" {
		t.Errorf("extension method record: %+v", r)
	}
}

// TestRequestRecordsKeepAppLinesEndToEnd: an app line written before a flood
// of edge records, through the real wiring, is still there after it, and so
// is the minute record that counts the flood, though the ring cannot hold
// every request record.
func TestRequestRecordsKeepAppLinesEndToEnd(t *testing.T) {
	x := newRecordsE2E(t)
	x.sink.MaxBytesPerApp = 6 << 10
	x.sink.App("bab", "shop", "shop.example.com", "app line before the flood")
	long := "/wp-login.php/" + strings.Repeat("a/", 150)
	for i := 0; i < 70; i++ {
		x.serve("GET", long, "203.0.113.7")
	}
	x.flush()
	var app, notFound, minutes int
	for _, r := range x.sink.Drain()[applog.AppKey{Acct: "bab", App: "shop"}] {
		switch {
		case r.Stream == applog.StreamApp && r.Msg == "app line before the flood":
			app++
		case r.Fields["kind"] == "notfound":
			notFound++
		case r.Fields["kind"] == "minute":
			minutes++
			if r.Fields["s404"] != "70" {
				t.Errorf("minute s404 = %q, want 70", r.Fields["s404"])
			}
		}
	}
	if app != 1 || minutes != 1 || notFound == 0 || notFound >= 60 {
		t.Fatalf("app line %d, minute records %d, notfound %d (of 60 sampled)", app, minutes, notFound)
	}
}

// TestEdgeKindBlockAgrees: applog evicts block records after other request
// records by reading the kind the recorder writes, and cannot import reqrec
// to name it, so the two spellings are pinned together here.
func TestEdgeKindBlockAgrees(t *testing.T) {
	if string(reqrec.KindBlock) != applog.EdgeKindBlock {
		t.Fatalf("reqrec.KindBlock %q, applog.EdgeKindBlock %q", reqrec.KindBlock, applog.EdgeKindBlock)
	}
}

func mapValues(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

func mapKeys(m map[string]applog.Record) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// isHex12 reports whether s is exactly 12 lowercase hex characters.
func isHex12(s string) bool {
	if len(s) != 12 {
		return false
	}
	for _, c := range s {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return false
		}
	}
	return true
}
