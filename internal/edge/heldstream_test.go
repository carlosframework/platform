package edge

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

const heldTestHost = "shop.example.com"

// heldTestConfig is the brief's short config, with a generous Commit: no
// test that is not about the commit timer may race it. A first-response
// test must see the first leg's answer, however slowly a loaded box
// admits and proxies it; a held stream's own response comes from hold()
// when admission refuses, not from the timer. Tests about the timer set
// their own.
func heldTestConfig() HeldConfig {
	return HeldConfig{
		PerHost: 64, PerBox: 4096, PerChannel: 64,
		MaxHold: 2 * time.Second, Commit: time.Minute, LegHeader: time.Second,
		// The brief's 30 ms write deadline is set only by the tests about
		// deadlines; elsewhere a starved test process must not turn a slow
		// first write into a closed connection.
		WriteDeadline: time.Second, Tick: 50 * time.Millisecond,
		ReopenSpacing: 10 * time.Millisecond, ShortLeg: 200 * time.Millisecond, BackoffCap: 100 * time.Millisecond,
		ShortLegsToClose: 5,
	}
}

// scriptLeg is one leg the scripted activator admitted.
type scriptLeg struct {
	ctx    context.Context
	cancel context.CancelFunc
	done   atomic.Bool
}

func (l *scriptLeg) Context() context.Context { return l.ctx }
func (l *scriptLeg) Done()                    { l.done.Store(true); l.cancel() }

// scriptActivator admits held legs while asleep is false.
type scriptActivator struct {
	asleep atomic.Bool
	served atomic.Int64
	admits atomic.Int64
	mu     sync.Mutex
	legs   []*scriptLeg
}

func (a *scriptActivator) ServeHTTP(http.ResponseWriter, *http.Request, registry.Route, http.Handler) bool {
	a.served.Add(1)
	return false
}
func (a *scriptActivator) RetireExcept(map[string]bool) {}
func (a *scriptActivator) AdmitHeldLeg(ctx context.Context, _ registry.Route) (HeldLeg, error) {
	if a.asleep.Load() {
		return nil, errors.New("asleep")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	a.admits.Add(1)
	c, cancel := context.WithCancel(ctx)
	l := &scriptLeg{ctx: c, cancel: cancel}
	a.mu.Lock()
	a.legs = append(a.legs, l)
	a.mu.Unlock()
	return l, nil
}
func (a *scriptActivator) HeldAdmissible(string) bool   { return !a.asleep.Load() }
func (a *scriptActivator) SetHeldWakeHook(func(string)) {}

func (a *scriptActivator) lastLeg() *scriptLeg {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.legs) == 0 {
		return nil
	}
	return a.legs[len(a.legs)-1]
}

// legSeen is what the fake proxy recorded about one leg request.
type legSeen struct {
	at          time.Time
	rawQuery    string
	lastEventID string
	header      http.Header
}

// scriptProxy serves one leg per call from serve, recording each request.
type scriptProxy struct {
	mu    sync.Mutex
	seen  []legSeen
	serve func(n int, w http.ResponseWriter, r *http.Request)
}

func (p *scriptProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	n := len(p.seen)
	p.seen = append(p.seen, legSeen{at: time.Now(), rawQuery: r.URL.RawQuery, lastEventID: r.Header.Get("Last-Event-ID"), header: r.Header.Clone()})
	p.mu.Unlock()
	p.serve(n, w, r)
}

func (p *scriptProxy) legs() []legSeen {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]legSeen(nil), p.seen...)
}

// sseHead writes a 200 identity event-stream head and flushes it.
func sseHead(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	w.(http.Flusher).Flush()
}

func sseSend(w http.ResponseWriter, s string) {
	_, _ = io.WriteString(w, s)
	w.(http.Flusher).Flush()
}

// heldHarness serves e.serveHeld on an httptest server.
type heldHarness struct {
	e     *Edge
	act   *scriptActivator
	proxy *scriptProxy
	srv   *httptest.Server
	ends  chan heldCloseReason
}

func newHeldHarness(t *testing.T, cfg HeldConfig, serve func(n int, w http.ResponseWriter, r *http.Request)) *heldHarness {
	t.Helper()
	h := &heldHarness{act: &scriptActivator{}, proxy: &scriptProxy{serve: serve}, ends: make(chan heldCloseReason, 64)}
	h.e = &Edge{act: h.act, held: newHeldSet(cfg)}
	h.e.held.onFinish = func(_ string, r heldCloseReason) { h.ends <- r }
	rt := registry.Route{Host: heldTestHost}
	h.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.e.serveHeld(w, r, rt, h.proxy)
	}))
	return h
}

func (h *heldHarness) start(t *testing.T) {
	h.srv.Start()
	t.Cleanup(h.srv.Close)
}

func (h *heldHarness) get(t *testing.T, path string, hdr map[string]string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, h.srv.URL+path, nil)
	req.Header.Set("Accept", "text/event-stream")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := h.srv.Client().Do(req)
	if err != nil {
		select {
		case r := <-h.ends:
			t.Fatalf("get: %v (stream closed: %v)", err, r)
		case <-time.After(100 * time.Millisecond):
			t.Fatalf("get: %v", err)
		}
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

// readFor reads body for d and returns what arrived.
func readFor(body io.Reader, d time.Duration) (string, error) {
	var (
		mu  sync.Mutex
		buf strings.Builder
		err error
	)
	done := make(chan struct{})
	go func() {
		defer close(done)
		b := make([]byte, 1024)
		for {
			n, e := body.Read(b)
			mu.Lock()
			buf.Write(b[:n])
			if e != nil {
				err = e
				mu.Unlock()
				return
			}
			mu.Unlock()
		}
	}()
	select {
	case <-done:
	case <-time.After(d):
	}
	mu.Lock()
	defer mu.Unlock()
	return buf.String(), err
}

func TestHeldAsleepCommitsAndPings(t *testing.T) {
	h := newHeldHarness(t, heldTestConfig(), func(int, http.ResponseWriter, *http.Request) { t.Error("proxy called while asleep") })
	h.act.asleep.Store(true)
	h.start(t)
	resp := h.get(t, "/live?carlos_hold=1", nil)
	if resp.StatusCode != 200 || resp.Header.Get("Cache-Control") != "no-store" || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("status %d headers %v", resp.StatusCode, resp.Header)
	}
	body, _ := readFor(resp.Body, 150*time.Millisecond)
	if !strings.Contains(body, ": ping\n") {
		t.Fatalf("no heartbeat in %q", body)
	}
	if strings.Contains(body, ": ping\n\n") {
		t.Fatalf("heartbeat followed by a blank line: %q", body)
	}
	if h.act.served.Load() != 0 {
		t.Fatal("activator ServeHTTP called")
	}
}

// The first heartbeat is due one Tick after the response headers, not two:
// the commit's own write lands just after the tick timer starts, and the
// first tick must not mistake that for a fresh write and skip a whole beat.
func TestHeldFirstPingAtOneTick(t *testing.T) {
	cfg := heldTestConfig()
	cfg.Tick = 200 * time.Millisecond
	h := newHeldHarness(t, cfg, func(int, http.ResponseWriter, *http.Request) { t.Error("proxy called while asleep") })
	h.act.asleep.Store(true)
	h.start(t)
	resp := h.get(t, "/live?carlos_hold=1", nil)
	start := time.Now()
	pings := make(chan time.Time, 4)
	go func() {
		br := bufio.NewReader(resp.Body)
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				return
			}
			if line == ": ping\n" {
				pings <- time.Now()
			}
		}
	}()
	var first, second time.Time
	select {
	case first = <-pings:
	case <-time.After(4 * cfg.Tick):
		t.Fatal("no heartbeat in 4 ticks")
	}
	if d := first.Sub(start); d >= cfg.Tick*3/2 {
		t.Fatalf("first ping at %v, want before %v", d, cfg.Tick*3/2)
	}
	select {
	case second = <-pings:
	case <-time.After(4 * cfg.Tick):
		t.Fatal("no second heartbeat in 4 ticks")
	}
	if d := second.Sub(first); d < cfg.Tick/2 || d >= cfg.Tick*3/2 {
		t.Fatalf("second ping %v after the first, want about %v", d, cfg.Tick)
	}
}

func TestHeldSeedsCursor(t *testing.T) {
	h := newHeldHarness(t, heldTestConfig(), func(int, http.ResponseWriter, *http.Request) {})
	h.act.asleep.Store(true)
	h.start(t)
	resp := h.get(t, "/live?carlos_hold=1", map[string]string{"Last-Event-ID": "42"})
	body, _ := readFor(resp.Body, 80*time.Millisecond)
	if !strings.HasPrefix(body, "id: 42\n\n") {
		t.Fatalf("body %q does not begin with the cursor seed", body)
	}
}

func TestHeldResumeSendsLastEventID(t *testing.T) {
	h := newHeldHarness(t, heldTestConfig(), func(n int, w http.ResponseWriter, r *http.Request) {
		sseHead(w)
		if n == 0 {
			sseSend(w, "id: 1\ndata: a\n\n")
			sseSend(w, "id: 2\ndata: b\n\n")
		}
		<-r.Context().Done()
	})
	h.start(t)
	resp := h.get(t, "/live?x=1&carlos_hold=1", nil)
	br := bufio.NewReader(resp.Body)
	for _, want := range []string{"id: 1", "data: a", "", "id: 2", "data: b", ""} {
		line, err := br.ReadString('\n')
		if err != nil || strings.TrimRight(line, "\n") != want {
			t.Fatalf("read %q (%v), want %q", line, err, want)
		}
	}
	h.act.asleep.Store(true)
	h.act.lastLeg().cancel()
	time.Sleep(30 * time.Millisecond)
	if n := len(h.proxy.legs()); n != 1 {
		t.Fatalf("legs while asleep: %d", n)
	}
	h.act.asleep.Store(false)
	h.e.held.wake(heldTestHost)
	waitFor(t, time.Second, "second leg", func() bool { return len(h.proxy.legs()) == 2 })
	l := h.proxy.legs()[1]
	if l.lastEventID != "2" {
		t.Fatalf("second leg Last-Event-ID %q", l.lastEventID)
	}
	if strings.Contains(l.rawQuery, "carlos_hold") || l.rawQuery != "x=1" {
		t.Fatalf("second leg query %q", l.rawQuery)
	}
	if h.proxy.legs()[0].lastEventID != "" {
		t.Fatalf("first leg carried Last-Event-ID %q", h.proxy.legs()[0].lastEventID)
	}
}

func TestHeldRedirectBecomes204(t *testing.T) {
	h := newHeldHarness(t, heldTestConfig(), func(_ int, w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
	})
	h.start(t)
	resp := h.get(t, "/live?carlos_hold=1", nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if resp.Header.Get("Location") != "" {
		t.Fatal("Location passed through")
	}
	if h.act.served.Load() != 0 {
		t.Fatal("activator ServeHTTP called")
	}
}

func TestHeldPassThrough401(t *testing.T) {
	h := newHeldHarness(t, heldTestConfig(), func(_ int, w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, "sign in again")
	})
	h.start(t)
	resp := h.get(t, "/live?carlos_hold=1", nil)
	body, err := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusUnauthorized || string(body) != "sign in again" || err != nil {
		t.Fatalf("status %d body %q err %v", resp.StatusCode, body, err)
	}
}

func TestHeldNonSSE200Is502(t *testing.T) {
	h := newHeldHarness(t, heldTestConfig(), func(_ int, w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<p>hi</p>")
	})
	h.start(t)
	resp := h.get(t, "/live?carlos_hold=1", nil)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

func TestHeldFirstLegHeaders(t *testing.T) {
	h := newHeldHarness(t, heldTestConfig(), func(_ int, w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=60")
		w.Header().Set("X-App", "yes")
		w.Header().Set("Content-Length", "999")
		sseHead(w)
		<-r.Context().Done()
	})
	h.start(t)
	resp := h.get(t, "/live?carlos_hold=1", nil)
	if resp.StatusCode != 200 || resp.Header.Get("X-App") != "yes" || resp.Header.Get("Cache-Control") != "no-store" || resp.ContentLength != -1 {
		t.Fatalf("status %d headers %v len %d", resp.StatusCode, resp.Header, resp.ContentLength)
	}
	if got := h.proxy.legs()[0].header.Get("Accept-Encoding"); got != "identity" {
		t.Fatalf("leg Accept-Encoding %q", got)
	}
}

func TestHeldReopenRefusedCloses(t *testing.T) {
	h := newHeldHarness(t, heldTestConfig(), func(n int, w http.ResponseWriter, r *http.Request) {
		if n == 0 {
			sseHead(w)
			sseSend(w, "id: 1\ndata: a\n\n")
			return
		}
		w.WriteHeader(http.StatusForbidden)
	})
	h.start(t)
	resp := h.get(t, "/live?carlos_hold=1", nil)
	body, err := readFor(resp.Body, 2*time.Second)
	if err != io.EOF {
		t.Fatalf("stream did not end: %v (body %q)", err, body)
	}
	if body != "id: 1\ndata: a\n\n" {
		t.Fatalf("body %q", body)
	}
	if r := <-h.ends; r != heldCloseRefused {
		t.Fatalf("close reason %v", r)
	}
}

func TestHeldShortLegsClose(t *testing.T) {
	cfg := heldTestConfig()
	h := newHeldHarness(t, cfg, func(n int, w http.ResponseWriter, r *http.Request) {
		sseHead(w)
		sseSend(w, fmt.Sprintf("id: %d\ndata: x\n\n", n))
	})
	h.start(t)
	resp := h.get(t, "/live?carlos_hold=1", nil)
	if _, err := readFor(resp.Body, 3*time.Second); err != io.EOF {
		t.Fatalf("stream did not end: %v", err)
	}
	if r := <-h.ends; r != heldCloseShortLegs {
		t.Fatalf("close reason %v", r)
	}
	legs := h.proxy.legs()
	if len(legs) != cfg.ShortLegsToClose {
		t.Fatalf("legs %d, want %d", len(legs), cfg.ShortLegsToClose)
	}
	for i := 1; i < len(legs); i++ {
		if gap := legs[i].at.Sub(legs[i-1].at); gap < cfg.ReopenSpacing {
			t.Fatalf("legs %d and %d started %v apart", i-1, i, gap)
		}
		if legs[i].lastEventID != fmt.Sprint(i-1) {
			t.Fatalf("leg %d Last-Event-ID %q", i, legs[i].lastEventID)
		}
	}
}

func TestHeldOverCapRetry(t *testing.T) {
	cfg := heldTestConfig()
	cfg.PerHost = 1
	h := newHeldHarness(t, cfg, func(int, http.ResponseWriter, *http.Request) {})
	h.act.asleep.Store(true)
	h.start(t)
	first := h.get(t, "/live?carlos_hold=1", nil)
	if first.StatusCode != 200 {
		t.Fatalf("first status %d", first.StatusCode)
	}
	waitFor(t, time.Second, "first held", func() bool { return len(h.e.held.hosts()) == 1 })
	before := h.act.admits.Load()
	second := h.get(t, "/live?carlos_hold=1", nil)
	body, err := io.ReadAll(second.Body)
	if err != nil || string(body) != "retry: 30000\n\n" || second.StatusCode != 200 ||
		second.Header.Get("Content-Type") != "text/event-stream" || second.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("over cap: status %d headers %v body %q err %v", second.StatusCode, second.Header, body, err)
	}
	if h.act.admits.Load() != before {
		t.Fatal("over-cap stream reached the activator")
	}
}

func TestHeldDropsCommentOnlyBlocks(t *testing.T) {
	h := newHeldHarness(t, heldTestConfig(), func(_ int, w http.ResponseWriter, r *http.Request) {
		sseHead(w)
		sseSend(w, ": app ping\n\n")
		sseSend(w, "id: 3\ndata: x\n\n")
		<-r.Context().Done()
	})
	h.start(t)
	resp := h.get(t, "/live?carlos_hold=1", nil)
	body, _ := readFor(resp.Body, 40*time.Millisecond)
	if strings.Contains(body, "app ping") || !strings.HasPrefix(body, "id: 3\ndata: x\n\n") {
		t.Fatalf("body %q", body)
	}
}

func TestHeldStripsSidecarHeader(t *testing.T) {
	h := newHeldHarness(t, heldTestConfig(), func(_ int, w http.ResponseWriter, r *http.Request) {
		sseHead(w)
		<-r.Context().Done()
	})
	h.start(t)
	h.get(t, "/live?carlos_hold=1", map[string]string{"X-Carlos-Sidecar": "1", "Connection": "keep-alive, X-Drop", "X-Drop": "1"})
	waitFor(t, time.Second, "leg", func() bool { return len(h.proxy.legs()) == 1 })
	hdr := h.proxy.legs()[0].header
	if hdr.Get("X-Carlos-Sidecar") != "" || hdr.Get("X-Drop") != "" || hdr.Get("Connection") != "" {
		t.Fatalf("leg headers %v", hdr)
	}
}

func TestHeldMaxHoldCloses(t *testing.T) {
	cfg := heldTestConfig()
	cfg.MaxHold = 100 * time.Millisecond
	h := newHeldHarness(t, cfg, func(int, http.ResponseWriter, *http.Request) {})
	h.act.asleep.Store(true)
	h.start(t)
	resp := h.get(t, "/live?carlos_hold=1", nil)
	if _, err := readFor(resp.Body, time.Second); err != io.EOF {
		t.Fatalf("stream did not end: %v", err)
	}
	if r := <-h.ends; r != heldCloseMaxHold {
		t.Fatalf("close reason %v", r)
	}
}

func TestHeldCloseHost(t *testing.T) {
	h := newHeldHarness(t, heldTestConfig(), func(int, http.ResponseWriter, *http.Request) {})
	h.act.asleep.Store(true)
	h.start(t)
	resp := h.get(t, "/live?carlos_hold=1", nil)
	waitFor(t, time.Second, "held", func() bool { return len(h.e.held.hosts()) == 1 })
	h.e.held.closeHost(heldTestHost)
	if _, err := readFor(resp.Body, time.Second); err != io.EOF {
		t.Fatalf("stream did not end: %v", err)
	}
	if r := <-h.ends; r != heldCloseUnmanaged {
		t.Fatalf("close reason %v", r)
	}
	if len(h.e.held.hosts()) != 0 {
		t.Fatal("host still held")
	}
}

func TestHeldSwapReopensAtOnce(t *testing.T) {
	cfg := heldTestConfig()
	cfg.Tick = time.Hour // the tick must not be what reopens
	h := newHeldHarness(t, cfg, func(n int, w http.ResponseWriter, r *http.Request) {
		sseHead(w)
		sseSend(w, fmt.Sprintf("id: %d\ndata: x\n\n", n))
		<-r.Context().Done()
	})
	h.start(t)
	resp := h.get(t, "/live?carlos_hold=1", nil)
	go func() { _, _ = io.Copy(io.Discard, resp.Body) }()
	for i := 1; i <= 7; i++ {
		waitFor(t, time.Second, "leg", func() bool { return len(h.proxy.legs()) == i })
		time.Sleep(5 * time.Millisecond)
		h.act.lastLeg().cancel() // a swap: admissible throughout
	}
	waitFor(t, time.Second, "leg after swaps", func() bool { return len(h.proxy.legs()) == 8 })
	if len(h.e.held.hosts()) != 1 {
		t.Fatal("stream closed by swaps")
	}
}

func TestHeldHTTP2IdleSurvivesWriteDeadline(t *testing.T) {
	cfg := heldTestConfig()
	cfg.Tick = 100 * time.Millisecond
	cfg.WriteDeadline = 30 * time.Millisecond
	h := newHeldHarness(t, cfg, func(int, http.ResponseWriter, *http.Request) {})
	h.act.asleep.Store(true)
	h.srv.EnableHTTP2 = true
	h.srv.StartTLS()
	t.Cleanup(h.srv.Close)
	resp := h.get(t, "/live?carlos_hold=1", nil)
	if resp.ProtoMajor != 2 {
		t.Fatalf("proto %s", resp.Proto)
	}
	// About nine heartbeats are due in a second; four leaves room for a
	// loaded box. The point is that the stream is never reset.
	body, err := readFor(resp.Body, time.Second)
	if err != nil {
		t.Fatalf("stream ended: %v (body %q)", err, body)
	}
	if n := strings.Count(body, ": ping\n"); n < 4 {
		t.Fatalf("%d heartbeats in %q", n, body)
	}
}

// deadlineWriter records, for the last downstream write or flush that
// failed, the write deadline armed for it and when the call returned, so a
// test measures the deadline at the writer rather than at whoever observes
// the stream ending.
type deadlineWriter struct {
	http.ResponseWriter
	rc        *http.ResponseController
	mu        sync.Mutex
	armed     time.Time // the deadline last armed (zero: disarmed)
	armedAt   time.Time // when it was armed
	failArm   time.Time // armed deadline for the failed call
	failAtArm time.Time
	failDone  time.Time // when the failed call returned
}

func (d *deadlineWriter) SetWriteDeadline(t time.Time) error {
	d.mu.Lock()
	d.armed, d.armedAt = t, time.Now()
	d.mu.Unlock()
	return d.rc.SetWriteDeadline(t)
}

func (d *deadlineWriter) note(err error) {
	if err == nil {
		return
	}
	now := time.Now()
	d.mu.Lock()
	if d.failDone.IsZero() {
		d.failArm, d.failAtArm, d.failDone = d.armed, d.armedAt, now
	}
	d.mu.Unlock()
}

func (d *deadlineWriter) Write(b []byte) (int, error) {
	n, err := d.ResponseWriter.Write(b)
	d.note(err)
	return n, err
}

func (d *deadlineWriter) FlushError() error {
	err := d.rc.Flush()
	d.note(err)
	return err
}

func TestHeldBlockedWriteEnds(t *testing.T) {
	cfg := heldTestConfig()
	cfg.WriteDeadline = 30 * time.Millisecond
	cfg.MaxHold = time.Minute
	// writeSlack bounds how long after its armed deadline the failed write
	// may return: the deadline fires in the runtime's netpoller, so a
	// loaded box adds scheduling delay, but a write that is not bounded by
	// the deadline at all (one armed for the idle time, or none) blocks for
	// the test's whole life.
	const writeSlack = time.Second
	big := "data: " + strings.Repeat("x", 16<<10) + "\n\n"
	h := newHeldHarness(t, cfg, func(n int, w http.ResponseWriter, r *http.Request) {
		sseHead(w)
		for r.Context().Err() == nil {
			if _, err := io.WriteString(w, big); err != nil {
				return
			}
		}
	})
	dwC := make(chan *deadlineWriter, 1)
	rt := registry.Route{Host: heldTestHost}
	h.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dw := &deadlineWriter{ResponseWriter: w, rc: http.NewResponseController(w)}
		dwC <- dw
		h.e.serveHeld(dw, r, rt, h.proxy)
	})
	h.start(t)
	addr := strings.TrimPrefix(h.srv.URL, "http://")
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.(*net.TCPConn).SetReadBuffer(4096)
	fmt.Fprintf(conn, "GET /live?carlos_hold=1 HTTP/1.1\r\nHost: %s\r\nAccept: text/event-stream\r\n\r\n", heldTestHost)
	// Never read: the edge's writes block on a full socket. The bound below
	// only ends a hung test; what is asserted is measured at the writer.
	var r heldCloseReason
	select {
	case r = <-h.ends:
	case <-time.After(30 * time.Second):
		t.Fatal("stream task did not end")
	}
	if r != heldCloseWriteFailed {
		t.Fatalf("close reason %v", r)
	}
	dw := <-dwC
	dw.mu.Lock()
	arm, armedAt, done := dw.failArm, dw.failAtArm, dw.failDone
	dw.mu.Unlock()
	if done.IsZero() {
		t.Fatal("the stream ended write_deadline with no failed write")
	}
	if arm.IsZero() {
		t.Fatal("the failed write ran with no deadline armed")
	}
	// Armed just before the writer saw it, so a little under WriteDeadline
	// from the writer's clock, never more.
	if got := arm.Sub(armedAt); got > cfg.WriteDeadline || got < cfg.WriteDeadline-writeSlack {
		t.Fatalf("armed a %v deadline, want WriteDeadline %v", got, cfg.WriteDeadline)
	}
	if late := done.Sub(arm); late > writeSlack {
		t.Fatalf("the blocked write returned %v after its deadline", late)
	}
	waitFor(t, time.Second, "held set empty", func() bool { return len(h.e.held.hosts()) == 0 })
}

func TestHeldConfigOnNew(t *testing.T) {
	e := &Edge{}
	e.SetHeldConfig(heldTestConfig())
	if e.held == nil || e.held.cfg != heldTestConfig() {
		t.Fatal("SetHeldConfig did not replace the held set")
	}
	if DefaultHeldConfig.MaxHold != time.Hour || DefaultHeldConfig.Tick != 25*time.Second || DefaultHeldConfig.PerHost != 1000 ||
		DefaultHeldConfig.PerBox != heldPerBox(heldBoxLimits()) || DefaultHeldConfig.PerChannel != 64 || DefaultHeldConfig.ShortLegsToClose != 5 {
		t.Fatalf("DefaultHeldConfig %+v", DefaultHeldConfig)
	}
}

// PerBox is sized from the box (§3.6): an eighth of its memory at 256 KiB a
// stream, never under PerHost, and never more than its open files allow
// after the reserve, two a stream. Zero means unknown.
func TestHeldPerBox(t *testing.T) {
	const gib = 1 << 30
	for _, c := range []struct {
		mem, nofile uint64
		want        int
	}{
		{0, 0, 1000},                // nothing known: one full host
		{1 * gib, 524288, 1000},     // the floor
		{1900 << 20, 524288, 1000},  // a 2 GiB box's MemTotal: the floor
		{2 * gib, 524288, 1024},     // memory decides
		{3 * gib, 524288, 1536},     // memory decides
		{16 * gib, 524288, 8192},    // memory decides
		{64 * gib, 0, 32768},        // no file limit known
		{16 * gib, 10192, 1000},     // files decide: (10192-8192)/2
		{16 * gib, 9192, 500},       // files decide, below the floor
		{16 * gib, 8192, 0},         // nothing past the reserve
		{0, 1024, 0},                // nothing past the reserve
		{1 << 62, 1 << 62, 1 << 30}, // clamped to an int on every platform
	} {
		if got := heldPerBox(c.mem, c.nofile); got != c.want {
			t.Errorf("heldPerBox(%d, %d) = %d, want %d", c.mem, c.nofile, got, c.want)
		}
	}
}

// The production per-host cap (§3.6): heldPerHost streams for one host, then
// the over-cap answer; another host still has room until PerBox.
func TestHeldSetDefaultCaps(t *testing.T) {
	cfg := DefaultHeldConfig
	cfg.PerBox = heldPerHost + 1 // this machine's PerBox is not the subject
	s := newHeldSet(cfg)
	for i := range heldPerHost {
		if s.register("a.example.com", false) == nil {
			t.Fatalf("stream %d refused under the per-host cap", i+1)
		}
	}
	if s.register("a.example.com", false) != nil {
		t.Fatalf("stream %d admitted over the per-host cap", heldPerHost+1)
	}
	if s.register("b.example.com", false) == nil {
		t.Fatal("another host refused under the box cap")
	}
	if s.register("c.example.com", false) != nil {
		t.Fatal("admitted over the box cap")
	}
	if st, _ := s.stats(); st.Held != heldPerHost+1 || st.Hosts["a.example.com"] != heldPerHost || st.OverCap != 2 {
		t.Fatalf("stats %+v", st)
	}
}

// Streams a tunnel or link channel delivered stop at PerChannel, all hosts
// together, whatever room PerHost and PerBox leave; streams the box's own
// listener took are not counted against it; a finished channel stream gives
// its place back.
func TestHeldSetPerChannel(t *testing.T) {
	cfg := heldTestConfig()
	cfg.PerChannel = 2
	s := newHeldSet(cfg)
	first := s.register("a.example.com", true)
	if first == nil || s.register("b.example.com", true) == nil {
		t.Fatal("channel stream refused under PerChannel")
	}
	if s.register("c.example.com", true) != nil {
		t.Fatal("channel stream admitted over PerChannel")
	}
	if s.register("c.example.com", false) == nil {
		t.Fatal("a direct stream was refused by the channel cap")
	}
	s.finish(first, heldCloseClientGone)
	if s.register("c.example.com", true) == nil {
		t.Fatal("a finished channel stream did not give its place back")
	}
	if s.register("d.example.com", true) != nil {
		t.Fatal("channel stream admitted over PerChannel after the swap")
	}
	if st, _ := s.stats(); st.Held != 3 || st.OverCap != 2 {
		t.Fatalf("stats %+v, want 3 held and 2 over a cap", st)
	}
}

func TestStripHoldMarker(t *testing.T) {
	for _, c := range []struct {
		in, out string
		marked  bool
	}{
		{"a=1&carlos_hold=1&b=%2F", "a=1&b=%2F", true},
		{"carlos_hold=1", "", true},
		{"carlos_hold=2", "carlos_hold=2", false},
		{"x=1", "x=1", false},
		{"", "", false},
		{"b=%2f&a=x+y&&carlos_hold=1&c", "b=%2f&a=x+y&&c", true},
		{"carlos_hold=1&z=%E2%9C%93", "z=%E2%9C%93", true},
		{"carlos_hold", "carlos_hold", false},
		// The marker is the decoded parameter: an encoded key or value that
		// decodes to carlos_hold=1 is marked and stripped.
		{"carlos%5Fhold=1&a=1", "a=1", true},
		{"a=1&carlos_hold=%31", "a=1", true},
		{"carlos_hold=%32", "carlos_hold=%32", false},
	} {
		out, marked := stripHoldMarker(c.in)
		if out != c.out || marked != c.marked {
			t.Errorf("stripHoldMarker(%q) = %q, %v; want %q, %v", c.in, out, marked, c.out, c.marked)
		}
	}
}

// Fix round 1, P2-1: a pass-through body arrives byte for byte; no heartbeat
// is written into it however long it pauses.
func TestHeldPassThroughDelayedBodyNoPings(t *testing.T) {
	for _, fixed := range []bool{false, true} {
		t.Run(fmt.Sprintf("content-length=%v", fixed), func(t *testing.T) {
			h := newHeldHarness(t, heldTestConfig(), func(_ int, w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/plain")
				if fixed {
					w.Header().Set("Content-Length", "10")
				}
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, "sign ")
				w.(http.Flusher).Flush()
				time.Sleep(4 * heldTestConfig().Tick)
				_, _ = io.WriteString(w, "in ok")
			})
			h.start(t)
			resp := h.get(t, "/live?carlos_hold=1", nil)
			body, err := io.ReadAll(resp.Body)
			if resp.StatusCode != http.StatusUnauthorized || string(body) != "sign in ok" || err != nil {
				t.Fatalf("status %d body %q err %v", resp.StatusCode, body, err)
			}
			if fixed && resp.ContentLength != 10 {
				t.Fatalf("Content-Length %d", resp.ContentLength)
			}
		})
	}
}

// Fix round 1, P2-2: a leg lasting ShortLeg or more resets the short-leg
// count however it ends, across a sleep or a swap.
func TestHeldLongLegResetsShortCount(t *testing.T) {
	for _, via := range []string{"sleep", "swap"} {
		t.Run(via, func(t *testing.T) {
			cfg := heldTestConfig()
			// Legs 0-3 short, leg 4 long and ended by the activator, legs 5-6
			// short, leg 7 stays open. Without the reset, leg 6 (sleep: leg 5
			// is the exempt leg after the hold) or leg 5 (swap) would be the
			// fifth short leg in a row and close the stream.
			h := newHeldHarness(t, cfg, func(n int, w http.ResponseWriter, r *http.Request) {
				sseHead(w)
				sseSend(w, fmt.Sprintf("id: %d\ndata: x\n\n", n))
				if n == 4 || n >= 7 {
					<-r.Context().Done()
				}
			})
			h.start(t)
			resp := h.get(t, "/live?carlos_hold=1", nil)
			go func() { _, _ = io.Copy(io.Discard, resp.Body) }()
			waitFor(t, 3*time.Second, "leg 4", func() bool { return len(h.proxy.legs()) == 5 })
			time.Sleep(cfg.ShortLeg + 50*time.Millisecond)
			if via == "sleep" {
				h.act.asleep.Store(true)
				h.act.lastLeg().cancel()
				time.Sleep(20 * time.Millisecond)
				h.act.asleep.Store(false)
				h.e.held.wake(heldTestHost)
			} else {
				h.act.lastLeg().cancel()
			}
			waitFor(t, 3*time.Second, "leg 7", func() bool { return len(h.proxy.legs()) == 8 })
			select {
			case r := <-h.ends:
				t.Fatalf("stream closed: %v", r)
			case <-time.After(50 * time.Millisecond):
			}
		})
	}
}

// Fix round 1, P2-4: no Location reaches the browser from a first leg.
func TestHeldFirstLegStripsLocation(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusUnauthorized} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			h := newHeldHarness(t, heldTestConfig(), func(_ int, w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Location", "/login")
				if status == http.StatusOK {
					sseHead(w)
					<-r.Context().Done()
					return
				}
				w.WriteHeader(status)
			})
			h.start(t)
			resp := h.get(t, "/live?carlos_hold=1", nil)
			if resp.StatusCode != status || resp.Header.Get("Location") != "" {
				t.Fatalf("status %d headers %v", resp.StatusCode, resp.Header)
			}
		})
	}
}

func TestHeldStreamStatsCounts(t *testing.T) {
	cfg := heldTestConfig()
	cfg.PerHost = 1
	h := newHeldHarness(t, cfg, func(_ int, w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
	})
	if _, ok := h.e.held.stats(); ok {
		t.Fatal("stats before any stream")
	}
	if got := h.e.HeldStreamsForStatus(); got != nil {
		t.Fatalf("never held: %+v", got)
	}
	h.start(t)
	h.get(t, "/live?carlos_hold=1", nil) // redirect: 204, closes by redirect
	<-h.ends
	h.act.asleep.Store(true)
	req, _ := http.NewRequest(http.MethodGet, h.srv.URL+"/live?carlos_hold=1", nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first, err := h.srv.Client().Do(req.WithContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	defer first.Body.Close()
	waitFor(t, time.Second, "first held", func() bool { return len(h.e.held.hosts()) == 1 })
	body, _ := io.ReadAll(h.get(t, "/live?carlos_hold=1", nil).Body) // over cap
	if string(body) != "retry: 30000\n\n" {
		t.Fatalf("over cap body %q", body)
	}
	got := h.e.HeldStreamStats()
	if got.Held != 1 || got.Hosts[heldTestHost] != 1 || got.OverCap != 1 || got.Closes["redirect"] != 1 || got.Resumes != 0 {
		t.Fatalf("stats = %+v", got)
	}
	got.Hosts[heldTestHost] = 9 // a copy
	if h.e.HeldStreamStats().Hosts[heldTestHost] != 1 {
		t.Fatal("HeldStreamStats shares its map")
	}
	cancel()
	waitFor(t, time.Second, "host absent", func() bool { return len(h.e.HeldStreamStats().Hosts) == 0 })
	if got := h.e.HeldStreamStats(); got.Held != 0 || got.OverCap != 1 {
		t.Fatalf("after close: %+v", got)
	}
}

func TestHeldStreamStatsResume(t *testing.T) {
	h := newHeldHarness(t, heldTestConfig(), func(_ int, w http.ResponseWriter, r *http.Request) {
		sseHead(w)
		<-r.Context().Done()
	})
	h.act.asleep.Store(true)
	h.start(t)
	h.get(t, "/live?carlos_hold=1", nil)
	waitFor(t, time.Second, "held", func() bool { return len(h.e.held.hosts()) == 1 })
	h.act.asleep.Store(false)
	h.e.HeldWake(heldTestHost)
	waitFor(t, time.Second, "resumed", func() bool { return h.e.HeldStreamStats().Resumes == 1 })
}

// Whole-branch fix P2-1: a reload that closes a stream after serveHeld's
// map check and before the first response still gives the browser the empty
// event stream, never an empty plain 200 that would stop EventSource for
// good. The seam closes the stream at exactly that point; the first leg
// never answers.
func TestHeldReloadBeforeFirstResponse(t *testing.T) {
	h := newHeldHarness(t, heldTestConfig(), func(_ int, w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	})
	h.e.held.afterMapCheck = func() { h.e.held.closeHost(heldTestHost) }
	h.start(t)
	resp := h.get(t, "/live?carlos_hold=1", nil)
	body, err := readFor(resp.Body, 10*time.Second)
	if err != io.EOF {
		t.Fatalf("stream did not end: %v (body %q)", err, body)
	}
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" ||
		resp.Header.Get("Cache-Control") != "no-store" || body != "" {
		t.Fatalf("status %d headers %v body %q: want the empty event stream", resp.StatusCode, resp.Header, body)
	}
	if r := <-h.ends; r != heldCloseUnmanaged {
		t.Fatalf("close reason %v", r)
	}
}

// Whole-branch fix P2-2: each leg owns its request's outcome. A leg retired
// at its header timeout keeps running its proxy after the replacement
// starts; both note a cause and a generation on their own request, with no
// ordering between them (the race detector reports a shared outcome). Each
// leg's outcome is its own, and neither is the browser's.
func TestHeldLegsOwnOutcome(t *testing.T) {
	cfg := heldTestConfig()
	cfg.LegHeader = 50 * time.Millisecond
	replacement := make(chan struct{})
	oldDone := make(chan struct{})
	outs := make([]*outcome, 2)
	h := newHeldHarness(t, cfg, func(n int, w http.ResponseWriter, r *http.Request) {
		switch n {
		case 0:
			outs[0] = outcomeFrom(r)
			// No head: the header timeout retires this leg. Its cancellation
			// is handled only once the replacement has started.
			<-r.Context().Done()
			<-replacement
			noteCause(r, "old")
			noteServedGen(r, heldTestHost, 1)
			close(oldDone)
		case 1:
			outs[1] = outcomeFrom(r)
			close(replacement)
			noteCause(r, "new")
			noteServedGen(r, heldTestHost, 2)
			sseHead(w)
			<-r.Context().Done()
		default:
			<-r.Context().Done()
		}
	})
	browserOut := make(chan *outcome, 1)
	rt := registry.Route{Host: heldTestHost}
	h.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r, o := withOutcome(r)
		browserOut <- o
		h.e.serveHeld(w, r, rt, h.proxy)
	})
	h.start(t)
	resp := h.get(t, "/live?carlos_hold=1", nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("status %d headers %v", resp.StatusCode, resp.Header)
	}
	select {
	case <-oldDone:
	case <-time.After(10 * time.Second):
		t.Fatal("the retired leg's proxy never finished")
	}
	o := <-browserOut
	if outs[0] == nil || outs[1] == nil || outs[0] == outs[1] || outs[0] == o || outs[1] == o {
		t.Fatalf("leg outcomes %p, %p, browser %p: want two of their own", outs[0], outs[1], o)
	}
}

// Whole-branch fix P2-2: a first leg's answer that becomes the browser's
// carries the leg's attribution back to the browser's request, so the
// observer files it as it would an ordinary request.
func TestHeldFirstLegAttribution(t *testing.T) {
	h := newHeldHarness(t, heldTestConfig(), func(_ int, w http.ResponseWriter, r *http.Request) {
		noteCause(r, "upstream_refused")
		w.WriteHeader(http.StatusBadGateway)
	})
	got := make(chan outcome, 1)
	rt := registry.Route{Host: heldTestHost}
	h.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r, o := withOutcome(r)
		h.e.serveHeld(w, r, rt, h.proxy)
		got <- *o
	})
	h.start(t)
	resp := h.get(t, "/live?carlos_hold=1", nil)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if o := <-got; o.cause != "upstream_refused" || o.answered {
		t.Fatalf("browser outcome cause %q answered %v", o.cause, o.answered)
	}
}
