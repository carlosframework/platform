package edge

// The per-instance rate limit (#358) on the edge's request path. Every
// request here goes through Edge.ServeHTTP (or serveDoor, which hands it to
// ServeHTTP) against a real upstream; nothing calls rateAdmit directly.

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/doorkey"
	"github.com/carlosframework/platform/internal/ratelimit"
	"github.com/carlosframework/platform/internal/registry"
)

const (
	rlHost  = "shop.example.com"
	rlAlias = "www.shop.example"
	// rlPeerHeader is how a test names the client address. The front server
	// below turns it into RemoteAddr and deletes it, so the edge sees an
	// ordinary connection from that address.
	rlPeerHeader = "X-Rate-Test-Peer"
)

// rlClient bounds every request, so a limiter that lets through what it
// should refuse fails the test instead of hanging it on a blocked upstream.
var rlClient = &http.Client{Timeout: 10 * time.Second}

// rateScene is an edge serving rlHost, behind a front server that sets each
// request's peer address from rlPeerHeader.
type rateScene struct {
	e     *Edge
	front *httptest.Server
}

// newRateScene builds the edge in mode ("" leaves CARLOS_RATE_LIMIT empty,
// which is observe). The mode is read in New, so it is set first.
func newRateScene(t *testing.T, mode string, act Activator, routes ...registry.Route) *rateScene {
	t.Helper()
	t.Setenv("CARLOS_RATE_LIMIT", mode)
	reg := openReg(t)
	for _, rt := range routes {
		if err := reg.Upsert(rt); err != nil {
			t.Fatalf("upsert %s: %v", rt.Host, err)
		}
	}
	e, err := New(reg, act)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.probers.Stop)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p := r.Header.Get(rlPeerHeader); p != "" {
			r.Header.Del(rlPeerHeader)
			r.RemoteAddr = net.JoinHostPort(p, "40000")
		}
		e.ServeHTTP(w, r)
	}))
	t.Cleanup(front.Close)
	return &rateScene{e: e, front: front}
}

func rlRoute(addr, rateLimit string) registry.Route {
	return registry.Route{Host: rlHost, Kind: "instance", Addr: addr, Status: "ready", App: "web", RateLimit: rateLimit}
}

type rlResult struct {
	status int
	header http.Header
	body   string
	err    error
}

// do sends one request from peer and reads the whole answer. Accept-Encoding
// is pinned to identity so the edge's compressor never holds a streamed
// response back.
func (s *rateScene) do(peer, host, path string) rlResult {
	req, err := http.NewRequest(http.MethodGet, s.front.URL+path, nil)
	if err != nil {
		return rlResult{err: err}
	}
	req.Host = host
	req.Header.Set(rlPeerHeader, peer)
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := rlClient.Do(req)
	if err != nil {
		return rlResult{err: err}
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return rlResult{status: resp.StatusCode, header: resp.Header, body: string(b), err: err}
}

func (s *rateScene) get(t *testing.T, peer, host, path string) rlResult {
	t.Helper()
	res := s.do(peer, host, path)
	if res.err != nil {
		t.Fatalf("GET %s%s from %s: %v", host, path, peer, res.err)
	}
	return res
}

// goGet sends a request in the background; the answer arrives on the channel.
func (s *rateScene) goGet(peer, host, path string) <-chan rlResult {
	ch := make(chan rlResult, 1)
	go func() { ch <- s.do(peer, host, path) }()
	return ch
}

func wantOK(t *testing.T, res rlResult, what string) {
	t.Helper()
	if res.status != http.StatusOK {
		t.Fatalf("%s: status %d %q, want 200", what, res.status, res.body)
	}
}

// want429 checks the whole refusal: status, Retry-After, no-store and the body.
func want429(t *testing.T, res rlResult, retryAfter, what string) {
	t.Helper()
	if res.status != http.StatusTooManyRequests {
		t.Fatalf("%s: status %d %q, want 429", what, res.status, res.body)
	}
	if got := res.header.Get("Retry-After"); got != retryAfter {
		t.Fatalf("%s: Retry-After %q, want %q", what, got, retryAfter)
	}
	if got := res.header.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("%s: Cache-Control %q, want no-store", what, got)
	}
	if res.body != rateLimitBody {
		t.Fatalf("%s: body %q, want %q", what, res.body, rateLimitBody)
	}
}

func waitResult(t *testing.T, ch <-chan rlResult, what string) rlResult {
	t.Helper()
	select {
	case res := <-ch:
		if res.err != nil {
			t.Fatalf("%s: %v", what, res.err)
		}
		return res
	case <-time.After(10 * time.Second):
		t.Fatalf("%s: no answer", what)
	}
	return rlResult{}
}

// blockingUpstream answers every request only once release is closed, and
// says on arrived each time one reaches it.
type blockingUpstream struct {
	srv     *httptest.Server
	arrived chan struct{}
	release chan struct{}
	hits    atomic.Int64
	once    sync.Once
}

func newBlockingUpstream(t *testing.T) *blockingUpstream {
	t.Helper()
	b := &blockingUpstream{arrived: make(chan struct{}, 64), release: make(chan struct{})}
	b.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.hits.Add(1)
		b.arrived <- struct{}{}
		<-b.release
		io.WriteString(w, "done")
	}))
	// Open the gate before closing the server, whatever the test did.
	t.Cleanup(b.srv.Close)
	t.Cleanup(b.open)
	return b
}

func (b *blockingUpstream) open() { b.once.Do(func() { close(b.release) }) }

func (b *blockingUpstream) addr() string { return b.srv.Listener.Addr().String() }

func (b *blockingUpstream) waitArrived(t *testing.T, what string) {
	t.Helper()
	select {
	case <-b.arrived:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s never reached the upstream", what)
	}
}

// countingUpstream answers at once with body, counting hits.
func countingUpstream(t *testing.T, body string, hdr map[string]string) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	n := new(atomic.Int64)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		for k, v := range hdr {
			w.Header().Set(k, v)
		}
		io.WriteString(w, body)
	}))
	t.Cleanup(ts.Close)
	return ts, n
}

// ---- fair share -------------------------------------------------------------

// Two clients fill busy_at; the one already holding its share is refused,
// and the refusal never reaches the upstream. A third client, holding
// nothing, still gets through: only the heaviest are shed.
func TestRateEnforceShedsWhenBusy(t *testing.T) {
	up := newBlockingUpstream(t)
	s := newRateScene(t, "enforce", nil, rlRoute(up.addr(), `{"busy_at":2,"client_share":1}`))
	t.Cleanup(up.open) // before the front server closes on a failure

	a := s.goGet("203.0.113.1", rlHost, "/a")
	up.waitArrived(t, "A's first request")
	b := s.goGet("203.0.113.2", rlHost, "/b")
	up.waitArrived(t, "B's request")
	if n := s.e.rateLimiter.InFlight(rlHost); n != 2 {
		t.Fatalf("InFlight = %d, want 2 while both wait on the upstream", n)
	}

	want429(t, s.get(t, "203.0.113.1", rlHost, "/a2"), "1", "A's second request while busy")
	if n := up.hits.Load(); n != 2 {
		t.Fatalf("upstream hits = %d, want 2: a shed request must never reach the upstream", n)
	}

	c := s.goGet("203.0.113.3", rlHost, "/c")
	up.waitArrived(t, "C's request (holding no slots)")

	up.open()
	for name, ch := range map[string]<-chan rlResult{"A": a, "B": b, "C": c} {
		wantOK(t, waitResult(t, ch, name), name)
	}
	if n := s.e.rateLimiter.InFlight(rlHost); n != 0 {
		t.Fatalf("InFlight = %d after every request was answered, want 0", n)
	}
}

// A quiet instance at the defaults never refuses an ordinary client.
func TestRateQuietNeverRefuses(t *testing.T) {
	ts, _ := countingUpstream(t, "ok", nil)
	s := newRateScene(t, "enforce", nil, rlRoute(ts.Listener.Addr().String(), ""))
	for i := range 200 {
		wantOK(t, s.get(t, "203.0.113.1", rlHost, fmt.Sprintf("/page/%d", i)), fmt.Sprintf("request %d", i))
	}
}

// ---- backstop and the wake path ---------------------------------------------

// sleepyActivator is an instance that sleeps until a request wakes it. A wake
// waits on wakeDone, so a test can hold one open.
type sleepyActivator struct {
	mu       sync.Mutex
	awake    bool
	wakes    int
	wakeDone chan struct{}
}

func (a *sleepyActivator) ServeHTTP(w http.ResponseWriter, r *http.Request, rt registry.Route, proxy http.Handler) bool {
	a.mu.Lock()
	if !a.awake {
		a.wakes++
		a.mu.Unlock()
		<-a.wakeDone
		a.mu.Lock()
		a.awake = true
	}
	a.mu.Unlock()
	proxy.ServeHTTP(w, r)
	return true
}

func (a *sleepyActivator) RetireExcept(map[string]bool) {}
func (a *sleepyActivator) AdmitHeldLeg(context.Context, registry.Route) (HeldLeg, error) {
	return nil, errors.New("asleep")
}
func (a *sleepyActivator) HeldAdmissible(string) bool   { return false }
func (a *sleepyActivator) SetHeldWakeHook(func(string)) {}

func (a *sleepyActivator) wakeCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.wakes
}

// Review Focus 2: a refused request never wakes the instance. The first
// request wakes it and holds its slot while it waits; the second, over the
// backstop, is refused without reaching the activator; and once the
// instance is asleep again, a request with an empty bucket is refused
// without a wake.
func TestRateBackstopRefusesWithoutWake(t *testing.T) {
	ts, _ := countingUpstream(t, "awake", nil)
	act := &sleepyActivator{wakeDone: make(chan struct{})}
	rt := rlRoute(ts.Listener.Addr().String(), `{"rate":1,"burst":1}`)
	rt.Hibernate = true
	s := newRateScene(t, "enforce", act, rt)
	var wakeOnce sync.Once
	finishWake := func() { wakeOnce.Do(func() { close(act.wakeDone) }) }
	t.Cleanup(finishWake) // before the front server closes on a failure

	first := s.goGet("203.0.113.1", rlHost, "/")
	deadline := time.Now().Add(10 * time.Second)
	for act.wakeCount() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the first request never reached the activator")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if n := s.e.rateLimiter.InFlight(rlHost); n != 1 {
		t.Fatalf("InFlight = %d during the wake, want 1: a request waiting on a wake holds its slot", n)
	}

	want429(t, s.get(t, "203.0.113.1", rlHost, "/"), "1", "second request during the wake")
	if n := act.wakeCount(); n != 1 {
		t.Fatalf("wakes = %d, want 1", n)
	}

	finishWake()
	wantOK(t, waitResult(t, first, "first request"), "first request")

	act.mu.Lock()
	act.awake = false // idled out
	act.mu.Unlock()
	want429(t, s.get(t, "203.0.113.1", rlHost, "/"), "1", "request to the sleeping instance with an empty bucket")
	if n := act.wakeCount(); n != 1 {
		t.Fatalf("wakes = %d after a refused request, want 1: a refusal must never wake", n)
	}
}

// The slot is held until the instance sends headers, not until the body is
// done: while a long body streams, the same client is not counted as busy.
func TestRateSlotReleasedAtHeaders(t *testing.T) {
	stop := make(chan struct{})
	var stopOnce sync.Once
	stopStream := func() { stopOnce.Do(func() { close(stop) }) }
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/stream" {
			io.WriteString(w, "ok")
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		limit := time.After(2 * time.Second)
		for {
			select {
			case <-stop:
				return
			case <-limit:
				return
			case <-time.After(20 * time.Millisecond):
				io.WriteString(w, "tick\n")
				w.(http.Flusher).Flush()
			}
		}
	}))
	t.Cleanup(ts.Close)
	t.Cleanup(stopStream)
	s := newRateScene(t, "enforce", nil, rlRoute(ts.Listener.Addr().String(), `{"busy_at":1,"client_share":1}`))

	req, _ := http.NewRequest(http.MethodGet, s.front.URL+"/stream", nil)
	req.Host = rlHost
	req.Header.Set(rlPeerHeader, "203.0.113.1")
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := rlClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stream status = %d", resp.StatusCode)
	}
	if _, err := resp.Body.Read(make([]byte, 1)); err != nil {
		t.Fatalf("stream body: %v", err)
	}

	if n := s.e.rateLimiter.InFlight(rlHost); n != 0 {
		t.Fatalf("InFlight = %d while the body streams, want 0: the slot goes back at headers", n)
	}
	wantOK(t, s.get(t, "203.0.113.1", rlHost, "/other"), "the streaming client's next request")
	wantOK(t, s.get(t, "203.0.113.2", rlHost, "/other"), "a second client during the stream")
	stopStream()
	io.Copy(io.Discard, resp.Body)
}

// An upgrade holds a slot like any request until the instance answers its
// handshake (§4.2), through a writer that is still an http.Hijacker. The
// activator answers each one at once, so the slot goes back and ten
// upgrades leave nothing held. Over the backstop the next is refused before
// the activator.
func TestRateUpgradeHeldUntilAnswered(t *testing.T) {
	var calls atomic.Int64
	var e *Edge
	var heldDuring atomic.Int64
	act := activatorFunc(func(w http.ResponseWriter, r *http.Request, rt registry.Route, proxy http.Handler) bool {
		calls.Add(1)
		if _, ok := w.(http.Hijacker); !ok {
			t.Error("the activator got an upgrade writer that is not an http.Hijacker")
		}
		heldDuring.Add(int64(e.rateLimiter.InFlight(rlHost)))
		w.WriteHeader(http.StatusSwitchingProtocols)
		return true
	})
	rt := rlRoute("127.0.0.1:1", `{"rate":1,"burst":10}`)
	rt.Hibernate = true
	e = newRateScene(t, "enforce", act, rt).e

	upgrade := func() *hijackableRecorder {
		req := httptest.NewRequest(http.MethodGet, "http://"+rlHost+"/socket", nil)
		req.RemoteAddr = "203.0.113.1:40000"
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "websocket")
		rec := &hijackableRecorder{ResponseRecorder: httptest.NewRecorder()}
		e.ServeHTTP(rec, req)
		return rec
	}
	for i := range 10 {
		if rec := upgrade(); rec.Code != http.StatusSwitchingProtocols {
			t.Fatalf("upgrade %d: status %d, want 101", i, rec.Code)
		}
	}
	if n := heldDuring.Load(); n != 10 {
		t.Fatalf("slots held during admitted upgrades summed to %d, want 10: each holds one until it is answered", n)
	}
	if n := e.rateLimiter.InFlight(rlHost); n != 0 {
		t.Fatalf("InFlight = %d after ten upgrades, want 0", n)
	}
	rec := upgrade()
	res := rlResult{status: rec.Code, header: rec.Header(), body: rec.Body.String()}
	want429(t, res, "1", "the eleventh upgrade, over the backstop")
	if n := calls.Load(); n != 10 {
		t.Fatalf("activator calls = %d, want 10: a refused upgrade never reaches it", n)
	}
}

// A Connection: Upgrade header is the client's to send, so it buys nothing:
// a request carrying one that the instance never upgrades is counted while
// it waits like any other, and the same client is shed behind it while the
// instance is busy.
func TestRateUpgradeHeaderWithoutUpgradeHoldsSlot(t *testing.T) {
	up := newBlockingUpstream(t)
	s := newRateScene(t, "enforce", nil, rlRoute(up.addr(), `{"busy_at":1,"client_share":1}`))
	t.Cleanup(up.open) // before the front server closes on a failure

	upgradeHeaderGet := func(path string) <-chan rlResult {
		ch := make(chan rlResult, 1)
		go func() {
			req, err := http.NewRequest(http.MethodGet, s.front.URL+path, nil)
			if err != nil {
				ch <- rlResult{err: err}
				return
			}
			req.Host = rlHost
			req.Header.Set(rlPeerHeader, "203.0.113.1")
			req.Header.Set("Connection", "Upgrade")
			req.Header.Set("Upgrade", "websocket")
			resp, err := rlClient.Do(req)
			if err != nil {
				ch <- rlResult{err: err}
				return
			}
			defer resp.Body.Close()
			b, err := io.ReadAll(resp.Body)
			ch <- rlResult{status: resp.StatusCode, header: resp.Header, body: string(b), err: err}
		}()
		return ch
	}

	slow := upgradeHeaderGet("/slow")
	up.waitArrived(t, "the slow request")
	if n := s.e.rateLimiter.InFlight(rlHost); n != 1 {
		t.Fatalf("InFlight = %d while a Connection: Upgrade request that never upgrades waits on the instance, want 1", n)
	}
	want429(t, waitResult(t, upgradeHeaderGet("/again"), "the same client's second request"), "1",
		"the same client's second Connection: Upgrade request while busy")
	if n := up.hits.Load(); n != 1 {
		t.Fatalf("upstream hits = %d, want 1: a shed request must never reach the upstream", n)
	}

	up.open()
	wantOK(t, waitResult(t, slow, "the slow request"), "the slow request")
	if n := s.e.rateLimiter.InFlight(rlHost); n != 0 {
		t.Fatalf("InFlight = %d after the slow request was answered, want 0", n)
	}
}

// A real WebSocket handshake through ServeHTTP and the stdlib reverse proxy:
// the slot is held while the instance considers the handshake, the proxy can
// still hijack the connection, and once the 101 is out the slot is back
// while bytes keep flowing both ways. With busy_at 1, the open socket does
// not make the instance busy for anyone, its own client included.
func TestRateWebSocketUpgradeReleasesOnceUpgraded(t *testing.T) {
	var e atomic.Pointer[Edge]
	var heldAtHandshake atomic.Int64
	heldAtHandshake.Store(-1)
	ws := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/socket" {
			io.WriteString(w, "ok")
			return
		}
		heldAtHandshake.Store(int64(e.Load().rateLimiter.InFlight(rlHost)))
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		if buf.Flush() != nil {
			return
		}
		for {
			line, err := buf.ReadString('\n')
			if err != nil {
				return
			}
			buf.WriteString("echo:" + line)
			if buf.Flush() != nil {
				return
			}
		}
	}))
	t.Cleanup(ws.Close)
	s := newRateScene(t, "enforce", nil, rlRoute(ws.Listener.Addr().String(), `{"busy_at":1,"client_share":1}`))
	e.Store(s.e)

	c, err := net.Dial("tcp", s.front.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(c, "GET /socket HTTP/1.1\r\nHost: %s\r\n%s: 203.0.113.1\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n", rlHost, rlPeerHeader)
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatalf("read handshake response: %v", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("handshake status = %d, want 101", resp.StatusCode)
	}
	if n := heldAtHandshake.Load(); n != 1 {
		t.Fatalf("InFlight = %d while the instance considered the handshake, want 1: an upgrade holds a slot until it is answered", n)
	}

	for _, msg := range []string{"one\n", "two\n"} {
		fmt.Fprint(c, msg)
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("read echo of %q: %v", msg, err)
		}
		if line != "echo:"+msg {
			t.Fatalf("echo = %q, want %q", line, "echo:"+msg)
		}
		if n := s.e.rateLimiter.InFlight(rlHost); n != 0 {
			t.Fatalf("InFlight = %d while the socket is open, want 0: the slot goes back once upgraded", n)
		}
	}
	wantOK(t, s.get(t, "203.0.113.1", rlHost, "/other"), "the socket's own client during the open socket")
	wantOK(t, s.get(t, "203.0.113.2", rlHost, "/other"), "a second client during the open socket")
}

// Review Focus 1: an alias is the primary's instance, so it spends the
// primary's bucket.
func TestRateAliasUsesPrimaryHost(t *testing.T) {
	ts, _ := countingUpstream(t, "ok", nil)
	s := newRateScene(t, "enforce", nil, rlRoute(ts.Listener.Addr().String(), `{"rate":1,"burst":1}`))
	upsertAlias(t, s.e.reg, rlAlias, rlHost)
	if err := s.e.Reload(); err != nil {
		t.Fatal(err)
	}
	wantOK(t, s.get(t, "203.0.113.1", rlHost, "/"), "primary")
	want429(t, s.get(t, "203.0.113.1", rlAlias, "/"), "1", "alias after the primary spent the bucket")
}

// ---- modes ------------------------------------------------------------------

// Observe serves what enforce would refuse, and counts and logs it.
func TestRateObserveCountsButServes(t *testing.T) {
	logs := captureLog(t)
	ts, hits := countingUpstream(t, "ok", nil)
	s := newRateScene(t, "", nil, rlRoute(ts.Listener.Addr().String(), `{"rate":1,"burst":1}`))
	m := NewUsageMeter()
	s.e.EnableUsage(m)

	wantOK(t, s.get(t, "203.0.113.1", rlHost, "/"), "first")
	wantOK(t, s.get(t, "203.0.113.1", rlHost, "/"), "second, over the backstop")
	if n := hits.Load(); n != 2 {
		t.Fatalf("upstream hits = %d, want 2", n)
	}
	row := m.Drain().Rows[rlHost]
	if row.Requests != 2 || row.RateCeiling != 1 || row.RateShed != 0 {
		t.Fatalf("row = %+v, want 2 requests and rate_ceiling 1", row)
	}
	if out := logs.String(); !strings.Contains(out, "would refuse") || !strings.Contains(out, rlHost) ||
		!strings.Contains(out, "203.0.113.1/32") {
		t.Fatalf("log = %q, want a would-refuse line naming the host and the client", out)
	}
}

// Off never touches the limiter: no slots, no buckets, no counts.
func TestRateOffDoesNothing(t *testing.T) {
	up := newBlockingUpstream(t)
	s := newRateScene(t, "off", nil, rlRoute(up.addr(), `{"busy_at":1,"client_share":1,"rate":1,"burst":1}`))
	t.Cleanup(up.open)
	m := NewUsageMeter()
	s.e.EnableUsage(m)

	var chans []<-chan rlResult
	for i := range 3 {
		chans = append(chans, s.goGet("203.0.113.1", rlHost, "/"))
		up.waitArrived(t, fmt.Sprintf("request %d", i))
		if n := s.e.rateLimiter.InFlight(rlHost); n != 0 {
			t.Fatalf("InFlight = %d in off mode, want 0", n)
		}
	}
	up.open()
	for i, ch := range chans {
		wantOK(t, waitResult(t, ch, fmt.Sprint(i)), fmt.Sprintf("request %d", i))
	}
	if row := m.Drain().Rows[rlHost]; row.RateShed != 0 || row.RateCeiling != 0 {
		t.Fatalf("row = %+v, want no rate counts in off mode", row)
	}
}

func TestRateModeFromEnv(t *testing.T) {
	for in, want := range map[string]RateMode{"": RateObserve, "observe": RateObserve, "enforce": RateEnforce, "off": RateOff, "bogus": RateObserve} {
		t.Setenv("CARLOS_RATE_LIMIT", in)
		if got := rateModeFromEnv(); got != want {
			t.Errorf("CARLOS_RATE_LIMIT=%q: mode %v, want %v", in, got, want)
		}
	}
}

// ---- exemptions -------------------------------------------------------------

// A cache hit costs the instance nothing and is never limited.
func TestRateCacheHitNeverLimited(t *testing.T) {
	ts, hits := countingUpstream(t, "cached page", map[string]string{"Cache-Control": "public, max-age=60"})
	s := newRateScene(t, "enforce", nil, rlRoute(ts.Listener.Addr().String(), `{"rate":1,"burst":1}`))
	s.e.EnableCache(NewCache(DefaultCacheMaxEntries, DefaultCacheMaxBodyBytes))

	wantOK(t, s.get(t, "203.0.113.1", rlHost, "/page"), "the miss that fills the cache")
	if res := s.get(t, "203.0.113.1", rlHost, "/page"); res.status != http.StatusOK || res.body != "cached page" {
		t.Fatalf("cache hit with an empty bucket: %d %q, want 200 from the cache", res.status, res.body)
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("upstream hits = %d, want 1", n)
	}
	// The bucket really is empty: a miss is refused, and the refusal is not
	// stored for the next caller.
	want429(t, s.get(t, "203.0.113.1", rlHost, "/other"), "1", "a miss with an empty bucket")
	if res := s.get(t, "203.0.113.2", rlHost, "/other"); res.status != http.StatusOK {
		t.Fatalf("another client's /other: %d, want 200 (a 429 must never be cached)", res.status)
	}
}

// A door caller is the box itself and is never limited, even when a public
// client at the box's own address has emptied the bucket.
func TestRateDoorCallerExempt(t *testing.T) {
	ts, _ := countingUpstream(t, "ok", nil)
	rt := rlRoute(ts.Listener.Addr().String(), `{"rate":1,"burst":1}`)
	rt.Account = "bae"
	s := newRateScene(t, "enforce", nil, rt)
	fx := newDoorKeyFixture(t)
	store := meshTestStore(t)
	key, entry := fx.mint(t, "bae", "web")
	putJSON(t, store, doorkey.RecordKey("bae", "web"), string(fx.record(t, "bae", "web", 1, entry)))
	s.e.doorKeys = fx.mirror(store)
	refreshDoorKeys(t, s.e.doorKeys)
	s.e.doorAddr = doorTestAddr

	wantOK(t, s.get(t, doorTestAddr, rlHost, "/"), "public request from the box's address")
	want429(t, s.get(t, doorTestAddr, rlHost, "/"), "1", "second public request")
	for i := range 3 {
		req := httptest.NewRequest(http.MethodGet, "http://"+rlHost+"/", nil)
		req.RemoteAddr = "@"
		req.Header.Set(doorkey.Header, key)
		rec := httptest.NewRecorder()
		s.e.serveDoor(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("door request %d: %d %q, want 200", i, rec.Code, rec.Body.String())
		}
	}
}

// A verified hop is keyed by the client it carries, not by the sending edge.
func TestRateHopKeyedByClient(t *testing.T) {
	ts, _ := countingUpstream(t, "ok", nil)
	s := newRateScene(t, "enforce", nil, rlRoute(ts.Listener.Addr().String(), `{"rate":1,"burst":1}`))
	store := meshTestStore(t)
	if err := mintMeshKey(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	m := newHomeMap(store, "annie")
	refreshHomeMap(t, m)
	s.e.homes.Store(m)
	key, _ := m.meshKeys()

	hop := func(xff string) rlResult {
		t.Helper()
		resp := hopRequest(t, s.e, rlHost, map[string]string{
			hopHeader:         "1",
			hopAuthHeader:     signHop(key, rlHost, time.Now()),
			"X-Forwarded-For": xff,
		})
		return rlResult{status: resp.StatusCode, header: resp.Header, body: readBody(t, resp)}
	}
	wantOK(t, hop("203.0.113.9"), "first client over the hop")
	wantOK(t, hop("198.51.100.7"), "second client over the same hop")
	want429(t, hop("203.0.113.9"), "1", "first client again")
}

// ---- settings ---------------------------------------------------------------

// Review Focus 4: the plan ceiling is applied per request, over whatever the
// owner set. The owner allows each client 16 in-flight while busy; a ceiling
// of 1 sheds the client's second request behind its first.
func TestRateCeilingClampsAtApply(t *testing.T) {
	up := newBlockingUpstream(t)
	s := newRateScene(t, "enforce", nil, rlRoute(up.addr(), `{"busy_at":1,"client_share":16}`))
	t.Cleanup(up.open) // before the front server closes on a failure
	var seen atomic.Value
	s.e.SetRateCeilingFor(func(rt registry.Route) ratelimit.Ceiling {
		seen.Store(rt.Host)
		return ratelimit.Ceiling{ClientShare: 1}
	})
	first := s.goGet("203.0.113.1", rlHost, "/")
	up.waitArrived(t, "the first request")
	want429(t, s.get(t, "203.0.113.1", rlHost, "/"), "1", "the second while busy, over the ceiling's share")
	if got, _ := seen.Load().(string); got != rlHost {
		t.Fatalf("ceiling hook saw host %q, want %q", got, rlHost)
	}

	// No hook is no ceiling: the owner's 16 applies again.
	s.e.SetRateCeilingFor(nil)
	second := s.goGet("203.0.113.1", rlHost, "/")
	up.waitArrived(t, "the second request without a ceiling")
	up.open()
	wantOK(t, waitResult(t, first, "first"), "first")
	wantOK(t, waitResult(t, second, "second"), "second without a ceiling")
}

// Review Focus 5: a column the edge cannot use costs the instance its own
// settings, never its service: it runs at the defaults and the edge says so.
func TestRateMalformedColumnUsesDefaults(t *testing.T) {
	logs := captureLog(t)
	ts, _ := countingUpstream(t, "ok", nil)
	bad := rlRoute(ts.Listener.Addr().String(), "{bad")
	invalid := rlRoute(ts.Listener.Addr().String(), `{"rate":-5}`)
	invalid.Host = "invalid.example.com"
	s := newRateScene(t, "enforce", nil, bad, invalid)

	for _, host := range []string{rlHost, invalid.Host} {
		for i := range 3 {
			wantOK(t, s.get(t, "203.0.113.1", host, "/"), fmt.Sprintf("%s request %d", host, i))
		}
		if up := s.e.current()[host]; up.rate.BusyAt != 0 || up.rate.Rule != (ratelimit.Rule{}) || up.rate.Paths != nil {
			t.Fatalf("%s: settings %+v, want the zero Settings (defaults)", host, up.rate)
		}
		if out := logs.String(); !strings.Contains(out, host) || !strings.Contains(out, "rate") {
			t.Fatalf("log = %q, want a line naming %s", out, host)
		}
	}
}

// ---- tunnels ----------------------------------------------------------------

// The hub has the route row and the real client, so it limits. The fleet box
// sees every tunnelled request as coming from the hub, so it never limits
// what arrives over the tunnel; it still limits its own direct traffic.
func TestRateTunnelSides(t *testing.T) {
	t.Setenv("CARLOS_RATE_LIMIT", "enforce")
	hubReg := tunnelRoute(t, registry.Route{Host: rlHost, Kind: "instance", Status: "ready", Tunnel: "pi-box", App: "web",
		RateLimit: `{"rate":1,"burst":2}`})
	hub, err := New(hubReg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hub.probers.Stop)
	hubMeter := NewUsageMeter()
	hub.EnableUsage(hubMeter)
	srv := httptest.NewServer(hub)
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	th := NewTunnelHub(u.Hostname(), map[string]string{"pi-box": "sekrit"})
	hub.EnableTunnels(th)
	if err := hub.Reload(); err != nil {
		t.Fatal(err)
	}
	if !hub.current()[rlHost].viaTunnel {
		t.Fatal("precondition: the hub's route must be viaTunnel")
	}

	app, _ := countingUpstream(t, "fleet app", nil)
	remoteReg := openReg(t)
	if err := remoteReg.Upsert(rlRoute(app.Listener.Addr().String(), `{"rate":1,"burst":1}`)); err != nil {
		t.Fatal(err)
	}
	remote, err := New(remoteReg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(remote.probers.Stop)
	remoteMeter := NewUsageMeter()
	remote.EnableUsage(remoteMeter)
	stop := startFakeRemoteHost(t, srv.URL, "pi-box", "sekrit", remote)
	t.Cleanup(stop)
	waitForTunnelState(t, th, "pi-box", "connected", e2eReconnectBound)

	viaHub := func() rlResult {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/", nil)
		req.Host = rlHost
		resp, err := rlClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return rlResult{status: resp.StatusCode, header: resp.Header, body: string(b)}
	}
	// The fleet box's own burst is 1; two tunnelled requests through means
	// it did not limit them.
	wantOK(t, viaHub(), "first request via the hub")
	wantOK(t, viaHub(), "second request via the hub")
	want429(t, viaHub(), "1", "third request: the hub's burst of 2 is spent")
	if row := hubMeter.Drain().Rows[rlHost]; row.RateCeiling != 1 {
		t.Fatalf("hub row = %+v, want rate_ceiling 1", row)
	}
	if row := remoteMeter.Drain().Rows[rlHost]; row.RateCeiling != 0 || row.RateShed != 0 || row.Requests != 2 {
		t.Fatalf("fleet row = %+v, want 2 requests and no rate counts", row)
	}

	// Control: the fleet box does enforce on a request that did not come
	// over the tunnel.
	direct := func() int {
		req := httptest.NewRequest(http.MethodGet, "http://"+rlHost+"/", nil)
		req.RemoteAddr = "198.51.100.7:40000"
		rec := httptest.NewRecorder()
		remote.ServeHTTP(rec, req)
		return rec.Code
	}
	if c := direct(); c != http.StatusOK {
		t.Fatalf("direct request to the fleet box: %d, want 200", c)
	}
	if c := direct(); c != http.StatusTooManyRequests {
		t.Fatalf("second direct request to the fleet box: %d, want 429", c)
	}
}
