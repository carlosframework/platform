package edge

// Hub HA spec §3.4 (S2): after a hub's edge starts serving, a fleet request
// that today's arm would answer "no connected box" or "no healthy copy" is
// held, before any of its body is read, until the fleet's channel
// registers or a copy rises, or the bound. At the bound it gets today's
// 503 with Retry-After: 2.

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

// warmResult is one request's answer, read on the goroutine that sent it.
type warmResult struct {
	code       int
	body       string
	site       string
	retryAfter string
	err        error
}

// warmGet sends a GET for host to edgeURL on its own goroutine; its answer
// arrives on the returned channel.
func warmGet(edgeURL, host string) <-chan warmResult {
	out := make(chan warmResult, 1)
	go func() {
		req, err := http.NewRequest(http.MethodGet, edgeURL+"/", nil)
		if err != nil {
			out <- warmResult{err: err}
			return
		}
		req.Host = host
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			out <- warmResult{err: err}
			return
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		out <- warmResult{code: resp.StatusCode, body: string(b), site: resp.Header.Get(answerHeader), retryAfter: resp.Header.Get("Retry-After"), err: err}
	}()
	return out
}

func warmAwait[T any](t *testing.T, what string, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
	var zero T
	return zero
}

// warmTimer replaces a fleetWarm's hold timer: every hold asks it for its
// bound, and the bound passes only when the test closes fire.
type warmTimer struct {
	asked chan time.Duration
	fire  chan time.Time
}

func newWarmTimer() *warmTimer {
	return &warmTimer{asked: make(chan time.Duration, 2048), fire: make(chan time.Time)}
}

func (w *warmTimer) after(d time.Duration) <-chan time.Time {
	w.asked <- d
	return w.fire
}

// warmOn configures the edge's warm-up before its first Reload: serving
// started now, the hold timer is timer's, and every admitted hold names
// its host on held. edge receives the Edge.
func warmOn(edge **Edge, timer *warmTimer, held chan<- string) RunOption {
	return func(e *Edge) {
		*edge = e
		if timer != nil {
			e.warm.after = timer.after
		}
		if held != nil {
			e.warm.admitted = func(host string) { held <- host }
		}
		e.warm.startServing(time.Now())
	}
}

func TestWarmHoldServesOnRegistration(t *testing.T) {
	asHub(t)
	var edge *Edge
	held := make(chan string, 1)
	edgeURL, hub := fleetTestEdgeWith(t, []string{"pi-1"}, forwardRow("shop.example.com", "acme", "amadan"), warmOn(&edge, nil, held))
	start := time.Now()
	res := warmGet(edgeURL, "shop.example.com")
	if host := warmAwait(t, "the hold", held); host != "shop.example.com" {
		t.Fatalf("held %q, want shop.example.com", host)
	}
	stop := startFakeRemoteHost(t, edgeURL, "acme/pi-1", "tok-pi-1", namedHandler("pi-1"))
	defer stop()
	r := warmAwait(t, "the answer", res)
	if r.err != nil || r.code != http.StatusOK || r.body != "pi-1" {
		t.Fatalf("got %d %q (%v), want 200 %q once the channel registers", r.code, r.body, r.err, "pi-1")
	}
	if took := time.Since(start); took > 1500*time.Millisecond {
		t.Fatalf("served after %v, want under 1.5 s", took)
	}
	if hub.State("acme/pi-1") != "connected" {
		t.Fatal("channel not connected")
	}
}

func TestWarmHoldBound(t *testing.T) {
	asHub(t)
	var edge *Edge
	timer := newWarmTimer()
	held := make(chan string, 1)
	edgeURL, _ := fleetTestEdgeWith(t, []string{"pi-1"}, forwardRow("shop.example.com", "acme", "amadan"), warmOn(&edge, timer, held))
	res := warmGet(edgeURL, "shop.example.com")
	warmAwait(t, "the hold", held)
	if d := warmAwait(t, "the bound", timer.asked); d != 10*time.Second {
		t.Fatalf("hold bound %v, want 10 s", d)
	}
	select {
	case r := <-res:
		t.Fatalf("answered %d before the bound", r.code)
	default:
	}
	close(timer.fire)
	r := warmAwait(t, "the answer", res)
	if r.err != nil || r.code != http.StatusServiceUnavailable || r.site != "fleet-unreachable" || r.retryAfter != "2" {
		t.Fatalf("got %d site %q Retry-After %q (%v), want 503 fleet-unreachable, Retry-After 2", r.code, r.site, r.retryAfter, r.err)
	}
}

func TestWarmHoldOnlyInWindow(t *testing.T) {
	asHub(t)
	now := time.Unix(1_000_000, 0)
	timer := newWarmTimer()
	opt := func(e *Edge) {
		e.warm.clock = func() time.Time { return now }
		e.warm.after = timer.after
		e.warm.admitted = func(host string) { t.Errorf("held %s outside the window", host) }
		e.warm.startServing(now.Add(-61 * time.Second))
	}
	edgeURL, _ := fleetTestEdgeWith(t, []string{"pi-1"}, forwardRow("shop.example.com", "acme", "amadan"), opt)
	r := warmAwait(t, "the answer", warmGet(edgeURL, "shop.example.com"))
	if r.err != nil || r.code != http.StatusServiceUnavailable || r.site != "fleet-unreachable" || r.retryAfter != "2" {
		t.Fatalf("got %d site %q Retry-After %q (%v), want today's 503 at once", r.code, r.site, r.retryAfter, r.err)
	}
	// The window's edges: a hold from the start, none at 60 s, none
	// before serving began.
	w := newFleetWarm(func() time.Time { return now })
	if w.active(now) {
		t.Fatal("active before serving started")
	}
	w.startServing(now)
	w.startServing(now.Add(time.Hour)) // the first serve counts
	if !w.active(now) || !w.active(now.Add(fleetWarmWindow-time.Nanosecond)) || w.active(now.Add(fleetWarmWindow)) {
		t.Fatal("window is not [start, start+60 s)")
	}
	var nilWarm *fleetWarm
	if nilWarm.active(now) || nilWarm.hold(context.Background(), "h", func() bool { return true }) {
		t.Fatal("a nil fleetWarm holds")
	}
	nilWarm.fire()
}

func TestWarmHoldCaps(t *testing.T) {
	t.Run("per host, through the edge", func(t *testing.T) {
		asHub(t)
		var edge *Edge
		timer := newWarmTimer()
		held := make(chan string, fleetWarmPerHost+1)
		edgeURL, _ := fleetTestEdgeWith(t, []string{"pi-1"}, forwardRow("shop.example.com", "acme", "amadan"), warmOn(&edge, timer, held))
		results := make([]<-chan warmResult, fleetWarmPerHost)
		for i := range results {
			results[i] = warmGet(edgeURL, "shop.example.com")
		}
		for range fleetWarmPerHost {
			warmAwait(t, "a hold", held)
		}
		r := warmAwait(t, "the answer over the cap", warmGet(edgeURL, "shop.example.com"))
		if r.err != nil || r.code != http.StatusServiceUnavailable || r.site != "fleet-unreachable" {
			t.Fatalf("over the cap: got %d site %q (%v), want 503 fleet-unreachable at once", r.code, r.site, r.err)
		}
		close(timer.fire)
		for _, res := range results {
			if r := warmAwait(t, "a held answer", res); r.code != http.StatusServiceUnavailable {
				t.Fatalf("held: got %d, want 503 at the bound", r.code)
			}
		}
	})
	t.Run("per hub", func(t *testing.T) {
		w := newFleetWarm(time.Now)
		timer := newWarmTimer()
		w.after = timer.after
		admitted := make(chan string, fleetWarmPerHub+1)
		w.admitted = func(host string) { admitted <- host }
		w.startServing(time.Now())
		never := func() bool { return false }
		var wg sync.WaitGroup
		var released atomic.Int32
		for i := range fleetWarmPerHub {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if w.hold(context.Background(), fmt.Sprintf("h%02d.example.com", i/fleetWarmPerHost), never) {
					t.Error("held request reported ready")
				}
				released.Add(1)
			}()
		}
		for range fleetWarmPerHub {
			warmAwait(t, "a hold", admitted)
		}
		if w.hold(context.Background(), "fresh.example.com", never) {
			t.Fatal("1025th hold reported ready")
		}
		select {
		case h := <-admitted:
			t.Fatalf("1025th request (%s) was held", h)
		default:
		}
		close(timer.fire)
		wg.Wait()
		if released.Load() != fleetWarmPerHub {
			t.Fatalf("released %d, want %d", released.Load(), fleetWarmPerHub)
		}
		// Released holds free their places. The next hold gets a fresh
		// timer that never fires, so only its cancellation can end it.
		fresh := newWarmTimer()
		w.after = fresh.after
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan bool, 1)
		go func() { done <- w.hold(ctx, "h00.example.com", never) }()
		warmAwait(t, "a hold after release", admitted)
		warmAwait(t, "the fresh hold's bound", fresh.asked)
		select {
		case <-done:
			t.Fatal("the hold ended before its cancellation")
		default:
		}
		cancel()
		if warmAwait(t, "the cancelled hold", done) {
			t.Fatal("cancelled hold reported ready")
		}
	})
}

// warmCountingBody counts its Read calls: a call is the hub starting to
// read the request's body.
type warmCountingBody struct {
	r     io.Reader
	reads atomic.Int64
}

func (b *warmCountingBody) Read(p []byte) (int, error) {
	b.reads.Add(1)
	return b.r.Read(p)
}
func (b *warmCountingBody) Close() error { return nil }

// replicaRise makes box's copy live, as a passing probe's rise does.
func replicaRise(p *replicaProber, host, box string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	j := p.jobs[replicaSlot{host, box}]
	j.count.up = true
	j.sample.Healthy = true
	j.sample.ObservedAt = p.clock.Now()
}

// replicaWarmFront is a replica set's proxy behind its body admission,
// wired as Reload wires it (newReplicaBodyProxy), with warm as the edge's
// warm-up.
func replicaWarmFront(hub *TunnelHub, p *replicaProber, rt registry.Route, warm *fleetWarm) http.Handler {
	proxy := replicaProxy(rt.Host, "pi", p, hub)
	proxy.Transport.(*replicaTransport).warm = warm
	return newReplicaBodyProxy(&Edge{}, proxy, proxy)
}

// warmSignalBody closes first on its first Read: the body admission has
// started buffering the body.
type warmSignalBody struct {
	r     io.Reader
	once  sync.Once
	first chan struct{}
}

func (b *warmSignalBody) Read(p []byte) (int, error) {
	b.once.Do(func() { close(b.first) })
	return b.r.Read(p)
}
func (b *warmSignalBody) Close() error { return nil }

// One warm-up hold per request (S2), before the body: a copy rises during
// the body admission's hold and is gone again while the body is buffered.
// The transport selects again, finds none and refuses at once; it does
// not hold the request a second time. The hold timer never fires, so a
// second hold would never answer.
func TestReplicaWarmOneHold(t *testing.T) {
	const size = 1000
	hub, p, rt := replicaProxyFixture(t, func(http.ResponseWriter, *http.Request) {
		t.Error("the copy left before dispatch; nothing may be sent")
	})
	p.Eject(rt.Host, "box-00")
	warm := newFleetWarm(time.Now)
	timer := newWarmTimer()
	warm.after = timer.after
	held := make(chan string, 2)
	warm.admitted = func(host string) { held <- host }
	warm.startServing(time.Now())
	front := replicaWarmFront(hub, p, rt, warm)
	pr, pw := io.Pipe()
	reading := make(chan struct{})
	req := replicaDispatchRequest(t, http.MethodPost, nil)
	req.Body, req.ContentLength = &warmSignalBody{r: pr, first: reading}, size
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		front.ServeHTTP(rec, req)
	}()
	warmAwait(t, "the first hold", held)
	replicaRise(p, rt.Host, "box-00")
	warm.fire()
	warmAwait(t, "the body admission buffering", reading)
	p.Eject(rt.Host, "box-00")
	go func() {
		pw.Write([]byte(strings.Repeat("x", size)))
		pw.Close()
	}()
	warmAwait(t, "the answer", done)
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get(answerHeader) != "replica-unavailable" || rec.Header().Get("Retry-After") != "2" {
		t.Fatalf("got %d site %q Retry-After %q, want 503 replica-unavailable, Retry-After 2", rec.Code, rec.Header().Get(answerHeader), rec.Header().Get("Retry-After"))
	}
	select {
	case h := <-held:
		t.Fatalf("held a second time (%s)", h)
	default:
	}
	if n := len(timer.asked); n != 1 {
		t.Fatalf("%d hold bounds asked for, want 1 (one hold)", n)
	}
}

func TestReplicaWarmHoldBeforeBody(t *testing.T) {
	const size = 1000
	hub, p, rt := replicaProxyFixture(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		io.WriteString(w, strconv.Itoa(len(b)))
	})
	p.Eject(rt.Host, "box-00")
	warm := newFleetWarm(time.Now)
	held := make(chan string, 1)
	warm.admitted = func(host string) { held <- host }
	warm.startServing(time.Now())
	front := replicaWarmFront(hub, p, rt, warm)
	pr, pw := io.Pipe()
	body := &warmCountingBody{r: pr}
	req := replicaDispatchRequest(t, http.MethodPost, nil)
	req.Body, req.ContentLength = body, size
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		front.ServeHTTP(rec, req)
	}()
	warmAwait(t, "the hold", held)
	if n := body.reads.Load(); n != 0 {
		t.Fatalf("%d body reads before the copy rose, want 0", n)
	}
	replicaRise(p, rt.Host, "box-00")
	warm.fire()
	go func() {
		pw.Write([]byte(strings.Repeat("x", size)))
		pw.Close()
	}()
	warmAwait(t, "the answer", done)
	if rec.Code != http.StatusOK || rec.Body.String() != strconv.Itoa(size) {
		t.Fatalf("got %d %q, want 200 %q (the whole body, once the copy rose)", rec.Code, rec.Body.String(), strconv.Itoa(size))
	}
}

func TestReplicaWarmRiseOneProbe(t *testing.T) {
	start := time.Unix(2_000_000, 0)
	for _, c := range []struct {
		name       string
		warm       bool
		registered time.Time
		want       int // passing probes to rise
	}{
		{"warm, registered after the start", true, start.Add(time.Second), 1},
		{"warm, registered before the start", true, start.Add(-time.Second), 2},
		{"no warm", false, start.Add(time.Second), 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			clock := newReplicaTestClock()
			hub, rt := replicaHubFixture(t, 1)
			tc := replicaConnect(hub, "pi/box-00")
			tc.registeredAt = c.registered
			p := newReplicaProber(hub, func(context.Context, string, string) (replicas.Copy, error) {
				return replicaTestCopy(rt, "box-00"), nil
			}, clock)
			t.Cleanup(p.Stop)
			var holding chan bool
			if c.warm {
				w := newFleetWarm(func() time.Time { return start.Add(2 * time.Second) })
				w.startServing(start)
				timer := newWarmTimer()
				w.after = timer.after
				admitted := make(chan string, 1)
				w.admitted = func(host string) { admitted <- host }
				p.warm = w
				// A request held for the set wakes on the rise itself.
				holding = make(chan bool, 1)
				go func() {
					holding <- w.hold(context.Background(), rt.Host, func() bool { return len(p.Live(rt.Host)) > 0 })
				}()
				warmAwait(t, "the hold", admitted)
				t.Cleanup(func() {
					select {
					case <-timer.fire:
					default:
						close(timer.fire)
					}
					<-holding
				})
			}
			p.Sync([]registry.Route{rt})
			replicaSettled(t, clock, 1)
			if got := len(p.Live(rt.Host)); got != 1 && c.want == 1 || got != 0 && c.want == 2 {
				t.Fatalf("%d copies live after one passing probe, want rise at %d", got, c.want)
			}
			if c.want == 1 {
				if !warmAwait(t, "the held request", holding) {
					t.Fatal("held request not woken by the rise")
				}
				holding <- true // for the cleanup
				return
			}
			clock.advance(time.Second)
			replicaSettled(t, clock, 2)
			if got := len(p.Live(rt.Host)); got != 1 {
				t.Fatalf("%d copies live after two passing probes, want 1", got)
			}
		})
	}
}

// warmCountStore counts every call: a hold must make none.
type warmCountStore struct {
	release.Store
	calls atomic.Int64
}

func (s *warmCountStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.calls.Add(1)
	return s.Store.Get(ctx, key)
}
func (s *warmCountStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	s.calls.Add(1)
	return s.Store.Put(ctx, key, body, ifMatch)
}
func (s *warmCountStore) List(ctx context.Context, prefix string) ([]string, error) {
	s.calls.Add(1)
	return s.Store.List(ctx, prefix)
}
func (s *warmCountStore) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	s.calls.Add(1)
	return s.Store.ListDirs(ctx, prefix)
}
func (s *warmCountStore) Delete(ctx context.Context, key string) error {
	s.calls.Add(1)
	return s.Store.Delete(ctx, key)
}

func TestWarmHoldReadsNoStore(t *testing.T) {
	asHub(t)
	store := &warmCountStore{Store: release.NewDirStore(t.TempDir())}
	var edge *Edge
	timer := newWarmTimer()
	var atHold atomic.Int64
	held := make(chan string, 1)
	opt := func(e *Edge) {
		e.EnableStatic(store, nil, "")
		warmOn(&edge, timer, nil)(e)
		e.warm.admitted = func(host string) {
			atHold.Store(store.calls.Load())
			held <- host
		}
	}
	edgeURL, _ := fleetTestEdgeWith(t, []string{"pi-1"}, forwardRow("shop.example.com", "acme", "amadan"), opt)
	before := store.calls.Load()
	res := warmGet(edgeURL, "shop.example.com")
	warmAwait(t, "the hold", held)
	close(timer.fire)
	if r := warmAwait(t, "the answer", res); r.code != http.StatusServiceUnavailable {
		t.Fatalf("got %d, want 503 at the bound", r.code)
	}
	if after := store.calls.Load(); after != before || atHold.Load() != before {
		t.Fatalf("store calls: %d before the request, %d at the hold, %d after it; want none", before, atHold.Load(), after)
	}
}

// warmRawNoBody sends a POST's headers with Content-Length: 1000 and no
// body on conn (extra: more header lines, each ending "\r\n"), waits for
// the hold, passes the bound, and checks the client reads today's 503 and
// the server closes the connection within the linger, with handlerDone
// closed by then.
func warmRawNoBody(t *testing.T, conn net.Conn, extra string, held <-chan string, timer *warmTimer, handlerDone <-chan struct{}, site string) {
	t.Helper()
	defer conn.Close()
	if _, err := io.WriteString(conn, "POST / HTTP/1.1\r\nHost: shop.example.com\r\nContent-Length: 1000\r\n"+extra+"\r\n"); err != nil {
		t.Fatal(err)
	}
	warmAwait(t, "the hold", held)
	bound := time.Now()
	close(timer.fire)
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatalf("read answer: %v", err)
	}
	// Fable M2: Connection: close is on the answer before its header is
	// written, so net/http does not first try to discard the unread body
	// (which would hold the 503 back until the read deadline passes).
	if took := time.Since(bound); took >= exitLingerBound/2 {
		t.Fatalf("the 503 arrived %v after the bound, want at once (well under %v)", took, exitLingerBound)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "2" || resp.Header.Get(answerHeader) != site {
		t.Fatalf("got %d Retry-After %q site %q, want 503 Retry-After 2 %s", resp.StatusCode, resp.Header.Get("Retry-After"), resp.Header.Get(answerHeader), site)
	}
	if !resp.Close {
		t.Fatalf("the 503 did not say Connection: close (header %v)", resp.Header)
	}
	if _, err := br.ReadByte(); err == nil {
		t.Fatal("more bytes after the answer, want the connection closed")
	} else if ne, ok := err.(net.Error); ok && ne.Timeout() {
		t.Fatal("connection still open 10 s after the answer")
	}
	limit := exitLingerBound + 500*time.Millisecond
	if took := time.Since(bound); took > limit {
		t.Fatalf("closed %v after the bound, want within %v", took, limit)
	}
	select {
	case <-handlerDone:
	default:
		t.Fatal("handler still running after the connection closed")
	}
}

func TestReplicaWarmExpiryNoBody(t *testing.T) {
	hub, p, rt := replicaProxyFixture(t, func(http.ResponseWriter, *http.Request) { t.Error("no copy is live; nothing may be dispatched") })
	p.Eject(rt.Host, "box-00")
	warm := newFleetWarm(time.Now)
	timer := newWarmTimer()
	warm.after = timer.after
	held := make(chan string, 1)
	warm.admitted = func(host string) { held <- host }
	warm.startServing(time.Now())
	front := replicaWarmFront(hub, p, rt, warm)
	handlerDone := make(chan struct{})
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(handlerDone)
		front.ServeHTTP(w, r)
	}))
	srv.StartTLS()
	defer srv.Close()
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	conn, err := tls.Dial("tcp", srv.Listener.Addr().String(), &tls.Config{RootCAs: pool, ServerName: "example.com"})
	if err != nil {
		t.Fatal(err)
	}
	warmRawNoBody(t, conn, "", held, timer, handlerDone, "replica-unavailable")
}

// The forward arm's bound answers a body-less POST the same way.
func TestWarmHoldExpiryNoBody(t *testing.T) {
	asHub(t)
	var edge *Edge
	timer := newWarmTimer()
	held := make(chan string, 1)
	edgeURL, _ := fleetTestEdgeWith(t, []string{"pi-1"}, forwardRow("shop.example.com", "acme", "amadan"), warmOn(&edge, timer, held))
	conn, err := net.Dial("tcp", strings.TrimPrefix(edgeURL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	// The edge's own handler: it has returned once its connection closes.
	warmRawNoBody(t, conn, "", held, timer, closedChan(), "fleet-unreachable")
}

func closedChan() <-chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}

// warmEdgeTLS is newFleetTestEdge served over TLS through a handler that
// reports each finished request on the returned channel: the real edge,
// with every writer ServeHTTP installs (gzip among them). No box ever
// connects. opts run after the tunnels are enabled, before the Reload.
func warmEdgeTLS(t *testing.T, boxes []string, rt registry.Route, opts ...RunOption) (string, *x509.CertPool, <-chan struct{}) {
	t.Helper()
	reg := openReg(t)
	if err := reg.UpsertFleet(registry.Fleet{Name: "acme", Account: "amadan", Bucket: "acme-data"}); err != nil {
		t.Fatal(err)
	}
	for _, label := range boxes {
		if err := reg.AddFleetBox(registry.FleetBox{Fleet: "acme", Label: label, TokenHash: sha256Hex("tok-" + label), Status: "active"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.PutForward(rt); err != nil {
		t.Fatal(err)
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.stopReplicaProbes)
	done := make(chan struct{}, 16)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { done <- struct{}{} }()
		e.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	e.EnableTunnels(NewTunnelHub("127.0.0.1", nil))
	for _, opt := range opts {
		opt(e)
	}
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	srv.StartTLS()
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	return srv.Listener.Addr().String(), pool, done
}

// A headers-only POST that accepts gzip, through the real edge (so through
// gzipWriter, the response cache's and the page cache's writers): the
// bound's 503 arrives, the handler returns and the connection closes
// within the linger, for a forward row and for a replica set.
func TestWarmHoldExpiryNoBodyGzip(t *testing.T) {
	set := registry.Route{Host: "shop.example.com", Kind: registry.KindForward, Region: registry.PlacementTarget("acme"),
		Account: "amadan", App: "shop", Stateless: true,
		FleetBoxes: `["box-00"]`, Copies: 1, ReplicaRevision: 1, ReplicaIncarnation: "life"}
	for _, c := range []struct {
		name string
		rt   registry.Route
		site string
	}{
		{"forward row", forwardRow("shop.example.com", "acme", "amadan"), "fleet-unreachable"},
		{"replica set", set, "replica-unavailable"},
	} {
		t.Run(c.name, func(t *testing.T) {
			asHub(t)
			var edge *Edge
			timer := newWarmTimer()
			held := make(chan string, 1)
			addr, pool, done := warmEdgeTLS(t, []string{"box-00"}, c.rt, warmOn(&edge, timer, held))
			conn, err := tls.Dial("tcp", addr, &tls.Config{RootCAs: pool, ServerName: "example.com"})
			if err != nil {
				t.Fatal(err)
			}
			warmRawNoBody(t, conn, "Accept-Encoding: gzip\r\n", held, timer, done, c.site)
		})
	}
}

// warmDeadlineWriter records the read deadline a ResponseController sets.
type warmDeadlineWriter struct {
	http.ResponseWriter
	readDeadline time.Time
}

func (d *warmDeadlineWriter) SetReadDeadline(t time.Time) error {
	d.readDeadline = t
	return nil
}

// The edge's own writers pass deadline access through to the connection
// (answerWithoutBody, finishEarlyAnswer): each unwraps to the writer below.
func TestEdgeWritersReachReadDeadline(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "https://shop.example.com/", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	for _, c := range []struct {
		name string
		wrap func(http.ResponseWriter) http.ResponseWriter
	}{
		{"gzipWriter", func(w http.ResponseWriter) http.ResponseWriter { return newGzipWriter(w, req) }},
		{"recordingResponseWriter", func(w http.ResponseWriter) http.ResponseWriter {
			return &recordingResponseWriter{ResponseWriter: w, request: req}
		}},
		{"scrub over recorder over gzip", func(w http.ResponseWriter) http.ResponseWriter {
			return assetInformationalScrub{&recordingResponseWriter{ResponseWriter: newGzipWriter(w, req), request: req}}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			base := &warmDeadlineWriter{ResponseWriter: httptest.NewRecorder()}
			at := time.Unix(3_000_000, 0)
			if err := http.NewResponseController(c.wrap(base)).SetReadDeadline(at); err != nil {
				t.Fatalf("SetReadDeadline: %v", err)
			}
			if !base.readDeadline.Equal(at) {
				t.Fatalf("deadline %v reached the connection, want %v", base.readDeadline, at)
			}
		})
	}
}
