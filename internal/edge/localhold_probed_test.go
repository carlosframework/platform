package edge

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/apperr"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// readmitBound is spec §3's R, computed here independently of prober.go:
// n upstreams probed every interval, rise passes to rejoin, probe timeout T.
func readmitBound(n int, interval time.Duration, rise int, probe time.Duration) time.Duration {
	g := max(interval, probe) + time.Duration(n-1)*probe
	return time.Duration(rise)*g + probe
}

func TestHoldMatchesFormula(t *testing.T) {
	local := "127.0.0.1:8080"
	others := []string{"10.0.0.1:80", "10.0.0.2:80", "10.0.0.3:80"}
	def := provision.Health{}.WithDefaults()
	off := defaultLocalHold()
	off.dial = 0
	for _, tc := range []struct {
		name   string
		addrs  []string
		health provision.Health
		hold   localHold
		want   time.Duration
		ok     bool
	}{
		{"one local", []string{local}, def, defaultLocalHold(), 19 * time.Second, true},
		{"local plus 1", []string{local, others[0]}, def, defaultLocalHold(), 23 * time.Second, true},
		{"local plus 2", []string{local, others[0], others[1]}, def, defaultLocalHold(), 27 * time.Second, true},
		{"local plus 3 capped", append([]string{local}, others...), def, defaultLocalHold(), 30 * time.Second, true},
		{"remote only", others, def, defaultLocalHold(), 0, false},
		{"raw Health{}", []string{local}, provision.Health{}, defaultLocalHold(), 19 * time.Second, true},
		{"negative interval", []string{local}, provision.Health{IntervalMS: -1}, defaultLocalHold(), 19 * time.Second, true},
		{"negative rise", []string{local}, provision.Health{RiseAfter: -1}, defaultLocalHold(), 19 * time.Second, true},
		{"dial 0", []string{local}, def, off, 0, false},
		{"cap 0", []string{local}, def, localHold{dial: localDialHold, probe: probeTimeout}, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newProberSet(tc.hold)
			hp := newHostProber(probeSpec{Host: "shop.example.com", Addrs: tc.addrs, Health: tc.health}, p.client, tc.hold)
			p.mu.Lock()
			p.hosts["shop.example.com"] = hp // not started: Hold reads only what newHostProber fixed
			p.mu.Unlock()
			got, ok := p.Hold("shop.example.com")
			if got != tc.want || ok != tc.ok {
				t.Fatalf("Hold = (%v, %v), want (%v, %v)", got, ok, tc.want, tc.ok)
			}
		})
	}
	if d, ok := newProberSet(defaultLocalHold()).Hold("unknown.example.com"); d != 0 || ok {
		t.Fatalf("Hold(unknown) = (%v, %v), want (0, false)", d, ok)
	}
}

// probedHold is the shortened hold the D10b behaviour tests run on unless
// they say otherwise: one upstream gets min(800ms + 250ms, 5s) = 1050ms. The
// generous dial leaves the tests that restart an upstream at 100-200ms
// 600ms of slack on a loaded CI box.
func probedHold() localHold {
	return localHold{dial: 800 * time.Millisecond, cap: 5 * time.Second, probe: 50 * time.Millisecond}
}

// fastHealth probes every 100ms, fails on one miss and rejoins on two passes.
func fastHealth() provision.Health {
	return provision.Health{Path: testProbePath, IntervalMS: 100, FailAfter: 1, RiseAfter: 2}
}

// probedEdge is an Edge over one probed service route at addrs.
func probedEdge(t *testing.T, addrs []string, h provision.Health, hold localHold) (*Edge, *httptest.Server) {
	t.Helper()
	reg := openReg(t)
	csv := ""
	for i, a := range addrs {
		if i > 0 {
			csv += ","
		}
		csv += a
	}
	if err := reg.Upsert(registry.Route{
		Host: "shop.example.com", Kind: "service", Status: "ready",
		Addrs: csv, Health: healthJSON(t, h),
	}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	e, err := newEdge(reg, nil, hold)
	if err != nil {
		t.Fatalf("newEdge: %v", err)
	}
	t.Cleanup(e.probers.Stop)
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)
	return e, srv
}

// countingHandler counts proxied requests and answers "ok"; probes are
// answered but never counted.
func countingHandler(hits *atomic.Int64) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == testProbePath {
			return
		}
		hits.Add(1)
		io.WriteString(w, "ok")
	})
}

// probedGet sends one GET for shop.example.com and returns the response
// (body drained) and how long it took.
func probedGet(t *testing.T, url string) (*http.Response, time.Duration) {
	t.Helper()
	start := time.Now()
	resp := getHostHeader(t, url, "shop.example.com")
	return resp, time.Since(start)
}

func TestProbedLocalUpstreamWaitsForReadmission(t *testing.T) {
	a := deadAddr(t)
	var hits atomic.Int64
	e, srv := probedEdge(t, []string{a}, fastHealth(), probedHold())
	listenLater(t, a, 200*time.Millisecond, countingHandler(&hits))
	resp, el := probedGet(t, srv.URL)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d after %v (hold %v), want 200 once readmitted", resp.StatusCode, el, mustHold(t, e))
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("proxied requests = %d, want exactly 1 (nothing reaches an ejected upstream)", n)
	}
}

func TestProbedEmptyLiveSetOnArrivalWaits(t *testing.T) {
	a := deadAddr(t)
	var hits atomic.Int64
	e, srv := probedEdge(t, []string{a}, fastHealth(), probedHold())
	waitFor(t, 2*time.Second, "the probe to empty the live set", func() bool {
		return len(e.probers.Live("shop.example.com")) == 0
	})
	listenLater(t, a, 200*time.Millisecond, countingHandler(&hits))
	resp, el := probedGet(t, srv.URL)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d after %v, want 200 once readmitted", resp.StatusCode, el)
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("proxied requests = %d, want exactly 1", n)
	}
}

func mustHold(t *testing.T, e *Edge) time.Duration {
	t.Helper()
	d, ok := e.probers.Hold("shop.example.com")
	if !ok {
		t.Fatalf("Hold(shop.example.com) = (%v, false), want a local hold", d)
	}
	return d
}

// want503At checks a held request's 503: Retry-After 2, cause
// CauseNoUpstream, and elapsed in [at, at+300ms).
func want503At(t *testing.T, resp *http.Response, el, at time.Duration, sink *memErrSink) {
	t.Helper()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d after %v, want 503", resp.StatusCode, el)
	}
	if got := resp.Header.Get("Retry-After"); got != "2" {
		t.Fatalf("Retry-After = %q, want 2", got)
	}
	if el < at || el >= at+300*time.Millisecond {
		t.Fatalf("503 after %v, want within 300ms of %v", el, at)
	}
	waitFor(t, time.Second, "the edge error record", func() bool { return len(sink.snap()) > 0 })
	recs := sink.snap()
	if len(recs) != 1 || recs[0].Cause != apperr.CauseNoUpstream {
		t.Fatalf("records = %+v, want one with cause %q", recs, apperr.CauseNoUpstream)
	}
}

func TestProbedLocalStillDownPastHold(t *testing.T) {
	e, srv := probedEdge(t, []string{deadAddr(t)}, fastHealth(), probedHold())
	sink := &memErrSink{}
	e.EnableErrors(sink)
	hold := mustHold(t, e)
	if want := probedHold().dial + readmitBound(1, 100*time.Millisecond, 2, 50*time.Millisecond); hold != want {
		t.Fatalf("Hold = %v, want %v", hold, want)
	}
	resp, el := probedGet(t, srv.URL)
	want503At(t, resp, el, hold, sink)
}

func TestProbedPastCapAnswersAtCap(t *testing.T) {
	hold := probedHold()
	hold.cap = 400 * time.Millisecond
	e, srv := probedEdge(t, []string{deadAddr(t)}, fastHealth(), hold)
	sink := &memErrSink{}
	e.EnableErrors(sink)
	if got := mustHold(t, e); got != hold.cap {
		t.Fatalf("Hold = %v, want the cap %v", got, hold.cap)
	}
	resp, el := probedGet(t, srv.URL)
	want503At(t, resp, el, hold.cap, sink)
}

func TestProbedRemoteOnlyAnswersAtOnce(t *testing.T) {
	hold := probedHold()
	hold.dialer = func(context.Context, string, string) (net.Conn, error) { return nil, refusedErr() }
	e, srv := probedEdge(t, []string{"10.0.0.5:80"}, fastHealth(), hold)
	if d, ok := e.probers.Hold("shop.example.com"); ok {
		t.Fatalf("Hold = (%v, true), want no hold for a remote-only route", d)
	}
	resp, el := probedGet(t, srv.URL)
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "2" {
		t.Fatalf("status = %d Retry-After %q, want 503 and 2", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	if el > 300*time.Millisecond {
		t.Fatalf("503 after %v, want within 300ms (a hold would take a second)", el)
	}
}

func TestProbedMixedSetWithLiveUpstreamServesAtOnce(t *testing.T) {
	live, hits := countingBackend(t, "A")
	_, srv := probedEdge(t, []string{deadAddr(t), live}, fastHealth(), probedHold())
	resp, el := probedGet(t, srv.URL)
	if resp.StatusCode != http.StatusOK || hits.Load() != 1 {
		t.Fatalf("status = %d, live upstream hits = %d, want 200 from it", resp.StatusCode, hits.Load())
	}
	if el > 300*time.Millisecond {
		t.Fatalf("200 after %v, want within 300ms (a hold would take a second)", el)
	}
}

// TestProbedDelayedProbeServedWithinR is spec §10 "Delayed probe": three
// upstreams whose health check blocks past the probe timeout are probed
// before the restarting one, so its readmission takes the longest the
// formula allows for. It must still come within R, and the held request is
// served then.
func TestProbedDelayedProbeServedWithinR(t *testing.T) {
	release := make(chan struct{})
	var slowHits atomic.Int64
	var slow []string
	for i := 0; i < 3; i++ {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == testProbePath {
				select {
				case <-r.Context().Done():
				case <-release:
				}
				return
			}
			slowHits.Add(1)
			io.WriteString(w, "slow")
		}))
		t.Cleanup(ts.Close)
		slow = append(slow, ts.Listener.Addr().String())
	}
	t.Cleanup(func() { close(release) }) // runs before the servers close
	a := deadAddr(t)
	hold := probedHold()
	e, srv := probedEdge(t, append(slow, a), fastHealth(), hold)
	r := readmitBound(4, 100*time.Millisecond, 2, hold.probe)
	if got := mustHold(t, e); got != hold.dial+r {
		t.Fatalf("Hold = %v, want dial + R = %v", got, hold.dial+r)
	}
	waitFor(t, 2*time.Second, "every upstream to leave the live set", func() bool {
		return len(e.probers.Live("shop.example.com")) == 0
	})

	// The upstream comes back 100ms into the request's hold; a watcher
	// stamps the moment the prober readmits it.
	// The goroutine never touches t: it reports a listen failure on listenErr
	// and owns the restarted server, which it closes when the test's cleanup
	// (registered before it starts, so an early Fatalf cannot skip it) stops
	// it and waits for it to finish.
	var hits atomic.Int64
	back := make(chan time.Time, 1)
	readmitted := make(chan time.Time, 1)
	listenErr := make(chan error, 1)
	stop := make(chan struct{})
	done := make(chan struct{})
	t.Cleanup(func() {
		close(stop)
		<-done
	})
	go func() {
		defer close(done)
		select {
		case <-time.After(100 * time.Millisecond):
		case <-stop:
			return
		}
		ln, err := net.Listen("tcp", a)
		if err != nil {
			listenErr <- fmt.Errorf("listen %s: %w", a, err)
			close(back)
			close(readmitted)
			return
		}
		s := httptest.NewUnstartedServer(countingHandler(&hits))
		s.Listener.Close()
		s.Listener = ln
		s.Start()
		defer s.Close()
		back <- time.Now()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			select {
			case <-stop:
				close(readmitted)
				return
			default:
			}
			if slices.Contains(e.probers.Live("shop.example.com"), a) {
				readmitted <- time.Now()
				<-stop // keep serving until the test is over
				return
			}
			time.Sleep(2 * time.Millisecond)
		}
		close(readmitted)
	}()
	resp, el := probedGet(t, srv.URL)
	if resp.StatusCode != http.StatusOK || hits.Load() != 1 {
		t.Fatalf("status = %d after %v, hits = %d, want 200 from the readmitted upstream", resp.StatusCode, el, hits.Load())
	}
	if n := slowHits.Load(); n != 0 {
		t.Fatalf("ejected slow upstreams served %d requests, want 0", n)
	}
	upAt, ok1 := <-back
	inAt, ok2 := <-readmitted
	if !ok1 || !ok2 {
		select {
		case err := <-listenErr:
			t.Fatal(err)
		default:
		}
		t.Fatalf("upstream never came back or was never readmitted")
	}
	if took := inAt.Sub(upAt); took > r {
		t.Fatalf("readmission took %v, want at most R = %v", took, r)
	} else {
		t.Logf("readmission %v (R %v), served after %v (hold %v)", took, r, el, hold.dial+r)
	}
}

func TestProbedDeadlineMidPassDoesNotEject(t *testing.T) {
	const remote = "10.0.0.9:80"
	hold := probedHold()
	hold.cap = 400 * time.Millisecond
	var plain net.Dialer
	hold.dialer = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr == remote {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return plain.DialContext(ctx, network, addr)
	}
	e, srv := probedEdge(t, []string{deadAddr(t), remote}, frozenHealth(), hold)
	sink := &memErrSink{}
	e.EnableErrors(sink)
	if got := mustHold(t, e); got != hold.cap {
		t.Fatalf("Hold = %v, want the cap %v", got, hold.cap)
	}
	resp, el := probedGet(t, srv.URL)
	want503At(t, resp, el, hold.cap, sink)
	if live := e.probers.Live("shop.example.com"); !slices.Contains(live, remote) {
		t.Fatalf("live set = %v, want %s still live: the hold ran out, the upstream did not fail", live, remote)
	}
}

func TestProbedHoldSurvivesReload(t *testing.T) {
	var hits atomic.Int64
	// The upstream stays bound for the whole test: releasing a port and
	// rebinding it later lets another process take it in between. The dialer
	// refuses until up flips, which stands in for the upstream not listening.
	upstream := httptest.NewServer(countingHandler(&hits))
	defer upstream.Close()
	a := upstream.Listener.Addr().String()
	var up atomic.Bool
	var plain net.Dialer
	hold := probedHold()
	hold.dialer = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if !up.Load() {
			return nil, refusedErr()
		}
		return plain.DialContext(ctx, network, addr)
	}
	e, srv := probedEdge(t, []string{a}, fastHealth(), hold)
	avail := time.AfterFunc(200*time.Millisecond, func() { up.Store(true) })
	defer avail.Stop()
	reloaded := make(chan error, 1)
	go func() {
		time.Sleep(100 * time.Millisecond)
		reloaded <- e.Reload()
	}()
	resp, el := probedGet(t, srv.URL)
	if err := <-reloaded; err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if resp.StatusCode != http.StatusOK || hits.Load() != 1 {
		t.Fatalf("status = %d after %v, hits = %d, want 200 across the reload", resp.StatusCode, el, hits.Load())
	}
}

// TestProbedClientCancelDuringHoldDoesNotEject: when the request context ends
// while the multi-upstream dial is parked on an upstream, the dial stops at
// once and the upstream is not taken for failing. The local address refuses
// and is ejected by the dial itself; the remote one hangs until its context
// ends, and must still be live afterwards.
//
// This drives the Transport's DialContext directly, with a context the test
// cancels. An end-to-end version (cancel an http.Client request, watch the
// edge) cannot prove this: since Go 1.23 http.Transport hands DialContext a
// context detached from the request's cancellation (context.WithoutCancel),
// so a client that walks away never reaches the dial at all, and http.Client.Do
// returns on its own context whatever the edge does.
func TestProbedClientCancelDuringHoldDoesNotEject(t *testing.T) {
	const (
		host   = "shop.example.com"
		remote = "10.0.0.9:80"
	)
	hold := probedHold()
	var plain net.Dialer
	// entered: the dial is parked on the remote. dialAborted: that attempt saw
	// its context end, i.e. the cancel reached the attempt's context. The
	// prober's transport dials through hold.dialer too, and its first probe
	// tick runs whatever the health says, so only a dial whose context
	// carries requestDialKey (set on the test's own DialContext call below)
	// signals: a probe cannot satisfy either channel.
	type requestDialKey struct{}
	entered := make(chan struct{})
	dialAborted := make(chan struct{})
	var enteredOnce, abortedOnce sync.Once
	hold.dialer = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr == remote {
			if ctx.Value(requestDialKey{}) == nil {
				// A probe of the remote: it hangs like the request's dial
				// but signals nothing.
				<-ctx.Done()
				return nil, ctx.Err()
			}
			enteredOnce.Do(func() { close(entered) })
			<-ctx.Done()
			abortedOnce.Do(func() { close(dialAborted) })
			return nil, ctx.Err()
		}
		return plain.DialContext(ctx, network, addr)
	}
	e, _ := probedEdge(t, []string{deadAddr(t), remote}, frozenHealth(), hold)
	if got := mustHold(t, e); got < 2*time.Second {
		t.Fatalf("Hold = %v, want a hold far longer than the cancel below", got)
	}
	if live := e.probers.Live(host); len(live) != 2 || !slices.Contains(live, remote) {
		t.Fatalf("live set = %v, want both upstreams live before the dial", live)
	}
	tr, ok := multiProxy(host, e.probers, hold).Transport.(*http.Transport)
	if !ok {
		t.Fatal("multiProxy transport is not an *http.Transport")
	}

	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), requestDialKey{}, true))
	defer cancel()
	type result struct {
		conn net.Conn
		err  error
	}
	res := make(chan result, 1)
	go func() {
		conn, err := tr.DialContext(ctx, "tcp", multiDialHost)
		res <- result{conn, err}
	}()

	// Wait for the dial to be parked on the remote (the refused local one is
	// ejected on the way, in whichever order they come), then cancel.
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the dial never reached the remote upstream")
	}
	cancel()

	// The cancel must reach the attempt: a dial that ignored its context
	// would sit here until multiDialTimeout.
	select {
	case <-dialAborted:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("the remote dial was not aborted within 500ms of the cancel")
	}
	var r result
	select {
	case r = <-res:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("DialContext did not return within 500ms of the cancel")
	}
	if r.err == nil {
		r.conn.Close()
		t.Fatal("DialContext succeeded, want the cancelled dial to fail")
	}
	if !errors.Is(r.err, context.Canceled) {
		t.Fatalf("DialContext error = %v, want the cancellation", r.err)
	}
	// DialContext has returned, so its post-dial branch (where an Eject would
	// happen) has run: the remote must have stayed live.
	if live := e.probers.Live(host); !slices.Contains(live, remote) {
		t.Fatalf("live set = %v, want %s still live: the caller left, the upstream did not fail", live, remote)
	}
}
