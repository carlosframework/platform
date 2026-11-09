package edge

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

type demoTestCounter struct {
	mu              sync.Mutex
	requests, bytes int64
	caps            demo.TrafficCaps
	err             error
}

func (c *demoTestCounter) Admit(ctx context.Context, id demo.TrafficIdentity) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return c.err
	}
	if c.requests >= c.caps.Requests || c.bytes >= c.caps.BodyBytes {
		return demo.ErrTrafficLimit
	}
	c.requests++
	return nil
}
func (c *demoTestCounter) DebitBytes(ctx context.Context, id demo.TrafficIdentity, n int64) (int64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return 0, c.err
	}
	if c.bytes >= c.caps.BodyBytes {
		return 0, demo.ErrTrafficLimit
	}
	n = min(n, c.caps.BodyBytes-c.bytes)
	c.bytes += n
	return n, nil
}

func demoTrafficFixture(t *testing.T, handler http.Handler) (*Edge, registry.Route, *demoTestCounter) {
	t.Helper()
	id, err := demo.NewIdentity(strings.NewReader(strings.Repeat("\x00", 64)))
	if err != nil {
		t.Fatal(err)
	}
	host := id.Name + ".example.com"
	rt := provision.RouteFor(provision.Record{Host: host, App: id.App, Account: "shop", Region: "fleet/demo", Channel: "edge", FleetBox: "box", FleetBoxAt: time.Now().UTC().Format(time.RFC3339Nano), Demo: &demo.Descriptor{ID: id.ID, Host: host, Lifetime: "life", ExpiresAt: time.Now().Add(time.Hour).Unix()}}, t.TempDir(), "", true, nil)
	reg := openReg(t)
	t.Cleanup(func() { reg.Close() })
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.probers.Stop)
	e.demo = demo.Config{Account: "shop", Fleet: "demo", Domain: "example.com", EdgeProtections: true}
	e.box = "box"
	e.demoReportOrigin = "https://console.example.com"
	e.gzipOn = false

	m := map[string]upstream{host: {route: rt, proxy: handler}}
	e.upstreams.Store(&m)
	c := &demoTestCounter{caps: demo.TrafficCaps{Requests: 2000, BodyBytes: 200000000}}
	e.SetDemoTraffic(c, func(registry.Route, time.Time) bool { return true })
	return e, rt, c
}
func TestDemoTrafficNoConsole(t *testing.T) {
	e, rt, c := demoTrafficFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte("{}"))
	}))
	for _, method := range []string{"GET", "HEAD", "POST", "PUT", "DELETE", "OPTIONS"} {
		r := httptest.NewRequest(method, "https://"+rt.Host+"/shop", nil)
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, r)
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", method, rec.Code, rec.Body.String())
		}
		assertDemoPolicy(t, rec.Header())
	}
	if c.requests != 6 || c.bytes != 10 {
		t.Fatalf("counts %d %d", c.requests, c.bytes)
	}
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest("GET", "https://"+rt.Host+demoAssetPrefix+"banner.css", nil))
	if rec.Code != 200 || c.requests != 6 || c.bytes != 10 {
		t.Fatal("platform asset counted")
	}
}

// This witness runs at the actual resident output boundary, after policy and
// compression. Every body chunk must already appear in the counter.
type demoOutputWitness struct {
	*httptest.ResponseRecorder
	counter   *demoTestCounter
	t         *testing.T
	delivered int64
	short     bool
	deadlines int
}

func (w *demoOutputWitness) Write(p []byte) (int, error) {
	w.counter.mu.Lock()
	debit := w.counter.bytes
	w.counter.mu.Unlock()
	if len(p) > demoDebitChunk || w.delivered+int64(len(p)) > debit {
		w.t.Fatalf("output outran debit: chunk %d delivered %d debit %d", len(p), w.delivered, debit)
	}
	if w.short {
		return 0, io.ErrShortWrite
	}
	n, err := w.ResponseRecorder.Write(p)
	w.delivered += int64(n)
	return n, err
}
func (w *demoOutputWitness) SetWriteDeadline(time.Time) error { w.deadlines++; return nil }
func demoRunAbort(f func()) (aborted bool) {
	defer func() {
		if p := recover(); p != nil {
			if p != http.ErrAbortHandler {
				panic(p)
			}
			aborted = true
		}
	}()
	f()
	return false
}

func TestDemoTrafficStreaming(t *testing.T) {
	for _, kind := range []string{"large", "gzip-html", "gzip-json", "gzip-nonhtml", "range", "sse", "empty", "head", "partial", "endless", "short", "trailers", "no-write", "read-failure"} {
		t.Run(kind, func(t *testing.T) {
			body := strings.Repeat("shop", (3<<20)/4)
			app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/octet-stream")
				switch kind {
				case "gzip-html":
					w.Header().Set("Content-Type", "text/html")
					w.Header().Set("Content-Encoding", "gzip")
					gz := gzip.NewWriter(w)
					io.WriteString(gz, "<body>"+body)
					gz.Close()
					return
				case "gzip-nonhtml":
					w.Header().Set("Content-Type", "application/json")
					w.Header().Set("Content-Encoding", "gzip")
					gz := gzip.NewWriter(w)
					io.WriteString(gz, body)
					gz.Close()
					return
				case "gzip-json":
					w.Header().Set("Content-Type", "application/json")
				case "range":
					w.Header().Set("Content-Range", "bytes 0-3/100")
					w.WriteHeader(206)
					io.WriteString(w, "shop")
					return
				case "endless":
					w.Header().Set("Content-Type", "text/event-stream")
					for {
						select {
						case <-r.Context().Done():
							return
						default:
						}
						if _, err := io.WriteString(w, strings.Repeat("data: shop\n\n", 1024)); err != nil {
							return
						}
						w.(http.Flusher).Flush()
					}
				case "sse":
					w.Header().Set("Content-Type", "text/event-stream")
					for range 10 {
						io.WriteString(w, "data: shop\n\n")
						w.(http.Flusher).Flush()
					}
					return
				case "empty":
					w.WriteHeader(204)
					return
				case "head":
					w.Header().Set("Content-Length", "100")
					return
				case "trailers":
					w.Header().Set("Trailer", "Set-Cookie, Content-Security-Policy")
					io.WriteString(w, "shop")
					w.Header().Set("Set-Cookie", "bad=1; Domain=example.com")
					w.Header().Set("Content-Security-Policy", "bad")
					return
				case "read-failure":
					w.Header().Set("Content-Length", "100")
					io.WriteString(w, "shop")
					return
				}
				io.Copy(w, strings.NewReader(body))
			}))
			defer app.Close()
			e, rt, c := demoTrafficFixture(t, demoTestProxy(t, app.URL))
			e.gzipOn = true
			if kind == "no-write" {
				demoSetProxy(e, rt, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
			}
			if kind == "partial" || kind == "endless" {
				c.caps.BodyBytes = 33000
			}
			rec := httptest.NewRecorder()
			w := &demoOutputWitness{ResponseRecorder: rec, counter: c, t: t, short: kind == "short"}
			method := "GET"
			if kind == "head" {
				method = "HEAD"
			}
			r := httptest.NewRequest(method, "https://"+rt.Host+"/shop", nil)
			r = r.WithContext(context.WithValue(r.Context(), http.ServerContextKey, &http.Server{}))
			if strings.HasPrefix(kind, "gzip") {
				r.Header.Set("Accept-Encoding", "gzip")
			}
			// A no-write response is platform overhead; use its ordinary recorder.
			var dst http.ResponseWriter = w
			if kind == "no-write" {
				dst = rec
			}
			aborted := demoRunAbort(func() { e.ServeHTTP(dst, r) })
			if (kind == "partial" || kind == "endless" || kind == "short" || kind == "read-failure") != aborted {
				t.Fatalf("aborted %v", aborted)
			}
			if c.requests != 1 {
				t.Fatalf("requests %d", c.requests)
			}
			if kind == "no-write" {
				if rec.Code != 502 || c.bytes != 0 {
					t.Fatalf("empty handler %d %d", rec.Code, c.bytes)
				}
				return
			}
			if w.delivered > c.bytes || w.deadlines == 0 {
				t.Fatalf("wire %d debit %d deadlines %d", w.delivered, c.bytes, w.deadlines)
			}
			if kind == "head" || kind == "empty" {
				if c.bytes != 0 {
					t.Fatal("bodyless debit")
				}
			}
			if kind == "partial" || kind == "endless" {
				if c.bytes != 33000 || w.delivered != 33000 {
					t.Fatalf("partial %d/%d", c.bytes, w.delivered)
				}
				next := httptest.NewRecorder()
				e.ServeHTTP(next, r)
				if next.Code != 429 {
					t.Fatalf("later %d", next.Code)
				}
			}
			if kind == "large" && w.delivered != int64(len(body)) {
				t.Fatal("large body capped")
			}
			if strings.HasPrefix(kind, "gzip") {
				gz, err := gzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
				if err != nil {
					t.Fatal(err)
				}
				b, err := io.ReadAll(gz)
				gz.Close()
				if err != nil {
					t.Fatal(err)
				}
				if kind == "gzip-html" && strings.Count(string(b), `id="carlos-demo-warning"`) != 1 {
					t.Fatal("HTML warning")
				}
			}
			if rec.Header().Get("Trailer") != "" || rec.Result().Trailer.Get("Set-Cookie") != "" {
				t.Fatal("trailer escaped")
			}
			assertDemoPolicy(t, rec.Result().Header)
		})
	}
}

func TestDemoTrafficStorageErrorPage(t *testing.T) {
	for _, after := range []bool{false, true} {
		t.Run(fmt.Sprint(after), func(t *testing.T) {
			var c *demoTestCounter
			e, rt, counter := demoTrafficFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if after {
					w.Write([]byte("shop"))
				}
				c.mu.Lock()
				c.err = errors.New("disk failure")
				c.mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte("{}"))
			}))
			c = counter
			rec := httptest.NewRecorder()
			aborted := demoRunAbort(func() { e.ServeHTTP(rec, httptest.NewRequest("GET", "https://"+rt.Host+"/", nil)) })
			if aborted != after {
				t.Fatalf("abort %v", aborted)
			}
			if !after && (rec.Code != 503 || rec.Body.String() != demoCopy["DEMO-UNAVAILABLE"]+"\n") {
				t.Fatalf("fallback %d %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestDemoTrafficStopActive(t *testing.T) {
	for _, mode := range []string{"stop", "control", "expiry"} {
		t.Run(mode, func(t *testing.T) {
			started := make(chan struct{})
			ended := make(chan struct{})
			e, rt, c := demoTrafficFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				w.Write([]byte("data: shop\n\n"))
				w.(http.Flusher).Flush()
				close(started)
				<-r.Context().Done()
				close(ended)
			}))
			var open atomic.Bool
			open.Store(true)
			e.demoTraffic.serving = func(registry.Route, time.Time) bool { return open.Load() }
			if mode == "expiry" {
				rt.DemoExpiresAt = time.Now().Add(time.Second).Unix()
				demoSetProxy(e, rt, e.current()[rt.Host].proxy)
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				demoRunAbort(func() { e.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "https://"+rt.Host+"/", nil)) })
			}()
			select {
			case <-started:
			case <-time.After(2 * time.Second):
				t.Fatal("did not start")
			}
			if mode == "stop" {
				if err := e.StopDemoTraffic(t.Context(), demoTrafficID(rt)); err != nil {
					t.Fatal(err)
				}
			} else if mode == "control" {
				open.Store(false)
			}
			select {
			case <-ended:
			case <-time.After(2 * time.Second):
				t.Fatal("upstream still active")
			}
			<-done
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, httptest.NewRequest("GET", "https://"+rt.Host+"/", nil))
			if rec.Code < 400 || c.requests != 1 {
				t.Fatal("reopened after stop")
			}
		})
	}
}

func TestDemoTrafficReloadAndCacheBypass(t *testing.T) {
	e, rt, c := demoTrafficFixture(t, nil)
	rt.AssetsOff = false
	if err := e.reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	up := e.current()[rt.Host]
	wrapped, ok := up.proxy.(assetScrubbedProxy)
	if !ok {
		t.Fatalf("proxy %T", up.proxy)
	}
	transport, ok := wrapped.proxy.Transport.(demoBannerTransport)
	if !ok {
		t.Fatalf("transport %T", wrapped.proxy.Transport)
	}
	calls := 0
	transport.base = roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/html"}, "X-Carlos-Version": {"v1"}}, Body: io.NopCloser(strings.NewReader("<body>shop</body>")), Request: r, ContentLength: -1}, nil
	})
	wrapped.proxy.Transport = transport
	e.EnableCache(NewCache(8, 4096))
	// Seed a response the ordinary cache would reuse for the same request.
	key := CacheKey{Host: rt.Host, Method: "GET", Path: "/index.html"}
	e.cache.Put(key, "", &CachedResponse{StatusCode: 200, Header: http.Header{"Content-Type": {"text/html"}}, Body: []byte("stale"), StoredAt: time.Now(), TTL: time.Hour})
	r := httptest.NewRequest("GET", "https://"+rt.Host+"/index.html", nil)
	for range 2 {
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, r)
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), `id="carlos-demo-warning"`) || strings.Contains(rec.Body.String(), "stale") {
			t.Fatalf("reload output %d %s", rec.Code, rec.Body.String())
		}
	}
	if calls != 2 || c.requests != 2 {
		t.Fatalf("cache shortcut %d %d", calls, c.requests)
	}
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest("GET", "https://"+rt.Host+demoAssetPrefix+"banner.css", nil))
	if calls != 2 || c.requests != 2 || rec.Header().Get("X-Carlos-Version") != "" {
		t.Fatal("reserved path escaped")
	}
	// A new build generation reuses the original lifetime counter.
	rt.Version = "v2"
	if err := e.reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	// A failed dispatch still costs a request, but its platform page has no version.
	rec = httptest.NewRecorder()
	e.ServeHTTP(rec, r)
	if rec.Code != 503 || rec.Header().Get("X-Carlos-Version") != "" || c.requests != 3 {
		t.Fatalf("failed update dispatch %d %v count %d", rec.Code, rec.Header(), c.requests)
	}
}

// TestDemoTrafficPageDiagnostics (final review finding 3): a demo instance's
// response goes through the reload-built proxy, whose response hook takes
// the app's Carlos-Page-Cache into the request's holder and strips it, and
// through the diagnostic writer, so a marked response reaches the visitor
// with Carlos-Cache: bypass and no marker. An unmarked one gets neither.
func TestDemoTrafficPageDiagnostics(t *testing.T) {
	e, rt, c := demoTrafficFixture(t, nil)
	if err := e.reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	up := e.current()[rt.Host]
	if up.route.Kind != "instance" {
		t.Fatalf("the demo route is a %q", up.route.Kind)
	}
	wrapped, ok := up.proxy.(assetScrubbedProxy)
	if !ok {
		t.Fatalf("proxy %T", up.proxy)
	}
	transport, ok := wrapped.proxy.Transport.(demoBannerTransport)
	if !ok {
		t.Fatalf("transport %T", wrapped.proxy.Transport)
	}
	var mark atomic.Value
	mark.Store("")
	transport.base = roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		h := http.Header{"Content-Type": {"text/plain"}, "Cache-Control": {"public, s-maxage=600"}}
		if v := mark.Load().(string); v != "" {
			h.Set(pageCacheHeader, v)
		}
		return &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader("shop")), Request: r, ContentLength: -1}, nil
	})
	wrapped.proxy.Transport = transport
	for _, tc := range []struct{ mark, want string }{
		{`on; ignore-cookies="consent"`, "bypass"},
		{"", ""},
	} {
		mark.Store(tc.mark)
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, httptest.NewRequest("GET", "https://"+rt.Host+"/p", nil))
		if rec.Code != 200 || rec.Body.String() != "shop" {
			t.Fatalf("mark %q: %d %q", tc.mark, rec.Code, rec.Body.String())
		}
		if got := rec.Header().Values(pageCacheHeader); len(got) != 0 {
			t.Fatalf("mark %q: the visitor got the marker %q", tc.mark, got)
		}
		if got := rec.Header().Get(assetCacheHeader); got != tc.want {
			t.Fatalf("mark %q: Carlos-Cache = %q, want %q", tc.mark, got, tc.want)
		}
		assertDemoPolicy(t, rec.Header())
	}
	if c.requests != 2 {
		t.Fatalf("counted %d requests", c.requests)
	}
}

func TestDemoTrafficPurgeDrainsWriter(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	e, rt, c := demoTrafficFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("shop")) }))
	dst := &demoBlockedWriter{ResponseRecorder: httptest.NewRecorder(), entered: entered, release: release}
	done := make(chan struct{})
	go func() {
		defer close(done)
		demoRunAbort(func() { e.ServeHTTP(dst, httptest.NewRequest("GET", "https://"+rt.Host+"/", nil)) })
	}()
	<-entered
	stopped := make(chan error, 1)
	go func() { stopped <- e.StopDemoTraffic(t.Context(), demoTrafficID(rt)) }()
	select {
	case <-stopped:
		t.Fatal("purge passed an active writer")
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	<-done
	if c.bytes != 4 {
		t.Fatal("in-flight bytes were not charged")
	}
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest("GET", "https://"+rt.Host+"/", nil))
	if rec.Code < 400 || c.requests != 1 {
		t.Fatal("stale route recreated")
	}
}

type demoBlockedWriter struct {
	*httptest.ResponseRecorder
	entered, release chan struct{}
}

func (w *demoBlockedWriter) Write(p []byte) (int, error) {
	close(w.entered)
	<-w.release
	return w.ResponseRecorder.Write(p)
}
func (w *demoBlockedWriter) SetWriteDeadline(time.Time) error { return nil }

func TestDemoServingHTTPAndStartupHook(t *testing.T) {
	e, rt, c := demoTrafficFixture(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("HTTP reached app") }))
	e.SetDemoBoxLabel("box")
	e.box = "group-reference"
	if !e.demoTrafficAllowed(rt) {
		t.Fatal("metrics label used for demo ownership")
	}
	for _, method := range []string{"GET", "HEAD", "POST"} {
		for _, authority := range []string{rt.Host, strings.ToUpper(rt.Host) + ":80"} {
			for _, path := range []string{"/shop", "/shop%2Fitem?next=%2Fbasket", "//example.com/shop", "/shop?"} {
				rec := httptest.NewRecorder()
				e.httpFallbackHandler().ServeHTTP(rec, httptest.NewRequest(method, "http://"+authority+path, nil))
				if rec.Code != http.StatusPermanentRedirect || rec.Header().Get("Location") != "https://"+rt.Host+path || rec.Body.Len() != 0 {
					t.Fatalf("plain HTTP %s %s%s: status=%d location=%q body=%q", method, authority, path, rec.Code, rec.Header().Get("Location"), rec.Body.String())
				}
				assertDemoPolicy(t, rec.Header())
			}
		}
	}
	if c.requests != 0 || c.bytes != 0 {
		t.Fatal("plain HTTP counted")
	}
	if err := e.StopDemoTraffic(t.Context(), demoTrafficID(rt)); err != nil {
		t.Fatal(err)
	}
	e.SetDemoTraffic(c, func(registry.Route, time.Time) bool { return true })
	if e.demoTrafficAllowed(rt) {
		t.Fatal("second startup hook reset retired state")
	}
	rec := httptest.NewRecorder()
	e.httpFallbackHandler().ServeHTTP(rec, httptest.NewRequest("GET", "http://"+rt.Host+"/shop", nil))
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Location") != "" || c.requests != 0 || c.bytes != 0 {
		t.Fatalf("closed HTTP gate: status=%d headers=%v counters=%+v", rec.Code, rec.Header(), c)
	}
	assertDemoPolicy(t, rec.Header())
}

func TestDemoTrafficCancelOnlyRevokedLifetime(t *testing.T) {
	contexts := make(chan context.Context, 2)
	e, rt, _ := demoTrafficFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		contexts <- r.Context()
		<-r.Context().Done()
	}))
	other := rt
	otherID, err := demo.NewIdentity(strings.NewReader(strings.Repeat("\x01", 64)))
	if err != nil {
		t.Fatal(err)
	}
	other.Host = otherID.Name + ".example.com"
	other.DemoHost = other.Host
	other.DemoID = otherID.ID
	other.DemoLifetime = "life2"
	other.App = otherID.App
	other.Socket = provision.NestedSocket(other.Host)
	routes := e.current()
	routes[other.Host] = upstream{route: other, proxy: routes[rt.Host].proxy}
	e.upstreams.Store(&routes)
	var done sync.WaitGroup
	run := func(host string) context.Context {
		done.Add(1)
		go func() {
			defer done.Done()
			demoRunAbort(func() { e.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "https://"+host+"/", nil)) })
		}()
		select {
		case ctx := <-contexts:
			return ctx
		case <-time.After(2 * time.Second):
			t.Fatal("stream did not start")
			return nil
		}
	}
	t.Cleanup(func() { e.CancelDemoResponses(); done.Wait() })
	first := run(rt.Host)
	second := run(other.Host)
	e.CancelDemoResponses(demoTrafficID(rt))
	select {
	case <-first.Done():
	case <-time.After(time.Second):
		t.Fatal("revoked stream remained active")
	}
	if second.Err() != nil {
		t.Fatal("unrelated stream cancelled")
	}
	e.CancelDemoResponses()
	select {
	case <-second.Done():
	case <-time.After(time.Second):
		t.Fatal("off left stream active")
	}
}
