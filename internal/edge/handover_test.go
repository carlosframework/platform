package edge

// Held requests during a planned handover, the edge's half (handover.go).
// The scene is the forward scene (forwardha_test.go): two real Edges, real
// TLS and real hop auth. Annie is the draining box. Her activator is
// fwMover, which answers MoveState as the test sets it; the activator's
// own decision is tested in internal/activator/handover_test.go.

import (
	"bufio"
	"context"
	"crypto/tls"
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

	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/gate"
	"github.com/carlosframework/platform/internal/registry"
)

const (
	hoAlias    = "www.alias.forward.test"
	hoMetaHost = "meta.forward.test"
)

// fwMover is fwAct with MoveState.
type fwMover struct {
	*fwAct
	mu      sync.Mutex
	phase   MovePhase
	holder  string
	gen     int64
	release chan struct{} // holding: Wait returns after once this closes
	after   MoveDecision
	asks    []MoveAsk
	hosts   []string
	confirm MoveDecision
	// tickets: issued and ended.
	issued, ended, confirms, waits atomic.Int64
}

var _ HAMover = (*fwMover)(nil)

func newFwMover() *fwMover {
	return &fwMover{fwAct: &fwAct{target: "betty"}, release: make(chan struct{})}
}

func (m *fwMover) set(phase MovePhase) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.phase = phase
}

func (m *fwMover) MoveState(rt registry.Route, ask MoveAsk) MoveDecision {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.asks = append(m.asks, ask)
	m.hosts = append(m.hosts, rt.Host)
	switch m.phase {
	case MoveNone:
		m.issued.Add(1)
		var once sync.Once
		return MoveDecision{Done: func() { once.Do(func() { m.ended.Add(1) }) }}
	case MoveHolding:
		if ask.Hop && !ask.Replayable {
			return MoveDecision{Phase: MoveRefused}
		}
		release := m.release
		return MoveDecision{Phase: MoveHolding, Wait: func(ctx context.Context) MoveDecision {
			m.waits.Add(1)
			select {
			case <-release:
			case <-ctx.Done():
				return MoveDecision{Phase: MoveRefused}
			}
			m.mu.Lock()
			defer m.mu.Unlock()
			return m.after
		}}
	case MoveTaken:
		if ask.Hop && !ask.Replayable || !ask.Hop && !ask.Forwardable {
			return MoveDecision{Phase: MoveRefused}
		}
		return MoveDecision{Phase: MoveTaken, Holder: m.holder, Gen: m.gen}
	}
	return MoveDecision{Phase: m.phase}
}

func (m *fwMover) ConfirmMoveHolder(context.Context, registry.Route, func() boxchoice.WakeSnapshot) MoveDecision {
	m.confirms.Add(1)
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.confirm
}

func (m *fwMover) seen() ([]string, []MoveAsk) {
	m.mu.Lock()
	defer m.mu.Unlock()
	h, a := m.hosts, m.asks
	m.hosts, m.asks = nil, nil
	return h, a
}

type hoScene struct {
	*fwScene
	mv *fwMover
	// decisions counts moveGate's decisions per host.
	decisions sync.Map
	plain     *httptest.Server // annie's edge over plain HTTP, for hops
}

func newHoScene(t *testing.T) *hoScene {
	t.Helper()
	mv := newFwMover()
	x := &hoScene{mv: mv}
	x.fwScene = newFwScene(t, fwOpts{aAct: mv, certs: []string{hoAlias}})
	x.aAct = mv.fwAct
	for _, be := range []*backhaulEdge{x.a, x.b} {
		if err := be.reg.UpsertAlias(registry.RouteAlias{Alias: hoAlias, Host: fwHost, Account: "abc", App: "shop", CreatedAt: 1}); err != nil {
			t.Fatal(err)
		}
		if err := be.edge.Reload(); err != nil {
			t.Fatal(err)
		}
	}
	old := moveDecisionHook
	moveDecisionHook = func(host string) {
		n, _ := x.decisions.LoadOrStore(host, new(atomic.Int64))
		n.(*atomic.Int64).Add(1)
	}
	t.Cleanup(func() { moveDecisionHook = old })
	x.plain = httptest.NewServer(x.a.edge)
	t.Cleanup(x.plain.Close)
	return x
}

func (x *hoScene) decided(host string) int64 {
	n, ok := x.decisions.Load(host)
	if !ok {
		return 0
	}
	return n.(*atomic.Int64).Swap(0)
}

// hop sends a signed hop to annie over plain HTTP.
func (x *hoScene) hop(t *testing.T, method, host, path string, replayable bool, body io.Reader) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, x.plain.URL+path, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	key := signingKey(x.a.edge.homes.Load().meshKeys())
	req.Header.Set(hopHeader, "1")
	req.Header.Set(hopAuthHeader, signHop(key, host, time.Now()))
	if replayable {
		req.Header.Set(ReplayableHeader, "1")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

// direct is a request straight into annie's ServeHTTP.
func (x *hoScene) direct(method, host, path string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "https://"+host+path, nil)
	w := httptest.NewRecorder()
	x.a.edge.ServeHTTP(w, r)
	return w
}

func (x *hoScene) metaIngress(t *testing.T) {
	t.Helper()
	rt := registry.Route{Host: hoMetaHost, HA: true, Hibernate: true, Kind: "instance", Account: "abc", App: "shop"}
	x.a.edge.SetHAIngressLookup(func(host string) (registry.Route, bool) { return rt, host == hoMetaHost })
}

func loginPost(t *testing.T, x *fwScene, host string) *http.Response {
	t.Helper()
	form := url.Values{"password": {fwPassword}, "next": {"/in"}}
	req, err := http.NewRequest(http.MethodPost, "https://"+host+gate.LoginPath, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	c := *x.a.client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp
}

// Every HA request kind passes through the decision exactly once during a
// move, never twice (ruling 2026-11-08, option A), and a client's request
// released from taken is the holder's alone: annie runs no local step.
func TestMoveGateEveryRouteKindOnce(t *testing.T) {
	x := newHoScene(t)
	x.metaIngress(t)
	x.mv.mu.Lock()
	x.mv.phase, x.mv.holder, x.mv.gen = MoveTaken, "betty", 9
	x.mv.confirm = MoveDecision{Phase: MoveTaken, Holder: "betty", Gen: 9}
	x.mv.mu.Unlock()
	cookie := gate.CookieName + "=" + gate.Mint(fwGatedHost, x.hash, time.Now().Add(time.Hour))
	aApp := x.aApp.n.Load()

	type kind struct {
		name, host string
		run        func(t *testing.T)
	}
	kinds := []kind{
		{"direct", fwHost, func(t *testing.T) {
			resp, body := x.fetch(t, fwHost, "/k")
			if resp.StatusCode != 200 || body != "betty|"+fwHost+"|/k" {
				t.Fatalf("%d %q, want betty's answer", resp.StatusCode, body)
			}
		}},
		{"gated, with the gate cookie", fwGatedHost, func(t *testing.T) {
			resp, body := x.fetch(t, fwGatedHost, "/in", "Cookie", cookie)
			if resp.StatusCode != 200 || body != "betty|"+fwGatedHost+"|/in" {
				t.Fatalf("%d %q: the cookie did not reach the holder's gate", resp.StatusCode, body)
			}
		}},
		{"login POST, by its front route", fwGatedHost, func(t *testing.T) {
			resp := loginPost(t, x.fwScene, fwGatedHost)
			if resp.StatusCode != http.StatusSeeOther || len(resp.Cookies()) == 0 {
				t.Fatalf("login: %d %v, want the holder's redirect and cookie", resp.StatusCode, resp.Header)
			}
		}},
		{"alias, on the primary", fwHost, func(t *testing.T) {
			resp, body := x.fetch(t, hoAlias, "/a")
			if resp.StatusCode != 200 || !strings.HasPrefix(body, "betty|") {
				t.Fatalf("%d %q, want betty's answer", resp.StatusCode, body)
			}
		}},
		{"marked held stream", fwHost, func(t *testing.T) {
			// The holder holds the stream open: headers are enough.
			calls := x.b.calls.Load()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+fwHost+"/events?carlos_hold=1", nil)
			req.Header.Set("Accept", "text/event-stream")
			resp, err := x.a.client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			cancel()
			resp.Body.Close()
			if x.b.calls.Load() != calls+1 {
				t.Fatalf("the marked stream did not go to the holder: %d", resp.StatusCode)
			}
		}},
		{"metadata-only HA ingress", hoMetaHost, func(t *testing.T) {
			w := x.direct(http.MethodGet, hoMetaHost, "/m")
			if w.Code == 0 {
				t.Fatal("no answer")
			}
		}},
		{"replayable hop", fwHost, func(t *testing.T) {
			resp := x.hop(t, http.MethodPost, fwHost, "/h", true, strings.NewReader("body"))
			if resp.StatusCode != 503 || resp.Header.Get(HandoverHeader) != "holder=betty; gen=9" || !resp.Close {
				t.Fatalf("%d %v, want the handover answer, connection closed", resp.StatusCode, resp.Header)
			}
		}},
		{"hop, not replayable", fwHost, func(t *testing.T) {
			resp := x.hop(t, http.MethodGet, fwHost, "/h", false, nil)
			if resp.StatusCode != 503 || resp.Header.Get(HandoverHeader) != "" || resp.Header.Get("Retry-After") != "10" {
				t.Fatalf("%d %v, want today's answer", resp.StatusCode, resp.Header)
			}
		}},
	}
	for _, k := range kinds {
		t.Run(k.name, func(t *testing.T) {
			x.decisions.Range(func(_, v any) bool { v.(*atomic.Int64).Store(0); return true })
			k.run(t)
			laWaitFor(t, "both edges' handlers to return", func() bool {
				return x.a.served.Load() == x.a.calls.Load() && x.b.served.Load() == x.b.calls.Load()
			})
			total := int64(0)
			x.decisions.Range(func(_, v any) bool { total += v.(*atomic.Int64).Load(); return true })
			if got := x.decided(k.host); got != 1 || total != 1 {
				t.Fatalf("decisions for %s = %d (all hosts %d), want exactly 1", k.host, got, total)
			}
		})
	}
	if n := x.aApp.n.Load() - aApp; n != 0 {
		t.Fatalf("annie's app saw %d requests during the move, want none", n)
	}
}

// Held, then released to the confirmed holder: once-only accounting (the
// holder meters, observes and records each request once; annie nothing).
func TestMoveHoldReleasesThroughTheFrontForward(t *testing.T) {
	x := newHoScene(t)
	x.mv.set(MoveHolding)
	x.mv.after = MoveDecision{Phase: MoveTaken, Holder: "betty", Gen: 9}
	cookie := gate.CookieName + "=" + gate.Mint(fwGatedHost, x.hash, time.Now().Add(time.Hour))
	plain := x.fetchAsync(fwHost, "/p")
	gated := make(chan e2eResult, 1)
	go func() {
		resp, err := x.try(x.a, "https://"+fwGatedHost+"/g", e2eHeaders([]string{"Cookie", cookie}), true)
		if err != nil {
			gated <- e2eResult{err: err}
			return
		}
		b, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		gated <- e2eResult{resp: resp, body: string(b), err: err}
	}()
	laWaitFor(t, "both requests held", func() bool { return x.mv.waits.Load() == 2 })
	time.Sleep(50 * time.Millisecond)
	if x.aApp.n.Load() != 0 || x.b.calls.Load() != 0 {
		t.Fatalf("a held request went on: annie app %d, betty %d", x.aApp.n.Load(), x.b.calls.Load())
	}
	close(x.mv.release)
	p, g := e2eAwait(t, plain), e2eAwait(t, gated)
	if p.resp.StatusCode != 200 || p.body != "betty|"+fwHost+"|/p" {
		t.Fatalf("released: %d %q", p.resp.StatusCode, p.body)
	}
	if g.resp.StatusCode != 200 || g.body != "betty|"+fwGatedHost+"|/g" {
		t.Fatalf("released gated: %d %q", g.resp.StatusCode, g.body)
	}
	// One drain of each meter: usage per host; observations and records
	// per box, two in all.
	laWaitFor(t, "both edges' handlers to return", func() bool {
		return x.a.served.Load() == x.a.calls.Load() && x.b.served.Load() == x.b.calls.Load()
	})
	if rows := x.aMeter.Drain().Rows; len(rows) != 0 || len(x.aObs.snap()) != 0 {
		t.Fatalf("annie metered %+v or observed: want nothing", rows)
	}
	x.aRec.mu.Lock()
	aRecs := len(x.aRec.resp) + len(x.aRec.match)
	x.aRec.mu.Unlock()
	rows := x.bMeter.Drain().Rows
	for host, body := range map[string]string{fwHost: p.body, fwGatedHost: g.body} {
		if u := rows[host]; u.Requests != 1 || u.HopRequests != 1 || u.BytesOut != int64(len(body)) {
			t.Fatalf("the holder metered %s %+v, want one hop request", host, u)
		}
	}
	x.bRec.mu.Lock()
	bResp := len(x.bRec.resp)
	x.bRec.mu.Unlock()
	if aRecs != 0 || len(x.bObs.snap()) != 2 || bResp != 2 {
		t.Fatalf("records: annie %d, betty observed %d recorded %d; want 0, 2, 2", aRecs, len(x.bObs.snap()), bResp)
	}
	if n := x.aApp.n.Load(); n != 0 {
		t.Fatalf("annie's app saw %d", n)
	}
}

// Every refusal is the approved answer, written through the bounded exit,
// and annie records nothing for it.
func TestMoveGateAnswers(t *testing.T) {
	x := newHoScene(t)
	for _, c := range []struct {
		phase  MovePhase
		holder string
	}{{MoveLost, "none"}, {MoveRefused, ""}} {
		x.mv.set(c.phase)
		resp, body := x.fetch(t, fwHost, "/x")
		if resp.StatusCode != 503 || resp.Header.Get("Retry-After") != "10" || resp.Header.Get(holderHeader) != c.holder || !resp.Close {
			t.Fatalf("phase %d: %d %v %q", c.phase, resp.StatusCode, resp.Header, body)
		}
		want := HAUnavailableMessage + "\n"
		if c.phase == MoveRefused {
			want = "instance is waking elsewhere; retry shortly\n"
		}
		if body != want {
			t.Fatalf("phase %d body %q, want %q", c.phase, body, want)
		}
		annie, _ := x.take(t, fwHost)
		wantNothing(t, "a handover refusal", annie)
	}
	// A held request whose move fails gets today's answer at release.
	x.mv.set(MoveHolding)
	x.mv.after = MoveDecision{Phase: MoveRefused}
	ch := x.fetchAsync(fwHost, "/y")
	laWaitFor(t, "held", func() bool { return x.mv.waits.Load() == 1 })
	close(x.mv.release)
	if r := e2eAwait(t, ch); r.resp.StatusCode != 503 || r.resp.Header.Get("Retry-After") != "10" {
		t.Fatalf("failed move: %d %v", r.resp.StatusCode, r.resp.Header)
	}
	// Marked requests are held too, and start no held task.
	x.mv.release = make(chan struct{})
	x.mv.after = MoveDecision{Phase: MoveLost}
	ch = x.fetchAsync(fwHost, "/s?carlos_hold=1")
	laWaitFor(t, "the marked request held", func() bool { return x.mv.waits.Load() == 2 })
	close(x.mv.release)
	if r := e2eAwait(t, ch); r.resp.StatusCode != 503 || r.resp.Header.Get(holderHeader) != "none" {
		t.Fatalf("marked, lost: %d %v", r.resp.StatusCode, r.resp.Header)
	}
}

// R3.2: the ticket outlives both pause points and ends once, before a
// forward or at the end of the request.
func TestMoveTicketPausePoints(t *testing.T) {
	x := newHoScene(t)
	x.mv.target = ""
	var atNone, atLocal atomic.Int64
	atNone.Store(-1)
	atLocal.Store(-1)
	old := movePauseHook
	movePauseHook = func(point, host string) {
		switch point {
		case "none":
			atNone.Store(x.mv.ended.Load())
		case "local":
			atLocal.Store(x.mv.ended.Load())
		}
	}
	t.Cleanup(func() { movePauseHook = old })
	resp, body := x.fetch(t, fwHost, "/local")
	if resp.StatusCode != 200 || !strings.HasPrefix(body, "annie|") {
		t.Fatalf("%d %q", resp.StatusCode, body)
	}
	laWaitFor(t, "annie's handler", func() bool { return x.a.served.Load() == x.a.calls.Load() })
	if atNone.Load() != 0 || atLocal.Load() != 0 {
		t.Fatalf("the ticket ended before a pause point: none=%d local=%d", atNone.Load(), atLocal.Load())
	}
	if x.mv.issued.Load() != 1 || x.mv.ended.Load() != 1 {
		t.Fatalf("tickets issued %d ended %d, want 1 and 1", x.mv.issued.Load(), x.mv.ended.Load())
	}
	// A forwarded request's ticket ends before the forward is dialled.
	x.mv.target = "betty"
	x.CloseIdle()
	var atDial atomic.Int64
	atDial.Store(-1)
	prev := forwardDial
	forwardDial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		atDial.CompareAndSwap(-1, x.mv.ended.Load())
		return prev(ctx, network, addr)
	}
	t.Cleanup(func() { forwardDial = prev })
	if resp, _ := x.fetch(t, fwHost, "/fwd"); resp.StatusCode != 200 {
		t.Fatalf("forward: %d", resp.StatusCode)
	}
	if atDial.Load() != 2 {
		t.Fatalf("tickets ended at the dial = %d, want 2 (this one before the forward)", atDial.Load())
	}
	laWaitFor(t, "annie's handler", func() bool { return x.a.served.Load() == x.a.calls.Load() })
	if x.mv.issued.Load() != 2 || x.mv.ended.Load() != 2 {
		t.Fatalf("issued %d ended %d", x.mv.issued.Load(), x.mv.ended.Load())
	}
}

// CloseIdle drops annie's idle forward connections, so the next forward
// dials.
func (x *hoScene) CloseIdle() {
	x.a.edge.forwardTransports.Range(func(_, v any) bool {
		v.(*http.Transport).CloseIdleConnections()
		return true
	})
}

// R3.3: the bounded exit on a real HTTP/1.1 connection whose body never
// finishes. The answer arrives, the connection closes and the handler
// returns, though not a byte more of the body is sent. Fix round 1: the
// whole taken-client release is inside the exit too, so its failures (the
// hop's admission cap, an unreachable holder) and its relayed answer end
// the same way.
func TestHandoverExitOnUnfinishedBodies(t *testing.T) {
	for _, c := range []struct {
		name, framing, sent string
		hop, taken          bool
		// upgrade adds a client's Connection: Upgrade token; lost answers F-A.
		upgrade, lost bool
		setup         func(t *testing.T, x *hoScene)
		status        int
		retry         string
		appSeen       bool
	}{
		{name: "chunked, unfinished", framing: "Transfer-Encoding: chunked", sent: "5\r\nhello\r\n", status: 503, retry: "10"},
		{name: "fixed length, stalled", framing: "Content-Length: 100000", sent: "0123456789", status: 503, retry: "10"},
		{name: "fixed length, small, stalled", framing: "Content-Length: 1000", sent: "0123456789", status: 503, retry: "10"},
		{name: "replayable hop, chunked, unfinished", framing: "Transfer-Encoding: chunked", sent: "5\r\nhello\r\n", hop: true, taken: true, status: 503, retry: "10"},
		// Task 3 fix round 1: a marked, short fixed-length hop whose body
		// never finishes still gets its handover answer at once; the
		// connection only lingers after it.
		{name: "replayable hop, small fixed length, stalled", framing: "Content-Length: 1000", sent: "0123456789", hop: true, taken: true, status: 503, retry: "10"},
		{name: "taken client, hop at its cap, chunked", framing: "Transfer-Encoding: chunked", sent: "5\r\nhello\r\n", taken: true, status: 503, retry: "2",
			setup: func(t *testing.T, _ *hoScene) {
				old := backhaulMaxInflight.Load()
				backhaulMaxInflight.Store(0)
				t.Cleanup(func() { backhaulMaxInflight.Store(old) })
			}},
		{name: "taken client, hop at its cap, small fixed length", framing: "Content-Length: 1000", sent: "0123456789", taken: true, status: 503, retry: "2",
			setup: func(t *testing.T, _ *hoScene) {
				old := backhaulMaxInflight.Load()
				backhaulMaxInflight.Store(0)
				t.Cleanup(func() { backhaulMaxInflight.Store(old) })
			}},
		{name: "taken client, holder unreachable, chunked", framing: "Transfer-Encoding: chunked", sent: "5\r\nhello\r\n", taken: true, status: 503, retry: "10",
			setup: func(t *testing.T, x *hoScene) { hoUnreachable(t, x) }},
		{name: "taken client, holder unreachable, small fixed length", framing: "Content-Length: 1000", sent: "0123456789", taken: true, status: 503, retry: "10",
			setup: func(t *testing.T, x *hoScene) { hoUnreachable(t, x) }},
		// A relayed answer: the holder needs the body it was sent, so these
		// send it whole; the exit still closes the connection after it.
		{name: "taken client, relayed by the holder, chunked", framing: "Transfer-Encoding: chunked", sent: "5\r\nhello\r\n0\r\n\r\n", taken: true, status: 200, appSeen: true},
		{name: "taken client, relayed by the holder, fixed length", framing: "Content-Length: 10", sent: "0123456789", taken: true, status: 200, appSeen: true},
		// Fix round 2: a client's upgrade token buys no exemption. Only a
		// hijack the holder's 101 caused does.
		{name: "upgrade token, taken client, hop at its cap, chunked", framing: "Transfer-Encoding: chunked", sent: "5\r\nhello\r\n", taken: true, upgrade: true, status: 503, retry: "2",
			setup: func(t *testing.T, _ *hoScene) { hoCap(t) }},
		{name: "upgrade token, taken client, hop at its cap, small fixed length", framing: "Content-Length: 1000", sent: "0123456789", taken: true, upgrade: true, status: 503, retry: "2",
			setup: func(t *testing.T, _ *hoScene) { hoCap(t) }},
		{name: "upgrade token, taken client, holder unreachable, chunked", framing: "Transfer-Encoding: chunked", sent: "5\r\nhello\r\n", taken: true, upgrade: true, status: 503, retry: "10",
			setup: func(t *testing.T, x *hoScene) { hoUnreachable(t, x) }},
		{name: "upgrade token, taken client, holder unreachable, small fixed length", framing: "Content-Length: 1000", sent: "0123456789", taken: true, upgrade: true, status: 503, retry: "10",
			setup: func(t *testing.T, x *hoScene) { hoUnreachable(t, x) }},
		{name: "upgrade token, refused, chunked", framing: "Transfer-Encoding: chunked", sent: "5\r\nhello\r\n", upgrade: true, status: 503, retry: "10"},
		{name: "upgrade token, refused, small fixed length", framing: "Content-Length: 1000", sent: "0123456789", upgrade: true, status: 503, retry: "10"},
		{name: "upgrade token, lost, chunked", framing: "Transfer-Encoding: chunked", sent: "5\r\nhello\r\n", upgrade: true, lost: true, status: 503, retry: "10"},
		{name: "upgrade token, replayable hop answered, chunked", framing: "Transfer-Encoding: chunked", sent: "5\r\nhello\r\n", hop: true, taken: true, upgrade: true, status: 503, retry: "10"},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := newHoScene(t)
			x.mv.mu.Lock()
			x.mv.phase = MoveRefused
			if c.lost {
				x.mv.phase = MoveLost
			}
			if c.taken {
				x.mv.phase, x.mv.holder, x.mv.gen = MoveTaken, "betty", 9
				x.mv.confirm = MoveDecision{Phase: MoveTaken, Holder: "betty", Gen: 9}
			}
			x.mv.mu.Unlock()
			if c.setup != nil {
				c.setup(t, x)
			}
			conn, err := tls.Dial("tcp", x.a.tlsAddr, &tls.Config{ServerName: fwHost, RootCAs: x.ca.pool, MinVersion: tls.VersionTLS12})
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			hdr := ""
			if c.hop {
				key := signingKey(x.a.edge.homes.Load().meshKeys())
				hdr = fmt.Sprintf("%s: 1\r\n%s: %s\r\n%s: 1\r\n", hopHeader, hopAuthHeader, signHop(key, fwHost, time.Now()), ReplayableHeader)
			}
			if c.upgrade {
				hdr += "Connection: Upgrade\r\nUpgrade: websocket\r\n"
			}
			fmt.Fprintf(conn, "POST /upload HTTP/1.1\r\nHost: %s\r\n%s\r\n%s\r\n%s", fwHost, c.framing, hdr, c.sent)
			sent := time.Now()
			conn.SetReadDeadline(time.Now().Add(3 * time.Second))
			br := bufio.NewReader(conn)
			resp, err := http.ReadResponse(br, nil)
			if err != nil {
				t.Fatalf("no answer while the body is unfinished: %v", err)
			}
			// The answer comes first: well before the linger after it ends.
			if waited := time.Since(sent); waited >= exitLingerBound/2 {
				t.Fatalf("headers after %v, want them before the %v linger", waited, exitLingerBound)
			}
			b, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatalf("answer body: %v", err)
			}
			if resp.StatusCode != c.status || !resp.Close || resp.Header.Get("Retry-After") != c.retry {
				t.Fatalf("%d %v %q, want %d, Retry-After %q, connection closed", resp.StatusCode, resp.Header, b, c.status, c.retry)
			}
			if c.hop && resp.Header.Get(HandoverHeader) != "holder=betty; gen=9" {
				t.Fatalf("hop: %v", resp.Header)
			}
			if c.appSeen && string(b) != "betty|"+fwHost+"|/upload" {
				t.Fatalf("relayed %q, want betty's answer", b)
			}
			if _, err := br.ReadByte(); err != io.EOF {
				t.Fatalf("the connection stayed open after the answer: %v", err)
			}
			laWaitFor(t, "annie's handler to return", func() bool { return x.a.served.Load() == x.a.calls.Load() })
			if x.aApp.n.Load() != 0 || (!c.appSeen && x.bApp.n.Load() != 0) {
				t.Fatal("the refused upload went on")
			}
		})
	}
}

// hoCap puts every hop at its admission cap: both pools, since an upgrade
// request takes a stream slot (#1535).
func hoCap(t *testing.T) {
	t.Helper()
	old, oldStreams := backhaulMaxInflight.Load(), backhaulMaxStreams.Load()
	backhaulMaxInflight.Store(0)
	backhaulMaxStreams.Store(0)
	t.Cleanup(func() { backhaulMaxInflight.Store(old); backhaulMaxStreams.Store(oldStreams) })
}

// hoUnreachable makes every forward dial fail at once, as a refused
// connection to a box that is gone does.
func hoUnreachable(t *testing.T, x *hoScene) {
	t.Helper()
	x.CloseIdle()
	old := forwardDial
	forwardDial = func(context.Context, string, string) (net.Conn, error) {
		return nil, fmt.Errorf("connection refused")
	}
	t.Cleanup(func() { forwardDial = old })
}

// An upgrade released from taken still switches protocols through the
// exit: no Connection: close, no read deadline on the upgraded stream.
func TestMoveTakenUpgradeStillSwitches(t *testing.T) {
	x := newHoScene(t)
	x.mv.mu.Lock()
	x.mv.phase, x.mv.holder, x.mv.gen = MoveTaken, "betty", 9
	x.mv.mu.Unlock()
	raw, err := net.DialTimeout("tcp", x.a.tlsAddr, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c := tls.Client(raw, &tls.Config{ServerName: fwHost, RootCAs: x.ca.pool, MinVersion: tls.VersionTLS12})
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(c, "GET /socket HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n", fwHost)
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("handshake = %d %v, want 101", resp.StatusCode, resp.Header)
	}
	for _, v := range resp.Header.Values("Connection") {
		if strings.Contains(strings.ToLower(v), "close") {
			t.Fatalf("the 101 carries Connection: %q; an upgrade must not be told to close", resp.Header.Values("Connection"))
		}
	}
	// Past the exit's return: nothing closed the upgraded stream.
	time.Sleep(50 * time.Millisecond)
	fmt.Fprint(c, "ping\n")
	if line, err := br.ReadString('\n'); err != nil || line != "betty:ping\n" {
		t.Fatalf("echo = %q %v, want betty's", line, err)
	}
}

// Fix round 1 (P1): a Holder or Recovery peer that is not in view falls
// back to local service, and the request keeps its ticket until it is
// served here: it is never uncounted across the fallback.
func TestMoveTicketKeptOnLocalFallback(t *testing.T) {
	for _, kind := range []ForwardKind{Holder, Recovery} {
		t.Run(fmt.Sprint(kind), func(t *testing.T) {
			x := newHoScene(t)
			x.mv.target, x.mv.kind = "nobody", kind
			var atLocal atomic.Int64
			atLocal.Store(-1)
			old := movePauseHook
			movePauseHook = func(point, host string) {
				if point == "local" {
					atLocal.Store(x.mv.ended.Load())
				}
			}
			t.Cleanup(func() { movePauseHook = old })
			resp, body := x.fetch(t, fwHost, "/fallback")
			if resp.StatusCode != 200 || !strings.HasPrefix(body, "annie|") {
				t.Fatalf("%d %q, want annie's local answer", resp.StatusCode, body)
			}
			laWaitFor(t, "annie's handler", func() bool { return x.a.served.Load() == x.a.calls.Load() })
			if atLocal.Load() != 0 {
				t.Fatalf("the ticket ended before the local fallback (%d ended)", atLocal.Load())
			}
			if x.mv.issued.Load() != 1 || x.mv.ended.Load() != 1 {
				t.Fatalf("issued %d ended %d, want 1 and 1", x.mv.issued.Load(), x.mv.ended.Load())
			}
		})
	}
}

// With no move, every pre-existing 503 path answers byte for byte as it
// does without the handover decision at all.
func TestMoveNoneLeavesEvery503Unchanged(t *testing.T) {
	type answer struct {
		status                           int
		retry, holder, conn, ctype, body string
		appA, appB                       int64
	}
	run := func(t *testing.T, withMover bool, setup func(*fwAct, *fwScene), path string) answer {
		var x *fwScene
		if withMover {
			h := newHoScene(t)
			x = h.fwScene
			setup(h.mv.fwAct, x)
		} else {
			x = newFwScene(t, fwOpts{})
			setup(x.aAct, x)
		}
		resp, body := x.fetch(t, fwHost, path)
		return answer{resp.StatusCode, resp.Header.Get("Retry-After"), resp.Header.Get(holderHeader), resp.Header.Get("Connection"), resp.Header.Get("Content-Type"), body, x.aApp.n.Load(), x.bApp.n.Load()}
	}
	for _, c := range []struct {
		name  string
		path  string
		setup func(*fwAct, *fwScene)
	}{
		{"activator unavailable (F-A)", "/u", func(a *fwAct, _ *fwScene) { a.unavailable = true }},
		{"suspect holder refused", "/r", func(a *fwAct, _ *fwScene) { a.refuse = true }},
		{"the activator's own refusal here", "/platform-held?ref=carol", func(a *fwAct, _ *fwScene) { a.target = "" }},
		{"the app's 503 here", "/holder?ref=carol", func(a *fwAct, _ *fwScene) { a.target = "" }},
		{"the holder's 503, relayed", "/holder", func(*fwAct, *fwScene) {}},
		{"placement not in view", "/p", func(a *fwAct, _ *fwScene) { a.target, a.kind = "nobody", Placement }},
	} {
		t.Run(c.name, func(t *testing.T) {
			before := run(t, false, c.setup, c.path)
			after := run(t, true, c.setup, c.path)
			if before != after {
				t.Fatalf("changed by the decision:\n before %+v\n after  %+v", before, after)
			}
			if before.status != 503 {
				t.Fatalf("the case is not a 503: %+v", before)
			}
		})
	}
}

// The platform's headers: X-Carlos-Replayable never reaches an app, from
// a client or a hop; an app's X-Carlos-Handover never reaches a client.
func TestHandoverHeadersStripped(t *testing.T) {
	x := newHoScene(t)
	x.mv.target = ""
	resp, body := x.fetch(t, fwHost, "/echo-replayable", ReplayableHeader, "1")
	if resp.StatusCode != 200 || body != `annie|replayable=""` || resp.Header.Get(HandoverHeader) != "" {
		t.Fatalf("a client's mark: %d %q %v", resp.StatusCode, body, resp.Header)
	}
	r := x.hop(t, http.MethodGet, fwHost, "/echo-replayable", true, nil)
	b, _ := io.ReadAll(r.Body)
	if r.StatusCode != 200 || string(b) != `annie|replayable=""` || r.Header.Get(HandoverHeader) != "" {
		t.Fatalf("a hop's mark reached the app: %d %q %v", r.StatusCode, b, r.Header)
	}
	if _, asks := x.mv.seen(); len(asks) != 2 || asks[0].Replayable || !asks[1].Replayable || !asks[1].Hop {
		t.Fatalf("the decision was asked %+v: a client's mark must not count, a hop's must", asks)
	}
	// Through a forward: betty's app's header is stripped at betty's
	// tenant boundary.
	x.mv.target = "betty"
	resp, body = x.fetch(t, fwHost, "/echo-replayable", ReplayableHeader, "1")
	if resp.StatusCode != 200 || body != `betty|replayable=""` || resp.Header.Get(HandoverHeader) != "" {
		t.Fatalf("forwarded: %d %q %v", resp.StatusCode, body, resp.Header)
	}
}

func TestParseHandover(t *testing.T) {
	if v := FormatHandover("betty", 12); v != "holder=betty; gen=12" {
		t.Fatalf("format = %q", v)
	}
	if h, g, ok := ParseHandover("holder=betty; gen=12"); !ok || h != "betty" || g != 12 {
		t.Fatalf("parse = %q %d %v", h, g, ok)
	}
	for _, bad := range []string{"", "holder=; gen=1", "holder=b", "holder=b; gen=x", "holder=b; gen=-1", "gen=1; holder=b", "holder=b c; gen=1", "holder=b; gen=1; x=y"} {
		if _, _, ok := ParseHandover(bad); ok {
			t.Fatalf("parsed %q", bad)
		}
	}
}
